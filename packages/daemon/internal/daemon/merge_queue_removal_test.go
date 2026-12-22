package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The daemon's own log lines these cases read, as the workflow and the two merge-queue
// executors write them (workflow's dequeued and mergeQueueReadDone, the daemon's mergeQueueRead
// and mergeQueueRemoval). dequeueReadLine is the start of every line the read executor writes for
// a read it made, one per read, and of no other line: its line for a row it ends without reading
// is dequeueReadFinished.
const (
	dequeueReadLine     = "outbox merge-queue read:"
	dequeueReadFinished = "outbox merge-queue read finished: the issue left merging at that head"
	dequeueReadQueued   = "workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once"
	dequeueByMerge      = "workflow: a pull request in merging left the merge queue by its merge; nothing is read, and its closed applies the merge"
	dequeueMergeTaken   = "workflow: a pull request in merging left the merge queue by its merge, which the event reports; the merge is applied, and nothing is read"
	dequeueReadDropped  = "workflow: a pull request left the merge queue where its issue does not merge at that head; nothing is read"
	dequeueMessageOwed  = "workflow: the merger is owed word that its pull request left the merge queue"
	dequeueMergerEnded  = "outbox message to a role written on its issue: the role could not take it, or no session of it took it by the core's bound"
	dequeueDelivered    = "outbox merge-queue removal delivered to the merger"
)

// dequeueWait bounds each wait of this test on the daemon's own work: an event through the
// intake, a read of GitHub, a fact, and an outbox row's tries, the longest of whose waits here is
// the four seconds before a row's fourth try (the outbox's backoff, fault.Backoff). It is
// the bound a fault is reported at, far above that, so a slow machine is not a failure and a row
// that never finishes fails its case in seconds rather than at the package's deadline.
// dequeuePoll is how often a wait asks: each question is a read of the database or of the
// daemon's whole log, so it is not asked a hundred times a second.
const (
	dequeueWait = 30 * time.Second
	dequeuePoll = 50 * time.Millisecond
)

// dequeueRetry is the wait between two failed reads of GitHub the daemon of this test makes
// (overrides.mergeStateRetry): half a minute in production (mergeStateLadderWait), so five failed
// reads would take two minutes.
const dequeueRetry = 20 * time.Millisecond

