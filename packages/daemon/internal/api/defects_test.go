package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const defectHead = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d90"

const defectText = "The retry never stops: internal/retry/loop.go:42 loops after the budget ends."

func reportDefectAs(h *harness, grant, issue, text, head, check string) *httptest.ResponseRecorder {
	body := map[string]any{"grantId": grant, "issue": issue, "defect": text, "head": head}
	if check != "" {
		body["check"] = check
	}
	return h.request(http.MethodPost, "/legion/v1/defects/report", body, nil)
}

func withdrawDefectAs(h *harness, grant, issue, defect, reason string) *httptest.ResponseRecorder {
	return h.request(http.MethodPost, "/legion/v1/defects/withdraw",
		map[string]any{"grantId": grant, "issue": issue, "defect": defect, "reason": reason}, nil)
}

type defectAnswer struct {
	Defect     string  `json:"defect"`
	State      string  `json:"state"`
	NextChange *uint64 `json:"nextChange"`
}

func answeredDefect(t *testing.T, recorder *httptest.ResponseRecorder) defectAnswer {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var answer defectAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body, err)
	}
	return answer
}

func setIssueColumns(t *testing.T, h *harness, key, set string, args ...any) {
	t.Helper()
	if _, err := h.store.Pool().Exec(context.Background(), "update issues set "+set+" where key = $1", append([]any{key}, args...)...); err != nil {
		t.Fatalf("set %s of %s: %v", set, key, err)
	}
}

func mergedWithItsMergerAtWork(t *testing.T, h *harness, handlers []intake.Handler, merger claim.Token) {
	t.Helper()
	standAtTheMerge(t, h, merger)
	mergeThePullRequest(t, h, handlers)
	setIssueColumns(t, h, statusRoot, "merger_completion_owed = true")
}

func standAtTheMerge(t *testing.T, h *harness, merger claim.Token) {
	t.Helper()
	acceptPhase(t, h, statusRoot, phase.Merging)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: statusRoot, Role: claim.RoleMerger, Claim: merger}); err != nil {
			return err
		}
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: statusRoot, Repo: "acme/widgets",
			Number: 42, Branch: "legion/" + statusRoot, Base: "main", HeadSHA: defectHead, Failing: []string{}})
	}); err != nil {
		t.Fatalf("stand %s at its merge: %v", statusRoot, err)
	}
	seedEntryRun(t, h, statusRoot, claim.RoleMerger, record.RunEntry{Entry: 1, Task: "Merge pull request #42."})
}

func mergeThePullRequest(t *testing.T, h *harness, handlers []intake.Handler) {
	t.Helper()
	var engine *workflow.Engine
	for _, handler := range handlers {
		if e, ok := handler.(*workflow.Engine); ok {
			engine = e
		}
	}
	if engine == nil {
		t.Fatal("no workflow engine among the handlers")
	}
	takeTheMerge(t, h, engine, statusRoot, "default", 42, time.Date(2026, 11, 27, 6, 0, 0, 0, time.UTC))
	if at := issuePhaseOf(t, h, statusRoot); at != phase.Verifying {
		t.Fatalf("%s after its merge stands in %s, want verifying", statusRoot, at)
	}
}

func takeTheMerge(t *testing.T, h *harness, engine *workflow.Engine, key, task string, number int, mergedAt time.Time) {
	t.Helper()
	if _, err := h.store.Pool().Exec(context.Background(), `update pull_requests set state = 'merged', merge_sha = $3, merged_at = $4
		where repo = 'acme/widgets' and number = $1 and issue = $2`, number, key, strings.Repeat("c", 40), mergedAt); err != nil {
		t.Fatalf("record the merge of #%d: %v", number, err)
	}
	if err := store.TransactScoped(engine.OpenFact(context.Background()), h.store.Pool(), "the test's merge take", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		return engine.TakeMerge(ctx, tx, *issue, task, "acme/widgets", number, true)
	}); err != nil {
		t.Fatalf("take the merge of #%d for %s: %v", number, key, err)
	}
}

func issuePhaseOf(t *testing.T, h *harness, key string) phase.Phase {
	t.Helper()
	var at phase.Phase
	if err := h.store.Pool().QueryRow(context.Background(), "select phase from issues where key = $1", key).Scan(&at); err != nil {
		t.Fatalf("read the phase of %s: %v", key, err)
	}
	return at
}

type defectRow struct {
	id         int64
	generation int64
	kind       string
	text       string
	role       string
	head       string
	check      string
	withdrawn  bool
	reason     string
}

func defectRows(t *testing.T, h *harness, issue string) []defectRow {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select id, generation, kind, text, role, head, check_block,
		withdrawn_at is not null, coalesce(withdraw_reason, '') from defects where issue = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the defects of %s: %v", issue, err)
	}
	defer rows.Close()
	var got []defectRow
	for rows.Next() {
		var row defectRow
		if err := rows.Scan(&row.id, &row.generation, &row.kind, &row.text, &row.role, &row.head, &row.check, &row.withdrawn, &row.reason); err != nil {
			t.Fatalf("scan a defect of %s: %v", issue, err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the defects of %s: %v", issue, err)
	}
	return got
}

func seedDefect(t *testing.T, h *harness, defect record.Defect) int64 {
	t.Helper()
	var id int64
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = record.NewStore().PutDefect(ctx, tx, defect)
		return err
	}); err != nil {
		t.Fatalf("seed a defect of %s: %v", defect.Issue, err)
	}
	return id
}

func noticesOfKindOn(t *testing.T, h *harness, issue, kind string) int {
	t.Helper()
	var count int
	if err := h.store.Pool().QueryRow(context.Background(),
		"select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = $2", issue, kind).Scan(&count); err != nil {
		t.Fatalf("count the %s notices of %s: %v", kind, issue, err)
	}
	return count
}

func closeWaitRequestsOn(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	var open []record.Defect
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = record.NewStore().OpenDefects(ctx, tx, issue)
		return err
	}); err != nil {
		t.Fatalf("read the open defects of %s: %v", issue, err)
	}
	return record.CloseWaitOf(record.CloseFacts{Defects: open}).Requests
}

const (
	unmergedHead = "9bfc4c5b6e8c4f95207a3adb191d7ac7c407c443"
	movedHead    = "1bd1c08c365291632b0634784a28415b1c62c11f"
)

