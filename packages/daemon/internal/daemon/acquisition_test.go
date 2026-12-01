package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// handOff runs w's read of handed-off issues (readHandedOff) for issue, as the handoff route's hook
// queues it (handoffCompleted), until the read ends or the test does.
func handOff(t *testing.T, w *workflowRuntime, issue string) {
	t.Helper()
	if w.handedOff == nil {
		w.handedOff = newWakeSet[string]()
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go w.readHandedOff(ctx)
	w.handoffCompleted(issue)
}

// A handoff's read that finds GitHub still computing the head's merge state climbs the ladder the
// merge-state read climbs, as the start read's does (INFRA-3164's R-ladder,
// dispatch://INFRA-3164/spec#b-r-handoff-ladder), so a head that conflicts is read until GitHub
// answers, whatever phase the handoff leaves the issue in.
func TestAHandoffReadThatFindsGitHubComputingClimbsTheLadder(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, captureInTesting, func(read int32) pullAnswer {
		if read == 1 {
			return unknownPull
		}
		return conflictingPull
	})
	handOff(t, rig.w, "CAPTURE-1")
	testwait.Eventually(t, "the handoff's read to queue a ladder of reads", func() bool {
		_, waiting := ladders(rig.w)
		return rig.reads.Load() >= 1 && waiting == 1
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go rig.w.readMergeStates(ctx)
	testwait.Eventually(t, "the ladder to read GitHub's dirty answer", func() bool {
		_, pr := capturePhase(t, rig.pool)
		return pr.MergeState == record.MergeStateDirty
	})
}

// A handoff's read that fails with an open pull request recorded hands the head to the reads of its
// base, as the start read's does (startReadFailed): nothing else would read it again until the next
// handoff.
func TestAHandoffReadThatFailsHandsTheHeadToItsBase(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, captureInTesting, func(read int32) pullAnswer {
		if read == 1 {
			return unavailablePull
		}
		return cleanPull
	})
	// The reads of a base follow a head on the base the record names.
	if _, err := rig.pool.Exec(context.Background(), `update pull_requests set base = 'main' where issue = 'CAPTURE-1'`); err != nil {
		t.Fatalf("record the base: %v", err)
	}
	handOff(t, rig.w, "CAPTURE-1")
	testwait.Eventually(t, "the failed handoff read to hand the head to its base's reads", func() bool {
		_, waiting := ladders(rig.w)
		return rig.reads.Load() >= 1 && waiting >= 1
	})
}

// acquisitions is every acquisition row the outbox holds for CAPTURE-1, oldest first, with its
// attempts and due time.
func acquisitions(t *testing.T, pool *store.Pool) []queuedAcquisition {
	t.Helper()
	// A head the read records arms its own check-start read (workflow's armCheckStart), which is no
	// acquisition.
	rows, err := pool.Query(context.Background(), `select payload, attempts, next_at from outbox where kind = $1 and issue = 'CAPTURE-1'
		and payload->>'what' = $2 order by id`, string(record.OutboxKindStallRead), string(record.StallReadAcquire))
	if err != nil {
		t.Fatalf("read the acquisitions: %v", err)
	}
	defer rows.Close()
	var got []queuedAcquisition
	for rows.Next() {
		var payload []byte
		var row queuedAcquisition
		if err := rows.Scan(&payload, &row.attempts, &row.due); err != nil {
			t.Fatalf("scan an acquisition: %v", err)
		}
		if err := json.Unmarshal(payload, &row.read); err != nil {
			t.Fatalf("decode an acquisition: %v", err)
		}
		got = append(got, row)
	}
	return got
}

type queuedAcquisition struct {
	read     record.StallRead
	attempts int
	due      time.Time
}

// readUnavailableNotices is the body of each architect notice of kind pull-request-read-unavailable
// the outbox holds for CAPTURE-1.
func readUnavailableNotices(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload->>'reason' from outbox where kind = 'notice' and issue = 'CAPTURE-1'
		and payload->>'kind' = 'pull-request-read-unavailable' order by id`)
	if err != nil {
		t.Fatalf("read the notices: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatalf("scan a notice: %v", err)
		}
		got = append(got, reason)
	}
	return got
}

// unavailableGitHub is a GitHub that answers 502 to every request until up is set, and then lists
// pull request 86 open on CAPTURE-1's branch at handoff, with that pull request clean.
func unavailableGitHub(t *testing.T, up *atomic.Bool, calls *atomic.Int32) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !up.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"message":"Server Error"}`))
			return
		}
		pull := `{"number":86,"state":"open","html_url":"https://github.com/acme/widgets/pull/86","updated_at":"2026-11-29T20:00:00Z","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"handoff"},"mergeable":true,"mergeable_state":"clean"}`
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls":
			_, _ = w.Write([]byte("[" + pull + "]"))
		case "/repos/acme/widgets/pulls/86":
			_, _ = w.Write([]byte(pull))
		case "/repos/acme/widgets/pulls/86/reviews":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}})
}

