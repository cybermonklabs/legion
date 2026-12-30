package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestScopeTokenConfirmChecksTheRecipientOnceItDials: GitHub answers 401 to a call, and the broker
// asks GitHub whether the scope's token still works. The confirm's dial of GitHub is held. For a
// call whose handoff the proxy checks, the recipient's authority ends while the dial is held: the
// managed Pod is replaced, the grant is revoked, or the legacy owner's hard end passes. Once the
// dial goes on, GitHub must never be sent the token, and the broker drops nothing. A managed
// grant whose authority holds has its handoff checked again once the dial goes on, and its
// confirm sends GitHub the token once and drops it. An ordinary grant's confirm checks no handoff
// once it dials, and sends GitHub the token once and drops it too.
//
// The named reverts: check the recipient only before the confirm dials, and the three ended rows
// send GitHub the token; refuse every confirm once it dials, and the authorized managed row sends
// nothing; check the handoff of every confirm once it dials, and the ordinary row checks one.
// If this test fails because it is brittle, delete it.
func TestScopeTokenConfirmChecksTheRecipientOnceItDials(t *testing.T) {
	for _, row := range []struct {
		name            string
		managed, legacy bool
		end             string
		wantSent        int
		wantChecked     bool
	}{
		{"the managed Pod replaced", true, false, "replaced", 0, true},
		{"the grant revoked", true, false, "revoked", 0, true},
		{"the legacy owner's hard end passed", false, true, "legacy", 0, true},
		{"an authorized managed grant", true, false, "", 1, true},
		{"an ordinary grant", false, false, "", 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newScopeProbe(t)
			caller := p.grantFor(t, row.managed)
			if row.legacy {
				p.source.legacy.Store(caller.grantID, true)
			}
			token := p.warmThenEnd(t, caller)
			before := len(p.minting.Requests())
			dialing, release := p.holdConfirmDial(t)
			p.refused(t, caller)
			p.awaitDial(t, dialing)
			handoffs := p.source.handoffs.Load()
			p.end(t, caller, row.end)
			release()
			dropped := testwait.Receive(t, "the proxy's 401 handler to finish", p.source.done)
			sent, checked := p.sent(token, before), p.source.handoffs.Load() > handoffs
			if sent != row.wantSent || (len(dropped) != 0) != (row.wantSent != 0) || checked != row.wantChecked {
				t.Fatalf("the confirm sent GitHub the token %d time(s), dropped %q and checked the handoff once it dialed: %t; want %d time(s), names dropped only after GitHub was sent the token, and %t", sent, dropped, checked, row.wantSent, row.wantChecked)
			}
			if n := p.confirmDials.Load(); n != 1 {
				t.Fatalf("the confirm dialed GitHub %d times; want once", n)
			}
		})
	}
}

// TestARefusedScopeTokenConfirmLeavesTheTokenToTheNextGrant: two managed grants of one scope carry
// the scope's one token, and GitHub ends it. The first grant's call is refused 401, and its
// confirm's dial of GitHub is held while that grant's authority ends: its Pod is replaced, or it
// is revoked. The proxy's check once the dial goes on refuses the confirm, which then sends GitHub
// nothing and says nothing of the token: the broker starts no quiet period and the check counter
// counts nothing. The second grant's call is refused 401 next, and its confirm asks GitHub at once
// and drops the token. The control: a first confirm whose dial fails gets no answer, which starts
// the quiet period, so the second grant's refusal asks GitHub nothing.
//
// The named reverts: start the quiet period after the refused confirm, and the second grant's
// confirm waits ConfirmAgainAfter; count the refused confirm, and the counter counts an error.
// If this test fails because it is brittle, delete it.
func TestARefusedScopeTokenConfirmLeavesTheTokenToTheNextGrant(t *testing.T) {
	for _, row := range []struct {
		name, end      string
		secondConfirms bool
	}{
		{"the first grant's Pod replaced while its confirm dials", "replaced", true},
		{"the first grant revoked while its confirm dials", "revoked", true},
		{"the first confirm's dial failing", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newScopeProbe(t)
			first, second := p.grantFor(t, true), p.grantFor(t, true)
			token := p.warmThenEnd(t, first, second)
			before := len(p.minting.Requests())
			if row.end == "" {
				fail := func() error { return errors.New("GitHub is out of reach") }
				p.atDial.Store(&fail)
				p.refused(t, first)
			} else {
				dialing, release := p.holdConfirmDial(t)
				p.refused(t, first)
				p.awaitDial(t, dialing)
				p.end(t, first, row.end)
				release()
			}
			if dropped := testwait.Receive(t, "the first grant's confirm to finish", p.source.done); len(dropped) != 0 || p.sent(token, before) != 0 {
				t.Fatalf("the first grant's confirm dropped %q and sent GitHub the token %d time(s); want nothing dropped or sent", dropped, p.sent(token, before))
			}
			p.refused(t, second)
			dropped := testwait.Receive(t, "the second grant's confirm to finish", p.source.done)
			want, wantSent := []string{`broker_scope_token_checks_total{result="error"} 1`}, 0
			if row.secondConfirms {
				want, wantSent = []string{`broker_scope_token_checks_total{result="ended"} 1`}, 1
			}
			if sent, counted := p.sent(token, before), p.checked(); sent != wantSent || (len(dropped) != 0) != row.secondConfirms || !slices.Equal(counted, want) {
				t.Fatalf("the second grant's refusal sent GitHub the token %d time(s) and dropped %q, and the check counter serves %q, once %s; want %d time(s), a drop %t, and %q", sent, dropped, counted, row.name, wantSent, row.secondConfirms, want)
			}
		})
	}
}

