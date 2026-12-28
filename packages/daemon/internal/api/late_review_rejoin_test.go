package api

import (
	"context"
	"fmt"
	"io"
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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
