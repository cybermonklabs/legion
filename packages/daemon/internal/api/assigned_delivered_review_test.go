package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	assignedIssue = "LEGION-208"
	assignedRepo  = "acme/widgets"
	assignedMerge = "da7e000000000000000000000000000000000042"
)

func TestAssignedDeliveredReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                                                   string
		author                                                                 claim.Agent
		wrongHead, changedInputs, replaced, withoutReceipt, replay, pass, fail bool
		unqualified, unqualifiedReplacement, authorAtHandoff                   bool
	}{
		{name: "runnable", author: "implementer"},
		{name: "wrong_head", author: "implementer", wrongHead: true},
		{name: "changed_inputs", author: "implementer", changedInputs: true},
		{name: "same_head_replacement", author: "implementer", changedInputs: true, replaced: true},
		{name: "stale_assignment_refusal", author: "implementer", changedInputs: true, withoutReceipt: true},
		{name: "no_receipt", author: "implementer", withoutReceipt: true},
		{name: "author", author: "implementer", authorAtHandoff: true},
		{name: "assign_to_author", author: "reviewer", unqualified: true},
		{name: "assign_unknown_author", unqualified: true},
		{name: "unqualified_replacement", author: "implementer", pass: true, unqualifiedReplacement: true},
		{name: "different_while_live", author: "implementer", pass: true},
		{name: "identical_request", author: "implementer", pass: true},
		{name: "unqualified_scope", author: "implementer"},
		{name: "mixed_targets", author: "reviewer", pass: true},
		{name: "mixed_targets_failure", author: "reviewer", fail: true},
		{name: "mixed_targets_named_failure", author: "reviewer", fail: true},
		{name: "mixed_targets_with_read_receipt", author: "reviewer", pass: true},
		{name: "stale_inputs_at_assignment", author: "implementer"},
		{name: "ordinary_after_report", author: "implementer", pass: true},
		{name: "replay", author: "implementer", replay: true, pass: true},
		{name: "replay_with_queued_assignment", author: "implementer", replay: true, pass: true},
		{name: "qualified_pass", author: "implementer", pass: true},
		{name: "merge_without_timestamp", author: "implementer", pass: true},
		{name: "failure", author: "implementer", fail: true, replay: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			mixed := strings.HasPrefix(tc.name, "mixed_targets")
			queuedRetry := tc.name == "replay_with_queued_assignment"
			var inputAuthor claim.Agent
			if mixed || tc.changedInputs || queuedRetry || tc.name == "stale_inputs_at_assignment" {
				inputAuthor = "implementer"
			}
			withoutMergeTime := tc.name == "merge_without_timestamp"
			engine, github := assignedDeliveredFixture(t, h, tc.author, assignedIssue, inputAuthor, withoutMergeTime)
			if tc.name == "mixed_targets_with_read_receipt" {
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					compared := map[string]string{"dependency": sideHead, "attestation:dependency:peer:2": sideHead}
					found := map[string]string{"dependency": sideHead, "attestation:dependency:peer:2": sideHead,
						record.HeadReadKey(plan.DefaultTask): headSHA}
					joined := record.ReadAnswered(found, plan.DefaultTask, compared)
					return records.SetJoinedHeads(ctx, tx, assignedIssue, 1, plan.DefaultTask, headSHA, joined)
				})
			}
			passes := func() int {
				t.Helper()
				var n int
				if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from task_attestations where issue = $1 and verdict = 'pass'`, assignedIssue).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			reports := func(want []string) {
				t.Helper()
				rows, err := h.store.Pool().Query(t.Context(), `select verdict || ':' || head from assigned_review_reports
					where issue = $1 order by entry`, assignedIssue)
				if err != nil {
					t.Fatal(err)
				}
				got, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("assigned review outcomes = %q, want %q", got, want)
				}
			}
			defects := func() int {
				t.Helper()
				var n int
				if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from defects where issue = $1 and kind = 'defect'`, assignedIssue).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			standing := func(owed, closed bool) record.PlanTask {
				t.Helper()
				var delivered record.PlanTask
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					issue, err := records.Issue(ctx, tx, assignedIssue)
					if err != nil {
						return err
					}
					if issue.Merge.SHA != assignedMerge || issue.Merge.Head != headSHA || issue.Generation != 1 {
						t.Fatalf("the observation of the merge changed: %+v generation %d", issue.Merge, issue.Generation)
					}
					if withoutMergeTime && !issue.Merge.MergedAt.IsZero() {
						t.Fatalf("the historical merge acquired a time: %+v", issue.Merge)
					}
					var wait record.StoredWait
					if len(issue.CloseWait) > 0 {
						if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
							return err
						}
					}
					wantPhase := phase.Verifying
					if closed {
						wantPhase = phase.Done
					}
					if issue.Phase != wantPhase || (issue.ClosedOnChecksAt != nil) != closed || slices.Contains(wait.IndependentPassesOwed, plan.DefaultTask) != owed {
						t.Fatalf("after the action the issue is %s, closed at %v, owing %v; want %s, closed %t, owing %t", issue.Phase, issue.ClosedOnChecksAt, wait.IndependentPassesOwed, wantPhase, closed, owed)
					}
					stored, err := records.Plan(ctx, tx, assignedIssue, 1)
					if err != nil {
						return err
					}
					task, ok := stored.TaskOf(plan.DefaultTask)
					if !ok || len(stored.Steps[plan.DefaultTask]) != 1 {
						t.Fatalf("the plan changed: task %+v, steps %+v", task, stored.Steps[plan.DefaultTask])
					}
					at, _ := record.StandingOfTask(*issue, task, record.Line(stored.Steps[plan.DefaultTask], true))
					if !closed && at != phase.Verifying {
						t.Fatalf("the task reopened or finished while the issue still verifies: %+v at %s", task, at)
					}
					delivered = task
					return nil
				})
				return delivered
			}
			delivered := standing(true, false)
			architect := newLiveClaim(t, h, assignedIssue, claim.RoleArchitect)
			assignPull := func(number int, head string) *httptest.ResponseRecorder {
				return h.request(http.MethodPost, reviewAssignRoute, ReviewAssignRequest{GrantID: architect.grant(t), Issue: assignedIssue, Repo: assignedRepo, PullRequest: number, Head: head}, nil)
			}
			if tc.name == "stale_inputs_at_assignment" {
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					if err := records.SetPassedHead(ctx, tx, assignedIssue, 1, "dependency", nextSideHead); err != nil {
						return err
					}
					stored, err := records.Plan(ctx, tx, assignedIssue, 1)
					if err != nil {
						return err
					}
					owner, ok := stored.TaskOf(plan.DefaultTask)
					current, ready := stored.JoinInputs(plan.DefaultTask)
					if !ok || !ready || owner.JoinedInputs["dependency"] != sideHead || current["dependency"] != nextSideHead {
						t.Fatalf("want delivered pin %s and current pin %s; stored %v, current %v, ready %t",
							sideHead, nextSideHead, owner.JoinedInputs, current, ready)
					}
					return nil
				})
				seen := assignPull(42, headSHA)
				if saved := reviewAssignmentOf(t, h, assignedIssue); saved != nil {
					t.Errorf("assignment for a delivery with stale inputs was saved: %+v", saved)
				}
				if starts := deliveredReviewStarts(t, h); starts != 0 {
					t.Errorf("assignment for a delivery with stale inputs queued %d starts", starts)
				}
				refused(t, seen, http.StatusConflict, "ASSIGNED_REVIEW_NOT_RUNNABLE")
				return
			}
			if tc.name == "unqualified_scope" {
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					_, err := tx.Exec(ctx, `update issues set close_wait = null where key = $1`, assignedIssue)
					return err
				})
				seen := assignPull(43, nextSideHead)
				if saved := reviewAssignmentOf(t, h, assignedIssue); saved != nil {
					t.Errorf("an unrelated pull displaced the owed review: %+v", saved)
				}
				refused(t, seen, http.StatusConflict, "ASSIGNED_REVIEW_NOT_RUNNABLE")
				return
			}
			assign := func() *httptest.ResponseRecorder { return assignPull(42, headSHA) }
			assigned := assign()
			if tc.unqualified {
				var row int64
				var task string
				err := h.store.Pool().QueryRow(t.Context(), `select id, payload->>'task' from outbox
					where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
					and payload->>'deliveredReview' = 'true'`, assignedIssue).Scan(&row, &task)
				switch err {
				case nil:
					reviewer := untaskedClaim(t, h, assignedIssue, claim.RoleReviewer)
					holdingTask(t, h, reviewer, supervise.RequestDeliver{ID: fmt.Sprintf("outbox:%d", row), Row: row,
						Task: task, Phase: phase.Reviewing, Generation: 1, Entry: row, Role: claim.RoleReviewer,
						Agent: (plan.Agent{Key: "reviewer"}).ID()})
					submitted := submitReview(h, map[string]any{"grantId": reviewer.grant(t), "pullRequest": ReviewPullRequest{Repo: assignedRepo, Number: 42},
						"event": record.ReviewApprove, "head": headSHA, "body": "Read the delivered implementation and its inputs."})
					t.Errorf("an unqualified assignment queued entry %d; its reviewer submitted an approval and got %d %s",
						row, submitted.Code, submitted.Body)
				case pgx.ErrNoRows:
				default:
					t.Fatal(err)
				}
				var receipts int
				if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from submitted_reviews where issue = $1`, assignedIssue).Scan(&receipts); err != nil {
					t.Fatal(err)
				}
				if len(github.creates()) != 0 || receipts != 0 {
					t.Errorf("an unqualified assignment produced GitHub reviews %v and %d database receipts at %s",
						github.creates(), receipts, headSHA)
				}
				if saved := reviewAssignmentOf(t, h, assignedIssue); saved != nil {
					t.Errorf("an unqualified assignment was stored: %+v", saved)
				}
				refused(t, assigned, http.StatusConflict, "ASSIGNED_REVIEW_NOT_INDEPENDENT")
				reports(nil)
				if got := passes(); got != 0 {
					t.Fatalf("an unqualified assignment recorded %d passes", got)
				}
				standing(true, false)
				return
			}
			if assigned.Code != http.StatusOK {
				t.Fatalf("assign the delivered head: %d %s", assigned.Code, assigned.Body)
			}
			if got := passes(); got != 0 {
				t.Fatalf("assignment manufactured %d passes", got)
			}
			reports(nil)
			var row, entry int64
			var task string
			if err := h.store.Pool().QueryRow(t.Context(), `select id, coalesce((payload->>'entry')::bigint, 0), payload->>'task'
				from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
				and payload->>'role' = 'reviewer' and payload->>'generation' = '1'`, assignedIssue).Scan(&row, &entry, &task); err != nil {
				t.Fatalf("architect assigned the observed merge, but queued no runnable review: %v", err)
			}
			if row == 0 || task == "" {
				t.Fatalf("review queue row %d gives no runnable task: %q", row, task)
			}
			standing(true, false)
			if tc.name == "runnable" {
				return
			}
			if mixed {
				saved := reviewAssignmentOf(t, h, assignedIssue)
				if saved == nil || saved.Delivered == nil || saved.Delivered.Entry != row {
					t.Fatalf("no assigned delivered review at entry %d: %+v", row, saved)
				}
				if targets := saved.Delivered.Targets; len(targets) != 1 || targets["dependency"].Head != sideHead {
					t.Fatalf("targets = %+v, want only the independent dependency at %s", targets, sideHead)
				}
			}

			reviewer := untaskedClaim(t, h, assignedIssue, claim.RoleReviewer)
			if entry == 0 {
				entry = row
			}
			hold := func(row, entry int64, task string) {
				holdingTask(t, h, reviewer, supervise.RequestDeliver{ID: fmt.Sprintf("outbox:%d", row), Row: row,
					Task: task, Phase: phase.Reviewing, Generation: 1, Entry: entry, Role: claim.RoleReviewer,
					Agent: (plan.Agent{Key: "reviewer"}).ID()})
			}
			hold(row, entry, task)
			a := reviewAssignmentOf(t, h, assignedIssue)
			held := h.stored(reviewer.token)
			if a == nil || !a.ServedBy(held, reviewer.session) {
				generation, served := held.ServingAt(1, phase.Reviewing, claim.RoleReviewer)
				t.Fatalf("the saved review delivery does not serve assignment %d: generation %d, entry %d, pending %+v",
					entry, generation, served, held.Pending)
			}
			if withoutMergeTime && (!a.Delivered.PullMergedAt.IsZero() || a.Delivered.PullMerge != assignedMerge) {
				t.Fatalf("the assignment must retain merge %s with no merge timestamp: %+v", assignedMerge, a.Delivered)
			}
			if tc.name == "identical_request" {
				retry := assign()
				if retry.Code != assigned.Code || retry.Body.String() != assigned.Body.String() {
					t.Errorf("retry returned %d %s, initially %d %s", retry.Code, retry.Body, assigned.Code, assigned.Body)
				}
				requireUnchangedDeliveredAssignment(t, h, a)
			}
			if tc.name == "different_while_live" {
				other := assignPull(42, pushedSHA)
				requireUnchangedDeliveredAssignment(t, h, a)
				refused(t, other, http.StatusConflict, "ASSIGNED_REVIEW_IN_PROGRESS")
			}
			if tc.unqualifiedReplacement {
				snapshot := func() string {
					t.Helper()
					var state string
					if err := h.store.Pool().QueryRow(t.Context(), `select to_jsonb(a)::text from review_assignments a where a.issue = $1`,
						assignedIssue).Scan(&state); err != nil {
						t.Fatal(err)
					}
					return state
				}
				before := snapshot()
				second := assignPull(43, nextSideHead)
				if after := snapshot(); after != before {
					t.Errorf("request for pull 43 replaced unreported entry %d: before %s, after %s", entry, before, after)
				}
				var starts int
				if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
					and payload->>'op' = 'start' and payload->>'deliveredReview' = 'true'`, assignedIssue).Scan(&starts); err != nil {
					t.Fatal(err)
				}
				if starts != 1 {
					t.Errorf("request for pull 43 changed the number of scoped starts to %d", starts)
				}
				refused(t, second, http.StatusConflict, "ASSIGNED_REVIEW_IN_PROGRESS")
			}
			verdict, readHead := record.ReviewApprove, headSHA
			if tc.fail {
				verdict = record.ReviewRequestChanges
			}
			if tc.wrongHead {
				readHead = pushedSHA
			}
			review := map[string]any{"grantId": reviewer.grant(t), "pullRequest": ReviewPullRequest{Repo: assignedRepo, Number: 42},
				"event": verdict, "head": readHead, "body": "Read the delivered implementation and its inputs."}
			var reviewID int64
			var submission *httptest.ResponseRecorder
			var submissionBody string
			if !tc.withoutReceipt {
				submission = submitReview(h, review)
				if tc.wrongHead {
					refused(t, submission, http.StatusConflict, "REVIEW_HEAD_MOVED")
					if len(github.creates()) != 0 {
						t.Fatal("the old-head review was posted")
					}
				} else if submission.Code != http.StatusOK {
					t.Fatalf("submit the review: %d %s", submission.Code, submission.Body)
				} else if withoutMergeTime || tc.replay {
					submissionBody = submission.Body.String()
					answer := submitted(t, submission)
					if answer.Head != headSHA || answer.ReviewID <= 0 {
						t.Fatalf("submit review at delivered head %s: %+v", headSHA, answer)
					}
					reviewID = answer.ReviewID
				}
			}
			changeInput := func(join bool) {
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					if err := records.SetPassedHead(ctx, tx, assignedIssue, 1, "dependency", nextSideHead); err != nil || !join {
						return err
					}
					return records.SetJoinedHeads(ctx, tx, assignedIssue, 1, plan.DefaultTask, headSHA, map[string]string{"dependency": nextSideHead})
				})
			}
			if tc.changedInputs {
				changeInput(tc.replaced)
			}
			if tc.name == "stale_assignment_refusal" {
				other := assignPull(43, nextSideHead)
				requireUnchangedDeliveredAssignment(t, h, a)
				refused(t, other, http.StatusConflict, "ASSIGNED_REVIEW_NOT_RUNNABLE")
				return
			}
			if tc.replaced {
				if second := assign(); second.Code != http.StatusOK {
					t.Fatalf("assign the same head with changed inputs: %d %s", second.Code, second.Body)
				}
				var replacement int64
				var replacementTask string
				if err := h.store.Pool().QueryRow(t.Context(), `select id, payload->>'task' from outbox
					where issue = $1 and kind = 'supervise' and payload->>'deliveredReview' = 'true' and id > $2`, assignedIssue, row).Scan(&replacement, &replacementTask); err != nil {
					t.Fatalf("same-head replacement produced no new review entry: %v", err)
				}
				machine, found := h.supervisor.Machine(reviewer.token)
				if !found {
					t.Fatal("the original reviewer claim disappeared")
				}
				if retired, err := machine.RetireStoppedTask(t.Context(), phase.Reviewing, 1, entry); err != nil || !retired {
					t.Fatalf("retire the original review's pending delivery: %t, %v", retired, err)
				}
				hold(replacement, replacement, replacementTask)
				repeated := submitReview(h, review)
				refused(t, repeated, http.StatusConflict, "REVIEW_ASSIGNMENT_NOT_SERVED")
				if len(github.creates()) != 1 {
					t.Fatalf("an old session given the replacement posted another review: %d %s, %d GitHub reviews",
						repeated.Code, repeated.Body, len(github.creates()))
				}
			}
			if got := passes(); got != 0 {
				t.Fatalf("review receipt manufactured %d passes before handoff", got)
			}
			reports(nil)
			if tc.authorAtHandoff {
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					tag, err := tx.Exec(ctx, `update plan_steps set agent = 'reviewer' where issue = $1
						and generation = 1 and task = $2 and position = 1`, assignedIssue, plan.DefaultTask)
					if err == nil && tag.RowsAffected() != 1 {
						t.Fatalf("change recorded authorship for the in-flight review: updated %d implementation steps", tag.RowsAffected())
					}
					return err
				})
			}
			report := HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "Reviewed delivered code", Commit: readHead, Report: reviewer.report("review", 1)}
			if tc.name == "mixed_targets_named_failure" {
				report.FailedTasks = []string{"dependency"}
			}
			answered := h.complete(report)
			switch {
			case tc.pass || tc.fail:
				if answered.Code != http.StatusOK {
					t.Fatalf("report the review: %d %s", answered.Code, answered.Body)
				}
			case tc.authorAtHandoff:
				refused(t, answered, http.StatusConflict, "ASSIGNED_REVIEW_NOT_INDEPENDENT")
			case tc.withoutReceipt:
				refused(t, answered, http.StatusConflict, "ASSIGNED_REVIEW_RECEIPT_REQUIRED")
			default:
				refused(t, answered, http.StatusConflict, "REVIEW_ASSIGNMENT_STALE")
			}
			var dispatchRecord string
			if tc.replay {
				if len(h.handoffs.written) != 1 {
					t.Fatalf("first handoff created %d Dispatch records, want one", len(h.handoffs.written))
				}
				first := h.handoffs.written[0]
				dispatchRecord = first.record.ID
				if first.issue != assignedIssue || first.phase != "review" || first.session != reviewer.session ||
					first.body != report.Report || dispatchRecord == "" || first.record.Version != 1 {
					t.Fatalf("first handoff stored the wrong Dispatch record: %+v", first)
				}
				held := h.stored(reviewer.token)
				if !a.ServedBy(held, reviewer.session) {
					generation, served := held.ServingAt(a.Generation, phase.Reviewing, claim.RoleReviewer)
					t.Fatalf("after handoff the reviewer serves generation %d, entry %d, session %s; want the original generation %d, entry %d, session %s",
						generation, served, held.Session, a.Generation, entry, reviewer.session)
				}
				if issue := readIssue(t, h, assignedIssue); tc.fail && (issue.Generation != 2 || issue.NextChange != 2) {
					t.Fatalf("the rejection should already have started its correction before the retry: %+v", issue)
				}
				var replacement *record.ReviewAssignment
				if queuedRetry {
					changeInput(true)
					if second := assign(); second.Code != http.StatusOK {
						t.Fatalf("assign the changed inputs after the first report: %d %s", second.Code, second.Body)
					}
					replacement = reviewAssignmentOf(t, h, assignedIssue)
					held = h.stored(reviewer.token)
					if replacement == nil || replacement.Delivered == nil || replacement.Delivered.Entry <= entry ||
						replacement.Delivered.Worker != reviewer.token || replacement.ServedBy(held, reviewer.session) ||
						!a.ServedBy(held, reviewer.session) {
						t.Fatalf("want a new queued assignment while the reviewer still serves entry %d: %+v", entry, replacement)
					}
				}
				if repeat := h.complete(report); repeat.Code != answered.Code || repeat.Body.String() != answered.Body.String() {
					t.Errorf("assigned handoff replay = %d %q, want original %d %q",
						repeat.Code, repeat.Body, answered.Code, answered.Body)
				}
				if repeat := submitReview(h, review); repeat.Code != submission.Code || repeat.Body.String() != submissionBody {
					t.Errorf("assigned submit replay = %d %q, want original %d %q",
						repeat.Code, repeat.Body, submission.Code, submissionBody)
				}
				changedReport := report
				changedReport.Report = `{"summary":"Changed review report"}`
				refused(t, h.complete(changedReport), http.StatusConflict, "HANDOFF_RETRY_CHANGED")
				changedReport = report
				changedReport.Summary = "Changed completion summary"
				refused(t, h.complete(changedReport), http.StatusConflict, "HANDOFF_RETRY_CHANGED")
				changedReport = report
				changedReport.FailedTasks = []string{plan.DefaultTask}
				refused(t, h.complete(changedReport), http.StatusConflict, "HANDOFF_RETRY_CHANGED")
				changedReport = report
				changedReport.Commit = pushedSHA
				refused(t, h.complete(changedReport), http.StatusConflict, "REVIEW_ASSIGNMENT_STALE")
				originalBody := review["body"]
				review["body"] = "Changed review submission"
				refused(t, submitReview(h, review), http.StatusConflict, "REVIEW_ASSIGNMENT_STALE")
				review["body"] = originalBody
				review["head"] = pushedSHA
				refused(t, submitReview(h, review), http.StatusConflict, "REVIEW_HEAD_MOVED")
				review["head"] = readHead
				originalPull := review["pullRequest"]
				review["pullRequest"] = ReviewPullRequest{Repo: assignedRepo, Number: 43}
				refused(t, submitReview(h, review), http.StatusConflict, "REVIEW_PULL_REQUEST_NOT_ASSIGNED")
				review["pullRequest"] = originalPull
				if replacement != nil {
					queuedEntry := replacement.Delivered.Entry
					machine, found := h.supervisor.Machine(reviewer.token)
					if !found {
						t.Fatal("the original reviewer claim disappeared")
					}
					if retired, err := machine.RetireStoppedTask(t.Context(), phase.Reviewing, 1, entry); err != nil || !retired {
						t.Fatalf("retire the reported entry %d: %t, %v", entry, retired, err)
					}
					hold(queuedEntry, queuedEntry, task)
					refused(t, h.complete(report), http.StatusConflict, "REVIEW_ASSIGNMENT_STALE")
					refused(t, submitReview(h, review), http.StatusConflict, "REVIEW_ASSIGNMENT_NOT_SERVED")
					if saved := reviewAssignmentOf(t, h, assignedIssue); !reflect.DeepEqual(saved, replacement) {
						t.Fatalf("the request for entry %d changed the new assignment: before %+v, after %+v", entry, replacement, saved)
					}
				}
				if writes := h.handoffs.written; len(writes) != 1 || !reflect.DeepEqual(writes[0], first) {
					t.Fatalf("replaying or changing the handoff changed its Dispatch record: %+v", writes)
				}
				if len(github.creates()) != 1 {
					t.Fatalf("replaying the review posted %d GitHub reviews", len(github.creates()))
				}
			}
			if withoutMergeTime || tc.replay {
				var receipts, matched int
				reportVerdict := "pass"
				if tc.fail {
					reportVerdict = "fail"
				}
				err := h.store.Pool().QueryRow(t.Context(), `select
					(select count(*) from submitted_reviews where issue = $1), count(*)
					from assigned_review_reports r join submitted_reviews s using (entry, issue, repo, number, head, session, review_id)
					where r.issue = $1 and r.generation = 1 and r.repo = $2 and r.number = 42 and r.head = $3
					and r.session = $4 and r.entry = $5 and r.review_id = $6 and r.verdict = $7 and s.claim = $8
					and s.event = $9 and ($10 = '' or r.handoff = $10)`, assignedIssue, assignedRepo, headSHA,
					reviewer.session, entry, reviewID, reportVerdict, string(reviewer.token), verdict, dispatchRecord).Scan(&receipts, &matched)
				if err != nil || receipts != 1 || matched != 1 {
					t.Fatalf("handoff must use GitHub review %d at %s from session %s and entry %d with Dispatch record %q: %d receipts, %d matched to report, %v",
						reviewID, headSHA, reviewer.session, entry, dispatchRecord, receipts, matched, err)
				}
			}
			if got := defects(); (tc.fail && got != 1) || (!tc.fail && got != 0) {
				t.Fatalf("stored defects = %d; genuine failure %t", got, tc.fail)
			}
			switch {
			case tc.pass:
				reports([]string{"pass:" + headSHA})
			case tc.fail:
				reports([]string{"fail:" + headSHA})
			default:
				reports(nil)
			}
			if queuedRetry {
				return
			}
			if mixed && tc.pass {
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					issue, err := records.Issue(ctx, tx, assignedIssue)
					if err != nil {
						return err
					}
					stored, err := records.Plan(ctx, tx, assignedIssue, 1)
					if err != nil {
						return err
					}
					for _, target := range []struct {
						task, head string
						want       bool
					}{{"dependency", sideHead, true}, {plan.DefaultTask, headSHA, false}} {
						got, err := record.AssignedReviewStands(ctx, records, tx, *issue, stored, target.task, target.head)
						if err != nil {
							return err
						}
						if got != target.want {
							t.Errorf("assigned pass for %s at %s = %t, want %t", target.task, target.head, got, target.want)
						}
					}
					return nil
				})
				applyAssignedCheck(t, h, engine, true)
				standing(true, false)
				return
			}
			if tc.pass {
				standing(false, false)
				if tc.name == "ordinary_after_report" {
					if next := assignPull(43, nextSideHead); next.Code != http.StatusOK {
						t.Fatalf("assign an ordinary review after the independent pass: %d %s", next.Code, next.Body)
					}
					if saved := reviewAssignmentOf(t, h, assignedIssue); saved == nil || saved.Delivered != nil ||
						saved.Number != 43 || saved.Head != nextSideHead {
						t.Fatalf("the ordinary assignment was not stored at pull 43 and head %s: %+v", nextSideHead, saved)
					}
				}
				applyAssignedCheck(t, h, engine, true)
				standing(false, true)
			} else if tc.fail {
				applyAssignedCheck(t, h, engine, true)
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					issue, err := records.Issue(ctx, tx, assignedIssue)
					if err != nil {
						return err
					}
					if issue == nil || issue.Generation != 2 || issue.NextChange != 2 || issue.NextChangeFollows != 42 ||
						issue.NextChangeFollowsRepo != assignedRepo || issue.Merge.SHA != assignedMerge || issue.Merge.Head != headSHA ||
						issue.Phase == phase.Done || issue.ClosedOnChecksAt != nil {
						t.Fatalf("the failed review must carry a correction on the original merge without closing it: %+v", issue)
					}
					stored, err := records.Plan(ctx, tx, assignedIssue, 1)
					if err != nil {
						return err
					}
					if stored == nil {
						t.Fatal("the correction removed the original plan")
					}
					task, found := stored.TaskOf(plan.DefaultTask)
					if !found || task.ID != delivered.ID || task.Place != delivered.Place || task.State != delivered.State ||
						task.VerifyingOver != delivered.VerifyingOver || len(stored.Steps[plan.DefaultTask]) != 1 {
						t.Fatalf("the correction moved the delivered implementation: before %+v, after %+v", delivered, task)
					}
					open, err := records.OpenDefects(ctx, tx, assignedIssue)
					if err != nil {
						return err
					}
					failedHead := headSHA
					if mixed {
						failedHead = sideHead
					}
					if len(open) != 1 || open[0].Kind != record.DefectKindDefect || open[0].Role != claim.RoleReviewer ||
						open[0].Head != failedHead || open[0].Generation != 1 || open[0].CarriedBy != 2 {
						t.Fatalf("the correction carries defects %+v, want one reviewer defect at its assigned target head %s from generation 1", open, failedHead)
					}
					return nil
				})
				if got := passes(); got != 0 {
					t.Fatalf("the failed review recorded %d passes", got)
				}
			} else {
				applyAssignedCheck(t, h, engine, true)
				standing(true, false)
				if got := passes(); got != 0 {
					t.Fatalf("unqualified report recorded %d passes", got)
				}
			}
		})
	}
}