// TestAScopeTokenConfirmStopsAtItsDeadlineWhileItsFenceWaits: two managed grants of one scope
// carry the scope's one token, and GitHub ends it. GitHub answers 401 to the first grant's call, and
// the broker asks GitHub whether the scope's token still works under the bound of a grant's read.
// The confirm's dial of GitHub is held, a writer takes the grant's row, and the dial goes on a
// second before the confirm's deadline, so the proxy's check of the handoff once the dial goes on
// waits for that writer. The confirm must stop at its own deadline, and send GitHub nothing. A stop
// in that check says nothing of the token, so the second grant's call, refused 401 next, has its
// confirm ask GitHub at once and drop the token, and the check counter counts that confirm alone.
//
// The named reverts: bound the check after the dial from a context of its own, and the confirm
// waits on for that bound past its deadline; tell the broker of the check's refusal only through
// the confirm's context's cause, which the deadline set first, and the second grant's confirm waits
// ConfirmAgainAfter while the counter counts an error.
// If this test fails because it is brittle, delete it.
func TestAScopeTokenConfirmStopsAtItsDeadlineWhileItsFenceWaits(t *testing.T) {
	p := newScopeProbe(t)
	p.rig.proxy.grantReadBound = 4 * time.Second
	caller, other := p.grantFor(t, true), p.grantFor(t, true)
	token := p.warmThenEnd(t, caller, other)
	before := len(p.minting.Requests())
	dialing, release := p.holdConfirmDial(t)
	p.refused(t, caller)
	p.awaitDial(t, dialing)
	deadline := p.source.deadline.Load()
	if deadline == nil {
		t.Fatal("the broker was asked about the token under no deadline; want the bound of a grant's read")
	}
	handoffs := p.source.handoffs.Load()
	writer, err := p.st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the writer of the grant: %v", err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(t.Context(), `select 1 from grants where id = $1 for update`, caller.grantID); err != nil {
		t.Fatalf("take the grant's row: %v", err)
	}
	testwait.Quiet(t, "the confirm held in its dial of GitHub", p.source.done, time.Until(deadline.Add(-time.Second)),
		"the confirm's deadline is a timer of the wall clock (grantReads), which no fake clock or action of the test reaches")
	release()
	var dropped []string
	stopped := testwait.Until(t, "the confirm to stop, or a second and a half to pass after its deadline", func() (bool, bool) {
		select {
		case dropped = <-p.source.done:
			return true, true
		default:
			return false, time.Now().After(deadline.Add(1500 * time.Millisecond))
		}
	})
	if !stopped {
		t.Fatalf("the confirm still waited for the check of its handoff %v after its own deadline; want it stopped at its deadline", time.Since(*deadline).Round(time.Millisecond))
	}
	if early := time.Until(*deadline); early > 0 || p.source.handoffs.Load() == handoffs {
		t.Fatalf("the confirm stopped %v before its deadline, having checked the handoff once it dialed: %t; want that check to wait for the writer until the deadline", early.Round(time.Millisecond), p.source.handoffs.Load() > handoffs)
	}
	if sent := p.sent(token, before); sent != 0 || len(dropped) != 0 {
		t.Fatalf("the confirm sent GitHub the token %d time(s) and dropped %q; want nothing sent or dropped", sent, dropped)
	}
	p.refused(t, other)
	dropped = testwait.Receive(t, "the second grant's confirm to finish", p.source.done)
	want := []string{`broker_scope_token_checks_total{result="ended"} 1`}
	if sent, counted := p.sent(token, before), p.checked(); sent != 1 || len(dropped) == 0 || !slices.Equal(counted, want) {
		t.Fatalf("the second grant's refusal after the first confirm stopped at its deadline sent GitHub the token %d time(s) and dropped %q, and the check counter serves %q; want once, a drop, and %q", sent, dropped, counted, want)
	}
}

