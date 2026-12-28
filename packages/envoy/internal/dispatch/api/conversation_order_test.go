package api

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestConversationOrderPagesEqualCommentTimes(t *testing.T) {
	for _, total := range []int{26, 276} {
		t.Run(fmt.Sprint(total), func(t *testing.T) {
			handler, database := newTestHandlerWithStore(t)
			createReferenceAPIProject(t, handler, "CORE")
			issue := createReferenceAPIIssue(t, handler, "CORE")
			at := time.Now().UTC().Truncate(time.Microsecond)
			if _, err := database.Pool.Exec(t.Context(), `
				insert into comments (id, issue_key, author, body, created_at)
				select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
				       $1, '{"kind":"user","id":"alice"}'::jsonb, 'Thread ' || n, $2
				from generate_series(1, $3::int) n`, issue.Key, at, total); err != nil {
				t.Fatal(err)
			}
			path := "/api/v1/issues/" + issue.Key + "/comments?limit=25&order="
			legacy := dispatchRequest(t, handler, http.MethodGet, path+"activity", nil, "alice")
			if legacy.Code != http.StatusOK {
				t.Fatalf("legacy page: %d %s", legacy.Code, legacy.Body)
			}
			if got := decodeBody[commentThreadPage](t, legacy).Threads[0].Comment.ID; got != fmt.Sprintf("00000000-0000-4000-8000-%012d", total) {
				t.Fatalf("legacy first row = %s; want the greatest id", got)
			}
			query := path + "conversation"
			for start := 1; start <= total; start += 25 {
				answer := dispatchRequest(t, handler, http.MethodGet, query, nil, "alice")
				if answer.Code != http.StatusOK {
					t.Fatalf("conversation page: %d %s", answer.Code, answer.Body)
				}
				page := decodeBody[commentThreadPage](t, answer)
				wantSize := min(25, total-start+1)
				if len(page.Threads) != wantSize || page.Remaining != total-start+1-wantSize {
					t.Fatalf("page starting at %d has %d rows and %d left", start, len(page.Threads), page.Remaining)
				}
				for index, row := range page.Threads {
					if want := fmt.Sprintf("00000000-0000-4000-8000-%012d", start+index); row.Comment.ID != want {
						t.Fatalf("row %d = %s, want %s", start+index, row.Comment.ID, want)
					}
				}
				if page.Remaining == 0 {
					if page.Before != nil {
						t.Fatalf("exhausted page still has cursor %s", *page.Before)
					}
				} else {
					if page.Before == nil {
						t.Fatal("missing cursor for remaining ties")
					}
					query = path + "conversation&before=" + url.QueryEscape(*page.Before)
				}
			}
		})
	}
}

func TestConversationOrderPagesFullQuestionTimestamps(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	at := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	first := createReferenceAPIAsk(t, handler, issue.Key, "The question answered nine hundred nanoseconds later").ID
	second := createReferenceAPIAsk(t, handler, issue.Key, "The question answered one hundred nanoseconds later").ID
	for _, item := range []struct{ id, stamp string }{
		{first, at.Add(900 * time.Nanosecond).Format(time.RFC3339Nano)},
		{second, at.Add(100 * time.Nanosecond).Format(time.RFC3339Nano)},
	} {
		answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+item.id+"/answer", map[string]any{
			"selected": []string{"Yes"},
		}, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("answer ask: %d %s", answer.Code, answer.Body)
		}
		tag, err := database.Pool.Exec(t.Context(), `
			update graph_tuples set to_id = $2
			where from_kind = 'ask' and from_id = $1 and kind = 'answered_at'
			  and to_kind = 'value' and asserted`, item.id, item.stamp)
		if err != nil {
			t.Fatal(err)
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("pinned %d answer timestamps for %s, want one", tag.RowsAffected(), item.id)
		}
	}
	path := "/api/v1/issues/" + issue.Key + "/asks?order=conversation&limit=1&thread=1"
	answer := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("first ask page: %d %s", answer.Code, answer.Body)
	}
	page := decodeBody[askThreadPage](t, answer)
	stamp := at.Add(900 * time.Nanosecond).Format(time.RFC3339Nano)
	if len(page.Threads) != 1 || page.Threads[0].Ask.ID != first || page.Threads[0].LastActivityAt != stamp || page.Before == nil || *page.Before != stamp+","+first {
		t.Fatalf("first ask page lost precision or order: %+v", page)
	}
	answer = dispatchRequest(t, handler, http.MethodGet, path+"&before="+url.QueryEscape(*page.Before), nil, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("second ask page: %d %s", answer.Code, answer.Body)
	}
	page = decodeBody[askThreadPage](t, answer)
	if len(page.Threads) != 1 || page.Threads[0].Ask.ID != second || page.Before != nil {
		t.Fatalf("second ask page repeated or lost a question: %+v", page)
	}
}
