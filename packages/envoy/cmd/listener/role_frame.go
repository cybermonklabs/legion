package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubevent"
	"github.com/sjawhar/envoy/internal/store"
)

var errRoleFrameUnreadable = errors.New("the message's role cannot be read")

type roleFrame struct {
	data                 []byte
	topic, mark, eventID json.RawMessage
	role                 string
}

func readRoleFrame(data []byte) (roleFrame, error) {
	frame := roleFrame{data: bytes.TrimPrefix(data, githubevent.BOM)}
	err := githubevent.EachTopLevelField(frame.data, func(key, value []byte) {
		switch {
		case githubevent.KeyNames(key, "topic"):
			frame.topic = value
		case githubevent.KeyNames(key, "role"):
			frame.mark = value
		case githubevent.KeyNames(key, "event_id"):
			frame.eventID = value
		}
	})
	if err != nil {
		return roleFrame{}, fmt.Errorf("%w: it is not a JSON object: %w", errRoleFrameUnreadable, err)
	}
	topic, topicErr := fieldText("topic", frame.topic)
	mark, markErr := fieldText("role", frame.mark)
	if role, ok := roleOfLaneTopic(topic); ok {
		frame.role = role
		return frame, nil
	}
	if mark != "" {
		frame.role = store.RoleClaimKeyOf(mark)
		if frame.role != "" {
			return frame, nil
		}
	}
	if err := errors.Join(topicErr, markErr); err != nil {
		return roleFrame{}, fmt.Errorf("%w: %w", errRoleFrameUnreadable, err)
	}
	return frame, nil
}

func fieldText(name string, raw json.RawMessage) (string, error) {
	if raw == nil || string(raw) == "null" {
		return "", nil
	}
	var value string
	if raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("its %s is %s, not a string", name, jsonType(raw))
	}
	return value, nil
}

func jsonType(raw json.RawMessage) string {
	switch raw[0] {
	case '{':
		return "a JSON object"
	case '[':
		return "a JSON array"
	case '"':
		return "a JSON string that does not decode"
	}
	switch {
	case string(raw) == "true" || string(raw) == "false":
		return "a JSON boolean"
	case json.Valid(raw):
		return "a JSON number"
	}
	return "no JSON value"
}

func (f roleFrame) envelope() contracts.Envelope {
	fields := map[string]json.RawMessage{}
	_ = githubevent.EachTopLevelField(f.data, func(key, value []byte) { fields[githubevent.Key(key)] = value })
	var item contracts.Envelope
	value := reflect.ValueOf(&item).Elem()
	for i := range value.NumField() {
		field := value.Type().Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		raw, ok := fields[name]
		if !ok || name == "" || name == "-" {
			continue
		}
		slot := reflect.New(field.Type)
		if err := json.Unmarshal(raw, slot.Interface()); err == nil {
			value.Field(i).Set(slot.Elem())
			continue
		}
		if whole, ok := wholeNumber(raw); ok {
			switch {
			case field.Type.Kind() == reflect.Int64:
				value.Field(i).SetInt(whole)
			case field.Type.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Int64:
				value.Field(i).Set(reflect.ValueOf(&whole))
			}
		}
	}
	return item
}

func wholeNumber(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || raw[0] == '"' {
		return 0, false
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(number.String(), 64)
	if err != nil || parsed != math.Trunc(parsed) || math.Abs(parsed) >= math.MaxInt64 {
		return 0, false
	}
	return int64(parsed), true
}