func seedCarriedUnmergedHead(t *testing.T, h *harness) string {
	t.Helper()
	id := seedDefect(t, h, record.Defect{Issue: statusRoot, Generation: 1, Kind: record.DefectKindUnmergedHead, CarriedBy: 1,
		Head: unmergedHead, UnmergedTask: "default", ReportedAt: time.Date(2026, 11, 27, 5, 0, 0, 0, time.UTC),
		Text: "task default passed at " + unmergedHead + ", which no merged head holds: this change carries that head as its input, so its work is not lost."})
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().MergeDefects(ctx, tx, statusRoot, 1, time.Date(2026, 11, 27, 6, 0, 0, 0, time.UTC))
	}); err != nil {
		t.Fatalf("merge the change that carries reason %d: %v", id, err)
	}
	if heads := carriedUnmergedHeadsOf(t, h); len(heads) != 1 || heads[0].Head != unmergedHead {
		t.Fatalf("premise: the carried unmerged heads of %s are %+v, want %s alone", statusRoot, heads, unmergedHead)
	}
	return strconv.FormatInt(id, 10)
}

func carriedUnmergedHeadsOf(t *testing.T, h *harness) []record.UnmergedHead {
	t.Helper()
	var heads []record.UnmergedHead
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		heads, err = record.NewStore().CarriedUnmergedHeads(ctx, tx, statusRoot, 1)
		return err
	}); err != nil {
		t.Fatalf("read the carried unmerged heads of %s: %v", statusRoot, err)
	}
	return heads
}

func seedHeadPullRequest(t *testing.T, h *harness, number int, state record.PullRequestState, head string) {
	t.Helper()
	pr := record.PullRequest{State: state, Issue: statusRoot, Repo: "acme/widgets", Number: number,
		Branch: fmt.Sprintf("legion/%s-%d", statusRoot, number), Base: "main", HeadSHA: head, Failing: []string{}}
	if state == record.PullRequestMerged {
		pr.MergeSHA, pr.MergedAt = strings.Repeat("c", 40), time.Date(2026, 11, 27, 4, 0, 0, 0, time.UTC)
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, pr)
	}); err != nil {
		t.Fatalf("record pull request #%d of %s: %v", number, statusRoot, err)
	}
}

func seedRunAt(t *testing.T, h *harness, task string, generation, number int, commit string) {
	t.Helper()
	if _, err := h.store.Pool().Exec(context.Background(), `insert into step_starts (issue, generation, task, kind, attempt, claim,
		started_at, run, entry, branch, role, pr_repo, pr_number, end_commit)
		values ($1, $2, $3, 'step', row(1, 9)::retained_attempt, 'legion-test-legion-208-implementer', now(), 'ended', 1, $4,
			'implementer', 'acme/widgets', $5, $6)`, statusRoot, generation, task, fmt.Sprintf("legion/%s-%d", statusRoot, number), number, commit); err != nil {
		t.Fatalf("record the run of task %s of %s in generation %d that ended at %s on #%d: %v", task, statusRoot, generation, commit, number, err)
	}
}

func seedRunEndedAt(t *testing.T, h *harness, number int, commit string) {
	t.Helper()
	seedRunAt(t, h, "default", 1, number, commit)
}

func showDispatchPulls(statuses *statusRecorder, attempts []dispatch.WorkflowAttempt, pulls ...dispatch.WorkflowPull) {
	statuses.workflows = map[string]dispatch.WorkflowSnapshot{statusRoot: {Attempts: attempts, PullRequests: pulls}}
}

func dispatchPull(number int, state, head string) dispatch.WorkflowPull {
	return dispatch.WorkflowPull{Repository: "acme/widgets", Number: number, Head: head, State: state, Base: "main"}
}

func renamedPull(repo string, number int, state, head string) dispatch.WorkflowPull {
	pull := dispatchPull(number, state, head)
	pull.Repository, pull.RepositoryID, pull.PullID = repo, 7, 9
	return pull
}

func reportedAttempt(task string, number int, commit string) dispatch.WorkflowAttempt {
	return dispatch.WorkflowAttempt{ID: fmt.Sprintf("attempt-%s-%d", task, number), Task: task, TaskKey: task,
		Report: &report.Receipt{Facts: report.Facts{Commit: commit, PullRequest: &report.ResultPullRequest{Repository: "acme/widgets", Number: number}}}}
}

func TestReportDefectAnswersEachCase(t *testing.T) {
	t.Parallel()

	t.Run("the implementer in retro records the defect and moves no phase", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		acceptPhase(t, h, statusRoot, phase.Retro)
		implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
		answer := answeredDefect(t, reportDefectAs(h, implementer.grant(t), statusRoot, defectText, defectHead, ""))
		if answer.State != "recorded" || answer.Defect == "" || answer.NextChange == nil || *answer.NextChange != 2 {
			t.Fatalf("answer = %+v, want state recorded, an id and nextChange 2", answer)
		}
		if at := issuePhaseOf(t, h, statusRoot); at != phase.Retro {
			t.Fatalf("%s after the report stands in %s, want retro: the call moves no phase", statusRoot, at)
		}
		rows := defectRows(t, h, statusRoot)
		if len(rows) != 1 || strconv.FormatInt(rows[0].id, 10) != answer.Defect || rows[0].kind != "defect" || rows[0].text != defectText ||
			rows[0].role != "implementer" || rows[0].head != defectHead || rows[0].generation != 1 {
			t.Fatalf("defects = %+v, want the one defect %s of generation 1 the implementer reported at %s", rows, answer.Defect, defectHead)
		}
		if got := noticesOfKindOn(t, h, statusRoot, "defect-reported"); got != 1 {
			t.Fatalf("defect-reported notices = %d, want 1 to the owning architect", got)
		}

		again := answeredDefect(t, reportDefectAs(h, implementer.grant(t), statusRoot, "  The retry never stops:\n internal/retry/loop.go:42   loops after the budget ends.  ", defectHead, ""))
		if again.State != "same" || again.Defect != answer.Defect {
			t.Fatalf("the second report of the text = %+v, want state same naming %s", again, answer.Defect)
		}
		if rows := defectRows(t, h, statusRoot); len(rows) != 1 {
			t.Fatalf("defects after the second report = %+v, want still one", rows)
		}
	})

	t.Run("the merger in merging records the defect", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		acceptPhase(t, h, statusRoot, phase.Merging)
		merger := newLiveClaim(t, h, statusRoot, claim.RoleMerger)
		if answer := answeredDefect(t, reportDefectAs(h, merger.grant(t), statusRoot, defectText, defectHead, "")); answer.State != "recorded" {
			t.Fatalf("answer = %+v, want recorded", answer)
		}
		if at := issuePhaseOf(t, h, statusRoot); at != phase.Merging {
			t.Fatalf("%s after the report stands in %s, want merging", statusRoot, at)
		}
	})

	t.Run("the merger in verifying before its completion lands records the defect", func(t *testing.T) {
		t.Parallel()
		h, handlers, _ := statusHarness(t)
		merger := newLiveClaim(t, h, statusRoot, claim.RoleMerger)
		mergedWithItsMergerAtWork(t, h, handlers, merger.token)
		if answer := answeredDefect(t, reportDefectAs(h, merger.grant(t), statusRoot, defectText, defectHead, "")); answer.State != "recorded" {
			t.Fatalf("answer = %+v, want recorded", answer)
		}
		if at := issuePhaseOf(t, h, statusRoot); at != phase.Verifying {
			t.Fatalf("%s after the report stands in %s, want verifying", statusRoot, at)
		}
	})

	t.Run("the merger in verifying after its completion landed is refused", func(t *testing.T) {
		t.Parallel()
		h, handlers, _ := statusHarness(t)
		merger := newLiveClaim(t, h, statusRoot, claim.RoleMerger)
		mergedWithItsMergerAtWork(t, h, handlers, merger.token)
		result, err := h.applyCompletion("merger-completion", intake.HandoffComplete{Generation: 1, Serving: 1, OwnClaim: true,
			Issue: statusRoot, Role: claim.RoleMerger, Claim: merger.token, Summary: "merged", Commit: defectHead}, handlers...)
		if err != nil || result.Refusal != nil {
			t.Fatalf("the merger's completion in verifying = %+v, %v; want it recorded", result.Refusal, err)
		}
		refused(t, reportDefectAs(h, merger.grant(t), statusRoot, defectText, defectHead, ""), http.StatusForbidden, "DEFECT_CALLER_NOT_ALLOWED")
		if rows := defectRows(t, h, statusRoot); len(rows) != 0 {
			t.Fatalf("defects = %+v, want none", rows)
		}
	})

	t.Run("the owning architect's report naming a check that is a reason joins it", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		setIssue(t, h, statusRoot, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Verifying, "testing" })
		reason := seedDefect(t, h, record.Defect{Issue: statusRoot, Generation: 1, Kind: record.DefectKindCheck, Text: "check c-done failed",
			Check: "c-done", Result: "result-7", ReportedAt: time.Date(2026, 11, 27, 5, 0, 0, 0, time.UTC)})
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		answer := answeredDefect(t, reportDefectAs(h, architect.grant(t), statusRoot, defectText, defectHead, "c-done"))
		if answer.State != "joined" || answer.Defect != strconv.FormatInt(reason, 10) {
			t.Fatalf("answer = %+v, want state joined naming the reason %d", answer, reason)
		}
		if rows := defectRows(t, h, statusRoot); len(rows) != 1 {
			t.Fatalf("defects = %+v, want the one reason", rows)
		}
	})

	t.Run("the owning architect of an issue whose task its owner stopped at its retro records the defect", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		setIssue(t, h, statusRoot, func(issue *record.Issue) {
			issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldTaskStopped}
		})
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		if answer := answeredDefect(t, reportDefectAs(h, architect.grant(t), statusRoot, defectText, defectHead, "")); answer.State != "recorded" {
			t.Fatalf("answer = %+v, want recorded", answer)
		}
		if got := noticesOfKindOn(t, h, statusRoot, "defect-reported"); got != 0 {
			t.Fatalf("defect-reported notices = %d, want none: the architect reported it itself", got)
		}
	})

	for _, tc := range []struct {
		name   string
		at     phase.Phase
		role   claim.Role
		status int
		code   string
	}{
		{"the owning architect in accepting", phase.Accepting, claim.RoleArchitect, http.StatusConflict, "DEFECT_BEFORE_LAST_STEP"},
		{"the implementer in implementing", phase.Implementing, claim.RoleImplementer, http.StatusConflict, "DEFECT_BEFORE_LAST_STEP"},
		{"the tester in retro", phase.Retro, claim.RoleTester, http.StatusForbidden, "DEFECT_CALLER_NOT_ALLOWED"},
		{"the implementer in merging", phase.Merging, claim.RoleImplementer, http.StatusForbidden, "DEFECT_CALLER_NOT_ALLOWED"},
	} {
		t.Run(tc.name+" is refused "+tc.code, func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			acceptPhase(t, h, statusRoot, tc.at)
			caller := newLiveClaim(t, h, statusRoot, tc.role)
			refused(t, reportDefectAs(h, caller.grant(t), statusRoot, defectText, defectHead, ""), tc.status, tc.code)
			if rows := defectRows(t, h, statusRoot); len(rows) != 0 {
				t.Fatalf("defects = %+v, want none", rows)
			}
			if at := issuePhaseOf(t, h, statusRoot); at != tc.at {
				t.Fatalf("%s after the refusal stands in %s, want %s", statusRoot, at, tc.at)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		grant func(t *testing.T, h *harness) string
	}{
		{"the child's implementer naming the root", func(t *testing.T, h *harness) string {
			acceptPhase(t, h, statusChild, phase.Retro)
			implementer := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RoleImplementer)
			return implementer.grant(t)
		}},
		{"the child's architect, an architect of the tree that does not own the root", func(t *testing.T, h *harness) string {
			architect := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RoleArchitect)
			return architect.grant(t)
		}},
		{"the controller", func(t *testing.T, h *harness) string { return controllerGrant(t, h).GrantID }},
	} {
		t.Run(tc.name+" is refused DEFECT_CALLER_NOT_ALLOWED", func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			acceptPhase(t, h, statusRoot, phase.Retro)
			refused(t, reportDefectAs(h, tc.grant(t, h), statusRoot, defectText, defectHead, ""), http.StatusForbidden, "DEFECT_CALLER_NOT_ALLOWED")
			if rows := defectRows(t, h, statusRoot); len(rows) != 0 {
				t.Fatalf("defects = %+v, want none", rows)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		text  string
		head  string
		check string
		code  string
	}{
		{"a blank defect", " \n\t ", defectHead, "", "DEFECT_TEXT_REQUIRED"},
		{"a defect of more blocks than Dispatch holds a body to", strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks), "\n\n"), defectHead, "", "DEFECT_TEXT_TOO_LONG"},
		{"a defect whose canonical JSON exceeds one MiB", strings.Repeat(strings.Repeat("&", 30000)+"\n\n", 7), defectHead, "", "DEFECT_TEXT_TOO_LONG"},
		{"a defect holding a decision block", "The retry never stops.\n\n" + theDecisionBlock + "\n", defectHead, "", "DEFECT_TEXT_DECISION_BLOCK"},
		{"no head", defectText, "", "", "DEFECT_HEAD_REQUIRED"},
		{"a short head", defectText, "4d2f6a0", "", "DEFECT_HEAD_REQUIRED"},
		{"an uppercase head", defectText, strings.ToUpper(defectHead), "", "DEFECT_HEAD_REQUIRED"},
		{"a head of 63 digits", defectText, strings.Repeat("a", 63), "", "DEFECT_HEAD_REQUIRED"},
		{"a check that runs onto a line of its own", defectText, defectHead, "c-done\n## Closed", "DEFECT_CHECK_INVALID"},
		{"a check holding a carriage return, which Dispatch reads as a line of its own", defectText, defectHead, "c-done\r## Closed", "DEFECT_CHECK_INVALID"},
		{"a check longer than a block id", defectText, defectHead, strings.Repeat("c", dispatchbody.MaxBlockIDBytes+1), "DEFECT_CHECK_INVALID"},
	} {
		t.Run(tc.name+" is refused "+tc.code, func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			acceptPhase(t, h, statusRoot, phase.Retro)
			implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
			refused(t, reportDefectAs(h, implementer.grant(t), statusRoot, tc.text, tc.head, tc.check), http.StatusBadRequest, tc.code)
			if rows := defectRows(t, h, statusRoot); len(rows) != 0 {
				t.Fatalf("defects = %+v, want none", rows)
			}
		})
	}

	for _, check := range []string{"q:1", "décision", "a b", "c-done", strings.Repeat("c", dispatchbody.MaxBlockIDBytes)} {
		t.Run("the check "+check+" is a block id the report takes", func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			acceptPhase(t, h, statusRoot, phase.Retro)
			implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
			if answer := answeredDefect(t, reportDefectAs(h, implementer.grant(t), statusRoot, defectText, defectHead, check)); answer.State != "recorded" {
				t.Fatalf("answer = %+v, want recorded", answer)
			}
			if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].check != check {
				t.Fatalf("defects = %+v, want the one defect about %q", rows, check)
			}
		})
	}

	t.Run("a head of a SHA-256 repository is recorded", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		acceptPhase(t, h, statusRoot, phase.Retro)
		implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
		sha256Head := strings.Repeat("c7", 32)
		if answer := answeredDefect(t, reportDefectAs(h, implementer.grant(t), statusRoot, defectText, sha256Head, "")); answer.State != "recorded" {
			t.Fatalf("answer = %+v, want recorded", answer)
		}
		if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].head != sha256Head {
			t.Fatalf("defects = %+v, want the one defect at %s", rows, sha256Head)
		}
	})

	t.Run("a closed issue is refused DEFECT_ISSUE_CLOSED", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		grant := architect.grant(t)
		setIssue(t, h, statusRoot, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Done, "done" })
		refused(t, reportDefectAs(h, grant, statusRoot, defectText, defectHead, ""), http.StatusConflict, "DEFECT_ISSUE_CLOSED")
		if rows := defectRows(t, h, statusRoot); len(rows) != 0 {
			t.Fatalf("defects = %+v, want none", rows)
		}
	})

	t.Run("an issue of a lingering tree is refused TREE_LINGERING", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		acceptPhase(t, h, statusChild, phase.Retro)
		implementer := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RoleImplementer)
		grant := implementer.grant(t)
		setIssueColumns(t, h, statusRoot, "linger_until = $2", time.Now().Add(time.Hour))
		refused(t, reportDefectAs(h, grant, statusChild, defectText, defectHead, ""), http.StatusConflict, "TREE_LINGERING")
		if rows := defectRows(t, h, statusChild); len(rows) != 0 {
			t.Fatalf("defects = %+v, want none", rows)
		}
	})
}

