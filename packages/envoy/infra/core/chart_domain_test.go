package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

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

func chartConfig(values map[string]any) map[string]any {
	return values["config"].(map[string]any)
}

// The flow-control deny names the domain token nats-server writes for no domain, so the chart's
// values may set no JetStream domain where the bundled chart takes one: a merge into the jetstream
// block or into the whole configuration that names a domain is refused, whatever the case of the
// keys nats-server reads there, since it reads each key of its configuration without regard to case
// (server/opts.go, processConfigFileLine and parseJetStream); and a patch, or a merge the rule
// cannot read, either of which could set one, is refused too. So is a template key anywhere in the
// values, map or list, since the chart (2.15.1, templates/_helpers.tpl and _tplYaml.tpl) runs each
// one-key $tplYaml or $tplYamlSpread map there as a template over its whole context before it
// reads config, and a template's result can spread onto its parent, the root included. Each
// refusal is a core.ChartDomainError whose Path is the path of the value it refuses, its keys as
// the values spell them and a list's entries by index. Ordinary values pass.
func TestTheChartValuesRefuseAJetStreamDomain(t *testing.T) {
	t.Parallel()
	require.NoError(t, core.ChartJetStreamDomainRefusal(ordinaryChartValues()), "ordinary values")
	require.NoError(t, core.ChartJetStreamDomainRefusal(map[string]any{"fullnameOverride": "envoy-nats"}), "values with no config")
	for _, row := range []struct {
		name string
		edit func(values, config map[string]any)
		path string
	}{
		{"jetstream-merge-domain", func(_, config map[string]any) {
			config["jetstream"].(map[string]any)["merge"] = map[string]any{"domain": "hub"}
		}, "config.jetstream.merge.domain"},
		{"config-merge-jetstream-domain", func(_, config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "jetstream": map[string]any{"domain": "hub"}}
		}, "config.merge.jetstream.domain"},
		{"whole-config-domain-merge", func(_, config map[string]any) {
			config["merge"] = map[string]any{"jetstream": map[string]any{"enabled": true, "domain": "edge", "max_file_store": "9Gi"}}
		}, "config.merge.jetstream.domain"},
		{"jetstream-merge-mixed-case-domain", func(_, config map[string]any) {
			config["jetstream"].(map[string]any)["merge"] = map[string]any{"Domain": "hub"}
		}, "config.jetstream.merge.Domain"},
		{"config-merge-mixed-case-jetstream", func(_, config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "JetStream": map[string]any{"DOMAIN": "hub"}}
		}, "config.merge.JetStream.DOMAIN"},
		{"jetstream-patch", func(_, config map[string]any) {
			config["jetstream"].(map[string]any)["patch"] = []any{map[string]any{"op": "add", "path": "/domain", "value": "hub"}}
		}, "config.jetstream.patch"},
		{"config-patch", func(_, config map[string]any) {
			config["patch"] = []any{map[string]any{"op": "add", "path": "/jetstream/domain", "value": "hub"}}
		}, "config.patch"},
		{"opaque-jetstream-merge", func(_, config map[string]any) {
			config["jetstream"].(map[string]any)["merge"] = "$tplYamlSpread: {{ .Values.extra }}"
		}, "config.jetstream.merge"},
		{"opaque-template-key", func(_, config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "$tplYamlSpread": "{{ .Values.extra }}"}
		}, "config.merge.$tplYamlSpread"},
		{"opaque-merged-jetstream", func(_, config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "jetstream": "{ domain: hub }"}
		}, "config.merge.jetstream"},
		{"merged-jetstream-template", func(_, config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "jetstream": map[string]any{"$tplYaml": "domain: hub"}}
		}, "config.merge.jetstream.$tplYaml"},
		{"jetstream-merge-nested-template", func(_, config map[string]any) {
			config["jetstream"].(map[string]any)["merge"] = map[string]any{"x": map[string]any{"$tplYamlSpread": "domain: hub"}}
		}, "config.jetstream.merge.x.$tplYamlSpread"},
		{"jetstream-template-spreads-merge", func(_, config map[string]any) {
			config["jetstream"].(map[string]any)["x"] = map[string]any{"$tplYamlSpread": "merge: {domain: hub}"}
		}, "config.jetstream.x.$tplYamlSpread"},
		{"config-merge-template-spreads-jetstream", func(_, config map[string]any) {
			config["merge"] = map[string]any{"$include": "auth.conf", "x": map[string]any{"$tplYamlSpread": "jetstream: {domain: hub}"}}
		}, "config.merge.x.$tplYamlSpread"},
		{"top-level-template-spreads-config", func(values, _ map[string]any) {
			values["extra"] = map[string]any{"$tplYamlSpread": "config: {jetstream: {enabled: true, merge: {domain: hub}}}"}
		}, "extra.$tplYamlSpread"},
		{"listed-template", func(values, _ map[string]any) {
			values["extraResources"] = []any{map[string]any{"kind": "ConfigMap"}, map[string]any{"$tplYaml": "{{ $_ := set .Values.config.jetstream \"merge\" (dict \"domain\" \"hub\") }}{}"}}
		}, "extraResources[1].$tplYaml"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			values := ordinaryChartValues()
			row.edit(values, chartConfig(values))
			var refusal *core.ChartDomainError
			require.ErrorAs(t, core.ChartJetStreamDomainRefusal(values), &refusal)
			require.Equal(t, row.path, refusal.Path)
		})
	}
}

// The caller can name the text of a template that it vouches for. That text alone passes, and only as a
// $tplYaml: another text in the same place, the same text spread onto its parent, and a second template
// beside it are each refused.
func TestTheChartValuesTakeOnlyTheTemplateThatIsTrusted(t *testing.T) {
	t.Parallel()
	const trusted = `{{ .Values.config | toJson }}`
	values := func(annotation any) map[string]any {
		values := ordinaryChartValues()
		values["podTemplate"] = map[string]any{"merge": map[string]any{"metadata": map[string]any{"annotations": map[string]any{"example": annotation}}}}
		return values
	}
	require.NoError(t, core.ChartJetStreamDomainRefusal(values(map[string]any{"$tplYaml": trusted}), trusted))
	for _, row := range []struct {
		name, path string
		values     map[string]any
		trusted    []string
	}{
		{"nothing is trusted", "podTemplate.merge.metadata.annotations.example.$tplYaml", values(map[string]any{"$tplYaml": trusted}), nil},
		{"another text", "podTemplate.merge.metadata.annotations.example.$tplYaml", values(map[string]any{"$tplYaml": trusted + " "}), []string{trusted}},
		{"spread", "podTemplate.merge.metadata.annotations.example.$tplYamlSpread", values(map[string]any{"$tplYamlSpread": trusted}), []string{trusted}},
		{"another template beside it", "podTemplate.merge.metadata.annotations.example[1].$tplYaml", values([]any{map[string]any{"$tplYaml": trusted}, map[string]any{"$tplYaml": "{{ 1 }}"}}), []string{trusted}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var refusal *core.ChartDomainError
			require.ErrorAs(t, core.ChartJetStreamDomainRefusal(row.values, row.trusted...), &refusal)
			require.Equal(t, row.path, refusal.Path)
		})
	}
}
