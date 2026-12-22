package api

import (
	"bytes"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A caller that states a contract below the gone-review-give-ups entry and at or above
// intakeGiveUpsContract is served `intakeGiveUps.newest` without the record given up `gone`, whose
// reason its reader refuses the whole body for, and with every other record as it stands; a caller
// at the entry's own number is served the record.
//
// Control: take the entry's value strip away, and the caller below is served the `gone` record.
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
