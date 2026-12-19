package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// recordWords records one Define use of person's for each of words, an hour apart from asked.
func recordWords(t *testing.T, database *store.Store, person string, asked time.Time, words ...string) {
	t.Helper()
	for i, word := range words {
		if err := database.RecordDefineUse(context.Background(), database.Pool, store.DefineUse{
			DefinitionID: fmt.Sprintf("%s-%d", person, i), Person: person, Words: []string{word}, At: asked.Add(time.Duration(i) * time.Hour),
		}); err != nil {
			t.Fatalf("record %s's Define of %s: %v", person, word, err)
		}
	}
}

// wordsOf are the words of a page of the reader's words.
func wordsOf(answer page[store.ReaderWord]) []string {
	var listed []string
	for _, word := range answer.Items {
		listed = append(listed, word.Word)
	}
	return listed
}

// GET /words?reader=<login> pages the reader's words, the most recently asked first: limit of them
// from offset, total counting every word, a page past the last one empty with the total still
// counted, and a limit or an offset out of its bounds refused by the decoder, 400 INVALID_LIMIT or
// INVALID_OFFSET.
func TestTheReaderWordsArePaged(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	recordWords(t, database, "alice", time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), "store", "node", "lane")
	list := func(query string) page[store.ReaderWord] {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/words?reader=alice&"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("alice's words ?%s: %d %s", query, response.Code, response.Body.String())
		}
		return decodeBody[page[store.ReaderWord]](t, response)
	}
	if first := list("limit=2"); !slices.Equal(wordsOf(first), []string{"lane", "node"}) || first.Total != 3 || first.Limit != 2 || first.Offset != 0 {
		t.Errorf("the first page = %v total %d limit %d offset %d, want lane and node of 3 at limit 2 offset 0", wordsOf(first), first.Total, first.Limit, first.Offset)
	}
	if second := list("limit=2&offset=2"); !slices.Equal(wordsOf(second), []string{"store"}) || second.Total != 3 || second.Offset != 2 {
		t.Errorf("the second page = %v total %d offset %d, want store of 3 at offset 2", wordsOf(second), second.Total, second.Offset)
	}
	if past := list("offset=3"); len(past.Items) != 0 || past.Total != 3 || past.Limit != defaultListLimit || past.Offset != 3 {
		t.Errorf("a page past the last = %+v, want no word, total 3, limit %d and offset 3", past, defaultListLimit)
	}
	for query, code := range map[string]string{"limit=0": "INVALID_LIMIT", "limit=201": "INVALID_LIMIT", "offset=-1": "INVALID_OFFSET"} {
		if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/words?reader=alice&"+query, nil, "alice"); response.Code != http.StatusBadRequest ||
			!strings.Contains(response.Body.String(), code) {
			t.Errorf("?%s: %d %s, want 400 %s", query, response.Code, response.Body.String(), code)
		}
	}
}

// A person signed in at a browser reads their own words alone, and is refused another person's, 403
// READER_WORDS_FORBIDDEN; an agent's token reads any reader's; a
// read that names no reader is 400 INVALID_QUERY. Each holds at /api/v1 and at /api/v2.
func TestAPersonReadsTheirOwnWordsAloneAndAnAgentReadsAnyones(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	recordWords(t, database, "alice", time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), "store")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/words?reader=alice"
		if response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK ||
			!slices.Equal(wordsOf(decodeBody[page[store.ReaderWord]](t, response)), []string{"store"}) {
			t.Errorf("alice's read of her words at %s: %d %s, want store", version, response.Code, response.Body.String())
		}
		if response := dispatchRequest(t, handler, http.MethodGet, target, nil, "bob"); response.Code != http.StatusForbidden ||
			!strings.Contains(response.Body.String(), "READER_WORDS_FORBIDDEN") {
			t.Errorf("bob's read of alice's words at %s: %d %s, want 403 READER_WORDS_FORBIDDEN", version, response.Code, response.Body.String())
		}
		if response := agentRequest(t, handler, http.MethodGet, target, nil, "agent-token"); response.Code != http.StatusOK ||
			!slices.Equal(wordsOf(decodeBody[page[store.ReaderWord]](t, response)), []string{"store"}) {
			t.Errorf("an agent's read of alice's words at %s: %d %s, want store", version, response.Code, response.Body.String())
		}
		if response := dispatchRequest(t, handler, http.MethodGet, version+"/words", nil, "alice"); response.Code != http.StatusBadRequest ||
			!strings.Contains(response.Body.String(), "INVALID_QUERY") {
			t.Errorf("a read of no reader's words at %s: %d %s, want 400 INVALID_QUERY", version, response.Code, response.Body.String())
		}
	}
}

// TestAWordFromAProjectTheCallerCannotReadReachesNoCaller: a word a person asked about in a text of
// a project a caller cannot read is neither listed nor counted for that caller's token, at /api/v1
// and at /api/v2, while the word from a project it reads is; a caller who reads both projects gets
// both words.
func TestAWordFromAProjectTheCallerCannotReadReachesNoCaller(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "TEST", "A readable project", "A public paragraph.\n")
	createInteractionIssue(t, handler, "OTH", "An unreadable project", "Another paragraph.\n")
	const reader = "words-reader@example.test"
	seedMember(t, database, deps, reader, "restricted", "TEST")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into word_questions (source, text_key, event_id, person, project, written_at, day, state, verdict, words)
		values ('event', 'event:9001', 9001, 'alice', 'TEST', '2026-11-02T10:00:00Z', '2026-11-02', 'done', 'asks_word_meaning', '{shard}'),
			('event', 'event:9002', 9002, 'alice', 'OTH', '2026-11-02T11:00:00Z', '2026-11-02', 'done', 'asks_word_meaning', '{codename}')`); err != nil {
		t.Fatal(err)
	}
	restricted := mintPersonalToken(t, handler, reader, "the restricted reader's token", nil).Token
	everyone := mintPersonalToken(t, handler, "alice", "alice's token", nil).Token
	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/words?reader=alice"
		for _, read := range []struct {
			who, token string
			want       []string
		}{
			{"a token that cannot read OTH", restricted, []string{"shard"}},
			{"a token that reads both projects", everyone, []string{"codename", "shard"}},
		} {
			response := agentRequest(t, handler, http.MethodGet, target, nil, read.token)
			if response.Code != http.StatusOK {
				t.Fatalf("%s at %s: %d %s", read.who, version, response.Code, response.Body.String())
			}
			got := decodeBody[page[store.ReaderWord]](t, response)
			if words := wordsOf(got); !slices.Equal(words, read.want) || got.Total != len(read.want) {
				t.Errorf("%s reads alice's words at %s as %q (total %d), want %q", read.who, version, words, got.Total, read.want)
			}
		}
	}
}
