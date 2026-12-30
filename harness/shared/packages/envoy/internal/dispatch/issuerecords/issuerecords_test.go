package issuerecords

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

func newFixture(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('OPEN', 'Open', 'alice'), ('SHUT', 'Shut', 'alice')`,
		`update projects set visibility = 'private' where key = 'SHUT'`,
		`insert into issues (key, project_key, number, title, status, labels, created_by, rank, updated_at) values
			('OPEN-1', 'OPEN', 1, 'Spec change', 'in_progress', '{type:spec-change}', '{"kind":"user","id":"alice"}', 'U', '2026-12-17T12:00:00Z'),
			('OPEN-2', 'OPEN', 2, 'Proof', 'done', '{type:proof}', '{"kind":"user","id":"alice"}', 'V', '2026-12-17T13:00:00Z'),
			('OPEN-3', 'OPEN', 3, 'Old', 'done', '{}', '{"kind":"user","id":"alice"}', 'W', '2026-11-01T00:00:00Z'),
			('SHUT-1', 'SHUT', 1, 'Hidden', 'todo', '{type:proof}', '{"kind":"user","id":"alice"}', 'U', '2026-12-17T12:00:00Z')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('OPEN-1', 1, 'issue.created', '{"kind":"session","id":"controller"}', '{"key":"OPEN-1","status":"todo","labels":["type:spec-change"]}', false, '2026-12-17T08:00:00Z'),
			('OPEN-1', 2, 'comment.created', '{"kind":"session","id":"launcher"}', '{"body":"Stage started: architect open-1-architect\n\nSession: s-1"}', false, '2026-12-17T08:10:00Z'),
			('OPEN-1', 3, 'handoff.recorded', '{"kind":"session","id":"s-1"}', '{"phase":"architect","version":1,"handoff_id":"` + openHandoff + `"}', false, '2026-12-17T08:20:00Z'),
			('OPEN-2', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"OPEN-2","status":"todo","labels":["type:proof"]}', false, '2026-12-17T09:00:00Z'),
			('OPEN-2', 2, 'issue.closed', '{"kind":"user","id":"alice"}', '{"key":"OPEN-2","status":"done","labels":["type:proof"]}', false, '2026-12-17T13:00:00Z'),
			('OPEN-3', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"OPEN-3","status":"done"}', false, '2026-11-01T00:00:00Z'),
			('SHUT-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"SHUT-1","status":"todo","labels":["type:proof"]}', false, '2026-12-17T10:00:00Z')`,
		`insert into handoffs (id, issue_key, phase, version, body, author, created_at) values
			('` + openHandoff + `', 'OPEN-1', 'architect', 1, '{"verdict": "PLANNED", "waits_for": ["a/requests/OPEN-1.md"]}', '{"kind":"session","id":"s-1"}', '2026-12-17T08:20:00Z'),
			('7b0c2c34-5d0f-4d36-9a54-3c2f0e1f2a11', 'SHUT-1', 'architect', 1, '{"verdict": "PLANNED"}', '{"kind":"session","id":"s-9"}', '2026-12-17T10:20:00Z')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the fixture: %v", err)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	started := time.Date(2026, 12, 17, 8, 30, 0, 0, time.UTC)
	if _, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: "OPEN-1", Task: new("default"), Place: new(1), Kind: new(workflowstore.StepKindStep),
		Role: new("planner"), Type: new("planning"), Agent: new("legion-open-open-1-planner"), Generation: new(int64(1)),
		Session: new("s-2"), StartedAt: new(started),
	}, model.Actor{Kind: "session", ID: "legion-daemon:OPEN"}, started); err != nil {
		t.Fatalf("write OPEN-1's step: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return database
}

const openHandoff = "3f1d6a52-8f6e-4b39-a1c3-5b2d7e0c9a41"

const (
	daemonHandoff   = "9c2e4f60-1a3b-4c5d-8e7f-0a1b2c3d4e5f"
	lateHandoff     = "4b5c6d7e-8f90-4a1b-9c2d-3e4f5a6b7c8d"
	deletedComment  = "0f1e2d3c-4b5a-4968-8776-655443322110"
	standingComment = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	deletedMessage  = "7e6d5c4b-3a29-4180-9f8e-7d6c5b4a3928"
	editedComment   = "2b3c4d5e-6f70-4a81-9b2c-3d4e5f607182"
	editedMessage   = "3c4d5e6f-7081-4b92-8c3d-4e5f60718293"
)

func seed(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("add to the fixture: %v", err)
		}
	}
}

