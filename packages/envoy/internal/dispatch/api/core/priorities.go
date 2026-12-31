package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/mentions"
)

type EveryKeyIsAnIssue struct{}

func (EveryKeyIsAnIssue) Issues(keys []string) (map[string]bool, error) {
	issues := make(map[string]bool, len(keys))
	for _, key := range keys {
		issues[key] = true
	}
	return issues, nil
}

func (EveryKeyIsAnIssue) Questions() (map[string]text.Ref, error) { return nil, nil }

func (EveryKeyIsAnIssue) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }
