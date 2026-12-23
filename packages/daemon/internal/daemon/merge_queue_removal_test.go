package daemon

import (
	"context"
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

const (
	dequeueReadLine     = "outbox merge-queue read:"
	dequeueReadFinished = "outbox merge-queue read finished: the issue left merging at that head"
	dequeueReadQueued   = "workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once"
	dequeueByMerge      = "workflow: a pull request in merging left the merge queue by its merge; nothing is read, and its closed applies the merge"
	dequeueMergeTaken   = "workflow: a pull request in merging left the merge queue by its merge, which the event reports; the merge is applied, and nothing is read"
	dequeueReadDropped  = "workflow: a pull request left the merge queue where its issue does not merge at that head; nothing is read"
	dequeueMessageOwed  = "workflow: the merger is owed word that its pull request left the merge queue"
	dequeueLeftMerging  = "outbox merge-queue removal finished undelivered: the issue left merging at that head"
	dequeueMergerEnded  = "outbox merge-queue removal finished undelivered: the merger's claim has failed or retired"
	dequeueDelivered    = "outbox merge-queue removal delivered to the merger"
)

const (
	dequeueWait = 30 * time.Second
	dequeuePoll = 50 * time.Millisecond
)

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
// Envoy's listener is dequeueListener, which answers that no live session holds a merger's topic
// (the 404 notify reads as ErrNoHolder), and counts each such refusal, until the test says the
// woken session holds it. The project sets `production_check: off` (workflowConfig's project names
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
//     resumed once; the listener refuses the woken merger's topic at the row's second try, and
//     the session takes the topic only after it; and the session is then told once, with the
//     message record.MergeQueueRemoval builds for that removal. A row that ended on that refusal, as
//     a hook prompt's does, would leave the merger it woke untold. The removal moves no
//     phase and writes no slot.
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
//  6. The issue leaves merging while the message waits for the woken session, by the merger's own
//     backward move as the API applies it, which records no handoff and applies no push: the row
//     ends with nothing delivered, and its line names why, since the merger would read of a phase
//     it no longer works.
//  7. A retired merger will not hold its role again, so a row that waited for it would wait for
//     ever: the row ends undelivered, with nothing published.
//  8. So will a failed merger not, and the row ends the same way. The failure holds the issue's
//     phase (workflow's claimFailed, which the boot replays for the claim stored failed), so a
//     failed merger stands with its issue in merging only once the architect's retry of that
//     phase has put the issue back, and only while the start the retry writes, which relaunches
//     the claim, waits. The test applies that retry as the API applies it, and the issue's closed
//     design gate holds the start (the outbox's mergerWaitsForTheDesignGate), so the claim is
//     still failed when the row reads it.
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
	checkRemovalLog := func(t *testing.T, issue dequeueIssue, msg, reason string, merging bool, reads float64) {
		t.Helper()
		lines := rig.logged(t, msg, issue.key)
		if len(lines) != 1 || lines[0]["reason"] != reason || lines[0]["merging_at_head"] != merging ||
			lines[0]["merge_queue_reads"] != reads {
			t.Fatalf("%s: removal lines %v, want one with reason %q, merging_at_head %t and merge_queue_reads %g",
				issue.key, lines, reason, merging, reads)
		}
	}

	t.Run("a released merger is woken and told once its session holds the role", func(t *testing.T) {
		issue := woken
		slots := rig.slots(t, issue.key)
		reads := rig.publishReason(t, issue, issue.head, "CI_FAILURE")
		rig.registerWoken(t, issue)
		rig.await(t, "the listener's refusal of the merger's topic at the message's second try", func() bool {
			return rig.listener.refused(issue.topic) >= 1
		})
		rig.wokenOnce(t, issue)
		rig.listener.holds(issue.topic)
		rig.await(t, "the message's row to finish once the woken session holds the merger's role", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.told(t, issue, false)
		rig.readsWere(t, issue, reads, 1)
		checkRemovalLog(t, issue, dequeueReadQueued, "CI_FAILURE", true, 1)
		rig.wokenOnce(t, issue)
		if stands := rig.phase(t, issue.key); stands != phase.Merging {
			t.Fatalf("%s stands in %s after the removal, want %s: the merger decides what a removal means, and the daemon moves no phase for it",
				issue.key, stands, phase.Merging)
		}
		if written := rig.slots(t, issue.key); slices.ContainsFunc(written, func(row string) bool { return !slices.Contains(slots, row) }) {
			t.Fatalf("the slots of %s are %v after the removal, were %v: the removal writes no slot", issue.key, written, slots)
		}
	})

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
		rig.registerWoken(t, issue)
		rig.listener.holds(issue.topic)
		rig.await(t, "the message's row to finish once the woken session holds the merger's role", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.told(t, issue, true)
		rig.readsWere(t, issue, reads, mergeStateLadderReads)
		rig.wokenOnce(t, issue)
	})

	t.Run("an issue that leaves merging while the message waits is not told", func(t *testing.T) {
		issue := leaves
		reads := rig.publish(t, issue, issue.head)
		rig.registerWoken(t, issue)
		rig.await(t, "the message to wait for the woken merger's session", func() bool {
			return rig.listener.refused(issue.topic) >= 1
		})
		applyFact(t, rig.pool, "api", "backward:"+issue.key, intake.BackwardMove{Issue: issue.key, Requester: claim.RoleMerger,
			To: phase.Implementing, Reason: "the head needs work the merge queue showed"}, rig.engine)
		rig.await(t, "the message's row to finish once the issue left merging", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		ended := rig.logged(t, dequeueLeftMerging, issue.key)
		if len(ended) != 1 || !strings.Contains(fmt.Sprint(ended[0]["why"]), string(phase.Implementing)) {
			t.Fatalf("the row's lines %q = %v, want one naming the move to %s", dequeueLeftMerging, ended, phase.Implementing)
		}
		if delivered := rig.listener.accepted(issue.topic); len(delivered) != 0 {
			t.Fatalf("the merger's topic was delivered %v, want nothing: the issue left merging before its merger held the role", delivered)
		}
		if lines := rig.logged(t, dequeueDelivered, issue.key); len(lines) != 0 {
			t.Fatalf("the row logged %v, want no delivery", lines)
		}
		rig.readsWere(t, issue, reads, 1)
	})

	for _, tc := range []struct {
		name  string
		issue dequeueIssue
		state supervise.ClaimState
	}{
		{name: "a retired merger is not told", issue: retired, state: supervise.StateRetired},
		{name: "a failed merger is not told", issue: failed, state: supervise.StateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := tc.issue
			reads := rig.publish(t, issue, issue.head)
			rig.await(t, "the message's row to end on the merger's claim", func() bool {
				return len(rig.logged(t, dequeueMergerEnded, issue.key)) == 1 &&
					outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
			})
			if ended := rig.logged(t, dequeueMergerEnded, issue.key)[0]; ended["state"] != string(tc.state) {
				t.Fatalf("the row ended on a merger whose claim is %v, want %s", ended["state"], tc.state)
			}
			rig.nothingPublished(t, issue)
			if resumed := podResumes(t, rig.pool, issue.key); resumed != 0 {
				t.Fatalf("%d resumes are recorded for %s, want none: a %s claim is not woken", resumed, issue.key, tc.state)
			}
			rig.readsWere(t, issue, reads, 1)
		})
	}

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
		rig.registerWoken(t, issue)
		rig.listener.holds(issue.topic)
		rig.await(t, "the message's row to finish once the woken session holds the merger's role", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.told(t, issue, false)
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
		rig.registerWoken(t, issue)
		rig.listener.holds(issue.topic)
		rig.await(t, "the message's row to finish once the woken session holds the merger's role", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.told(t, issue, false)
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
		checkRemovalLog(t, issue, dequeueByMerge, "MERGE", true, 0)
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
		checkRemovalLog(t, issue, dequeueMergeTaken, "MERGE", true, 0)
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
		checkRemovalLog(t, issue, dequeueReadDropped, "MERGE", false, 0)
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
}

type dequeueRig struct {
	approvals *shownApprovals
	cfg       config.Config
	o         overrides
	project   string
	pool      *store.Pool
	records   *record.Postgres
	js        jetstream.JetStream
	github    *dequeueGitHub
	listener  *dequeueListener
	rt        *fake.Runtime
	logs      *syncBuffer
	engine    *workflow.Engine
	issues    []dequeueIssue
	d         *daemon
}

func (r *dequeueRig) registerWoken(t *testing.T, issue dequeueIssue) {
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
}

type dequeueIssue struct {
	key    string
	number int
	head   string
	merger claim.Token
	topic  string
}

func newDequeueRig(t *testing.T) *dequeueRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	recordOutboxWrites(t, pool)
	natsURL := workflowNATS(t)
	approvals := &shownApprovals{}
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string { return startedAgainDispatchShowing(t, project, approvals) })
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.AdmissionCap = 20
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	rig := &dequeueRig{approvals: approvals, cfg: cfg, project: project, pool: pool, records: record.NewStore(), js: workflowJetStream(t, natsURL),
		github: newDequeueGitHub(t), rt: fake.NewRuntime(), logs: &syncBuffer{}, engine: startedAgainEngine(cfg)}
	rig.listener = newDequeueListener(t, &rig.cfg)
	rig.rt.InPod = true
	rig.o = fakeRuntime(rig.rt, &built{})
	rig.o.workflowTokens = &workflowTokenRecorder{}
	rig.o.githubAPI = rig.github.url
	rig.o.mergeStateRetry = dequeueRetry
	rig.o.entrySweep = time.Hour
	return rig
}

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

