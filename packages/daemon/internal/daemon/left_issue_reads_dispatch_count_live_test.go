//go:build e2e

// The acceptance driver of cybermonklabs/legion#10205 (INFRA-3663, W2-O): the whole daemon against
// a real scratch envoy-dispatch whose results route times out at the daemon, with each results
// read the daemon makes counted twice, at the front before Dispatch and in Dispatch's own request
// log, and three issues where left-issue-reads.sh has two:
//
//   - K1, with no production check, moved to backlog: its read must end at the leave, and neither
//     the front nor Dispatch may see a read of its results after the leave;
//   - K2, with an open production check, moved to backlog: its read stays (left-issue-reads.sh's
//     open-check-keeps-its-read covers its backoff);
//   - K3, with no production check, left in verifying: its failing read must back off toward an
//     hour, and an event that changes what its close waits for (a result Dispatch records) must
//     make it at once while its retry is minutes out.
//
// The front (forwardingFront) differs from left-issue-reads.sh's in one way: it sends Dispatch a
// copy of each held read and drops the answer, so Dispatch serves and logs each read the daemon
// makes while the daemon still sees no answer and gives the read up at its client's 10 s. So
// Dispatch's request log (`dispatch: request`, with the path) counts the daemon's results reads,
// which a front that never forwards keeps from Dispatch. dispatch-sees-each-read is the control of
// that count: Dispatch's lines must equal the front's arrivals, issue by issue, and must not be
// zero for the issues whose reads go on.
//
// Run it with scripts/e2e/lib/live-daemon-proof.sh's live_daemon_proof, as left-issue-reads.sh
// runs TestLeftIssueReadsLive. It names no symbol of the change it judges, so it builds on main
// with left_issue_reads_live_test.go and dispatch_front_live_test.go copied beside it.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	// accReadsAskedLine is the workflow's line for each ask of a read of an issue's checks.
	accReadsAskedLine = "workflow: a read of an issue's checks is asked for"
	// accReadsDispatchLine is Dispatch's line for each request it served (accesslog.Message).
	accReadsDispatchLine = "dispatch: request"
	// accReadsTimeOutWithin bounds how soon after the boot each of the three issues' reads timed
	// out twice. The outbox can take K1's and K2's reads, two rows of each where the boot's ask
	// queued a second, in turn ahead of K3's for over 90 s (seen at main and at the head on
	// 2026-12-18), so the bound is five minutes; the front's arrivals show when K3's came.
	accReadsTimeOutWithin = 5 * time.Minute
	// accReadsK3Failures is how many failed attempts K3's read makes before k3-backs-off reads its
	// next_at: the ninth delay of the climb to an hour is 256 s, where fault.Backoff stops at 64 s.
	accReadsK3Failures = 9
	// accReadsK3FailuresWithin bounds when that ninth failure comes after the boot: about six
	// minutes on the delays 1 to 128 s, each after a 10 s timeout, longer where reads take turns.
	accReadsK3FailuresWithin = 14 * time.Minute
	// accReadsK3Least is the least the ninth failure's retry may wait after its read ended.
	accReadsK3Least = 240 * time.Second
	// accReadsRearmLeast is how far the retry of K3's read must stand past the event's moment, so
	// that a read within accReadsRearmWithin of the event is the event's and not the retry's.
	accReadsRearmLeast = 120 * time.Second
	// accReadsRearmWithin bounds how soon after Dispatch answers the result's record the front
	// receives K3's next results read: the event reaches the daemon over the broker, the ask
	// makes the waiting row due, and the row's lane runs it.
	accReadsRearmWithin = 15 * time.Second
	// accReadsRearmReadyWithin bounds the wait for a moment when every close_read row of K3 is
	// unleased and due at least accReadsRearmLeast out, the moment the event is sent at.
	accReadsRearmReadyWithin = 5 * time.Minute
)