// TestADequeuedPullRequestReachesItsMerger holds that a pull request GitHub takes out of the merge
// queue reaches the issue's merger: the daemon reads the pull request once, applies the merge when
// GitHub reports one, and otherwise tells the merger on its
// own role topic, waking its pod when the idle release took it and holding the message until the
// woken session holds the merger's role. Nothing else tells a merger of the removal: its pull
// request would wait out of the queue with nobody to enqueue it again or send the issue back. A
// removal GitHub gives the reason `MERGE` for is the merge itself, so the daemon reads nothing for
// it and tells nobody: the merge the removal reports is applied from the event, and the pull
// request's closed applies it where the removal reports none.
//
// The daemon is the whole daemon (run, through startDaemonLogging) on a database of its own and on
// the NATS server testnats names (LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL, in a pod
// with no Docker). The event enters as an Envoy envelope of GitHub's pull_request action
// `dequeued` on notifications.github.acme.widgets.pr.<number>. Its payload differs from the one
// the listener writes (packages/envoy/internal/contracts/normalize.go) in three ways: it has no
// `state`, `draft` or `stack_read`, none of which the daemon's decode of a removal reads (intake's
// pullRequestFact); it has a `reason` only in the cases that give one, as a listener that relays
// none sends it; and it holds `before` as an empty string, and `merge_commit_sha` and `merged_by`
// too but in the removals that report the merge: empty strings, which the listener drops. GitHub
// is dequeueGitHub, which answers GET /pulls/<number> as each case sets it and counts every read.
// Envoy's listener is dequeueListener. Its merger topics refuse publishes until the test
// registers the woken session as holder. The test answers each stored removal with a separate
// take on the daemon's report subject.
// The project sets `production_check: off` (workflowConfig's project names
// no check), so the close of cases 2, 18, 19 and 20 opens no check and wakes no role.
//
// A released merger is a claim stored suspended by `released` before the boot, as the idle
// release leaves one: its session kept, and nothing but a wake to bring its pod back. The boot's
// resume by rule starts no released claim (workflow's booted). Admission's slot repair and the
// entry sweep start a claim only when it stands behind the entry its phases row names (admit's
// owedEntryRoles, workflow.OwedEntry), and no case of this test writes a phase row, so every role
// here stands at entry 0 and was given nothing, which is owed nothing. The boot's cutover repair
// does start a released merger in merging once, but only one whose phase row holds a READY head
// (workflow's cutoverMergerRepair), so the repair passes over every merger here too. The entry
// sweep's tick also queues the reconcile of each tree's news of its approved design
// (queueOwedDesignNews), whose news-only start resumes a released merger owed news; the rig sets
// that tick to an hour, so it never runs here, and a case that needs what changed recorded
// records it itself, as the reconcile would. The only resume of a released merger is therefore the
// delivery's own (wakeForDelivery), which the record keeps as one pods.WakeDelivery row of
// pod_resumes. The idle release of idle_rig_test.go's rig is not used: it needs the Agent Sandbox
// runtime over a Kubernetes stand-in and a real listener, and the rows under test read only the
// claim's state.
//
// The reads of GitHub are counted from the moment the event is published. The daemon's per-issue
// read asks the same path once for every issue with an open pull request as the runtime starts
// (readIssuesAtStart), and logs no line when it ends, so the boot waits until GitHub has counted
// that read, its one call, for every issue before any case publishes. The
// per-issue read asks again only after a recorded handoff, and the merge-state ladder only after
// an opened, synchronize, push, check, review or base-push fact, a start read GitHub answered
// `unknown`, or a second read of a conflicting head that read no answer, and no case records or
// applies any of them: GitHub answers no read `unknown` and no head conflicting. Each case then
// holds the count to the read executor's own lines (one per read), so a read anything else made
// would fail it.
//
// Each case has an issue of its own, and each issue but the tenth's and the twelfth's is its own
// tree root, so the twenty share one daemon:
//
//  1. The removal R1 is about: the issue in merging, the event at the head the record holds, with
//     GitHub's reason for a removal that is no merge (`CI_FAILURE`), GitHub answering open, the
//     merger's pod released. GitHub is read once; the merger's claim is
//     resumed once; the stand-in refuses a publish until the woken session holds the role. The
//     session takes the stored message, under the original row's key, and the row finishes only
//     after its receipt. The removal moves no phase and writes no slot.
//  2. A removal with no reason, from a listener that relays none, is read, and GitHub's merge
//     queue reports a removal in the same second as the merge it makes, so the read
//     decides: GitHub answers merged, and the issue closes as the webhook's merge would close it,
//     with no message written, nothing published and no pod woken.
//  3. An issue in implementing has no merge to watch, and 4, a removal at a head the record has
//     moved past, is of a head the merger no longer holds: neither reads GitHub, writes a
//     message, publishes or wakes anyone.
//  5. GitHub fails every read: the daemon reads five times, the wait between reads cut through
//     overrides.mergeStateRetry, and then tells the merger once, with the message built for a read
//     that never succeeded, rather than saying nothing or reading on.
//  6. The merger moves the issue backward while its raised notice waits. The daemon names the
//     new phase and makes no further publish. Once the original keep and expiry bound passes,
//     Dispatch and the alert route each receive the original text.
//  7. A retired merger will not hold its role again, so a row that waited for it would wait for
//     ever: the row ends undelivered, with nothing published.
//  8. A failed merger's Retry returns the issue to merging but leaves its replacement start
//     behind the closed design gate. The removal waits without a publish or wake and goes to
//     the issue and alert route at its original bound.
//  9. The design gate closed and the merger's pod released: a merger the gate holds may not know
//     the gate closed, and woken by the message it could enqueue the pull request again against
//     the gate. The row neither wakes it nor publishes while the gate is closed, and once the test
//     opens the gate, with what changed in the version it approves recorded, the merger is woken
//     and told once.
//  10. The issue's tree lingers: its root has closed, and a linger leaves every member where it
//     stood, so the issue still stands in merging, but the close suspended the tree's merger, and
//     the workflow no longer works the phase. An issue that is its own root leaves merging when that
//     root closes, so this case's issue is a member of a second root that is done and lingers. The
//     removal reads nothing, owes nothing, publishes nothing and wakes nobody.
//  11. The record does not show the pull request open: the same holds. The record shows it closed
//     only after the boot, since the boot's start read reads every issue whose pull request the
//     record shows open, and the boot waits for that read.
//  12. The read row judges the issue again just before it reads GitHub, so a read the workflow
//     queued while the issue merged reads nothing, owes nothing and publishes nothing once the
//     issue's tree starts to linger before the read runs. The issue is a member of a second root,
//     as in case 10, and that root closes and lingers after the read is queued. A role-message
//     lane runs one row at a time, so GitHub holds the read of an earlier removal of the same pull
//     request unanswered while the second removal queues its read and the root closes; that
//     earlier read is the one GitHub counts, and the fact it applies finds the issue gone from
//     merging too.
//  13. The same holds when the record shows the pull request closed after the read is queued.
//  14. An issue out of the workflow, at a Dispatch status that takes it out (record.OutOfWorkflow),
//     reads nothing, owes nothing, publishes nothing and wakes nobody, its phase still merging.
//  15. So does an issue whose pull request the record holds merged.
//  16. A read queued before the record holds another pull request for the issue, at the same head,
//     reads nothing, as case 12 holds it. No event reaches this rule: the record holds one pull
//     request for each issue, and the event finds the issue by the number that pull request has.
//  17. The gate open at a version the merger's phase has not taken, and the merger's pod released:
//     a merger woken before what changed is recorded could enqueue the pull request again before
//     it reads that change, so the row waits as the merger's start waits
//     (mergerWaitsForTheDesignGate): it neither wakes the merger nor publishes while the change set
//     is not recorded, and once the test records it, the merger is woken and told once.
//  18. A removal with GitHub's reason `MERGE` that does not report the merge (`merged` false) is
//     the merge all the same: the workflow queues no read, GitHub is not read, nothing is owed,
//     published or woken, and the issue stays in merging until the pull request's closed, merged,
//     closes it as case 2's read does, still with no read of GitHub.
//  19. A removal with GitHub's reason `MERGE` that reports the merge, as GitHub sends one after it
//     records the merge, takes that merge with no closed: the issue leaves merging, and the pull
//     request is recorded merged at the merge commit the removal names, with GitHub not read and
//     nothing owed, published or woken. The closed that follows changes nothing: it names another
//     merge commit, which the record does not take.
//  20. The same two events in the other order: the closed takes the merge, and the removal that
//     follows finds the issue out of merging, so it reads nothing and changes nothing.
func TestADequeuedPullRequestReachesItsMerger(t *testing.T) {
	t.Parallel()
	rig := newDequeueRig(t)
	clock := &leftClock{}
	rig.o.outboxNow = clock.Now
	woken := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	merged := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	implementing := rig.seed(t, phase.Implementing, supervise.StateSuspended, false)
	moved := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	unread := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	leaves := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	retired := rig.seed(t, phase.Merging, supervise.StateRetired, false)
	failed := rig.seed(t, phase.Merging, supervise.StateFailed, true)
	gated := rig.seed(t, phase.Merging, supervise.StateSuspended, true)
	lingering := rig.seedUnderSecondRoot(t, true)
	closed := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	lingersLater := rig.seedUnderSecondRoot(t, false)
	closedLater := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	outOfWorkflow := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	mergedRecord := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	renumbered := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	owed := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	byMerge := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	mergeReported := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	closedFirst := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	rig.oweNews(t, owed)
	rig.boot(t)

	t.Run("a released merger is woken and told once its session holds the role", func(t *testing.T) {
		issue := woken
		slots := rig.slots(t, issue.key)
		reads := rig.publishReason(t, issue, issue.head, "CI_FAILURE")
		session := rig.registerWoken(t, issue)
		rig.await(t, "the listener's refusal before the woken merger holds its role", func() bool {
			return rig.listener.refused(issue.topic) >= 1
		})
		rig.wokenOnce(t, issue)
		rig.takeRemoval(t, issue, session, false)
		rig.readsWere(t, issue, reads, 1)
		rig.wokenOnce(t, issue)
		if stands := rig.phase(t, issue.key); stands != phase.Merging {
			t.Fatalf("%s stands in %s after the removal, want %s: the merger decides what a removal means, and the daemon moves no phase for it",
				issue.key, stands, phase.Merging)
		}
		if written := rig.slots(t, issue.key); slices.ContainsFunc(written, func(row string) bool { return !slices.Contains(slots, row) }) {
			t.Fatalf("the slots of %s are %v after the removal, were %v: the removal writes no slot", issue.key, written, slots)
		}
	})

	// The merge GitHub reported is taken: the issue leaves merging for verifying, where its close
	// waits for the read of its checks. Whether that read then closes it is not this case's
	// business: the merge was taken, and its merger told nothing.
	t.Run("a merged answer takes the merge and tells its merger nothing", func(t *testing.T) {
		issue := merged
		rig.github.answer(issue.number, dequeueMerged)
		reads := rig.publish(t, issue, issue.head)
		rig.await(t, "the issue to leave merging on the merge GitHub reported", func() bool {
			stands := rig.phase(t, issue.key)
			return stands == phase.Verifying || stands == phase.Done
		})
		rig.await(t, "the read's row to finish", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRead) == 0
		})
		rig.readsWere(t, issue, reads, 1)
		rig.nothingOwed(t, issue)
		rig.nothingPublished(t, issue)
		if resumed := podResumes(t, rig.pool, issue.key); resumed != 0 {
			t.Fatalf("%d resumes are recorded for %s, want none: a merged pull request wakes no role", resumed, issue.key)
		}
	})

	t.Run("an issue that is not in merging reads nothing", func(t *testing.T) {
		rig.dropped(t, implementing, implementing.head, "implementing")
	})

	t.Run("a removal at a head the record has moved past reads nothing", func(t *testing.T) {
		rig.dropped(t, moved, dequeueHead(9000+moved.number), moved.head)
	})

	t.Run("after five failed reads the merger is told the daemon could not read the pull request", func(t *testing.T) {
		issue := unread
		rig.github.answer(issue.number, dequeueUnavailable)
		reads := rig.publish(t, issue, issue.head)
		rig.await(t, "the merger woken for the message once the fifth read failed", func() bool {
			return rig.wakes(t, issue.key) >= 1
		})
		session := rig.registerWoken(t, issue)
		rig.takeRemoval(t, issue, session, true)
		rig.readsWere(t, issue, reads, mergeStateLadderReads)
		rig.wokenOnce(t, issue)
	})

	awaitMergerFallback := func(t *testing.T, issue dequeueIssue, state supervise.ClaimState, reads int) int64 {
		t.Helper()
		rig.await(t, "the message's row to end on its issue without reaching a merger", func() bool {
			return len(rig.logged(t, dequeueMergerEnded, issue.key)) == 1 &&
				outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		ended := rig.logged(t, dequeueMergerEnded, issue.key)[0]
		if ended["claim"] != string(issue.merger) {
			t.Fatalf("the row ended on the claim %v, want the merger's %s, whose state is %s", ended["claim"], issue.merger, state)
		}
		row, ok := ended["row"].(float64)
		if !ok || row <= 0 {
			t.Fatalf("the issue fallback recorded row %v, want the removal's row ID", ended["row"])
		}
		rig.requireRemovalFallback(t, issue, int64(row))
		rig.nothingPublished(t, issue)
		rig.nobodyWoken(t, issue)
		rig.readsWere(t, issue, reads, 1)
		return int64(row)
	}
	t.Run("a retired merger is not told", func(t *testing.T) {
		reads := rig.publish(t, retired, retired.head)
		awaitMergerFallback(t, retired, supervise.StateRetired, reads)
	})

	t.Run("a closed design gate holds the released merger's message until it opens", func(t *testing.T) {
		issue := gated
		reads := rig.publish(t, issue, issue.head)
		rig.await(t, "the message's row held over two tries", func() bool {
			return rig.attempts(t, issue.key, record.OutboxKindMergeQueueRemoval) >= 2
		})
		if held := rig.lastError(t, issue.key, record.OutboxKindMergeQueueRemoval); !strings.Contains(held, "design gate") {
			t.Fatalf("the message's row waits on %q, want the design gate", held)
		}
		if resumed, resumes := podResumes(t, rig.pool, issue.key), len(resumesOf(rig.rt, issue.merger)); resumed != 0 || resumes != 0 {
			t.Fatalf("while the gate is closed %d resumes are recorded and the runtime resumed the merger %d times, want neither", resumed, resumes)
		}
		rig.nothingPublished(t, issue)
		rig.recordChanges(t, issue)
		approved := 2
		rig.approvals.approve("spec-"+issue.key, approved, 2)
		putOutboxGate(t, rig.pool, rig.records, record.DesignGate{Issue: issue.key, Step: record.DesignStepSpec, ArtifactID: "spec-" + issue.key,
			LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true})
		rig.await(t, "the merger woken for the message once the gate opened", func() bool {
			return rig.wakes(t, issue.key) >= 1
		})
		session := rig.registerWoken(t, issue)
		rig.takeRemoval(t, issue, session, false)
		rig.readsWere(t, issue, reads, 1)
		rig.wokenOnce(t, issue)
	})

	t.Run("an issue whose tree lingers reads nothing", func(t *testing.T) {
		rig.dropped(t, lingering, lingering.head, "lingers")
	})

	t.Run("a pull request the record does not show open reads nothing", func(t *testing.T) {
		rig.closePullRequest(t, closed)
		rig.dropped(t, closed, closed.head, "the pull request is closed")
	})

	t.Run("a read queued before the tree lingers reads nothing", func(t *testing.T) {
		rig.queuedBeforeItLeft(t, lingersLater, rig.closeTree, "lingers")
	})

	t.Run("a read queued before the record shows the pull request closed reads nothing", func(t *testing.T) {
		rig.queuedBeforeItLeft(t, closedLater, rig.closePullRequest, "the pull request is closed")
	})

	t.Run("an issue out of the workflow reads nothing", func(t *testing.T) {
		rig.leaveWorkflow(t, outOfWorkflow)
		rig.dropped(t, outOfWorkflow, outOfWorkflow.head, "out of the workflow")
	})

	t.Run("a pull request the record holds merged reads nothing", func(t *testing.T) {
		rig.recordPullRequest(t, mergedRecord, func(pr *record.PullRequest) { pr.State = record.PullRequestMerged })
		rig.dropped(t, mergedRecord, mergedRecord.head, "the pull request is merged")
	})

	t.Run("a read queued before the record holds another pull request for the issue reads nothing", func(t *testing.T) {
		rig.queuedBeforeItLeft(t, renumbered, func(t *testing.T, issue dequeueIssue) {
			// Each pull request is a row of its own, so the record holds
			// another pull request for the issue once the earlier row is gone beside the new one. The
			// earlier row goes first, so the write of the new one names it on the merger's open run
			// (record.Store.PutPullRequest), which reads its pull request from then on.
			if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := rig.records.PullRequestOnBranch(ctx, tx, issue.key, claim.IssueBranch(issue.key))
				if err != nil || pr == nil {
					return fmt.Errorf("read the pull request of %s: %+v, %w", issue.key, pr, err)
				}
				if err := rig.records.DeletePullRequest(ctx, tx, pr.Repo, pr.Number); err != nil {
					return err
				}
				pr.Number += 1000
				return rig.records.PutPullRequest(ctx, tx, *pr)
			}); err != nil {
				t.Fatalf("replace %s's pull request with another: %v", issue.key, err)
			}
		}, "the record holds pull request")
	})

	t.Run("a released merger owed news of the approved design is woken only once what changed is recorded", func(t *testing.T) {
		issue := owed
		reads := rig.publish(t, issue, issue.head)
		rig.await(t, "the message's row held over two tries", func() bool {
			return rig.attempts(t, issue.key, record.OutboxKindMergeQueueRemoval) >= 2
		})
		if held := rig.lastError(t, issue.key, record.OutboxKindMergeQueueRemoval); !strings.Contains(held, "to be recorded") {
			t.Fatalf("the message's row waits on %q, want what changed in the approved design to be recorded", held)
		}
		rig.nobodyWoken(t, issue)
		rig.nothingPublished(t, issue)
		rig.recordChanges(t, issue)
		rig.await(t, "the merger woken for the message once what changed is recorded", func() bool {
			return rig.wakes(t, issue.key) >= 1
		})
		session := rig.registerWoken(t, issue)
		rig.takeRemoval(t, issue, session, false)
		rig.readsWere(t, issue, reads, 1)
		rig.wokenOnce(t, issue)
	})

	t.Run("a removal by the merge reads nothing, and the pull request's closed takes the merge", func(t *testing.T) {
		issue := byMerge
		reads := rig.publishReason(t, issue, issue.head, "MERGE")
		rig.await(t, "the workflow's line for the removal", func() bool {
			return len(rig.logged(t, dequeueByMerge, issue.key)) == 1 || len(rig.logged(t, dequeueReadQueued, issue.key)) == 1
		})
		if queued := rig.logged(t, dequeueReadQueued, issue.key); len(queued) != 0 {
			t.Fatalf("the workflow queued the read %v, want none: GitHub's reason says the pull request merged", queued)
		}
		if written := outboxWrites(t, rig.pool, issue.key, record.OutboxKindMergeQueueRead); written != 0 {
			t.Fatalf("%d merge-queue read rows of %s were written, want none", written, issue.key)
		}
		rig.readsWere(t, issue, reads, 0)
		rig.nothingOwed(t, issue)
		rig.nothingPublished(t, issue)
		rig.nobodyWoken(t, issue)
		if stands := rig.phase(t, issue.key); stands != phase.Merging {
			t.Fatalf("%s stands in %s after the removal, want %s: the pull request's closed takes the merge", issue.key, stands, phase.Merging)
		}
		rig.publishMerged(t, issue, dequeueHead(7000+issue.number))
		rig.await(t, "the issue to leave merging on the pull request's closed", func() bool {
			stands := rig.phase(t, issue.key)
			return stands == phase.Verifying || stands == phase.Done
		})
		rig.readsWere(t, issue, reads, 0)
		rig.nothingOwed(t, issue)
		rig.nothingPublished(t, issue)
		rig.nobodyWoken(t, issue)
	})

	t.Run("a removal by the merge that reports the merge takes it, and the closed after it changes nothing", func(t *testing.T) {
		issue := mergeReported
		reads := rig.publishMergeRemoval(t, issue, dequeueHead(7000+issue.number))
		rig.await(t, "the issue to leave merging on the merge its removal reports", func() bool {
			stands := rig.phase(t, issue.key)
			return stands == phase.Verifying || stands == phase.Done
		})
		if taken := rig.logged(t, dequeueMergeTaken, issue.key); len(taken) != 1 {
			t.Fatalf("the workflow logged %v for the removal, want one line that it applied the merge the event reports", taken)
		}
		if written := outboxWrites(t, rig.pool, issue.key, record.OutboxKindMergeQueueRead); written != 0 {
			t.Fatalf("%d merge-queue read rows of %s were written, want none", written, issue.key)
		}
		taken := rig.pullRequest(t, issue)
		if taken.State != record.PullRequestMerged || taken.MergeSHA != dequeueHead(7000+issue.number) {
			t.Fatalf("%s's pull request is recorded %s at merge commit %q, want merged at %s, the one its removal reports",
				issue.key, taken.State, taken.MergeSHA, dequeueHead(7000+issue.number))
		}
		rig.readsWere(t, issue, reads, 0)
		rig.nothingOwed(t, issue)
		rig.nothingPublished(t, issue)
		rig.nobodyWoken(t, issue)
		rig.publishMerged(t, issue, dequeueHead(8000+issue.number))
		rig.await(t, "the daemon to apply the pull request's closed", func() bool {
			return rig.processed(t, rig.cfg.Project+"-merged-"+issue.key)
		})
		if again := rig.pullRequest(t, issue); again.State != taken.State || again.MergeSHA != taken.MergeSHA ||
			!again.MergedAt.Equal(taken.MergedAt) || again.HeadSHA != taken.HeadSHA {
			t.Fatalf("%s's pull request is recorded %s at merge commit %q, merged at %s, head %s after the closed, want what the removal recorded: %s at %q, %s, %s",
				issue.key, again.State, again.MergeSHA, again.MergedAt, again.HeadSHA, taken.State, taken.MergeSHA, taken.MergedAt, taken.HeadSHA)
		}
		if stands := rig.phase(t, issue.key); stands != phase.Verifying && stands != phase.Done {
			t.Fatalf("%s stands in %s after the closed, want it still out of merging", issue.key, stands)
		}
		rig.readsWere(t, issue, reads, 0)
		rig.nothingOwed(t, issue)
		rig.nothingPublished(t, issue)
		rig.nobodyWoken(t, issue)
	})

	t.Run("a closed before the removal that reports the merge leaves the removal nothing to do", func(t *testing.T) {
		issue := closedFirst
		reads := rig.github.reads(issue.number)
		rig.publishMerged(t, issue, dequeueHead(7000+issue.number))
		rig.await(t, "the issue to leave merging on the pull request's closed", func() bool {
			stands := rig.phase(t, issue.key)
			return stands == phase.Verifying || stands == phase.Done
		})
		taken := rig.pullRequest(t, issue)
		rig.publishMergeRemoval(t, issue, dequeueHead(8000+issue.number))
		rig.await(t, "the workflow's drop of the removal", func() bool {
			return len(rig.logged(t, dequeueReadDropped, issue.key)) == 1
		})
		if applied := rig.logged(t, dequeueMergeTaken, issue.key); len(applied) != 0 {
			t.Fatalf("the workflow applied the removal's merge %v after the closed, want nothing applied", applied)
		}
		if again := rig.pullRequest(t, issue); again.MergeSHA != taken.MergeSHA || !again.MergedAt.Equal(taken.MergedAt) {
			t.Fatalf("%s's pull request is recorded merged at %q, %s after the removal, want what the closed recorded: %q, %s",
				issue.key, again.MergeSHA, again.MergedAt, taken.MergeSHA, taken.MergedAt)
		}
		rig.readsWere(t, issue, reads, 0)
		rig.nothingOwed(t, issue)
		rig.nothingPublished(t, issue)
		rig.nobodyWoken(t, issue)
	})

	// Moving the outbox clock would age the earlier cases' rows too.
	t.Run("an issue that leaves merging while the message waits is not told", func(t *testing.T) {
		issue := leaves
		reads := rig.publish(t, issue, issue.head)
		session := rig.registerWoken(t, issue)
		rig.await(t, "the message to wait for the woken merger's session", func() bool {
			return rig.listener.refused(issue.topic) >= 1
		})
		row := rig.removalRow(t, issue)
		sent := rig.removalSent(t, row)
		applyFact(t, rig.pool, "api", "backward:"+issue.key, intake.BackwardMove{Issue: issue.key, Requester: claim.RoleMerger,
			To: phase.Implementing, Reason: "the head needs work the merge queue showed"}, rig.engine)
		refused := rig.listener.refused(issue.topic)
		rig.listener.notices.holds(string(issue.merger), session)
		rig.listener.holds(issue.topic)
		const noLongerOwed = "is no longer owed (the issue stands in implementing, not merging)"
		rig.await(t, "the raised removal to wait without resending because the issue left merging", func() bool {
			return strings.Contains(rig.lastError(t, issue.key, record.OutboxKindMergeQueueRemoval), noLongerOwed)
		})
		if posts := rig.board.postsOn(issue.key); len(posts) != 0 {
			t.Fatalf("%s has fallback posts %q before the original bound, want none", issue.key, posts)
		}
		clock.advance(sent.Add(noticeBound).Sub(clock.Now()))
		rig.await(t, "the stale removal to finish on its issue at the original bound", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.requireRemovalFallback(t, issue, row)
		if delivered, laterRefusals := rig.listener.accepted(issue.topic), rig.listener.refused(issue.topic); len(delivered) != 0 || laterRefusals != refused {
			t.Fatalf("the stale removal made another publish: accepted %v, refusals went from %d to %d", delivered, refused, laterRefusals)
		}
		if lines := rig.logged(t, dequeueDelivered, issue.key); len(lines) != 0 {
			t.Fatalf("the row logged %v, want no delivery", lines)
		}
		rig.readsWere(t, issue, reads, 1)
	})

	t.Run("a failed merger is not told", func(t *testing.T) {
		issue := failed
		rig.retryHeld(t, issue)
		reads := rig.publish(t, issue, issue.head)
		const gateWait = "waits for the design gate"
		rig.await(t, "the design gate to hold the merger's retry and the removal", func() bool {
			return strings.Contains(rig.lastError(t, issue.key, record.OutboxKindSupervise), gateWait) &&
				strings.Contains(rig.lastError(t, issue.key, record.OutboxKindMergeQueueRemoval), gateWait)
		})
		row := rig.removalRow(t, issue)
		if held := rig.d.claim(issue.merger); held.State != string(supervise.StateFailed) {
			t.Fatalf("the merger is %s behind the design gate, want failed", held.State)
		}
		rig.nothingPublished(t, issue)
		rig.nobodyWoken(t, issue)
		if posts := rig.board.postsOn(issue.key); len(posts) != 0 {
			t.Fatalf("%s has fallback posts %q before the original bound, want none", issue.key, posts)
		}
		clock.advance(rig.removalSent(t, row).Add(noticeBound).Sub(clock.Now()))
		if finished := awaitMergerFallback(t, issue, supervise.StateFailed, reads); finished != row {
			t.Fatalf("the issue fallback finished row %d, want the original removal row %d", finished, row)
		}
	})
}

