package writerhold

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

const (
	// measureWithin is half of the ten minutes after which the auth service ends the operator's
	// connection, and leaves a token minted for ten minutes time to end the hold after the read.
	measureWithin = 5 * time.Minute
	// measureConsumerIdle is how long the server keeps the read's consumer once nothing subscribes
	// its inbox: the prepare grant holds no consumer delete.
	measureConsumerIdle = 5 * time.Second
	// measureRate is the consumer's rate in bits a second, 8 MB of headers. With no flow control the
	// server otherwise sends as fast as it reads the stream, and closes a client it owes more than
	// its max_pending, 64 MiB unless the hub sets one, so a large stream could never be read whole.
	measureRate = 64_000_000
)

// measurement is one whole read of ENVOY_NOTIFICATIONS; its Largest fields are zero when the stream
// held no message.
type measurement struct {
	Messages, FirstSeq, LastSeq uint64
	LargestBytes                int
	LargestSeq                  uint64
}

func (m measurement) line() string {
	if m.Messages == 0 {
		return "stream=" + bus.Stream + " messages=0 first_seq=none last_seq=none largest_bytes=none largest_seq=none"
	}
	return fmt.Sprintf("stream=%s messages=%d first_seq=%d last_seq=%d largest_bytes=%d largest_seq=%d",
		bus.Stream, m.Messages, m.FirstSeq, m.LastSeq, m.LargestBytes, m.LargestSeq)
}

// outputs are what the hold's journal keeps.
func (m measurement) outputs() map[string]string {
	if m.Messages == 0 {
		return map[string]string{"messages": "0"}
	}
	return map[string]string{
		"messages":      strconv.FormatUint(m.Messages, 10),
		"first_seq":     strconv.FormatUint(m.FirstSeq, 10),
		"last_seq":      strconv.FormatUint(m.LastSeq, 10),
		"largest_bytes": strconv.Itoa(m.LargestBytes),
		"largest_seq":   strconv.FormatUint(m.LargestSeq, 10),
	}
}

// measure is `hold measure`: it prepares a measure hold, reads ENVOY_NOTIFICATIONS in it, and aborts
// it whatever the read came to.
func measure(ctx context.Context, records *holdrecord.Client, op *Operator, o options, stdout, stderr io.Writer) error {
	id, err := startHold(ctx, records, op, holdrecord.WorkflowMeasure, o.reason, stderr)
	if id == "" {
		return err
	}
	var m measurement
	if err == nil {
		fmt.Fprintf(stderr, "prepared hold %s (%s)\n", id, holdrecord.WorkflowMeasure)
		m, err = measureIn(ctx, records, op, id)
	}
	if err == nil {
		fmt.Fprintln(stdout, m.line())
	}
	return errors.Join(err, endMeasure(ctx, records, op, id, o.reason, stderr))
}

// measureIn runs the read as hold id's command, between its intent and its done or stop entry.
func measureIn(ctx context.Context, records *holdrecord.Client, op *Operator, id string) (measurement, error) {
	admitting, cancel := uninterrupted(ctx, recordWithin)
	defer cancel()
	if _, err := records.Admit(admitting, id, holdrecord.Request{Command: holdrecord.CommandMeasure}, map[string]string{"stream": bus.Stream}); err != nil {
		return measurement{}, err
	}
	m, err := readLargest(ctx, op, id, measureWithin)
	if err == nil {
		writing, cancel := uninterrupted(ctx, recordWithin)
		defer cancel()
		err = records.AppendDone(writing, id, holdrecord.CommandMeasure, m.outputs())
	}
	if err != nil {
		return measurement{}, appendStop(ctx, records, id, holdrecord.CommandMeasure, err)
	}
	return m, nil
}

// endMeasure aborts hold id, whether or not ctx has ended, unless the row is another hold's:
// startHold's move of it then never landed.
func endMeasure(ctx context.Context, records *holdrecord.Client, op *Operator, id, reason string, stderr io.Writer) error {
	ctx, cancel := uninterrupted(ctx, holdEndWithin)
	defer cancel()
	row, err := records.Row(ctx)
	if err == nil && row.HoldID != id {
		return nil
	}
	if err == nil {
		err = abort(ctx, records, op, nil, options{holdID: id, reason: reason}, stderr)
	}
	if err != nil {
		return fmt.Errorf("hold %s may still be prepared, which refuses no writer and keeps any other hold from beginning until `hold abort --hold %s` ends it: %w", id, id, err)
	}
	return nil
}

