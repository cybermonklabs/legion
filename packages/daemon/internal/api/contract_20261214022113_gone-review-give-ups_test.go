package api

import (
	"bytes"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestACallerBelowTheGoneEntryIsServedNoGoneGiveUp(t *testing.T) {
	t.Parallel()
	logs := &bytes.Buffer{}
	state := stateCarryingEveryDeclaredValue(t)
	handler := shapedServer(t, state, nil, logs, false)
	at := giveUpReasonsServed(t, stateStating(t, handler, "192.0.2.1:41000", entryNumber(goneReviewGiveUpsContract)))
	if !slices.Contains(slices.Collect(maps.Values(at)), string(record.GiveUpGone)) {
		t.Fatalf("a caller at the entry is served the open give-ups %v, want the gone record among them; this proves nothing", at)
	}
	want := maps.Clone(at)
	maps.DeleteFunc(want, func(_, reason string) bool { return reason == string(record.GiveUpGone) })
	for _, contract := range []int{intakeGiveUpsContract, entryNumber(goneReviewGiveUpsContract) - 1} {
		if below := giveUpReasonsServed(t, stateStating(t, handler, "192.0.2.1:41000", contract)); !reflect.DeepEqual(below, want) {
			t.Errorf("a caller at %d is served the open give-ups %v, want %v: the gone record goes and every other stays", contract, below, want)
		}
	}
}
