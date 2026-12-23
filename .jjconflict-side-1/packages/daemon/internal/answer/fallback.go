package answer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"gopkg.in/yaml.v3"
)

// FallbackChains holds the asking agent's configured fallback chains and raw merged modelRoles
// record as separate ordered lists. modelRoles is the record omp config list --json prints; each
// entry keeps its JSON value unchanged, null included. The answer's own settings carry both lists
// so Oh My Pi normalizes roles and expands default chains itself (Settings.getModelRoles and
// getRetryFallbackChains at the pin). ParseFallbackChains is its only builder; the zero value
// carries neither. Entries are private so callers cannot change validated settings.
type FallbackChains struct {
	entries []fallbackChainEntry
	roles   []modelRoleAssignment
}

// fallbackChainEntry is one configured chain, with its key and selectors kept verbatim.
type fallbackChainEntry struct {
	key       string
	selectors []string
}

// modelRoleAssignment is one raw role entry, stored as an ordered YAML value without normalization,
// each string in it a double-quoted scalar (quoted).
type modelRoleAssignment struct {
	role  string
	value *yaml.Node
}

// ParseFallbackChains reads the asking agent's configured retry.fallbackChains and raw merged
// modelRoles record, as omp config list --json prints them from one settings snapshot. Each input
// must be one complete JSON object. Both keep their key order, and each chain keeps its selector
// order. Every role entry keeps its JSON value unchanged: a string, array, null or any other value.
// The answer's Oh My Pi normalizes it (Settings.getModelRoles and modelRoleValueFromUnknown in
// config/settings.ts at the pin): it keeps a string, joins an all-string array with commas and
// drops any other value. A dropped value still replaces the same project-layer key below the
// answer's overlay. Oh My Pi expands default chains itself (getRetryFallbackChains in
// session/retry-fallback-chains.ts at the pin); callers need not expand them first.
//
// Each chain must be an array of strings, never null or containing null. No role entry is refused
// for its value's type. Empty objects and empty chains are valid. Duplicate keys, including escaped
// duplicates and those inside a role's object value, malformed or trailing JSON, and non-object
// inputs are refused without partial results. Equally resolved keys stay distinct, and their order
// decides which chain Oh My Pi uses.
// The result retains no input bytes.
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
		key := token.(string) // The decoder requires an object key to be a string.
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
		if _, err := decoder.Token(); err != nil { // The array's closing bracket.
			return FallbackChains{}, fmt.Errorf("answer: finish fallback chain %q: %w", key, err)
		}
		parsed.entries = append(parsed.entries, entry)
	}
	if _, err := decoder.Token(); err != nil { // The object's closing brace.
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
		role := token.(string) // The decoder requires an object key to be a string.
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
	if _, err := decoder.Token(); err != nil { // The object's closing brace.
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

// readRoleValue translates one JSON value to YAML without resolving strings or reordering object
// keys. Reading JSON as YAML instead would change literal Unicode line breaks inside JSON strings.
// Each string, an object's keys among them, is a double-quoted scalar (quoted).
// A key given twice inside an object value is refused, as at the top level.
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
				key := token.(string) // The decoder requires an object key to be a string.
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
		if _, err := decoder.Token(); err != nil { // The object's or array's closer.
			return nil, err
		}
	}
	return node, nil
}

// quoted is a string the request supplies as a YAML double-quoted scalar, in which yaml.v3 escapes
// every line break (\n, \r, U+0085, U+2028 and U+2029) and every tab. Oh My Pi's YAML reader
// (Bun.YAML.parse, config/settings.ts at the pin) reads those escapes back exactly. yaml.v3 writes a
// U+2028 or U+2029 of a plain or single-quoted scalar raw and indents the text after it, and that
// reader keeps the indentation as part of the string.
func quoted(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Style: yaml.DoubleQuotedStyle, Tag: "!!str", Value: value}
}
