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
	dequeueMergerEnded  = "outbox merge-queue removal finished undelivered: the merger's claim has failed or is over"
	dequeueDelivered    = "outbox merge-queue removal delivered to the merger"
)

const (
	dequeueWait = 30 * time.Second
	dequeuePoll = 50 * time.Millisecond
)

const dequeueMergeEntry = 1
const dequeueRetry = 20 * time.Millisecond

func TestMergeQueueRemovalReachesOnlyTheMergerOfTheNamedTask(t *testing.T) {
	t.Parallel()
	const key, token = "CAPTURE-1", claim.Token("legion-capture-capture-1-merger-2")
	pool := isolatedOutboxPool(t)
	seedTasks(t, pool, []string{"a", "b"}, "b",
		openOn(86, "legion/CAPTURE-1", "head-a"),
		openOn(87, "legion/CAPTURE-1.b", "head-b"))
	writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if _, err := tx.Exec(ctx, `update plan_tasks set merges = task in ('a', 'b'), does_not_merge = task not in ('a', 'b')
			where issue = $1 and generation = 1`, key); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, openOn(88, "feature/unassigned-queue", "unassigned-head")); err != nil {
			return err
		}
		if err := records.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{
			{Repo: "acme/widgets", Number: 86},
			{Repo: "acme/widgets", Number: 88},
		}); err != nil {
			return err
		}
		place := record.TaskPlace{Kind: record.PlaceMerge}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "b"), place, record.TaskRunning); err != nil {
			return err
		}
		now := time.Now().UTC()
		_, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "b"), place, record.RunStart{
			Claim: token, StartedAt: now, Entry: record.RunEntry{Entry: 1},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "b", Kind: record.PlaceMerge, Role: "merger", Generation: 1, StartedAt: &now}
			},
		})
		return err
	})

	out := &outbox{pool: pool, records: record.NewStore()}
	repoOf := func(repo string) string { return repo }
	b, err := out.mergingAt(t.Context(), key, repoOf, 87, "head-b")
	if err != nil || b.Left != "" || b.Task != "b" || b.Merger != token || b.PullRequest == nil || b.PullRequest.Number != 87 {
		t.Fatalf("queue of #87 reads %+v, %v; want task b's run and %s", b, err, token)
	}
	a, err := out.mergingAt(t.Context(), key, repoOf, 86, "head-a")
	if err != nil || a.Left == "" || a.Task != "a" || a.Merger != "" {
		t.Fatalf("queue of #86 reads %+v, %v; want task a still implementing with no merger", a, err)
	}

	sup, _ := newOutboxSupervisor(t, "capture", t.TempDir())
	const session = "ses-merger-b"
	launchedClaimAs(t, sup, key, key, claim.RoleMerger, session, token)
	publisher := &holderPublisher{}
	publisher.holdBy(func() string { return session })
	out.supervisor, out.notices, out.log, out.project, out.now = sup, publisher, quietLogger(), "capture", time.Now
	linkedSibling := record.MergeQueueRemoval{Repo: "acme/widgets", Number: 86, Head: "head-a"}
	deliver := func(payload record.MergeQueueRemoval) {
		row := mustOutboxRow(t, key, payload, time.Now())
		message := payload.Message(key, "acme/widgets")
		row.FirstPublish = &record.FirstPublish{Message: message, Payload: strconv.Quote(message), DedupeKey: strconv.Itoa(payload.Number)}
		if err := out.mergeQueueRemoval(t.Context(), row, payload); err != nil {
			t.Fatalf("delivery of #%d returned %v", payload.Number, err)
		}
	}
	for _, payload := range []record.MergeQueueRemoval{
		linkedSibling,
		{Repo: "acme/widgets", Number: 87, Head: "head-b"},
		{Repo: "acme/widgets", Number: 88, Head: "unassigned-head"},
	} {
		deliver(payload)
	}
	writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
		_, err := tx.Exec(ctx, `update plan_tasks set merges = false, does_not_merge = true where issue = $1 and generation = 1 and task = 'a'`, key)
		return err
	})
	deliver(linkedSibling)
	ended := record.MergeQueueRemoval{Repo: "acme/widgets", Number: 87, Head: "head-b"}
	writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		place := record.StepPlace{Task: "b", Kind: record.PlaceMerge}
		run, found, err := records.LatestRun(ctx, tx, key, place)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("no merger run for %s task b", key)
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	})
	if err := out.mergeQueueRemoval(t.Context(), mustOutboxRow(t, key, ended, time.Now()), ended); err != nil {
		t.Fatalf("delivery of #87 after its merge run ended = %v, want no delivery and no wait", err)
	}
	if attempts, sent := publisher.snapshot(); attempts != 2 || len(sent) != 2 ||
		sent[0].topic != notify.RoleTopicPrefix+string(token) || !strings.Contains(sent[0].message, "#87") ||
		sent[1].topic != notify.RoleTopicPrefix+string(token) || !strings.Contains(sent[1].message, "#86") {
		t.Fatalf("queue removals published %d times: %+v; want #87, then #86 only after b became the sole merging task, both to %s", attempts, sent, token)
	}
}

