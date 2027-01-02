package oauth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestRulesOffIssuesDuringOriginalReplayWhileRulesOnWaitsForLastOriginal(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[on], func(t *testing.T) {
			h := newUsesHTTP(t)
			settings := h.settings(t)
			f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = settings })
			if err := f.provider.SendSessionUses(t.Context()); err != nil {
				t.Fatal(err)
			}
			const bound int64 = 7200000001
			if _, err := f.store.PrepareSessionUseRestore(t.Context(), oauthwire.SessionUseRestore{Restore: "the-restore", ID: "replay", Sessions: []string{}, Projects: []string{}, RowRulesSince: "on", BrokerNewest: bound}, []string{}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(t.Context(), `update oauth_token_facts_delivery set effective_on=$1`, on); err != nil {
				t.Fatal(err)
			}
			var phase atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != oauthwire.NumberedUsesPath || r.Header.Get("Authorization") != "Bearer test-account" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				var raw json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				batch, err := oauthwire.DecodeNumberedUses(raw)
				if err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if phase.Load() == 0 || phase.Load() == 1 && batch.BrokerNewest > bound {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				last := batch.After
				if n := len(batch.Uses); n != 0 {
					last = batch.Uses[n-1].Number
				}
				originals := []oauthwire.NumberedUse{}
				if batch.BrokerNewest < bound {
					originals = append(originals, oauthwire.NumberedUse{Number: bound, Kind: oauthwire.SealedRecord, Session: "original-last-seal", Principals: []string{}, CoveredBy: []int64{}})
				}
				confirmedOwn := batch.HeldOwn
				if confirmedOwn == nil {
					confirmedOwn = []int64{}
				}
				activation := "on"
				_ = json.NewEncoder(w).Encode(oauthwire.UseConfirmation{
					Confirmed: last, EffectiveOn: &on, RowRulesSince: &activation,
					OwnUses: []oauthwire.OwnSessionUse{}, BrokerUses: originals,
					BrokerNewest: max(bound, batch.BrokerNewest), OwnNewest: batch.OwnNewest,
					ConfirmedOwn: confirmedOwn, MissingOwn: []int64{}, SessionsToSeal: []string{},
					BrokerComplete: last == batch.BrokerNewest, OwnComplete: true, SealsComplete: true,
				})
			}))
			defer server.Close()
			second := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
				c.Exchange = f.config
				copy := *settings
				copy.URL, copy.HTTP, copy.Metrics = server.URL, server.Client(), nil
				c.Uses = &copy
			})
			sessions := []string{"replay-credential-one", "replay-credential-two"}
			for _, session := range sessions {
				f.registers(t, account, session+"-pod", session)
			}
			key := newKey(t)
			issue := func(session string) int {
				status, _, _ := second.post(t, "/token", exchangeForm(f.podToken(t, session+"-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), key)
				return status
			}
			want := http.StatusOK
			if on {
				want = http.StatusServiceUnavailable
			}
			for _, session := range sessions {
				if status := issue(session); status != want {
					t.Fatalf("pending replay on=%t session=%s credential=%d want=%d", on, session, status, want)
				}
			}
			var pending bool
			var newUses, fallbacks int
			if err := f.pool.QueryRow(t.Context(), `select replay_pending from oauth_token_facts_delivery`).Scan(&pending); err != nil || !pending {
				t.Fatalf("fixture pending=%t %v", pending, err)
			}
			if err := f.pool.QueryRow(t.Context(), `select count(*) filter(where kind='use'),count(*) filter(where kind='issued_without_yes') from oauth_token_facts where session=any($1::text[]) and number>$2`, sessions, bound).Scan(&newUses, &fallbacks); err != nil || newUses != 2 || !on && fallbacks != 2 || on && fallbacks != 0 {
				t.Fatalf("interleaved on=%t uses=%d fallbacks=%d %v", on, newUses, fallbacks, err)
			}
			phase.Store(1)
			if err := second.provider.SendSessionUses(t.Context()); err == nil {
				t.Fatal("accepted unavailable confirmation of newly exposed local rows")
			}
			batch, err := f.store.UseBatch(t.Context())
			if err != nil || batch.ReplayPending || batch.Request.BrokerNewest <= bound || batch.Request.KnewEffectiveOn == nil || *batch.Request.KnewEffectiveOn != on || batch.Request.KnewRowRulesSince == nil {
				t.Fatalf("last original did not expose fresh rows and switch: %+v %v", batch, err)
			}
			var confirmed int
			if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_confirmed_uses c join oauth_token_facts f on f.number=c.number where f.session=any($1::text[])`, sessions).Scan(&confirmed); err != nil || confirmed != 0 {
				t.Fatalf("replay completion confirmed uncarried uses=%d %v", confirmed, err)
			}
			if on {
				if status := issue(sessions[0]); status != http.StatusServiceUnavailable {
					t.Fatalf("complete originals without exact-use confirmation issued credential=%d", status)
				}
			}
			phase.Store(2)
			if err := second.provider.SendSessionUses(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, session := range sessions {
				if status := issue(session); status != http.StatusOK {
					t.Fatalf("after exact confirmation session=%s credential=%d", session, status)
				}
			}
			var originals int
			if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where number=$1`, bound).Scan(&originals); err != nil || originals != 1 {
				t.Fatalf("last original=%d %v", originals, err)
			}
		})
	}
}
