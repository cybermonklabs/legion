package issuekit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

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

type closeBranchWaitRead struct {
	waits, holding []delivery.BranchWait
	states         map[string]delivery.BranchReadState
	notes          []string
}

func closeBranchWaits(ctx context.Context, q pgx.Tx, key string, workflow *workflowstore.TaskWorkflow, delivered []closeDeliveredPull,
) (closeBranchWaitRead, error) {
	if len(delivered) == 0 {
		return closeBranchWaitRead{}, nil
	}
	pulls, repos := make([]delivery.PullRequestKey, len(delivered)), make([]string, len(delivered))
	for i, pull := range delivered {
		pulls[i], repos[i] = pull.key, pull.key.Repo
	}
	waits, err := delivery.MergesAwaitingBranchRead(ctx, q, pulls)
	if err != nil {
		return closeBranchWaitRead{}, fmt.Errorf("read the default branch reads of the merges of %s: %w", key, err)
	}
	branches, err := delivery.DefaultBranches(ctx, q, repos)
	if err != nil {
		return closeBranchWaitRead{}, err
	}
	for _, pull := range delivered {
		if branches[strings.ToLower(pull.key.Repo)] != pull.base {
			return closeBranchWaitRead{}, core.ErrStaleCloseChecks
		}
	}
	read := closeBranchWaitRead{waits: neededBranchWaits(workflow, delivered, waits)}
	if len(read.waits) == 0 {
		return read, nil
	}
	repos = repos[:0]
	for _, wait := range read.waits {
		repos = append(repos, wait.Pull.Repo)
	}
	if read.states, err = delivery.BranchReadStates(ctx, q, repos); err != nil {
		return closeBranchWaitRead{}, err
	}
	for _, wait := range read.waits {
		state, known := read.states[strings.ToLower(wait.Pull.Repo)]
		name := fmt.Sprintf("%s#%d", wait.Pull.Repo, wait.Pull.Number)
		switch {
		case wait.Ended:
			read.notes = append(read.notes, fmt.Sprintf("Dispatch could not confirm the default branch that %s merged into: no read of %s succeeded by %s. "+
				"It counted the merge on its stored record of the branch.", name, wait.Pull.Repo, wait.EndsAt.UTC().Format(time.RFC3339)))
		case known && state.Refused:
			read.notes = append(read.notes, fmt.Sprintf("Dispatch could not confirm the default branch that %s merged into: GitHub refused the read of %s (404 or 403). "+
				"It counted the merge on its stored record of the branch.", name, wait.Pull.Repo))
		default:
			read.holding = append(read.holding, wait)
		}
	}
	return read, nil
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
			if !workflow.EffectiveSeparatelyMerges(task) {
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

func (read closeBranchWaitRead) judge(key string, branches *core.CloseBranchReads) error {
	if len(read.holding) == 0 {
		return nil
	}
	if unasked := closeBranchesNotAsked(read.holding, branches); len(unasked) > 0 {
		return &closeBranchesUnread{waits: unasked}
	}
	var reads []string
	var askAfter, countedAt time.Time
	for _, wait := range read.holding {
		repo := strings.ToLower(wait.Pull.Repo)
		state, known := read.states[repo]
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
		if branches.Failures[repo] != nil {
			reads = append(reads, fmt.Sprintf("Dispatch's read of the default branch of %s failed.", wait.Pull.Repo))
		} else if known {
			reads = append(reads, fmt.Sprintf("The next read of the default branch of %s is due at %s.", wait.Pull.Repo,
				state.NextReadAt.UTC().Format(time.RFC3339)))
		}
	}
	slices.Sort(reads)
	return core.Errorf(apicode.CloseDefaultBranchUnread, "%s cannot close yet: %s merged more than an hour after Dispatch's last read of their repositories' default branches. "+
		"%s Ask again after %s; Dispatch stores no answer to this request_id. From %s Dispatch counts these merges on its stored record of the branch.",
		key, strings.Join(closeWaitNames(read.holding), ", "), strings.Join(slices.Compact(reads), " "),
		askAfter.UTC().Format(time.RFC3339), countedAt.UTC().Format(time.RFC3339))
}

// closeBranchReadsOf is where a close without a reason keeps its own reads of default branches. Such a
// close reads the branch that a needed merge waits for before it reads its checks (readWaitingBranches),
// so it judges them once. Where a merge comes to wait after that read, in a repository whose branch the
// close has not asked for, the judgment refuses the close for that read (closeBranchWaitRead.judge),
// and the close reads the branch and judges again. A repeat that judges its refusal again reads in the
// same way; a close with a reason reads none.
func closeBranchReadsOf(c *core.IssueCloseRequest) *core.CloseBranchReads {
	if c.Reason != "" {
		return nil
	}
	return &c.Branches
}

// closeBranchesNotAsked are the waits among waits whose repository's default branch the close has not
// asked GitHub for.
func closeBranchesNotAsked(waits []delivery.BranchWait, branches *core.CloseBranchReads) []delivery.BranchWait {
	var unasked []delivery.BranchWait
	for _, wait := range waits {
		if !branches.Asked[strings.ToLower(wait.Pull.Repo)] {
			unasked = append(unasked, wait)
		}
	}
	return unasked
}

// readWaitingBranches reads, before a close without a reason reads its checks, the default branches
// that its needed merges wait for and that it has not asked for, so that the close judges its checks
// once. Each such merge already owes its repository that read, and the close claims it under the owed
// read's rule (delivery.ReadBranchForClose), so it adds no read of GitHub. It skips an issue that is
// done or whose revision the close does not expect, as the judgment refuses those before it counts
// merges.
func (s *Server) readWaitingBranches(ctx context.Context, pool *store.Pool, key string, c *core.IssueCloseRequest) error {
	branches := closeBranchReadsOf(c)
	if branches == nil {
		return nil
	}
	var holding []delivery.BranchWait
	err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		var status string
		var revision int64
		if err := tx.QueryRow(ctx, `select status, last_seq from issues where key = $1`, key).Scan(&status, &revision); err != nil {
			return err
		}
		if status == "done" || revision != c.Expected {
			return nil
		}
		workflow, err := workflowstore.ReadTaskWorkflowForClose(ctx, tx, key, nil)
		if err != nil {
			return err
		}
		read, err := closeBranchWaits(ctx, tx, key, workflow, closeDeliveredPulls(workflow))
		if errors.Is(err, core.ErrStaleCloseChecks) {
			return nil
		}
		holding = read.holding
		return err
	})
	if err != nil {
		return fmt.Errorf("read the merges of %s that wait for reads of default branches: %w", key, err)
	}
	if unasked := closeBranchesNotAsked(holding, branches); len(unasked) > 0 {
		s.readCloseBranches(ctx, c, unasked)
	}
	return nil
}

