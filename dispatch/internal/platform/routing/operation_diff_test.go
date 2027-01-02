package routing

import (
	"slices"
	"strings"
	"testing"
)

func TestTheOperationComparisonNamesEachValue(t *testing.T) {
	t.Parallel()
	const operation = `{"operationId":"getApiV2Notes","parameters":[` +
		`{"name":"key","in":"path","required":true,"schema":{"type":"string"}},` +
		`{"name":"limit","in":"query","schema":{"type":["integer","null"],"default":50}}],` +
		`"responses":{"200":{"description":"OK","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Note"}},"text/event-stream":{}}}},` +
		`"x-auth":[{"in":"header","schema":["a","b"]}]}`
	for _, test := range []struct {
		why, old, changed string
		want              []string
	}{
		{"nothing", `"200"`, `"200"`, nil},
		{"an ID", `"getApiV2Notes"`, `"readNotes"`, []string{`/operationId: "getApiV2Notes" against "readNotes"`}},
		{"the parameters' order", `[{"name":"key","in":"path","required":true,"schema":{"type":"string"}},{"name":"limit","in":"query","schema":{"type":["integer","null"],"default":50}}]`,
			`[{"name":"limit","in":"query","schema":{"type":["integer","null"],"default":50}},{"name":"key","in":"path","required":true,"schema":{"type":"string"}}]`, []string{
				`/parameters/0/in: "path" against "query"`, `/parameters/0/name: "key" against "limit"`, `/parameters/0/required: true against absent`,
				`/parameters/0/schema/default: absent against 50`, `/parameters/0/schema/type: "string" against ["integer","null"]`,
				`/parameters/1/in: "query" against "path"`, `/parameters/1/name: "limit" against "key"`, `/parameters/1/required: absent against true`,
				`/parameters/1/schema/default: 50 against absent`, `/parameters/1/schema/type: ["integer","null"] against "string"`,
			}},
		{"a parameter's place", `"in":"query"`, `"in":"header"`, []string{`/parameters/1/in: "query" against "header"`}},
		{"a parameter that is no longer required", `"required":true,`, ``, []string{`/parameters/0/required: true against absent`}},
		{"a parameter's default", `,"default":50`, ``, []string{`/parameters/1/schema/default: 50 against absent`}},
		{"the order of a schema's types, which no client reads", `["integer","null"]`, `["null","integer"]`, nil},
		{"an answer's schema", `schemas/Note"`, `schemas/Notes"`, []string{
			`/responses/200/content/application~1json/schema/$ref: "#/components/schemas/Note" against "#/components/schemas/Notes"`}},
		{"a schema where there was none", `"text/event-stream":{}`, `"text/event-stream":{"schema":{}}`, []string{`/responses/200/content/text~1event-stream/schema: absent against {}`}},
		{"a media type", `,"text/event-stream":{}`, ``, []string{`/responses/200/content/text~1event-stream: {} against absent`}},
		{"an extension's list, though a member of it is named schema", `["a","b"]`, `["b","a"]`, []string{
			`/x-auth/0/schema: ["a","b"] against ["b","a"]`}},
	} {
		if strings.Count(operation, test.old) != 1 {
			t.Fatalf("the operation does not hold %s once", test.old)
		}
		if got := OperationDiff([]byte(operation), []byte(strings.Replace(operation, test.old, test.changed, 1))); !slices.Equal(got, test.want) {
			t.Errorf("a change of %s is named as\n%q\nwant\n%q", test.why, got, test.want)
		}
	}
}
