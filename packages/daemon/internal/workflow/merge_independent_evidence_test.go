package workflow

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestMergeGateAndCheckedCloseReadTheSameIndependentEvidence(t *testing.T) {
	t.Parallel()
	const implemented = "head-d"
	for _, tc := range []struct {
		name, reviewed, delivered                  string
		carry, shared, protectedInput, wantRelease bool
		withdrawnPass, staleJoin                   bool
		wantOwed                                   []string
	}{
		{name: "main_carries_the_pass", reviewed: implemented, delivered: "main-carried-head", carry: true, wantRelease: true},
		{name: "later_approval", reviewed: "later-reviewed-head", delivered: "later-reviewed-head", wantRelease: true},
		{name: "shared_pull_request", reviewed: implemented, delivered: implemented, shared: true, wantRelease: true},
		{name: "protected_input_already_delivered", reviewed: implemented, delivered: implemented, protectedInput: true, wantRelease: true},
		{name: "observed_unreleased_head", reviewed: implemented, delivered: "unreleased-head", wantOwed: []string{"d"}},
		{name: "same_head_with_stale_join", reviewed: implemented, delivered: implemented, staleJoin: true, wantOwed: []string{"d"}},
		{name: "standing_read_without_an_independent_pass", reviewed: "later-reviewed-head", delivered: "later-reviewed-head",
			withdrawnPass: true, wantOwed: []string{"d"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := independentMergeFixture(t, tc.reviewed, tc.shared, tc.protectedInput)
			key, pr := f.issue.Key, f.pulls["d"]
			if tc.protectedInput {
				input := f.pulls["a"]
				mustTake(t, "a's earlier merge to the protected branch", applyFactsRaw(t, f.pool, f.engine)("merged-a", intake.PullRequestMerged{
					Repo: input.Repo, Number: input.Number, HeadSHA: input.HeadSHA, MergeSHA: "merge-a",
					Base: f.issue.DefaultBranch, MergedAt: stepClock.Add(time.Minute),
				}))
				if got := pullRequestsOf(t, f.pool, key)[input.Number]; !got.MergedAsOwn || got.State != record.PullRequestMerged || got.Base != f.issue.DefaultBranch {
					t.Fatalf("a's earlier merge = %+v, want its own pull merged to %s", got, f.issue.DefaultBranch)
				}
			}
			f.signOff()
			if tc.carry {
				f.push(tc.delivered)
			}
			if tc.shared || tc.protectedInput {
				proveTaskHead(t, f.pool, f.engine, key, "d")
			} else {
				f.answerOwnRead()
			}
			if tc.carry {
				read, queued := f.queuedForwardRead("d")
				if !queued || !read.Carry || read.From != implemented || read.Head != tc.delivered {
					t.Fatalf("forward read = %+v, queued = %t, want a carry from %s to %s", read, queued, implemented, tc.delivered)
				}
				f.answerForwardRead(read, true)
			}
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, key, "settle:independent-merge")
			})
			if starts := startsOfTask(t, f.pool, key, claim.RoleMerger, "d"); len(starts) != 1 {
				t.Errorf("core merge gate queued %d starts, want one at its standing head", len(starts))
				return
			}
			var standingJoin map[string]string
			if tc.staleJoin {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					ctx, records := t.Context(), record.NewStore()
					stored, err := records.Plan(ctx, tx, key, 1)
					if err != nil {
						return err
					}
					task, ok := stored.TaskOf("d")
					if !ok || task.JoinedHead != implemented || task.JoinedInputs[record.ReadInputsKey("d")] == "" {
						t.Fatalf("d has no recorded join at %s: %+v", implemented, task)
					}
					standingJoin = task.JoinedInputs
					stale := maps.Clone(standingJoin)
					stale[record.ReadInputsKey("d")] = record.ReadInputsDigest(map[string]string{"input": "older-head"})
					return records.SetJoinedHeads(ctx, tx, key, 1, "d", task.JoinedHead, stale)
				})
			}
			if tc.withdrawnPass {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return record.NewStore().PutAttestation(t.Context(), tx, record.Attestation{Issue: key, Generation: 1,
						Task: "d", Attester: "d", Position: 2, Entry: 2, SourceHead: implemented, ReadHead: tc.reviewed,
						Verdict: "read", Report: "review read after the old pass ceased to stand"})
				})
			}
			if !tc.wantRelease {
				pr.HeadSHA = tc.delivered
				seedPR(t, f.pool, pr)
			}
			onTask(t, f.pool, f.engine, key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				if tc.staleJoin {
					task, _ := s.plan.TaskOf("d")
					evidence, err := f.engine.store.Attestations(ctx, tx, key, 1)
					if err != nil {
						return err
					}
					pull, err := f.engine.scopePullRequestRow(ctx, tx, s)
					if err != nil {
						return err
					}
					if task.PassedHead != implemented || pull == nil || pull.HeadSHA != implemented ||
						!s.plan.IndependentPassStands("d", evidence) || s.plan.ReadStandsOnPull(task, pull, evidence) {
						t.Fatalf("want d's open pull and independent pass at %s with a stale joined read, got task %+v, pull %+v and evidence %+v",
							implemented, task, pull, evidence)
					}
				}
				if tc.withdrawnPass {
					task, _ := s.plan.TaskOf("d")
					evidence, err := f.engine.store.Attestations(ctx, tx, key, 1)
					if err != nil {
						return err
					}
					if task.JoinedHead != tc.delivered || !s.plan.ReadStands(task, evidence) || s.plan.IndependentPassStands("d", evidence) {
						t.Fatalf("want d's joined read at %s still standing but no independent pass, got task %+v and evidence %+v", tc.delivered, task, evidence)
					}
				}
				got, err := f.engine.mergeAttested(ctx, tx, &s)
				if err == nil && got != tc.wantRelease {
					t.Errorf("engine merge gate at %s = %t, want %t", tc.delivered, got, tc.wantRelease)
				}
				return err
			})
			apply := applyFactsRaw(t, f.pool, f.engine)
			const merge = "merge-d"
			mustTake(t, "the observed merge", apply("merged-d", intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number,
				HeadSHA: tc.delivered, MergeSHA: merge, Base: pr.Base, MergedAt: stepClock.Add(20 * time.Minute)}))
			issue := issueOf(t, f.pool, f.engine, key)
			if issue.Phase != phase.Verifying || issue.Merge.Head != tc.delivered || issue.Merge.SHA != merge {
				t.Fatalf("after the merge: phase %s, delivery %+v, want verifying at %s (%s)", issue.Phase, issue.Merge, tc.delivered, merge)
			}
			if task := tasksOf(t, f.pool, f.engine, key)["d"]; task.PassedHead != implemented || task.Place.Kind != record.PlaceMerge {
				t.Errorf("merge intake left d at %+v with PassedHead %q, want its merge place with %q", task.Place, task.PassedHead, implemented)
			}
			answer := answerOf(key, nil, passing("goal", merge))
			read := func(id string, at time.Time) {
				t.Helper()
				mustTake(t, "the read of the goal checks", apply(id, intake.CloseChecksRead{Issue: key, Generation: 1, ReadAt: at, Answer: &answer}))
			}
			read("checks-after-delivery", stepClock.Add(21*time.Minute))
			issue = issueOf(t, f.pool, f.engine, key)
			wait, err := storedWaitOf(issue)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(wait.IndependentPassesOwed, tc.wantOwed) {
				t.Errorf("checked close owes %v, want %v", wait.IndependentPassesOwed, tc.wantOwed)
			}
			if len(tc.wantOwed) != 0 {
				if issue.Phase != phase.Verifying || issue.ClosedOnChecksAt != nil || wait.Unread != nil {
					t.Fatalf("after the passing goal read: phase %s, closed %v, unread %+v, want verifying for independent evidence", issue.Phase, issue.ClosedOnChecksAt, wait.Unread)
				}
				if wait.IndependentPassHeads["d"] != tc.delivered {
					t.Errorf("checked close requires d at %q, want %q", wait.IndependentPassHeads["d"], tc.delivered)
				}
				projected := independentMergeState(t, f)
				if projected.Why == nil || !strings.Contains(projected.Why.Reason, tc.delivered) {
					t.Errorf("checked-close why = %+v, want it to name delivered head %s", projected.Why, tc.delivered)
				}
				if tc.staleJoin {
					seedRecord(t, f.pool, func(tx pgx.Tx) error {
						return record.NewStore().SetJoinedHeads(t.Context(), tx, key, 1, "d", tc.delivered, standingJoin)
					})
					read("checks-with-current-joined-read", stepClock.Add(22*time.Minute))
				} else {
					seedRecord(t, f.pool, func(tx pgx.Tx) error {
						return record.NewStore().PutAttestation(t.Context(), tx, record.Attestation{Issue: key, Generation: 1,
							Task: "d", Attester: "d", Position: 2, Entry: 2, SourceHead: tc.delivered, ReadHead: tc.delivered,
							Verdict: "pass", Report: "independent check of delivered work"})
					})
					read("checks-with-delivered-head-pass", stepClock.Add(22*time.Minute))
				}
				issue = issueOf(t, f.pool, f.engine, key)
			}
			if issue.Phase != phase.Done || issue.ClosedOnChecksAt == nil {
				t.Errorf("after checked close, phase = %s and closed = %v, want done on checks", issue.Phase, issue.ClosedOnChecksAt)
			}
			assertTask(t, tasksOf(t, f.pool, f.engine, key), "d", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
		})
	}
}

