package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const brokerBotRepo = "cybermonklabs/legion"

const brokerGitHubHost = "api.github.test"

type censusGrants struct{}

func (censusGrants) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	return brokertokens.Grant{Profile: profile, Placeholder: "census-placeholder-" + profile}, nil
}

func brokerBoot(rig *ciphertest.AccountSessionRig, mode string) bootConfig {
	return bootConfig{
		GitHubAPIBase:      "https://" + brokerGitHubHost,
		MergeBotModes:      mergebot.Modes{brokerBotRepo: mode},
		MergeBotGroupSizes: mergebot.GroupSizes{brokerBotRepo: 4},
		MergeBotBroker: brokertokens.Config{
			BrokerURL: rig.BrokerURL, ProxyURL: rig.ProxyURL, CAFile: rig.CAFile, Account: rig.Account, IAMCredentialsURL: rig.IAMURL,
		},
	}
}

func brokerOf(t *testing.T, boot bootConfig) *brokertokens.Client {
	t.Helper()
	broker, err := openBroker(boot, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open the session at the broker: %v", err)
	}
	return broker
}

func brokerApp(t *testing.T) *auth.AppConfig {
	t.Helper()
	_, pem := githubtest.Key(t)
	return &auth.AppConfig{ClientID: "Iv1.merge-bot-broker", PEM: pem}
}

type brokerGitHub struct {
	rig   *ciphertest.AccountSessionRig
	mu    sync.Mutex
	calls []brokerCall
}

type brokerCall struct{ what, profile string }

func newBrokerGitHub(rig *ciphertest.AccountSessionRig) *brokerGitHub {
	g := &brokerGitHub{rig: rig}
	rig.Upstream(brokerGitHubHost, g)
	return g
}

func (g *brokerGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	profile := g.rig.TokenProfile(token)
	status, answer := http.StatusOK, `{"full_name":"`+brokerBotRepo+`"}`
	switch repo := "/repos/" + brokerBotRepo; {
	case profile == "":
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	case r.Method == http.MethodPost && r.URL.Path == repo+"/check-runs":
		status, answer = http.StatusCreated, `{"id":501}`
	case r.Method == http.MethodPut && r.URL.Path == repo+"/pulls/7/merge":
		answer = fmt.Sprintf(`{"sha":"%040d","merged":true}`, 70)
	case r.Method == http.MethodPut && r.URL.Path == repo+"/pulls/8/merge-async":
		status, answer = http.StatusAccepted, `{"status":"pending","details":{"message":"Merge request enqueued.","uuid":"request-1","merge_method":"squash","merge_action":"default"}}`
	case r.Method == http.MethodPost && r.URL.Path == repo+"/stacks":
		status, answer = http.StatusCreated, `{"number":9}`
	case r.Method == http.MethodPost && r.URL.Path == repo+"/stacks/9/add":
		answer = `{"number":9}`
	case r.Method == http.MethodGet && r.URL.Path == repo+"/stacks" && r.URL.Query().Get("pull_request") != "":
		answer = `[]`
	case r.Method != http.MethodGet || r.URL.Path != repo:
		http.NotFound(w, r)
		return
	}
	g.mu.Lock()
	g.calls = append(g.calls, brokerCall{what: r.Method + " " + r.URL.Path, profile: profile})
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, answer)
}

func (g *brokerGitHub) last() brokerCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) == 0 {
		return brokerCall{}
	}
	return g.calls[len(g.calls)-1]
}

