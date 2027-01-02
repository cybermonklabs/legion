package activitytimeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func seedRecord(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
	}
	exec("the project", `insert into projects (key, name, default_assignee) values ('TL', 'TL', 'nobody@example.test')`)
	exec("the issue", `insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
		values ('TL-1', 'TL', 1, 'TL-1', 'todo', '{"kind":"user","id":"seed"}'::jsonb, 'TL-1', $1, $1)`, at(0))
	for _, tie := range []struct {
		session string
		first   float64
	}{{"ses-early", 60}, {"ses-claim", 120}, {"ses-held", 240}, {"ses-late", 420}} {
		exec("the tie of "+tie.session, `insert into issue_sessions (issue_key, session_id, first_at) values ('TL-1', $1, $2)`,
			tie.session, at(tie.first))
	}
	exec("a role held before the cut", `insert into issue_role_session_holders (issue_key, role, session, recorded_at)
		values ('TL-1', 'reviewer', 'ses-early', $1)`, at(60))
	exec("a role taken after the cut", `insert into issue_role_session_holders (issue_key, role, session, recorded_at)
		values ('TL-1', 'implementer', 'ses-after', $1)`, at(420))
	for _, event := range []struct {
		kind, session string
		at            float64
	}{
		{"issue.claimed", "ses-claim", 120}, {"issue.released", "ses-claim", 180},
		{"issue.claimed", "ses-held", 240}, {"issue.released", "ses-held", 420},
	} {
		exec(event.kind+" by "+event.session, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'TL-1', coalesce(max(seq), 0) + 1, $1, jsonb_build_object('kind', 'session', 'id', $2::text), '{}'::jsonb, false, $3
			from events where issue_key = 'TL-1'`, event.kind, event.session, at(event.at))
	}
	return database
}

// TestTheRecordReadsTheTiesAndEventsOfASessionAtTheCut holds the record's statements to
// PostgreSQL: a tie, a role or an end of a claim stored after the cut is left out, and a session's
// own events inside the window are read newest first.
func TestTheRecordReadsTheTiesAndEventsOfASessionAtTheCut(t *testing.T) {
	t.Parallel()
	record := PGRecord{DB: seedRecord(t).Pool}
	ctx := t.Context()
	window, cut := activityWindow(8*time.Hour), at(360)
	ties, err := record.Ties(ctx, []string{"TL-1"}, nil, window, cut)
	if err != nil {
		t.Fatalf("ties: %v", err)
	}
	bySession := map[string]RecordTie{}
	for _, tie := range ties {
		bySession[tie.SessionID] = tie
	}
	for _, session := range []string{"ses-late", "ses-after"} {
		if _, seen := bySession[session]; seen {
			t.Errorf("%s was tied after the cut, and the read holds it: %+v", session, ties)
		}
	}
	if early := bySession["ses-early"]; early.Role != "reviewer" || !early.Holds {
		t.Errorf("ses-early = %+v, want the reviewer role it held at the cut", early)
	}
	claim := bySession["ses-claim"]
	if want := (SessionEnd{How: "released", At: at(180)}); claim.ClaimedAt == nil || !claim.ClaimedAt.Equal(at(120)) ||
		claim.Ended == nil || *claim.Ended != want {
		t.Errorf("ses-claim = %+v, want claimed at %v and released at %v", claim, at(120), at(180))
	}
	if held := bySession["ses-held"]; held.ClaimedAt == nil || !held.ClaimedAt.Equal(at(240)) || held.Ended != nil {
		t.Errorf("ses-held = %+v, want claimed at %v and no end, since its release came after the cut", held, at(240))
	}
	only, err := record.Ties(ctx, []string{"TL-1"}, []string{"ses-claim"}, window, cut)
	if err != nil || len(only) != 1 || only[0].SessionID != "ses-claim" {
		t.Errorf("ties of ses-claim alone = %+v, %v; want its one tie", only, err)
	}

	viewer := model.Viewer{Person: "reader@example.test", Open: true, Sees: []string{"TL"}}
	scope := activity.Scope{Project: "TL", Issues: []string{"TL-1"}, Visible: []string{"TL"}, Viewer: viewer}
	marks, err := record.Events(ctx, scope, "ses-held", []string{"TL-1"}, window, cut)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	var kinds []string
	for _, mark := range marks {
		kinds = append(kinds, mark.Kind)
	}
	if want := []string{"issue.claimed"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("events of ses-held = %v, want %v: its release came after the cut", kinds, want)
	}
	if hidden, err := record.Withheld(ctx, scope, []string{"ses-claim", "ses-held"}); err != nil || len(hidden) != 0 {
		t.Errorf("withheld = %v, %v; want none: the viewer sees every project of the test", hidden, err)
	}
	if _, err := record.Titles(ctx, []string{"ses-claim", "ses-held"}); err != nil {
		t.Errorf("titles: %v", err)
	}
	if issues, err := record.Issues(ctx, []string{"TL-1"}); err != nil || len(issues) != 1 || issues[0].Title != "TL-1" {
		t.Errorf("issues = %+v, %v; want TL-1 with its title", issues, err)
	}
}

// TestTheRecordTiesThePastHoldersOfARoleToTheWindowTheyHeldItIn holds the ties to the holders of a
// role inside the window, not the holders Dispatch keeps now. By the issue's change events, the
// reviewer role of TL-2 was held by ses-old from 0 to 20, by ses-past from 30 to 120 and by ses-next
// from 120 to 300, and ses-later holds it since 300, the one holder Dispatch keeps now. For the window
// [60, 240) read at 480, ses-past and ses-next are tied in the reviewer role and hold nothing at the
// cut, while ses-old, whose hold ended before the window, and ses-later, whose hold began after it,
// are not tied. Read at 200, before the change that ended it, ses-next holds the role at the cut.
// ses-claimer claimed the issue at 300 and holds the claim at 480, and first wrote on the issue after
// the window, so the window [60, 240) does not tie it, while [60, 360) does, and so does [60, 240)
// once its first write is not recorded. Read at 100, before its hold ended, ses-past holds the role
// and is tied to the window [150, 240). The control reads the first window with the change events'
// payloads emptied: ses-past and ses-next are then not tied, so the test reads the events and not
// only the holders kept now.
func TestTheRecordTiesThePastHoldersOfARoleToTheWindowTheyHeldItIn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
	}
	event := func(kind, actor string, payload map[string]any, minute float64) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		exec(fmt.Sprintf("the %s at %g", kind, minute), `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'TL-2', coalesce(max(seq), 0) + 1, $1, $2::jsonb, $3::jsonb, false, $4
			from events where issue_key = 'TL-2'`, kind, actor, string(body), at(minute))
	}
	const seed = `{"kind":"user","id":"seed@example.test"}`
	exec("the project", `insert into projects (key, name, default_assignee) values ('TL', 'TL', 'nobody@example.test')`)
	exec("the issue", `insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
		values ('TL-2', 'TL', 2, 'TL-2', 'todo', '{"kind":"user","id":"seed"}'::jsonb, 'TL-2', $1, $1)`, at(0))
	event("issue.created", seed, map[string]any{"key": "TL-2", "title": "TL-2", "status": "todo"}, 0)
	holder := func(session string, recorded float64) map[string]any {
		return map[string]any{"role": "reviewer", "session": session, "recorded_at": at(recorded)}
	}
	for _, change := range []struct {
		at                float64
		previous, holders []map[string]any
	}{
		{20, []map[string]any{holder("ses-old", 0)}, []map[string]any{}},
		{30, []map[string]any{}, []map[string]any{holder("ses-past", 30)}},
		{120, []map[string]any{holder("ses-past", 30)}, []map[string]any{holder("ses-next", 120)}},
		{300, []map[string]any{holder("ses-next", 120)}, []map[string]any{holder("ses-later", 300)}},
	} {
		event("issue.role_holders_changed", seed,
			map[string]any{"key": "TL-2", "holders": change.holders, "previous_holders": change.previous}, change.at)
	}
	exec("the holder kept now", `insert into issue_role_session_holders (issue_key, role, session, recorded_at)
		values ('TL-2', 'reviewer', 'ses-later', $1)`, at(300))
	claimer := map[string]any{"kind": "session", "id": "ses-claimer"}
	event("issue.claimed", `{"kind":"session","id":"ses-claimer"}`, map[string]any{"key": "TL-2", "status": "todo",
		"claim": map[string]any{"actor": claimer, "at": at(300)}, "reason": "claimed"}, 300)
	exec("the claimer's first write", `insert into issue_sessions (issue_key, session_id, first_at) values ('TL-2', 'ses-claimer', $1)
		on conflict do nothing`, at(300))
	record := PGRecord{DB: database.Pool}
	past := activity.Window{From: at(60), To: at(240)}
	read := func(window activity.Window, cut time.Time) map[string]RecordTie {
		t.Helper()
		ties, err := record.Ties(ctx, []string{"TL-2"}, nil, window, cut)
		if err != nil {
			t.Fatalf("ties at %s: %v", cut, err)
		}
		out := map[string]RecordTie{}
		for _, tie := range ties {
			out[tie.SessionID] = tie
		}
		return out
	}
	late := read(past, at(480))
	for _, session := range []string{"ses-past", "ses-next"} {
		if tie, ok := late[session]; !ok || tie.Role != "reviewer" || tie.Holds {
			t.Errorf("read at 480, %s = %+v (tied %v), want tied in the reviewer role it held inside the window, holding nothing at the cut", session, tie, ok)
		}
	}
	for _, session := range []string{"ses-old", "ses-later", "ses-claimer"} {
		if tie, ok := late[session]; ok {
			t.Errorf("read at 480, %s is tied (%+v), want it left out: it came to the issue outside the window", session, tie)
		}
	}
	if next, ok := read(past, at(200))["ses-next"]; !ok || !next.Holds || next.Role != "reviewer" {
		t.Errorf("read at 200, ses-next = %+v (tied %v), want it holding the reviewer role at the cut", next, ok)
	}
	if claim, ok := read(activity.Window{From: at(60), To: at(360)}, at(480))["ses-claimer"]; !ok || !claim.Holds {
		t.Errorf("window [60, 360) read at 480, ses-claimer = %+v (tied %v), want it tied, holding the claim at the cut", claim, ok)
	}
	if only, err := record.Ties(ctx, []string{"TL-2"}, []string{"ses-past"}, past, at(480)); err != nil || len(only) != 1 || only[0].SessionID != "ses-past" {
		t.Errorf("ties of ses-past alone = %+v, %v; want its one tie", only, err)
	}
	if early, ok := read(activity.Window{From: at(150), To: at(240)}, at(100))["ses-past"]; !ok || !early.Holds || early.Role != "reviewer" {
		t.Errorf("window [150, 240) read at 100, ses-past = %+v (tied %v), want it tied and holding the reviewer role: at the cut no change had ended its hold", early, ok)
	}
	exec("the claimer without a first write", `delete from issue_sessions where issue_key = 'TL-2' and session_id = 'ses-claimer'`)
	if claim, ok := read(past, at(480))["ses-claimer"]; !ok || !claim.Holds {
		t.Errorf("with no first write of ses-claimer recorded, ses-claimer = %+v (tied %v), want it tied by the claim it holds at the cut", claim, ok)
	}
	exec("the control: the changes say nothing", `update events set payload = '{}'::jsonb where issue_key = 'TL-2' and type = 'issue.role_holders_changed'`)
	control := read(past, at(480))
	for _, session := range []string{"ses-past", "ses-next"} {
		if tie, ok := control[session]; ok {
			t.Errorf("control: with the change events emptied, %s is still tied (%+v): the check does not read the events", session, tie)
		}
	}
}
