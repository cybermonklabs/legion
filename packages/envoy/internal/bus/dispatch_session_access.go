package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// DispatchSessionAccessSubject is where a listener asks Dispatch about a session's credential.
const DispatchSessionAccessSubject = "dispatch.session-access.v1"

// DispatchSessionAccessQueue shares the requests among Dispatch processes.
const DispatchSessionAccessQueue = "dispatch-session-access"

// DispatchSessionAccessReplyPrefix starts each reply subject. No session's grant reaches it.
const DispatchSessionAccessReplyPrefix = "_INBOX_envoy_session_access."

// DispatchSessionAccessStatusSubject invalidates listeners' authoritative deployment status.
const DispatchSessionAccessStatusSubject = "dispatch.session-access.status.v1"

const dispatchSessionAccessTimeout = 5 * time.Second

const dispatchSessionAccessConcurrent = 16

// DispatchSessionAccessRequest reads deployment status when StatusOnly is true, reports a
// credential use when Item is nil, and otherwise authorizes an item without recording a use.
type DispatchSessionAccessRequest struct {
	Session    string                          `json:"session"`
	Credential *listenerwire.SessionCredential `json:"credential"`
	Item       *contracts.Envelope             `json:"item,omitempty"`
	StatusOnly bool                            `json:"status_only,omitempty"`
}

// DispatchSessionAccessAnswer is Dispatch's answer. Settled is false while a later identical use
// can still place the session.
type DispatchSessionAccessAnswer struct {
	Allowed bool                         `json:"allowed"`
	Settled bool                         `json:"settled"`
	Error   string                       `json:"error,omitempty"`
	Status  *DispatchSessionAccessStatus `json:"status,omitempty"`
}

// DispatchSessionAccess asks Dispatch over one client's connection.
type DispatchSessionAccess struct {
	client *Client
	status dispatchSessionAccessStatusCache
}

// NewDispatchSessionAccess asks over client.
func NewDispatchSessionAccess(client *Client) *DispatchSessionAccess {
	return &DispatchSessionAccess{client: client}
}

// Request answers once Dispatch does. An error authorizes nothing.
func (s *DispatchSessionAccess) Request(ctx context.Context, request DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchSessionAccessTimeout)
	defer cancel()
	var answer DispatchSessionAccessAnswer
	data, err := json.Marshal(request)
	if err != nil {
		return answer, err
	}
	conn := s.client.Connection()
	if conn == nil {
		return answer, errors.New("session access: no NATS connection")
	}
	reply := DispatchSessionAccessReplyPrefix + strings.TrimPrefix(nats.NewInbox(), nats.InboxPrefix)
	sub, err := conn.SubscribeSync(reply)
	if err != nil {
		return answer, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.PublishRequest(DispatchSessionAccessSubject, reply, data); err != nil {
		return answer, err
	}
	msg, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		return answer, err
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return DispatchSessionAccessAnswer{}, fmt.Errorf("session access answer: %w", err)
	}
	if answer.Error != "" {
		return DispatchSessionAccessAnswer{}, errors.New(answer.Error)
	}
	return answer, nil
}

// ServeDispatchSessionAccess answers requests with handle until the returned stop is called. It
// takes client's one core subscription.
func ServeDispatchSessionAccess(ctx context.Context, client *Client, handle func(context.Context, DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error), status ...func(context.Context) (DispatchSessionAccessStatus, error)) (func(), error) {
	serviceCtx, cancel := context.WithCancel(ctx)
	reportSlots := make(chan struct{}, dispatchSessionAccessConcurrent)
	itemSlots := make(chan struct{}, dispatchSessionAccessConcurrent)
	statusSlots := make(chan struct{}, 1)
	var running sync.WaitGroup
	var mu sync.Mutex
	stopped := false
	respond := func(msg *nats.Msg, answer DispatchSessionAccessAnswer) {
		if data, err := json.Marshal(answer); err == nil {
			_ = msg.Respond(data)
		}
	}
	serve := func(msg *nats.Msg) {
		var request DispatchSessionAccessRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil || request.Session == "" && !request.StatusOnly {
			respond(msg, DispatchSessionAccessAnswer{Error: "invalid session access request"})
			return
		}
		call, done := context.WithTimeout(serviceCtx, dispatchSessionAccessTimeout)
		defer done()
		var answer DispatchSessionAccessAnswer
		var err error
		if request.StatusOnly {
			if request.Item != nil || request.Credential != nil || len(status) != 1 || status[0] == nil {
				respond(msg, DispatchSessionAccessAnswer{Error: "session access status unavailable"})
				return
			}
			var snapshot DispatchSessionAccessStatus
			snapshot, err = status[0](call)
			answer.Status = &snapshot
		} else {
			answer, err = handle(call, request)
		}
		if err != nil {
			slog.Warn("session access request failed", slog.String("session_id", request.Session), slog.String("error", err.Error()))
			answer = DispatchSessionAccessAnswer{Error: "session access unavailable"}
		}
		respond(msg, answer)
	}
	sub, err := client.SubscribeCore(DispatchSessionAccessSubject, func(msg *nats.Msg) {
		if !strings.HasPrefix(msg.Reply, DispatchSessionAccessReplyPrefix) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return
		}
		slots := reportSlots
		var request DispatchSessionAccessRequest
		if json.Unmarshal(msg.Data, &request) == nil {
			switch {
			case request.StatusOnly:
				slots = statusSlots
			case request.Item != nil:
				slots = itemSlots
			}
		}
		select {
		case slots <- struct{}{}:
			running.Go(func() {
				defer func() { <-slots }()
				serve(msg)
			})
		default:
			respond(msg, DispatchSessionAccessAnswer{Error: "session access busy"})
		}
	}, DispatchSessionAccessQueue)
	if err != nil {
		cancel()
		return nil, err
	}
	return func() {
		mu.Lock()
		stopped = true
		mu.Unlock()
		cancel()
		_ = sub.Unsubscribe()
		running.Wait()
	}, nil
}
