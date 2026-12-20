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

// CIPurgeRange is a contiguous range of messages that may still be pending, and its oldest time.
type CIPurgeRange struct {
	First, Last uint64
	From        time.Time
}

// CIPurgePlan bounds the purge to the last sequence read before the consumer was inspected.
type CIPurgePlan struct {
	Epoch           int64
	Cutoff          uint64 // exclusive
	At              time.Time
	ConsumerCreated time.Time
	Filters         []string
	Ranges          []CIPurgeRange
}

// InspectCIPurge reads the real durable's filters and conservatively includes every stored matching
// message above its acknowledgement floor. NATS does not expose out-of-order acknowledgement IDs.
// A sequence cutoff of zero asks for all messages present at the initial stream reading.
func (o *CIPurgeOperator) InspectCIPurge(ctx context.Context, cutoff uint64) (CIPurgePlan, error) {
	readCtx, cancel := o.request(ctx)
	info, err := o.js.StreamInfo(Stream, nats.Context(readCtx))
	cancel()
	if err != nil {
		return CIPurgePlan{}, fmt.Errorf("read stream: %w", o.failed(err))
	}
	if info.State.LastSeq == math.MaxUint64 {
		return CIPurgePlan{}, errors.New("stream sequence cannot be bounded")
	}
	bound := info.State.LastSeq + 1
	if cutoff == 0 || cutoff > bound {
		cutoff = bound
	}
	readCtx, cancel = o.request(ctx)
	consumer, err := o.js.ConsumerInfo(Stream, DispatchCIDurable, nats.Context(readCtx))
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
	plan := CIPurgePlan{Epoch: StreamEpoch(info.Created), Cutoff: cutoff, At: time.Now().UTC(), ConsumerCreated: consumer.Created, Filters: filters}
	if consumer.NumPending == 0 && consumer.NumAckPending == 0 {
		return plan, nil
	}
	messages := make(map[uint64]time.Time)
	for _, filter := range filters {
		for seq := consumer.AckFloor.Stream + 1; seq < cutoff; {
			message, found, err := o.nextCIPurgeMessage(ctx, filter, seq)
			if err != nil {
				return CIPurgePlan{}, err
			}
			if !found || message.Seq >= cutoff {
				break
			}
			if message.Seq < seq || message.Time.IsZero() {
				return CIPurgePlan{}, errors.New("invalid stream message response")
			}
			messages[message.Seq] = message.Time
			seq = message.Seq + 1
		}
	}
	seqs := make([]uint64, 0, len(messages))
	for seq := range messages {
		seqs = append(seqs, seq)
	}
	slices.Sort(seqs)
	for _, seq := range seqs {
		n := len(plan.Ranges)
		if n > 0 && plan.Ranges[n-1].Last+1 == seq {
			plan.Ranges[n-1].Last = seq
			if messages[seq].Before(plan.Ranges[n-1].From) {
				plan.Ranges[n-1].From = messages[seq]
			}
		} else {
			plan.Ranges = append(plan.Ranges, CIPurgeRange{First: seq, Last: seq, From: messages[seq]})
		}
	}
	return plan, nil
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
	if err := o.js.PurgeStream(Stream, &nats.StreamPurgeRequest{Sequence: cutoff}, nats.Context(purgeCtx)); err != nil {
		return o.failed(err)
	}
	return nil
}

// CheckCIPurgePlan catches replacement or reconfiguration before the purge request. The check and
// purge are not atomic, so operators must not replace the stream or change the consumer meanwhile.
func (o *CIPurgeOperator) CheckCIPurgePlan(ctx context.Context, plan CIPurgePlan) error {
	readCtx, cancel := o.request(ctx)
	info, err := o.js.StreamInfo(Stream, nats.Context(readCtx))
	cancel()
	if err != nil {
		return fmt.Errorf("recheck stream: %w", o.failed(err))
	}
	if StreamEpoch(info.Created) != plan.Epoch {
		return errors.New("notification stream was replaced during inspection")
	}
	readCtx, cancel = o.request(ctx)
	consumer, err := o.js.ConsumerInfo(Stream, DispatchCIDurable, nats.Context(readCtx))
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
