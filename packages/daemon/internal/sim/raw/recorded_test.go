package raw

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/recon"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

type rulesReading struct {
	ReadAt        time.Time
	RepositoryID  int64
	DefaultBranch string
	Sets          []recon.Ruleset
	Contexts      map[string][]string
	Unread        map[string]string
}

type grantsReading struct {
	ReadAt time.Time
	Input  recon.PermissionInput
	Unread map[string]string
}

func capturedRecordedRows(t *testing.T) map[string]capturedRow {
	t.Helper()
	moment := func(clock string) time.Time { return at(t, "2001-03-05T"+clock+"Z") }
	readRules := func(body []byte) (any, error) {
		facts, err := ParseRules(body)
		return rulesReading{facts.ReadAt, facts.RepositoryID, facts.DefaultBranch, facts.Sets, facts.Contexts, facts.Unread}, err
	}
	readGrants := func(body []byte) (any, error) {
		facts, err := ParseGrants(body)
		return grantsReading{facts.ReadAt, facts.Input, facts.Unread}, err
	}
	return map[string]capturedRow{
		"pull-facts.json": {
			read: func(body []byte) (any, error) { return ParsePullFacts(body) },
			want: RawPullFacts{
				IsDraft: new(false), HeadRefName: new("legion/ACME-1"), BaseRefName: new("release"), CreatedAt: moment("10:00:00"), Stack: json.RawMessage(`null`), Complete: new(true),
				TimelineItems: &PullFactTimeline{Nodes: []PullFactEvent{
					{Type: "ConvertToDraftEvent", CreatedAt: moment("10:10:00")},
					{Type: "ReadyForReviewEvent", CreatedAt: moment("10:15:00")},
					{Type: "HeadRefForcePushedEvent", CreatedAt: moment("10:20:00"), BeforeCommit: &FactCommit{OID: recordedA}, AfterCommit: &FactCommit{OID: recordedB}},
					{Type: "BaseRefChangedEvent", CreatedAt: moment("10:25:00"), PreviousRefName: "main", CurrentRefName: "release"},
					{Type: "AddedToStackEvent", CreatedAt: moment("10:30:00"), StackID: "S_7", StackNumber: 7},
					{Type: "RemovedFromStackEvent", CreatedAt: moment("10:40:00"), StackID: "S_7", StackNumber: 7},
				}, PageInfo: &FactPageInfo{HasNextPage: new(false), EndCursor: "cursor-final"}, TotalCount: 283},
				Stacks: []StackRead{{Number: 7, BaseRefName: "main"}},
			},
		},
		"check-runs.json": {
			read: func(body []byte) (any, error) { return ParseCheckRuns(body) },
			want: []window.HeadCheckRun{
				{Head: recordedA, ID: 301, Name: "ci/test", AppID: 7, AppSlug: "legion-reviewer", Status: "completed", Conclusion: "skipped", Started: moment("10:00:08"), Completed: moment("10:00:00")},
				{Head: recordedA, ID: 302, Name: "ci/queued", AppID: 8, AppSlug: "ci", Status: "queued"},
			},
		},
		"statuses.json": {
			read: func(body []byte) (any, error) { return ParseStatuses(body) },
			want: []window.HeadStatus{{Context: "ci/status", State: "success", At: moment("10:00:00")}},
		},
		"statuses-empty.json": {
			read: func(body []byte) (any, error) { return ParseStatuses(body) },
			want: []window.HeadStatus{},
		},
		"rules.json": {
			read: readRules,
			want: rulesReading{
				ReadAt: moment("13:00:00"), RepositoryID: 1, DefaultBranch: "main",
				Sets: []recon.Ruleset{{ID: 1, Name: "branch checks", SourceType: "Repository", Enforcement: "active",
					Conditions: []recon.Condition{{Target: "ref_name", Parameters: json.RawMessage(`{"include":["~DEFAULT_BRANCH"],"exclude":[]}`)}},
					Rules:      []recon.Rule{{Type: "required_status_checks", Parameters: json.RawMessage(`{"required_status_checks":[{"context":"ci/test","integration_id":7}]}`)}},
				}},
				Contexts: map[string][]string{"main": {"classic", "classic/app"}, "release": nil},
				Unread:   map[string]string{"topic": "403 Resource not accessible by integration"},
			},
		},
		"grants.json": {
			read: readGrants,
			want: grantsReading{ReadAt: moment("13:00:00"), Input: recon.PermissionInput{
				Direct:         []recon.Collaborator{{Login: "alice", Role: "write"}},
				Teams:          []recon.Team{{Slug: "reviewers", Permission: "push"}, {Slug: "child", Parent: "reviewers", Members: []string{"bob"}}},
				BasePermission: "read", Members: []recon.OrgMember{{Login: "alice", Role: "admin"}, {Login: "bob", Role: "member"}},
				Installations: []recon.Installation{{ID: 7, Slug: "legion-reviewer", Selection: "selected", Permissions: map[string]string{"contents": "write"}}},
			}, Unread: map[string]string{}},
		},
		"grants-refused.json": {
			read: readGrants,
			want: grantsReading{ReadAt: moment("13:00:00"), Input: recon.PermissionInput{BasePermission: "read"}, Unread: map[string]string{"installations": "403 Resource not accessible by integration"}},
		},
		"audit.json": {
			read: func(body []byte) (any, error) { return recon.ParseAuditEntry(body) },
			want: recon.AuditEntry{At: moment("11:00:00"), Action: "repo.update_member", Fields: map[string]json.RawMessage{
				"repo": json.RawMessage(`"acme/repo-1"`), "user": json.RawMessage(`"alice"`),
				"old_repo_permission": json.RawMessage(`"read"`), "new_repo_permission": json.RawMessage(`"write"`),
				"old_permissions": json.RawMessage(`"{\"admin\":false,\"maintain\":false,\"push\":false,\"triage\":false,\"pull\":true}"`),
			}},
		},
	}
}

