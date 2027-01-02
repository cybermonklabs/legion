package hookkit

import (
	"encoding/json"
	"testing"
)

func TestZodText(t *testing.T) {
	err := &ZodError{Issues: []Object{ZodTooSmallString(Path{"session_id"}, 1), ZodInvalidType(nil, "object", ZodReceived(json.RawMessage("null")))}}
	want := `[
  {
    "origin": "string",
    "code": "too_small",
    "minimum": 1,
    "inclusive": true,
    "path": [
      "session_id"
    ],
    "message": "Too small: expected string to have >=1 characters"
  },
  {
    "expected": "object",
    "code": "invalid_type",
    "path": [],
    "message": "Invalid input: expected object, received null"
  }
]`
	if got := err.Error(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	enum := (&ZodError{Issues: []Object{ZodInvalidValue(Path{"hook_event_name"}, []string{"SessionStart", "SubagentStart"})}}).Error()
	if enum != "[\n  {\n    \"code\": \"invalid_value\",\n    \"values\": [\n      \"SessionStart\",\n      \"SubagentStart\"\n    ],\n    \"path\": [\n      \"hook_event_name\"\n    ],\n    \"message\": \"Invalid option: expected one of \\\"SessionStart\\\"|\\\"SubagentStart\\\"\"\n  }\n]" {
		t.Errorf("enum: %s", enum)
	}
}

func TestJSONStringifyKeepsOrder(t *testing.T) {
	for input, want := range map[string]string{
		`{"b":1,"a":[1,{"z":null,"y":"<&>"}],"2":true,"1":false,"b":3}`: `{"1":false,"2":true,"b":3,"a":[1,{"z":null,"y":"<&>"}]}`,
		`1e21`: `1e+21`,
		`[]`:   `[]`,
		`{}`:   `{}`,
	} {
		if got := JSONStringify(json.RawMessage(input)); got != want {
			t.Errorf("JSONStringify(%s) = %s, want %s", input, got, want)
		}
	}
}
