package logmove

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

var storeTerms = []string{
	"name", "description", "subjects", "retention", "max_consumers", "max_msgs", "max_bytes", "max_age", "max_msgs_per_subject", "max_msg_size",
	"discard", "discard_new_per_subject", "storage", "num_replicas", "duplicate_window", "compression", "allow_direct", "mirror_direct",
	noDelete, noPurge, "allow_rollup_hdrs", "consumer_limits", "allow_msg_ttl", "subject_delete_marker_ttl", "allow_atomic", takesBatches,
	"first_seq", "metadata", "mirror",
}

var readerTerms = []string{
	"name", "durable_name", "description", "deliver_policy", "opt_start_seq", "opt_start_time", "ack_policy", "ack_wait", "max_deliver", "backoff",
	"filter_subject", "filter_subjects", "replay_policy", "max_waiting", "max_ack_pending", "max_batch", "max_expires", "max_bytes", "headers_only",
	"inactive_threshold", "num_replicas", "mem_storage", "metadata", "deliver_subject", "deliver_group", "flow_control", "idle_heartbeat",
}

func (s settings) only(what string, terms []string) error {
	for key, value := range s {
		if !slices.Contains(terms, key) && !unset(value) {
			return refuse("%s sets %s, which the move takes to no other servers", what, key)
		}
	}
	return nil
}

func unset(value any) bool {
	if value == nil {
		return true
	}
	if number, is := value.(json.Number); is {
		return number.String() == "0"
	}
	is := reflect.ValueOf(value)
	return is.IsZero() || (is.Kind() == reflect.Map || is.Kind() == reflect.Slice) && is.Len() == 0
}

func (s settings) permitted(stream, api, deliver string) error {
	if s.text("name") != stream {
		return refuse("the settings of %s name the store %s", stream, s.text("name"))
	}
	if err := s.only(stream, storeTerms); err != nil {
		return err
	}
	own := settings{"name": stream, "external": settings{"api": api, "deliver": deliver}}
	if s.isMirror() && !same(s["mirror"], own) {
		return refuse("%s is the mirror of another store, or reaches it by another way", stream)
	}
	return nil
}

func same(a, b any) bool {
	one, err := json.Marshal(a)
	other, failed := json.Marshal(b)
	return err == nil && failed == nil && bytes.Equal(one, other)
}

func (s settings) permittedReader(name string) error {
	if err := s.only("the reader "+name, readerTerms); err != nil {
		return err
	}
	to := s.text("deliver_subject")
	if to == "" {
		return nil
	}
	inbox := slices.ContainsFunc([]string{"_INBOX.", natsgrant.ReplyRoot + ".listener."}, func(prefix string) bool {
		return strings.HasPrefix(to, prefix) && !strings.ContainsAny(to, "*> \t")
	})
	if !inbox || !strings.HasPrefix(name, bus.ListenerDurable("")) {
		return refuse("the reader %s delivers to %s, and only a listener's own reader does so, to an inbox", name, to)
	}
	return nil
}
