package record

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Every writer of a row an issue's record is read from (issueColumns: its row of issues, its
// hold's row of issue_holds and its plan's rows in issue_plans, plan_tasks and plan_steps) names
// exactly the issues its statement wrote (IssueRecordsSince), so a read by key of the issues a
// pass's writes named reads every record those writes changed (admit's refreshIssues). Each case
// that is no control names in writer the function of record its write calls; textcheck's
// TestEveryWriterOfAnIssueRecordIsACaseOfItsNamingTest fails each writer of an issue's record that
// no case names and each case whose write calls no function of the name its writer holds. A writer
// whose statement selects its rows by tree or by project names each key the statement matched:
// its case seeds two issues the statement matches and one it does not, and wants the two named and
// not the third. The controls, whose names open with "control: ", are statements that match no
// row, which name nothing. Each case runs in a transaction of its own, rolled back, after a seed
// of its own made in a ctx that keeps no writes; the mark is taken after the seed, in the ctx the
// write runs in.
func TestEachWriterOfAnIssueRecordNamesTheIssuesItWrote(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	// key is every case's issue, the root of its own tree; member is a second issue of key's tree,
	// and other an issue of a tree of its own, which the cases that need an issue the write must
	// not name seed (treeAndOther).
	const key, member, other, generation = "LEGION-340", "LEGION-341", "LEGION-343", 3
	at := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	merge := Merge{Number: 1340, Head: "h1", SHA: "m1", Base: "main", Repo: "acme/widgets", MergedAt: at}
	slot := Slot{Issue: key, Index: 7, AdmittedAt: at}
	type step func(t *testing.T, ctx context.Context, tx pgx.Tx)
	steps := func(all ...step) step {
		return func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			for _, s := range all {
				s(t, ctx, tx)
			}
		}
	}
	sql := func(statement string, args ...any) step {
		return func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := tx.Exec(ctx, statement, args...)
			must(t, err)
		}
	}
	// treeAndOther seeds member in key's tree and other in a tree of its own.
	treeAndOther := func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		inTree := issueFixture(member)
		inTree.Tree = key
		must(t, putIssue(ctx, tx, records, inTree))
		must(t, putIssue(ctx, tx, records, issueFixture(other)))
	}
	permits := func(keys ...string) step {
		return func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			for _, k := range keys {
				granted, err := records.GrantRunPermit(ctx, tx, k, RunPermit{Generation: generation, GrantedAt: at, Source: RunPermitAdmission})
				must(t, err)
				if !granted {
					t.Fatalf("the seed granted %s no run permit", k)
				}
			}
		}
	}
	bindings := func(keys ...string) step {
		return func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			for _, k := range keys {
				must(t, records.BindSlot(ctx, tx, k, SlotBinding{Tree: key, Generation: generation, Task: "a", PullRequest: 1340,
					ReviewEntry: 1, Head: "h1", ApprovedAt: at}))
			}
		}
	}
	confirmations := func(keys ...string) step {
		return func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			for _, k := range keys {
				must(t, records.ConfirmNeverMerged(ctx, tx, k))
			}
		}
	}
	releaseMarks := func(keys ...string) step {
		return sql("update issues set released_for_wait_at = $2 where key = any($1)", keys, at)
	}
	seedPlan := func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		v, tasks, planSteps := ownersPlan(key, generation, 1, "architect-340", planGivenAt)
		must(t, records.PutPlan(ctx, tx, v, tasks, planSteps))
	}
	task := TaskID{issue: key, generation: generation, id: "a"}
	running := steps(seedPlan, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		must(t, records.MoveTask(ctx, tx, task, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
	})
	waitingForItsAgent := steps(running, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		must(t, records.SetStepWait(ctx, tx, key, generation, "a", StepWaitAgent, &at))
	})
	clearTree := func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		_, err := records.ClearTreeGeneration(ctx, tx, key, generation, forgetNothing)
		must(t, err)
	}
	clearIssue := func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		_, err := records.ClearGeneration(ctx, tx, issueFixture(key), forgetNothing)
		must(t, err)
	}
	for _, tc := range []struct {
		name        string
		writer      string
		seed, write step
		// named is the issues IssueRecordsSince wants named after the write, in key order.
		named []string
	}{
		{name: "PutStanding", writer: "PutStanding", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutStanding(ctx, tx, issueFixture(key), PhaseCopy{Phase: phase.Implementing}))
		}, named: []string{key}},
		{name: "PutStandingNotingGatewayClass", writer: "PutStandingNotingGatewayClass", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.PutStandingNotingGatewayClass(ctx, tx, issueFixture(key), PhaseCopy{Phase: phase.Implementing})
			must(t, err)
		}, named: []string{key}},
		{name: "SetCheckStatesSeq", writer: "SetCheckStatesSeq", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.SetCheckStatesSeq(ctx, tx, key, 7))
		}, named: []string{key}},
		{name: "control: SetCheckStatesSeq of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.SetCheckStatesSeq(ctx, tx, "LEGION-999", 7))
		}},
		{name: "MarkIssueMoved", writer: "MarkIssueMoved", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.MarkIssueMoved(ctx, tx, key, at))
		}, named: []string{key}},
		{name: "control: MarkIssueMoved of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.MarkIssueMoved(ctx, tx, "LEGION-999", at))
		}},
		{name: "MarkHoldBegan", writer: "MarkHoldBegan", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.MarkHoldBegan(ctx, tx, key, at))
		}, named: []string{key}},
		{name: "MarkTreeStalledTold", writer: "MarkTreeStalledTold", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.MarkTreeStalledTold(ctx, tx, key, at))
		}, named: []string{key}},
		{name: "FillIssueRepository", writer: "FillIssueRepository", seed: sql("update issues set repo = '', default_branch = '', github_repo = '' where key = $1", key),
			write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				must(t, records.FillIssueRepository(ctx, tx, key, "acme/widgets", "main", "Acme/Widgets"))
			}, named: []string{key}},
		{name: "NameIssueRepository", writer: "NameIssueRepository", seed: sql("update issues set github_repo = '' where key = $1", key),
			write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				must(t, records.NameIssueRepository(ctx, tx, key, "acme/widgets", "Acme/Widgets"))
			}, named: []string{key}},
		{name: "CorrectIssueRepository", writer: "CorrectIssueRepository", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.CorrectIssueRepository(ctx, tx, key, "acme/tools", "main", "Acme/Tools", at)
			must(t, err)
		}, named: []string{key}},
		{name: "control: CorrectIssueRepository onto the repository the record holds", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.CorrectIssueRepository(ctx, tx, key, "acme/widgets", "main", "Acme/Widgets", at)
			must(t, err)
		}},
		{name: "NoteIssueRepositoryChange", writer: "NoteIssueRepositoryChange", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.NoteIssueRepositoryChange(ctx, tx, key, &RepositoryChange{Pending: "acme/tools", Reason: "not installed"}))
		}, named: []string{key}},
		{name: "RenameIssueRepository", writer: "RenameIssueRepository", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := RenameIssueRepository(ctx, tx, key, "acme/widgets", "acme/gadgets")
			must(t, err)
		}, named: []string{key}},
		{name: "control: RenameIssueRepository of a repository the record is not on", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := RenameIssueRepository(ctx, tx, key, "acme/tools", "acme/gadgets")
			must(t, err)
		}},
		{name: "PutMergeSnapshot", writer: "PutMergeSnapshot", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.PutMergeSnapshot(ctx, tx, key, merge)
			must(t, err)
		}, named: []string{key}},
		{name: "control: PutMergeSnapshot older than the one recorded", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.PutMergeSnapshot(ctx, tx, key, merge)
			must(t, err)
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.PutMergeSnapshot(ctx, tx, key, Merge{Number: 1339, SHA: "m0", MergedAt: at.Add(-time.Hour)})
			must(t, err)
		}},
		{name: "CompleteMergeSnapshot", writer: "CompleteMergeSnapshot", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, _, err := records.CompleteMergeSnapshot(ctx, tx, key, merge)
			must(t, err)
		}, named: []string{key}},
		{name: "ClearEarlierRunPullRequest", writer: "ClearEarlierRunPullRequest", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: key, Repo: merge.Repo, Number: merge.Number, Branch: "legion/" + key,
				HeadSHA: merge.Head, MergeSHA: merge.SHA, Base: merge.Base, MergedAt: at, HeadUpdatedAt: at, State: PullRequestMerged,
				Failing: []string{}, Cancelled: []string{}}))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ClearEarlierRunPullRequest(ctx, tx, key, merge.Repo, merge.Number))
		}, named: []string{key}},
		{name: "PutNextChangeStart", writer: "PutNextChangeStart", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutNextChangeStart(ctx, tx, key, Merge{Number: 1340, Base: "main", Head: "h1"}))
		}, named: []string{key}},
		{name: "FillNextChangeStartHead", writer: "FillNextChangeStartHead", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutNextChangeStart(ctx, tx, key, Merge{Number: 1340, Base: "main"}))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.FillNextChangeStartHead(ctx, tx, key, 1340, "h1")
			must(t, err)
		}, named: []string{key}},
		{name: "ConfirmNeverMerged", writer: "ConfirmNeverMerged", write: confirmations(key), named: []string{key}},
		{name: "ConsumeNeverMergedConfirmation", writer: "ConsumeNeverMergedConfirmation", seed: confirmations(key),
			write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				_, err := records.ConsumeNeverMergedConfirmation(ctx, tx, key)
				must(t, err)
			}, named: []string{key}},
		{name: "control: ConsumeNeverMergedConfirmation with none standing", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.ConsumeNeverMergedConfirmation(ctx, tx, key)
			must(t, err)
		}},
		{name: "GrantRunPermit", writer: "GrantRunPermit", write: permits(key), named: []string{key}},
		{name: "ClearRunPermit", writer: "ClearRunPermit", seed: permits(key), write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ClearRunPermit(ctx, tx, key, generation))
		}, named: []string{key}},
		{name: "CutOverRunPermits", writer: "CutOverRunPermits", seed: steps(treeAndOther, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			// other stands at admitted with no slot and no release: no run in flight.
			admitted := issueFixture(other)
			admitted.Phase = phase.Admitted
			must(t, putIssue(ctx, tx, records, admitted))
		}), write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			if _, cut, err := records.CutOverRunPermits(ctx, tx, "LEGION", at); err != nil || !cut {
				t.Fatalf("CutOverRunPermits = %t, %v; want the project's cutover taken", cut, err)
			}
		}, named: []string{key, member}},
		{name: "BindSlot", writer: "BindSlot", write: bindings(key), named: []string{key}},
		{name: "ClearSlotBinding", writer: "ClearSlotBinding", seed: steps(treeAndOther, bindings(key, other)),
			write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				must(t, records.ClearSlotBinding(ctx, tx, key))
			}, named: []string{key}},
		{name: "StartHandout", writer: "StartHandout", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.StartHandout(ctx, tx, key))
		}, named: []string{key}},
		{name: "RestartCaughtUp", writer: "RestartCaughtUp", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.RestartCaughtUp(ctx, tx, key))
		}, named: []string{key}},
		{name: "Declare", writer: "Declare", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.Declare(ctx, tx, key, EventMark{Seq: 50, At: at}))
		}, named: []string{key}},
		{name: "TakeInThrough", writer: "TakeInThrough", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.TakeInThrough(ctx, tx, key, 50))
		}, named: []string{key}},
		{name: "ClearDeclared", writer: "ClearDeclared", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ClearDeclared(ctx, tx, key))
		}, named: []string{key}},
		{name: "SetCaughtUp", writer: "SetCaughtUp", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.SetCaughtUp(ctx, tx, key, 50))
		}, named: []string{key}},
		{name: "PutSlot that grants the run its permit", writer: "PutSlot", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutSlot(ctx, tx, slot))
		}, named: []string{key}},
		{name: "control: PutSlot that moves the slot of a run it already permitted", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutSlot(ctx, tx, slot))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutSlot(ctx, tx, Slot{Issue: key, Index: 8, AdmittedAt: at}))
		}},
		{name: "ReleaseSlotForWait", writer: "ReleaseSlotForWait", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutSlot(ctx, tx, slot))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ReleaseSlotForWait(ctx, tx, key, at))
		}, named: []string{key}},
		{name: "control: ReleaseSlotForWait of an issue holding no slot", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ReleaseSlotForWait(ctx, tx, key, at))
		}},
		{name: "ClearReleasedForWait", writer: "ClearReleasedForWait", seed: releaseMarks(key), write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ClearReleasedForWait(ctx, tx, key))
		}, named: []string{key}},
		{name: "ReleaseTreeSlots", writer: "ReleaseTreeSlots", seed: steps(treeAndOther, releaseMarks(key, member, other)),
			write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				_, err := records.ReleaseTreeSlots(ctx, tx, key)
				must(t, err)
			}, named: []string{key, member}},
		{name: "control: ReleaseTreeSlots of a tree with no release", seed: steps(treeAndOther, releaseMarks(other)), write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.ReleaseTreeSlots(ctx, tx, key)
			must(t, err)
		}},
		{name: "OweMembers", writer: "OweMembers", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.OweMembers(ctx, tx, key))
		}, named: []string{key}},
		{name: "ClearMembersOwed", writer: "ClearMembersOwed", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ClearMembersOwed(ctx, tx, key))
		}, named: []string{key}},
		{name: "RecordClaimLeft", writer: "RecordClaimLeft", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.RecordClaimLeft(ctx, tx, key, &ClaimLeft{Holder: "user:alice", Reason: ClaimLeftPerson, At: at}))
		}, named: []string{key}},
		{name: "MarkBranchStarted", writer: "MarkBranchStarted", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.MarkBranchStarted(ctx, tx, key, generation))
		}, named: []string{key}},
		{name: "ClearWaitShown", writer: "ClearWaitShown", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			encoded, err := json.Marshal(StoredWait{Entered: at, Withdrawn: []WaitWithdrawal{{ID: 1, Text: "a defect", Reason: "the architect withdrew it", At: at}}})
			must(t, err)
			sql("update issues set close_wait = $2 where key = $1", key, encoded)(t, ctx, tx)
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ClearWaitShown(ctx, tx, key, StoredWait{Withdrawn: []WaitWithdrawal{{ID: 1, At: at}}}))
		}, named: []string{key}},
		{name: "DeleteBranchPullRequests of a merged pull request", writer: "DeleteBranchPullRequests", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: key, Repo: merge.Repo, Number: merge.Number, Branch: "legion/" + key,
				HeadSHA: merge.Head, MergeSHA: merge.SHA, Base: merge.Base, MergedAt: at, HeadUpdatedAt: at, State: PullRequestMerged,
				Failing: []string{}, Cancelled: []string{}}))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.DeleteBranchPullRequests(ctx, tx, key, "legion/"+key))
		}, named: []string{key}},
		{name: "ClearGeneration of a run permit", writer: "ClearGeneration", seed: steps(treeAndOther, permits(key, other)), write: clearIssue,
			named: []string{key}},
		{name: "ClearGeneration of a slot binding", writer: "ClearGeneration", seed: steps(treeAndOther, bindings(key, other)), write: clearIssue,
			named: []string{key}},
		{name: "ClearGeneration of a never-merged confirmation", writer: "ClearGeneration", seed: steps(treeAndOther, confirmations(key, other)),
			write: clearIssue, named: []string{key}},
		{name: "control: ClearGeneration of a generation that holds nothing of the record", write: clearIssue},
		{name: "ClearChangeGeneration", writer: "ClearChangeGeneration", seed: steps(treeAndOther, permits(key, other), confirmations(key, other)),
			write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				must(t, records.ClearChangeGeneration(ctx, tx, key, generation))
			}, named: []string{key}},
		{name: "ClearTreeGeneration of run permits", writer: "ClearTreeGeneration", seed: steps(treeAndOther, permits(key, member, other)),
			write: clearTree, named: []string{key, member}},
		{name: "ClearTreeGeneration of slot bindings", writer: "ClearTreeGeneration", seed: steps(treeAndOther, bindings(key, member, other)),
			write: clearTree, named: []string{key, member}},
		{name: "ClearTreeGeneration of never-merged confirmations", writer: "ClearTreeGeneration",
			seed: steps(treeAndOther, confirmations(key, member, other)), write: clearTree, named: []string{key, member}},
		{name: "control: ClearTreeGeneration of the tree of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.ClearTreeGeneration(ctx, tx, "LEGION-999", 1, forgetNothing)
			must(t, err)
		}},
		{name: "PutPlan", writer: "PutPlan", write: seedPlan, named: []string{key}},
		{name: "CarryPlan", writer: "CarryPlan", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.CarryPlan(ctx, tx, key, generation, generation+1, false))
		}, named: []string{key}},
		{name: "DeletePlan", writer: "DeletePlan", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.DeletePlan(ctx, tx, key, generation))
		}, named: []string{key}},
		{name: "control: DeletePlan of a plan nobody gave", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.DeletePlan(ctx, tx, key, generation))
		}},
		{name: "AddPlanGiver", writer: "AddPlanGiver", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.AddPlanGiver(ctx, tx, key, generation, 1, "architect-341", at)
			must(t, err)
		}, named: []string{key}},
		{name: "control: AddPlanGiver of the giver the version names already", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.AddPlanGiver(ctx, tx, key, generation, 1, "architect-340", at)
			must(t, err)
		}},
		{name: "DeleteTasks", writer: "DeleteTasks", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.DeleteTasks(ctx, tx, key, generation, []string{"a"}))
		}, named: []string{key}},
		{name: "MoveTask", writer: "MoveTask", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.MoveTask(ctx, tx, task, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		}, named: []string{key}},
		{name: "StopTask", writer: "StopTask", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.StopTask(ctx, tx, task, "its owner stopped it"))
		}, named: []string{key}},
		{name: "PutReturnCounts", writer: "PutReturnCounts", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.PutReturnCounts(ctx, tx, key, generation, "a", ReturnCounts{Pass: 1}))
		}, named: []string{key}},
		{name: "AssignTaskBranch", writer: "AssignTaskBranch", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.AssignTaskBranch(ctx, tx, task)
			must(t, err)
		}, named: []string{key}},
		{name: "control: AssignTaskBranch of a task its branch named already", seed: steps(seedPlan, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.AssignTaskBranch(ctx, tx, task)
			must(t, err)
		}), write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.AssignTaskBranch(ctx, tx, task)
			must(t, err)
		}},
		{name: "SetJoinResult", writer: "SetJoinResult", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.SetJoinResult(ctx, tx, key, generation, "a", []string{"b"}, false))
		}, named: []string{key}},
		{name: "SetPassedHead", writer: "SetPassedHead", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.SetPassedHead(ctx, tx, key, generation, "a", "h1"))
		}, named: []string{key}},
		{name: "SetJoinedHeads", writer: "SetJoinedHeads", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.SetJoinedHeads(ctx, tx, key, generation, "a", "h1", map[string]string{"b": "h0"}))
		}, named: []string{key}},
		{name: "HoldTask", writer: "HoldTask", seed: running, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.HoldTask(ctx, tx, task, HoldEscalated))
		}, named: []string{key}},
		{name: "ReleaseTask", writer: "ReleaseTask", seed: steps(running, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.HoldTask(ctx, tx, task, HoldEscalated))
		}), write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ReleaseTask(ctx, tx, task))
		}, named: []string{key}},
		{name: "SetStepWait", writer: "SetStepWait", seed: running, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.SetStepWait(ctx, tx, key, generation, "a", StepWaitAgent, &at))
		}, named: []string{key}},
		{name: "WaitForJoin", writer: "WaitForJoin", seed: running, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := records.WaitForJoin(ctx, tx, key, generation, "a", at)
			must(t, err)
		}, named: []string{key}},
		{name: "ReportJoinedStep", writer: "ReportJoinedStep", seed: running, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ReportJoinedStep(ctx, tx, key, generation, "a", 1, 0))
		}, named: []string{key}},
		{name: "RetractJoinedReport", writer: "RetractJoinedReport", seed: steps(running, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.ReportJoinedStep(ctx, tx, key, generation, "a", 1, 0))
		}), write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.RetractJoinedReport(ctx, tx, key, generation, "a", 1, 0))
		}, named: []string{key}},
		{name: "KeepWaitedStart", writer: "KeepWaitedStart", seed: waitingForItsAgent, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.KeepWaitedStart(ctx, tx, key, generation, "a", WaitedStart{StepWaitFrom: phase.Implementing,
				StartReport: "the report", StartReason: "the reason", StartTask: "Build the widget."}))
		}, named: []string{key}},
		{name: "KeepStartAtNoAct", writer: "KeepStartAtNoAct", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, records.KeepStartAtNoAct(ctx, tx, key, generation, "a", "the reason", &Readmission{Issue: key, Seq: 50}))
		}, named: []string{key}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inRolledBackTx(t, st, func(ctx context.Context, tx pgx.Tx) {
				must(t, putIssue(ctx, tx, records, issueFixture(key)))
				if tc.seed != nil {
					tc.seed(t, ctx, tx)
				}
				kept := WithIssueWrites(ctx)
				mark := IssueRecordsMark(kept)
				tc.write(t, kept, tx)
				got, ok := IssueRecordsSince(kept, mark)
				if !ok || !slices.Equal(got, tc.named) {
					t.Fatalf("IssueRecordsSince after %s = %v, %t; want %v, true", tc.name, got, ok, tc.named)
				}
			})
		})
	}
}

