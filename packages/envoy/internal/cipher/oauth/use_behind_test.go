package oauth_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type wayToIssue struct {
	pool    *pgxpool.Pool
	session string
	issue   func() error
}

func issued(status int, body any) error {
	if status != http.StatusOK {
		return fmt.Errorf("the request for a credential = %d %v", status, body)
	}
	return nil
}

func TestEachWayIssuesWhileTheRecordIsHeldAndTheUseGetsItsNumberLater(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*testing.T) wayToIssue{
		"an exchange": func(t *testing.T) wayToIssue {
			const session = "exchanged-session"
			f := usesFixture(t, newUsesHTTP(t))
			f.registers(t, account, "exchanged-pod", session)
			form, key := exchangeForm(f.podToken(t, "exchanged-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t)
			return wayToIssue{f.pool, session, func() error { return issued(f.exchange(t, form, key)) }}
		},
		"a delegation": func(t *testing.T) wayToIssue {
			f := ciphertest.NewDelegationRig(t)
			return wayToIssue{f.Broker.Store.Pool, f.Subject.Session, func() error {
				answer := f.Trade(t, f.Subject.Session)
				return issued(answer.Status, string(answer.Body))
			}}
		},
		"the renewal of an actor's token": func(t *testing.T) wayToIssue {
			f := pilotFixture(t)
			key := newKey(t)
			binding := registerPilot(t, f, key, 1)
			f.exchanged(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
			return wayToIssue{f.pool, pilotSession, func() error {
				status, _, body := f.post(t, "/actor-bindings/"+binding.ID+"/renew", nil, key)
				return issued(status, body)
			}}
		},
		"the token of a grant": func(t *testing.T) wayToIssue {
			f := newResultsFixture(t, func(*oauth.Config) {})
			grant := f.grantOf(t, f.exchanged(t, askingForThePlaceholder(f.resultRunForm(t, "7")), newKey(t)))
			return wayToIssue{f.pool, grant.Session, func() error {
				_, err := f.provider.MintGrantToken(t.Context(), grant, "proxy-key")
				return err
			}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			way := prepare(t)
			holder, err := way.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended('oauth token facts',0::bigint)); lock table oauth_token_facts in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			answered := make(chan error, 1)
			go func() { answered <- way.issue() }()
			if err := testwait.Receive(t, "the credential beside a holder of the record", answered); err != nil {
				t.Fatal(err)
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := oauthstore.New(way.pool).NumberUses(t.Context()); err != nil {
				t.Fatal(err)
			}
			var uses, issuances int
			if err := way.pool.QueryRow(t.Context(), `select count(*) filter(where kind='use'),count(*) filter(where kind='issued_without_yes')
				from oauth_token_facts where session=$1`, way.session).Scan(&uses, &issuances); err != nil || uses != 1 || issuances != 1 {
				t.Errorf("the record holds %d uses and %d issuances of the session, %v; want 1 and 1", uses, issuances, err)
			}
		})
	}
}

func TestAUseThatGetsNoNumberIsLoggedOnceAndHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	recorder := &logtest.Recorder{}
	settings := &oauth.UseSettings{Metrics: metrics.New(), Log: slog.New(recorder)}
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = settings })
	alters := func(change string) {
		t.Helper()
		if _, err := f.pool.Exec(t.Context(), `alter table oauth_token_facts `+change); err != nil {
			t.Fatal(err)
		}
	}
	numbers := func(want ...string) {
		t.Helper()
		for range 2 {
			f.provider.NumberSessionUses(t.Context())
		}
		rows, err := f.pool.Query(t.Context(), `select session from oauth_token_facts where kind='use' order by session`)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(got, want) {
			t.Fatalf("the uses with a number are of the sessions %q, %v; want %q", got, err, want)
		}
	}
	alters(`add constraint planted check (session <> 'a-refused-session') not valid`)
	for _, session := range []string{"a-refused-session", "b-other-session"} {
		f.registers(t, account, session+"-pod", session)
		if status, body := f.podAsks(t, account, session+"-pod", session); status != http.StatusOK {
			t.Fatalf("a credential of %s = %d %v", session, status, body)
		}
	}
	numbers("b-other-session")
	alters(`drop constraint planted`)
	numbers("a-refused-session", "b-other-session")
	if got, want := messagesOf(recorder), []string{"broker: giving the session uses their numbers failed", "broker: giving the session uses their numbers succeeds again"}; !slices.Equal(got, want) {
		t.Errorf("two failed turns and two good ones logged %q, want %q", got, want)
	}
	scrape := httptest.NewRecorder()
	settings.Metrics.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := "broker_session_use_numbering_failures_total 2\n"; !strings.Contains(scrape.Body.String(), want) {
		t.Errorf("the metrics hold no line %q", want)
	}
}
