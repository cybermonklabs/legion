package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

type handedOn struct {
	data []byte
	card bool
}

func handOn(data []byte, hostRules []string) (handedOn, error) {
	stored := handedOn{data: data}
	if slices.Contains(hostRules, listenerwire.HostRuleCommentOnce) {
		return stored, nil
	}
	if source, _, err := exactFrameField(data, "source"); err != nil || source != "dispatch" {
		return stored, nil
	}
	var item contracts.Envelope
	if json.Unmarshal(bytes.TrimPrefix(data, utf8BOM), &item) != nil {
		return stored, nil
	}
	send, marked, err := bus.CommentSendOf(item)
	switch {
	case err != nil:
		return stored, err
	case marked && send.Retry:
		return rewriteFrame(stored, map[string]string{"event_id": send.EventID, "dedupe_key": send.RetryKey})
	case marked && send.Mode == "btw":
		event, err := framedEvent(item.Payload)
		if err != nil {
			return stored, err
		}
		card, err := rewriteFrame(stored, map[string]string{"event_id": send.EventKey, "dedupe_key": send.EventKey, "payload": event})
		card.card = err == nil
		return card, err
	case marked:
		return rewriteFrame(stored, map[string]string{"event_id": send.EventKey, "dedupe_key": send.EventKey})
	case copyNamesSends(item.Payload):
		return rewriteFrame(stored, map[string]string{"dedupe_key": item.EventID})
	}
	return stored, nil
}

func (m *sessionRelays) handOnFrame(sessionID string, msg bus.SessionMessage, frame *relayFrame) []byte {
	entry, _ := m.sessions.Get(sessionID)
	handed, err := handOn(msg.Data, entry.HostRules)
	if err != nil {
		m.logger.Warn("session relay hands a comment send on as it is stored: its marks cannot be read",
			slog.String("session_id", sessionID), slog.String("subject", msg.Subject),
			slog.Uint64("stream_seq", msg.StreamSeq), slog.String("error", err.Error()))
	}
	m.framesMu.Lock()
	frame.card = handed.card
	m.framesMu.Unlock()
	return handed.data
}

func framedEvent(payload string) (string, error) {
	frame, err := exactJSONObject(json.RawMessage(payload))
	if err != nil {
		return "", err
	}
	if frame["event"] == nil {
		return "", errors.New("the send's frame holds no event")
	}
	return string(frame["event"]), nil
}

func copyNamesSends(payload string) bool {
	if !strings.Contains(payload, `"comment_sends"`) {
		return false
	}
	event, err := exactJSONObject(json.RawMessage(payload))
	return err == nil && event["comment_sends"] != nil
}

func rewriteFrame(stored handedOn, fields map[string]string) (handedOn, error) {
	envelope, err := exactJSONObject(bytes.TrimPrefix(stored.data, utf8BOM))
	if err != nil {
		return stored, err
	}
	if envelope == nil {
		return stored, errors.New("the frame is no JSON object")
	}
	for name, value := range fields {
		if envelope[name], err = json.Marshal(value); err != nil {
			return stored, fmt.Errorf("write the %s to hand on: %w", name, err)
		}
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		return stored, fmt.Errorf("write the frame to hand on: %w", err)
	}
	return handedOn{data: data}, nil
}
