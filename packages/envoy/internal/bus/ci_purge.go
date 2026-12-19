package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// CIPurgeOperator is a separate operator connection. Dispatch's own connection does not purge.
type CIPurgeOperator struct {
	conn *nats.Conn
	js nats.JetStreamContext
}

// ConnectCIPurgeOperator opens a connection using the operator's credentials file.
func ConnectCIPurgeOperator(urls []string, creds string) (*CIPurgeOperator, error) {
	if len(urls) == 0 || strings.TrimSpace(creds) == "" {
		return nil, errors.New("NATS URLs and operator credentials are required")
	}
	conn, err := nats.Connect(strings.Join(urls, ","), nats.UserCredentials(creds), nats.Name("envoy-dispatch-ci-purge"), nats.NoReconnect(), nats.Timeout(5*time.Second))
	if err != nil { return nil, fmt.Errorf("connect operator: %w", err) }
	js, err := conn.JetStream()
	if err != nil { conn.Close(); return nil, err }
	return &CIPurgeOperator{conn: conn, js: js}, nil
}

func (o *CIPurgeOperator) Close() { o.conn.Close() }

// CIPurgeRange is a contiguous range of messages that may still be pending, and its oldest time.
type CIPurgeRange struct {
	First, Last uint64
	From time.Time
}

// CIPurgePlan bounds the purge to the last sequence read before the consumer was inspected.
type CIPurgePlan struct {
	Epoch int64
	Cutoff uint64 // exclusive
	At time.Time
	ConsumerCreated time.Time
	Filters []string
	Ranges []CIPurgeRange
}

// InspectCIPurge reads the real durable's filters and conservatively includes every stored matching
// message above its acknowledgement floor. NATS does not expose out-of-order acknowledgement IDs.
// A sequence cutoff of zero asks for all messages present at the initial stream reading.
func (o *CIPurgeOperator) InspectCIPurge(ctx context.Context, cutoff uint64) (CIPurgePlan, error) {
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	info, err := o.js.StreamInfo(Stream, nats.Context(readCtx))
	cancel()
	if err != nil { return CIPurgePlan{}, fmt.Errorf("read stream: %w", err) }
	if info.State.LastSeq == math.MaxUint64 { return CIPurgePlan{}, errors.New("stream sequence cannot be bounded") }
	bound := info.State.LastSeq + 1
	if cutoff == 0 || cutoff > bound { cutoff = bound }
	readCtx, cancel = context.WithTimeout(ctx, 10*time.Second)
	consumer, err := o.js.ConsumerInfo(Stream, "dispatch-ci", nats.Context(readCtx))
	cancel()
	if err != nil { return CIPurgePlan{}, fmt.Errorf("read dispatch-ci consumer: %w", err) }
	filters := slices.Clone(consumer.Config.FilterSubjects)
	if consumer.Config.FilterSubject != "" { filters = append(filters, consumer.Config.FilterSubject) }
	if len(filters) == 0 { return CIPurgePlan{}, errors.New("dispatch-ci has no subject filters") }
	plan := CIPurgePlan{Epoch: StreamEpoch(info.Created), Cutoff: cutoff, At: time.Now().UTC(), ConsumerCreated: consumer.Created, Filters: filters}
	if consumer.NumPending == 0 && consumer.NumAckPending == 0 { return plan, nil }
	messages := make(map[uint64]time.Time)
	for _, filter := range filters {
		for seq := consumer.AckFloor.Stream + 1; seq < cutoff; {
			message, found, err := o.nextCIPurgeMessage(ctx, filter, seq)
			if err != nil { return CIPurgePlan{}, err }
			if !found || message.Seq >= cutoff { break }
			if message.Seq < seq || message.Time.IsZero() { return CIPurgePlan{}, errors.New("invalid stream message response") }
			messages[message.Seq] = message.Time
			seq = message.Seq + 1
		}
	}
	seqs := make([]uint64, 0, len(messages))
	for seq := range messages { seqs = append(seqs, seq) }
	slices.Sort(seqs)
	for _, seq := range seqs {
		n := len(plan.Ranges)
		if n > 0 && plan.Ranges[n-1].Last+1 == seq {
			plan.Ranges[n-1].Last = seq
			if messages[seq].Before(plan.Ranges[n-1].From) { plan.Ranges[n-1].From = messages[seq] }
		} else {
			plan.Ranges = append(plan.Ranges, CIPurgeRange{First: seq, Last: seq, From: messages[seq]})
		}
	}
	return plan, nil
}

type ciPurgeMessage struct { Seq uint64 `json:"seq"`; Time time.Time `json:"time"` }

func (o *CIPurgeOperator) nextCIPurgeMessage(ctx context.Context, filter string, seq uint64) (ciPurgeMessage, bool, error) {
	body, err := json.Marshal(struct { Seq uint64 `json:"seq"`; Next string `json:"next_by_subj"`; NoHeader bool `json:"no_hdr"` }{seq, filter, true})
	if err != nil { return ciPurgeMessage{}, false, err }
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	reply, err := o.conn.RequestWithContext(readCtx, "$JS.API.STREAM.MSG.GET."+Stream, body)
	if err != nil { return ciPurgeMessage{}, false, fmt.Errorf("read pending messages: %w", err) }
	var response struct { Message *ciPurgeMessage `json:"message"`; Error *jetstream.APIError `json:"error"` }
	if err := json.Unmarshal(reply.Data, &response); err != nil { return ciPurgeMessage{}, false, err }
	if response.Error != nil {
		if response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound { return ciPurgeMessage{}, false, nil }
		return ciPurgeMessage{}, false, fmt.Errorf("read pending messages: %w", response.Error)
	}
	if response.Message == nil { return ciPurgeMessage{}, false, errors.New("stream message response has no message") }
	return *response.Message, true, nil
}

// PurgeCIThrough deletes only messages below the inspected exclusive cutoff.
func (o *CIPurgeOperator) PurgeCIThrough(ctx context.Context, cutoff uint64) error {
	purgeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return o.js.PurgeStream(Stream, &nats.StreamPurgeRequest{Sequence: cutoff}, nats.Context(purgeCtx))
}

// CheckCIPurgePlan catches replacement or reconfiguration before the purge request. The check and
// purge are not atomic, so operators must not replace the stream or change the consumer meanwhile.
func (o *CIPurgeOperator) CheckCIPurgePlan(ctx context.Context, plan CIPurgePlan) error {
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	info, err := o.js.StreamInfo(Stream, nats.Context(readCtx))
	cancel()
	if err != nil { return fmt.Errorf("recheck stream: %w", err) }
	if StreamEpoch(info.Created) != plan.Epoch { return errors.New("notification stream was replaced during inspection") }
	readCtx, cancel = context.WithTimeout(ctx, 10*time.Second)
	consumer, err := o.js.ConsumerInfo(Stream, "dispatch-ci", nats.Context(readCtx))
	cancel()
	if err != nil { return fmt.Errorf("recheck dispatch-ci consumer: %w", err) }
	filters := slices.Clone(consumer.Config.FilterSubjects)
	if consumer.Config.FilterSubject != "" { filters = append(filters, consumer.Config.FilterSubject) }
	if !consumer.Created.Equal(plan.ConsumerCreated) || !slices.Equal(filters, plan.Filters) {
		return errors.New("dispatch-ci was replaced or its filters changed during inspection")
	}
	return nil
}
