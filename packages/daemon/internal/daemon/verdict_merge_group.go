package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/verdict"
)

// mergeGroupHandler is the intake handler of a merge queue's group (intake.MergeGroup), and of
// nothing else: on checks_requested it records the group (recordMergeGroup) and asks, on the
// fact's commit, for a write of legion-verdict on the group's commit (queueMergeGroupWrite), which
// the writer makes outside the fact's transaction; on destroyed, and on any other action, it
// records and asks for nothing (spec R6).
type mergeGroupHandler struct{ w *workflowRuntime }

func (h mergeGroupHandler) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	group, ok := fact.(intake.MergeGroup)
	if !ok || !group.ChecksRequested() {
		return intake.Result{}, nil
	}
	return intake.Result{}, h.w.recordMergeGroup(ctx, tx, group)
}

// recordMergeGroup records group, a merge_group event's checks_requested on a verdict repository,
// under the name its verdict entry gives the repository, and asks, on the fact's commit, for the
// write of legion-verdict on the group's commit. Only a group recorded so is one the writers' sweep
// writes on again (sweepRepository): GitHub sends merge_group for a group its queue made, while a
// gh-readonly-queue/ branch can be any writer's push. A repository no verdict entry names records
// and asks nothing.
func (w *workflowRuntime) recordMergeGroup(ctx context.Context, tx pgx.Tx, group intake.MergeGroup) error {
	repository, err := ghrepo.Parse("the repository of a merge group", group.Repo)
	if err != nil {
		return err
	}
	entry, ok := w.verdictEntry(repository)
	if !ok {
		return nil
	}
	if _, err := store.RecordMergeGroupTx(ctx, tx, store.MergeGroup{Repository: entry.Repository, Head: group.HeadSHA, Number: group.Number,
		RecordedAt: w.clockNow().UTC()}); err != nil {
		return err
	}
	store.OnCommit(ctx, func() { w.queueMergeGroupWrite(entry.Repository, group.Number, group.HeadSHA, false) })
	return nil
}

// queueMergeGroupWrite queues, for the writer (writeVerdicts), a write of legion-verdict on group,
// the commit of a merge queue's group for pull request number of repository (spec R6): a
// merge_group event's checks_requested asks for it, and so does the writers' sweep for each group
// branch it lists. overForeign is writeDecided's. A repository no verdict entry names asks nothing,
// as it asks nothing of queueVerdictWrite, and neither does a runtime with no writer. No merge-state
// read waits on it: a group is no head an issue's reads are of.
func (w *workflowRuntime) queueMergeGroupWrite(repository ghrepo.Repository, number int, group string, overForeign bool) {
	if w.verdicts == nil {
		return
	}
	if _, ok := w.verdictEntry(repository); !ok {
		return
	}
	w.verdicts.add(verdictTarget{repository: repository, number: number, group: group, overForeign: overForeign})
}

// writeMergeGroup writes legion-verdict on target's group commit from the verdict of its pull
// request at the head that pull request stands at now (decideVerdict at currentHead): success
// where the verdict stands there, and failure where it does not (spec R6). A success is decided
// over every open pull request at that head (atHead), so a refusal of another pull request there
// fails the group too (R4). A group with no verdict is failure, not nothing, so the queue removes
// the entry at once rather than at its check's timeout; that holds for a pull request on a Legion
// issue's branch too, where no verdict stands here. The group commit holds the pull requests ahead
// of it in the queue too, each with a group of its own that the queue also waits for, so only the
// pull request the group's ref names is read.
func (w *workflowRuntime) writeMergeGroup(ctx context.Context, target verdictTarget) error {
	entry, ok := w.verdictEntry(target.repository)
	if !ok {
		return nil
	}
	decided, err := w.decideVerdict(ctx, entry, target.repository, target.number, currentHead)
	if err != nil {
		return err
	}
	if decided.conclusion == verdict.Success {
		if decided, err = w.atHead(ctx, entry, verdictTarget{repository: target.repository, number: target.number}, decided); err != nil {
			return err
		}
	}
	if decided.conclusion != verdict.Success {
		decided.conclusion = verdict.Failure
	}
	group := verdictTarget{repository: target.repository, number: target.number, head: target.group}
	return w.writeDecided(ctx, group, decided, target.overForeign, &headWrites{})
}
