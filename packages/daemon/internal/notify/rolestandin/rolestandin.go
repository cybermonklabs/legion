// Package rolestandin is the Envoy role service as a test's daemon meets it: a NATS server of the test's own, on which
// it takes sends and questions with the contract's strict decoders and answers with the contract's shared examples.
package rolestandin

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

// MaxPayload is the longest message that the test's NATS server takes. It is shorter than the longest request that
// the contract's encoder writes, so a test can meet the refusal of either.
const MaxPayload = 256 << 10

// Reply is what the service does with a send that it has not decided yet. Code is an error in place of an answer.
// Silent decides nothing and answers nothing, as on a subject that nobody serves. Unheard decides the answer, and gives
// the daemon one that it cannot read. About is the publication that the answer names, where that is another one than
// the send's.
type Reply struct {
	Name    string
	Answer  native.RoleSendAnswer
	Code    int
	Silent  bool
	Unheard bool
	About   string
}

func (r Reply) decides() bool {
	return !r.Silent && r.Code == 0 && r.Answer.Outcome != native.RoleSendOutcomeUnavailable
}

// Example is the contract's shared example of a send answer with that name. The first call in a test reads the
// contract's file and panics, naming the file, where the file is missing or cannot be read. A call before the test
// flags are parsed, such as one in a package variable, always panics: without that, the test binary would fail only
// where the file is missing, and there before it lists or runs any test.
func Example(name string) Reply {
	if !flag.Parsed() {
		panic(fmt.Sprintf("the shared example %q is read before any test runs: read it in the test that needs it", name))
	}
	for _, example := range examples() {
		if example.Codec == "send_answer" && example.Name == name {
			answer, err := native.DecodeRoleSendAnswer(example.Body)
			if err != nil {
				panic(fmt.Sprintf("the shared example %q is not read: %v", name, err))
			}
			return Reply{Name: name, Answer: answer}
		}
	}
	panic(fmt.Sprintf("the contract has no shared send answer %q", name))
}

// Delivers is an answer that session, a holder with epoch, took the send. An epoch of 0 names none.
func Delivers(session string, epoch uint64) Reply {
	r := Example("delivered to a holder with every member")
	r.Name, r.Answer.Holder = "delivered to "+session, &native.RoleSendHolder{Session: session, HolderEpoch: epoch, HolderState: string(native.HolderLive)}
	return r
}

// Lapsed is a refusal that names a holder in state.
func Lapsed(session string, state native.HolderState) Reply {
	r := Example("refused for a lapsed holder")
	r.Name, r.Answer.Holder = "refused, its holder "+string(state), &native.RoleSendHolder{Session: session, HolderState: string(state)}
	return r
}

type example struct {
	Name, Codec string
	Body        json.RawMessage
}

var examples = sync.OnceValue(func() []example {
	shared := testcheckout.Runfile("packages/contracts/fixtures/envoy-native/role-service.json")
	if !filepath.IsAbs(shared) {
		_, file, _, _ := runtime.Caller(0)
		shared = filepath.Join(filepath.Dir(file), "../../../../..", shared)
	}
	raw, err := os.ReadFile(shared)
	if err != nil {
		panic(fmt.Sprintf("read the contract's shared examples: %v", err))
	}
	var contract struct{ Accepted []example }
	if err := json.Unmarshal(raw, &contract); err != nil {
		panic(fmt.Sprintf("decode the contract's shared examples in %s: %v", shared, err))
	}
	return contract.Accepted
})

type Send struct{ Topic, Message, Payload, Key, Session string }

// Service keeps the answer that it decided for a publication id, and gives a repeat of the id that answer, whoever
// holds the role by then.
type Service struct {
	t       testing.TB
	broker  *server.Server
	options *server.Options
	project string
	row     native.CanonicalScope
	client  *notify.RoleServiceClient

	mu       sync.Mutex
	trusted  *native.CanonicalScope
	reply    Reply
	decided  map[string]Reply
	sent     []Send
	asked    int
	reached  map[string][]string
	leases   map[string]native.RoleLeaseRead
	unread   *native.RoleLeaseRead
	mute     bool
	broken   Reply
	answered func(Reply)
}

// New starts the service for a daemon of project, whose sends it answers with reply.
func New(t testing.TB, project string, reply Reply) *Service {
	t.Helper()
	options := &server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true, MaxPayload: MaxPayload, Users: users(true)}
	broker, err := server.NewServer(options)
	if err != nil {
		t.Fatalf("start the stand-in's NATS server: %v", err)
	}
	broker.Start()
	t.Cleanup(broker.Shutdown)
	if !broker.ReadyForConnections(30 * time.Second) {
		t.Fatal("the stand-in's NATS server took no connection")
	}
	as := func(name string) *nats.Conn { return connect(t, broker.ClientURL(), name, nats.UserInfo(name, name)) }
	s := Between(t, as(serviceUser), as(daemonUser), project, reply)
	s.broker, s.options = broker, options
	return s
}