// TestAScopeTokenConfirmWhoseFencePassesAfterItsDeadlineSendsNothing: two managed grants of one
// scope carry the scope's one token, and GitHub ends it. GitHub answers 401 to the first grant's
// call, and the broker asks GitHub whether the scope's token still works under the bound of a
// grant's read. The proxy's check of the handoff once the confirm's dial goes on passes, but
// answers only once the confirm's deadline has passed. The confirm must send GitHub nothing and
// say nothing of the token, so the second grant's call, refused 401 next, has its confirm ask
// GitHub at once and drop the token: GitHub is sent the token once in all, and the check counter
// counts that confirm alone.
//
// The named revert: end the confirm at its check of the handoff only when that check refuses, and
// the first confirm goes on past its deadline to an error the broker counts and quiets the token
// for, so the second grant's confirm waits ConfirmAgainAfter.
// If this test fails because it is brittle, delete it.
func TestAScopeTokenConfirmWhoseFencePassesAfterItsDeadlineSendsNothing(t *testing.T) {
	p := newScopeProbe(t)
	p.rig.proxy.grantReadBound = 4 * time.Second
	caller, other := p.grantFor(t, true), p.grantFor(t, true)
	token := p.warmThenEnd(t, caller, other)
	before := len(p.minting.Requests())
	dialing, release := p.holdConfirmDial(t)
	p.refused(t, caller)
	p.awaitDial(t, dialing)
	p.source.passLate.Store(true)
	release()
	dropped := testwait.Receive(t, "the first grant's confirm to finish", p.source.done)
	if asked, answer := p.source.lastHandoff(); p.source.passLate.Load() || !asked || answer != nil {
		t.Fatalf("the first grant's confirm checked its handoff once it dialed: %t, and that check answered %v before it was held; want it passed, then held past the confirm's deadline", !p.source.passLate.Load(), answer)
	}
	if len(dropped) != 0 {
		t.Fatalf("the first grant's confirm, whose check of its handoff passed after its deadline, dropped %q; want nothing dropped", dropped)
	}
	p.refused(t, other)
	dropped = testwait.Receive(t, "the second grant's confirm to finish", p.source.done)
	want := []string{`broker_scope_token_checks_total{result="ended"} 1`}
	if sent, counted := p.sent(token, before), p.checked(); sent != 1 || len(dropped) == 0 || !slices.Equal(counted, want) {
		t.Fatalf("after a first confirm whose check of its handoff passed after its deadline, GitHub was sent the token %d time(s) in all, the second grant's confirm dropped %q, and the check counter serves %q; want once, a drop, and %q", sent, dropped, counted, want)
	}
}

