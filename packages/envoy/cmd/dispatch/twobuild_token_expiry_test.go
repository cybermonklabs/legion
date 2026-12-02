//go:build twobuild

// The expiry half of the two-build suite (R1 of dispatch://INFRA-7327/spec): a personal token
// the previous build minted before this tree's migration 20261202060032_agent_token_expiry ran, a
// token the previous build mints while this tree serves beside it, and what each build answers a
// token past its expiry (twobuild_harness_test.go holds the harness both builds start with).

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// agentTokenExpiryVersion is this tree's migration that gives each personal token an expiry.
const agentTokenExpiryVersion = 20261202060032

// A token the release before minted keeps working through the rollout and ends 90 days after the
// migration (c-c-expiry's migration clause, and the rollout's): the row's database is migrated by
// the previous build alone, as production's is before the release rolls (previousBuildDatabase).
//
//   - The migration's row: the previous build mints a token of alice's naming no expiry, then this
//     tree boots beside it and migrates. The token's expires_at is 90 days after the migration ran
//     (its schema_migrations applied_at), by the database's arithmetic. Where the previous build
//     already carries the migration, as CI's same-build job pairs, the database held the column
//     before the mint, and the token's expires_at is 90 days after its own created_at instead; the
//     row logs which branch it took.
//   - The rollout's row: with both builds serving, the previous build mints a token naming no
//     expiry, which the column's default gives 90 days after its created_at, and this tree lists it
//     with that expires_at.
//   - The negative control: once SQL moves that token's expiry a minute into the past, this tree
//     answers it 401 TOKEN_EXPIRED, and the previous build, which reads no expires_at, answers it
//     200: the release before serves a token past the expiry it ignores until the rollout ends. A
//     previous build that carries the migration answers 401 TOKEN_EXPIRED too.
func TestATokenTheBaseMintedExpiresNinetyDaysAfterTheHeadsMigration(t *testing.T) {
	build := openPreviousBuild(t)
	builds := &twoBuilds{dispatchPair: newPairOn(t, previousBuildDatabase(t, build)), build: build, binary: cmdtest.Build(t, "envoy-dispatch")}
	ctx := context.Background()
	previous := builds.startPrevious(t, nil)
	var previousKnowsExpiry bool
	if err := builds.database.Pool.QueryRow(ctx, `
		select exists (select 1 from information_schema.columns where table_name = 'agent_tokens' and column_name = 'expires_at')
	`).Scan(&previousKnowsExpiry); err != nil {
		t.Fatalf("read whether the previous build's schema holds expires_at: %v", err)
	}
	mintOn := func(t *testing.T, p *dispatchProcess, name string) twobuildToken {
		t.Helper()
		var minted struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		answer := p.call(t, http.MethodPost, "/api/v1/me/agent-tokens",
			jsonBody(t, map[string]any{"name": name, "scopes": []string{model.ScopePerson}}), http.StatusCreated)
		if err := json.Unmarshal(answer, &minted); err != nil || minted.ID == "" {
			t.Fatalf("decode the token the %s minted: %v: %s", builds.buildName(p), err, answer)
		}
		return twobuildToken{name: name, id: minted.ID, token: minted.Token}
	}
	// stored is a token's created_at and expires_at as its row holds them, and whether the
	// expiry is 90 days after from by the database's arithmetic.
	stored := func(t *testing.T, token twobuildToken, from time.Time) (createdAt, expiresAt time.Time, ninetyDays bool) {
		t.Helper()
		if err := builds.database.Pool.QueryRow(ctx, `
			select created_at, expires_at, expires_at = $2::timestamptz + interval '90 days' from agent_tokens where id = $1
		`, token.id, from).Scan(&createdAt, &expiresAt, &ninetyDays); err != nil {
			t.Fatalf("read the expiry of the token %q: %v", token.name, err)
		}
		return createdAt, expiresAt, ninetyDays
	}
	// listedExpiry is the expires_at this tree lists for token.
	listedExpiry := func(t *testing.T, current *dispatchProcess, token twobuildToken) time.Time {
		t.Helper()
		var listed []struct {
			ID        string    `json:"id"`
			ExpiresAt time.Time `json:"expires_at"`
		}
		getJSON(t, current, "/api/v1/me/agent-tokens", &listed)
		for _, item := range listed {
			if item.ID == token.id {
				return item.ExpiresAt
			}
		}
		t.Fatalf("the %s lists no token %q", builds.currentName(), token.name)
		return time.Time{}
	}

	before := mintOn(t, previous, "minted by the previous build before the migration")
	current := builds.startCurrent(t, nil)
	var applied time.Time
	if err := builds.database.Pool.QueryRow(ctx, `select applied_at from schema_migrations where version = $1`, agentTokenExpiryVersion).Scan(&applied); err != nil {
		t.Fatalf("read when the expiry migration ran: %v", err)
	}

	t.Run("the migration's row", func(t *testing.T) {
		from, what := applied, "the migration ran"
		if previousKnowsExpiry {
			created, _, _ := stored(t, before, time.Time{})
			from, what = created, "its own mint, since the previous build already carries the migration"
			t.Logf("the %s carries the expiry migration, applied at %s, before its mint", builds.previousName(), applied.Format(time.RFC3339Nano))
		} else {
			t.Logf("the %s predates the expiry migration, which this tree applied at %s", builds.previousName(), applied.Format(time.RFC3339Nano))
		}
		_, expiresAt, ninetyDays := stored(t, before, from)
		if !ninetyDays {
			t.Errorf("the token the previous build minted before the migration expires at %s, want 90 days after %s, %s",
				expiresAt.Format(time.RFC3339Nano), what, from.Format(time.RFC3339Nano))
		}
		if listed := listedExpiry(t, current, before); !listed.Equal(expiresAt) {
			t.Errorf("the %s lists expires_at %s, want the %s the row holds", builds.currentName(), listed.Format(time.RFC3339Nano), expiresAt.Format(time.RFC3339Nano))
		}
	})

	during := mintOn(t, previous, "minted by the previous build during the rollout")
	t.Run("the rollout's row", func(t *testing.T) {
		created, _, _ := stored(t, during, time.Time{})
		_, expiresAt, ninetyDays := stored(t, during, created)
		if !ninetyDays {
			t.Errorf("the token the previous build minted during the rollout, at %s, expires at %s, want 90 days after its mint",
				created.Format(time.RFC3339Nano), expiresAt.Format(time.RFC3339Nano))
		}
		if listed := listedExpiry(t, current, during); !listed.Equal(expiresAt) {
			t.Errorf("the %s lists expires_at %s, want the %s the row holds", builds.currentName(), listed.Format(time.RFC3339Nano), expiresAt.Format(time.RFC3339Nano))
		}
	})

	t.Run("the negative control", func(t *testing.T) {
		if _, err := builds.database.Pool.Exec(ctx, `update agent_tokens set expires_at = now() - interval '1 minute' where id = $1`, during.id); err != nil {
			t.Fatalf("move the token's expiry into the past: %v", err)
		}
		bearer := http.Header{"Authorization": {"Bearer " + during.token}}
		if answer := current.send(t, http.MethodGet, "/api/v1/whoami", "", bearer); answer.status != http.StatusUnauthorized || answer.code() != "TOKEN_EXPIRED" {
			t.Errorf("the %s answers a token past its expiry %s, want 401 TOKEN_EXPIRED", builds.currentName(), answer)
		}
		answer := previous.send(t, http.MethodGet, "/api/v1/whoami", "", bearer)
		switch {
		case previousKnowsExpiry && (answer.status != http.StatusUnauthorized || answer.code() != "TOKEN_EXPIRED"):
			t.Errorf("the %s, which carries the expiry, answers a token past its expiry %s, want 401 TOKEN_EXPIRED", builds.previousName(), answer)
		case !previousKnowsExpiry && answer.status != http.StatusOK:
			t.Errorf("the %s, which reads no expires_at, answers a token past its expiry %s, want 200: the release before serves it until the rollout ends", builds.previousName(), answer)
		case !previousKnowsExpiry:
			t.Logf("the %s serves the token past its expiry (200), as a build before the expiry does", builds.previousName())
		}
	})
}

// previousBuildDatabase is a database the previous build alone migrated from empty, as
// production's stands before this tree's release rolls: a clone of a template made once per build
// in the test binary (migrateInOrder with that build alone). The arrival mark a boot of a build
// before the owner lock stamps is cleared, where the build's schema has its table, as laneDatabase
// clears it.
func previousBuildDatabase(t *testing.T, build previousBuild) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, "the previous build alone "+build.dir, func(url string) error {
		migrateInOrder(t, url, build.path("envoy-dispatch"))
		ctx := context.Background()
		config, err := store.ConnConfig(url)
		if err != nil {
			return err
		}
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		_, err = conn.Exec(ctx, `do $$ begin
			if to_regclass('owner_lock_legacy_mark') is not null then delete from owner_lock_legacy_mark; end if;
		end $$`)
		return err
	})
}