// accReadsProof is one run: left-issue-reads.sh's proof with the forwarding front in place of the
// front that never forwards, Dispatch's log kept in memory beside dispatch.log, and K3.
type accReadsProof struct {
	*leftReadsProof
	fwd         *forwardingFront
	dispatchLog *syncBuffer
	k3          string
}

// TestLeftIssueReadsCountedAtDispatchLive holds the rows the file's header names, in order.
func TestLeftIssueReadsCountedAtDispatchLive(t *testing.T) {
	// Not parallel, for TestLeftIssueReadsLive's reasons: it gives the process back the operator's
	// own environment, and its rows hold the daemon to spans of the wall clock.
	fixtureenv.Live(t)
	a := newAccReadsProof(t)
	a.row("reads-time-out", a.readsTimeOut)
	a.evidenceRows("before the backlog")
	a.row("backlog", a.backlog)
	a.row("k1-dropped-at-its-leave", a.k1DroppedAtItsLeave)
	a.row("k3-backs-off-toward-an-hour", a.k3BacksOff)
	a.row("k3-event-reads-at-once", a.k3EventReadsAtOnce)
	a.row("k1-never-read-again", a.k1NeverReadAgain)
	a.row("dispatch-sees-each-read", a.dispatchSeesEachRead)
	a.evidenceRows("after the rows")
	if len(a.failed) > 0 {
		t.Errorf("rows that failed: %s", strings.Join(a.failed, ", "))
	}
}

func newAccReadsProof(t *testing.T) *accReadsProof {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/left-issue-reads.sh")
	proof.cfg.Project = "LA" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {ProductionCheck: claim.RoleTester}}
	proof.cfg.Linger = time.Hour
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	r := &leftReadsProof{liveProof: proof, moved: map[string]time.Time{}, left: map[string]time.Time{}}
	a := &accReadsProof{leftReadsProof: r, dispatchLog: &syncBuffer{}}
	r.note("project %s", r.cfg.Project)

	root := proofCheckoutRoot(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		r.evidence = filepath.Dir(daemonLog)
	}
	r.github = startStatesGitHub(t)
	// startStatesDispatch, with Dispatch's output kept in memory as well, so the rows read its
	// request log as it writes it.
	if natsURL == "" {
		t.Fatalf("%s names no broker for Dispatch to publish its events on", liveNATSURLEnv)
	}
	options := scratchDispatchOptions{root: root, natsURL: natsURL, github: r.github.url, binary: os.Getenv(statesDispatchBinEnv), env: []string{
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_TEST_CI_RECONCILE_AT_START=1",
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL=" + statesReconcileInterval.String(),
	}}
	options.log = a.dispatchLog
	if r.evidence != "" {
		options.log = io.MultiWriter(evidenceFile(t, filepath.Join(r.evidence, "dispatch.log")), a.dispatchLog)
	}
	r.dispatch = &handoffDispatch{scratchDispatch: startScratchDispatchOn(t, options), client: &http.Client{Timeout: 30 * time.Second}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	a.fwd = newForwardingFront(t, r.dispatch.base)
	r.cfg.DispatchURL = a.fwd.URL()
	r.setUpDispatch()
	a.fileK3()
	r.seed()
	a.seedK3()
	for _, key := range a.all() {
		a.fwd.hold(leftReadsResults(key))
	}
	if r.evidence != "" {
		t.Cleanup(a.frontEvidence)
	}

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	r.daemonLog = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, o, slog.New(r.daemonLog))
	r.booted = time.Now()
	r.note("Dispatch %s; the forwarding front %s holds and copies to Dispatch GET %s, %s and %s; daemon booted at dispatch_url %s",
		r.dispatch.base, a.fwd.URL(), leftReadsResults(r.k1), leftReadsResults(r.k2), leftReadsResults(a.k3), r.cfg.DispatchURL)
	return a
}

