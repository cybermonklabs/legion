//go:build testhooks

package main

import (
	"bytes"
	"encoding/json"
	"errors"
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

	"github.com/sjawhar/envoy/clock/clocktest"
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
			query := "?client_instance_id=" + clearProcess
			if running {
				query += "&retain_presence=1"
			}
			requireStatus(t, r.call(t, http.MethodDelete, oldToken, "/v1/sessions/"+sidesHolder+query, ""),
				http.StatusOK, "DELETE the old registration")
			if present := clearPresenceRevision(t, kv, sidesHolder, clearProcess) != 0; present != running {
				t.Fatalf("the old process's presence after DELETE = %t, want %t", present, running)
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
			} else {
				answer := renew()
				if after := clearPresenceRevision(t, kv, sidesHolder, clearProcess); after != 0 {
					t.Errorf("late renewal after ordinary DELETE recreated presence at revision %d", after)
				}
				requireStatus(t, answer, http.StatusNotFound, "refuse renewal after ordinary DELETE removed presence")
			}
			otherToken := r.register(t, sidesOther, clearOtherProcess, "INFRA")
			if !running {
				requireStatus(t, claim(otherToken, sidesOther, clearOtherProcess, sidesHolder), http.StatusOK, "replace the crashed predecessor at once")
				later(-established)
				successor := r.lease(t, sidesRole)
				if successor.Holder == nil || successor.Holder.Session != sidesOther || successor.HolderEpoch <= before.HolderEpoch {
					t.Fatalf("the successor did not take the lease: %+v", successor)
				}
				if answer := renew(); answer.Code != http.StatusNotFound {
					t.Errorf("renewal of a replaced holder: status %d (%s), want 404", answer.Code, answer.Body.String())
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

func TestServiceRoleRenewalWithASupersededEpochLeavesPresenceUnchanged(t *testing.T) {
	r := onlyService(t)
	owner := r.register(t, sidesHolder, clearProcess, "INFRA")
	other := r.register(t, sidesOther, clearOtherProcess, "INFRA")
	oldEpoch := r.takesAs(t, owner, sidesHolder, clearProcess, sidesRole)
	r.takesAs(t, other, sidesOther, clearOtherProcess, sidesRole)
	newEpoch := r.takesAs(t, owner, sidesHolder, clearProcess, sidesRole)
	held := r.storedHolder(t, sidesRole)
	if newEpoch <= oldEpoch || held.session != sidesHolder || held.process != clearProcess || held.epoch != newEpoch {
		t.Fatalf("the service lease is %+v, want the original process at the new epoch %d above %d", held, newEpoch, oldEpoch)
	}
	kv, err := r.harness.client.JS().KeyValue(native.PresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	before := clearPresenceRevision(t, kv, sidesHolder, clearProcess)
	if before == 0 {
		t.Fatal("the registered process has no presence")
	}
	stale := clearRenewBody(t, sidesHolder, clearProcess, sidesRole, oldEpoch)
	requireStatus(t, r.call(t, http.MethodPost, owner, clearRenewPath, stale), http.StatusConflict, "refuse the previous epoch")
	if after := clearPresenceRevision(t, kv, sidesHolder, clearProcess); after != before {
		t.Errorf("the refused renewal changed presence from revision %d to %d", before, after)
	}
	current := clearRenewBody(t, sidesHolder, clearProcess, sidesRole, newEpoch)
	requireStatus(t, r.call(t, http.MethodPost, owner, clearRenewPath, current), http.StatusNoContent, "renew the current epoch")
	if after := clearPresenceRevision(t, kv, sidesHolder, clearProcess); after <= before {
		t.Errorf("the current renewal changed presence from revision %d to %d, want a later revision", before, after)
	}
}

func TestLivenessRenewalInFlightCannotRecreateStoppedPresence(t *testing.T) {
	r := onlyService(t)
	later := r.serviceOnAClock(t)
	owner := r.register(t, sidesHolder, clearProcess, "INFRA")
	epoch := r.takesAs(t, owner, sidesHolder, clearProcess, sidesRole)
	kv, err := r.harness.client.JS().KeyValue(native.PresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	storedAt := (&presenceRecords{kv: kv}).storedAt(t, sidesHolder, clearProcess)
	clk := r.harness.sessionClock
	clk.Advance(max(0, storedAt.Sub(clk.Now())) + time.Millisecond)
	checkingLease, resume := make(chan struct{}), make(chan struct{})
	resumeRead := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(resumeRead)
	restore := r.atCall(1, func() {
		close(checkingLease)
		<-resume
	})

	body := clearRenewBody(t, sidesHolder, clearProcess, sidesRole, epoch)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- r.call(t, http.MethodPost, owner, clearRenewPath, body)
	}()
	testwait.Receive(t, "renewal to pause after using the delivery registration", checkingLease)
	requireStatus(t, r.call(t, http.MethodDelete, owner, "/v1/sessions/"+sidesHolder+"?client_instance_id="+clearProcess, ""),
		http.StatusOK, "stop the process while renewal waits")
	if revision := clearPresenceRevision(t, kv, sidesHolder, clearProcess); revision != 0 {
		t.Fatalf("ordinary DELETE left the process's presence at revision %d", revision)
	}
	later(session.LiveWindow + time.Second)
	resumeRead()
	answer := testwait.Receive(t, "the renewal to finish after DELETE", answered)
	restore()
	if after := clearPresenceRevision(t, kv, sidesHolder, clearProcess); after != 0 {
		t.Errorf("renewal in flight recreated presence at revision %d", after)
	}
	requireStatus(t, answer, http.StatusNotFound, "refuse renewal for the stopped process")
}

func TestServiceRolePresenceAcrossHandoffDelete(t *testing.T) {
	for _, row := range []struct {
		name, query               string
		person, process, previous string
		deleteStatus, claimStatus int
		keepsPresence, expires    bool
	}{
		{
			name: "unnamed contender", query: "?client_instance_id=" + clearProcess + "&retain_presence=1",
			person: sidesAnother, process: clearOtherProcess,
			deleteStatus: http.StatusOK, claimStatus: http.StatusConflict, keepsPresence: true, expires: true,
		},
		{
			name: "named successor", query: "?client_instance_id=" + clearProcess + "&retain_presence=1",
			person: sidesPerson, process: clearProcess, previous: sidesHolder,
			deleteStatus: http.StatusOK, claimStatus: http.StatusOK, keepsPresence: true,
		},
		{
			name: "ordinary DELETE", query: "?client_instance_id=" + clearProcess,
			person: sidesAnother, process: clearOtherProcess,
			deleteStatus: http.StatusOK, claimStatus: http.StatusOK,
		},
		{
			name: "retain without process", query: "?retain_presence=1",
			person: sidesAnother, process: clearOtherProcess,
			deleteStatus: http.StatusBadRequest, claimStatus: http.StatusConflict, keepsPresence: true,
		},
		{
			name: "retain spelled otherwise", query: "?client_instance_id=" + clearProcess + "&retain_presence=true",
			person: sidesAnother, process: clearOtherProcess,
			deleteStatus: http.StatusBadRequest, claimStatus: http.StatusConflict, keepsPresence: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := onlyService(t)
			serviceClock := clocktest.New(time.Now())
			r.serviceWithClock(t, func(time.Time) time.Time { return serviceClock.Now() }, establishedPresence)
			oldToken := r.register(t, sidesHolder, clearProcess, "INFRA")
			otherToken := signSidesSession(t, r.broker, r.caller.JKT(), sidesOther, row.person, "", "INFRA")
			r.heartbeat(t, otherToken, sidesOther, row.process)
			requireStatus(t, r.claimRole(t, oldToken, "/v1/roles/set", map[string]any{
				"session_id": sidesHolder, "client_instance_id": clearProcess, "role": sidesRole, "soft": true,
			}), http.StatusOK, "take the service role")
			held := r.storedHolder(t, sidesRole)
			if held.session != sidesHolder || held.process != clearProcess || held.epoch == 0 {
				t.Fatalf("the initial lease is %+v, want %s's process %s", held, sidesHolder, clearProcess)
			}
			kv, err := r.harness.client.JS().KeyValue(native.PresenceBucket)
			if err != nil {
				t.Fatal(err)
			}
			key, err := native.PresenceKey(sidesHolder, clearProcess)
			if err != nil {
				t.Fatal(err)
			}
			presence := func() natsgo.KeyValueEntry {
				t.Helper()
				entry, err := kv.Get(key)
				if errors.Is(err, natsgo.ErrKeyNotFound) {
					return nil
				}
				if err != nil {
					t.Fatalf("read presence %s: %v", key, err)
				}
				return entry
			}
			initial := presence()
			if initial == nil {
				t.Fatal("the holder has no presence before renewal")
			}
			listenerClock := r.harness.sessionClock
			listenerClock.Advance(max(0, initial.Created().Sub(listenerClock.Now())) + time.Millisecond)
			body := clearRenewBody(t, sidesHolder, clearProcess, sidesRole, held.epoch)
			requireStatus(t, r.call(t, http.MethodPost, oldToken, clearRenewPath, body), http.StatusNoContent, "renew before the delivery registration is deleted")
			renewed := presence()
			if renewed == nil || renewed.Revision() <= initial.Revision() {
				t.Fatal("the preflight renewal did not refresh the holder's presence")
			}
			renewedAt := renewed.Created()
			listenerClock.Advance(max(0, renewedAt.Sub(listenerClock.Now())) + time.Millisecond)
			serviceClock.Set(renewedAt.Add(time.Millisecond))

			deleted := r.call(t, http.MethodDelete, oldToken, "/v1/sessions/"+sidesHolder+row.query, "")
			requireStatus(t, deleted, row.deleteStatus, "delete the holder's delivery registration")
			entry, err := r.deps.sessions.RefreshFromLeader(t.Context(), sidesHolder)
			if row.deleteStatus == http.StatusOK {
				var answer listenerwire.DeleteSessionResponse
				decodeErr := json.Unmarshal(deleted.Body.Bytes(), &answer)
				if decodeErr != nil || answer.Deleted == nil || !*answer.Deleted || !errors.Is(err, natsgo.ErrKeyNotFound) {
					t.Fatalf("the delivery registration after DELETE is %+v (%v), want it deleted; response %s (%v)", entry, err, deleted.Body, decodeErr)
				}
			} else if err != nil || entry.ClientInstanceID != clearProcess {
				t.Fatalf("the delivery registration after refused DELETE is %+v (%v), want the original process", entry, err)
			}
			after := presence()
			switch {
			case row.keepsPresence && after == nil:
				t.Error("DELETE removed the holder's renewed presence")
			case row.keepsPresence && (after.Revision() != renewed.Revision() || !after.Created().Equal(renewedAt)):
				t.Errorf("presence after DELETE has revision %d at %s, want revision %d at %s", after.Revision(), after.Created(), renewed.Revision(), renewedAt)
			case !row.keepsPresence && after != nil:
				t.Error("ordinary DELETE kept the holder's renewed presence")
			}

			fields := map[string]any{"session_id": sidesOther, "client_instance_id": row.process, "role": sidesRole, "soft": true}
			if row.previous != "" {
				fields["previous_session_id"] = row.previous
			}
			claim := func(status int, when string) {
				t.Helper()
				requireStatus(t, r.claimRole(t, otherToken, "/v1/roles/set", fields), status, "soft claim "+when)
				got := r.storedHolder(t, sidesRole)
				if status == http.StatusConflict && got != held {
					t.Errorf("lease after refusal %s = %+v, want %+v", when, got, held)
				}
				if status == http.StatusOK && (got.session != sidesOther || got.process != row.process || got.epoch <= held.epoch) {
					t.Errorf("lease after claim %s = %+v, want %s's process %s at an epoch above %d", when, got, sidesOther, row.process, held.epoch)
				}
			}
			claim(row.claimStatus, "immediately after DELETE")
			if row.expires {
				expiresAt := renewedAt.Add(5 * time.Minute)
				serviceClock.Set(expiresAt.Add(-time.Millisecond))
				claim(http.StatusConflict, "one millisecond before the presence expires")
				serviceClock.Set(expiresAt)
				claim(http.StatusConflict, "at five minutes of presence age")
				serviceClock.Set(expiresAt.Add(time.Nanosecond))
				claim(http.StatusOK, "at the first non-live instant")
			}
		})
	}
}

func TestServiceRoleRenewalAfterARetainingDeleteHoldsTheRoleOnOneForwardClock(t *testing.T) {
	r := onlyService(t)
	forward := &forwardClock{}
	r.serviceWithClock(t, forward.of, forward.presence)
	listenerClock := r.harness.sessionClock
	pass := func(d time.Duration) {
		forward.pass(d)
		listenerClock.Advance(d)
	}
	oldToken := r.register(t, sidesHolder, clearProcess, "INFRA")
	requireStatus(t, r.claimRole(t, oldToken, "/v1/roles/set", map[string]any{
		"session_id": sidesHolder, "client_instance_id": clearProcess, "role": sidesRole, "soft": true,
	}), http.StatusOK, "take the service role")
	held := r.storedHolder(t, sidesRole)
	if held.session != sidesHolder || held.process != clearProcess || held.epoch == 0 {
		t.Fatalf("the initial lease is %+v, want %s's process %s", held, sidesHolder, clearProcess)
	}
	kv, err := r.harness.client.JS().KeyValue(native.PresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.PresenceKey(sidesHolder, clearProcess)
	if err != nil {
		t.Fatal(err)
	}
	own := func(when string) natsgo.KeyValueEntry {
		t.Helper()
		keys, err := kv.Keys()
		if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
			t.Fatalf("list the presence keys %s: %v", when, err)
		}
		var ofSession []string
		for _, each := range keys {
			if strings.HasPrefix(each, sidesHolder+".") {
				ofSession = append(ofSession, each)
			}
		}
		if !slices.Equal(ofSession, []string{key}) {
			t.Fatalf("%s, %s's presence keys are %q, want only its process's own key %q", when, sidesHolder, ofSession, key)
		}
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read presence %s %s: %v", key, when, err)
		}
		record, err := native.DecodePresence(entry.Value())
		if err != nil || record.SessionID != sidesHolder || record.ClientInstanceID != clearProcess {
			t.Fatalf("%s, the presence at %s is %+v (%v), want the record of %s's process %s", when, key, record, err, sidesHolder, clearProcess)
		}
		return entry
	}
	liveHolder := func(when string) {
		t.Helper()
		read := r.lease(t, sidesRole)
		if read.Holder == nil || read.Holder.Session != sidesHolder || read.Holder.ClientInstanceID != clearProcess ||
			read.Holder.HolderState != native.HolderLive || read.HolderEpoch != held.epoch {
			t.Errorf("%s, the service role is %+v, want %s's process %s live at epoch %d", when, read, sidesHolder, clearProcess, held.epoch)
		}
	}
	contender := func(status int, when string) {
		t.Helper()
		token := r.register(t, sidesOther, clearOtherProcess, "INFRA")
		requireStatus(t, r.claimRole(t, token, "/v1/roles/set", map[string]any{
			"session_id": sidesOther, "client_instance_id": clearOtherProcess, "role": sidesRole, "soft": true,
		}), status, "an unnamed contender's soft claim "+when)
		got := r.storedHolder(t, sidesRole)
		if status == http.StatusConflict && got != held {
			t.Errorf("the lease after the refusal %s = %+v, want %+v", when, got, held)
		}
		if status == http.StatusOK && (got.session != sidesOther || got.process != clearOtherProcess || got.epoch <= held.epoch) {
			t.Errorf("the lease after the claim %s = %+v, want %s's process %s at an epoch above %d", when, got, sidesOther, clearOtherProcess, held.epoch)
		}
	}
	body := clearRenewBody(t, sidesHolder, clearProcess, sidesRole, held.epoch)
	renew := func(when string) natsgo.KeyValueEntry {
		t.Helper()
		before := own("before the renewal " + when)
		requireStatus(t, r.call(t, http.MethodPost, oldToken, clearRenewPath, body), http.StatusNoContent, "renew "+when)
		after := own("after the renewal " + when)
		if after.Revision() <= before.Revision() {
			t.Fatalf("the renewal %s left the presence at revision %d, want one past %d", when, after.Revision(), before.Revision())
		}
		return after
	}

	registered := own("after the registration")
	listenerClock.Advance(max(0, registered.Created().Sub(listenerClock.Now())) + time.Millisecond)
	renewed := renew("before the delivery registration is deleted")
	requireStatus(t, r.call(t, http.MethodDelete, oldToken, "/v1/sessions/"+sidesHolder+"?client_instance_id="+clearProcess+"&retain_presence=1", ""),
		http.StatusOK, "DELETE the delivery registration and keep the process's presence")
	if _, err := r.deps.sessions.RefreshFromLeader(t.Context(), sidesHolder); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the delivery registration after DELETE: %v, want it gone", err)
	}
	if kept := own("after DELETE"); kept.Revision() != renewed.Revision() {
		t.Errorf("DELETE moved the presence from revision %d to %d, want it kept as renewed", renewed.Revision(), kept.Revision())
	}
	liveHolder("immediately after DELETE")
	contender(http.StatusConflict, "immediately after DELETE")
	for since := contracts.SessionHeartbeat; since <= session.LiveWindow+contracts.SessionHeartbeat; since += contracts.SessionHeartbeat {
		pass(contracts.SessionHeartbeat)
		renew(fmt.Sprintf("%s after DELETE", since))
		liveHolder(fmt.Sprintf("%s after DELETE", since))
	}
	contender(http.StatusConflict, "past the first live window after DELETE while the process renews")
	pass(session.LiveWindow + time.Second)
	if holder := r.lease(t, sidesRole).Holder; holder == nil || holder.Session != sidesHolder || holder.HolderState == native.HolderLive {
		t.Errorf("one live window after the last renewal, the holder is %+v, want %s no longer live", holder, sidesHolder)
	}
	contender(http.StatusOK, "one live window after the last renewal")
}
