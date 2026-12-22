package codesurvival

import "regexp"

// The two patterns are Dispatch's own delivery attribution's, so the keys the job stores are the
// keys Dispatch attributes a pull request by.
var (
	issueKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\b`)
	// The colon must be followed by a space or a tab, so a line that starts with a dispatch://
	// reference is no trailer.
	dispatchTrailer = regexp.MustCompile(`(?im)^[ \t]*dispatch:[ \t]+(.*)$`)
)

// IssueKeys is the keys the title names and then the body, each once, in the order first seen.
// It is empty, not nil, for no key.
func IssueKeys(title, body string) []string {
	keys := newKeySet()
	keys.add(issueKey.FindAllString(title, -1))
	keys.add(issueKey.FindAllString(body, -1))
	return keys.list
}

// TrailerKeys is the keys the body's `Dispatch:` trailer lines name, each once, in the order first
// seen. It is empty, not nil, for no key.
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
