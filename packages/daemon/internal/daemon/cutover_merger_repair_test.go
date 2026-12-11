package daemon

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// cutoverRelease is the directory of what this test keeps of legion-v19.57.3, the release the
// deployments ran when the cutover began: migrations.txt, the name of every migration the tag
// embeds (jj file list -r legion-v19.57.3 packages/daemon/internal/store/migrations), and the
// tag's own text of the five migrations of that list whose text main has changed since
// (cutoverReleaseText).
const cutoverRelease = "testdata/legion-v19.57.3"

// cutoverReleaseText names the five migrations legion-v19.57.3 shares with this head whose text
// this head has changed, which the record is built from at the tag's own text (jj file show -r
// legion-v19.57.3 <path>). Three of them changed only in their comments (0052_dispatch_issues,
// 0067_phase_assignment and 20261109191929_outbox_write_mark), and they are kept at the tag's text
// all the same, so the record is built from the tag's own text of every migration it embeds.
// Every other migration of the tag is applied from the embedded set, whose text for those versions
// is the tag's.
var cutoverReleaseText = []string{"0052_dispatch_issues", "0067_phase_assignment",
	"20261109191929_outbox_write_mark", "20261110225246_backward_moves_and_cap_told",
	"20261110235320_design_gates_publish"}

// The daemon's own lines this test reads: the repair's one record per boot (workflow's
// cutoverMergerRepair, and the daemon's repairCutoverMergers for a boot that finds the repair
// already ran), and its line for each merger it owed a start. cutoverTold is a phrase of the
// Dispatch message the repair posts on each such issue (workflow's cutoverMergerTold), which no
// other message of the daemon's says.
const (
	cutoverRepairLine = "cutover merger repair:"
	cutoverOwedLine   = "workflow: the cutover owes a stopped merger its merging task"
	cutoverTold       = "cutover owed the merger its merging task"
)

// cutoverOldContract is the plugin contract the claims legion-v19.57.3 left record: one this
// daemon does not speak, so a live claim on it is relaunched at the boot (refreshStalePlugins).
const cutoverOldContract = 68

// cutoverStoredSeq is the Dispatch sequence each issue of the old record stores. liveDispatch's
// listing answers every issue at sequence 1, which is below it, so admission's boot reconcile
// neither applies a listed issue (applySummary passes over a summary older than the record) nor
// holds one for the Dispatch consumer (it holds only a summary ahead of the record). A held key
// would stop every admission pass until that consumer caught up, and the consumers start only
// after the repair.
const cutoverStoredSeq = 5

// cutoverWait bounds each wait of this test on the daemon's own work after its boot: a launch, a
// registration, an outbox row's tries, an idle pass, the record of a design's news. The longest of
// those is E's merger start, which its tree's closed design gate held and then Dispatch's withheld
// approval (withholdApproval): once Dispatch answers again the test makes the row due, and the
// row's backoff timer or the outbox's sweep (cutoverOutboxSweep) runs it. A try of that row that
// read the approval withheld just before the test let it go can still record its retry after the
// test made the row due, which puts the row back on its backoff, up to the outbox's 64 seconds
// (record.RetryBackoff), so the bound stays above that. It is the bound a fault is reported at, so
// a slow machine is no failure, and a start that never comes fails here rather than at the
// package's deadline. cutoverPoll is how often a wait asks: most questions are a read of the
// daemon's claims over its API or of its database.
const (
	cutoverWait = 90 * time.Second
	cutoverPoll = 100 * time.Millisecond
)

// cutoverIdleTick is how often this test's daemon decides every pod (overrides.idleTick, the
// production minute): the idle release of the second half is read from the claim rows the test
// back-dates (releaseAgain), so the tick buys nothing but the wait for it.
const cutoverIdleTick = 250 * time.Millisecond

// cutoverEntrySweep is how often this test's daemon runs its entry sweep (overrides.entrySweep,
// the production minute). The test opens E's design gate by writing the gate's row, where a
// person's approval arrives as a fact that queues the reconcile of the news it carries; with no
// such fact the reconcile is queued by the sweep's backstop (queueOwedDesignNews), and E's merger
// start waits for that news to be recorded (mergerWaitsForTheDesignGate). At the production minute
// that wait was most of this test's time.
const cutoverEntrySweep = time.Second

// cutoverOutboxSweep is how often this test's daemon sweeps its outbox lanes (overrides.outboxSweep,
// outboxLease in production). The boot's repair writes the mergers' start rows as a step of the
// boot, before the outbox's lanes run, so no commit wakes a lane for them and they run at the
// first sweep: at outboxLease that was 30 s of the wall clock between the boot and the starts the
// test reads.
const cutoverOutboxSweep = time.Second

// TestTheCutoverStartsTheMergersTheOldBuildLeftStopped holds that the first boot of this release on
// a record legion-v19.57.3 left gives a merging task to each merger nothing else would start
// again, once, and that no later boot does it again (dispatch://INFRA-3274/spec R2). Under
// legion-v19.57.3 a merger's READY moved its issue to `awaiting_merge`, where the daemon merged and
// no role worked, so the idle release stopped the merger's pod there and armed no backstop for it.
// Migration 20261029120700 moves every such issue to `merging`, where the merger now merges, and
// writes it no task. Without the repair its pull request waits open with nobody to merge it.
//
// The record is built as legion-v19.57.3 leaves it, not as this head would write it. The test
// applies by hand exactly the migrations the tag embeds (cutoverRelease's migrations.txt), in
// version order: the five whose text main has changed since at the tag's own text, and the rest
// from the embedded set. A cut of the embedded set at the tag's newest version would be wrong:
// this head embeds migrations below that version which the tag does not, because a version is the
// moment its migration was written and not the moment it merged. The list internal/store's
// upgrade test applies is no release's either. On that schema the test writes the issues with
// plain SQL in that release's columns, the phase assignment among them (0067_phase_assignment):
// each merger's phases row carries the token that release minted when it started the merger on
// merging, and the merger's claim carries the same token as the one its worker took. Then
// Store.Migrate applies the rest of this head's migrations, as a deployment's roll does:
// 20261029120700 moves the issues in `awaiting_merge` to merging, 20261110233602 takes the slot
// mark off every queued start of accepting, retro or merging, and the fill of 20261111225552 puts
// each merger at entry 1, given and served, which is where a merger that took its merging task
// stands after the upgrade. The fill records no task for that entry: it reads only a start that
// still carries the slot mark, and S's (below), the one start the old record still holds, has
// lost its mark by then. The whole daemon then boots on the store (startDaemonLogging).
//
// The ten issues, each a tree root of its own, all but N and T in `awaiting_merge`, and all but N
// with their merger's READY head and `completed_at` on its phase row. None holds a slot but T:
// that release kept none for `awaiting_merge`, and N holds none, as G holds none once the upgrade
// moves it to `merging`. T stands in `testing`, where that release kept the slot of an issue at
// work:
//
//   - A: an open pull request and a live, idle merger on plugin contract 68. The boot relaunches it
//     onto this daemon's contract (pluginRelaunchable), and the relaunch's ready gives it its
//     merging task (workflow's readyWorkerTask). This is the merger something else starts.
//   - G: an open pull request, and a merger the idle release suspended with no backstop row, its
//     implementer, tester and reviewer released too. Only the repair starts it.
//   - E: like G, with the root's design gate closed by a newer version of the spec than the one
//     approved. The repair owes its start, and the gate holds the start as it holds any merger's.
//   - D: a merged pull request, and a merger released as G's is, but D is a root with one open
//     child in `implementing`, which holds the slot that release kept for an issue at work and has
//     no claim and no queued start, so the merge does not close D: a merger with nothing left to
//     do, which the repair passes over.
//   - O: an open pull request, and a merger the operator suspended (`legion claims stop`), so its
//     claim stands suspended by `operator`. That suspension holds until the operator resumes the
//     claim, so the repair passes over it.
//   - B: like G, but the release of its merger armed a backstop that has not fired, due a day after
//     the boot. That backstop wakes the merger, so the repair passes over it.
//   - N: like G, but N stands in `merging` itself, where its merger has not completed: the
//     merger's phase row holds no READY head and no `completed_at`. Only a READY moved an issue to
//     `awaiting_merge`, so the old build did not stop this merger there, and the repair passes
//     over it.
//   - C: like G, but its pull request record is closed without a merge. The merger merges only an
//     open pull request, and the architect is told of one closed unmerged, so the repair passes
//     over it. Merging is not finished for C (PhaseFinished answers true only for a merge), so the
//     boot's owner read keeps C's merger, and the repair's own term of an open pull request is the
//     one that passes over it.
//   - T: an open pull request, but T stands in `testing`. Under legion-v19.57.3 a red check or a
//     push withdrew T's READY (withdrawReady) and sent T back to implementing, and the
//     implementer's completion then moved it to testing. Each of those transitions cleared the
//     handoff of the role it started and no other, so the merger's phase row keeps its READY head
//     and `completed_at`. Its tester took its testing task, the idle release then released the
//     tester and the merger, and the record holds no backstop row for either. The migration moves
//     only `awaiting_merge`, so T stays in testing. The owners' read the repair shares with the
//     boot (workflow's suspendedPhaseOwners) answers the suspended owner of any phase, here T's
//     tester, and every other term of the repair holds for T: a claim suspended by `released`, an
//     open pull request, the merger's READY head, no backstop of the merger, and no start of the
//     tester queued (StartFor). The repair's own term of the phase `merging` is the one that
//     passes over it. No boot step starts T's tester either: the fill puts it level with its
//     entry, and nothing of the boot starts a released claim level with its entry.
//   - S: like G, but the old record also holds a start of S's merger on `merging` that never ran.
//     That release's repair of the slot of an issue whose worker held no task
//     (ResumeSlottedWorker) wrote it while S stood in merging, at the assignment the merger's
//     phase row names, and the merger's READY moved S to `awaiting_merge` before the start ran,
//     where that release kept no slot for it to take. After the upgrade it is still S's owed
//     start. Migration 20261110233602 clears the slot mark on old starts like this one, so it
//     is claimable at once. The fill of 20261111225552 reads only marked starts and leaves
//     this one as it stood, with no entry. A claim takes such a row by the row's id, which it never
//     delivered (supervise's queue), so the merger is given its task once. A start already
//     covers S's merger (StartFor answers false), so the repair passes over it.
//
// The daemon runs `runtime: kubernetes` over releaseRuntime (idle_release_test.go), the fake
// runtime that also answers what the idle release asks of a pod, since the boot turns the idle
// release on only for such a runtime (attachIdleRelease) and the second half needs it. Its
// Dispatch is liveDispatch, which records every message the daemon posts and lists every issue
// at a sequence below the one the record stores (cutoverStoredSeq), behind a front that answers
// the read of a document's approval the test withholds as a Dispatch that cannot answer
// (withholdApproval). A claim's process is cutoverAgent, which says hello on the worker stream
// with the launch's boot token, registers and says ready over the claim routes as the plugin
// does, records every task it is given, and ends each prompt's turn at once, once it has reported
// the turn's activity as the plugin does.
//
// The first boot:
//
//   - The repair writes one record naming 2 mergers, G and E: the selection of
//     cutoverMergerRepair, read on the ten kinds of merger the old record holds.
//   - Each line names the slot mark of the start it owed. The test compares it to a control
//     start workflow.StartOrOwe writes in a transaction the test rolls back. The repair uses
//     record.SlotRule.KeepsSlotAt through StartOrOwe, not a rule of its own. G, E and the
//     control issue have no live binding, so their merging starts carry no slot mark.
//   - E's merger is not started while its gate is closed, and gets exactly one merging task once
//     the test opens the gate. The opening approves version 2 of the spec over the version 1 the
//     upgrade recorded the merger's phase as having taken (20261119203047_design_news), so the
//     merger also gets the news of that version once (dispatch://INFRA-175), and its start waits
//     until what changed is recorded (mergerWaitsForTheDesignGate). The news-only start that
//     tells it resumes the merger, and the merging start runs only once the result of that
//     news turn is recorded: the test withholds Dispatch's approval, which the merging start
//     reads last and the news-only start never reads, until then (withholdApproval). A merging
//     task that took the news's place while the news turn ran, before its result said it ran,
//     would leave the news owed again, which the daemon tells a second time (store's
//     RetireDelivery: told twice, never not at all), so without that order the count would read
//     the outbox's timing rather than the daemon's rule.
//   - A's merger is relaunched and gets exactly one task, the merging task; G's merger claim is
//     resumed and gets exactly one task, the same merging task. That is the architect's case,
//     decision D8 of the plan: no start the boot makes gives either a second merging task. The
//     count is read after the boot's resume by rule and admission's pass on DaemonBooted have
//     run, after the relaunch's ready and the repair have each given their task, and once nothing
//     is left in the outbox to start either merger, and it is read again at the end of the first
//     daemon's life.
//   - D's merger gets no task, and no role but the merger starts on G or E: their implementer,
//     tester and reviewer claims stay released. T's tester is not started either.
//   - The repair passes over the mergers of O, B, N, C and T. Each keeps its phase row as the
//     upgrade left it and its claim as the old record left it, none has a start queued or a
//     cutover message, and none is started over both boots.
//   - The repair passes over S's merger too: its phase row keeps its READY head, and S gets no
//     cutover message. The start the old record queued for it, whose slot mark the upgrade took
//     off, starts it at once and gives it exactly one task, the task that start carries: a merger
//     that another start also starts gets one task, not two (spec R2).
//
// The second boot: G's merger completes with no merge, which records a READY head on its phase
// row again, and the idle release suspends it again and arms no backstop for it, since its
// completion stands (dispatch://INFRA-2746 R1). G then matches the repair's selection again. The
// daemon boots again on the same store, and the repair starts nothing: G's merger gets no start,
// and the boot's one record of the repair names 0 mergers. A repair keyed on anything that changes
// at each boot would start G again here. T's tester is still not started. Once the outbox holds
// no Dispatch message, Dispatch has received exactly one cutover message on G and one on E over
// both boots, and none on A, D, O, B, N, C, T or S.
//
// A's merger is told two things at its relaunch's ready: the daemon's own delivery of what the
// relaunch ended (supervise's queueRelaunch), whose prompt goes out at once, and the merging task,
// whose start the ready queues (workflow's readyWorkerTask). Whether that start reaches the claim
// before or after the result of the relaunch prompt is a race between the outbox's lane and the
// worker stream, so the test sets the order and holds each order in a row of its own. It holds the
// hand-over of A's merging task (cutoverStartHold) until the moment the row names, and the second
// row also has A's agent hold the result of the relaunch prompt (holdRelaunchResult):
//
//   - the relaunch's result before the merging task: the two boots above. The merging task is
//     handed over once the relaunch delivery's prompt has had its result and the delivery is
//     retired, so it reaches a claim that holds nothing, and its prompt is the merging task alone.
//   - the merging task before the relaunch's result: one boot, and A's merger alone
//     (cutoverRetiresTheRelaunchInDoubt). The relaunch prompt's turn starts and ends, and the agent
//     holds that prompt's result. The merging task is handed over then, and takes the place of the
//     relaunch delivery, which a turn has taken, while that result is still in transit. Under R3
//     that retirement tells the relaunch's record again, so the merging task is given once with
//     the record's sentence once in front of it.
func TestTheCutoverStartsTheMergersTheOldBuildLeftStopped(t *testing.T) {
	t.Parallel()
	t.Run("the relaunch's result before the merging task", cutoverBootsTwice)
	t.Run("the merging task before the relaunch's result", cutoverRetiresTheRelaunchInDoubt)
}

