package natscallout

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// The modes of standInDispatch.
const (
	dispatchAnswers200  int32 = iota // answers every project visible, and every person a full member
	dispatchRefuses403               // refuses the broker's token on every request
	dispatchDown503                  // cannot be reached
	dispatchSplitPUB200              // answers PUB visible and the person route, and refuses the broker's token on the rest
)

// standInDispatch is Dispatch's project-access routes behind the real projectaccess.Client, as
// cmd/cipherd shares one client between the token exchange and the held refresh. It answers by the
// mode it holds, and counts the project route's requests in each mode and about each project, and
// the person route's.
type standInDispatch struct {
	client   *projectaccess.Client
	mode     atomic.Int32
	requests [4]atomic.Int32
	people   atomic.Int32

	mu    sync.Mutex
	asked map[string]int
}

// asks is how many requests about project Dispatch has got.
func (d *standInDispatch) asks(project string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.asked[project]
}

// keptAcross runs step and requires that it asked Dispatch nothing about each of projects, nor
// any person's member kind: the client answered them from what it kept, as the row this check
// belongs to relies on.
func (d *standInDispatch) keptAcross(t *testing.T, step func(), projects ...string) {
	t.Helper()
	before := make([]int, len(projects))
	for i, project := range projects {
		before[i] = d.asks(project)
	}
	people := d.people.Load()
	step()
	for i, project := range projects {
		require.Equal(t, before[i], d.asks(project), "Dispatch was asked about %s: the answer this row relies on was not kept", project)
	}
	require.Equal(t, people, d.people.Load(), "Dispatch was asked a member kind: the kind this row relies on was not kept")
}

// personPath is Dispatch's person route, which the client's MemberKind reads.
const personPath = "/api/v1/access/person"

