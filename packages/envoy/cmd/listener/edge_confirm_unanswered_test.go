//go:build natslive && testhooks

package main

import (
	"strings"
	"testing"
)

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
