package core

import (
	"encoding/json"
	"fmt"
	"time"
)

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
		Kind:   kind,
		Body:   raw,
		Fields: make(map[string]deliveryLiveValue, len(classes.whole)),
		Revs:   DeliveryLiveRevs{Fields: make(map[string]string, len(classes.whole))},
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
		encoded.Fields[name] = deliveryLiveValue{Raw: value, Rev: rev}
		encoded.Revs.Fields[name] = rev
	}
	return encoded, revising, nil
}
