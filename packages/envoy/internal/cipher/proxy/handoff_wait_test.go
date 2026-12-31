package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	fencedOtherName  = "HELD_OTHER_TOKEN"
	fencedOtherValue = "the-real-other-held-token"
	handoffTarget    = "https://" + boundHost + "/v1/things"
	// handoffWait is the statement the handoff check waits for the writers of a grant's row in
	// (requests.Machine.AirlockHandoffLive).
	handoffWait = `select 1 from grants where id=$1 for share`
)

// handoffGrants is a broker's request machine as the grant source of a connection whose handoff
// the proxy checks: a managed Pod's, whose connections require the Pod's proof, where managed is
// set, and a legacy owner's, whose connections carry the hard end until, where until is set. Once
// replaced is set, every read of a connection answers that the managed Pod was replaced. Where a
// row sets afterRead, it runs once, at the end of the next read of a connection that the machine
// answers.
type handoffGrants struct {
	*countedGrants
	managed   bool
	until     time.Time
	replaced  atomic.Bool
	afterRead atomic.Pointer[func()]
}

func (g *handoffGrants) AirlockConnection(ctx context.Context, presented string) (requests.AirlockConnection, error) {
	conn, err := g.countedGrants.AirlockConnection(ctx, presented)
	if err != nil {
		return conn, err
	}
	if g.replaced.Load() {
		return requests.AirlockConnection{}, podperson.ErrManagedPodUnverified
	}
	conn.RequirePodProof, conn.LegacyOwnerUntil = g.managed, g.until
	if after := g.afterRead.Swap(nil); after != nil {
		(*after)()
	}
	return conn, nil
}

// originCall is one request a handoff origin was sent: the HTTP version it came on, and whether it
// carried value in its Authorization.
type originCall struct {
	major   int
	carried bool
}

// handoffBroker is the rig with a broker's request machine behind its proxy as newHeldBroker
// builds it, a second shared secret, HELD_OTHER_TOKEN, behind the same kind, and the bound host
// served by an origin of the row's own (handoffOrigin).
type handoffBroker struct {
	*heldBroker
	clock *clocktest.Fake
	// sent is each request the origin was sent, and each protocol a TLS handshake with it agreed
	// on.
	sent func(value string) ([]originCall, []string)
}

// newHandoffBroker builds a handoffBroker whose proxy reads the machine through grants, runs on a
// clock the row moves, and reaches an origin that offers protocol, "h2" or "http/1.1", alone. Its
// database is opened with params (storetest.Open).
func newHandoffBroker(t *testing.T, grants *handoffGrants, protocol string, params ...string) *handoffBroker {
	t.Helper()
	st := storetest.Open(t, params...)
	local := memory.New(
		policytest.Proxied(policytest.Secret(heldName, policy.OwnerShared, policy.TierAgent, heldRealValue), heldKind),
		policytest.Proxied(policytest.Secret(fencedOtherName, policy.OwnerShared, policy.TierAgent, fencedOtherValue), heldKind),
	)
	b := &handoffBroker{heldBroker: &heldBroker{st: st, local: local}, clock: clocktest.New(time.Now())}
	b.grants = &countedGrants{Machine: b.machine(t, policytest.BoundProfiled(t, local, st, heldFile))}
	grants.countedGrants = b.grants
	b.rig = newRig(t, Options{Grants: grants, Clock: b.clock})
	b.enrollmentID, b.key = ciphertest.InsertSession(t, st.Pool, heldSession)
	b.sent = handoffOrigin(t, b.rig, protocol)
	return b
}

