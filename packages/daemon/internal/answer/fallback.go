package answer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// FallbackChains holds the asking agent's fallback chains in JSON key order, with each chain's
// selectors in their original order, and the agent's assignment of each model role a chain key
// names. ParseFallbackChains is its only builder; the zero value carries no request chains and no
// role assignments. Entries are private so callers cannot change validated chains.
type FallbackChains struct {
	entries []fallbackChainEntry
}

// fallbackChainEntry is one chain: its key, verbatim, its selectors, and assignment, the asking
// agent's assignment of the model role the key names. assignment is "" where the key is a model
// selector or a provider wildcard (it holds a "/"), where it is judge, whose assignment is the
// engine's own (settings), and where the agent's modelRoles assign the role nothing.
type fallbackChainEntry struct {
	key        string
	selectors  []string
	assignment string
}

// ParseFallbackChains reads chains, one complete JSON object in Oh My Pi's retry.fallbackChains
// form, and keeps from modelRoles, the asking agent's resolved modelRoles (each role's name to its
// assignment as Oh My Pi writes it, such as "anthropic/claude-sonnet-5-5:high" or a comma-separated
// list), the assignment of each model role a chain key names. Oh My Pi reads a key with no "/" as a
// model role, which it resolves through modelRoles, and matches a model to a role's chain only
// through the role's assignment (isRetryFallbackModelKey, getRetryFallbackPrimarySelector and
// resolveRetryFallbackChainKey in session/retry-fallback-chains.ts at the pin), so a role-keyed
// chain reaches the answer only with the agent's assignment of that role. The result keeps no
// other role's assignment, and none for judge, whose assignment is the engine's own (settings). A
// role key modelRoles does not assign is kept without one: Oh My Pi applies the default chain with
// no assignment, as its last match for any model, and leaves another role's chain unused, as it
// does in the agent's own run. An empty or whitespace-only assignment of a kept role is refused.
//
// Each value of chains must be an array of strings, never null or containing null. Empty objects
// and arrays are valid. Duplicate keys, malformed or trailing JSON, and any other shape are
// refused. Keys are kept verbatim: different keys that Oh My Pi resolves to the same model are
// allowed, and their order decides which equally matching chain it uses. The result retains no
// raw bytes and no reference to modelRoles.
func ParseFallbackChains(chains []byte, modelRoles map[string]string) (FallbackChains, error) {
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
		if assignment, ok := modelRoles[key]; ok && key != "judge" && !strings.Contains(key, "/") {
			if strings.TrimSpace(assignment) == "" {
				return FallbackChains{}, fmt.Errorf("answer: model role %q, a fallback chain's key, has an empty assignment", key)
			}
			entry.assignment = assignment
		}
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
	return parsed, nil
}
