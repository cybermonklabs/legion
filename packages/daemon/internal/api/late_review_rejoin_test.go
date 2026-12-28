package api

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALateReviewWhoseStepStartsItsTaskAgainTellsTheReportTheStepCarried(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	for _, tc := range []struct {
		name                string
		passedAgain, merged bool
	}{
		{name: "a passed again: c starts its step again", passedAgain: true},
		{name: "control: a not passed again, c keeps waiting", passedAgain: false},
		{name: "c's own pull request merged, a passed again: c starts its step again", passedAgain: true, merged: true},
		{name: "c's own pull request merged, a not passed again: c keeps waiting", passedAgain: false, merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var adjust func(*Options)
			if tc.passedAgain {
				endpoint := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						githubtest.Unexpected(t, w, r)
						return
					}
					switch r.URL.Path {
					case "/repos/acme/widgets/compare/source-a2..." + attesterJoinedHead:
						_, _ = io.WriteString(w, `{"status":"behind","ahead_by":0,"behind_by":1}`)
					case "/repos/acme/widgets/compare/source-b..." + attesterJoinedHead:
						_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
					default:
						githubtest.Unexpected(t, w, r)
					}
				}})
				adjust = func(o *Options) { o.GitHubAPI = endpoint }
			}
			h, work, reviewer, req := rejoinedReviewFixture(t, adjust)
			lateReviewOfReturnedInput(t, h, key, tc.passedAgain)
			if tc.merged {
				mergeAttesterPullRequest(t, h, key)
			}
			takePreCutoverReview(t, work, reviewer, req)
			if keys := completionKeys(t, h, key); len(keys) != 1 {
				t.Fatalf("the reviewer's completion keys = %v, want the one completion", keys)
			}

			told := capPrompts(t, h, key)
			if len(told) != 1 || told[0].Claim != "legion-legion-legion-211-implementer-a" || told[0].Role != claim.RoleImplementer {
				t.Fatalf("the prompts queued = %+v, want one, to a's implementer", told)
			}
			for _, mark := range []string{req.Report, "fix a", attesterJoinedHead, "A failed; B passed"} {
				if !strings.Contains(told[0].Body, mark) {
					t.Errorf("a's implementer is told %q, want %q in it unchanged", told[0].Body, mark)
				}
			}
			if strings.Count(told[0].Body, reviewer.session) < 2 {
				t.Errorf("a's implementer is told %q, want the reviewer's session %q in it twice", told[0].Body, reviewer.session)
			}

			c, row := lateReviewedTask(t, h, key)
			if row.CompletedAt.IsZero() || c.State != record.TaskRunning || c.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
				t.Fatalf("c = %+v with its reviewer's row %+v, want c running at its step and the row completed", c, row)
			}
			switch {
			case tc.passedAgain:
				if c.StepWait != record.StepWaitNone || c.JoinAttempt != 2 ||
					!maps.Equal(c.JoinedInputs, map[string]string{"a": "source-a2", "b": "source-b"}) ||
					row.HandoffRecord != "" || row.HandoffCommit != "" || row.Decision != nil {
					t.Fatalf("c = %+v with its reviewer's row %+v, want c joined again at attempt 2 on a's new head, with the row cleared to its completion", c, row)
				}
				_, start := queuedStart(t, h, key, claim.RoleReviewer)
				token, err := start.ClaimOf(testProject, key)
				if err != nil || token != reviewer.token || start.PlanTask != "c" || start.Generation != 1 ||
					start.Phase != phase.Reviewing || start.Entry != 2 {
					t.Fatalf("the rejoined review's queued start = %+v, claim %s (%v), want c's review entry 2 of run 1 for %s",
						start, token, err, reviewer.token)
				}
				served, found, err := h.store.ReadClaim(t.Context(), reviewer.token)
				if err != nil || !found || served.ServingRun() != start.Generation || served.ServingEntry(claim.RoleReviewer) != 1 {
					t.Fatalf("the reviewer after the rejoin serves %+v (found %t, error %v), want run 1 entry 1 until it takes the new start", served, found, err)
				}
			case !tc.passedAgain && (c.StepWait != record.StepWaitAttestation || c.JoinAttempt != 1 || row.HandoffRecord != "handoff-LEGION-211-review-v1" ||
				row.HandoffCommit != attesterJoinedHead || row.Decision == nil || row.Decision.State != "changes_requested"):
				t.Fatalf("c = %+v with its reviewer's row %+v, want c waiting for attestation at attempt 1 and the row holding the report", c, row)
			}

			req.GrantID = reviewer.grant(t)
			retry := h.complete(req)
			if tc.passedAgain {
				refusedSaying(t, retry, http.StatusConflict, "ATTESTATION_WAITING",
					"this step started again after it took this completion; the completion its earlier run sent stands; this call recorded nothing")
				after, reported := lateReviewedTask(t, h, key)
				if !reported.CompletedAt.Equal(row.CompletedAt) || reported.HandoffRecord != "" ||
					reported.HandoffCommit != "" || reported.Decision != nil || after.JoinAttempt != c.JoinAttempt ||
					!maps.Equal(after.JoinedInputs, c.JoinedInputs) {
					t.Fatalf("the retry left c = %+v and its reviewer's row %+v, want the original completion and queued rejoin unchanged", after, reported)
				}
			} else {
				refused(t, retry, http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			}
			if keys := completionKeys(t, h, key); len(keys) != 1 {
				t.Fatalf("the completion keys after the retry = %v, want the first alone", keys)
			}
			if again := capPrompts(t, h, key); len(again) != 1 {
				t.Fatalf("the prompts after the retry = %+v, want the first alone", again)
			}
		})
	}

	t.Run("a recorded completion still stands during a legacy join wait", func(t *testing.T) {
		h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer, nil)
		first := entryRunOf(t, h, key, claim.RoleReviewer)
		if first.Claim != reviewer.token || first.Entry.Entry != 1 || first.Ref.Generation() != 1 ||
			first.Ref.Place() != (record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 1}) {
			t.Fatalf("the served review run = %+v, want c's step 1, entry 1 of run 1 for %s", first, reviewer.token)
		}
		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			now := time.Now()
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer.token,
				StepTask: "c", StepPlace: 1, CompletedAt: now}); err != nil {
				return err
			}
			_, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "c", now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		req.FailedTasks, req.GrantID = []string{"a"}, reviewer.grant(t)
		refusedSaying(t, h.complete(req), http.StatusConflict, "ATTESTATION_WAITING",
			"this step waits for the join of its inputs and accepts no completion now; a completion this step's run already sent stands; this call recorded nothing")
		if keys := completionKeys(t, h, key); len(keys) != 0 {
			t.Fatalf("a refused completion spent the completion keys %v", keys)
		}
	})
}