func TestAssignedApprovalWaitsForTheNativeJoinedReadAtTheSameHead(t *testing.T) {
	t.Parallel()
	const head = "d111111111111111111111111111111111111111"
	const merge = "d222222222222222222222222222222222222222"
	f := independentMergeFixture(t, head, true, false)
	key, pr := f.issue.Key, f.pulls["d"]
	ctx, records := t.Context(), record.NewStore()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		inputs, ready := stored.JoinInputs("d")
		if !ready || inputs["a"] != "head-a" {
			t.Fatalf("d has no join input at head-a: %v, ready %t", inputs, ready)
		}
		if err := records.SetPassedHead(ctx, tx, key, 1, "d", head); err != nil {
			return err
		}
		if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "d", Attester: "d",
			Position: 2, Entry: 1, SourceHead: head, ReadHead: head, Verdict: "pass", Report: "rev-d-d"}); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, key, 1, "d", head, inputs)
	})
	f.signOff()
	proveTaskHead(t, f.pool, f.engine, key, "d")
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "the observed merge", apply("merged-assigned-d", intake.PullRequestMerged{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: head, MergeSHA: merge, Base: pr.Base, MergedAt: stepClock.Add(20 * time.Minute),
	}))
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "d", Attester: "d",
			Position: 2, Entry: 2, SourceHead: head, ReadHead: head, Verdict: "read", Report: "d's ordinary pass was withdrawn"}); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		assignment := record.ReviewAssignment{Issue: key, Generation: 1, TreeGeneration: issue.TreeRun(), Repo: pr.Repo,
			Number: pr.Number, Head: head}
		assignment.Delivered, err = record.ReviewOfDelivery(ctx, records, tx, *issue, assignment, f.engine.cfg.RepositoryRenames)
		if err != nil {
			return err
		}
		if assignment.Delivered == nil || assignment.Delivered.Targets["d"].Head != head {
			t.Fatalf("d has no eligible assigned review at %s: %+v", head, assignment.Delivered)
		}
		assignment.Delivered.Entry = 4001
		kept, err := record.RecordAssignedReview(ctx, tx, assignment, "session-of-assigned-review", 81, "retained-report", "pass")
		if err == nil && !kept {
			t.Fatal("did not save the assigned approval report")
		}
		return err
	})

	setInputRead := func(entry int64, read string, nativeStands bool) {
		t.Helper()
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "a", Attester: "a",
				Position: 2, Entry: entry, SourceHead: "head-a", ReadHead: read, Verdict: "pass", Report: "independent input check"}); err != nil {
				return err
			}
			issue, err := records.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			stored, err := records.Plan(ctx, tx, key, 1)
			if err != nil {
				return err
			}
			evidence, err := records.Attestations(ctx, tx, key, 1)
			if err != nil {
				return err
			}
			pull, err := records.PullRequestRowByNumber(ctx, tx, pr.Repo, pr.Number)
			if err != nil {
				return err
			}
			assigned, err := record.AssignedReviewStands(ctx, records, tx, *issue, stored, "d", head)
			if err != nil {
				return err
			}
			task, found := stored.TaskOf("d")
			if !found || task.PassedHead != head || pull == nil || pull.HeadSHA != head ||
				stored.IndependentPassStands("d", evidence) || !assigned || stored.ReadStandsOnPull(task, pull, evidence) != nativeStands {
				t.Fatalf("fixture at %s: need assigned approval, no ordinary pass, and native read standing = %t", read, nativeStands)
			}
			return nil
		})
	}
	check := func(id string, minute time.Duration) record.Issue {
		t.Helper()
		answer := answerOf(key, nil, passing("goal", merge))
		mustTake(t, "the passing goal check read", apply(id, intake.CloseChecksRead{
			Issue: key, Generation: 1, ReadAt: stepClock.Add(minute * time.Minute), Answer: &answer,
		}))
		return issueOf(t, f.pool, f.engine, key)
	}
	setInputRead(2, "a-reread-on-later-head", false)
	issue := check("goal-while-native-read-is-stale", 21)
	wait, err := storedWaitOf(issue)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Phase != phase.Verifying || issue.ClosedOnChecksAt != nil ||
		!slices.Contains(wait.IndependentPassesOwed, "d") || wait.IndependentPassHeads["d"] != head {
		t.Fatalf("assigned approval bypassed the stale equal-head joined read: phase %s, closed %v, debt %v at %v",
			issue.Phase, issue.ClosedOnChecksAt, wait.IndependentPassesOwed, wait.IndependentPassHeads)
	}
	setInputRead(3, "head-a", true)
	if issue = check("goal-after-native-read-stands", 22); issue.Phase != phase.Done || issue.ClosedOnChecksAt == nil {
		t.Errorf("the assigned approval with a standing native joined read should close on checks: phase %s, closed %v",
			issue.Phase, issue.ClosedOnChecksAt)
	}
}

