//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() { registerEngineContractCase("hold-control", testEngineHoldControl) }

const (
	engineHoldSetting = "DISPATCH_TEST_HOLD_PUBLISH_TYPES=issue.updated"
	engineLoseSetting = "DISPATCH_TEST_LOSE_ANSWER_KINDS=architect_authority"
)

func testEngineHoldControl(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_TEST_HOOKS=1", engineHoldSetting, engineLoseSetting)
	tap := r.startTap(false)
	issue := createScratchDispatchIssue(t, d.base)
	subject := "notifications.dispatch.issue.LEGION." + issue + ".issue.updated"
	tap.await("notifications.dispatch.issue.LEGION."+issue+".issue.created", "")

	ctx, cancel := replyContext(t)
	defer cancel()
	db, err := pgx.Connect(ctx, d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)

	update := func(title string) string {
		t.Helper()
		status, answer := dispatchAnswerAs(t, d.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"title": title}, asPerson)
		if status != http.StatusOK {
			t.Fatalf("update %s: HTTP %d: %s", issue, status, answer)
		}
		var id int64
		if err := db.QueryRow(ctx, `select id from events where issue_key = $1 and type = 'issue.updated' and payload->>'title' = $2`, issue, title).Scan(&id); err != nil {
			t.Fatalf("read committed update %s: %v", title, err)
		}
		return fmt.Sprintf("dispatch-%d", id)
	}

	heldID := update("held across restart")
	if testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return tap.count(subject, heldID) > 0 }) {
		t.Fatalf("hold-control: %s arrived on %s with both test settings enabled, before restart", heldID, subject)
	}
	var pending bool
	if err := db.QueryRow(ctx, `select published_at is null and attempt_count = 0 and next_attempt_at is null from events where 'dispatch-' || id = $1`, heldID).Scan(&pending); err != nil || !pending {
		t.Fatalf("held update %s is not untouched in the outbox: pending=%t, err=%v", heldID, pending, err)
	}

	r.restartDispatch()
	tap.await(subject, heldID)
	r.restartDispatch(engineHoldSetting, engineLoseSetting)
	ungatedID := update("published without the test gate")
	tap.await(subject, ungatedID)
	if n := tap.count(subject, heldID); n != 1 {
		t.Fatalf("%s reached %s %d times after both restarts, want 1", heldID, subject, n)
	}
	if n := tap.count(subject, ungatedID); n != 1 {
		t.Fatalf("%s reached %s %d times with no gate, want 1", ungatedID, subject, n)
	}
	t.Logf("hold-control: %s stayed pending for 10s, arrived once after restart; %s arrived with the gate unset", heldID, ungatedID)
}
