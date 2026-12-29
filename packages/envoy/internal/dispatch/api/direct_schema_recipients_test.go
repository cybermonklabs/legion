package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestASchemaRetriedMessageKeepsItsRequestKeyAndRecipientAnswer(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	fixture := newRecipientFixture(t)
	var before int
	if err := fixture.db.Pool.QueryRow(context.Background(), `select count(*) from messages where issue_key = $1`, fixture.issue).Scan(&before); err != nil {
		t.Fatal(err)
	}
	installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	path, key := "/api/v1/issues/"+fixture.issue+"/messages", uuid.NewString()
	input := map[string]any{"body": "The message has one committed answer."}
	first := fixture.request(t, http.MethodPost, path, input, false, key, true)
	if first.Code != http.StatusCreated {
		t.Fatalf("first request=%d %s", first.Code, first.Body.String())
	}
	firstAudience := audienceOf(t, first)
	if !firstAudience.Known || len(firstAudience.EventIDs) != 1 {
		t.Fatalf("first recipients=%+v, want the one committed event", firstAudience)
	}
	second := fixture.request(t, http.MethodPost, path, input, false, key, true)
	if second.Code != first.Code || second.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("replay=%d %s headers=%v", second.Code, second.Body.String(), second.Header())
	}
	secondAudience := audienceOf(t, second)
	if len(secondAudience.EventIDs) != 1 || secondAudience.EventIDs[0] != firstAudience.EventIDs[0] {
		t.Fatalf("replay events=%v, want %v", secondAudience.EventIDs, firstAudience.EventIDs)
	}
	var after int
	if err := fixture.db.Pool.QueryRow(context.Background(), `select count(*) from messages where issue_key = $1`, fixture.issue).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before+1 {
		t.Fatalf("retry and keyed replay stored %d messages, want one", after-before)
	}
}