// dequeueRig is the daemon this test drives and the stand-ins it reads back from: GitHub, Envoy's
// listener, the runtime the claims launch in, and the daemon's own log.
type dequeueRig struct {
	// approvals is the approval of each spec the board shows, as the case's gate row stands.
	approvals *shownApprovals
	cfg       config.Config
	o         overrides
	project   string
	pool      *store.Pool
	records   *record.Postgres
	js        jetstream.JetStream
	github    *dequeueGitHub
	board     *noticeDispatch
	alerts    *pubsubStandin
	listener  *dequeueListener
	rt        *fake.Runtime
	logs      *syncBuffer
	// engine is the workflow engine the daemon runs, built as the daemon builds it, which applies
	// the one fact a case applies of its own (startedAgainEngine).
	engine *workflow.Engine
	issues []dequeueIssue
	// d is the booted daemon, whose claims route registers the session of a woken merger's launch
	// (registerWoken), as the merger's plugin does once its agent has booted.
	d *daemon
}

// registerWoken registers the session of the woken merger's launch of issue with the daemon, as
// the merger's plugin does once its agent has booted: a removal is published only once the
// merger's launch has registered its session (deliverHeld), and the fake runtime boots no agent of
// its own. The woken launch resumes the session the merger's claim records, so that session is the
// one it registers; the daemon refuses any other (claim.SameAgentRefusal), and refuses a launch
// that records no process yet (launchRecordsNoProcess), so the registration waits until the
// launch's process is recorded. The removal still waits for the listener to name a holder (holds).
func (r *dequeueRig) registerWoken(t *testing.T, issue dequeueIssue) string {
	t.Helper()
	r.await(t, "the runtime's resume of the woken merger", func() bool { return len(resumesOf(r.rt, issue.merger)) >= 1 })
	resumes := resumesOf(r.rt, issue.merger)
	launch := resumes[len(resumes)-1].Spec
	var held api.OperatorClaim
	r.await(t, "the woken merger's launch to record its process", func() bool {
		held = r.d.claim(issue.merger)
		return held.Generation == launch.Generation && held.Locator != nil
	})
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: held.Session, OmpSessionFile: held.SessionFile, AgentID: "agent-" + issue.key, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("register the session %s of %s's woken merger = %d; body %s", held.Session, issue.key, status, body)
	}
	return held.Session
}

