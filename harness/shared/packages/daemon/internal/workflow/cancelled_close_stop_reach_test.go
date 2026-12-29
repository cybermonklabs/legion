package workflow

import (
	"encoding/json"
	"sort"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The daemon half of 8b: a child its managing parent cancelled, with open descendants in the
// child's own project. The cancelled close itself (leaveCancelledChild) ends the child's own work
// and asks to close the sessions of the parent's tree members beneath it, but leaves every
// descendant's record in the workflow and walks no tree beneath it. So the open descendants stop
// only through the stop notifications Dispatch's fan-out sends for cause=cancelled. Each
// notification is fed here as the wire bytes the producer writes (the field names are the ones
// issue_stop_fanout_test.go pins as literals), decoded by intake.DecodeDispatchEvent and applied
// through intake.ApplyFact, so it reaches stopReached as a delivered event does. What this does
// not cover is the broker and the consumer between Dispatch and DecodeDispatchEvent.
//
// stopReached ignores a stop for an issue out of the workflow, so on this tree the checks on the
// closed LEGION-302 and the held LEGION-304 cannot fail even if a stop reached them. What keeps
// LEGION-302 un-notified is the producer's recipient set (TestAFoldNotifiesEveryOpenDescendantOfItsOwnProject).
// LEGION-304 stands for a descendant a person already stopped; it is not work another team holds.
// The recorded stop on such an issue is TestAStopDeliveredWhileTheChildIsStoppedIsRecordedAndChangesNothing,
// which passes only with E6's receiver repair and so is not green on this base.
//
//	LEGION-208 parent (root, awaiting its children)
//	└── LEGION-209 the cancelled child (a member of the parent's tree)
//	    ├── LEGION-210 a member of the parent's tree       notified
//	    ├── LEGION-300 a tree of its own                   notified
//	    │   └── LEGION-301 a tree of its own               notified, and reached first by LEGION-300's walk
//	    ├── LEGION-302 closed                              passed through, not notified
//	    │   └── LEGION-303 a tree of its own               notified
//	    └── LEGION-304 already stopped by a person         notified, holds its own stop
//	LEGION-400 another tree                                untouched
const (
	ccMember      = "LEGION-210"
	ccOpen        = "LEGION-300"
	ccUnderOpen   = "LEGION-301"
	ccClosed      = "LEGION-302"
	ccUnderClosed = "LEGION-303"
	ccHeld        = "LEGION-304"
	ccOutside     = "LEGION-400"
)

// ccNotified is the recipient set the fan-out writes for this tree with cause=cancelled, in the key
// order it queues them: every open descendant, since a cancelled close covers no row.
// TestAFoldNotifiesEveryOpenDescendantOfItsOwnProject pins the same shape at the producer.
var ccNotified = []string{ccMember, ccOpen, ccUnderOpen, ccUnderClosed, ccHeld}

func ccSeed(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	waitingParent(t, pool)
	seedMirrorChild(t, pool, cwChild, record.DoneStatus, cwParent)
	cwSeedLocalChild(t, pool, cwChild, phase.Implementing)
	seedWorkingClaim(t, pool, cwChild, cwParent)
	for _, seeded := range []struct{ key, tree, parent, rank string }{
		{ccMember, cwParent, cwChild, "W"},
		{ccOpen, ccOpen, cwChild, "X"},
		{ccUnderOpen, ccUnderOpen, ccOpen, "Y"},
		{ccUnderClosed, ccUnderClosed, ccClosed, "Z"},
		{ccOutside, ccOutside, "", "U"},
	} {
		issue := record.Issue{Key: seeded.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: seeded.tree, Project: "LEGION", Title: seeded.key, Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", Rank: seeded.rank, LastDispatchSeq: 1}
		if seeded.parent != "" {
			parent := seeded.parent
			issue.Parent = &parent
		}
		seedAt(t, pool, issue, phase.Implementing)
		seedWorkingClaim(t, pool, seeded.key, seeded.tree)
	}
	closedParent, heldParent := cwChild, cwChild
	seedAt(t, pool, record.Issue{Key: ccClosed, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: ccClosed, Parent: &closedParent, Project: "LEGION", Title: ccClosed, Phase: phase.Done, Generation: 1,
		Status: record.DoneStatus, Rank: "T", LastDispatchSeq: 1}, phase.Done)
	seedAt(t, pool, record.Issue{Key: ccHeld, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: ccHeld, Parent: &heldParent, Project: "LEGION", Title: ccHeld, Phase: phase.Done, Generation: 1,
		Status: "backlog", Rank: "S", LastDispatchSeq: 1}, phase.Done)
	if _, err := pool.Exec(t.Context(), `update issues set stopped_by = $1 where key = $1`, ccHeld); err != nil {
		t.Fatalf("seed the person's stop of %s: %v", ccHeld, err)
	}
}

// ccStopEvent is the Dispatch event the fan-out writes on a recipient: on the recipient's own
// issue, naming the cancelled child and the sequence of its close.
func ccStopEvent(t *testing.T, id int, recipient string, bySeq int64) []byte {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"id": id, "issue_key": recipient, "seq": 2, "type": "issue.stopped", "notify": true,
		"created_at": "2026-12-27T12:00:00Z", "actor": map[string]any{"kind": "user", "id": "smoke"},
		"payload": map[string]any{"by": cwChild, "by_seq": bySeq, "cause": "cancelled"},
	})
	if err != nil {
		t.Fatalf("encode the stop of %s: %v", recipient, err)
	}
	return encoded
}