func TestANewReportFromTheEntryBeforeTheRestartIsNotToldTheEarlierOneStands(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	const newHead = "fedcba9876543210fedcba9876543210fedcba98"
	endpoint := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/compare/source-a2..."+newHead && r.URL.Path != "/repos/acme/widgets/compare/source-b..."+newHead {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
	}})
	h, work, reviewer, req := rejoinedReviewFixture(t, func(o *Options) { o.GitHubAPI = endpoint })
	lateReviewOfReturnedInput(t, h, key, true)
	takePreCutoverReview(t, work, reviewer, req)
	before := completionKeys(t, h, key)
	for _, tc := range []struct {
		name   string
		change func(*HandoffCompleteRequest)
	}{
		{"another head", func(r *HandoffCompleteRequest) { r.Commit = newHead }},
		{"another verdict", func(r *HandoffCompleteRequest) { r.Verdict = "fail" }},
		{"another return", func(r *HandoffCompleteRequest) { r.ReturnTo = new(1) }},
		{"another failed input", func(r *HandoffCompleteRequest) { r.FailedTasks = []string{"b"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := req
			tc.change(&other)
			other.GrantID = reviewer.grant(t)
			if says := refused(t, h.complete(other), http.StatusConflict, "HANDOFF_STALE_ENTRY"); strings.Contains(says, "stands") {
				t.Fatalf("a different report of the previous entry is told %q, want a stale entry refusal", says)
			}
		})
	}
	if after := completionKeys(t, h, key); len(before) != 1 || len(after) != 1 || before[0] != after[0] {
		t.Fatalf("completion keys changed from %v to %v after distinct stale reports", before, after)
	}
}

func TestACompletionOfAStepWaitingForItsGateIsRefusedInTheWaitingWords(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer, nil)
	lateReviewOfReturnedInput(t, h, key, false)
	req.Commit, req.FailedTasks, req.GrantID = "another-head", []string{"a"}, reviewer.grant(t)
	refusedSaying(t, h.complete(req), http.StatusConflict, "ATTESTATION_WAITING",
		"this step waits for its inputs or its gate and accepts no completion; nothing was recorded")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("a refused completion spent the completion keys %v", keys)
	}
}

