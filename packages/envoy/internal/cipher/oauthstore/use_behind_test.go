package oauthstore_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheRulesComeOnOnlyWhenNoCredentialIsBeingIssuedWithoutItsNumber(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	holdsOff := func(want bool) context.Context {
		t.Helper()
		tx, err := s.BeginTX(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Rollback(tx) })
		if off, err := s.HoldRulesOff(tx); err != nil || off != want {
			t.Fatalf("the transaction holds the rules off = %t, %v; want %t", off, err, want)
		}
		return tx
	}
	answersOn := func(want bool) {
		t.Helper()
		confirmUsePage(t, s, true)
		if on, err := s.SessionUsesEffectiveOn(t.Context()); err != nil || on != want {
			t.Fatalf("after Dispatch's answer the rules are on = %t, %v; want %t", on, err, want)
		}
	}
	issuing := holdsOff(true)
	answersOn(false)
	if err := s.Commit(issuing); err != nil {
		t.Fatal(err)
	}
	turning, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer turning.Rollback(context.Background())
	if _, err := turning.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended('oauth row rules',0::bigint))`); err != nil {
		t.Fatal(err)
	}
	holdsOff(false)
	if err := turning.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	answersOn(true)
	holdsOff(false)
}

func TestWhileAUseHasNoNumberNoMessageNamesTheRulesAndItsSessionGetsNoSeal(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	confirmUsePage(t, s, false)
	storeToken(t, pool, accessTokens, "behind", `{"session":{"extra":{"session":"behind"}}}`)
	exchanges := func(names bool, sealed ...string) {
		t.Helper()
		batch, err := s.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if named := batch.Request.KnewEffectiveOn != nil; named != names {
			t.Errorf("the message names the row rules = %t, want %t", named, names)
		}
		off := false
		answer := useAnswer(batch, &off)
		answer.SessionsToSeal = []string{"behind", "complete"}
		if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
			t.Fatal(err)
		}
		rows, err := pool.Query(t.Context(), `select distinct session from oauth_token_facts where kind='sealed' order by session`)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(got, sealed) {
			t.Errorf("the sessions %q have their seal, %v; want %q", got, err, sealed)
		}
	}
	exchanges(false, "complete")
	numberUses(t, s)
	exchanges(true, "behind", "complete")
}
