package oauth_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func recordedUse(t *testing.T, pool *pgxpool.Pool, want oauthwire.Introspection) *oauthwire.SessionUse {
	t.Helper()
	if _, err := oauthstore.New(pool).NumberUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(t.Context(), `select distinct payload - 'number' - 'first_token_at' - 'project_scope'
		from oauth_token_facts where session = $1 and kind = 'use'`, want.Session)
	if err != nil {
		t.Fatalf("read the uses recorded for %s: %v", want.Session, err)
	}
	use, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[oauthwire.NumberedUse])
	if err != nil {
		t.Fatalf("the record holds no single use for %s: %v", want.Session, err)
	}
	return &oauthwire.SessionUse{
		Session: use.Session, Principal: use.Principal, Person: use.Person, Service: use.Service, HeldFor: use.HeldFor,
		ProjectScope: &want.ProjectScope, Projects: use.Projects,
	}
}

func requireRecordedUse(t *testing.T, pool *pgxpool.Pool, answer oauthwire.Introspection) {
	t.Helper()
	if want := recordedUse(t, pool, answer); !reflect.DeepEqual(answer.SessionUse, want) {
		t.Errorf("the answer carries the use %s, want the recorded %s", useJSON(t, answer.SessionUse), useJSON(t, want))
	}
}

func useJSON(t *testing.T, use *oauthwire.SessionUse) string {
	t.Helper()
	raw, err := json.Marshal(use)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestATokensUseNamesItsHolderOnlyWhereItIsHeldForOne(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	t.Run("held for the person who enrolled the box's key", func(t *testing.T) {
		const session = "box-session"
		box := newKey(t)
		f.enrolsBox(t, box, session)
		answer := f.introspected(t, f.exchanged(t, f.boxTrade(t, signInMachine, session), box))
		requireRecordedUse(t, f.pool, answer)
		if use := answer.SessionUse; use == nil || use.HeldFor == nil || *use.HeldFor != person || use.Person == nil || *use.Person != "" || use.Projects == nil || len(*use.Projects) != 0 {
			t.Errorf("the box's token carries the use %s, want it held for %s, naming no person and an explicit empty list of projects", useJSON(t, use), person)
		}
	})
	t.Run("held for nobody", func(t *testing.T) {
		f := newExchangeFixture(t, func(*oauth.Config) {})
		const session = "implementer-g1"
		f.registers(t, account, "pod-uid-1", session)
		answer := f.introspected(t, f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t)))
		requireRecordedUse(t, f.pool, answer)
		if use := answer.SessionUse; use == nil || use.HeldFor != nil {
			t.Errorf("the pod's token carries the use %s, want held_for null: no holder is not an empty holder", useJSON(t, use))
		}
	})
}

func TestATokensUseNamesItsPrincipalAndNotItsSubject(t *testing.T) {
	t.Parallel()
	t.Run("a grant's token, whose claims hold no list of projects", func(t *testing.T) {
		t.Parallel()
		f := newExchangeFixture(t, func(*oauth.Config) {})
		grant := mintedGrant("test-scope", time.Now().Add(15*time.Minute))
		grant.Principal = exchange.PersonPrincipal(person)
		minted, err := f.provider.MintGrantToken(t.Context(), grant, thumbprint(t, newKey(t)))
		if err != nil {
			t.Fatalf("MintGrantToken: %v", err)
		}
		answer := f.introspected(t, minted)
		requireRecordedUse(t, f.pool, answer)
		if use := answer.SessionUse; use == nil || use.Principal == nil || *use.Principal != grant.Principal || use.Projects != nil {
			t.Errorf("the grant's token of the subject %s carries the use %s, want the principal %s and projects null", grant.Subject, useJSON(t, use), grant.Principal)
		}
	})
	t.Run("a delegated token, whose subject is its session", func(t *testing.T) {
		t.Parallel()
		f := ciphertest.NewDelegationRig(t)
		if f.Response.Status != http.StatusOK || f.Response.AccessToken == "" {
			t.Fatalf("the delegation = %d %s, want a delegated token", f.Response.Status, f.Response.Body)
		}
		var answer oauthwire.Introspection
		if err := json.Unmarshal(f.Broker.RawIntrospect(t, f.Response.AccessToken), &answer); err != nil {
			t.Fatal(err)
		}
		requireRecordedUse(t, f.Broker.Store.Pool, answer)
		want := kubernetes.Principal(ciphertest.DelegationAccount)
		if use := answer.SessionUse; use == nil || use.Principal == nil || *use.Principal != want || answer.Subject != f.Subject.Session {
			t.Errorf("the delegated token of the subject %s carries the use %s, want the subject %s and the principal %s", answer.Subject, useJSON(t, use), f.Subject.Session, want)
		}
	})
}

func TestATokenOfABuildThatStoredNoServiceSaysThatNothingIsKnownOfIt(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	const session = "older-build"
	f.registers(t, account, "older-pod", session)
	token := f.exchanged(t, exchangeForm(f.podToken(t, "older-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t))
	if use := f.introspected(t, token).SessionUse; use == nil || use.Service == nil || *use.Service != "" {
		t.Fatalf("a token that names no service carries the use %s, want an explicit empty service", useJSON(t, use))
	}
	if _, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set request = request #- '{session,extra,service}' where request #>> '{session,extra,session}' = $1`, session); err != nil {
		t.Fatal(err)
	}
	if use := f.introspected(t, token).SessionUse; use == nil || use.Service != nil || use.Person == nil || *use.Person != person {
		t.Errorf("a stored token without the claim carries the use %s, want service null and its other facts", useJSON(t, use))
	}
}

func TestATokenThatNamesNoSessionCarriesNoUse(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	answer := f.introspected(t, f.devBoxToken(t, newKey(t), person))
	if !answer.Active || answer.Session != "" || answer.SessionUse != nil {
		t.Fatalf("a machine login's own token answers %+v, want it live, naming no session and carrying no use", answer)
	}
}