func closedAndLingering(root record.Issue) record.Issue {
	until := time.Now().Add(time.Hour)
	root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, "done", "done", &until
	return root
}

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

func openPullRequest(issue dequeueIssue) record.PullRequest {
	return record.PullRequest{State: record.PullRequestOpen, Issue: issue.key, Repo: startedAgainRepo,
		Number: issue.number, Branch: claim.IssueBranch(issue.key), Base: "main", HeadSHA: issue.head, Failing: []string{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
}

func (r *dequeueRig) track(issue dequeueIssue) dequeueIssue {
	r.github.serve(issue)
	r.listener.unheld(issue.topic)
	r.issues = append(r.issues, issue)
	return issue
}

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

func (r *dequeueRig) closePullRequest(t *testing.T, issue dequeueIssue) {
	t.Helper()
	r.recordPullRequest(t, issue, func(pr *record.PullRequest) { pr.State = record.PullRequestClosed })
}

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

func (r *dequeueRig) leaveWorkflow(t *testing.T, issue dequeueIssue) {
	t.Helper()
	recorded := readIssue(t, r.pool, issue.key)
	if recorded == nil {
		t.Fatalf("the record holds no issue %s", issue.key)
	}
	recorded.Status, recorded.DispatchStatus = "backlog", "backlog"
	putOutboxIssue(t, r.pool, r.records, *recorded)
}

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

func dequeueHead(number int) string {
	return fmt.Sprintf("%040x", 0xc0ffee0000+number)
}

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

func (r *dequeueRig) await(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Bounded(t, dequeueWait, time.Second), dequeuePoll, what, condition)
}

func (r *dequeueRig) publish(t *testing.T, issue dequeueIssue, head string) int {
	t.Helper()
	return r.publishAs(t, r.cfg.Project+"-dequeued-"+issue.key, issue, head, nil)
}

func (r *dequeueRig) publishReason(t *testing.T, issue dequeueIssue, head, reason string) int {
	t.Helper()
	return r.publishAs(t, r.cfg.Project+"-dequeued-"+issue.key, issue, head, map[string]string{"reason": reason})
}

func (r *dequeueRig) publishMerged(t *testing.T, issue dequeueIssue, mergeCommit string) {
	t.Helper()
	r.publishAs(t, r.cfg.Project+"-merged-"+issue.key, issue, issue.head, mergedKeys("closed", mergeCommit))
}

func (r *dequeueRig) publishMergeRemoval(t *testing.T, issue dequeueIssue, mergeCommit string) int {
	t.Helper()
	change := mergedKeys("dequeued", mergeCommit)
	change["reason"] = intake.DequeuedByMerge
	return r.publishAs(t, r.cfg.Project+"-dequeued-"+issue.key, issue, issue.head, change)
}

func mergedKeys(action, mergeCommit string) map[string]string {
	return map[string]string{"action": action, "merged": "true", "merge_commit_sha": mergeCommit,
		"merged_by": "github-merge-queue[bot]", "merged_at": time.Now().UTC().Format(time.RFC3339)}
}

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

func (r *dequeueRig) processed(t *testing.T, eventID string) bool {
	t.Helper()
	var applied bool
	if err := r.pool.QueryRow(context.Background(),
		`select exists(select 1 from processed_events where source = 'github' and event_id = $1)`, eventID).Scan(&applied); err != nil {
		t.Fatalf("read whether the event %s was applied: %v", eventID, err)
	}
	return applied
}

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

func (r *dequeueRig) nobodyWoken(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if resumed, resumes := podResumes(t, r.pool, issue.key), len(resumesOf(r.rt, issue.merger)); resumed != 0 || resumes != 0 {
		t.Fatalf("%d resumes are recorded for %s and the runtime resumed its merger %d times, want neither", resumed, issue.key, resumes)
	}
}

func (r *dequeueRig) readsWere(t *testing.T, issue dequeueIssue, mark, want int) {
	t.Helper()
	read := r.github.reads(issue.number) - mark
	lines := len(r.logged(t, dequeueReadLine, issue.key))
	if read != want || lines != want {
		t.Fatalf("GitHub was read %d times for %s's pull request and the read executor logged %d reads, want %d of each",
			read, issue.key, lines, want)
	}
}

func (r *dequeueRig) nothingOwed(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if owed := r.logged(t, dequeueMessageOwed, issue.key); len(owed) != 0 {
		t.Fatalf("the workflow owed %s's merger a message %v, want none", issue.key, owed)
	}
	if written := outboxWrites(t, r.pool, issue.key, record.OutboxKindMergeQueueRemoval); written != 0 {
		t.Fatalf("%d merge-queue removal rows of %s were written, want none", written, issue.key)
	}
}

func (r *dequeueRig) nothingPublished(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if delivered, refused := r.listener.accepted(issue.topic), r.listener.refused(issue.topic); len(delivered) != 0 || refused != 0 {
		t.Fatalf("the merger's topic was delivered %v and refused %d publishes, want nothing published to it", delivered, refused)
	}
}

func (r *dequeueRig) told(t *testing.T, issue dequeueIssue, unread bool) {
	t.Helper()
	delivered := r.listener.accepted(issue.topic)
	want := record.MergeQueueRemoval{Number: issue.number, Head: issue.head, Unread: unread}.Message(issue.key, startedAgainRepo)
	if len(delivered) != 1 || delivered[0].Message != want {
		t.Fatalf("the merger's topic was delivered %v, want exactly one message, %q", delivered, want)
	}
}

func (r *dequeueRig) wokenOnce(t *testing.T, issue dequeueIssue) {
	t.Helper()
	wakes, resumed, resumes := r.wakes(t, issue.key), podResumes(t, r.pool, issue.key), len(resumesOf(r.rt, issue.merger))
	if wakes != 1 || resumed != 1 || resumes != 1 {
		t.Fatalf("%s holds %d delivery wakes of its merger among %d resumes, and the runtime resumed the merger %d times; want one of each",
			issue.key, wakes, resumed, resumes)
	}
}

func (r *dequeueRig) logged(t *testing.T, msg, issue string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, r.logs.String(), msg), func(entry map[string]any) bool {
		return entry["issue"] != issue
	})
}