func TestMergeBotTokensComeFromTheBrokerProfiles(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	github := newBrokerGitHub(rig)
	boot := brokerBoot(rig, mergebot.ModeLand)
	writer, err := openMergeBotWriter(t.Context(), clock.Real(), boot, brokerApp(t), []string{brokerBotRepo}, brokerOf(t, boot), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open the merge bot's writer: %v", err)
	}
	pool := storetest.Open(t).Pool
	bot := newMergeBot(boot, pool, nil, core.Deps{}, nil, writer, nil)
	authority, err := os.ReadFile(rig.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := url.Parse(rig.ProxyURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, workflows := range []bool{false, true} {
		access, err := bot.Tokens.StagingAccess(t.Context(), brokerBotRepo, workflows)
		want := brokertokens.GITHUB_MERGE_BOT_STAGE
		if workflows {
			want = brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS
		}
		if err != nil || access.Proxy == nil {
			t.Fatalf("staging access with workflows %t = %+v, %v; want %s's grant behind the proxy", workflows, access, err, want)
		}
		through, err := url.Parse(access.Proxy.URL)
		if err != nil || through.Host != proxy.Host || access.Proxy.CA != string(authority) || rig.PlaceholderProfile(access.Token) != want {
			t.Fatalf("staging access with workflows %t carries the placeholder of %q through %q trusting the rig's authority %t; want %s's through the rig's proxy",
				workflows, rig.PlaceholderProfile(access.Token), through.Host, access.Proxy.CA == string(authority), want)
		}
	}
	head := fmt.Sprintf("%040d", 7)
	for _, write := range []struct {
		name, what, profile string
		do                  func() error
	}{
		{"post the merge-bot check", "POST /repos/" + brokerBotRepo + "/check-runs", brokertokens.GITHUB_DISPATCH_CHECKS, func() error {
			_, err := bot.Writes.PostCheck(t.Context(), brokerBotRepo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"}, nil)
			return err
		}},
		{"merge a unit that changes no workflow", "PUT /repos/" + brokerBotRepo + "/pulls/7/merge", brokertokens.GITHUB_MERGE_BOT_LAND, func() error {
			_, err := bot.Writes.SquashMerge(t.Context(), brokerBotRepo, 7, head, "", false)
			return err
		}},
		{"merge a unit that changes a workflow", "PUT /repos/" + brokerBotRepo + "/pulls/7/merge", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func() error {
			_, err := bot.Writes.SquashMerge(t.Context(), brokerBotRepo, 7, head, "", true)
			return err
		}},
		{"merge a stack that changes no workflow", "PUT /repos/" + brokerBotRepo + "/pulls/8/merge-async", brokertokens.GITHUB_MERGE_BOT_LAND, func() error {
			_, err := bot.Writes.MergeStack(t.Context(), brokerBotRepo, 8, head, "", false)
			return err
		}},
		{"merge a stack that changes a workflow", "PUT /repos/" + brokerBotRepo + "/pulls/8/merge-async", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func() error {
			_, err := bot.Writes.MergeStack(t.Context(), brokerBotRepo, 8, head, "", true)
			return err
		}},
		{"read the stack that holds a pull request", "GET /repos/" + brokerBotRepo + "/stacks", brokertokens.GITHUB_MERGE_BOT_LAND, func() error {
			_, err := bot.Writes.StackOf(t.Context(), brokerBotRepo, 8)
			return err
		}},
		{"make a stack that changes no workflow", "POST /repos/" + brokerBotRepo + "/stacks", brokertokens.GITHUB_MERGE_BOT_LAND, func() error {
			_, err := bot.Writes.CreateStack(t.Context(), brokerBotRepo, []int{7, 8}, false)
			return err
		}},
		{"make a stack that changes a workflow", "POST /repos/" + brokerBotRepo + "/stacks", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func() error {
			_, err := bot.Writes.CreateStack(t.Context(), brokerBotRepo, []int{7, 8}, true)
			return err
		}},
		{"add to a stack layers that change no workflow", "POST /repos/" + brokerBotRepo + "/stacks/9/add", brokertokens.GITHUB_MERGE_BOT_LAND, func() error {
			return bot.Writes.AddToStack(t.Context(), brokerBotRepo, 9, []int{10}, false)
		}},
		{"add to a stack layers that change a workflow", "POST /repos/" + brokerBotRepo + "/stacks/9/add", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func() error {
			return bot.Writes.AddToStack(t.Context(), brokerBotRepo, 9, []int{10}, true)
		}},
	} {
		if err := write.do(); err != nil {
			t.Fatalf("%s: %v", write.name, err)
		}
		if call := github.last(); call != (brokerCall{what: write.what, profile: write.profile}) {
			t.Fatalf("%s reached GitHub as %+v; want %s with %s's token", write.name, call, write.what, write.profile)
		}
	}
	requests := rig.Requests()
	asked := map[string]bool{}
	for _, request := range requests {
		if len(request.Profiles) != 1 || request.Service != ciphertest.AccountSessionWriterService || request.Enrollment != requests[0].Enrollment {
			t.Fatalf("request %+v; want one profile from the one session of %s", request, ciphertest.AccountSessionWriterService)
		}
		asked[request.Profiles[0]] = true
	}
	for _, profile := range mergeBotLandProfiles {
		if !asked[profile] {
			t.Fatalf("the broker took no request of %s: %+v", profile, requests)
		}
	}
}

type ownAppGitHub struct {
	mu            sync.Mutex
	mints, writes []string
}

func (g *ownAppGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/installation") || r.URL.Path == "/app/installations/7"):
		_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"checks":"write","contents":"write","metadata":"read","pull_requests":"write"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
		g.mints = append(g.mints, r.URL.Path)
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_dispatch_own_app","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/merge-async/request-1"):
		_, _ = fmt.Fprint(w, `{"status":"pending"}`)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/stacks"):
		_, _ = fmt.Fprint(w, `[]`)
	case r.Method == http.MethodGet:
		_, _ = fmt.Fprintf(w, `{"full_name":%q}`, brokerBotRepo)
	default:
		g.writes = append(g.writes, r.Method+" "+r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"id":501}`)
		case strings.HasSuffix(r.URL.Path, "/stacks"):
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"number":9}`)
		case strings.HasSuffix(r.URL.Path, "/stacks/9/add"):
			_, _ = fmt.Fprint(w, `{"number":9}`)
		case strings.HasSuffix(r.URL.Path, "/merge-async"):
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprint(w, `{"status":"pending","details":{"message":"Merge request enqueued.","uuid":"request-1","merge_method":"squash","merge_action":"default"}}`)
		default:
			_, _ = fmt.Fprintf(w, `{"sha":"%040d","merged":true}`, 70)
		}
	}
}

func (g *ownAppGitHub) counts() (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.mints), len(g.writes)
}

func TestMergeBotWithNoBrokerWritesNothingAsDispatchsApp(t *testing.T) {
	github := &ownAppGitHub{}
	_, pem := githubtest.Key(t)
	primary, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-bot-no-broker", PEM: pem}, githubtest.Server(t, githubtest.Spec{Handle: github.ServeHTTP}))
	if err != nil {
		t.Fatal(err)
	}
	pool := storetest.Open(t).Pool
	head := fmt.Sprintf("%040d", 7)
	unbrokered := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{brokerBotRepo: mergebot.ModeLand}}, pool, primary, core.Deps{}, nil, mergeBotWriter{}, nil)
	for _, workflows := range []bool{false, true} {
		if access, err := unbrokered.Tokens.StagingAccess(t.Context(), brokerBotRepo, workflows); err == nil {
			t.Fatalf("a bot with no broker handed out access %+v", access)
		}
	}
	writes := func(w mergebot.LandWrites) []error {
		_, posted := w.PostCheck(t.Context(), brokerBotRepo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"}, nil)
		_, merged := w.SquashMerge(t.Context(), brokerBotRepo, 7, head, "", false)
		_, stacked := w.MergeStack(t.Context(), brokerBotRepo, 8, head, "", true)
		_, read := w.StackMerge(t.Context(), brokerBotRepo, 8, "request-1")
		_, created := w.CreateStack(t.Context(), brokerBotRepo, []int{7, 8}, false)
		added := w.AddToStack(t.Context(), brokerBotRepo, 9, []int{10}, true)
		_, held := w.StackOf(t.Context(), brokerBotRepo, 8)
		return []error{posted, merged, stacked, read, created, added, held}
	}
	for i, err := range writes(unbrokered.Writes) {
		if err == nil {
			t.Fatalf("write %d of a bot with no broker went out", i)
		}
	}
	if mints, sent := github.counts(); mints != 0 || sent != 0 {
		t.Fatalf("a bot with no broker minted %d tokens of Dispatch's App and sent %d writes with it: %+v", mints, sent, github)
	}

	if _, err := primary.CheckSource(t.Context(), "cybermonklabs", "legion"); err != nil {
		t.Fatalf("control: the App client read the repository: %v", err)
	}
	for i, err := range writes(mergebotgithub.NewLandWrites(primary, pool, censusGrants{})) {
		if err != nil {
			t.Fatalf("control: write %d through the App client: %v", i, err)
		}
	}
	if mints, sent := github.counts(); mints == 0 || sent != 5 {
		t.Fatalf("control: the App client's mint and its five writes were counted as %d mints and %d writes; want a mint and 5 writes", mints, sent)
	}
}

