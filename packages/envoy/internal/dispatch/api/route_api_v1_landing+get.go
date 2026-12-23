package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/landing",
	Auth:        authAny,
	Sight:       sightUntilPrivate,
	Description: "Scratch stand-in of the landing read: its issue page's and its Inbox's opened issue.",
	Handler:     (*server).getLandingStandIn,
	Successor:   successorIs(http.MethodGet, "/issues/{key}"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: landingStandInAnswer{}, Params: landingStandInQuery{}},
})

type landingStandInQuery struct {
	Page     string `query:"page"`
	Key      string `query:"key"`
	Assignee string `query:"assignee"`
	Item     string `query:"item"`
	Column   string `query:"column"`
}

type landingStandInAnswer struct {
	Page map[string]json.RawMessage `json:"page"`
}

func (s *server) getLandingStandIn(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	key, part := query.Get("key"), "issue"
	if query.Get("page") == "inbox" {
		part = "inbox"
		if err := s.deps.Store.Pool.QueryRow(r.Context(), `select issue_key from asks where id = $1`, query.Get("item")).Scan(&key); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	issue, ok := s.landingStandInIssue(w, r, who, key, part)
	if !ok {
		return
	}
	page := map[string]any{"issue": map[string]json.RawMessage{"issue": issue}}
	if part == "inbox" {
		page = map[string]any{"inbox": map[string]any{"opened_reads": map[string]json.RawMessage{"issue": issue}}}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"page": page})
}

func (s *server) landingStandInIssue(w http.ResponseWriter, r *http.Request, who model.Actor, key, part string) (json.RawMessage, bool) {
	read := r.Clone(r.Context())
	read.URL.Path, read.URL.RawQuery = "/api/v1/issues/"+key, ""
	read.SetPathValue("key", key)
	answer := httptest.NewRecorder()
	s.getIssue(answer, read)
	if answer.Code != http.StatusOK {
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
		return nil, false
	}
	body := json.RawMessage(answer.Body.Bytes())
	if os.Getenv("STEP1_LANDING_PART") != part {
		return body, true
	}
	var count int
	switch os.Getenv("STEP1_LANDING_STANDIN") {
	case "live":
		counts := map[string]int{}
		batch := &pgx.Batch{}
		if err := refs.QueueBacklinkCounts(r.Context(), batch, who, "issue", []string{key}, nil, counts); err != nil {
			s.writeHandlerError(w, r, err)
			return nil, false
		}
		if err := s.deps.Store.Pool.SendBatch(r.Context(), batch).Close(); err != nil {
			s.writeHandlerError(w, r, err)
			return nil, false
		}
		count = counts[key]
	case "no-credential":
		definition, _ := s.backlinkDefinition()
		stored, err := refs.ReadStoredBacklinkCount(r.Context(), s.deps.Store.Pool, key, definition, model.Actor{})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return nil, false
		}
		count = stored.Count
	default:
		return body, true
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	members["referenced_by_count"], _ = json.Marshal(count)
	rewritten, err := json.Marshal(members)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	return rewritten, true
}
