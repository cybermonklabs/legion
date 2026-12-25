package writerhold

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// registryHold is what a hold's start reaches: the broker's hold routes on a test Postgres, with
// the row released, and a server holding envoy_sessions, which op reads as a user of exactly
// natsgrant.Operator(OperatorPhaseReleased) and the test writes as an admin.
type registryHold struct {
	t        *testing.T
	records  *holdrecord.Client
	op       *Operator
	js       nats.JetStreamContext
	sessions nats.KeyValue
}

func startRegistryHold(t *testing.T) *registryHold {
	t.Helper()
	requireHoldDatabase(t)
	hub := startGrantHub(t)
	_, _, js := hub.admin(t)
	return &registryHold{t: t, records: releasedRecords(t), js: js, sessions: sessionRegistry(t, js),
		op: &Operator{Connect: func(context.Context) (*nats.Conn, error) {
			return hub.operator(t, natsgrant.OperatorPhaseReleased), nil
		}}}
}

func releasedRecords(t *testing.T) *holdrecord.Client {
	t.Helper()
	records := holdrecordtest.Start(t).Client(t)
	require.NoError(t, records.Bootstrap(t.Context()))
	return records
}

func sessionRegistry(t *testing.T, js nats.JetStreamContext) nats.KeyValue {
	t.Helper()
	config, ok := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	require.True(t, ok)
	sessions, err := js.CreateKeyValue(&config)
	require.NoError(t, err)
	return sessions
}

func sessionEntry(t *testing.T, id, plugin, version string) []byte {
	t.Helper()
	value, err := json.Marshal(session.SessionEntry{SessionID: id, MachineID: "host-a", UpdatedAt: 1, Projects: []string{},
		Plugin: plugin, PluginVersion: version})
	require.NoError(t, err)
	return value
}

func (r *registryHold) register(id, plugin, version string) {
	r.t.Helper()
	r.put(id, sessionEntry(r.t, id, plugin, version))
}

func (r *registryHold) put(key string, value []byte) {
	r.t.Helper()
	_, err := r.sessions.Put(key, value)
	require.NoError(r.t, err)
}

func (r *registryHold) row() holdrecord.Row {
	r.t.Helper()
	row, err := r.records.Row(r.t.Context())
	require.NoError(r.t, err)
	return row
}

// begin starts a hold of w and returns its id, what the start reported and its error.
func (r *registryHold) begin(w holdrecord.Workflow) (string, string, error) {
	r.t.Helper()
	var report bytes.Buffer
	id, err := startHold(r.t.Context(), r.records, r.op, w, "the row's hold", &report)
	r.t.Logf("start of a %s hold: id %q, error %v\n%s", w, id, err, report.String())
	return id, report.String(), err
}

func namesSession(text, id string) bool { return strings.Contains(text, "session "+id+" runs ") }