func TestMergeBotWritingModeNeedsTheAppKey(t *testing.T) {
	keyed := brokerApp(t)
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeDrain, mergebot.ModeLand} {
		boot := bootConfig{MergeWindowRepos: []string{"acme/widgets", brokerBotRepo}, MergeBotModes: mergebot.Modes{brokerBotRepo: mode}}
		writes := mode == mergebot.ModeStage || mode == mergebot.ModeDrain || mode == mergebot.ModeLand
		for _, app := range []*auth.AppConfig{nil, {ClientID: keyed.ClientID}} {
			err := mergeBotNeedsAppKey(boot, app)
			if !writes {
				if err != nil {
					t.Fatalf("%s mode with no App key answered %v; want it to start", mode, err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), brokerBotRepo+" in "+mode+" mode") || !strings.Contains(err.Error(), "private key") || strings.Contains(err.Error(), "acme/widgets") {
				t.Fatalf("%s mode with no App key answered %v; want a refusal naming %s in %s mode and the private key", mode, err, brokerBotRepo, mode)
			}
		}
		if err := mergeBotNeedsAppKey(boot, keyed); err != nil {
			t.Fatalf("%s mode with the App key answered %v; want it to start", mode, err)
		}
	}
}

func TestAWritingMergeBotModeRefusesToStartWithoutTheAppKey(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	github := githubtest.Server(t, githubtest.Spec{Handle: http.NotFound})
	drain := mergebot.ModeDrain + ":rollback-1"
	for _, row := range []struct {
		name, mode string
		env        map[string]string
		starts     bool
		logs       lineWant
	}{
		{name: drain, mode: drain,
			logs: logLine("dispatch: start the merge bot").at("ERROR").holding("error", brokerBotRepo+" in drain mode").holding("error", "private key")},
		{name: mergebot.ModePrint, mode: mergebot.ModePrint, starts: true, logs: logLineStarting("dispatch: merge window off")},
		{name: "stage with the App key and no broker in the api role", mode: mergebot.ModeStage, starts: true, logs: logLine("dispatch: roles", "roles", "api"),
			env: map[string]string{
				"DISPATCH_ROLES": "api", "DISPATCH_APP_CLIENT_ID": "Iv1.merge-bot-api-role", "DISPATCH_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": github,
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			_, natsURL := testnats.Start(t)
			env := map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      brokerBotRepo,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_MODES":         brokerBotRepo + "=" + row.mode,
				"DISPATCH_MERGE_BOT_GROUP_SIZES":   brokerBotRepo + "=4",
			}
			maps.Copy(env, row.env)
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
			if row.starts {
				process.waitHealthy(t)
			} else {
				process.WaitExit(t, "its boot in drain mode with no App key")
				if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
					t.Fatalf("the process exited %d, want 1:\n%s", code, process.Output.String())
				}
			}
			if !process.loggedLine(row.logs) {
				t.Fatalf("the process logged no line of %s:\n%s", row.logs, process.Output.String())
			}
		})
	}
}

func TestAStepOnServerThatRefusesItsMergeBotLeavesNoRegistryRow(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	env["DISPATCH_MERGE_WINDOW_REPOS"] = brokerBotRepo
	env["DISPATCH_MERGE_WINDOW_WORKER_URL"] = "http://merge-window.example:8780"
	env["DISPATCH_MERGE_BOT_MODES"] = brokerBotRepo + "=" + mergebot.ModeDrain + ":rollback-1"
	env["DISPATCH_MERGE_BOT_GROUP_SIZES"] = brokerBotRepo + "=4"
	process := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, WebDist: env["DISPATCH_WEB_DIST"], Env: env})
	process.WaitExit(t, "its step-on boot in drain mode with no App key")
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 || !process.loggedLine(logLine("dispatch: start the merge bot").holding("error", "private key")) {
		t.Fatalf("the step-on process with no App key exited %d; want 1, refusing the merge bot:\n%s", code, process.Output.String())
	}
	if !process.loggedLine(registeredLine) {
		t.Fatalf("the step-on process refused its merge bot before it registered, so this test proves nothing:\n%s", process.Output.String())
	}
	if got := migrateRead[int](t, db, `select count(*) from server_processes`); got != 0 {
		t.Errorf("server processes = %d after the refused boot, want none", got)
	}
}

func TestAMergeWindowWithABrokerRefusesToStartWithoutItsServiceAccount(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewProcessAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	_, pem := githubtest.Key(t)
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	for _, account := range []string{"", ciphertest.AccountSessionWriterAccount} {
		t.Run("service account "+strconv.Quote(account), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			_, natsURL := testnats.Start(t)
			env := map[string]string{
				"DISPATCH_APP_CLIENT_ID":           "Iv1.merge-bot-broker-account",
				"DISPATCH_APP_ID":                  "1",
				"DISPATCH_APP_PEM_B64":             pem,
				"DISPATCH_GITHUB_API_BASE":         github.URL,
				"DISPATCH_MERGE_WINDOW_REPOS":      brokerBotRepo,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_MODES":         brokerBotRepo + "=" + mergebot.ModePrint,
				"DISPATCH_MERGE_BOT_GROUP_SIZES":   brokerBotRepo + "=4",
				"DISPATCH_BROKER_URL":              rig.BrokerURL,
				"DISPATCH_BROKER_PROXY_URL":        rig.ProxyURL,
				"DISPATCH_BROKER_CA_FILE":          rig.CAFile,
			}
			if account != "" {
				env["DISPATCH_BROKER_SERVICE_ACCOUNT"] = account
			}
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
			if account != "" {
				process.waitHealthy(t)
				if !process.loggedLine(logLine("dispatch: merge window on")) || strings.Contains(process.Output.String(), "DISPATCH_BROKER_SERVICE_ACCOUNT") {
					t.Fatalf("control: the process with the service account did not open the merge window, or named the setting:\n%s", process.Output.String())
				}
				return
			}
			process.WaitExit(t, "its boot with a broker and no service account")
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 || !process.loggedLine(logLine("dispatch: open the session at the secrets broker").holding("error", "DISPATCH_BROKER_SERVICE_ACCOUNT is unset")) {
				t.Fatalf("the process with a broker and no service account exited %d; want 1, naming DISPATCH_BROKER_SERVICE_ACCOUNT:\n%s", code, process.Output.String())
			}
		})
	}
}

