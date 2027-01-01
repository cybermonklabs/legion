package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// mintCallLine is the message of the line the broker's GitHub App minter logs for each GitHub call
// it makes and GitHub answers (secrets' withMintCallLine and logGitHubMintAnswer): an installations
// listing, a token request, a revoke.
const mintCallLine = "broker: GitHub answered a mint call"

// evidenceGrants is the proxy's grant source over one broker's request machine (rolledGrants), with
// a count of the reads of a grant's values (AirlockValues) and of the checks of a grant with no
// value read (AirlockCheck) the proxy asks of it. The check is asked of the machine by its method's
// name, so this file builds against a requests.Machine with no such method, whose proxy asks none.
type evidenceGrants struct {
	*rolledGrants
	values, checks atomic.Int64
}

func (g *evidenceGrants) AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	g.values.Add(1)
	return g.rolledGrants.AirlockValues(ctx, grantID)
}

func (g *evidenceGrants) AirlockCheck(ctx context.Context, grantID string) (string, error) {
	g.checks.Add(1)
	checker, ok := any(g.machine.Load()).(interface {
		AirlockCheck(ctx context.Context, grantID string) (string, error)
	})
	if !ok {
		return "", errors.New("this broker has no check of a grant without a value read")
	}
	return checker.AirlockCheck(ctx, grantID)
}

// evidenceRig is a profileRig whose broker, its policy, GitHub App minter, GitHub stand-in and proxy
// all run on one fake clock, whose minter logs its GitHub calls to calls, and whose proxy reads the
// broker through counted. The profile is a value-token profile of the App, so a grant's token is its
// scope's, which the broker mints again once less than requests.MintAgainBefore of it is left.
type evidenceRig struct {
	*profileRig
	fake     *clocktest.Fake
	counted  *evidenceGrants
	calls    *logtest.Recorder
	registry *metrics.Registry
}

func newEvidenceRig(t *testing.T) *evidenceRig {
	t.Helper()
	e := &evidenceRig{fake: clocktest.New(time.Now()), calls: &logtest.Recorder{}, registry: metrics.New()}
	world := readWorld()
	world.github.Now = e.fake.Now
	pr := &profileRig{st: storetest.Open(t), local: memory.New(world.stored...), stand: proxyrulestest.NewGitHubStand(world.github), grants: &rolledGrants{}}
	minting, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in the minter reaches: %v", err)
	}
	t.Cleanup(minting.Close)
	minting.AnswerWith(pr.stand.Answer)
	pr.minting = minting
	file := readProfile(githubname.ValueToken, readOnly, `[{"method": "GET", "pathPrefix": "/"}]`)
	m := pr.machine(t, file)
	app := secrets.GitHubApp{Base: minting.URL(), Now: e.fake.Now, Log: slog.New(e.calls)}
	// The policy on the fake clock too, as cmd/cipherd gives the machine and its Current one clock:
	// a release's age bound (requests.PolicyAgeLimit) reads the policy's full validation on it, and
	// revalidate loads the policy again as the broker's background reload does.
	loader := policytest.Loader(pr.local, profileServices...)
	loader.Profiles = policytest.Profiles(t, file, profileServices...)
	m.Clock = e.fake
	m.Policy = policytest.Bound(t, loader, pr.st, e.fake)
	m.Chain = requests.NewChainVerifier(pr.st, profileAudience, time.Minute, m.Policy)
	m.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}}
	m.GiveBacks = map[string]requests.GiveBack{policy.TypeGitHubApp: app.GiveBack}
	pr.grants.machine.Store(m)
	e.counted = &evidenceGrants{rolledGrants: pr.grants}
	pr.rig = newServedRig(t, world.hosts, testRules(), Options{
		Clock: e.fake, Grants: e.counted, CarriedCalls: NewCarriedCalls(e.registry), CarriedGrants: NewCarriedGrants(e.registry),
	})
	pr.enrollmentID, pr.key = ciphertest.InsertSession(t, pr.st.Pool, world.person)
	e.profileRig = pr
	return e
}

