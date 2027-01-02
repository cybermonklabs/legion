//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SeenRepliesOf(t *testing.T, database *store.Store, login string, rows []string) map[string]any {
	t.Helper()
	threads := []string{}
	for _, row := range rows {
		if thread, isReply := strings.CutPrefix(row, inbox.InboxDismissReplyPrefixForTest); isReply {
			threads = append(threads, thread)
		}
	}
	versions := seenVersions(t, database, login, threads)
	seen := map[string]any{}
	for _, row := range rows {
		if root, isAgent := strings.CutPrefix(row, inbox.InboxDismissAgentPrefixForTest); isAgent {
			seen[row] = seenAgentReplies(t, database, login, root)
			continue
		}
		seen[row] = map[string]any{"version": versions[strings.TrimPrefix(row, inbox.InboxDismissReplyPrefixForTest)]}
	}
	return seen
}

func seenVersions(t *testing.T, database *store.Store, login string, threads []string) map[string]int64 {
	t.Helper()
	versions := map[string]int64{}
	if len(threads) == 0 {
		return versions
	}
	read, err := database.Pool.Query(context.Background(), apitest.SeenReplyVersions, login, threads)
	if err != nil {
		t.Fatalf("read the versions of %v: %v", threads, err)
	}
	defer read.Close()
	for read.Next() {
		var thread string
		var version int64
		if err := read.Scan(&thread, &version); err != nil {
			t.Fatalf("scan a thread's version: %v", err)
		}
		versions[thread] = version
	}
	if err := read.Err(); err != nil {
		t.Fatalf("read the versions of %v: %v", threads, err)
	}
	return versions
}

func seenAgentReplies(t *testing.T, database *store.Store, login, root string) map[string]any {
	t.Helper()
	var newest string
	unread := []string{}
	if err := database.Pool.QueryRow(context.Background(), apitest.SeenAgentDrawn, login, login, root).
		Scan(&newest, &unread); err != nil {
		t.Fatalf("read what the page drew in %s: %v", root, err)
	}
	return map[string]any{"newest_reply": newest, "unread_replies": unread}
}

// DismissItemsV2 are the items of PATCH /api/v2/me/marks that dismiss marked, each with what a page
// drew of it now.
func DismissItemsV2(t *testing.T, database *store.Store, login string, marked ...apitest.MarkedV2) []map[string]any {
	t.Helper()
	threads := []string{}
	for _, mark := range marked {
		if mark.Kind == "thread" {
			threads = append(threads, mark.ID)
		}
	}
	versions := seenVersions(t, database, login, threads)
	items := make([]map[string]any, len(marked))
	for index, mark := range marked {
		item := map[string]any{"version": versions[mark.ID]}
		if mark.Kind == "message" {
			item = seenAgentReplies(t, database, login, mark.ID)
		}
		item["kind"], item["id"], item["dismissed"] = mark.Kind, mark.ID, true
		items[index] = item
	}
	return items
}

func DismissBodyV2(t *testing.T, database *store.Store, login string, marked ...apitest.MarkedV2) map[string]any {
	t.Helper()
	return map[string]any{"items": DismissItemsV2(t, database, login, marked...)}
}

func DismissV2(t *testing.T, handler http.Handler, database *store.Store, login string, marked ...apitest.MarkedV2) int {
	t.Helper()
	response := apitest.PatchMarksV2(t, handler, login, DismissBodyV2(t, database, login, marked...))
	if response.Code != http.StatusOK {
		t.Fatalf("dismiss %v: status=%d body=%s", marked, response.Code, response.Body.String())
	}
	return apitest.MarksUpdatedV2(t, response)
}

func MuteBodyV2(t *testing.T, database *store.Store, login string, threads ...string) map[string]any {
	t.Helper()
	versions := seenVersions(t, database, login, threads)
	items := make([]map[string]any, len(threads))
	for index, thread := range threads {
		items[index] = map[string]any{"kind": "thread", "id": thread, "muted": true, "version": versions[thread]}
	}
	return map[string]any{"items": items}
}

func DismissBody(t *testing.T, database *store.Store, login string, rows []string) map[string]any {
	t.Helper()
	return map[string]any{"threads": rows, "seen_replies": SeenRepliesOf(t, database, login, rows)}
}

func DismissRows(t *testing.T, handler http.Handler, database *store.Store, login string, rows ...string) int {
	t.Helper()
	response := apitest.PostInboxDismiss(t, handler, login, DismissBody(t, database, login, rows))
	if response.Code != http.StatusOK {
		t.Fatalf("dismiss %v: status=%d body=%s", rows, response.Code, response.Body.String())
	}
	return apitest.DismissedBy(t, response)
}
