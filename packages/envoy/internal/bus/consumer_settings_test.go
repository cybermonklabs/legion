package bus

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/topology"
)

// A durable's declaration converts to its settings inside the bus as a leader's answer does: the
// declared catchup-retirements durable is pulled, takes an explicit acknowledgement, delivers from
// the first request its one filter holds, one at a time, with a 30-second acknowledgement wait and
// unlimited redelivery.
func TestADeclaredDurableConvertsToItsSettingsInsideTheBus(t *testing.T) {
	t.Parallel()
	got := DeclaredConsumerSettings(topology.CatchupRetirementsFixedSettings())
	want := ConsumerSettings{AckWait: 30 * time.Second, MaxAckPending: 1, MaxDeliver: -1, Pull: true, AckExplicit: true, DeliverAll: true,
		FilterSubjects: []string{topology.CatchupRetirementsSubjects}}
	if !got.Equal(want) {
		t.Errorf("the declared catchup-retirements durable converts to %+v, want %+v", got, want)
	}
}
