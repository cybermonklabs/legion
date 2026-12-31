package access

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAUseHasToBeRecordedOnlyWhereItsRecordHidesTheAgent: each case that asks for the record has beside it the nearest
// one that does not.
func TestAUseHasToBeRecordedOnlyWhereItsRecordHidesTheAgent(t *testing.T) {
	database := seedAccess(t)
	ctx := context.Background()
	exec := func(statement string, arguments ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`update row_security_switch set turned_on_at = null, seen_at = null`)
	exec(`update people set member_kind = 'full'`)
	exec(`update projects set visibility = case key when 'PRIV' then 'private' else 'public' end`)
	for session, projects := range map[string][]string{"in-pub": {"PUB"}, "in-priv": {"PUB", "PRIV"}} {
		if _, err := store.RecordSessionUse(ctx, database.Pool, store.SessionUse{Session: session, Projects: projects}); err != nil {
			t.Fatalf("record a use of %s: %v", session, err)
		}
	}
	require := func(when, session string, projects []string, want bool) {
		t.Helper()
		if got, err := SessionUseRequired(ctx, database.Pool, session, projects); err != nil || got != want {
			t.Errorf("%s, the use of %s with the projects %v has to be recorded: %t (%v), want %t", when, session, projects, got, err, want)
		}
	}
	const private = "while PRIV is private"
	require(private, "new", nil, false)
	require(private, "new", []string{"PUB"}, false)
	require(private, "new", []string{"PRIV"}, true)
	require(private, "new", []string{"PUB", "PRIV"}, true)
	require(private, "in-pub", []string{"PRIV"}, true)
	require(private, "in-priv", []string{"PRIV"}, false)
	require(private, "in-priv", []string{"PRIV", "GONE"}, true)
	require(private, "new", []string{"GONE"}, true)

	exec(`update projects set visibility = 'public'`)
	require("while every project is public", "new", []string{"PRIV"}, false)
	exec(`update row_security_switch set turned_on_at = now()`)
	require("while row security is on", "in-pub", []string{"PUB"}, true)
	exec(`update row_security_switch set turned_on_at = null`)
	require("once row security is off again", "in-pub", []string{"PUB"}, false)
	exec(`update people set member_kind = 'restricted' where email = 'dave@example.com'`)
	require("while dave is a limited member", "in-pub", []string{"PUB"}, true)
}
