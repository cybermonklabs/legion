package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const sessionsPageTokenVersion = 1

var subagentTitle = regexp.MustCompile(`\(@[^)]+ subagent\)$`)

type sessionsPageToken struct {
	Version   int    `json:"v"`
	After     string `json:"after"`
	Selectors string `json:"selectors"`
	Total     int    `json:"total"`
}

type sessionsPage struct {
	query   listenerwire.SessionsQuery
	after   string
	total   int
	counted bool
	matched int
	last    string
}

func sessionsPageOf(query listenerwire.SessionsQuery) (*sessionsPage, *listenerwire.APIError) {
	page := &sessionsPage{query: query, counted: query.PageToken == ""}
	if query.PageToken == "" {
		return page, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(query.PageToken)
	var token sessionsPageToken
	if err == nil {
		err = json.Unmarshal(raw, &token)
	}
	if err != nil || token.Version != sessionsPageTokenVersion || token.After == "" || token.Total < 0 {
		return nil, &listenerwire.APIError{Code: listenerwire.CodePageTokenInvalid, Error: "page_token is not a token a session list answered", Expected: []string{listenerwire.SessionsPageTokenKey}}
	}
	if token.Selectors != sessionsSelectors(query) {
		return nil, &listenerwire.APIError{Code: listenerwire.CodePageTokenFilters, Error: "page_token belongs to a session list read under other selectors", Expected: []string{listenerwire.SessionsPageTokenKey}}
	}
	page.after, page.total = token.After, token.Total
	return page, nil
}

func sessionsSelectors(query listenerwire.SessionsQuery) string {
	query.Limit, query.PageToken = 0, ""
	sum := sha256.Sum256([]byte(query.Values().Encode()))
	return hex.EncodeToString(sum[:16])
}

func (p *sessionsPage) paged() bool {
	return p.query.Limit > 0 || p.query.PageToken != ""
}

func (p *sessionsPage) rest(entries []session.ListEntry) []session.ListEntry {
	start, found := slices.BinarySearchFunc(entries, p.after, func(entry session.ListEntry, id string) int {
		return cmp.Compare(entry.SessionID, id)
	})
	if found {
		start++
	}
	return entries[start:]
}

func (p *sessionsPage) selects(entry session.ListEntry) bool {
	q := p.query
	switch {
	case !strings.Contains(entry.Dir, q.Dir), !strings.Contains(entry.Title, q.Title):
		return false
	case q.Machine != "" && entry.Host != q.Machine && entry.MachineID != q.Machine:
		return false
	case q.OmitSubagents && subagentTitle.MatchString(entry.Title):
		return false
	case q.OmitUntitled && entry.Title == "":
		return false
	}
	return !slices.Contains(q.ExcludeIDs, entry.SessionID)
}

func (p *sessionsPage) holds(entry session.ListEntry) bool {
	p.matched++
	if p.query.Limit > 0 && p.matched > p.query.Limit {
		return false
	}
	p.last = entry.SessionID
	return true
}

func (p *sessionsPage) full() bool {
	return !p.counted && p.more()
}

func (p *sessionsPage) more() bool {
	return p.query.Limit > 0 && p.matched > p.query.Limit
}

func (p *sessionsPage) writeHeader(w http.ResponseWriter, r *http.Request) {
	if !p.paged() {
		return
	}
	total := p.total
	if p.counted {
		total = p.matched
	}
	w.Header().Set(listenerwire.SessionsTotalHeader, strconv.Itoa(total))
	if !p.more() {
		return
	}
	token, _ := json.Marshal(sessionsPageToken{Version: sessionsPageTokenVersion, After: p.last, Selectors: sessionsSelectors(p.query), Total: total})
	next := p.query
	next.PageToken = base64.RawURLEncoding.EncodeToString(token)
	w.Header().Add("Link", "<"+r.URL.EscapedPath()+"?"+next.Values().Encode()+`>; rel="next"`)
}