// all is K1, K2 and K3.
func (a *accReadsProof) all() []string { return []string{a.k1, a.k2, a.k3} }

// accReadsVerification is K3's Verification document: one check, so Dispatch records a result of it.
const accReadsVerification = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The scratch Dispatch records a result against the check.\n:::\n"

// fileK3 files K3 as setUpDispatch files K1 and K2, with a Verification document of one check.
func (a *accReadsProof) fileK3() {
	var created struct {
		Key string `json:"key"`
	}
	a.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]any{"project": a.cfg.Project, "title": "A merged issue that stays in verifying", "force": true}, http.StatusCreated, &created)
	if created.Key == "" {
		a.t.Fatal("Dispatch created K3 with no key")
	}
	a.k3 = created.Key
	a.dispatch.user(http.MethodPatch, "/api/v1/issues/"+a.k3, map[string]any{"status": "testing", "labels": []string{"legion"}}, http.StatusOK, nil)
	a.dispatch.user(http.MethodPost, "/api/v1/issues/"+a.k3+"/artifacts", map[string]any{"name": "verification.md", "content": accReadsVerification}, http.StatusCreated, nil)
	a.note("filed K3 %s, with no production check, at testing with the legion label and a Verification document of check k1", a.k3)
}

// seedK3 records K3 as seed records K1, with no production check.
func (a *accReadsProof) seedK3() {
	t := a.t
	ctx := context.Background()
	entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	stored, err := json.Marshal(record.StoredWait{Entered: entered})
	if err != nil {
		t.Fatal(err)
	}
	listed := a.dispatch.issue(a.k3)
	merge := leftReadsMerge(a.k3, 103, entered)
	now := time.Now()
	if err := store.Transact(ctx, a.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, a.records, record.Issue{
			Key: a.k3, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: a.k3, Project: a.cfg.Project,
			Title: listed.Title, Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing",
			Rank: listed.Rank, LastDispatchSeq: listed.LastSeq, CloseWaitSince: &entered, CloseWait: stored,
		}, phase.Verifying); err != nil {
			return err
		}
		if _, err := a.records.PutMergeSnapshot(ctx, tx, a.k3, merge); err != nil {
			return err
		}
		read, err := record.NewOutboxRow(a.k3, record.CloseRead{Generation: 1}, now)
		if err != nil {
			return err
		}
		return a.records.Enqueue(ctx, tx, read)
	}); err != nil {
		t.Fatalf("seed K3: %v", err)
	}
	if _, err := a.st.OpenTreeLifecycle(ctx, a.project, a.k3, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", a.k3, err)
	}
	a.note("seeded K3 %s in verifying at generation 1 since its merge at %s, with one close_read row due now", a.k3, leftReadsStamp(entered))
}

// readsTimeOut: within accReadsTimeOutWithin of the boot the front held two reads of each issue's
// results that ended, each 9 to 12 s after it arrived, and Dispatch answered each copy.
func (a *accReadsProof) readsTimeOut() {
	deadline := a.booted.Add(accReadsTimeOutWithin)
	for {
		enough := true
		for _, key := range a.all() {
			enough = enough && len(forwardedEnded(a.fwd.arrivals(leftReadsResults(key)))) >= 2
		}
		if enough {
			break
		}
		if time.Now().After(deadline) {
			a.fail("held-to-timeout", "within %s of the boot the front held %s, want two ended reads of each issue's results", accReadsTimeOutWithin, a.heldSummary3())
		}
		time.Sleep(leftReadsPoll)
	}
	for _, key := range a.all() {
		for i, arrival := range forwardedEnded(a.fwd.arrivals(leftReadsResults(key))) {
			took := arrival.Ended.Sub(arrival.Arrived)
			a.note("%s: held read %d arrived at %s, Dispatch answered its copy %d, and the daemon gave it up %s later", key, i+1, leftReadsStamp(arrival.Arrived), arrival.Forwarded, took.Round(time.Millisecond))
			if took < leftReadsHeldLeast || took > leftReadsHeldMost {
				a.fail("held-to-timeout", "%s's held read %d ended %s after it arrived, want %s to %s", key, i+1, took.Round(time.Millisecond), leftReadsHeldLeast, leftReadsHeldMost)
			}
			if arrival.Forwarded != http.StatusOK {
				a.fail("copy-answered", "Dispatch answered the copy of %s's held read %d with %d (%s), want 200", key, i+1, arrival.Forwarded, arrival.CopyError)
			}
		}
	}
}