// A handoff's read that fails while the record holds no open pull request knows no head to hand to
// a base, so it owes the issue an acquisition: one durable row, due at once, that names no pull
// request and no head and keeps the time of the first failure. A second failed handoff coalesces
// into it.
func TestAHandoffReadThatFailsWithNoPullRequestOwesAnAcquisition(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	var up atomic.Bool
	var calls atomic.Int32
	w := readRuntime(pool, unavailableGitHub(t, &up, &calls), quietLogger())
	handOff(t, w, "CAPTURE-1")
	testwait.Eventually(t, "the failed handoff read to owe an acquisition", func() bool { return len(acquisitions(t, pool)) == 1 })
	first := acquisitions(t, pool)[0]
	w.handoffCompleted("CAPTURE-1")
	testwait.Eventually(t, "the second handoff read to fail", func() bool { return calls.Load() >= 2 })
	got := acquisitions(t, pool)
	if len(got) != 1 || got[0].read.What != record.StallReadAcquire || got[0].read.Head != "" || got[0].read.Number != 0 ||
		!got[0].read.Since.Equal(first.read.Since) {
		t.Fatalf("acquisitions = %+v, want one acquisition with no head that keeps its first failure %s", got, first.read.Since)
	}
}

// An acquisition reads the issue's pull request on the outbox, again after each failure, and holds
// its first failure's time across every attempt. Once thirty minutes have passed since then with no
// read finding the pull request, the owning architect is told once, naming no head, and the reads
// go on; a read that finds the pull request records it and ends the acquisition, with no second
// notice.
func TestAnAcquisitionTellsTheArchitectOnceAtItsBoundAndEndsOnARead(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	var up atomic.Bool
	var calls atomic.Int32
	w := readRuntime(pool, unavailableGitHub(t, &up, &calls), quietLogger())
	runner := secondReadRunner(w)
	runner.readIssue = w.readIssuePullRequest
	since := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow("CAPTURE-1", record.StallRead{What: record.StallReadAcquire, Since: since}, since)
		if err != nil {
			return err
		}
		return runner.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the acquisition: %v", err)
	}
	runAt(t, runner, since.Add(time.Minute))
	got := acquisitions(t, pool)
	if len(got) != 1 || got[0].attempts != 1 || !got[0].due.After(since.Add(time.Minute)) || len(readUnavailableNotices(t, pool)) != 0 {
		t.Fatalf("after a failed attempt a minute in, acquisitions %+v and notices %q; want the acquisition due again and no notice", got, readUnavailableNotices(t, pool))
	}
	if bound := since.Add(30 * time.Minute); got[0].due.After(bound) {
		t.Fatalf("the acquisition is due again at %s, past its bound %s", got[0].due, bound)
	}
	runAt(t, runner, since.Add(30*time.Minute))
	runAt(t, runner, since.Add(45*time.Minute))
	notices := readUnavailableNotices(t, pool)
	if len(notices) != 1 || len(acquisitions(t, pool)) != 1 {
		t.Fatalf("after the bound, notices %q and acquisitions %+v; want one notice and the acquisition still reading", notices, acquisitions(t, pool))
	}
	up.Store(true)
	runAt(t, runner, since.Add(time.Hour))
	if _, pr := capturePhase(t, pool); pr == nil || pr.Number != 86 || pr.HeadSHA != "handoff" {
		t.Fatalf("after a read that found the pull request the record holds %+v, want #86 at handoff", pr)
	}
	if got := acquisitions(t, pool); len(got) != 0 || len(readUnavailableNotices(t, pool)) != 1 {
		t.Fatalf("after the read that found it, acquisitions %+v and notices %q; want none and the one notice", got, readUnavailableNotices(t, pool))
	}
}

