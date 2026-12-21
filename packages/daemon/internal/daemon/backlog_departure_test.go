package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The board of the issue reconcile's tests (newIssueReconcileRig) carries these cases: a backlog
// stop of reconcileRunning, a root at work, and of a member of its tree, followed by a person's
// later move. The rig runs no outbox, so each case runs the queued backlog stop itself, through the
// daemon's own executor (runBacklogStops).

// backlogMember is a child of reconcileRunning that the record holds as a member of its tree, at work
// in implementing on no slot of its own.
const backlogMember = "CAPTURE-962"

// backlogEpisode is what an issue's record holds of a Dispatch backlog: the open stop episode, if
// any (record.Issue.BacklogAt), whether its writers have stopped, and the ancestor bit.
type backlogEpisode struct {
	at                *time.Time
	stopped, ancestor bool
}

func backlogEpisodeOf(t *testing.T, pool *store.Pool, key string) backlogEpisode {
	t.Helper()
	var episode backlogEpisode
	if err := pool.QueryRow(context.Background(), `select backlog_at, backlog_stopped, ancestor_in_backlog from issues where key = $1`,
		key).Scan(&episode.at, &episode.stopped, &episode.ancestor); err != nil {
		t.Fatalf("read the backlog episode of %s: %v", key, err)
	}
	return episode
}

