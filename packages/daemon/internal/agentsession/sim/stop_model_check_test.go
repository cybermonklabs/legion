package sim

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

//go:embed testdata/n7-prefix.itf.json
var n7Prefix []byte

func TestReadStopStateFromRealTrace(t *testing.T) {
	trace, err := modelreplay.ReadITF(bytes.NewReader(n7Prefix))
	if err != nil {
		t.Fatal(err)
	}
	if len(trace.States) != 4 {
		t.Fatalf("got %d states, want the four-state Quint trace", len(trace.States))
	}
	for i, action := range []string{"init", "acquire", "clientSend", "gwCommit"} {
		if trace.States[i].Action != action {
			t.Fatalf("state %d action %q, want %q", i, trace.States[i].Action, action)
		}
	}
	state, err := readModel(trace.States[3].Vars)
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
	if got.StopPending == nil || *got.StopPending || got.StopCount == nil || *got.StopCount != 0 || got.StopCut == nil || *got.StopCut != 0 || !reflect.DeepEqual(got.WaitingInputs, []string{"u2"}) {
		t.Fatalf("stop state after gwCommit: %s; want stopPending=false, stopCount=0, stopCut=0, waitingInputs=[u2]", raw)
	}
	delete(trace.States[3].Vars, protocolVar+"stopPending")
	if _, err := readModel(trace.States[3].Vars); err == nil || !strings.Contains(err.Error(), protocolVar+"stopPending") {
		t.Fatalf("missing stopPending: got %v; want an error naming the missing variable", err)
	}
}
