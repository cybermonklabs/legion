package workflow

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// refusedTesterTask is the task the tester's phases row holds for its entry 3 in these tests.
const refusedTesterTask = "Test the change. Issue: LEGION-209. Phase: testing."

// refusedTester is the claim token of LEGION-209's tester, the role's own claim, as the engine's
// project (testEngine's LEGION) spells it.
const refusedTester claim.Token = "legion-legion-legion-209-tester"

// reportRefusal applies one report of a launch of claim, the tester's, that LEGION-209's pod pod-1
// refused, under event id.
func reportRefusal(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, token claim.Token) {
	t.Helper()
	if _, err := intake.ApplyFact(t.Context(), pool, "supervise", id, intake.PodRefusedLaunch{Issue: "LEGION-209", Role: claim.RoleTester,
		Claim: token, Pod: "pod-1", Detail: "the pod pod-1 of LEGION-209 was built before its launchers waited for a start's credential"}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the refusal's report: %v", err)
	}
}

// queuedStarts is every supervise start the outbox holds for LEGION-209, in order.
func queuedStarts(t *testing.T, pool *pgxpool.Pool) []record.SuperviseRequest {
	t.Helper()
	return superviseRowsOf(t, pool, "LEGION-209", "start")
}

// queueStart writes start as a row of LEGION-209's outbox, as the workflow queues one.
func queueStart(t *testing.T, pool *pgxpool.Pool, start record.SuperviseRequest) {
	t.Helper()
	seedOutboxRow(t, pool, "LEGION-209", start)
}

// startClaim is the claim start reaches when it runs (record.SuperviseRequest.ClaimOf): the claim
// it names, else the role's own token, which a writer names none of.
func startClaim(t *testing.T, start record.SuperviseRequest) claim.Token {
	t.Helper()
	token, err := start.ClaimOf("legion", "LEGION-209")
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// wantOwedEntryStart fails t unless start is the tester's owed entry 3 of testing: the task its
// phases row stores, marked as a resend of that entry, and marked with pod, the pod whose refusal
// queued it (record.SuperviseRequest.RefusedPod).
func wantOwedEntryStart(t *testing.T, start record.SuperviseRequest, pod string) {
	t.Helper()
	if start.Role != claim.RoleTester || start.Phase != phase.Testing || start.Entry != 3 || !strings.HasPrefix(start.Task, refusedTesterTask) || !start.ResendEntry ||
		start.RefusedPod != pod || startClaim(t, start) != refusedTester {
		t.Fatalf("the queued start is %+v, want the tester's owed entry 3 of testing, its stored task %q, marked as a resend of that entry and with the refused pod %s",
			start, refusedTesterTask, pod)
	}
}

// A launch its issue's pod refused is told on the issue and to the controller at each report, and
// the workflow queues a start of the claim wherever no queued start stands that brings the claim
// back once another pod stands, read in the report's own transaction. Which launch the pod
// refused is no part of the rule: an outbox start's own launch, whose row then waits for the pod;
// the turn of a launch the wake pacing held, whose start row had finished when it delivered its
// task; a retry of a launch whose write failed; a crash relaunch; an operator's resume. The
// suspension each ended in retired the task the claim held, so the start queued is the owed
// entry's: the entry and the task text the tester's phases row holds, marked as a resend of that
// entry, so the claim takes that same work again.
//
// A start of the claim's own stands behind it, and so does a start of its role that names no
// claim, which reaches the role's own claim. A wake's start does not: it finishes without acting
// on a claim the daemon suspended, which every claim whose launch its pod refused is. Nor does a
// start of another claim of the role, or one of an earlier run of the issue, which finishes
// without acting. The report an hour later, while the start the first one queued stands, queues
// none.
func TestALaunchItsPodRefusedQueuesAStartWhereNoQueuedStartBringsTheClaimBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		queued *record.SuperviseRequest
		queues bool
	}{
		{name: "no start queued", queues: true},
		{name: "the claim's own start", queued: &record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester,
			Generation: 1, Phase: phase.Testing, Entry: 3, Task: refusedTesterTask}},
		{name: "a start of its role naming no claim", queued: &record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleTester,
			Generation: 1, Phase: phase.Testing, Entry: 3, Task: refusedTesterTask}},
		{name: "a wake's start of the claim", queued: &record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester,
			Generation: 1, WakeKind: pods.WakeChecks, WakeDetail: "the checks of the head settled"}, queues: true},
		{name: "a start of another claim of its role", queued: &record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleTester,
			Claim: "legion-legion-legion-209-implementer", Generation: 1}, queues: true},
		{name: "a start of an earlier run", queued: &record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester}, queues: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedTestingIssue(t, pool, "LEGION-209")
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Entry: 3, EntryTask: refusedTesterTask,
				EntryRaisedAt: time.Now().UTC().Add(-time.Hour)})
			engine := testEngine(config.DesignGateRootIssues, nil)
			seeded := 0
			if tc.queued != nil {
				queueStart(t, pool, *tc.queued)
				seeded = 1
			}

			reportRefusal(t, pool, engine, "pod-refused:legion-legion-legion-209-tester:1", refusedTester)
			got := queuedStarts(t, pool)
			if !tc.queues {
				if len(got) != seeded {
					t.Fatalf("the report beside a start that brings the claim back left the starts %+v, want only the one queued before it", got)
				}
			} else {
				if len(got) != seeded+1 {
					t.Fatalf("the report left the starts %+v, want one more than the %d queued before it: nothing queued brings the claim back", got, seeded)
				}
				wantOwedEntryStart(t, got[len(got)-1], "pod-1")
			}
			reportRefusal(t, pool, engine, "pod-refused:legion-legion-legion-209-tester:2", refusedTester)
			if again := queuedStarts(t, pool); len(again) != len(got) {
				t.Fatalf("the report an hour later left the starts %+v, want the %d the first report left", again, len(got))
			}
			if posted := messageBodies(t, pool); len(posted) != 2 || !strings.Contains(posted[0], "pod-1") {
				t.Fatalf("the issue was told %v, want one message per report, naming the pod", posted)
			}
			if kinds := controllerNoticesOn(t, pool, "LEGION-209"); len(kinds) != 2 || kinds[0] != string(record.PodWaitHeldNotice) || kinds[1] != string(record.PodWaitHeldNotice) {
				t.Fatalf("the controller was told %v, want one %s notice per report", kinds, record.PodWaitHeldNotice)
			}
		})
	}
}

// The claim whose start a refused launch queues is the worker of its role's step by the one rule
// every reader of that claim reads (record.WorkerClaim), not the claim the role's phases row
// names: a row whose step a new generation cleared keeps the claim of the agent that last worked
// it, here another key's, and the worker of the role is then the role's own claim, whose launch
// the pod refused. So that claim is sent the owed entry's start, the entry and the task the row
// holds, as a resend.
func TestARefusedLaunchOfTheRolesWorkerIsSentTheOwedEntryWhateverClaimItsRowNames(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: "legion-legion-legion-209-implementer", Entry: 3,
		EntryTask: refusedTesterTask, EntryRaisedAt: time.Now().UTC().Add(-time.Hour)})
	engine := testEngine(config.DesignGateRootIssues, nil)

	reportRefusal(t, pool, engine, "pod-refused:legion-legion-legion-209-tester:1", refusedTester)
	got := queuedStarts(t, pool)
	if len(got) != 1 {
		t.Fatalf("the report queued %+v, want one start", got)
	}
	wantOwedEntryStart(t, got[0], "pod-1")
}

// A refused launch queues no start the outbox would finish without acting, which is the start of
// the role of a stopped task's step (StoppedStepRole) and any start of a member of a lingering
// tree (the daemon outbox's start): such a start would bring the claim back no more than none, and
// its end would leave the claim as it found it. The issue and the controller are still told. The
// twins are queued their start as before: a task stopped at another role's step, whose start of no
// phase reaches the tester, and the same child under a root that does not linger, whose tester is
// sent its owed entry.
func TestARefusedLaunchIsQueuedNoStartTheOutboxWouldFinishWithoutActing(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		stand func(t *testing.T, pool *pgxpool.Pool)
		// want checks the starts the report queued; nil wants none.
		want func(t *testing.T, starts []record.SuperviseRequest)
	}{
		{name: "the tester's own step stopped", stand: stoppedTaskAt(phase.Testing)},
		{name: "a member of a lingering tree", stand: lingeringTreeMember(&until)},
		{name: "twin: a task stopped at the implementer's step", stand: stoppedTaskAt(phase.Implementing), want: func(t *testing.T, starts []record.SuperviseRequest) {
			if len(starts) != 1 || starts[0].Role != claim.RoleTester || startClaim(t, starts[0]) != refusedTester || starts[0].Phase != "" || starts[0].RefusedPod != "pod-1" {
				t.Fatalf("the report queued %+v, want one start of the tester's claim, of no phase, marked with the refused pod pod-1", starts)
			}
		}},
		{name: "twin: a member of a tree that does not linger", stand: lingeringTreeMember(nil), want: func(t *testing.T, starts []record.SuperviseRequest) {
			if len(starts) != 1 {
				t.Fatalf("the report queued %+v, want one start", starts)
			}
			wantOwedEntryStart(t, starts[0], "pod-1")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			tc.stand(t, pool)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Entry: 3, EntryTask: refusedTesterTask,
				EntryRaisedAt: time.Now().UTC().Add(-time.Hour)})
			engine := testEngine(config.DesignGateRootIssues, nil)

			reportRefusal(t, pool, engine, "pod-refused:legion-legion-legion-209-tester:1", refusedTester)
			got := queuedStarts(t, pool)
			if tc.want == nil {
				if len(got) != 0 {
					t.Fatalf("the report queued %+v, want no start: the outbox would finish it without acting", got)
				}
			} else {
				tc.want(t, got)
			}
			if kinds := controllerNoticesOn(t, pool, "LEGION-209"); len(kinds) != 1 || kinds[0] != string(record.PodWaitHeldNotice) {
				t.Fatalf("the controller was told %v, want one %s notice", kinds, record.PodWaitHeldNotice)
			}
		})
	}
}

