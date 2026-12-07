package rpc

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// maxReadOnlySQLLength 限制 MCP 只读查询的 SQL 长度，避免异常大语句拖垮 sidecar。
const maxReadOnlySQLLength = 256 << 10

var (
	sqlWordPattern = regexp.MustCompile(`[a-z_][a-z0-9_]*`)
	// 这些短语即使出现在 SELECT 里也会产生锁或写文件，单独给出可读的拦截原因。
	sqlWritePhrases = []struct {
		pattern *regexp.Regexp
		label   string
	}{
		{regexp.MustCompile(`\binto\s+(out|dump)file\b`), "INTO OUTFILE/DUMPFILE"},
		{regexp.MustCompile(`\bfor\s+update\b`), "FOR UPDATE"},
		{regexp.MustCompile(`\bfor\s+share\b`), "FOR SHARE"},
		{regexp.MustCompile(`\block\s+in\s+share\s+mode\b`), "LOCK IN SHARE MODE"},
	}
	// 只读语句里出现这些词一律视为写操作或会话级变更。
	// use 不在此列：SELECT ... USE INDEX 是合法只读索引提示，而 USE 作为首关键字已被白名单挡住。
	sqlWriteWords = map[string]struct{}{
		"insert": {}, "update": {}, "delete": {}, "replace": {}, "merge": {},
		"create": {}, "alter": {}, "drop": {}, "truncate": {}, "rename": {},
		"grant": {}, "revoke": {}, "call": {}, "do": {}, "handler": {},
		"load": {}, "lock": {}, "unlock": {}, "set": {},
		"prepare": {}, "execute": {}, "deallocate": {},
		"flush": {}, "kill": {}, "shutdown": {}, "restart": {},
		"install": {}, "uninstall": {}, "optimize": {}, "repair": {},
		"check": {}, "checksum": {},
		"begin": {}, "commit": {}, "rollback": {}, "savepoint": {}, "release": {},
		"outfile": {}, "dumpfile": {},
	}
)

// validateReadOnlySQL 是 MCP 层的只读闸门：只放行单条 SELECT/SHOW/DESC/EXPLAIN/WITH，
// 并拒绝锁读、写文件、DML/DDL 与会话变更。它不是数据库权限的替代品，
// 真正的兜底仍是 Archery 账号自身的查询权限与审核规则。
// checkReadonlySQL 是 DBAPI 试执行的只读闸门。DBAPI 的 SQL 模板混有
// ${var} / #{var} 占位符与 MyBatis <if> 片段，先替换占位符再校验，
// 避免变量名（如 ${updateFields}）被误判成写关键字。
func checkReadonlySQL(sql string) *Error {
	if err := validateReadOnlySQL(stripDBAPIPlaceholders(sql)); err != nil {
		return invalidParams("只读校验未通过：" + err.Error())
	}
	return nil
}

var dbapiPlaceholderPattern = regexp.MustCompile(`\$\{[^}]*\}|#\{[^}]*\}`)

func stripDBAPIPlaceholders(sql string) string {
	return dbapiPlaceholderPattern.ReplaceAllString(sql, " ? ")
}

func validateReadOnlySQL(sql string) error {
	code, err := stripSQLNoise(sql)
	if err != nil {
		return err
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return errors.New("SQL 不能为空")
	}

	semicolons := strings.Count(code, ";")
	if semicolons > 0 {
		if semicolons > 1 || !strings.HasSuffix(code, ";") {
			return errors.New("只允许执行单条 SQL 语句")
		}
		code = strings.TrimSpace(strings.TrimSuffix(code, ";"))
	}
	if code == "" {
		return errors.New("SQL 不能为空")
	}

	words := sqlWordPattern.FindAllString(code, -1)
	if len(words) == 0 {
		return errors.New("无法识别的 SQL")
	}

	switch words[0] {
	case "show", "desc", "describe":
		// SHOW CREATE TABLE / SHOW GRANTS 等本身只读，不做关键字拦截。
		return nil
	case "select", "with", "explain":
	default:
		return fmt.Errorf("只允许只读 SQL（SELECT/SHOW/DESC/EXPLAIN/WITH），收到 %q", words[0])
	}

	for _, phrase := range sqlWritePhrases {
		if phrase.pattern.MatchString(code) {
			return fmt.Errorf("只读模式禁止 %s", phrase.label)
		}
	}
	for _, word := range words {
		if _, forbidden := sqlWriteWords[word]; forbidden {
			return fmt.Errorf("只读模式禁止 %s", strings.ToUpper(word))
		}
		// EXPLAIN ANALYZE 只读计划允许；单独 ANALYZE TABLE 会改统计信息，已由首关键字挡住。
		if word == "analyze" && words[0] != "explain" {
			return errors.New("只读模式禁止 ANALYZE")
		}
	}
	if words[0] == "with" {
		foundSelect := false
		for _, word := range words {
			if word == "select" {
				foundSelect = true
				break
			}
		}
		if !foundSelect {
			return errors.New("WITH 语句必须以 SELECT 查询结尾")
		}
	}
	return nil
}

// stripSQLNoise 去掉注释和字符串字面量，只留下可判定的 SQL 代码。
// MySQL 的 -- 注释必须后跟空白，否则是减号表达式；这里按同样规则处理，
// 避免把 1--2; DROP ... 这类语句误当成注释而漏掉分号。
func stripSQLNoise(sql string) (string, error) {
	if len(sql) > maxReadOnlySQLLength {
		return "", fmt.Errorf("SQL 过长（上限 %d 字节）", maxReadOnlySQLLength)
	}
	// MySQL 会执行 /*! ... */ 里的内容，不能当普通注释跳过。
	if strings.Contains(sql, "/*!") {
		return "", errors.New("只读模式禁止 MySQL 可执行注释 /*! */")
	}

	var out strings.Builder
	out.Grow(len(sql))
	for i := 0; i < len(sql); {
		switch c := sql[i]; {
		case c == '\'' || c == '"':
			quote := c
			out.WriteByte(' ')
			i++
			closed := false
			for i < len(sql) {
				if sql[i] == '\\' {
					i += 2
					continue
				}
				if sql[i] == quote {
					if i+1 < len(sql) && sql[i+1] == quote {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", errors.New("SQL 字符串未闭合")
			}
		case c == '`':
			out.WriteByte(' ')
			i++
			closed := false
			for i < len(sql) {
				if sql[i] == '`' {
					if i+1 < len(sql) && sql[i+1] == '`' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", errors.New("SQL 标识符引号未闭合")
			}
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-' && (i+2 >= len(sql) || isSQLSpace(sql[i+2])):
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
			out.WriteByte(' ')
		case c == '#':
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
			out.WriteByte(' ')
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			i += 2
			closed := false
			for i+1 < len(sql) {
				if sql[i] == '*' && sql[i+1] == '/' {
					i += 2
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", errors.New("SQL 注释未闭合")
			}
			out.WriteByte(' ')
		default:
			out.WriteByte(c)
			i++
		}
	}
	return strings.ToLower(out.String()), nil
}

func isSQLSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\f', '\v':
		return true
	default:
		return false
	}
}