func TestMergeBotProbesEachRepositoryOnItsOwn(t *testing.T) {
	const stageRepo, landRepo = "cybermonklabs/stage-only", brokerBotRepo
	for _, deniedOn := range []string{stageRepo, landRepo} {
		t.Run("denied on "+deniedOn, func(t *testing.T) {
			rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
			rig.Upstream(brokerGitHubHost, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
				repo, _ := strings.CutPrefix(r.URL.Path, "/repos/")
				profile := rig.TokenProfile(token)
				if profile == "" || r.Method != http.MethodGet || repo == deniedOn && profile == brokertokens.GITHUB_MERGE_BOT_LAND {
					http.NotFound(w, r)
					return
				}
				_, _ = fmt.Fprintf(w, `{"full_name":%q}`, repo)
			}))
			boot := brokerBoot(rig, mergebot.ModeLand)
			boot.MergeBotModes = mergebot.Modes{stageRepo: mergebot.ModeStage, landRepo: mergebot.ModeLand}
			var logged logtest.Buffer
			_, err := openMergeBotWriter(t.Context(), clock.Real(), boot, brokerApp(t), []string{stageRepo, landRepo}, brokerOf(t, boot), slog.New(slog.NewJSONHandler(&logged, nil)))
			switch {
			case deniedOn == stageRepo && err != nil:
				t.Fatalf("the land repository's start with %s denied on the stage repository alone answered %v; want it to start", brokertokens.GITHUB_MERGE_BOT_LAND, err)
			case deniedOn == landRepo && (err == nil || !strings.Contains(err.Error(), landRepo+" in land mode needs "+brokertokens.GITHUB_MERGE_BOT_LAND) || strings.Contains(err.Error(), stageRepo)):
				t.Fatalf("the start with %s denied on the land repository answered %v; want a refusal of the land repository alone", brokertokens.GITHUB_MERGE_BOT_LAND, err)
			}
			lines := logtest.JSONLines(t, logged.String())
			for _, repo := range []string{stageRepo, landRepo} {
				for _, profile := range brokertokens.Profiles {
					want := "merge bot profile served"
					if repo == deniedOn && profile == brokertokens.GITHUB_MERGE_BOT_LAND {
						want = "merge bot profile refused"
					}
					if _, ok := logtest.LineWhere(lines, func(line map[string]any) bool {
						return strings.HasSuffix(fmt.Sprint(line["msg"]), want) && line["profile"] == profile && line["repository"] == repo
					}); !ok {
						t.Fatalf("no line %q names %s of %s:\n%s", want, profile, repo, logged.String())
					}
				}
			}
		})
	}
}

type echoingProxy struct {
	mu   sync.Mutex
	mode string
	seen map[string]bool
}

func (p *echoingProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/repos/"+brokerBotRepo {
		_, _ = fmt.Fprintf(w, `{"full_name":%q}`, brokerBotRepo)
		return
	}
	basic, _ := strings.CutPrefix(r.Header.Get("Proxy-Authorization"), "Basic ")
	decoded, _ := base64.StdEncoding.DecodeString(basic)
	_, password, _ := strings.Cut(string(decoded), ":")
	placeholder, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	echo := placeholder + " " + password + " " + basic
	p.mu.Lock()
	mode := p.mode
	for _, credential := range []string{placeholder, password, basic} {
		p.seen[credential] = true
	}
	p.mu.Unlock()
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	body := `{"message":"` + echo + `"}`
	switch mode {
	case "refusal":
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 422 %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", echo, len(body), body)
	case "failure":
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 502 %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", echo, len(body), body)
	default:
		_, _ = fmt.Fprintf(conn, "XHTTP %s\r\n\r\n", echo)
	}
}

