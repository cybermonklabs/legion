//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"
)

func ParagraphIDOf(t *testing.T, handler http.Handler, artifactID, text string) string {
	t.Helper()
	for markdown, id := range BlockIDsByText(t, handler, artifactID) {
		if strings.TrimSpace(markdown) == text {
			return id
		}
	}
	t.Fatalf("no block of %s reads %q alone", artifactID, text)
	return ""
}