func newStandInDispatch(t *testing.T) *standInDispatch {
	t.Helper()
	d := &standInDispatch{asked: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		m := d.mode.Load()
		if r.URL.Path == personPath {
			d.people.Add(1)
			switch m {
			case dispatchRefuses403:
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"code":"ACCESS_ACCOUNT_REQUIRED"}`))
			case dispatchDown503:
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"UNAVAILABLE"}`))
			default:
				_, _ = w.Write([]byte(`{"member_kind":"full","held":false,"as_of":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`))
			}
			return
		}
		d.requests[m].Add(1)
		key := strings.TrimPrefix(r.URL.Path, "/api/v1/access/projects/")
		d.mu.Lock()
		d.asked[key]++
		d.mu.Unlock()
		switch {
		case m == dispatchRefuses403 || m == dispatchSplitPUB200 && key != "PUB":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"ACCESS_ACCOUNT_REQUIRED"}`))
		case m == dispatchDown503:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"UNAVAILABLE"}`))
		case key == "GONE":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"PROJECT_NOT_FOUND"}`))
		default:
			_, _ = w.Write([]byte(`{"project":"` + key + `","visibility":"private","owner":"","person":"` + r.URL.Query().Get("person") + `","member_kind":"full","visible":true}`))
		}
	}))
	t.Cleanup(server.Close)
	d.client = projectaccess.New(server.URL, projectaccesstest.StaticAccount("bearer"), nil)
	return d
}

// keepMemberKind has the client keep entryPerson's member kind, a full member's, as a person's
// trade leaves it in the cache the held refresh shares (projectaccess.CacheTTL): a refusal of the
// broker's token is read only once the person's member kind admits the daemon (scopeGrant), so
// every row below holds it. A member kind carries no age the client reports, so it never clears a
// refusal of the broker's token either, as each row also shows.
func (d *standInDispatch) keepMemberKind(t *testing.T) {
	t.Helper()
	mode := d.mode.Swap(dispatchAnswers200)
	defer d.mode.Store(mode)
	kind, err := d.client.MemberKind(t.Context(), entryPerson)
	require.NoError(t, err)
	require.Equal(t, projectaccess.MemberFull, kind)
}

// heldOnStandIn are Deps for PUB's and OTHER's held daemons whose Dispatch is d's client, with
// entryPerson's member kind kept, and a decision of PUB's daemon. No refresh is made.
func heldOnStandIn(t *testing.T, d *standInDispatch) (Deps, func() error) {
	t.Helper()
	d.keepMemberKind(t)
	services := []config.NATSService{{Kind: config.NATSDaemon, Account: pubDaemonAccount}, {Kind: config.NATSDaemon, Account: otherDaemonAccount}}
	deps := Deps{Exchange: exchangeOf(map[string][]string{pubDaemonAccount: {"PUB"}, otherDaemonAccount: {"OTHER"}}), Access: d.client.Access, MemberKind: d.client.MemberKind}
	deps.held = newHeldAccess(deps, services)
	require.NotNil(t, deps.held)
	return deps, func() error {
		_, err := scopeGrant(deps, services[0], natsgrant.Daemon())
		return err
	}
}

// An answer the Dispatch client kept from before a refusal of the broker's token does not clear
// it: only an answer whose question was asked after the refusal does. The client keeps an answer
// projectaccess.CacheTTL (30 s), so a person's trade can leave the answer a held daemon's question
// needs in its cache.
//
// Here a trade asks whether entryPerson sees PUB, and the answer is kept, beside the person's
// member kind, which every row keeps (keepMemberKind). Then Dispatch refuses the broker's token on
// every request, and a refresh (PUB and the member kind from the cache, OTHER refused) refuses
// PUB's daemon. Then Dispatch can no longer be reached, and a refresh gets PUB and the member kind
// from the cache again and nothing else: Dispatch answered nothing after the refusal, so it stands.
// A refresh after the cache lapsed answers nothing too, which keeps any refusal (the outage step of
// TestDispatchRefusingTheBrokersTokenRefusesAHeldConnection). The defect showed within the client's
// 30 s, so the row runs in real time. The no-trade row is the control that the project's cached
// answer is the cause: with only the member kind kept, both refreshes refuse under the project
// rule, and it is the member-kind row: a kept member kind does not clear the refusal. The controls
// for the rule count every answer as clearing, or count a member kind as one: the last decision
// then admits PUB's daemon.
func TestACachedAnswerKeepsTheRefusalOfTheBrokersToken(t *testing.T) {
	for _, row := range []struct {
		name  string
		trade bool
	}{{"an answer a trade left in the cache", true}, {"a member kind alone in the cache, no trade", false}} {
		t.Run(row.name, func(t *testing.T) {
			d := newStandInDispatch(t)
			deps, decide := heldOnStandIn(t, d)
			projects := []string(nil)
			if row.trade {
				_, err := d.client.Access(t.Context(), "PUB", entryPerson)
				require.NoError(t, err)
				projects = []string{"PUB"}
			}
			// The refreshes below must take PUB's answer, when a trade left it, and the member kind
			// from what the client kept.
			refresh := func() { d.keptAcross(t, func() { deps.held.refresh(t.Context()) }, projects...) }
			d.mode.Store(dispatchRefuses403)
			refresh()
			requireRefused(t, decide(), labelAccessRefused, "Dispatch refuses the broker's own account token")
			d.mode.Store(dispatchDown503)
			refresh()
			err := decide()
			t.Logf("after the outage's refresh: %v; requests answered 200: %d, refused 403: %d, failed 503: %d", err, d.requests[0].Load(), d.requests[1].Load(), d.requests[2].Load())
			require.Error(t, err, "PUB's daemon was admitted while Dispatch, refusing the broker's token, answered nothing: PUB")
			requireRefused(t, err, labelAccessRefused, "Dispatch refuses the broker's own account token")
		})
	}
}

// A refusal of the broker's token clears once Dispatch answers a question asked after it, even
// when that answer reaches the held refresh through the cache it shares with the token exchange.
// Trades re-ask both held questions through the shared client every 100 ms. Dispatch refuses the
// broker's token, a refresh refuses PUB's daemon, and then Dispatch accepts the token again: the
// trades' next asks are answered and kept, and the next refresh gets those kept answers, asked
// after the refusal, and admits PUB's daemon. The no-trade row asks Dispatch itself and is admitted
// too. In both, the person's member kind comes from the cache, kept before the refusal
// (keepMemberKind): the clear rests on the projects' answers alone. The control clears only on an
// answer asked during the refresh: the kept answers, asked before it began, never count while the
// trades keep the cache full, and the test fails naming PUB.
func TestARefusalOfTheBrokersTokenClearsOnAnAnswerAskedAfterIt(t *testing.T) {
	for _, row := range []struct {
		name   string
		trades bool
	}{{"trades keep the shared cache full", true}, {"no trades: the refresh asks Dispatch itself", false}} {
		t.Run(row.name, func(t *testing.T) {
			d := newStandInDispatch(t)
			d.mode.Store(dispatchRefuses403)
			deps, decide := heldOnStandIn(t, d)
			deps.held.refresh(t.Context())
			requireRefused(t, decide(), labelAccessRefused, "Dispatch refuses the broker's own account token")

			if row.trades {
				trades, stop := context.WithCancel(t.Context())
				t.Cleanup(stop)
				go func() {
					tick := time.NewTicker(100 * time.Millisecond)
					defer tick.Stop()
					for {
						for _, project := range []string{"PUB", "OTHER"} {
							_, _ = d.client.Access(trades, project, entryPerson)
						}
						select {
						case <-trades.Done():
							return
						case <-tick.C:
						}
					}
				}()
			}
			d.mode.Store(dispatchAnswers200)
			answeredBefore := d.requests[dispatchAnswers200].Load()
			if row.trades {
				testwait.Eventually(t, "the trades' answers to both held questions kept", func() bool { return d.requests[dispatchAnswers200].Load() >= answeredBefore+2 })
				answeredBefore = d.requests[dispatchAnswers200].Load()
				// The refresh must take both answers from the trades', kept.
				d.keptAcross(t, func() { deps.held.refresh(t.Context()) }, "PUB", "OTHER")
			} else {
				deps.held.refresh(t.Context())
			}
			err := decide()
			t.Logf("after the refresh: %v; answers Dispatch gave before it %d, by it %d", err, answeredBefore, d.requests[dispatchAnswers200].Load()-answeredBefore)
			require.NoError(t, err, "PUB's daemon stayed refused after Dispatch answered with the broker's token: PUB")
		})
	}
}

// An answer Dispatch gave during the refresh that also got the refusal does not clear it later:
// it may have been asked before the refusal. Here Dispatch answers PUB and refuses the broker's
// token on OTHER in one refresh, and the client keeps PUB's answer. Then Dispatch can no longer be
// reached, and a refresh gets that kept answer and the kept member kind and nothing else: the
// refusal stands. The control keys the clear to when the refusing refresh began, not to when it
// had all its answers: the kept answer, asked during that refresh, clears the refusal, and the test
// fails naming PUB.
func TestAnAnswerFromTheRefusingRefreshKeepsTheRefusal(t *testing.T) {
	d := newStandInDispatch(t)
	deps, decide := heldOnStandIn(t, d)
	d.mode.Store(dispatchSplitPUB200)
	deps.held.refresh(t.Context())
	requireRefused(t, decide(), labelAccessRefused, "Dispatch refuses the broker's own account token")
	d.mode.Store(dispatchDown503)
	// The outage's refresh must take PUB's answer from the refusing refresh's, kept.
	d.keptAcross(t, func() { deps.held.refresh(t.Context()) }, "PUB")
	err := decide()
	require.Error(t, err, "PUB's daemon was admitted on an answer from the refresh that got the refusal: PUB")
	requireRefused(t, err, labelAccessRefused, "Dispatch refuses the broker's own account token")
}

// A not-found never clears a refusal of the broker's token: the held refresh reads no age from it,
// so it may be from before the refusal, and neither does a member kind. A trade leaves PUB's answer
// (visible) and GONE's (not found) in the cache, beside the person's member kind, and THIRD's
// question is the one Dispatch then refuses, so a refresh refuses PUB's daemon. Then Dispatch can
// no longer be reached, and a refresh gets PUB's and GONE's kept answers and the kept member kind
// and nothing else: the refusal stands. The control lets a not-found count as asked now (as a zero
// AskedAt would): GONE's kept not-found clears the refusal, and the test fails naming PUB.
func TestACachedNotFoundKeepsTheRefusalOfTheBrokersToken(t *testing.T) {
	d := newStandInDispatch(t)
	d.keepMemberKind(t)
	const thirdAccount = "system:serviceaccount:legion-third:legion-daemon"
	services := []config.NATSService{{Kind: config.NATSDaemon, Account: pubDaemonAccount}, {Kind: config.NATSDaemon, Account: otherDaemonAccount}, {Kind: config.NATSDaemon, Account: thirdAccount}}
	deps := Deps{Exchange: exchangeOf(map[string][]string{pubDaemonAccount: {"PUB"}, otherDaemonAccount: {"GONE"}, thirdAccount: {"THIRD"}}), Access: d.client.Access, MemberKind: d.client.MemberKind}
	deps.held = newHeldAccess(deps, services)
	require.NotNil(t, deps.held)
	decide := func() error {
		_, err := scopeGrant(deps, services[0], natsgrant.Daemon())
		return err
	}
	_, err := d.client.Access(t.Context(), "PUB", entryPerson)
	require.NoError(t, err)
	_, err = d.client.Access(t.Context(), "GONE", entryPerson)
	require.ErrorIs(t, err, projectaccess.ErrProjectNotFound)

	// Both refreshes must take PUB's and GONE's answers and the member kind from the trade's, kept.
	d.mode.Store(dispatchRefuses403)
	d.keptAcross(t, func() { deps.held.refresh(t.Context()) }, "PUB", "GONE")
	requireRefused(t, decide(), labelAccessRefused, "Dispatch refuses the broker's own account token")
	d.mode.Store(dispatchDown503)
	d.keptAcross(t, func() { deps.held.refresh(t.Context()) }, "PUB", "GONE")
	err = decide()
	require.Error(t, err, "PUB's daemon was admitted on a kept not-found while Dispatch, refusing the broker's token, answered nothing: PUB")
	requireRefused(t, err, labelAccessRefused, "Dispatch refuses the broker's own account token")
}
