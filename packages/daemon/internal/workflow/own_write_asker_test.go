package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The echo of a route's own status write, once it takes the asker the route recorded before the
// write (intake's takeOwnWriteAsker), is the route's own fact as the engine reads it, whichever of
// the two applies first: its status is a move even where the record already shows Dispatch at that
// status (intake.DispatchIssue.StatusMove). The controller's request on a closed child waits for
// its merge read, so the record shows Dispatch at todo; the operator's set_status of todo at the
// child's sequence 2 records its row, and its write's event, at 3, then takes over the pending
// request as the operator's grant's own fact does, and the read starts one change carrying it. The
// negative control is an echo that took the asker without the move, the release before: at todo
// over todo it reads as an edit, the pending request stays the controller's, and the operator's
// own fact after it at the same sequence changes nothing.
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