// k1DroppedAtItsLeave: by K1's leave plus leftReadsGoneWithin K1 has no close_read row, and the
// daemon logged which way it ended: the leave's drop of a row that waited, the executor's end of a
// read it held at the leave, or the executor's end, with no call, of a read nothing uses.
func (a *accReadsProof) k1DroppedAtItsLeave() {
	left := a.leftAt(a.k1)
	if left.IsZero() {
		a.fail("row-gone", "%s was never moved to backlog", a.k1)
	}
	gone := left.Add(leftReadsGoneWithin)
	for {
		reads := leftReadsOfKind(a.rowsOf(a.k1), record.OutboxKindCloseRead)
		if len(reads) == 0 {
			a.note("%s has no close_read row %s after its leave", a.k1, time.Since(left).Round(time.Millisecond))
			break
		}
		if time.Now().After(gone) {
			a.fail("row-gone", "%s still has close_read rows %s after its leave: %s", a.k1, leftReadsGoneWithin, leftReadsLines(reads))
		}
		time.Sleep(leftReadsPoll)
	}
	ways := map[string]string{
		leftReadsDropLine:     "the leave's drop, in the leave's transaction",
		leftReadsFinishedLine: "the executor's end after the failed read it held at the leave",
	}
	lines := a.daemonLog.matching(func(line loggedRecord) bool {
		if line.Attrs["issue"] != a.k1 {
			return false
		}
		_, named := ways[line.Message]
		return named || (line.Message == leftReadsEndedLine && line.Attrs["outcome"] == "unused")
	})
	if len(lines) == 0 {
		a.fail("dropped-line", "the daemon logged no line of the end of %s's read", a.k1)
	}
	for _, line := range lines {
		way := ways[line.Message]
		if way == "" {
			way = "the executor's end with no call (outcome=unused)"
		}
		a.note("%s's read row %v ended by %s: %q at %s, %s after the leave's line", a.k1, line.Attrs["row"], way, line.Message,
			leftReadsStamp(line.at), line.at.Sub(left).Round(time.Millisecond))
	}
}

