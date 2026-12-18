//go:build natslive

package main

import (
	"strings"
	"testing"
)

// requireBodyNamesNone fails the test unless body, the whole answer to asked, names none of names:
// requireNamesNone for an object, which also reads its holder fields, and the text alone for any
// other answer, a list among them.
func requireBodyNamesNone(t *testing.T, asked, body string, names ...string) {
	t.Helper()
	if strings.HasPrefix(strings.TrimSpace(body), "{") {
		requireNamesNone(t, asked, body, names...)
		return
	}
	for _, name := range names {
		if strings.Contains(body, name) {
			t.Errorf("%s answers %s, which names %s", asked, body, name)
		}
	}
}
