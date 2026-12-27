package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

const servingStepSetting = "DISPATCH_NATIVE_REMOVAL_STEP"

func servingDispatchBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Dir: "../../../cmd/dispatch", Flags: []string{"-tags", "testhooks"}})
}

func servingDispatchCommand(t *testing.T, environment map[string]string, args ...string) *exec.Cmd {
	t.Helper()
	home := t.TempDir()
	values := map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home, "DISPATCH_WEB_DIST": home,
		"DISPATCH_AGENT_TOKEN": "agent-token", "DATABASE_URL": "postgres://dispatch@127.0.0.1:1/dispatch",
	}
	maps.Copy(values, environment)
	cmd := exec.CommandContext(testwait.Context(t), servingDispatchBinary(t), args...)
	cmd.Dir = home
	for _, name := range slices.Sorted(maps.Keys(values)) {
		cmd.Env = append(cmd.Env, name+"="+values[name])
	}
	return cmd
}

func runServingDispatch(t *testing.T, environment map[string]string, args ...string) (int, string) {
	t.Helper()
	cmd := servingDispatchCommand(t, environment, args...)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil {
		require.True(t, errors.As(err, &exit) && exit.ExitCode() >= 0, "%v: %v\n%s", args, err, output)
	}
	return cmd.ProcessState.ExitCode(), string(output)
}

type servingProcess struct {
	*cmdtest.Process
	url string
}

func startServingProcess(t *testing.T, database *store.Store, step string, environment map[string]string) *servingProcess {
	t.Helper()
	held := cmdtest.HoldPort(t)
	values := map[string]string{
		"DATABASE_URL": database.Pool.Config().ConnString(), servingStepSetting: step,
		"DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
		"DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": strconv.Itoa(held.Port), "DISPATCH_TEST_HOOKS": "1",
		"DISPATCH_SIGNING_KEY": "first-serving-signing-key",
	}
	if environment["NATS_URLS"] == "" {
		values["DISPATCH_NATS_DISABLED"] = "1"
	}
	maps.Copy(values, environment)
	cmd := servingDispatchCommand(t, values)
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	p := &servingProcess{Process: cmdtest.Start(t, "Dispatch", cmd), url: "http://" + held.Addr}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", p.Output.String())
		}
	})
	p.WaitForOutput(t, `msg="dispatch: listening" addr=`+held.Addr)
	testwait.Until(t, "Dispatch to answer /healthz 200", func() (string, bool) {
		status, body := p.send(t, http.MethodGet, "/healthz", nil, nil)
		return string(body), status == http.StatusOK
	})
	return p
}

func (p *servingProcess) send(t *testing.T, method, path string, body any, header map[string]string) (int, []byte) {
	t.Helper()
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.url+path, bytes.NewReader(encoded))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	for name, value := range header {
		request.Header.Set(name, value)
	}
	response, err := servingClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, answer
}

var servingPerson = map[string]string{"X-Dispatch-User": "alice"}

func (p *servingProcess) stop(t *testing.T) {
	t.Helper()
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
}

func (p *servingProcess) unprovenRemovals(t *testing.T) UnprovenSessionRemovals {
	t.Helper()
	status, body := p.send(t, http.MethodPost, "/api/v1/native-removal/_test/tick", nil, servingPerson)
	require.Equal(t, http.StatusOK, status, "%s", body)
	status, body = p.send(t, http.MethodGet, "/healthz", nil, nil)
	require.Equal(t, http.StatusOK, status, "%s", body)
	var health struct {
		NativeRemoval struct {
			UnprovenSessionRemovals UnprovenSessionRemovals `json:"unproven_session_removals"`
		} `json:"native_removal"`
	}
	require.NoError(t, json.Unmarshal(body, &health))
	require.Equal(t, "read", health.NativeRemoval.UnprovenSessionRemovals.State, "%s", body)
	return health.NativeRemoval.UnprovenSessionRemovals
}

type servingProbes struct {
	Step         bool          `json:"step"`
	Unfollow     servingProbed `json:"probe"`
	TransferRead servingProbed `json:"transfer_read_probe"`
}