// k3BacksOff: K3's close_read row fails accReadsK3Failures times, and its next_at is then at least
// accReadsK3Least after the end, at the front, of that attempt's read.
func (a *accReadsProof) k3BacksOff() {
	path := leftReadsResults(a.k3)
	deadline := a.booted.Add(accReadsK3FailuresWithin)
	var settling time.Time
	for {
		read := leftReadsMostTried(leftReadsOfKind(a.rowsOf(a.k3), record.OutboxKindCloseRead))
		if read == nil {
			a.fail("backoff-toward-an-hour", "%s has no close_read row before its %dth failed attempt", a.k3, accReadsK3Failures)
		}
		if read.attempts < accReadsK3Failures {
			if time.Now().After(deadline) {
				a.fail("backoff-toward-an-hour", "%s's close_read row has failed %d times within %s of the boot, want %d", a.k3, read.attempts, accReadsK3FailuresWithin, accReadsK3Failures)
			}
			time.Sleep(leftReadsPoll)
			continue
		}
		starts := a.daemonLog.matching(func(line loggedRecord) bool {
			return line.Message == leftReadsStartsLine && line.Attrs["row"] == float64(read.id) && line.Attrs["attempt"] == float64(read.attempts)
		})
		var own forwardedRead
		if len(starts) > 0 {
			began := starts[len(starts)-1].at
			for _, arrival := range a.fwd.arrivals(path) {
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
				a.fail("backoff-toward-an-hour", "%s's close_read row %d has failed %d times, and the front shows no ended read for its attempt %d (%d start lines of it)",
					a.k3, read.id, read.attempts, read.attempts, len(starts))
			}
			time.Sleep(leftReadsPoll)
			continue
		}
		again := leftReadsMostTried(leftReadsOfKind(a.rowsOf(a.k3), record.OutboxKindCloseRead))
		if again == nil || again.id != read.id || again.attempts != read.attempts || !again.nextAt.Equal(read.nextAt) {
			time.Sleep(leftReadsPoll)
			continue
		}
		wait := read.nextAt.Sub(own.Ended)
		a.note("%s's close_read row %d has failed %d times; its last read ended at %s; its next_at %s is %s after that",
			a.k3, read.id, read.attempts, leftReadsStamp(own.Ended), leftReadsStamp(read.nextAt), wait.Round(time.Millisecond))
		a.note("%s's held reads so far: %s", a.k3, forwardedGaps(a.fwd.arrivals(path)))
		if wait < accReadsK3Least {
			a.fail("backoff-toward-an-hour", "%s's close_read row, failed %d times, is due %s after its last read ended, want at least %s",
				a.k3, read.attempts, wait.Round(time.Millisecond), accReadsK3Least)
		}
		return
	}
}

