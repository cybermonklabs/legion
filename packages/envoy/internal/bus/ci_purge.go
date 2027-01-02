package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
)

const ciPurgeWait = 10 * time.Second

// CIPurgeOperator is the connection `envoy-dispatch ci-purge` makes as the deployment's operator,
// the BROKER_NATS_SERVICES entry of kind operator, under a writer hold: the held operator's grant
// (natsgrant.Operator of held) can read the CI copy stream's info, dispatch-ci's info, and the
// stream's stored messages, and can purge the copy stream. Outside a hold the operator can read
// only the two info endpoints. Dispatch's own user cannot purge the stream.
type CIPurgeOperator struct {
	conn    *nats.Conn
	js      nats.JetStreamContext
	refused context.Context
	release context.CancelCauseFunc
}

func ConnectCIPurgeOperator(urls []string, token, inboxPrefix string) (*CIPurgeOperator, error) {
	if len(urls) == 0 || strings.TrimSpace(token) == "" || inboxPrefix == "" {
		return nil, errors.New("NATS URLs, the operator's token and the operator's inbox prefix are required")
	}
	refused, refuse := context.WithCancelCause(context.Background())
	conn, err := natsconn.Connect(strings.Join(urls, ","),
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

func (o *CIPurgeOperator) Close() {
	o.conn.Close()
	o.release(nil)
}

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

func (o *CIPurgeOperator) failed(err error) error {
	if cause := context.Cause(o.refused); errors.Is(cause, nats.ErrPermissionViolation) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

type CIPurgeGap struct {
	First, Last uint64
	From        time.Time
}

type CIPurgePlan struct {
	Epoch           int64
	Cutoff          uint64
	At              time.Time
	ConsumerCreated time.Time
	Gap             *CIPurgeGap
}

// InspectCIPurge reads the CI copy stream and dispatch-ci, and plans one gap from the first stored
// copy above the consumer's acknowledgement floor to the purge's last sequence. Every such copy
// counts as possibly unread because NATS reports no IDs of messages acknowledged out of order.
// It sends one stored-message get regardless of backlog. A cutoff of zero asks for every copy
// present at the stream's read.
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
	consumer, err := o.js.ConsumerInfo(cievidence.CopiesStream, cievidence.CopiesDurable, nats.Context(readCtx))
	eventline.APIError("CIPurgeOperator.InspectCIPurge", "CONSUMER.INFO", err)
	cancel()
	if err != nil {
		return CIPurgePlan{}, fmt.Errorf("read dispatch-ci consumer: %w", o.failed(err))
	}
	if !hasCICopyFilter(&consumer.Config) {
		return CIPurgePlan{}, fmt.Errorf("dispatch-ci does not filter %s", cievidence.CopiesSubjects)
	}
	plan := CIPurgePlan{Epoch: stream.Epoch, Cutoff: cutoff, At: stream.Now, ConsumerCreated: consumer.Created}
	if consumer.AckFloor.Stream >= cutoff-1 {
		return plan, nil
	}
	first, found, err := o.nextCIPurgeMessage(ctx, consumer.AckFloor.Stream+1)
	if err != nil {
		return CIPurgePlan{}, err
	}
	if !found || first.Seq >= cutoff {
		return plan, nil
	}
	if first.Seq <= consumer.AckFloor.Stream || first.Time.IsZero() {
		return CIPurgePlan{}, errors.New("invalid stream message response")
	}
	plan.Gap = &CIPurgeGap{First: first.Seq, Last: cutoff - 1, From: first.Time}
	return plan, nil
}

func hasCICopyFilter(config *nats.ConsumerConfig) bool {
	return config.FilterSubject == cievidence.CopiesSubjects && len(config.FilterSubjects) == 0
}

type ciPurgeStream struct {
	Epoch             int64
	FirstSeq, LastSeq uint64
	Now               time.Time
}

func (o *CIPurgeOperator) streamInfo(ctx context.Context) (ciPurgeStream, error) {
	readCtx, cancel := o.request(ctx)
	defer cancel()
	reply, err := o.conn.RequestWithContext(readCtx, "$JS.API.STREAM.INFO."+cievidence.CopiesStream, nil)
	if err != nil {
		return ciPurgeStream{}, fmt.Errorf("read stream: %w", o.failed(err))
	}
	var response struct {
		Created time.Time `json:"created"`
		Now     time.Time `json:"ts"`
		Config  struct {
			Name string `json:"name"`
		} `json:"config"`
		State struct {
			FirstSeq uint64 `json:"first_seq"`
			LastSeq  uint64 `json:"last_seq"`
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
	if err := RefuseOtherStream(cievidence.CopiesStream, response.Config.Name); err != nil {
		return ciPurgeStream{}, fmt.Errorf("read stream: %w", err)
	}
	if response.Now.IsZero() {
		return ciPurgeStream{}, errors.New("read stream: the server's answer carries no time")
	}
	return ciPurgeStream{Epoch: StreamEpoch(response.Created), FirstSeq: response.State.FirstSeq, LastSeq: response.State.LastSeq, Now: response.Now.UTC()}, nil
}

// RecheckCIPurgeGap reads the CI copy stream again before the command writes the plan's gap, and
// refuses where the gap no longer starts at a stored copy: the stream was replaced, or copies of
// the gap left it after inspection, which the CI intake records as its own finding.
func (o *CIPurgeOperator) RecheckCIPurgeGap(ctx context.Context, plan CIPurgePlan) error {
	stream, err := o.streamInfo(ctx)
	if err != nil {
		return err
	}
	if stream.Epoch != plan.Epoch {
		return errors.New("CI copy stream was replaced after inspection")
	}
	if plan.Gap != nil && stream.FirstSeq > plan.Gap.First {
		return fmt.Errorf("copies %d..%d left the stream after inspection", plan.Gap.First, min(stream.FirstSeq-1, plan.Gap.Last))
	}
	return nil
}

type ciPurgeMessage struct {
	Seq  uint64    `json:"seq"`
	Time time.Time `json:"time"`
}

func (o *CIPurgeOperator) nextCIPurgeMessage(ctx context.Context, seq uint64) (ciPurgeMessage, bool, error) {
	body, err := json.Marshal(struct {
		Seq      uint64 `json:"seq"`
		Next     string `json:"next_by_subj"`
		NoHeader bool   `json:"no_hdr"`
	}{seq, cievidence.CopiesSubjects, true})
	if err != nil {
		return ciPurgeMessage{}, false, err
	}
	readCtx, cancel := o.request(ctx)
	defer cancel()
	reply, err := o.conn.RequestWithContext(readCtx, "$JS.API.STREAM.MSG.GET."+cievidence.CopiesStream, body)
	if err != nil {
		return ciPurgeMessage{}, false, fmt.Errorf("read pending messages: %w", o.failed(err))
	}
	var response struct {
		Message *struct {
			ciPurgeMessage
			Subject string `json:"subject"`
		} `json:"message"`
		Error *jetstream.APIError `json:"error"`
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
	if err := RefuseOutside(cievidence.CopiesSubjects, response.Message.Subject); err != nil {
		return ciPurgeMessage{}, false, fmt.Errorf("read pending messages: %w", err)
	}
	return response.Message.ciPurgeMessage, true, nil
}

// PurgeCIThrough deletes only CI copies below the inspected exclusive cutoff.
func (o *CIPurgeOperator) PurgeCIThrough(ctx context.Context, cutoff uint64) error {
	purgeCtx, cancel := o.request(ctx)
	defer cancel()
	err := o.js.PurgeStream(cievidence.CopiesStream, &nats.StreamPurgeRequest{Sequence: cutoff}, nats.Context(purgeCtx))
	eventline.APIError("CIPurgeOperator.PurgeCIThrough", "STREAM.PURGE", err)
	if err != nil {
		return o.failed(err)
	}
	return nil
}

func (o *CIPurgeOperator) CheckCIPurgePlan(ctx context.Context, plan CIPurgePlan) error {
	readCtx, cancel := o.request(ctx)
	info, err := o.js.StreamInfo(cievidence.CopiesStream, nats.Context(readCtx))
	eventline.APIError("CIPurgeOperator.CheckCIPurgePlan", "STREAM.INFO", err)
	cancel()
	if err != nil {
		return fmt.Errorf("recheck stream: %w", o.failed(err))
	}
	if StreamEpoch(info.Created) != plan.Epoch {
		return errors.New("CI copy stream was replaced during inspection")
	}
	readCtx, cancel = o.request(ctx)
	consumer, err := o.js.ConsumerInfo(cievidence.CopiesStream, cievidence.CopiesDurable, nats.Context(readCtx))
	eventline.APIError("CIPurgeOperator.CheckCIPurgePlan", "CONSUMER.INFO", err)
	cancel()
	if err != nil {
		return fmt.Errorf("recheck dispatch-ci consumer: %w", o.failed(err))
	}
	if !consumer.Created.Equal(plan.ConsumerCreated) || !hasCICopyFilter(&consumer.Config) {
		return errors.New("dispatch-ci was replaced or its filters changed during inspection")
	}
	return nil
}
