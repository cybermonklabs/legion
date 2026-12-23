//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	leftReadsLeaveLine    = "workflow: issue left the workflow"
	leftReadsDropLine     = "workflow: an issue that left the workflow drops the read of its checks that waits to run; nothing reads it"
	leftReadsFinishedLine = "outbox close read finishes after its failed read: nothing reads its issue's checks now"
	leftReadsEndedLine    = "outbox close read ended"
	leftReadsStartsLine   = "outbox close read starts"
)

const (
	leftReadsDeadline       = 10 * time.Second
	leftReadsRealControls   = 2
	leftReadsHeldLeast      = 9 * time.Second
	leftReadsHeldMost       = 12 * time.Second
	leftReadsTimeOutWithin  = time.Minute
	leftReadsLeaveWithin    = time.Minute
	leftReadsGoneWithin     = 15 * time.Second
	leftReadsQuietFor       = 150 * time.Second
	leftReadsFailures       = 8
	leftReadsFailuresWithin = 8 * time.Minute
	leftReadsPastAMinute    = 120 * time.Second
	leftReadsSettle         = 15 * time.Second
	leftReadsPoll           = testwait.Poll
)

// A distinct interval lets the driver wait for Run to rearm the sweep after
// it has woken the lanes. A timer callback returning only means it sent a wake.
const leftReadsSweep = outboxLease - time.Nanosecond

type leftReadsOutboxClock struct {
	*clocktest.Fake
	sweepDue atomic.Int64
}

func (c *leftReadsOutboxClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	timer := c.Fake.AfterFunc(d, f)
	if d == leftReadsSweep {
		c.sweepDue.Store(c.Now().Add(d).UnixNano())
	}
	return timer
}

func (c *leftReadsOutboxClock) At(at time.Time, f func()) supervise.Cancel {
	return c.AfterFunc(at.Sub(c.Now()), f)
}

type leftReadsTimedArrival struct {
	frontArrival
	arrivedAt, endedAt time.Time
}

type leftReadsRowFailed struct{}

type leftReadsProof struct {
	liveProof
	dispatch      *handoffDispatch
	github        *statesGitHub
	front         *dispatchFront
	daemonLog     *recordingLog
	clock         *leftReadsOutboxClock
	lanes         atomic.Int32
	timed         map[string][]leftReadsTimedArrival
	evidence      string
	k1, k2        string
	booted        time.Time
	bootedAtClock time.Time
	leftAtClock   time.Time
	moved, left   map[string]time.Time
	current       string
	failed        []string
}

type leftReadsRow struct {
	id         int64
	kind       string
	attempts   int
	nextAt     time.Time
	leaseUntil *time.Time
	lastError  string
}

func (row leftReadsRow) String() string {
	lease := "none"
	if row.leaseUntil != nil {
		lease = leftReadsStamp(*row.leaseUntil)
	}
	return fmt.Sprintf("id=%d kind=%s attempts=%d next_at=%s lease_until=%s last_error=%q",
		row.id, row.kind, row.attempts, leftReadsStamp(row.nextAt), lease, row.lastError)
}

//nolint:paralleltest // fixtureenv.Live sets the process environment; the first two held reads per issue use the real client deadline.
func TestLeftIssueReadsLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newLeftReadsProof(t)
	r.row("reads-time-out", r.readsTimeOut)
	r.outboxEvidence("before the backlog")
	r.row("backlog", r.backlog)
	r.row("no-reader-no-row", r.noReaderNoRow)
	r.outboxEvidence("after no-reader-no-row")
	r.row("open-check-keeps-its-read", r.openCheckKeepsItsRead)
	r.outboxEvidence("after open-check-keeps-its-read")
	if len(r.failed) > 0 {
		t.Errorf("rows that failed: %s", strings.Join(r.failed, ", "))
	}
}

