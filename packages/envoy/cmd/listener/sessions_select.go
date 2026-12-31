package main

import (
	"errors"
	"net/http"
	"regexp"
	"slices"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

var subagentTitle = regexp.MustCompile(`\(@[^)]+ subagent\)$`)

func writeSessionsQueryRefusal(w http.ResponseWriter, err error) {
	answer := listenerwire.APIError{Error: err.Error()}
	var refusal *listenerwire.SessionsQueryError
	if errors.As(err, &refusal) && refusal.Key != "" {
		answer.Expected = []string{refusal.Key}
	}
	writeJSON(w, http.StatusBadRequest, answer)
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
