package testnats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	natsgo "github.com/nats-io/nats.go"
)

type StreamSnapshot struct {
	config, state json.RawMessage
	chunks        [][]byte
}

// UnansweredRequest reports that a snapshot or restore received no initial API answer.
type UnansweredRequest struct {
	err error
}

func (e *UnansweredRequest) Error() string { return e.err.Error() }

func (e *UnansweredRequest) Unwrap() error { return e.err }

func SnapshotStream(ctx context.Context, conn *natsgo.Conn, stream string) (StreamSnapshot, error) {
	inbox := natsgo.NewInbox()
	chunks, err := conn.SubscribeSync(inbox)
	if err != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: subscribe: %w", stream, err)
	}
	defer func() { _ = chunks.Unsubscribe() }()
	request, err := json.Marshal(map[string]any{"deliver_subject": inbox, "no_consumers": true})
	if err != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: %w", stream, err)
	}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.SNAPSHOT."+stream, request)
	if err != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: request: %w", stream, &UnansweredRequest{err: err})
	}
	var started struct {
		Config json.RawMessage  `json:"config"`
		State  json.RawMessage  `json:"state"`
		Error  *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: read the initial answer: %w", stream, err)
	}
	if started.Error != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: request: %w", stream, started.Error)
	}
	snap := StreamSnapshot{config: started.Config, state: started.State}
	for {
		chunk, err := chunks.NextMsgWithContext(ctx)
		if err != nil {
			return StreamSnapshot{}, fmt.Errorf("snapshot %s: chunk %d: %w", stream, len(snap.chunks), err)
		}
		if len(chunk.Data) == 0 {
			status := chunk.Header.Get("Status")
			if status != "" && status != "204" {
				return StreamSnapshot{}, fmt.Errorf("snapshot %s: chunk %d: status %s %s", stream, len(snap.chunks), status, chunk.Header.Get("Description"))
			}
			return snap, nil
		}
		snap.chunks = append(snap.chunks, append([]byte(nil), chunk.Data...))
		if chunk.Reply != "" {
			_ = conn.Publish(chunk.Reply, nil)
		}
	}
}

// RestoreStream requires one caller-owned connection per cluster member in members,
// opened in conn's account before this call. The restoring member knows the upload
// subject, but routed interest may not have reached the other members.
// Single-server callers can omit members.
func RestoreStream(ctx context.Context, conn *natsgo.Conn, stream string, snap StreamSnapshot, members ...*natsgo.Conn) error {
	if cluster := conn.ConnectedClusterName(); cluster != "" && len(members) == 0 {
		return fmt.Errorf("restore %s: cluster %s needs one open connection to each member", stream, cluster)
	}
	request, err := json.Marshal(map[string]any{"config": snap.config, "state": snap.state})
	if err != nil {
		return fmt.Errorf("restore %s: %w", stream, err)
	}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.RESTORE."+stream, request)
	if err != nil {
		return fmt.Errorf("restore %s: request: %w", stream, &UnansweredRequest{err: err})
	}
	var started struct {
		DeliverSubject string           `json:"deliver_subject"`
		Error          *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil {
		return fmt.Errorf("restore %s: read the initial answer: %w", stream, err)
	}
	if started.Error != nil {
		return fmt.Errorf("restore %s: request: %w", stream, started.Error)
	}
	sender := conn
	if len(members) > 0 {
		sender, members = members[0], members[1:]
	}
	var end *natsgo.Msg
	for i := 0; i <= len(snap.chunks); i++ {
		var chunk []byte
		if i < len(snap.chunks) {
			chunk = snap.chunks[i]
		}
		end, err = sender.RequestWithContext(ctx, started.DeliverSubject, chunk)
		if i == 0 {
			for errors.Is(err, natsgo.ErrNoResponders) && len(members) > 0 {
				sender, members = members[0], members[1:]
				end, err = sender.RequestWithContext(ctx, started.DeliverSubject, chunk)
			}
			if errors.Is(err, natsgo.ErrNoResponders) {
				err = fmt.Errorf("none of the members accepted the first message: %w", err)
			}
		}
		if err != nil {
			if i < len(snap.chunks) {
				return fmt.Errorf("restore %s: chunk %d: %w", stream, i, err)
			}
			return fmt.Errorf("restore %s: end of data: %w", stream, err)
		}
		if i < len(snap.chunks) && len(end.Data) > 0 {
			var reply struct {
				Error *natsgo.APIError `json:"error"`
			}
			if err := json.Unmarshal(end.Data, &reply); err != nil {
				return fmt.Errorf("restore %s: chunk %d: read the server's answer, %s: %w", stream, i, end.Data, err)
			}
			if reply.Error != nil {
				return fmt.Errorf("restore %s: chunk %d: %w", stream, i, reply.Error)
			}
		}
	}
	var done struct {
		Error *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(end.Data, &done); err != nil {
		return fmt.Errorf("restore %s: read the server's answer to the end of the data, %s: %w", stream, end.Data, err)
	}
	if done.Error != nil {
		return fmt.Errorf("restore %s: the server did not restore the snapshot: %w", stream, done.Error)
	}
	return nil
}