// dequeueIssue is one case's issue: its key, its pull request's number and the head the record
// holds it at, and its merger's claim and that claim's role topic.
type dequeueIssue struct {
	key    string
	number int
	head   string
	merger claim.Token
	topic  string
}

// newDequeueRig readies the daemon's configuration and every stand-in, and boots nothing: the
// cases' issues are seeded first (seed), and then the daemon boots on them (boot). The board
// takes removal notices, but leaves unrelated writes retrying in their own lanes.
// The runtime is the fake, provisioning each workspace in the
// claim's own pod, so a launch clones nothing.
func newDequeueRig(t *testing.T) *dequeueRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	recordOutboxWrites(t, pool)
	natsURL := workflowNATS(t)
	approvals := &shownApprovals{}
	board := &noticeDispatch{}
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		return dequeueDispatch(t, project, approvals, board)
	})
	cfg.PostgresDSN = pool.Config().ConnString()
	// Room for every case's tree, so the cap holds no issue of the record back.
	cfg.AdmissionCap = 20
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	rig := &dequeueRig{approvals: approvals, cfg: cfg, project: project, pool: pool, records: record.NewStore(), js: workflowJetStream(t, natsURL),
		github: newDequeueGitHub(t), board: board, alerts: &pubsubStandin{}, rt: fake.NewRuntime(),
		logs: &syncBuffer{}, engine: startedAgainEngine(cfg)}
	rig.listener = newDequeueListener(t, &rig.cfg)
	rig.rt.InPod = true
	rig.o = fakeRuntime(rig.rt, &built{})
	rig.o.workflowTokens = &workflowTokenRecorder{}
	rig.o.githubAPI = rig.github.url
	rig.o.noticeAlerts = alertRouteTo(t, rig.logs, rig.alerts)
	rig.o.mergeStateRetry = dequeueRetry
	// An hour: the entry sweep's tick would queue the reconcile of a tree's news, whose news-only
	// start resumes a released merger beside the delivery's own wake (see the test's comment).
	rig.o.entrySweep = time.Hour
	return rig
}

