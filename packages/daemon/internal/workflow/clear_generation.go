package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// ClearGeneration empties the facts one generation of issue owns (record.Store.ClearGeneration):
// a merged or closed pull request, the last generation's reading of a still-open one, its design
// gates, and each role's handoff, review rounds, verdict and summary. If the clear deletes gate
// rows of issue, the empty set of design-gate documents is queued for it, due at now
// (publishEmptied). issue is the record as tx holds it.
//
// It and ClearTreeGeneration are the only callers that clear a generation: one issue's, for an
// adopted member and a re-entered child, or a whole tree's, for a re-admitted root. The record
// owns the statements, and each takes the one forget as an input it requires (forgetSuperseded),
// which it runs over every decision kept on a cleared issue and every changes request the outbox
// holds on one while the issue's gates still stand, so each one that is no longer the person's
// word is deleted before the clear deletes the gate that records what took its place. Asked after
// the clear, a gate that is gone or new would make the decision read as the person's word again: a
// person who requested changes and then approved the latest version as their hand-over would send
// the new architect, or the controller, to revise the spec they approved. That holds as much for a
// request still queued, for the tree's architect while its pod is released or relaunching or for
// the controller while no session holds its claim, as for a kept one: its delivery asks the gates
// as they stand when it runs (the daemon's readNoticeTree and controllerNotice).
//
// The clear drops the merge forward of the issue's pull requests with the run, so it is a write of
// each of them (ownerMergeWritten), which ends a merge forward asked of the owner while the
// owner's architect may still run: each task's pull request row is read before the clear and after
// it, and the owner's slot is written back to its own App where the clear ended such an ask. An
// issue out of the workflow or held (record.Issue.ActiveInWorkflow) has no such ask open before the
// clear or after it, nor a step of the owner's to tell again, so its pull requests are not read.
func (e *Engine) ClearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue, now time.Time) error {
	var before []record.PullRequest
	if issue.ActiveInWorkflow() {
		var err error
		if before, err = e.store.TaskPullRequestRows(ctx, tx, issue.Key); err != nil {
			return err
		}
	}
	emptied, err := e.store.ClearGeneration(ctx, tx, issue, e.forgetSuperseded)
	if err != nil {
		return err
	}
	if err := e.publishEmptied(ctx, tx, emptied, now); err != nil {
		return fmt.Errorf("clear the generation of %s: %w", issue.Key, err)
	}
	for i := range before {
		// ownerMergeWritten writes nothing for a record whose ask was not open.
		if !before[i].MergeForwardOpen() {
			continue
		}
		after, err := e.store.PullRequestRowByNumber(ctx, tx, before[i].Repo, before[i].Number)
		if err != nil {
			return err
		}
		if after == nil {
			// The clear deleted a merged or closed pull request, which holds no open ask.
			continue
		}
		if err := e.ownerMergeWritten(ctx, tx, &before[i], *after); err != nil {
			return err
		}
	}
	if err := e.rereadLinks(ctx, tx, issue.Key); err != nil {
		return fmt.Errorf("clear the generation of %s: %w", issue.Key, err)
	}
	return nil
}

// ClearTreeGeneration empties them for every issue of tree, and forgets first as ClearGeneration
// says. A root set back to todo starts a new generation of the whole tree, and its children
// carried the old one's pull request, gate and handoffs into it — a child re-entered at the new
// generation read a handoff of the last. generation is the generation the root, tree, leaves
// (record.Store.ClearTreeGeneration).
func (e *Engine) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64, now time.Time) error {
	emptied, err := e.store.ClearTreeGeneration(ctx, tx, tree, generation, e.forgetSuperseded)
	if err != nil {
		return err
	}
	if err := e.publishEmptied(ctx, tx, emptied, now); err != nil {
		return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
	}
	members, err := e.store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
	}
	for _, member := range members {
		if err := e.rereadLinks(ctx, tx, member.Key); err != nil {
			return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
		}
	}
	return nil
}

