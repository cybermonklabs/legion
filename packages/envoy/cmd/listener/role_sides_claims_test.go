//go:build testhooks

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const sidesThird = "ses_sides_third"

type lateWrites struct {
	mu      sync.Mutex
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
	if !c.writes.holds {
		return c.Conn.Write(p)
	}
	late := slices.Clone(p)
	c.writes.waiting = append(c.writes.waiting, func() { _, _ = c.Conn.Write(late) })
	return len(p), nil
}

func (w *lateWrites) hold() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.holds = true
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
			testwait.Eventually(t, "the claim to be on its way", func() bool {
				writes.mu.Lock()
				defer writes.mu.Unlock()
				return len(writes.waiting) != 0
			})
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
			restore := rig.atCall(2, func() { between = rig.claimsDirectly(t, sidesOther, sidesRole) })
			epoch := rig.takes(t, token, sidesHolder, sidesRole)
			restore()
			if between == 0 || epoch <= between {
				t.Errorf("the claim got epoch %d after one with epoch %d came in between, want a later one", epoch, between)
			}
			if lease := rig.lease(t, sidesRole); lease.Holder == nil || lease.Holder.Session != sidesHolder {
				t.Errorf("the lease is %+v (holder %+v), want %s, who claimed last", lease, lease.Holder, sidesHolder)
			}
		})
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
	rig.takes(t, next, sidesOther, controller)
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
