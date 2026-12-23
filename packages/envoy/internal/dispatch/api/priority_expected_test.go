// priority_expected_test.go drives the precondition of PATCH /api/v1/priorities/{id}
// (priorities.go, patchPriorityInput.Expected) against the database store/storetest's Open
// clones from the server's migrated template, through the handler the neighbouring tests drive
// (newTestHandlerWithStore, dispatchRequest).
//
// What it reads is the write a reader's edit makes as they type: its title or description,
// with the value the edit started from beside it, or a list of the values it may go over - that
// one and the reader's own earlier writes that may have landed unseen. Where somebody else wrote
// the attribute in between, the write is refused 409 PRIORITY_CHANGED and states nothing — no
// tuple, so no act in the history, and no `priority.updated` — rather than writing over that
// change unseen. A write that names the stored value lands, a write naming no expected writes as
// it always has, and two writes whose edits started from one value cannot both land.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestPriorityPatchExpected(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	const id = "ship-the-daemon"
	made := createTestPriority(t, handler, map[string]any{
		"id": id, "title": "Ship the daemon", "description": "# Why\n\nThe daemon runs every workspace.",
	}, "alice")

	priorityUpdates := func(t *testing.T) int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx,
			`select count(*) from events where type = 'priority.updated'`).Scan(&count); err != nil {
			t.Fatalf("count the priority.updated events: %v", err)
		}
		return count
	}
	changed := func(t *testing.T, what string, body map[string]any, quotes ...string) string {
		t.Helper()
		before := readTestPriority(t, handler, id)
		acts, events := len(readPriorityHistory(t, handler, id)), priorityUpdates(t)
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/priorities/"+id, body, "alice")
		code, text := refusalOf(t, response)
		if response.Code != http.StatusConflict || code != apicode.PriorityChanged.V1Name() {
			t.Fatalf("%s: status=%d code=%s error=%.300q, want 409 %s", what, response.Code, code, text, apicode.PriorityChanged.V1Name())
		}
		for _, quote := range quotes {
			if !strings.Contains(text, quote) {
				t.Fatalf("%s is refused with %.600q, want it to name %.300s", what, text, quote)
			}
		}
		if after := readTestPriority(t, handler, id); after.Title != before.Title || after.Description != before.Description {
			t.Fatalf("%s moved the priority from title %q description %q to %q %q, want it as it was",
				what, before.Title, before.Description, after.Title, after.Description)
		}
		if got := len(readPriorityHistory(t, handler, id)); got != acts {
			t.Fatalf("%s left %d acts in the history, want the %d it held", what, got, acts)
		}
		if got := priorityUpdates(t); got != events {
			t.Fatalf("%s appended %d priority.updated events, want none", what, got-events)
		}
		return text
	}
	lands := func(t *testing.T, what string, body map[string]any, attributes int, login string) displaymodel.Priority {
		t.Helper()
		acts, events := len(readPriorityHistory(t, handler, id)), priorityUpdates(t)
		written := patchTestPriority(t, handler, id, body, login)
		if got := len(readPriorityHistory(t, handler, id)); got != acts+attributes {
			t.Fatalf("%s left %d acts in the history, want the %d it held and %d more", what, got, acts, attributes)
		}
		if got := priorityUpdates(t); got != events+1 {
			t.Fatalf("%s appended %d priority.updated events, want one", what, got-events)
		}
		return written
	}

	t.Run("a write naming no expected writes as before", func(t *testing.T) {
		written := lands(t, "a rename naming no expected", map[string]any{
			"title": "Ship the daemon everywhere", "description": "Every pod runs it.",
		}, 2, "bob")
		if written.Title != "Ship the daemon everywhere" || written.Description != "Every pod runs it." {
			t.Fatalf("the write naming no expected answered %+v, want the title and description it wrote", written)
		}
	})

	t.Run("a stale expected is refused and writes nothing", func(t *testing.T) {
		changed(t, "a rename from the title Bob wrote over", map[string]any{
			"title": "Ship it", "expected": map[string]any{"title": made.Title},
		}, `title is now "Ship the daemon everywhere"`)
		changed(t, "a description from the one Bob wrote over", map[string]any{
			"description": "Alice's reasons", "expected": map[string]any{"description": made.Description},
		}, `description is now "Every pod runs it."`)
		if text := changed(t, "a write whose description is stale and title is not", map[string]any{
			"title": "Ship it", "description": "Alice's reasons",
			"expected": map[string]any{"title": "Ship the daemon everywhere", "description": made.Description},
		}, `description is now "Every pod runs it."`); strings.Contains(text, "title is now") {
			t.Fatalf("the refusal %q names the title, whose expected is the one stored", text)
		}

		long := strings.Repeat("a", priorityChangedQuoteMax) + "TAIL"
		lands(t, "a long description", map[string]any{"description": long}, 1, "bob")
		changed(t, "a description from before the long one", map[string]any{
			"description": "Alice's reasons", "expected": map[string]any{"description": "Every pod runs it."},
		}, `description is now "`+strings.Repeat("a", priorityChangedQuoteMax)+`…"`)
	})

	t.Run("a matching expected writes", func(t *testing.T) {
		stored := readTestPriority(t, handler, id)
		renamed := lands(t, "a rename from the title stored", map[string]any{
			"title": "Ship it", "expected": map[string]any{"title": stored.Title},
		}, 1, "alice")
		if renamed.Title != "Ship it" || renamed.Description != stored.Description {
			t.Fatalf("the rename answered title %q description %q, want %q and the description it left alone",
				renamed.Title, renamed.Description, "Ship it")
		}
		described := lands(t, "a description from the one stored", map[string]any{
			"description": "Alice's reasons", "expected": map[string]any{"description": stored.Description},
		}, 1, "alice")
		if described.Description != "Alice's reasons" {
			t.Fatalf("the description write answered %q, want the one it wrote", described.Description)
		}
		if got := readTestPriority(t, handler, id); got.Title != "Ship it" || got.Description != "Alice's reasons" {
			t.Fatalf("the priority reads back title %q description %q, want what the two writes wrote", got.Title, got.Description)
		}
	})

	t.Run("a list of values writes where the stored value is one of them", func(t *testing.T) {
		start := readTestPriority(t, handler, id).Description
		describe := func(text string, over ...string) map[string]any {
			return map[string]any{"description": text, "expected": map[string]any{"description": over}}
		}
		lands(t, "a write over its start", describe("D1", start, "a stopped write that never landed"), 1, "alice")
		lands(t, "her write whose answer was lost", map[string]any{
			"description": "D2", "expected": map[string]any{"description": "D1"},
		}, 1, "alice")
		lands(t, "her next write over her own unseen one", describe("D3", "D1", "D2"), 1, "alice")
		lands(t, "her next write while the stopped one is still out", describe("D4", "D3", "D3, stopped"), 1, "alice")
		changed(t, "the stopped write landing late", map[string]any{
			"description": "D3, stopped", "expected": map[string]any{"description": "D3"},
		}, `description is now "D4"`)
		lands(t, "Bob's description", map[string]any{"description": "Bob's reasons"}, 1, "bob")
		changed(t, "her write over Bob's", describe("D5", "D4", "D4, stopped"), `description is now "Bob's reasons"`)
		title := readTestPriority(t, handler, id).Title
		lands(t, "a rename naming a list", map[string]any{
			"title": "Ship it by list", "expected": map[string]any{"title": []string{"Never stored", title}},
		}, 1, "alice")
	})

	t.Run("an expected that names no value or not a string is refused", func(t *testing.T) {
		for what, test := range map[string]struct {
			body map[string]any
			says string
		}{
			"an empty list": {
				map[string]any{"description": "D6", "expected": map[string]any{"description": []string{}}},
				"expected.description names no description",
			},
			"a list holding a number": {
				map[string]any{"description": "D6", "expected": map[string]any{"description": []any{"D5", 1}}},
				"expected.description is the description an edit started from, a string, or a list",
			},
			"a list holding a null": {
				map[string]any{"description": "D6", "expected": map[string]any{"description": []any{nil}}},
				"expected.description is the description an edit started from, a string, or a list",
			},
			"a list holding a null beside her texts": {
				map[string]any{"description": "D6", "expected": map[string]any{"description": []any{"D5", nil, "D4"}}},
				"expected.description is the description an edit started from, a string, or a list",
			},
			"a title list holding a null": {
				map[string]any{"title": "Ship", "expected": map[string]any{"title": []any{nil, "Ship it"}}},
				"expected.title is the title an edit started from, a string, or a list",
			},
			"a number": {
				map[string]any{"title": "Ship", "expected": map[string]any{"title": 7}},
				"expected.title is the title an edit started from, a string, or a list",
			},
			"a list beside no write of its attribute": {
				map[string]any{"owner": "carol", "expected": map[string]any{"title": []string{"Ship it"}}},
				"this write writes no title",
			},
		} {
			before := readTestPriority(t, handler, id)
			response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/priorities/"+id, test.body, "alice")
			code, text := refusalOf(t, response)
			if response.Code != http.StatusBadRequest || code != apicode.PriorityInput.V1Name() {
				t.Fatalf("%s: status=%d code=%s error=%.300q, want 400 %s", what, response.Code, code, text, apicode.PriorityInput.V1Name())
			}
			if !strings.Contains(text, test.says) {
				t.Fatalf("%s is refused with %q, want it to say %q", what, text, test.says)
			}
			if after := readTestPriority(t, handler, id); after.Title != before.Title ||
				after.Description != before.Description || after.Owner != before.Owner {
				t.Fatalf("%s moved the priority from %+v to %+v", what, before, after)
			}
		}
	})

	t.Run("an expected beside no write of its attribute is refused", func(t *testing.T) {
		for name, body := range map[string]map[string]any{
			"title":       {"owner": "carol", "expected": map[string]any{"title": "Ship it"}},
			"description": {"title": "Ship it now", "expected": map[string]any{"description": "Alice's reasons"}},
		} {
			before := readTestPriority(t, handler, id)
			response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/priorities/"+id, body, "alice")
			code, text := refusalOf(t, response)
			if response.Code != http.StatusBadRequest || code != apicode.PriorityInput.V1Name() {
				t.Fatalf("expected.%s with no %s written: status=%d code=%s error=%.300q, want 400 %s",
					name, name, response.Code, code, text, apicode.PriorityInput.V1Name())
			}
			if !strings.Contains(text, "expected."+name) || !strings.Contains(text, "writes no "+name) {
				t.Fatalf("expected.%s with no %s written is refused with %q, want it to say the write writes no %s",
					name, name, text, name)
			}
			if after := readTestPriority(t, handler, id); after.Title != before.Title ||
				after.Description != before.Description || after.Owner != before.Owner {
				t.Fatalf("the refused write moved the priority from %+v to %+v", before, after)
			}
		}
		missing := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/priorities/no-such-priority",
			map[string]any{"title": "Anything", "expected": map[string]any{"title": "Nothing"}}, "alice")
		if code, text := refusalOf(t, missing); missing.Code != http.StatusNotFound || code != apicode.PriorityNotFound.V1Name() {
			t.Fatalf("an expected on an id no priority carries: status=%d code=%s error=%q, want 404 %s",
				missing.Code, code, text, apicode.PriorityNotFound.V1Name())
		}
	})

	t.Run("a list holding a null does not reach an empty description; a bare null or no expected is no precondition", func(t *testing.T) {
		const empty = "unwritten-description"
		createTestPriority(t, handler, map[string]any{"id": empty, "title": "No description yet"}, "alice")
		if stored := readTestPriority(t, handler, empty).Description; stored != "" {
			t.Fatalf("the new priority's description is %q, want it empty", stored)
		}
		for _, test := range []struct {
			what string
			over any
		}{
			{"a list holding a null", []any{nil}},
			{"a list holding a null beside a text", []any{"Never stored", nil}},
			{"a list of two nulls", []any{nil, nil}},
		} {
			body := map[string]any{
				"description": "Written by a stranger",
				"expected":    map[string]any{"description": test.over},
			}
			response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/priorities/"+empty, body, "bob")
			code, text := refusalOf(t, response)
			if response.Code != http.StatusBadRequest || code != apicode.PriorityInput.V1Name() {
				t.Fatalf("%s: status=%d code=%s error=%.300q, want 400 %s",
					test.what, response.Code, code, text, apicode.PriorityInput.V1Name())
			}
			if stored := readTestPriority(t, handler, empty).Description; stored != "" {
				t.Fatalf("%s wrote %q over the empty description", test.what, stored)
			}
		}
		written := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/priorities/"+empty,
			map[string]any{"description": "Written by a reader", "expected": map[string]any{"description": []any{""}}}, "bob")
		if code, text := refusalOf(t, written); written.Code != http.StatusOK {
			t.Fatalf("a write naming the empty description it read: status=%d code=%s error=%.300q, want 200",
				written.Code, code, text)
		}
		if stored := readTestPriority(t, handler, empty).Description; stored != "Written by a reader" {
			t.Fatalf("the description is %q after the write that named it, want it written", stored)
		}
		for _, test := range []struct {
			what string
			body map[string]any
			text string
		}{
			{"a bare null", map[string]any{"description": "Over a bare null", "expected": map[string]any{"description": nil}}, "Over a bare null"},
			{"no expected", map[string]any{"description": "Over no expected"}, "Over no expected"},
		} {
			response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/priorities/"+empty, test.body, "carol")
			if code, text := refusalOf(t, response); response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d code=%s error=%.300q, want 200: it names no precondition",
					test.what, response.Code, code, text)
			}
			if stored := readTestPriority(t, handler, empty).Description; stored != test.text {
				t.Fatalf("%s left the description %q, want it written as %q", test.what, stored, test.text)
			}
		}
	})

	t.Run("two writes from one value do not both land", func(t *testing.T) {
		from := readTestPriority(t, handler, id).Title
		acts, events := len(readPriorityHistory(t, handler, id)), priorityUpdates(t)
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that holds the row: %v", err)
		}
		release := sync.OnceFunc(func() { _ = holder.Rollback(ctx) })
		if _, err := holder.Exec(ctx, `select 1 from priority_nodes where kind = $1 and id = $2 for update`,
			prioritystore.KindPriority, id); err != nil {
			release()
			t.Fatalf("hold the priority's row: %v", err)
		}
		titles := []string{"Ship it from Alice", "Ship it from Bob"}
		logins := []string{"alice", "bob"}
		responses := make([]*httptest.ResponseRecorder, len(titles))
		var writes sync.WaitGroup
		testcleanup.Add(t, func() {
			release()
			writes.Wait()
		})
		for index, title := range titles {
			writes.Go(func() {
				responses[index] = dispatchRequest(t, handler, http.MethodPatch, "/api/v1/priorities/"+id,
					map[string]any{"title": title, "expected": map[string]any{"title": from}}, logins[index])
			})
		}
		testwait.Until(t, fmt.Sprintf("the %d writes to wait on the priority's row (the count of backends waiting on a lock with a statement of priority_nodes)", len(titles)), func() (int, bool) {
			waiting, err := storetest.CountLockWaits(ctx, database, "%priority_nodes%")
			if err != nil {
				t.Fatalf("read the writes waiting on the row: %v", err)
			}
			return waiting, waiting == len(titles)
		})
		release()
		writes.Wait()

		winner := -1
		for index, response := range responses {
			if response.Code == http.StatusOK {
				if winner >= 0 {
					t.Fatalf("both writes from the title %q landed: %s and %s", from,
						responses[winner].Body.String(), response.Body.String())
				}
				winner = index
			}
		}
		if winner < 0 {
			t.Fatalf("neither write from the title %q landed: %s and %s", from,
				responses[0].Body.String(), responses[1].Body.String())
		}
		loser := responses[1-winner]
		code, text := refusalOf(t, loser)
		if loser.Code != http.StatusConflict || code != apicode.PriorityChanged.V1Name() {
			t.Fatalf("the second write: status=%d code=%s error=%q, want 409 %s", loser.Code, code, text, apicode.PriorityChanged.V1Name())
		}
		if want := `title is now "` + titles[winner] + `"`; !strings.Contains(text, want) {
			t.Fatalf("the second write is refused with %q, want it to name %s", text, want)
		}
		if got := readTestPriority(t, handler, id).Title; got != titles[winner] {
			t.Fatalf("the title reads %q, want %q, which the write that landed wrote", got, titles[winner])
		}
		if got := len(readPriorityHistory(t, handler, id)); got != acts+1 {
			t.Fatalf("the two writes left %d acts in the history, want the %d it held and one more", got, acts)
		}
		if got := priorityUpdates(t); got != events+1 {
			t.Fatalf("the two writes appended %d priority.updated events, want one", got-events)
		}
	})
}
