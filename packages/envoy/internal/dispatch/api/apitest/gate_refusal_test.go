//go:build testhooks

package apitest

import (
	"encoding/json"
	"strings"
	"testing"
)

// The bodies that refusalOf must read as json.Unmarshal into RefusalAnswer reads them: the members
// it matches without regard to case or escapes, the members it must not see (nested, in a string),
// the values it must skip whole (strings with escapes and brackets, containers, scalars), and
// bodies that are no JSON object or no JSON at all.
var refusalBodies = []string{
	`{"code":"READ_ONLY_TOKEN","error":"this token reads only"}`,
	"  \t\r\n{\"error\":\"only the message\",\"other\":1}",
	`{"CODE":"UPPER"}`,
	`{"Error":"Capital"}`,
	`{"c\u006fde":"ESCAPED"}`,
	`{"\u0063ODE":"ESCAPED_UPPER"}`,
	`{"a":{"code":"NESTED"}}`,
	`{"a":"\"code\":\"IN_A_STRING\"","b":[{"code":"IN_AN_ARRAY"}]}`,
	`{"a":"x\\","code":"AFTER_AN_ESCAPED_BACKSLASH"}`,
	`{"a":"x\\\"","code":"AFTER_AN_ESCAPED_QUOTE"}`,
	`{"a":"x\\\\\"y","code":"AFTER_THREE_BACKSLASHES"}`,
	`{"code":5,"error":"A_NUMBER_CODE"}`,
	`{"code":"TRUNCATED"`,
	`{"a":1} trailing`,
	`{"a":1}{"code":"SECOND_OBJECT"}`,
	`{"a":[1,2,{"b":"}]"}],"code":"AFTER_BRACKETS_IN_A_STRING"}`,
	`{"a":[[[]],{}],"b":{"c":[{"d":{}}]},"error":"AFTER_DEEP_CONTAINERS"}`,
	`[{"code":"IN_A_TOP_LEVEL_ARRAY"}]`,
	`"code"`,
	`null`,
	``,
	`   `,
	`{}`,
	`{ }`,
	`{"code":null}`,
	`{"a":-1.5e3,"b":true,"c":null,"d":false,"code":"AFTER_SCALARS"}`,
	`{"code":"FIRST","code":"LAST"}`,
	"{ \"a\" : [ 1 , { \"b\" : \"c\" } ] ,\n\t\"error\" : \"SPACED\" }",
	`{"\x":1,"code":"AFTER_A_BAD_ESCAPE"}`,
	`{"ćode":"NOT_CODE"}`,
	`{"codes":"NOT_CODE","errors":"NOT_ERROR"}`,
	`{"a":1,}`,
	`{"a" 1,"code":"NO_COLON"}`,
	`{"a":1 "code":"NO_COMMA"}`,
	`{"a":[1,2,"code":"UNBALANCED"}`,
	`{"a":"unterminated`,
	`{"a":tru,"code":"BAD_LITERAL"}`,
	`{a:1,"code":"BARE_NAME"}`,
}

func TestRefusalOfReadsEachBodyAsUnmarshalDoes(t *testing.T) {
	t.Parallel()
	for _, body := range append(largeBodies(), refusalBodies...) {
		var want RefusalAnswer
		_ = json.Unmarshal([]byte(body), &want)
		if got := refusalOf([]byte(body)); got != want {
			t.Errorf("refusalOf(%.120q) = %+v, want %+v, as json.Unmarshal reads it", body, got, want)
		}
	}
}

// A large object that names no refusal member is read without decoding it, the cut this reader
// exists for; one that names one at its end is still read whole.
func TestRefusalOfSkipsALargeObjectThatNamesNoRefusalMember(t *testing.T) {
	t.Parallel()
	large := largeBodies()
	if names, read := namesRefusalMember([]byte(large[0])); !read || names {
		t.Errorf("namesRefusalMember of a %d-byte object with no code or error member = (names %v, read %v), want (false, true)", len(large[0]), names, read)
	}
	if names, read := namesRefusalMember([]byte(large[1])); !read || !names {
		t.Errorf("namesRefusalMember of a %d-byte object whose last member is code = (names %v, read %v), want (true, true)", len(large[1]), names, read)
	}
}

// largeBodies is a document shaped as an OpenAPI one (deep objects and arrays, strings that
// hold brackets, quotes and backslashes), without and with a top-level code member after it.
func largeBodies() []string {
	var paths strings.Builder
	paths.WriteString(`{"openapi":"3.1.0","paths":{`)
	for index := range 2000 {
		if index > 0 {
			paths.WriteString(",")
		}
		paths.WriteString(`"/api/v2/things/{id}/` + strings.Repeat("x", index%7) + `":{"get":{"description":"a } and a ] and \"code\": \\ here","parameters":[{"name":"code","in":"query","schema":{"type":"string","enum":["a","b"]}}],"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Thing"}}}},"x-refusal-codes":[{"code":"NOT_FOUND","status":404}]}}}`)
	}
	paths.WriteString(`},"components":{"schemas":{"Thing":{"type":"object","properties":{"code":{"type":"string"},"error":{"type":"string"}}}}}`)
	document := paths.String()
	return []string{document + `}`, document + `,"code":"AT_THE_END"}`}
}
