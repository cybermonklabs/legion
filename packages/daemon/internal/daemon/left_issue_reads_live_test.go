//go:build e2e

// The live proof that a read of an issue's checks that nothing will use ends when the issue leaves
// the workflow, while a read that an open production check will use stays and backs off past a
// minute, and that an issue keeps one read of its checks while its reads fail, on the real-process
// development stack, which scripts/e2e/left-issue-reads.sh builds with `-tags e2e` and runs over
// the nats-server and the PostgreSQL it owns (scripts/e2e/lib/live-daemon-proof.sh's run).
//
// Nothing between a person's status move and the daemon's outbox is stood in for. Dispatch is the
// real envoy-dispatch, on a database of its own, with its events on the run's broker and a GitHub
// App of the run's own whose every call goes to the check states proof's stand-in of GitHub; the
// daemon is the whole daemon (run, through startDaemonLogging), consuming Dispatch's events off the
// broker, over the fake runtime, which launches no agent. The daemon's dispatch_url names a
// dispatchFront before that Dispatch, which holds each GET of the two issues' results route
// unanswered, so each read of their checks the daemon makes fails as a route that times out fails,
// at the daemon's Dispatch client's 10 s, and which forwards every other call of the daemon's.
//
// The project, its default repository and the two issues are made through Dispatch's routes as a
// person makes them, each issue at testing with the legion label, and the daemon's record of each
// is written through its store: in verifying since its merge an hour ago, its stored wait entered
// then, its tree's lifecycle open, and one read of its checks (close_read) queued due now. K1 has no
// production check, so after its leave nothing reads its checks; K2 has an open production check
// of its merge, with its look open and its bound's timer (check_bound) queued, whose next look
// reads the newest read of the checks, and a Verification document with one after_merge check,
// against which a person records a result. The project's production_check is the tester.
//
// The rows, in order. Each prints `== <row>`, what it drove and read, and `ok <row> (<s>s)` or
// `FAIL <row> at <assertion>: ...`, and every row runs whatever an earlier one did. Any FAIL fails
// the run.
//
//   - reads-time-out, driven by the boot: within 60 s of the boot each issue's results route has
//     been read twice at the front, and each read the front holds ended 9 to 12 s after it arrived,
//     both read off the front's own clock (held-to-timeout); each issue's close_read row then has
//     at least one failed attempt in the daemon's store (row-retries).
//   - one-read-per-issue, K2 in verifying: once K2's read has failed 6 times, the front holds its
//     next read, the attempt a of a row R that the daemon's `outbox close read starts` line names,
//     and as soon as that read reaches the front the person records a result on K2 through
//     Dispatch's route. While the read was held the daemon logged an ask of K2's read
//     (asked-while-held, a precondition: without it the event came too late to make the case, on
//     any build); R is leased then, so another row of K2 carries the ask's read, whatever its
//     outcome: one the ask enqueued, or one an earlier ask queued beside R, which it expedited or
//     kept. Within 15 s after the held read ended K2 has one close_read row, R, and the daemon
//     logged the fold of K2's other read (folded); K2's next read reaches the front within 15 s
//     after the held read ended (event-read-now); from the held read's end to 3 min after the fold
//     the daemon logged no other ask of K2's read (one-ask, a precondition: a second ask would
//     queue a row the fold pulls to now, on any build); and for those 3 min every start of a read
//     of K2 names R at an attempt above a, and no read of K2 reaches the front within 2 min after
//     the first read after the fold ended (one-row-climbs).
//   - backlog: each issue moved to backlog as the person, through Dispatch's route; the daemon logs
//     `workflow: issue left the workflow` with that issue and status=backlog, and that line's
//     moment is the issue's leave, t_left (left).
//   - no-reader-no-row, K1: by t_left+15 s K1 has no close_read row (row-gone); the daemon logged,
//     for K1, the leave's drop of the waiting read, the executor's end of the read it held at the
//     leave, or the executor's end, with no call, of a read nothing uses (dropped-line); and from
//     t_left+15 s to t_left+165 s no read of K1's results reaches the front (no-read-after-leave).
//   - open-check-keeps-its-read, K2: its close_read row stands (row-kept), and so does its
//     check_bound row (timer-kept); within 8 min of the boot its close_read row has failed 8 times,
//     and its next_at is then at least 120 s after the end, at the front, of the read of that row's
//     last failed attempt: the first read of K2's results to reach the front after the daemon's
//     `outbox close read starts` line of that row and attempt (backoff-past-a-minute). Once
//     one-read-per-issue ran, the row has failed 9 times or more, each later wait twice the one
//     before. next_at is the outbox's clock, the daemon's process's own, and the front's ends are
//     that process's clock too.
//
// The evidence directory keeps front.json, every read the front held, with its path, arrival and
// end; outbox-<key>.txt, each issue's outbox rows, read before the backlog and after each of the
// last two rows; the daemon's own log (daemon.log) and Dispatch's (dispatch.log).
//
// The file names each line of the daemon it reads as a string and reads the outbox by SQL, never
// through a symbol of the daemon's that holds or reads either: so it builds against a daemon that
// lacks those lines, which the first negative control of scripts/e2e/docs/left-issue-reads.md runs
// it on.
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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The daemon's lines the rows read.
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
	// leftReadsHeldLeast and leftReadsHeldMost bound how long after it reached the front a held
	// read ends: the daemon's Dispatch client gives a request up 10 s after it sends it, and the
	// front sees the request end when the client closes its connection.
	leftReadsHeldLeast = 9 * time.Second
	leftReadsHeldMost  = 12 * time.Second
	// leftReadsTimeOutWithin is how soon after the boot each issue's read has timed out twice: the
	// second read begins a second after the first fails.
	leftReadsTimeOutWithin = time.Minute
	// leftReadsLeaveWithin bounds the wait for the daemon's leave of an issue moved to backlog,
	// whose event reaches the daemon over the broker.
	leftReadsLeaveWithin = time.Minute
	// leftReadsGoneWithin is how soon after its leave a read nothing uses is gone: in the leave's
	// own transaction where the row waits, or when the read a lane holds at the leave fails, within
	// the client's 10 s.
	leftReadsGoneWithin = 15 * time.Second
	// leftReadsQuietFor is how long after leftReadsGoneWithin the front must receive no read of
	// that issue: long enough that a read the daemon still made on its backoff would reach it.
	leftReadsQuietFor = 150 * time.Second
	// leftReadsFailures is how many failed attempts the kept read makes before backoff-past-a-minute
	// reads its next_at: the eighth delay of the climb to an hour is 128 s, where fault.Backoff
	// stops at 64 s, and each later delay is twice the one before.
	leftReadsFailures = 8
	// leftReadsFailuresWithin bounds when that eighth failure comes after the boot: about four
	// minutes on the delays 1, 2, 4, 8, 16, 32 and 64 s, each after a 10 s timeout, and sooner
	// where a fold pulled a retry to now.
	leftReadsFailuresWithin = 8 * time.Minute
	// leftReadsPastAMinute is the least the retry of the eighth failure or a later one may wait
	// after its read ended.
	leftReadsPastAMinute = 120 * time.Second
	// leftReadsSettle bounds the wait, once the kept read has failed leftReadsFailures times, for
	// the front to show the read of that row's last failed attempt ended: the client closes its
	// connection as it gives the read up, before the daemon records the failure, and the front sees
	// the close a moment after.
	leftReadsSettle = 15 * time.Second
	// leftReadsPoll is how often a row reads the front, the daemon's log and the outbox again.
	leftReadsPoll = 250 * time.Millisecond
	// leftReadsFoldAfter is how many failed attempts K2's read has made before one-read-per-issue
	// holds its next read, so the held read is attempt 7 or later: the failure of the first read
	// after the fold then leaves the row due 2^7 s or more later on the climb to an hour.
	leftReadsFoldAfter = 6
	// leftReadsFoldSetupWithin bounds the wait, from the start of one-read-per-issue, for those
	// failures and for the next read to reach the front: about two minutes after the boot on the
	// delays 1 to 32 s, each after a 10 s timeout, then the 64 s before attempt 7.
	leftReadsFoldSetupWithin = 5 * time.Minute
	// leftReadsArrivalPoll is how often one-read-per-issue reads the front while it waits for the
	// read it holds, so the person's result lands well inside that read's 10 s.
	leftReadsArrivalPoll = 20 * time.Millisecond
	// leftReadsFoldWithin is how soon after the held read ends its row has folded K2's other read,
	// and the read the fold made due now has reached the front.
	leftReadsFoldWithin = 15 * time.Second
	// leftReadsClimbFor is how long after the fold every read of K2 is the folding row's, and
	// leftReadsClimbQuiet how long after the first read after the fold ended no read of K2 may reach
	// the front: that read's failure leaves the row at a+1 failed attempts, due 2^a s ≥ 128 s on.
	leftReadsClimbFor   = 3 * time.Minute
	leftReadsClimbQuiet = 2 * time.Minute
	// leftReadsCheck is the one check of K2's Verification document, against which the person
	// records a result.
	leftReadsCheck = "c-fold"
)

