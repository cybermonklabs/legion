package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAMessageRetryIsQueuedForItsOwnUnknownSession(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	rig.served.deps.ListenerTakeoverWindow = time.Nanosecond
	const target = "session:s-alpha"
	moved := movedMessages(t, rig, target)[0]
	rig.listened.answerWith(func(path string, body []byte) (int, any) {
		var send listenerwire.SendRequest
		if path != "/v1/messages/send" || json.Unmarshal(body, &send) != nil || send.TargetSession != "s-alpha" {
			return 0, nil
		}
		return http.StatusNotFound, map[string]any{"error": contracts.NoLiveSession + " s-alpha", "state": "gone"}
	})
	for _, row := range []struct {
		name  string
		added []string
		want  []string
	}{
		{"with its one mention", nil, []string{
			"session:s-alpha/1=1 steer failed: refused", "session:s-alpha/2=2 aside queued",
		}},
		{"with a mention added after the Retry", []string{"s-beta"}, []string{
			"session:s-alpha/1=1 steer failed: refused", "session:s-alpha/2=2 aside queued", "session:s-beta/1=3 steer pending",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			reply := movedReply(t, rig, moved, "steer", target)
			failFirstAttempts(t, rig, reply, 1)
			if attempt := pressRetry(t, rig, messagePath, reply, "aside"); attempt != 2 {
				t.Fatalf("the Retry answered attempt %d, want 2", attempt)
			}
			if len(row.added) > 0 {
				addMentions(t, rig, reply, row.added...)
			}
			before := len(publishedBy(t, rig.served.deps))
			relayIntentsOnce(t, rig, reply, model.IntentPostMessage)
			requireMovedAttempts(t, "after the send that found no live session", rig.database, reply, row.want...)
			var queued []string
			for _, envelope := range publishedBy(t, rig.served.deps)[before:] {
				queued = append(queued, envelope.Topic+" "+envelope.DedupeKey)
			}
			if want := []string{
				contracts.LegacyAgentSubject("s-alpha") + " " + contracts.AgentSendDedupeKey("s-alpha", reply+":aside"),
			}; !slices.Equal(queued, want) {
				t.Errorf("Dispatch queued %q, want %q", queued, want)
			}
		})
	}
}

func TestAMessageRetryKeepsItsTargetWhenAMentionIsAddedBeforeItsLock(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-alpha"
	reply := movedReply(t, rig, movedMessages(t, rig, target)[0], "steer", target)
	failFirstAttempts(t, rig, reply, 1)
	handler, pid := oneConnectionHandler(t, rig.served.deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	rig.served.beforeDeliveryCommit = func(_ context.Context, tx pgx.Tx, _ deliveryWrite) error {
		go func() {
			answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+reply+"/deliveries",
				map[string]any{"delivery": "aside"}, "alice")
		}()
		if response, early := storetest.WaitForQueuedBehind(t, tx, pid, answered); early {
			t.Fatalf("the Retry answered %d %s without waiting for the edit", response.Code, response.Body.String())
		}
		return nil
	}
	addMentions(t, rig, reply, "s-beta")
	if attempt := retriedAttempt(t, awaitResponse(t, answered)); attempt != 3 {
		t.Fatalf("the Retry answered attempt %d, want 3", attempt)
	}
	relayIntentsOnce(t, rig, reply, model.IntentPostMessage)
	requireMovedAttempts(t, "after the Retry", rig.database, reply,
		"session:s-alpha/1=1 steer failed: refused", "session:s-beta/1=2 steer pending", "session:s-alpha/2=3 aside sent")
}
