//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type StoredSearchRecord struct {
	ID              string
	SearchedAt      time.Time
	Source          string
	CallerKind      string
	CallerID        string
	ActingSession   string
	Client          string
	Words           string
	WordsCut        bool
	Filters         searchkit.SearchRecordFilters
	KeywordsOnly    bool
	Limit           int
	Offset          int
	Total           *int
	Broadened       bool
	Shape           string
	ResultKinds     []string
	ResultIDs       []string
	FallbackReason  *string
	Degraded        *string
	DegradedCause   *string
	Embedder        *string
	TextVersion     *int
	Steps           []searchkit.SearchStep
	TotalUS         int64
	EmbedUS         *int64
	Status          string
	HTTPStatus      *int
	PipelineVersion string
}

func SearchRecordsWhere(t *testing.T, database *store.Store, where string, args ...any) []StoredSearchRecord {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id::text, searched_at, source, caller_kind, caller_id, coalesce(acting_session, ''), client, words, filters, keywords_only,
		       page_limit, page_offset, total, broadened, shape, result_kinds, result_ids, fallback_reason,
		       embedder, text_version, steps, total_us, embed_us, status, http_status, pipeline_version, words_cut, degraded, degraded_cause
		  from search_records where `+where+` order by searched_at, id`, args...)
	if err != nil {
		t.Fatalf("read the search records where %s: %v", where, err)
	}
	defer rows.Close()
	var records []StoredSearchRecord
	for rows.Next() {
		var record StoredSearchRecord
		var filters, steps []byte
		if err := rows.Scan(&record.ID, &record.SearchedAt, &record.Source, &record.CallerKind, &record.CallerID,
			&record.ActingSession, &record.Client, &record.Words, &filters, &record.KeywordsOnly, &record.Limit, &record.Offset, &record.Total,
			&record.Broadened, &record.Shape, &record.ResultKinds, &record.ResultIDs, &record.FallbackReason,
			&record.Embedder, &record.TextVersion, &steps, &record.TotalUS, &record.EmbedUS, &record.Status,
			&record.HTTPStatus, &record.PipelineVersion, &record.WordsCut, &record.Degraded, &record.DegradedCause); err != nil {
			t.Fatalf("scan a search record: %v", err)
		}
		if err := json.Unmarshal(filters, &record.Filters); err != nil {
			t.Fatalf("decode the filters %s: %v", filters, err)
		}
		if err := json.Unmarshal(steps, &record.Steps); err != nil {
			t.Fatalf("decode the steps %s: %v", steps, err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the search records where %s: %v", where, err)
	}
	return records
}

func OneSearchRecord(t *testing.T, database *store.Store, where string, args ...any) StoredSearchRecord {
	t.Helper()
	records := SearchRecordsWhere(t, database, where, args...)
	if len(records) != 1 {
		t.Fatalf("the search records where %s %v are %d, want one: %+v", where, args, len(records), records)
	}
	return records[0]
}

type ScriptedAnswerer struct {
	Searches  map[string][]string
	Deadlines map[string]*apitest.HeldDeadline
	mu        sync.Mutex
	found     map[string][]going.Hit
}

func (a *ScriptedAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	searching := ctx
	if deadline := a.Deadlines[request.Words]; deadline != nil {
		deadline.Context = ctx
		searching = deadline
	}
	for _, words := range a.Searches[request.Words] {
		found, err := request.Search(searching, words)
		a.mu.Lock()
		if a.found == nil {
			a.found = map[string][]going.Hit{}
		}
		a.found[words] = found.Hits
		a.mu.Unlock()
		if err != nil {
			return emit(going.Fault(contracts.GoingErrorAnswerFailed))
		}
	}
	return emit(going.End(0, 0))
}

func (a *ScriptedAnswerer) WantRecord(login, agent, project, words string) StoredSearchRecord {
	want := StoredSearchRecord{Source: searchorigin.AnswererSource, CallerKind: accesslog.KindUser, CallerID: login, Client: agent,
		Words: words, Limit: searchkit.SearchDefaultLimit}
	if project != "" {
		want.Filters = searchkit.SearchRecordFilters{Projects: []string{project}, ProjectCount: 1}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, hit := range a.found[words] {
		want.ResultKinds, want.ResultIDs = append(want.ResultKinds, hit.Kind), append(want.ResultIDs, hit.ID)
	}
	return want
}
