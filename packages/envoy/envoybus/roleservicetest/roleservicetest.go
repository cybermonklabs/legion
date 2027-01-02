// Package roleservicetest runs Envoy's role service for the tests of code outside Envoy's tree, such as
// Dispatch's: its engine, its stores and its endpoint, each on a connection that may do everything. Its
// sessions claim roles as an agent's program does. A test that only needs answers takes a stand-in, and has
// it refuse what CallRefusal refuses.
package roleservicetest

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/rolelease"
)

// CallRefusal is why the role service refuses a call that the Dispatch of machineID makes with authority, or
// nil where it takes the call.
func CallRefusal(machineID, authority string) error {
	stated, err := native.DecodeRoleRequestAuthority([]byte(authority))
	if err != nil {
		return err
	}
	scope, err := native.RoleServiceDispatchScope(machineID)
	if err != nil {
		return err
	}
	_, _, err = native.ValidateRoleAuthority(native.RoleServiceCaller{Kind: native.RoleCallerDispatch, Identity: machineID}, stated, &scope)
	return err
}

// Side is who serves a group of roles.
type Side string

// The role service keeps two groups, a small one that names its roles and one of every other role. Moving is a group
// on its way from the listener to the role service, and Unrecorded one of which no record says who serves it.
const (
	ByListener = Side(roles.GroupListener)
	ByService  = Side(roles.GroupService)
	Moving     = Side(roles.GroupMoving)
	Unrecorded = Side("")
)

// Service is a running role service. Its clock starts at the present time, and Pass moves it.
type Service struct {
	engine *roleservice.Engine
	clock  *movingClock
}

// Connect opens a connection that may do everything and that ends with t.
type Connect func(t testing.TB, options ...nats.Option) *nats.Conn

// At connects to the server at url, which asks for no credentials.
func At(url string) Connect {
	return func(t testing.TB, options ...nats.Option) *nats.Conn { return testnats.Connect(t, url, options...) }
}

// Provision makes the role service's stores on a server that has none of them, and gives both groups of
// roles to side as Give does.
func Provision(t testing.TB, connect Connect, side Side) {
	t.Helper()
	conn := connect(t)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := rolestoretest.ProvisionOn(js); err != nil {
		t.Fatal(err)
	}
	rolestoretest.Private(t, conn)
	Give(t, conn, side)
}