// ccClaimEnds lists the supervise requests that end work, every op but a start, per issue and the
// claim target superviseIssueClaims addresses: the role and, where it has one, the claim token.
func ccClaimEnds(t *testing.T, pool *pgxpool.Pool, keys []string) map[string][]string {
	t.Helper()
	ends := map[string][]string{}
	for _, key := range keys {
		for _, row := range issueOutboxOf(t, pool, key, "supervise") {
			request := decodeSupervise(t, row)
			if request.Op == "start" {
				continue
			}
			at := key + "/" + string(request.Role) + "/" + string(request.Claim)
			ends[at] = append(ends[at], string(request.Op))
		}
	}
	return ends
}

// ccStopsSeen lists the stops the daemon applied to issue, as by_key@by_seq: one row per stopping
// issue in issue_stops_seen, which stopReached claims before it applies a stop. The table's key is
// (issue, by_key), so a count of rows cannot show one source applied twice; the row's source and
// sequence show which stop applied.
func ccStopsSeen(t *testing.T, pool *pgxpool.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select by_key || '@' || by_seq from issue_stops_seen where issue = $1 order by by_key", issue)
	if err != nil {
		t.Fatalf("read the stops seen on %s: %v", issue, err)
	}
	seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the stops seen on %s: %v", issue, err)
	}
	return seen
}

// ccOutboxRows counts every outbox row of issue, of any kind.
func ccOutboxRows(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), "select count(*) from outbox where issue = $1", issue).Scan(&n); err != nil {
		t.Fatalf("count the outbox rows of %s: %v", issue, err)
	}
	return n
}

