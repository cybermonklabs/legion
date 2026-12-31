package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	sessionsPageTokenVersion = 1
	sessionsPageCatchUp      = 2 * time.Second
)

var subagentTitle = regexp.MustCompile(`\(@[^)]+ subagent\)$`)

type sessionsPageToken struct {
	Version   int    `json:"v"`
	After     string `json:"after"`
	Selectors string `json:"selectors"`
	Total     int    `json:"total"`
	Stream    int64  `json:"stream"`
	Applied   uint64 `json:"applied"`
}

type sessionsPage struct {
	query   listenerwire.SessionsQuery
	after   string
	total   int
	horizon kvwatch.Horizon
	stream  time.Time
	first   bool
	matched int
	last    string
}

func writeSessionsQueryRefusal(w http.ResponseWriter, err error) {
	var refusal *listenerwire.SessionsQueryError
	if !errors.As(err, &refusal) {
		writeJSONError(w, listenerwire.FaultStatus, err.Error())
		return
	}
	writeJSON(w, http.StatusBadRequest, listenerwire.APIError{Code: refusal.Code, Error: refusal.Reason, Expected: []string{refusal.Key}})
}

func pageTokenRefusal(code, message string) listenerwire.APIError {
	return listenerwire.APIError{Code: code, Error: message, Expected: []string{listenerwire.SessionsPageTokenKey}}
}

func writePageTokenGone(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, pageTokenRefusal(listenerwire.CodePageTokenInvalid,
		"page_token belongs to a session list the listener no longer holds; read the list again from its first page"))
}

func sessionsPageOf(query listenerwire.SessionsQuery) (*sessionsPage, *listenerwire.APIError) {
	page := &sessionsPage{query: query, first: query.PageToken == ""}
	if query.PageToken == "" {
		return page, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(query.PageToken)
	var token sessionsPageToken
	if err == nil {
		err = json.Unmarshal(raw, &token)
	}
	if err != nil || token.Version != sessionsPageTokenVersion || token.After == "" || token.Total < 0 || token.Stream == 0 || token.Applied == 0 {
		refusal := pageTokenRefusal(listenerwire.CodePageTokenInvalid, "page_token is not a token a session list answered")
		return nil, &refusal
	}
	if token.Selectors != sessionsSelectors(query) {
		refusal := pageTokenRefusal(listenerwire.CodePageTokenFilters, "page_token belongs to a session list read under other selectors")
		return nil, &refusal
	}
	page.after, page.total = token.After, token.Total
	page.horizon = kvwatch.Horizon{Stream: time.Unix(0, token.Stream), Applied: token.Applied}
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

func (p *sessionsPage) awaitCopy(ctx context.Context, w http.ResponseWriter, sessions *session.SessionRegistry) bool {
	stream, err := sessions.WaitCopyHorizon(ctx, p.horizon)
	switch {
	case errors.Is(err, kvwatch.ErrStreamReplaced):
		writePageTokenGone(w)
		return false
	case err != nil:
		writeListRefilling(w)
		return false
	}
	p.stream = stream
	return true
}

func (p *sessionsPage) keptStream(w http.ResponseWriter, sessions *session.SessionRegistry) bool {
	if !p.paged() || (p.first && !p.more()) {
		return true
	}
	if p.first {
		p.horizon = sessions.CopyHorizon()
	}
	if p.horizon.Stream.Equal(p.stream) && sessions.CopyStream().Equal(p.stream) {
		return true
	}
	if p.first {
		writeListRefilling(w)
	} else {
		writePageTokenGone(w)
	}
	return false
}

func (p *sessionsPage) capacity(entries int) int {
	if p.query.Limit > 0 {
		return min(entries, p.query.Limit)
	}
	return entries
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

func (p *sessionsPage) judgesEvery(entries []session.ListEntry, hold *privateHold) error {
	if p.first {
		return nil
	}
	for _, entry := range entries {
		if !p.listed(entry) {
			continue
		}
		if _, err := hold.over(entry.SessionID).hidesScope(entryScope(entry.SessionEntry)); err != nil {
			return err
		}
	}
	return nil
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

func (p *sessionsPage) holds(entry session.ListEntry) bool {
	p.matched++
	if p.query.Limit > 0 && p.matched > p.query.Limit {
		return false
	}
	p.last = entry.SessionID
	return true
}

func (p *sessionsPage) full() bool {
	return !p.first && p.more()
}

func (p *sessionsPage) more() bool {
	return p.query.Limit > 0 && p.matched > p.query.Limit
}

func (p *sessionsPage) writeHeader(w http.ResponseWriter, r *http.Request) {
	if !p.paged() {
		return
	}
	total := p.total
	if p.first {
		total = p.matched
	}
	w.Header().Set(listenerwire.SessionsTotalHeader, strconv.Itoa(total))
	if !p.more() {
		return
	}
	token := sessionsPageToken{Version: sessionsPageTokenVersion, After: p.last, Selectors: sessionsSelectors(p.query), Total: total, Applied: p.horizon.Applied}
	if !p.horizon.Stream.IsZero() {
		token.Stream = p.horizon.Stream.UnixNano()
	}
	encoded, _ := json.Marshal(token)
	next := p.query
	next.PageToken = base64.RawURLEncoding.EncodeToString(encoded)
	w.Header().Add("Link", "<"+r.URL.EscapedPath()+"?"+next.Values().Encode()+`>; rel="next"`)
}