type servingProbed struct {
	Result string `json:"result"`
}

func (p *servingProcess) probes(t *testing.T) servingProbes {
	t.Helper()
	status, body := p.send(t, http.MethodGet, "/healthz", nil, nil)
	require.Equal(t, http.StatusOK, status, "%s", body)
	var health struct {
		NativeRemoval servingProbes `json:"native_removal"`
	}
	require.NoError(t, json.Unmarshal(body, &health))
	require.NotEmpty(t, health.NativeRemoval.Unfollow.Result, "%s", body)
	require.NotEmpty(t, health.NativeRemoval.TransferRead.Result, "%s", body)
	return health.NativeRemoval
}

func (p *servingProcess) requireProbes(t *testing.T, unfollow, transferRead string) servingProbes {
	t.Helper()
	probes := testwait.Until(t, "/healthz to report both probes made", func() (servingProbes, bool) {
		probes := p.probes(t)
		return probes, probes.Unfollow.Result != "unknown" && probes.TransferRead.Result != "unknown"
	})
	require.Equal(t, unfollow, probes.Unfollow.Result, "the unfollow probe")
	require.Equal(t, transferRead, probes.TransferRead.Result, "the transfer-read probe")
	return probes
}

func (p *servingProcess) createIssue(t *testing.T) string {
	t.Helper()
	status, body := p.send(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "TEST"}, servingPerson)
	require.Equal(t, http.StatusCreated, status, "%s", body)
	status, body = p.send(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Removal"}, servingPerson)
	require.Equal(t, http.StatusCreated, status, "%s", body)
	var issue struct {
		Key string `json:"key"`
	}
	require.NoError(t, json.Unmarshal(body, &issue))
	return issue.Key
}

func startServingBus(t *testing.T) (*removalRecorder, map[string]string) {
	t.Helper()
	_, natsURL := testnats.Start(t)
	return servingBusOn(t, natsURL, natsURL)
}

func startGrantedServingBus(t *testing.T, lacked ...string) (*removalRecorder, map[string]string) {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: prefixServerGrant(servingGrant(t, lacked...))})
	testnats.CreateKeyValueOn(t, testnats.Connect(t, server.AdminURL), &nats.KeyValueConfig{Bucket: native.TransfersBucket})
	recorder, environment := servingBusOn(t, server.AdminURL, server.URL())
	environment["NATS_NKEY_SEED"] = seed
	return recorder, environment
}

func servingBusOn(t *testing.T, admin, natsURL string) (*removalRecorder, map[string]string) {
	t.Helper()
	bustest.ProvisionStream(t, []string{admin}, testnatsstream.Settings{})
	js, err := testnats.Connect(t, admin).JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	require.NoError(t, bustest.ProvisionPrivateProjects(js, 1))
	require.NoError(t, bustest.ProvisionCIEvidence(js, 1))
	prefix, err := listenerwire.CatchupDispatchReplyPrefix(servingIdentity)
	require.NoError(t, err)
	recorder := startRemovalRecorder(t, natsURL, servingIdentity)
	return recorder, map[string]string{"NATS_URLS": recorder.url, "ENVOY_MACHINE_ID": servingIdentity, "DISPATCH_INBOX_PREFIX": prefix}
}

