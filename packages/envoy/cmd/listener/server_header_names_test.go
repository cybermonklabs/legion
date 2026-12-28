package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

const namesANATSHeader = "a-Nats-Msg-Id-b"

func lastStored(t *testing.T, client *bus.Client) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the notification stream's state: %v", err)
	}
	return info.State.LastSeq
}

func TestTheMessageRoutesRefuseAFieldThatHoldsTheNameOfANATSHeader(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	target := "ses_" + namesANATSHeader
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_plain", target})
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	const team = "notifications.team.header-names"
	for _, row := range []struct {
		name, route, body, field string
	}{
		{"a publish's dedupe key", publishRoute, `{"topic":"` + team + `","message":"hello","dedupe_key":"` + namesANATSHeader + `"}`, "dedupe_key"},
		{"a publish's idempotency key", publishRoute, `{"topic":"` + team + `","message":"hello","idempotency_key":"` + namesANATSHeader + `"}`, "idempotency_key"},
		{"a publish's topic", publishRoute, `{"topic":"` + team + `.` + namesANATSHeader + `","message":"hello"}`, "topic"},
		{"a role publish's dedupe key", publishRoute, `{"topic":"` + contracts.RoleTopicPrefix + `header-names","message":"hello","dedupe_key":"` + namesANATSHeader + `"}`, "dedupe_key"},
		{"a role publish's role", publishRoute, `{"topic":"` + contracts.RoleTopicPrefix + namesANATSHeader + `","message":"hello"}`, "topic"},
		{"a send's idempotency key", sendRoute, `{"target_session":"ses_plain","message":"hello","idempotency_key":"` + namesANATSHeader + `"}`, "idempotency_key"},
		{"a send's target session", sendRoute, `{"target_session":"` + target + `","message":"hello"}`, "target_session"},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler := publishHandler(state, logging.New("test"))
			if row.route == sendRoute {
				handler = sendHandler(state, logging.New("test"))
			}
			before := lastStored(t, client)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, row.route, strings.NewReader(row.body)))
			response := requireRefusalNaming(t, row.name, recorder.Code, recorder.Body.String(), http.StatusBadRequest, row.field)
			if want := row.field + " must not hold the name of a NATS header"; response.Error != want {
				t.Errorf("the 400 says %q, want %q", response.Error, want)
			}
			if after := lastStored(t, client); after != before {
				t.Errorf("the stream's last sequence went from %d to %d, want nothing stored", before, after)
			}
		})
	}

	t.Run("control: a key that spells the name in lower case is stored", func(t *testing.T) {
		before := lastStored(t, client)
		recorder := httptest.NewRecorder()
		publishHandler(state, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, publishRoute,
			strings.NewReader(`{"topic":"`+team+`","message":"hello","dedupe_key":"`+strings.ToLower(namesANATSHeader)+`"}`)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
		}
		if after := lastStored(t, client); after != before+1 {
			t.Fatalf("the stream's last sequence went from %d to %d, want one message stored", before, after)
		}
	})
}
