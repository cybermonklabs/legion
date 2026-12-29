package main

import (
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func storeWord(stream string) (string, error) {
	account, err := natslayout.AccountOfStream(stream)
	if err != nil {
		return "", err
	}
	return natslayout.AccountWord(account), nil
}

func storeReplyPrefix(machineID, stream string) (string, error) {
	word, err := storeWord(stream)
	if err != nil {
		return "", err
	}
	return natsgrant.ListenerAccountReplyPrefix(machineID, word), nil
}

func notificationReplies(machineID string) ([]bus.ConnectOption, error) {
	prefix, err := storeReplyPrefix(machineID, bus.Stream)
	if err != nil {
		return nil, err
	}
	return []bus.ConnectOption{bus.WithInboxPrefix(prefix), bus.WithAdoptedInbox(strings.TrimSuffix(nats.InboxPrefix, "."))}, nil
}