// k3EventReadsAtOnce: once every close_read row of K3 is unleased and due at least
// accReadsRearmLeast out, a result recorded on K3 through Dispatch's route makes the front receive
// K3's next results read within accReadsRearmWithin of Dispatch's answer, and the daemon logs the
// ask that made a row due. Every row, not only the most tried: the boot's ask can queue a second
// row, and that row's own retry must not stand in for the event's read.
func (a *accReadsProof) k3EventReadsAtOnce() {
	path := leftReadsResults(a.k3)
	ready := time.Now().Add(accReadsRearmReadyWithin)
	var rows []leftReadsRow
	var sent time.Time
	for {
		rows = leftReadsOfKind(a.rowsOf(a.k3), record.OutboxKindCloseRead)
		sent = time.Now()
		if len(rows) == 0 {
			a.fail("backed-off-first", "%s has no close_read row to make due", a.k3)
		}
		soonest := slices.MinFunc(rows, func(x, y leftReadsRow) int { return x.nextAt.Compare(y.nextAt) })
		leased := slices.ContainsFunc(rows, func(row leftReadsRow) bool { return row.leaseUntil != nil && row.leaseUntil.After(sent) })
		if !leased && soonest.nextAt.Sub(sent) >= accReadsRearmLeast {
			break
		}
		if sent.After(ready) {
			a.fail("backed-off-first", "within %s no moment came where every close_read row of %s was unleased and due at least %s out, so a read soon after an event could be a row's own retry: %s",
				accReadsRearmReadyWithin, a.k3, accReadsRearmLeast, leftReadsLines(rows))
		}
		time.Sleep(leftReadsPoll)
	}
	for _, row := range rows {
		a.note("%s's close_read row %d stands at %d failed attempts, due %s, %s after the event", a.k3, row.id, row.attempts,
			leftReadsStamp(row.nextAt), row.nextAt.Sub(sent).Round(time.Millisecond))
	}
	status, answer := a.dispatch.agentPost("/api/v1/issues/"+a.k3+"/results", map[string]any{
		"check": "k1", "verdict": "fail", "commit": headCommit(a.k3, "merge"),
		"negative_control": "Break it and watch it fail.",
		"actor":            map[string]string{"kind": "session", "id": "ses-acc-10205"},
	})
	answered := time.Now()
	if status != http.StatusCreated {
		a.fail("result-recorded", "Dispatch answered the record of a result of %s's check k1 with %d %s, want 201", a.k3, status, answer)
	}
	a.note("recorded a fail of %s's check k1 through Dispatch's results route at %s; Dispatch answered 201 at %s", a.k3, leftReadsStamp(sent), leftReadsStamp(answered))
	deadline := answered.Add(accReadsRearmWithin)
	for {
		for _, arrival := range a.fwd.arrivals(path) {
			if arrival.Arrived.After(sent) {
				a.note("the front received %s's next results read at %s, %s after Dispatch answered the record", a.k3, leftReadsStamp(arrival.Arrived),
					arrival.Arrived.Sub(answered).Round(time.Millisecond))
				asks := a.daemonLog.matching(func(line loggedRecord) bool {
					return line.Message == accReadsAskedLine && line.Attrs["issue"] == a.k3 && line.at.After(sent)
				})
				for _, ask := range asks {
					a.note("the daemon logged %q for %s at %s: outcome=%v row=%v attempts=%v", accReadsAskedLine, a.k3, leftReadsStamp(ask.at),
						ask.Attrs["outcome"], ask.Attrs["row"], ask.Attrs["attempts"])
				}
				if len(asks) == 0 {
					a.fail("ask-logged", "the daemon logged no %q for %s after the event", accReadsAskedLine, a.k3)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			a.fail("read-at-once", "the front received no read of %s's results within %s of Dispatch's answer to the record", a.k3, accReadsRearmWithin)
		}
		time.Sleep(leftReadsPoll)
	}
}

// k1NeverReadAgain: from K1's leave plus leftReadsGoneWithin to now, neither the front nor
// Dispatch's request log holds a read of K1's results.
func (a *accReadsProof) k1NeverReadAgain() {
	from := a.leftAt(a.k1).Add(leftReadsGoneWithin)
	until := time.Now()
	path := leftReadsResults(a.k1)
	var atFront []string
	for _, arrival := range a.fwd.arrivals(path) {
		if arrival.Arrived.After(from) {
			atFront = append(atFront, leftReadsStamp(arrival.Arrived))
		}
	}
	lines, err := dispatchRequests(a.dispatchLog.String())
	if err != nil {
		a.fail("dispatch-log-read", "%v", err)
	}
	var atDispatch []string
	for _, line := range lines {
		if line.method == http.MethodGet && line.path == path && line.at.After(from) {
			atDispatch = append(atDispatch, leftReadsStamp(line.at))
		}
	}
	a.note("from %s to %s (%s): the front received %d reads of %s's results, and Dispatch logged %d", leftReadsStamp(from), leftReadsStamp(until),
		until.Sub(from).Round(time.Second), len(atFront), a.k1, len(atDispatch))
	a.note("%s's held reads over the whole run: %s", a.k1, forwardedGaps(a.fwd.arrivals(path)))
	if len(atFront) > 0 || len(atDispatch) > 0 {
		a.fail("no-read-after-leave", "%s's results were read after its leave: at the front at %s; in Dispatch's log at %s",
			a.k1, strings.Join(atFront, ", "), strings.Join(atDispatch, ", "))
	}
}

// dispatchSeesEachRead: for each issue, Dispatch's log holds one GET of its results route for each
// read the front held, and K2's and K3's counts are not zero: the control that the count of
// k1-never-read-again reads the daemon's reads.
func (a *accReadsProof) dispatchSeesEachRead() {
	lines, err := dispatchRequests(a.dispatchLog.String())
	if err != nil {
		a.fail("dispatch-log-read", "%v", err)
	}
	a.note("Dispatch's log holds %d request lines", len(lines))
	for _, key := range a.all() {
		path := leftReadsResults(key)
		held := len(a.fwd.arrivals(path))
		logged := 0
		for _, line := range lines {
			if line.method == http.MethodGet && line.path == path {
				logged++
			}
		}
		a.note("%s: the front held %d reads of its results; Dispatch logged %d GET %s", key, held, logged, path)
		if logged != held {
			a.fail("counts-agree", "%s: Dispatch logged %d GET %s and the front held %d", key, logged, path, held)
		}
		if key != a.k1 && logged == 0 {
			a.fail("counts-not-blind", "Dispatch's log holds no GET %s, though %s's read goes on: the count cannot see the daemon's reads", path, key)
		}
	}
}

// heldSummary3 counts each issue's held reads and how many of them ended.
func (a *accReadsProof) heldSummary3() string {
	var parts []string
	for _, key := range a.all() {
		held := a.fwd.arrivals(leftReadsResults(key))
		parts = append(parts, fmt.Sprintf("%d reads of %s's results, %d of them ended", len(held), key, len(forwardedEnded(held))))
	}
	return strings.Join(parts, " and ")
}

// evidenceRows adds K1's, K2's and K3's outbox rows to outbox-<key>.txt.
func (a *accReadsProof) evidenceRows(when string) {
	if a.evidence == "" {
		return
	}
	for _, key := range a.all() {
		var text strings.Builder
		fmt.Fprintf(&text, "== %s, read at %s\n", when, time.Now().UTC().Format(time.RFC3339Nano))
		for _, row := range a.rowsOf(key) {
			fmt.Fprintln(&text, row)
		}
		if _, err := evidenceFile(a.t, filepath.Join(a.evidence, "outbox-"+key+".txt")).WriteString(text.String()); err != nil {
			a.t.Fatalf("write the outbox rows of %s: %v", key, err)
		}
	}
}

// frontEvidence writes front.json: every read the forwarding front held, oldest first.
func (a *accReadsProof) frontEvidence() {
	var held []forwardedRead
	for _, key := range a.all() {
		held = append(held, a.fwd.arrivals(leftReadsResults(key))...)
	}
	slices.SortFunc(held, func(x, y forwardedRead) int { return x.Arrived.Compare(y.Arrived) })
	body, err := json.MarshalIndent(held, "", "  ")
	if err != nil {
		a.t.Errorf("encode the front's held reads: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(a.evidence, "front.json"), append(body, '\n'), 0o600); err != nil {
		a.t.Errorf("write front.json: %v", err)
	}
}

// forwardingFront is dispatchFront that sends Dispatch a copy of each held GET before it holds it:
// Dispatch serves and logs the copy, and the front drops its answer, so the caller still gets no
// answer and gives the request up at its own timeout. The copy carries the caller's headers, so
// Dispatch serves it as the caller.
type forwardingFront struct {
	url      string
	upstream *url.URL
	client   *http.Client
	stop     chan struct{}

	mu   sync.Mutex
	held map[string]bool
	seen []forwardedRead
}

// forwardedRead is one held request: its path, when it reached the front, Dispatch's status for
// its copy (0 where the copy failed, with CopyError), and when its caller gave it up.
type forwardedRead struct {
	Path      string
	Arrived   time.Time
	Forwarded int
	CopyError string `json:",omitempty"`
	Ended     time.Time
}

func newForwardingFront(t *testing.T, upstream string) *forwardingFront {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse the Dispatch the front forwards to, %q: %v", upstream, err)
	}
	f := &forwardingFront{upstream: target, client: &http.Client{Timeout: 30 * time.Second}, stop: make(chan struct{}), held: map[string]bool{}}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !f.holds(r.URL.Path) {
			proxy.ServeHTTP(w, r)
			return
		}
		at := f.arrive(r.URL.Path)
		f.copyToDispatch(at, r)
		select {
		case <-r.Context().Done():
			f.end(at)
		case <-f.stop:
		}
		panic(http.ErrAbortHandler)
	}))
	f.url = server.URL
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(f.stop) })
	return f
}

