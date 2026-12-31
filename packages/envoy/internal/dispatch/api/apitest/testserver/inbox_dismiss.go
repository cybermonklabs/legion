//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SeenRepliesOf(t *testing.T, database *store.Store, login string, rows []string) map[string]any {
	t.Helper()
	ctx := context.Background()
	threads := []string{}
	for _, row := range rows {
		if thread, isReply := strings.CutPrefix(row, inbox.InboxDismissReplyPrefixForTest); isReply {
			threads = append(threads, thread)
		}
	}
	versions := map[string]int64{}
	if len(threads) > 0 {
		read, err := database.Pool.Query(ctx, apitest.SeenReplyVersions, login, threads)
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
			versions[inbox.InboxDismissReplyPrefixForTest+thread] = version
		}
		if err := read.Err(); err != nil {
			t.Fatalf("read the versions of %v: %v", threads, err)
		}
	}
	seen := map[string]any{}
	for _, row := range rows {
		if root, isAgent := strings.CutPrefix(row, inbox.InboxDismissAgentPrefixForTest); isAgent {
			var newest string
			unread := []string{}
			if err := database.Pool.QueryRow(ctx, apitest.SeenAgentDrawn, login, login, root).
				Scan(&newest, &unread); err != nil {
				t.Fatalf("read what the page drew in %s: %v", root, err)
			}
			seen[row] = map[string]any{"newest_reply": newest, "unread_replies": unread}
			continue
		}
		seen[row] = map[string]any{"version": versions[row]}
	}
	return seen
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