// stoppedTaskAt seeds LEGION-209 held for its task stopped at the step of phase from
// (record.HoldTaskStopped), the stopped task's step whose role StoppedStepRole answers.
func stoppedTaskAt(from phase.Phase) func(t *testing.T, pool *pgxpool.Pool) {
	return func(t *testing.T, pool *pgxpool.Pool) {
		seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-209",
			Project: "LEGION", Title: "LEGION-209", Phase: phase.Held, Hold: &record.Hold{From: from, Reason: record.HoldTaskStopped}, Generation: 1,
			Status: "in_progress", Rank: "U", HandedOver: true})
	}
}

// lingeringTreeMember seeds LEGION-209 in testing as a member of LEGION-208's tree, whose root
// lingers until linger where linger is set, and works in implementing where it is nil.
func lingeringTreeMember(linger *time.Time) func(t *testing.T, pool *pgxpool.Pool) {
	return func(t *testing.T, pool *pgxpool.Pool) {
		root := "LEGION-208"
		status, at := "in_progress", phase.Implementing
		if linger != nil {
			status, at = "done", phase.Done
		}
		seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION",
			Title: "root", Phase: at, Generation: 1, Status: status, Rank: "U", LingerUntil: linger})
		seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root,
			Project: "LEGION", Title: "child", Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "V"})
	}
}

