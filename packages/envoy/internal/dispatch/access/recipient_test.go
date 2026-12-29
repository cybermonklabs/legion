package access

import "testing"

func TestRecipientAccessRequiredTracksCurrentDeployment(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	if required, err := RecipientAccessRequired(ctx, database.Pool); err != nil || !required {
		t.Fatalf("with private projects and restricted person: required=%t err=%v, want true", required, err)
	}
	if _, err := database.Pool.Exec(ctx, `update people set member_kind = 'full' where member_kind = 'restricted'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatal(err)
	}
	if required, err := RecipientAccessRequired(ctx, database.Pool); err != nil || required {
		t.Fatalf("all-public deployment with no restricted person: required=%t err=%v, want false", required, err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		select key, 1, 'preparing', 'alice', now() from projects order by key limit 1`); err != nil {
		t.Fatal(err)
	}
	if required, err := RecipientAccessRequired(ctx, database.Pool); err != nil || !required {
		t.Fatalf("with a project being made private: required=%t err=%v, want true", required, err)
	}
}
