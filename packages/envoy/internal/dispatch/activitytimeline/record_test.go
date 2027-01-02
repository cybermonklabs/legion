package activitytimeline

import (
	"context"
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
