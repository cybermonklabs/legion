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

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/natscred"
)

// ciPurgeWait bounds each request a CIPurgeOperator sends.
const ciPurgeWait = 10 * time.Second

// CIPurgeOperator is the connection `envoy-dispatch ci-purge` makes as the deployment's operator,
// the BROKER_NATS_SERVICES entry of kind operator, under a writer hold: the held operator's grant
// (natsgrant.Operator of held) holds the four subjects it sends on, the notification stream's info,
// dispatch-ci's info, the stream's stored-message get and its purge, and released's holds neither
// of the last two. Dispatch's own user holds no purge of the stream.
type CIPurgeOperator struct {
	conn *nats.Conn
	js   nats.JetStreamContext
	// refused ends, its cause the server's refusal, at the first permissions violation the server
	// reports on conn: the server answers a request the grant refuses with that violation and no
	// reply, so each request ends with it (request) rather than at ciPurgeWait.
	refused context.Context
	release context.CancelCauseFunc
}

// ConnectCIPurgeOperator connects to urls as the deployment's operator: CONNECT user
// natscred.ServiceUser with token, the operator's platform identity token, as its password, which
// the hub's auth service answers with the operator's grant, and every reply under inboxPrefix, the
// one prefix that grant subscribes (natsgrant.OperatorInbox, which this package cannot import,
// since natsgrant imports it).
func ConnectCIPurgeOperator(urls []string, token, inboxPrefix string) (*CIPurgeOperator, error) {
	if len(urls) == 0 || strings.TrimSpace(token) == "" || inboxPrefix == "" {
		return nil, errors.New("NATS URLs, the operator's token and the operator's inbox prefix are required")
	}
	refused, refuse := context.WithCancelCause(context.Background())
	conn, err := nats.Connect(strings.Join(urls, ","),
		nats.UserInfo(natscred.ServiceUser, token), nats.CustomInboxPrefix(inboxPrefix),
		nats.Name("envoy-dispatch-ci-purge"), nats.NoReconnect(), nats.Timeout(5*time.Second),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrPermissionViolation) {
				refuse(err)
			}
		}))
	if err != nil {
		refuse(nil)
		return nil, fmt.Errorf("connect operator: %w", err)
	}
	js, err := conn.JetStream()
	if err != nil {
		conn.Close()
		refuse(nil)
		return nil, err
	}
	return &CIPurgeOperator{conn: conn, js: js, refused: refused, release: refuse}, nil
}

// Close closes the operator's connection.
func (o *CIPurgeOperator) Close() {
	o.conn.Close()
	o.release(nil)
}

// request is ctx bounded by ciPurgeWait and ended, with the server's refusal as its cause, at the
// connection's first permissions violation.
func (o *CIPurgeOperator) request(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancelWait := context.WithTimeout(ctx, ciPurgeWait)
	ended, end := context.WithCancelCause(bounded)
	stop := context.AfterFunc(o.refused, func() { end(context.Cause(o.refused)) })
	return ended, func() {
		stop()
		end(nil)
		cancelWait()
	}
}