func TestHoldAStartRefusesEachLiveBuildThatExitsWhenRefused(t *testing.T) {
	r := startRegistryHold(t)
	rows := []struct {
		id, plugin, version string
		refused             bool
	}{
		{"ses_claude_4_6_9", "@sjawhar/claude-envoy", "4.6.9", false},
		{"ses_claude_4_6_21", "@sjawhar/claude-envoy", "4.6.21", false},
		{"ses_claude_4_7_0", "@sjawhar/claude-envoy", "4.7.0", true},
		{"ses_claude_4_9_9", "@sjawhar/claude-envoy", "4.9.9", true},
		{"ses_claude_4_10_0", "@sjawhar/claude-envoy", "4.10.0", true},
		{"ses_claude_4_15_2", "@sjawhar/claude-envoy", "4.15.2", true},
		{"ses_claude_4_15_3", "@sjawhar/claude-envoy", "4.15.3", false},
		{"ses_claude_4_15_10", "@sjawhar/claude-envoy", "4.15.10", false},
		{"ses_claude_4_80_0", "@sjawhar/claude-envoy", "4.80.0", false},
		{"ses_claude_5_0_0", "@sjawhar/claude-envoy", "5.0.0", false},
		{"ses_codex_4_6_9", "@sjawhar/codex-envoy", "4.6.9", false},
		{"ses_codex_4_7_0", "@sjawhar/codex-envoy", "4.7.0", true},
		{"ses_codex_4_15_2", "@sjawhar/codex-envoy", "4.15.2", true},
		{"ses_codex_4_15_3", "@sjawhar/codex-envoy", "4.15.3", false},
		{"ses_pi_4_9_0", "@sjawhar/pi-envoy", "4.9.0", false},
		{"ses_no_plugin", "", "", false},
	}
	for _, row := range rows {
		r.register(row.id, row.plugin, row.version)
	}
	r.register("ses_updated", "@sjawhar/claude-envoy", "4.9.0")
	r.register("ses_updated", "@sjawhar/claude-envoy", "4.16.1")
	r.register("ses_ended", "@sjawhar/claude-envoy", "4.9.0")
	require.NoError(t, r.sessions.Delete("ses_ended"))
	r.put(kvrecords.HoldBarrierKey, []byte("an-earlier-hold"))

	_, report, err := r.begin(holdrecord.WorkflowStreamsUpdate)
	requireRefusal(t, err, StepPreflight)
	for _, row := range rows {
		require.Equal(t, row.refused, namesSession(err.Error(), row.id), "%s %s: the refusal %v", row.plugin, row.version, err)
		if row.refused {
			require.Contains(t, err.Error(), fmt.Sprintf("session %s runs %s %q", row.id, row.plugin, row.version))
			require.NoError(t, r.sessions.Delete(row.id))
		}
	}
	require.False(t, namesSession(err.Error(), "ses_updated"), "the entry an update replaced refused the hold: %v", err)
	require.False(t, namesSession(err.Error(), "ses_ended"), "a deleted entry refused the hold: %v", err)
	require.Empty(t, report, "the start listed an entry that is no source build")

	_, report, err = r.begin(holdrecord.WorkflowStreamsUpdate)
	require.NoError(t, err, "a registry with no build that exits when refused")
	require.Empty(t, report)
}

func TestHoldAStartListsSourceBuildsAndRefusesAVersionItCannotRead(t *testing.T) {
	r := startRegistryHold(t)
	source := map[string]string{"ses_claude_source": "@sjawhar/claude-envoy", "ses_codex_source": "@sjawhar/codex-envoy"}
	for id, plugin := range source {
		r.register(id, plugin, "source")
	}
	r.put("ses_no_entry", []byte("not an entry"))
	unreadable := map[string]string{
		"ses_absent":     "",
		"ses_two_parts":  "4.16",
		"ses_commit":     "1f2e3d4c5b6a",
		"ses_prerelease": "4.16.1-rc.1",
		"ses_other_word": "Source",
	}
	for id, version := range unreadable {
		r.register(id, "@sjawhar/claude-envoy", version)
	}
	r.put("ses_number", []byte(`{"session_id":"ses_number","plugin_version":4,"plugin":"@sjawhar/codex-envoy"}`))
	unreadable["ses_number"] = ""

	_, _, err := r.begin(holdrecord.WorkflowStreamsUpdate)
	requireRefusal(t, err, StepPreflight)
	for id := range unreadable {
		require.True(t, namesSession(err.Error(), id), "the refusal does not name %s: %v", id, err)
		require.NoError(t, r.sessions.Delete(id))
	}
	for id := range source {
		require.False(t, namesSession(err.Error(), id), "the refusal names the source build of %s: %v", id, err)
	}

	id, report, err := r.begin(holdrecord.WorkflowStreamsUpdate)
	require.NoError(t, err, "a registry whose only unread versions are source")
	require.NotEmpty(t, id)
	for id, plugin := range source {
		require.Contains(t, report, fmt.Sprintf("session %s runs %s %q", id, plugin, "source"))
	}
	require.Contains(t, report, "ses_no_entry")
	journal, _, err := r.records.Journal(t.Context(), id)
	require.NoError(t, err)
	require.Empty(t, journal.Step1, "a planned hold journals no session")
}