// handoffOrigin serves the bound host for the rig's dials with an origin that offers protocol alone
// in its TLS handshake, under the authority the proxy trusts, and answers every request 200. It
// answers a read of each request the origin was sent and each protocol a handshake agreed on.
func handoffOrigin(t *testing.T, r *rig, protocol string) func(value string) ([]originCall, []string) {
	t.Helper()
	leaf, _, err := r.service.Authority().Leaf([]string{boundHost})
	if err != nil {
		t.Fatalf("the origin's certificate: %v", err)
	}
	var mu sync.Mutex
	var authorizations []string
	var majors []int
	var agreed []string
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		authorizations, majors = append(authorizations, req.Header.Get("Authorization")), append(majors, req.ProtoMajor)
		mu.Unlock()
		fmt.Fprintln(w, "the origin answered")
	}))
	origin.EnableHTTP2 = protocol == "h2"
	origin.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}, VerifyConnection: func(state tls.ConnectionState) error {
		mu.Lock()
		agreed = append(agreed, state.NegotiatedProtocol)
		mu.Unlock()
		return nil
	}}
	origin.StartTLS()
	t.Cleanup(origin.Close)
	r.dialTo[net.JoinHostPort(boundHost, "443")] = origin.Listener.Addr().String()
	return func(value string) ([]originCall, []string) {
		mu.Lock()
		defer mu.Unlock()
		calls := make([]originCall, len(majors))
		for i, major := range majors {
			calls[i] = originCall{major: major, carried: authorizations[i] == "Bearer "+value}
		}
		return calls, slices.Clone(agreed)
	}
}

// grantOf is a grant of name to the session, held behind the proxy by its own release: its id,
// its proxy password and name's placeholder.
func (b *handoffBroker) grantOf(t *testing.T, name string) (grantID, password, held string) {
	t.Helper()
	signed, err := record.Sign(b.key, heldAudience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}},
		"call the service through the proxy", "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := b.grants.Create(t.Context(), fixturePrincipal(t, b.grants.Machine, b.enrollmentID), signed, "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want a grant at once", name, request, err)
	}
	release, err := b.grants.Values(t.Context(), *request.GrantID, b.enrollmentID, requests.ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values(%s) = %+v, %v; want it held behind the proxy", name, release, err)
	}
	return *request.GrantID, release.Airlock.ProxyPassword, placeholderOf(t, release.Airlock, name, requests.SlotValue)
}

