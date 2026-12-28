//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

type causePath int

type causeWant struct {
	path   causePath
	status int
	reason string
}

func (c *causeCase) register(t *testing.T, s *causeSession, what string, want causeWant) subscribeAnswer {
	t.Helper()
	return c.registerBody(t, s, s.body, what, want)
}

func (c *causeCase) registerBody(t *testing.T, s *causeSession, body causeBody, what string, want causeWant) subscribeAnswer {
	t.Helper()
	encoded := s.encoded(t, body)
	rig := c.a
	answer, from := registerOnWire(t, c.wire, rig.sessionConsumerRig, rig.met, s, what, want, func() *httptest.ResponseRecorder {
		route, recorded := rig.deps.clock.(*causeRouteClock)
		if !recorded {
			return rig.send(http.MethodPost, "/v1/interests/subscribe", encoded, s.caller)
		}
		observation := &causeDeadlineObservation{}
		ctx := context.WithValue(context.Background(), causeDeadlineObservationKey{}, observation)
		budget := rig.deps.registrationBudgetOr()
		ends := route.Now().Add(budget)
		recorder := rig.sendWithContext(ctx, http.MethodPost, "/v1/interests/subscribe", encoded, s.caller)
		observation.require(t, s.id, what, want, ends, budget)
		return recorder
	})
	c.lastFrom = from
	return answer
}

func registerOnWire(t *testing.T, wire *causeWire, rig *sessionConsumerRig, met *metrics.Registry, s *causeSession, what string, want causeWant, send func() *httptest.ResponseRecorder) (subscribeAnswer, int) {
	t.Helper()
	from := wire.syncRig(t, rig)
	fullBefore, unchangedBefore := registrationsOn(t, met)
	recorder := send()
	fullAfter, unchangedAfter := registrationsOn(t, met)
	infos := wire.count(causeInfoSubject(s.consumer), from, wire.syncRig(t, rig))
	full, unchanged := fullAfter-fullBefore, unchangedAfter-unchangedBefore
	t.Logf("%s (%s): answered %d; envoy_listener_registrations_total full +%d, unchanged +%d; %d CONSUMER.INFO of its consumer",
		what, s.id, recorder.Code, full, unchanged, infos)
	if recorder.Code != want.status {
		t.Fatalf("%s of %s was answered %d %s, want %d", what, s.id, recorder.Code, recorder.Body.String(), want.status)
	}
	var answer subscribeAnswer
	var refusal struct {
		Reason string `json:"reason"`
	}
	if recorder.Code == http.StatusOK {
		answer.raw = recorder.Body.String()
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the answer to %s: %v: %s", what, err, answer.raw)
		}
	} else if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal of %s: %v: %s", what, err, recorder.Body.String())
	}
	switch want.path {
	case causeFull:
		independent := infos > 0
		second := fmt.Sprintf("the wire carried %d CONSUMER.INFO of %s (want at least one)", infos, s.consumer)
		if want.reason != "" {
			independent = refusal.Reason == want.reason
			second = fmt.Sprintf("the refusal's reason is %q (want %q, which only the full path's consumer call answers)", refusal.Reason, want.reason)
		}
		if full != 1 || !independent {
			t.Errorf("%s did not take the full path by both oracles: envoy_listener_registrations_total moved full by %d and unchanged by %d (want full by 1), and %s",
				what, full, unchanged, second)
		}
	case causeUnchanged:
		if full != 0 || unchanged != 1 || infos != 0 {
			t.Errorf("%s did not take the unchanged path by both oracles: envoy_listener_registrations_total moved unchanged by %d and full by %d (want unchanged by 1 and full by 0), and the wire carried %d CONSUMER.INFO of %s (want none)",
				what, unchanged, full, infos, s.consumer)
		}
	}
	return answer, from
}

func (c *causeCase) fullThenUnchangedAfterRestart(t *testing.T, s *causeSession, cause string) {
	t.Helper()
	c.register(t, s, "the registration after "+cause, wantFullPath)
	c.wire.awaitPull(t, s.consumer, c.lastFrom)
	c.register(t, s, "the heartbeat after the full registration that followed "+cause, wantUnchangedPath)
}

const (
	causeFull causePath = iota + 1
	causeUnchanged
)

var (
	wantFullPath      = causeWant{path: causeFull, status: http.StatusOK}
	wantUnchangedPath = causeWant{path: causeUnchanged, status: http.StatusOK}
)

func (s *causeSession) encoded(t *testing.T, body causeBody) string {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", s.id, err)
	}
	return string(encoded)
}

func (c *causeCase) second(t *testing.T, cfg causeRigConfig) *causeRig {
	t.Helper()
	b := newCauseRig(t, c.url, false, cfg)
	wireSessionRewrites(t, b)
	return b
}

func (c *causeCase) keep(t *testing.T, s *causeSession) {
	t.Helper()
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat before the cause", wantUnchangedPath)
}

func (c *causeCase) fullThenUnchanged(t *testing.T, s *causeSession, cause string) {
	t.Helper()
	c.register(t, s, "the registration after "+cause, wantFullPath)
	c.register(t, s, "the heartbeat after the full registration that followed "+cause, wantUnchangedPath)
}