func putStep(t *testing.T, database *store.Store, issue, session string, started, written time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: issue, Task: new("default"), Place: new(1), Kind: new(workflowstore.StepKindStep),
		Role: new("planner"), Type: new("planning"), Agent: new("legion-open-planner"), Generation: new(int64(1)),
		Session: new(session), StartedAt: new(started),
	}, model.Actor{Kind: "session", ID: "legion-daemon:OPEN"}, written); err != nil {
		t.Fatalf("write %s's step: %v", issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

type line struct {
	Record     string `json:"record"`
	ID         any    `json:"id"`
	Key        string `json:"key"`
	Visibility string `json:"visibility"`
	IssueKey   string `json:"issue_key"`
	Issue      string `json:"issue"`
	Project    string `json:"project"`
	Seq        int    `json:"seq"`
	Type       string `json:"type"`
	Role       string `json:"role"`
	Session    string `json:"session"`
	Phase      string `json:"phase"`
	Version    int    `json:"version"`
	Body       string `json:"body"`
	Actor      struct {
		ID string `json:"id"`
	} `json:"actor"`
}

func write(t *testing.T, database *store.Store, opts Options) (string, []line, Counts) {
	t.Helper()
	var out bytes.Buffer
	counts, err := Write(context.Background(), database, opts, &out)
	if err != nil {
		t.Fatalf("Write(%+v): %v", opts, err)
	}
	var lines []line
	for _, text := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		if text == "" {
			continue
		}
		var l line
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			t.Fatalf("line %q is not JSON: %v", text, err)
		}
		lines = append(lines, l)
	}
	return out.String(), lines, counts
}

func issuesOf(lines []line) []string {
	var issues []string
	for _, l := range lines {
		if l.Record == "event" && !slices.Contains(issues, l.IssueKey) {
			issues = append(issues, l.IssueKey)
		}
	}
	return issues
}

func TestEachRecordOfANamedProjectIsOneLine(t *testing.T) {
	_, lines, counts := write(t, newFixture(t), Options{Projects: []string{"OPEN"}})
	var events []string
	var steps, projects, handoffs int
	for _, l := range lines {
		switch l.Record {
		case "project":
			projects++
			if l.Key != "OPEN" || l.Visibility != "public" {
				t.Errorf("project line %+v, want OPEN public", l)
			}
		case "event":
			events = append(events, l.IssueKey+"/"+strconv.Itoa(l.Seq)+"/"+l.Type)
			if l.Project != "OPEN" {
				t.Errorf("event %s/%d names project %q, want OPEN", l.IssueKey, l.Seq, l.Project)
			}
		case "handoff":
			handoffs++
			if l.ID != openHandoff || l.IssueKey != "OPEN-1" || l.Phase != "architect" || l.Version != 1 ||
				l.Body != `{"verdict": "PLANNED", "waits_for": ["a/requests/OPEN-1.md"]}` {
				t.Errorf("handoff line %+v, want OPEN-1's architect hand-off %s with its body as stored", l, openHandoff)
			}
		case "step":
			steps++
			if l.Issue != "OPEN-1" || l.Role != "planner" || l.Session != "s-2" {
				t.Errorf("step line %+v, want OPEN-1's planner run of session s-2", l)
			}
		default:
			t.Errorf("line of record %q, want project, event, handoff or step", l.Record)
		}
	}
	want := []string{"OPEN-1/1/issue.created", "OPEN-1/2/comment.created", "OPEN-1/3/handoff.recorded",
		"OPEN-2/1/issue.created", "OPEN-2/2/issue.closed", "OPEN-3/1/issue.created"}
	if !slices.Equal(events, want) {
		t.Errorf("the event lines are %v, want each event once, by issue and seq: %v", events, want)
	}
	if projects != 1 || handoffs != 1 || steps != 1 {
		t.Errorf("%d project lines, %d handoff lines and %d step lines, want 1, 1 and 1", projects, handoffs, steps)
	}
	if counts != (Counts{Projects: 1, Issues: 3, Events: 6, Handoffs: 1, Steps: 1}) {
		t.Errorf("counts %+v, want 1 project, 3 issues, 6 events, 1 handoff and 1 step", counts)
	}
}

