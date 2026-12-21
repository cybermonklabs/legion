package workflowcore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// owedOn is what issue owes: each open step obligation of issue that project's obligation table
// holds, in episode order. The table is the one store of an obligation, so an owe_task or
// owe_entry effect kept beside it (core_effects) is only the owed task's detail: it supplies the
// claim, which the table does not hold, and its task, place, role and entry must name the
// obligation's subject. An open obligation with no detail is an error, since its claim cannot be
// read; a detail whose obligation the table no longer holds is owed by nobody. A project with no
// table yet owes nothing.
func owedOn(ctx context.Context, tx pgx.Tx, project, issue string, kept []workflow.Effect) ([]workflow.Owed, error) {
	var body []byte
	err := tx.QueryRow(ctx, `select state from core_obligation_tables where core = $1 and project = $2`, Name, project).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the obligation table of %s: %w", project, err)
	}
	state, err := decodeProjectState(body)
	if err != nil {
		return nil, fmt.Errorf("decode the obligation table of %s: %w", project, err)
	}
	details := make(map[core.EffectID]workflow.Owe)
	for _, f := range kept {
		if f.Kind == workflow.EffectOweTask || f.Kind == workflow.EffectOweEntry {
			details[f.ID] = f.Owe
		}
	}
	var owed []workflow.Owed
	for _, entry := range state.Table.Entries {
		if entry.ID.Kind != workflow.ObligationStep || !strings.HasPrefix(entry.ID.Subject, issue+"/") {
			continue
		}
		effect := core.EffectID(entry.ID.Episode)
		o, ok := details[effect]
		if !ok {
			return nil, fmt.Errorf("open obligation %s episode %d has no kept owed-task detail", entry.ID.Subject, entry.ID.Episode)
		}
		if subject := fmt.Sprintf("%s/%s/%d/%s/%d", issue, o.Task, o.Place, o.Role, o.Entry); subject != entry.ID.Subject {
			return nil, fmt.Errorf("owed-task detail %d names %s, but its open obligation is %s", effect, subject, entry.ID.Subject)
		}
		owed = append(owed, workflow.Owed{Effect: effect, Claim: o.Claim, Task: o.Task, Place: o.Place, Role: o.Role, Entry: o.Entry})
	}
	slices.SortFunc(owed, func(a, b workflow.Owed) int { return cmp.Compare(a.Effect, b.Effect) })
	return owed, nil
}

// obsoleteOwes finds abandoned starts retained by a daemon that stopped a task without
// ending its unrun starts. An opening in this generation with evidence of a failed
// start or historical run can be retired once its role no longer owns that place.
func obsoleteOwes(ctx context.Context, tx pgx.Tx, project string, s workflow.State) ([]core.EffectID, error) {
	var refused, past []int64
	for _, o := range s.Owed {
		if slices.ContainsFunc(s.Tasks, func(t workflow.Task) bool {
			return t.ID == o.Task && o.Place >= 1 && o.Place <= int64(len(t.Line)) && t.Line[o.Place-1].Role == o.Role
		}) || slices.ContainsFunc(s.OpenRuns, func(r workflow.OpenRun) bool {
			return r.Generation == s.Generation && r.Task == o.Task && r.Place == o.Place && r.Role == o.Role && r.Entry == o.Entry
		}) {
			continue
		}
		if slices.ContainsFunc(s.Runs, func(r workflow.Run) bool {
			return r.Task == o.Task && r.Place == o.Place && r.Role == o.Role && r.Entry == o.Entry
		}) {
			past = append(past, int64(o.Effect))
		} else {
			refused = append(refused, int64(o.Effect))
		}
	}
	if len(refused) == 0 && len(past) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select episode from core_live_obligations o
		where o.core = $1 and o.project = $2 and o.issue = $3 and o.generation = $4 and o.kind = $5
		  and (o.episode = any($6::bigint[]) or
		       (o.episode = any($7::bigint[]) and exists (
		          select 1 from core_start_errors e where e.project = o.project and e.issue = o.issue
		          and e.generation = o.generation and e.owed_effect = o.episode)))
		order by episode`, Name, project, s.Issue, s.Generation, workflow.ObligationStep, past, refused)
	if err != nil {
		return nil, fmt.Errorf("read obsolete starts of %s: %w", s.Issue, err)
	}
	episodes, err := pgx.CollectRows(rows, pgx.RowTo[core.EffectID])
	if err != nil {
		return nil, fmt.Errorf("read obsolete starts of %s: %w", s.Issue, err)
	}
	return episodes, nil
}
