package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
)

// DispatchCIDurable is the stream's durable pull consumer Dispatch's CI intake reads
// (internal/dispatch/delivery, ci_event_intake.go): the GitHub lane's CI copies of the kinds its CI
// record reads, and Dispatch's own repair messages (contracts.DispatchCIFilterSubjects). Dispatch
// owns it: the intake creates it under its hold when the stream has none of its name
// (CreateCIDurable), and binds one the hub holds as it is, naming at WARN each setting that differs
// from this build's declaration (CIDurableDifferences).
const DispatchCIDurable = "dispatch-ci"

// DispatchCIDurableConfig is Dispatch's CI durable as this build declares it: a pull consumer over
// contracts.DispatchCIFilterSubjects, with explicit acknowledgements, replayed at once, with no
// delivery limit and no inactivity threshold, so no message leaves the durable's pending set but by
// leaving the stream and the durable itself is never removed for being idle (the intake's gap check
// relies on both), at most 1,000 messages unacknowledged, 2 minutes for each acknowledgement, and no
// replica count of its own, so it keeps as many copies as the stream: W1-C's row for dispatch-ci.
// It starts at the stream's next message
// (DeliverNew), the start of a first creation; the intake creates a durable it lost again at the
// sequence after the one it last fetched (DeliverByStartSequence). Each call returns fresh values.
func DispatchCIDurableConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:        DispatchCIDurable,
		FilterSubjects: contracts.DispatchCIFilterSubjects(),
		AckPolicy:      nats.AckExplicitPolicy,
		DeliverPolicy:  nats.DeliverNewPolicy,
		ReplayPolicy:   nats.ReplayInstantPolicy,
		MaxDeliver:     -1,
		MaxAckPending:  1000,
		AckWait:        2 * time.Minute,
	}
}

// ErrStreamAbsent is CreateCIDurable's answer where the hub holds no notification stream: the
// listener creates it, and the caller waits for it.
var ErrStreamAbsent = errors.New("bus: the hub holds no " + Stream + " stream")

// ErrDurableExists is CreateCIDurable's answer where the stream holds a durable of want's name
// already, made by another process since the caller read it, with another configuration: the
// caller reads it again and binds it as it is.
var ErrDurableExists = errors.New("bus: the stream holds the durable already")

// CreateCIDurable creates the stream's durable want.Durable with want, within ctx's bound, on
// $JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.<durable>, the subject of a create of several
// filters, which Dispatch's grant holds. It carries the action create, so the server makes the
// durable when the stream has none of its name, answers with it when one of its name holds the same
// configuration, and refuses, changing nothing, when one holds another (ErrDurableExists). A stream
// the hub does not hold answers ErrStreamAbsent; any other refusal the server's
// *jetstream.APIError. The declaration goes over as its JSON, the API's configuration in both
// packages' types.
func (c *Client) CreateCIDurable(ctx context.Context, want nats.ConsumerConfig) error {
	body, err := json.Marshal(want)
	if err != nil {
		return err
	}
	var config jetstream.ConsumerConfig
	if err := json.Unmarshal(body, &config); err != nil {
		return err
	}
	request, err := json.Marshal(struct {
		Stream string                    `json:"stream_name"`
		Config *jetstream.ConsumerConfig `json:"config"`
		Action string                    `json:"action"`
	}{Stream: Stream, Config: &config, Action: "create"})
	if err != nil {
		return err
	}
	reply, err := c.requestConfirmed(ctx, "$JS.API.CONSUMER.CREATE."+Stream+"."+want.Durable, request)
	if err != nil {
		return err
	}
	var response struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return fmt.Errorf("bus: read the answer to the create of %s's %s: %w", Stream, want.Durable, err)
	}
	if response.Error != nil {
		eventline.APIErrorCode("Client.CreateCIDurable", "CONSUMER.CREATE", int(response.Error.ErrorCode))
	}
	switch {
	case response.Error == nil:
		return nil
	case response.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return ErrStreamAbsent
	case response.Error.ErrorCode == jetstream.JSErrCodeConsumerExists, response.Error.ErrorCode == jetstream.JSErrCodeConsumerNameExists:
		return fmt.Errorf("%w: %w", ErrDurableExists, response.Error)
	}
	return fmt.Errorf("bus: create %s's %s: %w", Stream, want.Durable, response.Error)
}

// UpdateCIDurable updates an existing notification consumer without recreating it.
func (c *Client) UpdateCIDurable(ctx context.Context, config nats.ConsumerConfig) (*nats.ConsumerInfo, error) {
	info, err := c.JS().UpdateConsumer(Stream, &config, nats.Context(ctx))
	eventline.APIError("Client.UpdateCIDurable", "CONSUMER.CREATE", err)
	return info, err
}

// CIDurableDifferences names, by its JSON key, each setting of deployed, the durable as the server
// reports it, that differs from want: its filters (in any order, whichever field holds them), deliver
// subject (a pull consumer has none), acknowledgement and replay policies, delivery limit,
// unacknowledged bound, acknowledgement wait, backoff and inactivity threshold. Its start (deliver
// policy and start sequence) is no part of it, since it is set once by the create that made the
// durable; nor are the settings the server fills in on its own (its metadata, the replica count a
// durable takes from its stream, the waiting-pull bound).
func CIDurableDifferences(deployed, want nats.ConsumerConfig) []string {
	filters := slices.Clone(deployed.FilterSubjects)
	if deployed.FilterSubject != "" {
		filters = append(filters, deployed.FilterSubject)
	}
	slices.Sort(filters)
	wanted := slices.Clone(want.FilterSubjects)
	if want.FilterSubject != "" {
		wanted = append(wanted, want.FilterSubject)
	}
	slices.Sort(wanted)
	var differs []string
	for _, setting := range []struct {
		name string
		same bool
	}{
		{"filter_subjects", slices.Equal(filters, wanted)},
		{"deliver_subject", deployed.DeliverSubject == want.DeliverSubject},
		{"ack_policy", deployed.AckPolicy == want.AckPolicy},
		{"replay_policy", deployed.ReplayPolicy == want.ReplayPolicy},
		{"max_deliver", deployed.MaxDeliver == want.MaxDeliver},
		{"max_ack_pending", deployed.MaxAckPending == want.MaxAckPending},
		{"ack_wait", deployed.AckWait == want.AckWait},
		{"backoff", slices.Equal(deployed.BackOff, want.BackOff)},
		{"inactive_threshold", deployed.InactiveThreshold == want.InactiveThreshold},
	} {
		if !setting.same {
			differs = append(differs, setting.name)
		}
	}
	return differs
}
