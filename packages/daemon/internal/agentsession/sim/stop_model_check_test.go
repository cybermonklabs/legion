package sim

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The stop fields of the model's state, read from the witness of a committed input: a session
// nobody has asked to stop, holding one input no turn has taken.
func TestReadStopStateFromRealTrace(t *testing.T) {
	_, after := launchWitness(t, "gwCommit")
	state, err := readModel(after.Vars)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		StopPending   *bool
		StopCount     *int64
		StopCut       *int64
		WaitingInputs []string
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	u, ok := pick(after.NondetPicks, "u")
	if !ok {
		t.Fatal("gwCommit picked no u")
	}
	if got.StopPending == nil || *got.StopPending || got.StopCount == nil || *got.StopCount != 0 ||
		got.StopCut == nil || *got.StopCut != 0 || !reflect.DeepEqual(got.WaitingInputs, []string{str(u)}) {
		t.Fatalf("after the commit of %q: %s; want stopPending=false, stopCount=0, stopCut=0, waitingInputs=[%s]", str(u), raw, str(u))
	}
	delete(after.Vars, protocolVar+"stopPending")
	if _, err := readModel(after.Vars); err == nil || !strings.Contains(err.Error(), protocolVar+"stopPending") {
		t.Fatalf("without stopPending: got %v; want an error naming it", err)
	}
}
