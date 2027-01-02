//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/listenerwire"
)

type keepingListener struct {
	*envoytest.Envoy
	mu   sync.Mutex
	kept []envoybustest.StoredMessage
}

func NewKeepingListener(t *testing.T, client *envoybustest.Client) *keepingListener {
	t.Helper()
	listener := &keepingListener{Envoy: envoytest.New(t)}
	listener.AnswerPublish(func(w http.ResponseWriter, r *http.Request) {
		var input listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.DispatchPost == nil {
			t.Errorf("decode the role publish: %v, dispatch post %v", err, input.DispatchPost)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		claim, err := contracts.RoleClaimOf(strings.TrimPrefix(input.Topic, contracts.RoleTopicPrefix))
		if err != nil {
			t.Errorf("read the role of the publish on %s: %v", input.Topic, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		role := claim.Key
		item := contracts.MessageEnvelope(contracts.Message{Source: input.Source, Text: input.Message},
			input.Topic, envoybustest.PublishDedupePrefix+input.IdempotencyKey)
		item.SourceEventID = envoybustest.DispatchPostEventID(*input.DispatchPost)
		data, err := json.Marshal(item)
		if err != nil {
			t.Errorf("encode the kept copy: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		ack, err := client.JS().Publish(envoybustest.KeptRoleSubject(role), data, natsgo.MsgId(envoybustest.KeptMsgID(item.DedupeKey, role)))
		if err != nil {
			t.Errorf("keep the copy on role %s's kept lane: %v", role, err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		stored, err := client.NextStoredMessage(r.Context(), envoybustest.KeptRoleSubject(role), ack.Sequence)
		if err != nil {
			t.Errorf("read the kept copy at %d back: %v", ack.Sequence, err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		listener.mu.Lock()
		listener.kept = append(listener.kept, stored)
		listener.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": item.EventID, "topic": input.Topic, "kept": true, "kept_reason": "unclaimed",
			"kept_until": stored.Time.Add(time.Hour).UnixMilli(),
		})
	})
	return listener
}

func (l *keepingListener) Copies() []envoybustest.StoredMessage {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]envoybustest.StoredMessage{}, l.kept...)
}
