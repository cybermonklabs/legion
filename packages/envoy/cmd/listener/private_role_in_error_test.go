package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	publicLegionRole = "legion-infra-infra-7-architect"
	lateFrameOffset  = time.Hour
)

type lateFrameListener struct {
	deps    *listenerDeps
	logs    *cmdtest.LockedBuffer
	ahead   atomic.Int64
	resends atomic.Bool
}

func readsFramesLate(deps *listenerDeps) *lateFrameListener {
	l := &lateFrameListener{deps: deps, logs: &cmdtest.LockedBuffer{}}
	cfg := deps.delivery
	cfg.logger = logging.NewWithWriter("test", l.logs)
	cfg.now = func() time.Time { return time.Now().Add(time.Duration(l.ahead.Load())) }
	cfg.takeoverFaults = &takeoverFaultHooks{}
	late := func(_ string, _ uint64, at time.Time) time.Time { return at.Add(lateFrameOffset) }
	cfg.takeoverFaults.storedAt.Store(&late)
	keep := cfg.keepPublish
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, kept bus.Keep) (bus.StoredAck, error) {
		if strings.Contains(subject, privRole) {
			return bus.StoredAck{}, fmt.Errorf("%w: nats: no response to the publish to %q", bus.ErrUnacknowledged, subject)
		}
		return keep(ctx, subject, item, msgID, kept)
	}
	forward := cfg.forwardRole
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, kept bus.Keep) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, item, msgID, timeout, kept)
		if err != nil || !l.resends.Load() {
			return wait, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := wait()
			ack.Resent = true
			l.ahead.Store(int64(lateFrameOffset))
			return ack, err
		}, nil
	}
	return l
}

func (l *lateFrameListener) namesInLog(role, detail string) bool {
	for line := range strings.SplitSeq(l.logs.String(), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["role"] != role {
			continue
		}
		if text, _ := record["error"].(string); strings.Contains(text, detail) {
			return true
		}
	}
	return false
}

func (r *cipherMailRig) edgeBeside(t *testing.T) (*edgeRig, http.Handler) {
	t.Helper()
	edge := newEdgeRigServingOn(t, []string{"INFRA", "PRIV"}, newRelayRigUnownedOnAs(t, relayRigClient(t, r.url), r.url, relayPauseFirst, relayPauseMax, nil))
	return edge, apiAuth(listenerAPIAuth{brokers: r.brokers, edgeProjects: edge.projects, logger: edge.harness.config.logger}, edge.mux)
}

func TestAKeyThatALateMessageToAPrivateRoleTookNamesNoPrivateRoleInItsError(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const holder, member, outsider, successor = "ses_mail_reuse_holder", "ses_mail_reuse_member", "ses_mail_reuse_outsider", "ses_mail_reuse_successor"
	r.registerSender(t, holder, r.mint(t, holder, true), privRole, publicLegionRole)
	memberSends := r.tokenSender(t, "PRIV's member", member, r.mint(t, member, true))
	outsiderToken := r.mintOutsider(t, outsider, "INFRA")

	edgeRig, edgeHandler := r.edgeBeside(t)
	shared, edge := readsFramesLate(r.deps), readsFramesLate(edgeRig.deps)

	agent := r.tokenSender(t, "another person's agent", outsider, outsiderToken)
	atEdge := agent
	atEdge.handler = edgeHandler
	noToken := r.sharedKeySender("a caller with no token", outsider)
	noToken.handler, noToken.request = r.handler, func(path, body string) *http.Request {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Content-Type", "application/json")
		return request
	}
	privateTopic, publicTopic := contracts.RoleTopicPrefix+privRole, contracts.RoleTopicPrefix+publicLegionRole
	for _, row := range []struct {
		name     string
		listener *lateFrameListener
		sender   repeatSender
		topic    string
		detail   string
		before   func(t *testing.T)
	}{
		{name: "a shared listener, another person's agent", listener: shared, sender: agent, topic: publicTopic, detail: bus.KeptRoleSubject(privRole)},
		{name: "a shared listener, a caller with no token", listener: shared, sender: noToken, topic: publicTopic, detail: bus.KeptRoleSubject(privRole)},
		{name: "an edge listener, another person's agent", listener: edge, sender: atEdge, topic: contracts.RoleSubject("INFRA", publicLegionRole), detail: privRole},
		{name: "a shared listener that meets it in place of its own late forward", listener: shared, sender: agent, topic: publicTopic, detail: bus.KeptRoleSubject(privRole),
			before: func(t *testing.T) {
				token := r.mint(t, successor, true)
				r.registerSender(t, successor, token)
				requireStatus(t, r.claimAs(t, token, successor, privRole), http.StatusOK, "the successor's claim of the private role")
				r.deps.confirmed = newConfirmedRecord(t)
				shared.resends.Store(true)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := uuid.NewString()
			memberSends.send(t, publishRoute, map[string]any{"topic": privateTopic}, key, "for the first role", true)
			if row.before != nil {
				row.before(t)
			}
			request := row.sender.request(publishRoute, marshalled(t, map[string]any{
				"source_session": row.sender.session, "message": "for the second role", "idempotency_key": key, "topic": row.topic,
			}))
			recorder := httptest.NewRecorder()
			row.sender.handler.ServeHTTP(recorder, request)
			body := recorder.Body.String()
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || recorder.Code != http.StatusServiceUnavailable ||
				refusal.Code != listenerwire.CodeMaybeStored || recorder.Header().Get("Retry-After") != "1" {
				t.Fatalf("the second message answers %d %s (Retry-After %q), want 503 %s with Retry-After 1", recorder.Code, body, recorder.Header().Get("Retry-After"), listenerwire.CodeMaybeStored)
			}
			if !row.listener.namesInLog(privRole, row.detail) {
				t.Errorf("the listener logs no error that names %s for the role %s:\n%s", row.detail, privRole, row.listener.logs)
			}
			if strings.Contains(strings.ToLower(body), "priv") {
				t.Errorf("the second message answers %s, want neither the first message's role %s nor its project", body, privRole)
			}
		})
	}
}