func dequeueDispatch(t *testing.T, project string, approvals *shownApprovals, board *noticeDispatch) string {
	t.Helper()
	return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
		if approvals.serve(w, r) || servedBootCall(t, w, r, project) {
			return
		}
		path, ofIssue := strings.CutPrefix(r.URL.Path, "/api/v1/issues/")
		key, route, hasRoute := strings.Cut(path, "/")
		onIssue := ofIssue && hasRoute
		if r.Method == http.MethodGet {
			var events []map[string]any
			if onIssue && route == "events" && r.URL.Query().Get("order") == "desc" {
				for i, body := range board.postsOn(key) {
					events = append(events, map[string]any{"seq": i + 1, "type": "message.created",
						"created_at": time.Now().UTC(), "payload": map[string]string{"body": body}})
				}
				slices.Reverse(events)
			} else if r.URL.Path != "/api/v1/issues" {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if events == nil {
				_, _ = w.Write([]byte("[]"))
			} else if err := json.NewEncoder(w).Encode(events); err != nil {
				t.Errorf("write Dispatch events for %s: %v", key, err)
			}
			return
		}
		if r.Method == http.MethodPost && onIssue && route == "messages" {
			var message struct{ Body string }
			if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
				http.Error(w, "invalid message", http.StatusBadRequest)
				return
			}
			if strings.HasPrefix(message.Body, "Legion could not give this notice to the merger of "+key+",") &&
				strings.Contains(message.Body, "\n\n"+string(record.RoleMessageUndeliveredNotice)+": "+key+": pull request "+startedAgainRepo+"#") {
				idempotencyKey := r.Header.Get("Idempotency-Key")
				if idempotencyKey == "" {
					http.Error(w, "missing idempotency key", http.StatusBadRequest)
					return
				}
				if err := board.PostMessage(r.Context(), key, message.Body, idempotencyKey); err != nil {
					http.Error(w, err.Error(), http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Idempotency-Key", idempotencyKey)
				w.WriteHeader(http.StatusCreated)
				return
			}
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
}

// seed records one case's issue before the boot: a tree root of its own standing in stands, with
// the slot row seedWorkflowTree writes for every root (which admission's first pass releases for
// an issue in accepting, retro or merging: record.KeepsSlot), its lifecycle open under the
// workflow, on an open pull request GitHub last read mergeable and clean at the issue's head on
// main, so the boot's start read applies nothing. Its merger's claim stands in merger, where a
// suspended claim is one the idle release suspended: released, its session kept. An issue in
// implementing has its implementer released too. No phase row is written, so no role of the
// issue is behind its entry and the slot repair starts no worker of it (workflow.OwedEntry).
// gateClosed records the root's design gate closed by a newer version of its spec than the one
// approved, and the merger's phase as having taken that approved version, as the upgrade's seed
// or the phase's entry records it (design_news_told).
func (r *dequeueRig) seed(t *testing.T, stands phase.Phase, merger supervise.ClaimState, gateClosed bool) dequeueIssue {
	t.Helper()
	index := len(r.issues) + 1
	key := r.cfg.Project + "-" + strconv.Itoa(index)
	issue := dequeueIssue{key: key, number: 300 + index, head: dequeueHead(300 + index)}
	claims := []supervise.Claim{r.claim(t, key, claim.RoleMerger, merger)}
	issue.merger = claims[0].Token
	issue.topic = notify.RoleTopicPrefix + string(issue.merger)
	if stands == phase.Implementing {
		claims = append(claims, r.claim(t, key, claim.RoleImplementer, supervise.StateSuspended))
	}
	seedWorkflowTree(t, r.cfg.PostgresDSN, r.project, startedAgainIssue(r.cfg, key, key, stands), claims...)
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPullRequest(ctx, tx, openPullRequest(issue)); err != nil {
			return err
		}
		if !gateClosed {
			return nil
		}
		approved := 1
		r.approvals.approve("spec-"+key, approved, 2)
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: "spec-" + key,
			LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		return r.records.RaiseTold(ctx, tx, key, record.AudienceHolder, "", raisedTo(map[record.DesignStep]int{record.DesignStepSpec: approved}), time.Now().UTC())
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", key, err)
	}
	return r.track(issue)
}

// seedUnderSecondRoot records, before the boot, one case's issue in merging as a member of a tree
// whose root is another issue. The member carries what seed gives an issue: its released merger,
// bound to the root's lifecycle, and the open pull request seed records. lingering records the
// root closed and lingering already (closedAndLingering); otherwise the root stands open in merging
// until a case closes it (closeTree).
func (r *dequeueRig) seedUnderSecondRoot(t *testing.T, lingering bool) dequeueIssue {
	t.Helper()
	index := len(r.issues) + 1
	key := r.cfg.Project + "-" + strconv.Itoa(index)
	rootKey := r.cfg.Project + "-" + strconv.Itoa(100+index)
	issue := dequeueIssue{key: key, number: 300 + index, head: dequeueHead(300 + index)}
	merger := r.claim(t, key, claim.RoleMerger, supervise.StateSuspended)
	merger.Tree = rootKey
	issue.merger = merger.Token
	issue.topic = notify.RoleTopicPrefix + string(issue.merger)

	root := startedAgainIssue(r.cfg, rootKey, rootKey, phase.Merging)
	if lingering {
		root = closedAndLingering(root)
	}
	seedWorkflowTree(t, r.cfg.PostgresDSN, r.project, root, merger)
	putOutboxIssue(t, r.pool, r.records, startedAgainIssue(r.cfg, key, rootKey, phase.Merging))
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(context.Background(), tx, openPullRequest(issue))
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", key, err)
	}
	return r.track(issue)
}

// closedAndLingering is root as its close leaves a tree that lingers: done, its linger deadline an
// hour away, and every member left where it stood (record.TreeLingers).
func closedAndLingering(root record.Issue) record.Issue {
	until := time.Now().Add(time.Hour)
	root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, "done", "done", &until
	return root
}

// closeTree records the root of issue's tree closed and lingering (closedAndLingering). A case
// calls it after the boot, on an issue seedUnderSecondRoot gave a root that stands open.
func (r *dequeueRig) closeTree(t *testing.T, issue dequeueIssue) {
	t.Helper()
	member := readIssue(t, r.pool, issue.key)
	if member == nil || member.Tree == issue.key {
		t.Fatalf("the record holds %+v for %s, want a member of another root", member, issue.key)
	}
	root := readIssue(t, r.pool, member.Tree)
	if root == nil {
		t.Fatalf("the record holds no root %s for %s", member.Tree, issue.key)
	}
	putOutboxIssue(t, r.pool, r.records, closedAndLingering(*root))
}

// openPullRequest is issue's pull request open at the issue's head on main, as GitHub last read
// it mergeable and clean, so the boot's start read applies nothing.
func openPullRequest(issue dequeueIssue) record.PullRequest {
	return record.PullRequest{State: record.PullRequestOpen, Issue: issue.key, Repo: startedAgainRepo,
		Number: issue.number, Branch: claim.IssueBranch(issue.key), Base: "main", HeadSHA: issue.head, Failing: []string{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
}

// track makes issue one of the cases: GitHub serves its pull request open, the listener answers
// that no session holds its merger's topic, and the boot waits for its start read.
func (r *dequeueRig) track(issue dequeueIssue) dequeueIssue {
	r.github.serve(issue)
	r.listener.unheld(issue.topic)
	r.issues = append(r.issues, issue)
	return issue
}

// oweNews records issue's design gate open at version 2 of its spec over the version 1 its
// merger's phase took (design_news_told), with no change set of that pair recorded: the merger is
// owed news of version 2 that no start can carry yet (the outbox's mergerNewsUnrecorded), as it is
// between a person's approval and the reconcile's read of what changed.
func (r *dequeueRig) oweNews(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(_ context.Context, tx pgx.Tx) error {
		ctx := context.Background()
		approved := 2
		r.approvals.approve("spec-"+issue.key, approved, 2)
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: issue.key, Step: record.DesignStepSpec, ArtifactID: "spec-" + issue.key,
			LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		return r.records.RaiseTold(ctx, tx, issue.key, record.AudienceHolder, "", raisedTo(map[record.DesignStep]int{record.DesignStepSpec: 1}), time.Now().UTC())
	}); err != nil {
		t.Fatalf("record the news %s's merger is owed: %v", issue.key, err)
	}
}

// recordChanges records what changed in issue's spec from version 1 to version 2, as the
// reconcile records a change set it read from Dispatch (the outbox's designChanges).
func (r *dequeueRig) recordChanges(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutDesignChanges(context.Background(), tx, record.DesignChanges{
			VersionPair: record.VersionPair{ArtifactID: "spec-" + issue.key, From: 1, To: 2}, State: record.DesignChangesRead,
			Sections: []record.SectionChange{{Heading: "Scope", Change: "changed"}}, ReadAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("record what changed in the spec of %s: %v", issue.key, err)
	}
}

// closePullRequest records issue's pull request closed at its head, as the record holds it once
// GitHub's closed is applied (recordPullRequest).
func (r *dequeueRig) closePullRequest(t *testing.T, issue dequeueIssue) {
	t.Helper()
	r.recordPullRequest(t, issue, func(pr *record.PullRequest) { pr.State = record.PullRequestClosed })
}

// recordPullRequest writes the record of issue's pull request as change leaves it. A case calls it
// after the boot, since the boot waits for its start read of every issue whose pull request the
// record shows open.
func (r *dequeueRig) recordPullRequest(t *testing.T, issue dequeueIssue, change func(*record.PullRequest)) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := r.records.PullRequestOnBranch(ctx, tx, issue.key, claim.IssueBranch(issue.key))
		if err != nil {
			return err
		}
		if pr == nil {
			return fmt.Errorf("the record holds no pull request for %s", issue.key)
		}
		change(pr)
		return r.records.PutPullRequest(ctx, tx, *pr)
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", issue.key, err)
	}
}

// leaveWorkflow records issue at backlog, a Dispatch status that takes it out of the workflow
// (record.OutOfWorkflow), with its phase left where it stands. A case calls it after the boot, as
// it calls recordPullRequest.
func (r *dequeueRig) leaveWorkflow(t *testing.T, issue dequeueIssue) {
	t.Helper()
	recorded := readIssue(t, r.pool, issue.key)
	if recorded == nil {
		t.Fatalf("the record holds no issue %s", issue.key)
	}
	recorded.Status, recorded.DispatchStatus = "backlog", "backlog"
	putOutboxIssue(t, r.pool, r.records, *recorded)
}

// claim is role's claim on key standing in state, which for a suspended claim is the idle
// release's: suspended by `released`, with the session it ran in kept.
func (r *dequeueRig) claim(t *testing.T, key string, role claim.Role, state supervise.ClaimState) supervise.Claim {
	t.Helper()
	token, err := claim.NewToken(r.project, key, role)
	if err != nil {
		t.Fatal(err)
	}
	held := supervise.Claim{Token: token, Project: r.project, Tree: key, Issue: key, Role: role, Generation: 1, ServingGeneration: 1,
		State: state, Session: "ses_" + string(role) + "_" + key, SessionFile: filepath.Join(r.cfg.StateDir, key+"-"+string(role)+".jsonl")}
	if state == supervise.StateSuspended {
		held.SuspendedBy = supervise.SuspendedByReleased
	}
	return held
}

// dequeueHead is the commit a pull request of this test stands at, by its number.
func dequeueHead(number int) string {
	return fmt.Sprintf("%040x", 0xc0ffee0000+number)
}

// boot runs the daemon over the seeded record until the test ends, and returns once it answers
// /healthz and its start read (readIssuesAtStart) has read every issue's pull request, which is
// the moment the cases' counts of GitHub's reads start from. A failed test prints the end of the
// daemon's log, which is where a row that never finished says why.
func (r *dequeueRig) boot(t *testing.T) {
	t.Helper()
	r.d = startDaemonLogging(t, r.cfg, r.o, slog.New(slog.NewJSONHandler(r.logs, nil)))
	t.Cleanup(func() {
		if t.Failed() {
			log := r.logs.String()
			t.Logf("the end of the daemon's log:\n%s", log[max(0, len(log)-idleRigLogTailBytes):])
		}
	})
	r.await(t, "the start read of every issue's pull request (readIssuesAtStart)", func() bool {
		for _, issue := range r.issues {
			if !r.github.startRead(issue.number) {
				return false
			}
		}
		return true
	})
}

// await waits for condition within dequeueWait, or what is left of the test binary's own deadline
// less a second, asking it every dequeuePoll.
func (r *dequeueRig) await(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Bounded(t, dequeueWait, time.Second), dequeuePoll, what, condition)
}

