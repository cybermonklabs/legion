package logmove

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/sjawhar/envoy/topology"
)

// settings is a configuration as the servers give it, so a field that this release does not know goes over too.
type settings map[string]any

func (s settings) text(key string) string {
	text, _ := s[key].(string)
	return text
}

func (s settings) number(key string) int64 {
	switch n := s[key].(type) {
	case json.Number:
		whole, _ := n.Int64()
		return whole
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

// heldEntry is the entry in the metadata of a store that the move has in hand. In a mirror it is
// fillingMirror. In a held store it is, as JSON, the values from before the hold, where a null is a field
// that the store did not have.
const (
	heldEntry     = topology.LogMoveMetadataKey
	fillingMirror = "mirror"
)

// theHold is what holds a store: nats-server keeps the messages that are there and refuses each new one. The
// limit of one message refuses a message where the store has one, and the limit of one byte also where it has
// none. Both hold a write to a key that exists only where the store has more than one copy.
var theHold = settings{"max_msgs": 1, "max_bytes": 1}

func (s settings) metadata() map[string]any {
	metadata, _ := s["metadata"].(map[string]any)
	return metadata
}

func (s settings) isHeld() bool {
	_, held := s.metadata()[heldEntry]
	return held && !s.isMirror()
}

func (s settings) isMirror() bool { return s["mirror"] != nil }

func (s settings) withMetadata(change func(metadata map[string]any)) settings {
	next, metadata := maps.Clone(s), maps.Clone(s.metadata())
	if metadata == nil {
		metadata = map[string]any{}
	}
	maps.DeleteFunc(metadata, func(key string, _ any) bool { return strings.HasPrefix(key, "_nats.") })
	change(metadata)
	next["metadata"] = metadata
	return next
}

// held is the store's configuration under the hold.
func (s settings) held() (settings, error) {
	if s.text("discard") != "new" {
		return nil, fmt.Errorf("%s drops its oldest messages when it is full, so a limit would delete them and cannot hold it", s.text("name"))
	}
	if s.number("num_replicas") < 2 {
		return nil, fmt.Errorf("%s has one copy, and a limit lets a store with one copy take a new value of a key", s.text("name"))
	}
	before := settings{}
	for key := range theHold {
		before[key] = s[key]
	}
	kept, err := json.Marshal(before)
	if err != nil {
		return nil, err
	}
	next := s.withMetadata(func(metadata map[string]any) { metadata[heldEntry] = string(kept) })
	maps.Copy(next, theHold)
	return next, nil
}

// opened is the store's configuration without the hold: what it was before.
func (s settings) opened() (settings, error) {
	if !s.isHeld() {
		return s.withMetadata(func(map[string]any) {}), nil
	}
	kept, _ := s.metadata()[heldEntry].(string)
	decoder := json.NewDecoder(strings.NewReader(kept))
	decoder.UseNumber()
	var before settings
	if err := decoder.Decode(&before); err != nil {
		return nil, fmt.Errorf("%s is held, and its entry %s does not say what its limits were: %w", s.text("name"), heldEntry, err)
	}
	next := s.withMetadata(func(metadata map[string]any) { delete(metadata, heldEntry) })
	for key, value := range before {
		if value == nil {
			delete(next, key)
		} else {
			next[key] = value
		}
	}
	return next, nil
}

// mirrored is the configuration of the mirror of this store, with one copy. A mirror with a limit of its own
// stores other messages under the numbers of those that the limit refused, so it has none. Its messages can
// be deleted, which a store keeps from its making on once it forbids it.
func (s settings) mirrored(api, deliver string) settings {
	next := s.withMetadata(func(metadata map[string]any) { metadata[heldEntry] = fillingMirror })
	for _, key := range []string{"subjects", "duplicate_window", "subject_delete_marker_ttl", "first_seq"} {
		delete(next, key)
	}
	next["max_msgs"], next["max_bytes"], next["num_replicas"] = -1, -1, 1
	next["discard_new_per_subject"], next["deny_delete"], next["deny_purge"] = false, false, false
	next["mirror"] = settings{"name": s.text("name"), "external": settings{"api": api, "deliver": deliver}}
	return next
}
