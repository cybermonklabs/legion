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
