package main

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestOnlyARegistrationAndARelaySocketSayThatTheListenerServes(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	type asked struct{ method, path, body string }
	serving := map[asked]bool{
		{http.MethodGet, subscribeRoute, ""}:                            false,
		{http.MethodHead, "/v1/sessions/" + walkSession + "/relay", ""}: false,
	}
	for _, route := range v1Walk {
		serving[asked{route.method, route.path, route.body}] = route.pattern == subscribeRoute || route.pattern == relaySocketPattern
	}
	number, said := 0, 0
	for request, serves := range serving {
		number++
		session, token := fmt.Sprintf("ses_rig_serves_%d", number), fmt.Sprintf("access-token-of-request-%d", number)
		rig.broker.Says(token, serviceAnswer(session, "example-fleet", rig.caller.JKT()))
		rig.register(t, session)
		path, body := strings.ReplaceAll(request.path, walkSession, session), strings.ReplaceAll(request.body, walkSession, session)
		if answered := rig.call(t, rig.handler, request.method, token, path, body); answered.Code == http.StatusUnauthorized {
			t.Errorf("%s %s: status = 401; body = %s", request.method, path, answered.Body.String())
		}
		want := []url.Values{{"token": {token}, "envoy_path": {"stored"}, "envoy_projects": {"current"}}}
		if serves {
			said++
			want = []url.Values{{"token": {token}}, {"token": {token}, "envoy_path": {"stored"}, "envoy_projects": {"current"}, "envoy_serves": {"legacy"}}}
		}
		forms := rig.broker.Forms(token)
		if !serves && slices.ContainsFunc(forms, func(form url.Values) bool { return form.Has("envoy_serves") }) {
			t.Errorf("%s %s told the auth service that it serves: %v", request.method, path, forms)
		}
		if len(forms) < len(want) || !reflect.DeepEqual(forms[:len(want)], want) {
			t.Errorf("%s %s asked the auth service %v, want first %v", request.method, path, forms, want)
		}
	}
	if said != 2 {
		t.Errorf("%d of the routes serve a session, want the registration and the relay socket", said)
	}
}

func TestAListenerWhoseAccountMayNotSayThatItServesServesAsBefore(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	met := metrics.New()
	rig.tokens.registerMetrics(met)
	rig.tokens.logger = logging.NewWithWriter("test-machine", rig.logs).Slog()
	requireCounted := func(want string) {
		t.Helper()
		if text := string(met.Text(servesUntoldMetric)); !strings.Contains(text, "\n"+servesUntoldMetric+" "+want+"\n") {
			t.Errorf("the metric reads %q, want %s", text, want)
		}
	}
	requireCounted("0")
	rig.broker.RefusesServes()
	for number := range 2 {
		session, token := fmt.Sprintf("ses_rig_untold_%d", number), fmt.Sprintf("access-token-of-untold-%d", number)
		rig.broker.Says(token, serviceAnswer(session, "example-fleet", rig.caller.JKT()))
		answer := rig.send(t, token, subscribeRoute, `{"session_id":"`+session+`","topics":[],"delivery":{"consumer":true,"epoch":"rig"}}`)
		if answer.Code != http.StatusOK {
			t.Errorf("the registration of %s: status = %d, want 200; body = %s", session, answer.Code, answer.Body.String())
		}
		if forms := rig.broker.Forms(token); len(forms) != 3 || forms[0].Has("envoy_serves") || !forms[1].Has("envoy_serves") || forms[2].Has("envoy_serves") {
			t.Errorf("the registration of %s asked %v, want once with the word between two without it", session, forms)
		}
	}
	requireCounted("2")
	if lines := strings.Count(rig.logs.String(), servesUntoldMetric); lines != 1 {
		t.Errorf("the listener logged %d times that it cannot say what it serves, want once:\n%s", lines, rig.logs.String())
	}
}