// revalidate has the broker's policy load again on the fake clock, as its background reload does
// every five minutes, so a read after the clock moved past requests.PolicyAgeLimit rests on a
// validation younger than that bound.
func (e *evidenceRig) revalidate(t *testing.T) {
	t.Helper()
	if err := e.grants.machine.Load().Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh: %v", err)
	}
}

// githubCount is what the broker sent GitHub so far: every call its minter logged a line for, those
// GitHub charges (every answer but a 304), and, as the stand-in recorded them, every request it was
// sent and the token requests among them.
type githubCount struct {
	total, charged, sent, tokens int
}

func (e *evidenceRig) github() githubCount {
	var c githubCount
	for _, record := range e.calls.Records() {
		if record.Message != mintCallLine {
			continue
		}
		c.total++
		status := int64(0)
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "status" {
				status = attr.Value.Int64()
			}
			return true
		})
		if status != http.StatusNotModified {
			c.charged++
		}
	}
	for _, seen := range e.minting.Requests() {
		c.sent++
		if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
			c.tokens++
		}
	}
	return c
}

func (c githubCount) since(before githubCount) githubCount {
	return githubCount{c.total - before.total, c.charged - before.charged, c.sent - before.sent, c.tokens - before.tokens}
}

// carriedPath is one kind of call the proxy carries: open opens it through the proxy with password
// as the proxy password and placeholder in Authorization, and answers the check that it is still
// carried.
type carriedPath struct {
	name string
	open func(t *testing.T, e *evidenceRig, password, placeholder string) (carried func(t *testing.T))
}

