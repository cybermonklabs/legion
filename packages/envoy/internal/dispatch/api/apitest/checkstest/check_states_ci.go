//go:build testhooks

package checkstest

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func DueMarks(t *testing.T, database *store.Store) int {
	t.Helper()
	return apitest.DueCheckStateMarks(t, database)
}

func DueMarksHeld(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where issue_key = $1 and due_at <= now()`, issue).Scan(&count); err != nil {
		t.Fatalf("count the due marks of %s: %v", issue, err)
	}
	return count
}

func WantCISuccess(t *testing.T, what string, events []apitest.CheckStatesEvent, head string) {
	t.Helper()
	apitest.WantEvents(t, what, events, apitest.StateWant{Check: "k3", Head: head, State: "yes", Reason: ""})
	if !slices.Equal(events[0].Payload.Roles, []string{core.CiResultRoleForTest}) || events[0].Payload.CICase != "success" {
		t.Fatalf("%s: k3 at %.6s has roles %v and ci_case %q, want [ci] and success", what, head, events[0].Payload.Roles, events[0].Payload.CICase)
	}
}