// The end rule of a step's run reads three inputs the store writes - the issue's record, its pull
// request and its hand-over fence - and the fact's settle reads the runs of each issue its
// transaction wrote one of them for (IssuesWritten). So each writer of those inputs keeps its
// issue, once, in the order of its first write, in a ctx that keeps writes (WithIssueWrites); a
// writer that kept none would leave the run its write ends unended. The owner's sign-off
// (MarkSignedOff) keeps its issue too, so the fact that applies a sign-off settles that issue
// (workflow's SettleFact): without it, a sign-off that writes no other input left the issue
// unsettled. A ctx that keeps no writes keeps nothing, which is the control.
func TestEachWriterOfAnEndInputKeepsItsIssue(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	keys := []string{"LEGION-301", "LEGION-302", "LEGION-303", "LEGION-304", "LEGION-305", "LEGION-306"}
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range keys {
			must(t, writeIssue(t.Context(), tx, store, issueFixture(key)))
		}
	})
	acceptance := TaskPlace{Kind: "step", Position: 5}
	signedAt := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	write := func(ctx context.Context, tx pgx.Tx) {
		t.Helper()
		must(t, writeIssue(ctx, tx, store, issueFixture(keys[0])))
		must(t, store.PutPullRequest(ctx, tx, PullRequest{Issue: keys[1], Repo: "sjawhar/legion", Number: 1302, Branch: "legion/" + keys[1],
			HeadSHA: "b1", State: PullRequestOpen, Failing: []string{}, Cancelled: []string{}}))
		must(t, store.PutHandover(ctx, tx, Handover{Issue: keys[2], Tree: keys[2], Generation: 1}))
		must(t, store.DeleteHandover(ctx, tx, keys[3]))
		must(t, store.DeleteHandoverAt(ctx, tx, keys[4], keys[4], 1))
		must(t, store.MarkSignedOff(ctx, tx, runTask(t, tx, keys[5], 1, "default"), acceptance, signedAt))
		must(t, writeIssue(ctx, tx, store, issueFixture(keys[0])))
	}
	inTx(t, st, func(tx pgx.Tx) {
		kept := WithIssueWrites(t.Context())
		write(kept, tx)
		if got := IssuesWritten(kept); !slices.Equal(got, keys) {
			t.Fatalf("the issues the writes kept = %v, want each writer's issue once, in order: %v", got, keys)
		}
		plain := t.Context()
		write(plain, tx)
		if got := IssuesWritten(plain); got != nil {
			t.Fatalf("a ctx that keeps no writes kept %v, want nothing", got)
		}
	})
}