func independentMergeFixture(t *testing.T, reviewed string, shared, protectedInput bool) *mergesOfMainGate {
	t.Helper()
	ship := planTask{id: "d", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "rev-d", "owner"},
		state: record.TaskRunning, place: stepPlace(3)}
	var tasks []planTask
	if shared || protectedInput {
		ship.needs = []string{"a"}
		tasks = append(tasks, planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-a", "test-a"},
			state: record.TaskDone, place: stepPlace(2)})
	}
	f := newAttestationFixture(t, append(tasks, ship)...)
	f.engine.cfg.ProductionCheckRole = ""
	key, pr := f.issue.Key, f.pulls["d"]
	pr.Base, pr.HeadSHA = f.issue.DefaultBranch, reviewed
	seedPR(t, f.pool, pr)
	f.pulls["d"] = pr
	if shared {
		run := seedRunAt(t, f.pool, key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, agentClaim(t, key, "test-a"),
			record.RunEntry{Entry: 1, Task: "the test of a on the shared branch"}, stepClock, true)
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			ctx, records := t.Context(), record.NewStore()
			if tag, err := tx.Exec(ctx, `update step_starts set branch = $2
				where issue = $1 and generation = 1 and task = 'a' and kind = 'step' and place = 2 and starts = $3`,
				key, pr.Branch, run.Ref.Starts()); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("put the test run on the shared branch: %v, %v", tag, err)
			}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
			bound, ran, err := records.PullRequestRowOfLatestRun(ctx, tx, run.Ref.Task(), stepPlace(2))
			if err == nil && (!ran || bound == nil || bound.Repo != pr.Repo || bound.Number != pr.Number) {
				t.Fatalf("the shared branch's latest test run names %+v, want %s#%d", bound, pr.Repo, pr.Number)
			}
			return err
		})
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if shared {
			if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "a", Attester: "a",
				Position: 2, Entry: 1, SourceHead: "head-a", ReadHead: "head-a", Verdict: "pass", Report: "independent test of a"}); err != nil {
				return err
			}
		}
		if err := records.SetPassedHead(ctx, tx, key, 1, "d", "head-d"); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: agentClaim(t, key, "rev-d"),
			StepTask: "d", StepPlace: 2, Entry: 1, HandoffCommit: reviewed, HandoffRecord: "rev-d-d", HandoffVersion: 1, Verdict: "pass",
			CompletedAt: stepClock, Decision: &record.ReviewDecision{State: "approved", Head: reviewed}}); err != nil {
			return err
		}
		return records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "d", Attester: "d", Position: 2,
			Entry: 1, SourceHead: "head-d", ReadHead: reviewed, Verdict: "pass", Report: "rev-d-d"})
	})
	seedRunAt(t, f.pool, key, 1, record.StepPlace{Task: "d", Kind: record.PlaceStep, Place: 2}, agentClaim(t, key, "rev-d"),
		record.RunEntry{Entry: 1, Task: "the completed review of d"}, stepClock, false)
	return &mergesOfMainGate{attestationFixture: f, head: reviewed}
}

func independentMergeState(t *testing.T, f *mergesOfMainGate) api.Issue {
	t.Helper()
	var state api.State
	if err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		var err error
		state, err = projection.Project(t.Context(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: f.issue.Project, Now: stepClock,
			SameRepository: f.engine.cfg.RepositoryRenames.Same,
		})
		return err
	}); err != nil {
		t.Fatalf("project the state: %v", err)
	}
	issue, ok := state.Issues[f.issue.Key]
	if !ok {
		t.Fatalf("projected state has no issue %s", f.issue.Key)
	}
	return issue
}