// cutoverBootsTwice is the first row of TestTheCutoverStartsTheMergersTheOldBuildLeftStopped: the
// two boots on the old record, with A's merging task handed over once the relaunch delivery's
// prompt has had its result.
func cutoverBootsTwice(t *testing.T) {
	rig := newCutoverRig(t)
	ctx := context.Background()

	// The mark StartOrOwe writes for a start of merging, read before the daemon ever runs, on a
	// control issue no daemon reads: the transaction that writes it is rolled back.
	mark := rig.startOrOweMark(t)

	rig.boot(t)
	first := rig.logs

	// O, B, N, C and T: the repair passes over a merger the operator suspended, a released merger
	// whose backstop is open, a merger whose phase row holds no READY head, a merger whose pull
	// request is closed unmerged, and a released merger whose READY head stands on the phase row
	// of an issue in testing. The repair is a boot step before the API serves, so what it wrote is
	// in the record by now.
	passed := []struct {
		issue cutoverIssue
		by    supervise.SuspendSource
		why   string
	}{
		{rig.op, supervise.SuspendedByOperator, "O's merger: the operator suspended it, and that suspension holds until the operator resumes the agent"},
		{rig.b, supervise.SuspendedByReleased, "B's merger: its release armed a backstop, which wakes it"},
		{rig.n, supervise.SuspendedByReleased, "N's merger: its phase row holds no READY head, so the old build never moved N to awaiting_merge"},
		{rig.c, supervise.SuspendedByReleased, "C's merger: its pull request is closed without a merge, and the merger merges only an open one"},
		{rig.te, supervise.SuspendedByReleased, "T's merger: T stands in testing, whose owner is the tester, and the repair owes a start only to the owner of merging"},
	}
	for _, merger := range passed {
		rig.passedOver(t, merger.issue, merger.by, merger.why)
	}
	// S: the start the old record queued for S's merger is the start it is owed, so the repair
	// passes over it. It keeps its READY head, and S gets no cutover message.
	rig.keptItsReady(t, rig.s, "S's merger: the start the old record queued for it already covers it (StartFor)")

	// A and G: each merger the boot starts is started, and gets one merging task, whatever else of
	// the boot ran. Nothing but the repair starts G's merger, so a boot with no repair fails here.
	rig.connect(t, rig.a)
	// A's merging task reaches the claim once the relaunch delivery's prompt has had its result and
	// the delivery is retired, so the claim holds nothing then and the merging task goes out alone.
	rig.relaunchRetired(t, rig.a)
	rig.merging.release()
	rig.connect(t, rig.g)
	if resumed := rig.launches(rig.g.merger, 0); len(resumed) != 1 || resumed[0].Method != "Resume" {
		t.Fatalf("G's merger was launched by %v, want one Resume: the start resumes the claim the release kept", cutoverMethods(resumed))
	}
	rig.await(t, "the boot's own fact (DaemonBooted), with its resume by rule and admission's pass, to be applied", func() bool {
		return rig.bootsApplied(t) == 1
	})
	rig.settled(t, rig.a)
	rig.settled(t, rig.g)
	rig.toldOnce(t, rig.a)
	rig.toldOnce(t, rig.g)
	// S: the start the old record queued starts S's merger, and its task is the one task the
	// merger gets: no start of the boot gives it a second.
	rig.connect(t, rig.s)
	rig.settled(t, rig.s)
	rig.toldTheQueuedTask(t, rig.s)

	// The repair's own record of what it did: G and E, each start with StartOrOwe's mark.
	repairs := cutoverLogged(t, first, cutoverRepairLine)
	if len(repairs) != 1 {
		t.Fatalf("the first boot wrote %d records starting %q, want one: %v", len(repairs), cutoverRepairLine, repairs)
	}
	if count, issues := repairs[0]["count"], cutoverIssues(repairs[0]["issues"]); count != float64(2) ||
		!slices.Equal(issues, []string{rig.g.key, rig.e.key}) {
		t.Fatalf("the first boot's repair record %v names %v mergers, %v; want 2, %s and %s: G's and E's mergers are the ones the old build left released with no backstop",
			repairs[0]["msg"], count, issues, rig.g.key, rig.e.key)
	}
	owed := cutoverLogged(t, first, cutoverOwedLine)
	if len(owed) != 2 {
		t.Fatalf("the repair wrote %d lines %q, want one for each of G and E: %v", len(owed), cutoverOwedLine, owed)
	}
	for _, line := range owed {
		if line["needsSlot"] != mark {
			t.Fatalf("the repair owed %v a start whose slot mark is %v, want %v, the mark StartOrOwe writes for a start of merging",
				line["issue"], line["needsSlot"], mark)
		}
	}

	// E: the gate holds the start the repair owed, and the start goes on once the gate opens, what
	// changed in the version it approved is recorded, and the merger's turn of that news has ended.
	rig.await(t, "E's merger start held by its tree's closed design gate", func() bool {
		return strings.Contains(rig.startWaits(t, rig.e.key), "design gate")
	})
	if launched := rig.launches(rig.e.merger, 0); len(launched) != 0 {
		t.Fatalf("E's merger was launched by %v while its tree's design gate was closed, want no start", cutoverMethods(launched))
	}
	// The opening owes E's merger the news of version 2, which the reconcile's news-only start
	// tells it once what changed is recorded, a reconcile the entry sweep's backstop queues
	// (cutoverEntrySweep). That start resumes the merger. Its merging start must come after the
	// result of that news turn is recorded (the test's doc comment says why), so Dispatch withholds
	// its approval of the spec until then: the read of it is the merging start's last fence before
	// it acts (designGateStandsInDispatch), and the news-only start reads the record alone
	// (mergerHeldOnTheRecord).
	approved := 2
	rig.withholdApproval("spec-" + rig.e.key)
	rig.board.approve("spec-"+rig.e.key, approved, 2)
	putOutboxGate(t, rig.pool, rig.records, record.DesignGate{Issue: rig.e.key, Step: record.DesignStepSpec, ArtifactID: "spec-" + rig.e.key,
		LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true})
	rig.connect(t, rig.e)
	rig.await(t, "the result of E's merger's turn of the news of version 2 to be recorded", func() bool {
		return rig.newsTold(t, rig.e.key) >= approved
	})
	// The held start waits on its row's backoff, up to the outbox's 64 seconds
	// (record.RetryBackoff). Made due here, behind the daemon, once Dispatch answers again, it runs
	// when its lane wakes: at the backoff timer the lane armed for the old due time, or at the
	// outbox's next sweep.
	rig.withholdApproval("")
	if _, err := rig.pool.Exec(ctx, "update outbox set next_at = now() where issue = $1 and kind = 'supervise'", rig.e.key); err != nil {
		t.Fatalf("let the backoff of E's merger start go: %v", err)
	}
	rig.settled(t, rig.e)
	rig.toldOnceWithNews(t, rig.e, 2)

	// D's merger, every role of G and E but the merger, and T's tester: nothing starts them.
	rig.notStarted(t, rig.d.merger, "D's merger has nothing to do: its pull request merged")
	claims := rig.daemon.claims()
	if held := listedClaim(t, claims, rig.d.merger); held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) {
		t.Fatalf("D's merger stands %s by %q, want suspended by released: no start reached it", held.State, held.SuspendedBy)
	}
	for _, issue := range []cutoverIssue{rig.g, rig.e} {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
			rig.staysReleased(t, issue.key, role, "the repair starts the merger and no other role")
		}
	}
	rig.staysReleased(t, rig.te.key, claim.RoleTester, "T's tester is released level with its entry, and no boot step starts such a claim")

	// G's merger ends its task without a merge: GitHub has not merged the pull request yet. Its
	// completion records a READY head on its phase row again, which the repair had cleared.
	applyFact(t, rig.pool, "api", "handoff:"+rig.g.key+":cutover", intake.HandoffComplete{Issue: rig.g.key, Role: claim.RoleMerger,
		Claim: rig.g.merger, Generation: 1, Commit: rig.g.head, Summary: "The pull request waits in the merge queue."}, startedAgainEngine(rig.cfg))
	rig.releaseAgain(t, rig.g)
	rig.matchesTheSelection(t, rig.g)
	// The whole first boot gave each merger one task: the release that stopped G's merger, and
	// everything this daemon did after the counts above, gave none. E's merger was told the news
	// of the version its opening approved besides, once.
	rig.toldOnce(t, rig.a)
	rig.toldOnce(t, rig.g)
	rig.toldOnceWithNews(t, rig.e, 2)
	rig.toldTheQueuedTask(t, rig.s)
	rig.keptItsReady(t, rig.s, "S's merger: the start the old record queued for it already covers it (StartFor)")
	rig.daemon.stop()

	// The second boot: the repair ran at the first, so it starts G's merger no more, and says so.
	calls := len(rig.rt.Calls())
	rebindHeldPorts(t, &rig.cfg)
	rig.boot(t)
	rig.await(t, "the second boot's own fact (DaemonBooted), with its resume by rule and admission's pass, to be applied", func() bool {
		return rig.bootsApplied(t) == 2
	})
	if queued := rig.startsQueued(t, rig.g.key, claim.RoleMerger); queued != 0 {
		t.Fatalf("the second boot queued %d starts of G's merger, want none: the repair ran at the first boot", queued)
	}
	if launched := rig.launches(rig.g.merger, calls); len(launched) != 0 {
		t.Fatalf("the second boot launched G's merger by %v, want no start: the repair ran at the first boot", cutoverMethods(launched))
	}
	repairs = cutoverLogged(t, rig.logs, cutoverRepairLine)
	if len(repairs) != 1 || repairs[0]["count"] != float64(0) || len(cutoverIssues(repairs[0]["issues"])) != 0 ||
		!strings.Contains(fmt.Sprint(repairs[0]["msg"]), "0 mergers") {
		t.Fatalf("the second boot wrote the records %v starting %q, want one naming 0 mergers", repairs, cutoverRepairLine)
	}
	// O, B, N, C and T over both boots: neither repair started any of their mergers, queued a
	// start of one, posted a cutover message on its issue, changed its phase row or moved its
	// claim. Neither boot started T's tester.
	for _, merger := range passed {
		rig.passedOver(t, merger.issue, merger.by, merger.why)
	}
	rig.staysReleased(t, rig.te.key, claim.RoleTester, "T's tester is released level with its entry, and no boot step starts such a claim")

	// Dispatch: one cutover message on each issue whose merger the repair started, over both boots.
	rig.await(t, "the outbox to hold no Dispatch message", func() bool {
		var waiting int
		if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`, string(record.OutboxKindDispatchMessage)).Scan(&waiting); err != nil {
			t.Fatalf("count the Dispatch messages the outbox holds: %v", err)
		}
		return waiting == 0
	})
	for _, want := range []struct {
		issue cutoverIssue
		told  int
	}{{rig.a, 0}, {rig.g, 1}, {rig.e, 1}, {rig.d, 0}, {rig.op, 0}, {rig.b, 0}, {rig.n, 0}, {rig.c, 0}, {rig.te, 0}, {rig.s, 0}} {
		if told := rig.cutoverMessages(want.issue.key); told != want.told {
			t.Errorf("Dispatch received %d cutover messages on %s over both boots, want %d", told, want.issue.key, want.told)
		}
	}
}

// cutoverStalePluginEnd is the first statement of the sentence that tells A's merger what its
// relaunch ended: the boot relaunched A's process onto this daemon's plugin while it was in no
// turn, so the sentence names no turn of its own and opens with the cause that relaunch records
// (supervise's relaunchSentence).
const cutoverStalePluginEnd = "Your previous process ended because it ran an older plugin and was started again on the current one."

// cutoverRetiresTheRelaunchInDoubt is the second row of
// TestTheCutoverStartsTheMergersTheOldBuildLeftStopped: A's merging task reaches the claim after
// the relaunch prompt's turn has started and ended and before that prompt's result. It boots the
// daemon once on the old record and connects A's merger alone.
//
// The relaunch delivery is then confirmed with its prompt still waiting on its result, so its
// confirmation is in doubt: the turn may have been another input's. This is R3, the rule
// supervise's untellInFlight states: a retirement of a task whose confirmation is in doubt gives
// back what that confirmation told. The merging task takes the place of the relaunch delivery, a
// task a turn has taken (supervise's queue), and that retirement puts the record of what the
// relaunch ended back to untold. So the merging task's prompt carries the record's sentence in
// front of the task, and the turn that confirms it tells the record again. The relaunch prompt's
// result, which the agent sends next, names a delivery the claim no longer holds, and the daemon
// drops it as stale. A's merger is sent the relaunch prompt once, and then the merging task once,
// with the sentence once in front of it.
func cutoverRetiresTheRelaunchInDoubt(t *testing.T) {
	rig := newCutoverRig(t)
	releaseResult := rig.holdRelaunchResult(t, rig.a)
	rig.boot(t)
	rig.connect(t, rig.a)

	// The relaunch prompt's turn has started and ended: the claim is idle and holds the relaunch
	// delivery confirmed, and the agent holds that prompt's result.
	rig.await(t, "A's merger to be idle holding the relaunch delivery its turn confirmed", func() bool {
		held := rig.daemon.claim(rig.a.merger)
		return held.State == string(supervise.StateIdle) && held.Pending != nil &&
			(supervise.Delivery{ID: held.Pending.ID}).Relaunch() && held.Pending.ConfirmedAt != nil
	})
	rig.merging.release()
	rig.await(t, "the merging task to take the relaunch delivery's place on A's merger", func() bool {
		held := rig.daemon.claim(rig.a.merger)
		return held.Pending != nil && !(supervise.Delivery{ID: held.Pending.ID}).Relaunch()
	})
	releaseResult()
	rig.settled(t, rig.a)

	if relaunches := rig.relaunchPrompts(rig.a.merger); len(relaunches) != 1 || !strings.HasPrefix(relaunches[0], cutoverStalePluginEnd) {
		t.Fatalf("A's merger was sent the relaunch prompts %q, want one that opens %q", relaunches, cutoverStalePluginEnd)
	}
	want := resumeTaskOf(t, rig.pool, rig.engine, rig.a.key)
	told := rig.tasks(rig.a.merger)
	if len(told) != 1 {
		t.Fatalf("A's merger was given the tasks %q, want its merging task %q once", told, want)
	}
	front, behind := strings.CutSuffix(told[0], "\n\n"+want)
	if !behind || !strings.HasPrefix(front, cutoverStalePluginEnd) || !strings.HasSuffix(front, "Then continue the task.") ||
		strings.Contains(front, "\n\n") || strings.Count(told[0], cutoverStalePluginEnd) != 1 {
		t.Fatalf("A's merger was given %q, want its merging task %q once, behind the sentence of what its relaunch ended, which opens %q, once: "+
			"the retirement of the relaunch delivery, whose confirmation was in doubt, gives back what that confirmation told", told[0], want, cutoverStalePluginEnd)
	}
}

// cutoverRig is the daemon this test boots on the old record, twice in its first row and once in
// its second, and the stand-ins it reads back from: Dispatch, GitHub, the runtime the claims launch
// in, every claim's process, and each boot's log.
type cutoverRig struct {
	cfg     config.Config
	project string
	pool    *store.Pool
	records *record.Postgres
	rt      *releaseRuntime
	built   *built
	board   *liveDispatch
	o       overrides
	// engine is the workflow engine the daemon booted on cfg builds (engineConfig), which
	// composes every task it sends a merger, so the task a test expects is the one it composes
	// (resumeTaskOf).
	engine *workflow.Engine
	// daemon is the running boot, and logs is its log alone, so each boot's records are read
	// apart.
	daemon *daemon
	logs   *syncBuffer
	// a, g, e, d, op, b, n, c, te and s are the ten issues of the doc comment, A, G, E, D, O, B,
	// N, C, T and S (te, since t names the test), and child is d's open child.
	a, g, e, d, op, b, n, c, te, s cutoverIssue
	child                          string
	// upgraded is the merger's phase row of each root as the upgrade left it, before any boot,
	// by the root's key.
	upgraded map[string]cutoverMergerRow
	// mu guards agents, every process of each claim, and withheld, the document whose approval
	// Dispatch does not answer while the test withholds it (withholdApproval), "" for none.
	mu       sync.Mutex
	agents   map[claim.Token][]*cutoverAgent
	withheld string
	// merging holds the hand-over of A's merging task until a row lets it go, and results is the
	// hold on each relaunch prompt's result that a claim's processes keep, by the claim, where a
	// row set one (holdRelaunchResult).
	merging *cutoverStartHold
	results map[claim.Token]<-chan struct{}
}

// cutoverIssue is one root of the old record: its key, its pull request's number and head, and
// its merger's claim.
type cutoverIssue struct {
	key    string
	number int
	head   string
	merger claim.Token
}

// roots is the ten roots of the old record, A, G, E, D, O, B, N, C, T and S, numbered 1 to 10 in
// that order.
func (r *cutoverRig) roots() []cutoverIssue {
	return []cutoverIssue{r.a, r.g, r.e, r.d, r.op, r.b, r.n, r.c, r.te, r.s}
}

// cutoverMergerRow is what a repair that selects a merger can change on the merger's phases row:
// the handoff it clears (workflow's clearHandoff empties the commit, the verdict, the summary and
// the completion's time) and the entry a start is built from.
type cutoverMergerRow struct {
	handoff, verdict, summary, completed string
	entry                                int64
	task                                 string
}

// mergerRow reads issue's merger phases row.
func (r *cutoverRig) mergerRow(t *testing.T, issue cutoverIssue) cutoverMergerRow {
	t.Helper()
	var row cutoverMergerRow
	if err := r.pool.QueryRow(context.Background(), `select handoff_commit, verdict, summary, completed_at::text, entry, entry_task
		from phases where issue = $1 and role = $2`, issue.key, string(claim.RoleMerger)).Scan(
		&row.handoff, &row.verdict, &row.summary, &row.completed, &row.entry, &row.task); err != nil {
		t.Fatalf("read %s's merger phases row: %v", issue.key, err)
	}
	return row
}

// newCutoverRig builds the record legion-v19.57.3 leaves (cutoverReleaseStore, seed), brings it to
// this head's schema with Store.Migrate, and readies the configuration and every stand-in the
// daemon boots on. It boots nothing.
func newCutoverRig(t *testing.T) *cutoverRig {
	t.Helper()
	ctx := context.Background()
	st, dsn := cutoverReleaseStore(t)
	cfg := workflowConfigWithDSN(t, workflowNATS(t), dsn)
	cfg.Runtime = kubernetesConfigWithDSN(t, "https://127.0.0.1:1", dsn).Runtime
	// A pod quiet for ten minutes is released, and no backstop of one comes due while the test
	// runs: the test deletes the one the release of G arms.
	cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 24 * 60}
	// Room for every issue, so the cap holds no start back.
	cfg.AdmissionCap = 16
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	rig := &cutoverRig{cfg: cfg, project: project, pool: st.Pool(), records: record.NewStore(), built: &built{},
		engine: workflow.New(record.NewStore(), engineConfig(cfg, "", nil), quietLogger()),
		board:  newLiveDispatch(t, cfg.Project), agents: map[claim.Token][]*cutoverAgent{}, upgraded: map[string]cutoverMergerRow{}}
	rig.board.lists = true
	front := httptest.NewServer(http.HandlerFunc(rig.serveDispatch))
	t.Cleanup(front.Close)
	rig.cfg.DispatchURL = front.URL
	for i, issue := range []*cutoverIssue{&rig.a, &rig.g, &rig.e, &rig.d, &rig.op, &rig.b, &rig.n, &rig.c, &rig.te, &rig.s} {
		key := cfg.Project + "-" + strconv.Itoa(i+1)
		*issue = cutoverIssue{key: key, number: 400 + i + 1, head: fmt.Sprintf("%040x", 0xa11ce00000+i+1), merger: rig.token(t, key, claim.RoleMerger)}
		stands := phase.Merging
		if issue == &rig.te {
			stands = phase.Testing
		}
		rig.board.show(key, workflow.PhaseStatus(stands))
	}
	rig.child = cfg.Project + "-11"
	rig.board.place(rig.child, workflow.PhaseStatus(phase.Implementing), rig.d.key, false)
	// Dispatch shows E's spec as its closed gate records it, the approval at 1 and version 2
	// latest: the boot's gate seed of that closed step reads it and changes nothing, and the read
	// before E's merger starts finds it standing once the test approves version 2 (below).
	rig.board.approve("spec-"+rig.e.key, 1, 2)
	rig.seed(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the record legion-v19.57.3 left to this head's schema: %v", err)
	}
	// The record the daemon boots on is the upgraded one: the fill put every merger at entry 1,
	// given and served, with no task recorded for that entry, S's included, whose start the old
	// record still holds but which 20261110233602 unmarked before the fill read the marked starts.
	// A merger left behind its entry would be sent the same resume task by another rule
	// (workflow's sendOwedEntry, for an entry with no task), so the tasks the test counts would
	// not tell the two records apart.
	for _, issue := range rig.roots() {
		var entry, given, served int64
		var task string
		if err := st.Pool().QueryRow(ctx, `select p.entry, p.entry_task, c.given_entry, c.served_entry from phases p
			join claims c on c.token = $2 where p.issue = $1 and p.role = 'merger'`, issue.key, string(issue.merger)).Scan(
			&entry, &task, &given, &served); err != nil {
			t.Fatalf("read the entry of %s's merger after the upgrade: %v", issue.key, err)
		}
		if entry != 1 || task != "" || given != 1 || served != 1 {
			t.Fatalf("%s's merger stands at entry %d with task %q, given %d and served %d after the upgrade; want entry 1 with no task, given 1 and served 1, where the fill puts a merger that took its merging task",
				issue.key, entry, task, given, served)
		}
		rig.upgraded[issue.key] = rig.mergerRow(t, issue)
	}
	// T's tester took its testing task, so the fill puts it level with its entry too. Booted passes
	// over a released claim, and admission's slot repair and entry sweep pass over one level with
	// its entry, so the repair's selection alone decides whether the boot starts T's tester.
	var entry, given, served int64
	if err := st.Pool().QueryRow(ctx, `select p.entry, c.given_entry, c.served_entry from phases p
		join claims c on c.token = $2 where p.issue = $1 and p.role = 'tester'`, rig.te.key, string(rig.token(t, rig.te.key, claim.RoleTester))).Scan(
		&entry, &given, &served); err != nil {
		t.Fatalf("read the entry of %s's tester after the upgrade: %v", rig.te.key, err)
	}
	if entry != 1 || given != 1 || served != 1 {
		t.Fatalf("%s's tester stands at entry %d, given %d and served %d after the upgrade; want entry 1, given 1 and served 1, where the fill puts a tester that took its testing task",
			rig.te.key, entry, given, served)
	}

	rig.rt = &releaseRuntime{Runtime: fake.NewRuntime(), image: runtime.PodImageConfigured, sandboxName: "legion-" + project + "-cutover"}
	rig.rt.InPod = true
	rig.o = fakeRuntime(rig.rt, rig.built)
	// A real clock fires the daemon's timers, among them the grace a turn's end gives its activity
	// report, should a merger's report not come (cutoverAgent.reportTurn).
	rig.o.clock = supervise.RealClock{}
	rig.o.workflowTokens = &workflowTokenRecorder{}
	rig.o.githubAPI = rig.github(t)
	rig.o.idleTick = cutoverIdleTick
	rig.o.entrySweep = cutoverEntrySweep
	rig.o.outboxSweep = cutoverOutboxSweep
	relaunchable := true
	rig.o.pluginRelaunchable = &relaunchable
	rig.merging = &cutoverStartHold{issue: rig.a.key, released: make(chan struct{})}
	rig.o.beforeStartTask = rig.merging.before
	rig.results = map[claim.Token]<-chan struct{}{}
	return rig
}

// cutoverReleaseStore is a database of this test's own carrying exactly the migrations
// legion-v19.57.3 embeds, applied by hand in version order (applyMigrationsByHand): the five of
// cutoverReleaseText at the tag's own text, and every other one from the embedded set. Each name
// the list holds must be the embedded migration of its version, so a migration renamed or
// renumbered since the tag is named here rather than applied as something else.
func cutoverReleaseStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dsn := testdb.Database(t, "legion_cutover")
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store legion-v19.57.3 leaves: %v", err)
	}
	t.Cleanup(st.Close)
	listed, err := os.ReadFile(filepath.Join(cutoverRelease, "migrations.txt"))
	if err != nil {
		t.Fatalf("read legion-v19.57.3's migration list: %v", err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	embedded := make(map[int]migrations.Migration, len(all))
	for _, migration := range all {
		embedded[migration.Version] = migration
	}
	var release []migrations.Migration
	for _, name := range strings.Fields(string(listed)) {
		digits, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("legion-v19.57.3's migration %q names no version: %v", name, err)
		}
		migration, ok := embedded[version]
		if !ok || migration.Name != name+".up.sql" {
			t.Fatalf("legion-v19.57.3 embeds %s, and this head embeds %q at version %d", name, migration.Name, version)
		}
		if slices.Contains(cutoverReleaseText, name) {
			text, err := os.ReadFile(filepath.Join(cutoverRelease, migration.Name))
			if err != nil {
				t.Fatalf("read legion-v19.57.3's text of %s: %v", migration.Name, err)
			}
			migration.SQL = string(text)
		}
		release = append(release, migration)
	}
	slices.SortFunc(release, func(x, y migrations.Migration) int { return cmp.Compare(x.Version, y.Version) })
	applyMigrationsByHand(t, st, release)
	return st, dsn
}

// seed writes the old record with plain SQL in legion-v19.57.3's columns, as that release's
// daemon left it (the doc comment of the test): the ten roots and D's child, each tree's lifecycle
// open under the workflow, the pull requests, each merger's phase row, READY on every root but N,
// T's tester's phase row and T's slot, the claims, E's design gate closed by a newer spec version,
// B's open backstop, the start of S's merger that release queued, and a ready report of the Envoy
// listener, without which the idle release releases nothing.
//
// Each merger's phases row holds the assignment that release minted when it started the merger
// on merging (0067_phase_assignment's phases.assignment), and the merger's claim holds the same
// token as the one its worker took (claims.serving_assignment), since each of those mergers took
// its merging task, and each but N's completed it with a READY. That is what the fill of
// 20261111225552 reads: it puts each merger at entry 1, given and served. It takes no task for
// that entry, since it reads only a start that still carries the slot mark: S's merger is the
// only one with a start owed, the start that release's slot repair (cutoverSlotRepairTask) wrote
// at the assignment the merger's phases row names, waiting for a slot (needsSlot, which that
// release's StartOrOwe set on every start it wrote). Migration 20261110233602 clears the mark
// from that old start before the fill. T's tester is the one other role with a phases
// row: it holds the assignment that release minted when it started the tester on testing, and the
// tester's claim served it, so the fill puts the tester at entry 1, given and served, too. No
// other role has a phases row here, and its claim holds no token.
func (r *cutoverRig) seed(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s in legion-v19.57.3's columns: %v", what, err)
		}
	}
	for _, issue := range r.roots() {
		stands, status := "awaiting_merge", workflow.PhaseStatus(phase.Merging)
		switch issue {
		case r.n:
			stands = string(phase.Merging)
		case r.te:
			stands, status = string(phase.Testing), workflow.PhaseStatus(phase.Testing)
		}
		exec("the root "+issue.key, `insert into issues (key, tree, project, title, phase, generation, status, rank,
			last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo)
			values ($1, $1, $2, $1, $6, 1, $3, $1, $4, true, $3, $5, 'main', $5)`,
			issue.key, r.cfg.Project, status, cutoverStoredSeq, startedAgainRepo, stands)
		exec("the tree of "+issue.key, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`,
			r.project, issue.key)
		state, mergeSHA := string(record.PullRequestOpen), ""
		switch issue {
		case r.d:
			state, mergeSHA = string(record.PullRequestMerged), fmt.Sprintf("%040x", 0xd0e0000000+issue.number)
		case r.c:
			state = string(record.PullRequestClosed)
		}
		exec("the pull request of "+issue.key, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
			failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
			values ($1, $2, $3, $4, $5, now() - interval '3 hours', '[]', 0, 0, '[]', 1, '', '', $6, 'MERGEABLE', $7)`,
			issue.key, startedAgainRepo, issue.number, claim.IssueBranch(issue.key), issue.head, state, mergeSHA)
		if issue == r.n {
			exec("the merger's phase row on "+issue.key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
				assignment) values ($1, 'merger', $2, '', 0, '', '', $3)`, issue.key, string(issue.merger), cutoverAssignment(issue.key, phase.Merging))
			continue
		}
		exec("the merger's READY on "+issue.key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary, completed_at,
			assignment) values ($1, 'merger', $2, $3, 1, '', 'READY: the reviewed head is ready to merge.', now() - interval '2 hours', $4)`,
			issue.key, string(issue.merger), issue.head, cutoverAssignment(issue.key, phase.Merging))
	}
	exec("the open child of "+r.d.key, `insert into issues (key, tree, project, title, parent, phase, generation, status, rank,
		last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo)
		values ($1, $2, $3, $1, $2, 'implementing', 1, $4, $1, $5, false, $4, $6, 'main', $6)`,
		r.child, r.d.key, r.cfg.Project, workflow.PhaseStatus(phase.Implementing), cutoverStoredSeq, startedAgainRepo)
	exec("the slot of "+r.child, `insert into slots (issue, index, admitted_at) values ($1, 1, now() - interval '1 day')`, r.child)
	exec("the tester's phase row on "+r.te.key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
		assignment) values ($1, 'tester', $2, '', 1, '', '', $3)`, r.te.key, string(r.token(t, r.te.key, claim.RoleTester)),
		cutoverAssignment(r.te.key, phase.Testing))
	exec("the slot of "+r.te.key, `insert into slots (issue, index, admitted_at) values ($1, 2, now() - interval '1 day')`, r.te.key)

	locator, err := json.Marshal(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: r.a.merger, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}})
	if err != nil {
		t.Fatal(err)
	}
	claimRow := `insert into claims (token, project, tree, issue, role, generation, session, session_file, locator, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, serving_generation, tree_epoch,
		suspended_by, plugin_contract, serving_assignment)
		values ($1, $2, $3, $3, $4, 1, $5, $6, $7::jsonb, $8, 0, 0, 0, 0, $9, 1, 1, $10, $11, $12)`
	session := func(issue string, role claim.Role) (string, string) {
		return "ses_" + string(role) + "_" + issue, filepath.Join(r.cfg.StateDir, issue+"-"+string(role)+".jsonl")
	}
	name, file := session(r.a.key, claim.RoleMerger)
	exec("A's idle merger", claimRow, string(r.a.merger), r.project, r.a.key, string(claim.RoleMerger), name, file, string(locator),
		string(supervise.StateIdle), supervise.HashBootToken("cutover-a-"+randomSuffix(t)), "", cutoverOldContract,
		cutoverAssignment(r.a.key, phase.Merging))
	suspended := func(issue string, role claim.Role, by supervise.SuspendSource) {
		name, file := session(issue, role)
		served := ""
		switch {
		case role == claim.RoleMerger:
			served = cutoverAssignment(issue, phase.Merging)
		case issue == r.te.key && role == claim.RoleTester:
			served = cutoverAssignment(issue, phase.Testing)
		}
		exec(issue+"'s "+string(role)+" suspended by "+string(by), claimRow, string(r.token(t, issue, role)), r.project, issue, string(role),
			name, file, nil, string(supervise.StateSuspended), nil, string(by), cutoverOldContract, served)
	}
	for _, issue := range []cutoverIssue{r.g, r.e} {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
			suspended(issue.key, role, supervise.SuspendedByReleased)
		}
	}
	suspended(r.d.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.op.key, claim.RoleMerger, supervise.SuspendedByOperator)
	suspended(r.b.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.n.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.c.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.te.key, claim.RoleTester, supervise.SuspendedByReleased)
	suspended(r.te.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.s.key, claim.RoleMerger, supervise.SuspendedByReleased)
	exec("the open backstop of "+r.b.key+"'s merger", `insert into pod_wake_backstops (project, issue, role, due_at)
		values ($1, $2, 'merger', now() + interval '1 day')`, r.project, r.b.key)

	// The start of S's merger as that release's started wrote it for its slot repair: a start of
	// merging at S's generation carrying the task, the assignment the merger's phases row names,
	// and StartOrOwe's needsSlot, and no other mark. It was written before the merger's READY of
	// two hours ago and never ran, so it holds no lease and was never tried.
	owed, err := json.Marshal(map[string]any{"op": "start", "tree": r.s.key, "role": string(claim.RoleMerger),
		"task": cutoverSlotRepairTask(r.s.key), "generation": 1, "phase": string(phase.Merging),
		"assignment": cutoverAssignment(r.s.key, phase.Merging), "needsSlot": true})
	if err != nil {
		t.Fatal(err)
	}
	exec("the start of "+r.s.key+"'s merger that release queued", `insert into outbox (kind, issue, payload, attempts, next_at, last_error,
		created_at) values ('supervise', $1, $2::jsonb, 0, now() - interval '150 minutes', '', now() - interval '150 minutes')`,
		r.s.key, string(owed))

	exec("the closed design gate of "+r.e.key, `insert into design_gates (issue, artifact_id, latest_version, approved_version, ever_opened, step)
		values ($1, $2, 2, 1, true, 'spec')`, r.e.key, "spec-"+r.e.key)
	exec("the listener's ready report", `insert into listener_reports (project, ready_at) values ($1, now())`, r.project)
}