func (r servingRun) case08(t *testing.T) {
	for _, step := range []string{"on", "off"} {
		t.Run("followers_"+step, func(t *testing.T) {
			r.beside(t)
			database := storetest.Open(t)
			if step == "on" {
				writeTurnOnRecord(t, database)
			}
			rig := newBrokerTokenRigOn(t, testServerOptions{store: database})
			fixture := seedProject(t, rig, brokerTestProject, "Followers")
			caller := newBrokerCaller(t)
			const brokerToken = "a-session-token"
			rig.broker.Says(brokerToken, liveNamedToken(caller.jkt))
			unproven := personalTokenHolding(t, database)

			const followed = "ses_case_08"
			ask := openAskAs(t, rig.handler, fixture.issue, "ses_case_08_asker", "Ship it?")
			replyToAskAs(t, rig.handler, fixture.issue, ask, followed, "Hold.")
			reply := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+fixture.issue+"/comments", map[string]any{
				"body": "Friday.", "reply_to": fixture.comment, "actor": map[string]any{"kind": "session", "id": followed},
			})
			require.Equal(t, http.StatusCreated, reply.Code, reply.Body.String())

			for _, path := range []string{"/api/v1/asks/" + ask + "/followers/" + followed, "/api/v1/comments/" + fixture.comment + "/followers/" + followed} {
				requireAnswer(t, "a session's removal of another follower", rig.serve(caller.presenting(t, http.MethodDelete, path, brokerToken, map[string]any{})),
					http.StatusForbidden, "FOLLOWER_FORBIDDEN")
				requireAnswer(t, "a personal token's removal of the session it names",
					agentRequest(t, rig.handler, http.MethodDelete, path, namingSession(followed, nil), unproven), http.StatusNoContent, "")
			}
			require.Empty(t, unprovenRemovalTimes(t, database))
		})
	}
	for _, row := range []struct {
		name, step string
		status     int
	}{{"a", "on", http.StatusForbidden}, {"b", "off", http.StatusNoContent}} {
		t.Run(row.name, func(t *testing.T) {
			r.beside(t)
			database := storetest.Open(t)
			if row.step == "on" {
				writeTurnOnRecord(t, database)
			}
			recorder, environment := startServingBus(t)
			rig := startServingRigOn(t, recorder.url, testnats.CatchupUser{})
			environment["ENVOY_URL"] = rig.follows.url
			environment["ENVOY_ACCOUNT_TOKEN_FILE"] = testEnvoyAccountTokenFile(t, rig.follows.url)
			process := startServingProcess(t, database, row.step, environment)
			key := process.createIssue(t)
			topic := issueSubscriberBase(key) + ".>"
			unproven := personalTokenHolding(t, database)

			reported := UnprovenRemovalTimes{}
			for _, kind := range []struct {
				name, token string
				origin      map[string]any
				at          func(*UnprovenRemovalTimes) **time.Time
			}{
				{"transition", "agent-token", map[string]any{"machine": "box-a", "cwd": "/work"}, func(times *UnprovenRemovalTimes) **time.Time { return &times.Transition }},
				{"tmux", "agent-token", tmuxPaneOrigin, func(times *UnprovenRemovalTimes) **time.Time { return &times.Tmux }},
				{"other", unproven, nil, func(times *UnprovenRemovalTimes) **time.Time { return &times.Other }},
			} {
				session := "ses_case_08_" + kind.name
				rig.heartbeat(t, session, topic)
				status, body := process.send(t, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/"+session,
					namingSession(session, kind.origin), map[string]string{"Authorization": "Bearer " + kind.token})
				require.Equal(t, row.status, status, "%s: %s", kind.name, body)
				if row.status == http.StatusForbidden {
					require.Contains(t, string(body), `"code":"OAUTH_SCOPE_REQUIRED"`)
					require.NotEmpty(t, rig.legacyTopics(t, session))
				} else {
					require.Empty(t, rig.legacyTopics(t, session))
				}
				now := process.unprovenRemovals(t).Kinds
				raised := *kind.at(&now)
				require.NotNil(t, raised, "the time of %s", kind.name)
				*kind.at(&reported) = raised
				require.Equal(t, reported, now, "after the DELETE of %s", kind.name)
			}
			if row.step == "on" {
				require.Zero(t, countEventsOfType(t, database, "subscription.remove_requested"))
			}
			require.Empty(t, recorder.sent())
			process.stop(t)
			require.Equal(t, reported, startServingProcess(t, database, row.step, environment).unprovenRemovals(t).Kinds)
		})
	}
}

