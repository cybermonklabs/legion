//go:build testhooks

package apitest

import (
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire"
)

type FakeListener struct {
	Mu              sync.Mutex
	Interests       map[string][]string
	LastSeen        map[string]int64
	Stopped         map[string]bool
	Sessions        []map[string]any
	StoppedSessions map[string]listenerwire.StoppedSessionInfo
	HandedOver      map[string]bool
	Calls           []UnsubscribeCall
	Attempts        int
	FailUnsubscribe bool
	Filters         bool
	Requests        []string
	RefuseList      func(w http.ResponseWriter, path string) bool
	RefuseInterest  func(w http.ResponseWriter)
	RefuseRegistry  bool
}

type UnsubscribeCall struct {
	SessionID string
	Topics    []string
}

func ListenerTopicsMatching(topics []string, subject string) []string {
	matched := []string{}
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, subject) }) {
			matched = append(matched, topic)
		}
	}
	return matched
}

func (f *FakeListener) RequestLines() []string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return slices.Clone(f.Requests)
}

func (f *FakeListener) IDsReadUnder(route string) []string {
	var ids []string
	for _, line := range f.RequestLines() {
		target, found := strings.CutPrefix(line, "GET "+route)
		if id, _, _ := strings.Cut(target, "?"); found && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func (f *FakeListener) UnsubscribeCalls() []UnsubscribeCall {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return append([]UnsubscribeCall(nil), f.Calls...)
}
