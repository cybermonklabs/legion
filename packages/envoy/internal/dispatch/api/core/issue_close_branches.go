package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type closeBranchReads struct {
	read     bool
	failures map[string]error
	note     string
}

type closeBranchesUnread struct {
	waits []delivery.BranchWait
}

func (*closeBranchesUnread) Error() string {
	return "a merge that the close needs waits for a read of its repository's default branch"
}

type closeDeliveredPull struct {
	key   delivery.PullRequestKey
	merge string
	base  string
}

func closeWaitNames(waits []delivery.BranchWait) []string {
	names := make([]string, len(waits))
	for i, wait := range waits {
		names[i] = fmt.Sprintf("%s#%d", wait.Pull.Repo, wait.Pull.Number)
	}
	return names
}

func closeBranchWaits(ctx context.Context, q pgx.Tx, key string, workflow *workflowstore.TaskWorkflow, delivered []closeDeliveredPull,
) ([]delivery.BranchWait, error) {
	if len(delivered) == 0 {
		return nil, nil
	}
	pulls, repos := make([]delivery.PullRequestKey, len(delivered)), make([]string, len(delivered))
	for i, pull := range delivered {
		pulls[i], repos[i] = pull.key, pull.key.Repo
	}
	waits, err := delivery.MergesAwaitingBranchRead(ctx, q, pulls)
	if err != nil {
		return nil, fmt.Errorf("read the default branch reads of the merges of %s: %w", key, err)
	}
	branches, err := delivery.DefaultBranches(ctx, q, repos)
	if err != nil {
		return nil, err
	}
	for _, pull := range delivered {
		if branches[strings.ToLower(pull.key.Repo)] != pull.base {
			return nil, ErrStaleCloseChecks
		}
	}
	return neededBranchWaits(workflow, delivered, waits), nil
}

func neededBranchWaits(workflow *workflowstore.TaskWorkflow, delivered []closeDeliveredPull, waits []delivery.BranchWait) []delivery.BranchWait {
	if len(waits) == 0 {
		return nil
	}
	waiting := make(map[delivery.PullRequestKey]bool, len(waits))
	for _, wait := range waits {
		waiting[wait.Pull] = true
	}
	merges, settled := make(map[delivery.PullRequestKey]string, len(delivered)), map[string]bool{}
	for _, pull := range delivered {
		merges[pull.key] = pull.merge
		if !waiting[pull.key] {
			settled[pull.merge] = true
		}
	}
	required := requiredDeliveryMerges(workflow)
	var needed []delivery.BranchWait
	for _, wait := range waits {
		merge := merges[wait.Pull]
		if len(required) == 0 && len(settled) == 0 || required[merge] && !settled[merge] {
			needed = append(needed, wait)
		}
	}
	return needed
}

func requiredDeliveryMerges(workflow *workflowstore.TaskWorkflow) map[string]bool {
	required := map[string]bool{}
	switch {
	case workflow.Plan == nil:
	case !workflow.Plan.TaskForm():
		for _, pull := range workflow.PositionalDeliveryPulls() {
			required[workflow.DeliveryMerge(pull)] = true
		}
	default:
		for _, task := range workflow.Plan.Tasks {
			if !workflow.SeparatelyMerges(task) {
				continue
			}
			if slot := workflow.Slot(task.TaskKey()); slot == nil || !slot.Cancelled {
				required[workflow.TaskCloseMerge(slot)] = true
			}
		}
	}
	delete(required, "")
	return required
}

func judgeCloseBranchWaits(ctx context.Context, q pgx.Tx, key string, waits []delivery.BranchWait, branches *closeBranchReads) error {
	var open []delivery.BranchWait
	repos := make([]string, len(waits))
	for i, wait := range waits {
		repos[i] = wait.Pull.Repo
		if !wait.Ended {
			open = append(open, wait)
		}
	}
	if !branches.read && len(open) > 0 {
		return &closeBranchesUnread{waits: open}
	}
	states, err := delivery.BranchReadStates(ctx, q, repos)
	if err != nil {
		return err
	}
	var notes, reads []string
	var unread []delivery.BranchWait
	var askAfter, countedAt time.Time
	for _, wait := range waits {
		repo := strings.ToLower(wait.Pull.Repo)
		state, known := states[repo]
		name := fmt.Sprintf("%s#%d", wait.Pull.Repo, wait.Pull.Number)
		switch {
		case wait.Ended:
			notes = append(notes, fmt.Sprintf("Dispatch could not confirm the default branch that %s merged into: no read of %s succeeded by %s. "+
				"It counted the merge on its stored record of the branch.", name, wait.Pull.Repo, wait.EndsAt.UTC().Format(time.RFC3339)))
		case known && state.Refused:
			notes = append(notes, fmt.Sprintf("Dispatch could not confirm the default branch that %s merged into: GitHub refused the read of %s (404 or 403). "+
				"It counted the merge on its stored record of the branch.", name, wait.Pull.Repo))
		default:
			unread = append(unread, wait)
			next := wait.EndsAt
			if known && state.NextReadAt.Before(next) {
				next = state.NextReadAt
			}
			if askAfter.IsZero() || next.Before(askAfter) {
				askAfter = next
			}
			if wait.EndsAt.After(countedAt) {
				countedAt = wait.EndsAt
			}
			if branches.failures[repo] != nil {
				reads = append(reads, fmt.Sprintf("Dispatch's read of the default branch of %s failed.", wait.Pull.Repo))
			} else if known {
				reads = append(reads, fmt.Sprintf("The next read of the default branch of %s is due at %s.", wait.Pull.Repo,
					state.NextReadAt.UTC().Format(time.RFC3339)))
			}
		}
	}
	if len(unread) > 0 {
		slices.Sort(reads)
		return Errorf(apicode.CloseBranchUnread, "%s cannot close yet: %s merged more than an hour after Dispatch's last read of their repositories' default branches. "+
			"%s Ask again after %s; Dispatch stores no answer to this request_id. From %s Dispatch counts these merges on its stored record of the branch.",
			key, strings.Join(closeWaitNames(unread), ", "), strings.Join(slices.Compact(reads), " "),
			askAfter.UTC().Format(time.RFC3339), countedAt.UTC().Format(time.RFC3339))
	}
	branches.note = strings.Join(notes, " ")
	return nil
}

func (s *Server) readCloseBranches(ctx context.Context, c *issueCloseRequest, waits []delivery.BranchWait) {
	c.branches.read = true
	merged := map[string]time.Time{}
	for _, wait := range waits {
		repo := strings.ToLower(wait.Pull.Repo)
		if wait.MergedAt.After(merged[repo]) {
			merged[repo] = wait.MergedAt
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(merged)) {
		if _, err := delivery.ReadBranchForClose(ctx, s.Deps.Store.Pool, s.Deps.Events, s.Deps.GitHub, repo, merged[repo]); err != nil {
			if c.branches.failures == nil {
				c.branches.failures = map[string]error{}
			}
			c.branches.failures[repo] = err
			s.Log().Warn("dispatch: a verified close's read of a default branch failed", "repo", repo, "error", err)
		}
	}
}