// leftReadsRowFailed ends a row that failed (fail), which row recovers.
type leftReadsRowFailed struct{}

// leftReadsProof is one run of the proof: the booted daemon over the real Dispatch behind the
// front, the stand-in of GitHub Dispatch's App calls, the daemon's log as the rows read it, and the
// two issues.
type leftReadsProof struct {
	liveProof
	dispatch  *handoffDispatch
	github    *statesGitHub
	front     *dispatchFront
	daemonLog *recordingLog
	// evidence is the run's evidence directory, "" where the script names none.
	evidence string
	// k1 has no production check, and k2 an open one.
	k1, k2 string
	// booted is when the daemon's boot returned.
	booted time.Time
	// moved is when backlog moved each issue, and left when the daemon logged its leave.
	moved, left map[string]time.Time
	// current is the row being made, and failed every row that failed.
	current string
	failed  []string
}

// leftReadsRow is one outbox row of an issue, as the rows and the evidence read it.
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

// A read of an issue's checks that nothing will use ends at the issue's leave, and the daemon
// reads that issue's results no more; a read that an open production check of the issue will use
// stays, with the check's timer, and its retry backs off past a minute; and a failed read folds the
// read an event queued while it ran, so the issue keeps one read. TestLeftIssueReadsLive holds
// these on the whole daemon, in the five rows the file's header names, in order.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live), and its rows hold the daemon to spans of the wall clock (a held read's 9 to 12 s, the 15 s after a leave or a fold, the 120 s after the eighth failed read) that the load of tests beside it could push it past.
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

