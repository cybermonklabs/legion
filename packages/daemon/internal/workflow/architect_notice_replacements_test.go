package workflow

import (
	"strings"
	"testing"
)

func TestACoreObligationConfigRefusalTellsTheStepOwner(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root, owed := refusedCheckerAtStep2(t, pool)
	notices := noticesOf(t, pool, root.Key, "core-obligation-config")
	if len(notices) != 1 {
		t.Fatalf("configuration refusal notices = %+v; want one for the step owner", notices)
	}
	n := notices[0]
	if n.Obligation == nil || *n.Obligation != owed ||
		!strings.Contains(n.Reason, "role checker, whose model m-b") || !strings.Contains(n.Reason, "`models` setting") {
		t.Fatalf("configuration refusal notice = %+v; want the obligation, the refused role and its unlisted model", n)
	}
	if posts := outboxStrings(t, pool, `select payload->>'body' from outbox where issue = $1 and kind = 'dispatch_message' and payload->>'body' like '%checker%'`, root.Key); len(posts) != 0 {
		t.Fatalf("configuration refusal posted to the issue: %v", posts)
	}
}
