package tools

import "encoding/json"

func dispatchConfig() Declaration {
	return Declaration{
		Tool: "dispatch_config",
		Commands: []Command{
			{
				Path:     []string{"project", "update"},
				Operands: []Operand{{Name: "KEY", Binding: "project", Required: true}},
				Examples: []string{"dispatch project update DSP --default-assignee alice"},
			},
			{
				Path:     []string{"setting", "list"},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"list"`)},
				Examples: []string{"dispatch setting list --project DSP"},
			},
			{
				Path:     []string{"setting", "view"},
				Operands: []Operand{{Name: "SETTING", Binding: "setting", Required: true}},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"get"`)},
				Examples: []string{"dispatch setting view legion-daemon --project DSP"},
			},
			{
				Path: []string{"setting", "set"},
				Operands: []Operand{
					{Name: "SETTING", Binding: "setting", Required: true},
					{Name: "VALUE", Binding: "value", Required: true},
				},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"set"`)},
				Examples: []string{"dispatch setting set spec-sources/acme/widgets main --project DSP"},
			},
			{
				Path:     []string{"setting", "delete"},
				Operands: []Operand{{Name: "SETTING", Binding: "setting", Required: true}},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage(`"unset"`)},
				Examples: []string{"dispatch setting delete architecture-sources/acme/widgets --project DSP"},
			},
		},
		Going:  Going{Excluded: "dispatch_config changes project and deployment settings"},
		Policy: []string{"setting", "value"},
		Steps: []Step{
			{
				Name: "read-legion-daemon", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v2/projects/{key}/legion/daemon", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/projects/{key}", Document: Public}},
				Condition: "When listing a project's settings or viewing legion-daemon.",
			},
			{
				Name: "list-project", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v2/projects", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Condition: "Once for each page when listing a project's settings or viewing default-repository, gated-steps or proven-sessions.",
			},
			{
				Name: "list-project-default-assignee", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v2/projects", Document: Public, QueryKeys: []string{"include", "limit", "offset"}},
				Condition: "Once for each page when listing a project's settings or viewing default-assignee.",
			},
			{
				Name: "list-architecture-source", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v2/projects/{key}/architecture-sources", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/projects/{key}", Document: Public}},
				Condition: "Once for each page when listing a project's settings or viewing architecture-sources.",
			},
			{
				Name: "list-spec-source", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v1/projects/{key}/spec-sources", Document: Unlisted},
				Final:     []Route{{Method: "GET", Path: "/api/v2/projects/{key}/spec-sources", Document: Public, QueryKeys: []string{"limit", "offset"}}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/projects/{key}", Document: Public}},
				Condition: "Once for each page when listing a project's settings or viewing spec-sources.",
			},
			{
				Name: "read-new-issue", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v2/settings/new-issue", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/settings", Document: Public}},
				Condition: "When listing settings or viewing new-issue.",
			},
			{
				Writes: true, Keyless: true,
				Name: "set-legion-daemon", Role: Main,
				Route:     Route{Method: "PUT", Path: "/api/v2/projects/{key}/legion/daemon", Document: Public, BodyMembers: []string{"actor", "state_url"}},
				Final:     []Route{{Method: "PATCH", Path: "/api/v2/projects/{key}", Document: Public, BodyMembers: []string{"actor", "legion_daemon"}}},
				Condition: "When setting legion-daemon.",
			},
			{
				Writes: true, Keyless: true,
				Name: "delete-legion-daemon", Role: Main,
				Route:     Route{Method: "DELETE", Path: "/api/v2/projects/{key}/legion/daemon", Document: Public, BodyMembers: []string{"actor"}},
				Final:     []Route{{Method: "PATCH", Path: "/api/v2/projects/{key}", Document: Public, BodyMembers: []string{"actor", "legion_daemon"}}},
				Condition: "When deleting legion-daemon.",
			},
			{
				Name: "update-project", Role: Main, Writes: true,
				Route:     Route{Method: "PATCH", Path: "/api/v2/projects/{key}", Document: Public, QueryKeys: []string{"session"}, BodyMembers: []string{"actor", "default_assignee", "default_repository", "proven_sessions"}},
				Condition: "When the old config command sets default-assignee, default-repository or proven-sessions, or unsets either of the latter two. The new setting commands direct those calls to project update KEY.",
			},
			{
				Name: "set-architecture-source", Role: Main, Writes: true,
				Route:     Route{Method: "PUT", Path: "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}", Document: Public, BodyMembers: []string{"actor", "branch"}},
				Final:     []Route{{Method: "PUT", Path: "/api/v2/projects/{key}/sources/{owner}/{repo}", Document: Public, BodyMembers: []string{"actor", "architecture", "spec"}}},
				Condition: "When setting an architecture source's branch.",
			},
			{
				Name: "delete-architecture-source", Role: Main, Writes: true,
				Route:     Route{Method: "DELETE", Path: "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}", Document: Public, BodyMembers: []string{"actor"}},
				Final:     []Route{{Method: "DELETE", Path: "/api/v2/projects/{key}/sources/{owner}/{repo}", Document: Public, BodyMembers: []string{"actor"}}},
				Condition: "When deleting an architecture source.",
			},
			{
				Name: "set-spec-source", Role: Main, Writes: true,
				Route:     Route{Method: "PUT", Path: "/api/v2/projects/{key}/spec-sources/{owner}/{repo}", Document: Public, BodyMembers: []string{"actor", "branch"}},
				Final:     []Route{{Method: "PUT", Path: "/api/v2/projects/{key}/sources/{owner}/{repo}", Document: Public, BodyMembers: []string{"actor", "architecture", "spec"}}},
				Condition: "When setting a spec source's branch.",
			},
			{
				Name: "delete-spec-source", Role: Main, Writes: true,
				Route:     Route{Method: "DELETE", Path: "/api/v2/projects/{key}/spec-sources/{owner}/{repo}", Document: Public, QueryKeys: []string{"session"}},
				Final:     []Route{{Method: "DELETE", Path: "/api/v2/projects/{key}/sources/{owner}/{repo}", Document: Public, QueryKeys: []string{"session"}}},
				Condition: "When deleting a spec source.",
			},
			{
				Name: "set-new-issue", Role: Main, Writes: true,
				Route:     Route{Method: "PUT", Path: "/api/v2/settings/new-issue", Document: Public, BodyMembers: []string{"actor", "label", "session"}},
				Final:     []Route{{Method: "PATCH", Path: "/api/v2/settings", Document: Public, BodyMembers: []string{"actor", "new_issue"}}},
				Condition: "When setting new-issue.",
			},
			{
				Name: "delete-new-issue", Role: Main, Writes: true,
				Route:     Route{Method: "DELETE", Path: "/api/v2/settings/new-issue", Document: Public, BodyMembers: []string{"actor"}},
				Final:     []Route{{Method: "PATCH", Path: "/api/v2/settings", Document: Public, BodyMembers: []string{"actor", "new_issue"}}},
				Condition: "When deleting new-issue.",
			},
		},
		Right: RightSettings,
	}
}