// publish publishes GitHub's `dequeued` of issue's pull request at head, as Envoy's listener
// relays it with no reason, and returns how many times GitHub had been asked for that pull request
// before it, the mark the case's count of reads starts from.
func (r *dequeueRig) publish(t *testing.T, issue dequeueIssue, head string) int {
	t.Helper()
	return r.publishAs(t, r.cfg.Project+"-dequeued-"+issue.key, issue, head, nil)
}

// publishReason is publish with GitHub's reason for the removal, as the listener relays it.
func (r *dequeueRig) publishReason(t *testing.T, issue dequeueIssue, head, reason string) int {
	t.Helper()
	return r.publishAs(t, r.cfg.Project+"-dequeued-"+issue.key, issue, head, map[string]string{"reason": reason})
}

// publishMerged publishes GitHub's `closed` of issue's pull request, merged at the issue's head
// into mergeCommit, as Envoy's listener relays it.
func (r *dequeueRig) publishMerged(t *testing.T, issue dequeueIssue, mergeCommit string) {
	t.Helper()
	r.publishAs(t, r.cfg.Project+"-merged-"+issue.key, issue, issue.head, mergedKeys("closed", mergeCommit))
}

// publishMergeRemoval is publishReason with the reason `MERGE` for a removal that reports the
// merge, at the issue's head into mergeCommit, as GitHub sends it once it has recorded the merge.
func (r *dequeueRig) publishMergeRemoval(t *testing.T, issue dequeueIssue, mergeCommit string) int {
	t.Helper()
	change := mergedKeys("dequeued", mergeCommit)
	change["reason"] = intake.DequeuedByMerge
	return r.publishAs(t, r.cfg.Project+"-dequeued-"+issue.key, issue, issue.head, change)
}

// mergedKeys are the keys the listener writes for a pull_request action that reports the pull
// request merged into mergeCommit, now.
func mergedKeys(action, mergeCommit string) map[string]string {
	return map[string]string{"action": action, "merged": "true", "merge_commit_sha": mergeCommit,
		"merged_by": "github-merge-queue[bot]", "merged_at": time.Now().UTC().Format(time.RFC3339)}
}

// pullRequest is the record of issue's pull request.
func (r *dequeueRig) pullRequest(t *testing.T, issue dequeueIssue) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequestByNumber(ctx, tx, startedAgainRepo, issue.number)
		return err
	}); err != nil || pr == nil {
		t.Fatalf("read the pull request of %s: %v (found %t)", issue.key, err, pr != nil)
	}
	return *pr
}

// processed is whether the daemon has applied the GitHub event published under eventID.
func (r *dequeueRig) processed(t *testing.T, eventID string) bool {
	t.Helper()
	var applied bool
	if err := r.pool.QueryRow(context.Background(),
		`select exists(select 1 from processed_events where source = 'github' and event_id = $1)`, eventID).Scan(&applied); err != nil {
		t.Fatalf("read whether the event %s was applied: %v", eventID, err)
	}
	return applied
}

// publishAs is publish under eventID, so a second removal of one pull request is an event of its
// own rather than the first one delivered again, with change's keys set over the removal's.
func (r *dequeueRig) publishAs(t *testing.T, eventID string, issue dequeueIssue, head string, change map[string]string) int {
	t.Helper()
	reads := r.github.reads(issue.number)
	fields := map[string]string{
		"kind": "pr", "action": "dequeued", "repo": startedAgainRepo, "number": strconv.Itoa(issue.number),
		"title": "the issue the merge queue let go", "author": "legion-implement[bot]",
		"url":      fmt.Sprintf("https://github.com/%s/pull/%d", startedAgainRepo, issue.number),
		"head_sha": head, "before": "", "sender": "github-merge-queue[bot]", "head_ref": claim.IssueBranch(issue.key),
		"head_repo": startedAgainRepo, "base_ref": "main", "merged": "false", "merge_commit_sha": "", "merged_by": "",
		"updated_at": time.Now().UTC().Format(time.RFC3339), "body": "Dispatch: " + issue.key,
	}
	maps.Copy(fields, change)
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the %s payload: %v", fields["action"], err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d", strings.ReplaceAll(startedAgainRepo, "/", "."), issue.number)
	publishDaemonGrantEnvelope(t, r.js, subject, "github", eventID, string(payload))
	return reads
}

