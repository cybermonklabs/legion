package oauthstore_test

import (
	"context"
	"slices"
	"strings"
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

func namedRequest(t *testing.T, s *oauthstore.Store, id, scope, person string, projects ...string) *oauth2.Request {
	t.Helper()
	return claimsRequest(t, s, id, scope, oauthwire.Claims{Person: person, Projects: projects})
}

func claimsRequest(t *testing.T, s *oauthstore.Store, id, scope string, claims oauthwire.Claims) *oauth2.Request {
	t.Helper()
	claims.Session, claims.ProjectScope = "session-"+id, oauthwire.ProjectScopeNamed
	request := exchangeRequest(t, s, id)
	request.SetRequestedScopes([]string{scope})
	request.GrantedScope = oauth2.Arguments{scope}
	session := request.Session.(*oauthstore.ExchangeSession)
	session.JWKThumbprint = "thumbprint-" + id
	session.SetClaims(claims)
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
	const ada = "ada@example.com"
	for _, c := range []struct {
		name   string
		loss   wire.AccessLoss
		claims oauthwire.Claims
	}{
		{"a person's, as a project turns private", wire.AccessLoss{Project: "ACME"}, oauthwire.Claims{Person: ada, Projects: []string{"ACME"}}},
		{"a machine's, as the person it is held for is limited", wire.AccessLoss{Person: ada, Limited: true}, oauthwire.Claims{HeldFor: ada, Projects: []string{"ACME"}}},
	} {
		t.Run(c.name, func(t *testing.T) { endsInTheMaking(t, c.loss, c.claims) })
	}
}

func endsInTheMaking(t *testing.T, loss wire.AccessLoss, claims oauthwire.Claims) {
	t.Helper()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, testwait.Context(t))
	trade, err := s.BeginTX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Rollback(trade) }()
	if err := s.HoldAccess(trade, claims); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	loss.ID = uuid.NewString()
	go func() { ended <- s.EndLost(ctx, []wire.AccessLoss{loss}) }()
	waitsForALock(t, pool, "the loss", ended)
	if err := s.CreateAccessTokenSession(trade, "in-the-making", claimsRequest(t, s, "in-the-making", oauthwire.Scope, claims)); err != nil {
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

func TestAHoldNoteCutsConnectionsAndPreservesTokensAndGrants(t *testing.T) {
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, testwait.Context(t))
	const ada, bob = "ada@example.com", "bob@example.com"
	for _, row := range []struct {
		id, scope string
		claims    oauthwire.Claims
	}{
		{"ada-direct", oauthwire.Scope, oauthwire.Claims{Person: ada}},
		{"ada-machine", oauthwire.ScopeRead, oauthwire.Claims{HeldFor: ada}},
		{"bob-direct", oauthwire.Scope, oauthwire.Claims{Person: bob}},
	} {
		if err := s.CreateAccessTokenSession(ctx, row.id, claimsRequest(t, s, row.id, row.scope, row.claims)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	adaGrant, bobGrant := resultGrant("ada-hold", now.Add(time.Hour)), resultGrant("bob-loss", now.Add(time.Hour))
	bobGrant.Claims.Person = bob
	for _, grant := range []oauthstore.MintedGrant{adaGrant, bobGrant} {
		if err := s.CreateResultGrant(ctx, grant); err != nil {
			t.Fatal(err)
		}
	}
	holdID, lossID := uuid.NewString(), uuid.NewString()
	notes := []wire.AccessLoss{
		{ID: holdID, Person: ada, Held: true, RecordedAt: now},
		{ID: lossID, Person: bob, RecordedAt: now},
	}
	for range 2 {
		if err := s.EndLost(ctx, notes); err != nil {
			t.Fatal(err)
		}
	}

	for _, row := range []struct {
		table, id string
		active    bool
	}{
		{"oauth_access_tokens", "ada-direct", true},
		{"oauth_narrowed_access_tokens", "ada-machine", true},
		{"oauth_access_tokens", "bob-direct", false},
	} {
		var active bool
		if err := pool.QueryRow(ctx, `select active from `+row.table+` where signature = $1`, row.id).Scan(&active); err != nil || active != row.active {
			t.Errorf("%s active = %t, %v, want %t", row.id, active, err, row.active)
		}
	}
	if _, err := s.ResultGrants().MintedByID(ctx, adaGrant.ID); err != nil {
		t.Errorf("the hold removed Ada's live grant: %v", err)
	}
	var bobGrantRemains bool
	if err := pool.QueryRow(ctx, `select exists (select from result_grants where id = $1)`, bobGrant.ID).Scan(&bobGrantRemains); err != nil || bobGrantRemains {
		t.Errorf("Bob's grant remains after the ordinary loss: %t, %v", bobGrantRemains, err)
	}
	adaCount, bobCount := accesscount.Person(ada), accesscount.Person(bob)
	if counts, err := accesscount.Read(ctx, pool, adaCount, bobCount); err != nil || counts[adaCount] != 1 || counts[bobCount] != 1 {
		t.Errorf("a hold and an ordinary loss told twice raise the counts to %v, %v, want one each", counts, err)
	}
	var held bool
	var recorded time.Time
	if err := pool.QueryRow(ctx, `select held, answered_at from person_standing where person = $1`, ada).Scan(&held, &recorded); err != nil || !held || !recorded.Equal(now) {
		t.Errorf("saved standing = held %t at %v, %v, want held at %v", held, recorded, err, now)
	}
	ends, err := s.UnwrittenEnds(ctx)
	if err != nil || len(ends) != 2 {
		t.Fatalf("connection cuts = %v, %v, want one entry per note", ends, err)
	}
	wantCuts := map[string][]string{holdID: {"ada-direct", "ada-machine"}, lossID: {"bob-direct"}}
	for _, end := range ends {
		slices.Sort(end.Tokens)
		if !slices.Equal(end.Tokens, wantCuts[end.Loss]) {
			t.Errorf("tokens named by %s = %v, want %v", end.Loss, end.Tokens, wantCuts[end.Loss])
		}
	}
}

func TestAnInvalidHoldRejectsTheWholeStoreBatch(t *testing.T) {
	s, pool := newStore(t)
	ctx := testwait.Context(t)
	now := time.Now()
	notes := []wire.AccessLoss{
		{ID: uuid.NewString(), Person: "ada@example.com", Held: true, RecordedAt: now},
		{ID: uuid.NewString(), Person: "bob@example.com", Held: true, Limited: true, RecordedAt: now},
	}
	if err := s.EndLost(ctx, notes); err == nil {
		t.Error("EndLost accepted concurrent hold and limited flags, want a batch refusal")
	}
	var losses, holds int
	err := pool.QueryRow(ctx, `select (select count(*) from access_losses), (select count(*) from person_standing)`).Scan(&losses, &holds)
	if err != nil || losses != 0 || holds != 0 {
		t.Fatalf("after EndLost, found %d loss rows and %d standing rows (%v), want both empty", losses, holds, err)
	}
}

func TestALossIsKeptAsTheNoteTellsIt(t *testing.T) {
	s, pool := newStore(t)
	ctx := testwait.Context(t)
	recorded := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	told := []wire.AccessLoss{
		{ID: uuid.NewString(), Person: " Ada@Example.com", Project: "ACME", RecordedAt: recorded},
		{ID: uuid.NewString(), Project: "OTHER", RecordedAt: recorded.Add(time.Second)},
		{ID: uuid.NewString(), Person: "BOB@example.com", Limited: true, RecordedAt: recorded.Add(2 * time.Second)},
	}
	if err := s.EndLost(ctx, told); err != nil {
		t.Fatal(err)
	}
	keeps := func(when string) {
		t.Helper()
		if err := s.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := pool.Query(ctx, `select id::text, person, project, limited, recorded_at from access_losses order by recorded_at`)
		if err != nil {
			t.Fatal(err)
		}
		kept, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (wire.AccessLoss, error) {
			var loss wire.AccessLoss
			err := row.Scan(&loss.ID, &loss.Person, &loss.Project, &loss.Limited, &loss.RecordedAt)
			return loss, err
		})
		if err != nil {
			t.Fatal(err)
		}
		want := slices.Clone(told)
		want[0].Person, want[2].Person = "ada@example.com", "bob@example.com"
		if !slices.EqualFunc(kept, want, func(a, b wire.AccessLoss) bool {
			same := a.RecordedAt.Equal(b.RecordedAt)
			a.RecordedAt, b.RecordedAt = time.Time{}, time.Time{}
			return same && a == b
		}) {
			t.Fatalf("%s the broker keeps the losses %+v, want %+v", when, kept, want)
		}
	}
	keeps("after the note")
	execute(t, pool, `update access_losses set expires_at = expires_at - interval '39 days'`)
	keeps("39 days later")
}

func TestALateNoteIsStillCut(t *testing.T) {
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, testwait.Context(t))
	if err := s.CreateAccessTokenSession(ctx, "late", namedRequest(t, s, "late", oauthwire.Scope, "ada@example.com", "ACME")); err != nil {
		t.Fatal(err)
	}
	if err := s.EndLost(ctx, []wire.AccessLoss{{ID: uuid.NewString(), Project: "ACME", RecordedAt: time.Now().Add(-3 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	if ends, err := s.UnwrittenEnds(ctx); err != nil || len(ends) != 1 || !slices.Equal(ends[0].Tokens, []string{"late"}) {
		t.Errorf("a loss from three hours ago that was told now gives the cut %v (%v), want its token", ends, err)
	}
	execute(t, pool, `update access_losses set received_at = now() - interval '3 hours'`)
	if ends, err := s.UnwrittenEnds(ctx); err != nil || len(ends) != 0 {
		t.Errorf("a loss that was told three hours ago gives the cut %v (%v), want nothing", ends, err)
	}
}

func TestALookReadsNoLossThatIsWritten(t *testing.T) {
	_, pool := newStore(t)
	execute(t, pool, `insert into access_losses (id, project, recorded_at) select gen_random_uuid(), 'ACME', now() from generate_series(1, 20000)`)
	execute(t, pool, `insert into access_losses (id, project, recorded_at, tokens) values (gen_random_uuid(), 'ACME', now(), '{one}')`)
	execute(t, pool, `analyze access_losses`)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if handled := rowsHandled(t, tx, oauthstore.UnwrittenEndsQuery); handled < 1 || handled > 100 {
		t.Errorf("beside 20000 losses whose cuts are written a look handled %.0f rows, want 1 to 100", handled)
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

func TestALossOfAProjectReadsTheKeptAnswersOfThatProjectAlone(t *testing.T) {
	_, pool := newStore(t)
	execute(t, pool, `insert into project_standing (person, project, visibility, visible, asked_at)
		select 'person-' || n % 100, 'P' || n / 100, 'public', true, now() from generate_series(0, 19999) n`)
	execute(t, pool, `analyze project_standing`)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	execute(t, tx, oauthstore.LossPlans)
	if handled := rowsHandled(t, tx, oauthstore.HideLostProjects, []string{""}, []string{"P7"}); handled < 100 || handled > 2000 {
		t.Errorf("beside 19900 kept answers about other projects a loss with 100 of its own handled %.0f rows, want 100 to 2000", handled)
	}
}

func TestOnlyADecisionStoresWhatNamesSomebody(t *testing.T) {
	s, _ := newStore(t)
	pinIssuer(t, s, t.Context())
	undecided, err := s.PinIssuer(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		claims oauthwire.Claims
		stored bool
	}{
		{"a person", oauthwire.Claims{Person: "ada@example.com"}, false},
		{"a person whom it is held for", oauthwire.Claims{HeldFor: "ada@example.com"}, false},
		{"a project", oauthwire.Claims{Service: "example-service", Projects: []string{"ACME"}}, false},
		{"nobody", oauthwire.Claims{Service: "example-service"}, true},
	} {
		grant := resultGrant(uuid.NewString(), time.Now().Add(time.Hour))
		grant.Claims = c.claims
		id := uuid.NewString()
		for what, store := range map[string]func(context.Context) error{
			"a token": func(ctx context.Context) error {
				return s.CreateAccessTokenSession(ctx, id, claimsRequest(t, s, id, oauthwire.Scope, c.claims))
			},
			"a grant": func(ctx context.Context) error { return s.CreateResultGrant(ctx, grant) },
		} {
			if err := store(undecided); (err == nil) != c.stored || !c.stored && !strings.Contains(err.Error(), "outside a decision") {
				t.Errorf("%s that names %s, outside a decision = %v, want it stored: %t", what, c.name, err, c.stored)
			}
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
