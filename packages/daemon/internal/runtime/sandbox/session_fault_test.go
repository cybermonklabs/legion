package sandbox

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func TestTheStartResultCarriesItsSessionVerdictOverTheWire(t *testing.T) {
	t.Parallel()
	for _, sent := range []shimwire.LauncherStartResult{
		{ID: "start-4", Error: "no such session", Session: shimwire.SessionGone},
		{ID: "start-4", Error: "the store did not answer", Session: shimwire.SessionStoreUnreachable},
		{ID: "start-4", OK: true, RunningGeneration: 4},
	} {
		encoded, err := sent.MarshalJSON()
		if err != nil {
			t.Fatalf("encode %+v: %v", sent, err)
		}
		decoded, err := shimwire.Decode(encoded)
		if err != nil {
			t.Fatalf("decode %s: %v", encoded, err)
		}
		got, ok := decoded.(shimwire.LauncherStartResult)
		if !ok {
			t.Fatalf("decoded %T, want a LauncherStartResult", decoded)
		}
		if got != sent {
			t.Fatalf("decoded %+v, want %+v", got, sent)
		}
	}
}
