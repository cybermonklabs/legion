//go:build testhooks

package apitest

import (
	"net/http"
	"strings"
	"testing"
)

const (
	SessionDefinition = "One conversation of an agent, with its id, in which the agent does its work."
	LeaseDefinition   = "The right of one session to one work unit for a time."
	OtherLease        = "The time for which one session holds one work unit."
)

func TermLine(term, definition string) string {
	return "**" + term + "**: " + definition
}

func TermList(lines []string) string {
	return "- " + strings.Join(lines, "\n- ") + "\n"
}

func SpecWithTerms(lines ...string) string {
	return "# Spec\n\n## Terms\n\n" + TermList(lines)
}

func TermsMd(lines ...string) string {
	return "# Terms\n\n" + TermList(lines)
}

func ApproveFormDocument(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	if response := ReviewFormDocument(t, handler, artifactID, "approved", ""); response.Code != http.StatusCreated {
		t.Fatalf("approve %s: status=%d body=%s, want 201", artifactID, response.Code, response.Body.String())
	}
}
