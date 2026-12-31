//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type SeededSearchRecord struct {
	At                                   time.Time
	Source, CallerKind, CallerID, Client string
	KeywordsOnly                         bool
	Fallback, Status                     string
	Kinds, Ids                           []string
	Words, Filters, ActingSession        string
}

func SeedSearchRecords(t *testing.T, database *store.Store, records ...SeededSearchRecord) []string {
	t.Helper()
	ids := make([]string, len(records))
	for index, record := range records {
		kinds, results := record.Kinds, record.Ids
		if kinds == nil {
			kinds, results = []string{}, []string{}
		}
		at := record.At
		if at.IsZero() {
			at = time.Now()
		}
		session := ""
		if record.ActingSession != "" {
			session = searchorigin.SessionDigest(record.ActingSession)
		}
		if err := database.Pool.QueryRow(context.Background(), `
			insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, filters,
				keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids,
				fallback_reason, steps, total_us, status, http_status, pipeline_version, words_cut, acting_session_digest)
			values (gen_random_uuid(), $1, $2, $3, $4, $5, $11, $12::jsonb, $6, 20, 0, cardinality($7::text[]), false,
				'keyword', $7::text[], $8::text[], nullif($9, ''), '[]', 1000, $10, 200, 'seeded', false, nullif($13, ''))
			returning id::text`,
			at, CmpOr(record.Source, "/api/v1/search"), CmpOr(record.CallerKind, "user"), record.CallerID,
			CmpOr(record.Client, "Mozilla/5.0 (X11; Linux x86_64)"), record.KeywordsOnly, kinds, results,
			record.Fallback, CmpOr(record.Status, "ok"), CmpOr(record.Words, "seeded words"), CmpOr(record.Filters, "{}"), session).Scan(&ids[index]); err != nil {
			t.Fatalf("seed the search record %+v: %v", record, err)
		}
	}
	return ids
}