// cutoverAssignment is the token legion-v19.57.3 minted onto issue's phases row of the role that
// works phase p when it started that role on p (0067_phase_assignment), which the role's claim
// then served. That release minted a random one; any token both sides carry is the same record.
func cutoverAssignment(issue string, p phase.Phase) string {
	return string(p) + "-" + issue
}

// cutoverSlotRepairTask is the task legion-v19.57.3's repair of a slot whose worker held no task
// (its ResumeSlottedWorker) wrote on a start of issue's merger on merging: that release's resume
// task, whose title the old record gives as the key. That release's withApprovedHead
// appends no approved head, since the record holds no review round's approval.
func cutoverSlotRepairTask(issue string) string {
	return fmt.Sprintf("Continue %s. Issue: %s. Phase: merging. Resume the existing phase work.", issue, issue)
}

// startOrOweMark is the slot mark workflow.StartOrOwe writes on a start of merging: the
// NeedsSlot of the start it queues for the merger of a control issue standing in merging, read
// back as the repair reads its own (record.Store.RoleRun), in a transaction the test rolls back.
func (r *cutoverRig) startOrOweMark(t *testing.T) bool {
	t.Helper()
	ctx := context.Background()
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	control := startedAgainIssue(r.cfg, r.cfg.Project+"-99", r.cfg.Project+"-99", phase.Merging)
	if err := r.records.PutIssue(ctx, tx, control); err != nil {
		t.Fatalf("record the control issue: %v", err)
	}
	s, err := r.engine.PromotedScope(ctx, tx, control, claim.RoleMerger)
	if err != nil {
		t.Fatalf("read the control issue's scope for its merger: %v", err)
	}
	task, err := r.engine.ResumeTask(ctx, tx, s)
	if err != nil {
		t.Fatalf("compose the control issue's resume task: %v", err)
	}
	if err := workflow.StartOrOwe(ctx, tx, r.records, control.Key, record.SuperviseRequest{Op: "start", Tree: control.Tree,
		Role: claim.RoleMerger, Generation: control.Generation, Phase: phase.Merging, Task: task,
		ResumeTask: true, RuleResume: true}, time.Now()); err != nil {
		t.Fatalf("owe the control issue's merger a start: %v", err)
	}
	run, err := r.records.RoleRun(ctx, tx, r.token(t, control.Key, claim.RoleMerger), control, claim.RoleMerger)
	if err != nil {
		t.Fatalf("read the control issue's queued start: %v", err)
	}
	if len(run.Queued) != 1 {
		t.Fatalf("StartOrOwe queued %v for the control issue's merger, want one start", run.Queued)
	}
	return run.Queued[0].Request.NeedsSlot
}

