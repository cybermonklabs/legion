package workflowcore

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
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