func TestMergeBotWriteErrorsCarryNoGrantCredential(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	proxy := &echoingProxy{seen: map[string]bool{}}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	boot := brokerBoot(rig, mergebot.ModeLand)
	boot.GitHubAPIBase = "http://" + brokerGitHubHost
	boot.MergeBotBroker.ProxyURL = server.URL
	writer, err := openMergeBotWriter(t.Context(), clock.Real(), boot, brokerApp(t), []string{brokerBotRepo}, brokerOf(t, boot), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open the merge bot's writer: %v", err)
	}
	bot := newMergeBot(boot, storetest.Open(t).Pool, nil, core.Deps{}, nil, writer, nil)
	head := fmt.Sprintf("%040d", 7)
	for _, mode := range []string{"refusal", "failure", "unreadable"} {
		proxy.mu.Lock()
		proxy.mode = mode
		proxy.mu.Unlock()
		for _, write := range []struct {
			name  string
			merge bool
			do    func() error
		}{
			{"post the merge-bot check", false, func() error {
				_, err := bot.Writes.PostCheck(t.Context(), brokerBotRepo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"}, nil)
				return err
			}},
			{"squash merge", true, func() error {
				_, err := bot.Writes.SquashMerge(t.Context(), brokerBotRepo, 7, head, "", false)
				return err
			}},
			{"stack merge", true, func() error {
				_, err := bot.Writes.MergeStack(t.Context(), brokerBotRepo, 8, head, "", true)
				return err
			}},
			{"read a stack merge", false, func() error {
				_, err := bot.Writes.StackMerge(t.Context(), brokerBotRepo, 8, "request-1")
				return err
			}},
		} {
			proxy.mu.Lock()
			proxy.seen = map[string]bool{}
			proxy.mu.Unlock()
			err := write.do()
			if err == nil {
				t.Fatalf("%s with the proxy's %s answered no error", write.name, mode)
			}
			proxy.mu.Lock()
			seen := maps.Clone(proxy.seen)
			proxy.mu.Unlock()
			if len(seen) != 2 || seen[""] {
				t.Fatalf("the proxy repeated %d credentials, an empty one %t; want the placeholder, which is the rig's proxy password, and the Basic credential", len(seen), seen[""])
			}
			for credential := range seen {
				if strings.Contains(err.Error(), credential) {
					t.Fatalf("%s with the proxy's %s answered an error carrying a credential of its grant: %v", write.name, mode, err)
				}
			}
			if !strings.Contains(err.Error(), "[redacted]") {
				t.Fatalf("control: %s with the proxy's %s answered %v, which says nothing was taken out: the echo did not reach it", write.name, mode, err)
			}
			var refusal *mergebot.MergeRefusal
			if refused := errors.As(err, &refusal); write.merge && refused != (mode == "refusal") {
				t.Fatalf("%s with the proxy's %s answered %v, a refusal %t; want a refusal for a 4xx alone", write.name, mode, err, refused)
			}
		}
	}
}

func TestMergeBotRefusesAModeWhoseProfilesAreMissing(t *testing.T) {
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand, mergebot.ModeDrain} {
		needed := []string{brokertokens.GITHUB_MERGE_BOT_STAGE, brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS,
			brokertokens.GITHUB_MERGE_BOT_LAND, brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, brokertokens.GITHUB_DISPATCH_CHECKS}
		if mode == mergebot.ModeStage {
			needed = needed[:2]
		}
		for _, refused := range brokertokens.Profiles {
			t.Run(mode+"/"+refused, func(t *testing.T) {
				rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
				rig.GitHub(brokerGitHubHost)
				rig.Refuse(refused, "requester-not-listed")
				var logged logtest.Buffer
				boot := brokerBoot(rig, mode)
				_, err := openMergeBotWriter(t.Context(), clock.Real(), boot, brokerApp(t), []string{brokerBotRepo}, brokerOf(t, boot), slog.New(slog.NewJSONHandler(&logged, nil)))
				if slices.Contains(needed, refused) {
					if err == nil || !strings.Contains(err.Error(), refused) || !strings.Contains(err.Error(), mode) {
						t.Fatalf("the boot with %s refused answered %v; want a refusal naming %s and %s mode", refused, err, refused, mode)
					}
				} else if err != nil {
					t.Fatalf("the boot with %s refused, which %s mode does not need, answered %v; want it to start", refused, mode, err)
				}
				lines := logtest.JSONLines(t, logged.String())
				for _, profile := range brokertokens.Profiles {
					want := "merge bot profile served"
					if profile == refused {
						want = "merge bot profile refused"
					}
					if _, ok := logtest.LineWhere(lines, func(line map[string]any) bool {
						return strings.HasSuffix(fmt.Sprint(line["msg"]), want) && line["profile"] == profile
					}); !ok {
						t.Fatalf("no line %q names %s:\n%s", want, profile, logged.String())
					}
				}
			})
		}
	}
	t.Run("a writing mode with no broker", func(t *testing.T) {
		boot := bootConfig{MergeBotModes: mergebot.Modes{brokerBotRepo: mergebot.ModeStage}}
		if _, err := openMergeBotWriter(t.Context(), clock.Real(), boot, brokerApp(t), []string{brokerBotRepo}, brokerOf(t, boot), slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "DISPATCH_BROKER_URL") {
			t.Fatalf("stage mode with no broker answered %v; want a refusal naming DISPATCH_BROKER_URL", err)
		}
	})
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint} {
		t.Run(mode+" asks nothing", func(t *testing.T) {
			rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
			boot := brokerBoot(rig, mode)
			writer, err := openMergeBotWriter(t.Context(), clock.Real(), boot, brokerApp(t), []string{brokerBotRepo}, brokerOf(t, boot), slog.New(slog.DiscardHandler))
			if err != nil || writer != (mergeBotWriter{}) || rig.Trades() != 0 {
				t.Fatalf("%s mode opened %+v, %v after %d trades; want no writer and no trade", mode, writer, err, rig.Trades())
			}
		})
	}
}

var brokerOutages = map[string]func(http.ResponseWriter){
	"a closed connection": func(http.ResponseWriter) { panic(http.ErrAbortHandler) },
	"HTTP 503":            func(w http.ResponseWriter) { http.Error(w, `{"code":"UNAVAILABLE"}`, http.StatusServiceUnavailable) },
}

const brokerWaitLine = "dispatch: the secrets broker does not answer; the start waits and asks again"

func awaitBrokerWait(t *testing.T, logged *logtest.Buffer, ended <-chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the start to log that it waits for the broker", "openMergeBotWriter", ended, func() (string, bool) {
		written, _ := logged.Snapshot()
		return written, strings.Contains(written, brokerWaitLine)
	})
}

func TestMergeBotStartWaitsForABrokerThatDoesNotAnswer(t *testing.T) {
	for outage, answer := range brokerOutages {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, then refused=%t", outage, refused), func(t *testing.T) {
				// Not parallel: ciphertest.NewAccountSessionRig points the metadata host at its stand with t.Setenv.
				rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
				rig.GitHub(brokerGitHubHost)
				if refused {
					rig.Refuse(brokertokens.GITHUB_MERGE_BOT_STAGE, "requester-not-listed")
				}
				resume := rig.StopAnswering(answer)
				var logged logtest.Buffer
				boot, app := brokerBoot(rig, mergebot.ModeStage), brokerApp(t)
				broker := brokerOf(t, boot)
				ended := make(chan error, 1)
				go func() {
					_, err := openMergeBotWriter(t.Context(), clock.Real(), boot, app, []string{brokerBotRepo}, broker, slog.New(slog.NewJSONHandler(&logged, nil)))
					ended <- err
				}()
				awaitBrokerWait(t, &logged, ended)
				resume()
				switch err := <-ended; {
				case !refused && err != nil:
					t.Fatalf("the start after the broker answered again = %v; want a writer:\n%s", err, logged.String())
				case refused && (err == nil || !strings.Contains(err.Error(), "requester-not-listed")):
					t.Fatalf("the start after the broker refused %s = %v; want its refusal", brokertokens.GITHUB_MERGE_BOT_STAGE, err)
				}
			})
		}
	}
}

