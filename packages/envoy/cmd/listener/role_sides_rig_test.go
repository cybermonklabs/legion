//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	sidesHolder = "ses_sides_holder"
	sidesOther  = "ses_sides_other"
)

type sidesRig struct {
	*privateRig
	admin       *natsgo.Conn
	serviceLogs *logtest.Buffer
	stop        func()
	readKeys    atomic.Pointer[readKey]
	listAge     atomic.Int64
	callsWait   atomic.Bool
}

type readKey = func(ctx context.Context, key string) (rolestore.GroupRead, error)

func (r *sidesRig) loseKeys() {
	lost := readKey(func(context.Context, string) (rolestore.GroupRead, error) {
		return rolestore.GroupRead{}, errors.New("the test's stores of the groups do not answer")
	})
	r.readKeys.Store(&lost)
	sides := r.deps.sides
	sides.mu.Lock()
	defer sides.mu.Unlock()
	for key, now := range sides.keys {
		now.asked, now.doubted = now.asked.Add(-roleKeyServes), sides.clk.Now()
		sides.keys[key] = now
	}
}

func (r *sidesRig) afterGuards(t *testing.T, asks int32, then func()) {
	t.Helper()
	var asked atomic.Int32
	t.Cleanup(func() {
		if got := asked.Load(); got < asks {
			t.Errorf("UNKNOWN: the claims asked who serves the role %d times, and the test acts after the look number %d", got, asks)
		}
	})
	r.deps.registry.GuardRoles(func(role string) error {
		err := r.deps.sides.serves(role)
		if asked.Add(1) == asks {
			then()
		}
		return err
	}, r.deps.sides.namesHolder, storeMoves{r.deps.sides})
}

func (r *sidesRig) stopService(t *testing.T) {
	t.Helper()
	r.stop()
}

func onListener(names ...string) roles.Group {
	return roles.Group{Side: roles.GroupListener, Roles: names}
}

func onService(names ...string) roles.Group {
	return roles.Group{Side: roles.GroupService, Roles: names}
}

func movingFrom(from roles.GroupSide, names ...string) roles.Group {
	return roles.Group{Side: roles.GroupMoving, From: from, StartedAt: time.Now(), Roles: names}
}

func newSidesRig(t *testing.T, small, rest roles.Group) *sidesRig {
	t.Helper()
	return newSidesRigOn(t, "", small, rest)
}

func newSidesRigOn(t *testing.T, config string, small, rest roles.Group) *sidesRig {
	t.Helper()
	hub, url := testnats.StartConfig(t, config, []string{"-js"}, true)
	cluster := &testnats.Cluster{Servers: []*testnats.Server{hub}}
	rig := &sidesRig{serviceLogs: &logtest.Buffer{}}
	rig.privateRig = newPrivateRigWith(t, privateRigOptions{
		url: url, now: func() time.Time { return time.Now().Add(time.Duration(rig.listAge.Load())) },
	})
	rig.admin = testnats.Connect(t, url)
	rolestoretest.ProvisionMissing(t, cluster, rig.admin)
	rolestoretest.Private(t, rig.admin)
	rolestoretest.Serve(t, rig.admin, small, rest)
	rig.startService(t)
	rig.followSides(t)
	return rig
}

func (r *sidesRig) startService(t *testing.T) {
	t.Helper()
	dial := func(inbox string) func() (*natsgo.Conn, error) {
		return func() (*natsgo.Conn, error) {
			return natsgo.Connect(r.url, natsgo.CustomInboxPrefix(inbox), natsgo.NoReconnect())
		}
	}
	r.stop = runRoleService(t, r.serviceLogs, dial(natsgrant.RoleServiceInbox), dial(natsgrant.RoleStorageInbox))
}

