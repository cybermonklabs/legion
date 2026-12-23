package workflowcore_test

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// TestRunnerStoresAPointsDueAsItsSourceTime: a point event is the runner's own input, and the time
// its source saw it is the time the point fell due. The lane's run r after the work point applies the
// point's event at its runner time, and the stored row of the point's key holds that runner time
// in at and the point's due time in source_at.
func TestRunnerStoresAPointsDueAsItsSourceTime(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	runner := r.daemon()
	id, _ := openedBy(r, runner, report)
	work := r.holding(id).point(t, composed.PointWork)
	applied := work.Due + limits.Runner
	r.clock.Set(wall(applied))
	if n, err := runner.Sweep(t.Context()); n != 1 || err != nil {
		t.Fatalf("the sweep r after the work point delivered %d, %v; want the work point", n, err)
	}
	row := storedEventRow(r, work.key())
	if got := row["at"]; got != json.Number(strconv.FormatInt(int64(applied), 10)) {
		t.Fatalf("the stored row of %s holds %v; want its runner time %d in at", work.key(), row, applied)
	}
	if got := row["source_at"]; got != json.Number(strconv.FormatInt(int64(work.Due), 10)) {
		t.Fatalf("the stored row of %s holds %v; want the point's due time %d in source_at", work.key(), row, work.Due)
	}
}

// TestCompletionGivesItsReceiptAsTheReportsSourceTime: the completion handler gives the runner the
// core's report of the completion with the moment the route received it as the report's own time,
// its source time; a completion built with no receipt time carries 0.
func TestCompletionGivesItsReceiptAsTheReportsSourceTime(t *testing.T) {
	t.Parallel()
	received := time.UnixMilli(1811840460123).UTC()
	for _, c := range []struct {
		name     string
		received time.Time
		want     core.Time
	}{
		{"received", received, core.Time(received.UnixMilli())},
		{"no receipt time", time.Time{}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner := &givenEvents{}
			fact := intake.HandoffComplete{Issue: issueKey, Role: claim.RoleImplementer, Claim: "tok-implementer", Received: c.received}
			if _, err := workflowcore.Completion(runner, "handoff:"+issueKey).Apply(t.Context(), nil, fact); err != nil {
				t.Fatal(err)
			}
			if len(runner.events) != 1 || runner.events[0].Part != composed.PartWorkflow {
				t.Fatalf("the handler applied %+v; want the one report of the completion", runner.events)
			}
			if got := runner.events[0].Workflow.At; got != c.want {
				t.Fatalf("the report of a completion received at %v carries the time %d; want %d", c.received, got, c.want)
			}
		})
	}
}

// givenEvents is a completion runner that keeps each event it is given and applies none.
type givenEvents struct{ events []composed.WorkflowEvent }

func (g *givenEvents) Apply(_ context.Context, _, _ string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error) {
	g.events = append(g.events, e)
	return corerun.Result[composed.WorkflowEffect]{}, nil
}

func (g *givenEvents) ApplyJudged(ctx context.Context, subject, key string, e composed.WorkflowEvent,
	_ func([]composed.WorkflowEffect) bool) (corerun.Result[composed.WorkflowEffect], error) {
	return g.Apply(ctx, subject, key, e)
}
