package buckets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func snapshotOf(t *testing.T, conn *natsgo.Conn, stream string) (json.RawMessage, json.RawMessage, []byte) {
	t.Helper()
	ctx := testwait.Context(t)
	inbox := natsgo.NewInbox()
	chunks, err := conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe for the snapshot: %v", err)
	}
	defer func() { _ = chunks.Unsubscribe() }()
	request, _ := json.Marshal(map[string]any{"deliver_subject": inbox, "no_consumers": true, "chunk_size": 64 * 1024})
	reply, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.SNAPSHOT."+stream, request)
	if err != nil {
		t.Fatalf("snapshot %s: %v", stream, err)
	}
	var answer struct {
		Config json.RawMessage `json:"config"`
		State  json.RawMessage `json:"state"`
		Error  *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error != nil {
		t.Fatalf("snapshot %s: %s (%v)", stream, reply.Data, err)
	}
	var data []byte
	for {
		chunk, err := chunks.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("read the snapshot's chunks: %v", err)
		}
		if len(chunk.Data) == 0 {
			if status := chunk.Header.Get("Status"); status != "" && status != "204" {
				t.Fatalf("the snapshot ended with status %q", status)
			}
			return answer.Config, answer.State, data
		}
		data = append(data, chunk.Data...)
		if chunk.Reply != "" {
			if err := conn.Publish(chunk.Reply, nil); err != nil {
				t.Fatalf("acknowledge a snapshot chunk: %v", err)
			}
		}
	}
}

func restoreAs(ctx context.Context, conn *natsgo.Conn, stream string, config, state json.RawMessage, data []byte) (chunks string, err error) {
	request, _ := json.Marshal(map[string]json.RawMessage{"config": config, "state": state})
	reply, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.RESTORE."+stream, request)
	if err != nil {
		return "", fmt.Errorf("restore request: %w", err)
	}
	var answer struct {
		DeliverSubject string `json:"deliver_subject"`
		Error          *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error != nil {
		return "", fmt.Errorf("restore request answered %s (%v)", reply.Data, err)
	}
	for start := 0; start < len(data); start += 64 * 1024 {
		chunk := data[start:min(start+64*1024, len(data))]
		if _, err := conn.RequestWithContext(ctx, answer.DeliverSubject, chunk); err != nil {
			return answer.DeliverSubject, fmt.Errorf("send a chunk to %s: %w", answer.DeliverSubject, err)
		}
	}
	done, err := conn.RequestWithContext(ctx, answer.DeliverSubject, nil)
	if err != nil {
		return answer.DeliverSubject, fmt.Errorf("end the restore: %w", err)
	}
	if strings.Contains(string(done.Data), `"error"`) {
		return answer.DeliverSubject, fmt.Errorf("the restore answered %s", done.Data)
	}
	return answer.DeliverSubject, nil
}

func TestTheRestoreRunsUnderExactlyTheCommandsGrant(t *testing.T) {
	t.Parallel()
	publish, subscribe := Grant()
	stream := "KV_" + bus.SessionBucket
	chunks := "$JS.SNAPSHOT.RESTORE." + stream + ".*"
	for _, c := range []struct {
		name    string
		publish []string
		refused bool
	}{
		{"the whole grant", publish, false},
		{"control without " + chunks, slices.DeleteFunc(slices.Clone(publish), func(subject string) bool { return subject == chunks }), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			adminSeed, admin := testnats.User(t)
			bucketsSeed, buckets := testnats.User(t)
			_, uri := testnats.StartConfig(t, grantConfig(t, buckets, c.publish, subscribe, admin), []string{"-js"}, false)
			operator, err := testnats.ConnectSeed(t, uri, adminSeed)
			if err != nil {
				t.Fatalf("connect as the operator: %v", err)
			}
			defer operator.Close()
			js, err := operator.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			bucketConfig, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
			kv, err := js.CreateKeyValue(&bucketConfig)
			if err != nil {
				t.Fatalf("create the bucket: %v", err)
			}
			if _, err := kv.Put("ses_backed_up", []byte(`{"title":"backed up"}`)); err != nil {
				t.Fatalf("put a record: %v", err)
			}
			streamConfig, state, data := snapshotOf(t, operator, stream)
			if err := js.DeleteStream(stream); err != nil {
				t.Fatalf("delete the bucket before its restore: %v", err)
			}

			ctx, refused := context.WithCancelCause(testwait.Context(t))
			defer refused(nil)
			user, err := testnats.ConnectSeed(t, uri, bucketsSeed, natsgo.CustomInboxPrefix(InboxPrefix),
				natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { refused(err) }))
			if err != nil {
				t.Fatalf("connect as the buckets user: %v", err)
			}
			defer user.Close()
			held, err := restoreAs(ctx, user, stream, streamConfig, state, data)
			cause := context.Cause(ctx)
			if c.refused {
				if !errors.Is(err, context.Canceled) || !errors.Is(cause, natsgo.ErrPermissionViolation) ||
					!strings.Contains(cause.Error(), `Permissions Violation for Publish to "`+strings.TrimSuffix(chunks, "*")) {
					t.Fatalf("the restore as a user granted Grant() without %s returned %v, want the server's refusal of a publish there; cause: %v", chunks, err, cause)
				}
				ended, err := operator.RequestWithContext(testwait.Context(t), held, nil)
				if !errors.Is(err, natsgo.ErrNoResponders) && (err != nil || !strings.Contains(string(ended.Data), `"error"`)) {
					t.Fatalf("the operator's empty chunk on %s, which ends the restore the server still holds for its refused chunks: answer %v, error %v; want the server's error of a restore with no data, or no responder once the server ended the idle restore itself", held, ended, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the restore as a user granted exactly Grant(): %v; cause: %v", err, cause)
			}
			restored, err := js.KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatalf("the restored bucket: %v", err)
			}
			if _, err := restored.Get("ses_backed_up"); err != nil {
				t.Fatalf("the restored bucket's record: %v", err)
			}
		})
	}
}
