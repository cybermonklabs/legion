//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

type RosterGrant struct {
	Issue     string `json:"issue"`
	Task      string `json:"task"`
	Attempt   string `json:"attempt"`
	TeamRun   string `json:"team_run"`
	TeamIssue string `json:"team_issue"`
	Revision  int64  `json:"revision"`
}

func RequireOutsideRosterGrant(t *testing.T, answer *httptest.ResponseRecorder, want RosterGrant) {
	t.Helper()
	read := DecodeBody[struct {
		Grants    []RosterGrant `json:"grants"`
		HeldTasks []RosterGrant `json:"held_tasks"`
	}](t, WantStatus(t, "read the executing project's outside grants", answer, http.StatusOK))
	got := slices.Concat(read.Grants, read.HeldTasks)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("executing project's roster = %+v, want the single grant %+v", got, want)
	}
}