// IssueRecordsSince names each issue whose record a write after the mark named, in key order: a
// write by key names its key, and a write by tree names each key its statement matched (the
// releases for a wait ReleaseTreeSlots clears). An issue written before the mark is named only by a
// later write. The controls: a write that matches no row names nothing; and the zero mark, a ctx
// that keeps no writes and a ctx that keeps other writes than the mark's answer false.
func TestIssueRecordsSinceNamesTheIssuesWrittenAfterTheMark(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	const before, moved, released, tree = "LEGION-321", "LEGION-322", "LEGION-323", "LEGION-320"
	at := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range []string{tree, before, moved, released} {
			issue := issueFixture(key)
			issue.Tree = tree
			must(t, putIssue(t.Context(), tx, store, issue))
		}
		_, err := tx.Exec(t.Context(), "update issues set released_for_wait_at = $2 where key = $1", released, at)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		ctx := WithIssueWrites(t.Context())
		must(t, store.MarkIssueMoved(ctx, tx, before, at))
		mark := IssueRecordsMark(ctx)
		if got, ok := IssueRecordsSince(ctx, mark); !ok || len(got) != 0 {
			t.Fatalf("the issues named after a mark no write follows = %v, %t; want none, true", got, ok)
		}
		must(t, store.MarkIssueMoved(ctx, tx, moved, at))
		if _, err := store.ReleaseTreeSlots(ctx, tx, tree); err != nil {
			t.Fatal(err)
		}
		must(t, store.MarkIssueMoved(ctx, tx, "LEGION-999", at))
		if got, ok := IssueRecordsSince(ctx, mark); !ok || !slices.Equal(got, []string{moved, released}) {
			t.Fatalf("the issues named after the mark = %v, %t; want %v, true: the write by key and the tree's release", got, ok, []string{moved, released})
		}
		rewritten := issueFixture(before)
		rewritten.Tree = tree
		must(t, putIssue(ctx, tx, store, rewritten))
		if got, ok := IssueRecordsSince(ctx, mark); !ok || !slices.Equal(got, []string{before, moved, released}) {
			t.Fatalf("the issues named after a later write of %s = %v, %t; want %v, true", before, got, ok, []string{before, moved, released})
		}
		for name, control := range map[string]struct {
			ctx  context.Context
			mark IssueRecordMark
		}{
			"the zero mark":                 {ctx, IssueRecordMark{}},
			"a ctx that keeps no writes":    {t.Context(), mark},
			"a ctx that keeps other writes": {WithIssueWrites(t.Context()), mark},
		} {
			if got, ok := IssueRecordsSince(control.ctx, control.mark); ok || got != nil {
				t.Errorf("%s: IssueRecordsSince = %v, %t; want nothing, false", name, got, ok)
			}
		}
	})
}