// boot runs the daemon on the rig's store until it is stopped or the test ends, with a log of its
// own, and returns once it answers /healthz. The repair is a boot step before the API serves, so
// its records are in that log by then. A failed test prints the end of the log of each boot.
func (r *cutoverRig) boot(t *testing.T) {
	t.Helper()
	logs := &syncBuffer{}
	r.logs = logs
	t.Cleanup(func() {
		if t.Failed() {
			log := logs.String()
			t.Logf("the end of a boot's log:\n%s", log[max(0, len(log)-idleRigLogTailBytes):])
		}
	})
	r.daemon = startDaemonLogging(t, r.cfg, r.o, slog.New(slog.NewJSONHandler(logs, nil)))
}

// await waits for condition within cutoverWait, or what is left of the test binary's own deadline
// less a second, asking it every cutoverPoll.
func (r *cutoverRig) await(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Bounded(t, cutoverWait, time.Second), cutoverPoll, what, condition)
}

// withholdApproval has Dispatch answer every read of the approval of artifact as a Dispatch that
// cannot answer does, 503, until it is called again with another document, or with "" for none.
// That read is the last fence a merger's start reads before it acts, and one that fails holds the
// start on its row's backoff and does nothing more, where one that showed the approval not
// standing would also queue the gate seed that closes the record's gate
// (designGateStandsInDispatch). A merger's news-only start reads the record alone
// (mergerHeldOnTheRecord), so it goes on meanwhile.
func (r *cutoverRig) withholdApproval(artifact string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.withheld = artifact
}