// TestAScopeTokenConfirmSentBeforeItsRetryIsRefusedCounts: two managed grants of one scope carry
// the scope's one token, and GitHub ends it. The broker's transport to GitHub holds a connection
// kept alive from an earlier check of the token, which GitHub hangs up once it has read the next
// request on it. GitHub answers 401 to the first grant's call, and the broker's confirm of the
// token goes out on that connection: the proxy's check of the handoff passes and GitHub is sent
// the token, and the transport makes the confirm again on a new connection, whose dial replaces
// the first grant's Pod, so the check of the handoff there refuses it. GitHub was sent the token,
// so the broker counts the confirm as an error and starts the token's quiet period: the second
// grant's call, refused 401 next, has its confirm ask GitHub nothing.
//
// The named revert: tell the broker that the confirm ended in the check of its handoff whenever
// the check of its latest connection refused it, and the check counter counts nothing, and the
// second grant's confirm sends GitHub the token again.
// If this test fails because it is brittle, delete it.
func TestAScopeTokenConfirmSentBeforeItsRetryIsRefusedCounts(t *testing.T) {
	p := newScopeProbe(t)
	caller, other := p.grantFor(t, true), p.grantFor(t, true)
	token := p.warmThenEnd(t, caller, other)
	p.hangUp.Store(true)
	if alive, err := p.grants.machine.Load().ScopeTokenCheck(t.Context(), token, 0); alive || err != nil {
		t.Fatalf("the check that leaves the broker a connection to GitHub kept alive answered %t, %v; want the ended token refused", alive, err)
	}
	before, dials := len(p.minting.Requests()), p.confirmDials.Load()
	replace := func() error {
		p.source.replaced.Store(caller.grantID, true)
		return nil
	}
	p.atDial.Store(&replace)
	p.refused(t, caller)
	dropped := testwait.Receive(t, "the first grant's confirm to finish", p.source.done)
	_, answer := p.source.lastHandoff()
	if sent, redials, unverified := p.sent(token, before), p.confirmDials.Load()-dials, p.source.unverified.Load(); sent != 1 || redials != 1 || unverified == 0 || answer == nil {
		t.Fatalf("the confirm sent GitHub the token %d time(s) and dialed %d time(s), its recipient was refused as a replaced Pod %d time(s), and the latest check of its handoff answered %v; want it sent once on the kept-alive connection, made again on one new dial, and refused there by the check of its handoff, which found the Pod replaced", sent, redials, unverified, answer)
	}
	want := []string{`broker_scope_token_checks_total{result="error"} 1`}
	if counted := p.checked(); len(dropped) != 0 || !slices.Equal(counted, want) {
		t.Fatalf("the confirm sent on its first connection and refused on its second dropped %q, and the check counter serves %q; want nothing dropped, and %q", dropped, counted, want)
	}
	p.refused(t, other)
	dropped = testwait.Receive(t, "the second grant's confirm to finish", p.source.done)
	if sent, counted := p.sent(token, before), p.checked(); sent != 1 || len(dropped) != 0 || !slices.Equal(counted, want) {
		t.Fatalf("the second grant's refusal within the quiet period sent GitHub the token %d time(s) in all and dropped %q, and the check counter serves %q; want once in all, nothing dropped, and %q", sent, dropped, counted, want)
	}
}

// probeGrants is the rig's grant source with each grant's recipient as the test sets it: a managed
// grant asks for the fixture's Pod proof and fails once its Pod is replaced, and a legacy grant's
// owner holds it until until. It counts the handoff checks it is asked and the recipient checks a
// replaced Pod fails (unverified), keeps what the latest handoff check answered (lastHandoff),
// answers the next handoff check only once that check's context has ended while passLate is set,
// which that check clears, keeps the deadline of the latest confirm of a scope's token, and sends
// what each confirm dropped to done.
type probeGrants struct {
	*rolledGrants
	managed, replaced, legacy sync.Map
	until                     time.Time
	handoffs, unverified      atomic.Int64
	passLate                  atomic.Bool
	answer                    atomic.Pointer[error]
	deadline                  atomic.Pointer[time.Time]
	done                      chan []string
}

func (g *probeGrants) AirlockConnection(ctx context.Context, password string) (requests.AirlockConnection, error) {
	grant, err := g.rolledGrants.AirlockConnection(ctx, password)
	if err != nil {
		return grant, err
	}
	if _, managed := g.managed.Load(grant.GrantID); managed {
		if requests.AirlockPodToken(ctx) != fixturePodProof {
			return requests.AirlockConnection{}, podperson.ErrManagedPodProofRequired
		}
		if _, replaced := g.replaced.Load(grant.GrantID); replaced {
			g.unverified.Add(1)
			return requests.AirlockConnection{}, podperson.ErrManagedPodUnverified
		}
		grant.RequirePodProof = true
	}
	if _, legacy := g.legacy.Load(grant.GrantID); legacy {
		until := g.until
		grant.LegacyOwnerUntil, grant.Expires = until, &until
	}
	return grant, nil
}

