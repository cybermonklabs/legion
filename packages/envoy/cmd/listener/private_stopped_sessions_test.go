package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAStoppedPrivateProjectsSessionIsNeitherReadNorSentToByATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	stopped := "/v1/registry/" + privOwner + "?include=stopped"
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, privTopic), http.StatusOK, "PRIV's session's registration")
		requireStatus(t, stopSession(t, rig.mux, privOwner, ""), http.StatusOK, "PRIV's session's stop")
		testwait.Eventually(t, "the known-session record of PRIV's stopped session", func() bool {
			record, recorded := rig.deps.known.Get(privOwner)
			return recorded && slices.Equal(record.ScopeProjects(), []string{"PRIV"})
		})
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	stored := func(t *testing.T, rig *privateRig) bool {
		t.Helper()
		_, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(privOwner))
		if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("read the stream's last message on %s: %v", contracts.LegacyAgentSubject(privOwner), err)
		}
		return err == nil
	}
	reached := func(t *testing.T, rig *privateRig, read, send func(method, path, body string) *httptest.ResponseRecorder) {
		t.Helper()
		answer := read(http.MethodGet, stopped, "")
		requireStatus(t, answer, http.StatusOK, "the read of the stopped session")
		var info listenerwire.StoppedSessionInfo
		if err := json.Unmarshal(answer.Body.Bytes(), &info); err != nil || !slices.Contains(info.Topics, privTopic) {
			t.Errorf("the read of the stopped session answers %s, want it with %s", answer.Body.String(), privTopic)
		}
		requireStatus(t, read(http.MethodGet, "/v1/interests/"+privOwner, ""), http.StatusOK, "the read of the stopped session's interests")
		requireStatus(t, send(http.MethodPost, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's session"}`, privOwner, privIntruder)), http.StatusOK, "the send to the stopped session")
		if !stored(t, rig) {
			t.Errorf("the send to the stopped session stored nothing on its agent subject")
		}
		awaitWake(t, rig.wakes, wakeKindAgent, privOwner)
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.namedToken(privIntruder, "INFRA")
		for path, unknown := range map[string]string{
			stopped:                      "/v1/registry/ses_no_such_session?include=stopped",
			"/v1/interests/" + privOwner: "/v1/interests/ses_no_such_session",
		} {
			hidden, never := rig.call(t, http.MethodGet, token, path, ""), rig.call(t, http.MethodGet, token, unknown, "")
			requireStatus(t, hidden, http.StatusNotFound, "GET "+path)
			if want := strings.ReplaceAll(never.Body.String(), "ses_no_such_session", privOwner); hidden.Body.String() != want {
				t.Errorf("GET %s answers %s, want the answer of a session no listener has heard of, %s", path, hidden.Body.String(), want)
			}
		}
		send := rig.sendTo(t, token, privOwner)
		requireStatus(t, send, http.StatusNotFound, "the send to the stopped session")
		if stored(t, rig) {
			t.Errorf("the refused send stored a message on %s", contracts.LegacyAgentSubject(privOwner))
		}
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, privOwner)
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		token := rig.namedToken(privIntruder, "INFRA")
		call := func(method, path, body string) *httptest.ResponseRecorder {
			return rig.call(t, method, token, path, body)
		}
		reached(t, rig, call, call)
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.personToken(privIntruder, "INFRA", "PRIV")
		call := func(method, path, body string) *httptest.ResponseRecorder {
			return rig.call(t, method, token, path, body)
		}
		reached(t, rig, call, call)
	})
	t.Run("Dispatch account (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		call := func(method, path, body string) *httptest.ResponseRecorder {
			return rig.callDispatch(t, method, path, body)
		}
		reached(t, rig, call, call)
	})
}