// serveDispatch is Dispatch as the rig's daemon reaches it: the board, but for the read of the
// approval of the document the test withholds (withholdApproval), which it answers 503. The reads
// of that document's changes and reviews, under its path, are the board's.
func (r *cutoverRig) serveDispatch(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	withheld := r.withheld
	r.mu.Unlock()
	if withheld != "" && req.Method == http.MethodGet && req.URL.Path == "/api/v1/artifacts/"+withheld {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	r.board.ServeHTTP(w, req)
}

// token is role's claim token on issue.
func (r *cutoverRig) token(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// launches is every launch of token the runtime was asked for from its call since on: a spawn of
// a new process or a resume of the session the claim kept.
func (r *cutoverRig) launches(token claim.Token, since int) []fake.Call {
	calls := r.rt.Calls()
	var launched []fake.Call
	for _, call := range calls[min(since, len(calls)):] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			launched = append(launched, call)
		}
	}
	return launched
}

// notStarted holds that token was never launched, why saying why it must not be.
func (r *cutoverRig) notStarted(t *testing.T, token claim.Token, why string) {
	t.Helper()
	if launched := r.launches(token, 0); len(launched) != 0 {
		t.Fatalf("%s was launched by %v, want no start: %s", token, cutoverMethods(launched), why)
	}
}