// newLeftReadsProof readies everything the rows drive before the daemon boots: the stand-in of
// GitHub, Dispatch with its events on the run's broker, the front before it, the project, its
// default repository and the two issues, the daemon's record of each, the front's hold of each
// issue's results route, and the daemon booted over the fake runtime.
func newLeftReadsProof(t *testing.T) *leftReadsProof {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/left-issue-reads.sh")
	// A Dispatch project key is at most ten characters (contracts ProjectKeyPattern), and the
	// daemon's project is its Dispatch project, so the run's project is a short one of its own.
	proof.cfg.Project = "LR" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {ProductionCheck: claim.RoleTester}}
	// A tree that leaves lingers as a deployment's does, past the end of the run, so no close of a
	// tree runs among the rows.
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
	r.dispatch = startStatesDispatch(t, root, natsURL, r.github.url, r.evidence)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.front = newDispatchFront(t, r.dispatch.base)
	r.cfg.DispatchURL = r.front.URL()
	r.setUpDispatch()
	r.seed()
	for _, key := range r.keys() {
		r.front.hold(leftReadsResults(key))
	}
	if r.evidence != "" {
		// Registered before the boot, so it runs after the daemon's stop: front.json then holds
		// each read the stop ended too.
		t.Cleanup(r.frontEvidence)
	}

	rt := fake.NewRuntime()
	// The runtime provisions each claim's workspace itself, so a launch reaches the fake without
	// the daemon cloning acme/widgets from github.com.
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

// keys is the two issues, K1 first.
func (r *leftReadsProof) keys() []string { return []string{r.k1, r.k2} }

// leftReadsResults is the path of key's results route, which the daemon's read of key's checks
// reads first (dispatch.Client.IssueResults).
func leftReadsResults(key string) string { return "/api/v1/issues/" + key + "/results" }

// setUpDispatch creates the run's project on Dispatch, maps liveRepo to it as its default, and files
// K1 and K2, each moved to testing and given the legion label, as a running daemon leaves an issue
// whose pull request merged. K2 gets, before the boot, a Verification document with one
// after_merge check (leftReadsCheck), against which one-read-per-issue records a result. The
// duplicate gate is forced, as setUpDispatch of the check states proof forces it.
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

// leftReadsMerge is the merge key's record holds: its pull request merged at mergedAt, an hour
// before the boot, with its final head and its merge commit named for key, so no two runs' merges
// are one commit. The snapshot is complete (record.Merge.Complete), so the read of the checks reads
// nothing of GitHub before its Dispatch call.
func leftReadsMerge(key string, number int, mergedAt time.Time) record.Merge {
	return record.Merge{Number: number, Head: headCommit(key, "head"), SHA: headCommit(key, "merge"), Base: "main", Repo: liveRepo, MergedAt: mergedAt}
}

