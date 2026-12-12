package main

import (
	"context"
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
			refusedWith(t, map[string]string{"DISPATCH_WORD_RECORDS": "yes"}, "DISPATCH_WORD_RECORDS must be on or off")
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
		err = caller.WaitFor(t.Context(), utf8.RuneCountInString(wordrecords.SelectPrompt)+modelpace.CharsPerToken, wordrecords.CallOutputTokens)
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
	pacer := modelpace.New(modelpace.Config{})
	db := &store.Store{}
	horizon := events.NewHorizon(db.Pool)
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
		job, err := newWordRecords(cfg, pacer, db, horizon)
		if err != nil || (job != nil) != c.want {
			t.Fatalf("%s = %v %v", c.name, job, err)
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
	if store.LeasePoolSize != 34 || store.ConnectionsPerProcess != 124 {
		t.Fatal("records changed the reserved lease or connection budget")
	}
	boot := resolveWith(t, anthropicGroup(recordsModelPrefix, map[string]string{"DISPATCH_WRITING_RULES_REFUSAL": "off", "DISPATCH_WRITING_RULES_EXTRA": "", "DISPATCH_WORD_RECORDS": "on", recordsModelPrefix + "DEPLOYMENT": "claude-sonnet-5-5"}))
	if boot.Writing.WritingRules.Refusal || len(boot.Writing.WritingRules.Extra) != 0 || !boot.Writing.WordRecords || !strings.Contains(boot.Writing.WordRecordsModel.Deployment, "sonnet") {
		t.Fatalf("deployment settings = %+v", boot.Writing)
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
	job, err := newWordRecords(cfg, pacer, db, horizon)
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.Wait(t.Context(), cfg.WordRecordsModel.TokensPerMinute); err != nil {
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