// revokeInside begins grantID's revoke through RevokeGrant and holds it inside its transaction,
// with the grant's row taken and marked revoked: a hold of the audit table keeps the revoke's
// audit row, the last write of its transaction, from being written. It answers the revoke's
// backend process, and a letGo that commits the revoke, or, unless commit is set, cancels the
// revoke's statement so that its transaction rolls back.
func (b *handoffBroker) revokeInside(t *testing.T, grantID string, commit bool) (uint32, func()) {
	t.Helper()
	ctx := t.Context()
	hold, err := b.st.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the audit table: %v", err)
	}
	t.Cleanup(func() { _ = hold.Rollback(context.Background()) })
	if _, err := hold.Exec(ctx, `lock table audit in share mode`); err != nil {
		t.Fatalf("hold the audit table: %v", err)
	}
	revoked := make(chan error, 1)
	go func() { revoked <- b.grants.RevokeGrant(ctx, grantID, b.enrollmentID, nil) }()
	holder := int32(hold.Conn().PgConn().PID())
	var early error
	revoker := testwait.Until(t, "the revoke to wait to write its audit row, or to answer", func() (int32, bool) {
		select {
		case early = <-revoked:
			return 0, true
		default:
		}
		var pid int32
		err := b.st.Pool.QueryRow(ctx, `select pid from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, holder).Scan(&pid)
		return pid, err == nil
	})
	if revoker == 0 {
		t.Fatalf("RevokeGrant answered %v before it wrote its audit row; want it held inside its transaction", early)
	}
	return uint32(revoker), func() {
		t.Helper()
		if !commit {
			if _, err := b.st.Pool.Exec(ctx, `select pg_cancel_backend($1)`, revoker); err != nil {
				t.Fatalf("cancel the revoke's statement: %v", err)
			}
			if err := testwait.Receive(t, "the cancelled revoke to answer", revoked); err == nil {
				t.Fatal("RevokeGrant answered nil once its statement was cancelled; want its transaction rolled back")
			}
		}
		if err := hold.Rollback(ctx); err != nil {
			t.Fatalf("let the audit table go: %v", err)
		}
		if commit {
			if err := testwait.Receive(t, "the revoke to commit", revoked); err != nil {
				t.Fatalf("RevokeGrant = %v once the audit table was let go; want it committed", err)
			}
		}
	}
}

// benignWriter begins a transaction that takes grantID's row for update and changes nothing. It
// answers the writer's backend process, and a letGo that runs end and then rolls the writer back.
func (b *handoffBroker) benignWriter(t *testing.T, grantID string, end func()) (uint32, func()) {
	t.Helper()
	writer, err := b.st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(t.Context(), `select 1 from grants where id=$1 for update`, grantID); err != nil {
		t.Fatalf("take grant %s's row for update: %v", grantID, err)
	}
	return writer.Conn().PgConn().PID(), func() {
		t.Helper()
		end()
		if err := writer.Rollback(t.Context()); err != nil {
			t.Fatalf("roll the writer back: %v", err)
		}
	}
}

// heldAtTheDial makes one call through the proxy that carries held, and holds the proxy's dial of
// the origin until atDial has run, so whatever atDial does comes after every check the proxy makes
// before the dial. It answers the channel the call's outcome arrives on. A call that answers before
// the proxy dials fails t.
func (b *handoffBroker) heldAtTheDial(t *testing.T, client *http.Client, held string, atDial func()) <-chan called {
	t.Helper()
	dialing, release := make(chan struct{}), make(chan struct{})
	var dialed sync.Once
	released := sync.OnceFunc(func() { close(release) })
	t.Cleanup(released)
	b.holdDial = func(ctx context.Context) context.Context {
		dialed.Do(func() {
			close(dialing)
			<-release
		})
		return ctx
	}
	done := b.callInBackground(client, http.MethodGet, handoffTarget, "", "Authorization", "Bearer "+held)
	var early called
	if reached := testwait.Until(t, "the proxy to dial the origin, or the call to answer", func() (bool, bool) {
		select {
		case <-dialing:
			return true, true
		case early = <-done:
			return false, true
		default:
			return false, false
		}
	}); !reached {
		t.Fatalf("the call answered %s before the proxy dialed the origin; want it to reach the dial", outcomeOf(early))
	}
	atDial()
	released()
	return done
}

// pastAWriter makes one call through the proxy that carries held, in which take begins a writer of
// a grant's row and answers that writer's backend process and a letGo that ends the writer. On a
// cold connection the proxy's dial of the origin is held until take has begun the writer, so the
// writer comes after every check the proxy makes before the dial; on a warm one, which opens no
// connection, take runs before the call. Either way the call must then wait behind the writer, in
// the handoff's wait for the writers of the request's grants (handoffWait), before letGo runs. It
// answers the call's outcome. A call that answers before it waits behind the writer fails t.
func (b *handoffBroker) pastAWriter(t *testing.T, client *http.Client, held string, warm bool, take func() (uint32, func())) called {
	t.Helper()
	var done <-chan called
	var early called
	var pid uint32
	var letGo func()
	if warm {
		pid, letGo = take()
		done = b.callInBackground(client, http.MethodGet, handoffTarget, "", "Authorization", "Bearer "+held)
	} else {
		done = b.heldAtTheDial(t, client, held, func() { pid, letGo = take() })
	}
	answered := false
	testwait.Until(t, "the call to wait behind the writer of its grant's row, or to answer", func() (string, bool) {
		select {
		case early = <-done:
			answered = true
			return "the call answered", true
		default:
		}
		var waiting []string
		if err := b.st.Pool.QueryRow(t.Context(), `select coalesce(array_agg(query), '{}') from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, int32(pid)).Scan(&waiting); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("the backends behind the writer run %q", waiting), slices.Contains(waiting, handoffWait)
	})
	if answered {
		t.Fatalf("the call answered %s while a writer held its grant's row; want it to wait behind that writer after the dial, before the credential leaves", outcomeOf(early))
	}
	letGo()
	return testwait.Receive(t, "the call that waited behind the writer", done)
}

