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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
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
	leftReadsHeldLeast      = 9 * time.Second
	leftReadsHeldMost       = 12 * time.Second
	leftReadsTimeOutWithin  = time.Minute
	leftReadsLeaveWithin    = time.Minute
	leftReadsGoneWithin     = 15 * time.Second
	leftReadsFailures       = 8
	leftReadsFailuresWithin = 8 * time.Minute
	leftReadsPastAMinute    = 120 * time.Second
	leftReadsSettle         = 15 * time.Second
	leftReadsPoll           = 250 * time.Millisecond
)

type leftReadsRowFailed struct{}

type leftReadsProof struct {
	liveProof
	dispatch    *handoffDispatch
	github      *statesGitHub
	front       *dispatchFront
	daemonLog   *recordingLog
	evidence    string
	k1, k2      string
	booted      time.Time
	checkedRead int64
	unusedReads int
	moved, left map[string]time.Time
	current     string
	failed      []string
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

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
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
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset; scripts/e2e/left-issue-reads.sh starts the broker", liveNATSURLEnv)
	}
	root := proofCheckoutRoot(t)
	r := &leftReadsProof{moved: map[string]time.Time{}, left: map[string]time.Time{}}
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		r.evidence = filepath.Dir(daemonLog)
	}
	r.github = startStatesGitHub(t)
	// This proof starts one Dispatch, so its own boot can migrate the database.
	if os.Getenv(statesDispatchBinEnv) == "" {
		t.Setenv(statesDispatchBinEnv, testbuild.EnvoyBinary(t, "./cmd/dispatch"))
	}
	r.dispatch = startStatesDispatch(t, root, natsURL, r.github.url, r.evidence, nil, func() {
		// Scratch Dispatch has provisioned the stream. Migrate the daemon's separate database while Dispatch boots.
		r.liveProof = newLiveProofWith(t, natsURL, false, true)
	})
	r.cfg.Project = "LR" + randomSuffix(t)[:6]
	r.cfg.Projects = map[string]config.Project{r.cfg.Project: {ProductionCheck: claim.RoleTester}}
	r.cfg.Linger = time.Hour
	var err error
	if r.project, err = claim.ProjectToken(r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	r.note("project %s", r.cfg.Project)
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
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	o.outboxSweep = time.Second
	r.daemonLog = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, o, slog.New(r.daemonLog))
	r.booted = time.Now()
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
			if key == r.k2 {
				// Keep the row unleased until the daemon's boot asks for the read.
				read.NextAt = check.BoundAt
				read.Attempts = leftReadsFailures - 2
			}
			id, err := r.records.EnqueueID(ctx, tx, read)
			if err != nil {
				return err
			}
			if key == r.k2 {
				r.checkedRead = id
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
	r.note("seeded K1 with a close_read row due now and K2 with an open check and a future row at %d prior failures",
		leftReadsFailures-2)
}

func (r *leftReadsProof) readsTimeOut() {
	deadline := r.booted.Add(leftReadsTimeOutWithin)
	for {
		unused := r.front.arrivals(leftReadsResults(r.k1))
		checked := leftReadsMostTried(leftReadsOfKind(r.rowsOf(r.k2), record.OutboxKindCloseRead))
		if len(unused) >= 2 && !unused[0].Ended.IsZero() && checked != nil && checked.id == r.checkedRead &&
			checked.attempts == leftReadsFailures-1 && checked.leaseUntil == nil {
			r.unusedReads = len(unused)
			break
		}
		if time.Now().After(deadline) {
			r.fail("held-to-timeout", "within %s of the boot want K1's second read in flight and K2's seeded row to have retried at attempt %d; the front held %s and K2 has %s",
				leftReadsTimeOutWithin, leftReadsFailures-1, r.heldSummary(), leftReadsLines(r.rowsOf(r.k2)))
		}
		time.Sleep(leftReadsPoll)
	}
	r.checkReadTimeouts(r.k1, 1)
	r.checkReadTimeouts(r.k2, 1)
	for _, key := range r.keys() {
		reads := leftReadsOfKind(r.rowsOf(key), record.OutboxKindCloseRead)
		most := leftReadsMostTried(reads)
		if most == nil || most.attempts < 1 {
			r.fail("row-retries", "%s's close_read rows are %s, want one with a failed attempt", key, leftReadsLines(reads))
		}
		r.note("%s's close_read row: %s", key, most)
	}
}

