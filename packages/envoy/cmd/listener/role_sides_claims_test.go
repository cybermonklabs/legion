//go:build testhooks

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testcheckout"
)

const sidesThird = "ses_sides_third"

type lateWrites struct {
	mu      sync.Mutex
	passes  int
	holds   bool
	waiting []func()
}

type lateConn struct {
	net.Conn
	writes *lateWrites
}

func (c lateConn) Write(p []byte) (int, error) {
	c.writes.mu.Lock()
	defer c.writes.mu.Unlock()
	if !c.writes.holds && bytes.Contains(p, []byte(native.RoleServicePrefix+native.RoleCallVerbClaim+".")) {
		c.writes.holds = c.writes.passes == 0
		c.writes.passes--
	}
	if !c.writes.holds {
		return c.Conn.Write(p)
	}
	late := slices.Clone(p)
	c.writes.waiting = append(c.writes.waiting, func() { _, _ = c.Conn.Write(late) })
	return len(p), nil
}

func (w *lateWrites) letGo() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, write := range w.waiting {
		write()
	}
	w.holds, w.waiting = false, nil
}

func (w *lateWrites) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	return lateConn{conn, w}, err
}

func (r *sidesRig) atCall(call int32, then func()) (restore func()) {
	service := r.deps.sides.service
	inner, calls := service.conn, atomic.Int32{}
	service.conn = func() *natsgo.Conn {
		if calls.Add(1) == call {
			then()
		}
		return inner()
	}
	return func() { service.conn = inner }
}

func (r *sidesRig) claimsDirectly(t *testing.T, session, role string) uint64 {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	direct := *r.deps.sides.service
	direct.conn = func() *natsgo.Conn { return r.admin }
	caller := roleCaller{
		Kind: native.RoleCallerSession, Identity: session, Session: session, Process: "epoch-1",
		Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{name.Project}, OnBehalfOf: "person:outside@example.com"},
	}
	answer, err := direct.claim(testwait.Context(t), caller, native.RoleClaimRequest{
		Role: name.Role, Project: name.Project, ClientInstanceID: "epoch-1", Mode: native.RoleClaimModeHard,
	})
	if err != nil || answer.Result != native.RoleClaimResultHeld {
		t.Fatalf("the direct claim of %s by %s answered %+v: %v", role, session, answer, err)
	}
	return answer.HolderEpoch
}

func requireLostClaim(t *testing.T, answer *httptest.ResponseRecorder, act string) {
	t.Helper()
	requireStatus(t, answer, http.StatusServiceUnavailable, act)
	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeBusUnanswered || strings.Contains(refusal.Error, "Nothing was stored or changed") {
		t.Errorf("%s answered %s, want the code %s and that it may have been carried out", act, answer.Body, listenerwire.CodeBusUnanswered)
	}
}

func TestAClaimThatIsLongOnItsWayTakesTheRoleFromNobodyWhoCameLater(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		before  func(t *testing.T, rig *sidesRig, third string)
		refused bool
	}{
		{"held by a third session", func(t *testing.T, rig *sidesRig, third string) { rig.takes(t, third, sidesThird, sidesRole) }, false},
		{"free, and held before", func(t *testing.T, rig *sidesRig, third string) {
			rig.takes(t, third, sidesThird, sidesRole)
			requireStatus(t, rig.release(t, third, sidesThird, "epoch-1", sidesRole), http.StatusOK, "the third session's release")
		}, false},
		{"never held", func(*testing.T, *sidesRig, string) {}, false},
		{"held, and nobody can say which projects are private", func(t *testing.T, rig *sidesRig, _ string) {
			const hidden = "ses_sides_hidden"
			rig.takes(t, rig.register(t, hidden, "epoch-1", "PRIV"), hidden, sidesRole)
			rig.makePrivate(t, "PRIV")
			rolestoretest.Drop(t, rig.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)
		}, false},
		{"free, and overtaken once before", func(*testing.T, *sidesRig, string) {}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			late, next, third := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA"), rig.register(t, sidesThird, "epoch-1", "INFRA")
			row.before(t, rig, third)

			writes := &lateWrites{}
			slow, err := natsgo.Connect(rig.url, natsgo.SetCustomDialer(writes), natsgo.NoReconnect())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(slow.Close)
			service := rig.deps.sides.service
			answers := make(chan *natsgo.Msg, 64)
			if _, err := rig.admin.ChanSubscribe(service.replies+".>", answers); err != nil {
				t.Fatal(err)
			}
			if err := rig.admin.Flush(); err != nil {
				t.Fatal(err)
			}
			hears := service.conn
			service.conn = func() *natsgo.Conn { return slow }
			if row.refused {
				defer rig.atCall(2, func() { rig.claimsDirectly(t, sidesThird, sidesRole) })()
				writes.passes = 1
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- rig.claimRole(t, late, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole})
			}()
			testwait.Eventually(t, "the claim to be on its way", func() bool {
				writes.mu.Lock()
				defer writes.mu.Unlock()
				return len(writes.waiting) != 0
			})
			rig.harness.sessionClock.Advance(listenerSendRequestBudget)
			requireLostClaim(t, testwait.Receive(t, "the claim to end with its caller's time", answered), "a claim that is still on its way")
			service.conn = hears

			epoch := rig.takes(t, next, sidesOther, sidesRole)
			if err := rig.admin.Flush(); err != nil {
				t.Fatal(err)
			}
			for len(answers) != 0 {
				<-answers
			}
			writes.letGo()
			testwait.Receive(t, "the service's answer to the late claim", answers)
			if held := rig.storedHolder(t, sidesRole); held.session != sidesOther || held.epoch != epoch {
				t.Errorf("after the late claim the lease is %+v, want %s with epoch %d", held, sidesOther, epoch)
			}
		})
	}
}

