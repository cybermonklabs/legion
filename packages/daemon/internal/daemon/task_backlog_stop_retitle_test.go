package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// stopHeldBy is the stop that holds an issue: who made it, the actor and the sequence of its event,
// and the receipts of the stops that reached the issue (issue_stops_seen).
type stopHeldBy struct {
	by, actor string
	seq       int64
	receipts  string
}

func stopHeldByOf(t *testing.T, pool *store.Pool, key string) stopHeldBy {
	t.Helper()
	var held stopHeldBy
	if err := pool.QueryRow(t.Context(), `select i.stopped_by, i.stop_actor, i.stop_seq,
			coalesce((select string_agg(s.by_key || '@' || s.by_seq, ',' order by s.by_key) from issue_stops_seen s where s.issue = i.key), '')
		from issues i where i.key = $1`, key).Scan(&held.by, &held.actor, &held.seq, &held.receipts); err != nil {
		t.Fatalf("read the stop that holds %s: %v", key, err)
	}
	return held
}

// TestBacklogStopARetitleKeepsTheStopItsParkMade parks the running root, delivered, and then retitles
// it at the parked status, by a person and then by a session (R36). A retitle carries the status and
// is no stop, so the root keeps the actor, the sequence and the receipts its park recorded, whether
// the retitle is delivered or missed and taken by the gap's roster read. The control is the first
// read after the park: it is the hold each retitle must leave as it is.
func TestBacklogStopARetitleKeepsTheStopItsParkMade(t *testing.T) {
	t.Parallel()
	retitle := func(title string) func(*dispatch.IssueSummary) {
		return func(summary *dispatch.IssueSummary) { summary.Title = title }
	}
	for _, tc := range []struct {
		name      string
		parks     dispatch.Actor
		actor     string
		delivered bool
	}{
		{name: "a session's backlog, the retitles delivered", parks: backlogStopSession, actor: "session:ses_worker", delivered: true},
		{name: "a person's backlog, the retitles delivered", parks: backlogStopPerson, actor: "user:a-person", delivered: true},
		{name: "a session's backlog, the retitles missed", parks: backlogStopSession, actor: "session:ses_worker"},
		{name: "a person's backlog, the retitles missed", parks: backlogStopPerson, actor: "user:a-person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", tc.parks, backlogStopTo("backlog")))
			parked := stopHeldByOf(t, rig.w.pool, backlogStopRoot)
			if parked.by != backlogStopRoot || parked.actor != tc.actor || parked.seq != 2 {
				t.Fatalf("premise: %s after its delivered backlog is held %+v, want its own stop by %s at 2", backlogStopRoot, parked, tc.actor)
			}
			for i, by := range []dispatch.Actor{backlogStopPerson, backlogStopSession} {
				title := []string{"retitled by a person", "retitled by a session"}[i]
				moved := rig.client.move(t, backlogStopRoot, "title", by, retitle(title))
				if tc.delivered {
					rig.receive(t, moved)
				}
			}
			if !tc.delivered {
				rig.rosterRead(t)
				rig.client.noWrites(t)
			}
			if got := stopHeldByOf(t, rig.w.pool, backlogStopRoot); got != parked {
				t.Errorf("%s after a person's and a session's retitle is held %+v, want the stop its park made, %+v", backlogStopRoot, got, parked)
			}
			t.Logf("%s's park holds it %+v before and after the retitles", backlogStopRoot, parked)
		})
	}
}
