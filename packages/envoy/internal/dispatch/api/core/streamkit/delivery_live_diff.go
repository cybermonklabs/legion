package streamkit

import (
	"encoding/json"
)

const DeliveryLiveSeq = "0"

type DeliveryLiveEncoded struct {
	Kind   string                       `json:"-" dispatch:"private"`
	Body   json.RawMessage              `json:"-" dispatch:"private"`
	Fields map[string]DeliveryLiveValue `json:"-" dispatch:"private"`
	Revs   DeliveryLiveRevs             `json:"-" dispatch:"private"`
}

type DeliveryLiveValue struct {
	Raw json.RawMessage `json:"-" dispatch:"private"`
	Rev string          `json:"-" dispatch:"private"`
}

func DeliveryLiveRevisionWithout(value json.RawMessage, excluded []string) (string, error) {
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

func (e DeliveryLiveEncoded) Snapshot(sub string) DeliveryLiveSnapshot {
	return DeliveryLiveSnapshot{
		Type: "snapshot", Sub: sub, Seq: DeliveryLiveSeq,
		Body: e.Body, Revs: e.Revs,
	}
}

func DiffDeliveryBody(next DeliveryLiveEncoded, held DeliveryLiveRevs) (DeliveryLiveDelta, bool) {
	delta := DeliveryLiveDelta{Type: "delta", Set: map[string]json.RawMessage{}}
	delta.Revs.Fields = map[string]string{}
	for name, value := range next.Fields {
		if held.Fields[name] == value.Rev {
			continue
		}
		delta.Set[name] = value.Raw
		delta.Revs.Fields[name] = value.Rev
	}
	return delta, len(delta.Set) > 0
}
