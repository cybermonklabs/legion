package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

// StoreQuestions refuses an ask whose cut text or whole question writes a mention, and writes
// nothing of it: revision 1, written as a first index, would keep the cut's block mention.
func TestStoreQuestionsRefusesAQuestionWhoseCutOrWholeTextWritesAMention(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	for _, row := range []struct{ name, id, cut, whole string }{
		{"the cut ends in a bare key the whole question runs past", "5eed0000-0000-4000-a000-0000000000c1", "Ship it with ACME-1", "Ship it with ACME-1x builds"},
		{"the whole question writes a key the cut leaves out", "5eed0000-0000-4000-a000-0000000000c2", "Ship it", "Ship it with ACME-1 first"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(t.Context(), `
				insert into asks (id, issue_key, author, question, options, multiple, urgency, state, created_at, kind)
				values ($1::uuid, $2, '{"kind": "user", "id": "alice"}'::jsonb, $3, '[]'::jsonb, false, 'med', 'open', now(), 'question')`,
				row.id, textversionstest.Issue, row.cut); err != nil {
				t.Fatal(err)
			}
			line, err := json.Marshal(storedQuestion{ID: row.id, Question: row.whole})
			if err != nil {
				t.Fatal(err)
			}
			stored, err := StoreQuestions(t.Context(), database.Pool.Config().ConnString(), bytes.NewReader(line))
			if stored != 0 || err == nil || !strings.Contains(err.Error(), "writes a reference, a bare issue key or a #id") {
				t.Fatalf("StoreQuestions = %d, %v; want 0 and the mention refusal", stored, err)
			}
			var question string
			if err := database.Pool.QueryRow(t.Context(), `select question from asks where id = $1::uuid`, row.id).Scan(&question); err != nil {
				t.Fatal(err)
			}
			if question != row.cut {
				t.Errorf("the ask's row holds %q after the refusal, want the cut %q", question, row.cut)
			}
		})
	}
}
