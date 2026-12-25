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
	"github.com/sjawhar/legion/daemon/internal/record"
)

type openRunReads struct {
	lines  map[uint64][]line
	retros map[uint64]bool
}

func newOpenRunReads() openRunReads {
	return openRunReads{lines: map[uint64][]line{}, retros: map[uint64]bool{}}
}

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
			w.Start.MovedBack, w.Start.Reason, w.Start.Fresh = row.StartMovedBack, row.StartReason, row.StartFresh
			if row.StepWaitSince != nil {
				w.Since = TimeOf(*row.StepWaitSince)
			}
		}
		i := liveAgentWait(obligations, issue, t.ID, at, line.Role, step.AgentWaitEffect)
		if i < 0 {
			continue
		}
		w.Episode = core.EffectID(step.AgentWaitEffect)
		obligations = slices.Delete(obligations, i, i+1)
		waiters = append(waiters, w)
	}
	for _, o := range obligations {
		task, place, role, ok := agentWaitOf(issue.Key, o.ref.Subject)
		if !ok {
			return nil, fmt.Errorf("read the waits of %s for an agent: start obligation %s episode %d names no agent wait", issue.Key, o.ref.Subject, o.ref.Episode)
		}
		w := workflow.AgentWaiter{Generation: int64(o.generation), Task: task, Place: place, Role: role, Episode: core.EffectID(o.ref.Episode),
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

func (c Core) agentWaitAt(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace) (record.ObligationRef, error) {
	stored, err := c.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.ObligationRef{}, err
	}
	l, ok := lineOf(linesOf(stored), task)
	if !ok {
		return record.ObligationRef{}, nil
	}
	wait, err := c.liveWaitFor(ctx, tx, issue, l, place)
	return wait.ref, err
}

func (c Core) liveWaitFor(ctx context.Context, tx pgx.Tx, issue record.Issue, l line, place record.TaskPlace) (agentWaitIdentity, error) {
	if l.task.State != record.TaskRunning || l.task.Place != place || l.task.StepWait != record.StepWaitAgent {
		return agentWaitIdentity{}, nil
	}
	at := l.place(place)
	if at == 0 {
		return agentWaitIdentity{}, nil
	}
	open, err := startObligations(ctx, tx, issue)
	if err != nil {
		return agentWaitIdentity{}, err
	}
	if i := liveAgentWait(open, issue, l.task.Task, at, string(l.role(at)), l.task.AgentWaitEffect); i >= 0 {
		return open[i], nil
	}
	return agentWaitIdentity{}, nil
}

type agentWaitIdentity struct {
	generation uint64
	ref        record.ObligationRef
}

func liveAgentWait(open []agentWaitIdentity, issue record.Issue, task string, place int64, role string, episode int64) int {
	if episode <= 0 {
		return -1
	}
	return slices.Index(open, agentWaitIdentityOf(issue.Key, issue.Generation, task, place, role, episode))
}

func agentWaitIdentityOf(issue string, generation uint64, task string, place int64, role string, episode int64) agentWaitIdentity {
	return agentWaitIdentity{generation: generation, ref: record.ObligationRef{
		Kind: "start", Subject: fmt.Sprintf("%s/%s/%d/%s/agent-wait", issue, task, place, role), Episode: episode,
	}}
}

func startObligations(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]agentWaitIdentity, error) {
	rows, err := tx.Query(ctx, `select generation, subject, episode from core_live_obligations
		where core = $1 and project = $2 and issue = $3 and kind = 'start' order by episode`, Name, issue.Project, issue.Key)
	if err != nil {
		return nil, fmt.Errorf("read the open start obligations of %s: %w", issue.Key, err)
	}
	defer rows.Close()
	var open []agentWaitIdentity
	for rows.Next() {
		o := agentWaitIdentity{ref: record.ObligationRef{Kind: "start"}}
		var generation int64
		if err := rows.Scan(&generation, &o.ref.Subject, &o.ref.Episode); err != nil {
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
