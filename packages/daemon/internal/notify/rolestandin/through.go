package rolestandin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

// Roles is who decides about the roles of a service that Through started, as a test's Envoy listener does.
type Roles interface {
	Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (notify.Published, error)
	RoleHolder(ctx context.Context, role string) (notify.Holder, error)
}

var served = struct {
	sync.Mutex
	by map[string]*through
}{by: map[string]*through{}}

type through struct {
	mu    sync.Mutex
	roles Roles
}

func servedKey(url, token string) string { return url + " " + token }

// Through serves the daemon of project on the NATS server at url, and gives it what roles decides about each send and
// each question. A second call for the same daemon hands the calls from then on to the new roles. A daemon that On
// serves keeps that service.
func Through(t testing.TB, url, project string, roles Roles) {
	t.Helper()
	serveThrough(t, url, project, roles, func() *nats.Conn { return connect(t, url, serviceUser) })
}

// ThroughBy is Through on a NATS server that admits no connection without a credential: it serves on the connection
// serves, which the test signed in there.
func ThroughBy(t testing.TB, serves *nats.Conn, url, project string, roles Roles) {
	t.Helper()
	serveThrough(t, url, project, roles, func() *nats.Conn { return serves })
}

func serveThrough(t testing.TB, url, project string, roles Roles, connection func() *nats.Conn) {
	t.Helper()
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	key := servedKey(url, token)
	served.Lock()
	defer served.Unlock()
	if s, ok := served.by[key]; ok {
		if s != nil {
			s.mu.Lock()
			s.roles = roles
			s.mu.Unlock()
		}
		return
	}
	s := &through{roles: roles}
	stop, err := Serve(connection(), project, s.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	served.by[key] = s
	t.Cleanup(func() { forgetServed(key) })
}

func (s *through) now() Roles {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.roles
}

// Serve answers the daemon of project on conn until stop: what roles gives at each call decides about it.
func Serve(conn *nats.Conn, project string, roles func() Roles) (stop func(), err error) {
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		return nil, err
	}
	send, err := native.RoleSendSubject(native.RoleCallerDaemon, token, "")
	if err != nil {
		return nil, err
	}
	read, err := rolecaller.QuestionSubject(native.RoleCallerDaemon, token)
	if err != nil {
		return nil, err
	}
	var subscriptions []*nats.Subscription
	stop = func() {
		for _, subscription := range subscriptions {
			_ = subscription.Unsubscribe()
		}
	}
	for subject, answer := range map[string]func(Roles, *nats.Msg) *nats.Msg{send: throughSend, read: throughQuestion} {
		subscription, err := conn.Subscribe(subject, func(msg *nats.Msg) {
			go func() { _ = msg.RespondMsg(answer(roles(), msg)) }()
		})
		if err != nil {
			stop()
			return nil, fmt.Errorf("serve %s: %w", subject, err)
		}
		subscriptions = append(subscriptions, subscription)
	}
	if err := conn.Flush(); err != nil {
		stop()
		return nil, fmt.Errorf("serve the role service's subjects: %w", err)
	}
	return stop, nil
}

func keepServed(t testing.TB, url, token string) {
	key := servedKey(url, token)
	served.Lock()
	defer served.Unlock()
	served.by[key] = nil
	t.Cleanup(func() { forgetServed(key) })
}

func forgetServed(key string) {
	served.Lock()
	defer served.Unlock()
	delete(served.by, key)
}

func throughError(code int) *nats.Msg { return &nats.Msg{Header: serviceError(code)} }

func throughSend(roles Roles, msg *nats.Msg) *nats.Msg {
	request, err := native.DecodeRoleSendRequest(msg.Data)
	var envelope listenerwire.Envelope
	if err != nil || json.Unmarshal(request.Envelope, &envelope) != nil {
		return throughError(http.StatusBadRequest)
	}
	message := envelope.PayloadSummary
	var text string
	if json.Unmarshal([]byte(envelope.Payload), &text) == nil && rolecaller.OneLineSummary(text) == message {
		message = text
	}
	ctx, cancel := context.WithTimeout(context.Background(), native.RolePassWait)
	defer cancel()
	published, err := roles.Publish(ctx, envelope.Topic, message, json.RawMessage(envelope.Payload), request.PublicationID)
	answer, code := decided(published, err)
	if code != 0 {
		return throughError(code)
	}
	answer.PublicationID = request.PublicationID
	body, err := native.EncodeRoleSendAnswer(answer)
	if err != nil {
		return throughError(http.StatusInternalServerError)
	}
	return &nats.Msg{Data: body}
}

func decided(published notify.Published, err error) (answer native.RoleSendAnswer, code int) {
	refused := func(reason string) (native.RoleSendAnswer, int) {
		return native.RoleSendAnswer{Outcome: native.RoleSendOutcomeRefused, Reason: reason}, 0
	}
	var ended *notify.EndedError
	var mode notify.ErrRefusedByHolder
	var message notify.ErrMessageRefused
	switch {
	case err == nil && published.Kept:
		return native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "event-a"}, 0
	case err == nil:
		answer := native.RoleSendAnswer{Outcome: native.RoleSendOutcomeDelivered, EventID: "event-a"}
		if published.Holder != "" {
			answer.Holder = &native.RoleSendHolder{Session: published.Holder}
		}
		return answer, 0
	case errors.As(err, &ended):
		return native.RoleSendAnswer{Outcome: native.RoleSendOutcomeEnded, Reason: native.RoleEndedExpired}, 0
	case errors.Is(err, notify.ErrHolderUnresponsive):
		answer, code := refused(native.RoleSendRefusalHolderLapsed)
		answer.Holder = &native.RoleSendHolder{Session: "ses_silent", HolderState: string(native.HolderUnresponsive)}
		return answer, code
	case errors.Is(err, notify.ErrNoHolder):
		return refused(native.RoleSendRefusalUnclaimed)
	case errors.As(err, &mode):
		return refused(native.RoleSendRefusalForbiddenMode)
	case errors.As(err, &message):
		return refused(native.RoleSendRefusalTooLarge)
	case errors.Is(err, notify.ErrPublishRefused):
		return native.RoleSendAnswer{}, http.StatusConflict
	}
	return native.RoleSendAnswer{}, http.StatusInternalServerError
}

func throughQuestion(roles Roles, msg *nats.Msg) *nats.Msg {
	request, err := native.DecodeRoleLeaseReadRequest(msg.Data)
	if err != nil {
		return throughError(http.StatusBadRequest)
	}
	ctx, cancel := context.WithTimeout(context.Background(), native.RolePassWait)
	defer cancel()
	holder, err := roles.RoleHolder(ctx, request.Role)
	if err != nil {
		return throughError(http.StatusInternalServerError)
	}
	lease := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
	if holder.Session != "" {
		state := native.HolderState(holder.State)
		if state != native.HolderLive && state != native.HolderGone {
			state = native.HolderUnresponsive
		}
		lease = native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: max(holder.Epoch, 1),
			Holder: &native.RoleLeaseHolder{Session: holder.Session, HolderState: state}}
	}
	body, err := native.EncodeRoleLeaseRead(lease)
	if err != nil {
		return throughError(http.StatusInternalServerError)
	}
	return &nats.Msg{Data: body}
}
