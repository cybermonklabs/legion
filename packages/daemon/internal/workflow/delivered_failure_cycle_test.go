package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestADeliveredFailureLeavesNoCycleBeforeItsCorrection checks that an input's failed review
// becomes a defect after protected delivery, so the correction can proceed while the input stays passed.
func TestADeliveredFailureLeavesNoCycleBeforeItsCorrection(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	f.useMergedFailureHead()
	a := f.pulls["a"]
	a.State, a.Base = record.PullRequestMerged, f.issue.DefaultBranch
	seedPR(t, f.pool, a)
	pr := f.pulls["c"]
	mustTake(t, "the rejection", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
		State: "changes_requested", CommitID: mergedFailureHead, HeadSHA: mergedFailureHead, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
	report := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", "")
	report.Commit, report.HandoffRecord, report.Summary = mergedFailureHead, "review-report", "done"
	report.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Entry.Entry
	mustTake(t, "C's report", completeRaw(t, f.pool, f.engine, report.HandoffRecord, report))
	read, asked := f.queuedRead("c")
	if !asked {
		t.Fatal("no read of c's head was asked")
	}
	f.answerRead(read, mergedFailureHead, map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:c": mergedFailureHead})
	settle := func(key string) {
		t.Helper()
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, key)
		})
	}
	settle("settle:after-read")
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleMerger)
	merger := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleMerger)
	merged := completedBy(t, f.issue.Key, claim.RoleMerger, "merger", "c", "")
	merged.Commit, merged.HandoffRecord, merged.Claim, merged.Entry = mergedFailureHead, "merge-report", merger.Claim, merger.Entry.Entry
	t.Logf("c's merger completion: %+v", completeRaw(t, f.pool, f.engine, merged.HandoffRecord, merged))
	mustTake(t, "the merge of c's pull request", applyFactsRaw(t, f.pool, f.engine)("merged-c", intake.PullRequestMerged{Repo: pr.Repo,
		Number: pr.Number, MergeSHA: "merge-c", HeadSHA: mergedFailureHead, Base: f.issue.DefaultBranch, MergedAt: stepClock}))
	settle("settle:after-merge")
	if got := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; got.State != record.TaskPassed {
		t.Fatalf("after c's merge, a is %s, want passed with its corrective work still owed", got.State)
	}
	records := record.NewStore()
	var reported []record.Defect
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		reported, err = records.OpenDefects(t.Context(), tx, f.issue.Key)
		return err
	})
	if len(reported) != 1 || reported[0].Kind != record.DefectKindDefect ||
		reported[0].Role != claim.RoleReviewer || reported[0].Head != mergedFailureHead {
		t.Fatalf("open defects after c's merge = %+v, want one from c's review of %s", reported, mergedFailureHead)
	}
	var started bool
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) (err error) {
		started, err = f.engine.startChangeIfDue(ctx, tx, f.issue.Key)
		return err
	})
	issue := issueOf(t, f.pool, f.engine, f.issue.Key)
	if started || issue.Phase != phase.Verifying || issue.Generation != 1 || issue.NextChange != 0 {
		t.Fatalf("before the retro finishes and checks are read, started = %t, phase = %s, generation = %d, next change = %d; want no start and generation 1 still verifying",
			started, issue.Phase, issue.Generation, issue.NextChange)
	}
	runs := cycleOpenRuns(t, f)
	if len(runs) != 1 || runs[0].Ref.Kind() != record.PlaceRetro {
		t.Fatalf("open runs after c's merge = %+v, want its one outstanding retro", runs)
	}
	mustTake(t, "the retro's report", applyFactsRaw(t, f.pool, f.engine)("retro-report", intake.RetroReport{Issue: f.issue.Key,
		Claim: runs[0].Claim, Generation: 1, PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}}))
	answer := answerOf(f.issue.Key, nil)
	mustTake(t, "the read of the checks", applyFactsRaw(t, f.pool, f.engine)("checks-read", intake.CloseChecksRead{Issue: f.issue.Key,
		Generation: 1, ReadAt: stepClock.Add(time.Second), Answer: &answer}))
	issue2 := issueOf(t, f.pool, f.engine, f.issue.Key)
	if issue2.Generation != 2 || issue2.NextChange != 2 {
		t.Fatalf("the issue stands at generation %d with next change %d once its runs ended and its checks were read; want the corrective change, generation 2, started although a stays passed: a stuck input must not hold the change that owes its pass",
			issue2.Generation, issue2.NextChange)
	}
	var carried []record.Defect
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		carried, err = records.OpenDefects(t.Context(), tx, f.issue.Key)
		return err
	})
	if len(carried) != 1 || carried[0].ID != reported[0].ID || carried[0].CarriedBy != 2 {
		t.Errorf("open defects in the next change = %+v, want original defect %d carried by generation 2", carried, reported[0].ID)
	}
	if notices := noticesOf(t, f.pool, f.issue.Key, "next-change"); len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
		t.Errorf("next-change notices = %+v, want one for the architect", notices)
	}

	corrective := plan.Task{ID: "a", Text: "Correct the defect a's reviewer found.", Steps: []plan.Step{{Role: "implementer"}, {Role: "tester"}}}
	mustTake(t, "the corrective plan", applyFactsRaw(t, f.pool, f.engine)("corrective-plan", ownersPlan(t, f.issue.Key, 2, 1, corrective)))
	firstStep(t, f.pool, f.engine, f.issue.Key)
	runs2 := cycleOpenRuns(t, f)
	if len(runs2) != 1 || runs2[0].Ref.Generation() != 2 || runs2[0].Ref.Task().String() != "a" || runs2[0].Ref.Kind() != record.PlaceStep ||
		runs2[0].Role != claim.RoleImplementer {
		t.Fatalf("the open runs after the corrective plan = %+v; want the corrective task's first turn: generation 2, task a, its implementing step", runs2)
	}

	// Both the generation and the head identify the work covered by a pass.
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := records.PutAttestation(t.Context(), tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "a", Attester: "a",
			Position: 2, Entry: 1, SourceHead: "head-a", ReadHead: "head-a", Verdict: "pass", Report: "old-review"}); err != nil {
			return err
		}
		return records.SetPassedHead(t.Context(), tx, f.issue.Key, 2, "a", "head-a2")
	})
	independent := func(what string) bool {
		t.Helper()
		var stands bool
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			stored, err := records.Plan(t.Context(), tx, f.issue.Key, 2)
			if err != nil {
				return err
			}
			evidence, err := records.Attestations(t.Context(), tx, f.issue.Key, 2)
			if err != nil {
				return err
			}
			stands = stored.EveryMergedImplementationIndependent("a", evidence, nil)
			t.Logf("%s: generation 2 evidence %d rows; the corrective merge independently attested %t", what, len(evidence), stands)
			return nil
		})
		return stands
	}
	if independent("with only generation 1's pass of a") {
		t.Errorf("the corrective merge reads independently attested on generation 1's pass of a: the old report must not pass the corrective work")
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return records.PutAttestation(t.Context(), tx, record.Attestation{Issue: f.issue.Key, Generation: 2, Task: "a", Attester: "a",
			Position: 2, Entry: 1, SourceHead: "head-a2", ReadHead: "head-a2", Verdict: "pass", Report: "fresh-test"})
	})
	if !independent("with a fresh pass of generation 2's a by its tester") {
		t.Errorf("the corrective merge does not read independently attested once its own tester passed it: a fresh independent pass must clear it")
	}
}