func runRoleService(t *testing.T, logs *logtest.Buffer, calls, stores func() (*natsgo.Conn, error)) (end func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	shifts := &server.Shifts{
		Calls: calls, Stores: stores, Open: rolestore.Open,
		Hub:  func(context.Context, *natsgo.Conn) error { return nil },
		Left: func(context.Context, *natsgo.Conn) (time.Duration, error) { return time.Hour, nil },
	}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- server.RunOn(ctx, listener, shifts, func() {}, slog.New(slog.NewJSONHandler(logs, nil)))
	}()
	end = sync.OnceFunc(func() {
		stop()
		if err := testwait.Receive(t, "the role service to end", ended); err != nil {
			t.Errorf("the role service: %v", err)
		}
	})
	t.Cleanup(end)
	testwait.Until(t, "the role service to be ready", func() (string, bool) {
		response, err := http.Get("http://" + listener.Addr().String() + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return string(body) + "\n" + logs.String(), response.StatusCode == http.StatusOK
	})
	return end
}

func (r *sidesRig) followSides(t *testing.T) {
	t.Helper()
	r.followSidesOn(t, clock.Real())
}

func (r *sidesRig) followSidesOn(t *testing.T, clk clock.Clock) {
	t.Helper()
	sides, err := newRoleSides(r.harness.client, "test-machine", nil, r.met, r.harness.config.logger, func(err error) { t.Errorf("the router ends the listener: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	sides.clk, sides.sessions = clk, r.deps.sessions
	inner := readKey(sides.read)
	r.readKeys.Store(&inner)
	sides.read = func(ctx context.Context, key string) (rolestore.GroupRead, error) {
		for {
			current := r.readKeys.Load()
			if read, err := (*current)(ctx, key); r.readKeys.Load() == current {
				return read, err
			}
		}
	}
	if err := sides.start(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	followed := sides.follow(ctx)
	t.Cleanup(func() {
		stop()
		<-followed
	})
	r.endWaitingCalls(t, sides)
	r.deps.sides, r.deps.delivery.sides, r.deps.lists = sides, sides, &roleLists{registry: r.deps.registry, sides: sides, dispatch: listenerListedSubject}
	useDispatchPrincipal(r.deps, listenerListedSubject)
	r.deps.roleSendsTooLarge = newRoleSendsTooLarge(r.met)
	r.deps.delivery.known = r.deps.known
	r.deps.delivery.roleLaneElsewhere = r.met.NewCounter("test_role_lane_elsewhere_total", "for the test")
	r.deps.presence = &presenceWriter{client: r.harness.client, clock: r.deps.clk(), logger: r.harness.config.logger, writes: newPresenceWrites(r.met)}
	r.deps.registry.GuardRoles(sides.serves, sides.namesHolder, storeMoves{sides})
	r.rebuildRoutes()
}

// endWaitingCalls lets the time of each call pass as soon as it waits for the end of a stop, unless callsWait is set.
func (r *sidesRig) endWaitingCalls(t *testing.T, sides *roleSides) {
	t.Helper()
	held, ended := r.deps.clk().(interface{ Advance(time.Duration) }), make(chan struct{})
	var runs sync.WaitGroup
	runs.Go(func() {
		for seen := map[*time.Time]bool{}; ; {
			select {
			case <-ended:
				return
			case <-time.After(time.Millisecond):
			}
			if r.callsWait.Load() {
				continue
			}
			fresh := false
			sides.mu.Lock()
			for call := range sides.kept {
				fresh, seen[call] = fresh || !seen[call], true
			}
			sides.mu.Unlock()
			if fresh {
				held.Advance(listenerSendRequestBudget)
			}
		}
	})
	t.Cleanup(func() {
		close(ended)
		runs.Wait()
	})
}

func (r *sidesRig) signedIn(t *testing.T, session string, projects ...string) string {
	t.Helper()
	token := "sides-token-of-" + session + "-" + strings.Join(projects, "-")
	answer := sessionAnswer(session, "outside@example.com", r.caller.JKT())
	scope := ciphertoken.ProjectScopeNamed
	if len(projects) > 1 {
		scope = ciphertoken.ProjectScopePerson
	}
	answer.ProjectScope, answer.Projects, answer.ProjectsCheckedAt = scope, projects, time.Now().UnixMilli()
	authority, err := native.EncodeTokenAnswer(native.CanonicalScope{Scope: scope, Projects: projects, OnBehalfOf: "person:outside@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	answer.Authority = authority
	r.broker.Says(token, answer)
	return token
}

func (r *sidesRig) register(t *testing.T, session, process string, projects ...string) string {
	t.Helper()
	token := r.signedIn(t, session, projects...)
	r.heartbeat(t, token, session, process)
	return token
}

// heartbeat registers the session and gives the roles that the answer names.
func (r *sidesRig) heartbeat(t *testing.T, token, session, process string) []string {
	t.Helper()
	answer := r.claimRole(t, token, "/v1/interests/subscribe", map[string]any{
		"session_id": session, "client_instance_id": process, "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": process},
	})
	requireStatus(t, answer, http.StatusOK, "the registration of "+session)
	var row struct{ Topics []string }
	if err := json.Unmarshal(answer.Body.Bytes(), &row); err != nil {
		t.Fatal(err)
	}
	named := []string{}
	for _, topic := range row.Topics {
		if role, is := strings.CutPrefix(topic, contracts.RoleTopicPrefix); is {
			named = append(named, role)
		}
	}
	slices.Sort(named)
	return named
}

func (r *sidesRig) lease(t *testing.T, role string) native.RoleLeaseRead {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{sidesHolder, sidesOther} {
		read, err := r.deps.sides.service.holder(testwait.Context(t), &roleCaller{
			Kind: native.RoleCallerSession, Identity: session, Session: session,
			Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{name.Project}, OnBehalfOf: "person:outside@example.com"},
		}, name)
		if err != nil {
			t.Fatalf("read the lease of %s: %v\n%s", role, err, r.serviceLogs)
		}
		if read.Holder != nil {
			return read
		}
	}
	return native.RoleLeaseRead{}
}

func (r *sidesRig) claimAtListener(t *testing.T, role string) store.RoleClaim {
	t.Helper()
	entry, err := r.harness.client.JS().GetLastMsg("KV_"+bus.RoleClaimBucket, "$KV."+bus.RoleClaimBucket+"."+role)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return store.RoleClaim{}
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(entry.Data) == 0 {
		return store.RoleClaim{Revision: entry.Sequence}
	}
	claim, err := store.DecodeRoleClaim(entry.Data)
	if err != nil {
		t.Fatal(err)
	}
	claim.Revision = entry.Sequence
	return claim
}

func (r *sidesRig) publish(t *testing.T, token, session, role, key string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "source_session": session, "message": "for the holder", "idempotency_key": key,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.call(t, http.MethodPost, token, "/v1/messages/publish", string(body))
}

func (r *sidesRig) claimRole(t *testing.T, token, path string, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if _, named := fields["client_instance_id"]; !named && strings.HasPrefix(path, "/v1/roles/") {
		fields = maps.Clone(fields)
		fields["client_instance_id"] = "epoch-1"
	}
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return r.call(t, http.MethodPost, token, path, string(body))
}

func requireTryAgain(t *testing.T, answer *httptest.ResponseRecorder, act, code, prefix, why string) {
	t.Helper()
	requireStatus(t, answer, http.StatusServiceUnavailable, act)
	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("%s: %v", act, err)
	}
	if refusal.Code != code || !strings.HasPrefix(refusal.Error, prefix) || !strings.Contains(refusal.Error, why) || !strings.Contains(refusal.Error, "Nothing was stored or changed") {
		t.Errorf("%s answered %q with code %q, want code %q, the opening %q and the reason %q", act, refusal.Error, refusal.Code, code, prefix, why)
	}
	if seconds, err := strconv.Atoi(answer.Header().Get("Retry-After")); err != nil || seconds < 1 {
		t.Errorf("%s names the time to wait as %q, want a number of seconds", act, answer.Header().Get("Retry-After"))
	}
}
