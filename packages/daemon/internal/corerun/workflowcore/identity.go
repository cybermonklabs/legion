package workflowcore

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// bindOwedIdentities copies each actual table Open's identity from its three
// AskPoint effects before the runner carries the corresponding owed start.
// A resend opens nothing: its identity is the original matching kept Owed and
// live table entry, and its generation is read from the live projection.
func (c composedCore) bindOwedIdentities(ctx context.Context, tx pgx.Tx, subject string, before, next composed.WorkflowState,
	effects []composed.WorkflowEffect,
) error {
	queue, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return fmt.Errorf("the composed fact of %s has no start queue", subject)
	}
	queue.requireIdentity = true
	queue.identities = make(map[core.EffectID]owedIdentity)
	for _, outer := range effects {
		if outer.Part != composed.PartWorkflow {
			continue
		}
		effect := outer.Workflow
		kind := workflow.ObligationStep
		switch effect.Kind {
		case workflow.EffectOweTask, workflow.EffectOweEntry:
		case workflow.EffectAwaitAgent:
			kind = "start"
		default:
			continue
		}
		if outer.Issue != subject || len(before.Issues) != 1 || before.Issues[0].Issue != subject {
			return fmt.Errorf("owed effect %d has no matching loaded issue %s", effect.ID, subject)
		}
		var ref composed.ID
		var generation uint64
		if effect.Owe.Resent {
			if effect.Kind != workflow.EffectOweEntry {
				return fmt.Errorf("effect %d is a resent non-entry", effect.ID)
			}
			var episode core.EffectID
			for _, owed := range before.Issues[0].Owed {
				if owed.Claim == effect.Owe.Claim && owed.Task == effect.Owe.Task && owed.Place == effect.Owe.Place &&
					owed.Role == effect.Owe.Role && owed.Entry == effect.Owe.Entry {
					if episode != 0 {
						return fmt.Errorf("resent effect %d matches multiple owed entries", effect.ID)
					}
					episode = owed.Effect
				}
			}
			if episode == 0 {
				return fmt.Errorf("resent effect %d has no original owed entry", effect.ID)
			}
			for _, entry := range before.Table.Entries {
				if entry.ID.Kind == kind && entry.ID.Episode == int64(episode) && strings.HasPrefix(entry.ID.Subject, subject+"/") {
					if ref.Kind != "" {
						return fmt.Errorf("resent effect %d matches multiple live obligations", effect.ID)
					}
					ref = entry.ID
				}
			}
			if ref.Kind == "" {
				return fmt.Errorf("resent effect %d has no live original obligation", effect.ID)
			}
			project, err := c.project(ctx, tx, subject)
			if err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `select generation from core_live_obligations
				where core = $1 and project = $2 and issue = $3 and kind = $4 and subject = $5 and episode = $6`,
				Name, project, subject, ref.Kind, ref.Subject, ref.Episode).Scan(&generation); err != nil {
				return fmt.Errorf("read original generation of resent effect %d: %w", effect.ID, err)
			}
		} else {
			points := map[composed.Point]bool{}
			for _, candidate := range effects {
				if candidate.Part != composed.PartTable || candidate.Table.Kind != composed.AskPoint {
					continue
				}
				point := candidate.Table
				if point.Ref.Kind != kind || point.Ref.Episode != int64(effect.ID) || !strings.HasPrefix(point.Ref.Subject, subject+"/") {
					continue
				}
				if ref.Kind != "" && ref != point.Ref || points[point.Point] {
					return fmt.Errorf("owed effect %d has inconsistent table points", effect.ID)
				}
				ref = point.Ref
				points[point.Point] = true
			}
			if ref.Kind == "" || !points[composed.PointWork] || !points[composed.PointAlert] || !points[composed.PointOutage] {
				return fmt.Errorf("owed effect %d did not open its original obligation", effect.ID)
			}
			found := false
			for _, entry := range next.Table.Entries {
				if entry.ID == ref {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("owed effect %d's original obligation is not live", effect.ID)
			}
			if before.Issues[0].Generation <= 0 {
				return fmt.Errorf("owed effect %d has no original generation", effect.ID)
			}
			generation = uint64(before.Issues[0].Generation)
		}
		if generation == 0 {
			return fmt.Errorf("owed effect %d has no original generation", effect.ID)
		}
		queue.identities[effect.ID] = owedIdentity{ref: record.ObligationRef{Kind: ref.Kind, Subject: ref.Subject, Episode: ref.Episode},
			generation: generation}
	}
	return nil
}

