package main

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

var subagentTitle = regexp.MustCompile(`\(@[^)]+ subagent\)$`)

func writeSessionsQueryRefusal(w http.ResponseWriter, refusal *listenerwire.SessionsQueryError) {
	answer := listenerwire.APIError{Error: refusal.Reason}
	if refusal.Key != "" {
		answer.Expected = []string{refusal.Key}
	}
	writeJSON(w, http.StatusBadRequest, answer)
}

func sessionNamed(q listenerwire.SessionsQuery, entry session.ListEntry) bool {
	return strings.Contains(entry.Dir, q.Dir) && strings.Contains(entry.Title, q.Title)
}

func sessionSelected(q listenerwire.SessionsQuery, entry session.ListEntry) bool {
	switch {
	case q.Machine != "" && entry.Host != q.Machine && entry.MachineID != q.Machine:
		return false
	case q.OmitSubagents && subagentTitle.MatchString(entry.Title):
		return false
	case q.OmitUntitled && entry.Title == "":
		return false
	}
	return !slices.Contains(q.ExcludeIDs, entry.SessionID)
}