// closeDeliveredPulls are the issue's pull requests that are not open and whose merges deliver it.
func closeDeliveredPulls(workflow *workflowstore.TaskWorkflow) []closeDeliveredPull {
	var delivered []closeDeliveredPull
	for _, pull := range workflow.PullRequestsForClose() {
		if merge := workflow.DeliveryMerge(&pull); pull.State != "open" && merge != "" {
			delivered = append(delivered, closeDeliveredPull{key: delivery.PullRequestKey{Repo: pull.Repository, Number: pull.Number},
				merge: merge, base: pull.Base})
		}
	}
	return delivered
}

func (s *Server) readCloseBranches(ctx context.Context, c *core.IssueCloseRequest, waits []delivery.BranchWait) {
	if c.Branches.Asked == nil {
		c.Branches.Asked = map[string]bool{}
	}
	merged := map[string]time.Time{}
	for _, wait := range waits {
		repo := strings.ToLower(wait.Pull.Repo)
		c.Branches.Asked[repo] = true
		if wait.MergedAt.After(merged[repo]) {
			merged[repo] = wait.MergedAt
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(merged)) {
		if _, err := delivery.ReadBranchForClose(ctx, s.Deps.Store.Pool, s.Deps.Events, s.Deps.ResultsGitHubForAPI(), repo, merged[repo]); err != nil {
			if c.Branches.Failures == nil {
				c.Branches.Failures = map[string]error{}
			}
			c.Branches.Failures[repo] = err
			s.Log().Warn("dispatch: a verified close's read of a default branch failed", "repo", repo, "error", err)
		}
	}
}