// failed is err, led by the server's refusal when the server has reported a permissions violation
// on the connection.
func (o *CIPurgeOperator) failed(err error) error {
	if cause := context.Cause(o.refused); errors.Is(cause, nats.ErrPermissionViolation) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

// CIPurgeGap is the span a purge may remove unread: from the first CI message above dispatch-ci's
// acknowledgement floor to the last sequence the purge removes, with that first message's publish
// time.
type CIPurgeGap struct {
	First, Last uint64
	From        time.Time
}

// CIPurgePlan bounds the purge to the last sequence read before the consumer was inspected. At is
// the server's time at that read; Gap is nil when no CI message above the floor lies below Cutoff.
type CIPurgePlan struct {
	Epoch           int64
	Cutoff          uint64 // exclusive
	At              time.Time
	ConsumerCreated time.Time
	Filters         []string
	Gap             *CIPurgeGap
}

// InspectCIPurge reads the stream and dispatch-ci, and plans one gap from the first stored message
// under dispatch-ci's filters above its acknowledgement floor to the purge's last sequence. Every
// such message counts as possibly unread, since NATS reports no ids of messages acknowledged out of
// order. It sends one stored-message get per filter, whatever the backlog. A cutoff of zero asks
// for every message present at the stream's read.
func (o *CIPurgeOperator) InspectCIPurge(ctx context.Context, cutoff uint64) (CIPurgePlan, error) {
	stream, err := o.streamInfo(ctx)
	if err != nil {
		return CIPurgePlan{}, err
	}
	if stream.LastSeq == math.MaxUint64 {
		return CIPurgePlan{}, errors.New("stream sequence cannot be bounded")
	}
	bound := stream.LastSeq + 1
	if cutoff == 0 || cutoff > bound {
		cutoff = bound
	}
	readCtx, cancel := o.request(ctx)
	consumer, err := o.js.ConsumerInfo(Stream, DispatchCIDurable, nats.Context(readCtx))
	eventline.APIError("CIPurgeOperator.InspectCIPurge", "CONSUMER.INFO", err)
	cancel()
	if err != nil {
		return CIPurgePlan{}, fmt.Errorf("read dispatch-ci consumer: %w", o.failed(err))
	}
	filters := slices.Clone(consumer.Config.FilterSubjects)
	if consumer.Config.FilterSubject != "" {
		filters = append(filters, consumer.Config.FilterSubject)
	}
	if len(filters) == 0 {
		return CIPurgePlan{}, errors.New("dispatch-ci has no subject filters")
	}
	plan := CIPurgePlan{Epoch: stream.Epoch, Cutoff: cutoff, At: stream.Now, ConsumerCreated: consumer.Created, Filters: filters}
	if consumer.NumPending == 0 && consumer.NumAckPending == 0 {
		return plan, nil
	}
	var first ciPurgeMessage
	for _, filter := range filters {
		message, found, err := o.nextCIPurgeMessage(ctx, filter, consumer.AckFloor.Stream+1)
		if err != nil {
			return CIPurgePlan{}, err
		}
		if !found || message.Seq >= cutoff {
			continue
		}
		if message.Seq <= consumer.AckFloor.Stream || message.Time.IsZero() {
			return CIPurgePlan{}, errors.New("invalid stream message response")
		}
		if first.Seq == 0 || message.Seq < first.Seq {
			first = message
		}
	}
	if first.Seq != 0 {
		plan.Gap = &CIPurgeGap{First: first.Seq, Last: cutoff - 1, From: first.Time}
	}
	return plan, nil
}

// ciPurgeStream is what InspectCIPurge reads of the stream: its epoch, last sequence and the
// server's time.
type ciPurgeStream struct {
	Epoch   int64
	LastSeq uint64
	Now     time.Time
}

// streamInfo reads the stream's STREAM.INFO, whose `ts` is the server's time, so the gap's times
// come from the clock the intake's gap watch reads, not this machine's.
func (o *CIPurgeOperator) streamInfo(ctx context.Context) (ciPurgeStream, error) {
	readCtx, cancel := o.request(ctx)
	defer cancel()
	reply, err := o.conn.RequestWithContext(readCtx, "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		return ciPurgeStream{}, fmt.Errorf("read stream: %w", o.failed(err))
	}
	var response struct {
		Created time.Time `json:"created"`
		Now     time.Time `json:"ts"`
		State   struct {
			LastSeq uint64 `json:"last_seq"`
		} `json:"state"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return ciPurgeStream{}, fmt.Errorf("read stream: %w", err)
	}
	if response.Error != nil {
		eventline.APIErrorCode("CIPurgeOperator.streamInfo", "STREAM.INFO", int(response.Error.ErrorCode))
		return ciPurgeStream{}, fmt.Errorf("read stream: %w", response.Error)
	}
	if response.Now.IsZero() {
		return ciPurgeStream{}, errors.New("read stream: the server's answer carries no time")
	}
	return ciPurgeStream{Epoch: StreamEpoch(response.Created), LastSeq: response.State.LastSeq, Now: response.Now.UTC()}, nil
}

type ciPurgeMessage struct {
	Seq  uint64    `json:"seq"`
	Time time.Time `json:"time"`
}

func (o *CIPurgeOperator) nextCIPurgeMessage(ctx context.Context, filter string, seq uint64) (ciPurgeMessage, bool, error) {
	body, err := json.Marshal(struct {
		Seq      uint64 `json:"seq"`
		Next     string `json:"next_by_subj"`
		NoHeader bool   `json:"no_hdr"`
	}{seq, filter, true})
	if err != nil {
		return ciPurgeMessage{}, false, err
	}
	readCtx, cancel := o.request(ctx)
	defer cancel()
	reply, err := o.conn.RequestWithContext(readCtx, "$JS.API.STREAM.MSG.GET."+Stream, body)
	if err != nil {
		return ciPurgeMessage{}, false, fmt.Errorf("read pending messages: %w", o.failed(err))
	}
	var response struct {
		Message *ciPurgeMessage     `json:"message"`
		Error   *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return ciPurgeMessage{}, false, err
	}
	if response.Error != nil {
		eventline.APIErrorCode("CIPurgeOperator.nextCIPurgeMessage", "STREAM.MSG.GET", int(response.Error.ErrorCode))
		if response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return ciPurgeMessage{}, false, nil
		}
		return ciPurgeMessage{}, false, fmt.Errorf("read pending messages: %w", response.Error)
	}
	if response.Message == nil {
		return ciPurgeMessage{}, false, errors.New("stream message response has no message")
	}
	return *response.Message, true, nil
}

// PurgeCIThrough deletes only messages below the inspected exclusive cutoff.
func (o *CIPurgeOperator) PurgeCIThrough(ctx context.Context, cutoff uint64) error {
	purgeCtx, cancel := o.request(ctx)
	defer cancel()
	err := o.js.PurgeStream(Stream, &nats.StreamPurgeRequest{Sequence: cutoff}, nats.Context(purgeCtx))
	eventline.APIError("CIPurgeOperator.PurgeCIThrough", "STREAM.PURGE", err)
	if err != nil {
		return o.failed(err)
	}
	return nil
}

// CheckCIPurgePlan catches replacement or reconfiguration before the purge request. The check and
// purge are not atomic, so operators must not replace the stream or change the consumer meanwhile.
func (o *CIPurgeOperator) CheckCIPurgePlan(ctx context.Context, plan CIPurgePlan) error {
	readCtx, cancel := o.request(ctx)
	info, err := o.js.StreamInfo(Stream, nats.Context(readCtx))
	eventline.APIError("CIPurgeOperator.CheckCIPurgePlan", "STREAM.INFO", err)
	cancel()
	if err != nil {
		return fmt.Errorf("recheck stream: %w", o.failed(err))
	}
	if StreamEpoch(info.Created) != plan.Epoch {
		return errors.New("notification stream was replaced during inspection")
	}
	readCtx, cancel = o.request(ctx)
	consumer, err := o.js.ConsumerInfo(Stream, DispatchCIDurable, nats.Context(readCtx))
	eventline.APIError("CIPurgeOperator.CheckCIPurgePlan", "CONSUMER.INFO", err)
	cancel()
	if err != nil {
		return fmt.Errorf("recheck dispatch-ci consumer: %w", o.failed(err))
	}
	filters := slices.Clone(consumer.Config.FilterSubjects)
	if consumer.Config.FilterSubject != "" {
		filters = append(filters, consumer.Config.FilterSubject)
	}
	if !consumer.Created.Equal(plan.ConsumerCreated) || !slices.Equal(filters, plan.Filters) {
		return errors.New("dispatch-ci was replaced or its filters changed during inspection")
	}
	return nil
}