func TestMergeBotStartEndsOnARefusalDuringAnOutage(t *testing.T) {
	// Not parallel: ciphertest.NewAccountSessionRig points the metadata host at its stand with t.Setenv.
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	rig.Upstream(brokerGitHubHost, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	rig.Refuse(brokertokens.GITHUB_MERGE_BOT_STAGE, "requester-not-listed")
	boot, app := brokerBoot(rig, mergebot.ModeStage), brokerApp(t)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	_, err := openMergeBotWriter(ctx, clock.Real(), boot, app, []string{brokerBotRepo}, brokerOf(t, boot), slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "requester-not-listed") {
		t.Fatalf("a start whose first needed profile is refused while GitHub answers 502 = %v; want the refusal", err)
	}
}

func TestMergeBotStartStopsWaitingForTheBrokerWithItsProcess(t *testing.T) {
	// Not parallel: ciphertest.NewAccountSessionRig points the metadata host at its stand with t.Setenv.
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	rig.StopAnswering(brokerOutages["HTTP 503"])
	boot, app := brokerBoot(rig, mergebot.ModeStage), brokerApp(t)
	broker := brokerOf(t, boot)
	jittered := false
	for range 2 {
		var logged logtest.Buffer
		held := clocktest.Held()
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		go func() {
			_, err := openMergeBotWriter(ctx, held, boot, app, []string{brokerBotRepo}, broker, slog.New(slog.NewJSONHandler(&logged, nil)))
			ended <- err
		}()
		awaitBrokerWait(t, &logged, ended)
		held.AwaitArmed(t, "the start to wait for the broker", 1)
		stop()
		if err := testwait.Receive(t, "the stopped start to end its wait, which no clock ends", ended); !errors.Is(err, context.Canceled) {
			t.Fatalf("the stopped start = %v; want context.Canceled", err)
		}
		wait := firstBrokerWait(t, logged.String())
		if wait <= 900*time.Millisecond || wait > time.Second {
			t.Errorf("the first wait for the broker is %v, want 1s less a random part under a tenth", wait)
		}
		jittered = jittered || wait < time.Second
	}
	if !jittered {
		t.Error("no start's first wait for the broker has a random part")
	}
}

func firstBrokerWait(t *testing.T, logged string) time.Duration {
	t.Helper()
	line, found := logtest.LineWhere(logtest.JSONLines(t, logged), func(line map[string]any) bool { return line["msg"] == brokerWaitLine })
	wait, isNumber := line["retry_in"].(float64)
	if !found || !isNumber {
		t.Fatalf("the log names no wait for the broker: %s", logged)
	}
	return time.Duration(wait)
}

func TestTheWaitsForTheSecretsBrokerKeepTheirSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute,
	}
	backoff := brokerBackoff()
	var got []time.Duration
	for range want {
		got = append(got, backoff.Next())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a start waits %v for a broker that does not answer, want %v", got, want)
	}
}

func TestAServerThatWaitsForTheBrokerIsNotReady(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	rig := ciphertest.NewProcessAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	resume := rig.StopAnswering(brokerOutages["HTTP 503"])
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	rig.GitHub(github.Listener.Addr().String())
	_, pem := githubtest.Key(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	maps.Copy(env, map[string]string{
		"DISPATCH_APP_CLIENT_ID": "Iv1.merge-bot-broker", "DISPATCH_APP_ID": "1", "DISPATCH_APP_PEM_B64": base64.StdEncoding.EncodeToString([]byte(pem)),
		"DISPATCH_GITHUB_API_BASE":         github.URL,
		"DISPATCH_MERGE_WINDOW_REPOS":      brokerBotRepo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
		"DISPATCH_MERGE_BOT_MODES":         brokerBotRepo + "=" + mergebot.ModeStage,
		"DISPATCH_MERGE_BOT_GROUP_SIZES":   brokerBotRepo + "=4",
		"DISPATCH_BROKER_URL":              rig.BrokerURL, "DISPATCH_BROKER_PROXY_URL": rig.ProxyURL, "DISPATCH_BROKER_CA_FILE": rig.CAFile,
		"DISPATCH_BROKER_SERVICE_ACCOUNT": rig.Account,
		"DISPATCH_TEST_BROKER_IAM_URL":    rig.IAMURL, "GCE_METADATA_HOST": rig.MetadataHost,
	})
	process := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, WebDist: env["DISPATCH_WEB_DIST"], Env: env})
	process.WaitForOutput(t, brokerWaitLine)
	waiting := readReadyz(t, process.url(""), readyzTimeout)
	if waiting.Status != http.StatusServiceUnavailable {
		t.Fatalf("/readyz while the start waits for the broker = %+v; want 503", waiting)
	}
	resume()
	process.waitHealthy(t)
	if ready := readReadyz(t, process.url(""), readyzTimeout); ready.Status != http.StatusOK {
		t.Fatalf("/readyz after the broker answered = %+v; want 200", ready)
	}
}

func TestMergeBotStackCallRefusedAtTheConnectIsNeverSent(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	var connects atomic.Int64
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			connects.Add(1)
		}
		w.Header().Set("Cipher-Proxy-Code", "GRANT_NOT_LIVE")
		w.Header().Set("Cipher-Proxy-Forwarded", "false")
		http.Error(w, "airlock: grant is expired, revoked, or its session ended", http.StatusProxyAuthRequired)
	}))
	t.Cleanup(refusing.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedProxy := "http://" + listener.Addr().String()
	_ = listener.Close()
	for _, tc := range []struct{ name, proxy string }{
		{"control: the proxy's port refuses the connection", closedProxy},
		{"the proxy answers the CONNECT 407 GRANT_NOT_LIVE", refusing.URL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker, err := brokertokens.New(brokertokens.Config{
				BrokerURL: rig.BrokerURL, ProxyURL: tc.proxy, CAFile: rig.CAFile, Account: rig.Account, IAMCredentialsURL: rig.IAMURL, Log: slog.New(slog.DiscardHandler),
			})
			if err != nil {
				t.Fatal(err)
			}
			gitHub, err := githubapp.New(brokerApp(t), "https://"+brokerGitHubHost, githubapp.WithHTTPClient(broker.HTTPClient()))
			if err != nil || gitHub == nil {
				t.Fatalf("githubapp.New = %v, %v", gitHub, err)
			}
			writes := mergebotgithub.NewLandWrites(gitHub, nil, broker)
			before := connects.Load()
			_, err = writes.MergeStack(t.Context(), brokerBotRepo, 8, fmt.Sprintf("%040d", 8), "", false)
			var notSent *mergebot.MergeNotSent
			var refusal *mergebot.MergeRefusal
			if tc.proxy == refusing.URL && connects.Load() == before {
				t.Fatalf("%s: the proxy took no CONNECT, so the call never met the refusal", tc.name)
			}
			if err == nil || !errors.As(err, &notSent) || errors.As(err, &refusal) {
				t.Errorf("%s: MergeStack = %v; want a call never sent (*mergebot.MergeNotSent)", tc.name, err)
			}
		})
	}
}

