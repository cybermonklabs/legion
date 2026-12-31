//go:build natslive

package realhub_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// The real apply, given two owners through ENVOY_MARK_OWNERS, makes fan-out's 24 readers and each
// owner's mail reader under the topology login whose grant and protected list are built from the same
// two owners, leaves ENVOY_NOTIFICATIONS' configuration as it was, and changes nothing on a second
// apply (same-owners). Under a login built from no owner the apply is refused at the first owner's
// create (login-without-owners).
func TestFanoutReadersOnARealHub(t *testing.T) {
	bin := binaries{server: bazelBinary(t, "nats-server", *serverPath), infra: bazelBinary(t, "envoy-infra", *infraPath), callout: bazelBinary(t, "calloutd", *calloutPath)}
	owners := []string{"alpha", "beta"}
	for _, row := range []struct {
		name  string
		login []string
	}{
		{"same-owners", owners},
		{"login-without-owners", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant, err := natsgrant.TopologyForOwners(row.login)
			require.NoError(t, err)
			protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{"fixture-listener"}, row.login)
			require.NoError(t, err)
			h := newHubWithTopologyGrant(t, bin, protected.Deny(grant, natsgrant.TopologyOwner()), false)
			admin := h.open(t, user("admin"))
			admin.api(t, "$JS.API.STREAM.CREATE."+bus.Stream, nats.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: nats.FileStorage, Replicas: 3, MaxMsgs: 10000, Metadata: map[string]string{"fixture": "unchanged"}}, nil)
			streamConfig := func() json.RawMessage {
				var info struct {
					Config json.RawMessage `json:"config"`
				}
				admin.api(t, "$JS.API.STREAM.INFO."+bus.Stream, nil, &info)
				return info.Config
			}
			before := streamConfig()
			args := []string{"topology", "apply", "--servers", strings.Join(h.urls, ","), "--seed-file", h.seeds["topology"], "--placement-wait", "30s"}
			env := append(cleanEnvironment(), "ENVOY_MARK_OWNERS="+strings.Join(owners, ","))
			got := runCommand(t, bin.infra, args, env, nil)
			if row.login == nil {
				require.Equal(t, 1, got.exit, got.stderr)
				require.Contains(t, got.stderr, "marks-alpha")
				require.Contains(t, strings.ToLower(got.stderr), "permission")
			} else {
				require.Equal(t, 0, got.exit, got.stderr)
				for slice := range 8 {
					for _, reader := range []struct{ stream, prefix string }{{"KV_envoy_fanout", "fanout-rows-"}, {bus.Stream, "fanout-log-"}, {bus.Stream, "fanout-oldlog-"}} {
						var info nats.ConsumerInfo
						admin.api(t, "$JS.API.CONSUMER.INFO."+reader.stream+"."+reader.prefix+strconv.Itoa(slice), nil, &info)
						require.Equal(t, reader.prefix+strconv.Itoa(slice), info.Name)
					}
				}
				for _, owner := range owners {
					var info nats.ConsumerInfo
					admin.api(t, "$JS.API.CONSUMER.INFO.KV_envoy_fanout.marks-"+owner, nil, &info)
					require.Equal(t, []string{"$KV.envoy_fanout.mail." + owner + ".*"}, info.Config.FilterSubjects)
				}
				got = runCommand(t, bin.infra, args, env, nil)
				require.Equal(t, 0, got.exit, got.stderr)
				require.Empty(t, got.stdout)
			}
			require.Equal(t, before, streamConfig())
		})
	}
}