func newLeftReadsProof(t *testing.T) *leftReadsProof {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/left-issue-reads.sh")
	proof.cfg.Project = "LR" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {ProductionCheck: claim.RoleTester}}
	proof.cfg.Linger = time.Hour
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	r := &leftReadsProof{
		liveProof: proof, moved: map[string]time.Time{}, left: map[string]time.Time{},
		timed: map[string][]leftReadsTimedArrival{},
	}
	r.note("project %s", r.cfg.Project)

	root := proofCheckoutRoot(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		r.evidence = filepath.Dir(daemonLog)
	}
	r.github = startStatesGitHub(t)
	r.dispatch = startStatesDispatch(t, root, natsURL, r.github.url, r.evidence, nil)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.front = newDispatchFront(t, r.dispatch.base)
	r.cfg.DispatchURL = r.front.URL()
	r.dispatch.acceptProofsAt(r.cfg.DispatchURL)
	r.setUpDispatch()
	r.seed()
	for _, key := range r.keys() {
		r.front.hold(leftReadsResults(key))
	}
	if r.evidence != "" {
		t.Cleanup(r.frontEvidence)
	}

	rt := fake.NewRuntime()
	r.clock = &leftReadsOutboxClock{Fake: clocktest.New(time.Now().UTC().Truncate(time.Microsecond))}
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	o.outboxClock, o.outboxSweep = r.clock, leftReadsSweep
	o.outboxLaneCount = func(n int) { r.lanes.Store(int32(n)) }
	var reads [2]atomic.Int32
	paths := [...]string{leftReadsResults(r.k1), leftReadsResults(r.k2)}
	o.workflowDispatchOptions = []dispatch.Option{dispatch.WithRequestClock(func(method, path string) clock.Clock {
		if method == http.MethodGet {
			for i, resultsPath := range paths {
				if path == resultsPath && reads[i].Add(1) > leftReadsRealControls {
					return r.clock.Fake
				}
			}
		}
		return nil
	})}
	r.daemonLog = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, o, slog.New(r.daemonLog))
	r.booted = time.Now()
	r.bootedAtClock = r.clock.Now()
	r.note("Dispatch %s (database of its own, events on %s, GitHub App at the stand-in %s); the front %s holds GET %s and GET %s; daemon booted at dispatch_url %s",
		r.dispatch.base, natsURL, r.github.url, r.front.URL(), leftReadsResults(r.k1), leftReadsResults(r.k2), r.cfg.DispatchURL)
	return r
}

func (r *leftReadsProof) keys() []string { return []string{r.k1, r.k2} }

func leftReadsResults(key string) string { return "/api/v1/issues/" + key + "/results" }

func (r *leftReadsProof) setUpDispatch() {
	t := r.t
	t.Helper()
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Left issue reads live proof"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	for _, issue := range []struct {
		key   *string
		title string
	}{
		{&r.k1, "A merged issue whose checks nothing reads once it leaves"},
		{&r.k2, "A merged issue whose production check is open"},
	} {
		var created struct {
			Key string `json:"key"`
		}
		r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": issue.title, "force": true}, http.StatusCreated, &created)
		if created.Key == "" {
			t.Fatalf("Dispatch created the issue %q with no key", issue.title)
		}
		r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "testing", "labels": []string{"legion"}}, http.StatusOK, nil)
		*issue.key = created.Key
	}
	r.note("filed K1 %s, with no production check, and K2 %s, with an open one, each at testing with the legion label", r.k1, r.k2)
}

func leftReadsMerge(key string, number int, mergedAt time.Time) record.Merge {
	return record.Merge{Number: number, Head: headCommit(key, "head"), SHA: headCommit(key, "merge"), Base: "main", Repo: liveRepo, MergedAt: mergedAt}
}

func (r *leftReadsProof) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	stored, err := json.Marshal(record.StoredWait{Entered: entered})
	if err != nil {
		t.Fatalf("encode the stored wait: %v", err)
	}
	listed := map[string]handoffDispatchIssue{}
	for _, key := range r.keys() {
		listed[key] = r.dispatch.issue(key)
	}
	merges := map[string]record.Merge{r.k1: leftReadsMerge(r.k1, 101, entered), r.k2: leftReadsMerge(r.k2, 102, entered)}
	check := record.ProductionCheck{
		Issue: r.k2, Project: r.cfg.Project, Tree: r.k2, Repo: liveRepo, Number: merges[r.k2].Number, MergeSHA: merges[r.k2].SHA,
		Role: claim.RoleTester, OpenedAt: entered, BoundAt: time.Now().Add(336 * time.Hour).UTC().Truncate(time.Microsecond),
		Looks: 1, LookOpen: true, LookWakeAt: &entered, LastWakeKind: "merge", LastWakeDetail: merges[r.k2].SHA, LastWakeAt: &entered,
		Generation: 1, OpenedGeneration: 1, LookID: checkLookID, LookIDLook: 1, LookIDOpenedAt: entered,
	}
	now := time.Now()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range r.keys() {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: r.cfg.Project,
				Title: listed[key].Title, Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing",
				Rank: listed[key].Rank, LastDispatchSeq: listed[key].LastSeq, CloseWaitSince: &entered, CloseWait: stored,
			}, phase.Verifying); err != nil {
				return err
			}
			if _, err := r.records.PutMergeSnapshot(ctx, tx, key, merges[key]); err != nil {
				return err
			}
			read, err := record.NewOutboxRow(key, record.CloseRead{Generation: 1}, now)
			if err != nil {
				return err
			}
			if err := r.records.Enqueue(ctx, tx, read); err != nil {
				return err
			}
		}
		if err := r.records.PutProductionCheck(ctx, tx, check); err != nil {
			return err
		}
		bound, err := record.NewOutboxRow(r.k2, record.CheckBound{OpenedAt: check.OpenedAt}, check.BoundAt)
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, bound)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, key := range r.keys() {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", key, err)
		}
	}
	r.note("seeded K1 and K2 in verifying at generation 1 since their merges at %s, each with one close_read row due now; K2 with its open production check, bound at %s, and its check_bound row",
		leftReadsStamp(entered), leftReadsStamp(check.BoundAt))
}