// On starts the service on the NATS server at url, for a daemon of project that is connected there itself.
func On(t testing.TB, url, project string, reply Reply) *Service {
	t.Helper()
	s := Between(t, connect(t, url, serviceUser), connect(t, url, daemonUser), project, reply)
	keepServed(t, url, strings.ToLower(s.project))
	return s
}

func connect(t testing.TB, url, name string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(url, append(options, nats.Name(name), nats.ReconnectWait(10*time.Millisecond), nats.MaxReconnects(-1),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))...)
	if err != nil {
		t.Fatalf("connect %s to the stand-in's NATS server: %v", name, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// Between starts the service on the connection serves, for a daemon of project that signed in by itself as daemon.
func Between(t testing.TB, serves, daemon *nats.Conn, project string, reply Reply) *Service {
	t.Helper()
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{t: t, project: strings.ToUpper(token), reply: reply, decided: map[string]Reply{}, reached: map[string][]string{},
		leases: map[string]native.RoleLeaseRead{}}
	s.row = native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{s.project},
		OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerDaemon, token)}
	s.trusted = &s.row
	for verb, handle := range map[string]nats.MsgHandler{native.RoleSendVerb: s.takeSend, native.RoleCallVerbRead: s.takeQuestion} {
		if _, err := serves.Subscribe(native.RoleServicePrefix+verb+".>", handle); err != nil {
			t.Fatalf("serve %s: %v", verb, err)
		}
	}
	if err := serves.Flush(); err != nil {
		t.Fatalf("serve the role service's subjects: %v", err)
	}
	if s.client, err = notify.NewRoleService(project, func() *nats.Conn { return daemon }); err != nil {
		t.Fatalf("the daemon's client: %v", err)
	}
	return s
}

const serviceUser, daemonUser = "role-service", "daemon"

func users(daemonMayCall bool) []*server.User {
	daemon := &server.User{Username: daemonUser, Password: daemonUser}
	if !daemonMayCall {
		daemon.Permissions = &server.Permissions{Publish: &server.SubjectPermission{Deny: []string{native.RoleServicePrefix + ">"}}}
	}
	return []*server.User{{Username: serviceUser, Password: serviceUser}, daemon}
}

// LetDaemonCall gives the daemon the right to the subjects of a service that New started, or takes it away. Without
// it, NATS drops each call and answers nothing.
func (s *Service) LetDaemonCall(may bool) {
	s.t.Helper()
	options := s.options.Clone()
	options.Users = users(may)
	if err := s.broker.ReloadOptions(options); err != nil {
		s.t.Fatalf("change the daemon's rights: %v", err)
	}
	s.options = options
}

// Trusts sets the row of this daemon in the service's trusted scopes: its own scope, another one, or none.
func (s *Service) Trusts(change func(row native.CanonicalScope) *native.CanonicalScope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trusted = change(s.row)
}

func (s *Service) Client() *notify.RoleServiceClient { return s.client }

func (s *Service) answerable(msg *nats.Msg) bool {
	_, caller, ok := native.ParseRoleServiceSubject(msg.Subject)
	if !ok || !native.ValidRoleServiceReply(msg.Reply, caller) {
		s.t.Errorf("a call came on %s with the reply subject %s, which the service answers nobody on", msg.Subject, msg.Reply)
		return false
	}
	return true
}

func (s *Service) knows(msg *nats.Msg, authority native.RoleRequestAuthority) bool {
	_, caller, _ := native.ParseRoleServiceSubject(msg.Subject)
	_, _, err := native.ValidateRoleAuthority(caller, authority, s.trusted)
	return err == nil
}

func (s *Service) takeSend(msg *nats.Msg) {
	request, err := native.DecodeRoleSendRequest(msg.Data)
	if err != nil {
		s.t.Errorf("the service cannot read a send: %v", err)
		return
	}
	var envelope listenerwire.Envelope
	if err := json.Unmarshal(request.Envelope, &envelope); err != nil {
		s.t.Errorf("the service cannot read a send's envelope: %v", err)
		return
	}
	switch {
	case !s.answerable(msg):
		return
	case envelope.Topic != notify.RoleTopicPrefix+request.Role, request.Project != s.project:
		s.t.Errorf("a send to role %q of project %q has the topic %q", request.Role, request.Project, envelope.Topic)
	case envelope.DedupeKey != request.PublicationID:
		s.t.Errorf("a send under %q has an envelope under %q", request.PublicationID, envelope.DedupeKey)
	case envelope.Source != "agent":
		s.t.Errorf("a send has the source %q, and the service refuses each one of a daemon but agent", envelope.Source)
	}
	s.mu.Lock()
	s.sent = append(s.sent, Send{Topic: envelope.Topic, Message: envelope.PayloadSummary, Payload: envelope.Payload, Key: request.PublicationID, Session: envelope.SourceSession})
	reply, repeated := s.decided[request.PublicationID]
	if !s.knows(msg, request.Authority) {
		reply, repeated = Example("refused as forbidden_caller"), true
	}
	if !repeated {
		reply = s.reply
		if reply.decides() {
			s.decided[request.PublicationID] = reply
			if holder := reply.Answer.Holder; reply.Answer.Outcome == native.RoleSendOutcomeDelivered && holder != nil {
				s.reached[holder.Session] = append(s.reached[holder.Session], request.PublicationID)
			}
		}
	}
	answered, unheard := s.answered, s.reply.Unheard
	s.mu.Unlock()
	if answered != nil {
		answered(reply)
	}
	switch {
	case reply.Silent:
		s.silence(msg)
	case unheard:
		s.respond(msg, nil, []byte("{"))
	case reply.Code != 0:
		s.fail(msg, reply.Code)
	default:
		reply.Answer.PublicationID = cmp.Or(reply.About, request.PublicationID)
		s.respond(msg, nil, encodeAnswer(s.t, reply.Answer))
	}
}