// requireHandoff checks the outcome of a call that waited behind a writer and the origin it was
// carried to, which offered protocol: with status 200 the origin was sent the one request, with
// value on protocol, and the command got the forwarded answer; with any other status the origin
// was sent nothing and the command got status and code, not forwarded. Every handshake with the
// origin agreed on protocol. sentBefore is how many requests the origin was sent before the call.
func (b *handoffBroker) requireHandoff(t *testing.T, outcome called, sentBefore int, protocol, value string, status int, code string) {
	t.Helper()
	if outcome.err != nil {
		t.Fatal(outcome.err)
	}
	calls, agreed := b.sent(value)
	if len(agreed) == 0 || slices.ContainsFunc(agreed, func(p string) bool { return p != protocol }) {
		t.Fatalf("the proxy's handshakes with the origin agreed on %q; want each on %s", agreed, protocol)
	}
	forwarded := status == http.StatusOK
	want := 0
	if forwarded {
		want = 1
	}
	major := 1
	if protocol == "h2" {
		major = 2
	}
	if calls = calls[sentBefore:]; len(calls) != want || forwarded && (!calls[0].carried || calls[0].major != major) {
		t.Fatalf("the origin was sent %d request(s) %+v by the call; want %d, carrying the granted value on HTTP/%d", len(calls), calls, want, major)
	}
	if outcome.answer.StatusCode != status || outcome.answer.Header.Get(codeHeader) != code || outcome.answer.Header.Get(forwardedHeader) != strconv.FormatBool(forwarded) {
		t.Fatalf("the call answered %s; want %d %q with %s %t", outcomeOf(outcome), status, code, forwardedHeader, forwarded)
	}
}

// outcomeOf names what a call answered, for a row's failure.
func outcomeOf(c called) string {
	if c.err != nil {
		return "the error " + c.err.Error()
	}
	return fmt.Sprintf("%d %q with %s %q", c.answer.StatusCode, c.answer.Header.Get(codeHeader), forwardedHeader, c.answer.Header.Get(forwardedHeader))
}

// TestATokenlessLegacyHandoffWaitsForARevokeAfterTheDial: a call on a legacy owner's connection
// that presented no Pod proof, whose grant carries the legacy owner's hard end, while RevokeGrant
// revokes the grant: the revoke takes the grant's row while the proxy dials the origin and is held
// inside its transaction, and the call must wait behind it after the dial. A revoke that commits
// sends nothing to the origin and answers 407 GRANT_NOT_LIVE; one that rolls back lets the call
// reach the origin with the granted value. Each runs against an origin that speaks HTTP/1.1 and
// one that speaks HTTP/2.
func TestATokenlessLegacyHandoffWaitsForARevokeAfterTheDial(t *testing.T) {
	for _, protocol := range []string{"http/1.1", "h2"} {
		for _, commit := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s origin, revoke commits %t", protocol, commit), func(t *testing.T) {
				b := newHandoffBroker(t, &handoffGrants{until: time.Now().Add(time.Hour)}, protocol)
				grantID, password, held := b.grantOf(t, heldName)
				client := b.client(password)
				t.Cleanup(client.CloseIdleConnections)
				outcome := b.pastAWriter(t, client, held, false, func() (uint32, func()) { return b.revokeInside(t, grantID, commit) })
				status, code := http.StatusOK, ""
				if commit {
					status, code = http.StatusProxyAuthRequired, codeGrantNotLive
				}
				b.requireHandoff(t, outcome, 0, protocol, heldRealValue, status, code)
			})
		}
	}
}