// connect is the process of issue's merger coming up in its latest launch: it says hello with
// that launch's boot token, and once the machine has the hello it registers in the session the
// claim recorded and says ready, as the plugin does. The ready is what gives a relaunched merger
// its task (workflow's readyWorkerTask), and what a task already pending waits for. From the
// registration on, the process reports each turn's activity under the secret it was issued
// (cutoverAgent.reportTurn), as the plugin does.
func (r *cutoverRig) connect(t *testing.T, issue cutoverIssue) {
	t.Helper()
	r.await(t, "a launch of "+issue.key+"'s merger", func() bool {
		return len(r.launches(issue.merger, 0)) != 0
	})
	launch := lastLaunch(t, r.rt.Runtime, issue.merger)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	agent := dialCutoverAgent(t, address, launch.BootToken, r.results[issue.merger])
	r.mu.Lock()
	r.agents[issue.merger] = append(r.agents[issue.merger], agent)
	r.mu.Unlock()
	r.await(t, "the hello of "+issue.key+"'s merger to reach its machine", func() bool {
		return r.daemon.claim(issue.merger).State == string(supervise.StateShimConnected)
	})
	held := r.daemon.claim(issue.merger)
	status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: held.Session, OmpSessionFile: held.SessionFile, AgentID: "agent-" + issue.key, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s's merger = %d; body %s", issue.key, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s's merger: %v", issue.key, err)
	}
	d := r.daemon
	agent.reportTo(&cutoverReports{logs: r.logs, token: issue.merger, report: func() error {
		return d.reportActivity(issue.merger, held.Session, registered.Secret, claim.BackgroundWork{})
	}})
	if status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: issue.merger,
		SessionID: held.Session, Secret: registered.Secret, Generation: registered.Generation}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s's merger = %d; body %s", issue.key, status, body)
	}
}

// relaunchRetired waits until issue's merger has been sent the daemon's own delivery of what its
// relaunch ended and its claim no longer holds that delivery. The agent answers the prompt's turn
// and result at once, and a delivery a turn took is retired only once its prompt's result has come
// (supervise's settle), so the claim then holds nothing, and the turn that confirmed the delivery
// told the record for good.
func (r *cutoverRig) relaunchRetired(t *testing.T, issue cutoverIssue) {
	t.Helper()
	r.await(t, "the relaunch delivery of "+issue.key+"'s merger to have its prompt's result and be retired", func() bool {
		return len(r.relaunchPrompts(issue.merger)) != 0 && r.daemon.claim(issue.merger).Pending == nil
	})
}

// holdRelaunchResult has the processes of issue's merger hold the result of each relaunch prompt
// they are given, once that prompt's turn has started and ended, until the returned release is
// called or the test ends. It is set before the merger connects.
func (r *cutoverRig) holdRelaunchResult(t *testing.T, issue cutoverIssue) (release func()) {
	t.Helper()
	held := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(held) }) }
	t.Cleanup(release)
	r.results[issue.merger] = held
	return release
}

// settled waits until issue's merger has been told something and nothing more is coming for it:
// no start of it left in the outbox, and its claim idle with no task pending. A start that would
// give it a second task is one of those two until its prompt is sent, and the agent ends every
// turn at once, so a task delivered after this shows as a second task or a pending task.
func (r *cutoverRig) settled(t *testing.T, issue cutoverIssue) {
	t.Helper()
	r.await(t, issue.key+"'s merger to be told its task and hold nothing more", func() bool {
		if len(r.tasks(issue.merger)) == 0 || r.startsQueued(t, issue.key, claim.RoleMerger) != 0 {
			return false
		}
		held := r.daemon.claim(issue.merger)
		return held.State == string(supervise.StateIdle) && held.Pending == nil
	})
}

// toldOnce holds that issue's merger was given exactly one task over its whole life in this
// test, and that it is the merging task: the resume task of the phase it holds, as the daemon's
// engine composes it from the issue as the record holds it now (resumeTaskOf).
func (r *cutoverRig) toldOnce(t *testing.T, issue cutoverIssue) {
	t.Helper()
	want := resumeTaskOf(t, r.pool, r.engine, issue.key)
	if told := r.tasks(issue.merger); len(told) != 1 || told[0] != want {
		t.Fatalf("%s's merger was given the tasks %q, want once with its merging task %q", issue.key, told, want)
	}
}

// toldOnceWithNews holds that issue's merger was given exactly two tasks over its whole life in
// this test, in either order: its merging task once, as toldOnce reads it, and once the news of
// the approved design its phase is owed, which names the command that reads version of the
// issue's spec. The start the repair owed hands the merger work it was already on, so it carries
// no news (record.SuperviseRequest.Entry); the reconcile's news-only start
// (record.SuperviseRequest.News) is what tells it. The check takes the two in either order; this
// test runs the merging start only once the news turn's result is recorded (withholdApproval,
// newsTold). The daemon's own delivery of a relaunch's record is no task and is not counted
// (cutoverAgent.told); a news-only start that takes its place carries the record's sentence in
// front of the news, and is counted as the news.
func (r *cutoverRig) toldOnceWithNews(t *testing.T, issue cutoverIssue, version int) {
	t.Helper()
	task := resumeTaskOf(t, r.pool, r.engine, issue.key)
	read := fmt.Sprintf("dispatch doc-read --issue %s --artifact spec-%s --version %d", issue.key, issue.key, version)
	told := r.tasks(issue.merger)
	merging, news := 0, 0
	for _, given := range told {
		switch {
		case given == task:
			merging++
		case strings.Contains(given, read):
			news++
		}
	}
	if len(told) != 2 || merging != 1 || news != 1 {
		t.Fatalf("%s's merger was given the tasks %q, want its merging task %q once and once the news that names %q", issue.key, told, task, read)
	}
}

// toldTheQueuedTask holds that issue's merger was given exactly one task over its whole life in
// this test, and that it is the task of the start the old record queued for it
// (cutoverSlotRepairTask).
func (r *cutoverRig) toldTheQueuedTask(t *testing.T, issue cutoverIssue) {
	t.Helper()
	want := cutoverSlotRepairTask(issue.key)
	if told := r.tasks(issue.merger); len(told) != 1 || told[0] != want {
		t.Fatalf("%s's merger was given the tasks %q, want once with the task of the start the old record queued for it, %q: no other start gives it a second task",
			issue.key, told, want)
	}
}

// tasks is every task token's processes were given, oldest first (cutoverAgent.told).
func (r *cutoverRig) tasks(token claim.Token) []string {
	r.mu.Lock()
	agents := slices.Clone(r.agents[token])
	r.mu.Unlock()
	var told []string
	for _, agent := range agents {
		told = append(told, agent.told()...)
	}
	return told
}

// relaunchPrompts is every prompt of the daemon's own delivery of a relaunch's record that token's
// processes were sent, oldest first (cutoverAgent.relaunched).
func (r *cutoverRig) relaunchPrompts(token claim.Token) []string {
	r.mu.Lock()
	agents := slices.Clone(r.agents[token])
	r.mu.Unlock()
	var sent []string
	for _, agent := range agents {
		sent = append(sent, agent.relaunched()...)
	}
	return sent
}

// startsQueued is how many starts of role on issue the outbox holds. A finished row is deleted
// (record.Postgres.FinishOutbox).
func (r *cutoverRig) startsQueued(t *testing.T, issue string, role claim.Role) int {
	t.Helper()
	var queued int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2
		and payload->>'op' = 'start' and payload->>'role' = $3`, issue, string(record.OutboxKindSupervise), string(role)).Scan(&queued); err != nil {
		t.Fatalf("count the starts of %s's %s: %v", issue, role, err)
	}
	return queued
}

// startWaits is what issue's queued merger start last waited on, "" for none.
func (r *cutoverRig) startWaits(t *testing.T, issue string) string {
	t.Helper()
	var waits string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(last_error), '') from outbox where issue = $1 and kind = $2
		and payload->>'op' = 'start' and payload->>'role' = $3`, issue, string(record.OutboxKindSupervise), string(claim.RoleMerger)).Scan(&waits); err != nil {
		t.Fatalf("read the wait of %s's merger start: %v", issue, err)
	}
	return waits
}

// newsTold is the latest version of the spec a holder of issue was told for good, 0 for none:
// the highest the records of issue's holders store (design_news_told). A credit is folded into
// the record by the write of the result that says the turn of the task carrying it ran (store's
// foldDesignNews), so this is the record of that result. Before then the credit counts in what the
// daemon reads as told (design_news_told_in) but not here, and it ends with its delivery where a
// newer task takes that delivery's place first, which leaves the news owed again.
func (r *cutoverRig) newsTold(t *testing.T, issue string) int {
	t.Helper()
	var version int
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max((versions ->> $3)::int), 0) from design_news_told
		where issue = $1 and audience = $2`, issue, string(record.AudienceHolder), string(record.DesignStepSpec)).Scan(&version); err != nil {
		t.Fatalf("read the spec version %s's holders were told: %v", issue, err)
	}
	return version
}

// bootsApplied is how many boots' own facts (intake.DaemonBooted, applied as the daemon's
// workflowRuntime.booted keys it) the record holds as applied: each is the boot's resume by rule
// and, through admission's handler beside it, that boot's admission pass.
func (r *cutoverRig) bootsApplied(t *testing.T) int {
	t.Helper()
	var applied int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from processed_events where source = 'daemon' and event_id like $1`,
		"boot:"+r.cfg.Project+":%").Scan(&applied); err != nil {
		t.Fatalf("count the boots applied: %v", err)
	}
	return applied
}