// seed records each issue as the daemon holds a root whose pull request merged and whose close
// waits on its checks, with one read of its checks queued due now, and K2's open production check
// with its bound's timer. Verifying holds no admission slot (record.SlotRule.PhaseKeepsSlot), so
// neither issue takes one.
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
	// K2's check opened at the merge, the tester's look 1 open since, holding a look id of its own,
	// so the boot gives the look no new task (workflow's RepairOpenChecks).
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

// readsTimeOut is the row reads-time-out.
func (r *leftReadsProof) readsTimeOut() {
	deadline := r.booted.Add(leftReadsTimeOutWithin)
	for {
		enough := true
		for _, key := range r.keys() {
			enough = enough && len(leftReadsEnded(r.front.arrivals(leftReadsResults(key)))) >= 2
		}
		if enough {
			break
		}
		if time.Now().After(deadline) {
			r.fail("held-to-timeout", "within %s of the boot the front held %s, want two reads of each issue's results that ended",
				leftReadsTimeOutWithin, r.heldSummary())
		}
		time.Sleep(leftReadsPoll)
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

// oneReadPerIssue is the row one-read-per-issue: the held read and the person's result during it
// (holdReadWithAnAsk: asked-while-held), the fold and the event's read (foldAndEventRead: folded,
// event-read-now), and the one row's climb after them (oneRowClimbs: one-ask, one-row-climbs).
func (r *leftReadsProof) oneReadPerIssue() {
	held := r.holdReadWithAnAsk()
	fold, firstEnd := r.foldAndEventRead(held)
	r.oneRowClimbs(held, fold, firstEnd)
}

// leftReadsHeld is the read of K2's results that one-read-per-issue holds at the front: the
// results path, the read's place among the front's reads of that path, when it arrived and ended,
// and the row and the attempt that the daemon's start line of it names.
type leftReadsHeld struct {
	path    string
	place   int
	arrived time.Time
	ended   time.Time
	row     float64
	attempt float64
}

// holdReadWithAnAsk waits until K2's read has failed leftReadsFoldAfter times, holds its next read
// at the front, records the person's result on K2 as soon as that read arrives, and checks
// asked-while-held once the read ends.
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
	// Counted once the failures are in the store, so the read it waits for is a later attempt's.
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
	// R is leased while its read is held, and an ask counts only a row no live lease holds
	// (record.Store.OutboxWaiting), so another row of K2 carries an ask made then, whatever its
	// outcome: a row it enqueued, or one an earlier ask queued beside R, which it expedited or
	// kept, as on a build that folds nothing.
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

// foldAndEventRead checks folded and event-read-now: within leftReadsFoldWithin after the held read
// ended, K2 has the held read's row alone and the daemon logged its fold, and K2's next read has
// reached the front. It answers the fold's line and when that next read ended.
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

// oneRowClimbs watches the daemon and the front for leftReadsClimbFor after the fold and
// leftReadsClimbQuiet after the first read after it ended (firstEnd), then checks one-ask and
// one-row-climbs.
func (r *leftReadsProof) oneRowClimbs(held leftReadsHeld, fold loggedRecord, firstEnd time.Time) {
	climbUntil, quietUntil := fold.at.Add(leftReadsClimbFor), firstEnd.Add(leftReadsClimbQuiet)
	until := climbUntil
	if quietUntil.After(until) {
		until = quietUntil
	}
	r.note("the first read after the fold ended at %s; watching the daemon and the front until %s", leftReadsStamp(firstEnd), leftReadsStamp(until))
	if wait := time.Until(until); wait > 0 {
		time.Sleep(wait)
	}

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

// within waits, polling every poll, until done holds, and fails the row at assertion with the
// text why gives once deadline passes without it.
func (r *leftReadsProof) within(assertion string, deadline time.Time, poll time.Duration, done func() bool, why func() string) {
	for !done() {
		if time.Now().After(deadline) {
			r.fail(assertion, "%s", why())
		}
		time.Sleep(poll)
	}
}

// endOf is when the read of path the front held at place i ended, and fails the row at assertion
// where the front shows no end of it by leftReadsHeldMost and leftReadsSettle after it arrived.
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

// leftReadsAsks is each of asks with its moment and outcome, for a failure's text.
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

// backlog is the row backlog.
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
			return
		}
		if time.Now().After(deadline) {
			r.fail("left", "the daemon logged no %q with status=backlog of %s within %s of the move", leftReadsLeaveLine, strings.Join(missing, " or "), leftReadsLeaveWithin)
		}
		time.Sleep(leftReadsPoll)
	}
}

