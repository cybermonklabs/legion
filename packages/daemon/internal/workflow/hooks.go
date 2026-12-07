package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// fireWorkBackHooks fires each hook of the deployment that stands on the work-back event and
// counts this move, now that recordPass has counted it. counts is the task's whole backward-move
// map after the move (record.ReturnCounts.BackwardMoves), which is what each hook reads its own
// number from, and s is the scope of that task, whose roles each firing prompts and which each
// prompt and the firing's message name (fireHook).
//
// A hook fires when the move is one its Moves selects and the counts of the moves it selects,
// added up after this move, are a positive whole multiple of its Every. Two hooks on one event
// each fire on their own moves and their own multiple, so a deployment reads each firing as the
// count of what that hook watches and of nothing else. recordPass calls this for no conflict
// round: such a round raised no pair, so nobody sent the work back and no hook counts it.
//
// A hook whose Every is not positive fires never. The loader refuses such a hook
// (config's readHookEvery), so this is the guard that keeps a hook written by any other route
// from dividing by nothing rather than a rule of its own.
func (e *Engine) fireWorkBackHooks(ctx context.Context, tx pgx.Tx, s TaskScope, from, to phase.Phase, counts map[string]int, pr *record.PullRequest) error {
	pair := phase.Pair(from, to)
	for _, hook := range e.cfg.Hooks {
		if hook.On != HookEventWorkBack || hook.Every <= 0 || !hookSelects(hook, pair) {
			continue
		}
		count := hookCount(hook, counts)
		if count <= 0 || count%hook.Every != 0 {
			continue
		}
		if err := e.fireHook(ctx, tx, s, hook, from, to, count, counts, pr); err != nil {
			return err
		}
	}
	return nil
}

// hookSelects says whether hook counts the move spelled pair. A hook that names no move selects
// every move back, which is what `moves: any` and a hook with no `moves` key at all read as.
func hookSelects(hook Hook, pair string) bool {
	return len(hook.Moves) == 0 || slices.Contains(hook.Moves, pair)
}

// hookCount is the hook's own number of moves back after the move just counted: the counts of the
// moves it selects, added up. A hook over every move adds up the whole map. A move named twice in
// one hook's `moves` is added once, since it is one kind of move however often the operator wrote
// it down.
func hookCount(hook Hook, counts map[string]int) int {
	if len(hook.Moves) == 0 {
		count := 0
		for _, pair := range counts {
			count += pair
		}
		return count
	}
	count, read := 0, make([]string, 0, len(hook.Moves))
	for _, pair := range hook.Moves {
		if slices.Contains(read, pair) {
			continue
		}
		read = append(read, pair)
		count += counts[pair]
	}
	return count
}

// fireHook writes one firing, in the move's own transaction: one record.HookPrompt for each role
// the hook names that a firing of s's task reaches (hookReaches), in the hook's own order with
// repeats dropped, its prompt the hook's own after the label that names s's task, whose returns
// fired it (taskLabel), and then one message on the issue naming what fired and whom it reached,
// and ending with the task's sentence (taskSentence). Each row is written under the key of s's
// issue. Each prompt names the claim of the worker on its role's step of s's task as the move's
// transaction reads it (taskWorkerNamed: the claim of that task's open run the role works, the
// role's own claim where it works none), where that claim is not the role's own token, so a
// numbered agent hears the words written for its round; a row naming none goes to the role's own
// claim (the daemon's hookPrompt, record.ClaimOrOwn). A firing that reaches none of the roles it
// names, which a task with no step of any of them meets, writes nothing: no role was prompted, so
// there is no firing to record.
//
// Whether a role has a session is not read here. A role that has run no phase holds no topic, and
// the outbox's row for it waits an hour for a session to hold the role (internal/daemon's
// publishKeptToRole), holding no pod while the role has no claim (internal/store's
// idleWaitingRow), then ends undelivered with a message on the issue that names the hook's
// prompt (keptRoleMessageEnded); a firing that read the phase rows first would write a different
// set of rows on an issue whose reviewer has not started, which is not what the hook names.
//
// The counts map is the task's own (recordPass) and is handed to each row as it stands: the outbox
// row encodes it at once (record.NewOutboxRow), and nothing writes to it after the move that
// raised it, so the firing copies nothing.
func (e *Engine) fireHook(ctx context.Context, tx pgx.Tx, s TaskScope, hook Hook, from, to phase.Phase, count int, counts map[string]int, pr *record.PullRequest) error {
	// The pull request is named as GitHub names it, owner/name#n, and is left out for an issue
	// whose record holds none: a hook can fire on a move made before the pull request exists.
	pull := ""
	if pr != nil {
		pull = fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
	}
	prompted := make([]string, 0, len(hook.Roles))
	for _, role := range hook.Roles {
		if slices.Contains(prompted, string(role)) {
			continue
		}
		if !hookReaches(s, role) {
			continue
		}
		prompted = append(prompted, string(role))
		worker, err := e.taskWorkerNamed(ctx, tx, s, role)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, s.issue.Key, record.HookPrompt{Hook: hook.Name, Role: role, Claim: worker, From: from, To: to,
			Count: count, Counts: counts, PullRequest: pull, Prompt: taskLabel(s.walk) + hook.Prompt}); err != nil {
			return err
		}
	}
	if len(prompted) == 0 {
		return nil
	}
	// One fixed start, so that a reader of a fleet can grep the firings out of the issues' messages
	// and count them, which is what today's cap message is read by in production; a run with plan
	// rows ends the line naming the task whose returns fired it. The count is the hook's own, so it
	// is a whole multiple of that hook's `every`.
	return e.enqueue(ctx, tx, s.issue.Key, record.MessagePost{Body: fmt.Sprintf(
		"Legion hook %s fired at %d moves back: %s to %s. Prompted: %s.",
		hook.Name, count, from, to, strings.Join(prompted, ", ")) + taskSentence(s.walk)})
}

// hookReaches says whether a work-back hook that s's task's returns fired prompts role: a role that
// works a phase of the task's line (taskWorks) and no other, whatever the plan's count of tasks,
// since a role's latest step can be another task's, and a role with no step on the task's line has
// no work of that task to go round on. A run with no plan rows walks today's line, which every role
// a hook may name works. This is the one change of behavior of the step-run row (R21 of
// dispatch://INFRA-4113/spec): a plan of one task whose line leaves out a role the hook names no
// longer prompts that role, where before it prompted every role the hook names.
func hookReaches(s TaskScope, role claim.Role) bool {
	return taskWorks(s.walk, role)
}

// taskWorks says whether role works a place of w's line: a step of w's task, its retro and its
// merge among them where the line holds them, each by the role that works that place
// (record.PlaceRole over the plan step there).
func taskWorks(w Walk, role claim.Role) bool {
	if slices.ContainsFunc(w.Steps, func(step record.PlanStep) bool { return record.PlaceRole(record.PlaceStep, step) == role }) {
		return true
	}
	merges := slices.Contains(w.Line, phase.Merging)
	return merges && (role == record.PlaceRole(record.PlaceRetro, record.PlanStep{}) || role == record.PlaceRole(record.PlaceMerge, record.PlanStep{}))
}