func TestAFirstCompletionAfterAMidRunRejoinIsNotToldItStands(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	h, _, tester, req := attestationHandoffFixture(t, claim.RoleTester, nil)
	records := record.NewStore()
	now := time.Now()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "c", now); err != nil {
			return err
		}
		if err := records.SetStepWait(ctx, tx, key, 1, "c", record.StepWaitNone, nil); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, key, 1, "a", "source-a2"); err != nil {
			return err
		}
		attempt, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "c", now)
		if err == nil && attempt != 2 {
			t.Fatalf("setup: the rejoin's attempt = %d, want 2", attempt)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("setup: completion keys %v, want none: the tester never completed", keys)
	}
	req.FailedTasks, req.GrantID = []string{"a"}, tester.grant(t)
	says := refused(t, h.complete(req), http.StatusConflict, "ATTESTATION_WAITING")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("the refused completion spent the completion keys %v", keys)
	}
	if strings.Contains(says, "stands") {
		t.Fatalf("a run with no completion recorded is told %q: no completion of its run stands", says)
	}
}

func TestAnAppliedAttestationReceiptReplaysWithoutReopeningItsRun(t *testing.T) {
	t.Parallel()
	h, work, reviewer, req := rejoinedReviewFixture(t, nil)
	lateReviewOfReturnedInput(t, h, reviewer.issue, true)
	first := entryRunOf(t, h, reviewer.issue, claim.RoleReviewer)
	worker := h.stored(reviewer.token)
	launch := record.ReportLaunch{Issue: reviewer.issue, Run: first.Kept.ID, Launch: worker.Generation,
		Claim: string(worker.Token), Role: string(worker.Role), Session: worker.Session,
		BindingID: "00000000-0000-4000-8000-000000000101"}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, prepared, err := record.PrepareReportLaunch(ctx, tx, launch); err != nil || !prepared {
			return fmt.Errorf("prepare review launch: %t, %v", prepared, err)
		}
		if acknowledged, err := record.AcknowledgeReportLaunch(ctx, tx, launch); err != nil || !acknowledged {
			return fmt.Errorf("acknowledge review launch: %t, %v", acknowledged, err)
		}
		if _, given, err := record.ChooseReportLaunch(ctx, tx, launch); err != nil || !given {
			return fmt.Errorf("give review launch: %t, %v", given, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	kept, found, err := givenReportLaunchForTest(t.Context(), h, launch.Run)
	if err != nil || !found || kept.BindingID != launch.BindingID || kept.Session != launch.Session || kept.Launch != launch.Launch {
		t.Fatalf("stored review launch = %+v, %t, %v; want %+v", kept, found, err, launch)
	}
	launch = kept
	receipt := report.Receipt{
		ID: "00000000-0000-4000-8000-000000000102", Issue: launch.Issue, Run: launch.Run,
		Launch: launch.Launch, Session: launch.Session, Status: report.Accepted, Facts: req.reportFacts(),
		HandoffID: "00000000-0000-4000-8000-000000000103", HandoffVersion: 1,
	}
	if got, reason, err := work.consumeReport(t.Context(), launch, receipt); got != report.Applied || reason != "" || err != nil {
		t.Fatalf("first receipt = %q, %q, %v; want applied", got, reason, err)
	}
	current := entryRunOf(t, h, reviewer.issue, claim.RoleReviewer)
	if current.Mark != record.RunOpen || current.Entry.Entry != first.Entry.Entry+1 || current.Kept.ID == first.Kept.ID {
		t.Fatalf("current run = %+v, want the next open review after %+v", current, first)
	}
	if got, reason, err := work.consumeReport(t.Context(), launch, receipt); got != report.Applied || reason != "" || err != nil {
		t.Fatalf("exact receipt replay = %q, %q, %v; want the applied decision", got, reason, err)
	}
	wrongSession := receipt
	wrongSession.Session = "other-worker-session"
	if got, _, err := work.consumeReport(t.Context(), launch, wrongSession); got != "" || err == nil {
		t.Fatalf("same receipt ID for another session = %q, %v; want the launch identity refused", got, err)
	}
	other := receipt
	other.ID, other.Commit = "00000000-0000-4000-8000-000000000104", "fedcba9876543210fedcba9876543210fedcba98"
	if got, reason, err := work.consumeReport(t.Context(), launch, other); got != "" || reason != "" || err != nil {
		t.Fatalf("distinct receipt from the superseded run = %q, %q, %v; want obsolete", got, reason, err)
	}
	accepted, stale := reportEventID(receipt.ID), reportEventID(other.ID)
	applied, err := intake.Applied(t.Context(), h.store.Pool(), "api", []string{accepted, stale})
	if err != nil || !applied[accepted] || applied[stale] {
		t.Fatalf("native report marks = %v, %v; want only %s", applied, err, accepted)
	}
	if after := entryRunOf(t, h, reviewer.issue, claim.RoleReviewer); after.Mark != current.Mark || after.Kept.ID != current.Kept.ID || after.Entry.Entry != current.Entry.Entry {
		t.Fatalf("run after retry = %+v, want unchanged %+v", after, current)
	}
	if err := store.TransactWith(t.Context(), h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		older, found, err := record.NewStore().RunOfEntry(ctx, tx, reviewer.issue, first.Ref.Generation(), reviewer.token, claim.RoleReviewer, first.Entry.Entry)
		if err != nil || !found || older.Mark != record.RunEnded || older.Kept.ID != receipt.Run {
			return fmt.Errorf("historical review run = %+v, %t, %v; want %s ended", older, found, err, receipt.Run)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func rejoinedReviewFixture(t *testing.T, adjust func(*Options)) (*harness, completionWork, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	var work completionWork
	h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer, func(opts *Options) {
		if adjust != nil {
			adjust(opts)
		}
		work = reportWork(*opts)
	})
	req.FailedTasks = []string{"a"}
	return h, work, reviewer, req
}

func takePreCutoverReview(t *testing.T, work completionWork, reviewer liveClaim, req HandoffCompleteRequest) {
	t.Helper()
	var held supervise.Claim
	position, err := work.handoffPosition(t.Context(), reviewer.issue, claim.RoleReviewer, reviewer.token, nil, &held, false)
	if err != nil || position.issue == nil || position.task != "c" || held.ServingEntry(claim.RoleReviewer) != 1 {
		t.Fatalf("pre-cutover review position = %+v, %v, claim %+v", position, err, held)
	}
	proof, problem := work.readAttestation(t.Context(), position, req, claim.RoleReviewer, 1)
	if problem != nil {
		t.Fatal(problem)
	}
	// Use the predecessor key format independently of the API's replay lookup.
	key := fmt.Sprintf(`handoff:LEGION-211:%d:1:1:reviewer:reviewing:c:%d:1:%s::failedTasks:["a"]`, position.treeGeneration, position.pass, req.Commit)
	grant := credential.Grant{Issue: reviewer.issue, Claim: reviewer.token, Role: claim.RoleReviewer}
	fact := phaseReportFact(position, grant, req, claim.RoleReviewer, 1, 1, "", 0, proof, false, time.Now().UTC())
	fact.HandoffRecord, fact.HandoffVersion, fact.Session = "handoff-LEGION-211-review-v1", 1, reviewer.session
	result, err := work.applyCompletion(t.Context(), key, fact)
	if err != nil || result.Refusal != nil || result.Duplicate {
		t.Fatalf("pre-cutover review %s = %+v, %v; want it applied", key, result, err)
	}
}

func lateReviewOfReturnedInput(t *testing.T, h *harness, key string, passedAgain bool) {
	t.Helper()
	records := record.NewStore()
	now := time.Now()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1,
			Decision: &record.ReviewDecision{State: "changes_requested", Head: attesterJoinedHead, Body: "fix a"}}); err != nil {
			return err
		}
		if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "a", Attester: "c", Position: 1, Entry: 1,
			Attempt: 1, SourceHead: "source-a", ReadHead: attesterJoinedHead, Verdict: "fail"}); err != nil {
			return err
		}
		if _, err := records.AdvanceJoinAttempt(ctx, tx, key, 1, "c"); err != nil {
			return err
		}
		if err := records.SetStepWait(ctx, tx, key, 1, "c", record.StepWaitAttestation, &now); err != nil {
			return err
		}
		if passedAgain {
			return records.SetPassedHead(ctx, tx, key, 1, "a", "source-a2")
		}
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
}