func TestAHandOffIsPrintedWholeBetweenTheEventsAndTheSteps(t *testing.T) {
	out, _, _ := write(t, newFixture(t), Options{Projects: []string{"OPEN"}})
	want := `{"record":"handoff","id":"` + openHandoff + `","issue_key":"OPEN-1","phase":"architect","version":1,` +
		`"created_at":"2026-12-17T08:20:00Z","author":{"id":"s-1","kind":"session"},` +
		`"body":"{\"verdict\": \"PLANNED\", \"waits_for\": [\"a/requests/OPEN-1.md\"]}"}`
	at := strings.Index(out, want+"\n")
	if at < 0 {
		t.Fatalf("the read of OPEN printed\n%s\nwant the line\n%s", out, want)
	}
	if events, steps := strings.LastIndex(out, `{"record":"event"`), strings.Index(out, `{"record":"step"`); at < events || steps < at {
		t.Errorf("the hand-off line is at byte %d, want it after the last event line (%d) and before the step line (%d):\n%s", at, events, steps, out)
	}
}

func TestADaemonHandOffCarriesItsStepSessionAndCheckStatesSerial(t *testing.T) {
	database := newFixture(t)
	seed(t, database, `insert into handoffs (id, issue_key, phase, version, body, author, created_at, check_states_serial, step_session)
		values ('`+daemonHandoff+`', 'OPEN-2', 'implementer', 1, 'Done.', '{"kind":"session","id":"legion-daemon:OPEN"}', '2026-12-17T12:30:00Z', 7, 's-7')`)
	out, _, _ := write(t, database, Options{Projects: []string{"OPEN"}})
	want := `{"record":"handoff","id":"` + daemonHandoff + `","issue_key":"OPEN-2","phase":"implementer","version":1,` +
		`"created_at":"2026-12-17T12:30:00Z","author":{"id":"legion-daemon:OPEN","kind":"session"},` +
		`"check_states_serial":7,"step_session":"s-7","body":"Done."}`
	if !strings.Contains(out, want+"\n") {
		t.Errorf("the read of OPEN printed\n%s\nwant the line\n%s", out, want)
	}
}

func TestSinceKeepsTheIssuesUpdatedSinceAndAllTheirEvents(t *testing.T) {
	_, lines, _ := write(t, newFixture(t), Options{Projects: []string{"OPEN"}, Since: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)})
	if got := issuesOf(lines); !slices.Equal(got, []string{"OPEN-1", "OPEN-2"}) {
		t.Errorf("issues with event lines %v, want OPEN-1 and OPEN-2", got)
	}
}

func TestSinceKeepsTheEventsOfAKeptIssueFromBeforeIt(t *testing.T) {
	_, lines, _ := write(t, newFixture(t), Options{Projects: []string{"OPEN"}, Since: time.Date(2026, 12, 17, 8, 5, 0, 0, time.UTC)})
	var events []string
	for _, l := range lines {
		if l.Record == "event" {
			events = append(events, l.IssueKey+"/"+strconv.Itoa(l.Seq))
		}
	}
	want := []string{"OPEN-1/1", "OPEN-1/2", "OPEN-1/3", "OPEN-2/1", "OPEN-2/2"}
	if !slices.Equal(events, want) {
		t.Errorf("the event lines are %v, want every event of OPEN-1 and OPEN-2, those from before the cut too: %v", events, want)
	}
}

