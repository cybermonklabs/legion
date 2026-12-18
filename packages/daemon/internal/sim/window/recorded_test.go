package window

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Each lookup keeps its boundary: a state changes at its event, an unread or
// permission span ends just before To, and recorded coverage includes its end.
func TestRecordedFactLookupsRespectTheirBoundaries(t *testing.T) {
	t.Parallel()
	start := at(t, "2001-03-05T10:00:00Z")
	change, end := start.Add(time.Hour), start.Add(2*time.Hour)
	pull := PullRequest{
		Drafts: []DraftAt{{At: start, Draft: true}, {At: change}},
		Bases:  []BaseAt{{At: start, Name: "main"}, {At: change, Name: "release"}},
		Stacks: []StackAt{{At: start, Number: 7, Trunk: "main"}, {At: change}},
	}
	for _, row := range []struct {
		name         string
		at           time.Time
		known, draft bool
		base         string
		stack        int
	}{
		{"before", start.Add(-time.Nanosecond), false, false, "", 0},
		{"start", start, true, true, "main", 7},
		{"before change", change.Add(-time.Nanosecond), true, true, "main", 7},
		{"change", change, true, false, "release", 0},
		{"after", end, true, false, "release", 0},
		{"earlier after later lookup", start, true, true, "main", 7},
	} {
		t.Run(row.name, func(t *testing.T) {
			if draft, known := pull.DraftAt(row.at); draft != row.draft || known != row.known {
				t.Errorf("DraftAt = %v, %v; want %v, %v", draft, known, row.draft, row.known)
			}
			if base, known := pull.BaseNameAt(row.at); base != row.base || known != row.known {
				t.Errorf("BaseNameAt = %q, %v; want %q, %v", base, known, row.base, row.known)
			}
			if stack, known := pull.StackAt(row.at); stack.Number != row.stack || known != row.known || (row.stack == 7 && stack.Trunk != "main") {
				t.Errorf("StackAt = %+v, %v; want number %d, known %v", stack, known, row.stack, row.known)
			}
		})
	}
	repo := &Repository{
		RecordedFacts:  []RecordedFact{{Kind: "checks", From: start, To: end}},
		UnreadSpans:    []UnreadSpan{{Kind: "checks", Subject: "#10", From: change, To: end, Why: "refused"}, {Kind: "stack", Why: "not read"}},
		RequiredChecks: []RequiredChecksAt{{Branch: "main", From: start, Contexts: []string{"ci/old"}, Read: true}, {Branch: "release", From: start, Read: true}, {Branch: "main", From: change}},
		Permissions:    []PermissionSpan{{Login: "alice", From: start, To: change, Level: "read"}, {Login: "alice", From: change, To: end, Level: "write"}},
	}
	for _, row := range []struct {
		name                                         string
		at                                           time.Time
		recorded, unread, checksRead, permissionRead bool
		level                                        string
	}{
		{"before", start.Add(-time.Nanosecond), false, false, false, false, ""},
		{"start", start, true, false, true, true, "read"},
		{"change", change, true, true, false, true, "write"},
		{"end", end, true, false, false, false, ""},
		{"past end", end.Add(time.Nanosecond), false, false, false, false, ""},
	} {
		t.Run("repository "+row.name, func(t *testing.T) {
			if got := repo.RecordedAt("checks", row.at); got != row.recorded {
				t.Errorf("RecordedAt = %v, want %v", got, row.recorded)
			}
			if got := repo.UnreadAt("checks", "#10", row.at); got != row.unread {
				t.Errorf("UnreadAt = %v, want %v", got, row.unread)
			}
			if contexts, read := repo.RequiredContextsAt("main", row.at); read != row.checksRead || (read && !reflect.DeepEqual(contexts, []string{"ci/old"})) {
				t.Errorf("RequiredContextsAt = %v, %v", contexts, read)
			}
			if level, read := repo.PermissionAt("alice", row.at); level != row.level || read != row.permissionRead {
				t.Errorf("PermissionAt = %q, %v; want %q, %v", level, read, row.level, row.permissionRead)
			}
		})
	}
	for _, row := range []struct {
		kind, subject string
		want          bool
	}{
		{"checks", "#10", true}, {"checks", "#20", false}, {"statuses", "#10", false}, {"stack", "#20", true},
	} {
		if got := repo.UnreadAt(row.kind, row.subject, change); got != row.want {
			t.Errorf("UnreadAt(%s,%s) = %v", row.kind, row.subject, got)
		}
	}
	for _, row := range []struct {
		branch string
		read   bool
	}{{"release", true}, {"unread", false}} {
		if contexts, read := repo.RequiredContextsAt(row.branch, change); read != row.read || len(contexts) != 0 {
			t.Errorf("%s contexts = %v, %v", row.branch, contexts, read)
		}
	}
	if _, read := repo.PermissionAt("bob", change); read {
		t.Error("an absent reviewer became a known none")
	}
	var absent *Repository
	if absent.RecordedAt("checks", start) || absent.UnreadAt("checks", "#10", start) {
		t.Error("nil repository supplied coverage")
	}
	if _, read := absent.RequiredContextsAt("main", start); read {
		t.Error("nil repository supplied contexts")
	}
	if _, read := absent.PermissionAt("alice", start); read {
		t.Error("nil repository supplied permission")
	}
}