func TestWithdrawDefectAnswersEachCase(t *testing.T) {
	t.Parallel()

	reported := func(t *testing.T) (*harness, string, liveClaim) {
		t.Helper()
		h, _, _ := statusHarness(t)
		acceptPhase(t, h, statusRoot, phase.Retro)
		implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
		answer := answeredDefect(t, reportDefectAs(h, implementer.grant(t), statusRoot, defectText, defectHead, ""))
		return h, answer.Defect, implementer
	}

	t.Run("the owning architect withdraws a reported defect with its reason", func(t *testing.T) {
		t.Parallel()
		h, id, _ := reported(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		answer := answeredDefect(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, "same as 3"))
		if answer.State != "withdrawn" || answer.Defect != id {
			t.Fatalf("answer = %+v, want defect %s withdrawn", answer, id)
		}
		rows := defectRows(t, h, statusRoot)
		if len(rows) != 1 || !rows[0].withdrawn || rows[0].reason != "same as 3" {
			t.Fatalf("defects = %+v, want the one defect withdrawn with its reason", rows)
		}
		if at := issuePhaseOf(t, h, statusRoot); at != phase.Retro {
			t.Fatalf("%s after the withdrawal stands in %s, want retro", statusRoot, at)
		}
	})

	t.Run("the owning architect withdraws a request the controller made with its reason", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		setIssue(t, h, statusRoot, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Verifying, "testing" })
		id := seedDefect(t, h, record.Defect{Issue: statusRoot, Generation: 1, Kind: record.DefectKindRequest, Text: "issue.updated: todo",
			Role: claim.RoleController, ReportedAt: time.Date(2026, 11, 27, 5, 0, 0, 0, time.UTC)})
		request := strconv.FormatInt(id, 10)
		if requests := closeWaitRequestsOn(t, h, statusRoot); len(requests) != 1 || requests[0] != request {
			t.Fatalf("the close of %s waits on the requests %v before the withdrawal, want request %s", statusRoot, requests, request)
		}
		const reason = "the restart asked for no new work"
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		answer := answeredDefect(t, withdrawDefectAs(h, architect.grant(t), statusRoot, request, reason))
		if answer.State != "withdrawn" || answer.Defect != request {
			t.Fatalf("answer = %+v, want request %s withdrawn", answer, request)
		}
		rows := defectRows(t, h, statusRoot)
		if len(rows) != 1 || rows[0].kind != string(record.DefectKindRequest) || !rows[0].withdrawn || rows[0].reason != reason {
			t.Fatalf("defects = %+v, want the one request withdrawn with its reason", rows)
		}
		if requests := closeWaitRequestsOn(t, h, statusRoot); len(requests) != 0 {
			t.Fatalf("the close of %s waits on the requests %v after the withdrawal, want none", statusRoot, requests)
		}
	})

	for _, tc := range []struct {
		name  string
		grant func(t *testing.T, h *harness, implementer liveClaim) string
	}{
		{"a phase worker", func(t *testing.T, _ *harness, implementer liveClaim) string { return implementer.grant(t) }},
		{"the child's architect, an architect of the tree that does not own the root", func(t *testing.T, h *harness, _ liveClaim) string {
			architect := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RoleArchitect)
			return architect.grant(t)
		}},
		{"the controller", func(t *testing.T, h *harness, _ liveClaim) string { return controllerGrant(t, h).GrantID }},
	} {
		t.Run(tc.name+" is refused DEFECT_WITHDRAW_NOT_OWNER", func(t *testing.T) {
			t.Parallel()
			h, id, implementer := reported(t)
			refused(t, withdrawDefectAs(h, tc.grant(t, h, implementer), statusRoot, id, "fixed"), http.StatusForbidden, "DEFECT_WITHDRAW_NOT_OWNER")
			if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].withdrawn {
				t.Fatalf("defects = %+v, want the defect still open", rows)
			}
		})
	}

	for _, tc := range []struct {
		name, reason, code string
	}{
		{"a reason of more blocks than Dispatch holds a body to", strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks), "\n\n"), "DEFECT_REASON_TOO_LONG"},
		{"a reason whose canonical JSON exceeds one MiB", strings.Repeat(strings.Repeat("&", 30000)+"\n\n", 7), "DEFECT_REASON_TOO_LONG"},
		{"a reason holding a decision block", "Fixed by the retro.\n\n" + theDecisionBlock + "\n", "DEFECT_REASON_DECISION_BLOCK"},
	} {
		t.Run(tc.name+" is refused "+tc.code, func(t *testing.T) {
			t.Parallel()
			h, id, _ := reported(t)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, tc.reason), http.StatusBadRequest, tc.code)
			if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].withdrawn {
				t.Fatalf("defects = %+v, want the defect still open", rows)
			}
		})
	}

	for _, id := range []string{"999999", "not-an-id"} {
		t.Run("the id "+id+" is refused DEFECT_NOT_FOUND", func(t *testing.T) {
			t.Parallel()
			h, _, _ := reported(t)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, "fixed"), http.StatusNotFound, "DEFECT_NOT_FOUND")
		})
	}

	for _, kind := range []record.DefectKind{record.DefectKindCheck, record.DefectKindProduction} {
		t.Run("a "+string(kind)+" reason is refused DEFECT_IS_A_CHECK", func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			setIssue(t, h, statusRoot, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Verifying, "testing" })
			reason := record.Defect{Issue: statusRoot, Generation: 1, Kind: kind, Text: "it failed", Check: "c-done",
				ReportedAt: time.Date(2026, 11, 27, 5, 0, 0, 0, time.UTC)}
			if kind == record.DefectKindCheck {
				reason.Result = "result-7"
			}
			id := seedDefect(t, h, reason)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, strconv.FormatInt(id, 10), "wrong check"), http.StatusConflict, "DEFECT_IS_A_CHECK")
			if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].withdrawn {
				t.Fatalf("defects = %+v, want the reason still open", rows)
			}
		})
	}

	t.Run("a defect a merged change carried is refused DEFECT_IN_MERGED_CHANGE", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		setIssue(t, h, statusRoot, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Verifying, "testing" })
		id := seedDefect(t, h, record.Defect{Issue: statusRoot, Generation: 1, Kind: record.DefectKindDefect, Text: defectText,
			Role: claim.RoleMerger, Head: defectHead, ReportedAt: time.Date(2026, 11, 27, 5, 0, 0, 0, time.UTC)})
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			if err := records.CarryDefects(ctx, tx, statusRoot, 2, "", []int64{id}); err != nil {
				return err
			}
			return records.MergeDefects(ctx, tx, statusRoot, 2, time.Date(2026, 11, 27, 6, 0, 0, 0, time.UTC))
		}); err != nil {
			t.Fatalf("merge the change that carried defect %d: %v", id, err)
		}
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, strconv.FormatInt(id, 10), "fixed"), http.StatusConflict, "DEFECT_IN_MERGED_CHANGE")
	})

	t.Run("a request of a person is refused DEFECT_REQUEST_OF_A_PERSON", func(t *testing.T) {
		t.Parallel()
		h, _, _ := statusHarness(t)
		setIssue(t, h, statusRoot, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Verifying, "testing" })
		id := seedDefect(t, h, record.Defect{Issue: statusRoot, Generation: 1, Kind: record.DefectKindRequest, Text: "issue.updated: todo",
			Role: record.RequesterPerson, ReportedAt: time.Date(2026, 11, 27, 5, 0, 0, 0, time.UTC)})
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, strconv.FormatInt(id, 10), "the work is done"), http.StatusConflict,
			"DEFECT_REQUEST_OF_A_PERSON")
		if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].withdrawn {
			t.Fatalf("defects = %+v, want the person's request still open", rows)
		}
	})

	t.Run("a blank reason is refused DEFECT_REASON_REQUIRED", func(t *testing.T) {
		t.Parallel()
		h, id, _ := reported(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, "  \n"), http.StatusBadRequest, "DEFECT_REASON_REQUIRED")
		if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].withdrawn {
			t.Fatalf("defects = %+v, want the defect still open", rows)
		}
	})

	verifyingWithReason := func(t *testing.T, over func(*statusRecorder) dispatch.Client) (*harness, *statusRecorder, string) {
		t.Helper()
		h, _, statuses := statusHarnessOver(t, over)
		setIssue(t, h, statusRoot, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Verifying, "testing" })
		return h, statuses, seedCarriedUnmergedHead(t, h)
	}
	closedOnTheCommit := func(t *testing.T, h *harness, statuses *statusRecorder) {
		t.Helper()
		seedHeadPullRequest(t, h, 51, record.PullRequestClosed, movedHead)
		seedRunEndedAt(t, h, 51, unmergedHead)
		showDispatchPulls(statuses, nil, dispatchPull(51, "closed", movedHead))
	}
	stillLive := func(t *testing.T, h *harness) {
		t.Helper()
		if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].withdrawn {
			t.Fatalf("defects = %+v, want the reason still live", rows)
		}
		if heads := carriedUnmergedHeadsOf(t, h); len(heads) != 1 || heads[0].Head != unmergedHead {
			t.Fatalf("the carried unmerged heads of %s after the refusal are %+v, want %s still held", statusRoot, heads, unmergedHead)
		}
	}
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, h *harness, statuses *statusRecorder)
	}{
		{"whose head in Legion's record is the commit, and which Dispatch shows", func(t *testing.T, h *harness, statuses *statusRecorder) {
			seedHeadPullRequest(t, h, 51, record.PullRequestClosed, unmergedHead)
			showDispatchPulls(statuses, nil, dispatchPull(51, "closed", movedHead))
		}},
		{"that a run of the reason's task named as it ended at the commit, its head moved on past it", closedOnTheCommit},
		{"whose head in Dispatch's record is the commit", func(t *testing.T, _ *harness, statuses *statusRecorder) {
			showDispatchPulls(statuses, nil, dispatchPull(54, "closed", unmergedHead))
		}},
		{"that an attempt of the reason's task reported with the commit in Dispatch's record, which alone records it", func(t *testing.T, _ *harness, statuses *statusRecorder) {
			showDispatchPulls(statuses, []dispatch.WorkflowAttempt{reportedAttempt("default", 53, unmergedHead)}, dispatchPull(53, "closed", movedHead))
		}},
		{"that Dispatch shows closed while Legion's record still shows it open", func(t *testing.T, h *harness, statuses *statusRecorder) {
			seedHeadPullRequest(t, h, 51, record.PullRequestOpen, movedHead)
			seedRunEndedAt(t, h, 51, unmergedHead)
			showDispatchPulls(statuses, nil, dispatchPull(51, "closed", movedHead))
		}},
		{"that a run named at the commit under its old name, which Dispatch shows under that name and its new one, each", func(t *testing.T, h *harness, statuses *statusRecorder) {
			seedRunEndedAt(t, h, 51, unmergedHead)
			showDispatchPulls(statuses, nil, renamedPull("acme/widgets", 51, "closed", unmergedHead), renamedPull("acme/gadgets", 51, "closed", movedHead))
		}},
	} {
		t.Run("the owning architect withdraws an unmerged_head reason whose pull request "+tc.name+" closed without a merge", func(t *testing.T) {
			t.Parallel()
			h, statuses, id := verifyingWithReason(t, nil)
			tc.seed(t, h, statuses)
			const reason = "The pull request of this commit was closed on purpose: its work is not wanted."
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			answer := answeredDefect(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, reason))
			if answer.State != "withdrawn" || answer.Defect != id {
				t.Fatalf("answer = %+v, want reason %s withdrawn", answer, id)
			}
			rows := defectRows(t, h, statusRoot)
			if len(rows) != 1 || rows[0].kind != string(record.DefectKindUnmergedHead) || rows[0].head != unmergedHead ||
				!rows[0].withdrawn || rows[0].reason != reason {
				t.Fatalf("defects = %+v, want the one unmerged_head reason kept on record, withdrawn with the architect's reason", rows)
			}
			if heads := carriedUnmergedHeadsOf(t, h); len(heads) != 0 {
				t.Fatalf("the carried unmerged heads of %s after the withdrawal are %+v, want none: a withdrawn reason holds no done", statusRoot, heads)
			}
			again := answeredDefect(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, "again"))
			if again.State != "withdrawn" || again.Defect != id {
				t.Fatalf("a second withdrawal answered %+v, want reason %s withdrawn", again, id)
			}
			if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].reason != reason {
				t.Fatalf("defects after a second withdrawal = %+v, want the first reason kept", rows)
			}
		})
	}

	const noPullRequest = "Neither Dispatch nor Legion records a pull request that holds the commit"
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, h *harness, statuses *statusRecorder)
		says string
	}{
		{"whose pull request is still open, so it can still merge the commit", func(t *testing.T, h *harness, statuses *statusRecorder) {
			seedHeadPullRequest(t, h, 52, record.PullRequestOpen, unmergedHead)
			showDispatchPulls(statuses, nil, dispatchPull(52, "open", unmergedHead))
		}, "Pull request acme/widgets#52 holds it and is open."},
		{"whose commit one pull request closed and another holds open", func(t *testing.T, h *harness, statuses *statusRecorder) {
			seedHeadPullRequest(t, h, 51, record.PullRequestClosed, movedHead)
			seedRunEndedAt(t, h, 51, unmergedHead)
			seedHeadPullRequest(t, h, 52, record.PullRequestOpen, unmergedHead)
			showDispatchPulls(statuses, nil, dispatchPull(51, "closed", movedHead), dispatchPull(52, "open", unmergedHead))
		}, "Pull request acme/widgets#52 holds it and is open."},
		{"whose pull request Dispatch shows open while Legion's record shows it closed", func(t *testing.T, h *harness, statuses *statusRecorder) {
			closedOnTheCommit(t, h, statuses)
			showDispatchPulls(statuses, nil, dispatchPull(51, "open", movedHead))
		}, "Pull request acme/widgets#51 holds it and is open."},
		{"whose commit a run named a pull request at that Dispatch does not show, beside a closed one", func(t *testing.T, h *harness, statuses *statusRecorder) {
			seedHeadPullRequest(t, h, 52, record.PullRequestClosed, unmergedHead)
			seedRunEndedAt(t, h, 55, unmergedHead)
			showDispatchPulls(statuses, nil, dispatchPull(52, "closed", unmergedHead))
		}, "Pull request acme/widgets#55 holds it, and Dispatch records no state for it"},
		{"whose pull request only Legion's record shows closed, which Dispatch does not show", func(t *testing.T, h *harness, _ *statusRecorder) {
			seedHeadPullRequest(t, h, 51, record.PullRequestClosed, unmergedHead)
		}, "Pull request acme/widgets#51 holds it, and Dispatch records no state for it"},
		{"whose pull request Dispatch shows open under its new name, closed under the old name a run named at the commit", func(t *testing.T, h *harness, statuses *statusRecorder) {
			seedRunEndedAt(t, h, 51, unmergedHead)
			showDispatchPulls(statuses, nil, renamedPull("acme/widgets", 51, "closed", unmergedHead), renamedPull("acme/gadgets", 51, "open", movedHead))
		}, "Pull request acme/gadgets#51 holds it and is open."},
		{"whose closed pull request has beside it an open one of the issue that no task names, which the workflow snapshot leaves out", func(t *testing.T, _ *harness, statuses *statusRecorder) {
			showDispatchPulls(statuses, nil, dispatchPull(51, "closed", unmergedHead))
			statuses.credited = map[string][]dispatch.IssuePullRequest{statusRoot: {
				{Repo: "acme/widgets", Number: 51, State: "closed"}, {Repo: "acme/widgets", Number: 52, State: "open"}}}
		}, "Pull request acme/widgets#52 of " + statusRoot + " is open, and Dispatch shows no commit for it"},
		{"whose closed pull request has beside it a merged one of the issue that no task names, whose commit Dispatch does not show", func(t *testing.T, _ *harness, statuses *statusRecorder) {
			showDispatchPulls(statuses, nil, dispatchPull(51, "closed", unmergedHead))
			statuses.credited = map[string][]dispatch.IssuePullRequest{statusRoot: {
				{Repo: "acme/widgets", Number: 51, State: "closed"}, {Repo: "acme/widgets", Number: 52, State: "merged"}}}
		}, "Pull request acme/widgets#52 of " + statusRoot + " merged, and Dispatch shows no commit for it"},
		{"whose pull request Dispatch shows open under the old name a run named at the commit and closed under its new name, which Dispatch gives no order", func(t *testing.T, h *harness, statuses *statusRecorder) {
			seedRunEndedAt(t, h, 51, unmergedHead)
			showDispatchPulls(statuses, nil, renamedPull("acme/widgets", 51, "open", unmergedHead), renamedPull("acme/gadgets", 51, "closed", unmergedHead))
		}, "Pull request acme/widgets#51 holds it and is open."},
		{"whose commit no recorded pull request holds, a closed one of another commit beside it", func(t *testing.T, h *harness, _ *statusRecorder) {
			seedHeadPullRequest(t, h, 51, record.PullRequestClosed, movedHead)
		}, noPullRequest},
		{"whose closed pull request only a run of another task named at the commit", func(t *testing.T, h *harness, _ *statusRecorder) {
			seedHeadPullRequest(t, h, 51, record.PullRequestClosed, movedHead)
			seedRunAt(t, h, "other-work", 1, 51, unmergedHead)
		}, noPullRequest},
		{"whose closed pull request only a run of another generation named at the commit", func(t *testing.T, h *harness, _ *statusRecorder) {
			seedHeadPullRequest(t, h, 51, record.PullRequestClosed, movedHead)
			seedRunAt(t, h, "default", 2, 51, unmergedHead)
		}, noPullRequest},
		{"whose closed pull request only an attempt of another task reported with the commit in Dispatch's record", func(t *testing.T, _ *harness, statuses *statusRecorder) {
			showDispatchPulls(statuses, []dispatch.WorkflowAttempt{reportedAttempt("other-work", 53, unmergedHead)}, dispatchPull(53, "closed", movedHead))
		}, noPullRequest},
		{"whose pull request merged other commits in its place, a squash or a rebase, the case the reason records", func(t *testing.T, h *harness, statuses *statusRecorder) {
			seedHeadPullRequest(t, h, 51, record.PullRequestMerged, unmergedHead)
			showDispatchPulls(statuses, nil, dispatchPull(51, "merged", unmergedHead))
		}, "Pull request acme/widgets#51 merged other commits in its place."},
	} {
		t.Run("an unmerged_head reason "+tc.name+" is refused DEFECT_HEAD_NOT_MERGED", func(t *testing.T) {
			t.Parallel()
			h, statuses, id := verifyingWithReason(t, nil)
			tc.seed(t, h, statuses)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			says := refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, "not wanted"), http.StatusConflict, "DEFECT_HEAD_NOT_MERGED")
			if !strings.Contains(says, unmergedHead) || !strings.Contains(says, tc.says) {
				t.Errorf("the refusal says %q, want it to name commit %s and say %q", says, unmergedHead, tc.says)
			}
			stillLive(t, h)
		})
	}

	for _, tc := range []struct {
		read string
		over func(*statusRecorder, *atomic.Int32) dispatch.Client
	}{
		{"its workflow", func(statuses *statusRecorder, asked *atomic.Int32) dispatch.Client {
			return unreadWorkflow{statuses, asked}
		}},
		{"its pull requests", func(statuses *statusRecorder, asked *atomic.Int32) dispatch.Client {
			return unreadPulls{statuses, asked}
		}},
	} {
		t.Run("an unmerged_head reason whose withdrawal cannot read "+tc.read+" in Dispatch is refused DISPATCH_READ_FAILED", func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int32
			h, statuses, id := verifyingWithReason(t, func(statuses *statusRecorder) dispatch.Client { return tc.over(statuses, &asked) })
			closedOnTheCommit(t, h, statuses)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			says := refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, "not wanted"), http.StatusBadGateway, "DISPATCH_READ_FAILED")
			if !strings.Contains(says, "nothing was withdrawn") {
				t.Errorf("the refusal says %q, want it to say that nothing was withdrawn", says)
			}
			if asked.Load() == 0 {
				t.Errorf("the withdrawal never asked Dispatch for %s, want the read that failed", tc.read)
			}
			stillLive(t, h)
		})
		t.Run("the child's architect is refused DEFECT_WITHDRAW_NOT_OWNER an unmerged_head reason whose withdrawal cannot read "+tc.read+" in Dispatch, which it does not ask", func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int32
			h, statuses, id := verifyingWithReason(t, func(statuses *statusRecorder) dispatch.Client { return tc.over(statuses, &asked) })
			closedOnTheCommit(t, h, statuses)
			architect := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RoleArchitect)
			says := refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, "not wanted"), http.StatusForbidden, "DEFECT_WITHDRAW_NOT_OWNER")
			if strings.Contains(says, unmergedHead) || strings.Contains(says, string(record.DefectKindUnmergedHead)) {
				t.Errorf("the refusal says %q, want it to name no defect of %s to an architect that does not own it", says, statusRoot)
			}
			if n := asked.Load(); n != 0 {
				t.Errorf("the withdrawal asked Dispatch for %s %d times, want no read for an architect that does not own %s", tc.read, n, statusRoot)
			}
			stillLive(t, h)
		})
	}

	for _, named := range []string{"999999", "list"} {
		t.Run("the id "+named+" of no defect is refused DEFECT_NOT_FOUND, which names the issue's live unmerged_head reason", func(t *testing.T) {
			t.Parallel()
			h, _, id := verifyingWithReason(t, nil)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			says := refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, named, "not wanted"), http.StatusNotFound, "DEFECT_NOT_FOUND")
			if want := id + " (unmerged_head, task default, commit " + unmergedHead + ")"; !strings.Contains(says, want) {
				t.Errorf("the refusal says %q, want it to name %q", says, want)
			}
			stillLive(t, h)
		})
	}

	for _, named := range []string{"999999", "list"} {
		t.Run("the child's architect is refused DEFECT_WITHDRAW_NOT_OWNER the id "+named+" of no defect, and is told no defect of the issue", func(t *testing.T) {
			t.Parallel()
			h, _, _ := verifyingWithReason(t, nil)
			architect := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RoleArchitect)
			says := refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, named, "not wanted"), http.StatusForbidden, "DEFECT_WITHDRAW_NOT_OWNER")
			if strings.Contains(says, unmergedHead) || strings.Contains(says, string(record.DefectKindUnmergedHead)) {
				t.Errorf("the refusal says %q, want it to name no defect of %s to an architect that does not own it", says, statusRoot)
			}
			stillLive(t, h)
		})
	}

	t.Run("the child's architect is refused DEFECT_WITHDRAW_NOT_OWNER an unmerged_head reason whose pull request closed without a merge", func(t *testing.T) {
		t.Parallel()
		h, statuses, id := verifyingWithReason(t, nil)
		closedOnTheCommit(t, h, statuses)
		architect := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RoleArchitect)
		refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, "not wanted"), http.StatusForbidden, "DEFECT_WITHDRAW_NOT_OWNER")
		stillLive(t, h)
	})

	t.Run("an unmerged_head reason a merge was proved to hold is refused DEFECT_IN_MERGED_CHANGE", func(t *testing.T) {
		t.Parallel()
		h, statuses, id := verifyingWithReason(t, nil)
		closedOnTheCommit(t, h, statuses)
		if _, err := h.store.Pool().Exec(context.Background(), "update defects set unmerged_head_proved_at = now() where issue = $1 and id::text = $2",
			statusRoot, id); err != nil {
			t.Fatalf("prove the commit of reason %s merged: %v", id, err)
		}
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		refused(t, withdrawDefectAs(h, architect.grant(t), statusRoot, id, "not wanted"), http.StatusConflict, "DEFECT_IN_MERGED_CHANGE")
		if rows := defectRows(t, h, statusRoot); len(rows) != 1 || rows[0].withdrawn {
			t.Fatalf("defects = %+v, want the proved reason left as it is", rows)
		}
	})
}