func (r *leftReadsProof) readsTimeOut() {
	deadline := r.booted.Add(leftReadsTimeOutWithin)
	enough := func() bool {
		for _, key := range r.keys() {
			if seen := r.timed[key]; len(seen) < leftReadsRealControls || seen[leftReadsRealControls-1].endedAt.IsZero() {
				return false
			}
		}
		return true
	}
	if !r.driveTo(r.bootedAtClock.Add(leftReadsTimeOutWithin), deadline, "held-to-timeout", enough) {
		r.fail("held-to-timeout", "within %s of the boot the front held %s, want two reads of each issue's results that ended",
			leftReadsTimeOutWithin, r.heldSummary())
	}
	for _, key := range r.keys() {
		for i, read := range r.timed[key][:leftReadsRealControls] {
			took := read.Ended.Sub(read.Arrived)
			r.note("%s: held read %d arrived at %s and ended %s later", key, i+1, leftReadsStamp(read.Arrived), took.Round(time.Millisecond))
			if took < leftReadsHeldLeast || took > leftReadsHeldMost {
				r.fail("held-to-timeout", "%s's held read %d ended %s after it arrived, want %s to %s, the daemon's Dispatch client's timeout",
					key, i+1, took.Round(time.Millisecond), leftReadsHeldLeast, leftReadsHeldMost)
			}
		}
	}
	for _, key := range r.keys() {
		reads := leftReadsOfKind(r.rowsOf(key), record.OutboxKindCloseRead)
		most := leftReadsMostTried(reads)
		if most == nil || most.attempts < 1 {
			r.fail("row-retries", "%s's close_read rows are %s, want one with a failed attempt", key, leftReadsLines(reads))
		}
		r.note("%s's close_read row: %s", key, most)
	}
}

// readyToAdvance waits for a sweep's next timer and for every granted lane
// either to finish its work or to reach a held HTTP request. It never advances
// past a fired HTTP deadline until the front sees the cancellation and the
// lane has recorded the outcome.
func (r *leftReadsProof) readyToAdvance(assertion string) bool {
	now := r.clock.Now()
	lanes := r.lanes.Load()
	var held int32
	waiting := false
	for _, key := range r.keys() {
		seen := r.timed[key]
		for i, front := range r.front.arrivals(leftReadsResults(key)) {
			if i == len(seen) {
				seen = append(seen, leftReadsTimedArrival{frontArrival: front, arrivedAt: now})
			}
			read := &seen[i]
			if front.Ended.IsZero() {
				if i < leftReadsRealControls || !now.Before(read.arrivedAt.Add(leftReadsDeadline)) {
					waiting = true
				} else {
					held++
				}
			} else if read.endedAt.IsZero() {
				read.Ended, read.endedAt = front.Ended, now
				if i >= leftReadsRealControls {
					if took := now.Sub(read.arrivedAt); took != leftReadsDeadline {
						r.fail(assertion, "%s's read %d reached the front and ended after %s on the request clock, want %s", key, i+1, took, leftReadsDeadline)
					}
				}
			}
		}
		r.timed[key] = seen
	}
	return !waiting && r.clock.sweepDue.Load() > now.UnixNano() && lanes == held && r.lanes.Load() == lanes
}

