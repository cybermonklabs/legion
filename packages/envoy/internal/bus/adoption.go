package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
)

const (
	serverMaxWaiting = 512
	serverAckWait    = 30 * time.Second
	serverPinnedTTL  = 2 * time.Minute
)

func serverDefaulted(create jetstream.ConsumerConfig) jetstream.ConsumerConfig {
	if create.MaxDeliver == 0 || create.MaxDeliver < -1 {
		create.MaxDeliver = -1
	}
	if create.MaxAckPending < -1 {
		create.MaxAckPending = -1
	}
	create.MaxWaiting = max(create.MaxWaiting, 0)
	create.MaxRequestBatch = max(create.MaxRequestBatch, 0)
	create.MaxRequestExpires = max(create.MaxRequestExpires, 0)
	create.MaxRequestMaxBytes = max(create.MaxRequestMaxBytes, 0)
	create.IdleHeartbeat = max(create.IdleHeartbeat, 0)
	create.InactiveThreshold = max(create.InactiveThreshold, 0)
	create.PinnedTTL = max(create.PinnedTTL, 0)
	if create.DeliverSubject == "" && create.MaxWaiting == 0 {
		create.MaxWaiting = serverMaxWaiting
	}
	if create.AckWait == 0 && (create.AckPolicy == jetstream.AckExplicitPolicy || create.AckPolicy == jetstream.AckAllPolicy) {
		create.AckWait = serverAckWait
	}
	if len(create.BackOff) > 0 {
		create.AckWait = create.BackOff[0]
	}
	if create.PriorityPolicy == jetstream.PriorityPolicyPinned && create.PinnedTTL == 0 {
		create.PinnedTTL = serverPinnedTTL
	}
	return create
}

const serverMetadataPrefix = "_nats."

type consumerSetting int

const (
	settingName consumerSetting = iota
	settingStart
	settingFixed
	settingCorrected
)

var consumerSettings = map[string]consumerSetting{
	"durable_name": settingName,
	"name":         settingName,

	"deliver_policy": settingStart,
	"opt_start_seq":  settingStart,

	"opt_start_time":  settingFixed,
	"ack_policy":      settingFixed,
	"replay_policy":   settingFixed,
	"mem_storage":     settingFixed,
	"direct":          settingFixed,
	"sourcing":        settingFixed,
	"flow_control":    settingFixed,
	"idle_heartbeat":  settingFixed,
	"deliver_subject": settingFixed,
	"deliver_group":   settingFixed,
	"max_waiting":     settingFixed,
	"pause_until":     settingFixed,

	"description":        settingCorrected,
	"ack_wait":           settingCorrected,
	"max_deliver":        settingCorrected,
	"backoff":            settingCorrected,
	"filter_subject":     settingCorrected,
	"filter_subjects":    settingCorrected,
	"rate_limit_bps":     settingCorrected,
	"sample_freq":        settingCorrected,
	"max_ack_pending":    settingCorrected,
	"headers_only":       settingCorrected,
	"max_batch":          settingCorrected,
	"max_expires":        settingCorrected,
	"max_bytes":          settingCorrected,
	"inactive_threshold": settingCorrected,
	"num_replicas":       settingCorrected,
	"metadata":           settingCorrected,
	"priority_groups":    settingCorrected,
	"priority_policy":    settingCorrected,
	"priority_timeout":   settingCorrected,
}

func replyInbox(subject, inbox string) bool {
	token, ok := strings.CutPrefix(subject, inbox)
	return ok && token != "" && !strings.ContainsAny(token, ".*> ")
}

func (c *Client) replyInboxPrefix() string {
	return inboxPrefix(c.Connection()) + "."
}

func (c *Client) adoptedInboxes() []string {
	inboxes := []string{c.replyInboxPrefix()}
	if c.adoptedInbox != "" {
		inboxes = append(inboxes, c.adoptedInbox+".")
	}
	return inboxes
}

// OwnInbox is subject where it is a reply inbox under the connection's own prefix, and a new inbox of
// the connection otherwise.
func (c *Client) OwnInbox(subject string) string {
	if replyInbox(subject, c.replyInboxPrefix()) {
		return subject
	}
	return c.NewInbox()
}

