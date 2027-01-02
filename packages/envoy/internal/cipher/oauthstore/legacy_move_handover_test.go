package oauthstore_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

// A legacy agent-sessions pod holds its session name as the shared legacy account. Outside a
// move, the person's own principal, which a person's Engineering pod trades as, takes it only by a
// declared handover.
func TestALegacyPodsSessionNameGoesToItsPersonOnlyByADeclaredHandover(t *testing.T) {
	ctx := context.Background()
	hour := time.Now().Add(time.Hour)
	const (
		session = "01a20000-0000-7000-8000-00000000a917"
		legacy  = "account:system:serviceaccount:agent-sessions:agent-session"
		sami    = "person:sami@theorem.dev"
	)
	for _, c := range []struct {
		name      string
		handovers []oauthstore.SessionHandover
		want      error
	}{
		{name: "no entry", want: oauthstore.ErrSessionHeld},
		{name: "an entry to the person", handovers: []oauthstore.SessionHandover{{Session: session, From: legacy, To: sami}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, pool := newStore(t)
			s.SetSessionHandovers(c.handovers)
			if _, err := s.BindSession(ctx, session, legacy, false, hour); err != nil {
				t.Fatalf("the legacy account claims %s: %v", session, err)
			}
			take, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: session, Principal: sami, Expires: hour})
			if !errors.Is(err, c.want) {
				t.Fatalf("the person's claim over the legacy account = %+v, %v, want %v", take, err, c.want)
			}
			want := legacy
			if c.want == nil {
				want = sami
				if take.From != legacy || !take.HandedOver {
					t.Fatalf("the person's claim = %+v, want it handed over from %q", take, legacy)
				}
			}
			if got, _, _ := heldBy(t, pool, session); got != want {
				t.Fatalf("%s is held by %q, want %q", session, got, want)
			}
		})
	}
}

// An attested move takes the name from the exact legacy holder (MoveFrom). A handover entry for
// the same name and person that names another source does not hand the name over from the legacy
// account, and it does not stop the move either. Without the move, that entry still refuses.
func TestALegacyMoveTakesItsNameDespiteAHandoverEntryFromAnotherSource(t *testing.T) {
	ctx := context.Background()
	hour := time.Now().Add(time.Hour)
	const (
		session = "01a20000-0000-7000-8000-00000000a918"
		legacy  = "account:system:serviceaccount:agent-sessions:agent-session"
		machine = "google:dev-someone@example.iam.gserviceaccount.com"
		sami    = "person:sami@theorem.dev"
	)
	for _, c := range []struct {
		name                    string
		from, moveFrom          string
		want                    error
		handedOver, moved, held bool
	}{
		{name: "a move under an entry from another source", from: machine, moveFrom: legacy, moved: true},
		{name: "a move under an entry from the legacy account", from: legacy, moveFrom: legacy, handedOver: true},
		{name: "no move under an entry from another source", from: machine, want: oauthstore.ErrSessionHeld, held: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, pool := newStore(t)
			s.SetSessionHandovers([]oauthstore.SessionHandover{{Session: session, From: c.from, To: sami}})
			if _, err := s.BindSession(ctx, session, legacy, false, hour); err != nil {
				t.Fatalf("the legacy account claims %s: %v", session, err)
			}
			take, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: session, Principal: sami, Expires: hour, MoveFrom: c.moveFrom})
			if !errors.Is(err, c.want) {
				t.Fatalf("the person's claim over the legacy account = %+v, %v, want %v", take, err, c.want)
			}
			if c.want == nil && (take.From != legacy || take.HandedOver != c.handedOver || take.Moved != c.moved) {
				t.Fatalf("the person's claim = %+v, want From %q, HandedOver %t, Moved %t", take, legacy, c.handedOver, c.moved)
			}
			want := sami
			if c.held {
				want = legacy
			}
			if got, _, _ := heldBy(t, pool, session); got != want {
				t.Fatalf("%s is held by %q, want %q", session, got, want)
			}
		})
	}
}