func TestACorrectiveMergeRequiresAPassForAnInputMergedOnlyIntoItsBranch(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"engine_review_transition", "core_settle"} {
		t.Run(decision, func(t *testing.T) {
			for _, tc := range []struct {
				name           string
				protected      bool
				unknownBase    bool
				inputPass      bool
				correctionPass string
				wantStarts     int
			}{
				{name: "intermediate_without_input_pass", correctionPass: "head-fix"},
				{name: "unknown_base_without_input_pass", unknownBase: true, correctionPass: "head-fix"},
				{name: "protected_without_input_pass", protected: true, correctionPass: "head-fix", wantStarts: 1},
				{name: "intermediate_with_independent_input_pass", inputPass: true, correctionPass: "head-fix", wantStarts: 1},
				{name: "protected_with_older_correction_pass", protected: true, correctionPass: "old-head-fix"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					input := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"},
						state: record.TaskPassed, place: stepPlace(1)}
					if tc.inputPass {
						input.steps = append(input.steps, "tester")
						input.agents = append(input.agents, "test-a")
						input.place = stepPlace(2)
					}
					f := newAttestationFixture(t, input,
						planTask{id: "fix", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-fix", "rev-fix"},
							needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
					key := f.issue.Key
					const protectedBranch = "trunk"
					seedRecord(t, f.pool, func(tx pgx.Tx) error {
						_, err := tx.Exec(t.Context(), `update issues set default_branch = $2 where key = $1`, key, protectedBranch)
						return err
					})
					a, fix := f.pulls["a"], f.pulls["fix"]
					fix.Base = protectedBranch
					if a.Branch == "" || fix.Branch == "" || fix.Base == "" ||
						a.Branch == fix.Branch || a.Branch == fix.Base || fix.Branch == fix.Base {
						t.Fatalf("input branch = %q, correction branch = %q, protected branch = %q, want three distinct branches",
							a.Branch, fix.Branch, fix.Base)
					}
					seedPR(t, f.pool, fix)
					base := fix.Branch
					if tc.protected {
						base = protectedBranch
					}
					a.Base = protectedBranch
					if tc.unknownBase {
						base, a.Base = "", ""
					}
					seedPR(t, f.pool, a)
					apply := applyFactsRaw(t, f.pool, f.engine)
					mustTake(t, "the merge of a's pull request", apply("merged-a", intake.PullRequestMerged{
						Repo: a.Repo, Number: a.Number, HeadSHA: a.HeadSHA, MergeSHA: "merge-a", Base: base, MergedAt: stepClock.Add(time.Second),
					}))
					pulls := pullRequestsOf(t, f.pool, key)
					if got := pulls[a.Number]; got.State != record.PullRequestMerged || !got.MergedAsOwn || got.Base != base || got.Task != "a" {
						t.Fatalf("input pull after merge intake = %+v, want a's own merged pull into %q", got, base)
					}
					if got := pulls[fix.Number]; got.State != record.PullRequestOpen || got.Base != fix.Base || got.Task != "fix" {
						t.Fatalf("correction pull after merge intake = %+v, want fix's own open pull into %q", got, fix.Base)
					}

					deliverStart(t, f.pool, key, "fix", claim.RoleReviewer)
					run := taskRoleRun(t, f.pool, f.engine, key, "fix", claim.RoleReviewer)
					row := record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: run.Claim,
						StepTask: "fix", StepPlace: 2, Entry: run.Entry.Entry, CompletedAt: stepClock,
						HandoffCommit: fix.HeadSHA, HandoffRecord: "fix-review", HandoffVersion: 1, Verdict: "pass",
						Decision: &record.ReviewDecision{State: "approved", Head: fix.HeadSHA}}
					seedRecord(t, f.pool, func(tx pgx.Tx) error {
						ctx, store := t.Context(), f.engine.store
						sources := map[string]string{"a": a.HeadSHA}
						if tc.inputPass {
							if err := store.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "a", Attester: "a",
								Position: 2, Entry: 1, SourceHead: a.HeadSHA, ReadHead: a.HeadSHA, Verdict: "pass", Report: "original-a-tester"}); err != nil {
								return err
							}
							sources["attestation:a:a:2"] = a.HeadSHA
						}
						if err := store.SetJoinedHeads(ctx, tx, key, 1, "a", a.HeadSHA,
							record.ReadAnswered(map[string]string{"head:a": a.HeadSHA}, "a", map[string]string{})); err != nil {
							return err
						}
						if err := store.SetPassedHead(ctx, tx, key, 1, "fix", fix.HeadSHA); err != nil {
							return err
						}
						joined := map[string]string{"a": a.HeadSHA, "head:fix": fix.HeadSHA}
						if tc.inputPass {
							joined["attestation:a:a:2"] = a.HeadSHA
						}
						if err := store.SetJoinedHeads(ctx, tx, key, 1, "fix", fix.HeadSHA, record.ReadAnswered(joined, "fix", sources)); err != nil {
							return err
						}
						if err := store.PutPhase(ctx, tx, row); err != nil {
							return err
						}
						if err := store.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "fix", Attester: "fix",
							Position: 2, Entry: run.Entry.Entry, SourceHead: tc.correctionPass, ReadHead: tc.correctionPass,
							Verdict: "pass", Report: row.HandoffRecord}); err != nil {
							return err
						}
						since := stepClock
						return store.SetStepWait(ctx, tx, key, 1, "fix", record.StepWaitAttestation, &since)
					})

					if decision == "engine_review_transition" {
						taskMovesRaw(t, f.pool, f.engine, key, "fix", TriggerReviewApproved, "")
					} else {
						applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
							return f.engine.coreEvents.Settle(ctx, tx, key, "settle:corrective-merge")
						})
					}
					task := tasksOf(t, f.pool, f.engine, key)["fix"]
					if starts := len(startsOfTask(t, f.pool, key, claim.RoleMerger, "fix")); starts != tc.wantStarts {
						t.Fatalf("after a merged into %q, fix queued %d merger starts at %+v with wait %q, want %d",
							base, starts, task.Place, task.StepWait, tc.wantStarts)
					}
					if tc.wantStarts == 0 && (task.Place != stepPlace(2) || task.StepWait != record.StepWaitAttestation) {
						t.Errorf("fix stands at %+v with wait %q, want its review waiting for attestation", task.Place, task.StepWait)
					}
					if tc.wantStarts == 1 {
						mustTake(t, "the merge of fix's pull request", apply("merged-fix", intake.PullRequestMerged{
							Repo: fix.Repo, Number: fix.Number, HeadSHA: fix.HeadSHA, MergeSHA: "merge-fix", Base: fix.Base, MergedAt: stepClock.Add(2 * time.Second),
						}))
						if got := issueOf(t, f.pool, f.engine, key).Merge; got.Number != fix.Number || got.Head != fix.HeadSHA || got.SHA != "merge-fix" {
							t.Errorf("merge snapshot = %+v, want fix's pull request #%d at %s", got, fix.Number, fix.HeadSHA)
						}
					}
				})
			}
		})
	}
}

func cycleOpenRuns(t *testing.T, f *attestationFixture) []record.Run {
	t.Helper()
	var runs []record.Run
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		runs, err = record.NewStore().OpenRuns(context.Background(), tx, []string{f.issue.Key})
		return err
	})
	return runs
}
