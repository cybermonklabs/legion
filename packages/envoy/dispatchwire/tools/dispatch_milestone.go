package tools

import "encoding/json"

func dispatchMilestone() Declaration {
	return Declaration{
		Tool: "dispatch_milestone",
		Commands: []Command{
			{
				Path:     []string{"milestone", "list"},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"list"`)},
				Examples: []string{"dispatch milestone list --issue DSP-42"},
			},
			{
				Path:     []string{"milestone", "set"},
				Operands: []Operand{{Name: "ID", Binding: "id", Required: true}},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"set"`)},
				Examples: []string{"dispatch milestone set first-eval --issue DSP-42 --name 'First evaluation available'"},
			},
			{
				Path:     []string{"milestone", "close"},
				Operands: []Operand{{Name: "ID", Binding: "id", Required: true}},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"done"`)},
				Examples: []string{"dispatch milestone close first-eval --issue DSP-42"},
			},
			{
				Path:     []string{"milestone", "reopen"},
				Operands: []Operand{{Name: "ID", Binding: "id", Required: true}},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"reopen"`)},
				Examples: []string{"dispatch milestone reopen first-eval --issue DSP-42"},
			},
			{
				Path:     []string{"milestone", "update"},
				Operands: []Operand{{Name: "ID", Binding: "id", Required: true}},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"due"`)},
				Examples: []string{"dispatch milestone update first-eval --issue DSP-42 --due-date 2030-04-05"},
			},
			{
				Path:     []string{"milestone", "delete"},
				Operands: []Operand{{Name: "ID", Binding: "id", Required: true}},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"remove"`)},
				Examples: []string{"dispatch milestone delete first-eval --issue DSP-42"},
			},
		},
		Policy: []string{"action", "due_date"},
		Steps: []Step{
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "When the issue is named by an external reference.",
			},
			{
				Name: "list-milestone", Role: Main, BuiltFrom: "resolve-issue",
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"include", "exclude"}},
				Condition: "When listing the milestones of an issue.",
			},
			{
				Name: "update-milestone", Role: Main, Writes: true, Recipients: true, BuiltFrom: "resolve-issue",
				Route:     Route{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"actor", "milestones"}},
				Condition: "When setting, closing, reopening, updating the due date or deleting a milestone. A deletion sends null for the milestone ID.",
			},
		},
		Right: RightNone,
	}
}
