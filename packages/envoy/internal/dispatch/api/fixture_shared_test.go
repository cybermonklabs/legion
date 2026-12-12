package api

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireFixtureItem[Receipt any](t *testing.T, handler http.Handler, path string, input any) Receipt {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("import fixture at %s: status=%d body=%s, want 201", path, response.Code, response.Body.String())
	}
	return decodeBody[Receipt](t, response)
}

// fixtureState counts the union of tables any fixture hook can change. Refusal controls inspect
// all of them, including delivery state and document projections rather than just the new row.
func fixtureState(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	state := issueCreateRowCounts(t, database)
	for _, table := range []string{
		"comments", "comment_mentions", "comment_deliveries", "comment_blocks", "comment_block_state",
		"comment_block_refs", "comment_block_texts", "post_body_history", "artifact_versions", "doc_updates",
		"comment_fallback_copies",
		"asks", "ask_followers", "ask_blocks", "ask_block_state", "ask_block_texts", "ask_block_refs",
		"artifact_reviews", "refs", "user_threads", "request_keys",
		"messages", "message_deliveries", "message_blocks", "message_block_state", "message_block_refs",
		"message_send_request_keys", "check_results", "check_result_retractions",
	} {
		var count int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		state[table] = count
	}
	return state
}

func requireFixtureRefusal(t *testing.T, handler http.Handler, database *store.Store, path string, input any, status int, code apicode.Code) {
	t.Helper()
	before := fixtureState(t, database)
	response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	requireRefused(t, response, status, code.Name())
	if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("refusal changed facts from %v to %v", before, after)
	}
}

// fixtureOwedEvents reads the real outbox admission condition, not the unused in-process broker.
// Control: disable historical batch handling and clear an event's explicit SkipPublication flag;
// an imported event then becomes a real outbox obligation and this list must be nonempty.
func fixtureOwedEvents(t *testing.T, database *store.Store, id string) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select id from events where published_at is null and
		(payload->>'id' = $1 or payload->>'ask_id' = $1 or payload->>'result_id' = $1)
		order by id`, id)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func fixtureAnswerOf(answer *model.AskAnswer) *fixtureAskAnswer {
	if answer == nil {
		return nil
	}
	var digest *string
	if answer.Text != nil {
		digest = new(fixtureDigest([]byte(*answer.Text)))
	}
	return &fixtureAskAnswer{User: answer.User, Selected: answer.Selected, SourceText: answer.Text, SourceSHA256: digest, At: answer.At, Act: answer.Act}
}

func fixtureResolutionOf(resolution *model.AskResolution) *fixtureAskResolution {
	if resolution == nil {
		return nil
	}
	var digest *string
	if resolution.Reason != "" {
		digest = new(fixtureDigest([]byte(resolution.Reason)))
	}
	return &fixtureAskResolution{Kind: resolution.Kind, SourceReason: resolution.Reason, SourceSHA256: digest, DispatchWords: resolution.DispatchWords, Actor: resolution.Actor, At: resolution.At}
}