const (
	brokerScratchRepo   = "acme/scratch"
	brokerScratchPrefix = "GITHUB_MERGE_BOT_SCRATCH"
)

func scratchProfile(profile string) string {
	return brokerScratchPrefix + strings.TrimPrefix(profile, brokertokens.MergeBotPrefix)
}

func holdsRepository(profile, repo string) bool {
	switch {
	case strings.HasPrefix(profile, brokerScratchPrefix+"_"):
		return repo == brokerScratchRepo
	case profile == brokertokens.GITHUB_DISPATCH_CHECKS || profile == brokertokens.GITHUB_MERGE_WINDOW_LABEL:
		return true
	}
	return repo == brokerBotRepo
}

func TestMergeBotTakesEachRepositorysOwnProfiles(t *testing.T) {
	open := func(t *testing.T, profiles brokertokens.MergeBotProfiles) (*ciphertest.AccountSessionRig, *brokerGitHubByRepo, bootConfig, mergeBotWriter, string, error) {
		rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
		github := &brokerGitHubByRepo{rig: rig}
		rig.Upstream(brokerGitHubHost, github)
		boot := brokerBoot(rig, mergebot.ModeLand)
		boot.MergeBotModes = mergebot.Modes{brokerBotRepo: mergebot.ModeLand, brokerScratchRepo: mergebot.ModeLand}
		boot.MergeBotGroupSizes = mergebot.GroupSizes{brokerBotRepo: 4, brokerScratchRepo: 4}
		boot.MergeBotProfiles = profiles
		var logged logtest.Buffer
		writer, err := openMergeBotWriter(t.Context(), clock.Real(), boot, brokerApp(t), []string{brokerBotRepo, brokerScratchRepo}, brokerOf(t, boot), slog.New(slog.NewJSONHandler(&logged, nil)))
		return rig, github, boot, writer, logged.String(), err
	}
	t.Run("each repository writes with its own profiles", func(t *testing.T) {
		rig, github, boot, writer, logged, err := open(t, brokertokens.MergeBotProfiles{brokerScratchRepo: brokerScratchPrefix})
		if err != nil {
			t.Fatalf("open the merge bot's writer with the scratch repository on its own profiles: %v", err)
		}
		lines := logtest.JSONLines(t, logged)
		shared := []string{brokertokens.GITHUB_DISPATCH_CHECKS, brokertokens.GITHUB_MERGE_WINDOW_LABEL}
		for _, repo := range []string{brokerBotRepo, brokerScratchRepo} {
			for _, profile := range brokertokens.Profiles {
				asked, notAsked := profile, scratchProfile(profile)
				switch {
				case slices.Contains(shared, profile):
					notAsked = ""
				case repo == brokerScratchRepo:
					asked, notAsked = scratchProfile(profile), profile
				}
				if _, ok := logtest.LineWhere(lines, func(line map[string]any) bool {
					return strings.HasSuffix(fmt.Sprint(line["msg"]), "merge bot profile served") && line["profile"] == asked && line["repository"] == repo
				}); !ok {
					t.Fatalf("no line says %s was served for %s:\n%s", asked, repo, logged)
				}
				if _, ok := logtest.LineWhere(lines, func(line map[string]any) bool {
					return notAsked != "" && line["profile"] == notAsked && line["repository"] == repo
				}); ok {
					t.Fatalf("the start asked for %s for %s:\n%s", notAsked, repo, logged)
				}
			}
		}
		bot := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil)
		head := fmt.Sprintf("%040d", 7)
		for _, repo := range []string{brokerBotRepo, brokerScratchRepo} {
			for _, workflows := range []bool{false, true} {
				stage, land, read := brokertokens.GITHUB_MERGE_BOT_STAGE, brokertokens.GITHUB_MERGE_BOT_LAND, brokertokens.GITHUB_MERGE_BOT_LAND
				if workflows {
					stage, land = brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS, brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS
				}
				if repo == brokerScratchRepo {
					stage, land, read = scratchProfile(stage), scratchProfile(land), scratchProfile(read)
				}
				access, err := bot.Tokens.StagingAccess(t.Context(), repo, workflows)
				if got := rig.PlaceholderProfile(access.Token); err != nil || got != stage {
					t.Fatalf("staging access of %s with workflows %t carries %q, %v; want %s", repo, workflows, got, err, stage)
				}
				for _, write := range []struct {
					what, profile string
					send          func() error
				}{
					{"PUT /repos/" + repo + "/pulls/7/merge", land, func() error {
						_, err := bot.Writes.SquashMerge(t.Context(), repo, 7, head, "", workflows)
						return err
					}},
					{"PUT /repos/" + repo + "/pulls/8/merge-async", land, func() error {
						_, err := bot.Writes.MergeStack(t.Context(), repo, 8, head, "", workflows)
						return err
					}},
					{"GET /repos/" + repo + "/pulls/8/merge-async/request-1", read, func() error {
						_, err := bot.Writes.StackMerge(t.Context(), repo, 8, "request-1")
						return err
					}},
				} {
					if err := write.send(); err != nil {
						t.Fatalf("%s with workflows %t: %v", write.what, workflows, err)
					}
					if call, want := github.last(), (brokerCall{what: write.what, profile: write.profile}); call != want {
						t.Fatalf("%s with workflows %t reached GitHub as %+v; want %+v", write.what, workflows, call, want)
					}
				}
			}
		}
	})
	for _, c := range []struct {
		name     string
		profiles brokertokens.MergeBotProfiles
		refused  string
	}{
		{"a scratch grant for Legion is refused", brokertokens.MergeBotProfiles{brokerBotRepo: brokerScratchPrefix},
			brokerBotRepo + " in land mode needs " + scratchProfile(brokertokens.GITHUB_MERGE_BOT_STAGE)},
		{"Legion's grant for the scratch repository is refused", nil,
			brokerScratchRepo + " in land mode needs " + brokertokens.GITHUB_MERGE_BOT_STAGE},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, _, _, logged, err := open(t, c.profiles)
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Fatalf("the start answered %v; want a refusal naming %q\n%s", err, c.refused, logged)
			}
		})
	}
}