// The report of a refused launch tells the issue and the controller what starts the claim again,
// and says nothing starts it where nothing does. A start of the claim, queued for the refusal or
// standing, starts it once another pod stands. A refused launch whose start the outbox would finish
// without acting is queued none, and the report names what starts the claim instead: the restart of
// the stopped task whose step is the tester's, or the re-admission of the lingering tree the issue
// is a member of, each logged. An issue out of the workflow, such as one whose look or retro had its
// launch refused after its start row finished, is queued no start either, and its report says that
// nothing starts the claim until a start of it is queued and that no start waits to open the pod's
// update round, which for a launcher before the credential wait only a waiting start opens; the
// skip is logged as the other two are. The control is the same closed issue beside a start of the
// claim that stands, whose report says the claim starts once another pod stands.
func TestTheReportOfARefusedLaunchSaysWhatStartsTheClaimAgain(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC)
	closed := func(t *testing.T, pool *pgxpool.Pool) {
		seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-209",
			Project: "LEGION", Title: "LEGION-209", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", HandedOver: true})
	}
	const (
		restarts   = "the daemon starts the tester again once another pod stands."
		outOfFlow  = "the issue is out of the workflow and no start of the tester is queued, so nothing starts it again until one is, and no start waits to open that pod's update round for it."
		closedSkip = "workflow: no start is queued for a refused launch of a claim whose issue is out of the workflow; nothing starts it until a start of it is queued"
	)
	for _, tc := range []struct {
		name   string
		stand  func(t *testing.T, pool *pgxpool.Pool)
		queued *record.SuperviseRequest
		told   string
		// logged is the line that names the start the report queued none of; "" for none.
		logged string
	}{
		{name: "a start queued for the refusal", stand: func(t *testing.T, pool *pgxpool.Pool) { seedTestingIssue(t, pool, "LEGION-209") }, told: restarts},
		{name: "the tester's own step stopped", stand: stoppedTaskAt(phase.Testing),
			told:   "the tester's step is of a stopped task, so the daemon starts the tester again only if that task is restarted.",
			logged: "workflow: no start is queued for a refused launch of the role of a stopped task's step; the task's restart starts it"},
		{name: "a member of a lingering tree", stand: lingeringTreeMember(&until),
			told:   "the issue's tree lingers, so the daemon starts the tester again only if the tree is re-admitted.",
			logged: "workflow: no start is queued for a refused launch of a member of a lingering tree; re-admission starts it"},
		{name: "an issue out of the workflow", stand: closed, told: outOfFlow, logged: closedSkip},
		{name: "control: an issue out of the workflow beside a start of the claim", stand: closed, told: restarts,
			queued: &record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Generation: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			tc.stand(t, pool)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Entry: 3, EntryTask: refusedTesterTask,
				EntryRaisedAt: time.Now().UTC().Add(-time.Hour)})
			if tc.queued != nil {
				queueStart(t, pool, *tc.queued)
			}
			var logged bytes.Buffer
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))

			reportRefusal(t, pool, engine, "pod-refused:legion-legion-legion-209-tester:1", refusedTester)
			posted := messageBodies(t, pool)
			if len(posted) != 1 || !strings.HasSuffix(posted[0], "Nothing is charged; "+tc.told) {
				t.Fatalf("the issue was told %q, want one message ending %q", posted, "Nothing is charged; "+tc.told)
			}
			if kinds := controllerNoticesOn(t, pool, "LEGION-209"); len(kinds) != 1 || kinds[0] != string(record.PodWaitHeldNotice) {
				t.Fatalf("the controller was told %v, want one %s notice", kinds, record.PodWaitHeldNotice)
			}
			lines := logged.String()
			for _, line := range []string{closedSkip, "for a refused launch of the role of a stopped task's step", "for a refused launch of a member of a lingering tree"} {
				if strings.Contains(lines, line) != strings.Contains(tc.logged, line) {
					t.Fatalf("the log holds %q, want the line %q only where the report queued no start for that reason (%q)", lines, line, tc.logged)
				}
			}
			if tc.logged == "" {
				return
			}
			skip := ""
			for _, line := range strings.Split(lines, "\n") {
				if strings.Contains(line, tc.logged) {
					skip = line
				}
			}
			if !strings.Contains(skip, "issue=LEGION-209") || !strings.Contains(skip, "claim="+string(refusedTester)) {
				t.Fatalf("the skip's line is %q, want it to name LEGION-209 and the tester's claim", skip)
			}
		})
	}
}

// The end of a start row of a claim whose last launch its pod refused (intake.RefusedStartEnded)
// queues the claim's start where none stands, marked with the pod the claim's machine reported
// refusing the claim when the row ended, which the fact carries: the end of that start then asks
// again only once that pod no longer refuses the claim (the daemon outbox's startRowEnded). It
// tells nobody: the refusal's own report did.
func TestAStartTheEndOfARowQueuesIsMarkedWithThePodThatRefusesTheClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Entry: 3, EntryTask: refusedTesterTask,
		EntryRaisedAt: time.Now().UTC().Add(-time.Hour)})
	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := intake.ApplyFact(t.Context(), pool, "outbox", "refused-start-ended:legion-legion-legion-209-tester:7", intake.RefusedStartEnded{
		Issue: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Pod: "pod-2"}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the end of the start row: %v", err)
	}
	got := queuedStarts(t, pool)
	if len(got) != 1 {
		t.Fatalf("the end of the start row queued %+v, want one start", got)
	}
	wantOwedEntryStart(t, got[0], "pod-2")
	if posted, kinds := messageBodies(t, pool), controllerNoticesOn(t, pool, "LEGION-209"); len(posted) != 0 || len(kinds) != 0 {
		t.Fatalf("the end of the start row told the issue %v and the controller %v, want nobody told", posted, kinds)
	}
}

