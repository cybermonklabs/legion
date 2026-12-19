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
	"github.com/sjawhar/legion/daemon/internal/record"
)

// owedOn is what issue owes: each open step obligation of issue that project's obligation table
// holds, in episode order, of the issue's generation; for the opening of a generation (left, the
// load of workflow.EventReadmitted), of the generations the issue left alone, since that event alone
// carries or withdraws an owe an earlier generation made. An obligation's generation is the one its
// live projection names (core_live_obligations): the generation it opened in, or the one a carry
// moved it to (carryOwe). So no other event reads an owe beside an open run of another generation
// (the copy's OwesApart), and the opening reads no owe the new generation made. The table is the one
// store of an obligation, so an owe_task or owe_entry effect kept beside it (core_effects) is only
// the owed task's detail: it supplies the claim, which the table does not hold, and its task, place,
// role and entry must name the obligation's subject. An open obligation with no detail, or with no
// live projection, is an error, since its claim or its generation cannot be read (the runner writes
// an obligation's projection in the apply that opens it, SaveAt); a detail whose obligation the table
// no longer holds is owed by nobody. A project with no table yet owes nothing.
func owedOn(ctx context.Context, tx pgx.Tx, issue record.Issue, kept []workflow.Effect, left bool) ([]workflow.Owed, error) {
	var body []byte
	err := tx.QueryRow(ctx, `select state from core_obligation_tables where core = $1 and project = $2`, Name, issue.Project).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the obligation table of %s: %w", issue.Project, err)
	}
	state, err := decodeProjectState(body)
	if err != nil {
		return nil, fmt.Errorf("decode the obligation table of %s: %w", issue.Project, err)
	}
	generations, err := stepGenerations(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	details := make(map[core.EffectID]workflow.Owe)
	for _, f := range kept {
		if f.Kind == workflow.EffectOweTask || f.Kind == workflow.EffectOweEntry {
			details[f.ID] = f.Owe
		}
	}
	var owed []workflow.Owed
	for _, entry := range state.Table.Entries {
		if entry.ID.Kind != workflow.ObligationStep || !strings.HasPrefix(entry.ID.Subject, issue.Key+"/") {
			continue
		}
		generation, live := generations[liveStep{subject: entry.ID.Subject, episode: entry.ID.Episode}]
		if !live {
			return nil, fmt.Errorf("open obligation %s episode %d has no live projection", entry.ID.Subject, entry.ID.Episode)
		}
		if (generation == issue.Generation) == left {
			continue
		}
		effect := core.EffectID(entry.ID.Episode)
		o, ok := details[effect]
		if !ok {
			return nil, fmt.Errorf("open obligation %s episode %d has no kept owed-task detail", entry.ID.Subject, entry.ID.Episode)
		}
		if subject := fmt.Sprintf("%s/%s/%d/%s/%d", issue.Key, o.Task, o.Place, o.Role, o.Entry); subject != entry.ID.Subject {
			return nil, fmt.Errorf("owed-task detail %d names %s, but its open obligation is %s", effect, subject, entry.ID.Subject)
		}
		owed = append(owed, workflow.Owed{Effect: effect, Claim: o.Claim, Task: o.Task, Place: o.Place, Role: o.Role, Entry: o.Entry})
	}
	slices.SortFunc(owed, func(a, b workflow.Owed) int { return cmp.Compare(a.Effect, b.Effect) })
	return owed, nil
}

// liveStep names a step obligation's live projection by its subject and episode.
type liveStep struct {
	subject string
	episode int64
}

// stepGenerations is the generation of each step obligation of issue the live projection holds
// (core_live_obligations), by subject and episode.
func stepGenerations(ctx context.Context, tx pgx.Tx, issue record.Issue) (map[liveStep]uint64, error) {
	rows, err := tx.Query(ctx, `select subject, episode, generation from core_live_obligations
		where core = $1 and project = $2 and issue = $3 and kind = $4`, Name, issue.Project, issue.Key, workflow.ObligationStep)
	if err != nil {
		return nil, fmt.Errorf("read the live step obligations of %s: %w", issue.Key, err)
	}
	defer rows.Close()
	generations := map[liveStep]uint64{}
	for rows.Next() {
		var key liveStep
		var generation int64
		if err := rows.Scan(&key.subject, &key.episode, &generation); err != nil {
			return nil, fmt.Errorf("read the live step obligations of %s: %w", issue.Key, err)
		}
		generations[key] = uint64(generation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live step obligations of %s: %w", issue.Key, err)
	}
	return generations, nil
}
