package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ChartJetStreamDomainRefusal refuses nats chart values that could give the servers a JetStream
// domain, as a *ChartDomainError naming the refused value's path, and any domain it reads. The
// flow-control deny names the domain token nats-server v2.15.4 writes with no domain (_), so a
// server with a domain writes a form no deny names (natsgrant.FlowControlDenyForms). The bundled
// chart takes a domain from a merge into the jetstream block (config.jetstream.merge) and from a
// merge into the whole configuration (config.merge's jetstream), whose keys nats-server reads
// without regard to case; a patch of either (config.patch, config.jetstream.patch), a merge that is
// no map, and a template key ($tpl…) anywhere in the values (chartTemplateKey) could set one too,
// so each is refused as one the rule cannot read. A $tplYaml whose text is one of trusted passes: the
// caller vouches that this text sets no value of the chart. Values with no config and no template key
// pass.
func ChartJetStreamDomainRefusal(values map[string]any, trusted ...string) error {
	if err := chartTemplateKey(values, "", trusted); err != nil {
		return err
	}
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
			return chartDomainErrorf(patch.path, "%s patches the nats configuration, which could set a JetStream domain the flow-control deny does not name; set no patch", patch.path)
		}
	}
	jetstreamMerge, err := chartBlock(jetstream, "merge", "config.jetstream.merge")
	if err != nil {
		return err
	}
	configMerge, err := chartBlock(config, "merge", "config.merge")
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
			return chartDomainErrorf(m.path+"."+keys[0], "%s.%s sets the JetStream domain %q, which the flow-control deny does not name: the hub's servers set no domain", m.path, keys[0], fmt.Sprint(m.block[keys[0]]))
		}
	}
	return nil
}

func chartBlock(block map[string]any, key, path string) (map[string]any, error) {
	value, ok := block[key]
	if !ok || value == nil {
		return nil, nil
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return nil, chartDomainErrorf(path, "%s is %T, which the JetStream domain rule cannot read; give a map", path, value)
	}
	return fields, nil
}

func serverKeys(block map[string]any, key string) []string {
	var keys []string
	for _, k := range slices.Sorted(maps.Keys(block)) {
		if strings.EqualFold(k, key) {
			keys = append(keys, k)
		}
	}
	return keys
}

func chartTemplateKey(value any, path string, trusted []string) error {
	switch value := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			at := key
			if path != "" {
				at = path + "." + key
			}
			if text, ok := value[key].(string); ok && key == "$tplYaml" && slices.Contains(trusted, text) {
				continue
			}
			if strings.HasPrefix(key, "$tpl") {
				return chartDomainErrorf(at, "%s is a template, whose result the JetStream domain rule cannot read; give plain values", at)
			}
			if err := chartTemplateKey(value[key], at, trusted); err != nil {
				return err
			}
		}
	case []any:
		for i, entry := range value {
			if err := chartTemplateKey(entry, fmt.Sprintf("%s[%d]", path, i), trusted); err != nil {
				return err
			}
		}
	}
	return nil
}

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

// ChartDomainError is a refusal of ChartJetStreamDomainRefusal: Path is the refused value's path in
// the chart's values, each key as the values spell it and a list's entry as [i]. It is no
// InputError, since the component builds those values itself: a refusal is a fault of its build,
// not of an input a user sets.
type ChartDomainError struct {
	Path string
	Err  error
}

func (e *ChartDomainError) Error() string { return e.Err.Error() }
func (e *ChartDomainError) Unwrap() error { return e.Err }

func chartDomainErrorf(path, format string, args ...any) error {
	return &ChartDomainError{Path: path, Err: fmt.Errorf(format, args...)}
}
