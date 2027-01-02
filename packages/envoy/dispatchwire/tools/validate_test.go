package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

func valid() []Declaration {
	return []Declaration{
		{
			Tool: "dispatch_issue_update",
			Commands: []Command{{
				Path:     []string{"issue", "update"},
				Operands: []Operand{{Name: "KEY", Binding: "issue", Required: true}},
				Examples: []string{"dispatch issue update DSP-1 --status done --reason merged"},
			}},
			Policy: []string{"status"},
			Steps: []Step{
				{Name: "read-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public}},
				{
					Name: "update-issue", Role: Main, Writes: true, BuiltFrom: "read-issue", Condition: "a field is given",
					Route: Route{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"status"}},
				},
			},
			Guards: []Guard{{Step: "update-issue", Description: "refuse done on a closed issue", ServerTwin: "issueStateRun.plan"}},
			Right:  RightNone,
		},
		{
			Tool: "dispatch_comment",
			Commands: []Command{
				{Path: []string{"comment", "create"}, Examples: []string{"dispatch comment create --issue DSP-1 --body hi"}},
			},
			Going: Going{Excluded: "a reason"},
			Steps: []Step{{Name: "create-comment", Role: Main, Writes: true,
				Route: Route{Method: "POST", Path: "/api/v2/issues/{key}/comments", Document: Public}}},
			Right: RightNone,
		},
		{
			Tool: "dispatch_send_to_agent",
			Commands: []Command{{
				Path: []string{"comment", "create"}, Targets: []string{"--session"},
				Fixed:    map[string]json.RawMessage{"delivery": json.RawMessage(`"btw"`)},
				Examples: []string{"dispatch comment create --session S --delivery btw --body hi"},
			}},
			Steps: []Step{{Name: "create-post", Role: Main, Writes: true,
				Route: Route{Method: "POST", Path: "/api/internal/sessions/{id}/posts", Document: Internal}}},
			Right: RightPerson,
		},
	}
}

func TestValidateAcceptsAValidCatalogue(t *testing.T) {
	if errs := Validate(valid()); len(errs) != 0 {
		t.Fatalf("Validate refused a valid catalogue: %v", errs)
	}
}