func mergeAttesterPullRequest(t *testing.T, h *harness, key string) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update step_starts set branch = $2 where issue = $1 and task = 'c'`, key, branch); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 50,
			Branch: branch, Base: "main", HeadSHA: attesterJoinedHead, State: record.PullRequestMerged, Failing: []string{}})
	}); err != nil {
		t.Fatal(err)
	}
}

func capPrompts(t *testing.T, h *harness, key string) []record.CapPrompt {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select payload->>'claim', payload->>'role', payload->>'body' from outbox
		where issue = $1 and kind = $2 order by id`, key, string(record.OutboxKindCapPrompt))
	if err != nil {
		t.Fatalf("read the prompts of %s: %v", key, err)
	}
	prompts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.CapPrompt, error) {
		var p record.CapPrompt
		err := row.Scan(&p.Claim, &p.Role, &p.Body)
		return p, err
	})
	if err != nil {
		t.Fatalf("read the prompts of %s: %v", key, err)
	}
	return prompts
}

func lateReviewedTask(t *testing.T, h *harness, key string) (record.PlanTask, record.PhaseRow) {
	t.Helper()
	var c record.PlanTask
	var row record.PhaseRow
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		var ok bool
		if c, ok = stored.TaskOf("c"); !ok {
			t.Fatalf("the plan of %s holds no task c", key)
		}
		rows, err := records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.Role == claim.RoleReviewer && r.StepTask == "c" && r.StepPlace == 1 {
				row = r
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return c, row
}
