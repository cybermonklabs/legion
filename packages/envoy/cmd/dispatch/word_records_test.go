package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/wordrecords"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const recordsModelPrefix = "DISPATCH_WORD_RECORDS_MODEL_"

func recordsGroup(w writingSettings) modelGroup { return w.WordRecordsModel }

func recordsSettingCases() map[string]func(*testing.T) {
	return map[string]func(*testing.T){
		"DISPATCH_WORD_RECORDS": func(t *testing.T) {
			if !resolveWith(t, nil).Writing.WordRecords {
				t.Fatal("records default off")
			}
			for _, value := range []string{"on", "off"} {
				if got := resolveWith(t, map[string]string{"DISPATCH_WORD_RECORDS": value}).Writing.WordRecords; got != (value == "on") {
					t.Fatalf("%s = %t", value, got)
				}
			}
			refusedWith(t, map[string]string{"DISPATCH_WORD_RECORDS": "yes"}, `DISPATCH_WORD_RECORDS="yes" (expected on, off or unset)`)
		},
		"DISPATCH_WORD_RECORDS_FROM": func(t *testing.T) {
			if got := resolveWith(t, nil).Writing.WordRecordsFrom.Format(time.RFC3339); got != defaultWordRecordsFrom {
				t.Fatalf("default FROM = %s", got)
			}
			const value = "2026-10-16T03:30:00+03:30"
			if got := resolveWith(t, map[string]string{"DISPATCH_WORD_RECORDS_FROM": value}).Writing.WordRecordsFrom.Format(time.RFC3339); got != value {
				t.Errorf("offset FROM = %s", got)
			}
			refusedWith(t, map[string]string{"DISPATCH_WORD_RECORDS_FROM": "yesterday"}, "DISPATCH_WORD_RECORDS_FROM must be an RFC3339 time")
		},
	}
}

func recordsWholeGroupParses(t *testing.T) {
	for _, kind := range []string{modelKindAzure, modelKindAnthropic} {
		env := azureGroup(recordsModelPrefix, nil)
		if kind == modelKindAnthropic {
			env = anthropicGroup(recordsModelPrefix, nil)
		}
		got := resolveWith(t, env).Writing.WordRecordsModel
		if got.Kind != kind || got.Deployment == "" || got.TokensPerMinute == 0 {
			t.Fatalf("%s = %+v", kind, got)
		}
		if kind == modelKindAzure && (got.TenantID != "tenant-id" || got.ClientID != "client-id" || got.FederatedToken == "") {
			t.Errorf("shared Azure sign-in missing: %+v", got)
		}
	}
}

func recordsPartialGroupRefuses(t *testing.T) {
	for _, field := range []string{"KIND", "ENDPOINT", "DEPLOYMENT", "TOKENS_PER_MINUTE"} {
		refusedWith(t, azureGroup(recordsModelPrefix, map[string]string{recordsModelPrefix + field: ""}), recordsModelPrefix+field+" missing")
		refusedWith(t, anthropicGroup(recordsModelPrefix, map[string]string{recordsModelPrefix + field: ""}), recordsModelPrefix+field+" missing")
	}
	refusedWith(t, anthropicGroup(recordsModelPrefix, map[string]string{recordsModelPrefix + "KEY_FILE": ""}), recordsModelPrefix+"KEY_FILE missing")
}

func recordsStandInNeedsHooks(t *testing.T) {
	refusedWith(t, standInGroup(recordsModelPrefix, "anthropic", map[string]string{"DISPATCH_TEST_HOOKS": ""}), "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_MODEL_URL")
	for _, kind := range []string{"azure", "anthropic"} {
		got := resolveWith(t, standInGroup(recordsModelPrefix, kind, nil)).Writing.WordRecordsModel
		if !got.StandIn || got.Kind != kind || got.Endpoint != "http://127.0.0.1:9040" || got.KeyFile != "" || got.TenantID != "" {
			t.Errorf("stand-in %s = %+v", kind, got)
		}
		for _, field := range []string{"ENDPOINT", "KEY_FILE", "SCOPE"} {
			refusedWith(t, standInGroup(recordsModelPrefix, kind, map[string]string{recordsModelPrefix + field: "x"}), recordsModelPrefix+field)
		}
	}
}

func recordsGroupEffort(t *testing.T) {
	for _, kind := range []string{"azure", "anthropic"} {
		cfg := resolveWith(t, standInGroup(recordsModelPrefix, kind, nil)).Writing.WordRecordsModel
		model, err := cfg.agentloopModel()
		if err != nil {
			t.Fatal(err)
		}
		want := ""
		if kind == "anthropic" {
			want = "off"
		}
		if model.Effort != want || model.ID != cfg.Deployment {
			t.Errorf("%s: %+v", kind, model)
		}
	}
}

