package core

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

type deliveryLiveEncoded struct {
	kind   string
	body   json.RawMessage
	fields map[string]deliveryLiveValue
	revs   DeliveryLiveRevs
}

type deliveryLiveValue struct {
	raw json.RawMessage
	rev string
}

func encodeDeliveryBody(kind string, body any) (deliveryLiveEncoded, time.Duration, error) {
	var revising time.Duration
	classes, ok := DeliveryLiveKinds[kind]
	if !ok {
		return deliveryLiveEncoded{}, revising, fmt.Errorf("delivery live: unknown view kind %q", kind)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return deliveryLiveEncoded{}, revising, fmt.Errorf("delivery live: encode %s body: %w", kind, err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return deliveryLiveEncoded{}, revising, fmt.Errorf("delivery live: read %s body: %w", kind, err)
	}
	encoded := deliveryLiveEncoded{
		kind:   kind,
		body:   raw,
		fields: make(map[string]deliveryLiveValue, len(classes.whole)),
		revs:   DeliveryLiveRevs{Fields: make(map[string]string, len(classes.whole))},
	}
	for name, excluded := range classes.whole {
		value, ok := top[name]
		if !ok {
			return deliveryLiveEncoded{}, revising, fmt.Errorf("delivery live: the %s body has no field %q", kind, name)
		}
		started := time.Now()
		rev, err := deliveryLiveRevisionWithout(value, excluded)
		revising += time.Since(started)
		if err != nil {
			return deliveryLiveEncoded{}, revising, fmt.Errorf("delivery live: %s.%s: %w", kind, name, err)
		}
		encoded.fields[name] = deliveryLiveValue{raw: value, rev: rev}
		encoded.revs.Fields[name] = rev
	}
	return encoded, revising, nil
}

func deliveryLiveRevisionWithout(value json.RawMessage, excluded []string) (string, error) {
	if len(excluded) == 0 {
		return deliveryLiveRevision(value), nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(value, &object); err != nil {
		return "", err
	}
	for _, name := range excluded {
		delete(object, name)
	}
	kept, err := json.Marshal(object)
	if err != nil {
		return "", err
	}
	return deliveryLiveRevision(kept), nil
}

func (e deliveryLiveEncoded) snapshot(sub string, seq int64, changedAt *time.Time) DeliveryLiveSnapshot {
	return DeliveryLiveSnapshot{
		Type: "snapshot", Sub: sub, Seq: strconv.FormatInt(seq, 10), ChangedAt: changedAt,
		Body: e.body, Revs: e.revs,
	}
}

func diffDeliveryBody(next deliveryLiveEncoded, held DeliveryLiveRevs) (DeliveryLiveDelta, bool) {
	delta := DeliveryLiveDelta{Type: "delta", Set: map[string]json.RawMessage{}}
	delta.Revs.Fields = map[string]string{}
	for name, value := range next.fields {
		if held.Fields[name] == value.rev {
			continue
		}
		delta.Set[name] = value.raw
		delta.Revs.Fields[name] = value.rev
	}
	return delta, len(delta.Set) > 0
}
