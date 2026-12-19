package workflowcore

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// openRunReads is what the reads of an issue's open runs share: the lines of each generation's
// plan, and whether that generation's retro of no phase is open (record.RunRetro.Open).
type openRunReads struct {
	lines  map[uint64][]line
	retros map[uint64]bool
}

func newOpenRunReads() openRunReads {
	return openRunReads{lines: map[uint64][]line{}, retros: map[uint64]bool{}}
}

// openRuns is each open run of issue (record.Store.OpenRuns: opened by a start, or by the boot for a
// run no start counted, and not yet ended), of every generation, as the core's settle reads it
// (openRunOf), in the record's order.
func (c Core) openRuns(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]workflow.OpenRun, error) {
	rows, err := c.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	reads := newOpenRunReads()
	var open []workflow.OpenRun
	for _, row := range rows {
		run, err := c.openRunOf(ctx, tx, issue, row, reads)
		if err != nil {
			return nil, err
		}
		open = append(open, run)
	}
	return open, nil
}

// openRunOf is run, an open run of issue, as the core reads it (workflow.OpenRun): its generation,
// its task as the run names it, and its place mapped through the line of the plan in force
// (issue.Generation), whatever the run's own generation, so a run's place and a place starting
// again compare as the engine compares the record's places (linesOf; the task of a run with no
// plan rows on today's line, a place that line does not hold 0, a task that plan does not hold named
// as the run names it and its place 0); its role, claim and entry; and RetroOpen where it is a run
// of a retro whose own generation's retro of no phase is open, or the run of the step at the head of
// its task's reruns while the task stands at its merge (rerunOpen). The end_step carrier of the
// settle reads the open runs the same way, so the run it ends is the one the core found over.
func (c Core) openRunOf(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.Run, reads openRunReads) (workflow.OpenRun, error) {
	generation := run.Ref.Generation()
	lines, ok := reads.lines[issue.Generation]
	if !ok {
		stored, err := c.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return workflow.OpenRun{}, err
		}
		lines = linesOf(stored)
		reads.lines[issue.Generation] = lines
	}
	read := workflow.OpenRun{Generation: int64(generation), Task: run.Ref.Task().String(), Role: string(run.Role), Claim: string(run.Claim),
		Entry: run.Entry.Entry}
	if l, ok := lineOfRun(lines, read.Task); ok {
		read.Task = l.task.Task
		read.Place = l.place(record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()})
		read.RetroOpen = generation == issue.Generation && rerunOpen(l, read.Place)
	}
	if run.Ref.Kind() == record.PlaceRetro {
		open, ok := reads.retros[generation]
		if !ok {
			retro, err := c.store.RunRetro(ctx, tx, issue.Key, generation)
			if err != nil {
				return workflow.OpenRun{}, err
			}
			open = retro != nil && retro.Open()
			reads.retros[generation] = open
		}
		read.RetroOpen = open
	}
	return read, nil
}

// rerunAt is the place of the step of l's task that runs again in place while the task stands at
// its merge (INFRA-3570 S3; LEGION 2026-12-17 23:31Z, points 1-3; CHECK's runner contract of
// 2026-12-19 04:15Z): the first of its reruns, where the task stands at another place, its merge; 0
// for none.
func rerunAt(l line) int64 {
	at := l.place(l.task.Place)
	if len(l.task.Reruns) == 0 || l.task.Reruns[0] == at || at < 1 || at > int64(len(l.phases)) || l.phases[at-1] != phase.Merging {
		return 0
	}
	return l.task.Reruns[0]
}

// rerunOpen says whether the run at place of l's task is the run of its step that runs again in
// place while the task stands at its merge (rerunAt; the copy's OpenRun.retroOpen, Types.lean). The
// core's runOver ends no such run while the task waits there.
func rerunOpen(l line, place int64) bool {
	return place != 0 && rerunAt(l) == place
}