func (r *leftReadsProof) checkReadTimeouts(key string, minimum int) {
	ended := leftReadsEnded(r.front.arrivals(leftReadsResults(key)))
	if len(ended) < minimum {
		r.fail("held-to-timeout", "the front held %d completed reads of %s's results, want at least %d", len(ended), key, minimum)
	}
	for i, arrival := range ended {
		took := arrival.Ended.Sub(arrival.Arrived)
		r.note("%s: held read %d arrived at %s and ended %s later", key, i+1, leftReadsStamp(arrival.Arrived), took.Round(time.Millisecond))
		if took < leftReadsHeldLeast || took > leftReadsHeldMost {
			r.fail("held-to-timeout", "%s's held read %d ended %s after it arrived, want %s to %s, the daemon's Dispatch client's timeout",
				key, i+1, took.Round(time.Millisecond), leftReadsHeldLeast, leftReadsHeldMost)
		}
	}
}

func (r *leftReadsProof) backlog() {
	for _, key := range r.keys() {
		r.moved[key] = time.Now()
		r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
		r.note("moved %s to backlog through Dispatch's route, as the person, at %s", key, leftReadsStamp(r.moved[key]))
	}
	deadline := time.Now().Add(leftReadsLeaveWithin)
	for {
		var missing []string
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
		if len(missing) == 0 {
			r.bringCheckedReadDue()
			return
		}
		if time.Now().After(deadline) {
			r.fail("left", "the daemon logged no %q with status=backlog of %s within %s of the move", leftReadsLeaveLine, strings.Join(missing, " or "), leftReadsLeaveWithin)
		}
		time.Sleep(leftReadsPoll)
	}
}