// rereadLinks queues, in the transaction of the clear of issue's generation (ClearGeneration,
// ClearTreeGeneration, and the start of a next change: StartNextChange), the read of each pull
// request issue links (record.PullRequestLinkRead), in its own repository, marked as the clear's
// read (record.PullRequestLinkRead.Cleared): the clear deletes the row of each linked pull request
// that merged or closed in the old run and keeps its link (dispatch://INFRA-5910 decision 23), and
// a link whose pull request the record holds no row of is a read still owed, which holds the close
// (setHolds). The read records the pull request only where GitHub shows it open, for the new run
// (pullRequestLinkRead, D3): one reopened since the clear joins the new run's set, and a merge or a
// close the clear deleted is the earlier run's and does not come back, so no leave of the new run
// opens the check of a merge of the old one. Such a read records nothing of its pull request and
// marks the link read (record.PullRequestLink.ClearedRead), so a link whose pull request merged or
// closed in an earlier run holds nothing of the next run's close. A link refused as a fork's or
// another issue's is read again by nothing, since its read records nothing (it stays refused); one
// held refused as unserved or unreadable is read again, as at each change of the issue's links.
func (e *Engine) rereadLinks(ctx context.Context, tx pgx.Tx, issue string) error {
	links, err := e.store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Refused.OutOfSet() {
			continue
		}
		if err := e.enqueue(ctx, tx, issue, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number, Cleared: true}); err != nil {
			return err
		}
	}
	return nil
}

// forgetSuperseded is the forget a clear is handed (record.KeptForget), over the engine's store
// and gated steps: ForgetSuperseded of owed, the decisions kept on the cleared issues, and
// dropSupersededChanges of queued, the changes requests the outbox holds on them. A clear names
// nothing to an architect, so the gates ForgetSuperseded read for a task's text are dropped.
func (e *Engine) forgetSuperseded(ctx context.Context, tx pgx.Tx, tree string, owed record.KeptDecisions,
	queued []record.QueuedChanges) error {
	if _, err := ForgetSuperseded(ctx, tx, e.store, e.cfg.Steps, tree, owed); err != nil {
		return err
	}
	return e.dropSupersededChanges(ctx, tx, tree, queued)
}

// dropSupersededChanges deletes in tx each changes request of queued, on issues of tree, that the
// person's approval followed (Store.DropOutboxRows), asked as its delivery would ask it
// (NoticeSuperseded) of the gates of the issue it was made on, read in one read, and writes one
// line for each once tx commits, naming the approved version. A request no approval followed
// stays, and is delivered as it would have been, asked again then of the gates as they stand. A
// runner that holds the lease of a row it deletes reads the row gone in the snapshot it asks the
// gates in, and finishes it unpublished (the daemon's stillOwed, which its readNoticeTree and
// controllerNotice read); one already past that read publishes, as it would publish a request
// whose approval committed after its read.
func (e *Engine) dropSupersededChanges(ctx context.Context, tx pgx.Tx, tree string, queued []record.QueuedChanges) error {
	if len(queued) == 0 {
		return nil
	}
	var issues []string
	for _, request := range queued {
		if !slices.Contains(issues, request.Issue) {
			issues = append(issues, request.Issue)
		}
	}
	gates, err := e.store.Gates(ctx, tx, issues)
	if err != nil {
		return err
	}
	var spent []int64
	for _, request := range queued {
		superseded := NoticeSuperseded(gates[request.Issue], e.cfg.Steps, request.Issue, request.Notice,
			record.DecisionDesignChangesRequested)
		if superseded == nil {
			continue
		}
		spent = append(spent, request.Row)
		e.logOnCommit(ctx, "workflow: a queued changes request finished unpublished at its generation's clear: "+
			"the person's approval followed it", "row", request.Row, "kind", request.Kind,
			"issue", request.Issue, "root", tree, "ref", request.Notice.Ref,
			"version", request.Notice.Version, "approved", superseded.By.Version)
	}
	if len(spent) == 0 {
		return nil
	}
	return e.store.DropOutboxRows(ctx, tx, spent)
}

// publishEmptied queues in tx, due at now, one publication of the empty set of design-gate
// documents for each issue a clear emptied the gates of (record.Store.ClearGeneration answers
// them): those gates recorded a document until the clear, and Dispatch holds the set they
// recorded until something tells it otherwise. It is queued through the engine's own store,
// which in the daemon wakes the issue's board lane once the clear commits (projectRecords), so
// the publication is sent then rather than at the lane's next sweep. The empty set carries no
// entry, so nothing in it says whether a row holds a tree (record.DesignGateDocument.Holds), and
// it needs none of the deployment's steps to build it.
func (e *Engine) publishEmptied(ctx context.Context, tx pgx.Tx, emptied []string, now time.Time) error {
	for _, issue := range emptied {
		if err := e.store.EnqueueDesignGates(ctx, tx, record.DesignGatesPublish{Issue: issue, Gates: record.GateDocuments(nil, nil)}, now); err != nil {
			return err
		}
	}
	return nil
}