func (g *probeGrants) AirlockHandoffLive(ctx context.Context, grants map[string]string, verify func(context.Context) error) error {
	g.handoffs.Add(1)
	err := g.rolledGrants.AirlockHandoffLive(ctx, grants, verify)
	g.answer.Store(&err)
	if g.passLate.CompareAndSwap(true, false) {
		<-ctx.Done()
	}
	return err
}

// lastHandoff is whether the source was asked a handoff check, and what the latest one answered
// before any hold of passLate.
func (g *probeGrants) lastHandoff() (bool, error) {
	answer := g.answer.Load()
	if answer == nil {
		return false, nil
	}
	return true, *answer
}

func (g *probeGrants) ScopeTokenRefused(ctx context.Context, token string) []string {
	if deadline, ok := ctx.Deadline(); ok {
		g.deadline.Store(&deadline)
	}
	dropped := g.rolledGrants.ScopeTokenRefused(ctx, token)
	g.done <- dropped
	return dropped
}

// scopeProbe is a profile rig whose broker confirms a scope's token GitHub refused at the rig's
// GitHub stand-in, through a transport whose next dial runs atDial first and, while hangUp is set,
// which that dial clears, makes its connection a hungUpConn, and counts each confirm in checks.
type scopeProbe struct {
	*profileRig
	source                 *probeGrants
	start                  time.Time
	proxyClock, scopeClock *clocktest.Fake
	checks                 *metrics.Registry
	atDial                 atomic.Pointer[func() error]
	hangUp                 atomic.Bool
	confirmDials           atomic.Int32
	callers                int
}

// hungUpConn is a connection to the rig's GitHub stand-in that GitHub hangs up once it has read a
// request it does not answer: from its first write after it read an answer, each read closes the
// connection and answers io.EOF, and what the stand-in answered is never read.
type hungUpConn struct {
	net.Conn
	answered, hungUp atomic.Bool
}

func (c *hungUpConn) Write(b []byte) (int, error) {
	if c.answered.Load() {
		c.hungUp.Store(true)
	}
	return c.Conn.Write(b)
}

func (c *hungUpConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if c.hungUp.Load() {
		_ = c.Conn.Close()
		return 0, io.EOF
	}
	if n > 0 {
		c.answered.Store(true)
	}
	return n, err
}

type scopeCaller struct {
	grantID, enrollmentID, auth string
	client                      *http.Client
}

const scopeProbeTarget = "https://" + boundHost + profileRepository

func newScopeProbe(t *testing.T) *scopeProbe {
	t.Helper()
	start := time.Now()
	p := &scopeProbe{
		source:     &probeGrants{until: start.Add(time.Second), done: make(chan []string, 1)},
		start:      start,
		proxyClock: clocktest.New(start),
		scopeClock: clocktest.New(start),
		checks:     metrics.New(),
	}
	p.profileRig = newProfileRigWithGrants(t, readProfile(githubname.ValueToken, readOnly, scopeAllow), readWorld(),
		Options{Clock: p.proxyClock, GitHubAPIHost: boundHost}, func(source *rolledGrants) GrantSource {
			p.source.rolledGrants = source
			return p.source
		})
	toGitHub := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		p.confirmDials.Add(1)
		if at := p.atDial.Swap(nil); at != nil {
			if err := (*at)(); err != nil {
				return nil, err
			}
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err == nil && p.hangUp.Swap(false) {
			conn = &hungUpConn{Conn: conn}
		}
		return conn, err
	}}
	t.Cleanup(toGitHub.CloseIdleConnections)
	machine := p.grants.machine.Load()
	machine.Clock = p.scopeClock
	machine.ScopeTokenChecks = requests.NewScopeTokenChecks(p.checks)
	machine.ScopeTokenCheck = secrets.GitHubApp{Base: p.minting.URL(), HTTP: &http.Client{Transport: toGitHub}}.TokenLive
	return p
}

