package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type selectedClaimPublication struct {
	store   *store.Store
	project string
	run     string
	worker  *workflowRuntime
}

func (p *selectedClaimPublication) now() time.Time {
	if p.worker.now != nil {
		return p.worker.now().UTC()
	}
	return time.Now().UTC()
}

func (p *selectedClaimPublication) finalize(ctx context.Context, tx pgx.Tx) error {
	keys, err := p.worker.recordStore.SelectedClaimIssues(ctx, tx, p.worker.dispatchProject)
	if err != nil || len(keys) == 0 {
		return err
	}
	if err := p.order(ctx, tx); err != nil {
		return err
	}
	keys, err = p.worker.recordStore.SelectedClaimIssues(ctx, tx, p.worker.dispatchProject)
	if err != nil {
		return err
	}
	return p.refresh(ctx, tx, keys, p.now(), false)
}

func (p *selectedClaimPublication) allIssues(ctx context.Context, tx pgx.Tx, now time.Time) ([]string, error) {
	issues, err := p.worker.records.Issues(ctx, tx)
	if err != nil {
		return nil, err
	}
	keys, err := p.worker.recordStore.SelectedClaimBaselineIssues(ctx, tx, p.worker.dispatchProject)
	if err != nil {
		return nil, err
	}
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	claims, err := p.store.ShownClaimsTx(ctx, tx, p.project, p.worker.dispatchProject, now)
	if err != nil {
		return nil, err
	}
	for _, c := range claims {
		if statesIssueClaim(c) {
			keys = append(keys, c.Issue)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

func statesIssueClaim(c supervise.Claim) bool {
	return claim.IsIssueKey(c.Issue) && claim.IsRole(c.Role) && !claim.IsController(c.Role, c.Issue, c.Tree)
}

func (p *selectedClaimPublication) order(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `insert into state_publication as counter (project) values ($1)
		on conflict (project) do update set last_seq = counter.last_seq`, p.worker.dispatchProject); err != nil {
		return fmt.Errorf("order selected claim publication of %s: %w", p.worker.dispatchProject, err)
	}
	return nil
}

func (p *selectedClaimPublication) refresh(ctx context.Context, tx pgx.Tx, keys []string, now time.Time, seed bool) error {
	slices.Sort(keys)
	keys = slices.Compact(keys)
	olds := make(map[string]map[claim.Role]supervise.ClaimState, len(keys))
	for _, key := range keys {
		if !claim.IsIssueKey(key) || !claim.KeyOfProject(p.worker.dispatchProject, key) {
			continue
		}
		old, err := p.worker.recordStore.SelectedClaimBaseline(ctx, tx, p.worker.dispatchProject, key)
		if err != nil {
			return err
		}
		olds[key] = old
	}
	phases, err := p.worker.records.PhasesOf(ctx, tx, keys)
	if err != nil {
		return err
	}
	runs, err := p.worker.records.ProjectionEntryRuns(ctx, tx, keys)
	if err != nil {
		return err
	}
	runsByIssue := make(map[string][]record.ProjectedRun, len(keys))
	for _, run := range runs {
		key := run.Ref.Issue()
		runsByIssue[key] = append(runsByIssue[key], run)
	}
	queued := false
	for _, key := range keys {
		old, known := olds[key]
		if !known {
			continue
		}
		claims, trees, err := p.store.ShownIssueClaimsTx(ctx, tx, p.project, p.worker.dispatchProject, key, now)
		if err != nil {
			return err
		}
		next := projection.SelectedClaimStates(key, phases[key], runsByIssue[key], claims, p.project)
		if err := p.worker.recordStore.PutSelectedClaimBaseline(ctx, tx, p.worker.dispatchProject, key, next, trees); err != nil {
			return err
		}
		if seed {
			continue
		}
		changes, err := selectedClaimChanges(old, next)
		if err != nil {
			return err
		}
		if len(changes) != 0 {
			change := stateevent.Change{Project: p.worker.dispatchProject, Run: p.run, Issue: key, Changes: changes}
			if err := p.worker.recordStore.EnqueueStateChange(ctx, tx, change, now); err != nil {
				return err
			}
			queued = true
		}
	}
	if err := p.worker.recordStore.ClearSelectedClaimMarks(ctx, tx); err != nil {
		return err
	}
	if err := p.worker.recordStore.ScheduleSelectedClaimRefresh(ctx, tx, p.worker.dispatchProject, keys, now); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() {
		if queued {
			p.worker.wakeOutbox(p.worker.dispatchProject, record.OutboxKindStateChange)
		}
		for _, key := range keys {
			p.worker.wakeOutbox(key, record.OutboxKindSelectedClaimRefresh)
		}
	})
	return nil
}

func selectedClaimChanges(old, next map[claim.Role]supervise.ClaimState) ([]stateevent.FieldChange, error) {
	roles := slices.Collect(maps.Keys(old))
	roles = append(roles, slices.Collect(maps.Keys(next))...)
	slices.Sort(roles)
	roles = slices.Compact(roles)
	var changes []stateevent.FieldChange
	encode := func(state supervise.ClaimState) json.RawMessage {
		if state == "" {
			return stateevent.Null
		}
		raw, _ := json.Marshal(string(state))
		return raw
	}
	for _, role := range roles {
		if !claim.IsRole(role) {
			continue
		}
		change := stateevent.FieldChange{Field: stateevent.FieldClaim, Role: role, Old: encode(old[role]), New: encode(next[role])}
		served, err := api.StateChangesAt([]stateevent.FieldChange{change}, api.DaemonAPIVersion())
		if err != nil {
			return nil, err
		}
		if len(served) != 0 {
			changes = append(changes, change)
		}
	}
	return changes, nil
}

func (w *workflowRuntime) refreshSelectedClaimStates(ctx context.Context, root string, now time.Time) error {
	if w.selectedClaims == nil {
		return fmt.Errorf("selected claim publication is not configured")
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := w.recordStore.MarkSelectedClaimTree(ctx, tx, root); err != nil {
			return err
		}
		pg.BeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := w.selectedClaims.order(ctx, tx); err != nil {
				return err
			}
			keys, err := w.recordStore.SelectedClaimIssues(ctx, tx, w.dispatchProject)
			if err != nil {
				return err
			}
			return w.selectedClaims.refresh(ctx, tx, keys, now.UTC(), false)
		})
		return nil
	})
}
