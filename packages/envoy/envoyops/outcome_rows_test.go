package envoyops_test

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func keptFor(recipient string) listenerclienttest.Answer {
	return listenerclienttest.Answer{Status: http.StatusAccepted, Body: `{"event_id":"e-kept","source":"agent","source_event_id":"","topic":"","dedupe_key":"","payload_summary":"","trace_id":"","recipient":"` + recipient + `","kept":true,"kept_until":1}`}
}

func standalone(c *run) { c.r.Env["ENVOY_TOKEN"] = "tok-standalone" }

func problemSteps(p problem.Problem) map[string]problem.Step {
	out := map[string]problem.Step{}
	for _, step := range p.Steps {
		out[step.Step] = step
	}
	return out
}

func wantWords(t *testing.T, text string, pairs ...string) {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		if !regexp.MustCompile(regexp.QuoteMeta(pairs[i]) + `[^;]*\b` + pairs[i+1] + `\b`).MatchString(text) {
			t.Errorf("%q does not say %s for %s", text, pairs[i+1], pairs[i])
		}
	}
}

func outcomeRows() []permitRow {
	grant := grantMember("envoy.send", recipientX, "delivery-1")
	grantKey := referenceGrantKey("envoy.send", recipientX, "delivery-1")
	tokenEcho := refusal(http.StatusForbidden, "refused", "Envoy refused the alias for "+brokerJWT)
	return []permitRow{
		{id: "A41", kind: kindNone,
			setup: func(c *run) {
				standalone(c)
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Receipt: true}, keptFor(recipientY), listenerclienttest.Answer{Drop: true})
			},
			do: broadcastAll, want: permitWant{exit: 75, sends: 4},
			check: func(t *testing.T, c *run) {
				p := c.problem()
				steps := problemSteps(p)
				keys := map[string]bool{}
				for recipient, applied := range map[string]problem.Applied{recipientX: problem.AppliedYes, recipientY: problem.AppliedYes, recipientZ: problem.AppliedUnknown} {
					step := steps[recipient]
					if step.Applied != applied || step.Key == "" {
						t.Errorf("step %s = %+v; want %s with its key", recipient, step, applied)
					}
					keys[step.Key] = true
				}
				if len(keys) != 3 {
					t.Errorf("keys %v; want three distinct keys", keys)
				}
				if !strings.Contains(p.Hint, recipientZ) || !strings.Contains(p.Hint, steps[recipientZ].Key) || strings.Contains(p.Hint, recipientX) || strings.Contains(p.Hint, recipientY) {
					t.Errorf("hint %q; want only the unknown recipient Z with its key", p.Hint)
				}
				wantWords(t, p.Detail, recipientX, "sent", recipientY, "stored", recipientZ, "unknown")
			},
		},
		{id: "A42/mixed", kind: kindNone,
			setup: func(c *run) {
				standalone(c)
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", keptFor(recipientX), listenerclienttest.Answer{Status: http.StatusForbidden, Body: `{"code":"FORBIDDEN","error":"not yours"}`}, listenerclienttest.Answer{Receipt: true})
			},
			do: broadcastAll, want: permitWant{exit: 1, sends: 3},
			check: func(t *testing.T, c *run) {
				p := c.problem()
				steps := problemSteps(p)
				if steps[recipientX].Applied != problem.AppliedYes || steps[recipientY].Applied != problem.AppliedNo || steps[recipientZ].Applied != problem.AppliedYes {
					t.Errorf("steps %+v; want yes, no, yes", p.Steps)
				}
				wantWords(t, p.Detail, recipientX, "stored", recipientY, "failed", recipientZ, "sent")
			},
		},
		{id: "A42/all-accepted", kind: kindNone, setup: standalone, do: broadcastAll, want: permitWant{exit: 0, sends: 3}},
		{id: "A42/caller-key-ignored", kind: kindNone, setup: standalone,
			do: func(c *run) {
				c.value, c.err = c.ops.Broadcast(c.t.Context(), envoyops.BroadcastInput{AllMachines: true, Message: envoyops.Message{Text: "m", IdempotencyKey: "5b7c2d1e-0f3a-4b6c-9d8e-7f6a5b4c3d2e"}})
			},
			want: permitWant{exit: 0, sends: 3},
			check: func(t *testing.T, c *run) {
				keys := map[string]bool{}
				for _, b := range c.bodies("/v1/messages/send") {
					keys[b["idempotency_key"].(string)] = true
				}
				if len(keys) != 3 || keys["5b7c2d1e-0f3a-4b6c-9d8e-7f6a5b4c3d2e"] {
					t.Errorf("keys %v; want each recipient's own key", keys)
				}
			},
		},
		{id: "A43/ordinary", kind: kindNone,
			setup: func(c *run) {
				standalone(c)
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true})
			},
			do: func(c *run) {
				sendTo(recipientX, "")(c)
				first := c.err
				p := envoyops.Problem(first)
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Receipt: true})
				c.value, _ = c.ops.Send(c.t.Context(), envoyops.SendInput{Session: recipientX, Message: envoyops.Message{Text: "m", IdempotencyKey: p.IdempotencyKey}})
				c.err = first
			},
			want: permitWant{exit: 75, sends: 3},
			check: func(t *testing.T, c *run) {
				p := c.problem()
				for _, word := range []string{p.IdempotencyKey, recipientX, "same message", "while the listener still holds the key"} {
					if word == "" || !strings.Contains(p.Hint, word) {
						t.Errorf("hint %q does not name %q", p.Hint, word)
					}
				}
				if n := len(c.r.Listener.Effects("/v1/messages/send")); n != 1 {
					t.Errorf("%d stored across the runs; want one", n)
				}
			},
		},
		{id: "A43/grant", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, grant)},
			setup: func(c *run) {
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true})
			},
			do: sendTo(recipientX, ""), want: permitWant{exit: 75, sends: 2},
			check: func(t *testing.T, c *run) {
				p := c.problem()
				if p.IdempotencyKey != "" || strings.Contains(p.Hint, grantKey) || strings.Contains(p.Hint, "--idempotency-key") || strings.Contains(p.Hint, "same idempotency key") {
					t.Errorf("problem %s; want no caller rerun of the grant key", problemText(p))
				}
			},
		},
		{id: "A43/grant-broadcast", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, grant)},
			setup: func(c *run) {
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true})
			},
			do: broadcastAll, want: permitWant{exit: 75, sends: 2},
			check: func(t *testing.T, c *run) {
				p := c.problem()
				if strings.Contains(p.Hint, grantKey) || strings.Contains(p.Hint, "--idempotency-key "+grantKey) {
					t.Errorf("hint %q offers a rerun with the grant key", p.Hint)
				}
				for _, step := range p.Steps {
					if step.Key == grantKey {
						t.Errorf("step %+v offers the grant key for a rerun", step)
					}
				}
			},
		},
		{id: "A45/socket-detail", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), tokenEcho},
			do: sendTo(recipientX, ""), want: permitWant{exit: 1, status: http.StatusForbidden},
			check: func(t *testing.T, c *run) { holds(t, "the problem", problemText(c.problem()), brokerJWT) },
		},
		{id: "A45/socket-code", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), refusal(http.StatusBadRequest, brokerJWT, "refused")},
			do: sendTo(recipientX, ""), want: permitWant{exit: 1, status: http.StatusBadRequest},
			check: func(t *testing.T, c *run) { holds(t, "the problem", problemText(c.problem()), brokerJWT) },
		},
		{id: "A45/socket-broadcast", kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), tokenEcho},
			do:    broadcastAll, want: permitWant{exit: 1, sends: 1},
			check: func(t *testing.T, c *run) {
				holds(t, "the problem", problemText(c.problem()), brokerJWT)
				data, _ := json.Marshal(c.value)
				holds(t, "the result", string(data), brokerJWT)
			},
		},
		{id: "A45/listener", kind: kindNone,
			setup: func(c *run) {
				c.r.Env["ENVOY_TOKEN"] = "canary-bearer-token"
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusBadRequest, EchoCredentials: true})
			},
			do: sendTo(recipientX, ""), want: permitWant{exit: 1, status: http.StatusBadRequest, sends: 1},
			check: func(t *testing.T, c *run) { holds(t, "the problem", problemText(c.problem()), "canary-bearer-token") },
		},
		{id: "A46", kind: kindNone,
			setup: func(c *run) {
				standalone(c)
				c.r.Listener.Script(http.MethodGet, "/v1/roles/infra-lead", listenerclienttest.Answer{Status: http.StatusNotFound, Header: http.Header{"X-Request-Id": {"req-a46"}}, Body: `{"error":"no live holder","reason":"vacant","claim_revision":0}`})
			},
			do:   func(c *run) { c.value, c.err = c.ops.ViewRole(c.t.Context(), "infra-lead") },
			want: permitWant{exit: 1, code: envoyops.CodeRoleNotHeld, status: http.StatusNotFound},
			check: func(t *testing.T, c *run) {
				p := c.problem()
				if p.RequestID != "req-a46" || p.IdempotencyKey != "" || !strings.Contains(p.Detail, "no live holder") {
					t.Errorf("problem %s; want the request id, no key and the words no live holder", problemText(p))
				}
				if n := len(c.r.Listener.Requests()); n != 1 {
					t.Errorf("%d listener requests; want one read", n)
				}
			},
		},
		{id: "T21/no-session", kind: kindNone, setup: standalone, do: viewSelf, want: permitWant{exit: 1, code: envoyops.CodeNoSession},
			check: func(t *testing.T, c *run) {
				for _, word := range []string{agentsession.SocketVar, "agent session"} {
					if !strings.Contains(c.problem().Detail, word) {
						t.Errorf("detail %q does not say how to get a socket or a session (%s)", c.problem().Detail, word)
					}
				}
			},
		},
		{id: "T21/unknown-identity", kind: kindNone,
			setup: func(c *run) {
				c.r.Processes = slices.Clone(c.r.UnderOhMyPi("").Processes)
				delete(c.r.Env, "OMP_SESSION_ID")
			},
			do: viewSelf, want: permitWant{exit: 1, code: envoyops.CodeUnknownIdentity},
			check: func(t *testing.T, c *run) {
				for _, word := range []string{agentsession.SocketVar, "OMP_SESSION_ID"} {
					if !strings.Contains(c.problem().Detail, word) {
						t.Errorf("detail %q does not say how to get a socket or a session (%s)", c.problem().Detail, word)
					}
				}
			},
		},
	}
}
