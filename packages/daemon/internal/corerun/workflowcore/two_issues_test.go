package workflowcore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// What a check of TestTwoIssuesMintTheSameIdAndBothDeliver found; each control names the one it
// must find.
var (
	errIDsShared      = errors.New("the two issues' tables did not each mint their effects from a counter of their own")
	errObligationLost = errors.New("an issue's obligation was not kept to its points")
	errJoinLost       = errors.New("Dispatch did not keep each issue's join of the one outage item")
	errEndNotOnce     = errors.New("the outage item did not end once")
)

// Two issues of one project each open a step obligation, the implementer's task each planner's
// report owes, on a store no migration wrote a table into, so the runner makes the project's
// outage row and each issue's table itself. Each issue's table mints from a counter of its own, so
// both open their obligation asking the points 1, 2 and 3: the same ids, apart by their issue.
// Both work points then reach the core and tell each owner once, and both outage points join the
// project's one outage item, under the outage row's ids, 1 and 2, which Dispatch keeps as two
// writes, since it keys each outage write by (project, item, effect). Both obligations then close
// and the item ends once, under the outage row's next id.
//
// The controls are the two faults the split per issue must not make. A step that numbers its
// outage effects from the issue's counter gives both joins one id, 7, so Dispatch keeps the first
// join and refuses the second as a key reused. A table of issues keyed by the project alone (a
// unique key on (core, project)) holds the first issue's row and refuses the second's, so the
// second issue's obligation never opens.
func TestTwoIssuesMintTheSameIdAndBothDeliver(t *testing.T) {
	t.Parallel()
	t.Run("the runner", func(t *testing.T) {
		t.Parallel()
		r, report := planned(t)
		if err := twoIssuesDeliver(r, report, r.runner); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("control: the step numbers the outage effects from the issue's counter", func(t *testing.T) {
		t.Parallel()
		r, report := planned(t)
		runner := func() *workflowRunner {
			c := workflowcore.ComposedWith(r.adapter(), outageFromTheIssuesCounter)
			return corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](r.facts, c, c).WithClock(r.clock)
		}
		err := twoIssuesDeliver(r, report, runner)
		if !errors.Is(err, errJoinLost) {
			t.Fatalf("the check of the changed step answered %v; want the error %q", err, errJoinLost)
		}
		t.Logf("the check caught the changed step: %v", err)
	})
	t.Run("control: the issues' tables are keyed by the project alone", func(t *testing.T) {
		t.Parallel()
		r, report := planned(t)
		if _, err := r.pool.Exec(t.Context(), `create unique index core_issue_tables_project_alone on core_issue_tables (core, project)`); err != nil {
			t.Fatal(err)
		}
		err := twoIssuesDeliver(r, report, r.runner)
		if !errors.Is(err, errObligationLost) {
			t.Fatalf("the check of the tables keyed by the project answered %v; want the error %q", err, errObligationLost)
		}
		t.Logf("the check caught the tables keyed by the project: %v", err)
	})
}

// twoIssuesDeliver is the check of TestTwoIssuesMintTheSameIdAndBothDeliver: the rig's issue and
// secondIssue each apply their planner's report, report being the rig's, then the points of both
// obligations are delivered as the outbox's lanes run them (rig.outboxPoints) and the joins and the
// end carried to a Dispatch that keeps each outage write once by its key (outageDispatch). runner
// builds each runner the check applies and sweeps by, afresh as a daemon builds it.
func twoIssuesDeliver(r *rig, report workflow.Report, runner func() *workflowRunner) error {
	r.t.Helper()
	ctx := r.t.Context()
	second := r.secondPlanned(report)
	issues := []string{issueKey, secondIssue}
	ids := map[string]composed.ID{}
	for _, opening := range []workflow.Report{report, second} {
		issue := issues[len(ids)]
		result, err := runner().Apply(ctx, issue, opening.Key, workflowcore.Event(issue, workflow.NewReport(0, opening)))
		if err != nil {
			return fmt.Errorf("%w: the planner's report of %s: %w", errObligationLost, issue, err)
		}
		var asked []core.EffectID
		var owe core.EffectID
		for _, f := range result.Effects {
			switch {
			case f.Part == composed.PartTable && f.Table.Kind == composed.AskPoint:
				asked = append(asked, f.Table.ID)
			case f.Part == composed.PartWorkflow && f.Workflow.Kind == workflow.EffectOweTask:
				owe = f.Workflow.ID
			}
		}
		if owe == 0 {
			r.t.Fatalf("the planner's report of %s owed no task: %+v", issue, result.Effects)
		}
		if !slices.Equal(asked, []core.EffectID{1, 2, 3}) {
			return fmt.Errorf("%w: the open of %s's obligation asked its points as the effects %v; want 1, 2 and 3, its own table's first ids",
				errIDsShared, issue, asked)
		}
		ids[issue] = composed.ID{Kind: workflow.ObligationStep, Subject: issue + "/default/2/implementer/1", Episode: int64(owe)}
	}
	if projects, tables := r.count(`select count(*) from core_obligation_tables where core = $1 and project = $2`, workflowcore.Name, rigProject),
		r.count(`select count(*) from core_issue_tables where core = $1 and project = $2`, workflowcore.Name, rigProject); projects != 1 || tables != 2 {
		return fmt.Errorf("%w: the store holds %d outage rows and %d issue tables of %s; want one and one per issue", errIDsShared, projects, tables, rigProject)
	}
	if row := r.outageRow(); !row.equal(composed.OutageRow{}) {
		return fmt.Errorf("%w: the outage row the runner made is %+v; want the empty row a new project starts at", errIDsShared, row)
	}
	for _, issue := range issues {
		if table := r.tableOf(issue); table.LastEffect != 3 || len(table.Entries) != 1 || table.Entries[0].ID != ids[issue] {
			return fmt.Errorf("%w: %s's table holds %+v; want its one obligation %+v and its counter at 3", errIDsShared, issue, table, ids[issue])
		}
		if queued := collect[struct{ ID core.EffectID }](r, `select (payload->>'id')::bigint from outbox where kind = 'core_point' and issue = $1 order by 1`,
			issue); !slices.Equal(queued, []struct{ ID core.EffectID }{{1}, {2}, {3}}) {
			return fmt.Errorf("%w: %s's queued points are the effects %v; want 1, 2 and 3", errIDsShared, issue, queued)
		}
	}

	work := core.Time(r.count(`select max((payload->>'due')::bigint) from outbox where kind = 'core_point' and project = $1 and payload->>'point' = $2`,
		rigProject, string(composed.PointWork)))
	r.clock.Set(wall(work + limits.Runner))
	if n, err := r.outboxPoints(runner(), rigProject, wall(work+limits.Runner)); n != 2 || err != nil {
		return fmt.Errorf("%w: the sweep r after the work points applied %d points, %v; want both issues' work points", errObligationLost, n, err)
	}
	for _, issue := range issues {
		id := ids[issue]
		spent := r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, issue,
			pointKey(rigProject, id, composed.PointWork))
		told := r.count(`select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3
			and payload @> jsonb_build_object('obligation', jsonb_build_object('kind', $4::text, 'subject', $5::text, 'episode', $6::bigint))`,
			issue, string(record.OutboxKindNotice), string(record.CoreObligationOwnerNotice), id.Kind, id.Subject, id.Episode)
		if spent != 1 || told != 1 {
			return fmt.Errorf("%w: %s's work point spent its key %d times and told its owner %d times; want its obligation's work point to reach the core once",
				errObligationLost, issue, spent, told)
		}
	}

	outage := core.Time(r.count(`select max((payload->>'due')::bigint) from outbox where kind = 'core_point' and project = $1 and payload->>'point' = $2`,
		rigProject, string(composed.PointOutage)))
	at := outage + limits.Runner
	r.clock.Set(wall(at))
	if n, err := r.outboxPoints(runner(), rigProject, wall(at)); n != 4 || err != nil {
		return fmt.Errorf("%w: the sweep r after the outage points applied %d points, %v; want both issues' alert and outage points", errObligationLost, n, err)
	}
	d := newOutageDispatch()
	if refused := d.carry(r); len(refused) != 0 || len(d.joins) != 2 || d.joins[0].Subject != ids[issueKey].Subject || d.joins[1].Subject != ids[secondIssue].Subject ||
		d.joins[0].Item != d.joins[1].Item {
		return fmt.Errorf("%w: Dispatch keeps the joins %+v and refused %v; want one join of each issue's obligation to one item", errJoinLost, d.joins, refused)
	}
	if row := r.outageRow(); !row.equal(composed.OutageRow{Item: 1, LastItem: 1, Members: []composed.ID{ids[issueKey], ids[secondIssue]}, LastEffect: 2}) {
		return fmt.Errorf("%w: the outage row is %+v; want item 1 holding both obligations, its counter at 2", errJoinLost, row)
	}

	for i, issue := range issues {
		r.clock.Set(wall(at + core.Time(i+1)*limits.Runner))
		owe := core.EffectID(ids[issue].Episode)
		result, err := runner().Apply(ctx, issue, workflowcore.DeliveredKey(owe), workflowcore.Event(issue, workflow.NewDelivered(0, owe)))
		if err != nil {
			return fmt.Errorf("%w: the delivery of %s's owed task: %w", errObligationLost, issue, err)
		}
		var ends []composed.TableEffect
		for _, f := range result.Effects {
			if f.Part == composed.PartTable && f.Table.Kind == composed.OutageEnd {
				ends = append(ends, f.Table)
			}
		}
		if want := []composed.TableEffect{{ID: 3, Kind: composed.OutageEnd, Item: 1}}; i == 0 && len(ends) != 0 || i == 1 && !slices.Equal(ends, want) {
			return fmt.Errorf("%w: the close of %s's obligation, close %d of 2, ended %+v; want the item ended by the last close alone, as %+v",
				errEndNotOnce, issue, i+1, ends, want)
		}
	}
	if refused := d.carry(r); len(refused) != 0 || len(d.joins) != 2 || len(d.ends) != 1 || d.ends[0] != (outageEnd{Project: rigProject, Item: 1, Effect: 3}) {
		return fmt.Errorf("%w: Dispatch keeps the joins %+v and the ends %+v and refused %v; want the two joins and one end of item 1", errEndNotOnce,
			d.joins, d.ends, refused)
	}
	if row := r.outageRow(); !row.equal(composed.OutageRow{LastItem: 1, LastEffect: 3}) {
		return fmt.Errorf("%w: the outage row is %+v; want no item open and its counter at 3", errEndNotOnce, row)
	}
	return nil
}

