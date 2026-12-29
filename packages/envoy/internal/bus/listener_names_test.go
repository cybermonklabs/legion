package bus_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func TestListenerDurableAndQueueKeepTheListenersNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ machineID, durable, queue string }{
		{"example-host-a", "listener-example-host-a", "envoy-listener-example-host-a"},
		{"example host", "listener-example-host", "envoy-listener-example-host"},
		{"host.example.internal", "listener-host%2Eexample%2Einternal", "envoy-listener-host%2Eexample%2Einternal"},
		{"a*b>c/d\\e\tf\rg\nh\fi", "listener-a%2Ab%3Ec%2Fd%5Ce%09f%0Dg%0Ah%0Ci", "envoy-listener-a%2Ab%3Ec%2Fd%5Ce%09f%0Dg%0Ah%0Ci"},
	} {
		if got := bus.ListenerDurable(tc.machineID); got != tc.durable {
			t.Errorf("ListenerDurable(%q) = %q, want %q", tc.machineID, got, tc.durable)
		}
		if got := bus.ListenerQueue(tc.machineID); got != tc.queue {
			t.Errorf("ListenerQueue(%q) = %q, want %q", tc.machineID, got, tc.queue)
		}
		if got, want := bus.ListenerSpelling(tc.machineID), strings.TrimPrefix(tc.durable, "listener-"); got != want {
			t.Errorf("ListenerSpelling(%q) = %q, want %q", tc.machineID, got, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCheckListenerMachineIDRefusesAnIDWhoseNamesAreNotItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, machineID, want string }{
		{"a plain id", "gke", ""},
		{"a fully qualified host name", "host.example.internal", ""},
		{"an id spelling a dot's escape", "host%2Eexample%2Einternal", "holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names"},
		{"a lone escape character", "example%", "holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names"},
		{"the CI repair reader's durable", "ci-repairs", "makes the durable name listener-ci-repairs, which the CI repair reader owns"},
		{"the CI repair reader's durable, spelled with a space", "ci repairs", "makes the durable name listener-ci-repairs, which the CI repair reader owns"},
		{"an id that starts with that name", "ci-repairs-b", ""},
		{"the longest plain id", strings.Repeat("a", 246), ""},
		{"a plain id one byte too long", strings.Repeat("a", 247), "makes the durable name listener-<id> 256 bytes long, over NATS's 255-byte limit for a consumer name"},
		{"the longest dotted id", strings.Repeat("a.", 41) + strings.Repeat("a", 82), ""},
		{"a dotted id whose escapes take it over", strings.Repeat("a.", 41) + strings.Repeat("a", 83), "makes the durable name listener-<id> 256 bytes long, over NATS's 255-byte limit for a consumer name"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := bus.CheckListenerMachineID(row.machineID)
			if row.want == "" {
				if err != nil {
					t.Fatalf("CheckListenerMachineID(%q) = %v, want nil", row.machineID, err)
				}
				return
			}
			if err == nil || err.Error() != row.want {
				t.Fatalf("CheckListenerMachineID(%q) = %v, want %q", row.machineID, err, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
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
		{"the longest dotted id", strings.Repeat("a.", 41) + strings.Repeat("a", 59), ""},
		{"a dotted id whose escapes take it over", strings.Repeat("a.", 41) + strings.Repeat("a", 60), tooLong(256)},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := bus.CheckFreshListenerMachineID(row.machineID)
			fresh := consumernames.FreshName(bus.ListenerDurable(row.machineID))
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
