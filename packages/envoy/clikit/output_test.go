package clikit_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

func TestOutputWrite(t *testing.T) {
	object := []byte("{\"id\": \"a\",  \"name\": \"Ann\", \"owner\": {\"session\": \"s/1\"}, \"n\": 1.50}\n")
	list := []byte(`[{"id":"a","name":"Ann"},{"id":"b","name":null}]`)
	envelope := []byte(`{"items":[{"id":"a","name":"Ann"},{"id":"b"}],"total":2}`)
	for _, tc := range []struct {
		name string
		out  clikit.Output
		kind clikit.Kind
		body []byte
		want string
	}{
		{"json passes bytes through", clikit.Output{JSON: true}, clikit.Resource, object, string(object)},
		{"json list passes bytes through", clikit.Output{JSON: true}, clikit.List, list, string(list)},
		{"text is the command's own", clikit.Output{}, clikit.Resource, object, "text form\n"},
		{"one field in text is the bare value", clikit.Output{Fields: "name"}, clikit.Resource, object, "Ann\n"},
		{"several fields in text are named", clikit.Output{Fields: "id,name"}, clikit.Resource, object, "id: a\nname: Ann\n"},
		{"a number keeps its form", clikit.Output{Fields: "n"}, clikit.Resource, object, "1.50\n"},
		{"a pointer reads a nested member", clikit.Output{Fields: "/owner/session"}, clikit.Resource, object, "s/1\n"},
		{"fields in JSON project the object", clikit.Output{JSON: true, Fields: "id,/owner/session"}, clikit.Resource, object, `{"/owner/session":"s/1","id":"a"}` + "\n"},
		{"fields apply to each item of a list", clikit.Output{JSON: true, Fields: "id"}, clikit.List, list, `[{"id":"a"},{"id":"b"}]` + "\n"},
		{"a missing value is null", clikit.Output{JSON: true, Fields: "name"}, clikit.List, list, `[{"name":"Ann"},{"name":null}]` + "\n"},
		{"an envelope keeps its other members", clikit.Output{JSON: true, Fields: "id"}, clikit.List, envelope, `{"items":[{"id":"a"},{"id":"b"}],"total":2}` + "\n"},
		{"list text prints each item", clikit.Output{Fields: "id"}, clikit.List, list, "a\nb\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got strings.Builder
			if err := tc.out.Write(&got, tc.kind, tc.body, "text form\n"); err != nil {
				t.Fatal(err)
			}
			if got.String() != tc.want {
				t.Fatalf("Write = %q, want %q", got.String(), tc.want)
			}
		})
	}
}

func TestValidateFields(t *testing.T) {
	schema := []string{"id", "name", "/owner/session", "a/b", "tags", "/tags/-", "/owners/-/session"}
	for _, selection := range []string{"", "id", "id,name", "/id", "/owner/session", "/a~1b", "/tags", "/tags/0", "/tags/12", "/owners/3/session", "id,/tags/0,/owners/0/session"} {
		if err := clikit.ValidateFields(selection, schema); err != nil {
			t.Errorf("ValidateFields(%q) = %v", selection, err)
		}
	}
	for _, selection := range []string{"absent", "id,absent", "/owner", "/owner/other", "/id/extra", "/a~2b", "ID", "/tags/-", "/tags/01", "/tags/-1", "/tags/x", "/tags/0/x", "/owners", "/owners/0", "/owners/0/other", "/owners/-/session", "tags/0", "/name/0"} {
		err := clikit.ValidateFields(selection, schema)
		var refusal *clikit.CommandError
		if !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage || !strings.Contains(refusal.Problem.Problems[0], "Available fields: id, name, /owner/session, a/b, tags, /tags/-, /owners/-/session") {
			t.Errorf("ValidateFields(%q) = %v, want a usage refusal listing the schema", selection, err)
		}
	}
}
