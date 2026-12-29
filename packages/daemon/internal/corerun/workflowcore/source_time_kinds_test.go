package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	composed "github.com/cybermonklabs/legion/packages/daemon/internal/core/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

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

type givenEvents struct{ events []composed.WorkflowEvent }

func (g *givenEvents) Apply(_ context.Context, _, _ string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error) {
	g.events = append(g.events, e)
	return corerun.Result[composed.WorkflowEffect]{}, nil
}

func (g *givenEvents) ApplyJudged(ctx context.Context, subject, key string, e composed.WorkflowEvent,
	_ func([]composed.WorkflowEffect) bool) (corerun.Result[composed.WorkflowEffect], error) {
	return g.Apply(ctx, subject, key, e)
}
