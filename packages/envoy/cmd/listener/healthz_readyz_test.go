package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type readyzAnswer struct {
	code   int
	status string
	err    string
}

func readReadyz(t *testing.T, response *http.Response) readyzAnswer {
	t.Helper()
	defer response.Body.Close()
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		return readyzAnswer{code: response.StatusCode, status: fmt.Sprintf("no JSON body: %v", err)}
	}
	if got := response.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("/readyz Content-Type = %q, want application/json", got)
	}
	return readyzAnswer{code: response.StatusCode, status: body.Status, err: body.Error}
}

func getReadyz(t *testing.T, ctx context.Context, p *listenerProcess, what string) readyzAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(p.port)+"/readyz", nil)
	if err != nil {
		t.Fatalf("build the /readyz request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /readyz %s: %v\n%s", what, err, p.Output.String())
	}
	return readReadyz(t, response)
}

func TestHealthzReadyzOfTheListenerBinaryAnswers200OnlyOnceV1Serves(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	listener := startListenerProcess(t, binary, testnats.URL(t), "readyz-binary")
	if addr, own := listeningAddr(t, listener.Process), "127.0.0.1:"+strconv.Itoa(listener.port); addr != own {
		t.Fatalf("the listener listens on %s, not on its own %s", addr, own)
	}
	ctx := testwait.Context(t)
	starting := 0
	testwait.Until(t, "/readyz to answer 200 serving", func() (string, bool) {
		switch got := getReadyz(t, ctx, listener, "before /v1 serves"); got {
		case readyzAnswer{code: http.StatusServiceUnavailable, status: "starting"}:
			starting++
		case readyzAnswer{code: http.StatusOK, status: "serving"}:
			return "", true
		default:
			t.Fatalf("/readyz answered %+v, want 503 starting or 200 serving", got)
		}
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited before /readyz answered 200:\n%s", listener.Output.String())
		default:
		}
		return fmt.Sprintf("503 starting %d times; the listener's last line was %q", starting, lastOutputLine(listener.Output.String())), false
	})
	status, answer := callListener(t, listener.port, http.MethodGet, signedInRead, "")
	if status != signedInStatus {
		t.Fatalf("/readyz answered 200, and /v1 then answered %d %s, want %d", status, answer, signedInStatus)
	}
	t.Logf("/readyz answered 503 starting %d times, then 200 serving; /v1 then answered %d", starting, status)
}

func TestHealthzReadyzAnswers503WhileTheBusIsDownAndServingOnceItIsBack(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	const instance = "readyz-bus-cut-pod"
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "readyz-bus-cut", "ENVOY_INSTANCE_ID="+instance)
	listener.waitHealthy(t)
	ctx := testwait.Context(t)
	starting := readyzAnswer{code: http.StatusServiceUnavailable, status: "starting"}
	serving := readyzAnswer{code: http.StatusOK, status: "serving"}
	unavailable := readyzAnswer{code: http.StatusServiceUnavailable, status: "unavailable", err: "nats unavailable"}
	until := func(what string, want, before readyzAnswer) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("/readyz %s to answer %+v", what, want), func() (string, bool) {
			got := getReadyz(t, ctx, listener, what)
			if got != want && got != before {
				t.Fatalf("/readyz %s answered %+v, want %+v after any of %+v", what, got, want, before)
			}
			return fmt.Sprintf("%+v", got), got == want
		})
	}
	until("once /v1 serves", serving, starting)

	server.Stop(t)
	testwait.Until(t, "the listener to record its main connection lost", func() (string, bool) {
		output := listener.Output.String()
		return lastOutputLine(output), mainConnectionLost(output, instance)
	})
	if got := getReadyz(t, ctx, listener, "while the bus is down"); got != unavailable {
		t.Fatalf("/readyz with the main connection lost answered %+v, want %+v", got, unavailable)
	}

	server.Start(t)
	until("once the bus is back", serving, unavailable)
}

func mainConnectionLost(output, instance string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		if strings.Contains(line, "envoy nats disconnected") && strings.Contains(line, `"envoy-listener `+instance+`"`) {
			return true
		}
	}
	return false
}
