package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/projection"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

type selectedClaimPublication struct {
	store           *store.Store
	project         string
	dispatchProject string
	run             string
	now             func() time.Time
	records         *record.Postgres
	worker          *workflowRuntime
}

func installSelectedClaimPublication(st *store.Store, dispatchProject, projectToken string, now func() time.Time) *selectedClaimPublication {
	publication := &selectedClaimPublication{store: st, project: projectToken, dispatchProject: dispatchProject,
		now: now, records: record.NewStore()}
	st.PG().SetBeforeCommit(publication.finalize)
	return publication
}

func (p *selectedClaimPublication) finalize(ctx context.Context, tx pgx.Tx) error {
	ctx = treelock.AllowProjectRead(ctx, "publish each owning lane without deciding tree state")
	work, err := p.records.SelectedClaimWork(ctx, tx)
	if err != nil {
		return err
	}
	if !work.Dirty && work.BootRun == "" && !work.Disable && len(work.Projects) == 0 {
		return nil
	}
	work.Tokens = append(work.Tokens, p.project)
	work.Projects = append(work.Projects, p.dispatchProject)
	tokens, err := p.records.LockSelectedClaimTokens(ctx, tx, work.Tokens, work.Projects)
	if err != nil {
		return err
	}
	owners, err := p.records.LockSelectedClaimOwners(ctx, tx, tokens, work.Projects)
	if err != nil {
		return err
	}
	slices.SortFunc(owners, func(a, b record.SelectedClaimOwner) int {
		if a.Project < b.Project {
			return -1
		}
		if a.Project > b.Project {
			return 1
		}
		return 0
	})
	now := time.Now().UTC()
	if p.now != nil {
		now = p.now().UTC()
	}
	if !work.At.IsZero() {
		now = work.At
	}
	for _, owner := range owners {
		local := owner.Project == p.dispatchProject
		boot := local && work.BootRun != ""
		if local && (boot || work.Disable) {
			owner.Token, owner.Run, owner.Enabled = p.project, work.BootRun, boot
			if err := p.records.BindSelectedClaimOwner(ctx, tx, owner); err != nil {
				return err
			}
		}
		if !owner.Enabled {
			continue
		}
		if slices.Contains(work.PendingProjects, owner.Project) {
			if err := p.records.RebindPendingStateRows(ctx, tx, owner.Project, owner.Run); err != nil {
				return err
			}
		}
		if !work.Dirty && !boot {
			continue
		}
		lane := *p
		lane.project, lane.dispatchProject, lane.run = owner.Token, owner.Project, owner.Run
		shownAt := owner.VisibleAt
		if local {
			shownAt, err = p.records.AdvanceSelectedClaims(ctx, tx, owner.Project, owner.VisibleAt, now)
			if err != nil {
				return err
			}
		}
		if shownAt.IsZero() {
			return fmt.Errorf("enabled selected claim publisher %s has no visibility cutoff", owner.Project)
		}
		if err := lane.publish(ctx, tx, now, shownAt, boot, local); err != nil {
			return err
		}
	}
	return p.records.ClearSelectedClaimMarks(ctx, tx)
}

func (p *selectedClaimPublication) changedIssues(ctx context.Context, tx pgx.Tx, at time.Time) ([]string, map[string]store.ShownIssue, error) {
	keys, err := p.records.SelectedClaimIssues(ctx, tx, p.dispatchProject, p.project)
	if err != nil {
		return nil, nil, err
	}
	keys = sortedIssueKeys(keys)
	shown, err := p.store.ShownIssuesTx(ctx, tx, p.project, p.dispatchProject, keys, at)
	return keys, shown, err
}

func (p *selectedClaimPublication) everyIssue(ctx context.Context, tx pgx.Tx, at time.Time) ([]string, map[string]store.ShownIssue, error) {
	keys, err := p.records.SelectedClaimProjectIssues(ctx, tx, p.dispatchProject)
	if err != nil {
		return nil, nil, err
	}
	shown, err := p.store.EveryShownIssueTx(ctx, tx, p.project, p.dispatchProject, at)
	return sortedIssueKeys(slices.AppendSeq(keys, maps.Keys(shown))), shown, err
}

