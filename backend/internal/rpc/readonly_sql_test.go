package rpc

import (
	"strings"
	"testing"
)

func TestRenderDBAPISQL(t *testing.T) {
	cases := []struct {
		name    string
		sql     string
		params  string
		want    string
		wantErr string
	}{
		{name: "no placeholder", sql: "select 1", params: `{}`, want: "select 1"},
		{name: "string value", sql: "select * from t where a = '${v}'", params: `{"v":"abc"}`, want: "select * from t where a = 'abc'"},
		{name: "number value", sql: "select ${n}", params: `{"n":42}`, want: "select 42"},
		{name: "bool value", sql: "select ${b}", params: `{"b":true}`, want: "select true"},
		{name: "missing param", sql: "select ${v}", params: `{}`, wantErr: "缺少"},
		{name: "array params", sql: "select ${v}", params: `[1]`, wantErr: "JSON 对象"},
		{name: "null params", sql: "select ${v}", params: `null`, wantErr: "JSON 对象"},
		{name: "object value", sql: "select ${v}", params: `{"v":{"a":1}}`, wantErr: "必须是字符串"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := renderDBAPISQL(tc.sql, tc.params)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Message, tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("rendered = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCheckReadonlySQLRejectsRenderedWrites(t *testing.T) {
	rejected := []struct {
		sql    string
		params string
	}{
		// ${} 参数值注入写语句：校验的是渲染后的实际执行文本。
		{"select * from t where a = '${v}'", `{"v":"1'; drop table t; --"}`},
		// 部分方言里 # 不是注释，不能被用来隐藏写语句。
		{"select 1 # ; drop table t", `{}`},
		{"select 1 # drop table t", `{}`},
		// SELECT ... INTO 在部分方言会建表或写变量。
		{"select * into t2 from t", `{}`},
		{"select * from t into @x", `{}`},
	}
	for _, tc := range rejected {
		if _, err := checkReadonlySQL(tc.sql, tc.params); err == nil {
			t.Fatalf("checkReadonlySQL(%q) should be rejected", tc.sql)
		}
	}

	rendered, err := checkReadonlySQL("select * from t where id = #{id} limit 1", `{"id": 1}`)
	if err != nil {
		t.Fatalf("bound params should pass: %v", err)
	}
	if !strings.Contains(rendered, "#{id}") {
		t.Fatalf("bound params must stay in executed SQL: %q", rendered)
	}

	rendered, err = checkReadonlySQL("select ${col} from t limit ${n}", `{"col":"id","n":5}`)
	if err != nil {
		t.Fatalf("rendered read-only SQL should pass: %v", err)
	}
	if rendered != "select id from t limit 5" {
		t.Fatalf("rendered = %q", rendered)
	}
}
