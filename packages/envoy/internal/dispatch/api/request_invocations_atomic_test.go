package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestInvocationFirstDigestAndStepClaimRollBackTogether(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "INVTX", "Invocation claim transaction")
	if _, err := database.Pool.Exec(t.Context(), `create function refuse_invocation_membership() returns trigger language plpgsql as $$
	begin
		raise exception 'membership rejected';
	end
	$$;
	create trigger refuse_invocation_membership before insert on request_invocation_steps for each row execute function refuse_invocation_membership()`); err != nil {
		t.Fatal(err)
	}
	target := "/api/v2/issues/" + issue + "/comments"
	body := map[string]any{"body": "The atomic first step"}
	first := invocationRequest(t, handler, http.MethodPost, target, body, "alice", "atomic-first", strings.Repeat("a", 64), "note")
	if first.Code != http.StatusInternalServerError {
		t.Fatalf("membership failure: %d %s, want 500", first.Code, first.Body)
	}
	if countRows(t, database, `select count(*) from request_invocations where invocation_id = 'atomic-first'`) != 0 ||
		countRows(t, database, `select count(*) from request_keys`) != 0 ||
		countRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 0 {
		t.Fatal("failed first-step membership left an invocation binding, key claim or comment")
	}
	if _, err := database.Pool.Exec(t.Context(), `drop trigger refuse_invocation_membership on request_invocation_steps; drop function refuse_invocation_membership()`); err != nil {
		t.Fatal(err)
	}
	again := invocationRequest(t, handler, http.MethodPost, target, body, "alice", "atomic-first", strings.Repeat("b", 64), "note")
	if again.Code != http.StatusCreated || replayed(again) {
		t.Fatalf("first step after the rolled-back bind: %d %s, want fresh201 with the other digest", again.Code, again.Body)
	}
}