// keepAcceptedRows keeps, for each start of the step that names the place of the step an owner's
// sign-off accepted (Owe.Accepted, the core's own mark: INFRA-6532 S4), the record row of that step
// as it stands before Save writes any row (acceptedRowOf): the start after the sign-off is told that
// row, as the engine's own sign-off told the row it read before its move (phaseRowOn), and the
// entry's row Save writes may stand where that row stood, the retro sharing the implementer's role.
// ComposedStep calls it after bindOwedIdentities, which has refused an effect of another issue; the
// apply writes nothing between the step and SaveAt. Nothing where ctx holds no queue or no start
// names an accepted place.
func (c composedCore) keepAcceptedRows(ctx context.Context, tx pgx.Tx, subject string, effects []composed.WorkflowEffect) error {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return nil
	}
	var issue *record.Issue
	var lines []line
	var phases []record.PhaseRow
	for _, outer := range effects {
		if outer.Part != composed.PartWorkflow {
			continue
		}
		f := outer.Workflow
		if (f.Kind != workflow.EffectOweTask && f.Kind != workflow.EffectAwaitAgent) || f.Owe.Accepted == 0 {
			continue
		}
		if issue == nil {
			var err error
			if issue, err = c.store.Issue(ctx, tx, subject); err != nil {
				return err
			}
			if issue == nil {
				return fmt.Errorf("keep the accepted row of %s: the record holds no such issue", subject)
			}
			stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
			if err != nil {
				return err
			}
			lines = linesOf(stored)
			if phases, err = c.store.Phases(ctx, tx, issue.Key); err != nil {
				return err
			}
		}
		l, ok := lineOf(lines, f.Owe.Task)
		if !ok || !l.planned || f.Owe.Accepted > int64(len(l.phases)) {
			continue
		}
		if q.accepted == nil {
			q.accepted = map[string]record.PhaseRow{}
		}
		q.accepted[f.Owe.Task] = recordRowOf(phases, issue.Key, l, f.Owe.Accepted, l.role(f.Owe.Accepted))
	}
	return nil
}

// StepEntryCandidate is an open run admission has selected. CheckLoss asks
// whether the core already owns restart of a failed run that legacy repair
// would send because its claim is behind.
type StepEntryCandidate struct {
	Run       *record.Run
	Tree      string
	Phase     phase.Phase
	CheckLoss bool
}

// StepEntryRepair names an undelivered obligation of the exact run, or says
// that the run's report or the core's loss policy leaves nothing to resend.
// ReviewRound marks the obligation of a reviewer whose own completion stands on
// the run: the review round judges it before any resend (internal/workflow's
// Engine.JudgeOwedReview).
type StepEntryRepair struct {
	Ref          record.ObligationRef
	Fresh        bool
	Reason       string
	Pending      bool
	ReviewRound  bool
	NoLegacySend bool
}

type stepEntryKey struct {
	issue, task, role, claim string
	place, entry             int64
}