func (r servingRun) case09(t *testing.T) {
	unfollow, err := listenerwire.CatchupDispatchUnfollowSubject(servingIdentity)
	require.NoError(t, err)
	for _, row := range []struct {
		name, step             string
		lacked                 []string
		unfollow, transferRead string
	}{
		{"step_on", "on", nil, "permitted", "permitted"},
		{"step_off", "off", nil, "permitted", "permitted"},
		{"without_the_unfollow_row", "on", []string{unfollow}, "refused", "permitted"},
		{"without_the_transfer_rows", "on", natsgrant.DispatchTransferReads(), "permitted", "refused"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r.beside(t)
			database := storetest.Open(t)
			if row.step == "on" {
				writeTurnOnRecord(t, database)
			}
			recorder, environment := startGrantedServingBus(t, row.lacked...)
			probes := startServingProcess(t, database, row.step, environment).requireProbes(t, row.unfollow, row.transferRead)
			require.Equal(t, row.step == "on", probes.Step)
			require.NotEmpty(t, recorder.probed(), "the recorder holds no start probe")
			require.Empty(t, recorder.sent())
		})
	}
}

func (r servingRun) case35(t *testing.T) {
	_, environment := startGrantedServingBus(t)
	environment["DATABASE_URL"] = storetest.Open(t).Pool.Config().ConnString()
	code, output := runServingDispatch(t, environment, "transfers-sighting-record")
	require.Zero(t, code, output)
	require.Contains(t, output, "old none, new ")
	require.NotContains(t, output, servingStepSetting)
}

func (r servingRun) case37(t *testing.T) {
	database := storetest.Open(t)
	writeTurnOnRecord(t, database)
	server, natsURL := testnats.Start(t)
	recorder, environment := servingBusOn(t, natsURL, natsURL)
	server.Stop(t)
	process := startServingProcess(t, database, "on", environment)
	before := process.probes(t)
	require.Equal(t, "unknown", before.Unfollow.Result)
	require.Equal(t, "unknown", before.TransferRead.Result)
	require.Empty(t, recorder.probed())

	server.Start(t)
	process.requireProbes(t, "permitted", "permitted")
	require.NotEmpty(t, recorder.probed())
}

func (r servingRun) case18(t *testing.T) {
	for _, row := range []struct {
		name, refusal string
		setting       map[string]string
	}{
		{"absent", "is unset; the server starts only with it set to on or off", nil},
		{"unparsable", "(expected on or off)", map[string]string{servingStepSetting: "maybe"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, output := runServingDispatch(t, row.setting)
			require.Equal(t, 1, code, output)
			require.Contains(t, output, servingStepSetting)
			require.Contains(t, output, row.refusal)
			require.NotContains(t, output, `msg="dispatch: listening"`)
		})
	}
	t.Run("redeliver_webhooks", func(t *testing.T) {
		code, output := runServingDispatch(t, nil, "redeliver-webhooks", "--since", "1h")
		require.Equal(t, 1, code, output)
		require.Contains(t, output, "redeliver-webhooks: open database:")
		require.NotContains(t, output, servingStepSetting)
	})
}

func (r servingRun) case27(t *testing.T) {
	for _, step := range []string{"on", "off"} {
		t.Run(step, func(t *testing.T) {
			r.beside(t)
			database := storetest.Open(t)
			require.Nil(t, readRecordingSince(t, database))
			environment := map[string]string{}
			if step == "on" {
				writeTurnOnRecord(t, database)
				_, environment = startServingBus(t)
			}
			first := startServingProcess(t, database, step, environment)
			started := first.unprovenRemovals(t).StartedAt
			require.NotNil(t, started)
			require.NoError(t, first.Cmd.Process.Kill())
			first.WaitExit(t, "SIGKILL")
			again := startServingProcess(t, database, step, environment).unprovenRemovals(t).StartedAt
			require.NotNil(t, again)
			require.True(t, started.Equal(*again), "the start time moved from %s to %s across a restart", started, again)
		})
	}
}