func (f *forwardingFront) URL() string { return f.url }

func (f *forwardingFront) hold(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held[path] = true
}

func (f *forwardingFront) holds(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[path]
}

func (f *forwardingFront) arrive(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, forwardedRead{Path: path, Arrived: time.Now()})
	return len(f.seen) - 1
}

func (f *forwardingFront) end(at int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[at].Ended = time.Now()
}

func (f *forwardingFront) arrivals(path string) []forwardedRead {
	f.mu.Lock()
	defer f.mu.Unlock()
	var of []forwardedRead
	for _, arrival := range f.seen {
		if arrival.Path == path {
			of = append(of, arrival)
		}
	}
	return of
}

// copyToDispatch sends Dispatch the copy of the held request at, on a context of its own, so the
// copy is served whenever the caller gives the request up, and keeps Dispatch's status.
func (f *forwardingFront) copyToDispatch(at int, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	target := *f.upstream
	target.Path = strings.TrimSuffix(target.Path, "/") + r.URL.Path
	target.RawPath = ""
	target.RawQuery = r.URL.RawQuery
	status, failure := 0, ""
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err == nil {
		request.Header = r.Header.Clone()
		var response *http.Response
		if response, err = f.client.Do(request); err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			response.Body.Close()
			status = response.StatusCode
		}
	}
	if err != nil {
		failure = err.Error()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[at].Forwarded, f.seen[at].CopyError = status, failure
}

