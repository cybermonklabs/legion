//go:build natslive

package main

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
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
// retry and admits none, whatever the session and its context, and no record is stored. Each
// context is sent a registration with no acknowledgement, and one that acknowledges the challenge
// a service whose reader answers every session as created native gave that first registration
// before the program started: a binding that read the session so would admit it.
func TestTheProgramsHistoryBindingAnswersEveryNativeRegistrationUnavailable(t *testing.T) {
	sessions := []string{"ses_program_first", "ses_program_second"}
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
		SessionIDs:        sessions,
	})
	catchuptest.CreateStores(t, cluster)
	catchuptest.FanoutOwned(t, cluster)
	js, err := jetstream.New(cluster.Connect(t, 0, cluster.Operator), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	type registration struct {
		sid, ctx string
		conn     *natsgo.Conn
		request  listenerwire.CatchupRegisterRequest
	}
	var registrations []registration
	for _, sid := range sessions {
		for _, projects := range [][]string{{catchuptest.CopyProject}, {catchuptest.CopyProject, "OTHER"}} {
			ctx, err := native.ContextID(sid, native.NewContextAuthority("person", false, projects, "", 0))
			if err != nil {
				t.Fatalf("the context id: %v", err)
			}
			registrations = append(registrations, registration{
				sid: sid, ctx: ctx, conn: cluster.Connect(t, 1, cluster.Session(t, sid, ctx)),
				request: listenerwire.CatchupRegisterRequest{RequestID: id.New(), Change: id.New(), Scope: "person", Projects: projects, Topics: []string{"notifications.team.alpha"}},
			})
		}
	}
	register := func(r registration, request listenerwire.CatchupRegisterRequest) []byte {
		t.Helper()
		subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRegister), r.sid, r.ctx)
		if err != nil {
			t.Fatalf("the register subject: %v", err)
		}
		body, err := listenerwire.EncodeCatchup(request)
		if err != nil {
			t.Fatalf("encode the registration: %v", err)
		}
		msg, err := r.conn.RequestWithContext(testnats.Context(t), subject, body)
		if err != nil {
			t.Fatalf("send the registration: %v", err)
		}
		return msg.Data
	}

	reference := catchuptest.StartWith(t, cluster, nil)
	acknowledging := make([]listenerwire.CatchupRegisterRequest, len(registrations))
	for i, r := range registrations {
		raw := register(r, r.request)
		challenge, err := native.DecodeContextChallenge(raw)
		if err != nil || challenge.Change != r.request.Change {
			t.Fatalf("a service that reads every session as created native answered the registration of %s's context %s %q (%v), want its challenge", r.sid, r.ctx, raw, err)
		}
		acknowledging[i] = r.request
		acknowledging[i].RequestID, acknowledging[i].Change, acknowledging[i].Acknowledges = id.New(), id.New(), &challenge.Challenge
	}
	if err := reference.Stop(testnats.Context(t)); err != nil {
		t.Fatalf("stop the service that reads every session as created native: %v", err)
	}

	catchuptest.StartWith(t, cluster, func(c *catchup.Config) {
		*c = serviceConfig(c.Settings, slog.Default())
	})
	for i, r := range registrations {
		again := r.request
		again.RequestID = id.New()
		for _, sent := range []struct {
			kind    string
			request listenerwire.CatchupRegisterRequest
		}{{"unacknowledged", again}, {"acknowledged", acknowledging[i]}} {
			raw := register(r, sent.request)
			refused, err := native.DecodeContextRefusal(raw)
			if err != nil || refused.Change != sent.request.Change || refused.Refused != native.ContextRefusalUnavailable || refused.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
				t.Errorf("the %s registration of %s's context %s was answered %q (%v), want unavailable for change %s with retry_after_ms %d", sent.kind, r.sid, r.ctx, raw, err, sent.request.Change, listenerwire.CatchupUnavailableRetryAfterMs)
			}
			record, err := native.ContextSubject(r.sid, r.ctx)
			if err != nil {
				t.Fatalf("the context subject: %v", err)
			}
			if _, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(testnats.Context(t), bus.Stream, record); !errors.Is(err, jetstream.ErrMsgNotFound) {
				t.Errorf("the context subject %s holds a record after the %s registration (%v), want none", record, sent.kind, err)
			}
		}
	}
}