// outageFromTheIssuesCounter is the production composed step but for the ids of the outage
// effects: each outage_join and outage_end takes the next id of the issue's counter, as each took
// the project table's before the split, and the outage row's counter stays where it was.
func outageFromTheIssuesCounter(s composed.WorkflowState, e composed.WorkflowEvent) (composed.WorkflowState, []composed.WorkflowEffect) {
	next, effects := workflowcore.StepWorkflow(s, e)
	next.Table.Outage.LastEffect = s.Table.Outage.LastEffect
	for i, f := range effects {
		if f.Part == composed.PartTable && (f.Table.Kind == composed.OutageJoin || f.Table.Kind == composed.OutageEnd) {
			next.Table.LastEffect++
			effects[i].Table.ID = next.Table.LastEffect
		}
	}
	return next, effects
}

// outageEnd is one end of an outage item that Dispatch keeps.
type outageEnd struct {
	Project      string
	Item, Effect int64
}

// outageDispatch is Dispatch's outage route (dispatch.OutageWriter) as a test sees it: each write
// is kept once by its key (dispatch.OutageKey: the project, the item and the effect); the same
// write again is a replay, which keeps nothing more, and another write under a key it holds is
// refused, as Dispatch answers 422 KEY_REUSED. carried is each core_outage row it took.
type outageDispatch struct {
	kept    map[string]any
	joins   []dispatch.OutageJoin
	ends    []outageEnd
	carried map[int64]bool
}

