package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func slowDaemon(t *testing.T) string {
	t.Helper()
	held := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-held:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(held); server.Close() })
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Port()
}

type claimsAnswer struct {
	code      int
	out, errb string
}

func answerOf(t *testing.T, what string, args []string) claimsAnswer {
	t.Helper()
	done := make(chan claimsAnswer, 1)
	go func() {
		var out, errb bytes.Buffer
		code := run(context.Background(), args, &out, &errb)
		done <- claimsAnswer{code, out.String(), errb.String()}
	}()
	return testwait.Receive(t, what, done)
}

func TestEveryClaimsSubcommandAnswersWithinItsWait(t *testing.T) {
	t.Parallel()
	port := slowDaemon(t)
	for name, args := range map[string][]string{
		"suspend": {"suspend", "--claim", string(architectClaim)},
		"resume":  {"resume", "--claim", string(architectClaim)},
		"stop":    {"stop", "--claim", string(architectClaim)},
		"close":   {"close", "--claim", string(architectClaim)},
		"retry":   {"retry", "--claim", string(architectClaim)},
		"deliver": {"deliver", "--claim", string(architectClaim), "--task", "carry on"},
		"list":    {"list"},
		"spawn":   {"spawn", "--tree", "LEGION-208", "--issue", "LEGION-208", "--role", "architect"},
	} {
		t.Run(name, func(t *testing.T) {
			full := append([]string{"legion", "claims"}, args...)
			full = append(full, "--port", port, "--operator-token-file", operatorTokenFile(t), "--wait", "200ms")

			answer := answerOf(t, "legion claims "+name+" with --wait 200ms against a daemon that never answers", full)

			if answer.code == 0 {
				t.Fatalf("the command exited 0 against a daemon that never answered; stdout %q", answer.out)
			}
			if !strings.Contains(answer.errb, "--wait bound of 200ms") {
				t.Fatalf("stderr is %q, want a refusal naming the --wait bound", answer.errb)
			}
		})
	}
}

func TestTheWaitBoundsTheWholeSuspendCall(t *testing.T) {
	t.Parallel()
	port, lists := heldSuspendDaemon(t, heldWorking)
	var out, errb bytes.Buffer
	var suspend clicmd.Action
	cmd := claimsCommand("suspend", "", func(c *claimsCall) clicmd.Action {
		c.clock = &steppedClock{now: time.Now()}
		suspend = claimsSuspend(c)
		return suspend
	}, &out, &errb)
	if err := cmd.ParseFlags([]string{"--port", port, "--operator-token-file", operatorTokenFile(t), "--claim", string(architectClaim), "--wait", "10s"}); err != nil {
		t.Fatalf("the flags were refused: %v", err)
	}
	done := make(chan int, 1)
	go func() { done <- suspend(context.Background(), nil) }()

	code := testwait.Receive(t, "legion claims suspend with --wait 10s while its suspension stays held", done)

	if code != 1 || out.String() != "" {
		t.Fatalf("suspend exited %d printing %q while its suspension stayed held, want 1 and nothing printed", code, out.String())
	}
	if want := "is still working after the --wait bound of 10s, its suspension held"; !strings.Contains(errb.String(), want) {
		t.Fatalf("suspend said %q, want %q", errb.String(), want)
	}
	if got, want := lists(), int(10*time.Second/suspendPoll); got != want {
		t.Fatalf("the command listed the claims %d times, want %d, one every suspendPoll of its 10 s", got, want)
	}
}
