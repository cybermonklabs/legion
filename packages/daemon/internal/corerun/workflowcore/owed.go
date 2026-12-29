package workflowcore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
)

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
		if subject := workflow.SubjectOf(issue, o.Task, o.Place, o.Role, o.Entry); subject != entry.ID.Subject {
			return nil, fmt.Errorf("owed-task detail %d names %s, but its open obligation is %s", effect, subject, entry.ID.Subject)
		}
		owed = append(owed, workflow.Owed{Effect: effect, Claim: o.Claim, Task: o.Task, Place: o.Place, Role: o.Role, Entry: o.Entry})
	}
	slices.SortFunc(owed, func(a, b workflow.Owed) int { return cmp.Compare(a.Effect, b.Effect) })
	return owed, nil
}
