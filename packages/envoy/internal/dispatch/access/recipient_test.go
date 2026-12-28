package access

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestRecipientMayReadUsesTheReceivingCredentialAndEveryProject(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	for _, row := range []struct {
		name     string
		actor    model.Actor
		projects []string
		parties  []string
		want     bool
	}{
		{"visible private", RecipientActor("s1", carol, []string{"PRIV"}, true, ""), []string{"PRIV"}, nil, true},
		{"narrowed credential", RecipientActor("s1", carol, nil, true, ""), []string{"PRIV"}, nil, false},
		{"revoked person", RecipientActor("s1", alice, []string{"PRIV"}, true, ""), []string{"PRIV"}, nil, false},
		{"two projects visible", RecipientActor("s1", olga, []string{"PRIV", "OTHER"}, true, ""), []string{"PRIV", "OTHER"}, nil, true},
		{"hidden copied second project", RecipientActor("s1", carol, []string{"PRIV", "OTHER"}, true, ""), []string{"PRIV", "OTHER"}, nil, false},
		{"unknown project fails closed", RecipientActor("s1", carol, []string{"PRIV"}, true, ""), []string{"MISSING"}, nil, false},
		{"full member reads no-project item", RecipientActor("s1", alice, nil, true, ""), nil, nil, true},
		{"limited party reads no-project item", RecipientActor("s1", bob, []string{"PRIV"}, false, "PRIV"), nil, []string{"person:" + bob}, true},
		{"limited party case-normalized", RecipientActor("s1", bob, []string{"PRIV"}, false, "PRIV"), nil, []string{"person:BOB@OTHER.EXAMPLE"}, true},
		{"limited nonparty withheld on no-project item", RecipientActor("s1", bob, []string{"PRIV"}, false, "PRIV"), nil, []string{"person:" + carol}, false},
		{"session name is not a party", RecipientActor("shared", bob, []string{"PRIV"}, false, "PRIV"), nil, []string{"session:shared"}, false},
		{"limited member public project needs listing when listed", RecipientActor("s1", bob, []string{"PRIV"}, false, "PRIV"), []string{"PUB"}, nil, false},
		{"personless broker credential sees listed private", RecipientActor("s1", "", []string{"PRIV"}, true, "PRIV"), []string{"PRIV"}, nil, true},
		{"personless broker credential withheld on unlisted private", RecipientActor("s1", "", []string{"PUB"}, true, ""), []string{"PRIV"}, nil, false},
		{"broker unknown person defaults full on public", RecipientActor("s1", newbie, nil, true, ""), []string{"PUB"}, nil, true},
		{"empty project strings ignored when project present", RecipientActor("s1", carol, []string{"PRIV"}, true, ""), []string{"", "PRIV", ""}, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := RecipientMayRead(ctx, database.Pool, row.actor, row.projects, row.parties)
			if err != nil || got != row.want {
				t.Errorf("RecipientMayRead = %t, %v; want %t", got, err, row.want)
			}
		})
	}
	if allowed, err := RecipientMayRead(ctx, database.Pool, model.Actor{Kind: "session", ID: "recorded"}, []string{"PUB"}, nil); allowed || !errors.Is(err, ErrUnresolvedActor) {
		t.Errorf("recorded actor authorized=%t err=%v; want ErrUnresolvedActor", allowed, err)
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
