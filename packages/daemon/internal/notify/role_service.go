package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const roleServiceWait = native.RolePassWait + 3*time.Second

// ErrNoAnswer is a call of the role service that nothing came back to.
var ErrNoAnswer = errors.New("no answer came")

// RoleServiceClient sends messages to roles through the Envoy role service, and asks it who holds a role.
// It holds one subscription of its own for the answers, since the service answers a daemon below that subject alone.
type RoleServiceClient struct {
	connection func() *nats.Conn
	project    string
	session    string
	authority  native.RoleRequestAuthority
	stated     string
	send       string
	read       string
	replies    string

	mu         sync.Mutex
	subscribed *nats.Conn
	waiting    map[string]chan *nats.Msg
}

// NewRoleService is the role service as the daemon of project calls it, over the connection that connection gives.
// The scope that it states comes from the project alone.
func NewRoleService(project string, connection func() *nats.Conn) (*RoleServiceClient, error) {
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		return nil, err
	}
	c := &RoleServiceClient{connection: connection, project: strings.ToUpper(token), session: dispatch.DaemonSession(project), waiting: map[string]chan *nats.Msg{}}
	c.authority.Scope = &native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{c.project},
		OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerDaemon, token)}
	stated, err := native.EncodeRoleRequestAuthority(c.authority)
	if err != nil {
		return nil, err
	}
	c.stated = string(stated)
	if c.send, err = native.RoleSendSubject(native.RoleCallerDaemon, token, ""); err != nil {
		return nil, err
	}
	if c.read, err = rolecaller.QuestionSubject(native.RoleCallerDaemon, token); err != nil {
		return nil, err
	}
	if c.replies, err = native.RoleServiceReplyPrefix(native.RoleCallerDaemon, token, ""); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *RoleServiceClient) Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (_ Published, err error) {
	defer func() {
		if errors.Is(err, ErrPublishRefused) {
			err = roleServiceRefusal{err}
		}
	}()
	request, err := c.request(topic, message, payload, dedupeKey)
	if err != nil {
		return Published{}, notSent(topic, http.StatusBadRequest, err)
	}
	answer, err := c.ask(ctx, c.send, nil, request)
	if errors.Is(err, nats.ErrMaxPayload) {
		return Published{}, tooLargeForTheWay(topic, err)
	}
	if err != nil {
		return Published{}, unsettled(topic, AnswerNone, err)
	}
	if code, text := serviceError(answer); code != 0 {
		return Published{}, sendError(topic, code, text)
	}
	decided, err := native.DecodeRoleSendAnswer(answer.Data)
	if err == nil && decided.PublicationID != dedupeKey {
		err = fmt.Errorf("it is about the publication %q", decided.PublicationID)
	}
	if err != nil {
		return Published{}, unsettled(topic, AnswerUnreadable, fmt.Errorf("its answer cannot be read: %w", err))
	}
	return sendOutcome(topic, decided)
}

type roleServiceRefusal struct{ error }

func (e roleServiceRefusal) Unwrap() error { return e.error }

// IsRoleServiceRefusal reports a definite refusal of a publication sent through the native client.
func IsRoleServiceRefusal(err error) bool {
	return errors.As(err, new(roleServiceRefusal))
}

// PublishKept is Publish: the service keeps a message by the state of the role's holder, and never by a wish of its sender.
func (c *RoleServiceClient) PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (Published, error) {
	return c.Publish(ctx, topic, message, payload, dedupeKey)
}

// WaitsForAnswer is true: on the role service's side each message that waits for an answer can open an alert, and not
// only one past its hour.
func (c *RoleServiceClient) WaitsForAnswer() bool { return true }

func (c *RoleServiceClient) request(topic, message string, payload any, dedupeKey string) ([]byte, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	envelope, err := json.Marshal(listenerwire.Envelope{
		EventID: uuid.NewString(), Source: "agent", SourceSession: c.session,
		SourceEventID: uuid.NewString(), TraceID: uuid.NewString(),
		Topic: topic, DedupeKey: dedupeKey, IssuedAt: time.Now().UnixMilli(),
		PayloadSummary: rolecaller.OneLineSummary(message), Payload: string(encoded),
	})
	if err != nil {
		return nil, err
	}
	return native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: dedupeKey, Role: strings.TrimPrefix(topic, RoleTopicPrefix), Project: c.project, Projects: []string{c.project},
		Envelope: envelope, DeliveryMode: native.RoleDeliveryOrdinary, Authority: c.authority,
	})
}

