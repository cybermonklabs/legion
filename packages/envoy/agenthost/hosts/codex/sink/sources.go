package sink

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agenthost/abi"
)

type sourceRow struct {
	Session  *string   `json:"session"`
	Complete *bool     `json:"complete"`
	Sources  *[]string `json:"sources"`
}

func readSources(rollout, session string) ([]abi.Source, error) {
	data, err := os.ReadFile(strings.TrimSuffix(rollout, ".jsonl") + ".envoy-sources.ndjson")
	if errors.Is(err, os.ErrNotExist) {
		return []abi.Source{{Kind: "incomplete"}}, nil
	}
	if err != nil {
		return nil, err
	}
	lines := bytes.Split(data, []byte{'\n'})
	cutOff := len(lines[len(lines)-1]) != 0
	lines = lines[:len(lines)-1]
	if len(lines) == 0 {
		return []abi.Source{{Kind: "incomplete"}}, nil
	}
	complete := !cutOff
	var sessions, sources []string
	for _, line := range slices.Backward(lines) {
		var row sourceRow
		if json.Unmarshal(line, &row) != nil || row.Session == nil || row.Complete == nil || row.Sources == nil {
			return []abi.Source{{Kind: "incomplete"}}, nil
		}
		complete = complete && *row.Complete
		sessions = append(sessions, *row.Session)
		sources = append(sources, *row.Sources...)
	}
	var others []string
	for _, id := range append(sessions, sources...) {
		if id != session && !slices.Contains(others, id) {
			others = append(others, id)
		}
	}
	switch {
	case !complete:
		return []abi.Source{{Kind: "incomplete", Sessions: others}}, nil
	case len(others) == 0:
		return []abi.Source{{Kind: "none"}}, nil
	}
	return []abi.Source{{Kind: "sessions", Sessions: others}}, nil
}
