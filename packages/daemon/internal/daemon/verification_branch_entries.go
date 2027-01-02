package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
)

func (q *taskIssueQueue) noticeVerificationBranchEntries(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	if len(nonmergingIssueBranches(snapshot, nil)) == 0 {
		return nil
	}
	w := q.work
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
	if err != nil {
		return err
	}
	approval, ok := fact.(intake.DispatchArtifact)
	if !ok || !approval.PersonApproval() {
		return nil
	}
	artifacts, err := w.dispatch.Artifacts(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(artifacts, func(artifact dispatch.Artifact) bool {
		return artifact.ID == approval.ArtifactID && artifact.Role == dispatch.ArtifactRoleVerification
	}) {
		return nil
	}
	blocks, err := w.dispatch.VersionBlocks(ctx, approval.ArtifactID, approval.Version)
	if err != nil {
		return err
	}
	var renames ghrepo.Renames
	if w.repositories != nil {
		renames = w.repositories.renames
	}
	var queued bool
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := store.TaskLaunchBranchesIn(ctx, tx, snapshot.Issue)
		if err != nil {
			return err
		}
		tasks := nonmergingIssueBranches(snapshot, recorded)
		var reasons []string
		for _, block := range blocks {
			if block.Type != record.CheckBlockType {
				continue
			}
			scope := strings.TrimSpace(block.Attributes["ci_repo"])
			scope = cmp.Or(ghconfig.RepositoryName(scope), scope)
			for entry := range strings.FieldsSeq(block.Attributes["branches"]) {
				repository, branch, qualified := strings.Cut(entry, ":")
				if !qualified {
					branch = entry
				}
				for _, task := range tasks {
					if branch != task.branch || qualified && !renames.Same(repository, task.repository) ||
						scope != "" && !renames.Same(scope, task.repository) {
						continue
					}
					key := fmt.Sprintf("%q %q %q %q %q", snapshot.Issue, approval.ArtifactID, block.ID, branch, task.id)
					fresh, err := w.records.MarkProcessed(ctx, tx, "verification-branch-entry-told", key)
					if err != nil {
						return err
					}
					if fresh {
						reasons = append(reasons, fmt.Sprintf("Check %q names branch %q. Task %q uses that branch and does not merge separately.", block.ID, entry, task.id))
					}
				}
			}
		}
		if len(reasons) == 0 {
			return nil
		}
		row, err := record.NewOutboxRow(snapshot.Issue, record.Notice{Kind: record.VerificationBranchEntryNotice, Role: claim.RoleArchitect,
			Version: approval.Version,
			Reason:  fmt.Sprintf("A person approved Verification version %d for %s. %s", approval.Version, snapshot.Issue, strings.Join(reasons, " "))}, w.clockNow())
		if err != nil {
			return err
		}
		queued = true
		return w.records.Enqueue(ctx, tx, row)
	})
	if err == nil && queued {
		w.wakeOutbox(snapshot.Issue, record.OutboxKindNotice)
	}
	return err
}

type verificationTaskBranch struct {
	id, repository, branch string
}

func nonmergingIssueBranches(snapshot dispatch.WorkflowSnapshot, recorded []taskbranch.Launch) []verificationTaskBranch {
	var branches []verificationTaskBranch
	for _, task := range snapshot.Plan.Tasks {
		if !verificationBranchProducer(task) || task.PullRequest != 0 {
			continue
		}
		index := slices.IndexFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.ID == task.ID && slot.Role == task.Role && !slot.Cancelled && slot.Child == nil
		})
		if index < 0 {
			continue
		}
		slot := snapshot.Tasks[index]
		if !verificationTaskNonmerging(snapshot, task, slot.Key) {
			continue
		}
		repository := task.Repository
		if repository == "" && snapshot.Repository != nil {
			repository = *snapshot.Repository
		}
		attempt := dispatch.WorkflowAttempt{Task: task.ID, TaskKey: slot.Key, PlanID: snapshot.Plan.ID, Definition: task}
		var placement report.Placement
		if found, ok := taskAttemptOf(snapshot, slot.Attempt); ok {
			if found.TaskKey != slot.Key || found.TeamIssue != "" && found.TeamIssue != snapshot.Issue {
				continue
			}
			attempt = found
			if n := len(found.Launches); n != 0 && found.Launches[n-1].Placement != nil {
				placement = *found.Launches[n-1].Placement
				repository = cmp.Or(placement.Repository, repository)
			}
		}
		chosen := taskbranch.Choose(snapshot, attempt, placement, recorded)
		if chosen.Pull != nil {
			continue
		}
		branches = append(branches, verificationTaskBranch{id: task.ID, repository: repository, branch: chosen.Branch})
	}
	return branches
}

func verificationBranchProducer(task dispatch.WorkflowTask) bool {
	return task.ChildIssue == "" && taskbranch.ProducesWork(task)
}

func verificationTaskNonmerging(snapshot dispatch.WorkflowSnapshot, task dispatch.WorkflowTask, slotKey string) bool {
	if snapshot.Plan.MergeMode == dispatch.ExplicitMerges {
		return !slices.ContainsFunc(snapshot.Plan.Tasks, func(other dispatch.WorkflowTask) bool {
			return other.MergeOf != "" && other.MergeOf == task.ID
		})
	}
	if task.Merges != nil {
		return !*task.Merges
	}
	return slices.ContainsFunc(snapshot.Plan.Tasks, func(other dispatch.WorkflowTask) bool {
		if other.ChildIssue != "" {
			return false
		}
		if other.Merges != nil && *other.Merges && slices.Contains(other.Attests, task.ID) {
			return true
		}
		return taskbranch.ProducesWork(other) && (slices.Contains(other.Needs, task.ID) ||
			slices.ContainsFunc(other.QualifiedNeeds, func(need dispatch.WorkflowQualifiedNeed) bool {
				return need.Issue == snapshot.Issue && need.TaskKey == slotKey
			}))
	})
}
