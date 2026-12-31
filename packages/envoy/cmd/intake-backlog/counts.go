package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"google.golang.org/api/pubsub/v1"
)

const (
	maxLogBytes   = 16 * 1024
	pullBatchSize = 1000
)

func jsonObject(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	first, err := dec.Token()
	if err != nil || first != json.Delim('{') {
		return nil, errors.New("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		key, valid := token.(string)
		if err != nil || !valid {
			return nil, errors.New("invalid JSON field")
		}
		if _, present := fields[key]; present {
			return nil, errors.New("duplicate JSON field")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, errors.New("invalid JSON value")
		}
		fields[key] = raw
	}
	if _, err := dec.Token(); err != nil {
		return nil, errors.New("unterminated JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after JSON object")
	}
	return fields, nil
}

func text(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func readCount(data []byte, project string) (countEvent, error) {
	if len(data) > maxLogBytes {
		return countEvent{}, errors.New("count record exceeds its size bound")
	}
	entry, err := jsonObject(data)
	if err != nil {
		return countEvent{}, err
	}
	if entry["textPayload"] != nil || entry["protoPayload"] != nil {
		return countEvent{}, errors.New("unexpected count payload type")
	}
	at, err := time.Parse(time.RFC3339Nano, text(entry["timestamp"]))
	insertID := text(entry["insertId"])
	if err != nil || at.Year() < 2000 || at.Year() >= 2100 || insertID == "" || len(insertID) > 512 || strings.ContainsRune(insertID, '\x00') {
		return countEvent{}, errors.New("invalid physical count timestamp or insert identity")
	}
	payload, err := jsonObject(entry["jsonPayload"])
	if err != nil || text(payload["msg"]) != "intake backlog count" {
		return countEvent{}, errors.New("invalid count payload")
	}
	for key := range payload {
		switch key {
		case "msg", "lane", "operation", "producer":
		case "time":
			stamp, err := time.Parse(time.RFC3339Nano, text(payload[key]))
			if err != nil || !stamp.Equal(at) {
				return countEvent{}, errors.New("count payload time differs from its physical timestamp")
			}
		default:
			return countEvent{}, errors.New("unexpected count payload field")
		}
	}
	var l lane
	switch text(payload["lane"]) {
	case "ci":
		l = ci
	case "other":
		l = other
	default:
		return countEvent{}, errors.New("invalid count lane")
	}
	var op operation
	switch text(payload["operation"]) {
	case "store_started":
		op = storeStarted
	case "not_stored":
		op = notStored
	case "acknowledged":
		op = acknowledged
	default:
		return countEvent{}, errors.New("invalid count operation")
	}
	name := text(entry["logName"])
	resource, err := jsonObject(entry["resource"])
	if err != nil {
		return countEvent{}, errors.New("missing count resource")
	}
	labels, err := jsonObject(resource["labels"])
	if err != nil || text(labels["project_id"]) != project {
		return countEvent{}, errors.New("count resource is outside the configured project")
	}
	kind := text(resource["type"])
	prefix := "projects/" + project + "/logs/"
	valid := false
	switch text(payload["producer"]) {
	case "receiver":
		valid = kind == "cloud_run_revision" && name == prefix+"run.googleapis.com%2Fstdout" && op != acknowledged
	case "listener":
		valid = kind == "k8s_container" && name == prefix+"stdout" && op == acknowledged
	case "resend":
		valid = kind == "global" && name == prefix+"intake-backlog-resend" && op != acknowledged
	}
	if !valid {
		return countEvent{}, errors.New("count producer is outside the permitted logs or operations")
	}
	key := identity(name + "\x00" + at.UTC().Format(time.RFC3339Nano) + "\x00" + insertID)
	return countEvent{Lane: l, journalEntry: journalEntry{At: at.UnixNano(), ID: key, Op: op}}, nil
}

type delivery struct {
	ackID     string
	event     *countEvent
	published time.Time
}

type countSubscription struct {
	service       *pubsub.Service
	project, name string
}

func (s countSubscription) pull(ctx context.Context) ([]delivery, error) {
	request := &pubsub.PullRequest{MaxMessages: pullBatchSize, ReturnImmediately: true}
	response, err := s.service.Projects.Subscriptions.Pull(s.name, request).Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	if len(response.ReceivedMessages) > pullBatchSize {
		return nil, errors.New("count subscription exceeded its pull bound")
	}
	batch := make([]delivery, 0, len(response.ReceivedMessages))
	for _, item := range response.ReceivedMessages {
		if item == nil || item.AckId == "" {
			return nil, errors.New("count subscription returned no acknowledgment identity")
		}
		d := delivery{ackID: item.AckId}
		if item.Message != nil && len(item.Message.Data) <= base64.StdEncoding.EncodedLen(maxLogBytes) {
			data, decodeErr := base64.StdEncoding.DecodeString(item.Message.Data)
			if decodeErr == nil {
				parsed, countErr := readCount(data, s.project)
				if countErr == nil {
					d.event = &parsed
				}
			}
			d.published, _ = time.Parse(time.RFC3339Nano, item.Message.PublishTime)
		}
		batch = append(batch, d)
	}
	return batch, nil
}

func (s countSubscription) ack(ctx context.Context, ids []string) error {
	for len(ids) > 0 {
		n := min(len(ids), pullBatchSize)
		request := &pubsub.AcknowledgeRequest{AckIds: ids[:n]}
		if _, err := s.service.Projects.Subscriptions.Acknowledge(s.name, request).Context(ctx).Do(); err != nil {
			return err
		}
		ids = ids[n:]
	}
	return nil
}