// Plausible missing fields are errors or named unread pieces, never zero-valued
// facts. The skipped-run clock and empty-status boundary are in captured rows.
func TestRecordedParsersRefuseMalformedOrMissingFacts(t *testing.T) {
	t.Parallel()
	pull := string(capturedFile(t, "recorded/pull-facts.json"))
	checks := string(capturedFile(t, "recorded/check-runs.json"))
	for _, row := range []struct {
		name, body, why string
		parse           func([]byte) (any, error)
	}{
		{"draft omitted", strings.Replace(pull, `"isDraft":false,`, "", 1), "lack", func(b []byte) (any, error) { return ParsePullFacts(b) }},
		{"paging omitted", strings.Replace(pull, `"hasNextPage":false,`, "", 1), "pageInfo", func(b []byte) (any, error) { return ParsePullFacts(b) }},
		{"out of order nodes", strings.Replace(pull, "10:15:00", "10:09:00", 1), "time order", func(b []byte) (any, error) { return ParsePullFacts(b) }},
		{"node time absent", strings.Replace(pull, `"createdAt":"2001-03-05T10:10:00Z"`, `"createdAt":null`, 1), "zero time", func(b []byte) (any, error) { return ParsePullFacts(b) }},
		{"unknown node", strings.Replace(pull, "ReadyForReviewEvent", "FutureDraftEvent", 1), "unknown type", func(b []byte) (any, error) { return ParsePullFacts(b) }},
		{"trailing pull value", pull + `{}`, "trailing", func(b []byte) (any, error) { return ParsePullFacts(b) }},
		{"short force commit", strings.Replace(pull, recordedB, "short", 1), "whole", func(b []byte) (any, error) { return ParsePullFacts(b) }},
		{"unknown wrapper", strings.Replace(pull, `"complete":true`, `"complete":true,"unknown":true`, 1), "unknown", func(b []byte) (any, error) { return ParsePullFacts(b) }},
		{"check app absent", strings.Replace(checks, `"app":{"id":7,"slug":"legion-reviewer","name":"reviewer"},`, "", 1), "app", func(b []byte) (any, error) { return ParseCheckRuns(b) }},
		{"check completion absent", strings.Replace(checks, `"completed_at":"2001-03-05T10:00:00Z"`, `"completed_at":null`, 1), "completion", func(b []byte) (any, error) { return ParseCheckRuns(b) }},
		{"check array absent", `{"total_count":0}`, "check_runs", func(b []byte) (any, error) { return ParseCheckRuns(b) }},
		{"status null", `null`, "array", func(b []byte) (any, error) { return ParseStatuses(b) }},
		{"status time absent", `[{"context":"ci","state":"success"}]`, "created_at", func(b []byte) (any, error) { return ParseStatuses(b) }},
		{"rules without snapshot time", `{"repositoryId":1,"defaultBranch":"main","rulesets":[]}`, "readAt", func(b []byte) (any, error) { return ParseRules(b) }},
		{"rules listing instead of full set", `{"readAt":"2001-03-05T13:00:00Z","repositoryId":1,"defaultBranch":"main","rulesets":[{}]}`, "full REST", func(b []byte) (any, error) { return ParseRules(b) }},
		{"protection without contexts", `{"readAt":"2001-03-05T13:00:00Z","repositoryId":1,"defaultBranch":"main","rulesets":[],"classic":{"main":{"protection":{"required_status_checks":{}}}}}`, "contexts", func(b []byte) (any, error) { return ParseRules(b) }},
		{"grants without read time", `{}`, "readAt", func(b []byte) (any, error) { return ParseGrants(b) }},
		{"grants malformed collaborator", `{"readAt":"2001-03-05T13:00:00Z","collaborators":[{}]}`, "login", func(b []byte) (any, error) { return ParseGrants(b) }},
		{"grants malformed member", `{"readAt":"2001-03-05T13:00:00Z","teams":[{"slug":"reviewers","parent":null,"members":[{}]}]}`, "login", func(b []byte) (any, error) { return ParseGrants(b) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := row.parse([]byte(row.body))
			if err == nil || !strings.Contains(err.Error(), row.why) {
				t.Fatalf("parse = %v; want %s", err, row.why)
			}
		})
	}
}

