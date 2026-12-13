//go:build natslive

package main

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The program's binding of the sessions' verified transition history (serviceConfig, the Config
// run starts the service on) answers every registration of a native session unavailable with a
// retry and admits none, whatever the session and its context, and no record is stored.
func TestTheProgramsHistoryBindingAnswersEveryNativeRegistrationUnavailable(t *testing.T) {
	sessions := []string{"ses_program_first", "ses_program_second"}
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
		SessionIDs:        sessions,
	})
	catchuptest.CreateStores(t, cluster)
	catchuptest.StartWith(t, cluster, func(c *catchup.Config) {
		*c = serviceConfig(c.Settings, slog.Default())
	})
	js, err := jetstream.New(cluster.Connect(t, 0, cluster.Operator), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	for _, sid := range sessions {
		for _, projects := range [][]string{{catchuptest.CopyProject}, {catchuptest.CopyProject, "OTHER"}} {
			ctx, err := native.ContextID(sid, "person", false, projects)
			if err != nil {
				t.Fatalf("the context id: %v", err)
			}
			conn := cluster.Connect(t, 1, cluster.Session(t, sid, ctx))
			subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRegister), sid, ctx)
			if err != nil {
				t.Fatalf("the register subject: %v", err)
			}
			request := listenerwire.CatchupRegisterRequest{RequestID: id.New(), Change: id.New(), Scope: "person", Projects: projects, Topics: []string{"notifications.team.alpha"}}
			body, err := listenerwire.EncodeCatchup(request)
			if err != nil {
				t.Fatalf("encode the registration: %v", err)
			}
			msg, err := conn.RequestWithContext(testnats.Context(t), subject, body)
			if err != nil {
				t.Fatalf("send the registration: %v", err)
			}
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterAnswer](msg.Data)
			if err != nil {
				t.Fatalf("the registration's answer %q does not decode: %v", msg.Data, err)
			}
			if answer.RequestID != request.RequestID || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable ||
				answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
				t.Errorf("the registration of %s's context %s was answered %q, want unavailable with retry_after_ms %d", sid, ctx, msg.Data, listenerwire.CatchupUnavailableRetryAfterMs)
			}
			record, err := native.ContextSubject(sid, ctx)
			if err != nil {
				t.Fatalf("the context subject: %v", err)
			}
			if _, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(testnats.Context(t), bus.Stream, record); !errors.Is(err, jetstream.ErrMsgNotFound) {
				t.Errorf("the context subject %s holds a record after the refused registration (%v), want none", record, err)
			}
		}
	}
}
