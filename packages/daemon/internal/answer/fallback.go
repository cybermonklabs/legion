package answer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"gopkg.in/yaml.v3"
)

type FallbackChains struct {
	entries []fallbackChainEntry
	roles   []modelRoleAssignment
}

type fallbackChainEntry struct {
	key       string
	selectors []string
}

type modelRoleAssignment struct {
	role  string
	value *yaml.Node
}

func ParseFallbackChains(chains, modelRoles []byte) (FallbackChains, error) {
	decoder := json.NewDecoder(bytes.NewReader(chains))
	token, err := decoder.Token()
	if err != nil {
		return FallbackChains{}, fmt.Errorf("answer: read fallback chains: %w", err)
	}
	if token != json.Delim('{') {
		return FallbackChains{}, fmt.Errorf("answer: fallback chains must be a JSON object")
	}
	var parsed FallbackChains
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return FallbackChains{}, fmt.Errorf("answer: read a fallback chain key: %w", err)
		}
		key := token.(string)
		if seen[key] {
			return FallbackChains{}, fmt.Errorf("answer: duplicate fallback chain key %q", key)
		}
		seen[key] = true
		entry := fallbackChainEntry{key: key}
		token, err = decoder.Token()
		if err != nil {
			return FallbackChains{}, fmt.Errorf("answer: read fallback chain %q: %w", key, err)
		}
		if token != json.Delim('[') {
			return FallbackChains{}, fmt.Errorf("answer: fallback chain %q must be an array of strings", key)
		}
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return FallbackChains{}, fmt.Errorf("answer: read a selector of fallback chain %q: %w", key, err)
			}
			selector, ok := token.(string)
			if !ok {
				return FallbackChains{}, fmt.Errorf("answer: fallback chain %q must contain only strings", key)
			}
			entry.selectors = append(entry.selectors, selector)
		}
		if _, err := decoder.Token(); err != nil {
			return FallbackChains{}, fmt.Errorf("answer: finish fallback chain %q: %w", key, err)
		}
		parsed.entries = append(parsed.entries, entry)
	}
	if _, err := decoder.Token(); err != nil {
		return FallbackChains{}, fmt.Errorf("answer: finish fallback chains: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err != nil {
			return FallbackChains{}, fmt.Errorf("answer: read after fallback chains: %w", err)
		}
		return FallbackChains{}, fmt.Errorf("answer: trailing JSON after fallback chains")
	}
	decoder = json.NewDecoder(bytes.NewReader(modelRoles))
	decoder.UseNumber()
	token, err = decoder.Token()
	if err != nil {
		return FallbackChains{}, fmt.Errorf("answer: read model roles: %w", err)
	}
	if token != json.Delim('{') {
		return FallbackChains{}, fmt.Errorf("answer: model roles must be a JSON object")
	}
	clear(seen)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return FallbackChains{}, fmt.Errorf("answer: read a model role key: %w", err)
		}
		role := token.(string)
		if seen[role] {
			return FallbackChains{}, fmt.Errorf("answer: duplicate model role key %q", role)
		}
		seen[role] = true
		value, err := readRoleValue(decoder)
		if err != nil {
			return FallbackChains{}, fmt.Errorf("answer: read model role %q: %w", role, err)
		}
		parsed.roles = append(parsed.roles, modelRoleAssignment{role: role, value: value})
	}
	if _, err := decoder.Token(); err != nil {
		return FallbackChains{}, fmt.Errorf("answer: finish model roles: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err != nil {
			return FallbackChains{}, fmt.Errorf("answer: read after model roles: %w", err)
		}
		return FallbackChains{}, fmt.Errorf("answer: trailing JSON after model roles")
	}
	return parsed, nil
}

func readRoleValue(decoder *json.Decoder) (*yaml.Node, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	node := &yaml.Node{Kind: yaml.ScalarNode}
	switch value := token.(type) {
	case nil:
		node.Tag, node.Value = "!!null", "null"
	case string:
		node.Tag, node.Value, node.Style = "!!str", value, yaml.DoubleQuotedStyle
	case bool:
		node.Tag, node.Value = "!!bool", strconv.FormatBool(value)
	case json.Number:
		node.Tag, node.Value = "!!float", string(value)
	case json.Delim:
		node.Kind, node.Tag = yaml.SequenceNode, "!!seq"
		if value == '{' {
			node.Kind, node.Tag = yaml.MappingNode, "!!map"
		}
		seen := make(map[string]bool)
		for decoder.More() {
			if node.Kind == yaml.MappingNode {
				token, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key := token.(string)
				if seen[key] {
					return nil, fmt.Errorf("duplicate key %q", key)
				}
				seen[key] = true
				node.Content = append(node.Content, quoted(key))
			}
			child, err := readRoleValue(decoder)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, child)
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
	}
	return node, nil
}

func quoted(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Style: yaml.DoubleQuotedStyle, Tag: "!!str", Value: value}
}