// Move to one armed timer at a time: a callback may wake a lane which arms its
// next timer only after Postgres and HTTP have finished.
func (r *leftReadsProof) driveTo(at, wallLimit time.Time, assertion string, done func() bool) bool {
	for {
		if !testwait.Holds(time.Until(wallLimit), leftReadsPoll, func() bool { return r.readyToAdvance(assertion) }) {
			return false
		}
		if done != nil && done() {
			return true
		}
		if !r.clock.Now().Before(at) {
			return done == nil
		}
		if !time.Now().Before(wallLimit) {
			return false
		}
		next := at
		if armed := r.clock.Armed(); len(armed) > 0 && armed[0].Before(next) {
			next = armed[0]
		}
		r.clock.Set(next)
	}
}

func (r *leftReadsProof) backlog() {
	r.leftAtClock = r.clock.Now()
	for _, key := range r.keys() {
		r.moved[key] = time.Now()
		r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
		r.note("moved %s to backlog through Dispatch's route, as the person, at %s", key, leftReadsStamp(r.moved[key]))
	}
	deadline := time.Now().Add(leftReadsLeaveWithin)
	var missing []string
	if !testwait.Holds(time.Until(deadline), leftReadsPoll, func() bool {
		missing = missing[:0]
		for _, key := range r.keys() {
			if _, ok := r.left[key]; ok {
				continue
			}
			lines := r.daemonLog.matching(func(line loggedRecord) bool {
				return line.Message == leftReadsLeaveLine && line.Attrs["issue"] == key && line.Attrs["status"] == "backlog"
			})
			if len(lines) == 0 {
				missing = append(missing, key)
				continue
			}
			r.left[key] = lines[0].at
			r.note("the daemon logged %q of %s with status=backlog at %s, %s after the move", leftReadsLeaveLine, key,
				leftReadsStamp(lines[0].at), lines[0].at.Sub(r.moved[key]).Round(time.Millisecond))
		}
		return len(missing) == 0
	}) {
		r.fail("left", "the daemon logged no %q with status=backlog of %s within %s of the move", leftReadsLeaveLine, strings.Join(missing, " or "), leftReadsLeaveWithin)
	}
}

func (r *leftReadsProof) leftAt(key string) time.Time {
	if at, ok := r.left[key]; ok {
		return at
	}
	return r.moved[key]
}

func (r *leftReadsProof) noReaderNoRow() {
	left := r.leftAt(r.k1)
	if left.IsZero() {
		r.fail("row-gone", "%s was never moved to backlog, so no leave of it can end its read", r.k1)
	}
	gone := r.leftAtClock.Add(leftReadsGoneWithin)
	wallGone := left.Add(leftReadsGoneWithin)
	var reads []leftReadsRow
	if !r.driveTo(gone, wallGone, "row-gone", func() bool {
		reads = leftReadsOfKind(r.rowsOf(r.k1), record.OutboxKindCloseRead)
		return len(reads) == 0
	}) {
		r.fail("row-gone", "%s still has close_read rows %s after its leave, or the outbox did not settle: %s", r.k1, leftReadsGoneWithin, leftReadsLines(reads))
	}
	r.note("%s has no close_read row %s after its leave on the outbox clock", r.k1, r.clock.Now().Sub(r.leftAtClock))
	ended := r.daemonLog.matching(func(line loggedRecord) bool {
		if line.Attrs["issue"] != r.k1 {
			return false
		}
		switch line.Message {
		case leftReadsDropLine, leftReadsFinishedLine:
			return true
		case leftReadsEndedLine:
			return line.Attrs["outcome"] == "unused"
		}
		return false
	})
	if len(ended) == 0 {
		r.fail("dropped-line", "the daemon logged, for %s, neither %q, nor %q, nor %q with outcome=unused", r.k1, leftReadsDropLine, leftReadsFinishedLine, leftReadsEndedLine)
	}
	for _, line := range ended {
		r.note("the daemon logged %q for %s, row %v, at %s", line.Message, r.k1, line.Attrs["row"], leftReadsStamp(line.at))
	}
	quietUntil := gone.Add(leftReadsQuietFor)
	r.note("watching the front for a read of %s's results from %s to %s on the outbox clock", r.k1, leftReadsStamp(gone), leftReadsStamp(quietUntil))
	if !r.driveTo(quietUntil, wallGone.Add(leftReadsQuietFor), "no-read-after-leave", nil) {
		r.fail("no-read-after-leave", "the outbox did not process the quiet window through %s; the front held %s", leftReadsStamp(quietUntil), r.heldSummary())
	}
	var read []string
	for _, readAtFront := range r.timed[r.k1] {
		if !readAtFront.arrivedAt.Before(gone) && !readAtFront.arrivedAt.After(quietUntil) {
			read = append(read, leftReadsStamp(readAtFront.Arrived))
		}
	}
	if len(read) > 0 {
		r.fail("no-read-after-leave", "the front received reads of %s's results at %s, %s to %s after its leave",
			r.k1, strings.Join(read, ", "), leftReadsGoneWithin, leftReadsGoneWithin+leftReadsQuietFor)
	}
	for _, control := range r.timed[r.k2] {
		if !control.arrivedAt.Before(gone) && !control.endedAt.IsZero() && !control.endedAt.After(quietUntil) {
			r.note("%s still reached the front at %s and timed out during the same window", r.k2, leftReadsStamp(control.Arrived))
			r.note("the front received no read of %s's results from %s to %s after its leave", r.k1, leftReadsGoneWithin, leftReadsGoneWithin+leftReadsQuietFor)
			return
		}
	}
	r.fail("open-read-during-window", "%s did not reach the front and time out during the quiet window for %s", r.k2, r.k1)
}