// seedRefusedClaim stores the tester's claim of LEGION-209 at generation, suspended by the daemon,
// as the claim store holds a claim whose launch at that generation its pod refused, or one that has
// launched since at a later generation.
func seedRefusedClaim(t *testing.T, pool *pgxpool.Pool, token claim.Token, generation uint64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, 'legion', 'LEGION-209', 'LEGION-209', 'tester', $2, 'ses', '/sessions/ses.jsonl', 'suspended', 0, 0, 0, 0, 'daemon')`,
		string(token), int64(generation)); err != nil {
		t.Fatalf("seed the tester's claim: %v", err)
	}
}

// A fact of a refused launch is judged, in the fact's own transaction, against the claim the store
// holds: the fact names the generation of the claim whose launch the pod refused
// (intake.PodRefusedLaunch.Generation, intake.RefusedStartEnded.Generation), and a claim the store
// holds at a later generation has launched since, on the pod that replaced the refusing one. Such a
// fact tells nobody that the claim cannot be started, which is no longer true, and queues no start,
// whose owed entry would hand the running worker its task again. The two orders are set by the
// stored claim, not by time: the claim at the refused launch's generation (the fact came first) is
// told of and sent its owed entry, and the claim a generation on (the launch came first) is not.
func TestAFactOfARefusedLaunchAfterItsClaimLaunchedTellsNothingAndQueuesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ended  bool
		stored uint64
		acts   bool
	}{
		{name: "the report comes first: the claim stands at the refused launch's generation", stored: 4, acts: true},
		{name: "the claim launched first: it stands a generation on", stored: 5},
		{name: "the end of a start row comes first", ended: true, stored: 4, acts: true},
		{name: "the claim launched before the end of a start row's fact", ended: true, stored: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedTestingIssue(t, pool, "LEGION-209")
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Entry: 3, EntryTask: refusedTesterTask,
				EntryRaisedAt: time.Now().UTC().Add(-time.Hour)})
			seedRefusedClaim(t, pool, refusedTester, tc.stored)
			engine := testEngine(config.DesignGateRootIssues, nil)
			var fact intake.Fact = intake.PodRefusedLaunch{Issue: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Pod: "pod-1", Generation: 4,
				Detail: "the pod pod-1 of LEGION-209 was built before its launchers waited for a start's credential"}
			if tc.ended {
				fact = intake.RefusedStartEnded{Issue: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Pod: "pod-1", Generation: 4}
			}
			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "refusal:1", fact, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the fact: %v", err)
			}
			starts, kinds, posted := queuedStarts(t, pool), controllerNoticesOn(t, pool, "LEGION-209"), messageBodies(t, pool)
			if !tc.acts {
				if len(starts) != 0 || len(kinds) != 0 || len(posted) != 0 {
					t.Fatalf("the fact applied after the claim launched queued %+v, told the controller %v and the issue %v, want nothing", starts, kinds, posted)
				}
				return
			}
			if len(starts) != 1 {
				t.Fatalf("the fact queued %+v, want the owed entry", starts)
			}
			wantOwedEntryStart(t, starts[0], "pod-1")
			wantTold := 1
			if tc.ended {
				wantTold = 0
			}
			if len(kinds) != wantTold || len(posted) != wantTold {
				t.Fatalf("the fact told the controller %v and the issue %v; want %d of each (the report tells both once and the end of a start row neither)", kinds, posted, wantTold)
			}
		})
	}
}

// A queued start brings a refused claim back whatever role its payload names, since it reaches the
// claim's token: the tester's claim is refused while it holds the tester's role, and the start of
// its next step, the reviewer's, is queued naming that claim. The report reads that start as the
// claim's start and queues none of its own (record.Store.ClaimQueued). Read by the tester's run
// alone, it would queue a start of its own, a second one of the claim.
func TestAQueuedStartOfAnotherRoleOfTheClaimBringsItBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: refusedTester, Entry: 3, EntryTask: refusedTesterTask,
		EntryRaisedAt: time.Now().UTC().Add(-time.Hour)})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleReviewer, Claim: refusedTester, Entry: 4, EntryTask: "Review the change.",
		EntryRaisedAt: time.Now().UTC()})
	queueStart(t, pool, record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleReviewer, Claim: refusedTester, Phase: phase.Reviewing,
		Entry: 4, Task: "Review the change.", Generation: 1})
	engine := testEngine(config.DesignGateRootIssues, nil)

	reportRefusal(t, pool, engine, "pod-refused:legion-legion-legion-209-tester:1", refusedTester)
	if got := queuedStarts(t, pool); len(got) != 1 || got[0].Role != claim.RoleReviewer {
		t.Fatalf("after the report the outbox holds the starts %+v, want the reviewer's start of the claim alone: it brings the claim back", got)
	}
}
