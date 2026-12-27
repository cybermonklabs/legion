package projectaccess_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

type lastProjectStanding struct {
	projectaccess.Keeper
	standing store.ProjectStanding
}

func (k *lastProjectStanding) KeepProjectStanding(_ context.Context, _, _ string, standing store.ProjectStanding) error {
	k.standing = standing
	return nil
}

func (k *lastProjectStanding) KeptProjectStanding(context.Context, string, string) (store.ProjectStanding, bool, error) {
	return k.standing, true, nil
}

func TestPublicReadsCurrentAuthorityWhateverAccessRemembers(t *testing.T) {
	dispatch := standIn(t)
	rig := keepingClientOf(dispatch, &lastProjectStanding{})
	orKept := projectaccess.OrKept(t.Context())
	remembered := func(when string) {
		t.Helper()
		if answer, err := rig.client.Access(orKept, "PUB", ""); err != nil || !answer.Public() {
			t.Fatalf("Access(OrKept, PUB) %s = %+v, %v; want the public answer it remembers", when, answer, err)
		}
	}
	remembered("first")

	dispatch.SetRow("PUB", projectaccesstest.Row{Visibility: "private"})
	for name, ctx := range map[string]context.Context{"unmarked": t.Context(), "OrKept": orKept} {
		if public, err := rig.client.Public(ctx, "PUB"); err != nil || public {
			t.Fatalf("Public(%s, PUB) once private = %t, %v; want false", name, public, err)
		}
	}
	remembered("from its cache after Public read private")

	dispatch.SetRow("PUB", projectaccesstest.Row{Visibility: "public"})
	if public, err := rig.client.Public(t.Context(), "PUB"); err != nil || !public {
		t.Fatalf("Public(PUB) once public again = %t, %v; want true", public, err)
	}

	dispatch.SetDown(true)
	rig.clock.advance(projectaccess.CacheTTL)
	remembered("from its kept answer while Dispatch is down")
	for name, ctx := range map[string]context.Context{"unmarked": t.Context(), "OrKept": orKept} {
		if public, err := rig.client.Public(ctx, "PUB"); err == nil || public {
			t.Fatalf("Public(%s, PUB) while Dispatch is down = %t, %v; want an error", name, public, err)
		}
	}
}

func TestPublicTakesOnlyAnExactClassification(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
	}{
		{"another project", 200, `{"project":"OTHER","visibility":"public"}`},
		{"another case of the key", 200, `{"project":"pub","visibility":"public"}`},
		{"no project", 200, `{"visibility":"public"}`},
		{"no visibility", 200, `{"project":"PUB"}`},
		{"unknown visibility", 200, `{"project":"PUB","visibility":"preparing"}`},
		{"a membership answer", 200, `{"project":"PUB","visibility":"public","owner":"carol@example.com"}`},
		{"cut short", 200, `{"project":"PUB","visibility":`},
		{"a second value", 200, `{"project":"PUB","visibility":"public"}{}`},
		{"trailing text", 200, `{"project":"PUB","visibility":"public"}bad`},
		{"null", 200, `null`},
		{"over the size limit", 200, `{"project":"PUB","visibility":"public"}` + strings.Repeat(" ", 64<<10)},
		{"not found", 404, `{"code":"PROJECT_NOT_FOUND"}`},
		{"unreadable database", 503, `{"code":"DATABASE_UNAVAILABLE"}`},
		{"unauthorized", 401, `{"project":"PUB","visibility":"public"}`},
		{"forbidden", 403, `{"project":"PUB","visibility":"public"}`},
		{"another success", 203, `{"project":"PUB","visibility":"public"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			dispatch := standIn(t)
			client := clientOf(dispatch)
			if public, err := client.Public(t.Context(), "PUB"); err != nil || !public {
				t.Fatalf("Public(PUB) before the bad answer = %t, %v; want true", public, err)
			}
			dispatch.SetAnswer(row.status, row.body)
			if public, err := client.Public(t.Context(), "PUB"); err == nil || public {
				t.Fatalf("Public(PUB) = %t, %v; want an error", public, err)
			}
		})
	}
}

func TestPublicMissingIsConfirmedPrivate(t *testing.T) {
	if public, err := clientOf(standIn(t)).Public(t.Context(), "ABSENT"); err != nil || public {
		t.Fatalf("Public(ABSENT) = %t, %v; want confirmed non-public", public, err)
	}
}

func TestPublicSendsTheReplacedAccountToken(t *testing.T) {
	dispatch := standIn(t)
	path := filepath.Join(t.TempDir(), "token")
	account := ciphertoken.NewAccountToken("TEST_ACCOUNT_TOKEN_FILE", path)
	account.TTL = 0
	client := projectaccess.New(dispatch.URL, account, nil)
	for _, row := range []struct {
		token string
		want  bool
	}{{"expired-account-token", false}, {dispatch.Token, true}, {"expired-account-token", false}} {
		replacement := filepath.Join(filepath.Dir(path), "replacement")
		if err := os.WriteFile(replacement, []byte(row.token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		if public, err := client.Public(t.Context(), "PUB"); public != row.want || (err == nil) != row.want {
			t.Fatalf("Public(PUB) with the account token accepted = %t: %t, %v", row.want, public, err)
		}
	}
}