func TestSinceKeepsAnIssueWithARunOrAHandOffSinceIt(t *testing.T) {
	november, december := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name string
		add  func(t *testing.T, database *store.Store)
		kept bool
		want string
	}{
		{"a run of a step that started after it", func(t *testing.T, database *store.Store) {
			putStep(t, database, "OPEN-3", "s-late", december, december)
		}, true, `"issue":"OPEN-3"`},
		{"a run written after it that states an earlier start", func(t *testing.T, database *store.Store) {
			putStep(t, database, "OPEN-3", "s-late", november, december)
		}, true, `"issue":"OPEN-3"`},
		{"a run written before it", func(t *testing.T, database *store.Store) {
			putStep(t, database, "OPEN-3", "s-late", november, november)
		}, false, `"issue":"OPEN-3"`},
		{"a hand-off written after it", func(t *testing.T, database *store.Store) {
			seed(t, database, `insert into handoffs (id, issue_key, phase, version, body, author, created_at)
				values ('`+lateHandoff+`', 'OPEN-3', 'implementer', 1, 'Late.', '{"kind":"session","id":"s-late"}', '2026-12-17T09:30:00Z')`)
		}, true, `"id":"` + lateHandoff + `","issue_key":"OPEN-3"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := newFixture(t)
			test.add(t, database)
			out, lines, _ := write(t, database, Options{Projects: []string{"OPEN"}, Since: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)})
			want := []string{"OPEN-1", "OPEN-2"}
			if test.kept {
				want = append(want, "OPEN-3")
			}
			if got := issuesOf(lines); !slices.Equal(got, want) {
				t.Errorf("issues with event lines %v, want %v", got, want)
			}
			if held := strings.Contains(out, test.want); held != test.kept {
				t.Errorf("the read printed\n%s\nwant a line holding %s: %v", out, test.want, test.kept)
			}
		})
	}
}

func TestAPrivateProjectIsReadOnlyWhenNamed(t *testing.T) {
	database := newFixture(t)
	_, every, _ := write(t, database, Options{})
	for _, l := range every {
		if l.Key == "SHUT" || l.Project == "SHUT" || strings.HasPrefix(l.IssueKey, "SHUT-") {
			t.Errorf("the read of every project wrote %+v of the private project SHUT", l)
		}
	}
	if got := issuesOf(every); !slices.Contains(got, "OPEN-1") {
		t.Errorf("the read of every project wrote events of %v, want OPEN's issues", got)
	}
	_, named, _ := write(t, database, Options{Projects: []string{"SHUT"}})
	if len(named) < 2 || named[0].Record != "project" || named[0].Key != "SHUT" || named[0].Visibility != "private" {
		t.Fatalf("the read of SHUT wrote %+v, want its project line, private, first", named)
	}
	if got := issuesOf(named); !slices.Equal(got, []string{"SHUT-1"}) {
		t.Errorf("the read of SHUT wrote events of %v, want SHUT-1's", got)
	}
	if !slices.ContainsFunc(named, func(l line) bool { return l.Record == "handoff" && l.IssueKey == "SHUT-1" }) {
		t.Errorf("the read of SHUT wrote %+v, want SHUT-1's hand-off", named)
	}
}

func TestAnEventNamesNoPrivateProjectTheReadDoesNotName(t *testing.T) {
	t.Parallel()
	database := newFixture(t)
	stored := map[int]string{
		3:  `{"key":"OPEN-2","status":"done","reason":"private words","cause":{"kind":"status","issue":"SHUT-1"}}`,
		4:  `{"key":"OPEN-2","status":"todo","reason":"public words","cause":{"kind":"status","issue":"MORE-1"}}`,
		5:  `{"key":"OPEN-2","status":"todo","reason":"its own words","parent":"SHUT-1","needs":["SHUT-1","MORE-1"]}`,
		6:  `{"child_key":"SHUT-1","from":"todo","to":"done"}`,
		7:  `{"child_key":"MORE-1","from":"todo","to":"done"}`,
		8:  `{"id":"` + standingComment + `","body":"See it.","reply_block":{"node":"comment/x/block/y","text":"quoted","quote":"quo"}}`,
		9:  `{"id":"plan","version":{"number":2,"authors":[{"kind":"session","id":"legion-daemon:SHUT"},{"kind":"user","id":"alice"}]}}`,
		10: `{"check_issue":"OPEN-2","check_block_id":"c-serves","verdict":"pass","issue":"SHUT-1"}`,
	}
	types := map[int]string{3: "issue.closed", 4: "issue.updated", 5: "issue.updated", 6: "child.status", 7: "child.status", 8: "comment.created", 9: "artifact.version", 10: "result.recorded"}
	hidden := maps.Clone(stored)
	hidden[3] = `{"key":"OPEN-2","status":"done"}`
	hidden[5] = `{"key":"OPEN-2","status":"todo","reason":"its own words","parent":null,"needs":["MORE-1"]}`
	delete(hidden, 6)
	hidden[8] = `{"id":"` + standingComment + `","body":"See it.","reply_block":{"node":"comment/x/block/y","text":""}}`
	hidden[9] = `{"id":"plan","version":{"number":2,"authors":[{"kind":"user","id":"alice"}]}}`
	hidden[10] = `{"check_issue":"OPEN-2","check_block_id":"c-serves","verdict":"pass"}`
	seed(t, database, `insert into projects (key, name, default_assignee) values ('MORE', 'More', 'alice')`)
	for seq, payload := range stored {
		seed(t, database, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('OPEN-2', `+strconv.Itoa(seq)+`, '`+types[seq]+`', '{"kind":"user","id":"alice"}', '`+payload+`', false, '2026-12-17T14:00:00Z')`)
	}
	for _, read := range []struct {
		name     string
		projects []string
		want     map[int]string
		counts   Counts
	}{
		{"with no project named", nil, hidden, Counts{Projects: 2, Issues: 3, Events: 13, Handoffs: 1, Steps: 1}},
		{"with the public project named", []string{"OPEN"}, hidden, Counts{Projects: 1, Issues: 3, Events: 13, Handoffs: 1, Steps: 1}},
		{"with both projects named", []string{"OPEN", "SHUT"}, stored, Counts{Projects: 2, Issues: 4, Events: 15, Handoffs: 2, Steps: 1}},
	} {
		t.Run(read.name, func(t *testing.T) {
			out, _, counts := write(t, database, Options{Projects: read.projects})
			got := map[int]any{}
			for text := range strings.Lines(out) {
				var event struct {
					IssueKey string `json:"issue_key"`
					Seq      int    `json:"seq"`
					Payload  any    `json:"payload"`
				}
				if err := json.Unmarshal([]byte(text), &event); err != nil {
					t.Fatalf("line %q is not JSON: %v", text, err)
				}
				if event.IssueKey == "OPEN-2" && event.Seq > 2 {
					got[event.Seq] = event.Payload
				}
			}
			want := map[int]any{}
			for seq, payload := range read.want {
				var decoded any
				if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
					t.Fatal(err)
				}
				want[seq] = decoded
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("OPEN-2's events from 3 on have the payloads\n%v\nwant\n%v", got, want)
			}
			if counts != read.counts {
				t.Errorf("counts %+v, want %+v", counts, read.counts)
			}
		})
	}
}

