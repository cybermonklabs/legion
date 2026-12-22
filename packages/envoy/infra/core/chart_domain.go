package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ChartJetStreamDomainRefusal refuses nats chart values that could give the servers a JetStream
// domain, naming the path and, where it reads one, the domain. The flow-control deny names the
// domain token nats-server v2.15.4 writes for a server with no domain (_), so a server with any
// domain would write a form no deny names (natsgrant.FlowControlDenyForms). The bundled chart takes
// a domain from a merge into the jetstream block (config.jetstream.merge) and from a merge into the
// whole configuration (config.merge's jetstream), whose keys nats-server reads without regard to
// case; a patch of either (config.patch, config.jetstream.patch), a merge that is no map, and a
// template key ($tpl…) in a merge could set one too, and no value the hubs give uses them, so each
// is refused as one the rule cannot read. Values with no config pass.
func ChartJetStreamDomainRefusal(values map[string]any) error {
	config, err := chartBlock(values, "config", "config")
	if err != nil || config == nil {
		return err
	}
	jetstream, err := chartBlock(config, "jetstream", "config.jetstream")
	if err != nil {
		return err
	}
	for _, patch := range []struct {
		block map[string]any
		path  string
	}{{config, "config.patch"}, {jetstream, "config.jetstream.patch"}} {
		if value, ok := patch.block["patch"]; ok && !emptyChartValue(value) {
			return fmt.Errorf("%s patches the nats configuration, which could set a JetStream domain the flow-control deny does not name; set no patch", patch.path)
		}
	}
	jetstreamMerge, err := chartMerge(jetstream, "config.jetstream.merge")
	if err != nil {
		return err
	}
	configMerge, err := chartMerge(config, "config.merge")
	if err != nil {
		return err
	}
	type merge struct {
		block map[string]any
		path  string
	}
	merges := []merge{{jetstreamMerge, "config.jetstream.merge"}}
	for _, key := range serverKeys(configMerge, "jetstream") {
		path := "config.merge." + key
		merged, err := chartBlock(configMerge, key, path)
		if err != nil {
			return err
		}
		merges = append(merges, merge{merged, path})
	}
	for _, m := range merges {
		if keys := serverKeys(m.block, "domain"); len(keys) > 0 {
			return fmt.Errorf("%s.%s sets the JetStream domain %q, which the flow-control deny does not name: the hub's servers set no domain", m.path, keys[0], fmt.Sprint(m.block[keys[0]]))
		}
	}
	return nil
}

// chartBlock is block's key as a map of values, nil when absent, and refused as a value the rule
// cannot read when it is no map.
func chartBlock(block map[string]any, key, path string) (map[string]any, error) {
	value, ok := block[key]
	if !ok || value == nil {
		return nil, nil
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is %T, which the JetStream domain rule cannot read; give a map", path, value)
	}
	return fields, nil
}

// serverKeys are block's keys that nats-server reads as key, which it compares without regard to
// case, sorted.
func serverKeys(block map[string]any, key string) []string {
	var keys []string
	for _, k := range slices.Sorted(maps.Keys(block)) {
		if strings.EqualFold(k, key) {
			keys = append(keys, k)
		}
	}
	return keys
}

// chartMerge is block's merge (chartBlock), refused when one of its keys is a template, whose
// result the rule cannot read.
func chartMerge(block map[string]any, path string) (map[string]any, error) {
	merge, err := chartBlock(block, "merge", path)
	if err != nil {
		return nil, err
	}
	for _, key := range slices.Sorted(maps.Keys(merge)) {
		if strings.HasPrefix(key, "$tpl") {
			return nil, fmt.Errorf("%s.%s is a template, whose result the JetStream domain rule cannot read; merge plain values", path, key)
		}
	}
	return merge, nil
}

// emptyChartValue reports whether value sets nothing: absent, or an empty list or map.
func emptyChartValue(value any) bool {
	switch value := value.(type) {
	case nil:
		return true
	case []any:
		return len(value) == 0
	case map[string]any:
		return len(value) == 0
	}
	return false
}