func TestAHardClaimThatIsOvertakenWhileItsCallerWaitsStillGetsTheRole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		held, unknown bool
	}{
		{"held before", true, false},
		{"free before", false, false},
		{"held before, and nobody knows whether either holder runs", true, true},
		{"free before, and nobody knows whether the holder in between runs", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token, third := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesThird, "epoch-1", "INFRA")
			rig.register(t, sidesOther, "epoch-1", "INFRA")
			if row.held {
				rig.takes(t, third, sidesThird, sidesRole)
			}
			if row.unknown {
				rig.dropsPresence(t, sidesThird, "epoch-1")
				rig.dropsPresence(t, sidesOther, "epoch-1")
			}
			between := uint64(0)
			calls := rig.watchCalls(t)
			restore := rig.atCall(2, func() { between = rig.claimsDirectly(t, sidesOther, sidesRole) })
			epoch := rig.takes(t, token, sidesHolder, sidesRole)
			restore()
			claims := rig.claimsAmong(t, calls)
			if last := claims[len(claims)-1]; last.Mode != native.RoleClaimModeHard || last.IfEpoch == nil || *last.IfEpoch != between {
				t.Errorf("the claim that was sent again is %+v, want a hard one under epoch %d", last, between)
			}
			if between == 0 || epoch <= between {
				t.Errorf("the claim got epoch %d after one with epoch %d came in between, want a later one", epoch, between)
			}
			if lease := rig.lease(t, sidesRole); lease.Holder == nil || lease.Holder.Session != sidesHolder {
				t.Errorf("the lease is %+v (holder %+v), want %s, who claimed last", lease, lease.Holder, sidesHolder)
			}
		})
	}
}

func TestAHardClaimGetsTheRoleAtOnceWhileNobodyKnowsWhetherTheHolderRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, session, process string }{
		{"the holder's own session, from a new process", sidesHolder, "epoch-2"},
		{"another session", sidesOther, "epoch-1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			tokens := map[string]string{}
			for _, session := range []string{sidesHolder, sidesOther} {
				tokens[session] = rig.register(t, session, "epoch-1", "INFRA")
			}
			epoch := rig.takes(t, tokens[sidesHolder], sidesHolder, sidesRole)
			rig.dropsPresence(t, sidesHolder, "epoch-1")
			requireFollowsRole(t, rig, "before the claims", sidesHolder, true)
			claim := map[string]any{"session_id": row.session, "role": sidesRole, "client_instance_id": row.process}
			const why = "it cannot say now who holds the role"
			requireTryAgain(t, rig.claimRole(t, tokens[row.session], "/v1/roles/set-if-holder", claim), "a claim with a condition", listenerwire.CodeRoleClaimNotWritten, "", why)
			claim["soft"] = true
			requireTryAgain(t, rig.claimRole(t, tokens[row.session], "/v1/roles/set", claim), "a soft claim", listenerwire.CodeRoleClaimNotWritten, "", why)
			if held := rig.storedHolder(t, sidesRole); held.session != sidesHolder || held.epoch != epoch {
				t.Errorf("after both the lease is %+v, want %s with epoch %d", held, sidesHolder, epoch)
			}

			delete(claim, "soft")
			calls := rig.watchCalls(t)
			requireStatus(t, rig.claimRole(t, tokens[row.session], "/v1/roles/set", claim), http.StatusOK, "a hard claim")
			if claims := rig.claimsAmong(t, calls); len(claims) != 1 || claims[0].Mode != native.RoleClaimModeHard || claims[0].IfEpoch == nil || *claims[0].IfEpoch != epoch {
				t.Errorf("the service got the claims %+v, want one hard one under epoch %d", claims, epoch)
			}
			if held := rig.storedHolder(t, sidesRole); held.session != row.session || held.process != row.process || held.epoch <= epoch {
				t.Errorf("after the hard claim the lease is %+v, want %s in process %s with an epoch after %d", held, row.session, row.process, epoch)
			}
			for _, session := range []string{sidesHolder, sidesOther} {
				requireFollowsRole(t, rig, "after the hard claim", session, session == row.session)
			}
		})
	}
}

func (r *sidesRig) dropsPresence(t *testing.T, session, process string) {
	t.Helper()
	presence, err := native.PresenceKey(session, process)
	if err != nil {
		t.Fatal(err)
	}
	rolestoretest.Drop(t, r.admin, native.PresenceBucket, presence)
}

func requireFollowsRole(t *testing.T, rig *sidesRig, when, session string, want bool) {
	t.Helper()
	interest, err := rig.deps.registry.ReadInterestFromLeader(testwait.Context(t), session)
	if err != nil {
		t.Fatal(err)
	}
	if follows := slices.Contains(interest.Topics, contracts.RoleTopicPrefix+sidesRole); follows != want {
		t.Errorf("%s the record of %s has the topics %v, want the role's among them: %t", when, session, interest.Topics, want)
	}
}

func TestASoftClaimThatTheServiceRefusesIsSentOnce(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	holder, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, holder, sidesHolder, sidesRole)
	calls := rig.watchCalls(t)
	requireStatus(t, rig.claimRole(t, other, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesRole, "soft": true}), http.StatusConflict, "a soft claim of a role that a live session holds")
	if claims := rig.claimsAmong(t, calls); len(claims) != 1 || claims[0].Mode != native.RoleClaimModeSoft {
		t.Errorf("the service got the claims %+v, want one soft one", claims)
	}
}

func (r *sidesRig) claimsAmong(t *testing.T, calls <-chan *natsgo.Msg) []native.RoleClaimRequest {
	t.Helper()
	const end = native.RoleServicePrefix + "end.listener.calls"
	if err := r.admin.Publish(end, nil); err != nil {
		t.Fatal(err)
	}
	var claims []native.RoleClaimRequest
	for {
		call := testwait.Receive(t, "the calls of the service", calls)
		if call.Subject == end {
			return claims
		}
		if !strings.HasPrefix(call.Subject, native.RoleServicePrefix+native.RoleCallVerbClaim+".") {
			continue
		}
		claim, err := native.DecodeRoleClaimRequest(call.Data)
		if err != nil {
			t.Fatalf("decode the claim %s: %v", call.Data, err)
		}
		claims = append(claims, claim)
	}
}

func (r *sidesRig) answersInPlaceOfTheService(t *testing.T, read native.RoleLeaseRead, claim native.RoleClaimAnswer) (end func()) {
	t.Helper()
	conn := testnats.Connect(t, r.url)
	encoded := map[string][]byte{}
	var err error
	if encoded[native.RoleCallVerbRead], err = native.EncodeRoleLeaseRead(read); err != nil {
		t.Fatal(err)
	}
	if encoded[native.RoleCallVerbClaim], err = native.EncodeRoleClaimAnswer(claim); err != nil {
		t.Fatal(err)
	}
	for verb, answer := range encoded {
		if _, err := conn.Subscribe(native.RoleServicePrefix+verb+".listener.>", func(call *natsgo.Msg) { _ = call.Respond(answer) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return conn.Close
}

func TestAClaimThatTheServiceDoesNotSettleCountsAsLostUnlessItHasACondition(t *testing.T) {
	t.Parallel()
	for _, overtaken := range []bool{true, false} {
		t.Run(map[bool]string{true: "another session claims before the repeat", false: "the caller repeats"}[overtaken], func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token, next := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, "INFRA.elsewhere")
			epoch := rig.claimsDirectly(t, sidesHolder, sidesRole)
			rig.stopService(t)
			end := rig.answersInPlaceOfTheService(t, native.RoleLeaseRead{Result: native.LeaseResultNoLease},
				native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 1000})
			claim := map[string]any{"session_id": sidesHolder, "role": sidesRole}
			requireLostClaim(t, rig.claimRole(t, token, "/v1/roles/set", claim), "a claim that the service took no word on")
			requireTryAgain(t, rig.claimRole(t, token, "/v1/roles/set-if-holder", claim), "a claim with a condition", listenerwire.CodeRoleClaimNotWritten, "", "it took no claim now")
			end()
			rig.startService(t)

			if overtaken {
				epoch = rig.takes(t, next, sidesOther, sidesRole)
			}
			repeat := rig.claimRole(t, token, "/v1/roles/set-if-holder", claim)
			want, holder := http.StatusOK, sidesHolder
			if overtaken {
				want, holder = http.StatusConflict, sidesOther
			}
			requireStatus(t, repeat, want, "the repeat that the released client makes after a lost answer")
			if lease := rig.lease(t, sidesRole); lease.Holder == nil || lease.Holder.Session != holder || lease.HolderEpoch != epoch {
				t.Errorf("after the repeat the lease is %+v (holder %+v), want %s with epoch %d", lease, lease.Holder, holder, epoch)
			}
		})
	}
}

// clientTransport names another copy of the client's transport.ts than the repository's: a release's, or a bundle below
// the runfiles.
const clientTransport = "ENVOY_CLIENT_TRANSPORT"

const clientClaims = `
const { createEnvoyClient } = await import(process.env.TRANSPORT);
const requests = [];
const client = createEnvoyClient({
  baseUrl: process.env.LISTENER,
  fetch: async (input, init) => {
    const response = await fetch(input, init);
    requests.push(new URL(response.url).pathname + " " + response.status);
    return response;
  },
  credential: {
    headers: () => ({ authorization: "Bearer " + process.env.TOKEN }),
    secret: () => process.env.TOKEN,
    allowAnonymousFallback: false,
  },
});
const { claimed, holder } = await client.setRole({
  sessionID: process.env.SESSION,
  role: process.env.ROLE,
  clientInstanceID: "epoch-1",
  retryUnansweredConditionally: true,
});
console.log(JSON.stringify({ requests, claimed, holder }));
`

func clientCommand(t *testing.T, env ...string) *exec.Cmd {
	t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	transport := os.Getenv(clientTransport)
	switch {
	case transport == "":
		transport = filepath.Join(testcheckout.RepositoryRoot(t), "packages", "envoy-client", "src", "transport.ts")
	case !filepath.IsAbs(transport):
		transport = filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(transport), "transport.js")
	}
	command := exec.CommandContext(testwait.Context(t), bun, "-e", clientClaims)
	command.Dir = t.TempDir()
	command.Env = append(env, "TRANSPORT="+transport, "PATH="+os.Getenv("PATH"), "HOME="+command.Dir, "TMPDIR="+command.Dir, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0")
	return command
}

func TestTheClientRepeatsAClaimThatTheServiceLeftOpenWithAConditionAndTakesTheRoleFromNobody(t *testing.T) {
	t.Parallel()
	for _, overtaken := range []bool{false, true} {
		t.Run(map[bool]string{false: "nobody claims before the repeat", true: "another session claims before the repeat"}[overtaken], func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			for _, session := range []string{sidesHolder, sidesOther} {
				rig.register(t, session, "epoch-1", "INFRA")
			}
			service := rig.deps.sides.service
			subject, err := native.RoleServiceSubject(native.RoleCallVerbClaim, native.RoleCallerListener, service.identity, service.contextID)
			if err != nil {
				t.Fatal(err)
			}
			unsettled, err := native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 1000})
			if err != nil {
				t.Fatal(err)
			}
			const aside = "test.the-first-claim"
			relay := testnats.StartUnansweredRelayOn(t, rig.url, subject)
			relay.Misdirect(0, 1, aside)
			through, between := testnats.Connect(t, relay.URL()), testnats.Connect(t, rig.url, natsgo.CustomInboxPrefix(service.replies))
			service.conn = func() *natsgo.Conn { return through }
			claims := make(chan *natsgo.Msg, 1)
			if _, err := between.ChanSubscribe(aside, claims); err != nil {
				t.Fatal(err)
			}
			if err := between.Flush(); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Host = "127.0.0.1:9020"
				rig.shared.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)

			said := make(chan string, 1)
			command := clientCommand(t, "LISTENER="+server.URL, "TOKEN="+privShared, "SESSION="+sidesHolder, "ROLE="+sidesRole)
			go func() {
				output, err := command.CombinedOutput()
				if err != nil {
					output = append(output, err.Error()...)
				}
				said <- string(output)
			}()
			claim := testwait.Receive(t, "the client's first claim on its way to the service", claims)
			written, err := between.RequestMsgWithContext(testwait.Context(t), &natsgo.Msg{Subject: subject, Header: claim.Header, Data: claim.Data})
			if err != nil {
				t.Fatal(err)
			}
			granted, err := native.DecodeRoleClaimAnswer(written.Data)
			if err != nil || granted.Result != native.RoleClaimResultHeld {
				t.Fatalf("UNKNOWN: the service answered the first claim with %s (%v), want it written", written.Data, err)
			}
			holder, epoch, answer := sidesHolder, granted.HolderEpoch, `{"requests":["/v1/roles/set 503","/v1/roles/set-if-holder 200"],"claimed":true}`
			if overtaken {
				holder, epoch = sidesOther, rig.claimsDirectly(t, sidesOther, sidesRole)
				answer = fmt.Sprintf(`{"requests":["/v1/roles/set 503","/v1/roles/set-if-holder 409"],"claimed":false,"holder":%q}`, sidesOther)
			}
			if err := claim.Respond(unsettled); err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(testwait.Receive(t, "the client to end", said)); got != answer {
				t.Errorf("the client says %s, want %s", got, answer)
			}
			if lease := rig.lease(t, sidesRole); lease.Holder == nil || lease.Holder.Session != holder || lease.HolderEpoch != epoch {
				t.Errorf("the lease is %+v (holder %+v), want %s with epoch %d", lease, lease.Holder, holder, epoch)
			}
		})
	}
}

// newLaneRig has the interest row of sidesHolder follow the notices of the controller of PRIV, which is private. So each
// write of the row reads who holds the controller's role. After moves, the next call finds that the listener serves
// that role, and hears that the role moves once it reads who holds it.
func newLaneRig(t *testing.T) (rig *sidesRig, controller string, moves func()) {
	t.Helper()
	lane := contracts.LegionNoticeTopicPrefix + "priv" + contracts.ControllerNoticeSuffix
	controller, _ = bus.ControllerNoticeRole(lane)
	rig = newSidesRig(t, onListener(sidesSmall, controller), onService())
	rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.makePrivate(t, "PRIV")
	row, held := rig.deps.registry.Cached(sidesHolder)
	if !held {
		t.Fatal("UNKNOWN: the listener holds no interest row of the session that it has just registered")
	}
	row.Topics = append(slices.Clone(row.Topics), lane)
	value, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rows.Put(sidesHolder, value); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the listener to hold the row with the notice lane", func() bool {
		row, _ := rig.deps.registry.Cached(sidesHolder)
		return slices.Contains(row.Topics, lane)
	})
	return rig, controller, rig.refusesFrom(controller, 2, rig.deps.sides.away(controller, roleMoves))
}

// refusesFrom gives what has the registry hear err from this ask on, whenever it asks whether the listener serves role.
func (r *sidesRig) refusesFrom(role string, ask int32, err error) func() {
	var asked atomic.Int32
	return func() {
		asked.Store(0)
		r.deps.registry.GuardRoles(func(of string) error {
			if of == role && asked.Add(1) >= ask {
				return err
			}
			return r.deps.sides.serves(of)
		}, r.deps.sides.namesHolder)
	}
}

func (r *sidesRig) namesOnlyToWhoMayKnow(t *testing.T, act, path string, fields map[string]any, controller string, moves func()) {
	t.Helper()
	for _, caller := range []struct {
		projects []string
		named    bool
	}{{[]string{"INFRA", "PRIV"}, true}, {[]string{"INFRA"}, false}} {
		moves()
		answer := r.claimRole(t, r.signedIn(t, sidesHolder, caller.projects...), path, fields)
		requireStatus(t, answer, http.StatusServiceUnavailable, fmt.Sprintf("%s with a sign-in for %v", act, caller.projects))
		if got := strings.Contains(answer.Body.String(), controller); got != caller.named {
			t.Errorf("%s with a sign-in for %v answered %s, want the role %s named: %t", act, caller.projects, answer.Body, controller, caller.named)
		}
	}
}

func TestAClaimThatStopsAtAnotherRoleNamesItOnlyToACallerWhoMayKnowOfIt(t *testing.T) {
	t.Parallel()
	rig, controller, moves := newLaneRig(t)
	rig.namesOnlyToWhoMayKnow(t, "the claim", "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesSmall}, controller, moves)
}

func TestARegistrationThatStopsAtAnotherRoleNamesItOnlyToACallerWhoMayKnowOfIt(t *testing.T) {
	t.Parallel()
	rig, controller, moves := newLaneRig(t)
	rig.namesOnlyToWhoMayKnow(t, "the registration", subscribeRoute, map[string]any{
		"session_id": sidesHolder, "client_instance_id": "epoch-1", "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	}, controller, moves)
}

// The write of the row drops the notice lane unless the session holds the controller's role, so only the holder's filter
// update reads who holds it.
func TestAnUnsubscribeWhoseFilterUpdateLosesTheHubNamesNoPrivateRole(t *testing.T) {
	t.Parallel()
	lane := contracts.LegionNoticeTopicPrefix + "priv" + contracts.ControllerNoticeSuffix
	controller, _ := bus.ControllerNoticeRole(lane)
	rig := newSidesRig(t, onListener(sidesSmall, controller), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, controller)
	rig.registersFor(t, token, sidesHolder, lane)
	rig.makePrivate(t, "PRIV")
	rig.deps.consumers.afterStoredRowRead = rig.refusesFrom(controller, 2, bus.ErrReconnecting)
	answer := rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
		"session_id": sidesHolder, "client_instance_id": "epoch-1", "topics": []string{"notifications.team.left"},
	})
	requireStatus(t, answer, http.StatusServiceUnavailable, "the unsubscribe")
	if said := answer.Body.String(); strings.Contains(said, controller) || !strings.Contains(said, store.ErrUnnamedRole.Error()) {
		t.Errorf("the unsubscribe answered %s, want %q and not the role %s", said, store.ErrUnnamedRole, controller)
	}
}

func TestAClaimThatLandedAtTheServiceIsAnsweredAsItStandsWhereTheSessionsRowIsNotWritten(t *testing.T) {
	t.Parallel()
	rig, _, moves := newLaneRig(t)
	moves()
	epoch := rig.takes(t, rig.signedIn(t, sidesHolder, "INFRA"), sidesHolder, sidesRole)
	if lease := rig.lease(t, sidesRole); epoch == 0 || lease.Holder == nil || lease.Holder.Session != sidesHolder || lease.HolderEpoch != epoch {
		t.Errorf("the claim is answered with epoch %d and the lease is %+v (holder %+v), want %s with that epoch", epoch, lease, lease.Holder, sidesHolder)
	}
	if row, _ := rig.deps.registry.Cached(sidesHolder); slices.Contains(row.Topics, contracts.RoleTopicPrefix+sidesRole) {
		t.Errorf("UNKNOWN: the row follows %v, so its write did not fail", row.Topics)
	}
}

func TestTheFormerHolderOfARoleOfTheServiceNamesItNoMore(t *testing.T) {
	t.Parallel()
	lane := contracts.LegionNoticeTopicPrefix + "infra" + contracts.ControllerNoticeSuffix
	controller, _ := bus.ControllerNoticeRole(lane)
	rig := onlyService(t)
	former, next := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, former, sidesHolder, controller)
	rig.registersFor(t, former, sidesHolder, lane)
	if !rig.follows(t, sidesHolder, lane) {
		t.Fatal("UNKNOWN: the holder of the controller's role does not follow its notice lane")
	}
	recorded := func() bool {
		t.Helper()
		record, found, err := rig.deps.known.Read(testwait.Context(t), sidesHolder)
		if err != nil || !found {
			t.Fatalf("read the known-session record of %s: found %t, %v", sidesHolder, found, err)
		}
		return slices.Contains(record.Topics, lane)
	}
	if !recorded() {
		t.Fatal("UNKNOWN: the known-session record of the holder lacks the notice lane that it registered for")
	}
	rig.takes(t, next, sidesOther, controller)
	if recorded() {
		t.Error("after the takeover the former holder's known-session record still has the controller's notice lane")
	}
	if named := rig.heartbeat(t, former, sidesHolder, "epoch-1"); len(named) != 0 {
		t.Errorf("the former holder's heartbeat names %v, want no role", named)
	}
	rig.takes(t, former, sidesHolder, controller)
	rig.registersFor(t, former, sidesHolder, lane)
	rig.takes(t, next, sidesOther, controller)
	rig.stopService(t)
	rig.registersFor(t, former, sidesHolder, lane)
	if rig.follows(t, sidesHolder, lane) {
		t.Error("while the service is away the former controller gets the notice lane back")
	}
}