func TestValidateNamesEachPlantedFault(t *testing.T) {
	cases := []struct {
		name  string
		plant func(c []Declaration) []Declaration
		want  string
	}{
		{"zero declarations", func([]Declaration) []Declaration { return nil }, "zero declarations"},
		{"tool with no name", func(c []Declaration) []Declaration { c[0].Tool = ""; return c }, "no tool name"},
		{"tool declared twice", func(c []Declaration) []Declaration { c[1].Tool = c[0].Tool; return c }, "declared twice"},
		{"declaration with no steps", func(c []Declaration) []Declaration { c[1].Steps = nil; return c }, "no steps"},
		{"step with no path", func(c []Declaration) []Declaration { c[0].Steps[0].Route.Path = ""; return c }, "no path"},
		{"step with no method", func(c []Declaration) []Declaration { c[0].Steps[0].Route.Method = ""; return c }, "no method"},
		{"step with an unknown document", func(c []Declaration) []Declaration { c[0].Steps[0].Route.Document = "/openapi"; return c }, "document"},
		{"route in the wrong document", func(c []Declaration) []Declaration { c[2].Steps[0].Route.Document = Public; return c }, "document"},
		{"unlisted route outside /api/v1", func(c []Declaration) []Declaration { c[0].Steps[0].Route.Document = Unlisted; return c }, "document"},
		{"POST step not marked as a write", func(c []Declaration) []Declaration { c[1].Steps[0].Writes = false; return c }, "a POST step is a write"},
		{"GET step marked as a write", func(c []Declaration) []Declaration { c[0].Steps[0].Writes = true; return c }, "a GET step is a write"},
		{"keyless read step", func(c []Declaration) []Declaration { c[0].Steps[0].Keyless = true; return c }, "keyless"},
		{"read step that asks for recipients", func(c []Declaration) []Declaration { c[0].Steps[0].Recipients = true; return c }, "asks for recipients"},
		{"second final route with no path", func(c []Declaration) []Declaration {
			c[0].Steps[0].Final = []Route{{Method: "GET", Path: "/api/v2/issues", Document: Public}, {Method: "GET", Document: Public}}
			return c
		}, "final route 2"},
		{"final list paged by offset", func(c []Declaration) []Declaration {
			c[0].Steps[0].Final = []Route{{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"limit", "offset"}}}
			return c
		}, `query key "offset"`},
		{"final list that sends next", func(c []Declaration) []Declaration {
			c[0].Steps[0].Final = []Route{{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"next"}}}
			return c
		}, `query key "next"`},
		{"command right that is unknown", func(c []Declaration) []Declaration { c[1].Commands[0].Right = "admin"; return c }, "command's right"},
		{"command right equal to the declaration's", func(c []Declaration) []Declaration { c[1].Commands[0].Right = c[1].Right; return c }, "command's right"},
		{"step with no name", func(c []Declaration) []Declaration { c[0].Steps[1].Name = ""; return c }, "no name"},
		{"step name twice", func(c []Declaration) []Declaration { c[0].Steps[1].Name = "read-issue"; return c }, "twice"},
		{"step with no role", func(c []Declaration) []Declaration { c[0].Steps[0].Role = ""; return c }, "role"},
		{"no main step", func(c []Declaration) []Declaration { c[0].Steps[1].Role = Support; return c }, "no main step"},
		{"built from a later or unknown step", func(c []Declaration) []Declaration { c[0].Steps[1].BuiltFrom = "nothing"; return c }, "built from"},
		{"guard with neither twin nor notice", func(c []Declaration) []Declaration { c[0].Guards[0].ServerTwin = ""; return c }, "neither a server twin nor a notice"},
		{"guard of no step", func(c []Declaration) []Declaration { c[0].Guards[0].Step = "delete-issue"; return c }, "guards no step"},
		{"command with no right", func(c []Declaration) []Declaration { c[1].Right = ""; return c }, "no right"},
		{"unknown right", func(c []Declaration) []Declaration { c[1].Right = "admin"; return c }, "right"},
		{"command with no path", func(c []Declaration) []Declaration { c[1].Commands[0].Path = nil; return c }, "no path"},
		{"path of four words", func(c []Declaration) []Declaration {
			c[1].Commands[0].Path = []string{"a", "comment", "thread", "create"}
			c[1].Commands[0].Examples = []string{"dispatch a comment thread create"}
			return c
		}, "more than three words"},
		{"path claimed twice with no target", func(c []Declaration) []Declaration { c[2].Commands[0].Targets = nil; return c }, "claimed by"},
		{"overlapping target flags", func(c []Declaration) []Declaration {
			c[1].Commands[0].Targets = []string{"--session", "--issue"}
			return c
		}, "target --session"},
		{"operand with no binding", func(c []Declaration) []Declaration { c[0].Commands[0].Operands[0].Binding = ""; return c }, "binding"},
		{"argument bound twice", func(c []Declaration) []Declaration {
			c[0].Commands[0].Operands = append(c[0].Commands[0].Operands, Operand{Name: "OTHER", Binding: "issue"})
			c[0].Commands[0].Examples = []string{"dispatch issue update DSP-1 DSP-2"}
			return c
		}, "bound twice"},
		{"fixed argument also bound", func(c []Declaration) []Declaration {
			c[0].Commands[0].Fixed = map[string]json.RawMessage{"issue": json.RawMessage(`"DSP-1"`)}
			return c
		}, "bound twice"},
		{"command with no example", func(c []Declaration) []Declaration { c[1].Commands[0].Examples = nil; return c }, "no example"},
		{"example of another path", func(c []Declaration) []Declaration {
			c[1].Commands[0].Examples = []string{"dispatch issue update DSP-1"}
			return c
		}, "does not start with"},
		{"example claimed twice", func(c []Declaration) []Declaration {
			c[2].Commands[0].Examples = c[1].Commands[0].Examples
			return c
		}, "example"},
		{"example of a shared path without its target", func(c []Declaration) []Declaration {
			c[2].Commands[0].Examples = []string{"dispatch comment create --body hi --delivery btw"}
			return c
		}, "names none of its targets"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := Validate(tc.plant(valid()))
			if len(errs) == 0 {
				t.Fatalf("Validate accepted the planted fault %q", tc.name)
			}
			var text []string
			for _, err := range errs {
				text = append(text, err.Error())
			}
			if joined := strings.Join(text, "\n"); !strings.Contains(joined, tc.want) {
				t.Fatalf("Validate refused %q without naming %q:\n%s", tc.name, tc.want, joined)
			}
		})
	}
}