// forwardedEnded is each of held its caller gave up.
func forwardedEnded(held []forwardedRead) []forwardedRead {
	var ended []forwardedRead
	for _, arrival := range held {
		if !arrival.Ended.IsZero() {
			ended = append(ended, arrival)
		}
	}
	return ended
}

// forwardedGaps is each held read's arrival with the gap since the one before it.
func forwardedGaps(held []forwardedRead) string {
	if len(held) == 0 {
		return "none"
	}
	var parts []string
	for i, arrival := range held {
		gap := ""
		if i > 0 {
			gap = fmt.Sprintf(" (+%s)", arrival.Arrived.Sub(held[i-1].Arrived).Round(time.Second))
		}
		parts = append(parts, leftReadsStamp(arrival.Arrived)+gap)
	}
	return strings.Join(parts, ", ")
}

// dispatchRequestLine is one `dispatch: request` line of Dispatch's log.
type dispatchRequestLine struct {
	at     time.Time
	method string
	path   string
	status int
}

var dispatchLogField = regexp.MustCompile(`([A-Za-z_]+)=("(?:[^"\\]|\\.)*"|\S*)`)

// dispatchRequests is every `dispatch: request` line of text, Dispatch's output, read as JSON or
// as slog's text form. It fails where a line names the message and no path or time can be read
// from it, so a change of the log's shape cannot read as no request.
func dispatchRequests(text string) ([]dispatchRequestLine, error) {
	var out []dispatchRequestLine
	for _, raw := range strings.Split(text, "\n") {
		if !strings.Contains(raw, accReadsDispatchLine) {
			continue
		}
		fields := map[string]string{}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
			for key, value := range decoded {
				fields[key] = fmt.Sprint(value)
			}
		} else {
			for _, match := range dispatchLogField.FindAllStringSubmatch(raw, -1) {
				value := match[2]
				if unquoted, err := strconv.Unquote(value); err == nil {
					value = unquoted
				}
				fields[match[1]] = value
			}
		}
		message := fields["msg"]
		if message == "" {
			message = fields["message"]
		}
		if message != accReadsDispatchLine {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, fields["time"])
		if err != nil || fields["path"] == "" {
			return nil, fmt.Errorf("a line of Dispatch's log names %q but no time or path this driver can read: %q", accReadsDispatchLine, raw)
		}
		status, _ := strconv.ParseFloat(fields["status"], 64)
		out = append(out, dispatchRequestLine{at: at, method: fields["method"], path: fields["path"], status: int(status)})
	}
	return out, nil
}