type brokerGitHubByRepo struct {
	rig   *ciphertest.AccountSessionRig
	mu    sync.Mutex
	calls []brokerCall
}

func (g *brokerGitHubByRepo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	profile := g.rig.TokenProfile(token)
	rest, _ := strings.CutPrefix(r.URL.Path, "/repos/")
	owner, rest, _ := strings.Cut(rest, "/")
	name, route, _ := strings.Cut(rest, "/")
	repo := owner + "/" + name
	status, answer := http.StatusOK, fmt.Sprintf(`{"full_name":%q}`, repo)
	switch {
	case profile == "" || !holdsRepository(profile, repo):
		http.NotFound(w, r)
		return
	case r.Method == http.MethodPut && route == "pulls/7/merge":
		answer = fmt.Sprintf(`{"sha":"%040d","merged":true}`, 70)
	case r.Method == http.MethodPut && route == "pulls/8/merge-async":
		status, answer = http.StatusAccepted, `{"status":"pending","details":{"message":"Merge request enqueued.","uuid":"request-1","merge_method":"squash","merge_action":"default"}}`
	case r.Method == http.MethodGet && route == "pulls/8/merge-async/request-1":
		answer = `{"status":"pending"}`
	case r.Method != http.MethodGet || route != "":
		http.NotFound(w, r)
		return
	}
	g.mu.Lock()
	g.calls = append(g.calls, brokerCall{what: r.Method + " " + r.URL.Path, profile: profile})
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, answer)
}

func (g *brokerGitHubByRepo) last() brokerCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) == 0 {
		return brokerCall{}
	}
	return g.calls[len(g.calls)-1]
}

// If this test fails because it is brittle, delete it.
func TestMergeBotProfilesSetting(t *testing.T) {
	t.Parallel()
	t.Run("normalized entries reach boot and the bot", func(t *testing.T) {
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{
			"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets,acme/gadgets",
			"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
			mergeBotProfilesSetting:            " Acme/Widgets = GITHUB_MERGE_BOT_WIDGETS ",
		}))
		want := brokertokens.MergeBotProfiles{"acme/widgets": "GITHUB_MERGE_BOT_WIDGETS"}
		if err != nil || !maps.Equal(boot.MergeBotProfiles, want) {
			t.Fatalf("boot profiles = %v, %v; want %v", boot.MergeBotProfiles, err, want)
		}
		for repo, want := range map[string]string{"acme/widgets": "GITHUB_MERGE_BOT_WIDGETS_LAND_WORKFLOWS", "ACME/Widgets": "GITHUB_MERGE_BOT_WIDGETS_LAND_WORKFLOWS", "acme/gadgets": brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS} {
			if got := boot.MergeBotProfiles.Of(repo, brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS); got != want {
				t.Errorf("%s's land profile for a workflow change = %s; want %s", repo, got, want)
			}
		}
		if got := boot.MergeBotProfiles.Of("acme/widgets", brokertokens.GITHUB_DISPATCH_CHECKS); got != brokertokens.GITHUB_DISPATCH_CHECKS {
			t.Errorf("acme/widgets's checks profile = %s; want %s for every repository", got, brokertokens.GITHUB_DISPATCH_CHECKS)
		}
	})
	t.Run("a prefix passes where the broker holds the profile names it makes", func(t *testing.T) {
		for _, prefix := range []string{
			"A", "GITHUB_MERGE_BOT_SCRATCH", "X9_Y2", strings.Repeat("LONG_", 20) + "PREFIX",
			"GITHUB__X", "GITHUB_", "_GITHUB", "9X", "github_merge_bot", "github.scratch", "GITHUB-X", "GITHUB X",
		} {
			refused := ciphertest.ProfileNameRefused(prefix + "_STAGE")
			_, err := parseMergeBotProfiles("acme/widgets="+prefix, []string{"acme/widgets"}, true)
			if (err == nil) != (refused == nil) {
				t.Errorf("the setting answers %v for the prefix %q; the broker answers %v for its profile %s_STAGE", err, prefix, refused, prefix)
			}
		}
	})
	for _, row := range []struct {
		name, profiles, refusal string
	}{
		{name: "unset"},
		{name: "outside window", profiles: "acme/other=GITHUB_MERGE_BOT_OTHER", refusal: `entry "acme/other=GITHUB_MERGE_BOT_OTHER": acme/other is not one of the merge window's repositories`},
		{name: "repeated repository", profiles: "acme/widgets=GITHUB_MERGE_BOT_A,ACME/Widgets=GITHUB_MERGE_BOT_B", refusal: `entry "ACME/Widgets=GITHUB_MERGE_BOT_B": acme/widgets is named twice`},
		{name: "no prefix", profiles: "acme/widgets", refusal: `entry "acme/widgets": want owner/name=<prefix>`},
		{name: "empty entry", profiles: "acme/widgets=GITHUB_MERGE_BOT_A,", refusal: `entry "": want owner/name=<prefix>`},
		{name: "lowercase prefix", profiles: "acme/widgets=github_merge_bot", refusal: `entry "acme/widgets=github_merge_bot": the prefix "github_merge_bot" is not`},
		{name: "prefix ending in an underscore", profiles: "acme/widgets=GITHUB_MERGE_BOT_", refusal: `the prefix "GITHUB_MERGE_BOT_" is not`},
		{name: "two underscores in a row", profiles: "acme/widgets=GITHUB__X", refusal: `entry "acme/widgets=GITHUB__X": the prefix "GITHUB__X" is not`},
		{name: "blank prefix", profiles: "acme/widgets=", refusal: `the prefix "" is not`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				mergeBotProfilesSetting:            row.profiles,
			}))
			if row.refusal == "" {
				if err != nil || len(boot.MergeBotProfiles) != 0 {
					t.Fatalf("boot profiles = %v, %v; want none", boot.MergeBotProfiles, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), mergeBotProfilesSetting+": ") || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("boot error = %v; want a refusal of %s naming %q", err, mergeBotProfilesSetting, row.refusal)
			}
		})
	}
}