func (r *dequeueRig) attempts(t *testing.T, issue string, kind record.OutboxKind) int {
	t.Helper()
	var attempts int
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(attempts), 0) from outbox where issue = $1 and kind = $2`,
		issue, string(kind)).Scan(&attempts); err != nil {
		t.Fatalf("read the tries of %s's %s row: %v", issue, kind, err)
	}
	return attempts
}

func (r *dequeueRig) lastError(t *testing.T, issue string, kind record.OutboxKind) string {
	t.Helper()
	var last string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(last_error), '') from outbox where issue = $1 and kind = $2`,
		issue, string(kind)).Scan(&last); err != nil {
		t.Fatalf("read the last error of %s's %s row: %v", issue, kind, err)
	}
	return last
}

func (r *dequeueRig) wakes(t *testing.T, issue string) int {
	t.Helper()
	var wakes int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from pod_resumes where issue = $1 and role = $2 and kind = $3`,
		issue, string(claim.RoleMerger), pods.WakeDelivery).Scan(&wakes); err != nil {
		t.Fatalf("read the delivery wakes of %s: %v", issue, err)
	}
	return wakes
}

func podResumes(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var resumes int
	if err := pool.QueryRow(context.Background(), `select count(*) from pod_resumes where issue = $1`, issue).Scan(&resumes); err != nil {
		t.Fatalf("read the resumes of %s: %v", issue, err)
	}
	return resumes
}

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

func (r *dequeueRig) phase(t *testing.T, key string) phase.Phase {
	t.Helper()
	issue := readIssue(t, r.pool, key)
	if issue == nil {
		t.Fatalf("read the phase of %s: the record does not hold it", key)
	}
	return issue.Phase
}
