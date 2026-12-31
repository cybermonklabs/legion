package main

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

var subagentTitle = regexp.MustCompile(`\(@[^)]+ subagent\)$`)

type sessionsPage struct {
	query   listenerwire.SessionsQuery
	matched int
}

func writeSessionsQueryRefusal(w http.ResponseWriter, err error) {
	var refusal *listenerwire.SessionsQueryError
	if !errors.As(err, &refusal) {
		writeJSONError(w, listenerwire.FaultStatus, err.Error())
		return
	}
	writeJSON(w, http.StatusBadRequest, listenerwire.APIError{Error: refusal.Reason, Expected: []string{refusal.Key}})
}

func (p *sessionsPage) capacity(entries int) int {
	if p.query.Limit > 0 {
		return min(entries, p.query.Limit)
	}
	return entries
}

func (p *sessionsPage) listed(entry session.ListEntry) bool {
	return strings.Contains(entry.Dir, p.query.Dir) && strings.Contains(entry.Title, p.query.Title)
}

func (p *sessionsPage) selects(entry session.ListEntry) bool {
	q := p.query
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

func (p *sessionsPage) holds() bool {
	p.matched++
	return p.query.Limit == 0 || p.matched <= p.query.Limit
}

func (p *sessionsPage) writeHeader(w http.ResponseWriter) {
	if p.query.Limit > 0 {
		w.Header().Set(listenerwire.SessionsTotalHeader, strconv.Itoa(p.matched))
	}
}