// A fact runs the admission pass only where its transaction wrote a record of the project that
// admission reads (RecordsWritten). Every writer of those rows keeps the mark in a ctx that keeps
// writes when its statement matches a row, a row set to the value it held among them, and only
// the writers of an issue's record, pull request and hand-over fence name the issue among
// IssuesWritten, which the end of a step's run reads: the movement and the phase rows a late
// handoff writes keep the mark and name no issue. The controls are a statement that matches no
// row (a fence that refuses it, a key that names none), the repository backfill, which runs
// outside any fact, and a ctx that keeps no writes. Each case runs in a transaction of its own,
// rolled back, after a seed of its own made without the mark.
func TestEachWriterOfARecordThePassReadsKeepsTheMark(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	const key, generation = "LEGION-310", 3
	at := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := DispatchReading{Key: key, Project: "LEGION", Seq: 5, Status: Carry("todo"), ClaimedBy: "session:ses-1", ClaimSeq: 5}
	ask := RootAsk{Issue: key, Ask: "ask-q", Kind: AskQuestion, Open: true, Seq: 5, WaitingOn: "human", WaitingOnSeq: 5}
	older := ask
	older.Seq, older.WaitingOn, older.WaitingOnSeq = 4, "agent", 4
	gate := DesignGate{Issue: key, Step: DesignStepSpec, ArtifactID: "doc-spec", LatestVersion: 1}
	phaseRow := PhaseRow{Issue: key, Role: claim.RoleTester, Claim: "legion-LEGION-310-tester"}
	slot := Slot{Issue: key, Index: 7, AdmittedAt: at}
	merge := Merge{Number: 1310, Head: "h1", SHA: "m1", Base: "main", Repo: "acme/widgets", MergedAt: at}
	merged := PullRequest{Issue: key, Repo: "acme/widgets", Number: 1310, Branch: "legion/" + key, HeadSHA: "h1", HeadUpdatedAt: at,
		State: PullRequestMerged, Failing: []string{}, Cancelled: []string{}}
	architectRow := PhaseRow{Issue: key, Role: claim.RoleArchitect, Claim: "legion-LEGION-310-architect"}
	type step func(t *testing.T, ctx context.Context, tx pgx.Tx)
	seedPlan := func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		v, tasks, steps := ownersPlan(key, generation, 1, "architect-310", planGivenAt)
		must(t, store.PutPlan(ctx, tx, v, tasks, steps))
	}
	sql := func(statement string) step {
		return func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := tx.Exec(ctx, statement)
			must(t, err)
		}
	}
	for _, tc := range []struct {
		name        string
		seed, write step
		// marks is whether the write keeps the mark, and issue whether it names key among the
		// issues written.
		marks, issue bool
	}{
		{name: "an issue's record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, writeIssue(ctx, tx, store, issueFixture(key)))
		}, marks: true, issue: true},
		{name: "its movement", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkIssueMoved(ctx, tx, key, at))
		}, marks: true},
		{name: "control: a movement older than the one recorded", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkIssueMoved(ctx, tx, key, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))
		}},
		{name: "control: the movement of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkIssueMoved(ctx, tx, "LEGION-999", at))
		}},
		{name: "its stalled tree told", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkTreeStalledTold(ctx, tx, key, at))
		}, marks: true},
		{name: "its merge snapshot", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			if _, err := store.PutMergeSnapshot(ctx, tx, key, merge); err != nil {
				t.Fatal(err)
			}
		}, marks: true, issue: true},
		{name: "control: a merge snapshot older than the one recorded", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			if _, err := store.PutMergeSnapshot(ctx, tx, key, merge); err != nil {
				t.Fatal(err)
			}
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			if _, err := store.PutMergeSnapshot(ctx, tx, key, Merge{Number: 1309, SHA: "m0", MergedAt: at.Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a phase row", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, phaseRow))
		}, marks: true},
		{name: "a clear of its generation", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, phaseRow))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearGeneration(ctx, tx, issueFixture(key), forgetNothing)
			must(t, err)
		}, marks: true},
		{name: "a clear of its tree's generation", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, phaseRow))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearTreeGeneration(ctx, tx, key, issueFixture(key).Generation, forgetNothing)
			must(t, err)
		}, marks: true},
		{name: "a clear of its tree's generation that raises the tree's run alone", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearTreeGeneration(ctx, tx, key, issueFixture(key).Generation, forgetNothing)
			must(t, err)
		}, marks: true},
		{name: "control: a clear of the tree of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearTreeGeneration(ctx, tx, "LEGION-999", 1, forgetNothing)
			must(t, err)
		}},
		{name: "a clear that deletes a gate alone", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutGate(ctx, tx, gate))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearGeneration(ctx, tx, issueFixture(key), forgetNothing)
			must(t, err)
		}, marks: true},
		{name: "control: a clear of a generation that holds nothing", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearGeneration(ctx, tx, issueFixture(key), forgetNothing)
			must(t, err)
		}},
		// The clear saves the merged row's merge as the issue's snapshot before it deletes the row
		// (clearPullRequests), and the snapshot's writer names the issue.
		{name: "a next change's clear of its merged pull request", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPullRequest(ctx, tx, merged))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearChangeGeneration(ctx, tx, key, issueFixture(key).Generation))
		}, marks: true, issue: true},
		{name: "a next change's clear of its phase rows", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, phaseRow))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearChangeGeneration(ctx, tx, key, issueFixture(key).Generation))
		}, marks: true},
		{name: "control: a next change's clear of a root's architect row, which it keeps", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, architectRow))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearChangeGeneration(ctx, tx, key, issueFixture(key).Generation))
		}},
		{name: "a handout", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.StartHandout(ctx, tx, key))
		}, marks: true},
		{name: "a restart of the catch-up cursor", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.RestartCaughtUp(ctx, tx, key))
		}, marks: true},
		{name: "a hand-back declared", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.Declare(ctx, tx, key, EventMark{Seq: 50, At: at}))
		}, marks: true},
		{name: "the hand-backs taken in", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.TakeInThrough(ctx, tx, key, 50))
		}, marks: true},
		{name: "a hand-back cleared", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearDeclared(ctx, tx, key))
		}, marks: true},
		{name: "the catch-up cursor raised", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.SetCaughtUp(ctx, tx, key, 50))
		}, marks: true},
		{name: "a slot", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutSlot(ctx, tx, slot))
		}, marks: true},
		{name: "a slot released", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutSlot(ctx, tx, slot))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ReleaseSlot(ctx, tx, key))
		}, marks: true},
		{name: "control: the release of a slot nobody holds", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ReleaseSlot(ctx, tx, key))
		}},
		{name: "a slot released for a wait", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutSlot(ctx, tx, slot))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ReleaseSlotForWait(ctx, tx, key, at))
		}, marks: true},
		{name: "the release for a wait cleared", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearReleasedForWait(ctx, tx, key))
		}, marks: true},
		{name: "a tree's slots released", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutSlot(ctx, tx, slot))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ReleaseTreeSlots(ctx, tx, key)
			must(t, err)
		}, marks: true},
		{name: "control: the release of a tree that holds no slot and no release", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ReleaseTreeSlots(ctx, tx, key)
			must(t, err)
		}},
		{name: "members owed", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.OweMembers(ctx, tx, key))
		}, marks: true},
		{name: "members owed cleared", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearMembersOwed(ctx, tx, key))
		}, marks: true},
		{name: "the claim a release left", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.RecordClaimLeft(ctx, tx, key, &ClaimLeft{Holder: "user:alice", Reason: ClaimLeftPerson, At: at}))
		}, marks: true},
		{name: "control: the claim left of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.RecordClaimLeft(ctx, tx, "LEGION-999", &ClaimLeft{Holder: "user:alice", Reason: ClaimLeftPerson, At: at}))
		}},
		{name: "the start at its branch marked", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkBranchStarted(ctx, tx, key, generation))
		}, marks: true},
		{name: "control: a branch start marked at a generation the mark already stands at", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkBranchStarted(ctx, tx, key, generation))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkBranchStarted(ctx, tx, key, generation))
		}},
		{name: "a withdrawal cleared from the stored wait", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			encoded, err := json.Marshal(StoredWait{Entered: at, Withdrawn: []WaitWithdrawal{{ID: 1, Text: "a defect", Reason: "the architect withdrew it", At: at}}})
			must(t, err)
			_, err = tx.Exec(ctx, "update issues set close_wait = $2 where key = $1", key, encoded)
			must(t, err)
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearWaitShown(ctx, tx, key, StoredWait{Withdrawn: []WaitWithdrawal{{ID: 1, At: at}}}))
		}, marks: true},
		{name: "control: the wait cleared of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearWaitShown(ctx, tx, "LEGION-999", StoredWait{Withdrawn: []WaitWithdrawal{{ID: 1, At: at}}}))
		}},
		{name: "control: the repository backfill, outside any fact",
			seed: sql(`update issues set github_repo = '' where key = 'LEGION-310'`),
			write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				must(t, store.NameIssueRepository(ctx, tx, key, "acme/widgets", "Acme/Widgets"))
			}},
		{name: "a repository correction", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.CorrectIssueRepository(ctx, tx, key, "acme/tools", "main", "Acme/Tools", at)
			must(t, err)
		}, marks: true},
		{name: "control: a repository correction onto the repository the record holds", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.CorrectIssueRepository(ctx, tx, key, "acme/widgets", "main", "Acme/Widgets", at)
			must(t, err)
		}},
		{name: "a repository change noted", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.NoteIssueRepositoryChange(ctx, tx, key, &RepositoryChange{Pending: "acme/tools", Reason: "not installed"}))
		}, marks: true},
		{name: "a pull request", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPullRequest(ctx, tx, PullRequest{Issue: key, Repo: "acme/widgets", Number: 1310, Branch: "legion/" + key,
				HeadSHA: "b1", State: PullRequestOpen, Failing: []string{}, Cancelled: []string{}}))
		}, marks: true, issue: true},
		{name: "a hand-over fence", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutHandover(ctx, tx, Handover{Issue: key, Tree: key, Generation: 1}))
		}, marks: true, issue: true},
		{name: "a tree's hand-overs cancelled", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutHandover(ctx, tx, Handover{Issue: key, Tree: key, Generation: 1}))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.CancelTreeHandovers(ctx, tx, key, 1))
		}, marks: true},
		{name: "a reading of Dispatch's issue", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchIssue(ctx, tx, reading))
		}, marks: true},
		{name: "control: the same reading of Dispatch's issue again", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchIssue(ctx, tx, reading))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchIssue(ctx, tx, reading))
		}},
		{name: "a newer claim", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchClaim(ctx, tx, key, "session:ses-1", 5))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchClaim(ctx, tx, key, "session:ses-2", 6))
		}, marks: true},
		{name: "control: an older claim", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchClaim(ctx, tx, key, "session:ses-1", 5))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchClaim(ctx, tx, key, "session:ses-0", 4))
		}},
		{name: "the refill of the copy of Dispatch",
			seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				must(t, store.PutDispatchIssue(ctx, tx, reading))
				sql(`insert into dispatch_issue_refills (project) values ('LEGION') on conflict (project) do update set refilled_at = null`)(t, ctx, tx)
			}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				_, _, err := store.TakeDispatchRefill(ctx, tx, "LEGION")
				must(t, err)
			}, marks: true},
		{name: "a root's ask", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutRootAsk(ctx, tx, ask))
		}, marks: true},
		{name: "control: an older reading of the ask", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutRootAsk(ctx, tx, ask))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutRootAsk(ctx, tx, older))
		}},
		{name: "a design gate", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutGate(ctx, tx, gate))
		}, marks: true},
		{name: "a plan", write: seedPlan, marks: true},
		{name: "a plan's roles", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPlanRoles(ctx, tx, key, generation, 1, []PlanRole{planRole(key, generation, 1, "prober")}))
		}, marks: true},
		{name: "a plan carried to the next generation", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.CarryPlan(ctx, tx, key, generation, generation+1, false))
		}, marks: true},
		{name: "a plan deleted", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.DeletePlan(ctx, tx, key, generation))
		}, marks: true},
		{name: "a plan version's giver added", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.AddPlanGiver(ctx, tx, key, generation, 1, "architect-311", at)
			must(t, err)
		}, marks: true},
		{name: "control: the giver the plan version names already", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.AddPlanGiver(ctx, tx, key, generation, 1, "architect-310", at)
			must(t, err)
		}},
		{name: "control: the delete of a plan nobody gave", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.DeletePlan(ctx, tx, key, generation))
		}},
		{name: "a plan's task deleted", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.DeleteTasks(ctx, tx, key, generation, []string{"a"}))
		}, marks: true},
		{name: "a plan's task moved", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MoveTask(ctx, tx, taskOf(t, tx, key, generation, "a").ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		}, marks: true},
		{name: "a plan's task stopped", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.StopTask(ctx, tx, taskOf(t, tx, key, generation, "a").ID, "its owner stopped it"))
		}, marks: true},
		{name: "a plan's task's counts", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutReturnCounts(ctx, tx, key, generation, "a", ReturnCounts{Pass: 1}))
		}, marks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inRolledBackTx(t, st, func(ctx context.Context, tx pgx.Tx) {
				must(t, writeIssue(ctx, tx, store, issueFixture(key)))
				if tc.seed != nil {
					tc.seed(t, ctx, tx)
				}
				kept := WithIssueWrites(ctx)
				tc.write(t, kept, tx)
				if got := RecordsWritten(kept); got != tc.marks {
					t.Fatalf("RecordsWritten after %s = %t, want %t", tc.name, got, tc.marks)
				}
				if got := IssuesWritten(kept); slices.Equal(got, []string{key}) != tc.issue || (!tc.issue && got != nil) {
					t.Fatalf("IssuesWritten after %s = %v, want %s named %t", tc.name, got, key, tc.issue)
				}
			})
		})
	}
	inTx(t, st, func(tx pgx.Tx) {
		plain := t.Context()
		must(t, writeIssue(plain, tx, store, issueFixture(key)))
		if RecordsWritten(plain) {
			t.Fatal("a ctx that keeps no writes kept the mark, want none")
		}
	})
}

// errRolledBack is what inRolledBackTx's transaction returns, so that it rolls back.
var errRolledBack = errors.New("the case's transaction is rolled back")

// inRolledBackTx runs fn in a transaction of st that is rolled back, so each case of a test
// starts from the same rows.
func inRolledBackTx(t *testing.T, st *store.Store, fn func(ctx context.Context, tx pgx.Tx)) {
	t.Helper()
	err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		fn(ctx, tx)
		return errRolledBack
	})
	if !errors.Is(err, errRolledBack) {
		t.Fatalf("the case's transaction: %v", err)
	}
}

// putIssue writes issue standing at its own phase and hold, the copy the record's one write of an
// issue is handed (PutStanding), for a test whose fixture names the phase it seeds.
func putIssue(ctx context.Context, tx pgx.Tx, records Store, issue Issue) error {
	return records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase, Hold: issue.Hold})
}

// queryCountingTx counts each statement its caller sends, so a test can hold a read to the one
// query it promises.
type queryCountingTx struct {
	pgx.Tx
	statements int
}

func (tx *queryCountingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.statements++
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *queryCountingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.statements++
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func (tx *queryCountingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.statements++
	return tx.Tx.Exec(ctx, sql, args...)
}