// TestACancelledCloseStopsTheChildsWorkAndEveryOpenDescendantOfItsProject is 8b's daemon proof.
func TestACancelledCloseStopsTheChildsWorkAndEveryOpenDescendantOfItsProject(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ccSeed(t, pool)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	all := []string{cwParent, cwChild, ccMember, ccOpen, ccUnderOpen, ccClosed, ccUnderClosed, ccHeld, ccOutside}

	apply("cancelled-close", cancelledChildClose(2))
	afterClose := ccClaimEnds(t, pool, all)
	heldRows, outsideRows := ccOutboxRows(t, pool, ccHeld), ccOutboxRows(t, pool, ccOutside)
	for _, key := range all {
		got := issueRecord(t, pool, key)
		t.Logf("MEASURED: after the close alone, %s stands %s/%s in the workflow %v, stopped by %q",
			key, got.Phase, got.Status, record.InWorkflow(*got), got.StoppedBy)
	}

	var underOpenAfterItsParent *record.Issue
	for i, recipient := range ccNotified {
		fact, _, err := intake.DecodeDispatchEvent("LEGION", recipient, ccStopEvent(t, 500+i, recipient, 2))
		if err != nil {
			t.Fatalf("decode the stop of %s: %v", recipient, err)
		}
		if _, ok := fact.(intake.StopReached); !ok {
			t.Fatalf("the stop of %s decoded as %#v, want intake.StopReached", recipient, fact)
		}
		apply("stop-"+recipient, fact)
		if recipient == ccOpen {
			// Read before ccUnderOpen's own notice applies, so only ccOpen's walk can have stopped it.
			underOpenAfterItsParent = issueRecord(t, pool, ccUnderOpen)
		}
	}

	// The cancelled child's own work stops: it leaves the workflow at done and its claim is ended.
	if child := issueRecord(t, pool, cwChild); record.InWorkflow(*child) || child.Status != record.DoneStatus {
		t.Errorf("the cancelled %s stands %s/%s, want it out of the workflow at done", cwChild, child.Phase, child.Status)
	}
	if len(superviseRowsOf(t, pool, cwChild, "issue_close")) == 0 {
		t.Errorf("the cancelled %s has no request that ends its claim", cwChild)
	}
	// Every open descendant of its project stops, the one beneath the closed child included, and
	// each, with the issue beneath a notified one, has a request that ends its sessions.
	for _, key := range []string{ccMember, ccOpen, ccUnderClosed} {
		if got := issueRecord(t, pool, key); got.StoppedBy != cwChild || record.InWorkflow(*got) {
			t.Errorf("%s beneath the cancelled %s stands %s/%s stopped by %q, want it out of the workflow, stopped by %s",
				key, cwChild, got.Phase, got.Status, got.StoppedBy, cwChild)
		}
	}
	ends := ccClaimEnds(t, pool, all)
	for _, key := range []string{ccMember, ccOpen, ccUnderOpen, ccUnderClosed} {
		ended := 0
		for at, ops := range ends {
			if len(at) > len(key) && at[:len(key)+1] == key+"/" {
				ended += len(ops)
			}
		}
		if ended == 0 {
			t.Errorf("%s beneath the cancelled %s has no request that ends its sessions", key, cwChild)
		}
	}
	if got := underOpenAfterItsParent; got == nil || got.StoppedBy == "" || record.InWorkflow(*got) {
		t.Errorf("%s beneath %s, read after %s's notice and before its own, stands %+v, want it reached by %s's walk and stopped",
			ccUnderOpen, ccOpen, ccOpen, got, ccOpen)
	}
	if got := issueRecord(t, pool, ccUnderOpen); got.StoppedBy == "" || record.InWorkflow(*got) {
		t.Errorf("%s stands %s/%s stopped by %q after every notification, want it stopped", ccUnderOpen, got.Phase, got.Status, got.StoppedBy)
	}
	// No stop for the closed intermediate, the parent, another tree or a descendant a person holds.
	if got := issueRecord(t, pool, ccClosed); got.StoppedBy != "" || got.Phase != phase.Done || got.Status != record.DoneStatus {
		t.Errorf("the closed %s stands %s/%s stopped by %q, want it left done with no stop", ccClosed, got.Phase, got.Status, got.StoppedBy)
	}
	if got := issueRecord(t, pool, cwParent); got.StoppedBy != "" || !record.InWorkflow(*got) {
		t.Errorf("the parent %s stands %s/%s stopped by %q, want it in the workflow with no stop", cwParent, got.Phase, got.Status, got.StoppedBy)
	}
	if got := issueRecord(t, pool, ccOutside); got.StoppedBy != "" || got.Phase != phase.Implementing || got.Status != "in_progress" {
		t.Errorf("%s of another tree stands %s/%s stopped by %q, want it untouched", ccOutside, got.Phase, got.Status, got.StoppedBy)
	}
	if got := issueRecord(t, pool, ccHeld); got.StoppedBy != ccHeld || got.Phase != phase.Done || got.Status != "backlog" {
		t.Errorf("the held %s stands %s/%s stopped by %q, want its own stop and state kept", ccHeld, got.Phase, got.Status, got.StoppedBy)
	}
	if got := ccOutboxRows(t, pool, ccHeld); got != heldRows {
		t.Errorf("the stop delivered to the held %s queued %d outbox rows, want none", ccHeld, got-heldRows)
	}
	if got := ccOutboxRows(t, pool, ccOutside); got != outsideRows {
		t.Errorf("%s of another tree gained %d outbox rows, want none", ccOutside, got-outsideRows)
	}

	// The stops the daemon applied, by source and sequence. Each notified issue still in the workflow
	// applies the one stop its notification carried, from the cancelled child at its close's
	// sequence. The parent and another tree apply none. The rest are logged: ccUnderOpen was out of
	// the workflow when its own notice came, and the held and closed issues are out of it already.
	want := cwChild + "@2"
	for _, key := range all {
		t.Logf("MEASURED: %s has stops seen %v", key, ccStopsSeen(t, pool, key))
	}
	for _, key := range []string{ccMember, ccOpen, ccUnderClosed} {
		if seen := ccStopsSeen(t, pool, key); len(seen) != 1 || seen[0] != want {
			t.Errorf("%s has stops seen %v, want exactly [%s], the one its notification carried", key, seen, want)
		}
	}
	for _, key := range []string{cwParent, ccOutside} {
		if seen := ccStopsSeen(t, pool, key); len(seen) != 0 {
			t.Errorf("%s has stops seen %v, want none", key, seen)
		}
	}

	// The sessions: each claim target has at most one request that ends it, across the close and
	// every notification. The exception is measured and reported, not asserted: the cancelled
	// close's leaveCancelledChild already asks to close the sessions of its own tree's members
	// beneath it (ccMember) while leaving their records in the workflow, so the notification that
	// takes ccMember out of the workflow asks to end those sessions a second time.
	ends = ccClaimEnds(t, pool, all)
	keys := make([]string, 0, len(ends))
	for at := range ends {
		keys = append(keys, at)
	}
	sort.Strings(keys)
	for _, at := range keys {
		t.Logf("MEASURED: session ends of %s: after the close %v, after the notifications %v", at, afterClose[at], ends[at])
		if len(ends[at]) > 1 && at[:len(ccMember)+1] != ccMember+"/" {
			t.Errorf("the claim target %s was ended %d times (%v), want once", at, len(ends[at]), ends[at])
		}
	}
}
