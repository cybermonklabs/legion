package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"google.golang.org/api/pubsub/v1"

	"github.com/sjawhar/envoy/internal/intake/backlog"
	intakedelivery "github.com/sjawhar/envoy/internal/intake/delivery"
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

type countPodScope struct {
	cluster, location, namespace, receiver, listener string
}

func (p countPodScope) matches(labels map[string]json.RawMessage, container string) bool {
	return text(labels["cluster_name"]) == p.cluster &&
		text(labels["location"]) == p.location &&
		text(labels["namespace_name"]) == p.namespace &&
		text(labels["container_name"]) == container
}

func (p countPodScope) readCount(data []byte, project string) (countEvent, error) {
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
	physicalAt, err := time.Parse(time.RFC3339Nano, text(entry["timestamp"]))
	insertID := text(entry["insertId"])
	if err != nil || physicalAt.Year() < 2000 || physicalAt.Year() >= 2100 || insertID == "" || len(insertID) > 512 || strings.ContainsRune(insertID, '\x00') {
		return countEvent{}, errors.New("invalid physical count timestamp or insert identity")
	}
	payload, err := jsonObject(entry["jsonPayload"])
	if err != nil || text(payload["msg"]) != backlog.CountMessage {
		return countEvent{}, errors.New("invalid count payload")
	}
	for key := range payload {
		switch key {
		case "msg", "lane", "operation", "producer", "time":
		default:
			return countEvent{}, errors.New("unexpected count payload field")
		}
	}
	var l lane
	switch intakedelivery.Lane(text(payload["lane"])) {
	case intakedelivery.LaneCI:
		l = ci
	case intakedelivery.LaneOther:
		l = other
	default:
		return countEvent{}, errors.New("invalid count lane")
	}
	var op operation
	switch backlog.Operation(text(payload["operation"])) {
	case backlog.StoreStarted:
		op = storeStarted
	case backlog.NotStored:
		op = notStored
	case backlog.Acknowledged:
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
	podStdout := kind == "k8s_container" && name == prefix+"stdout"
	valid := false
	switch backlog.Producer(text(payload["producer"])) {
	case backlog.Receiver:
		if p.cluster == "" {
			valid = kind == "cloud_run_revision" && name == prefix+"run.googleapis.com%2Fstdout" && op != acknowledged
		} else {
			valid = podStdout && p.matches(labels, p.receiver) && op != acknowledged
		}
	case backlog.Listener:
		valid = podStdout && op == acknowledged && (p.cluster == "" || p.matches(labels, p.listener))
	case backlog.Resend:
		valid = kind == "global" && name == prefix+"intake-backlog-resend" && op != acknowledged
	}
	if !valid {
		return countEvent{}, errors.New("count producer is outside the permitted logs or operations")
	}
	at := physicalAt
	if stamp := payload["time"]; stamp != nil {
		at, err = time.Parse(time.RFC3339Nano, text(stamp))
		if err != nil || at.Year() < 2000 || at.Year() >= 2100 {
			return countEvent{}, errors.New("invalid count payload time")
		}
		if !podStdout && !at.Equal(physicalAt) {
			return countEvent{}, errors.New("count payload time differs from its physical timestamp")
		}
	}
	key := identity(name + "\x00" + physicalAt.UTC().Format(time.RFC3339Nano) + "\x00" + insertID)
	return countEvent{Lane: l, journalEntry: journalEntry{At: at.UnixNano(), ID: key, Op: op}}, nil
}

type delivery struct {
	ackID     string
	event     *countEvent
	published time.Time
	batch     *countBatch
}

type countSubscription struct {
	service       *pubsub.Service
	project, name string
	pods          countPodScope
}

func (s countSubscription) pull(ctx context.Context) ([]delivery, error) {
	return s.pullMode(ctx, false)
}

func (s countSubscription) pullBatches(ctx context.Context) ([]delivery, error) {
	return s.pullMode(ctx, true)
}

func (s countSubscription) pullMode(ctx context.Context, batched bool) ([]delivery, error) {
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
		if item.Message != nil {
			if !batched {
				d.published, _ = time.Parse(time.RFC3339Nano, item.Message.PublishTime)
			}
			if len(item.Message.Data) <= base64.StdEncoding.EncodedLen(maxLogBytes) {
				if data, decodeErr := base64.StdEncoding.DecodeString(item.Message.Data); decodeErr == nil {
					if err := s.readDelivery(&d, data, batched); err != nil {
						return nil, err
					}
				}
			}
		}
		batch = append(batch, d)
	}
	return batch, nil
}

func (s countSubscription) readDelivery(d *delivery, data []byte, batched bool) error {
	if batched {
		if d.batch = readRelayBatch(data); d.batch == nil {
			if _, err := s.pods.readCount(data, s.project); err == nil {
				return fmt.Errorf("batch count subscription %s delivered a raw count record; the subscription and the count mode disagree", s.name)
			}
		}
		return nil
	}
	parsed, err := s.pods.readCount(data, s.project)
	if err == nil {
		d.event = &parsed
		return nil
	}
	if relayed := readRelayBatch(data); relayed != nil {
		hasCount := slices.ContainsFunc(relayed.members, func(member countMember) bool { return member.event != nil })
		if hasCount || !relayed.observed.IsZero() {
			return fmt.Errorf("raw count subscription %s delivered a relay batch; the subscription and the count mode disagree", s.name)
		}
	}
	return nil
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