func requireUnchangedDeliveredAssignment(t *testing.T, h *harness, before *record.ReviewAssignment) {
	t.Helper()
	after := reviewAssignmentOf(t, h, assignedIssue)
	if !reflect.DeepEqual(after, before) {
		t.Errorf("the assignment changed on retry: before %+v, after %+v", before, after)
	}
	if starts := deliveredReviewStarts(t, h); starts != 1 {
		t.Errorf("delivered review starts = %d, want the original start only", starts)
	}
}

func deliveredReviewStarts(t *testing.T, h *harness) int {
	t.Helper()
	var starts int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'deliveredReview' = 'true'`, assignedIssue).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	return starts
}

func TestParkedDeliveredReviewCannotBeAssigned(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			h := newHarness(t)
			assignedDeliveredFixture(t, h, "implementer", assignedIssue, "", false)
			architect := newLiveClaim(t, h, assignedIssue, claim.RoleArchitect)
			recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				issue, err := records.Issue(ctx, tx, assignedIssue)
				if err != nil {
					return err
				}
				if issue == nil || issue.Phase != phase.Verifying || issue.Merge.SHA != assignedMerge {
					t.Fatalf("the issue is not verifying its recorded merge %s: %+v", assignedMerge, issue)
				}
				_, err = tx.Exec(ctx, `update issues set status = $2, dispatch_status = $2 where key = $1`, assignedIssue, status)
				return err
			})
			seen := h.request(http.MethodPost, reviewAssignRoute, ReviewAssignRequest{
				GrantID: architect.grant(t), Issue: assignedIssue, Repo: assignedRepo, PullRequest: 42, Head: headSHA,
			}, nil)
			if saved := reviewAssignmentOf(t, h, assignedIssue); saved != nil {
				t.Errorf("assignment for parked issue was saved: %+v", saved)
			}
			if starts := deliveredReviewStarts(t, h); starts != 0 {
				t.Errorf("assignment for parked issue queued %d starts", starts)
			}
			body := seen.Body.String()
			refused(t, seen, http.StatusConflict, "ASSIGNED_REVIEW_NOT_RUNNABLE")
			if !strings.Contains(body, status) {
				t.Errorf("the refusal does not identify the issue status %q: %s", status, body)
			}
		})
	}
}

func TestAssignedDeliveredReviewRefusesALingeringTree(t *testing.T) {
	t.Parallel()
	const tree = "LEGION-207"
	h := newHarness(t)
	architect := newLiveClaim(t, h, tree, claim.RoleArchitect)
	assignedDeliveredFixture(t, h, "implementer", tree, "", false)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		root, err := records.Issue(ctx, tx, tree)
		if err != nil {
			return err
		}
		if root == nil || root.Phase != phase.Done || !root.Lingers() {
			t.Fatalf("the root is not done and lingering: %+v", root)
		}
		child, err := records.Issue(ctx, tx, assignedIssue)
		if err != nil {
			return err
		}
		if child == nil || child.Tree != tree || child.Phase != phase.Verifying ||
			child.Merge.SHA != assignedMerge || child.Merge.Head != headSHA || child.ClosedOnChecksAt != nil {
			t.Fatalf("the child is not verifying its observed merge under %s: %+v", tree, child)
		}
		var wait record.StoredWait
		if err := json.Unmarshal(child.CloseWait, &wait); err != nil {
			return err
		}
		if !slices.Equal(wait.IndependentPassesOwed, []string{plan.DefaultTask}) {
			t.Fatalf("the child owes independent passes %v, want only %s", wait.IndependentPassesOwed, plan.DefaultTask)
		}
		return nil
	})

	seen := h.request(http.MethodPost, reviewAssignRoute, ReviewAssignRequest{
		GrantID: architect.grant(t), Issue: assignedIssue, Repo: assignedRepo, PullRequest: 42, Head: headSHA,
	}, nil)
	refused(t, seen, http.StatusConflict, "TREE_LINGERING")
	if assigned := reviewAssignmentOf(t, h, assignedIssue); assigned != nil {
		t.Fatalf("the refusal left an assignment for %s: %+v", assignedIssue, assigned)
	}
	var starts int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'deliveredReview' = 'true'`, assignedIssue).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if starts != 0 {
		t.Fatalf("the refusal left %d assigned review starts for %s", starts, assignedIssue)
	}
}