// releaseAgain has the idle release take issue's pod again, and holds that the release armed no
// backstop for the merger. The merger's completion stands on its phase row (its READY head)
// while the issue stays in merging on an open pull request, so it owes its phase nothing, and a
// release arms no backstop for a released claim that owes nothing and holds no task that no turn
// has confirmed (dispatch://INFRA-2746 R1, armBackstops): any work it gets later comes as a
// task or a message of the daemon's, which wakes the pod once it is sent.
// The release arms its backstops before it forgets its mark (ClearIssueRelease), so once the
// merger stands suspended by `released` and the mark is gone, every backstop that release arms is
// in the table. The pass takes a pod whose live claims are idle, have reported since their last
// turn that they run no background work, and have been quiet for the idle period
// (workflow.IdleRelease). The report cutoverAgent makes at each turn is dated at that turn, inside
// the period, so the test writes a report on the issue's claim rows and back-dates the rows past
// the period, as idle_release_test.go's rig does, and refreshes the listener's ready report,
// without which the pass releases nothing. It does both at every poll, since a write of the
// claim's own in between moves the rows forward again.
func (r *cutoverRig) releaseAgain(t *testing.T, issue cutoverIssue) {
	t.Helper()
	ctx := context.Background()
	r.await(t, "the idle release to suspend "+issue.key+"'s merger and forget its mark", func() bool {
		if _, err := r.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes',
			activity_at = now() - interval '25 minutes', activity_background = false, activity_kinds = '',
			activity_next_reminder_at = null where issue = $1`, issue.key); err != nil {
			t.Fatalf("back-date the claims of %s: %v", issue.key, err)
		}
		if _, err := r.pool.Exec(ctx, `insert into listener_reports (project, ready_at) values ($1, now())
			on conflict (project) do update set ready_at = excluded.ready_at`, r.project); err != nil {
			t.Fatalf("refresh the listener's ready report: %v", err)
		}
		held := r.daemon.claim(issue.merger)
		if held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) {
			return false
		}
		var releasing bool
		if err := r.pool.QueryRow(ctx, `select exists (select 1 from issue_releases where issue = $1)`, issue.key).Scan(&releasing); err != nil {
			t.Fatalf("read the release of %s: %v", issue.key, err)
		}
		return !releasing
	})
	var armed int
	if err := r.pool.QueryRow(ctx, `select count(*) from pod_wake_backstops where issue = $1 and role = $2 and not fired`,
		issue.key, string(claim.RoleMerger)).Scan(&armed); err != nil {
		t.Fatalf("read the backstops of %s's merger: %v", issue.key, err)
	}
	if armed != 0 {
		t.Fatalf("the release of %s armed %d open backstops for its merger, want none: its completion stands, so it owes its phase nothing (dispatch://INFRA-2746 R1)",
			issue.key, armed)
	}
}

// matchesTheSelection holds that issue's merger is again one the repair would select, as the
// repair reads one (workflow's cutoverMergerRepair): the issue in merging on an open pull request,
// the merger's phase row holding a READY head, its claim suspended by `released`, and no open
// backstop of it. Without this, a second boot that starts nothing would prove nothing.
func (r *cutoverRig) matchesTheSelection(t *testing.T, issue cutoverIssue) {
	t.Helper()
	var stands, pull, head, state, by string
	var armed bool
	if err := r.pool.QueryRow(context.Background(), `select i.phase, p.state, ph.handoff_commit, c.state, c.suspended_by,
		exists (select 1 from pod_wake_backstops b where b.issue = i.key and b.role = c.role and not b.fired)
		from issues i join pull_requests p on p.issue = i.key join phases ph on ph.issue = i.key and ph.role = $2
		join claims c on c.token = $3 where i.key = $1`, issue.key, string(claim.RoleMerger), string(issue.merger)).Scan(
		&stands, &pull, &head, &state, &by, &armed); err != nil {
		t.Fatalf("read %s as the repair selects it: %v", issue.key, err)
	}
	if stands != string(phase.Merging) || pull != string(record.PullRequestOpen) || head != issue.head ||
		state != string(supervise.StateSuspended) || by != string(supervise.SuspendedByReleased) || armed {
		t.Fatalf("%s stands in %s on a %s pull request, its merger's READY head %q, its claim %s by %q, a backstop open %t; want it as the repair selects one again",
			issue.key, stands, pull, head, state, by, armed)
	}
}

// passedOver holds that the repair passed over issue's merger and that nothing else woke it, why
// saying why the repair must: what keptItsReady holds, and besides that the merger's claim still
// stands suspended by by, no start of it is queued, and it was never launched. A repair that
// selected the merger would queue its start in the fact's own transaction too (workflow's
// oweCutoverMerger), so it is in the record as soon as the boot serves.
func (r *cutoverRig) passedOver(t *testing.T, issue cutoverIssue, by supervise.SuspendSource, why string) {
	t.Helper()
	r.keptItsReady(t, issue, why)
	var state, suspendedBy string
	if err := r.pool.QueryRow(context.Background(), `select state, suspended_by from claims where token = $1`, string(issue.merger)).Scan(
		&state, &suspendedBy); err != nil {
		t.Fatalf("read %s's merger claim: %v", issue.key, err)
	}
	if state != string(supervise.StateSuspended) || suspendedBy != string(by) {
		t.Fatalf("%s's merger stands %s by %q, want suspended by %s: the repair must pass over %s", issue.key, state, suspendedBy, by, why)
	}
	if queued := r.startsQueued(t, issue.key, claim.RoleMerger); queued != 0 {
		t.Fatalf("the outbox holds %d starts of %s's merger, want none: the repair must pass over %s", queued, issue.key, why)
	}
	r.notStarted(t, issue.merger, "the repair must pass over "+why)
}

// keptItsReady holds that the repair left issue's merger's phase row and issue's messages alone,
// why saying why it must pass over the merger: the row is still the row the upgrade left
// (cutoverRig.upgraded), its READY head among it, and no cutover message is queued or posted on
// issue. A repair that selected the merger would clear its handoff and queue the message, both in
// the fact's own transaction (workflow's oweCutoverMerger), so each is in the record as soon as the
// boot serves. It holds of S's merger as well, which the repair passes over and the start the old
// record queued for it wakes.
func (r *cutoverRig) keptItsReady(t *testing.T, issue cutoverIssue, why string) {
	t.Helper()
	if row, upgraded := r.mergerRow(t, issue), r.upgraded[issue.key]; row != upgraded {
		t.Fatalf("%s's merger's phase row is %+v, want %+v, the row the upgrade left: the repair must pass over %s",
			issue.key, row, upgraded, why)
	}
	if told := r.cutoverMessages(issue.key) + r.cutoverMessagesQueued(t, issue.key); told != 0 {
		t.Fatalf("%s has %d cutover messages queued or posted, want none: the repair must pass over %s", issue.key, told, why)
	}
}

// staysReleased holds that role's claim on issue was never launched, has no start queued, and
// still stands suspended by `released`, why saying why nothing may start it.
func (r *cutoverRig) staysReleased(t *testing.T, issue string, role claim.Role, why string) {
	t.Helper()
	token := r.token(t, issue, role)
	r.notStarted(t, token, why)
	if queued := r.startsQueued(t, issue, role); queued != 0 {
		t.Fatalf("the outbox holds %d starts of %s, want none: %s", queued, token, why)
	}
	if held := r.daemon.claim(token); held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) {
		t.Fatalf("%s stands %s by %q, want suspended by released: %s", token, held.State, held.SuspendedBy, why)
	}
}

// cutoverMessagesQueued is how many of the cutover's messages on issue the outbox still holds.
func (r *cutoverRig) cutoverMessagesQueued(t *testing.T, issue string) int {
	t.Helper()
	var queued int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2
		and strpos(payload->>'body', $3) > 0`, issue, string(record.OutboxKindDispatchMessage), cutoverTold).Scan(&queued); err != nil {
		t.Fatalf("count the cutover messages the outbox holds for %s: %v", issue, err)
	}
	return queued
}

// cutoverMessages is how many messages the daemon posted on issue that are the cutover's.
func (r *cutoverRig) cutoverMessages(issue string) int {
	told := 0
	for _, write := range r.board.writes() {
		if write.Issue == issue && strings.Contains(write.Body, cutoverTold) {
			told++
		}
	}
	return told
}

// github is GitHub's REST API for acme/widgets as this test's daemon reads it: each root's pull
// request, open at its head and mergeable, merged for D, or closed unmerged for C; no reviews and
// no open pull request in the listing; the repository, with main its default branch, and that
// branch's ref; and every create of an issue branch answered as GitHub answers a branch that is
// there already. Anything else is answered 404 and logged, so a read the test did not foresee is
// named in its output rather than reaching github.com.
func (r *cutoverRig) github(t *testing.T) string {
	t.Helper()
	pulls := map[string]cutoverIssue{}
	for _, issue := range r.roots() {
		pulls[strconv.Itoa(issue.number)] = issue
	}
	repo := "/repos/" + startedAgainRepo
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		write := func(value any) {
			_ = json.NewEncoder(w).Encode(value)
		}
		number, tail, _ := strings.Cut(strings.TrimPrefix(path, repo+"/pulls/"), "/")
		issue, isPull := pulls[number]
		isPull = isPull && strings.HasPrefix(path, repo+"/pulls/")
		switch {
		case req.Method == http.MethodPost && path == repo+"/git/refs":
			status, answer := branchExists()
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
			return
		case req.Method != http.MethodGet:
		case path == repo:
			write(map[string]string{"full_name": startedAgainRepo, "default_branch": "main"})
			return
		case path == repo+"/pulls":
			write([]any{})
			return
		case path == repo+"/git/ref/heads/main":
			write(map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": branchBaseCommit, "type": "commit"}})
			return
		case isPull && tail == "reviews":
			write([]any{})
			return
		case isPull && tail == "":
			answer := map[string]any{"number": issue.number, "state": "open", "merged": false,
				"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", startedAgainRepo, issue.number), "mergeable": true,
				"mergeable_state": "clean", "base": map[string]string{"ref": "main"},
				"head": map[string]string{"ref": claim.IssueBranch(issue.key), "sha": issue.head}}
			switch issue {
			case r.d:
				answer["state"], answer["merged"], answer["merge_commit_sha"] = "closed", true, fmt.Sprintf("%040x", 0xd0e0000000+issue.number)
			case r.c:
				answer["state"] = "closed"
			}
			write(answer)
			return
		}
		t.Logf("the GitHub stand-in has no answer for %s %s", req.Method, path)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
}

// cutoverLogged is every record of a boot's log whose message starts with prefix, oldest first.
func cutoverLogged(t *testing.T, logs *syncBuffer, prefix string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedLines(t, logs.String(), prefix), func(entry map[string]any) bool {
		msg, _ := entry["msg"].(string)
		return !strings.HasPrefix(msg, prefix)
	})
}