// rerunWait says whether the record's wait of l's task for an agent is the wait of its rerun's step
// (rerunAt; the core's holdRerun), held while the task stands at its merge, which waits for nothing
// itself: the task's one wait row is free, so it holds the rerun's, at the rerun's place
// (agentWaiters), and the start after the wait starts that step there (Engine.StartRerunStep).
func rerunWait(l line) bool {
	return l.task.StepWait == record.StepWaitAgent && rerunAt(l) != 0
}

// agentWaiters is each wait of issue's for an agent as the core reads it (State.AgentWaiters), in
// the core's order (by Since, then task, then episode): each step of the issue's generation that
// waits for its agent (record.Store.AgentWaiters) whose row's mark names a start obligation the
// project's table holds open for that step (Episode, the mark), a row with no such mark being none
// the core owns, and no waiter (INFRA-3570 S2); and each start obligation the table holds open for
// the issue whose step no longer waits, a wait the core opened whose step moved, stopped, left the
// generation or started elsewhere, which the core withdraws at its next agent_available
// (invalidAgentWait), named as the await_agent that opened it (openedAs). A waiting step's claim and agents are its line's at
// its place, Since the moment the record keeps its wait from, and its start the step as the core
// names it, with the move back and the reason its row keeps.
func (c Core) agentWaiters(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, lines []line,
	s workflow.State) ([]workflow.AgentWaiter, error) {
	obligations, err := startObligations(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	steps, err := c.store.AgentWaiters(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	var waiters []workflow.AgentWaiter
	for _, step := range steps {
		l, ok := lineOf(lines, step.Task)
		ti := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return t.ID == step.Task })
		at := l.place(step.Place)
		// A task at its merge whose first rerun waits for its agent keeps that wait in its own row:
		// the waiter is the rerun's, at the rerun's place (the core's holdRerun).
		if ok && rerunWait(l) {
			at = l.task.Reruns[0]
		}
		if !ok || ti < 0 || at < 1 || at > int64(len(s.Tasks[ti].Line)) {
			continue
		}
		t := s.Tasks[ti]
		line := t.Line[at-1]
		claimed, err := claimAt(issue, l, line)
		if err != nil {
			return nil, err
		}
		claimAgent := line.ClaimAgent
		if claimAgent == "" {
			claimAgent = claimed
		}
		w := workflow.AgentWaiter{Generation: int64(issue.Generation), Task: t.ID, Place: at, Role: line.Role, Claim: claimed, Agent: line.Agent,
			ClaimAgent: claimAgent, ChildrenHeld: record.StartHeldByChildren(issue, stored, t.ID, l.phases[at-1]),
			Start: workflow.Owe{Claim: claimed, Role: line.Role, Task: t.ID, Place: at, Phase: line.Phase}}
		if row, ok := stored.TaskOf(t.ID); ok {
			w.Start.MovedBack, w.Start.Reason = row.StartMovedBack, row.StartReason
			if row.StepWaitSince != nil {
				w.Since = TimeOf(*row.StepWaitSince)
			}
		}
		subject := fmt.Sprintf("%s/%s/%d/%s/agent-wait", issue.Key, t.ID, at, line.Role)
		i := slices.IndexFunc(obligations, func(o startObligation) bool {
			return o.episode == step.AgentWaitEffect && o.subject == subject && o.generation == issue.Generation
		})
		if step.AgentWaitEffect <= 0 || i < 0 {
			// A wait row whose mark names no open start obligation is none the core owns: the record
			// writes and clears the two together (INFRA-3570 S2), so the loader invents no waiter.
			continue
		}
		w.Episode = core.EffectID(step.AgentWaitEffect)
		obligations = slices.Delete(obligations, i, i+1)
		waiters = append(waiters, w)
	}
	for _, o := range obligations {
		task, place, role, ok := agentWaitOf(issue.Key, o.subject)
		if !ok {
			return nil, fmt.Errorf("read the waits of %s for an agent: start obligation %s episode %d names no agent wait", issue.Key, o.subject, o.episode)
		}
		w := workflow.AgentWaiter{Generation: int64(o.generation), Task: task, Place: place, Role: role, Episode: core.EffectID(o.episode),
			Start: workflow.Owe{Task: task, Place: place, Role: role}}
		if err := c.openedAs(ctx, tx, issue, o.generation, lines, &w); err != nil {
			return nil, err
		}
		waiters = append(waiters, w)
	}
	slices.SortFunc(waiters, func(a, b workflow.AgentWaiter) int {
		return cmp.Or(cmp.Compare(a.Since, b.Since), cmp.Compare(a.Task, b.Task), cmp.Compare(a.Episode, b.Episode))
	})
	return waiters, nil
}