// openSocket opens a WebSocket to the bound host's socketPath through the proxy, with the
// socketStand as the service behind it, and answers the check that a message still crosses it.
func openSocket(t *testing.T, e *evidenceRig, password, placeholder string) func(t *testing.T) {
	t.Helper()
	newSocketStand(e.rig)
	dialer := websocket.Dialer{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword("agent", password), Host: e.addr}),
		TLSClientConfig: &tls.Config{RootCAs: e.trust},
	}
	conn, upgraded, err := dialer.DialContext(testwait.Context(t), "wss://"+boundHost+socketPath, http.Header{"Authorization": {"Bearer " + placeholder}})
	if err != nil {
		status := 0
		if upgraded != nil {
			status = upgraded.StatusCode
		}
		t.Fatalf("the WebSocket through the proxy: %v (answered %d)", err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	exchange(t, conn, websocket.TextMessage, "a message as the call opens")
	return func(t *testing.T) {
		t.Helper()
		exchange(t, conn, websocket.TextMessage, "a message at the end of the hour")
	}
}

// openLongPoll opens one GET the service holds open until it ends, as a long poll's service does,
// and answers the check that it is still open.
func openLongPoll(t *testing.T, e *evidenceRig, password, placeholder string) func(t *testing.T) {
	t.Helper()
	holdCalls(e.rig)
	call := startHeldAt(e.rig, e.client(password), boundHost, heldPath(0), "Authorization", "Bearer "+placeholder)
	t.Cleanup(call.cancel)
	return func(t *testing.T) {
		t.Helper()
		stillOpen(t, "the long poll at the end of the hour", []*heldCall{call})
	}
}

// TestAnHourLongCarriedCallsWatchSendsGitHubNoRequest: the request evidence of the carried-call
// watch. A call the proxy carries for one hour of the one clock the broker, its minter, the GitHub
// stand-in and the proxy run on - a WebSocket, and a long poll - of a grant of a value-token GitHub
// profile: the call's own request reads the grant's values, which mints the scope's token, an
// installations listing and a token request, whose token ends an hour after its mint. The watch then
// reads the grant every watch interval for the hour, and sends GitHub nothing, though the token
// enters its last five minutes (requests.MintAgainBefore) and ends: it checks the grant with no
// value read (AirlockCheck) in those minutes, and reads no value (AirlockValues), whose read would
// mint the scope's next token. One request of the grant after the hour then needs the token, and
// its read mints it, one token request. Each path logs one REQUEST-EVIDENCE line for the hour and
// one for the hour and the request after it, counting the minter's GitHub call lines
// (github_total, github_charged), the part of them the watch made (watch_github_total), the stand-in's
// own record of the requests (stand_sent, token_requests), and the proxy's values reads and checks,
// and then asserts the bound. The call's own mint is the control: a count that saw no token request
// there could not have seen one from the watch either.
//
// The named revert: proxy-carry-reads-values-at-the-margin, whose watch reads the grant's values at
// the token's margin and so mints the scope's next token from the watch.
func TestAnHourLongCarriedCallsWatchSendsGitHubNoRequest(t *testing.T) {
	for _, path := range []carriedPath{
		{"1-h WebSocket carried call", openSocket},
		{"1-h long-poll carried call", openLongPoll},
	} {
		t.Run(path.name, func(t *testing.T) {
			e := newEvidenceRig(t)
			_, released := e.grant(t, profileName, profileTarget)
			held := placeholderOf(t, released, profileName, requests.SlotValue)
			start := e.fake.Now()
			connection, err := e.grants.machine.Load().AirlockConnection(t.Context(), released.ProxyPassword)
			if err != nil {
				t.Fatalf("the grant's connection: %v", err)
			}
			if connection.Expires != nil && connection.Expires.Before(start.Add(2*time.Hour)) {
				t.Fatalf("the grant ends at %v; want it to outlast the hour the row carries its call", connection.Expires)
			}

			before := e.github()
			carried := path.open(t, e, released.ProxyPassword, held)
			awaitCalls(t, e.registry, 1)
			opened := e.github()
			refreshed := e.fake.Now()
			for e.fake.Now().Before(start.Add(time.Hour)) {
				if e.fake.Now().Sub(refreshed) >= 5*time.Minute {
					e.revalidate(t)
					refreshed = e.fake.Now()
				}
				e.watchTick(t)
				// A move while the reading runs would end its reads at watchReadBound.
				awaitWatchesArmed(t, e.rig, e.fake.Now().Add(watchInterval))
			}
			carried(t)
			hour := e.github()
			values, checks := e.counted.values.Load(), e.counted.checks.Load()
			name := strings.ReplaceAll(path.name, " ", "-")
			whole, watch := hour.since(before), hour.since(opened)
			t.Logf("REQUEST-EVIDENCE part=E4 path=%s github_total=%d github_charged=%d watch_github_total=%d watch_github_charged=%d stand_sent=%d token_requests=%d watch_token_requests=%d airlock_values=%d airlock_checks=%d",
				name, whole.total, whole.charged, watch.total, watch.charged, whole.sent, whole.tokens, watch.tokens, values, checks)
			e.revalidate(t)

			if answer, body := e.get(e.client(released.ProxyPassword), "https://"+boundHost+"/v1/after-the-hour", "Authorization", "Bearer "+held); answer.StatusCode != http.StatusOK {
				t.Fatalf("the request after the hour answered %d %q; want 200", answer.StatusCode, body)
			}
			after := e.github()
			all, request := after.since(before), after.since(hour)
			t.Logf("REQUEST-EVIDENCE part=E4 path=%s-then-one-request github_total=%d github_charged=%d request_github_total=%d stand_sent=%d token_requests=%d request_token_requests=%d airlock_values=%d airlock_checks=%d",
				name, all.total, all.charged, request.total, all.sent, all.tokens, request.tokens, e.counted.values.Load(), e.counted.checks.Load())

			if opening := opened.since(before); opening.tokens != 1 || opening.total < 1 {
				t.Fatalf("the call's own request made %d token requests in %d GitHub calls; want one token request, the mint its values read makes, or this count sees none", opening.tokens, opening.total)
			}
			if watch.total != 0 || watch.sent != 0 {
				t.Errorf("the watch of the carried call sent GitHub %d calls (%d requests, %d of them token requests) in the hour; want none", watch.total, watch.sent, watch.tokens)
			}
			if values != 1 || checks < 1 {
				t.Errorf("the proxy read the grant's values %d times and checked it %d times in the hour; want the call's own read alone, and the watch's check in the token's last minutes", values, checks)
			}
			if request.tokens != 1 {
				t.Errorf("the request after the hour made %d token requests; want one, the mint of the token it needs", request.tokens)
			}
		})
	}
}