func (r *leftReadsProof) bringCheckedReadDue() {
	tag, err := r.st.Pool().Exec(r.t.Context(), `update outbox set next_at = $2 where id = $1 and attempts = $3 and lease_until is null`,
		r.checkedRead, r.left[r.k2], leftReadsFailures-1)
	if err != nil || tag.RowsAffected() != 1 {
		r.fail("row-kept", "%s's row %d could not be made due after its leave: %d rows, %v", r.k2, r.checkedRead, tag.RowsAffected(), err)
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
	gone := left.Add(leftReadsGoneWithin)
	for {
		reads := leftReadsOfKind(r.rowsOf(r.k1), record.OutboxKindCloseRead)
		if len(reads) == 0 {
			r.note("%s has no close_read row %s after its leave", r.k1, time.Since(left).Round(time.Millisecond))
			break
		}
		if time.Now().After(gone) {
			r.fail("row-gone", "%s still has close_read rows %s after its leave: %s", r.k1, leftReadsGoneWithin, leftReadsLines(reads))
		}
		time.Sleep(leftReadsPoll)
	}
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
	r.checkReadTimeouts(r.k1, 2)
	row := mustOutboxRow(r.t, r.k1, record.CloseRead{Generation: 1}, time.Now())
	ctx := r.t.Context()
	var stale int64
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stale, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		r.fail("no-read-after-leave", "queue a stale read of %s after its leave: %v", r.k1, err)
	}
	until := time.Now().Add(leftReadsGoneWithin)
	for {
		reads := r.front.arrivals(leftReadsResults(r.k1))
		if len(reads) != r.unusedReads {
			r.fail("no-read-after-leave", "%s's results reached the front %d times; before its leave there were %d arrivals", r.k1, len(reads), r.unusedReads)
		}
		if len(leftReadsOfKind(r.rowsOf(r.k1), record.OutboxKindCloseRead)) == 0 &&
			len(r.daemonLog.matching(func(line loggedRecord) bool {
				return line.Message == leftReadsEndedLine && line.Attrs["row"] == float64(stale) && line.Attrs["outcome"] == "unused"
			})) == 1 {
			if got := len(r.front.arrivals(leftReadsResults(r.k1))); got != r.unusedReads {
				r.fail("no-read-after-leave", "%s's front counted %d reads after the stale row ended, want the original %d", r.k1, got, r.unusedReads)
			}
			break
		}
		if time.Now().After(until) {
			r.fail("no-read-after-leave", "the executor did not finish the stale close_read row %d of %s as unused", stale, r.k1)
		}
		time.Sleep(leftReadsPoll)
	}
	r.note("the stale close_read row %d ran and ended unused; no new read of %s's results reached the front", stale, r.k1)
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

	path := leftReadsResults(r.k2)
	deadline := r.booted.Add(leftReadsFailuresWithin)
	var settling time.Time
	for {
		read := leftReadsMostTried(leftReadsOfKind(r.rowsOf(r.k2), record.OutboxKindCloseRead))
		if read == nil {
			r.fail("backoff-past-a-minute", "%s has no close_read row before its %dth failed attempt", r.k2, leftReadsFailures)
			return
		}
		if read.attempts < leftReadsFailures {
			if time.Now().After(deadline) {
				r.fail("backoff-past-a-minute", "%s's close_read row has failed %d times within %s of the boot, want %d", r.k2, read.attempts, leftReadsFailuresWithin, leftReadsFailures)
			}
			time.Sleep(leftReadsPoll)
			continue
		}
		starts := r.daemonLog.matching(func(line loggedRecord) bool {
			return line.Message == leftReadsStartsLine && line.Attrs["row"] == float64(read.id) && line.Attrs["attempt"] == float64(read.attempts)
		})
		var own frontArrival
		if len(starts) > 0 {
			began := starts[len(starts)-1].at
			for _, arrival := range r.front.arrivals(path) {
				if !arrival.Arrived.Before(began) {
					own = arrival
					break
				}
			}
		}
		if own.Ended.IsZero() {
			if settling.IsZero() {
				settling = time.Now()
			} else if time.Since(settling) > leftReadsSettle {
				r.fail("backoff-past-a-minute", "%s's close_read row %d has failed %d times, and %s later the front shows no ended read of its results for its attempt %d (%d start lines of it)",
					r.k2, read.id, read.attempts, leftReadsSettle, read.attempts, len(starts))
			}
			time.Sleep(leftReadsPoll)
			continue
		}
		again := leftReadsMostTried(leftReadsOfKind(r.rowsOf(r.k2), record.OutboxKindCloseRead))
		if again == nil || again.id != read.id || again.attempts != read.attempts || !again.nextAt.Equal(read.nextAt) {
			time.Sleep(leftReadsPoll)
			continue
		}
		r.checkReadTimeouts(r.k2, 2)
		if own.Arrived.Before(r.left[r.k2]) || read.id != r.checkedRead || read.attempts != leftReadsFailures {
			r.fail("backoff-past-a-minute", "read %d attempt %d began at %s, want row %d attempt %d after the leave at %s",
				read.id, read.attempts, leftReadsStamp(own.Arrived), r.checkedRead, leftReadsFailures, leftReadsStamp(r.left[r.k2]))
		}
		wait := read.nextAt.Sub(own.Ended)
		held := r.front.arrivals(path)
		r.note("%s's close_read row %d has failed %d times; the read of its attempt %d reached the front at %s and ended at %s; the front has held %d reads of %s's results",
			r.k2, read.id, read.attempts, read.attempts, leftReadsStamp(own.Arrived), leftReadsStamp(own.Ended), len(held), r.k2)
		r.note("its next_at %s is %s after that read ended", leftReadsStamp(read.nextAt), wait.Round(time.Millisecond))
		if wait < leftReadsPastAMinute {
			r.fail("backoff-past-a-minute", "%s's close_read row, failed %d times, is due %s after its last read ended, want at least %s",
				r.k2, read.attempts, wait.Round(time.Millisecond), leftReadsPastAMinute)
		}
		return
	}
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