func recordsQuotaFloor(t *testing.T) {
	least, err := wordRecordsModelSpec.leastCharge(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := modelpace.Charge(utf8.RuneCountInString(wordrecords.SelectPrompt), wordrecords.CallOutputTokens)
	if least != want || least <= wordrecords.CallOutputTokens {
		t.Fatalf("least charge = %d, want selector plus bound %d", least, want)
	}
	at, over := strconv.Itoa(least), strconv.Itoa(least+1)
	refusedWith(t, anthropicGroup(recordsModelPrefix, map[string]string{recordsModelPrefix + "TOKENS_PER_MINUTE": at}), recordsModelPrefix+"TOKENS_PER_MINUTE="+at)
	resolveWith(t, anthropicGroup(recordsModelPrefix, map[string]string{recordsModelPrefix + "TOKENS_PER_MINUTE": over}))
	refusedWith(t, anthropicGroup(recordsModelPrefix, map[string]string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS": "claude-haiku-4-5-20251001=" + at}), "DISPATCH_MODEL_DEPLOYMENT_QUOTAS names")
	resolveWith(t, anthropicGroup(recordsModelPrefix, map[string]string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS": "claude-haiku-4-5-20251001=" + over}))
	// The records floor is independent of Rewrite/Define's selected rule sets.
	refusedWith(t, anthropicGroup(recordsModelPrefix, map[string]string{recordsModelPrefix + "TOKENS_PER_MINUTE": at, "DISPATCH_REVIEWER_RULES": "phrases"}), recordsModelPrefix+"TOKENS_PER_MINUTE="+at)
}

func recordsAnswererQuotaMatchesPacer(t *testing.T) {
	least, err := wordRecordsModelSpec.leastCharge(nil)
	if err != nil {
		t.Fatal(err)
	}
	// Compare the records-specific boot refusal with the actual shared deployment limiter.
	for _, same := range []bool{true, false} {
		endpoint := "https://chat.example/models"
		if !same {
			endpoint = "https://elsewhere.example/models"
		}
		group := modelGroup{Kind: modelKindAzure, Endpoint: endpoint, Deployment: "chat-deployment", TokensPerMinute: 1000000}
		answerer := resolveWith(t, azureChatEnvironment(nil)).Answerer
		answerer.TokensPerMinute = least
		cfg := writingSettings{WordRecords: true, WordRecordsModel: group}
		err := refuseQuotaNoCallFits(cfg, answerer)
		if same != (err != nil && strings.Contains(err.Error(), "the records job's")) {
			t.Errorf("records boot refusal on shared deployment %t: %v", same, err)
		}
		pacer := modelpace.New(modelpace.Config{})
		if _, err := newAnswerer(answerer, pacer); err != nil {
			t.Fatal(err)
		}
		caller, err := group.pace(pacer)
		if err != nil {
			t.Fatal(err)
		}
		_, err = caller.Reserve(t.Context(), utf8.RuneCountInString(wordrecords.SelectPrompt)+modelpace.CharsPerToken, wordrecords.CallOutputTokens)
		if (err != nil) != same {
			t.Errorf("pacer on shared deployment %t: %v", same, err)
		}
	}
}

func recordsAnthropicHTTPIsClusterLocal(t *testing.T) {
	for _, endpoint := range []string{"http://localhost:4000", "http://models.example.svc:4000", "https://models.example"} {
		resolveWith(t, anthropicGroup(recordsModelPrefix, map[string]string{recordsModelPrefix + "ENDPOINT": endpoint}))
	}
	refusedWith(t, anthropicGroup(recordsModelPrefix, map[string]string{recordsModelPrefix + "ENDPOINT": "http://models.example"}), recordsModelPrefix+"ENDPOINT=")
}

func TestWordRecordsBootOffUnsetAndConfigured(t *testing.T) {
	// Not parallel: captures the default boot logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	db := &store.Store{}
	for _, c := range []struct {
		name    string
		env     map[string]string
		want    bool
		message string
	}{
		{"off", anthropicGroup(recordsModelPrefix, map[string]string{"DISPATCH_WORD_RECORDS": "off"}), false, "dispatch: the records of the words people ask about are off"},
		{"unset", nil, false, "dispatch: the records of the words people ask about are off: the records job's model group is unset"},
		{"on", anthropicGroup(recordsModelPrefix, map[string]string{"DISPATCH_WORD_RECORDS": "on", recordsModelPrefix + "KEY_FILE": "/does-not-exist/records-key"}), true, "dispatch: records the words people ask agents about"},
	} {
		before := len(logs.Records())
		cfg := resolveWith(t, c.env).Writing
		state := startupState{database: db, boot: bootConfig{Writing: cfg}, pacer: modelpace.New(modelpace.Config{})}
		err := state.prepareWordRecords()
		if err != nil || (state.wordRecords != nil) != c.want {
			t.Fatalf("%s = %v %v", c.name, state.wordRecords, err)
		}
		lines := logs.Records()[before:]
		found := false
		for _, line := range lines {
			if line.Message == c.message {
				found = true
			}
		}
		if !found {
			t.Errorf("%s did not log %q", c.name, c.message)
		}
	}
	// main's 36 lease connections and 128 per process, with the records job's one lease taken
	// from the shared pool.
	if store.LeasePoolSize != 37 || store.ConnectionsPerProcess != 128 {
		t.Fatalf("records changed the reserved lease or connection budget: %d lease, %d per process, want 37 and 128",
			store.LeasePoolSize, store.ConnectionsPerProcess)
	}
}

func TestWordRecordsReserveTheirLeaseInEveryConfiguration(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"off", "unset", "on"} {
		t.Run(value, func(t *testing.T) {
			db := storetest.Open(t)
			env := standInGroup(recordsModelPrefix, "anthropic", nil)
			if value == "off" {
				env["DISPATCH_WORD_RECORDS"] = "off"
			}
			if value == "unset" {
				env = nil
			}
			state := startupState{database: db, boot: resolveWith(t, env)}
			state.openLeasePool()
			state.reserveLeases()
			if state.leases.wordRecords == nil {
				t.Fatal("records have no reservation")
			}
			if err := state.leaseCallers.Complete(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWordRecordsUseTheSharedPacerAndAPIHorizon(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"none","words":[]}`}})
	env := standInGroup(recordsModelPrefix, "anthropic", map[string]string{"DISPATCH_TEST_MODEL_URL": stand.URL})
	cfg := resolveWith(t, env).Writing
	db := storetest.Open(t)
	if _, err := db.Pool.Exec(t.Context(), `insert into events(seq,type,actor,payload,notify)
		values(1,'comment.created','{"kind":"user","id":"alice"}','{"body":"A fixture comment."}',false)`); err != nil {
		t.Fatal(err)
	}
	horizon := events.NewHorizon(db.Pool)
	if _, err := horizon.Await(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := clocktest.Held()
	pacer := modelpace.New(modelpace.Config{Now: c.Now, Sleep: c.Sleep})
	peer, err := cfg.WordRecordsModel.pace(pacer)
	if err != nil {
		t.Fatal(err)
	}
	records, err := newWordRecords(cfg, pacer, db)
	if err != nil {
		t.Fatal(err)
	}
	records.Horizon = horizon
	job := wordrecords.New(*records)
	if _, err := peer.Reserve(t.Context(), 0, cfg.WordRecordsModel.TokensPerMinute); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- job.Pass(ctx) }()
	c.AwaitArmed(t, "the records call waiting on the shared deployment quota", 1)
	if len(stand.Requests()) != 0 {
		t.Fatal("records bypassed the shared deployment's exhausted quota")
	}
	c.Advance(time.Minute)
	if err := testwait.Receive(t, "records after the shared pacer serves their call", done); err != nil {
		t.Fatal(err)
	}
	if len(stand.Requests()) != 1 {
		t.Fatalf("model requests = %d", len(stand.Requests()))
	}
}

// The writer paths a person's one text reaches the event log by more than once, or under the wrong
// person, captured from a booted server for wordrecords/testdata/events. Each capture holds the
// stored envelopes and the person texts each one holds, written for the records job's tests.
func TestWordRecordsCaptureWriterPayloads(t *testing.T) {
	out := os.Getenv("WORD_RECORDS_CAPTURE_DIR")
	if out == "" {
		t.Skip("WORD_RECORDS_CAPTURE_DIR is unset: it names the directory the captures are written to; CI never sets it")
	}
	db := storetest.Open(t)
	process := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{
		Binary:      os.Getenv("WORD_RECORDS_CAPTURE_BINARY"),
		SettleDelay: 200 * time.Millisecond,
		Env:         map[string]string{"DISPATCH_WORD_RECORDS": "off", "DISPATCH_SPEC_ROOTS": "ACME-1"},
	})
	process.waitHealthy(t)
	encode := func(body any) string {
		t.Helper()
		data, err := json.MarshalIndent(body, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	idOf := func(answer []byte, outer string) string {
		t.Helper()
		var read map[string]json.RawMessage
		if err := json.Unmarshal(answer, &read); err != nil {
			t.Fatalf("read %s: %v", answer, err)
		}
		if outer != "" {
			if err := json.Unmarshal(read[outer], &read); err != nil {
				t.Fatalf("read %s of %s: %v", outer, answer, err)
			}
		}
		var id string
		if err := json.Unmarshal(read["id"], &id); err != nil || id == "" {
			t.Fatalf("no id in %s (%v)", answer, err)
		}
		return id
	}
	asAgent := func(method, path string, body map[string]any) []byte {
		t.Helper()
		body["actor"] = map[string]string{"kind": "session", "id": "session-0123456789abcdef"}
		answer := process.send(t, method, path, encode(body), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
		if answer.status != http.StatusOK && answer.status != http.StatusCreated {
			t.Fatalf("the agent's %s %s: %s", method, path, answer)
		}
		return answer.body
	}
	awaitVersion := func(artifactID string, number int) {
		t.Helper()
		testwait.Until(t, "version "+strconv.Itoa(number)+" of "+artifactID, func() (int, bool) {
			var latest int
			if err := db.Pool.QueryRow(t.Context(), `select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid`, artifactID).Scan(&latest); err != nil {
				t.Fatal(err)
			}
			return latest, latest >= number
		})
	}
	process.createProject(t, "ACME", "Records capture")
	if root, _ := process.createIssueIn(t, "ACME", "The Spec root", "# The Spec\n\nThe design of the written account.\n"); root != "ACME-1" {
		t.Fatalf("root = %s", root)
	}
	process.createProject(t, "WREC", "Person text capture")

	type captured struct {
		Event json.RawMessage         `json:"event"`
		Texts []store.WordRecordsText `json:"texts"`
	}
	type capture struct {
		Command  string     `json:"command"`
		Producer string     `json:"producer"`
		Events   []captured `json:"events"`
	}
	kept := map[string]capture{}
	take := func(path, eventType, predicate string, want []store.WordRecordsText, args ...any) {
		t.Helper()
		var raw json.RawMessage
		if err := db.Pool.QueryRow(t.Context(), `
			select jsonb_build_object('id', id, 'type', type, 'actor', actor, 'payload', payload,
				'issue_key', issue_key, 'artifact_id', artifact_id, 'project_key', project_key, 'created_at', created_at)
			from events where type = $1 and `+predicate+` order by id desc limit 1`,
			append([]any{eventType}, args...)...).Scan(&raw); err != nil {
			t.Fatalf("capture %s %s: %v", path, eventType, err)
		}
		group := kept[path]
		group.Command = "WORD_RECORDS_CAPTURE_DIR=<events-directory> WORD_RECORDS_CAPTURE_BINARY=<envoy-dispatch> go -C packages/envoy test ./cmd/dispatch -run '^TestWordRecordsCaptureWriterPayloads$' -count=1"
		group.Producer = "A booted Dispatch server's HTTP writers, driven by cmd/dispatch/word_records_test.go:TestWordRecordsCaptureWriterPayloads; envelopes read unchanged from PostgreSQL."
		group.Events = append(group.Events, captured{Event: raw, Texts: want})
		kept[path] = group
	}
	alice := func(key, kind string) []store.WordRecordsText {
		return []store.WordRecordsText{{Key: key, Person: dispatchTestLogin, Kind: kind}}
	}

	// A review while an approval request over the spec and its Verification document is open.
	issue, spec := process.createIssueIn(t, "WREC", "One review of two documents", "# Spec\n\nThe store keeps committed rows.\n")
	verification := idOf(process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		encode(map[string]string{"name": "verification.md", "content": "# Verification\n\nRead a committed row.\n"}), http.StatusCreated), "artifact")
	request := idOf(asAgent(http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{"include_verification": true}), "ask")
	process.call(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews",
		`{"state":"approved","reason":"What does a committed row mean?"}`, http.StatusCreated)
	take("review.request", "ask.answered", "payload->>'id' = $2", nil, request)
	for _, document := range []string{spec, verification} {
		take("review.request", "artifact.approved", "payload->>'ask_id' = $2 and payload->>'artifact_id' = $3",
			alice("review:"+request, "review"), request, document)
	}

	// An approval carry that answers the open request: the agent's edit back to the approved text.
	_, carrySpec := process.createIssueIn(t, "WREC", "Carry closes an approval request", "# Spec\n\nThe cache holds recent rows.\n")
	process.call(t, http.MethodPost, "/api/v1/artifacts/"+carrySpec+"/reviews", `{"state":"approved"}`, http.StatusCreated)
	asAgent(http.MethodPost, "/api/v1/artifacts/"+carrySpec+"/edits", map[string]any{"ops": []map[string]string{{"op": "replace", "find": "recent rows", "with": "pending rows"}}})
	awaitVersion(carrySpec, 2)
	carried := idOf(asAgent(http.MethodPost, "/api/v1/artifacts/"+carrySpec+"/approval-requests", map[string]any{}), "ask")
	asAgent(http.MethodPost, "/api/v1/artifacts/"+carrySpec+"/edits", map[string]any{"ops": []map[string]string{{"op": "replace", "find": "pending rows", "with": "recent rows"}}})
	awaitVersion(carrySpec, 3)
	take("approval.carry.request", "ask.answered", "payload->>'id' = $2", nil, carried)
	take("approval.carry.request", "artifact.approved", "payload->>'ask_id' = $2 and payload->>'carries_version' is not null", nil, carried)

	// A reopen that restores an agent's ask and a person's ask.
	reopenedIssue, _ := process.createIssueIn(t, "WREC", "Reopen restores authored questions", "# Spec\n\nThe queue holds work.\n")
	agentAsk := idOf(asAgent(http.MethodPost, "/api/v1/issues/"+reopenedIssue+"/asks", map[string]any{"question": "Which queue owns this row?"}), "")
	personAsk := idOf(process.call(t, http.MethodPost, "/api/v1/issues/"+reopenedIssue+"/asks", `{"question":"What does the queue hold?"}`, http.StatusCreated), "")
	personText := alice("ask:"+personAsk, "ask")
	take("asks.reopened", "ask.opened", "payload->>'id' = $2", nil, agentAsk)
	take("asks.reopened", "ask.opened", "payload->>'id' = $2", personText, personAsk)
	process.call(t, http.MethodPatch, "/api/v1/issues/"+reopenedIssue, `{"status":"done"}`, http.StatusOK)
	process.call(t, http.MethodPatch, "/api/v1/issues/"+reopenedIssue, `{"status":"todo"}`, http.StatusOK)
	take("asks.reopened", "ask.opened", "payload->>'id' = $2", nil, agentAsk)
	take("asks.reopened", "ask.opened", "payload->>'id' = $2", personText, personAsk)

	// A reopened approval request that The Spec's form refuses.
	refused := process.withdrawnRequestUnderTheRoot(t, "A request refused on reopen",
		"Dispatch stores each comment. Dispatch indexes each comment. Dispatch shows each comment.")
	process.call(t, http.MethodPatch, "/api/v1/issues/"+refused.issue, `{"status":"todo"}`, http.StatusOK)
	take("approval.reopened.refused", "ask.resolved", "payload->>'id' = $2 and payload->'resolution'->>'kind' = 'resolved'", nil, refused.ask)

	// A person's typed `!dispatch comment` line: the message that holds it, and the comment it writes.
	const typedBody = "What does a committed row mean?"
	sent := idOf(process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages",
		encode(map[string]string{"body": "!dispatch comment --issue " + issue + " --body '" + typedBody + "'"}), http.StatusCreated), "")
	take("command.comment", "message.created", "payload->>'id' = $2", nil, sent)
	var minted struct{ Token string }
	if err := json.Unmarshal(process.call(t, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"typed command capture","scopes":["person"]}`, http.StatusCreated), &minted); err != nil || minted.Token == "" {
		t.Fatalf("mint a capture token: %v", err)
	}
	posted := process.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments?session=typed-command",
		encode(map[string]any{"body": typedBody, "actor": map[string]string{"kind": "session", "id": "typed-command"}}),
		http.Header{"Authorization": {"Bearer " + minted.Token}, "Dispatch-Person-Typed": {"1"}})
	if posted.status != http.StatusCreated {
		t.Fatalf("typed command comment: %s", posted)
	}
	comment := idOf(posted.body, "")
	var commentEvent int64
	if err := db.Pool.QueryRow(t.Context(), `select id from events where type = 'comment.created' and payload->>'id' = $1`, comment).Scan(&commentEvent); err != nil {
		t.Fatal(err)
	}
	take("command.comment", "comment.created", "payload->>'id' = $2", alice("event:"+strconv.FormatInt(commentEvent, 10), "comment"), comment)

	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, group := range kept {
		if err := os.WriteFile(filepath.Join(out, name+".json"), append([]byte(encode(group)), '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("captured %d writer paths in %s", len(kept), out)
}
