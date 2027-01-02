package record

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestOnlyTheTickNoticeCarriesASlotsReading(t *testing.T) {
	t.Parallel()
	oldest := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	reading := SlotsReading{InUse: 1, Cap: 2, Working: StateCount{Count: 1, Oldest: &oldest},
		BelowFirstWaiting: &BelowFirstWaiting{First: "ACME-2"}}
	reading.Line = SlotsLine(reading)

	tick, err := NewOutboxRow("ACME", ControllerNotice{Kind: TickNotice, Slots: &reading}, oldest)
	if err != nil {
		t.Fatalf("write a tick carrying a slots reading: %v", err)
	}
	back, err := DecodeOutboxPayload(tick)
	if err != nil {
		t.Fatalf("read the tick back: %v", err)
	}
	if notice, ok := back.(ControllerNotice); !ok || notice.Slots == nil || !reflect.DeepEqual(*notice.Slots, reading) {
		t.Fatalf("the tick read back as %#v, want its slots reading %#v", back, reading)
	}

	for _, refused := range []struct {
		name    string
		issue   string
		payload OutboxPayload
		reason  string
	}{
		{"a pod-wait-held wake", "ACME-2", ControllerNotice{Kind: PodWaitHeldNotice, Slots: &reading}, "carries a slots reading only when it is a tick"},
		{"an architect notice", "ACME-1", Notice{Kind: "held", Slots: &reading}, "only the controller's tick notice does"},
	} {
		if _, err := NewOutboxRow(refused.issue, refused.payload, oldest); err == nil || !strings.Contains(err.Error(), refused.reason) {
			t.Errorf("%s carrying a slots reading was written with %v, want it refused: %s", refused.name, err, refused.reason)
		}
	}
}
