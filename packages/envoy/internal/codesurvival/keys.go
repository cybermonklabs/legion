package codesurvival

import (
	"regexp"

	"github.com/cybermonklabs/legion/internal/contracts/keyshape"
)

var (
	issueKey        = regexp.MustCompile(`\b` + keyshape.IssueKeyShape + `\b`)
	dispatchTrailer = regexp.MustCompile(`(?im)^[ \t]*dispatch:[ \t]+(.*)$`)
)

func IssueKeys(title, body string) []string {
	keys := newKeySet()
	keys.add(issueKey.FindAllString(title, -1))
	keys.add(issueKey.FindAllString(body, -1))
	return keys.list
}

func TrailerKeys(body string) []string {
	keys := newKeySet()
	for _, trailer := range dispatchTrailer.FindAllStringSubmatch(body, -1) {
		keys.add(issueKey.FindAllString(trailer[1], -1))
	}
	return keys.list
}

type keySet struct {
	list []string
	seen map[string]struct{}
}

func newKeySet() *keySet { return &keySet{list: []string{}, seen: map[string]struct{}{}} }

func (s *keySet) add(keys []string) {
	for _, key := range keys {
		if _, held := s.seen[key]; !held {
			s.seen[key] = struct{}{}
			s.list = append(s.list, key)
		}
	}
}