func (c *Client) ConsumerAdoptable(ctx context.Context, name string, create jetstream.ConsumerConfig) error {
	var response struct {
		Config map[string]json.RawMessage `json:"config"`
		Error  *jetstream.APIError        `json:"error"`
	}
	if err := c.consumerRequest(ctx, consumerAPI("INFO", name), nil, &response); err != nil {
		return err
	}
	if response.Error != nil {
		eventline.APIErrorCode("Client.ConsumerAdoptable", "CONSUMER.INFO", int(response.Error.ErrorCode))
		return fmt.Errorf("bus: read consumer %s: %w", name, response.Error)
	}
	why, err := adoptionRefusals(response.Config, create, c.adoptedInboxes()...)
	if err != nil {
		return fmt.Errorf("bus: compare consumer %s with its family's create: %w", name, err)
	}
	if len(why) > 0 {
		return fmt.Errorf("%w: %s has %s, which its family's create never gives and no update changes", consumernames.ErrUnexpectedConsumer, name, strings.Join(why, ", "))
	}
	return nil
}

func adoptionRefusals(held map[string]json.RawMessage, create jetstream.ConsumerConfig, inboxes ...string) ([]string, error) {
	create = serverDefaulted(create)
	data, err := json.Marshal(create)
	if err != nil {
		return nil, err
	}
	var want map[string]json.RawMessage
	if err := json.Unmarshal(data, &want); err != nil {
		return nil, err
	}
	keys := slices.Collect(maps.Keys(held))
	for key := range want {
		if _, ok := held[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var why []string
	for _, key := range keys {
		setting, known := consumerSettings[key]
		switch {
		case !known:
			why = append(why, fmt.Sprintf("the setting %s %s, which this build does not know", key, shown(held[key])))
		case setting != settingFixed:
		case key == "deliver_subject":
			var subject string
			if !zero(held[key]) {
				if err := json.Unmarshal(held[key], &subject); err != nil {
					return nil, fmt.Errorf("its deliver_subject %s: %w", held[key], err)
				}
			}
			switch push := !zero(want[key]); {
			case push && !slices.ContainsFunc(inboxes, func(inbox string) bool { return replyInbox(subject, inbox) }):
				why = append(why, fmt.Sprintf("deliver_subject %s, not a reply inbox under %s", shown(held[key]), strings.Join(inboxes, " or ")))
			case !push && subject != "":
				why = append(why, fmt.Sprintf("deliver_subject %s, as a push consumer, not none", shown(held[key])))
			}
		case !sameSetting(held[key], want[key]):
			why = append(why, fmt.Sprintf("%s %s, not %s", key, shown(held[key]), shown(want[key])))
		}
	}
	return why, nil
}

func sameSetting(a, b json.RawMessage) bool {
	if zero(a) || zero(b) {
		return zero(a) && zero(b)
	}
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

func zero(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	switch v := v.(type) {
	case nil:
		return true
	case bool:
		return !v
	case float64:
		return v == 0
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

func shown(raw json.RawMessage) string {
	if zero(raw) {
		return "none"
	}
	return string(raw)
}

func CorrectedConfig(current, create jetstream.ConsumerConfig) (jetstream.ConsumerConfig, bool) {
	next := serverDefaulted(create)
	next.Name, next.Durable = current.Name, current.Durable
	next.DeliverPolicy, next.OptStartSeq = current.DeliverPolicy, current.OptStartSeq
	next.OptStartTime, next.AckPolicy, next.ReplayPolicy = current.OptStartTime, current.AckPolicy, current.ReplayPolicy
	next.MemoryStorage, next.FlowControl, next.IdleHeartbeat = current.MemoryStorage, current.FlowControl, current.IdleHeartbeat
	next.DeliverSubject, next.DeliverGroup, next.MaxWaiting = current.DeliverSubject, current.DeliverGroup, current.MaxWaiting
	next.PauseUntil = current.PauseUntil
	next.Metadata = maps.Clone(create.Metadata)
	for key, value := range current.Metadata {
		if strings.HasPrefix(key, serverMetadataPrefix) {
			if next.Metadata == nil {
				next.Metadata = map[string]string{}
			}
			next.Metadata[key] = value
		}
	}
	return next, !reflect.DeepEqual(next, current)
}

func (c *Client) ConsumerInfo(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	info, err := c.consumerInfo(ctx, name)
	var refused *jetstream.APIError
	if errors.As(err, &refused) {
		return nil, fmt.Errorf("bus: read consumer %s: %w", name, refused)
	}
	return info, err
}

func (c *Client) UpdateConsumer(ctx context.Context, config jetstream.ConsumerConfig) error {
	_, err := c.upsertConsumer(ctx, config.Durable, config, "update")
	var refused *jetstream.APIError
	if errors.As(err, &refused) {
		return fmt.Errorf("bus: update consumer %s: %w", config.Durable, refused)
	}
	return err
}