// RoleHolder asks who holds role. A role that was released, and one that nobody has claimed since its leases were
// lost, have no holder. Each answer that names neither a holder nor nobody is an error.
func (c *RoleServiceClient) RoleHolder(ctx context.Context, role string) (Holder, error) {
	failed := func(err error) error { return fmt.Errorf("ask %s who holds role %s: %w", RoleService, role, err) }
	undecided := func(answer string, afterMS uint64, err error) error {
		return failed(&UndecidedError{Role: role, Answer: answer, AfterMS: afterMS, Err: err})
	}
	request, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: role, Project: c.project})
	if err != nil {
		return Holder{}, failed(err)
	}
	answer, err := c.ask(ctx, c.read, nats.Header{rolecaller.AuthorityHeader: {c.stated}}, request)
	if err != nil {
		return Holder{}, undecided(AnswerNone, 0, err)
	}
	if code, text := serviceError(answer); code == http.StatusBadRequest {
		return Holder{}, failed(fmt.Errorf("the error %d: %s: %w", code, text, unreadableRequest(role)))
	} else if code != 0 {
		return Holder{}, undecided(errorAnswer(code), 0, fmt.Errorf("the error %d: %s", code, text))
	}
	lease, err := native.DecodeRoleLeaseRead(answer.Data)
	if err != nil {
		return Holder{}, undecided(AnswerUnreadable, 0, fmt.Errorf("its answer cannot be read: %w", err))
	}
	holder := Holder{Epoch: lease.HolderEpoch, Side: RoleService}
	switch lease.Result {
	case native.LeaseResultNotAllowed:
		return Holder{}, failed(&SetupError{Fault: FaultCaller, Role: role, Fix: callerFix})
	case native.LeaseResultUnavailable:
		return Holder{}, undecided(string(lease.Result), lease.RetryAfterMs, errors.New("it answered unavailable"))
	case native.LeaseResultLease:
		if held := lease.Holder; held != nil {
			holder.Session, holder.State = held.Session, string(held.HolderState)
			holder.Gone = held.HolderState == native.HolderGone
		}
	}
	return holder, nil
}

func (c *RoleServiceClient) ask(ctx context.Context, subject string, header nats.Header, data []byte) (*nats.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, roleServiceWait)
	defer cancel()
	silent := func(why error) error {
		return fmt.Errorf("%w on %s (%w): no role service answers there, or the auth service gives this daemon no right to it", ErrNoAnswer, subject, why)
	}
	cut := func(why error) error {
		return fmt.Errorf("%w on %s: the fault is in the daemon's own NATS connection: %w", ErrNoAnswer, subject, why)
	}
	conn := c.connection()
	if conn == nil || !conn.IsConnected() {
		return nil, cut(nats.ErrDisconnected)
	}
	reply, answer := c.replies+"."+nuid.Next(), make(chan *nats.Msg, 1)
	if err := c.expect(conn, reply, answer); err != nil {
		return nil, cut(err)
	}
	defer c.forget(reply)
	if err := conn.PublishMsg(&nats.Msg{Subject: subject, Reply: reply, Header: header, Data: data}); errors.Is(err, nats.ErrMaxPayload) {
		return nil, err
	} else if err != nil {
		return nil, cut(err)
	}
	select {
	case msg := <-answer:
		if len(msg.Data) == 0 && msg.Header.Get("Status") == strconv.Itoa(http.StatusServiceUnavailable) {
			return nil, silent(nats.ErrNoResponders)
		}
		return msg, nil
	case <-ctx.Done():
		if !conn.IsConnected() {
			return nil, cut(nats.ErrDisconnected)
		}
		return nil, silent(ctx.Err())
	}
}

func (c *RoleServiceClient) expect(conn *nats.Conn, reply string, answer chan *nats.Msg) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.subscribed != conn {
		if _, err := conn.Subscribe(c.replies+".>", c.answered); err != nil {
			return fmt.Errorf("subscribe to the answers: %w", err)
		}
		c.subscribed = conn
	}
	c.waiting[reply] = answer
	return nil
}

func (c *RoleServiceClient) forget(reply string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.waiting, reply)
}

func (c *RoleServiceClient) answered(msg *nats.Msg) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if answer, ok := c.waiting[msg.Subject]; ok {
		delete(c.waiting, msg.Subject)
		answer <- msg
	}
}

func serviceError(answer *nats.Msg) (code int, text string) {
	stated := answer.Header.Get(micro.ErrorCodeHeader)
	if stated == "" {
		return 0, ""
	}
	code, err := strconv.Atoi(stated)
	if err != nil || code == 0 {
		code = http.StatusInternalServerError
	}
	return code, excerpt([]byte(answer.Header.Get(micro.ErrorHeader)), false)
}

// BySide sends each role message, and each question who holds a role, to the role service, and every other topic to
// the listener.
func BySide(roles *RoleServiceClient, listener *HTTPPublisher) Roles { return sides{roles, listener} }

type sides struct {
	*RoleServiceClient
	listener *HTTPPublisher
}

func (s sides) Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (Published, error) {
	if strings.HasPrefix(topic, RoleTopicPrefix) {
		return s.RoleServiceClient.Publish(ctx, topic, message, payload, dedupeKey)
	}
	return s.listener.Publish(ctx, topic, message, payload, dedupeKey)
}

func (s sides) PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (Published, error) {
	if strings.HasPrefix(topic, RoleTopicPrefix) {
		return s.RoleServiceClient.PublishKept(ctx, topic, message, payload, dedupeKey)
	}
	return s.listener.PublishKept(ctx, topic, message, payload, dedupeKey)
}