func TestTheHandOffHoldOfAStoppedLegionAgent(t *testing.T) {
	t.Parallel()
	listed := func(projects ...string) *privateProjects {
		copied := newPrivateProjects(nil, logging.New("test"))
		copied.recordRead(projects, "", copied.now())
		return copied
	}
	private, public, blind := listed("PRIV"), listed(), newPrivateProjects(nil, logging.New("test"))
	privAgent := legionAgentEntry("ses_priv_agent", "PRIV-7", "architect")
	byRole := legionagents.Entry{SessionID: "ses_priv_role_agent", RoleToken: privRole}
	nameless := legionagents.Entry{SessionID: "ses_nameless_agent"}
	for _, row := range []struct {
		name   string
		named  []string
		source *privateProjects
		agent  legionagents.Entry
		want   error
	}{
		{"an agent of PRIV, PRIV private", []string{"INFRA"}, private, privAgent, errHidden},
		{"an agent of PRIV by its role token, PRIV private", []string{"INFRA"}, private, byRole, errHidden},
		{"an agent of no project, PRIV private", []string{"INFRA"}, private, nameless, errHidden},
		{"an agent of no project, a token naming PRIV", []string{"INFRA", "PRIV"}, private, nameless, nil},
		{"an agent of no project, no project private", []string{"INFRA"}, public, nameless, nil},
		{"an agent of PRIV, a token naming PRIV", []string{"INFRA", "PRIV"}, private, privAgent, nil},
		{"an agent of PRIV, PRIV public", []string{"INFRA"}, public, privAgent, nil},
		{"an agent of INFRA, PRIV private", []string{"INFRA"}, private, legionAgentEntry("ses_infra_agent", "INFRA-7", "architect"), nil},
		{"an agent of PRIV, no list", []string{"INFRA"}, blind, privAgent, errPrivateProjectsUnknown},
	} {
		hold := &privateHold{allowed: row.named, source: row.source}
		if got := hold.agentRefusal(row.agent); !errors.Is(got, row.want) || (got == nil) != (row.want == nil) {
			t.Errorf("%s: agentRefusal = %v, want %v", row.name, got, row.want)
		}
	}
	var none *privateHold
	if got := none.agentRefusal(privAgent); got != nil {
		t.Errorf("a request the rule does not hold: agentRefusal = %v, want nil", got)
	}
}

func TestAStoppedLegionAgentOfAPrivateProjectIsNotHandedOffToATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const agent = "ses_priv_legion_agent"
	body := func(target string, optOut bool) string {
		return fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's architect","handoff":%t}`, target, privIntruder, !optOut)
	}
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		withLegionAgent(t, rig.deps, legionAgentEntry(agent, "PRIV-7", "architect"))
		requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the INFRA session's registration")
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	reached := func(t *testing.T, rig *privateRig, send func(body string) *httptest.ResponseRecorder) {
		t.Helper()
		requireStatus(t, send(body(agent, false)), http.StatusOK, "the send handed to the agent's daemon")
		if count, _ := handoffs(t, rig.harness.client, agent); count != 1 {
			t.Errorf("the stream holds %d hand-offs for %s, want 1", count, agent)
		}
		requireStatus(t, send(body(agent, true)), http.StatusNotFound, "the send that opted out of the hand-off")
		awaitWake(t, rig.wakes, wakeKindAgent, agent)
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.namedToken(privIntruder, "INFRA")
		sends := map[bool]*httptest.ResponseRecorder{}
		for _, optOut := range []bool{false, true} {
			sends[optOut] = rig.call(t, http.MethodPost, token, sendRoute, body(agent, optOut))
			requireStatus(t, sends[optOut], http.StatusNotFound, fmt.Sprintf("the INFRA token's send to the agent (opted out %t)", optOut))
		}
		if count, data := handoffs(t, rig.harness.client, agent); count != 0 {
			t.Errorf("the stream holds %d hand-offs for %s, want none; the last: %s", count, agent, data)
		}
		if _, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(agent)); !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Errorf("the refused sends stored a message on %s: %v", contracts.LegacyAgentSubject(agent), err)
		}
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, agent)
		for _, optOut := range []bool{false, true} {
			answer, never := sends[optOut], rig.call(t, http.MethodPost, token, sendRoute, body("ses_no_such_session", optOut))
			if want := strings.ReplaceAll(never.Body.String(), "ses_no_such_session", agent); never.Code != http.StatusNotFound || answer.Body.String() != want || strings.Contains(answer.Body.String(), "handoff") {
				t.Errorf("the refused send (opted out %t) answers %s, want the answer of a session no listener has heard of, %d %s", optOut, answer.Body.String(), never.Code, want)
			}
		}
		hidden, never := rig.call(t, http.MethodGet, token, "/v1/registry/"+agent, ""), rig.call(t, http.MethodGet, token, "/v1/registry/ses_no_such_session", "")
		if want := strings.ReplaceAll(never.Body.String(), "ses_no_such_session", agent); hidden.Code != http.StatusNotFound || hidden.Body.String() != want {
			t.Errorf("the lookup of the agent answers %d %s, want 404 %s", hidden.Code, hidden.Body.String(), want)
		}
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		token := rig.namedToken(privIntruder, "INFRA")
		if lookup := rig.call(t, http.MethodGet, token, "/v1/registry/"+agent, ""); !strings.Contains(lookup.Body.String(), `"handoff":true`) {
			t.Errorf("the lookup of the agent answers %s, want handoff true", lookup.Body.String())
		}
		reached(t, rig, func(body string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodPost, token, sendRoute, body)
		})
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.personToken(privIntruder, "INFRA", "PRIV")
		reached(t, rig, func(body string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodPost, token, sendRoute, body)
		})
	})
	t.Run("Dispatch account (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		reached(t, rig, func(body string) *httptest.ResponseRecorder {
			return rig.callDispatch(t, http.MethodPost, sendRoute, body)
		})
	})
}
