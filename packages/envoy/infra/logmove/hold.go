package logmove

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/sjawhar/envoy/topology"
)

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

const (
	heldEntry     = topology.LogMoveMetadataKey
	fillingMirror = "mirror"
	tookOver      = "took_over_at"
)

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

func (s settings) entry() (settings, error) {
	kept, _ := s.metadata()[heldEntry].(string)
	decoder := json.NewDecoder(strings.NewReader(kept))
	decoder.UseNumber()
	var entry settings
	if err := decoder.Decode(&entry); err != nil {
		return nil, fmt.Errorf("%s is held, and its entry %s does not say what its limits were: %w", s.text("name"), heldEntry, err)
	}
	return entry, nil
}

func (s settings) noted(number uint64) (settings, error) {
	entry, err := s.entry()
	if err != nil {
		return nil, err
	}
	entry[tookOver] = number
	kept, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	return s.withMetadata(func(metadata map[string]any) { metadata[heldEntry] = string(kept) }), nil
}

func (s settings) note() *uint64 {
	if !s.isHeld() {
		return nil
	}
	entry, err := s.entry()
	if err != nil || entry[tookOver] == nil {
		return nil
	}
	number := uint64(entry.number(tookOver))
	return &number
}

func (s settings) opened() (settings, error) {
	if !s.isHeld() {
		return s.withMetadata(func(map[string]any) {}), nil
	}
	before, err := s.entry()
	if err != nil {
		return nil, err
	}
	delete(before, tookOver)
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

func (s settings) mirrored(api, deliver string) settings {
	next := s.withMetadata(func(metadata map[string]any) { metadata[heldEntry] = fillingMirror })
	for _, key := range []string{"subjects", "duplicate_window", "subject_delete_marker_ttl", "first_seq", takesBatches, "allow_atomic", noDelete, noPurge} {
		delete(next, key)
	}
	next["max_msgs"], next["max_bytes"], next["num_replicas"] = -1, -1, 1
	next["discard_new_per_subject"] = false
	next["mirror"] = settings{"name": s.text("name"), "external": settings{"api": api, "deliver": deliver}}
	return next
}
