package bus

import (
	"testing"
	"time"
)

func TestARelayBeginsAtItsConsumersOwnPosition(t *testing.T) {
	t.Parallel()
	created := time.Now()
	before, at := created.Add(-time.Hour), created.Add(-time.Second)
	held := SessionPosition{StreamID: "s", Created: before, Start: 3, Stream: 9, Consumer: 4, Floor: 7, FloorConsumer: 3, At: at}
	for _, row := range []struct {
		name  string
		start SessionConsumerStart
		want  SessionPosition
	}{
		{"a consumer that is kept", SessionConsumerStart{StreamID: "s", CreatedAt: before, StartSeq: 8, AckFloor: 7, Position: held}, held},
		{"a consumer that is made again at the old one's floor", SessionConsumerStart{StreamID: "s", CreatedAt: created, Created: true, StartSeq: 8, AckFloor: 7, Position: held},
			SessionPosition{StreamID: "s", Created: created, Start: 3, Floor: 7, At: at}},
		{"a consumer with none before it", SessionConsumerStart{StreamID: "s", CreatedAt: created, Created: true, StartSeq: 8, AckFloor: 7},
			SessionPosition{StreamID: "s", Created: created, Start: 8, Floor: 7}},
	} {
		if got := row.start.ExpiryPosition(); got != row.want {
			t.Errorf("%s: the relay begins at %+v, want %+v", row.name, got, row.want)
		}
	}
}

func TestALookMovesOnlyAPositionAfterTheSameDelivery(t *testing.T) {
	t.Parallel()
	held := SessionPosition{StreamID: "s", Stream: 9, Consumer: 4, Floor: 7, FloorConsumer: 3}
	for _, row := range []struct {
		name string
		look SessionLook
		want uint64
	}{
		{"none", SessionLook{}, 9},
		{"after the same delivery", SessionLook{Stream: 15, Consumer: 4}, 15},
		{"after the same delivery, and less far", SessionLook{Stream: 8, Consumer: 4}, 9},
		{"before the last delivery", SessionLook{Stream: 15, Consumer: 3}, 9},
		{"after a later delivery", SessionLook{Stream: 15, Consumer: 5}, 9},
	} {
		want := held
		want.Stream = row.want
		if got := held.After(row.look); got != want {
			t.Errorf("%s: the position after the look is %+v, want %+v", row.name, got, want)
		}
	}
}
