package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

// ordinaryChartValues is the nats chart's config values in the shape the clustered hub gives them:
// JetStream on, its file store, monitoring, and its merge, which holds only the include of the
// auth.conf core renders.
func ordinaryChartValues() map[string]any {
	return map[string]any{
		"fullnameOverride": "envoy-nats",
		"config": map[string]any{
			"cluster": map[string]any{"enabled": true, "replicas": 3, "noAdvertise": true},
			"jetstream": map[string]any{
				"enabled":     true,
				"fileStore":   map[string]any{"pvc": map[string]any{"size": "10Gi"}, "maxSize": "9Gi"},
				"memoryStore": map[string]any{"enabled": false},
			},
			"monitor": map[string]any{"enabled": true, "port": 8222},
			"merge":   map[string]any{"$include": "auth.conf"},
		},
	}
}

// chartConfig is values' config, which each row edits.
func chartConfig(values map[string]any) map[string]any {
	return values["config"].(map[string]any)
}

// The flow-control deny names the domain token nats-server writes for no domain, so the chart's
// values may set no JetStream domain where the bundled chart takes one: a merge into the jetstream
// block or into the whole configuration that names a domain is refused naming its path and the
// domain, whatever the case of the keys nats-server reads there, since it reads each key of its
// configuration without regard to case (server/opts.go, processConfigFileLine and parseJetStream);
// and a patch, or a merge the rule cannot read, either of which could set one, is refused too.
// Ordinary values pass.
func TestTheChartValuesRefuseAJetStreamDomain(t *testing.T) {
	t.Parallel()
	require.NoError(t, core.ChartJetStreamDomainRefusal(ordinaryChartValues()), "ordinary values")
	require.NoError(t, core.ChartJetStreamDomainRefusal(map[string]any{"fullnameOverride": "envoy-nats"}), "values with no config")
	for _, row := range []struct {
		name  string
		edit  func(config map[string]any)
		names []string
	}{
		{"jetstream-merge-domain", func(config map[string]any) {
			config["jetstream"].(map[string]any)["merge"] = map[string]any{"domain": "hub"}
		}, []string{"config.jetstream.merge.domain", `"hub"`}},
		{"config-merge-jetstream-domain", func(config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "jetstream": map[string]any{"domain": "hub"}}
		}, []string{"config.merge.jetstream.domain", `"hub"`}},
		{"whole-config-domain-merge", func(config map[string]any) {
			config["merge"] = map[string]any{"jetstream": map[string]any{"enabled": true, "domain": "edge", "max_file_store": "9Gi"}}
		}, []string{"config.merge.jetstream.domain", `"edge"`}},
		{"jetstream-merge-mixed-case-domain", func(config map[string]any) {
			config["jetstream"].(map[string]any)["merge"] = map[string]any{"Domain": "hub"}
		}, []string{"config.jetstream.merge.Domain", `"hub"`}},
		{"config-merge-mixed-case-jetstream", func(config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "JetStream": map[string]any{"DOMAIN": "hub"}}
		}, []string{"config.merge.JetStream.DOMAIN", `"hub"`}},
		{"jetstream-patch", func(config map[string]any) {
			config["jetstream"].(map[string]any)["patch"] = []any{map[string]any{"op": "add", "path": "/domain", "value": "hub"}}
		}, []string{"config.jetstream.patch"}},
		{"config-patch", func(config map[string]any) {
			config["patch"] = []any{map[string]any{"op": "add", "path": "/jetstream/domain", "value": "hub"}}
		}, []string{"config.patch"}},
		{"opaque-jetstream-merge", func(config map[string]any) {
			config["jetstream"].(map[string]any)["merge"] = "$tplYamlSpread: {{ .Values.extra }}"
		}, []string{"config.jetstream.merge"}},
		{"opaque-template-key", func(config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "$tplYamlSpread": "{{ .Values.extra }}"}
		}, []string{"config.merge.$tplYamlSpread"}},
		{"opaque-merged-jetstream", func(config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "jetstream": "{ domain: hub }"}
		}, []string{"config.merge.jetstream"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			values := ordinaryChartValues()
			row.edit(chartConfig(values))
			err := core.ChartJetStreamDomainRefusal(values)
			require.Error(t, err)
			for _, name := range row.names {
				require.ErrorContains(t, err, name)
			}
		})
	}
}