func TestMissingGrantPiecesStayNamed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		body string
		keys []string
	}{
		{`{"readAt":"2001-03-05T13:00:00Z"}`, []string{"collaborators", "teams", "organization", "members:admin", "members:member", "installations"}},
		{`{"readAt":"2001-03-05T13:00:00Z","teams":[{"slug":"reviewers","permission":"push"}],"refusals":{"team:reviewers:parent":"parent refused"}}`, []string{"team:reviewers:parent", "team:reviewers:members"}},
	} {
		facts, err := ParseGrants([]byte(row.body))
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range row.keys {
			if facts.Unread[key] == "" {
				t.Errorf("missing %s is not named: %+v", key, facts.Unread)
			}
		}
		if strings.Contains(row.body, "parent refused") && facts.Unread["team:reviewers:parent"] != "parent refused" {
			t.Error("parent refusal was replaced by a generic missing reason")
		}
	}
}

// A complete read with no transitions uses the present snapshot. With a first
// removal, initial membership is that stack, whose readable trunk is retained.
func TestPullFactInitialStatesAndRepeatedForcePushes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, nodes, stack string
		draft              bool
		number             int
		trunk              string
	}{
		{"no events current ready", `[]`, `null`, false, 0, ""},
		{"no events current draft and stack", `[]`, `{"number":7,"baseRefName":"main"}`, true, 7, "main"},
		{"first removal", `[{"__typename":"RemovedFromStackEvent","createdAt":"2001-03-05T10:30:00Z","stackNumber":7,"stackId":"S_7"}]`, `null`, false, 7, "main"},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := `{"isDraft":` + map[bool]string{true: "true", false: "false"}[row.draft] + `,"headRefName":"topic","baseRefName":"main","createdAt":"2001-03-05T10:00:00Z","stack":` + row.stack + `,"timelineItems":{"nodes":` + row.nodes + `,"pageInfo":{"hasNextPage":false,"endCursor":"last"},"totalCount":125},"complete":true,"stacks":[{"number":7,"baseRefName":"main"}]}`
			facts, err := ParsePullFacts([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			pull, repo := &window.PullRequest{Number: 10}, &window.Repository{}
			buildPullFacts(pull, facts, repo, at(t, "2001-03-05T12:00:00Z"))
			if len(pull.Drafts) != 1 || pull.Drafts[0].Draft != row.draft || len(pull.Bases) != 1 || pull.Bases[0].Name != "main" || pull.Stacks[0].Number != row.number || pull.Stacks[0].Trunk != row.trunk {
				t.Errorf("snapshot reconstruction = %+v", pull)
			}
		})
	}
	pull := &window.PullRequest{Number: 10, Created: at(t, "2001-03-05T10:00:00Z"), Heads: []window.PRHead{{SHA: recordedA, At: at(t, "2001-03-05T10:00:00Z"), From: GitHeadCommit, PathSet: 3}}}
	buildForcePushes(pull, []PullFactEvent{
		{Type: "HeadRefForcePushedEvent", CreatedAt: at(t, "2001-03-05T10:20:00Z"), BeforeCommit: &FactCommit{OID: recordedA}, AfterCommit: &FactCommit{OID: recordedB}},
		{Type: "HeadRefForcePushedEvent", CreatedAt: at(t, "2001-03-05T10:30:00Z"), BeforeCommit: &FactCommit{OID: recordedB}, AfterCommit: &FactCommit{OID: recordedA}},
	})
	if len(pull.Heads) != 3 || pull.Heads[2].SHA != recordedA || pull.Heads[2].Before != recordedB || pull.Heads[2].PathSet != 3 || !reflect.DeepEqual([]string{pull.HeadAt(at(t, "2001-03-05T10:00:00Z")), pull.HeadAt(at(t, "2001-03-05T10:20:00Z")), pull.HeadAt(at(t, "2001-03-05T10:30:00Z"))}, []string{recordedA, recordedB, recordedA}) {
		t.Errorf("repeated head course=%+v", pull.Heads)
	}
}