func assignedDeliveredFixture(t *testing.T, h *harness, author claim.Agent, tree string, inputAuthor claim.Agent, withoutMergeTime bool) (*workflow.Engine, *reviewGitHub) {
	t.Helper()
	h.handoffs = &statusRecorder{}
	github := newReviewGitHub(t)
	githubServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/"+assignedRepo+"/pulls/42" {
			_, _ = fmt.Fprintf(w, `{"number":42,"state":"closed","merged":true,"merge_commit_sha":%q,"head":{"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}`,
				assignedMerge, headSHA, assignedRepo, assignedRepo)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/repos/"+assignedRepo+"/pulls/43" {
			_, _ = fmt.Fprintf(w, `{"number":43,"state":"open","head":{"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}`,
				nextSideHead, assignedRepo, assignedRepo)
			return
		}
		proxy := r.Clone(r.Context())
		proxy.URL.Scheme, proxy.URL.Host, proxy.RequestURI = "http", strings.TrimPrefix(github.url, "http://"), ""
		response, err := http.DefaultClient.Do(proxy)
		if err != nil {
			t.Error(err)
			http.Error(w, "test GitHub proxy failed", http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		for k, v := range response.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}))
	t.Cleanup(githubServer.Close)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, ReviewAppLogin: owedReviewApp}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	h.handler = NewServer("127.0.0.1", 8437, Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
		DispatchProject: testDispatchProject, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Completions: coreRunner(h.store.Pool(), records, engine), Dispatch: h.handoffs,
		Tokens: reviewTokens{}, GitHubAPI: githubServer.URL}).Handler
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		now := time.Now().Add(-time.Hour).UTC()
		issue := record.Issue{Key: assignedIssue, Repo: assignedRepo, GitHubRepo: assignedRepo, DefaultBranch: "main", Tree: tree,
			Project: testProject, Title: assignedIssue, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"}
		if tree != assignedIssue {
			until := time.Now().Add(time.Hour)
			root := record.Issue{Key: tree, Tree: tree, Project: testProject, Title: tree, Generation: 1,
				Repo: assignedRepo, GitHubRepo: assignedRepo, DefaultBranch: "main",
				Status: "done", DispatchStatus: "done", LingerUntil: &until}
			if _, err := recordtest.SeedAt(ctx, tx, records, root, phase.Done); err != nil {
				return err
			}
			issue.Parent = &tree
		}
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		planner, err := claim.NewToken(testProject, assignedIssue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		tasks := []record.PlanTask{{Issue: assignedIssue, Generation: 1, Task: plan.DefaultTask,
			BlockID: "implementation", PlanVersion: 1, BlockText: "Work.", Merges: true, State: record.TaskWaiting}}
		steps := []record.PlanStep{{Issue: assignedIssue, Generation: 1, Task: plan.DefaultTask, Position: 1,
			Role: string(claim.RoleImplementer), Agent: author, Type: plan.TypeImplementation}}
		if inputAuthor != "" {
			tasks[0].Needs = []string{"dependency"}
			tasks[0].State, tasks[0].Place = record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge}
			tasks = append(tasks, record.PlanTask{Issue: assignedIssue, Generation: 1, Task: "dependency",
				BlockID: "dependency", PlanVersion: 1, BlockText: "Input.", State: record.TaskPassed,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps = append(steps, record.PlanStep{Issue: assignedIssue, Generation: 1, Task: "dependency", Position: 1,
				Role: "implementation-input", Agent: inputAuthor, Type: plan.TypeImplementation})
		}
		if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: assignedIssue, Generation: 1, Version: 1, ArtifactID: "assigned-review-plan",
			Source: record.PlanSourceOwner, GivenBy: planner, GivenAt: now}, tasks, steps); err != nil {
			return err
		}
		if _, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Merging); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, assignedIssue, 1, tree, now, true); err != nil {
			return err
		}
		branch := claim.IssueBranch(assignedIssue)
		source := pushedSHA
		var inputs map[string]string
		if inputAuthor != "" {
			owner, err := recordtest.TaskOf(ctx, tx, records, assignedIssue, 1, plan.DefaultTask)
			if err != nil {
				return err
			}
			branch, err = records.AssignTaskBranch(ctx, tx, owner)
			if err != nil {
				return err
			}
			if err := records.SetPassedHead(ctx, tx, assignedIssue, 1, "dependency", sideHead); err != nil {
				return err
			}
			source = headSHA
			inputs = map[string]string{"dependency": sideHead}
		}
		if err := records.SetPassedHead(ctx, tx, assignedIssue, 1, plan.DefaultTask, source); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, assignedIssue, 1, plan.DefaultTask, source, inputs); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: assignedIssue, Task: plan.DefaultTask, Repo: assignedRepo, Number: 42,
			Branch: branch, Base: "main", State: record.PullRequestOpen, HeadSHA: pushedSHA, Failing: []string{}})
	})
	merge := intake.PullRequestMerged{Repo: assignedRepo, Number: 42, HeadSHA: headSHA, MergeSHA: assignedMerge, Base: "main"}
	if !withoutMergeTime {
		merge.MergedAt = time.Now().UTC()
	}
	applyEntryFact(t, h, engine, "assigned-observed-merge", merge)
	applyAssignedCheck(t, h, engine, false)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		runs, err := records.OpenRuns(ctx, tx, []string{assignedIssue})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Role == claim.RoleReviewer || run.Role == claim.RoleTester {
				t.Fatalf("old reporter still open: %+v", run)
			}
		}
		return nil
	})
	return engine, github
}

func applyAssignedCheck(t *testing.T, h *harness, engine *workflow.Engine, pass bool) {
	t.Helper()
	answer := dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}
	if pass {
		answer = dispatch.PassStands{Answer: dispatch.PassStandsYes}
	}
	applyEntryFact(t, h, engine, fmt.Sprintf("assigned-verification-%t", pass), intake.CloseChecksRead{Issue: assignedIssue, Generation: 1,
		ReadAt: time.Now().Add(time.Minute).UTC(), Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: assignedIssue,
			VerificationArtifactID: "verification", Checks: []dispatch.CheckBlock{{BlockID: "after-delivery", ArtifactID: "verification", When: dispatch.CheckAfterMerge,
				ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: assignedMerge}}, PassStands: answer}}}}})
}