// Give gives both groups of roles to side. A service that runs can answer from the old records for 10
// seconds more.
func Give(t testing.TB, conn *nats.Conn, side Side) {
	t.Helper()
	if side == Unrecorded {
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
			if err := js.PurgeStream("KV_" + bucket); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	group := roles.Group{Side: roles.GroupSide(side)}
	if side == Moving {
		group.From, group.StartedAt = roles.GroupListener, time.Now().Truncate(time.Millisecond)
	}
	rolestoretest.Serve(t, conn, group, group)
}

// Split gives toService to the role service and every other role to the listener, as Give gives both groups.
func Split(t testing.TB, conn *nats.Conn, toService ...string) {
	t.Helper()
	rolestoretest.Serve(t, conn, roles.Group{Side: roles.GroupService, Roles: toService}, roles.Group{Side: roles.GroupListener})
}

// Start provisions the server and serves on it until t ends.
func Start(t testing.TB, connect Connect, side Side) *Service {
	t.Helper()
	Provision(t, connect, side)
	quiet := slog.New(slog.DiscardHandler)
	s := &Service{clock: &movingClock{}}
	registry := metrics.New()
	signals := roleservice.NewSignals(registry)
	calls := connect(t)
	stores, end, err := rolestore.Open(testwait.Context(t), connect(t), calls, rolestore.NewSeen(time.Now), signals, quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(end)
	s.engine = roleservice.New(s.clock.on(stores), roleservice.Options{Now: s.clock.now, Logger: quiet, Signals: signals})
	sends := server.NewSends(registry)
	engine := func() *roleservice.Engine { return s.engine }
	pass := server.NewPass(calls, quiet, sends)
	own := server.Own{Engine: engine, Next: pass, Sends: sends, Logger: quiet}
	endpoint, err := server.Serve(calls, own, nil, sends, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(endpoint.AnswerCalls(engine, pass), calls.FlushWithContext(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	return s
}

// Pass moves the service's clock on by d and lets it end what is past its time.
func (s *Service) Pass(t testing.TB, d time.Duration) {
	t.Helper()
	s.clock.pass(d)
	testwait.Until(t, "the role service to end what is past its time", func() (error, bool) {
		err := s.engine.Pass(testwait.Context(t))
		return err, err == nil
	})
}

// Register registers each of ids with the listener of machineID, and writes the presence of its process.
func Register(t testing.TB, conn *nats.Conn, machineID, process string, ids ...string) {
	t.Helper()
	registry := listenertest.OpenSessionRegistry(t, conn)
	for _, id := range ids {
		if err := registry.Put(id, session.SessionEntry{
			MachineID: machineID, Title: id, UpdatedAt: time.Now().UnixMilli(), SelfSubscribed: true, Capabilities: modes(),
		}); err != nil {
			t.Fatalf("register %s with the listener: %v", id, err)
		}
		writePresence(t, conn, machineID, process, id)
	}
}

func modes() []string { return []string{"steer"} }

func writePresence(t testing.TB, conn *nats.Conn, machineID, process, id string) {
	t.Helper()
	if _, err := presence.Write(testwait.Context(t), conn, id, native.Presence{
		SessionID: id, ClientInstanceID: process, Plugin: "test", PluginVersion: "1", MachineID: machineID, Host: "host", Dir: "/", Title: id,
		Capabilities: modes(),
	}); err != nil {
		t.Fatalf("write the presence of %s: %v", id, err)
	}
}

// Session is one process of an agent session.
type Session struct {
	id, process, context, replies string
	scope                         native.CanonicalScope
	conn                          *nats.Conn
	epochs                        map[string]uint64
}

// NewSession is the process of the session id that works in projects.
func NewSession(t testing.TB, connect Connect, id, process string, projects ...string) *Session {
	t.Helper()
	s := &Session{
		id: id, process: process, conn: connect(t), epochs: map[string]uint64{},
		scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: projects, Owner: "owner-1", OnBehalfOf: "person:ada@example.com"},
	}
	var err error
	if s.context, err = s.scope.ContextID(id); err != nil {
		t.Fatal(err)
	}
	if s.replies, err = native.RoleServiceReplyPrefix(native.RoleCallerSession, id, s.context); err != nil {
		t.Fatal(err)
	}
	return s
}

// Take claims role, also from a session that holds it, and answers the epoch under which s now holds it.
func (s *Session) Take(t testing.TB, role string) uint64 {
	t.Helper()
	writePresence(t, s.conn, "machine", s.process, s.id)
	claim := claimOf(t, role)
	ask := native.RoleClaimRequest{Role: claim.Role, Project: claim.Project, ClientInstanceID: s.process, Mode: native.RoleClaimModeSoft}
	for {
		got := call(t, s, native.RoleCallVerbClaim, ask, native.EncodeRoleClaimRequest, native.DecodeRoleClaimAnswer,
			func(got native.RoleClaimAnswer) bool { return got.Result == native.RoleClaimResultUnavailable })
		switch {
		case got.Result == native.RoleClaimResultHeld:
			s.epochs[role] = got.HolderEpoch
			return got.HolderEpoch
		case got.Reason == native.RoleClaimRefusalHeldByOther && got.Holder != nil && ask.Mode == native.RoleClaimModeSoft:
			ask.Mode = native.RoleClaimModeHard
		default:
			t.Fatalf("%s claims the role %s and hears %+v", s.id, role, got)
		}
	}
}

// Waiting reads each message that waits for role, which s holds, in the order in which a session gets them.
func (s *Session) Waiting(t testing.TB, role string) []native.RoleMailCopy {
	t.Helper()
	page := call(t, s, native.RoleCallVerbCatchup, native.RoleCatchupRequest{HeldRole: s.held(t, role)}, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer,
		func(got native.RoleCatchupAnswer) bool { return got.Result == native.RoleCatchupResultUnavailable })
	if page.Result != native.RoleCatchupResultPage || page.More {
		t.Fatalf("%s reads what waits for the role %s and hears %+v, want one whole page", s.id, role, page)
	}
	return page.Copies
}

func (s *Session) held(t testing.TB, role string) native.HeldRole {
	t.Helper()
	claim := claimOf(t, role)
	return native.HeldRole{Role: claim.Role, Project: claim.Project, HolderEpoch: s.epochs[role]}
}

// Refuse gives back for good each message that waits for role, which s holds.
func (s *Session) Refuse(t testing.TB, role string) {
	t.Helper()
	held, copies := s.held(t, role), s.Waiting(t, role)
	if len(copies) == 0 {
		t.Fatalf("no message waits for the role %s, want one that %s can refuse", role, s.id)
	}
	for _, waiting := range copies {
		ask := native.RoleRefuseRequest{
			RoleReceiptRequest: native.RoleReceiptRequest{HeldRole: held, Copy: waiting.Copy, Seq: waiting.Seq},
			Reason:             native.DeadLetterReason{Kind: "agent_input_refused", Case: "malformed"},
		}
		if got := call(t, s, native.RoleCallVerbRefuse, ask, native.EncodeRoleRefuseRequest, native.DecodeRoleEndAnswer,
			func(got native.RoleEndAnswer) bool { return got.Result == native.RoleEndResultUnavailable }); got.Result != native.RoleEndResultDone {
			t.Fatalf("%s refuses a message and hears %+v", s.id, got)
		}
	}
}

func claimOf(t testing.TB, role string) contracts.RoleClaimName {
	t.Helper()
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

func call[Q, A any](t testing.TB, s *Session, verb string, ask Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error), unavailable func(A) bool) A {
	t.Helper()
	request, err := encode(ask)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleCallSubject(verb, s.id, s.context)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &s.scope})
	if err != nil {
		t.Fatal(err)
	}
	return testwait.Until(t, "the role service to answer "+verb, func() (A, bool) {
		var none A
		reply := s.replies + "." + nuid.Next()
		answers, err := s.conn.SubscribeSync(reply)
		if err != nil {
			t.Fatal(err)
		}
		defer answers.Unsubscribe()
		if err := s.conn.PublishMsg(&nats.Msg{
			Subject: subject, Reply: reply, Header: nats.Header{rolecaller.AuthorityHeader: {string(authority)}}, Data: request,
		}); err != nil {
			t.Fatal(err)
		}
		ctx, done := context.WithTimeout(testwait.Context(t), 2*time.Second)
		defer done()
		answer, err := answers.NextMsgWithContext(ctx)
		if err != nil || len(answer.Data) == 0 {
			return none, false
		}
		decoded, err := decode(answer.Data)
		if err != nil {
			t.Fatalf("%s hears %q on %s: %v", s.id, answer.Data, subject, err)
		}
		return decoded, !unavailable(decoded)
	})
}

type movingClock struct {
	mu    sync.Mutex
	moves []move
}

type move struct {
	at time.Time
	by time.Duration
}

func (c *movingClock) now() time.Time { return c.shown(time.Now()) }

func (c *movingClock) shown(wall time.Time) time.Time {
	if wall.IsZero() {
		return wall
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	moved := wall
	for _, m := range c.moves {
		if !wall.Before(m.at) {
			moved = moved.Add(m.by)
		}
	}
	return moved
}

func (c *movingClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.moves = append(c.moves, move{time.Now(), d})
}

func (c *movingClock) on(stores roleservice.Stores) roleservice.Stores {
	stores.Groups = movedGroups{stores.Groups, c}
	stores.Presence = movedPresence{stores.Presence, c}
	stores.Mail = movedMail{stores.Mail, c}
	return stores
}

type movedGroups struct {
	roleservice.GroupRecords
	clock *movingClock
}

func (g movedGroups) Read(ctx context.Context) (roleservice.Groups, error) {
	groups, err := g.GroupRecords.Read(ctx)
	groups.StoreTime = g.clock.shown(groups.StoreTime)
	return groups, err
}

type movedPresence struct {
	roleservice.Presence
	clock *movingClock
}

func (p movedPresence) Read(ctx context.Context, session, process string) (rolelease.Presence, error) {
	seen, err := p.Presence.Read(ctx, session, process)
	seen.Seen, seen.Since = p.clock.shown(seen.Seen), p.clock.shown(seen.Since)
	return seen, err
}

type movedMail struct {
	rolemailbox.Store
	clock *movingClock
}

func (m movedMail) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	kept, err := m.Store.Read(ctx, subject)
	kept.First = m.clock.shown(kept.First)
	return kept, err
}
