package oauthstore_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func namedRequest(t testing.TB, s *oauthstore.Store, id, scope, person string, projects ...string) *oauth2.Request {
	t.Helper()
	request := exchangeRequest(t, s, id)
	request.SetRequestedScopes([]string{scope})
	request.GrantedScope = oauth2.Arguments{scope}
	session := request.Session.(*oauthstore.ExchangeSession)
	session.JWKThumbprint = "thumbprint-" + id
	session.SetClaims(oauthwire.Claims{Session: "session-" + id, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects})
	return request
}

func waitsForALock(t *testing.T, pool *pgxpool.Pool, what string, done <-chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what+" to wait for a lock", what, done, func() (int, bool) {
		var waiting int
		if err := pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
}

func TestATokenInTheMakingEndsWithTheLoss(t *testing.T) {
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, testwait.Context(t))
	trade, err := s.BeginTX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Rollback(trade) }()
	if err := s.HoldAccess(trade, "ada@example.com", []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- s.EndLost(ctx, []wire.AccessLoss{{ID: uuid.NewString(), Project: "ACME"}}) }()
	waitsForALock(t, pool, "the loss", ended)
	if err := s.CreateAccessTokenSession(trade, "in-the-making", namedRequest(t, s, "in-the-making", oauthwire.Scope, "ada@example.com", "ACME")); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(trade); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the loss to end the tokens", ended); err != nil {
		t.Fatal(err)
	}
	var active bool
	if err := pool.QueryRow(ctx, `select active from oauth_access_tokens where signature = 'in-the-making'`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if ends, err := s.UnwrittenEnds(ctx); active || err != nil || len(ends) != 1 || !slices.Equal(ends[0].Tokens, []string{"in-the-making"}) {
		t.Errorf("the token whose trade the loss waited for is live: %t, and the tokens to cut are %v (%v); want it ended and named", active, ends, err)
	}
}

func TestALossReadsNoExpiredToken(t *testing.T) {
	pool := poolWith(t, storetest.URL(t), oneConnection)
	tables := slices.DeleteFunc(sweptTables(), func(x sweptTable) bool { return x.what != "access tokens" && x.what != "narrowed access tokens" })
	for _, x := range tables {
		execute(t, pool, `alter table `+x.name+` set (autovacuum_enabled = false)`)
		x.add(t, pool, "live-", stillLive, 20)
		execute(t, pool, `analyze `+x.name)
	}
	if err := oauthstore.New(pool).EndLost(t.Context(), []wire.AccessLoss{{ID: uuid.NewString(), Project: "ACME"}}); err != nil {
		t.Fatal(err)
	}
	for _, x := range tables {
		x.add(t, pool, "spent-", "now() - interval '1 hour'", 20000)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	execute(t, tx, oauthstore.LossPlans)
	for _, statement := range oauthstore.EndLostStatements() {
		if handled := rowsHandled(t, tx, statement, []string{uuid.NewString()}, []string{""}, []string{"ACME"}); handled > 1000 {
			t.Errorf("beside 20000 expired tokens and 20 live ones a loss handled %.0f rows, want at most 1000: %s", handled, statement)
		}
	}
}

func TestEveryDoorHoldsItsCounts(t *testing.T) {
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, testwait.Context(t))
	credential := newCredential(t, pool)
	grant := func() oauthstore.MintedGrant {
		g := resultGrant(uuid.NewString(), time.Now().Add(time.Hour))
		g.Claims.Projects = []string{"ACME", "OTHER"}
		return g
	}
	store := func(id, scope string) func(context.Context) error {
		return func(ctx context.Context) error {
			return s.CreateAccessTokenSession(ctx, id, namedRequest(t, s, id, scope, "ada@example.com", "ACME", "OTHER"))
		}
	}
	for _, door := range []struct {
		name  string
		store func(context.Context) error
	}{
		{"a token", store("ordinary", oauthwire.Scope)},
		{"a read token", store("narrowed", oauthwire.ScopeRead)},
		{"a result grant", func(ctx context.Context) error { return s.CreateResultGrant(ctx, grant()) }},
		{"an approve grant", func(ctx context.Context) error {
			_, err := s.CreateApproveGrant(ctx, grant(), credential, uuid.NewString())
			return err
		}},
	} {
		for _, lost := range []accesscount.Name{accesscount.Person("ada@example.com"), accesscount.Project("ACME"), accesscount.Project("OTHER")} {
			t.Run(door.name+" and a loss of "+lost.Name, func(t *testing.T) {
				trade, err := s.BeginTX(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = s.Rollback(trade) }()
				if err := door.store(trade); err != nil {
					t.Fatal(err)
				}
				raised := make(chan error, 1)
				go func() {
					raised <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return accesscount.Raise(ctx, tx, []accesscount.Name{lost}) })
				}()
				waitsForALock(t, pool, "the loss", raised)
				if err := s.Rollback(trade); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the loss", raised); err != nil {
					t.Error(err)
				}
			})
		}
	}
}
