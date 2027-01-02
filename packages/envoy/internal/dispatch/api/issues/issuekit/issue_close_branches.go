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

func closeBranchWaits(ctx context.Context, q pgx.Tx, key string, pass core.BranchPass, needed map[[2]string]bool, delivered []closeDeliveredPull,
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
	waits = slices.DeleteFunc(waits, func(wait delivery.BranchWait) bool { return !pass.Reads(wait.Pull.Repo) })
	branches, err := delivery.DefaultBranches(ctx, q, repos)
	if err != nil {
		return closeBranchWaitRead{}, err
	}
	for _, pull := range delivered {
		if branches[strings.ToLower(pull.key.Repo)] != pull.base {
			return closeBranchWaitRead{}, core.ErrStaleCloseChecks
		}
	}
	read := closeBranchWaitRead{waits: neededBranchWaits(needed, delivered, waits)}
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

func neededBranchWaits(needed map[[2]string]bool, delivered []closeDeliveredPull, waits []delivery.BranchWait) []delivery.BranchWait {
	if len(waits) == 0 {
		return nil
	}
	waiting := make(map[delivery.PullRequestKey]bool, len(waits))
	for _, wait := range waits {
		waiting[wait.Pull] = true
	}
	merges, settled := make(map[delivery.PullRequestKey][2]string, len(delivered)), map[[2]string]bool{}
	for _, pull := range delivered {
		merge := [2]string{strings.ToLower(pull.key.Repo), pull.merge}
		merges[pull.key] = merge
		if !waiting[pull.key] {
			settled[merge] = true
		}
	}
	var holding []delivery.BranchWait
	for _, wait := range waits {
		merge := merges[wait.Pull]
		if len(needed) == 0 && len(settled) == 0 || needed[merge] && !settled[merge] {
			holding = append(holding, wait)
		}
	}
	return holding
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

func closeBranchReadsOf(c *core.IssueCloseRequest) *core.CloseBranchReads {
	if c.Reason != "" {
		return nil
	}
	return &c.Branches
}

func closeBranchesNotAsked(waits []delivery.BranchWait, branches *core.CloseBranchReads) []delivery.BranchWait {
	var unasked []delivery.BranchWait
	for _, wait := range waits {
		if !branches.Asked[strings.ToLower(wait.Pull.Repo)] {
			unasked = append(unasked, wait)
		}
	}
	return unasked
}

func (s *Server) readWaitingBranches(ctx context.Context, pool *store.Pool, call core.IssueWriteCall) error {
	c := call.Close
	branches := closeBranchReadsOf(c)
	if branches == nil || !s.Deps.BranchPass.Runs {
		return nil
	}
	var unasked []delivery.BranchWait
	err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		before, err := s.LoadIssue(ctx, tx, call.Key)
		if err != nil {
			return err
		}
		held, found, err := c.Admit(ctx, tx, call.Writer, before.Key, before.Project, before.Parent)
		if err != nil || found && !held.RecheckableRefusal() || before.Status == "done" || c.Expected != int64(before.LastSeq) {
			return nil
		}
		workflow, err := workflowstore.ReadTaskWorkflowAsClosing(ctx, tx, before.Key, c.Inclusions)
		if err != nil {
			return err
		}
		judged, err := s.judgeCloseBlocks(ctx, tx, before, &verifiedCloseCheckRead{}, c.Sees, workflow, nil)
		if errors.Is(err, core.ErrStaleCloseChecks) {
			return nil
		}
		if err == nil && judged.waitsAlone {
			unasked = closeBranchesNotAsked(judged.waits.holding, branches)
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("judge the close of %s before it reads its checks: %w", call.Key, err)
	}
	if len(unasked) > 0 {
		s.readCloseBranches(ctx, c, unasked)
	}
	return nil
}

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
		now, err := delivery.ReadBranchForClose(ctx, s.Deps.Store.Pool, s.Deps.Events, s.Deps.ResultsGitHubForAPI(), repo, merged[repo])
		if now != nil && now.Read != delivery.RepositoryReadFailed {
			if c.Branches.Answers == nil {
				c.Branches.Answers = map[string]delivery.RepositoryNow{}
			}
			c.Branches.Answers[repo] = *now
		}
		if err != nil {
			if c.Branches.Failures == nil {
				c.Branches.Failures = map[string]error{}
			}
			c.Branches.Failures[repo] = err
			s.Log().Warn("dispatch: a verified close's read of a default branch failed", "repo", repo, "error", err)
		}
	}
}