// A legacy move ends every token the legacy account holds under the moved name, in the
// transaction that takes the name: an access token and a narrowed one. Each ended token's request
// leaves an ended right, so the copies of the broker cut its connections at the hub. The legacy
// account's tokens under another name and the person's own token under the moved name stay live,
// and end no connection. A move between two instances of one person's session (MoveFrom without
// LegacyMove) ends no token here: the registration that moved it fenced the instance it left.
func TestALegacyMoveEndsTheLegacyAccountsTokensUnderTheMovedName(t *testing.T) {
	const (
		session = "01a20000-0000-7000-8000-00000000a919"
		other   = "01a20000-0000-7000-8000-00000000a91a"
		legacy  = "account:system:serviceaccount:agent-sessions:agent-session"
		sami    = "person:sami@theorem.dev"
	)
	for _, c := range []struct {
		name   string
		legacy bool
		ended  []string
	}{
		{"a legacy move", true, []string{"token legacy-moved session_moved", "token legacy-moved-read session_moved"}},
		{"an instance move", false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			hour := time.Now().Add(time.Hour)
			s, pool := newStore(t)
			ctx := pinIssuer(t, s, context.Background())
			// The legacy account holds the name, as a legacy pod's own exchange leaves it.
			if _, err := s.BindSession(ctx, session, legacy, false, hour); err != nil {
				t.Fatalf("the legacy account claims %s: %v", session, err)
			}
			tokenUnder(t, ctx, s, accessTokens, "legacy-moved", session, legacy)
			tokenUnder(t, ctx, s, narrowedTokens, "legacy-moved-read", session, legacy)
			tokenUnder(t, ctx, s, accessTokens, "legacy-other", other, legacy)
			tokenUnder(t, ctx, s, accessTokens, "sami-moved", session, sami)

			take, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: session, Principal: sami, Expires: hour,
				MoveFrom: legacy, LegacyMove: c.legacy})
			if err != nil || !take.Moved || take.From != legacy {
				t.Fatalf("the person's move = %+v, %v, want a move from %q", take, err, legacy)
			}

			for table, want := range map[string]map[string]bool{
				accessTokens:   {"legacy-moved": !c.legacy, "legacy-other": true, "sami-moved": true},
				narrowedTokens: {"legacy-moved-read": !c.legacy},
			} {
				for signature, live := range want {
					if got := tokenActive(t, pool, table, signature); got != live {
						t.Errorf("after the move, %s in %s is active %t, want %t", signature, table, got, live)
					}
				}
			}
			_, err = s.GetAccessTokenSession(ctx, "legacy-moved", oauthstore.NewExchangeSession())
			if ended := errors.Is(err, oauth2.ErrInactiveToken); ended != c.legacy || (!ended && err != nil) {
				t.Errorf("the lookup of the legacy account's moved token answered %v, want inactive: %t", err, c.legacy)
			}
			if got := endedRights(t, pool); !slices.Equal(got, c.ended) {
				t.Errorf("the move left the ended rights %q, want %q", got, c.ended)
			}
		})
	}
}

// tokenUnder issues an access token of table under session, whose principal is principal.
func tokenUnder(t *testing.T, ctx context.Context, s *oauthstore.Store, table, signature, session, principal string) {
	t.Helper()
	request := heldRequest(t, s, signature, session, principal)
	if table == narrowedTokens {
		request.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
		request.GrantScope(oauthwire.ScopeRead)
	}
	if err := s.CreateAccessTokenSession(ctx, signature, request); err != nil {
		t.Fatalf("issue %s: %v", signature, err)
	}
}

func heldRequest(t *testing.T, s *oauthstore.Store, requestID, session, principal string) *oauth2.Request {
	t.Helper()
	request := exchangeRequest(t, s, requestID)
	held := request.Session.(*oauthstore.ExchangeSession)
	held.Subject, held.Username = principal, principal
	held.Extra = map[string]any{}
	held.SetClaims(oauthwire.Claims{Session: session, ProjectScope: oauthwire.ProjectScopeNone})
	return request
}

func tokenActive(t *testing.T, pool *pgxpool.Pool, table, signature string) bool {
	t.Helper()
	var active bool
	if err := pool.QueryRow(t.Context(), `select active from `+table+` where signature = $1`, signature).Scan(&active); err != nil {
		t.Fatalf("read %s in %s: %v", signature, table, err)
	}
	return active
}

func endedRights(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind || ' ' || record || ' ' || cause from ended_rights order by record`)
	if err != nil {
		t.Fatalf("read the ended rights: %v", err)
	}
	rights, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the ended rights: %v", err)
	}
	return rights
}