func (r *leftReadsProof) openCheckKeepsItsRead() {
	rows := r.rowsOf(r.k2)
	if len(leftReadsOfKind(rows, record.OutboxKindCloseRead)) == 0 {
		r.fail("row-kept", "%s has no close_read row after its leave, though its production check is open: its rows are %s", r.k2, leftReadsLines(rows))
	}
	r.note("%s's close_read rows stand: %s", r.k2, leftReadsLines(leftReadsOfKind(rows, record.OutboxKindCloseRead)))
	bounds := leftReadsOfKind(rows, record.OutboxKindCheckBound)
	if len(bounds) == 0 {
		r.fail("timer-kept", "%s has no check_bound row after its leave, though its production check is open: its rows are %s", r.k2, leftReadsLines(rows))
	}
	r.note("%s's check_bound row stands: %s", r.k2, bounds[0])

	const assertion = "backoff-past-a-minute"
	deadline := r.booted.Add(leftReadsFailuresWithin)
	var read *leftReadsRow
	if !r.driveTo(r.bootedAtClock.Add(leftReadsFailuresWithin), deadline, assertion, func() bool {
		read = leftReadsMostTried(leftReadsOfKind(r.rowsOf(r.k2), record.OutboxKindCloseRead))
		if read == nil {
			r.fail(assertion, "%s has no close_read row before its %dth failed attempt", r.k2, leftReadsFailures)
		}
		return read.attempts >= leftReadsFailures
	}) {
		r.fail(assertion, "%s did not record %d failed attempts within %s of the boot; its close_read row is %v", r.k2, leftReadsFailures, leftReadsFailuresWithin, read)
	}
	var own leftReadsTimedArrival
	if !testwait.Holds(min(leftReadsSettle, time.Until(deadline)), leftReadsPoll, func() bool {
		if !r.readyToAdvance(assertion) {
			return false
		}
		own = r.arrivalOf(*read)
		again := leftReadsMostTried(leftReadsOfKind(r.rowsOf(r.k2), record.OutboxKindCloseRead))
		return !own.endedAt.IsZero() && again != nil && again.id == read.id && again.attempts == read.attempts && again.nextAt.Equal(read.nextAt)
	}) {
		r.fail(assertion, "%s's close_read row %d has failed %d times, but the front and outbox did not agree on the ended request for that attempt within %s",
			r.k2, read.id, read.attempts, leftReadsSettle)
	}
	if !strings.Contains(read.lastError, context.DeadlineExceeded.Error()) {
		r.fail(assertion, "%s's failed read %d did not record a deadline: %s", r.k2, read.attempts, read.lastError)
	}
	wait := read.nextAt.Sub(own.endedAt)
	r.note("%s's close_read row %d has failed %d times; the read of its attempt %d reached the front at %s and ended at %s; the front has held %d reads of %s's results",
		r.k2, read.id, read.attempts, read.attempts, leftReadsStamp(own.Arrived), leftReadsStamp(own.Ended), len(r.timed[r.k2]), r.k2)
	r.note("its next_at %s is %s after that read's cancellation on the outbox clock", leftReadsStamp(read.nextAt), wait)
	if wait < leftReadsPastAMinute {
		r.fail(assertion, "%s's close_read row, failed %d times, is due %s after its last read ended, want at least %s",
			r.k2, read.attempts, wait, leftReadsPastAMinute)
	}
}

func (r *leftReadsProof) arrivalOf(read leftReadsRow) leftReadsTimedArrival {
	starts := r.daemonLog.matching(func(line loggedRecord) bool {
		return line.Message == leftReadsStartsLine && line.Attrs["issue"] == r.k2
	})
	for i := len(starts) - 1; i >= 0; i-- {
		start := starts[i]
		if start.Attrs["row"] != float64(read.id) || start.Attrs["attempt"] != float64(read.attempts) {
			continue
		}
		for _, arrival := range r.timed[r.k2] {
			if !arrival.Arrived.Before(start.at) && (i+1 == len(starts) || arrival.Arrived.Before(starts[i+1].at)) {
				return arrival
			}
		}
		break
	}
	return leftReadsTimedArrival{}
}

func (r *leftReadsProof) rowsOf(key string) []leftReadsRow {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(),
		`select id, kind, attempts, next_at, lease_until, last_error from outbox where issue = $1 order by id`, key)
	if err != nil {
		r.t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	defer rows.Close()
	var out []leftReadsRow
	for rows.Next() {
		var row leftReadsRow
		if err := rows.Scan(&row.id, &row.kind, &row.attempts, &row.nextAt, &row.leaseUntil, &row.lastError); err != nil {
			r.t.Fatalf("read an outbox row of %s: %v", key, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	return out
}

func leftReadsOfKind(rows []leftReadsRow, kind record.OutboxKind) []leftReadsRow {
	var of []leftReadsRow
	for _, row := range rows {
		if row.kind == string(kind) {
			of = append(of, row)
		}
	}
	return of
}

func leftReadsMostTried(rows []leftReadsRow) *leftReadsRow {
	if len(rows) == 0 {
		return nil
	}
	most := slices.MaxFunc(rows, func(a, b leftReadsRow) int { return a.attempts - b.attempts })
	return &most
}

func leftReadsLines(rows []leftReadsRow) string {
	if len(rows) == 0 {
		return "none"
	}
	var lines []string
	for _, row := range rows {
		lines = append(lines, "\n      "+row.String())
	}
	return strings.Join(lines, "")
}

func leftReadsEnded(held []frontArrival) []frontArrival {
	var ended []frontArrival
	for _, arrival := range held {
		if !arrival.Ended.IsZero() {
			ended = append(ended, arrival)
		}
	}
	return ended
}

func (r *leftReadsProof) heldSummary() string {
	var parts []string
	for _, key := range r.keys() {
		held := r.front.arrivals(leftReadsResults(key))
		parts = append(parts, fmt.Sprintf("%d reads of %s's results, %d of them ended", len(held), key, len(leftReadsEnded(held))))
	}
	return strings.Join(parts, " and ")
}

func leftReadsStamp(at time.Time) string { return at.UTC().Format("15:04:05.000") }

func (r *leftReadsProof) outboxEvidence(when string) {
	if r.evidence == "" {
		return
	}
	for _, key := range r.keys() {
		var text strings.Builder
		fmt.Fprintf(&text, "== %s, read at %s\n", when, time.Now().UTC().Format(time.RFC3339Nano))
		for _, row := range r.rowsOf(key) {
			fmt.Fprintln(&text, row)
		}
		if _, err := evidenceFile(r.t, filepath.Join(r.evidence, "outbox-"+key+".txt")).WriteString(text.String()); err != nil {
			r.t.Fatalf("write the outbox rows of %s to the evidence: %v", key, err)
		}
	}
}

func (r *leftReadsProof) frontEvidence() {
	var held []frontArrival
	for _, key := range r.keys() {
		held = append(held, r.front.arrivals(leftReadsResults(key))...)
	}
	slices.SortFunc(held, func(a, b frontArrival) int { return a.Arrived.Compare(b.Arrived) })
	body, err := json.MarshalIndent(held, "", "  ")
	if err != nil {
		r.t.Errorf("encode the front's held reads: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(r.evidence, "front.json"), append(body, '\n'), 0o600); err != nil {
		r.t.Errorf("write front.json to the evidence: %v", err)
	}
}

func (r *leftReadsProof) row(name string, body func()) {
	r.t.Helper()
	r.current = name
	started := time.Now()
	fmt.Printf("== %s\n", name)
	defer func() {
		if failure := recover(); failure != nil {
			if _, ended := failure.(leftReadsRowFailed); !ended {
				panic(failure)
			}
		}
	}()
	body()
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}

func (r *leftReadsProof) fail(assertion, format string, args ...any) {
	fmt.Printf("FAIL %s at %s: %s\n", r.current, assertion, fmt.Sprintf(format, args...))
	r.failed = append(r.failed, r.current)
	panic(leftReadsRowFailed{})
}