// barrierRecords is a record.Store whose QueuedStallRead counts each caller that reaches it and
// holds it until release closes, so two callers can be made to meet at the existence check.
type barrierRecords struct {
	record.Store
	arrived atomic.Int32
	release chan struct{}
}

func (b *barrierRecords) QueuedStallRead(ctx context.Context, tx pgx.Tx, issue string, what record.StallReadWhat, head string, since time.Time, basis string, afterRow int64) (bool, error) {
	b.arrived.Add(1)
	<-b.release
	return b.Store.QueuedStallRead(ctx, tx, issue, what, head, since, basis, afterRow)
}

// A start read and a handoff read that fail at once, each on a goroutine of its own, owe one
// acquisition, not two: the check for a queued acquisition and its insert run under the lock every
// fact applies under, so the second caller reads the first's row. Two rows would read from two
// first failures, and each would tell the architect of one outage at its bound. The barrier holds
// the first caller at the check until the second has reached it too, or waits on the lock.
func TestTwoFailedReadsAtOnceOweOneAcquisition(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	var up atomic.Bool
	var calls atomic.Int32
	w := readRuntime(pool, unavailableGitHub(t, &up, &calls), quietLogger())
	barrier := &barrierRecords{Store: w.records, release: make(chan struct{})}
	w.records = barrier
	done := make(chan struct{}, 2)
	for range 2 {
		go func() {
			w.oweAcquisition(context.Background(), "CAPTURE-1")
			done <- struct{}{}
		}()
	}
	testwait.Eventually(t, "both callers at the check, or the second waiting on the first's lock", func() bool {
		if barrier.arrived.Load() == 2 {
			return true
		}
		var waiting int
		if err := pool.QueryRow(context.Background(), "select count(*) from pg_stat_activity where datname = current_database() and "+
			lockwaittest.Waiting).Scan(&waiting); err != nil {
			t.Fatalf("count the backends waiting on a lock: %v", err)
		}
		return barrier.arrived.Load() == 1 && waiting == 1
	})
	close(barrier.release)
	testwait.Receive(t, "the first caller's end", done)
	testwait.Receive(t, "the second caller's end", done)
	if got := acquisitions(t, pool); len(got) != 1 {
		t.Fatalf("acquisitions after two failed reads at once = %+v, want one", got)
	}
}

// A start read that fails for a head with no null and no conflict recorded opens the head's unread
// interval (workflow's mergeStallAfterFailure) and queues its bound; the bound's row, run at the
// bound, tells the phase owner the merge state could not be read, though no read and no other fact
// came.
func TestAFailedReadOpensAnUnreadIntervalThatItsBoundTells(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return unavailablePull })
	if _, err := rig.pool.Exec(context.Background(), `update pull_requests set base = 'main' where issue = 'CAPTURE-1'`); err != nil {
		t.Fatalf("record the base: %v", err)
	}
	rig.w.readIssuesAtStart(context.Background())
	_, pr := capturePhase(t, rig.pool)
	if pr.MergeStall.UnreadSince.IsZero() {
		t.Fatalf("after a failed start read the merge stall is %+v, want an unread interval", pr.MergeStall)
	}
	// The engine reads the wall clock, so the interval is moved half an hour into the past and its
	// bound's row made due now, as half an hour of failed reads would leave them.
	if _, err := rig.pool.Exec(context.Background(), `update pull_requests set merge_stall = jsonb_set(merge_stall, '{unreadSince}',
		to_jsonb(now() - interval '31 minutes')) where issue = 'CAPTURE-1'`); err != nil {
		t.Fatalf("age the unread interval: %v", err)
	}
	if _, err := rig.pool.Exec(context.Background(), `update outbox set next_at = now() - interval '1 second' where kind = $1 and issue = 'CAPTURE-1'
		and payload->>'what' = $2`, string(record.OutboxKindStallRead), string(record.StallReadMergeBound)); err != nil {
		t.Fatalf("make the bound due: %v", err)
	}
	runAt(t, rig.runner, time.Now())
	_, pr = capturePhase(t, rig.pool)
	if len(pr.StallNotices) != 1 || pr.StallNotices[0].Cause != record.StallMergeStateUnread {
		t.Fatalf("after the bound the stalls are %+v, want merge-state-unread", pr.StallNotices)
	}
}
