package daemon

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *heldTaskRig) relaunchArchitect(machine *supervise.Machine, whileItIsDown ...func()) {
	r.t.Helper()
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		r.t.Fatalf("end the architect's process: %v", err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
	for _, step := range whileItIsDown {
		step()
	}
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	r.bootArchitect(machine, "the relaunched architect")
}