func TestAnEditedPostsEventsCarryItsLastEdit(t *testing.T) {
	database := newFixture(t)
	lastEdit := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	seed(t, database,
		`insert into comments (id, issue_key, author, body, edited_at) values
			('`+editedComment+`', 'OPEN-2', '{"kind":"user","id":"alice"}', 'Second words.', '2026-12-17T11:00:00Z')`,
		`insert into messages (id, issue_key, author, body, edited_at) values
			('`+editedMessage+`', 'OPEN-2', '{"kind":"user","id":"alice"}', 'Second note.', '2026-12-17T11:00:00Z')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('OPEN-2', 3, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"`+editedComment+`","body":"First words.","edited_at":null}', false, '2026-12-17T10:00:00Z'),
			('OPEN-2', 4, 'message.created', '{"kind":"user","id":"alice"}', '{"id":"`+editedMessage+`","body":"First note.","edited_at":null}', false, '2026-12-17T10:10:00Z')`)
	out, _, _ := write(t, database, Options{Projects: []string{"OPEN"}})
	bodies := map[int]string{3: "First words.", 4: "First note."}
	for _, text := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		var event struct {
			IssueKey string `json:"issue_key"`
			Seq      int    `json:"seq"`
			Payload  struct {
				Body     string     `json:"body"`
				EditedAt *time.Time `json:"edited_at"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(text), &event); err != nil {
			t.Fatalf("line %q is not JSON: %v", text, err)
		}
		body, edited := bodies[event.Seq]
		if event.IssueKey != "OPEN-2" || !edited {
			continue
		}
		delete(bodies, event.Seq)
		if event.Payload.EditedAt == nil || !event.Payload.EditedAt.Equal(lastEdit) || event.Payload.Body != body {
			t.Errorf("OPEN-2's event %d is %s, want the body %q as written and edited_at %s, the post's last edit", event.Seq, text, body, lastEdit.Format(time.RFC3339))
		}
	}
	if len(bodies) > 0 {
		t.Errorf("no line is OPEN-2's event of %v:\n%s", bodies, out)
	}
}

func TestADeletedPostsWordsAreInNoLine(t *testing.T) {
	database := newFixture(t)
	seed(t, database,
		`insert into comments (id, issue_key, author, body, deleted_at, deleted_by) values
			('`+deletedComment+`', 'OPEN-2', '{"kind":"user","id":"alice"}', '', '2026-12-17T10:30:00Z', '{"kind":"user","id":"alice"}'),
			('`+standingComment+`', 'OPEN-2', '{"kind":"user","id":"alice"}', 'Standing words.', null, null)`,
		`insert into messages (id, issue_key, author, body, deleted_at, deleted_by) values
			('`+deletedMessage+`', 'OPEN-2', '{"kind":"user","id":"alice"}', '', '2026-12-17T10:40:00Z', '{"kind":"user","id":"alice"}')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('OPEN-2', 3, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"`+deletedComment+`","body":"pasted by mistake: zarquon-comment","body_truncated":false,"deleted_at":null,"deleted_by":null}', false, '2026-12-17T10:00:00Z'),
			('OPEN-2', 4, 'message.created', '{"kind":"user","id":"alice"}', '{"id":"`+deletedMessage+`","body":"pasted by mistake: zarquon-message","deleted_at":null,"deleted_by":null}', false, '2026-12-17T10:10:00Z'),
			('OPEN-2', 5, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"`+standingComment+`","body":"Standing words.","deleted_at":null}', false, '2026-12-17T10:20:00Z')`)
	out, lines, _ := write(t, database, Options{Projects: []string{"OPEN"}})
	if strings.Contains(out, "zarquon") {
		t.Errorf("the read of OPEN printed a deleted post's words:\n%s", out)
	}
	marked := 0
	for _, text := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		var event struct {
			Seq      int            `json:"seq"`
			IssueKey string         `json:"issue_key"`
			Payload  map[string]any `json:"payload"`
		}
		if err := json.Unmarshal([]byte(text), &event); err != nil {
			t.Fatalf("line %q is not JSON: %v", text, err)
		}
		if event.IssueKey != "OPEN-2" || (event.Seq != 3 && event.Seq != 4) {
			continue
		}
		if _, held := event.Payload["body"]; held || event.Payload["deleted_at"] == nil || event.Payload["deleted_by"] == nil {
			t.Errorf("OPEN-2's event %d has the payload %v, want no body and the delete's deleted_at and deleted_by", event.Seq, event.Payload)
		}
		marked++
	}
	if marked != 2 {
		t.Errorf("%d lines are the events of the deleted comment and message, want 2:\n%s", marked, out)
	}
	if want := `"payload":{"id":"` + standingComment + `","body":"Standing words.","deleted_at":null}}`; !strings.Contains(out, want) {
		t.Errorf("the standing comment's event is not printed as stored, want %s in:\n%s", want, out)
	}
	if issues := issuesOf(lines); !slices.Contains(issues, "OPEN-2") {
		t.Errorf("issues with event lines %v, want OPEN-2's", issues)
	}
}

func TestAnUnknownProjectIsRefused(t *testing.T) {
	var out bytes.Buffer
	_, err := Write(context.Background(), newFixture(t), Options{Projects: []string{"OPEN", "NONE"}}, &out)
	if err == nil || !strings.Contains(err.Error(), "NONE") {
		t.Fatalf("Write of NONE answered %v, want a refusal naming NONE", err)
	}
	if out.Len() != 0 {
		t.Errorf("the refused read wrote %q, want nothing", out.String())
	}
}

func TestASecondReadWritesTheSameBytes(t *testing.T) {
	database := newFixture(t)
	first, _, _ := write(t, database, Options{Projects: []string{"OPEN", "SHUT"}})
	second, _, _ := write(t, database, Options{Projects: []string{"SHUT", "OPEN"}})
	if first != second {
		t.Errorf("two reads of the same records differ:\n%s\n---\n%s", first, second)
	}
}
