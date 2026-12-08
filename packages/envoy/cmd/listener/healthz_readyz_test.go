package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// readyzAnswer is one /readyz answer: its status code, and the status and error its body names.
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

// getReadyz asks the listener process p for /readyz once and reads its answer. The request carries
// ctx, the caller's testwait.Context, so one the listener never answers ends where the waits give
// up, and it has no bound of its own. A request the listener refuses fails the test with its
// output.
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

// The listener binary serves /readyz from its first answer, and answers it 200 only once /v1
// serves: every 200 is followed by a /v1 request that the gate does not refuse, and every answer
// before it is the 503 "starting". A binary that does not mount the path answers 404 and fails at
// once.
func TestHealthzReadyzOfTheListenerBinaryAnswers200OnlyOnceV1Serves(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	listener := startListenerProcess(t, binary, testnats.URL(t), "readyz-binary")
	if addr, own := listeningAddr(t, listener.Process), "127.0.0.1:"+strconv.Itoa(listener.port); addr != own {
		t.Fatalf("the listener listens on %s, not on its own %s", addr, own)
	}
	ctx := testwait.Context(t)
	// The wait passes at the first 200 and fails at the first answer that is neither the 503 nor
	// the 200, and at once when the listener exits.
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
	status, answer := callListener(t, listener.port, http.MethodGet, "/v1/registry/ses_readyz_probe", "")
	if status == http.StatusServiceUnavailable {
		t.Fatalf("/readyz answered 200, and /v1 then answered 503: %s", answer)
	}
	t.Logf("/readyz answered 503 starting %d times, then 200 serving; /v1 then answered %d", starting, status)
}

// Once /v1 serves, /readyz answers 503 while the listener's bus is down and 200 again once it is
// back. A load balancer reads /readyz, and GKE's standalone NEGs keep a replica whose /healthz,
// the pod's readiness, answers 503 (readyzHandler), so /readyz is what takes a bus-cut replica out
// of the balancer's backends: its /v1 routes answer bus-unavailable 503s meanwhile. The listener
// binary runs over a NATS server of its own, which the row stops and starts again.
func TestHealthzReadyzAnswers503WhileTheBusIsDownAndServingOnceItIsBack(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	// The prompt build redials within milliseconds of the server's return rather than on nats.go's
	// next 1 s ReconnectWait (promptReconnectBuild); no verdict reads that: the row waits for each
	// answer. /readyz's bus-down answer comes at healthzBudget (3 s), the child's own bound on a
	// flush of a connection nats.go is reconnecting, which only that bound ends.
	// instance is the listener's instance, which names its main client (mainConnection).
	const instance = "readyz-bus-cut-pod"
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "readyz-bus-cut", "ENVOY_INSTANCE_ID="+instance)
	listener.waitHealthy(t)
	ctx := testwait.Context(t)
	starting := readyzAnswer{code: http.StatusServiceUnavailable, status: "starting"}
	serving := readyzAnswer{code: http.StatusOK, status: "serving"}
	unavailable := readyzAnswer{code: http.StatusServiceUnavailable, status: "unavailable", err: "nats unavailable"}
	// until reads /readyz until it answers want, and fails at an answer that is neither want nor
	// one of before, the answers it gave before the change.
	until := func(what string, want readyzAnswer, before ...readyzAnswer) {
		t.Helper()
		earlier := 0
		testwait.Until(t, fmt.Sprintf("/readyz %s to answer %+v", what, want), func() (string, bool) {
			got := getReadyz(t, ctx, listener, what)
			switch {
			case got == want:
				t.Logf("/readyz %s answered %d %q %q after %d answers of %+v", what, got.code, got.status, got.err, earlier, before)
				return "", true
			case slices.Contains(before, got):
				earlier++
			default:
				t.Fatalf("/readyz %s answered %+v, want %+v after any of %+v", what, got, want, before)
			}
			return fmt.Sprintf("%d answers of %+v, the last %+v", earlier, before, got), false
		})
	}
	until("once /v1 serves", serving, starting)

	server.Stop(t)
	// The listener's own record that its main connection is lost (mainConnection): from then on
	// no flush of that connection reaches a server until it reconnects, so the first /readyz is
	// the bus-down answer, and a 200 there fails the row.
	testwait.Until(t, "the listener to record its main connection lost", func() (string, bool) {
		output := listener.Output.String()
		lost, _ := mainConnection(output, instance)
		return lastOutputLine(output), lost
	})
	if got := getReadyz(t, ctx, listener, "while the bus is down"); got != unavailable {
		t.Fatalf("/readyz with the main connection lost answered %+v, want %+v", got, unavailable)
	}

	server.Start(t)
	until("once the bus is back", serving, unavailable)
}
