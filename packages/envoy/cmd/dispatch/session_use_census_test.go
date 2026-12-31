package main

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	oldEntrySession = "session-of-an-old-entry"
	brokerAccount   = "system:serviceaccount:agent-secrets:broker"
)

// openOldEntry gives a database whose row rules are on and whose census is empty. One stored message names a session that
// nothing else names.
func openOldEntry(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into messages (author, body, target)
		values (jsonb_build_object('kind', 'session', 'id', $1::text), 'An old message.', 'person:alice')`, oldEntrySession); err != nil {
		t.Fatalf("store the old message: %v", err)
	}
	storetest.TurnRowSecurityOn(t, database)
	if state := sessionUseState(t, database); state.CensusComplete || state.TakeoverEnd != nil || oldEntryEntered(t, database) {
		t.Fatalf("the database starts with %+v, want no census, no end of the takeover and no session of the old message", state)
	}
	return database
}

func oldEntryEntered(t *testing.T, database *store.Store) (entered bool) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from session_use_sessions where session_id = $1)`, oldEntrySession).Scan(&entered); err != nil {
		t.Fatalf("read the entered sessions: %v", err)
	}
	return entered
}

func sessionUseState(t *testing.T, database *store.Store) store.SessionUseState {
	t.Helper()
	state, err := store.ReadSessionUseState(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the state of the session uses: %v", err)
	}
	return state
}

func awaitCensus(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "the server to enter the sessions of its stored entries", func() (store.SessionUseState, bool) {
		state := sessionUseState(t, database)
		return state, state.CensusComplete
	})
	if !oldEntryEntered(t, database) {
		t.Fatal("the finished census left out the session of the old message")
	}
}

func censusEnd(t *testing.T, database *store.Store) (end time.Time) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select completed_at from session_use_census`).Scan(&end); err != nil {
		t.Fatalf("read the end of the census: %v", err)
	}
	return end
}

// sealingBroker answers Dispatch as the secrets broker does: it sends its log on, keeps what Dispatch sends back, and
// seals each session that Dispatch asks for.
type sealingBroker struct {
	process *dispatchProcess
	token   string
	next    oauthwire.NumberedUses
}

func (b *sealingBroker) exchange(t *testing.T) oauthwire.UseConfirmation {
	t.Helper()
	sent := b.next
	sent.NotHeldOwn, sent.OwnUses, sent.HistoricalAccounts = []int64{}, []oauthwire.OwnSessionUse{}, []oauthwire.HistoricalAccount{}
	sent.Uses, sent.HeldOwn = slices.Concat([]oauthwire.NumberedUse{}, sent.Uses), slices.Concat([]int64{}, sent.HeldOwn)
	body, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	response := b.process.send(t, http.MethodPost, oauthwire.NumberedUsesPath, string(body), http.Header{"Authorization": {"Bearer " + b.token}})
	if response.status != http.StatusOK {
		t.Fatalf("the exchange answers %d %s, want 200", response.status, response.body)
	}
	answer, err := oauthwire.DecodeUseConfirmation(response.body)
	if err == nil {
		err = answer.ValidateFor(sent)
	}
	if err != nil {
		t.Fatalf("the exchange answers %s: %v", response.body, err)
	}
	b.next = oauthwire.NumberedUses{After: answer.Confirmed, BrokerNewest: sent.BrokerNewest, OwnNewest: answer.OwnNewest,
		KnewRowRulesSince: answer.RowRulesSince, KnewEffectiveOn: cmp.Or(answer.EffectiveOn, sent.KnewEffectiveOn), SealCursor: answer.SealCursor}
	for _, use := range answer.OwnUses {
		b.next.HeldOwn = append(b.next.HeldOwn, use.Number)
	}
	for _, session := range answer.SessionsToSeal {
		b.next.BrokerNewest++
		b.next.Uses = append(b.next.Uses, oauthwire.NumberedUse{Number: b.next.BrokerNewest, Kind: oauthwire.SealedRecord,
			Session: session, Principals: []string{}, CoveredBy: []int64{}})
	}
	return answer
}

func TestTheServerFinishesTheTakeoverWithItsBroker(t *testing.T) {
	t.Parallel()
	database := openOldEntry(t)
	_, natsURL := multiprocessNATS(t)
	issuer := oidctest.New(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, SkipProvision: true, Env: map[string]string{
		"DISPATCH_OIDC_ISSUER":          issuer.URL(),
		"DISPATCH_OIDC_AUDIENCE":        "dispatch",
		"DISPATCH_ACCESS_ACCOUNTS":      brokerAccount,
		"DISPATCH_AGENT_SECRETS_URL":    "http://127.0.0.1:1",
		dispatchcipher.TokenFileSetting: writeFile(t, "projected-token", comparisonPodToken("dispatch")),
	}})
	process.waitHealthy(t)
	awaitCensus(t, database)

	broker := &sealingBroker{process: process, token: issuer.Mint(t, issuer.PublishKey(t, "broker"), issuer.Claims(brokerAccount, "dispatch"))}
	if first := broker.exchange(t); first.SealsComplete || !slices.Contains(first.SessionsToSeal, oldEntrySession) {
		t.Fatalf("the first answer is %+v, want it to ask for the seal of %s", first, oldEntrySession)
	}
	finish := func(when string) {
		t.Helper()
		answer := testwait.Until(t, "the takeover to end "+when, func() (oauthwire.UseConfirmation, bool) {
			answer := broker.exchange(t)
			return answer, sessionUseState(t, database).TakeoverEnd != nil
		})
		if !answer.SealsComplete {
			t.Errorf("the takeover ended %s with the answer %+v, want seals_complete", when, answer)
		}
	}
	finish("after the first start")

	first := censusEnd(t, database)
	storetest.TurnRowSecurityOn(t, database)
	finish("for the new activation")
	if second := censusEnd(t, database); !second.After(first) {
		t.Errorf("the census of the new activation ended at %s, want it after the first one's end at %s", second, first)
	}
}

func TestTheServerEntersTheSessionsOfItsEntriesWithoutABroker(t *testing.T) {
	t.Parallel()
	database := openOldEntry(t)
	startDispatchProcess(t, database.Pool.Config().ConnString()).waitHealthy(t)
	awaitCensus(t, database)
}
