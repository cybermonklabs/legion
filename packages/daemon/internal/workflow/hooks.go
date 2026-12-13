package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// fireWorkBackHooks fires each hook of the deployment that stands on the work-back event and
// counts this move, now that recordPass has counted it. row is the move, the table's row of it
// (Walk.row): its two phases name the pair each hook selects by, and its ToPlace is where the move
// puts s's task, which the move has not written yet. counts is the task's whole backward-move map
// after the move (record.ReturnCounts.BackwardMoves), which is what each hook reads its own number
// from, and s is the scope of that task, whose roles each firing prompts and which each prompt and
// the firing's message name (fireHook).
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
func (e *Engine) fireWorkBackHooks(ctx context.Context, tx pgx.Tx, s TaskScope, row Row, counts map[string]int, pr *record.PullRequest) error {
	pair := phase.Pair(row.From, row.To)
	for _, hook := range e.cfg.Hooks {
		if hook.On != HookEventWorkBack || hook.Every <= 0 || !hookSelects(hook, pair) {
			continue
		}
		count := hookCount(hook, counts)
		if count <= 0 || count%hook.Every != 0 {
			continue
		}
		if err := e.fireHook(ctx, tx, s, hook, row, count, counts, pr); err != nil {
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
// the hook names that a firing of s's task reaches (taskWorks), in the hook's own order with
// repeats dropped, its prompt the hook's own after the label that names s's task, whose returns
// fired it (taskLabel), and then one message on the issue naming what fired and whom it reached,
// and ending with the task's sentence (taskSentence). Each row is written under the key of s's
// issue. Each prompt names the claim of the worker of its role's next run after the return: the
// place the role next runs at once the move puts the task at row's ToPlace (Walk.nextRunPlace:
// its first step at or after that place, else its latest step before it), and the latest run of
// that place at the task's generation, even after it ended, or the claim that step will start
// under (entryWorker). So a role whose two steps stand on both sides of the place the work goes
// back to is told at the later one, which works the task next, and not at the one before the
// place, and a numbered agent hears the words for its round before the return starts its next
// run. A row naming no claim goes to the role's own token (the daemon's hookPrompt,
// record.ClaimOrOwn). A firing that reaches none of its named roles writes nothing.
//
// A hook names deployment roles. A role the plan defines takes none of the deployment's settings
// for that name (plan.Overrides), including a hook's prompt, so the firing passes it over.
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
func (e *Engine) fireHook(ctx context.Context, tx pgx.Tx, s TaskScope, hook Hook, row Row, count int, counts map[string]int, pr *record.PullRequest) error {
	// The pull request is named as GitHub names it, owner/name#n, and is left out for an issue
	// whose record holds none: a hook can fire on a move made before the pull request exists.
	pull := ""
	if pr != nil {
		pull = fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
	}
	prompted := make([]string, 0, len(hook.Roles))
	var runs []record.Run
	runsRead := false
	for _, role := range hook.Roles {
		if slices.Contains(prompted, string(role)) {
			continue
		}
		if !taskWorks(s.walk, role) || plan.Overrides(string(role), s.walk.planRole(string(role)) != nil) {
			continue
		}
		prompted = append(prompted, string(role))
		if recordsSteps(s.issue) && !runsRead {
			var err error
			if runs, err = e.store.Runs(ctx, tx, []string{s.issue.Key}); err != nil {
				return err
			}
			runsRead = true
		}
		var worker claim.Token
		if recordsSteps(s.issue) {
			// The firing comes before the move writes the task at its place, so each role's worker
			// is read on s with its task standing at that role's next run, where both the run's
			// lookup and the claim of a step not yet started find that step (Walk.runPlace).
			next := s
			next.walk.Place = s.walk.nextRunPlace(role, row.ToPlace)
			var run record.Run
			if step, placed := next.walk.runPlace(role); placed {
				run, _ = record.RunOfStep(runs, s.issue.Key, record.RunningStep{Task: step.Task, Place: step.TaskPlace()})
			}
			var err error
			worker, err = entryWorker(next, role, run)
			if err != nil {
				return err
			}
			project, err := claim.ProjectToken(s.issue.Project)
			if err != nil {
				return err
			}
			worker, err = record.SuperviseClaimNamed(project, s.issue.Key, role, worker)
			if err != nil {
				return err
			}
		}
		if err := e.enqueue(ctx, tx, s.issue.Key, record.HookPrompt{Hook: hook.Name, Role: role, Claim: worker, From: row.From, To: row.To,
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
		hook.Name, count, row.From, row.To, strings.Join(prompted, ", ")) + taskSentence(s.walk)})
}

// nextRunPlace is the place role next runs at on w's task once a move back puts the task at place:
// from there the task runs each of its steps again in order, so the role's first step at or after
// place, else its latest step before it, the step whose agent still works the task after the
// return. A place that is no step, and a role with no step of the task, answer place itself, where
// the role's row rule finds the role's place (Walk.runPlace): the implementer's retro and the
// merger's merge. A step is the role's as that rule reads it (record.RunPlaceAt), by the role it
// names, so the rule then finds the step this answers.
func (w Walk) nextRunPlace(role claim.Role, place record.TaskPlace) record.TaskPlace {
	if place.Kind != record.PlaceStep {
		return place
	}
	next := place
	for _, step := range w.Steps {
		if claim.Role(step.Role) != role {
			continue
		}
		next = record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}
		if step.Position >= place.Position {
			break
		}
	}
	return next
}

// taskWorks reads a step's role at its own place because custom roles all run as phase.Step.
func taskWorks(w Walk, role claim.Role) bool {
	if slices.ContainsFunc(w.Steps, func(step record.PlanStep) bool { return record.PlaceRole(record.PlaceStep, step) == role }) {
		return true
	}
	return w.Merges && (role == record.TodaysRole(phase.Retro) || role == record.PlaceRole(record.PlaceMerge, record.PlanStep{}))
}