type unreadWorkflow struct {
	*statusRecorder
	asked *atomic.Int32
}

func (u unreadWorkflow) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	u.asked.Add(1)
	return dispatch.WorkflowSnapshot{}, errors.New("dispatch.test did not answer")
}

type unreadPulls struct {
	*statusRecorder
	asked *atomic.Int32
}

func (u unreadPulls) IssuePullRequests(context.Context, string) ([]dispatch.IssuePullRequest, error) {
	u.asked.Add(1)
	return nil, errors.New("dispatch.test did not answer")
}

func TestWithdrawnDefectReasonsSurviveLaterReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at       phase.Phase
		set      func(*record.Issue)
		reporter claim.Role
	}{
		{at: phase.Retro, reporter: claim.RoleImplementer},
		{at: phase.Verifying, set: func(issue *record.Issue) {
			issue.Phase, issue.Status, issue.MergerCompletionOwed = phase.Verifying, "testing", true
		}, reporter: claim.RoleMerger},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			if tc.set == nil {
				acceptPhase(t, h, statusRoot, tc.at)
			} else {
				setIssue(t, h, statusRoot, tc.set)
			}
			reportedAt := time.Date(2026, 11, 27, 5, 0, 0, 0, time.UTC)
			var ids []int64
			for _, text := range []string{"the retry never stops", "the log names no issue", "the cache never expires"} {
				ids = append(ids, seedDefect(t, h, record.Defect{Issue: statusRoot, Generation: 1, Kind: record.DefectKindDefect, Text: text,
					Role: tc.reporter, Head: defectHead, ReportedAt: reportedAt}))
			}
			reasons := []string{"same as the cache defect", "fixed by the retro\r## Closed"}
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			for i, reason := range reasons {
				answeredDefect(t, withdrawDefectAs(h, architect.grant(t), statusRoot, strconv.FormatInt(ids[i], 10), reason))
			}
			reporter := newLiveClaim(t, h, statusRoot, tc.reporter)
			answeredDefect(t, reportDefectAs(h, reporter.grant(t), statusRoot, defectText, defectHead, ""))

			rows := defectRows(t, h, statusRoot)
			if len(rows) != 4 {
				t.Fatalf("defects after the new report = %+v, want two withdrawals and two open defects", rows)
			}
			for i, reason := range reasons {
				if row := rows[i]; row.id != ids[i] || !row.withdrawn || row.reason != reason {
					t.Errorf("defect = %+v, want defect %d withdrawn with reason %q", row, ids[i], reason)
				}
			}
			if rows[2].id != ids[2] || rows[2].withdrawn || rows[3].withdrawn || rows[3].text != defectText {
				t.Errorf("open defects = %+v, want defect %d and the new report", rows[2:], ids[2])
			}
		})
	}
}