func encodeAnswer(t testing.TB, answer native.RoleSendAnswer) []byte {
	if body, err := native.EncodeRoleSendAnswer(answer); err == nil {
		return body
	}
	body, err := json.Marshal(map[string]string{"publication_id": answer.PublicationID, "outcome": answer.Outcome, "reason": answer.Reason})
	if err != nil {
		t.Errorf("encode the answer %+v: %v", answer, err)
	}
	return body
}

func (s *Service) takeQuestion(msg *nats.Msg) {
	request, err := native.DecodeRoleLeaseReadRequest(msg.Data)
	if err != nil {
		s.t.Errorf("the service cannot read a question: %v", err)
		return
	}
	authority, err := native.DecodeRoleRequestAuthority([]byte(msg.Header.Get(rolecaller.AuthorityHeader)))
	if err != nil {
		s.t.Errorf("a question's %s header cannot be read: %v", rolecaller.AuthorityHeader, err)
		return
	}
	if !s.answerable(msg) {
		return
	}
	s.mu.Lock()
	s.asked++
	lease, held := s.leases[request.Role]
	if !held {
		lease = native.RoleLeaseRead{Result: native.LeaseResultNoLease}
	}
	if s.unread != nil {
		lease = *s.unread
	}
	if !s.knows(msg, authority) {
		lease = native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}
	}
	mute, broken := s.mute, s.broken
	s.mu.Unlock()
	switch {
	case mute:
		s.silence(msg)
		return
	case broken.Unheard:
		s.respond(msg, nil, []byte("{"))
		return
	case broken.Code != 0:
		s.fail(msg, broken.Code)
		return
	}
	body, err := native.EncodeRoleLeaseRead(lease)
	if err != nil {
		s.t.Errorf("encode the lease %+v: %v", lease, err)
		return
	}
	s.respond(msg, nil, body)
}

func (s *Service) fail(msg *nats.Msg, code int) {
	s.respond(msg, serviceError(code), nil)
}

func serviceError(code int) nats.Header {
	return nats.Header{micro.ErrorCodeHeader: {strconv.Itoa(code)}, micro.ErrorHeader: {"refused by the stand-in"}}
}

func (s *Service) silence(msg *nats.Msg) {
	s.respond(msg, nats.Header{"Status": {"503"}}, nil)
}

func (s *Service) respond(msg *nats.Msg, header nats.Header, body []byte) {
	if err := msg.RespondMsg(&nats.Msg{Header: header, Data: body}); err != nil && !errors.Is(err, nats.ErrConnectionClosed) {
		s.t.Errorf("answer on %s: %v", msg.Reply, err)
	}
}

// Answers sets what the service does with each send that it has not decided yet.
func (s *Service) Answers(reply Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reply = reply
}

// OnAnswer calls each before the service gives an answer to a send.
func (s *Service) OnAnswer(each func(Reply)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answered = each
}

// Holds makes session the holder of role, in state and with epoch.
func (s *Service) Holds(role, session, state string, epoch uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leases[role] = native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: max(epoch, 1),
		Holder: &native.RoleLeaseHolder{Session: session, HolderState: native.HolderState(state)}}
}

// AnswersEachQuestion gives each question who holds a role the same answer, nil for the role's own holder.
func (s *Service) AnswersEachQuestion(lease *native.RoleLeaseRead) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unread = lease
}

// BreaksEachQuestion gives each question who holds a role the error of reply, or an answer that cannot be read
// where reply is Unheard. A zero Reply ends that.
func (s *Service) BreaksEachQuestion(reply Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broken = reply
}

// Mute answers no question while on is set.
func (s *Service) Mute(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mute = on
}

func (s *Service) Sends() []Send {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

func (s *Service) Asked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

func (s *Service) Keys() []string {
	var keys []string
	for _, sent := range s.Sends() {
		keys = append(keys, sent.Key)
	}
	return keys
}

// KeysThatReached is the publication id of each message that session got.
func (s *Service) KeysThatReached(session string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reached[session])
}
