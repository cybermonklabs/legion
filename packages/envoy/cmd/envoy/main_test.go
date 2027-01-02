package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

func workerEnvoy(t *testing.T) *envoyopstest.Rig {
	return envoyopstest.New(t).WithSocket(t, "", agentsockettest.Session(sessionA,
		`,"title":"Worker fixture","connection":"connected","connected":true,"topics":[{"topic":"notifications.team.infra.all","source":"both"}],"refused":[{"topic":"notifications.team.other.all","reason":"not in the project"}]`))
}

func TestEachCommandAsksForWhatItSaysAndShowsTheAnswer(t *testing.T) {
	t.Parallel()
	info := `{"session_id":"` + sessionB + `","state":"live","machine_id":"pod-4","dir":"/work","title":"Tester fixture","topics":["notifications.agent.` + sessionB + `"],"roles":["infra-tester"],"last_seen":1798862885000}`
	for _, tc := range []struct {
		command, method, route, answer, shown string
		body                                  map[string]any
	}{
		{"topic follow team.infra.all", "POST", "/subscribe", `{"added":["notifications.team.infra.all"],"already":[],"refused":[],"warnings":["slow"]}`, "notifications.team.infra.all", map[string]any{"topics": []any{"team.infra.all"}}},
		{"topic unfollow team.infra.all", "POST", "/unsubscribe", `{"removed":["notifications.team.infra.all"],"kept":[]}`, "notifications.team.infra.all", map[string]any{"topics": []any{"team.infra.all"}}},
		{"topic unfollow --all", "POST", "/unsubscribe", `{"removed":[],"kept":["notifications.agent.` + sessionA + `"]}`, sessionA, map[string]any{"topics": nil}},
		{"role claim infra-lead", "POST", "/role", `{"role":"infra-lead","released":"infra-helper","warnings":[]}`, "infra-lead", map[string]any{"role": "infra-lead"}},
		{"inbox view --limit 2", "GET", "/inbox", `{"messages":[{"id":"m1","at":"2026-12-30T05:01:12Z","from":"` + sessionB + `","topic":"direct","text":"Use main.","state":"saved"}]}`, "Use main.", nil},
		{"topic list", "GET", "/session", "", "not in the project", nil},
		{"session view --self", "GET", "/session", "", sessionA, nil},
		{"session list --title Tester --limit 5", "GET", "/v1/sessions", "[" + info + "]", "Tester fixture", nil},
		{"session view " + sessionB, "GET", "/v1/sessions", "[" + info + "]", sessionB, nil},
		{"role view infra-tester", "GET", "/v1/roles/infra-tester", `{"role":"infra-tester","holder":"` + sessionB + `","holder_state":"live","title":"Tester fixture"}`, "infra-tester", nil},
		{"session send " + sessionB + " --message-file - --in-reply-to m1 --urgency high --expects-reply false --idempotency-key key-1", "POST", "/v1/messages/send", `{"event_id":"e1","recipient":"` + sessionB + `","state":"connected"}`, "e1", map[string]any{"source": "agent", "source_session": sessionA, "message": "Is main green?", "in_reply_to": "m1", "urgency": "high", "expects_reply": false, "idempotency_key": "key-1", "target_session": sessionB}},
		{"topic publish notifications.role.infra-tester --message-file - --keep=false --idempotency-key key-1", "POST", "/v1/messages/publish", `{"event_id":"e1","holder":"` + sessionB + `","holder_state":"live"}`, "e1", map[string]any{"source": "agent", "source_session": sessionA, "message": "Is main green?", "topic": "notifications.role.infra-tester", "keep": false, "idempotency_key": "key-1"}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			t.Parallel()
			rig := workerEnvoy(t)
			remote := strings.HasPrefix(tc.route, "/v1/")
			if remote {
				rig.Listener.Script(tc.method, tc.route, listenerclienttest.Answer{Body: tc.answer, Header: http.Header{listenerwire.SessionsTotalHeader: {"1"}}})
			} else if tc.answer != "" {
				rig.Socket.Script(tc.method, tc.route, agentsockettest.Answer{Body: tc.answer})
			}
			args := strings.Fields(tc.command)
			result := rigEnvoy(t, rig, "omp", "Is main green?", args...)
			require.Zero(t, result.exit, result.stderr)
			require.Contains(t, result.stdout, tc.shown)
			var body []byte
			if remote {
				requests := rig.Requests(tc.route)
				require.Len(t, requests, 1)
				require.Equal(t, tc.method, requests[0].Method)
				body = requests[0].Body
				require.Equal(t, []string{sessionA}, rig.Broker.Sessions())
			} else {
				requests := rig.SocketRequests(tc.route)
				require.Len(t, requests, 1)
				require.Equal(t, tc.method, requests[0].Method)
				body = requests[0].Body
			}
			if tc.body == nil {
				require.Empty(t, body)
			} else {
				got := requestBody(t, body)
				for k, v := range tc.body {
					require.Equal(t, v, got[k], k)
				}
			}
			machine := rigEnvoy(t, rig, "omp", "Is main green?", append(args, "--json")...)
			require.Zero(t, machine.exit, machine.stderr)
			if tc.answer != "" && remote {
				want := tc.answer
				if strings.HasPrefix(tc.command, "session view ") {
					want = info
				}
				require.JSONEq(t, want, machine.stdout)
			}
		})
	}
}

