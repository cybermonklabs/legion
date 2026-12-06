package answer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// FallbackChains holds the asking agent's fallback chains in JSON key order, with each chain's
// selectors in their original order. ParseFallbackChains is its only builder; the zero value
// carries no request chains. Entries are private so callers cannot change validated chains.
type FallbackChains struct {
	entries []fallbackChainEntry
}

type fallbackChainEntry struct {
	key       string
	selectors []string
}

// ParseFallbackChains reads one complete JSON object in Oh My Pi's retry.fallbackChains form.
// Each value must be an array of strings, never null or containing null. Empty objects and arrays
// are valid. Duplicate keys, malformed or trailing JSON, and any other shape are refused. Keys
// are kept verbatim: different keys that Oh My Pi resolves to the same model are allowed, and
// their order decides which equally matching chain it uses. The result retains no raw bytes.
func ParseFallbackChains(raw []byte) (FallbackChains, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return FallbackChains{}, fmt.Errorf("answer: read fallback chains: %w", err)
	}
	if token != json.Delim('{') {
		return FallbackChains{}, fmt.Errorf("answer: fallback chains must be a JSON object")
	}
	var chains FallbackChains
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
		token, err = decoder.Token()
		if err != nil {
			return FallbackChains{}, fmt.Errorf("answer: read fallback chain %q: %w", key, err)
		}
		if token != json.Delim('[') {
			return FallbackChains{}, fmt.Errorf("answer: fallback chain %q must be an array of strings", key)
		}
		entry := fallbackChainEntry{key: key}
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
		chains.entries = append(chains.entries, entry)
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
	return chains, nil
}