var _ dispatch.OutageWriter = (*outageDispatch)(nil)

func newOutageDispatch() *outageDispatch {
	return &outageDispatch{kept: map[string]any{}, carried: map[int64]bool{}}
}

// keep answers whether write is new under key, and refuses another write under it.
func (d *outageDispatch) keep(key string, write any) (bool, error) {
	if was, ok := d.kept[key]; ok {
		if was != write {
			return false, fmt.Errorf("422 KEY_REUSED: %s holds %+v, not %+v", key, was, write)
		}
		return false, nil
	}
	d.kept[key] = write
	return true, nil
}

func (d *outageDispatch) OutageJoin(_ context.Context, join dispatch.OutageJoin) (string, error) {
	added, err := d.keep(dispatch.OutageKey(join.Project, join.Item, join.Effect), join)
	if added {
		d.joins = append(d.joins, join)
	}
	return "OUTAGE-1", err
}

func (d *outageDispatch) OutageEnd(_ context.Context, project string, item, effect int64) error {
	end := outageEnd{Project: project, Item: item, Effect: effect}
	added, err := d.keep(dispatch.OutageKey(project, item, effect), end)
	if added {
		d.ends = append(d.ends, end)
	}
	return err
}

// carry hands d each core_outage row of the rig's project it has not taken, in the order the
// outbox queued them, as the outbox's executor writes one (internal/daemon's outbox.coreOutage),
// and answers each write d refused.
func (d *outageDispatch) carry(r *rig) []error {
	r.t.Helper()
	var refused []error
	for _, row := range collect[struct {
		ID      int64
		Payload []byte
	}](r, `select id, payload from outbox where kind = $1 and payload->>'project' = $2 order by id`, string(record.OutboxKindCoreOutage), rigProject) {
		if d.carried[row.ID] {
			continue
		}
		d.carried[row.ID] = true
		var outage record.CoreOutage
		if err := json.Unmarshal(row.Payload, &outage); err != nil {
			r.t.Fatal(err)
		}
		var err error
		if outage.Action == "end" {
			err = d.OutageEnd(r.t.Context(), outage.Project, outage.Item, outage.Effect)
		} else {
			_, err = d.OutageJoin(r.t.Context(), dispatch.OutageJoin{Project: outage.Project, Item: outage.Item, Effect: outage.Effect,
				Kind: outage.Obligation.Kind, Subject: outage.Obligation.Subject, Episode: outage.Obligation.Episode, LastError: outage.LastError})
		}
		if err != nil {
			refused = append(refused, err)
		}
	}
	return refused
}
