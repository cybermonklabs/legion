package launcher

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestEndActorChildrenFencesStartsAndAcknowledgesOnlyAfterCensus(t *testing.T) {
	var gate actorStopGate
	attempts := 0
	stop := func(context.Context) error {
		attempts++
		if attempts == 1 {
			return errors.New("descendant still running")
		}
		return nil
	}
	command := shimwire.LauncherEndChildren{ID: "request", ActivationUID: "old"}
	if bad := gate.end(t.Context(), "different", command, stop); bad.Error == "" || attempts != 0 {
		t.Fatalf("stale command reached stop: %+v", bad)
	}
	if bad := gate.end(t.Context(), "old", command, stop); bad.Error == "" {
		t.Fatal("acknowledged while there was an old writer")
	}
	if release, ok := gate.start("old"); ok {
		release()
		t.Fatal("old activation started a child after a partial stop")
	}
	if got := gate.end(t.Context(), "old", command, stop); got.ID != command.ID || got.ActivationUID != "old" || got.Error != "" {
		t.Fatalf("unexpected stop acknowledgement: %+v", got)
	}
	if release, ok := gate.start("new"); !ok {
		t.Fatal("newly authenticated activation could not start")
	} else {
		release()
	}
}