// queuedBacklogStops is every backlog stop row the outbox holds for key, oldest first.
func queuedBacklogStops(t *testing.T, pool *store.Pool, key string) []record.OutboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, payload from outbox where issue = $1 and kind = $2 order by id`,
		key, string(record.OutboxKindBacklogStop))
	if err != nil {
		t.Fatalf("read the backlog stops of %s: %v", key, err)
	}
	defer rows.Close()
	var found []record.OutboxRow
	for rows.Next() {
		row := record.OutboxRow{Issue: key, Kind: record.OutboxKindBacklogStop}
		var payload []byte
		if err := rows.Scan(&row.ID, &payload); err != nil {
			t.Fatalf("read the backlog stops of %s: %v", key, err)
		}
		row.Payload = json.RawMessage(payload)
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the backlog stops of %s: %v", key, err)
	}
	return found
}

// runBacklogStops runs each backlog stop queued for key through the daemon's executor
// (outbox.stopForBacklog), over a supervisor that supervises no claim, as the outbox's backlog lane
// would, finishes each row, and settles the passes the executor's end owes. It answers how many it
// ran.
func runBacklogStops(t *testing.T, rig *issueReconcileRig, key string) int {
	t.Helper()
	ctx := context.Background()
	sup, _ := newOutboxSupervisor(t, "capture", t.TempDir())
	runner := &outbox{log: quietLogger(), pool: rig.w.pool, records: rig.w.records, handlers: rig.w.handlers, supervisor: sup, now: time.Now}
	queued := queuedBacklogStops(t, rig.w.pool, key)
	for _, row := range queued {
		decoded, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode backlog stop %d of %s: %v", row.ID, key, err)
		}
		effect, ok := decoded.(record.BacklogStop)
		if !ok {
			t.Fatalf("backlog stop %d of %s decodes to %T", row.ID, key, decoded)
		}
		if err := runner.stopForBacklog(ctx, row, effect); err != nil {
			t.Fatalf("run backlog stop %d of %s: %v", row.ID, key, err)
		}
		if _, err := rig.w.pool.Exec(ctx, `delete from outbox where id = $1`, row.ID); err != nil {
			t.Fatalf("finish backlog stop %d of %s: %v", row.ID, key, err)
		}
	}
	settleOwedPasses(t, rig.w.pool, rig.w.handlers...)
	drainFixtureRank(t, rig.w.pool, rig.w.admission, rig.w.dispatch, rig.w.handlers...)
	return len(queued)
}

// statusMove is a person's move of key to status, as rig's stand-in Dispatch writes it.
func statusMove(t *testing.T, rig *issueReconcileRig, key, status string) intake.DispatchIssue {
	t.Helper()
	return rig.client.move(t, key, "status", func(summary *dispatch.IssueSummary) { summary.Status = status })
}

// ancestorMove is Dispatch's event of key when an ancestor of it enters or leaves backlog: the
// stand-in shows the bit, and the event carries it, as Dispatch's issue events do
// (intake.DispatchIssue.AncestorInBacklog).
func ancestorMove(t *testing.T, rig *issueReconcileRig, key string, inBacklog bool) intake.DispatchIssue {
	t.Helper()
	fact := rig.client.move(t, key, "ancestor_in_backlog", func(summary *dispatch.IssueSummary) { summary.AncestorInBacklog = &inBacklog })
	fact.AncestorInBacklog = &inBacklog
	return fact
}

// A person's done on a root whose Dispatch backlog stopped its writers closes it as any done does:
// the root lingers at done, and the stop's episode ends, so no return through the admission line
// is owed. The backlog observation decides only the stop and the return; it does not swallow a
// later move out of the workflow.
func TestAPersonsDoneAfterADispatchBacklogStopClosesTheRoot(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.deliver(t, "backlog", statusMove(t, rig, reconcileRunning, "backlog"))
	if episode := backlogEpisodeOf(t, rig.w.pool, reconcileRunning); episode.at == nil || episode.stopped {
		t.Fatalf("fixture: the backlog of %s opened the episode %+v, want an open stop", reconcileRunning, episode)
	}
	if ran := runBacklogStops(t, rig, reconcileRunning); ran != 1 {
		t.Fatalf("fixture: %d backlog stops of %s ran, want one", ran, reconcileRunning)
	}
	if episode := backlogEpisodeOf(t, rig.w.pool, reconcileRunning); episode.at == nil || !episode.stopped {
		t.Fatalf("fixture: %s after its stop ran holds the episode %+v, want its writers stopped", reconcileRunning, episode)
	}

	rig.deliver(t, "done", statusMove(t, rig, reconcileRunning, record.DoneStatus))

	if got := viewOf(t, rig.w.pool, reconcileRunning); got.Phase != phase.Done || !got.Lingers {
		t.Fatalf("a person's done after the backlog stop leaves %s at %+v, want it closed and lingering", reconcileRunning, got)
	}
	if episode := backlogEpisodeOf(t, rig.w.pool, reconcileRunning); episode.at != nil || episode.stopped {
		t.Fatalf("a person's done after the backlog stop leaves %s the episode %+v, want it ended", reconcileRunning, episode)
	}
}

// A person's done that lands while the backlog stop is still owed closes the root at once too, and
// the stop still runs to end its writers: once it has, the episode ends, since Dispatch no longer
// shows the issue anywhere it could return from.
func TestAPersonsDoneWhileADispatchBacklogStopIsPendingClosesTheRoot(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.deliver(t, "backlog", statusMove(t, rig, reconcileRunning, "backlog"))

	rig.deliver(t, "done", statusMove(t, rig, reconcileRunning, record.DoneStatus))

	if got := viewOf(t, rig.w.pool, reconcileRunning); got.Phase != phase.Done || !got.Lingers {
		t.Fatalf("a person's done while the backlog stop is owed leaves %s at %+v, want it closed and lingering", reconcileRunning, got)
	}
	if episode := backlogEpisodeOf(t, rig.w.pool, reconcileRunning); episode.at == nil || episode.stopped {
		t.Fatalf("a person's done before the backlog stop ran leaves %s the episode %+v, want the stop still owed", reconcileRunning, episode)
	}
	if ran := runBacklogStops(t, rig, reconcileRunning); ran != 1 {
		t.Fatalf("%d backlog stops of %s ran after its done, want the one still owed", ran, reconcileRunning)
	}
	if episode := backlogEpisodeOf(t, rig.w.pool, reconcileRunning); episode.at != nil || episode.stopped {
		t.Fatalf("the backlog stop of %s, run after its done, leaves the episode %+v, want it ended", reconcileRunning, episode)
	}
}

// seedBacklogMember records backlogMember as a member of reconcileRunning's tree, as the stand-in
// Dispatch shows it too, and answers the root's key.
func seedBacklogMember(t *testing.T, rig *issueReconcileRig) string {
	t.Helper()
	root := reconcileRunning
	putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: backlogMember, Tree: root, Parent: &root, Project: "CAPTURE",
		Title: backlogMember, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C",
		LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: backlogMember, ResolvedRepo: "acme/widgets", Title: backlogMember,
		Status: "in_progress", Parent: &root, Rank: "C", LastSeq: 1})
	return root
}

// A person who moves a stopped root from backlog to icebox takes it out of the workflow, and its
// tree lingers. Dispatch then shows its members no ancestor in backlog, but their tree runs no more,
// so a stopped member returns into none of it: it takes no slot and no start, and keeps its stopped
// episode for the day its tree is opened again.
func TestIceboxOnAStoppedRootReturnsNoMemberIntoItsLingeringTree(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	root := seedBacklogMember(t, rig)
	// The waiting root leaves the line first, so a slot the stops free is free for the member.
	rig.deliver(t, "waiting-icebox", statusMove(t, rig, reconcileWaiting, "icebox"))

	rig.deliver(t, "root-backlog", statusMove(t, rig, root, "backlog"))
	rig.deliver(t, "member-ancestor-backlog", ancestorMove(t, rig, backlogMember, true))
	if ran := runBacklogStops(t, rig, root) + runBacklogStops(t, rig, backlogMember); ran != 2 {
		t.Fatalf("fixture: %d backlog stops ran, want the root's and the member's", ran)
	}
	for _, key := range []string{root, backlogMember} {
		if episode := backlogEpisodeOf(t, rig.w.pool, key); episode.at == nil || !episode.stopped {
			t.Fatalf("fixture: %s after its stop ran holds the episode %+v, want its writers stopped", key, episode)
		}
	}
	if got := viewOf(t, rig.w.pool, root); got.Slot {
		t.Fatalf("fixture: %s keeps its slot after its stop: %+v", root, got)
	}

	rig.deliver(t, "root-icebox", statusMove(t, rig, root, "icebox"))
	if got := viewOf(t, rig.w.pool, root); !got.Lingers {
		t.Fatalf("fixture: %s after a person's icebox stands at %+v, want its tree lingering", root, got)
	}
	rig.deliver(t, "member-ancestor-icebox", ancestorMove(t, rig, backlogMember, false))

	episode := backlogEpisodeOf(t, rig.w.pool, backlogMember)
	if episode.ancestor {
		t.Fatalf("fixture: %s still records an ancestor in backlog after Dispatch showed none", backlogMember)
	}
	if episode.at == nil || !episode.stopped {
		t.Fatalf("%s returned into the lingering tree of %s: its episode is %+v, want it still stopped", backlogMember, root, episode)
	}
	if got := viewOf(t, rig.w.pool, backlogMember); got.Slot {
		t.Fatalf("%s holds a slot in the lingering tree of %s: %+v", backlogMember, root, got)
	}
	if starts := entryStartRows(t, rig.w.pool, backlogMember); len(starts) != 0 {
		t.Fatalf("%s was queued %d starts in the lingering tree of %s, want none", backlogMember, len(starts), root)
	}
}

// A change of the links of an issue whose ancestor stands in backlog reaches the record while the
// issue stays stopped: the backlog observation runs after the links are taken, not in their place.
func TestALinkChangeUnderAnAncestorInBacklogIsTaken(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.deliver(t, "ancestor-backlog", ancestorMove(t, rig, reconcileRunning, true))
	before := backlogEpisodeOf(t, rig.w.pool, reconcileRunning)
	if before.at == nil || !before.ancestor {
		t.Fatalf("fixture: an ancestor's backlog leaves %s the episode %+v, want a stop under the ancestor", reconcileRunning, before)
	}

	rig.client.links = map[string][]dispatch.IssueLink{reconcileRunning: {{URL: "https://github.com/acme/widgets/pull/42", Kind: "github_pr"}}}
	inBacklog := true
	linked := rig.client.move(t, reconcileRunning, "external_links", func(*dispatch.IssueSummary) {})
	linked.AncestorInBacklog = &inBacklog
	if !linked.LinksKnown || len(linked.Links) != 1 {
		t.Fatalf("fixture: the link event of %s carries the links %+v (known %t), want the one pull request", reconcileRunning, linked.Links, linked.LinksKnown)
	}
	rig.deliver(t, "links", linked)

	var links []record.PullRequestLink
	seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		var err error
		links, err = records.PullRequestLinksOf(ctx, tx, reconcileRunning)
		return err
	})
	if !slices.ContainsFunc(links, func(link record.PullRequestLink) bool { return link.Repo == "acme/widgets" && link.Number == 42 }) {
		t.Fatalf("the links of %s under an ancestor in backlog = %+v, want acme/widgets#42 taken", reconcileRunning, links)
	}
	if after := backlogEpisodeOf(t, rig.w.pool, reconcileRunning); after.at == nil || !after.at.Equal(*before.at) || !after.ancestor {
		t.Fatalf("the link change moved the backlog stop of %s: before %+v, after %+v", reconcileRunning, before, after)
	}
}

// A fact the engine consumes before it observes the backlog still records the ancestor bit it
// carries, and the stop that bit asks for is queued. Here the fact is a stale hand-over's todo (the
// workflow's rejectStaleHandover): a daemon-authored todo written for a closed tree whose root has
// come back, which the engine consumes, keeping the member in its live tree. Dispatch sends the bit
// on the event of the change that set it and on no later one, so a consumed event that dropped it
// would leave the member at work under an ancestor in backlog, with nothing to stop it.
func TestAConsumedStaleHandOverStillQueuesTheAncestorsBacklogStop(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	root := seedBacklogMember(t, rig)
	handOver := func() *record.Handover {
		t.Helper()
		var found *record.Handover
		seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			var err error
			found, err = records.Handover(ctx, tx, backlogMember)
			return err
		})
		return found
	}
	seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutHandover(ctx, tx, record.Handover{Issue: backlogMember, Tree: root, Generation: 1})
	})
	if handOver() == nil {
		t.Fatalf("fixture: %s holds no hand-over fence", backlogMember)
	}

	inBacklog := true
	stale := rig.client.move(t, backlogMember, "status", func(summary *dispatch.IssueSummary) {
		summary.Status, summary.HandedOver = "todo", true
	})
	// The daemon wrote this todo (a hand-over's status write), so its event is the daemon's own.
	stale.DaemonActor, stale.PersonActor, stale.AncestorInBacklog = true, "", &inBacklog
	if stale.Status != "todo" || !stale.HandedOver {
		t.Fatalf("fixture: the stale hand-over's event of %s shows %s (handed over %t), want a labelled todo", backlogMember, stale.Status, stale.HandedOver)
	}
	rig.deliver(t, "stale-handover", stale)

	// The event took the hand-over's path: the engine consumed it and deleted the fence.
	if handOver() != nil {
		t.Fatalf("fixture: the stale hand-over's todo left the fence of %s in place; this case proves nothing of a consumed fact", backlogMember)
	}
	episode := backlogEpisodeOf(t, rig.w.pool, backlogMember)
	if !episode.ancestor || episode.at == nil || episode.stopped {
		t.Fatalf("the consumed stale hand-over of %s carrying an ancestor in backlog leaves the episode %+v, want the bit recorded and a stop open",
			backlogMember, episode)
	}
	if queued := queuedBacklogStops(t, rig.w.pool, backlogMember); len(queued) != 1 {
		t.Fatalf("the consumed stale hand-over of %s queued %d backlog stops, want the ancestor's one", backlogMember, len(queued))
	}
	if got := viewOf(t, rig.w.pool, backlogMember); got.Phase != phase.Implementing {
		t.Fatalf("%s after the consumed stale hand-over stands at %+v, want its place kept", backlogMember, got)
	}
}
