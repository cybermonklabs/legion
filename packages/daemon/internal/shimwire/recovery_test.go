package shimwire

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestLauncherStopProofFramesRoundTrip(t *testing.T) {
	for _, want := range []Frame{
		LauncherEndChildren{ID: "request", ActivationUID: "old"},
		LauncherChildrenEnded{ID: "request", ActivationUID: "old"},
		LauncherChildrenEnded{ID: "request", ActivationUID: "old", Error: "children still running"},
	} {
		wire, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decode(wire)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("decoded %+v, want %+v", got, want)
		}
	}
}