// StepEntryRepairs reads only the selected generations' open-step projection
// and its kept detail, then checks the matching episodes in the project's
// canonical table once. It neither opens nor delivers an obligation.
func StepEntryRepairs(ctx context.Context, tx pgx.Tx, records record.Store, project string,
	candidates []StepEntryCandidate,
) (map[record.StepRef]StepEntryRepair, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	var issues []string
	var generations []int64
	seen := make(map[string]struct{})
	for _, c := range candidates {
		issue := c.Run.Ref.Issue()
		if _, ok := seen[issue]; !ok {
			seen[issue] = struct{}{}
			issues = append(issues, issue)
			generations = append(generations, int64(c.Run.Ref.Generation()))
		}
	}
	rows, err := tx.Query(ctx, `select o.issue, o.subject, o.episode, k.kind, k.effect,
		coalesce(p.phase, ''), coalesce(p.plan_task, ''), coalesce(p.branch, ''), coalesce(c.tree, '')
		from unnest($2::text[], $3::bigint[]) s(issue, generation)
		join core_live_obligations o on o.project = $1 and o.issue = s.issue and o.generation = s.generation
		join core_effects k on k.core = o.core and k.subject = o.issue and k.id = o.episode
		left join claims c on c.token = k.effect#>>'{Workflow,Owe,Claim}'
		left join pending_task_deliveries p on p.claim_token = c.token and p.generation = o.generation
			and p.task <> '' and not p.news_only and (p.confirmed_at is null or c.state = 'working')
			and coalesce(nullif(p.role, ''), c.role) = k.effect#>>'{Workflow,Owe,Role}'
			and (to_jsonb(p.entry) = k.effect#>'{Workflow,Owe,Entry}' or p.phase_assignment_id = p.delivery_id
				and to_jsonb(p.phase_assignment_entry) = k.effect#>'{Workflow,Owe,Entry}')
		where o.core = $4 and o.kind = $5 and k.kind in ('owe_entry', 'owe_task')
		and not exists (select 1 from core_events d where d.core = o.core and d.subject = o.issue
			and d.key = 'delivered:' || o.episode::text)`, project, issues, generations, Name, workflow.ObligationStep)
	if err != nil {
		return nil, fmt.Errorf("read open step obligations of %s: %w", project, err)
	}
	type detail struct {
		id                                composed.ID
		effect                            workflow.Effect
		issue, heldTask, heldBranch, tree string
		heldPhase                         phase.Phase
	}
	var plansNeeded map[string]struct{}
	details, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (detail, error) {
		var raw []byte
		var kind string
		var d detail
		d.id.Kind = workflow.ObligationStep
		if err := row.Scan(&d.issue, &d.id.Subject, &d.id.Episode, &kind, &raw, &d.heldPhase, &d.heldTask, &d.heldBranch, &d.tree); err != nil {
			return d, err
		}
		var kept composed.WorkflowEffect
		if err := json.Unmarshal(raw, &kept); err != nil {
			return d, fmt.Errorf("decode kept step effect %s/%d: %w", d.issue, d.id.Episode, err)
		}
		f := kept.Workflow
		o := f.Owe
		if kept.Part == composed.PartWorkflow && kept.Issue == d.issue && int64(f.ID) == d.id.Episode &&
			string(f.Kind) == kind && !o.Resent && o.Place > 0 && o.Entry > 0 &&
			d.id.Subject == fmt.Sprintf("%s/%s/%d/%s/%d", d.issue, o.Task, o.Place, o.Role, o.Entry) {
			d.effect = f
			if o.Task == "" {
				if plansNeeded == nil {
					plansNeeded = make(map[string]struct{})
				}
				plansNeeded[d.issue] = struct{}{}
			}
		}
		return d, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read kept step effects of %s: %w", project, err)
	}
	for _, c := range candidates {
		if c.Run.Ref.Kind() != record.PlaceStep && (len(details) != 0 || c.CheckLoss) ||
			c.CheckLoss && c.Run.Ref.Task().String() == plan.DefaultTask {
			if plansNeeded == nil {
				plansNeeded = make(map[string]struct{})
			}
			plansNeeded[c.Run.Ref.Issue()] = struct{}{}
		}
	}
	var lines map[string][]line
	if len(plansNeeded) != 0 {
		keys := make([]string, 0, len(plansNeeded))
		for key := range plansNeeded {
			keys = append(keys, key)
		}
		plans, err := records.PlansOf(ctx, tx, keys)
		if err != nil {
			return nil, err
		}
		lines = make(map[string][]line, len(keys))
		for _, key := range keys {
			lines[key] = linesOf(plans[key])
		}
	}
	byKey := make(map[stepEntryKey]StepEntryCandidate, len(candidates))
	lossKeys := make(map[lostPoint]record.StepRef)
	for _, c := range candidates {
		run := c.Run
		issue, task := run.Ref.Issue(), run.Ref.Task().String()
		place := int64(run.Ref.Position())
		if ls, read := lines[issue]; read {
			l, ok := lineOfRun(ls, task)
			if !ok {
				continue
			}
			task = l.task.Task
			place = l.place(run.Ref.Place().TaskPlace())
		}
		if place == 0 {
			continue
		}
		byKey[stepEntryKey{issue, task, string(run.Role), string(run.Claim), place, run.Entry.Entry}] = c
		if c.CheckLoss {
			lossKeys[lostPoint{issue: issue, generation: run.Ref.Generation(), claim: string(run.Claim), place: place,
				entry: run.Entry.Entry, task: task}] = run.Ref
		}
	}
	type match struct {
		run     record.StepRef
		role    claim.Role
		claim   claim.Token
		noPlan  bool
		started time.Time
		repair  StepEntryRepair
	}
	var matching map[composed.ID]match
	for _, d := range details {
		o := d.effect.Owe
		c, ok := byKey[stepEntryKey{d.issue, o.Task, o.Role, o.Claim, o.Place, o.Entry}]
		if !ok || d.effect.ID == 0 {
			continue
		}
		if matching == nil {
			matching = make(map[composed.ID]match)
		}
		task := c.Run.Ref.Task().String()
		pending := d.heldPhase != "" && d.heldPhase == c.Phase && d.tree == c.Tree &&
			(d.heldTask == task || d.heldTask == "" && task == plan.DefaultTask) &&
			cmp.Or(d.heldBranch, claim.IssueBranch(d.issue)) == c.Run.Branch
		next := match{run: c.Run.Ref, role: claim.Role(o.Role), claim: claim.Token(o.Claim), noPlan: o.Task == "", started: c.Run.StartedAt,
			repair: StepEntryRepair{
				Ref: record.ObligationRef{Kind: d.id.Kind, Subject: d.id.Subject, Episode: d.id.Episode}, Fresh: o.Fresh, Pending: pending,
			}}
		if d.effect.Kind == workflow.EffectOweEntry {
			next.repair.Reason = o.Reason
		}
		matching[d.id] = next
	}
	out := make(map[record.StepRef]StepEntryRepair)
	if len(matching) != 0 {
		state, err := (composedCore{}).readProject(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		var open []match
		var keys []string
		clear(seen)
		for _, entry := range state.Table.Entries {
			if m, ok := matching[entry.ID]; ok {
				open = append(open, m)
				if _, ok := seen[m.run.Issue()]; !ok {
					seen[m.run.Issue()] = struct{}{}
					keys = append(keys, m.run.Issue())
				}
			}
		}
		reports, err := records.PhasesOf(ctx, tx, keys)
		if err != nil {
			return nil, err
		}
		for _, m := range open {
			if _, found := out[m.run]; found {
				return nil, fmt.Errorf("multiple open obligations of %s task %s place %d", m.run.Issue(), m.run.Task(), m.run.Position())
			}
			row, found := record.StepRowOf(reports[m.run.Issue()], m.role, m.run.Task().String(), m.run.Position())
			switch {
			case !row.Completed() || row.Claim != "" && row.Claim != m.claim || found != record.RowOfTheStep && !m.noPlan:
				out[m.run] = m.repair
			case m.role == claim.RoleReviewer && row.Claim == m.claim && found == record.RowOfTheStep && !row.CompletedAt.Before(m.started):
				// The reviewer's own completion of this run ended its turn and decided nothing
				// by itself: the round judges the debt before admission sends anything.
				m.repair.ReviewRound = true
				out[m.run] = m.repair
			default:
				out[m.run] = StepEntryRepair{NoLegacySend: true}
			}
		}
	}
	if len(lossKeys) != 0 {
		if err := fenceLostEntryRepairs(ctx, tx, issues, lossKeys, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// lostPoint names the run a worker-loss mark is of: the issue, its generation, the claim, the plan
// place, the entry and the task (parseLostWorkerKey reads them from the mark).
type lostPoint struct {
	issue        string
	generation   uint64
	claim        string
	place, entry int64
	task         string
}

// A loss point for this run means the core, not the legacy behind-entry test,
// governs the restart. A genuine open obligation still takes precedence.
func fenceLostEntryRepairs(ctx context.Context, tx pgx.Tx, issues []string, lossKeys map[lostPoint]record.StepRef,
	repairs map[record.StepRef]StepEntryRepair,
) error {
	rows, err := tx.Query(ctx, `select event_id from processed_events
		where source = $1 and split_part(event_id, ':', 1) = any($2)`, lostWorkerKind, issues)
	if err != nil {
		return fmt.Errorf("read worker loss marks for entry repair: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("read a worker loss mark for entry repair: %w", err)
		}
		issue, generation, p, err := parseLostWorkerKey(id)
		if err != nil {
			return fmt.Errorf("read a worker loss mark for entry repair: %w", err)
		}
		ref, ok := lossKeys[lostPoint{issue: issue, generation: generation, claim: p.Claim, place: p.Place, entry: p.Entry, task: p.Task}]
		if ok && repairs[ref].Ref.Episode == 0 {
			repairs[ref] = StepEntryRepair{NoLegacySend: true}
		}
	}
	return rows.Err()
}