func (p *scopeProbe) grantFor(t *testing.T, managed bool) scopeCaller {
	t.Helper()
	enrollmentID, key := p.enrollmentID, p.key
	if p.callers > 0 {
		enrollmentID, key = ciphertest.InsertSession(t, p.st.Pool, profileOperator)
	}
	p.callers++
	grantID, grant := p.grantAs(t, enrollmentID, key, profileName, profileTarget, nil)
	client := p.client(grant.ProxyPassword)
	if managed {
		p.source.managed.Store(grantID, true)
		client = clientWithProxyProof(t, p.rig, listenForProxyProof(t, p.rig), grant.ProxyPassword, fixturePodProof)
	}
	t.Cleanup(client.CloseIdleConnections)
	return scopeCaller{grantID: grantID, enrollmentID: enrollmentID, auth: "Bearer " + placeholderOf(t, grant, profileName, requests.SlotValue), client: client}
}

func (p *scopeProbe) warmThenEnd(t *testing.T, callers ...scopeCaller) string {
	t.Helper()
	var token string
	for i, caller := range callers {
		answer, body := p.get(caller.client, scopeProbeTarget, "Authorization", caller.auth)
		if answer.StatusCode != http.StatusOK || len(p.requests()) != i+1 {
			t.Fatalf("warm-up %d answered %d %s with %d upstream requests; want a forwarded 200", i+1, answer.StatusCode, body, len(p.requests()))
		}
		if carried := carriedToken(t, p.requests()[i]); token == "" {
			token = carried
		} else if carried != token {
			t.Fatalf("warm-up %d carried a token of its own; want the scope's one token", i+1)
		}
	}
	p.scopeClock.Set(p.start.Add(requests.MintedGrace))
	p.stand.EndTokens()
	return token
}

func (p *scopeProbe) refused(t *testing.T, caller scopeCaller) {
	t.Helper()
	if answer, _ := p.get(caller.client, scopeProbeTarget, "Authorization", caller.auth); answer.StatusCode != http.StatusUnauthorized || answer.Header.Get(forwardedHeader) != "true" {
		t.Fatalf("the call after the tokens ended answered %d, forwarded %q; want GitHub's 401, forwarded", answer.StatusCode, answer.Header.Get(forwardedHeader))
	}
}

func (p *scopeProbe) holdConfirmDial(t *testing.T) (<-chan struct{}, func()) {
	dialing, release := make(chan struct{}), make(chan struct{})
	released := sync.OnceFunc(func() { close(release) })
	t.Cleanup(released)
	hold := func() error {
		close(dialing)
		<-release
		return nil
	}
	p.atDial.Store(&hold)
	return dialing, released
}

func (p *scopeProbe) awaitDial(t *testing.T, dialing <-chan struct{}) {
	t.Helper()
	var dropped []string
	if reached := testwait.Until(t, "the confirm to dial GitHub, or the proxy's 401 handler to finish", func() (bool, bool) {
		select {
		case <-dialing:
			return true, true
		case dropped = <-p.source.done:
			return false, true
		default:
			return false, false
		}
	}); !reached {
		t.Fatalf("the proxy's 401 handler finished, dropping %q, before the confirm dialed GitHub; want the confirm to reach its dial", dropped)
	}
}

func (p *scopeProbe) end(t *testing.T, caller scopeCaller, how string) {
	t.Helper()
	switch how {
	case "replaced":
		p.source.replaced.Store(caller.grantID, true)
	case "revoked":
		if err := p.grants.machine.Load().RevokeGrant(t.Context(), caller.grantID, caller.enrollmentID, nil); err != nil {
			t.Fatalf("revoke the grant while its confirm dials: %v", err)
		}
	case "legacy":
		p.proxyClock.Set(p.source.until)
	}
}

func (p *scopeProbe) sent(token string, from int) int {
	sent := 0
	for _, seen := range p.minting.Requests()[from:] {
		if seen.Header.Get("Authorization") == "Bearer "+token {
			sent++
		}
	}
	return sent
}

func (p *scopeProbe) checked() []string {
	var samples []string
	for line := range strings.Lines(string(p.checks.Text("broker_scope_token_checks_total"))) {
		if strings.HasPrefix(line, "broker_scope_token_checks_total{") {
			samples = append(samples, strings.TrimSuffix(line, "\n"))
		}
	}
	slices.Sort(samples)
	return samples
}
