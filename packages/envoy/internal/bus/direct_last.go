package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	batchPendingHeader = "Nats-Num-Pending"
	batchUpToHeader    = "Nats-UpTo-Sequence"
)

// ErrNoneHeld is the error of LastMessages where the copy of the stream that answered holds a message of none of the
// subjects. That copy does not say how much of the stream it holds.
var ErrNoneHeld = errors.New("the copy of the stream that answered holds none of the subjects")

// LastMessages reads the last message on each subject in one request, which any copy of the stream may answer, and the
// sequence up to which that copy holds the stream. request is the stream's subject for direct gets. A subject
// that is not among the messages has none in that copy. It waits until ctx ends, also where the connection is lost.
//
// A batch comes whole or as an error. nats.go subscribes the inbox again on a new connection, so a connection that is
// replaced in the batch loses its middle and still receives its end. The end's count of pending messages is of those
// that the server did not send, so only the sequence that each answer names as the one before it shows a loss.
func LastMessages(ctx context.Context, conn *nats.Conn, request string, subjects []string) (messages []*nats.RawStreamMsg, upTo uint64, err error) {
	body, err := json.Marshal(struct {
		MultiLast []string `json:"multi_last"`
	}{subjects})
	if err != nil {
		return nil, 0, err
	}
	answers := make(chan *nats.Msg, len(subjects)+1)
	inbox := conn.NewInbox()
	sub, err := conn.ChanSubscribe(inbox, answers)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.PublishRequest(request, inbox, body); err != nil {
		return nil, 0, err
	}
	messages = make([]*nats.RawStreamMsg, 0, len(subjects))
	var last uint64
	for {
		var answer *nats.Msg
		select {
		case answer = <-answers:
		case <-ctx.Done():
			return nil, 0, fmt.Errorf("the batch had no end after %d messages: %w", len(messages), ctx.Err())
		}
		if answer.Header.Get(jetstream.StreamHeader) == "" {
			upTo, err := batchEnd(answer.Header, len(messages), last)
			if err != nil {
				return nil, 0, err
			}
			return messages, upTo, nil
		}
		if err := followsInBatch(answer.Header, last); err != nil {
			return nil, 0, err
		}
		message, err := batchMessage(answer)
		if err != nil {
			return nil, 0, err
		}
		messages = append(messages, message)
		last = message.Sequence
	}
}

func followsInBatch(header nats.Header, last uint64) error {
	previous, err := serverNumber(header, jetstream.LastSequenceHeader)
	if err != nil {
		return err
	}
	if previous != last {
		return fmt.Errorf("the batch lost messages: an answer follows sequence %d, and the last one received is %d", previous, last)
	}
	return nil
}

func batchEnd(header nats.Header, received int, last uint64) (upTo uint64, err error) {
	status, description, pending := header.Get("Status"), header.Get("Description"), header.Get(batchPendingHeader)
	switch {
	case status == "204" && pending == "0":
		if err := followsInBatch(header, last); err != nil {
			return 0, err
		}
		return serverNumber(header, batchUpToHeader)
	case status == "204":
		return 0, fmt.Errorf("the batch ended after %d messages with %q unsent", received, pending)
	case status == "404" && description == "No Results" && received == 0:
		return 0, ErrNoneHeld
	case status == "503":
		return 0, nats.ErrNoResponders
	}
	return 0, fmt.Errorf("the batch ended after %d messages with the status %s %s", received, status, description)
}

func batchMessage(answer *nats.Msg) (*nats.RawStreamMsg, error) {
	sequence, err := serverNumber(answer.Header, jetstream.SequenceHeader)
	if err != nil {
		return nil, err
	}
	stored, err := time.Parse(time.RFC3339Nano, appendedByServer(answer.Header, jetstream.TimeStampHeaer))
	if err != nil {
		return nil, fmt.Errorf("read a message's %s: %w", jetstream.TimeStampHeaer, err)
	}
	return &nats.RawStreamMsg{
		Subject: appendedByServer(answer.Header, jetstream.SubjectHeader), Sequence: sequence,
		Header: answer.Header, Data: answer.Data, Time: stored,
	}, nil
}

func serverNumber(header nats.Header, name string) (uint64, error) {
	number, err := strconv.ParseUint(appendedByServer(header, name), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read an answer's %s: %w", name, err)
	}
	return number, nil
}

func appendedByServer(header nats.Header, name string) string {
	values := header.Values(name)
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}
