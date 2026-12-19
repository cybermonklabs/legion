package bus_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// CheckFreshListenerMachineID refuses what listenerwire.CheckListenerMachineID refuses for '%',
// first, and holds the fresh durable, listener-<id>~ and a fresh suffix (consumernames.FreshName),
// escapes included, to NATS's 255 bytes, naming the mode: a plain id fits up to 223 bytes. The
// length a refusal reports is a fresh name's own, for an id the fixed durable's limit refuses too.
func TestCheckFreshListenerMachineIDHoldsTheFreshDurableToNATSsLimit(t *testing.T) {
	t.Parallel()
	const escape = "holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names"
	tooLong := func(n int) string {
		return fmt.Sprintf("makes the fresh durable name listener-<id>~<22 characters> %d bytes long in the fresh naming mode (ENVOY_CONSUMER_NAMES=fresh), over NATS's 255-byte limit for a consumer name", n)
	}
	for _, row := range []struct{ name, machineID, want string }{
		{"a plain id", "gke", ""},
		{"a fully qualified host name", "host.example.internal", ""},
		{"an id spelling a dot's escape", "host%2Eexample%2Einternal", escape},
		{"the longest plain id", strings.Repeat("a", 223), ""},
		{"a plain id one byte too long", strings.Repeat("a", 224), tooLong(256)},
		{"the longest plain id the fixed durable allows", strings.Repeat("a", 246), tooLong(278)},
		{"a plain id too long for both durables", strings.Repeat("a", 247), tooLong(279)},
		{"an id too long for both durables that spells an escape", "%" + strings.Repeat("a", 246), escape},
		{"the longest dotted id", strings.Repeat("a.", 41) + strings.Repeat("a", 59), ""},
		{"a dotted id whose escapes take it over", strings.Repeat("a.", 41) + strings.Repeat("a", 60), tooLong(256)},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := bus.CheckFreshListenerMachineID(row.machineID)
			fresh := consumernames.FreshName(listenerwire.ListenerDurable(row.machineID))
			if row.want == "" {
				if err != nil || len(fresh) > 255 {
					t.Fatalf("CheckFreshListenerMachineID(%q) = %v with a fresh durable of %d bytes, want nil", row.machineID, err, len(fresh))
				}
				return
			}
			if err == nil || err.Error() != row.want {
				t.Fatalf("CheckFreshListenerMachineID(%q) = %v, want %q", row.machineID, err, row.want)
			}
			if row.want != escape && row.want != tooLong(len(fresh)) {
				t.Fatalf("CheckFreshListenerMachineID(%q) reports a length that is not its fresh durable's, %d bytes", row.machineID, len(fresh))
			}
		})
	}
}

func TestDispatchNamesKeepDispatchsExistingNames(t *testing.T) {
	t.Parallel()
	if got := bus.DispatchDeliveryDurable; got != "delivery-events" {
		t.Errorf("DispatchDeliveryDurable = %q, want %q", got, "delivery-events")
	}
	if got := bus.DispatchJobDurable; got != "delivery-jobs" {
		t.Errorf("DispatchJobDurable = %q, want %q", got, "delivery-jobs")
	}
	if got := bus.WebhookRedeliveryBucket; got != "envoy_webhook_redelivery" {
		t.Errorf("WebhookRedeliveryBucket = %q, want %q", got, "envoy_webhook_redelivery")
	}
}

// The Legion agent registry's bucket is the name the INFRA-204 architect fixed, which the listener's
// NATS grant (packages/envoy/infra/core/permissions.go) and every reader of the bucket share.
func TestLegionAgentBucketKeepsItsName(t *testing.T) {
	t.Parallel()
	if got := bus.LegionAgentBucket; got != "legion_agents" {
		t.Errorf("LegionAgentBucket = %q, want %q", got, "legion_agents")
	}
}
