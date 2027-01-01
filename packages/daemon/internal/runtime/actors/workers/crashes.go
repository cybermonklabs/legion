package workers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"google.golang.org/api/pubsub/v1"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
)

// CrashedState is the value of the attribute ate.actor.state on Agent Substrate's
// ate.actor.crashed event, the one event that sets it to crashed.
const CrashedState = "crashed"

const pullBatch = 100

// ReadCrashes pulls subscription, the full name projects/<project>/subscriptions/<name>, until ctx
// ends. Each message is a Cloud Logging entry that a log sink routed there. An entry whose
// attribute ate.actor.state is crashed and that names ate.actor.uid goes to events.ActorCrashed,
// with the entry's time and its ate.actor.operation.name as the reason. ReadCrashes acknowledges a
// message once ActorCrashed returns nil or ErrStopUnconfirmed, or once it finds the message is no
// crash event of an actor; any other message comes again.
func ReadCrashes(ctx context.Context, service *pubsub.Service, subscription string, events Events, log *slog.Logger) {
	for failures := 0; ctx.Err() == nil; {
		pulled, err := service.Projects.Subscriptions.Pull(subscription, &pubsub.PullRequest{MaxMessages: pullBatch}).Context(ctx).Do()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failures++
			log.Warn("actor workers: the pull of the crash events failed", "subscription", subscription, "failures", failures, "error", err)
			if backoff.Sleep(ctx, backoff.Wait(time.Second, failures)) != nil {
				return
			}
			continue
		}
		failures = 0
		var done []string
		for _, received := range pulled.ReceivedMessages {
			if crashTaken(ctx, received.Message, events, log) {
				done = append(done, received.AckId)
			}
		}
		if len(done) == 0 {
			continue
		}
		request := &pubsub.AcknowledgeRequest{AckIds: done}
		if _, err := service.Projects.Subscriptions.Acknowledge(subscription, request).Context(ctx).Do(); err != nil && ctx.Err() == nil {
			log.Warn("actor workers: the acknowledgement of crash events failed; they come again", "subscription", subscription, "count", len(done), "error", err)
		}
	}
}

type logEntry struct {
	Timestamp   time.Time         `json:"timestamp"`
	Labels      map[string]string `json:"labels"`
	JSONPayload map[string]any    `json:"jsonPayload"`
}

func (e logEntry) attribute(key string) string {
	if value, ok := e.JSONPayload[key].(string); ok {
		return value
	}
	return e.Labels[key]
}

func crashTaken(ctx context.Context, message *pubsub.PubsubMessage, events Events, log *slog.Logger) bool {
	if message == nil {
		return true
	}
	var entry logEntry
	data, err := base64.StdEncoding.DecodeString(message.Data)
	if err == nil {
		err = json.Unmarshal(data, &entry)
	}
	if err != nil {
		log.Warn("actor workers: a message of the crash events is no log entry; it is dropped", "message", message.MessageId, "error", err)
		return true
	}
	uid := entry.attribute("ate.actor.uid")
	if entry.attribute("ate.actor.state") != CrashedState || uid == "" {
		return true
	}
	err = events.ActorCrashed(ctx, uid, entry.attribute("ate.actor.operation.name"), entry.Timestamp)
	if err != nil && !errors.Is(err, actors.ErrStopUnconfirmed) {
		log.Warn("actor workers: a crash event was not taken; it comes again", "uid", uid, "message", message.MessageId, "error", err)
		return false
	}
	return true
}