func sortedIssueKeys(keys []string) []string {
	keys = slices.DeleteFunc(keys, func(key string) bool { return !claim.IsIssueKey(key) })
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (p *selectedClaimPublication) publish(ctx context.Context, tx pgx.Tx, now, shownAt time.Time, boot, local bool) error {
	records, project := p.records, p.dispatchProject
	read := p.changedIssues
	if boot {
		read = p.everyIssue
	}
	keys, shown, err := read(ctx, tx, shownAt)
	if err != nil {
		return err
	}
	baselines, err := records.SelectedClaimBaselines(ctx, tx, project, keys)
	if err != nil {
		return err
	}
	recorded, err := records.SelectedClaimRecordedIssues(ctx, tx, project, keys)
	if err != nil {
		return err
	}
	selected, bootHidden, err := p.selected(ctx, tx, keys, shown, recorded, baselines, boot)
	if err != nil {
		return err
	}
	moved, queued := selected[:0], false
	for _, next := range selected {
		old, known := baselines[next.Issue]
		if known && old.Unrecorded == next.Unrecorded && maps.Equal(old.States, next.States) && slices.Equal(old.Trees, next.Trees) {
			continue
		}
		if boot && !known {
			old.States = bootHidden[next.Issue]
		}
		moved = append(moved, next)
		changes, err := selectedClaimChanges(old, next, known, recorded[next.Issue])
		if err != nil {
			return err
		}
		if len(changes) == 0 {
			continue
		}
		change := stateevent.Change{Project: project, Run: p.run, Issue: next.Issue, Changes: changes}
		if err := records.EnqueueStateChange(ctx, tx, change, now); err != nil {
			return err
		}
		queued = true
	}
	if len(moved) != 0 {
		if err := records.PutSelectedClaimBaselines(ctx, tx, project, moved); err != nil {
			return err
		}
	}
	var scheduled []string
	if local {
		scheduled, err = records.ScheduleSelectedClaimRefresh(ctx, tx, project, keys, shownAt)
		if err != nil {
			return err
		}
	}
	pg.OnCommit(ctx, func() {
		if p.worker != nil && queued {
			p.worker.wakeOutbox(project, record.OutboxKindStateChange)
		}
		if p.worker != nil {
			for _, root := range scheduled {
				p.worker.wakeOutbox(root, record.OutboxKindSelectedClaimRefresh)
			}
		}
	})
	return nil
}

func (p *selectedClaimPublication) selected(
	ctx context.Context,
	tx pgx.Tx,
	keys []string,
	shown map[string]store.ShownIssue,
	recorded map[string]bool,
	baselines map[string]record.SelectedClaimBaseline,
	boot bool,
) ([]record.SelectedClaimBaseline, map[string]map[claim.Role]supervise.ClaimState, error) {
	var withClaims []string
	for _, key := range keys {
		_, known := baselines[key]
		if recorded[key] && (len(shown[key].Claims) != 0 || (boot && !known && len(shown[key].Hidden) != 0)) {
			withClaims = append(withClaims, key)
		}
	}
	phases, err := p.records.PhasesOf(ctx, tx, withClaims)
	if err != nil {
		return nil, nil, err
	}
	runs, err := p.records.ProjectionEntryRuns(ctx, tx, withClaims)
	if err != nil {
		return nil, nil, err
	}
	runsByIssue := make(map[string][]record.ProjectedRun, len(withClaims))
	for _, run := range runs {
		key := run.Ref.Issue()
		runsByIssue[key] = append(runsByIssue[key], run)
	}
	selected := make([]record.SelectedClaimBaseline, len(keys))
	var bootHidden map[string]map[claim.Role]supervise.ClaimState
	for i, key := range keys {
		issue := shown[key]
		selected[i] = record.SelectedClaimBaseline{Issue: key, Trees: issue.Trees,
			States: projection.SelectedClaimStates(key, phases[key], runsByIssue[key], issue.Claims, p.project)}
		if !recorded[key] {
			selected[i].Unrecorded = slices.ContainsFunc(issue.Claims, func(c *supervise.Claim) bool {
				return !claim.IsController(c.Role, c.Issue, c.Tree)
			})
		}
		if _, known := baselines[key]; boot && !known && len(issue.Hidden) != 0 {
			prior := projection.SelectedClaimStates(key, phases[key], runsByIssue[key], issue.Hidden, p.project)
			for role := range selected[i].States {
				delete(prior, role)
			}
			if len(prior) != 0 {
				if bootHidden == nil {
					bootHidden = make(map[string]map[claim.Role]supervise.ClaimState)
				}
				bootHidden[key] = prior
			}
		}
	}
	return selected, bootHidden, nil
}

func selectedClaimChanges(old, next record.SelectedClaimBaseline, known, recorded bool) ([]stateevent.FieldChange, error) {
	roles := slices.Collect(maps.Keys(old.States))
	roles = append(roles, slices.Collect(maps.Keys(next.States))...)
	slices.Sort(roles)
	roles = slices.Compact(roles)
	var changes []stateevent.FieldChange
	if !recorded && (!known || old.Unrecorded != next.Unrecorded) {
		before, after := stateevent.Null, stateevent.Null
		unrecorded := json.RawMessage(`"unrecorded"`)
		if old.Unrecorded || !known && !next.Unrecorded {
			before = unrecorded
		}
		if next.Unrecorded {
			after = unrecorded
		}
		changes = append(changes, stateevent.FieldChange{Field: stateevent.FieldPhase, Old: before, New: after})
	}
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
		change := stateevent.FieldChange{Field: stateevent.FieldClaim, Role: role, Old: encode(old.States[role]), New: encode(next.States[role])}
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
		return w.recordStore.SetSelectedClaimTime(ctx, tx, now.UTC())
	})
}