func TestHoldARefusedStartLeavesTheRowReleasedAndTakesNoHoldID(t *testing.T) {
	r := startRegistryHold(t)
	r.register("ses_old", "@sjawhar/claude-envoy", "4.9.0")
	before := r.row()

	id, _, err := r.begin(holdrecord.WorkflowStreamsUpdate)
	requireRefusal(t, err, StepPreflight, "ses_old")
	require.Empty(t, id, "the refused start took a hold id")
	require.Equal(t, before, r.row(), "the refused start moved the row")

	require.NoError(t, r.sessions.Delete("ses_old"))
	id, _, err = r.begin(holdrecord.WorkflowStreamsUpdate)
	require.NoError(t, err, "a start after a refused one, with no abort between")
	after := r.row()
	require.Equal(t, before.Gen+1, after.Gen)
	require.Equal(t, id, after.HoldID)
	require.Equal(t, natsgrant.OperatorPhasePrepare, after.Phase)
}

// grantedOperator is an operator of grant on a server with no stream, and an admin of it.
func grantedOperator(t *testing.T, grant natsgrant.Permissions) (*Operator, *nats.Conn) {
	t.Helper()
	seed, operator := testnats.User(t)
	_, admin := testnats.User(t)
	_, url := testnats.StartConfig(t, fmt.Sprintf("jetstream {}\nauthorization { users = [ { nkey: %q, permissions: %s }, { nkey: %q } ] }\nno_auth_user: %q\n",
		operator, permissionsConfig(grant), admin, admin), []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	return &Operator{Connect: func(context.Context) (*nats.Conn, error) {
		return testnats.ConnectSeed(t, url, seed, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	}}, conn
}

// directGets is an operator of the released grant whose direct gets of envoy_sessions answer plays
// in their order, a nil answer being none, and the first requests so far.
func directGets(t *testing.T, answer func(n int) *nats.Msg) (*Operator, func() []string) {
	t.Helper()
	op, conn := grantedOperator(t, natsgrant.Operator(natsgrant.OperatorPhaseReleased))
	asked := make(chan string, 16)
	n := 0
	_, err := conn.Subscribe("$JS.API.DIRECT.GET.KV_"+bus.SessionBucket, func(request *nats.Msg) {
		select {
		case asked <- string(request.Data):
		default:
		}
		n++
		if reply := answer(n); reply != nil {
			_ = request.RespondMsg(reply)
		}
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	return op, func() []string {
		var requests []string
		for {
			select {
			case request := <-asked:
				requests = append(requests, request)
			default:
				return requests
			}
		}
	}
}

func directEntry(t *testing.T, seq uint64, subject, version string) *nats.Msg {
	t.Helper()
	id := subject[strings.LastIndex(subject, ".")+1:]
	return &nats.Msg{Data: sessionEntry(t, id, "@sjawhar/claude-envoy", version), Header: nats.Header{
		nats.JSStream: {"KV_" + bus.SessionBucket}, nats.JSSubject: {subject}, nats.JSSequence: {strconv.FormatUint(seq, 10)},
		nats.JSTimeStamp: {"2026-12-25T05:00:00Z"}}}
}

func directStatus(code, description string) *nats.Msg {
	return &nats.Msg{Header: nats.Header{"Status": {code}, "Description": {description}}}
}

func TestHoldAStartReadsTheSessionsWithOneGetForEachUntilNoneFollows(t *testing.T) {
	op, requests := directGets(t, func(n int) *nats.Msg {
		switch n {
		case 1:
			return directEntry(t, 7, "$KV.envoy_sessions.ses_a", "4.9.0")
		case 2:
			return directEntry(t, 12, "$KV.envoy_sessions.ses_b", "4.16.1")
		}
		return directStatus("404", "Message Not Found")
	})
	builds, err := readSessionBuilds(t.Context(), op, sessionBuildsWithin)
	require.NoError(t, err)
	require.Equal(t, map[string]sessionBuild{
		"ses_a": {plugin: "@sjawhar/claude-envoy", version: "4.9.0"},
		"ses_b": {plugin: "@sjawhar/claude-envoy", version: "4.16.1"},
	}, builds)
	asked := requests()
	require.Len(t, asked, 3)
	for i, seq := range []int{1, 8, 13} {
		require.JSONEq(t, fmt.Sprintf(`{"seq":%d,"next_by_subj":"$KV.envoy_sessions.>"}`, seq), asked[i])
	}
}

func TestHoldAReadOfTheSessionsThatDoesNotReachTheEndIsNoReading(t *testing.T) {
	for _, row := range []struct {
		name   string
		second func(n int) *nats.Msg
	}{
		{"no answer", func(int) *nats.Msg { return nil }},
		{"another status", func(int) *nats.Msg { return directStatus("408", "Bad Request") }},
		{"an answer with no headers", func(int) *nats.Msg { return &nats.Msg{Data: []byte(`{"error":{"code":400}}`)} }},
		{"a message of another bucket", func(int) *nats.Msg { return directEntry(t, 8, "$KV.envoy_roles.ses_b", "4.16.1") }},
		{"the entry read before", func(int) *nats.Msg { return directEntry(t, 7, "$KV.envoy_sessions.ses_a", "4.9.0") }},
		{"an entry at every request", func(n int) *nats.Msg {
			return directEntry(t, uint64(6+n), "$KV.envoy_sessions.ses_b", "4.16.1")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			op, _ := directGets(t, func(n int) *nats.Msg {
				if n == 1 {
					return directEntry(t, 7, "$KV.envoy_sessions.ses_a", "4.9.0")
				}
				return row.second(n)
			})
			builds, err := readSessionBuilds(t.Context(), op, 3*time.Second)
			require.Error(t, err, "the read ended with %v", builds)
			require.Contains(t, builds, "ses_a", "the entry read before the failure is lost")
		})
	}
}

func TestHoldAReadOfTheSessionsThatTheGrantRefusesNamesItsSubject(t *testing.T) {
	const row = "$JS.API.DIRECT.GET.KV_envoy_sessions"
	grant := natsgrant.Operator(natsgrant.OperatorPhaseReleased)
	require.Contains(t, grant.Publish, row)
	grant.Publish = slices.DeleteFunc(grant.Publish, func(entry string) bool { return entry == row })
	op, _ := grantedOperator(t, grant)
	_, err := readSessionBuilds(t.Context(), op, time.Second)
	require.ErrorContains(t, err, "permissions violation")
	require.ErrorContains(t, err, `Publish to "`+row+`"`)
	require.NotContains(t, err.Error(), "\n")
}

func TestHoldAStartReadsEverySessionThroughAnImportThatPassesOneReply(t *testing.T) {
	seed, operator := testnats.User(t)
	_, admin := testnats.User(t)
	_, url := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
accounts {
  STORE {
    jetstream: enabled
    users: [ { nkey: %q } ]
    exports: [ { service: "$JS.API.>" } ]
  }
  CLIENTS {
    users: [ { nkey: %q, permissions: %s } ]
    imports: [ { service: { account: STORE, subject: "$JS.API.>" } } ]
  }
}
no_auth_user: %q
`, admin, operator, permissionsConfig(natsgrant.Operator(natsgrant.OperatorPhaseReleased)), admin), []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)
	sessions := sessionRegistry(t, js)
	for _, id := range []string{"ses_a", "ses_b", "ses_c"} {
		_, err := sessions.Put(id, sessionEntry(t, id, "@sjawhar/claude-envoy", "4.16.1"))
		require.NoError(t, err)
	}
	builds, err := readSessionBuilds(t.Context(), &Operator{Connect: func(context.Context) (*nats.Conn, error) {
		return testnats.ConnectSeed(t, url, seed, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	}}, sessionBuildsWithin)
	require.NoError(t, err)
	require.Equal(t, []string{"ses_a", "ses_b", "ses_c"}, sortedKeys(builds))
}

func TestHoldOnlyARecoveryStartsOverABuildThatExitsOrAnUnreadRegistry(t *testing.T) {
	recoveries := map[holdrecord.Workflow]bool{
		holdrecord.WorkflowSelectionRecovery: true, holdrecord.WorkflowBucketsRestore: true,
		holdrecord.WorkflowCutover: false, holdrecord.WorkflowRollback: false, holdrecord.WorkflowBucketsRecreate: false,
		holdrecord.WorkflowStreamsUpdate: false, holdrecord.WorkflowStreamsCensus: false,
	}
	require.Len(t, workflows(), len(recoveries)+1, "every workflow but hub-restore, whose start also reads disks")
	r := startRegistryHold(t)
	end := func(id string) {
		_, err := r.records.MoveRow(t.Context(), r.row().Gen, natsgrant.OperatorPhaseReleased, id, "the row's end")
		require.NoError(t, err)
	}
	r.register("ses_old", "@sjawhar/codex-envoy", "4.9.0")
	r.register("ses_new", "@sjawhar/codex-envoy", "4.16.1")
	for w, recovers := range recoveries {
		id, report, err := r.begin(w)
		if !recovers {
			requireRefusal(t, err, StepPreflight, "ses_old")
			continue
		}
		require.NoError(t, err, "a %s hold", w)
		require.Contains(t, report, `session ses_old runs @sjawhar/codex-envoy "4.9.0"`)
		require.False(t, namesSession(report, "ses_new"), report)
		journal, _, err := r.records.Journal(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, map[string]string{"step1_session_build.ses_old": `@sjawhar/codex-envoy "4.9.0"`}, journal.Step1, "a %s hold", w)
		end(id)
	}

	require.NoError(t, r.js.DeleteKeyValue(bus.SessionBucket))
	for w, recovers := range recoveries {
		before := r.row()
		id, report, err := r.begin(w)
		if !recovers {
			requireUnknown(t, err, StepPreflight, "KV_envoy_sessions")
			require.Equal(t, before, r.row(), "a %s hold", w)
			continue
		}
		require.NoError(t, err, "a %s hold", w)
		require.Contains(t, report, "KV_envoy_sessions")
		journal, _, err := r.records.Journal(t.Context(), id)
		require.NoError(t, err)
		require.Contains(t, journal.Step1["step1_sessions_unread"], "KV_envoy_sessions", "a %s hold", w)
		end(id)
	}
}

// Every command that begins a hold makes the read under the grant the hub's auth service answers
// the operator with while the row is released.
func TestHoldEveryCommandThatBeginsAHoldWaitsForAnExitingBuildAndAHubRestoreDoesNot(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	listener, err := nats.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(holdtest.ListenerMachines[0]), nats.NoReconnect())
	require.NoError(t, err)
	defer listener.Close()
	js, err := listener.JetStream()
	require.NoError(t, err)
	_, err = js.Publish("$KV."+bus.SessionBucket+".ses_old", sessionEntry(t, "ses_old", "@sjawhar/claude-envoy", "4.9.0"))
	require.NoError(t, err)
	// Any copy of the bucket may answer a direct get.
	errorPathData(t, h)
	const named = `session ses_old runs @sjawhar/claude-envoy "4.9.0"`

	before := h.row()
	for name, run := range map[string]func() (int, string, string){
		"hold prepare": func() (int, string, string) {
			return h.run(actionPrepare, "--workflow", string(holdrecord.WorkflowStreamsUpdate), "--reason", "planned")
		},
		"hold set": func() (int, string, string) {
			return h.run(actionSet, "--workflow", string(holdrecord.WorkflowStreamsUpdate), "--reason", "planned")
		},
		"streams update": func() (int, string, string) { return h.streamsRun(nil, "update") },
	} {
		code, stdout, stderr := run()
		require.Equal(t, 1, code, "%s: %s", name, stderr)
		require.Contains(t, stderr, named, name)
		require.Empty(t, stdout, name)
		require.Equal(t, before, h.row(), "%s moved the row", name)
	}

	measured := h.measure(t.Context())
	require.Zero(t, measured.code, "a measure hold, which refuses no dial, was refused: %s", measured.stderr)

	code, stdout, stderr := h.run(actionPrepare, "--workflow", string(holdrecord.WorkflowHubRestore), "--reason", "a hub restore")
	require.Zero(t, code, stderr)
	id := h.row().HoldID
	require.Equal(t, id+"\n", stdout, "hold prepare's stdout is not the hold id alone")
	require.Contains(t, stderr, named)
	step1 := h.journal(id).Step1
	require.Equal(t, `@sjawhar/claude-envoy "4.9.0"`, step1["step1_session_build.ses_old"])
	require.NotEmpty(t, step1["step1_disk_id."+holdtest.Claim(0)], "the session took the place of hub-restore's disks")
	code, stdout, _ = h.run(actionStatus)
	require.Zero(t, code)
	require.Contains(t, stdout, `ses_old ran @sjawhar/claude-envoy "4.9.0"`)
}
