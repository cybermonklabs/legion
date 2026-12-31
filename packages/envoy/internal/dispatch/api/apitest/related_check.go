//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func RelatedOwnerKeys(related []displaymodel.WriteSuggestion) []string {
	keys := make([]string, len(related))
	for index, item := range related {
		keys[index] = item.Owner.Key
	}
	return keys
}

func SeedRelatedTitles(t *testing.T, database *store.Store, project string, titles []string) []string {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select $1::text || '-' || (1000 + n), $1, 1000 + n, title, 'todo',
		       '{"kind":"user","id":"alice"}', 'Z' || (1000 + n)
		  from unnest($2::text[]) with ordinality as fixture(title, n)
	`, project, titles); err != nil {
		t.Fatalf("seed %s issue titles: %v", project, err)
	}
	keys := make([]string, len(titles))
	for i := range titles {
		keys[i] = fmt.Sprintf("%s-%d", project, 1001+i)
	}
	return keys
}

func OpenRelatedFixtureAsks(t *testing.T, handler http.Handler, owners, questions []string) []string {
	t.Helper()
	ids := make([]string, len(owners))
	for i, owner := range owners {
		ids[i] = openRelatedAsk(t, handler, owner, questions[i])
	}
	return ids
}

func MeaningVerdictBound(t testing.TB) time.Duration {
	t.Helper()
	return SharedWaitBound(t)
}

func SharedWaitBound(t testing.TB) time.Duration {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return PastTheRun
	}
	return max(time.Nanosecond, end.Sub(testwait.Now()))
}

func RelatedAsk(t *testing.T, suggestions TestSuggestions, askID string) testSuggestionItem {
	t.Helper()
	for _, item := range suggestions.Related {
		if item.Kind == "ask" && item.ID == askID {
			return item
		}
	}
	t.Fatalf("related = %+v, want the ask %s", suggestions.Related, askID)
	return testSuggestionItem{}
}

func openRelatedAsk(t *testing.T, handler http.Handler, issue, question string) string {
	t.Helper()
	opened := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Brass"}, {"label": "Steel"}},
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the ask on %s: status=%d body=%s", issue, opened.Code, opened.Body.String())
	}
	return DecodeBody[TestAskWithSuggestions](t, opened).ID
}
