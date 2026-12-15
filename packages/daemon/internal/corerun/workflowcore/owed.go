package workflowcore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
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
	var state composed.WorkflowDeliveryState
	if err := json.Unmarshal(body, &state); err != nil {
		return nil, fmt.Errorf("decode the obligation table of %s: %w", project, err)
	}
	details := make(map[core.EffectID]workflow.Owe)
	for _, f := range kept {
		if f.Kind == workflow.EffectOweTask || f.Kind == workflow.EffectOweEntry {
			details[f.ID] = f.Owe
		}
	}
	var owed []workflow.Owed
	for _, entry := range state.Workflow.Table.Entries {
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
