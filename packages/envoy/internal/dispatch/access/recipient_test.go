package access

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestALimitedMemberIsFoundWhateverTheProjectsAre(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	for _, step := range []struct {
		name, sql         string
		limited, required bool
		public            []string
	}{
		{"a limited member and private projects", `select`, true, true, []string{"PUB"}},
		{"private projects alone", `update people set member_kind = 'full'`, false, true, []string{"PUB"}},
		{"neither", `update projects set visibility = 'public'`, false, false, []string{"OTHER", "PRIV", "PUB"}},
		{"a limited member alone", `update people set member_kind = 'restricted' where email = 'bob@other.example'`, true, true, []string{"OTHER", "PRIV", "PUB"}},
	} {
		if _, err := database.Pool.Exec(t.Context(), step.sql); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		limited, err := AnyMemberLimited(t.Context(), database.Pool)
		if err != nil || limited != step.limited {
			t.Errorf("%s: a member is limited = %t, %v; want %t", step.name, limited, err, step.limited)
		}
		required, err := RecipientAccessRequired(t.Context(), database.Pool)
		if err != nil || required != step.required {
			t.Errorf("%s: recipients are judged = %t, %v; want %t", step.name, required, err, step.required)
		}
		nobody, err := RecordedViewer(t.Context(), database.Pool, model.Actor{})
		if err != nil || !nobody.Open || nobody.Restricted || !slices.Equal(nobody.Sees, step.public) {
			t.Errorf("%s: a record that names nobody is read as %+v, %v; want an open viewer of %v", step.name, nobody, err, step.public)
		}
	}
}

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