// readLargest reads the headers of every message ENVOY_NOTIFICATIONS held when the server made the
// read's consumer, on a connection of its own under the prepare grant. The consumer takes no
// acknowledgement and no flow control, which that grant cannot publish, so the server or the client
// can lose a delivery, and only a run of delivery sequences from 1 to that count is a whole read.
func readLargest(ctx context.Context, op *Operator, holdID string, within time.Duration) (measurement, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, within, fmt.Errorf("the read's %s limit passed", within))
	defer cancel()
	ctx, lost := context.WithCancelCause(ctx)
	defer lost(nil)
	nc, err := op.Connect(ctx)
	if err != nil {
		return measurement{}, unknownf(StepMeasure, err, "connect to the hub as the operator")
	}
	defer nc.Close()
	status := nc.StatusChanged(nats.DISCONNECTED, nats.RECONNECTING, nats.CLOSED)
	defer nc.RemoveStatusListener(status)
	go func() {
		select {
		case _, changed := <-status:
			if changed {
				lost(errors.New("the connection to the hub was lost"))
			}
		case <-ctx.Done():
		}
	}()

	inbox, err := nc.SubscribeSync(nc.NewInbox())
	if err != nil {
		return measurement{}, unknownf(StepMeasure, err, "subscribe the read's inbox")
	}
	name := "hold-measure-" + holdID
	var made nats.ConsumerInfo
	if err := streams.Request(ctx, nc, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name, map[string]any{
		"stream_name": bus.Stream,
		"action":      "create",
		"config": nats.ConsumerConfig{Name: name, DeliverSubject: inbox.Subject, DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckNonePolicy,
			HeadersOnly: true, RateLimit: measureRate, InactiveThreshold: measureConsumerIdle, Replicas: 1, MemoryStorage: true},
	}, &made); err != nil {
		err = endedBy(ctx, err)
		// The server answers a publish outside the grant on the connection, never to the request.
		if refused := nc.LastError(); refused != nil {
			err = fmt.Errorf("%w (%v)", err, refused)
		}
		return measurement{}, unknownf(StepMeasure, err, "make consumer %s of %s", name, bus.Stream)
	}

	m := measurement{Messages: made.Delivered.Consumer + made.NumPending}
	for due := uint64(1); due <= m.Messages; due++ {
		seq, size, err := nextDelivery(ctx, inbox, due)
		if err != nil {
			return measurement{}, unknownf(StepMeasure, err, "read %d of %d messages of %s, to sequence %d, missing %d",
				due-1, m.Messages, bus.Stream, m.LastSeq, m.Messages-due+1)
		}
		if due == 1 {
			m.FirstSeq = seq
		}
		m.LastSeq = seq
		if due == 1 || size > m.LargestBytes {
			m.LargestBytes, m.LargestSeq = size, seq
		}
	}
	return m, nil
}

// endedBy is why ctx ended, or err while it has not.
func endedBy(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

// nextDelivery is the stream sequence and the counted size of the inbox's next message, which must be
// delivery due.
func nextDelivery(ctx context.Context, inbox *nats.Subscription, due uint64) (seq uint64, size int, err error) {
	msg, err := inbox.NextMsgWithContext(ctx)
	if err != nil {
		return 0, 0, endedBy(ctx, err)
	}
	meta, err := msg.Metadata()
	if err != nil {
		return 0, 0, fmt.Errorf("a message that is no delivery came where delivery %d was due: %w", due, err)
	}
	if meta.Sequence.Consumer != due {
		return 0, 0, fmt.Errorf("delivery %d came where delivery %d was due", meta.Sequence.Consumer, due)
	}
	size, sized := countedSize(msg)
	if !sized {
		return 0, 0, fmt.Errorf("delivery %d (sequence %d) has no %s", due, meta.Sequence.Stream, nats.MsgSize)
	}
	return meta.Sequence.Stream, size, nil
}

// bareHeader is the header block the server makes for a message stored with none, to carry the size
// line a headers-only consumer adds.
const bareHeader = "NATS/1.0\r\n\r\n"

// countedSize is the size max_msg_size counts of the stored message delivered as msg, its header
// block and its body, or false when msg names no body size. The server writes the size line last in
// the block, after any of the same name the message was stored with. nats.go keeps the block's
// length as it came only in Size, and encoding Header again could give another length.
func countedSize(msg *nats.Msg) (int, bool) {
	sizes := msg.Header[nats.MsgSize]
	if len(sizes) == 0 {
		return 0, false
	}
	added := sizes[len(sizes)-1]
	body, err := strconv.Atoi(added)
	if err != nil {
		return 0, false
	}
	header := msg.Size() - len(msg.Subject) - len(msg.Reply) - len(msg.Data) - len(nats.MsgSize+": "+added+"\r\n")
	if header == len(bareHeader) {
		header = 0
	}
	return header + body, true
}