func TestMergeQueueRemovalReachesTheSoleMergerForItsLinkedPullRequest(t *testing.T) {
	t.Parallel()
	const key, repo, linked = "LEGION-208", "acme/widgets", 45
	const session, head = "ses-sole-merger", "linked-head"
	for _, tc := range []struct {
		name     string
		own      bool
		planless bool
	}{
		{name: "the run names its own pull request", own: true},
		{name: "the run names no own pull request"},
		{name: "the default run has no plan rows", own: true, planless: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher := &holderPublisher{}
			runner, sup, pool, _ := pullRequestDeliveryRunnerAt(t, publisher, phase.Merging, workflow.PhaseStatus(phase.Merging))
			writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				if !tc.own {
					if err := records.DeletePullRequest(ctx, tx, repo, 86); err != nil {
						return err
					}
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: repo, Number: linked,
					Branch: "feature/linked-queue", HeadSHA: head, State: record.PullRequestOpen, Base: "main"}); err != nil {
					return err
				}
				return records.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{{Repo: repo, Number: linked}})
			})
			run := seedEntryRun(t, pool, key, claim.RoleMerger, record.RunEntry{Entry: 1}, time.Time{})
			if run.Mark != record.RunOpen || (tc.own && !run.PullRequest.Names(repo, 86)) || (!tc.own && run.PullRequest != nil) {
				t.Fatalf("fixture merge run %+v, want open with own #86 only when the task has one: %t", run, tc.own)
			}
			if tc.planless {
				writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					if err := records.DeletePlan(ctx, tx, key, run.Ref.Generation()); err != nil {
						return err
					}
					planned, err := records.Plan(ctx, tx, key, run.Ref.Generation())
					if err != nil {
						return err
					}
					kept, found, err := records.Run(ctx, tx, run.Ref)
					if err == nil && (planned != nil || !found || kept.Mark != record.RunOpen) {
						t.Fatalf("fixture plan = %+v; run = %+v, found %t; want no plan and the open default run", planned, kept, found)
					}
					return err
				})
			}
			token := mustClaimToken(t, key, claim.RoleMerger)
			launchedClaimAs(t, sup, key, key, claim.RoleMerger, session, token)
			publisher.holdBy(func() string { return session })

			removal := record.MergeQueueRemoval{Repo: repo, Number: linked, Head: head}
			row := mustOutboxRow(t, key, removal, time.Now())
			message := removal.Message(key, repo)
			row.FirstPublish = &record.FirstPublish{Message: message, Payload: strconv.Quote(message), DedupeKey: "linked-queue-removal"}
			if err := runner.mergeQueueRemoval(t.Context(), row, removal); err != nil {
				t.Fatalf("deliver the linked pull request's removal: %v", err)
			}
			if attempts, sent := publisher.snapshot(); attempts != 1 || len(sent) != 1 ||
				sent[0].topic != notify.RoleTopicPrefix+string(token) || sent[0].holder != session || sent[0].message != message {
				t.Fatalf("linked pull request #%d published %d times: %+v; want one notice to %s", linked, attempts, sent, token)
			}
		})
	}
}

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
		issue := rig.seed(t, phase.Merging, supervise.StateQueued, false)
		rig.boot(t)

		rig.publishReason(t, issue, issue.head, "CI_FAILURE")
		rig.registerResumed(t, issue)
		rig.await(t, "the listener to refuse the message before the merger holds the role", func() bool {
			return rig.listener.refused(issue.topic) >= 1
		})
		rig.listener.holds(issue.topic)
		rig.await(t, "the merger to receive the removal notice", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.told(t, issue, false, true)
	})

	rig := newDequeueRig(t)
	resumed := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	merged := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	implementing := rig.seed(t, phase.Implementing, supervise.StateQueued, false)
	moved := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	unread := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	leaves := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	failed := rig.seed(t, phase.Merging, supervise.StateFailed, true)
	gated := rig.seed(t, phase.Merging, supervise.StateQueued, true)
	lingering := rig.seedUnderSecondRoot(t, true)
	closed := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	lingersLater := rig.seedUnderSecondRoot(t, false)
	closedLater := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	outOfWorkflow := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	mergedRecord := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	renumbered := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	owed := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	byMerge := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	mergeReported := rig.seed(t, phase.Merging, supervise.StateQueued, false)
	closedFirst := rig.seed(t, phase.Merging, supervise.StateQueued, false)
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

	t.Run("a merger the boot resumed is told once its session holds the role", func(t *testing.T) {
		issue := resumed
		slots := rig.slots(t, issue.key)
		reads := rig.publishReason(t, issue, issue.head, "CI_FAILURE")
		rig.registerResumed(t, issue)
		rig.await(t, "the listener's refusal of the merger's topic at the message's second try", func() bool {
			return rig.listener.refused(issue.topic) >= 1
		})
		rig.resumedByBootOnly(t, issue)
		rig.listener.holds(issue.topic)
		rig.await(t, "the message's row to finish once the merger's session holds its role", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.told(t, issue, false, false)
		rig.readsWere(t, issue, reads, 1)
		checkRemovalLog(t, issue, dequeueReadQueued, "CI_FAILURE", true, 1)
		rig.resumedByBootOnly(t, issue)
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
		rig.resumedByBootOnly(t, issue)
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
		rig.registerResumed(t, issue)
		rig.listener.holds(issue.topic)
		rig.await(t, "the message delivered and its row finished once the merger's session holds its role", func() bool {
			return len(rig.logged(t, dequeueDelivered, issue.key)) == 1 &&
				outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.told(t, issue, true, false)
		rig.readsWere(t, issue, reads, mergeStateLadderReads)
		rig.resumedByBootOnly(t, issue)
	})

	t.Run("an issue that leaves merging while the message waits is not told", func(t *testing.T) {
		issue := leaves
		reads := rig.publish(t, issue, issue.head)
		rig.registerResumed(t, issue)
		rig.await(t, "the message to wait for the merger's session", func() bool {
			return rig.listener.refused(issue.topic) >= 1
		})
		applyFact(t, rig.pool, "api", "backward:"+issue.key, intake.BackwardMove{Issue: issue.key, Requester: claim.RoleMerger,
			To: phase.Implementing, Reason: "the head needs work the merge queue showed"}, rig.engine)
		rig.await(t, "the message's row to finish once the issue left merging", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		if at := rig.phase(t, issue.key); at != phase.Implementing {
			t.Fatalf("%s stands in %s after the return, want implementing", issue.key, at)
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
			if resumes := len(resumesOf(rig.rt, issue.merger)); resumes != 0 {
				t.Fatalf("the runtime resumed %s's merger %d times, want none: a %s claim is not resumed", issue.key, resumes, tc.state)
			}
			rig.readsWere(t, issue, reads, 1)
		})
	}

	t.Run("a merger whose start the closed design gate holds is told once the gate opens and its session holds the role", func(t *testing.T) {
		issue := gated
		reads := rig.publish(t, issue, issue.head)
		rig.await(t, "the message's row waiting over two tries", func() bool {
			return rig.attempts(t, issue.key, record.OutboxKindMergeQueueRemoval) >= 2
		})
		rig.heldBack(t, issue, "the gate is closed")
		rig.recordChanges(t, issue)
		approved := 2
		rig.approvals.approve("spec-"+issue.key, approved, 2)
		putOutboxGate(t, rig.pool, rig.records, record.DesignGate{Issue: issue.key, Step: record.DesignStepSpec, ArtifactID: "spec-" + issue.key,
			LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true})
		rig.registerResumed(t, issue)
		rig.listener.holds(issue.topic)
		rig.await(t, "the message's row to finish once the merger's session holds its role", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.told(t, issue, false, false)
		rig.readsWere(t, issue, reads, 1)
		rig.resumedOnce(t, issue)
	})

	t.Run("an issue whose tree lingers reads nothing", func(t *testing.T) {
		rig.dropped(t, lingering, lingering.head, "lingers")
	})

	t.Run("a pull request the record does not show open reads nothing", func(t *testing.T) {
		rig.closePullRequest(t, closed)
		rig.dropped(t, closed, closed.head, "the pull request is closed")
	})

	t.Run("a read queued before the tree lingers reads nothing", func(t *testing.T) {
		rig.queuedBeforeItLeft(t, lingersLater, rig.closeTree)
	})

	t.Run("a read queued before the record shows the pull request closed reads nothing", func(t *testing.T) {
		rig.queuedBeforeItLeft(t, closedLater, rig.closePullRequest)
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
		})
	})

	t.Run("a merger owed news of the approved design is resumed and told only once what changed is recorded", func(t *testing.T) {
		issue := owed
		reads := rig.publish(t, issue, issue.head)
		rig.await(t, "the message's row waiting over two tries", func() bool {
			return rig.attempts(t, issue.key, record.OutboxKindMergeQueueRemoval) >= 2
		})
		rig.heldBack(t, issue, "what changed is not recorded")
		rig.recordChanges(t, issue)
		rig.registerResumed(t, issue)
		rig.listener.holds(issue.topic)
		rig.await(t, "the message's row to finish once the merger's session holds its role", func() bool {
			return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		rig.told(t, issue, false, false)
		rig.readsWere(t, issue, reads, 1)
		rig.resumedOnce(t, issue)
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
		rig.resumedByBootOnly(t, issue)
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
		rig.resumedByBootOnly(t, issue)
	})

	t.Run("a removal by the merge that reports the merge takes it, and the closed after it changes nothing", func(t *testing.T) {
		issue := mergeReported
		reads := rig.publishMergeRemoval(t, issue, dequeueHead(7000+issue.number))
		rig.await(t, "the issue to leave merging on the merge its removal reports", func() bool {
			stands := rig.phase(t, issue.key)
			return stands == phase.Verifying || stands == phase.Done
		})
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
		rig.resumedByBootOnly(t, issue)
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
		rig.resumedByBootOnly(t, issue)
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
		rig.await(t, "the daemon to apply the removal after the close", func() bool {
			return rig.processed(t, rig.cfg.Project+"-dequeued-"+issue.key)
		})
		if again := rig.pullRequest(t, issue); again.MergeSHA != taken.MergeSHA || !again.MergedAt.Equal(taken.MergedAt) {
			t.Fatalf("%s's pull request is recorded merged at %q, %s after the removal, want what the closed recorded: %q, %s",
				issue.key, again.MergeSHA, again.MergedAt, taken.MergeSHA, taken.MergedAt)
		}
		rig.readsWere(t, issue, reads, 0)
		rig.nothingOwed(t, issue)
		rig.nothingPublished(t, issue)
		rig.resumedByBootOnly(t, issue)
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

func (r *dequeueRig) registerResumed(t *testing.T, issue dequeueIssue) {
	t.Helper()
	r.await(t, "the runtime's resume of the merger", func() bool { return len(resumesOf(r.rt, issue.merger)) >= 1 })
	resumes := resumesOf(r.rt, issue.merger)
	launch := resumes[len(resumes)-1].Spec
	var held api.OperatorClaim
	r.await(t, "the resumed merger's launch to record its process", func() bool {
		held = r.d.claim(issue.merger)
		return held.Generation == launch.Generation && held.Locator != nil
	})
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: held.Session, OmpSessionFile: held.SessionFile, AgentID: "agent-" + issue.key, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("register the session %s of %s's resumed merger = %d; body %s", held.Session, issue.key, status, body)
	}
}

type dequeueIssue struct {
	key           string
	number        int
	head          string
	merger        claim.Token
	topic         string
	resumedByBoot bool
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
	entry := int64(0)
	if stands == phase.Merging {
		entry = dequeueMergeEntry
	}
	claims := []supervise.Claim{r.claim(t, key, claim.RoleMerger, merger, entry)}
	issue.merger = claims[0].Token
	issue.topic = notify.RoleTopicPrefix + string(issue.merger)
	issue.resumedByBoot = stands == phase.Merging && merger == supervise.StateQueued && !gateClosed
	if stands == phase.Implementing {
		claims = append(claims, r.claim(t, key, claim.RoleImplementer, supervise.StateQueued, 0))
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
	if stands == phase.Merging {
		r.seedGivenMerge(t, issue)
	}
	return r.track(issue)
}

func (r *dequeueRig) seedUnderSecondRoot(t *testing.T, lingering bool) dequeueIssue {
	t.Helper()
	index := len(r.issues) + 1
	key := r.cfg.Project + "-" + strconv.Itoa(index)
	rootKey := r.cfg.Project + "-" + strconv.Itoa(100+index)
	issue := dequeueIssue{key: key, number: 300 + index, head: dequeueHead(300 + index)}
	merger := r.claim(t, key, claim.RoleMerger, supervise.StateQueued, dequeueMergeEntry)
	merger.Tree = rootKey
	issue.merger = merger.Token
	issue.topic = notify.RoleTopicPrefix + string(issue.merger)
	issue.resumedByBoot = !lingering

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
	r.seedGivenMerge(t, issue)
	return r.track(issue)
}

func (r *dequeueRig) seedGivenMerge(t *testing.T, issue dequeueIssue) {
	t.Helper()
	task := fmt.Sprintf("Merge pull request #%d.", issue.number)
	entry := record.RunEntry{Entry: dequeueMergeEntry, Task: task, Given: task}
	run := seedEntryRun(t, r.pool, issue.key, claim.RoleMerger, entry, time.Time{})
	if run.Mark != record.RunOpen || run.Claim != issue.merger || !run.PullRequest.Names(startedAgainRepo, issue.number) {
		t.Fatalf("queue fixture %s: merge run %+v, want %s's open run bound to #%d", issue.key, run, issue.merger, issue.number)
	}
	held, err := store.ReadOnly(t.Context(), r.pool, "read the seeded merger claim", func(ctx context.Context, tx pgx.Tx) (supervise.Claim, error) {
		return store.ClaimTx(ctx, tx, issue.merger)
	})
	if err != nil || held.GivenEntry != run.Entry.Entry || held.ServedEntry != run.Entry.Entry ||
		held.ServingGeneration != run.Ref.Generation() {
		t.Fatalf("queue fixture %s: claim %+v, error %v; want it given run generation %d entry %d before boot",
			issue.key, held, err, run.Ref.Generation(), run.Entry.Entry)
	}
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
	for i := range r.issues {
		if r.issues[i].key == issue.key {
			r.issues[i].resumedByBoot = false
		}
	}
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

func (r *dequeueRig) claim(t *testing.T, key string, role claim.Role, state supervise.ClaimState, entry int64) supervise.Claim {
	t.Helper()
	token, err := claim.NewToken(r.project, key, role)
	if err != nil {
		t.Fatal(err)
	}
	held := supervise.Claim{Token: token, Project: r.project, Tree: key, Issue: key, Role: role, Generation: 1, ServingGeneration: 1,
		GivenEntry: entry, ServedEntry: entry,
		State: state, Session: "ses_" + string(role) + "_" + key, SessionFile: filepath.Join(r.cfg.StateDir, key+"-"+string(role)+".jsonl")}
	if state == supervise.StateQueued {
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
	r.await(t, "the start read's boot_read_summary line (readIssuesAtStart)", func() bool {
		return len(loggedMessages(t, r.logs.String(), "boot_read_summary")) == 1
	})
	r.await(t, "the boot's resume by rule of every merger it starts", func() bool {
		for _, issue := range r.issues {
			if issue.resumedByBoot && len(resumesOf(r.rt, issue.merger)) == 0 {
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
	r.resumedByBootOnly(t, issue)
}

func (r *dequeueRig) queuedBeforeItLeft(t *testing.T, issue dequeueIssue, leave func(*testing.T, dequeueIssue)) {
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
	r.nothingOwed(t, issue)
	r.nothingPublished(t, issue)
	r.resumedByBootOnly(t, issue)
}

func (r *dequeueRig) resumedByBootOnly(t *testing.T, issue dequeueIssue) {
	t.Helper()
	want := 0
	for _, seeded := range r.issues {
		if seeded.key == issue.key && seeded.resumedByBoot {
			want = 1
		}
	}
	if resumes := len(resumesOf(r.rt, issue.merger)); resumes != want {
		t.Fatalf("the runtime resumed %s's merger %d times, want %d, the boot's resume by rule alone", issue.key, resumes, want)
	}
}

func (r *dequeueRig) heldBack(t *testing.T, issue dequeueIssue, why string) {
	t.Helper()
	if resumes, delivered := len(resumesOf(r.rt, issue.merger)), r.listener.accepted(issue.topic); resumes != 0 || len(delivered) != 0 {
		t.Fatalf("while %s the runtime resumed %s's merger %d times and its topic was delivered %v, want neither: the merger's start waits",
			why, issue.key, resumes, delivered)
	}
}

func (r *dequeueRig) resumedOnce(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if resumes := len(resumesOf(r.rt, issue.merger)); resumes != 1 {
		t.Fatalf("the runtime resumed %s's merger %d times, want once", issue.key, resumes)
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

func (r *dequeueRig) told(t *testing.T, issue dequeueIssue, unread, comment bool) {
	t.Helper()
	delivered := r.listener.accepted(issue.topic)
	if len(delivered) != 1 {
		t.Fatalf("the merger's topic was delivered %v, want exactly one message", delivered)
	}
	event := record.MergeQueueRemoval{Number: issue.number, Head: issue.head, Unread: unread}.Message(issue.key, startedAgainRepo)
	guidance, found := strings.CutPrefix(delivered[0].Message, event+"\n\n")
	if !found || !strings.Contains(guidance, "`merged_pull_request`") {
		t.Fatalf("the merger received %q, want the removal followed by its merge reporting instructions", delivered[0].Message)
	}
	if freshReview := strings.Contains(guidance, "ask the reviewer for a fresh review"); freshReview == comment {
		t.Fatalf("comment mode %t, fresh-review instructions present %t: %q", comment, freshReview, guidance)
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