func TestAMessageWithoutAnAnswerGoesAgainAsTheSameMessage(t *testing.T) {
	t.Parallel()
	rig := workerEnvoy(t)
	const route = "/v1/messages/send"
	rig.Listener.Script(http.MethodPost, route,
		listenerclienttest.Answer{Drop: true},
		listenerclienttest.Answer{Body: `{"event_id":"e1","recipient":"` + sessionB + `","state":"connected"}`})
	result := send(t, rig, "omp", sessionB)
	require.Zero(t, result.exit, result.stderr)
	requests := rig.Requests(route)
	require.Len(t, requests, 2)
	require.JSONEq(t, string(requests[0].Body), string(requests[1].Body))
	rig.Listener.Script(http.MethodPost, route, listenerclienttest.Answer{Drop: true})
	result = send(t, rig, "omp", sessionB)
	require.Equal(t, outcomeUnknown, result.exit, result.stderr)
	require.Contains(t, result.stderr, "key-1")
	require.Empty(t, result.stdout)
}

func TestARefusalIsShownInItsOwnWordsAndNotTriedAgain(t *testing.T) {
	t.Parallel()
	rig := workerEnvoy(t)
	const body = `{"error":"not now","code":"refused"}`
	rig.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: 403, Body: body})
	rig.Listener.Script(http.MethodGet, "/v1/roles/nobody", listenerclienttest.Answer{Status: 403, Body: body})
	rig.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Status: 403, Body: body})
	for _, args := range [][]string{{"session", "send", sessionB, "--message-file", "-"}, {"role", "claim", "other"}, {"role", "view", "nobody"}} {
		result := rigEnvoy(t, rig, "omp", "Is main green?", args...)
		require.Equal(t, clikit.Failed, result.exit, args)
		require.Contains(t, strings.ToLower(result.stderr), "not now", args)
	}
	require.Len(t, rig.Requests("/v1/messages/send"), 1)
	require.Len(t, rig.Requests("/v1/roles/nobody"), 1)
	require.Len(t, rig.SocketRequests("/role"), 1)
}

func TestACommandWaitsWhileEnvoysProgramStartsAgain(t *testing.T) {
	t.Parallel()
	rig := workerEnvoy(t)
	rig.Env["ENVOY_TEST_SOCKET_TIMEOUT"] = "20ms"
	rig.Socket.Stop()
	result := rigEnvoy(t, rig, "omp", "", "topic", "list")
	require.Equal(t, clikit.Failed, result.exit, result.stderr)
	require.Empty(t, result.stdout)
	rig.Socket.Start()
	result = rigEnvoy(t, rig, "omp", "", "topic", "list")
	require.Zero(t, result.exit, result.stderr)
	delete(rig.Env, "ENVOY_AGENT_SOCKET")
	result = rigEnvoy(t, rig, "omp", "", "topic", "list")
	require.Equal(t, clikit.Failed, result.exit, result.stderr)
	require.Contains(t, result.stderr, "ENVOY_AGENT_SOCKET")
}

func TestTheHelpNamesEachCommandAndAWrongCallIsRefused(t *testing.T) {
	t.Parallel()
	rig := workerEnvoy(t)
	all := rigEnvoy(t, rig, "omp", "")
	require.Zero(t, all.exit, all.stderr)
	for _, path := range []string{"session list", "session view", "session send", "topic list", "topic follow", "topic unfollow", "topic publish", "role claim", "role view", "inbox view"} {
		require.Contains(t, all.stdout, path)
		result := rigEnvoy(t, rig, "omp", "", append(strings.Fields(path), "--help")...)
		require.Zero(t, result.exit, result.stderr)
		require.Contains(t, result.stdout, "envoy "+path)
		require.Contains(t, result.stdout, "--json")
	}
	for _, line := range []string{"session drop", "session send", "session send a", "session send a b --message-file -", "session send a --message-file /there/is/none", "session send a --message-file - --urgency now", "session list more", "session list --limit 0", "session view", "topic follow", "topic unfollow", "topic publish", "role claim", "inbox view --limit 51", "topic list --what"} {
		result := rigEnvoy(t, rig, "omp", "", strings.Fields(line)...)
		require.Equal(t, clikit.BadUsage, result.exit, "%s: %s", line, result.stderr)
		require.NotEmpty(t, result.stderr)
		require.Empty(t, result.stdout)
	}
	require.Empty(t, rig.Socket.Requests())
	expectNothingSent(t, rig)
}