func TestTheDefectCallsAnswerTheirGoldens(t *testing.T) {
	t.Parallel()
	h, _, _ := statusHarness(t)
	acceptPhase(t, h, statusRoot, phase.Retro)
	implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
	report := reportDefectAs(h, implementer.grant(t), statusRoot, defectText, defectHead, "")
	if report.Code != http.StatusOK {
		t.Fatalf("report_defect = %d, want 200; body %s", report.Code, report.Body)
	}
	var reported DefectReportResponse
	decodeInto(t, report, &reported)
	golden(t, "defect-report.json", reported)

	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	withdrawal := withdrawDefectAs(h, architect.grant(t), statusRoot, reported.Defect, "same as an earlier defect")
	if withdrawal.Code != http.StatusOK {
		t.Fatalf("withdraw_defect = %d, want 200; body %s", withdrawal.Code, withdrawal.Body)
	}
	var withdrawn DefectWithdrawResponse
	decodeInto(t, withdrawal, &withdrawn)
	golden(t, "defect-withdraw.json", withdrawn)
}

func TestTheDefectCallsRefuseAKeyThatIsNoIssueAndAnIssueTheRecordLacks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		issue  string
		status int
		code   string
	}{
		{"not-an-issue-key", http.StatusBadRequest, "INVALID_ISSUE"},
		{"LEGION-404", http.StatusNotFound, "ISSUE_NOT_FOUND"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			acceptPhase(t, h, statusRoot, phase.Retro)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			refused(t, reportDefectAs(h, architect.grant(t), tc.issue, defectText, defectHead, ""), tc.status, tc.code)
			refused(t, withdrawDefectAs(h, architect.grant(t), tc.issue, "1", "fixed"), tc.status, tc.code)
			if rows := defectRows(t, h, statusRoot); len(rows) != 0 {
				t.Fatalf("defects of %s = %+v, want none", statusRoot, rows)
			}
		})
	}
}
