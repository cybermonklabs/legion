package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type EveryKeyIsAnIssue struct{}

func (EveryKeyIsAnIssue) Issues(keys []string) (map[string]bool, error) {
	issues := make(map[string]bool, len(keys))
	for _, key := range keys {
		issues[key] = true
	}
	return issues, nil
}

func (EveryKeyIsAnIssue) Questions() (mentions.Questions, error) { return mentions.Questions{}, nil }

func (EveryKeyIsAnIssue) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }
