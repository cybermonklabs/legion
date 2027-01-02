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
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testcheckout"
)

const sidesThird = "ses_sides_third"

type lateWrites struct {
	net.Conn

	mu    sync.Mutex
	holds bool
	held  []byte
}

func (w *lateWrites) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	w.Conn = conn
	return w, err
}

func (w *lateWrites) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.holds {
		return w.Conn.Write(p)
	}
	w.held = append(w.held, p...)
	return len(p), nil
}

func (w *lateWrites) hold() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.holds = true
}

func (w *lateWrites) holdsCall(verb string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return bytes.Contains(w.held, []byte("HPUB "+native.RoleServicePrefix+verb+"."))
}

func (w *lateWrites) letGo() {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.Conn.Write(w.held)
	w.holds, w.held = false, nil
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
			answers := make(chan *natsgo.Msg, 8)
			if _, err := rig.admin.ChanSubscribe(service.replies+".>", answers); err != nil {
				t.Fatal(err)
			}
			if err := rig.admin.Flush(); err != nil {
				t.Fatal(err)
			}
			hears := service.conn
			service.conn = func() *natsgo.Conn { return slow }
			claim := int32(2)
			if row.refused {
				defer rig.atCall(2, func() { rig.claimsDirectly(t, sidesThird, sidesRole) })()
				claim = 4
			}
			restore := rig.atCall(claim, writes.hold)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- rig.claimRole(t, late, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole})
			}()
			for range claim - 1 {
				testwait.Receive(t, "the answers before the claim that is late", answers)
			}
			testwait.Eventually(t, "the claim to be on its way", func() bool { return writes.holdsCall(native.RoleCallVerbClaim) })
			rig.harness.sessionClock.Advance(listenerSendRequestBudget)
			requireLostClaim(t, testwait.Receive(t, "the claim to end with its caller's time", answered), "a claim that is still on its way")
			restore()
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
			if lease := rig.lease(t, sidesRole); lease.Holder == nil || lease.Holder.Session != sidesOther || lease.HolderEpoch != epoch {
				t.Errorf("after the late claim the lease is %+v (holder %+v), want %s with epoch %d", lease, lease.Holder, sidesOther, epoch)
			}
		})
	}
}

func TestAHardClaimThatIsOvertakenWhileItsCallerWaitsStillGetsTheRole(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "held before", false: "free before"}[held], func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token, third := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesThird, "epoch-1", "INFRA")
			rig.register(t, sidesOther, "epoch-1", "INFRA")
			if held {
				rig.takes(t, third, sidesThird, sidesRole)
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

func TestLivenessRenewalKeepsAServiceRoleUntilTheProcessStops(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "crashed after DELETE"
		if running {
			name = "still renewing after DELETE"
		}
		t.Run(name, func(t *testing.T) {
			r := onlyService(t)
			later := r.serviceOnAClock(t)
			oldToken := r.register(t, sidesHolder, clearProcess, "INFRA")
			claim := func(token, id, process, previous string) *httptest.ResponseRecorder {
				t.Helper()
				return r.claimRole(t, token, "/v1/roles/set", map[string]any{
					"session_id": id, "client_instance_id": process, "role": sidesRole, "soft": true,
					"previous_session_id": previous,
				})
			}
			requireStatus(t, claim(oldToken, sidesHolder, clearProcess, ""), http.StatusOK, "take the service role")
			before := r.lease(t, sidesRole)
			if before.Holder == nil || before.Holder.Session != sidesHolder ||
				before.Holder.ClientInstanceID != clearProcess || before.Holder.HolderState != native.HolderLive {
				t.Fatalf("the service role before DELETE = %+v", before)
			}
			kv, err := r.harness.client.JS().KeyValue(native.PresenceBucket)
			if err != nil {
				t.Fatal(err)
			}
			if clearPresenceRevision(t, kv, sidesHolder, clearProcess) == 0 {
				t.Fatal("the counted registration wrote no presence")
			}
			presence := &presenceRecords{kv: kv}
			clk := r.harness.sessionClock
			clk.Advance(max(0, presence.storedAt(t, sidesHolder, clearProcess).Sub(clk.Now())) + time.Millisecond)
			requireStatus(t, r.call(t, http.MethodDelete, oldToken, "/v1/sessions/"+sidesHolder+"?client_instance_id="+clearProcess, ""),
				http.StatusOK, "DELETE the old registration and presence")
			if clearPresenceRevision(t, kv, sidesHolder, clearProcess) != 0 {
				t.Fatal("the old process's presence survived the DELETE")
			}
			body := clearRenewBody(t, sidesHolder, clearProcess, sidesRole, before.HolderEpoch)
			renew := func() *httptest.ResponseRecorder {
				return r.call(t, http.MethodPost, oldToken, clearRenewPath, body)
			}
			established := session.LiveWindow + time.Second
			later(established)
			if running {
				if answer := renew(); answer.Code != http.StatusNoContent {
					t.Errorf("renew the process with the service's role: status %d (%s), want 204", answer.Code, answer.Body.String())
				}
				later(-established)
				held := r.lease(t, sidesRole)
				if held.Holder == nil || held.Holder.HolderState != native.HolderLive || held.HolderEpoch != before.HolderEpoch {
					t.Errorf("the service role after renewal = %+v, want the original live holder", held)
				}
			}
			otherToken := r.register(t, sidesOther, clearOtherProcess, "INFRA")
			if !running {
				requireStatus(t, claim(otherToken, sidesOther, clearOtherProcess, sidesHolder), http.StatusOK, "replace the crashed predecessor at once")
				later(-established)
				successor := r.lease(t, sidesRole)
				if successor.Holder == nil || successor.Holder.Session != sidesOther || successor.HolderEpoch <= before.HolderEpoch {
					t.Fatalf("the successor did not take the lease: %+v", successor)
				}
				answer := renew()
				if answer.Code != http.StatusConflict && answer.Code != http.StatusNotFound {
					t.Errorf("renewal of a replaced holder: status %d (%s), want 404 or 409", answer.Code, answer.Body.String())
				}
				if clearPresenceRevision(t, kv, sidesHolder, clearProcess) != 0 {
					t.Error("the late renewal recreated the replaced process's presence")
				}
				after := r.lease(t, sidesRole)
				if after.Holder == nil || after.Holder.Session != sidesOther || after.HolderEpoch != successor.HolderEpoch {
					t.Errorf("the late renewal changed the successor's lease: %+v", after)
				}
				old := session.SessionEntry{SessionID: sidesHolder, ClientInstanceID: clearProcess, MachineID: "test-machine"}
				if err := r.deps.presence.write(t.Context(), old, clearProcess, r.deps.clk().Now().Add(listenerSendRequestBudget)); err != nil {
					t.Fatalf("restore the former process's presence after takeover: %v", err)
				}
				if clearPresenceRevision(t, kv, sidesHolder, clearProcess) == 0 {
					t.Fatal("the former process has no presence, so the send cannot test stale presence")
				}
				delivery := r.daemonSends(t, sidesRole, map[string]any{"keep": false})
				requireStatus(t, delivery, http.StatusOK, "send to the role with both presences standing")
				if !strings.Contains(delivery.Body.String(), fmt.Sprintf(`"holder":%q`, sidesOther)) || r.mailOf(t, sidesRole) != 1 {
					t.Errorf("the send answered %s and stored %d copies, want the successor %q and one copy", delivery.Body, r.mailOf(t, sidesRole), sidesOther)
				}
				return
			}
			requireStatus(t, claim(otherToken, sidesOther, clearOtherProcess, ""), http.StatusConflict, "refuse a contender while the original process renews")
		})
	}
}