// openedAs names w, the held start of a start obligation whose step no longer waits, as the
// await_agent that opened it named it (the core's waitAgent): the claim, the agents and the phase
// of the step at w's place on its task's line, in the plan of the obligation's generation, where
// that plan still holds the task and w's role works that place. The core withdraws such a start
// at its next agent_available, but the state it reads until then must name each held start's claim
// and phase (the copy's HoldContract.reserves), and the obligation keeps neither.
func (c Core) openedAs(ctx context.Context, tx pgx.Tx, issue record.Issue, generation uint64, current []line, w *workflow.AgentWaiter) error {
	lines := current
	if generation != issue.Generation {
		stored, err := c.store.Plan(ctx, tx, issue.Key, generation)
		if err != nil || stored == nil {
			return err
		}
		lines = linesOf(stored)
	}
	l, ok := lineOf(lines, w.Task)
	if !ok || w.Place < 1 || w.Place > int64(len(l.phases)) {
		return nil
	}
	steps, err := l.lineSteps(issue.Project, issue.Key)
	if err != nil {
		return err
	}
	step := steps[w.Place-1]
	if step.Role != w.Role {
		return nil
	}
	claimed, err := claimAt(issue, l, step)
	if err != nil {
		return err
	}
	w.Claim, w.Agent, w.ClaimAgent = claimed, step.Agent, cmp.Or(step.ClaimAgent, claimed)
	w.Start.Claim, w.Start.Phase = claimed, step.Phase
	return nil
}

// startObligation is a start obligation the project's obligation table holds open for an issue (the
// core's wait for an agent, kind start), with the generation of the issue that opened it
// (core_live_obligations).
type startObligation struct {
	generation uint64
	subject    string
	episode    int64
}

// startObligations is each start obligation the obligation table of issue's project holds open for
// issue, in episode order.
func startObligations(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]startObligation, error) {
	rows, err := tx.Query(ctx, `select generation, subject, episode from core_live_obligations
		where core = $1 and project = $2 and issue = $3 and kind = 'start' order by episode`, Name, issue.Project, issue.Key)
	if err != nil {
		return nil, fmt.Errorf("read the open start obligations of %s: %w", issue.Key, err)
	}
	defer rows.Close()
	var open []startObligation
	for rows.Next() {
		var o startObligation
		var generation int64
		if err := rows.Scan(&generation, &o.subject, &o.episode); err != nil {
			return nil, fmt.Errorf("read the open start obligations of %s: %w", issue.Key, err)
		}
		o.generation = uint64(generation)
		open = append(open, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the open start obligations of %s: %w", issue.Key, err)
	}
	return open, nil
}

// agentWaitOf is the task, place and role a subject of the core's wait for an agent names
// (<issue>/<task>/<place>/<role>/agent-wait, the core's agentWaitSubject).
func agentWaitOf(issue, subject string) (string, int64, string, bool) {
	rest, ok := strings.CutPrefix(subject, issue+"/")
	if !ok {
		return "", 0, "", false
	}
	rest, ok = strings.CutSuffix(rest, "/agent-wait")
	if !ok {
		return "", 0, "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 {
		return "", 0, "", false
	}
	place, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return "", 0, "", false
	}
	return parts[0], place, parts[2], true
}
