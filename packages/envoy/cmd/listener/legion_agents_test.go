package main

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/listener/legionregistrytest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func listenerGrantConfig(deny ...string) string {
	quoted := make([]string, len(deny))
	for i, subject := range deny {
		quoted[i] = strconv.Quote(subject)
	}
	return fmt.Sprintf(`jetstream {}
authorization {
  users = [ { user: listener, password: listener, permissions: { publish: { allow: [">"], deny: [%s] }, subscribe: { allow: [">"] } } } ]
}
`, strings.Join(quoted, ", "))
}

func TestAListenerWithoutTheRegistryGrantServesAndAnswersItsRoutes503(t *testing.T) {
	t.Parallel()
	bucket := "KV_" + bus.LegionAgentBucket
	server, uri := testnats.StartConfig(t, listenerGrantConfig(
		"$JS.API.STREAM.*."+bucket, "$JS.API.STREAM.*.*."+bucket,
		"$JS.API.CONSUMER.*."+bucket, "$JS.API.CONSUMER.*."+bucket+".>",
		"$JS.API.DIRECT.GET."+bucket+".>", "$KV."+bus.LegionAgentBucket+".>",
	), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	finishPrivateProjects(t, uri)
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "no-registry-grant")
	listener.waitHealthy(t)
	ctx := testwait.Context(t)

	if status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodGet, signedInRead, ""); status != signedInStatus {
		t.Fatalf("GET %s without the registry grant = %d %s, want %d\n%s", signedInRead, status, answer, signedInStatus, listener.Output.String())
	}
	entry := legionregistrytest.Entry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	routes := []struct{ path, body string }{
		{"/v1/legion/agents/sessions/ses-tester", entry},
		{"/v1/legion/agents", `{"entries":[` + entry + `]}`},
		{"/v1/legion/projects/infra", `{"answering":true,"updated_at":"2026-10-26T05:00:00Z"}`},
	}
	for _, route := range routes {
		status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodPut, route.path, route.body)
		if status != http.StatusServiceUnavailable || !strings.Contains(answer, "could not open the legion_agents bucket (a missing grant is the usual cause): ") {
			t.Fatalf("PUT %s without the registry grant = %d %s, want a 503 naming the failed open", route.path, status, answer)
		}
	}
	sendToAgent := func(status int, says string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("a send to a Legion agent that has no list to answer %d with %s", status, says), func() (string, bool) {
			got, answer, gaveUp := doInWait(t, listenerRequest(t, ctx, listener.port, http.MethodPost, "/v1/messages/send", `{"target_session":"ses-tester","message":"wake up"}`))
			if gaveUp != nil {
				return gaveUp.Error(), false
			}
			if !strings.Contains(answer, "private_projects_unknown") && (got != status || !strings.Contains(answer, says)) {
				t.Fatalf("a send to a Legion agent that has no list = %d %s, want %d with %s\n%s", got, answer, status, says, listener.Output.String())
			}
			return fmt.Sprintf("%d %s", got, answer), got == status && strings.Contains(answer, says)
		})
	}
	sendToAgent(http.StatusServiceUnavailable, `"not_sent"`)
	if count := countRecords(listener, "legion agent registry unavailable: could not open the legion_agents bucket (a missing grant is the usual cause), so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background", func(record map[string]any) bool {
		return record["level"] == "ERROR" && record["bucket"] == bus.LegionAgentBucket
	}); count != 1 {
		t.Fatalf("%d ERROR records name the failed open, want 1:\n%s", count, listener.Output.String())
	}

	server.Restart(t, listenerGrantConfig())
	last := "no call was answered"
	testwait.Until(t, "the registry PUT to answer 200 after the grant and reconnect", func() (string, bool) {
		status, answer, gaveUp := doInWait(t, listenerRequest(t, ctx, listener.port, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry))
		if gaveUp != nil {
			return fmt.Sprintf("%s; the next call had no answer by the give-up: %v", last, gaveUp), false
		}
		last = fmt.Sprintf("%d %s", status, answer)
		return last, status == http.StatusOK
	})
	sendToAgent(http.StatusOK, `"stopped"`)
}

func finishPrivateProjects(t *testing.T, uri string) {
	t.Helper()
	listenertest.Provision(t, uri, nil)
	conn := testnats.Connect(t, uri)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := bustest.MarkPrivateProjectsSynced(js); err != nil {
		t.Fatal(err)
	}
}

func doInWait(t *testing.T, request *http.Request) (int, string, error) {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		if testwait.PastGiveUp(request.Context()) {
			return 0, "", err
		}
		t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		if testwait.PastGiveUp(request.Context()) {
			return 0, "", err
		}
		t.Fatalf("%s %s: read the answer: %v", request.Method, request.URL.Path, err)
	}
	return response.StatusCode, string(answer), nil
}