// cutoverIssues is a record's `issues` attribute as the issue keys it names, in key order.
func cutoverIssues(value any) []string {
	listed, _ := value.([]any)
	keys := make([]string, 0, len(listed))
	for _, key := range listed {
		keys = append(keys, fmt.Sprint(key))
	}
	slices.Sort(keys)
	return keys
}

// cutoverMethods is how each launch was made, for a failure's text.
func cutoverMethods(calls []fake.Call) []string {
	methods := make([]string, 0, len(calls))
	for _, call := range calls {
		methods = append(methods, call.Method)
	}
	return methods
}

// cutoverStartHold holds the hand-over of the task of each start of one issue's merger
// (overrides.beforeStartTask) until the test releases it: the start has brought the claim back and
// read what it holds, and its task reaches the claim's machine only once released. Each row of
// TestTheCutoverStartsTheMergersTheOldBuildLeftStopped uses it to set when A's merging task reaches
// the claim, against the turn and the result of the relaunch prompt.
type cutoverStartHold struct {
	issue    string
	released chan struct{}
	once     sync.Once
}

// before is the daemon's overrides.beforeStartTask: a start of the held issue's merger waits for
// the release, or for its lane's context to end; every other start goes on at once.
func (h *cutoverStartHold) before(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) {
	if row.Issue != h.issue || payload.Role != claim.RoleMerger {
		return
	}
	select {
	case <-h.released:
	case <-ctx.Done():
	}
}

// release lets the held hand-over go, and every later one through.
func (h *cutoverStartHold) release() { h.once.Do(func() { close(h.released) }) }

// cutoverAgent is one launch of a claim's process on the daemon's worker stream: the shim and the
// Oh My Pi behind it, as far as this test needs them. It says hello with the launch's boot token,
// answers the protocol negotiation and every question about whether a turn is running, records
// each task it is given (every prompt but the daemon's own delivery of a relaunch's record) and,
// apart, each prompt of that delivery, and takes each prompt's turn to its end at once, reporting
// the turn's activity before its end as the plugin does (turn), so a task the daemon gives it is
// over before the next one could arrive and every task it is ever given is one it recorded. Where
// the rig holds the result of a relaunch prompt (holdRelaunchResult), the agent takes that
// prompt's turn to its end as any other's and sends its result only once the hold is let go, and
// answers no frame from the turn's end until then (holding). It is the shape of daemon_test.go's
// shim and wake_wave_refresh_test.go's waveTurn, serving on a goroutine of its own because the
// daemon prompts it whenever a task reaches its claim.
type cutoverAgent struct {
	conn  net.Conn
	lines *bufio.Reader
	// resultHeld is what the result of each relaunch prompt waits for, nil for none.
	resultHeld <-chan struct{}
	// mu orders the serving goroutine's writes and its record of prompts against the test's
	// reads, and the turns' own writes and state against the serving goroutine.
	mu         sync.Mutex
	writer     *shimwire.Writer
	tasks      []string
	relaunches []string
	// reports is what the turn-end report needs, which connect hands the agent once the
	// registration has issued the session's secret and before the ready that lets the daemon
	// prompt the process; nil, a turn ends with no report.
	reports *cutoverReports
	// streaming is whether a turn has started and not ended, which the agent's answer to the
	// daemon's question about a running turn says. lastTurn is closed once the latest turn has
	// ended, nil before the first: each turn waits for the one before it.
	streaming bool
	lastTurn  chan struct{}
	// holding is closed once the turn of a relaunch prompt whose result the rig holds has sent
	// that result, nil until such a turn reaches its agent_end: serve answers no frame from then
	// until it is closed.
	holding chan struct{}
	// served is closed once serve has returned: the connection is closed, and a turn still
	// waiting for the daemon's record of its start reports nothing.
	served chan struct{}
}

// cutoverReports is how a cutoverAgent reports a turn's activity as the plugin does: the log of
// the boot it is connected to, where the daemon records the start of each turn of the claim
// token, and the post of the claim's report through the daemon's route
// (daemon.reportActivity), which the session's own secret authenticates.
type cutoverReports struct {
	logs   *syncBuffer
	token  claim.Token
	report func() error
}

// dialCutoverAgent connects a process to the worker stream at address and returns once the
// daemon has acknowledged its hello with bootToken. resultHeld is what the result of each relaunch
// prompt the process is given waits for, nil for none.
func dialCutoverAgent(t *testing.T, address, bootToken string, resultHeld <-chan struct{}) *cutoverAgent {
	t.Helper()
	network, socket := "tcp", strings.TrimPrefix(address, "tcp://")
	if path, isUnix := strings.CutPrefix(address, "unix://"); isUnix {
		network, socket = "unix", path
	}
	conn, err := net.Dial(network, socket)
	if err != nil {
		t.Fatalf("dial the worker stream %s: %v", address, err)
	}
	t.Cleanup(func() { conn.Close() })
	a := &cutoverAgent{conn: conn, lines: bufio.NewReader(conn), resultHeld: resultHeld, writer: shimwire.NewWriter(conn),
		served: make(chan struct{})}
	a.send(shimwire.Hello2{BootToken: bootToken})
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	line, err := a.lines.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read the daemon's answer to the hello: %v", err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil || frame.FrameType() != shimwire.TypeHelloAck {
		t.Fatalf("the daemon answered the hello with %q (%v), want hello_ack", line, err)
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("clear the read deadline: %v", err)
	}
	go a.serve()
	return a
}

// reportTo has the agent report each turn it takes from now on through reports.
func (a *cutoverAgent) reportTo(reports *cutoverReports) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reports = reports
}

// serve answers the frames the daemon sends until the connection closes: a shutdown is the
// process's stop, after which it says nothing more. Each prompt's turn runs on a goroutine of its
// own (turn), since its report waits on the daemon, which serve must go on answering meanwhile. A
// frame read while a turn holds its relaunch prompt's result (holding) is answered once that
// result is sent.
func (a *cutoverAgent) serve() {
	defer close(a.served)
	for {
		line, err := a.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		a.mu.Lock()
		holding := a.holding
		a.mu.Unlock()
		if holding != nil {
			<-holding
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			a.mu.Lock()
			streaming := a.streaming
			a.mu.Unlock()
			data, err := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			if err != nil {
				return
			}
			a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			// The daemon's own delivery of a relaunch's record (supervise.Delivery.Relaunch) is
			// no task: it tells the relaunched process what its relaunch ended, and a merger
			// relaunched onto the current plugin is given it at its ready, before any task
			// (dispatch://INFRA-3276 R3). What this rig counts is the tasks a merger is given.
			relaunch := (supervise.Delivery{ID: f.DeliveryID}).Relaunch()
			a.mu.Lock()
			if relaunch {
				a.relaunches = append(a.relaunches, f.Message)
			} else {
				a.tasks = append(a.tasks, f.Message)
			}
			before, ended := a.lastTurn, make(chan struct{})
			a.lastTurn = ended
			a.mu.Unlock()
			a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			var held <-chan struct{}
			if relaunch {
				held = a.resultHeld
			}
			go a.turn(f.ID, before, ended, held)
		case shimwire.Shutdown:
			_ = a.conn.Close()
			return
		}
	}
}

// turn is the turn of the prompt id, once the turn before it, which closes before, has ended: its
// agent_start, the turn's report (reportTurn), its agent_end and the prompt's result. It closes
// ended when it is over. The turn stops counting as streaming before its agent_end, so a question
// the daemon asks after reading that frame does not count the ended turn. held, where it is not
// nil, is what the prompt's result waits for: the rig's hold on the result of a relaunch prompt
// (holdRelaunchResult). The turn then sets holding before its agent_end and closes it once the
// result is sent, so the process answers no frame meanwhile.
func (a *cutoverAgent) turn(id string, before <-chan struct{}, ended chan<- struct{}, held <-chan struct{}) {
	defer close(ended)
	if before != nil {
		<-before
	}
	a.mu.Lock()
	a.streaming = true
	reports := a.reports
	a.mu.Unlock()
	mark := 0
	if reports != nil {
		mark = reports.logs.Len()
	}
	a.send(shimwire.AgentStart{})
	if reports != nil {
		a.reportTurn(reports, mark)
	}
	var sent chan struct{}
	a.mu.Lock()
	a.streaming = false
	if held != nil {
		sent = make(chan struct{})
		a.holding = sent
	}
	a.mu.Unlock()
	a.send(shimwire.AgentEnd{})
	if held != nil {
		<-held
	}
	a.send(shimwire.PromptResult{ID: id, AgentInvoked: true})
	if sent != nil {
		close(sent)
	}
}

// reportTurn posts the turn's report, as the plugin posts one at the end of each turn, once the
// daemon has dated the turn's start: it logs the start of a turn of the claim after dating it
// (supervise's startTurn), and a report read before the turn's start says nothing of the turn
// (claim.ReadSessionWork), so the post waits for that line of the claim's in the boot's log from
// mark on, where the turn's agent_start was sent. Posted before agent_end, the report is read
// when the daemon decides the task that waits for the turn's end: without it, a task that adopts
// the working copy the issue's roles share waits out the grace the daemon gives a missing report
// (turnEndReportGrace), thirteen seconds a turn. A turn whose start the daemon never records, the
// connection closing first, or a post that fails, reports nothing, and that task waits out the
// grace as a host that cannot report has it wait: the assertions that follow read what the
// daemon did, whichever way.
func (a *cutoverAgent) reportTurn(reports *cutoverReports, mark int) {
	started := func() bool {
		for line := range strings.Lines(reports.logs.String()[mark:]) {
			var entry struct{ Msg, Claim string }
			if strings.Contains(line, turnStartedLine()) && json.Unmarshal([]byte(line), &entry) == nil &&
				entry.Msg == turnStartedLine() && entry.Claim == string(reports.token) {
				return true
			}
		}
		return false
	}
	closed := func() bool {
		select {
		case <-a.served:
			return true
		default:
			return false
		}
	}
	if !testwait.Holds(cutoverWait, cutoverPoll, func() bool { return started() || closed() }) || closed() {
		return
	}
	_ = reports.report()
}

// send writes one frame. A write that fails is left to the assertions that follow it, since this
// runs on the serving goroutine or a turn's, and the test may already be over.
func (a *cutoverAgent) send(frame shimwire.Frame) {
	a.mu.Lock()
	defer a.mu.Unlock()
	_ = a.writer.WriteFrame(frame)
}

// told is every task this process was given, oldest first: every prompt but the daemon's own
// delivery of a relaunch's record.
func (a *cutoverAgent) told() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.tasks)
}

// relaunched is every prompt of the daemon's own delivery of a relaunch's record this process was
// sent, oldest first.
func (a *cutoverAgent) relaunched() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.relaunches)
}
