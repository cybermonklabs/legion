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
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	leftReadsLeaveLine    = "workflow: issue left the workflow"
	leftReadsDropLine     = "workflow: an issue that left the workflow drops the read of its checks that waits to run; nothing reads it"
	leftReadsFinishedLine = "outbox close read finishes after its failed read: nothing reads its issue's checks now"
	leftReadsEndedLine    = "outbox close read ended"
	leftReadsStartsLine   = "outbox close read starts"
	leftReadsAskedLine    = "workflow: a read of an issue's checks is asked for"
	leftReadsFoldedLine   = "outbox close read failed with another read of its issue waiting; the waiting read is folded into this row"
)

const (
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
	leftReadsPoll           = 250 * time.Millisecond

	leftReadsFoldAfter       = 6
	leftReadsFoldSetupWithin = 5 * time.Minute
	leftReadsArrivalPoll     = 20 * time.Millisecond
	leftReadsFoldWithin      = 15 * time.Second
	leftReadsClimbFor        = 3 * time.Minute
	leftReadsClimbQuiet      = 2 * time.Minute
	leftReadsCheck           = "c-fold"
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

//nolint:paralleltest // fixtureenv.Live changes the process environment, and the proof measures wall-clock intervals.
func TestLeftIssueReadsLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newLeftReadsProof(t)
	r.row("reads-time-out", r.readsTimeOut)
	r.row("one-read-per-issue", r.oneReadPerIssue)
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
	r := &leftReadsProof{liveProof: proof, moved: map[string]time.Time{}, left: map[string]time.Time{}}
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
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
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
	r.dispatch.user(http.MethodPost, "/api/v1/issues/"+r.k2+"/artifacts", map[string]string{"name": "verification.md",
		"content": ":::check{#" + leftReadsCheck + " surface=\"cli\" when=\"after_merge\" run=\"go test ./...\"}\nThe merged change answers.\n:::\n"},
		http.StatusCreated, nil)
	r.note("filed K1 %s, with no production check, and K2 %s, with an open one and a Verification document with the after_merge check %s, each at testing with the legion label",
		r.k1, r.k2, leftReadsCheck)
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
	if !testwait.Holds(time.Until(deadline), leftReadsPoll, func() bool {
		enough := true
		for _, key := range r.keys() {
			enough = enough && len(leftReadsEnded(r.front.arrivals(leftReadsResults(key)))) >= 2
		}
		return enough
	}) {
		r.fail("held-to-timeout", "within %s of the boot the front held %s, want two reads of each issue's results that ended",
			leftReadsTimeOutWithin, r.heldSummary())
	}
	for _, key := range r.keys() {
		for i, arrival := range leftReadsEnded(r.front.arrivals(leftReadsResults(key))) {
			took := arrival.Ended.Sub(arrival.Arrived)
			r.note("%s: held read %d arrived at %s and ended %s later", key, i+1, leftReadsStamp(arrival.Arrived), took.Round(time.Millisecond))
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

func (r *leftReadsProof) oneReadPerIssue() {
	held := r.holdReadWithAnAsk()
	fold, firstEnd := r.foldAndEventRead(held)
	r.oneRowClimbs(held, fold, firstEnd)
}

type leftReadsHeld struct {
	path    string
	place   int
	arrived time.Time
	ended   time.Time
	row     float64
	attempt float64
}

func (r *leftReadsProof) holdReadWithAnAsk() leftReadsHeld {
	held := leftReadsHeld{path: leftReadsResults(r.k2)}
	deadline := time.Now().Add(leftReadsFoldSetupWithin)
	reads := func() []leftReadsRow { return leftReadsOfKind(r.rowsOf(r.k2), record.OutboxKindCloseRead) }
	var tried *leftReadsRow
	r.within("asked-while-held", deadline, leftReadsPoll, func() bool {
		tried = leftReadsMostTried(reads())
		return tried != nil && tried.attempts >= leftReadsFoldAfter
	}, func() string {
		return fmt.Sprintf("%s's close_read rows have not failed %d times within %s: %s", r.k2, leftReadsFoldAfter, leftReadsFoldSetupWithin, leftReadsLines(reads()))
	})
	r.note("%s's close_read row %d has failed %d times", r.k2, tried.id, tried.attempts)
	held.place = len(r.front.arrivals(held.path))
	r.within("asked-while-held", deadline, leftReadsArrivalPoll, func() bool {
		arrivals := r.front.arrivals(held.path)
		if len(arrivals) <= held.place {
			return false
		}
		held.arrived = arrivals[held.place].Arrived
		return true
	}, func() string {
		return fmt.Sprintf("no further read of %s's results reached the front within %s once its read had failed %d times", r.k2, leftReadsFoldSetupWithin, leftReadsFoldAfter)
	})
	r.dispatch.user(http.MethodPost, "/api/v1/issues/"+r.k2+"/results", map[string]any{
		"check": leftReadsCheck, "verdict": "pass", "commit": headCommit(r.k2, "merge"), "surface": "cli", "run": "go test ./...",
		"observed": "the merged change answers",
	}, http.StatusCreated, nil)
	recorded := time.Now()
	starts := r.daemonLog.matching(func(line loggedRecord) bool {
		return line.Message == leftReadsStartsLine && line.Attrs["issue"] == r.k2 && !line.at.After(held.arrived)
	})
	if len(starts) == 0 {
		r.fail("asked-while-held", "the daemon logged no %q of %s before the held read reached the front at %s", leftReadsStartsLine, r.k2, leftReadsStamp(held.arrived))
	}
	held.row, _ = starts[len(starts)-1].Attrs["row"].(float64)
	held.attempt, _ = starts[len(starts)-1].Attrs["attempt"].(float64)
	r.note("the front holds the read of %s's results that reached it at %s, row %v's attempt %v; the person recorded a pass of %s on %s through Dispatch's route at %s, %s after it arrived",
		r.k2, leftReadsStamp(held.arrived), held.row, held.attempt, leftReadsCheck, r.k2, leftReadsStamp(recorded), recorded.Sub(held.arrived).Round(time.Millisecond))
	held.ended = r.endOf(held.path, held.place, "asked-while-held")
	r.note("the held read ended at %s", leftReadsStamp(held.ended))

	asks := r.daemonLog.matching(func(line loggedRecord) bool {
		return line.Message == leftReadsAskedLine && line.Attrs["issue"] == r.k2
	})
	var during []loggedRecord
	for _, line := range asks {
		if !line.at.Before(held.arrived) && !line.at.After(held.ended) {
			during = append(during, line)
		}
	}
	if len(during) == 0 {
		r.fail("asked-while-held", "the daemon logged no %q of %s from the held read's arrival %s to its end %s; its asks of %s: %s",
			leftReadsAskedLine, r.k2, leftReadsStamp(held.arrived), leftReadsStamp(held.ended), r.k2, leftReadsAsks(asks))
	}
	r.note("the daemon logged %q of %s with outcome=%v at %s, while the read was held", leftReadsAskedLine, r.k2, during[0].Attrs["outcome"], leftReadsStamp(during[0].at))
	return held
}

func (r *leftReadsProof) foldAndEventRead(held leftReadsHeld) (loggedRecord, time.Time) {
	foldBy := held.ended.Add(leftReadsFoldWithin)
	var reads []leftReadsRow
	var folds []loggedRecord
	r.within("folded", foldBy, leftReadsPoll, func() bool {
		reads = leftReadsOfKind(r.rowsOf(r.k2), record.OutboxKindCloseRead)
		folds = r.daemonLog.matching(func(line loggedRecord) bool {
			return line.Message == leftReadsFoldedLine && line.Attrs["issue"] == r.k2 && line.Attrs["row"] == held.row && !line.at.Before(held.arrived)
		})
		return len(reads) == 1 && float64(reads[0].id) == held.row && len(folds) > 0
	}, func() string {
		return fmt.Sprintf("%s after the held read ended, %s's close_read rows are %s, and the daemon logged %d lines %q of row %v; want row %v alone and that line",
			leftReadsFoldWithin, r.k2, leftReadsLines(reads), len(folds), leftReadsFoldedLine, held.row, held.row)
	})
	fold := folds[0]
	r.note("the daemon logged %q at %s: row %v folded row %v, due %v at %v failed attempts, and is due %v at %v failed attempts; %s has that close_read row alone",
		leftReadsFoldedLine, leftReadsStamp(fold.at), held.row, fold.Attrs["folded_row"], fold.Attrs["folded_due"], fold.Attrs["folded_attempts"],
		fold.Attrs["due"], fold.Attrs["attempts"], r.k2)

	var next frontArrival
	r.within("event-read-now", foldBy, leftReadsPoll, func() bool {
		arrivals := r.front.arrivals(held.path)
		if len(arrivals) <= held.place+1 {
			return false
		}
		next = arrivals[held.place+1]
		return true
	}, func() string {
		return fmt.Sprintf("no read of %s's results reached the front within %s after the held read ended at %s", r.k2, leftReadsFoldWithin, leftReadsStamp(held.ended))
	})
	if next.Arrived.After(foldBy) {
		r.fail("event-read-now", "%s's next read reached the front at %s, %s after the held read ended, want within %s",
			r.k2, leftReadsStamp(next.Arrived), next.Arrived.Sub(held.ended).Round(time.Millisecond), leftReadsFoldWithin)
	}
	r.note("%s's next read reached the front at %s, %s after the held read ended", r.k2, leftReadsStamp(next.Arrived), next.Arrived.Sub(held.ended).Round(time.Millisecond))
	return fold, r.endOf(held.path, held.place+1, "one-row-climbs")
}

func (r *leftReadsProof) oneRowClimbs(held leftReadsHeld, fold loggedRecord, firstEnd time.Time) {
	climbUntil, quietUntil := fold.at.Add(leftReadsClimbFor), firstEnd.Add(leftReadsClimbQuiet)
	until := climbUntil
	if quietUntil.After(until) {
		until = quietUntil
	}
	r.note("the first read after the fold ended at %s; watching the daemon and the front until %s", leftReadsStamp(firstEnd), leftReadsStamp(until))
	testwait.Holds(time.Until(until), leftReadsPoll, func() bool {
		asked := r.daemonLog.matching(func(line loggedRecord) bool {
			return line.Message == leftReadsAskedLine && line.Attrs["issue"] == r.k2 && line.at.After(held.ended)
		})
		if len(asked) > 0 {
			return true
		}
		for _, arrival := range r.front.arrivals(held.path) {
			if arrival.Arrived.After(firstEnd) && !arrival.Arrived.After(quietUntil) {
				return true
			}
		}
		return false
	})

	others := r.daemonLog.matching(func(line loggedRecord) bool {
		return line.Message == leftReadsAskedLine && line.Attrs["issue"] == r.k2 && line.at.After(held.ended) && !line.at.After(until)
	})
	if len(others) > 0 {
		r.fail("one-ask", "the daemon logged %d more asks of %s's read from the held read's end to %s: %s", len(others), r.k2, leftReadsStamp(until), leftReadsAsks(others))
	}
	r.note("the daemon logged no other ask of %s's read from the held read's end to %s", r.k2, leftReadsStamp(until))

	climbing := r.daemonLog.matching(func(line loggedRecord) bool {
		return line.Message == leftReadsStartsLine && line.Attrs["issue"] == r.k2 && line.at.After(fold.at) && !line.at.After(climbUntil)
	})
	if len(climbing) == 0 {
		r.fail("one-row-climbs", "the daemon logged no %q of %s in the %s after the fold, want at least the read the fold made due", leftReadsStartsLine, r.k2, leftReadsClimbFor)
	}
	var named []string
	for _, line := range climbing {
		row, _ := line.Attrs["row"].(float64)
		tried, _ := line.Attrs["attempt"].(float64)
		named = append(named, fmt.Sprintf("row %v attempt %v at %s", row, tried, leftReadsStamp(line.at)))
		if row != held.row || tried <= held.attempt {
			r.fail("one-row-climbs", "in the %s after the fold the daemon started reads of %s as %s; want each of row %v at an attempt above %v",
				leftReadsClimbFor, r.k2, strings.Join(named, ", "), held.row, held.attempt)
		}
	}
	var early []string
	for _, arrival := range r.front.arrivals(held.path) {
		if arrival.Arrived.After(firstEnd) && !arrival.Arrived.After(quietUntil) {
			early = append(early, leftReadsStamp(arrival.Arrived))
		}
	}
	if len(early) > 0 {
		r.fail("one-row-climbs", "reads of %s's results reached the front at %s, within %s after the first read after the fold ended at %s",
			r.k2, strings.Join(early, ", "), leftReadsClimbQuiet, leftReadsStamp(firstEnd))
	}
	r.note("in the %s after the fold the daemon started reads of %s as %s, and no read of its results reached the front from %s to %s",
		leftReadsClimbFor, r.k2, strings.Join(named, ", "), leftReadsStamp(firstEnd), leftReadsStamp(quietUntil))
}

func (r *leftReadsProof) within(assertion string, deadline time.Time, poll time.Duration, done func() bool, why func() string) {
	if !testwait.Holds(time.Until(deadline), poll, done) {
		r.fail(assertion, "%s", why())
	}
}

func (r *leftReadsProof) endOf(path string, i int, assertion string) time.Time {
	arrived := r.front.arrivals(path)[i].Arrived
	var ended time.Time
	r.within(assertion, arrived.Add(leftReadsHeldMost+leftReadsSettle), leftReadsPoll, func() bool {
		ended = r.front.arrivals(path)[i].Ended
		return !ended.IsZero()
	}, func() string {
		return fmt.Sprintf("the read of %s that reached the front at %s has not ended %s later", path, leftReadsStamp(arrived), leftReadsHeldMost+leftReadsSettle)
	})
	return ended
}

func leftReadsAsks(asks []loggedRecord) string {
	if len(asks) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(asks))
	for _, line := range asks {
		parts = append(parts, fmt.Sprintf("%s outcome=%v", leftReadsStamp(line.at), line.Attrs["outcome"]))
	}
	return strings.Join(parts, ", ")
}

func (r *leftReadsProof) backlog() {
	for _, key := range r.keys() {
		r.moved[key] = time.Now()
		r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
		r.note("moved %s to backlog through Dispatch's route, as the person, at %s", key, leftReadsStamp(r.moved[key]))
	}
	var missing []string
	if !testwait.Holds(leftReadsLeaveWithin, leftReadsPoll, func() bool {
		missing = nil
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
	gone := left.Add(leftReadsGoneWithin)
	var reads []leftReadsRow
	if !testwait.Holds(time.Until(gone), leftReadsPoll, func() bool {
		reads = leftReadsOfKind(r.rowsOf(r.k1), record.OutboxKindCloseRead)
		return len(reads) == 0
	}) {
		r.fail("row-gone", "%s still has close_read rows %s after its leave: %s", r.k1, leftReadsGoneWithin, leftReadsLines(reads))
	}
	r.note("%s has no close_read row %s after its leave", r.k1, time.Since(left).Round(time.Millisecond))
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
	r.note("watching the front for a read of %s's results from %s to %s", r.k1, leftReadsStamp(gone), leftReadsStamp(quietUntil))
	var read []string
	if testwait.Holds(time.Until(quietUntil), leftReadsPoll, func() bool {
		read = nil
		for _, arrival := range r.front.arrivals(leftReadsResults(r.k1)) {
			if !arrival.Arrived.Before(gone) && !arrival.Arrived.After(quietUntil) {
				read = append(read, leftReadsStamp(arrival.Arrived))
			}
		}
		return len(read) > 0
	}) {
		r.fail("no-read-after-leave", "the front received reads of %s's results at %s, %s to %s after its leave",
			r.k1, strings.Join(read, ", "), leftReadsGoneWithin, leftReadsGoneWithin+leftReadsQuietFor)
	}
	r.note("the front received no read of %s's results from %s to %s after its leave", r.k1, leftReadsGoneWithin, leftReadsGoneWithin+leftReadsQuietFor)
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
	newest := func() *leftReadsRow {
		return leftReadsMostTried(leftReadsOfKind(r.rowsOf(r.k2), record.OutboxKindCloseRead))
	}
	var settleBy time.Time
	for {
		var read *leftReadsRow
		failedEnough := testwait.Holds(time.Until(deadline), leftReadsPoll, func() bool {
			read = newest()
			return read == nil || read.attempts >= leftReadsFailures
		})
		if read == nil {
			r.fail("backoff-past-a-minute", "%s has no close_read row before its %dth failed attempt", r.k2, leftReadsFailures)
			return
		}
		if !failedEnough {
			r.fail("backoff-past-a-minute", "%s's close_read row has failed %d times within %s of the boot, want %d", r.k2, read.attempts, leftReadsFailuresWithin, leftReadsFailures)
		}
		if settleBy.IsZero() {
			settleBy = time.Now().Add(leftReadsSettle)
		}
		var starts []loggedRecord
		var own frontArrival
		if !testwait.Holds(time.Until(settleBy), leftReadsPoll, func() bool {
			starts = r.daemonLog.matching(func(line loggedRecord) bool {
				return line.Message == leftReadsStartsLine && line.Attrs["row"] == float64(read.id) && line.Attrs["attempt"] == float64(read.attempts)
			})
			if len(starts) == 0 {
				return false
			}
			began := starts[len(starts)-1].at
			for _, arrival := range r.front.arrivals(path) {
				if !arrival.Arrived.Before(began) {
					own = arrival
					break
				}
			}
			return !own.Ended.IsZero()
		}) {
			r.fail("backoff-past-a-minute", "%s's close_read row %d has failed %d times, and %s later the front shows no ended read of its results for its attempt %d (%d start lines of it)",
				r.k2, read.id, read.attempts, leftReadsSettle, read.attempts, len(starts))
		}
		again := newest()
		if again == nil || again.id != read.id || again.attempts != read.attempts || !again.nextAt.Equal(read.nextAt) {
			continue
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
