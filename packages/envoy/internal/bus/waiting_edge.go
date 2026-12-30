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
)

// EdgeWaitingRequest asks the cluster to keep the item that the stream StreamID holds at Sequence, for Session. It carries
// nothing of the item: an edge listener can be broken into, so the cluster reads the item from the stream itself.
type EdgeWaitingRequest struct {
	Session  string `json:"session"`
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"sequence"`
}

type edgeWaitingAnswer struct {
	Stored bool   `json:"stored"`
	Error  string `json:"error,omitempty"`
}

const (
	edgeWaitingTimeout      = 15 * time.Second
	edgeWaitingServeTimeout = 12 * time.Second
	edgeWaitingConcurrent   = 16
)

// AskEdgeWaiting asks as the edge listener of machineID, and answers nil only where the cluster says that it stored the item.
func AskEdgeWaiting(ctx context.Context, client *Client, machineID string, request EdgeWaitingRequest) error {
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, edgeWaitingTimeout)
	defer cancel()
	replies := EdgeWaitingMachineReplyPrefix(machineID)
	message, err := requestOnOwnReply(ctx, client, func(*nats.Conn) string { return replies }, &nats.Msg{Subject: EdgeWaitingSubject(machineID), Data: data})
	if err != nil {
		return fmt.Errorf("ask the cluster to keep a waiting item: %w", err)
	}
	var answer edgeWaitingAnswer
	if err := json.Unmarshal(message.Data, &answer); err != nil {
		return fmt.Errorf("ask the cluster to keep a waiting item: %w", err)
	}
	if answer.Error != "" || !answer.Stored {
		return fmt.Errorf("the cluster did not keep a waiting item: %s", answer.Error)
	}
	return nil
}

// edgeWaitingAsker is the machine token of the edge listener that sent msg, read from the subject that msg itself carries,
// and whether its reply address is that machine's own (dispatchSessionAccessAsker says why the subscription shows neither).
func edgeWaitingAsker(msg *nats.Msg) (machine string, own bool) {
	rest, edge := strings.CutPrefix(msg.Subject, edgeWaitingPrefix)
	machine, whole := strings.CutSuffix(rest, edgeWaitingSuffix)
	if !edge || !whole || machine == "" || strings.Contains(machine, ".") {
		return "", false
	}
	token, own := strings.CutPrefix(msg.Reply, EdgeWaitingReplyPrefix+machine+".")
	return machine, own && token != "" && !strings.Contains(token, ".")
}

// ServeEdgeWaiting answers the edge listeners until the returned stop is called, and takes client's one core subscription.
// keep gets the asking machine's token (ListenerSpelling) and answers nil once the item is stored. The edge learns that keep
// failed, and not why.
func ServeEdgeWaiting(ctx context.Context, client *Client, keep func(ctx context.Context, machine string, request EdgeWaitingRequest) error) (func(), error) {
	serviceCtx, cancel := context.WithCancel(ctx)
	slots := make(chan struct{}, edgeWaitingConcurrent)
	var running sync.WaitGroup
	var mu sync.Mutex
	stopped := false
	respond := func(msg *nats.Msg, answer edgeWaitingAnswer) {
		if data, err := json.Marshal(answer); err == nil {
			_ = msg.Respond(data)
		}
	}
	serve := func(msg *nats.Msg, machine string, request EdgeWaitingRequest) {
		call, done := context.WithTimeout(serviceCtx, edgeWaitingServeTimeout)
		defer done()
		if err := keep(call, machine, request); err != nil {
			slog.Warn("listener did not keep a waiting item for an edge listener", slog.String("machine", machine), slog.String("session_id", request.Session),
				slog.Uint64("stream_seq", request.Sequence), slog.String("error", err.Error()))
			respond(msg, edgeWaitingAnswer{Error: "the item was not stored"})
			return
		}
		respond(msg, edgeWaitingAnswer{Stored: true})
	}
	sub, err := client.SubscribeCore(EdgeWaitingSubjects, func(msg *nats.Msg) {
		machine, own := edgeWaitingAsker(msg)
		if !own {
			return
		}
		var request EdgeWaitingRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil || request.Session == "" || request.StreamID == "" || request.Sequence == 0 {
			respond(msg, edgeWaitingAnswer{Error: "invalid request"})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return
		}
		select {
		case slots <- struct{}{}:
			running.Go(func() {
				defer func() { <-slots }()
				serve(msg, machine, request)
			})
		default:
			respond(msg, edgeWaitingAnswer{Error: "busy"})
		}
	}, EdgeWaitingQueue)
	if err != nil {
		cancel()
		return nil, err
	}
	return func() {
		mu.Lock()
		stopped = true
		mu.Unlock()
		cancel()
		_ = client.UnsubscribeCore(sub)
		running.Wait()
	}, nil
}

// StoredMessageAt reads the message that Stream holds at seq, whatever its subject, and answers nats.ErrMsgNotFound where it
// holds none there.
func (c *Client) StoredMessageAt(ctx context.Context, seq uint64) (StoredMessage, error) {
	stored, err := c.storedMessage(ctx, struct {
		Seq uint64 `json:"seq"`
	}{seq})
	if err != nil {
		return StoredMessage{}, err
	}
	if stored.Sequence != seq {
		return StoredMessage{}, errors.New("the server's answer holds a message of another sequence")
	}
	return stored, nil
}