// dropped publishes the removal of issue's pull request at head and holds that the workflow drops
// it, its line naming why (the phase or the head, as why), with nothing read, owed, published or
// woken.
func (r *dequeueRig) dropped(t *testing.T, issue dequeueIssue, head, why string) {
	t.Helper()
	reads := r.publish(t, issue, head)
	r.await(t, "the workflow's drop of the removal", func() bool {
		return len(r.logged(t, dequeueReadDropped, issue.key)) == 1
	})
	if line := r.logged(t, dequeueReadDropped, issue.key)[0]; !strings.Contains(fmt.Sprint(line["why"]), why) {
		t.Fatalf("the drop says %v, want it to name %s", line["why"], why)
	}
	if queued := r.logged(t, dequeueReadQueued, issue.key); len(queued) != 0 {
		t.Fatalf("the workflow queued the read %v, want none", queued)
	}
	r.readsWere(t, issue, reads, 0)
	r.nothingOwed(t, issue)
	r.nothingPublished(t, issue)
	r.nobodyWoken(t, issue)
}

// queuedBeforeItLeft holds that a read the workflow queued while issue merged at its head reads
// nothing from GitHub, owes the merger nothing and wakes nobody once leave, run after the read is
// queued and before it runs, has taken the issue out of merging; the read row's line names why.
// The read waits behind an earlier one, since the issue's role-message lane runs one row at a
// time: GitHub holds the read of a first removal of the pull request unanswered while a second
// removal, an event of its own, queues its read and leave runs, and then answers it open. That
// first read is the one read GitHub counts.
func (r *dequeueRig) queuedBeforeItLeft(t *testing.T, issue dequeueIssue, leave func(*testing.T, dequeueIssue), why string) {
	t.Helper()
	release := r.github.holdRead(issue.number)
	t.Cleanup(release)
	reads := r.publish(t, issue, issue.head)
	r.await(t, "GitHub holding the read of the first removal", func() bool {
		return r.github.heldReads(issue.number) == 1
	})
	r.publishAs(t, r.cfg.Project+"-dequeued-again-"+issue.key, issue, issue.head, nil)
	r.await(t, "the second removal's read queued behind the held one", func() bool {
		return outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeQueueRead) == 2
	})
	leave(t, issue)
	release()
	r.await(t, "both reads' rows to finish", func() bool {
		return outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeQueueRead) == 0
	})
	r.readsWere(t, issue, reads, 1)
	if ended := r.logged(t, dequeueReadFinished, issue.key); len(ended) != 1 || !strings.Contains(fmt.Sprint(ended[0]["why"]), why) {
		t.Fatalf("the read row's lines %q = %v, want one naming %s", dequeueReadFinished, ended, why)
	}
	r.nothingOwed(t, issue)
	r.nothingPublished(t, issue)
	r.nobodyWoken(t, issue)
}

// nobodyWoken holds that the record keeps no resume of issue and the runtime was never asked to
// resume its merger.
func (r *dequeueRig) nobodyWoken(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if resumed, resumes := podResumes(t, r.pool, issue.key), len(resumesOf(r.rt, issue.merger)); resumed != 0 || resumes != 0 {
		t.Fatalf("%d resumes are recorded for %s and the runtime resumed its merger %d times, want neither", resumed, issue.key, resumes)
	}
}

// retryHeld is the architect's retry of issue's held merging phase (intake.RetryOrEscalate),
// applied through the engine as the API's route applies it, once the boot's replay of the
// merger's stored failure (replayTerminal, workflow's claimFailed) has held the phase. The retry
// puts the issue back in merging and writes the start that relaunches the failed merger, which
// the issue's closed design gate holds, so the merger's claim stays failed.
func (r *dequeueRig) retryHeld(t *testing.T, issue dequeueIssue) {
	t.Helper()
	r.await(t, "the boot's replay of the merger's failure to hold the phase", func() bool {
		return r.phase(t, issue.key) == phase.Held
	})
	applyFact(t, r.pool, "api", "retry:"+issue.key, intake.RetryOrEscalate{Issue: issue.key, Decision: intake.RetryDecision}, r.engine)
	if stands := r.phase(t, issue.key); stands != phase.Merging {
		t.Fatalf("%s stands in %s after the retry of its held phase, want %s", issue.key, stands, phase.Merging)
	}
}

// readsWere holds that GitHub was asked for issue's pull request want times since the mark the
// publish returned, and that the read executor wrote one line for each of those reads: a read the
// executor did not make, such as a per-issue read, would part the two.
func (r *dequeueRig) readsWere(t *testing.T, issue dequeueIssue, mark, want int) {
	t.Helper()
	read := r.github.reads(issue.number) - mark
	lines := len(r.logged(t, dequeueReadLine, issue.key))
	if read != want || lines != want {
		t.Fatalf("GitHub was read %d times for %s's pull request and the read executor logged %d reads, want %d of each",
			read, issue.key, lines, want)
	}
}

// nothingOwed holds that the workflow wrote issue's merger no message: no line of the row's write,
// and no row of it written (outboxWrites), whether the row would still wait in the outbox or would
// have run already, as a row whose issue has left merging runs, and is deleted, within milliseconds.
func (r *dequeueRig) nothingOwed(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if owed := r.logged(t, dequeueMessageOwed, issue.key); len(owed) != 0 {
		t.Fatalf("the workflow owed %s's merger a message %v, want none", issue.key, owed)
	}
	if written := outboxWrites(t, r.pool, issue.key, record.OutboxKindMergeQueueRemoval); written != 0 {
		t.Fatalf("%d merge-queue removal rows of %s were written, want none", written, issue.key)
	}
}

// nothingPublished holds that nothing reached issue's merger's topic: no publish delivered, and
// none refused.
func (r *dequeueRig) nothingPublished(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if delivered, refused := r.listener.accepted(issue.topic), r.listener.refused(issue.topic); len(delivered) != 0 || refused != 0 {
		t.Fatalf("the merger's topic was delivered %v and refused %d publishes, want nothing published to it", delivered, refused)
	}
}

// removalRow reads the one original row before a take or fallback can delete it.
func (r *dequeueRig) removalRow(t *testing.T, issue dequeueIssue) int64 {
	t.Helper()
	var id int64
	r.await(t, "the original removal row", func() bool {
		if err := r.pool.QueryRow(t.Context(), `select coalesce(min(id), 0) from outbox where issue = $1 and kind = $2`,
			issue.key, string(record.OutboxKindMergeQueueRemoval)).Scan(&id); err != nil {
			t.Fatalf("read the removal row of %s: %v", issue.key, err)
		}
		return id != 0
	})
	return id
}

func (r *dequeueRig) removalSent(t *testing.T, row int64) time.Time {
	t.Helper()
	var sent int64
	if err := r.pool.QueryRow(t.Context(), `select (n->>'Sent')::bigint
		from core_obligation_tables, lateral jsonb_array_elements(state->'state'->'Notices') as n
		where core = 'notice' and project = $1 and n->>'ID' = $2`, r.cfg.Project, record.NoticeID(row)).Scan(&sent); err != nil {
		t.Fatalf("read the original send time of removal %d: %v", row, err)
	}
	return time.UnixMilli(sent)
}

