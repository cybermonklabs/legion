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

const (
	dequeueWait = 30 * time.Second
	dequeuePoll = 50 * time.Millisecond
)

const dequeueRetry = 20 * time.Millisecond

func TestADequeuedPullRequestReachesItsMerger(t *testing.T) {
	t.Parallel()
	t.Run("the project review mode reaches the merger from daemon startup", func(t *testing.T) {
		rig := newDequeueRig(t)
		if rig.cfg.Projects == nil {
			rig.cfg.Projects = make(map[string]config.Project)
		}
		project := rig.cfg.Projects[rig.cfg.Project]
		project.CommentReviews = true
		rig.cfg.Projects[rig.cfg.Project] = project
		issue := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
		rig.boot(t)

		rig.publishReason(t, issue, issue.head, "CI_FAILURE")
		session := rig.registerWoken(t, issue)
		rig.await(t, "the listener to refuse the message before the merger holds the role", func() bool {
			return rig.listener.refused(issue.topic) >= 1
		})
		rig.takeRemoval(t, issue, session, false, true)
	})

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
		session := rig.registerWoken(t, issue)
		rig.await(t, "the listener's refusal before the woken merger holds its role", func() bool {
			return rig.listener.refused(issue.topic) >= 1
		})
		rig.wokenOnce(t, issue)
		rig.takeRemoval(t, issue, session, false, false)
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
		session := rig.registerWoken(t, issue)
		rig.takeRemoval(t, issue, session, true, false)
		rig.readsWere(t, issue, reads, mergeStateLadderReads)
		rig.wokenOnce(t, issue)
	})

	awaitMergerFallback := func(t *testing.T, issue dequeueIssue, row int64, reads int) {
		t.Helper()
		rig.await(t, "the original removal row to end with its notice on its issue", func() bool {
			return len(rig.removalFallbacks(issue, row)) != 0 &&
				outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.requireRemovalFallback(t, issue, row)
		rig.nothingPublished(t, issue)
		rig.nobodyWoken(t, issue)
		rig.readsWere(t, issue, reads, 1)
	}
	t.Run("a retired merger is not told", func(t *testing.T) {
		reads := rig.publish(t, retired, retired.head)
		awaitMergerFallback(t, retired, rig.removalRow(t, retired), reads)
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
		rig.takeRemoval(t, issue, session, false, false)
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
		session := rig.registerWoken(t, issue)
		rig.takeRemoval(t, issue, session, false, false)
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
		rig.await(t, "the workflow's line that it applied the merge the event reports", func() bool {
			return len(rig.logged(t, dequeueMergeTaken, issue.key)) != 0
		})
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
		if posts := rig.removalFallbacks(issue, row); len(posts) != 0 {
			t.Fatalf("%s has fallback posts %q before the original bound, want none", issue.key, posts)
		}
		clock.advance(sent.Add(noticeBound).Sub(clock.Now()))
		rig.await(t, "the stale removal to finish on its issue at the original bound", func() bool {
			return len(rig.removalFallbacks(issue, row)) != 0 &&
				outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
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
		stored := readIssue(t, rig.pool, issue.key)
		if stored == nil || stored.Phase != phase.Merging {
			t.Fatalf("the issue before the replacement start = %+v, want it merging", stored)
		}
		enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key, record.SuperviseRequest{
			Op: "start", Tree: stored.Tree, Role: claim.RoleMerger, Generation: stored.Generation,
			Phase: phase.Merging, Task: "Continue merging the pull request.",
		}, clock.Now()))
		const gateWait = "waits for the design gate"
		rig.await(t, "the design gate to hold the queued replacement", func() bool {
			return strings.Contains(rig.lastError(t, issue.key, record.OutboxKindSupervise), gateWait)
		})
		reads := rig.publish(t, issue, issue.head)
		rig.await(t, "the design gate to hold the removal", func() bool {
			return strings.Contains(rig.lastError(t, issue.key, record.OutboxKindMergeQueueRemoval), gateWait)
		})
		row := rig.removalRow(t, issue)
		if held := rig.d.claim(issue.merger); held.State != string(supervise.StateFailed) {
			t.Fatalf("the merger is %s behind the design gate, want failed", held.State)
		}
		rig.nothingPublished(t, issue)
		rig.nobodyWoken(t, issue)
		if posts := rig.removalFallbacks(issue, row); len(posts) != 0 {
			t.Fatalf("%s has fallback posts %q before the original bound, want none", issue.key, posts)
		}
		clock.advance(rig.removalSent(t, row).Add(noticeBound).Sub(clock.Now()))
		awaitMergerFallback(t, issue, row, reads)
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
	board     *noticeDispatch
	alerts    *pubsubStandin
	listener  *dequeueListener
	rt        *fake.Runtime
	logs      *syncBuffer

	engine *workflow.Engine
	issues []dequeueIssue

	d *daemon
}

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
	board := &noticeDispatch{}
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		return dequeueDispatch(t, project, approvals, board)
	})
	cfg.PostgresDSN = pool.Config().ConnString()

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
			idempotencyKey := r.Header.Get("Idempotency-Key")
			rawRow, marked := strings.CutPrefix(idempotencyKey, "legion-"+project+"-outbox-")
			row, err := strconv.ParseInt(rawRow, 10, 64)
			if !marked || err != nil || row <= 0 ||
				!strings.HasSuffix(message.Body, record.MessageMarker(row)) {
				http.Error(w, "not an original outbox message", http.StatusBadRequest)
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
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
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

func (r *dequeueRig) removalRow(t *testing.T, issue dequeueIssue) int64 {
	t.Helper()
	var id int64
	r.await(t, "the original removal row", func() bool {
		if err := r.pool.QueryRow(t.Context(), `select coalesce(min(id), 0) from outbox_written where issue = $1 and kind = $2`,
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

func (r *dequeueRig) takeRemoval(t *testing.T, issue dequeueIssue, session string, unread, comment bool) {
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
	published := r.told(t, issue, unread, comment)
	wantKey = heldKey(wantKey, published.Message)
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
		"role": mustClaimToken(t, issue.key, claim.RoleTester), "holder_epoch": at.UnixMicro(),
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
	if posts, ended := r.board.postsOn(issue.key), r.logged(t, dequeueMergerEnded, issue.key); len(posts) != 0 || len(ended) != 0 {
		t.Fatalf("after the merger's take, Dispatch messages on %s = %q and issue fallback lines %v, want neither", issue.key, posts, ended)
	}
	r.told(t, issue, unread, comment)
}

func (r *dequeueRig) removalFallbacks(issue dequeueIssue, row int64) []string {
	var matching []string
	for _, post := range r.board.postsOn(issue.key) {
		if strings.HasSuffix(post, record.MessageMarker(row)) {
			matching = append(matching, post)
		}
	}
	return matching
}

func (r *dequeueRig) requireRemovalFallback(t *testing.T, issue dequeueIssue, row int64) {
	t.Helper()
	text := record.MergeQueueRemoval{Number: issue.number, Head: issue.head}.Message(issue.key, startedAgainRepo)
	if posts := r.removalFallbacks(issue, row); len(posts) != 1 ||
		!strings.Contains(posts[0], text) ||
		!strings.Contains(posts[0], `"kind":"role-message-undelivered","role":"merger"`) {
		t.Fatalf("Dispatch messages on %s = %q, want one with the removal's original text, closed by row %d's marker", issue.key, posts, row)
	}
	if written := outboxWrites(t, r.pool, issue.key, record.OutboxKindMergeQueueRemoval); written != 1 {
		t.Fatalf("%d removal rows were written for %s, want the original row %d alone", written, issue.key, row)
	}
	requireNoFallbackAlerts(t, r.alerts)
	for _, publish := range r.listener.accepted(notify.RoleTopicPrefix + string(claim.ControllerToken(r.project))) {
		if strings.Contains(publish.Message, text) {
			t.Fatalf("the controller received %q, want no copy of the removal notice", publish.Message)
		}
	}
	if ended := r.logged(t, dequeueMergerEnded, issue.key); len(ended) != 1 ||
		ended[0]["claim"] != string(issue.merger) || ended[0]["row"] != float64(row) {
		t.Fatalf("%s's lines %q = %v, want one naming the merger's claim %s and row %d", issue.key, dequeueMergerEnded, ended, issue.merger, row)
	}
}

func (r *dequeueRig) told(t *testing.T, issue dequeueIssue, unread, comment bool) listenerPublish {
	t.Helper()
	delivered := r.listener.accepted(issue.topic)
	want := supervise.MergingTask(record.MergeQueueRemoval{Number: issue.number, Head: issue.head, Unread: unread}.Message(issue.key, startedAgainRepo), issue.key, comment)
	if len(delivered) != 1 || delivered[0].Message != want {
		t.Fatalf("the merger's topic was delivered %v, want exactly one message, %q", delivered, want)
	}
	return delivered[0]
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