// A result is unavailable before its own timestamp, including when a skipped
// run has a later Started than Completed. A lookup never rewrites the window.
func TestHeadResultsAppearAtTheirOwnTimes(t *testing.T) {
	t.Parallel()
	start := at(t, "2001-03-05T10:00:00Z")
	finish := start.Add(time.Minute)
	pull := PullRequest{
		CheckRuns: []HeadCheckRun{
			{Head: "a", ID: 1, Name: "ci", AppID: 7, Status: "completed", Conclusion: "success", Started: start, Completed: finish},
			{Head: "a", ID: 2, Name: "skip", AppID: 7, Status: "completed", Conclusion: "skipped", Started: finish.Add(time.Second), Completed: finish},
			{Head: "b", ID: 3, Name: "other", AppID: 7, Status: "completed", Completed: start},
			{Head: "a", ID: 4, Name: "queued", AppID: 7, Status: "queued"},
		},
		Statuses: []HeadStatus{{Head: "a", Context: "ci/status", State: "success", At: finish}, {Head: "b", Context: "other", State: "failure", At: start}},
	}
	for _, row := range []struct {
		name           string
		at             time.Time
		runs, statuses int
		completed      bool
	}{
		{"before", start.Add(-time.Nanosecond), 0, 0, false},
		{"started", start, 1, 0, false},
		{"before completion", finish.Add(-time.Nanosecond), 1, 0, false},
		{"completed", finish, 2, 1, true},
		{"after", finish.Add(time.Hour), 2, 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			runs, statuses := pull.CheckRunsAt("a", row.at), pull.StatusesAt("a", row.at)
			if len(runs) != row.runs || len(statuses) != row.statuses {
				t.Fatalf("runs=%+v statuses=%+v; want counts %d/%d", runs, statuses, row.runs, row.statuses)
			}
			if len(runs) > 0 && !row.completed && (runs[0].Conclusion != "" || runs[0].Status != "in_progress" || !runs[0].Completed.IsZero()) {
				t.Errorf("future result leaked: %+v", runs[0])
			}
			if row.completed && (runs[0].Conclusion != "success" || runs[1].Conclusion != "skipped") {
				t.Errorf("completed results lost: %+v", runs)
			}
			if row.at.Equal(finish) && !runs[1].Started.IsZero() {
				t.Errorf("future start leaked: %+v", runs[1])
			}
		})
	}
	if pull.CheckRuns[0].Conclusion != "success" || !pull.CheckRuns[1].Started.Equal(finish.Add(time.Second)) {
		t.Error("lookup changed the recorded runs")
	}
}

// Read rejects courses whose ordering or endpoints would make the pure lookups
// answer a future or nonexistent state. Reversed check-run clocks remain valid.
func TestReadRefusesMalformedRecordedCourses(t *testing.T) {
	t.Parallel()
	stamp := `"2001-03-05T10:00:00Z"`
	later := `"2001-03-05T11:00:00Z"`
	for _, row := range []struct{ name, member, why string }{
		{"recorded zero", `"recordedFacts":[{"kind":"draft","from":"0001-01-01T00:00:00Z","to":` + later + `}]`, "recordedFacts"},
		{"recorded reversed", `"recordedFacts":[{"kind":"draft","from":` + later + `,"to":` + stamp + `}]`, "recordedFacts"},
		{"unread reversed", `"unreadSpans":[{"kind":"stack","why":"refused","from":` + later + `,"to":` + stamp + `}]`, "unreadSpans"},
		{"unread no reason", `"unreadSpans":[{"kind":"stack"}]`, "unreadSpans"},
		{"required checks order", `"requiredChecks":[{"branch":"main","from":` + later + `,"read":true},{"branch":"main","from":` + stamp + `,"read":true}]`, "requiredChecks"},
		{"required checks zero", `"requiredChecks":[{"branch":"main","read":true}]`, "requiredChecks"},
		{"permission overlap", `"permissions":[{"login":"alice","from":` + stamp + `,"to":` + later + `,"level":"write"},{"login":"alice","from":` + stamp + `,"to":` + later + `,"level":"write"}]`, "permissions"},
		{"permission level", `"permissions":[{"login":"alice","from":` + stamp + `,"to":` + later + `,"level":"custom"}]`, "permissions"},
		{"draft order", `"pullRequests":[{"number":10,"drafts":[{"at":` + later + `,"draft":true},{"at":` + stamp + `,"draft":false}]}]`, "drafts"},
		{"base zero", `"pullRequests":[{"number":10,"bases":[{"name":"main"}]}]`, "bases"},
		{"stack order", `"pullRequests":[{"number":10,"stacks":[{"at":` + later + `,"number":7},{"at":` + stamp + `,"number":0}]}]`, "stacks"},
		{"status zero", `"pullRequests":[{"number":10,"statuses":[{"head":"a","context":"ci","state":"success"}]}]`, "statuses"},
		{"completed without time", `"pullRequests":[{"number":10,"checkRuns":[{"head":"a","name":"ci","appId":7,"status":"completed"}]}]`, "checkRuns"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "window.json")
			text := `{"format":3,"repositories":{"acme/repo-1":{` + row.member + `}}}`
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Read(path, ""); err == nil || !strings.Contains(err.Error(), row.why) || !strings.Contains(err.Error(), "acme/repo-1") {
				t.Fatalf("Read = %v; want repository and %s", err, row.why)
			}
		})
	}
}