// takeRemoval answers as the test's listener, after its named session can take the stored copy.
// Sending through JetStream exercises the daemon's live report consumer, not a direct core step.
func (r *dequeueRig) takeRemoval(t *testing.T, issue dequeueIssue, session string, unread bool) {
	t.Helper()
	row := r.removalRow(t, issue)
	wantKey := rowKey(t, r.pool, row)
	if session == "" {
		t.Fatalf("%s has no registered merger session to take the notice", issue.key)
	}
	r.listener.notices.holds(string(issue.merger), session)
	r.listener.holds(issue.topic)
	r.await(t, "the daemon to record the stored answer for the woken merger's session", func() bool {
		var storedTo string
		if err := r.pool.QueryRow(t.Context(), `select coalesce(
			(select state->'attempts'->($2::text)->>'stored_to' from core_obligation_tables where core = 'notice' and project = $1), '')`,
			r.cfg.Project, record.NoticeID(row)).Scan(&storedTo); err != nil {
			t.Fatalf("read the session of stored removal %d: %v", row, err)
		}
		return storedTo == session
	})
	published := r.told(t, issue, unread)
	if rows := outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeQueueRemoval); rows != 1 {
		t.Fatalf("%s has %d removal rows after the 200, want the original row pending a take", issue.key, rows)
	}
	if published.DedupeKey != wantKey {
		t.Fatalf("%s was published under %q, want the original row's key %q", issue.key, published.DedupeKey, wantKey)
	}
	subject := "notifications.legion." + r.cfg.Project + ".reports"
	receipt := "envoy.receipt." + string(issue.merger) + ".envoy.role.forward." + published.DedupeKey + ":notifications.agent." + session
	eventHash := sha256.Sum256([]byte(receipt))
	eventID := fmt.Sprintf("%x", eventHash[:16])
	at := time.Now().UTC()
	text := "Session " + session + " took your message to role " + string(issue.merger) + "."
	data, err := json.Marshal(map[string]any{
		"source": "envoy", "topic": subject, "event_id": eventID, "source_event_id": published.DedupeKey,
		"dedupe_key": receipt, "source_dedupe_key": published.DedupeKey, "issued_at": at.UnixMilli(),
		"payload_summary": text, "payload": text, "trace_id": eventID,
	})
	if err != nil {
		t.Fatalf("encode the receipt of %s's removal: %v", issue.key, err)
	}
	if _, err := r.js.Publish(testwait.Context(t), subject, data, jetstream.WithMsgID(receipt)); err != nil {
		t.Fatalf("publish the receipt of %s's removal: %v", issue.key, err)
	}
	r.await(t, "the original removal row to finish after the merger's take", func() bool {
		return outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
	})
	var applied bool
	if err := r.pool.QueryRow(t.Context(), `select exists(select 1 from processed_events where source = 'envoy' and event_id = $1)`,
		eventID).Scan(&applied); err != nil || !applied {
		t.Fatalf("the daemon finished removal %d without applying its take %s: %v", row, eventID, err)
	}
	if delivered := r.logged(t, dequeueDelivered, issue.key); len(delivered) != 1 {
		t.Fatalf("the removal logged %v, want one delivery to the merger after its take", delivered)
	}
	r.told(t, issue, unread)
}

func (r *dequeueRig) requireRemovalFallback(t *testing.T, issue dequeueIssue, row int64) {
	t.Helper()
	text := record.MergeQueueRemoval{Number: issue.number, Head: issue.head}.Message(issue.key, startedAgainRepo)
	if posts := r.board.postsOn(issue.key); len(posts) != 1 || !strings.Contains(posts[0], text) ||
		!strings.Contains(posts[0], record.MessageMarker(row)) {
		t.Fatalf("Dispatch messages on %s = %q, want one with the removal's original text and row marker", issue.key, posts)
	}
	_, alerts := r.alerts.state()
	key := fmt.Sprintf("legion/LEGION/outbox/%d", row)
	alerts = slices.DeleteFunc(alerts, func(a map[string]string) bool {
		return a["key"] != key && !strings.HasPrefix(a["key"], key+"/")
	})
	if len(alerts) != 1 || !strings.Contains(alerts[0]["instructions"], text) {
		t.Fatalf("alerts of removal %d = %v, want one with the removal's original text", row, alerts)
	}
	date, _ := strings.CutPrefix(alerts[0]["key"], key+"/")
	created, err := strconv.ParseInt(date, 10, 64)
	if err != nil || created <= 0 || strconv.FormatInt(created, 10) != date ||
		alerts[0]["once_id"] != alerts[0]["key"] {
		t.Fatalf("alert of removal %d has key %q and once_id %q, want the same dated key in both", row, alerts[0]["key"], alerts[0]["once_id"])
	}
	for _, publish := range r.listener.accepted(notify.RoleTopicPrefix + string(claim.ControllerToken(r.project))) {
		if strings.Contains(publish.Message, text) {
			t.Fatalf("the controller received %q, want no copy of the removal notice", publish.Message)
		}
	}
}

// told holds that issue's merger was delivered one message, the one record.MergeQueueRemoval
// builds for the pull request at the issue's head, with unread saying no read of GitHub succeeded.
func (r *dequeueRig) told(t *testing.T, issue dequeueIssue, unread bool) listenerPublish {
	t.Helper()
	delivered := r.listener.accepted(issue.topic)
	want := record.MergeQueueRemoval{Number: issue.number, Head: issue.head, Unread: unread}.Message(issue.key, startedAgainRepo)
	if len(delivered) != 1 || delivered[0].Message != want {
		t.Fatalf("the merger's topic was delivered %v, want exactly one message, %q", delivered, want)
	}
	return delivered[0]
}

// wokenOnce holds that issue's released merger was resumed through one wake: one delivery wake of
// the merger recorded, no other resume of the issue, and one resume the runtime was asked for.
func (r *dequeueRig) wokenOnce(t *testing.T, issue dequeueIssue) {
	t.Helper()
	wakes, resumed, resumes := r.wakes(t, issue.key), podResumes(t, r.pool, issue.key), len(resumesOf(r.rt, issue.merger))
	if wakes != 1 || resumed != 1 || resumes != 1 {
		t.Fatalf("%s holds %d delivery wakes of its merger among %d resumes, and the runtime resumed the merger %d times; want one of each",
			issue.key, wakes, resumed, resumes)
	}
}

// logged is every line of the daemon's log about issue whose message starts with msg.
func (r *dequeueRig) logged(t *testing.T, msg, issue string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, r.logs.String(), msg), func(entry map[string]any) bool {
		return entry["issue"] != issue
	})
}

// attempts is how many tries the outbox has made of issue's row of kind, 0 for none.
func (r *dequeueRig) attempts(t *testing.T, issue string, kind record.OutboxKind) int {
	t.Helper()
	var attempts int
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(attempts), 0) from outbox where issue = $1 and kind = $2`,
		issue, string(kind)).Scan(&attempts); err != nil {
		t.Fatalf("read the tries of %s's %s row: %v", issue, kind, err)
	}
	return attempts
}

// lastError is what issue's row of kind last waited on or failed with.
func (r *dequeueRig) lastError(t *testing.T, issue string, kind record.OutboxKind) string {
	t.Helper()
	var last string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(last_error), '') from outbox where issue = $1 and kind = $2`,
		issue, string(kind)).Scan(&last); err != nil {
		t.Fatalf("read the last error of %s's %s row: %v", issue, kind, err)
	}
	return last
}

// wakes is how many delivery wakes of its merger the record keeps for issue: the resume
// wakeForDelivery takes (pods.WakeDelivery).
func (r *dequeueRig) wakes(t *testing.T, issue string) int {
	t.Helper()
	var wakes int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from pod_resumes where issue = $1 and role = $2 and kind = $3`,
		issue, string(claim.RoleMerger), pods.WakeDelivery).Scan(&wakes); err != nil {
		t.Fatalf("read the delivery wakes of %s: %v", issue, err)
	}
	return wakes
}

// podResumes is how many resumes of any role, of any kind, the record in pool keeps for issue.
func podResumes(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var resumes int
	if err := pool.QueryRow(context.Background(), `select count(*) from pod_resumes where issue = $1`, issue).Scan(&resumes); err != nil {
		t.Fatalf("read the resumes of %s: %v", issue, err)
	}
	return resumes
}

// slots is issue's rows of the slots table, each its index and when it was admitted.
func (r *dequeueRig) slots(t *testing.T, issue string) []string {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `select index, admitted_at from slots where issue = $1 order by index`, issue)
	if err != nil {
		t.Fatalf("read the slots of %s: %v", issue, err)
	}
	defer rows.Close()
	var slots []string
	for rows.Next() {
		var index int
		var admitted time.Time
		if err := rows.Scan(&index, &admitted); err != nil {
			t.Fatalf("read the slots of %s: %v", issue, err)
		}
		slots = append(slots, fmt.Sprintf("%d at %s", index, admitted.UTC().Format(time.RFC3339Nano)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the slots of %s: %v", issue, err)
	}
	return slots
}

// phase is the phase the record holds issue in.
func (r *dequeueRig) phase(t *testing.T, key string) phase.Phase {
	t.Helper()
	issue := readIssue(t, r.pool, key)
	if issue == nil {
		t.Fatalf("read the phase of %s: the record does not hold it", key)
	}
	return issue.Phase
}
