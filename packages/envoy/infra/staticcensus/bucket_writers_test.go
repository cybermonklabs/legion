package staticcensus_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/staticcensus"
	"github.com/sjawhar/envoy/topology"
)

// Each bucket that the table declares has exactly these writers: the grants of the auth service that reach
// one of its keys, and the static users of a hub with one user of each kind. Dispatch's sign-in adds the
// write of the private projects to its grant. The break it catches is a grant or a static user that gains
// another program's keys, or a writer that loses its own.
func TestEachDeclaredBucketHasTheseWritersAlone(t *testing.T) {
	t.Parallel()
	const held = "Operator(held)"
	serving := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost"}
	machines := slices.Concat(serving, []string{"Dispatch", "Edge", "Host"})
	with := func(names []string, more ...string) []string { return slices.Concat(names, more) }
	want := map[string][]string{
		"KV_" + topology.DPoPProofBucket:         machines,
		"KV_" + topology.LegionAgentBucket:       with(machines, "DispatchListener"),
		"KV_legion_tasks":                        nil,
		"KV_" + topology.InterestBucket:          with(machines, "DispatchListener", held),
		"KV_" + topology.SessionBucket:           with(machines, "DispatchListener", held),
		"KV_" + topology.KnownSessionBucket:      with(machines, "DispatchListener", held),
		"KV_" + topology.PresenceBucket:          with(serving, "Edge", "kind:catchup-store"),
		"KV_envoy_transfers":                     {"kind:session-move"},
		"KV_" + topology.RoleClaimBucket:         with(machines, "DispatchListener", held),
		"KV_" + topology.CIStateBucket:           with(machines, held),
		"KV_" + topology.WebhookRedeliveryBucket: {"Dispatch"},
		"KV_" + topology.WebhookHandledBucket:    {"WebhookListener", "WebhookListenerHost"},
		"OBJ_" + topology.IntakeBodiesBucket:     {"IntakeReceiver"},
		"KV_" + topology.ListenerStateBucket:     with(serving, "Dispatch", "DispatchListener", "Host"),
		"KV_" + topology.LastSeenBucket:          with(serving, "Dispatch", "Host"),
		"KV_" + topology.PrivateProjectsBucket:   {"Dispatch"},
		"KV_" + topology.CIEvidenceBucket:        nil,
		"KV_" + topology.MergeStateBucket:        machines,
		"KV_" + topology.SessionRecordsBucket:    {"kind:catchup-store"},
		"KV_" + topology.FanoutStateBucket:       {"kind:fanout"},
		"KV_" + topology.FanoutLivenessBucket:    {"kind:fanout"},
	}
	staticListeners := []string{"static:listener", "static:listenermachineid"}
	staticMachines := with(staticListeners, "static:dispatchmachineid", "static:edge", "static:machineid")
	staticServing := with(staticListeners, "static:dispatchmachineid", "static:machineid")
	static := map[string][]string{
		"KV_" + topology.DPoPProofBucket:         staticMachines,
		"KV_" + topology.LegionAgentBucket:       staticMachines,
		"KV_" + topology.InterestBucket:          staticMachines,
		"KV_" + topology.SessionBucket:           staticMachines,
		"KV_" + topology.KnownSessionBucket:      staticMachines,
		"KV_" + topology.PresenceBucket:          with(staticListeners, "static:edge"),
		"KV_" + topology.RoleClaimBucket:         staticMachines,
		"KV_" + topology.CIStateBucket:           staticMachines,
		"KV_" + topology.WebhookRedeliveryBucket: {"static:dispatchmachineid"},
		"KV_" + topology.ListenerStateBucket:     staticServing,
		"KV_" + topology.LastSeenBucket:          staticServing,
		"KV_" + topology.MergeStateBucket:        staticMachines,
	}

	builders := natsgrant.Builders()
	dispatch := slices.IndexFunc(builders, func(b natsgrant.Builder) bool { return b.Name == "Dispatch" })
	require.NotEqual(t, -1, dispatch)
	builders[dispatch].Grant.Publish = slices.Concat(builders[dispatch].Grant.Publish, natsgrant.PrivateProjectsWrite())
	text, err := withCallout(t, hub(t)).Render(nil)
	require.NoError(t, err)
	users, err := staticcensus.ReadStaticUsers(text)
	require.NoError(t, err)

	for _, store := range topology.Declared() {
		name := store.Name()
		if store.Bucket == nil && store.Object == nil && !strings.HasPrefix(name, "KV_") {
			continue
		}
		t.Run(name, func(t *testing.T) {
			expected, known := want[name]
			require.True(t, known, "the table declares a bucket whose writers this test does not name")
			keys := "$KV." + strings.TrimPrefix(name, "KV_") + ".>"
			if store.Object != nil {
				keys = "$O." + store.Object.Bucket + ".>"
			}
			var writers []string
			for _, builder := range builders {
				if !natsgrant.PassesFamily(builder.Grant, keys) {
					writers = append(writers, builder.Name)
				}
			}
			require.ElementsMatch(t, expected, writers, "the grants that write %s", keys)
			publishers, _ := users.Judge(staticcensus.Family{Capture: keys}, keys)
			require.ElementsMatch(t, static[name], publishers, "the static users that write %s", keys)
		})
	}
}
