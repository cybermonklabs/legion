package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The fixture replays a stored operator todo while a controller request is waiting
// for its merge read. Dispatch already shows todo, so attributing the echo without
// treating it as a move would leave the controller's request in place and fence out
// the later explicit fact at the same sequence.
func TestAnEchoTakesItsRoutesAskerAndMoveAsTheRoutesOwnFactDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		echoFirst bool
	}{
		{name: "the operator's own fact applies first"},
		{name: "the operator's write's echo applies first", echoFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			closedChild(t, rig, false)
			rig.fact(todoBy("controller", 2))
			controller := rig.waitsOn(waitChild, claim.RoleController)
			if got := rig.issue(waitChild); got.DispatchStatus != "todo" {
				t.Fatalf("the record shows Dispatch at %q after the controller's request, want todo", got.DispatchStatus)
			}
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				_, recorded, err := record.NewStore().RecordOwnWriteAsker(t.Context(), tx, record.OwnWriteAsker{Issue: waitChild, ReadingSeq: 2, Status: "todo",
					Requester: record.RequesterPerson, Person: "operator", Operation: "legion:set_status:" + waitChild + ":operator"})
				if err == nil && !recorded {
					t.Fatal("the operator's write was not recorded")
				}
				return err
			})
			echo := todoBy("", 3)
			echo.DaemonActor = true
			own := todoBy("operator", 3)
			if tc.echoFirst {
				rig.fact(echo)
				rig.fact(own)
			} else {
				rig.fact(own)
				rig.fact(echo)
			}
			person := rig.waitsOn(waitChild, record.RequesterPerson)
			if person.Request == controller.Request || person.Person != "" {
				t.Fatalf("the pending request after the operator's write = %q naming %q, want the operator's own request, naming nobody", person.Request, person.Person)
			}
			if want := RequestOf(own).Text; person.Request != want {
				t.Fatalf("the pending request after the operator's write = %q, want the operator's own fact's, %q", person.Request, want)
			}
			rig.answered(waitChild, waitGeneration, mnwMerge)
			rig.changeFor(waitChild, record.RequesterPerson, person.Request)
		})
	}
}
