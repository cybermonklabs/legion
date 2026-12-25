//go:build natslive

package main

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type chainLines struct {
	mu       sync.Mutex
	messages []string
}

func (l *chainLines) Enabled(context.Context, slog.Level) bool { return true }
func (l *chainLines) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.messages = append(l.messages, r.Message)
	return nil
}
func (l *chainLines) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *chainLines) WithGroup(string) slog.Handler      { return l }

func (l *chainLines) count(text string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, message := range l.messages {
		if strings.Contains(message, text) {
			n++
		}
	}
	return n
}

func TestTheProgramsChainBindingAnswersEveryPredecessorReadUnavailable(t *testing.T) {
	const sid = "ses_program_chain"
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
		SessionIDs:        []string{sid},
	})
	catchuptest.CreateStores(t, cluster)
	catchuptest.FanoutOwned(t, cluster)
	lines := &chainLines{}
	program := catchuptest.StartWith(t, cluster, func(c *catchup.Config) {
		*c = serviceConfig(c.Settings, slog.New(lines))
	})
	if n := lines.count("no chain reader bound"); n != 1 {
		t.Fatalf("after its start and before any request the program logged that no chain reader is bound %d times, want once", n)
	}
	writer := catchuptest.NewWriter(t, cluster)
	ctx, err := native.ContextID(sid, native.NewContextAuthority(native.ProjectScopePerson, false, []string{catchuptest.CopyProject}, "", 0))
	if err != nil {
		t.Fatalf("the context id: %v", err)
	}
	writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID: sid, ContextID: ctx, Kind: listenerwire.CatchupContextRegistration, Change: id.New(),
		Scope: native.ProjectScopePerson, Projects: []string{catchuptest.CopyProject}, Topics: []string{},
		MailboxStreamID: writer.MailboxIdentity(), TailSeq: writer.MailboxTail(), TailAt: time.Now(),
	})
	conn := cluster.Connect(t, 1, cluster.Session(t, sid, ctx))
	ask := func(verb string, body []byte) []byte {
		t.Helper()
		subject, err := native.SessionServiceSubject(verb, sid, ctx)
		if err != nil {
			t.Fatalf("the %s subject: %v", verb, err)
		}
		msg, err := conn.RequestWithContext(testnats.Context(t), subject, body)
		if err != nil {
			t.Fatalf("ask %s: %v", verb, err)
		}
		return msg.Data
	}
	unavailable := func(what string, refusal *listenerwire.CatchupRefusal) {
		t.Helper()
		if refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
			t.Errorf("%s was answered %+v, want unavailable with retry_after_ms %d", what, refusal, listenerwire.CatchupUnavailableRetryAfterMs)
		}
	}
	for range 3 {
		tailID := id.New()
		body, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailRequest{RequestID: tailID})
		if err != nil {
			t.Fatalf("encode a tail check: %v", err)
		}
		tail, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](ask("tail", body))
		if err != nil || tail.RequestID != tailID {
			t.Fatalf("the tail answer %+v does not answer %s: %v", tail, tailID, err)
		}
		unavailable("a tail check", tail.Refusal)
		inheritedID := id.New()
		body, err = native.EncodeInheritedReadRequest(native.InheritedReadRequest{Request: inheritedID})
		if err != nil {
			t.Fatalf("encode an inherited read: %v", err)
		}
		inherited, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedAnswer](ask("inherited", body))
		if err != nil || inherited.RequestID != inheritedID {
			t.Fatalf("the inherited answer %+v does not answer %s: %v", inherited, inheritedID, err)
		}
		unavailable("an inherited read", inherited.Refusal)
	}
	if n := lines.count("no chain reader bound"); n != 1 {
		t.Errorf("after its requests the program has logged that no chain reader is bound %d times, want still once, at start", n)
	}
	reference := catchuptest.StartWith(t, cluster, nil)
	for _, path := range []string{"/healthz", "/readyz"} {
		got, want := httptest.NewRecorder(), httptest.NewRecorder()
		program.Handler().ServeHTTP(got, httptest.NewRequest("GET", path, nil))
		reference.Handler().ServeHTTP(want, httptest.NewRequest("GET", path, nil))
		if got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("%s answers %d %s with no chain reader, and %d %s with one bound", path, got.Code, got.Body, want.Code, want.Body)
		}
	}
}
