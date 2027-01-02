//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topicmatch"
)

type FakeListener struct {
	Mu               sync.Mutex
	Interests        map[string][]string
	LastSeen         map[string]int64
	Stopped          map[string]bool
	Sessions         []map[string]any
	StoppedSessions  map[string]listenerwire.StoppedSessionInfo
	HandedOver       map[string]bool
	Successors       map[string][]string
	Calls            []UnsubscribeCall
	Attempts         int
	FailUnsubscribe  bool
	Filters          bool
	Requests         []string
	InterestSubjects []string
	RefuseList       func(w http.ResponseWriter, path string) bool
	RefuseInterest   func(w http.ResponseWriter)
	RefuseRegistry   bool

	pendingSuccessors map[string]bool
}

func (f *FakeListener) HoldSuccessors(session string) func() {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.pendingSuccessors == nil {
		f.pendingSuccessors = map[string]bool{}
	}
	f.pendingSuccessors[session] = true
	return func() {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		delete(f.pendingSuccessors, session)
	}
}

func (f *FakeListener) SuccessorsPending(session string) bool {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.pendingSuccessors[session]
}

type UnsubscribeCall struct {
	SessionID string
	Topics    []string
}

func ListenerTopicsMatching(topics []string, subject string) []string {
	matched := []string{}
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return topicmatch.Match(form, subject) }) {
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

func RequestNamedBy(t *testing.T, what string, response *httptest.ResponseRecorder, extraMembers ...string) int64 {
	t.Helper()
	if response.Code != http.StatusAccepted {
		t.Fatalf("%s: status=%d body=%s, want 202", what, response.Code, response.Body.String())
	}
	members := DecodeBody[map[string]json.RawMessage](t, response)
	named := DecodeBody[struct {
		conversationkit.UnsubscribeAnswer
		Recipients model.WriteRecipients `json:"write_recipients"`
	}](t, response).Recipients.EventIDs
	expected := append([]string{"write_recipients"}, extraMembers...)
	if len(members) != len(expected) || len(named) != 1 ||
		slices.ContainsFunc(expected, func(member string) bool { return members[member] == nil }) {
		t.Fatalf("%s: body=%s, want fields %v with the id of one event", what, response.Body.String(), expected)
	}
	return named[0]
}
