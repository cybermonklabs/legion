package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnUnstartedLaunchWithASessionIsRetiredInDispatch(t *testing.T) {
	t.Parallel()
	const session, generation = "ses-implementer", 3
	p := newImportedBehindRelaunch(t, custodyTestIssue, session, generation, func(c *supervise.Claim) {
		c.State = supervise.StateQueued
	})
	if err := p.importWorkflow(); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the launcher did not accept the resumed start")
	p.rt.OnResume = func(context.Context) error {
		return errors.Join(runtime.ErrTaskPreparation, refused)
	}
	if err := p.deliver(); !errors.Is(err, refused) {
		t.Fatalf("the resumed start returned %v, want %v", err, refused)
	}
	bound := p.launched()
	if err := p.st.ClearUnstartedTaskProcess(p.ctx, bound, bound.ProcessGeneration); err != nil {
		t.Fatal(err)
	}
	unstarted := p.launched()
	if unstarted.Session != session || unstarted.ProcessGeneration != 0 || unstarted.ProcessLocator != nil ||
		unstarted.PreparedPod != nil || unstarted.EndedAt != nil {
		t.Fatalf("the refused resume left launch %+v, want its session and no process", unstarted)
	}
	client := p.importer.dispatch.(importingLaunchDispatch)
	w := &workflowRuntime{pool: p.st.Pool(), bootStore: p.st, dispatch: client}
	retired, err := w.endUnstartedTaskLaunch(p.ctx, unstarted)
	if err != nil {
		t.Fatal(err)
	}
	if !retired {
		t.Fatal("the daemon did not report the launch Dispatch retired")
	}
	if retires := client.ends[endSent{number: unstarted.Launch}]; retires != 1 {
		t.Fatalf("the daemon asked Dispatch to retire the launch %d times, want once", retires)
	}
	for _, held := range client.snapshot.Attempts[0].Launches {
		if held.Number == unstarted.Launch && (!held.Retired || held.EndResult != "" || held.EndedAt != nil || held.ScopeEndedAt != nil) {
			t.Fatalf("Dispatch holds the launch as %+v, want it retired with no end", held)
		}
	}
	if ended := p.launched(); ended.EndedAt == nil || ended.ScopeEnd != nil || ended.ExecutionEndedAt != nil {
		t.Fatalf("the daemon holds the launch as %+v, want it ended with no no-start and no process end", ended)
	}
}
