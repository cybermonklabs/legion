package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheResumeOfAnAnsweredRootIsSentBeforeAnUnconfirmedTaskOfALowerEntry(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	machine := r.machine()
	held := machine.Claim().Pending
	if held == nil || held.Generation != 1 || held.Entry != 1 || !held.Prompted || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the architect's first task = %#v, want entry 1 of generation 1, sent and unconfirmed", held)
	}
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		t.Fatalf("end the architect's process: %v", err)
	}
	r.waitMachine()

	root := r.issue()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{Ask: mainPathAsk, Since: record.EventMark{Seq: r.nextSeq()}}
	r.put(root)
	r.recordClaim()
	r.apply("ask-answered", intake.DispatchAskClosed{Key: r.key, Ask: mainPathAsk, Kind: record.AskQuestion, State: "answered",
		Actor: alice, Mark: record.EventMark{Seq: r.nextSeq()}})
	if got := r.issue(); got.Phase != phase.Admitted || got.Awaiting != nil || got.Generation != 1 {
		t.Fatalf("the answered root = %+v, want it admitted again in generation 1 on the resume's handout", got)
	}
	r.runStarts()
	sent := len(r.prompts())
	r.bringUp()

	resume := fmt.Sprintf("A person answered your ask %s on %s", mainPathAsk, r.key)
	prompts := r.prompts()[sent:]
	if len(prompts) == 0 {
		t.Fatalf("the relaunched architect was sent nothing; it holds %#v", r.machine().Claim().Pending)
	}
	if first := prompts[0]; !strings.Contains(first.Message, resume) || first.DeliveryID == held.ID {
		t.Fatalf("the relaunched architect's first prompt is %s: %q, want the resume's task naming %q", first.DeliveryID, first.Message, resume)
	}
	if pending := r.machine().Claim().Pending; pending == nil || pending.Entry != 2 {
		t.Fatalf("the architect holds %#v, want the resume's task of entry 2", pending)
	}
}