// leftAt is key's leave as the daemon logged it, or, where it logged none, when backlog moved key;
// zero where backlog moved nothing.
func (r *leftReadsProof) leftAt(key string) time.Time {
	if at, ok := r.left[key]; ok {
		return at
	}
	return r.moved[key]
}

// noReaderNoRow is the row no-reader-no-row.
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
	quietUntil := gone.Add(leftReadsQuietFor)
	r.note("watching the front for a read of %s's results from %s to %s", r.k1, leftReadsStamp(gone), leftReadsStamp(quietUntil))
	if wait := time.Until(quietUntil); wait > 0 {
		time.Sleep(wait)
	}
	var read []string
	for _, arrival := range r.front.arrivals(leftReadsResults(r.k1)) {
		if !arrival.Arrived.Before(gone) && !arrival.Arrived.After(quietUntil) {
			read = append(read, leftReadsStamp(arrival.Arrived))
		}
	}
	if len(read) > 0 {
		r.fail("no-read-after-leave", "the front received reads of %s's results at %s, %s to %s after its leave",
			r.k1, strings.Join(read, ", "), leftReadsGoneWithin, leftReadsGoneWithin+leftReadsQuietFor)
	}
	r.note("the front received no read of %s's results from %s to %s after its leave", r.k1, leftReadsGoneWithin, leftReadsGoneWithin+leftReadsQuietFor)
}

// openCheckKeepsItsRead is the row open-check-keeps-its-read.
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
		// The read whose failure set next_at is the row's attempt read.attempts. An ask while the
		// row runs can queue a second close_read row beside it (the boot's, the tick's, the result's
		// of one-read-per-issue), but the issue's lane runs one row at a time, so the first read of
		// K2's results to reach the front after that attempt's start line is that attempt's own, and
		// no other row's read stands in for it.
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

// rowsOf is key's outbox rows, oldest first, as the daemon's store holds them now.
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

// leftReadsOfKind is each of rows of kind.
func leftReadsOfKind(rows []leftReadsRow, kind record.OutboxKind) []leftReadsRow {
	var of []leftReadsRow
	for _, row := range rows {
		if row.kind == string(kind) {
			of = append(of, row)
		}
	}
	return of
}

// leftReadsMostTried is the row of rows with the most attempts, nil for no row.
func leftReadsMostTried(rows []leftReadsRow) *leftReadsRow {
	if len(rows) == 0 {
		return nil
	}
	most := slices.MaxFunc(rows, func(a, b leftReadsRow) int { return a.attempts - b.attempts })
	return &most
}

// leftReadsLines is rows, one per line, for a failure's text.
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

// leftReadsEnded is each of held that its caller gave up.
func leftReadsEnded(held []frontArrival) []frontArrival {
	var ended []frontArrival
	for _, arrival := range held {
		if !arrival.Ended.IsZero() {
			ended = append(ended, arrival)
		}
	}
	return ended
}

// heldSummary counts each issue's held reads and how many of them ended, for a failure's text.
func (r *leftReadsProof) heldSummary() string {
	var parts []string
	for _, key := range r.keys() {
		held := r.front.arrivals(leftReadsResults(key))
		parts = append(parts, fmt.Sprintf("%d reads of %s's results, %d of them ended", len(held), key, len(leftReadsEnded(held))))
	}
	return strings.Join(parts, " and ")
}

// leftReadsStamp is at as a line of the proof names a moment.
func leftReadsStamp(at time.Time) string { return at.UTC().Format("15:04:05.000") }

// outboxEvidence adds each issue's outbox rows as they stand now, under when, to the issue's
// outbox-<key>.txt in the evidence directory.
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

// frontEvidence writes front.json to the evidence directory: every read the front held, in the
// order they reached it, each with its path, its arrival and its end, zero for one its caller never
// gave up.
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

// row makes one row between its `== name` and its `ok name (<s>s)` or the FAIL line its failing
// assertion printed. A row that fails ends there, and the rows after it run.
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

// fail ends the row being made, naming the assertion that did not hold.
func (r *leftReadsProof) fail(assertion, format string, args ...any) {
	fmt.Printf("FAIL %s at %s: %s\n", r.current, assertion, fmt.Sprintf(format, args...))
	r.failed = append(r.failed, r.current)
	panic(leftReadsRowFailed{})
}
