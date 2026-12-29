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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
)

// DispatchCIDurable is the provisioned durable on the dedicated copy stream. The combined
// notification-stream fixture uses the same broker durable name on its own stream.
const DispatchCIDurable = "dispatch-ci"

// DispatchCICopiesPosition is the dedicated copy intake's database position key and hold suffix.
// It differs from the combined intake's key so both versions can run during a rollout.
const DispatchCICopiesPosition = "dispatch-ci-copies"

const DispatchCINotificationsDurable = cievidence.NotificationsDurable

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

var ErrStreamAbsent = errors.New("bus: the hub holds no " + Stream + " stream")

var ErrDurableExists = errors.New("bus: the stream holds the durable already")

func (c *Client) CreateCIDurable(ctx context.Context, want nats.ConsumerConfig) error {
	return c.createDurableOn(ctx, Stream, want, ErrStreamAbsent)
}

func (c *Client) createDurableOn(ctx context.Context, stream string, want nats.ConsumerConfig, absent error) error {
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
	}{Stream: stream, Config: &config, Action: "create"})
	if err != nil {
		return err
	}
	reply, err := c.requestConfirmed(ctx, "$JS.API.CONSUMER.CREATE."+stream+"."+want.Durable, request)
	if err != nil {
		return err
	}
	var response struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return fmt.Errorf("bus: read the answer to the create of %s's %s: %w", stream, want.Durable, err)
	}
	if response.Error != nil {
		eventline.APIErrorCode("Client.CreateCIDurable", "CONSUMER.CREATE", int(response.Error.ErrorCode))
	}
	switch {
	case response.Error == nil:
		return nil
	case response.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return absent
	case response.Error.ErrorCode == jetstream.JSErrCodeConsumerExists, response.Error.ErrorCode == jetstream.JSErrCodeConsumerNameExists:
		return fmt.Errorf("%w: %w", ErrDurableExists, response.Error)
	}
	return fmt.Errorf("bus: create %s's %s: %w", stream, want.Durable, response.Error)
}

// UpdateCIDurable updates an existing notification consumer without recreating it.
func (c *Client) UpdateCIDurable(ctx context.Context, config nats.ConsumerConfig) (*nats.ConsumerInfo, error) {
	info, err := c.JS().UpdateConsumer(Stream, &config, nats.Context(ctx))
	eventline.APIError("Client.UpdateCIDurable", "CONSUMER.CREATE", err)
	return info, err
}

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