func (r servingRun) case34(t *testing.T) {
	back := func(t *testing.T, database *store.Store, columns string, minutes int) {
		t.Helper()
		var assignments []string
		for column := range strings.SplitSeq(columns, ",") {
			assignments = append(assignments, column+" = "+column+" - make_interval(mins => $1)")
		}
		moved, err := database.Pool.Exec(t.Context(), `update unproven_session_removals_since set `+strings.Join(assignments, ", "), minutes)
		require.NoError(t, err)
		require.Equal(t, int64(1), moved.RowsAffected())
	}
	database := storetest.Open(t)
	first := startServingProcess(t, database, "off", nil)
	span := first.unprovenRemovals(t)
	require.NotNil(t, span.SpanStartedAt)
	first.stop(t)

	restarted := startServingProcess(t, database, "off", nil)
	require.Equal(t, span.SpanStartedAt, restarted.unprovenRemovals(t).SpanStartedAt)
	restarted.stop(t)

	for _, gap := range []struct {
		name    string
		minutes int
	}{{"row_1", 11}, {"row_2", 120}} {
		t.Run(gap.name, func(t *testing.T) {
			back(t, database, "heartbeat_at", gap.minutes)
			process := startServingProcess(t, database, "off", nil)
			after := process.unprovenRemovals(t)
			require.NotNil(t, after.SpanStartedAt)
			require.True(t, after.SpanStartedAt.After(*span.SpanStartedAt), "after %d minutes with no process the span still starts at %s", gap.minutes, after.SpanStartedAt)
			require.Equal(t, span.StartedAt, after.StartedAt)
			span = after
			process.stop(t)
		})
	}
	t.Run("row_3", func(t *testing.T) {
		process := startServingProcess(t, database, "off", nil)
		for range 4 {
			back(t, database, "heartbeat_at,span_started_at", 8)
			process.unprovenRemovals(t)
		}
		served := process.unprovenRemovals(t)
		require.True(t, served.SpanStartedAt.Equal(span.SpanStartedAt.Add(-32*time.Minute)), "the span of the serving process starts at %s", served.SpanStartedAt)
		process.stop(t)
		require.Equal(t, served.SpanStartedAt, startServingProcess(t, database, "off", nil).unprovenRemovals(t).SpanStartedAt)
	})
}

func (r servingRun) case42(t *testing.T) {
	for _, row := range []struct {
		name, class string
		setting     map[string]string
	}{
		{"absent", "required", nil},
		{"unparsable", "invalid", map[string]string{servingStepSetting: "maybe"}},
	} {
		t.Run("config_check_"+row.name, func(t *testing.T) {
			code, output := runServingDispatch(t, row.setting, "config", "check")
			require.Equal(t, 1, code, output)
			require.Equal(t, servingStepSetting+": "+row.class+"\n", output)
		})
	}
	for name, args := range map[string][]string{"migrate_wait": {"migrate", "wait"}, "migrate": {"migrate"}} {
		t.Run(name, func(t *testing.T) {
			environment, refusal := map[string]string{}, "127.0.0.1"
			if name == "migrate_wait" {
				environment, refusal = map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MIGRATE_WAIT_ONCE": "1"}, "migrate wait: missing database"
			}
			code, output := runServingDispatch(t, environment, args...)
			require.NotZero(t, code, output)
			require.NotContains(t, output, servingStepSetting)
			require.Contains(t, output, refusal, "the command refused for something other than its database")
		})
	}
}

func (r servingRun) case32EmptySegment(t *testing.T) {
	for _, step := range []string{"on", "off"} {
		database := storetest.Open(t)
		if step == "on" {
			writeTurnOnRecord(t, database)
		}
		recorder, environment := startServingBus(t)
		process := startServingProcess(t, database, step, environment)
		key := process.createIssue(t)
		for version, code := range map[string]string{"v1": "NOT_FOUND", "v2": "NO_ROUTE"} {
			status, body := process.send(t, http.MethodDelete, "/api/"+version+"/issues/"+key+"/subscribers/", nil, servingPerson)
			require.Equal(t, http.StatusNotFound, status, "%s", body)
			require.Contains(t, string(body), `"code":"`+code+`"`)
			require.Contains(t, string(body), "no route for DELETE")
		}
		var recorded int
		require.NoError(t, database.Pool.QueryRow(t.Context(), `select count(*) from events where type like 'subscription.%'`).Scan(&recorded))
		require.Zero(t, recorded)
		require.Empty(t, recorder.sent())
		process.stop(t)
	}
}
