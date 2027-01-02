package main

import (
	"bufio"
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
	"testing/synctest"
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
	"github.com/sjawhar/envoy/roundtrip"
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
		status, answer = http.StatusAccepted, `{"status":"pending","uuid":"request-1"}`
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
	case r.Method == http.MethodGet:
		_, _ = fmt.Fprintf(w, `{"full_name":%q}`, brokerBotRepo)
	default:
		g.writes = append(g.writes, r.Method+" "+r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"id":501}`)
		case strings.HasSuffix(r.URL.Path, "/merge-async"):
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprint(w, `{"status":"pending","uuid":"request-1"}`)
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
		return []error{posted, merged, stacked, read}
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
	if mints, sent := github.counts(); mints == 0 || sent != 3 {
		t.Fatalf("control: the App client's mint and its three writes were counted as %d mints and %d writes; want a mint and 3 writes", mints, sent)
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

func TestMergeBotStartParksUnansweredProfiles(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(int) int { return http.StatusServiceUnavailable }
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		broker := brokerOf(t, boot)
		writer := awaitCappedWriter(t, ctx, boot, app, broker, brokerBotRepo)
		if stand.grantCount() != 10 || len(stand.probeCalls()) != 0 {
			t.Fatalf("startup sent %d grant requests and %d GitHub requests, want 10 and 0", stand.grantCount(), len(stand.probeCalls()))
		}
		appGitHub := &ownAppGitHub{}
		readTransport := roundtrip.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/repos/"+brokerBotRepo+"/pulls/7" {
				fmt.Fprint(w, `{"head":{"sha":"observed-head"},"base":{"ref":"main"},"state":"open"}`)
				return
			}
			appGitHub.ServeHTTP(w, r)
		}))
		reader, err := githubapp.New(app, boot.GitHubAPIBase, githubapp.WithHTTPClient(&http.Client{Transport: readTransport}))
		if err != nil {
			t.Fatal(err)
		}
		bot := newMergeBot(boot, nil, reader, core.Deps{}, nil, writer, nil)
		if pull, err := bot.GitHub.PullRequest(ctx, brokerBotRepo, 7); err != nil || pull.Head != "observed-head" {
			t.Fatalf("merge bot read while writes are parked = %+v, %v", pull, err)
		}
		if _, err := bot.Tokens.StagingAccess(ctx, brokerBotRepo, false); err == nil {
			t.Fatal("parked staging access returned a grant")
		}
		_, post := bot.Writes.PostCheck(ctx, brokerBotRepo, githubapp.CheckRunPost{}, nil)
		_, squash := bot.Writes.SquashMerge(ctx, brokerBotRepo, 7, "head", "", false)
		_, stack := bot.Writes.MergeStack(ctx, brokerBotRepo, 7, "head", "", false)
		_, status := bot.Writes.StackMerge(ctx, brokerBotRepo, 7, "request")
		_, prepare := bot.Writes.PrepareMerge(ctx, brokerBotRepo, false)
		var postNotSent *mergebot.CheckPostNotSent
		if !errors.As(post, &postNotSent) {
			t.Errorf("PostCheck returned %v, want CheckPostNotSent", post)
		}
		for _, call := range []struct {
			name string
			err  error
		}{{"SquashMerge", squash}, {"MergeStack", stack}, {"PrepareMerge", prepare}} {
			var mergeNotSent *mergebot.MergeNotSent
			if !errors.As(call.err, &mergeNotSent) {
				t.Errorf("%s returned %v, want MergeNotSent", call.name, call.err)
			}
		}
		var gated *mergebot.MergeNotSent
		if status == nil || errors.As(status, &gated) {
			t.Errorf("StackMerge returned %v, want the read to ask the broker for its grant past the write gate", status)
		}
		if stand.grantCount() != 11 || len(stand.probeCalls()) != 0 {
			t.Fatalf("parked writes sent %d grant requests and %d GitHub requests including startup, want 11, one for the merge read, and 0", stand.grantCount(), len(stand.probeCalls()))
		}
	})
}

func TestMergeBotNextWriteRecoversAllUnconfirmedProfiles(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(call int) int {
			if call <= 10 {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		writer := awaitCappedWriter(t, ctx, boot, app, brokerOf(t, boot), brokerBotRepo)
		if stand.grantCount() != 10 || len(stand.probeCalls()) != 0 {
			t.Fatalf("start sent %d grants and %d probe GETs, want ten unanswered grants", stand.grantCount(), len(stand.probeCalls()))
		}
		bot := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil)
		time.Sleep(2 * time.Minute)
		access, err := bot.Tokens.StagingAccess(ctx, brokerBotRepo, true)
		if err != nil || access.Token != brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS || len(stand.probeCalls()) != 5 {
			t.Fatalf("next staging write = %+v, %v after %d probe GETs, want the recovered grant after confirming all five profiles", access, err, len(stand.probeCalls()))
		}
	})
}

// TestMergeBotRecoversAParkedRepositoryUnderItsOwnProfiles parks a repository that
// DISPATCH_MERGE_BOT_PROFILES maps to its own prefix, and checks that its next write confirms
// the repository's own stage and land profiles and the shared checks profile, as main's start
// asks them, and takes its grant under its own name. The default profiles cannot read it.
func TestMergeBotRecoversAParkedRepositoryUnderItsOwnProfiles(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		boot.MergeBotProfiles = brokertokens.MergeBotProfiles{brokerBotRepo: brokerScratchPrefix}
		want := []string{brokertokens.GITHUB_DISPATCH_CHECKS}
		for _, profile := range brokertokens.Profiles {
			if mapped := boot.MergeBotProfiles.Of(brokerBotRepo, profile); mapped != profile {
				want = append(want, mapped)
			}
		}
		stand.extra = want[1:]
		stand.grantStatus = func(call int) int {
			if call <= 10 {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		stand.readStatus = func(_, profile string) int {
			if strings.HasPrefix(profile, brokertokens.MergeBotPrefix+"_") && !strings.HasPrefix(profile, brokerScratchPrefix+"_") {
				return http.StatusNotFound
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		writer := awaitCappedWriter(t, ctx, boot, app, brokerOf(t, boot), brokerBotRepo)
		if stand.grantCount() != 10 || len(stand.probeCalls()) != 0 {
			t.Fatalf("start sent %d grants and %d probe GETs, want ten unanswered grants", stand.grantCount(), len(stand.probeCalls()))
		}
		bot := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil)
		time.Sleep(2 * time.Minute)
		access, err := bot.Tokens.StagingAccess(ctx, brokerBotRepo, true)
		var asked []string
		for _, call := range stand.probeCalls() {
			asked = append(asked, call.profile)
		}
		slices.Sort(asked)
		slices.Sort(want)
		if err != nil || access.Token != scratchProfile(brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS) || !slices.Equal(asked, want) {
			t.Fatalf("next staging write = %+v, %v after probe GETs with %v, want the grant of %s after confirming %v",
				access, err, asked, scratchProfile(brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS), want)
		}
	})
}

func TestMergeBotHourlyProbesEndAfterTwentyFourHours(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(int) int { return http.StatusServiceUnavailable }
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		began := time.Now()
		writer := awaitCappedWriter(t, ctx, boot, app, brokerOf(t, boot), brokerBotRepo)
		time.Sleep(time.Until(began.Add(24*time.Hour + 6*time.Minute)))
		synctest.Wait()
		if stand.grantCount() != 34 {
			t.Fatalf("after the hourly window broker took %d requests, want 10 startup and 24 hourly requests", stand.grantCount())
		}
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		if stand.grantCount() != 34 {
			t.Fatalf("idle broker took %d requests after the hourly window, want 34", stand.grantCount())
		}
		tokens := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil).Tokens
		for range 12 {
			_, _ = tokens.StagingAccess(ctx, brokerBotRepo, false)
			time.Sleep(5 * time.Second)
		}
		synctest.Wait()
		if stand.grantCount() != 35 {
			t.Fatalf("broker took %d requests after renewed demand, want a single new request", stand.grantCount())
		}
		time.Sleep(time.Hour - time.Minute - time.Second)
		synctest.Wait()
		if stand.grantCount() != 35 {
			t.Fatalf("broker took %d requests within the hour after the demand, want 35: one try an hour", stand.grantCount())
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if stand.grantCount() != 36 {
			t.Fatalf("broker took %d requests an hour after the demand, want 36: the demand the hour held is tried at its end", stand.grantCount())
		}
	})
}

func recoveryReads(stand *brokerProbeStand) []string {
	var reads []string
	for _, call := range stand.probeCalls() {
		reads = append(reads, call.what+" "+call.profile)
	}
	return reads
}

func profileReads(repo string, profiles ...string) []string {
	reads := make([]string, len(profiles))
	for i, profile := range profiles {
		reads[i] = "GET /repos/" + repo + " " + profile
	}
	return reads
}

// TestMergeBotRecoveryAsksTheParkedProfilesInTheStartsOrder checks that recovery asks the parked
// profiles in the order main's start asks them, one repository after another, and that a try
// stops at the first profile that fails. While the first repository's checks profile goes
// unanswered, each try asks that profile alone, as main's start asks it again and never reaches
// the repositories after it; the try after it answers confirms the rest.
func TestMergeBotRecoveryAsksTheParkedProfilesInTheStartsOrder(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		const other, third = "acme/other", "acme/third"
		boot.MergeBotModes[other] = mergebot.ModeLand
		boot.MergeBotModes[third] = mergebot.ModeLand
		stand.grantStatus = func(call int) int {
			if call <= brokerStartupProbeCap {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		var checksDown atomic.Bool
		checksDown.Store(true)
		stand.readStatus = func(_, profile string) int {
			if profile == brokertokens.GITHUB_DISPATCH_CHECKS && checksDown.Load() {
				return http.StatusBadGateway
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		writer := awaitCappedWriter(t, ctx, boot, app, brokerOf(t, boot), brokerBotRepo, other, third)
		tokens := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil).Tokens
		parked := time.Now()
		want := profileReads(brokerBotRepo, mergeBotLandProfiles...)
		for try := 1; try <= 10; try++ {
			time.Sleep(time.Until(parked.Add(time.Duration(try) * brokerRecoverySpacing)))
			if _, err := tokens.StagingAccess(ctx, third, false); err == nil {
				t.Fatal("a write took a grant while a parked profile goes unanswered")
			}
			synctest.Wait()
			if try > 1 {
				want = append(want, profileReads(brokerBotRepo, brokertokens.GITHUB_DISPATCH_CHECKS)...)
			}
			if got := recoveryReads(stand); !slices.Equal(got, want) {
				t.Fatalf("after %d tries the recovery read %v, want %v: the first try stops at %s's checks profile and each later try asks it alone",
					try, got, want, brokerBotRepo)
			}
		}
		checksDown.Store(false)
		time.Sleep(brokerRecoverySpacing)
		if _, err := tokens.StagingAccess(ctx, third, false); err != nil {
			t.Fatalf("the first write after the checks profile answers = %v, want its grant", err)
		}
		want = append(want, profileReads(brokerBotRepo, brokertokens.GITHUB_DISPATCH_CHECKS)...)
		want = append(want, profileReads(other, mergeBotLandProfiles...)...)
		want = append(want, profileReads(third, mergeBotLandProfiles...)...)
		if got := recoveryReads(stand); !slices.Equal(got, want) {
			t.Fatalf("the try after the checks profile answers read %v in all, want %v: the rest of the parked profiles in the start's order", got, want)
		}
	})
}

func TestMergeBotDemandSharesTheRecoverySpacing(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(int) int { return http.StatusServiceUnavailable }
		other := "acme/other"
		boot.MergeBotModes[other] = mergebot.ModeLand
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		writer := awaitCappedWriter(t, ctx, boot, app, brokerOf(t, boot), brokerBotRepo, other)
		tokens := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil).Tokens
		parked := time.Now()
		for _, step := range []struct {
			demandUntil, at time.Duration
			grants          int
		}{
			{brokerRecoverySpacing - 5*time.Second, brokerRecoverySpacing - time.Second, 10},
			{0, brokerRecoverySpacing + time.Second, 11},
			{2*brokerRecoverySpacing - 5*time.Second, 2*brokerRecoverySpacing - time.Second, 11},
			{0, 2*brokerRecoverySpacing + time.Second, 12},
		} {
			for time.Since(parked) < step.demandUntil {
				_, _ = tokens.StagingAccess(ctx, brokerBotRepo, false)
				_, _ = tokens.StagingAccess(ctx, other, false)
				time.Sleep(5 * time.Second)
			}
			time.Sleep(time.Until(parked.Add(step.at)))
			synctest.Wait()
			if stand.grantCount() != step.grants {
				t.Fatalf("%s after the cap the broker took %d requests, want %d: writes during the spacing queue one shared try at its end",
					step.at, stand.grantCount(), step.grants)
			}
		}
	})
}

// TestMergeBotAnswerWakesOtherParkedRepositories checks service recovery: the try that gets the
// first answer after an outage goes on to every parked repository in the start's order, as main's
// start goes on once the broker answers, so the first write after the outage takes its grant.
func TestMergeBotAnswerWakesOtherParkedRepositories(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		const other = "acme/other"
		const third = "acme/third"
		boot.MergeBotModes[brokerBotRepo] = mergebot.ModeStage
		boot.MergeBotModes[other] = mergebot.ModeStage
		boot.MergeBotModes[third] = mergebot.ModeStage
		stand.readStatus = func(_, _ string) int {
			if len(stand.probeCalls()) <= brokerStartupProbeCap {
				return http.StatusBadGateway
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		writer := awaitCappedWriter(t, ctx, boot, app, brokerOf(t, boot), brokerBotRepo, other, third)
		tokens := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil).Tokens
		time.Sleep(brokerRecoverySpacing)
		if _, err := tokens.StagingAccess(ctx, brokerBotRepo, false); err != nil {
			t.Fatalf("the first write after the outage = %v, want its grant after its try confirmed every parked repository", err)
		}
		var want []string
		for _, repo := range []string{brokerBotRepo, other, third} {
			want = append(want, profileReads(repo, mergeBotStageProfiles...)...)
		}
		if got := recoveryReads(stand)[brokerStartupProbeCap:]; !slices.Equal(got, want) {
			t.Fatalf("the first try after the outage read %v, want every parked profile in the start's order: %v", got, want)
		}
	})
}

// TestMergeBotRecoveryRefusalLeavesTheRepositoryParked checks the named limit for a refusal after
// the start: the profile stays parked and every write stays held, as main's start refuses to
// run, and Dispatch asks it again at most once an hour. Writes within the hour after the refusal
// ask the broker nothing, and the try at the hour's end confirms it.
func TestMergeBotRecoveryRefusalLeavesTheRepositoryParked(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		stand.grantStatus = func(call int) int {
			switch {
			case call <= brokerStartupProbeCap:
				return http.StatusServiceUnavailable
			case call == brokerStartupProbeCap+1:
				return http.StatusForbidden
			default:
				return http.StatusOK
			}
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		writer := awaitCappedWriter(t, ctx, boot, app, brokerOf(t, boot), brokerBotRepo)
		tokens := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil).Tokens
		time.Sleep(brokerRecoverySpacing)
		if _, err := tokens.StagingAccess(ctx, brokerBotRepo, false); err == nil || !strings.Contains(err.Error(), "requester-not-listed") {
			t.Fatalf("staging after a recovery refusal = %v, want the repository still parked with the refusal", err)
		}
		refused := time.Now()
		for time.Since(refused) < time.Hour-time.Minute {
			if _, err := tokens.StagingAccess(ctx, brokerBotRepo, false); err == nil || !strings.Contains(err.Error(), "requester-not-listed") {
				t.Fatalf("staging %s after the refusal = %v, want it held with the refusal", time.Since(refused), err)
			}
			time.Sleep(time.Minute)
		}
		time.Sleep(time.Until(refused.Add(time.Hour - time.Second)))
		synctest.Wait()
		if got, want := stand.grantCount(), brokerStartupProbeCap+1; got != want {
			t.Fatalf("writes within the hour after the refusal left %d grant requests with the start's, want %d: a refused profile is asked at most once an hour", got, want)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got, want := stand.grantCount(), brokerStartupProbeCap+1+len(mergeBotLandProfiles); got != want {
			t.Fatalf("the try at the hour's end left %d grant requests with the start's, want %d: the demand the hour held is tried at its end", got, want)
		}
		if _, err := tokens.StagingAccess(ctx, brokerBotRepo, false); err != nil {
			t.Fatalf("staging after a later served recovery = %v", err)
		}
	})
}

// TestRecoveryAsksTheMergeBotsProfilesBeforeTheLabelProfile checks that recovery asks the merge
// bot's parked profiles before the label profile, in the order of main's start, which opens the
// merge bot's writer before the label writer. While a label read goes unanswered, the write stays
// held; once it answers, the next try reads only the gated list.
func TestRecoveryAsksTheMergeBotsProfilesBeforeTheLabelProfile(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		const labelOnly = "acme/label-only"
		stand.grantStatus = func(call int) int {
			if call <= brokerStartupProbeCap {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		var labelDown atomic.Bool
		labelDown.Store(true)
		stand.readStatus = func(repo, _ string) int {
			if repo == labelOnly && labelDown.Load() {
				return http.StatusBadGateway
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		probes := newMergeBrokerProbes(brokerOf(t, boot), boot.GitHubAPIBase, clock.Real(), slog.New(slog.DiscardHandler))
		writer, err := openMergeBotWriterWith(ctx, probes, boot, app, []string{brokerBotRepo})
		if err != nil {
			t.Fatalf("merge bot writer blocked startup at the cap: %v", err)
		}
		if _, err := newMergeWindowLabelsWith(ctx, probes, app, []string{brokerBotRepo, labelOnly}); err != nil {
			t.Fatalf("label writer blocked startup at the cap: %v", err)
		}
		probes.startRecovery(ctx)
		tokens := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil).Tokens
		time.Sleep(brokerRecoverySpacing)
		if _, err := tokens.StagingAccess(ctx, brokerBotRepo, false); err == nil || !strings.Contains(err.Error(), labelOnly) {
			t.Fatalf("a write while %s's label read goes unanswered = %v, want it parked with that read's failure", labelOnly, err)
		}
		labels := profileReads(brokerBotRepo, brokertokens.GITHUB_MERGE_WINDOW_LABEL)
		labels = append(labels, profileReads(labelOnly, brokertokens.GITHUB_MERGE_WINDOW_LABEL)...)
		want := append(profileReads(brokerBotRepo, mergeBotLandProfiles...), labels...)
		if got := recoveryReads(stand); !slices.Equal(got, want) {
			t.Fatalf("the first try read %v, want the merge bot's profiles and then the gated list: %v", got, want)
		}
		labelDown.Store(false)
		time.Sleep(brokerRecoverySpacing)
		if _, err := tokens.StagingAccess(ctx, brokerBotRepo, false); err != nil {
			t.Fatalf("a write after %s answers = %v, want its grant", labelOnly, err)
		}
		want = append(want, labels...)
		if got := recoveryReads(stand); !slices.Equal(got, want) {
			t.Fatalf("the tries read %v, want the second to read only the gated list: %v", got, want)
		}
	})
}

// Main's start writes nothing until the broker serves every repository's profiles, so a
// repository whose profiles the start confirmed writes nothing while another stays parked: its
// write is held and asks the broker nothing, and its demand brings the parked one's try.
func TestAConfirmedRepositoryWritesNothingWhileAnotherIsParked(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		const other = "acme/other"
		boot.MergeBotModes[other] = mergebot.ModeStage
		var otherDown atomic.Bool
		otherDown.Store(true)
		stand.readStatus = func(repo, _ string) int {
			if repo == other && otherDown.Load() {
				return http.StatusBadGateway
			}
			return http.StatusOK
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		writer := awaitCappedWriter(t, ctx, boot, app, brokerOf(t, boot), brokerBotRepo, other)
		confirmed := func(repo string) bool {
			writer.probes.mu.Lock()
			defer writer.probes.mu.Unlock()
			return writer.probes.parkedFor(repo) == nil
		}
		if !confirmed(brokerBotRepo) || confirmed(other) {
			t.Fatalf("control: the start confirmed %s %t and %s %t, want the first confirmed and the second parked",
				brokerBotRepo, confirmed(brokerBotRepo), other, confirmed(other))
		}
		tokens := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil).Tokens
		synctest.Wait()
		grants, reads := stand.grantCount(), len(stand.probeCalls())
		if _, err := tokens.StagingAccess(ctx, brokerBotRepo, false); err == nil || !strings.Contains(err.Error(), other) {
			t.Fatalf("a write of the confirmed %s while %s is parked = %v, want it held until %s is confirmed", brokerBotRepo, other, err, other)
		}
		synctest.Wait()
		if stand.grantCount() != grants || len(stand.probeCalls()) != reads {
			t.Fatalf("the held write sent %d grant requests and %d reads, want none", stand.grantCount()-grants, len(stand.probeCalls())-reads)
		}
		otherDown.Store(false)
		time.Sleep(brokerRecoverySpacing + time.Second)
		synctest.Wait()
		if !confirmed(other) {
			t.Fatalf("the held write's demand did not bring %s's try within %s", other, brokerRecoverySpacing)
		}
		if _, err := tokens.StagingAccess(ctx, brokerBotRepo, false); err != nil {
			t.Fatalf("after %s was confirmed, the write of %s = %v, want its grant", other, brokerBotRepo, err)
		}
	})
}

// A write held while another repository is parked takes that repository's name and cause under
// the lock, so a failed try of the parked repository, which writes its cause, runs beside held
// writes with no race.
func TestAHeldWriteRacesNoFailedTryOfTheParkedRepository(t *testing.T) {
	withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
		const other = "acme/other"
		boot.MergeBotModes[other] = mergebot.ModeStage
		var hold atomic.Bool
		release := make(chan struct{})
		stand.readStatus = func(repo, _ string) int {
			if repo != other {
				return http.StatusOK
			}
			if hold.Load() {
				<-release
			}
			return http.StatusBadGateway
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		writer := awaitCappedWriter(t, ctx, boot, app, brokerOf(t, boot), brokerBotRepo, other)
		tokens := newMergeBot(boot, nil, nil, core.Deps{}, nil, writer, nil).Tokens
		time.Sleep(brokerRecoverySpacing + time.Second)
		synctest.Wait()
		reads := len(stand.probeCalls())
		hold.Store(true)
		tried := make(chan struct{})
		go func() {
			defer close(tried)
			_, _ = tokens.StagingAccess(ctx, other, false)
		}()
		synctest.Wait()
		if got := len(stand.probeCalls()) - reads; got != 1 {
			t.Fatalf("control: %s's write sent %d reads before its reply, want its one try waiting for its reply", other, got)
		}
		close(release)
		held := 0
		for running := true; running; held++ {
			select {
			case <-tried:
				running = false
			default:
			}
			if _, err := tokens.StagingAccess(ctx, brokerBotRepo, false); err == nil || !strings.Contains(err.Error(), other) {
				t.Fatalf("a write of the confirmed %s while %s is parked = %v, want it held", brokerBotRepo, other, err)
			}
		}
		if got := len(stand.probeCalls()) - reads; got != 1 || held < 2 {
			t.Fatalf("control: %s's write sent %d reads beside %d held writes, want its one failed try beside held writes", other, got, held)
		}
	})
}

type brokerProbeStand struct {
	mu          sync.Mutex
	grants      int
	probes      []brokerCall
	extra       []string
	grantStatus func(int) int
	readStatus  func(string, string) int
}

func (s *brokerProbeStand) served() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(slices.Clone(brokertokens.Profiles), s.extra...)
}

func (s *brokerProbeStand) grantCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grants
}

func (s *brokerProbeStand) probeCalls() []brokerCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.probes)
}

func (s *brokerProbeStand) serveBroker(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	w.Header().Set("Content-Type", "application/json")
	switch path := r.URL.Path; {
	case r.Method == http.MethodGet && path == "/v1/settings":
		fmt.Fprint(w, `{"google_exchange_audience":"probe-stand"}`)
	case r.Method == http.MethodPost && strings.HasSuffix(path, ":generateIdToken"):
		fmt.Fprint(w, `{"token":"fixture-id-token"}`)
	case r.Method == http.MethodPost && path == "/v1/oauth/token":
		fmt.Fprint(w, `{"access_token":"fixture-access-token","token_type":"DPoP","expires_in":900,"credential_id":"fixture-credential"}`)
	case r.Method == http.MethodPost && (path == "/v1/enrollments" || path == "/v1/enrollments/fixture/renew"):
		fmt.Fprintf(w, `{"enrollment_id":"fixture","lease_expires_at":%q}`, time.Now().Add(15*time.Minute).Format(time.RFC3339Nano))
	case r.Method == http.MethodPost && path == "/v1/requests":
		s.mu.Lock()
		s.grants++
		call, status := s.grants, s.grantStatus
		s.mu.Unlock()
		switch status(call) {
		case http.StatusOK:
			fmt.Fprint(w, `{"request_id":"fixture","state":"granted","grant_id":"fixture"}`)
		case http.StatusForbidden:
			fmt.Fprint(w, `{"request_id":"fixture","state":"denied","detail":"requester-not-listed"}`)
		default:
			http.Error(w, `{"code":"UNAVAILABLE"}`, http.StatusServiceUnavailable)
		}
	case r.Method == http.MethodPost && path == "/v1/grants/fixture/values":
		names := make([]string, 0, len(brokertokens.Profiles))
		for _, profile := range s.served() {
			names = append(names, fmt.Sprintf(`%q:{"value":%q}`, profile, profile))
		}
		fmt.Fprintf(w, `{"airlock":{"proxy_password":"fixture-password","names":{%s}}}`, strings.Join(names, ","))
	default:
		http.NotFound(w, r)
	}
}

func withBrokerProbeStand(t *testing.T, run func(*testing.T, *brokerProbeStand, bootConfig, *auth.AppConfig)) {
	t.Helper()
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	boot, app := brokerBoot(rig, mergebot.ModeLand), brokerApp(t)
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/token" || r.Header.Get("Metadata-Flavor") != "Google" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Connection", "close")
		w.Header().Set("Metadata-Flavor", "Google")
		fmt.Fprint(w, `{"access_token":"fixture-metadata-token","expires_in":3600,"token_type":"Bearer"}`)
	}))
	t.Cleanup(metadata.Close)
	t.Setenv("GCE_METADATA_HOST", metadata.Listener.Addr().String())
	boot.GitHubAPIBase = "http://" + brokerGitHubHost
	boot.MergeBotBroker.BrokerURL = "https://broker.example.test"
	boot.MergeBotBroker.IAMCredentialsURL = "https://iam.example.test"
	boot.MergeBotBroker.ProxyURL = "http://proxy.example.test"
	synctest.Test(t, func(t *testing.T) {
		stand := &brokerProbeStand{
			grantStatus: func(int) int { return http.StatusOK },
			readStatus:  func(string, string) int { return http.StatusOK },
		}
		boot.MergeBotBroker.HTTP = &http.Client{Transport: roundtrip.Handler(http.HandlerFunc(stand.serveBroker))}
		original := http.DefaultTransport
		transport := original.(*http.Transport).Clone()
		defer func() { http.DefaultTransport = original }()
		transport.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
			if addr != "proxy.example.test:80" {
				return nil, fmt.Errorf("unexpected proxy address %q", addr)
			}
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				req, err := http.ReadRequest(bufio.NewReader(server))
				if err != nil {
					t.Errorf("proxy received an invalid request: %v", err)
					return
				}
				profile, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
				repo, ok := strings.CutPrefix(req.URL.Path, "/repos/")
				recorder := httptest.NewRecorder()
				stand.mu.Lock()
				stand.probes = append(stand.probes, brokerCall{what: req.Method + " " + req.URL.Path, profile: profile})
				stand.mu.Unlock()
				if req.Method != http.MethodGet || !ok || !req.URL.IsAbs() || !slices.Contains(stand.served(), profile) {
					t.Errorf("unexpected request through the proxy: %s %s, profile %q", req.Method, req.URL.Path, profile)
					recorder.WriteHeader(http.StatusBadRequest)
				} else {
					recorder.WriteHeader(stand.readStatus(repo, profile))
				}
				response := recorder.Result()
				response.Close = true
				if err := response.Write(server); err != nil {
					t.Errorf("proxy could not answer: %v", err)
				}
			}()
			return client, nil
		}
		http.DefaultTransport = transport
		run(t, stand, boot, app)
	})
}

func awaitCappedWriter(t *testing.T, ctx context.Context, boot bootConfig, app *auth.AppConfig, broker *brokertokens.Client, repos ...string) mergeBotWriter {
	t.Helper()
	startCtx, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	type result struct {
		writer mergeBotWriter
		err    error
	}
	opened := make(chan result, 1)
	go func() {
		writer, err := openMergeBotWriter(startCtx, clock.Real(), boot, app, repos, broker, slog.New(slog.DiscardHandler))
		opened <- result{writer, err}
	}()
	select {
	case r := <-opened:
		if r.err != nil {
			t.Fatalf("opening the writer at the cap: %v", r.err)
		}
		return r.writer
	case <-time.After(5 * time.Minute):
		stop()
		r := <-opened
		t.Fatalf("the writer was still waiting after the cap: %v", r.err)
		return mergeBotWriter{}
	}
}

func TestMergeBotBrokerProbeRequests(t *testing.T) {
	for _, row := range []struct {
		name       string
		window     time.Duration
		grantDown  bool
		mainGrants int
		mainGitHub int
	}{
		{"broker-2h", 2 * time.Hour, true, 132, 0},
		{"github-2h", 2 * time.Hour, false, 64, 125},
		{"broker-25h", 25 * time.Hour, true, 1586, 0},
		{"github-25h", 25 * time.Hour, false, 789, 1505},
	} {
		t.Run(row.name, func(t *testing.T) {
			withBrokerProbeStand(t, func(t *testing.T, stand *brokerProbeStand, boot bootConfig, app *auth.AppConfig) {
				if row.grantDown {
					stand.grantStatus = func(int) int { return http.StatusServiceUnavailable }
				} else {
					stand.readStatus = func(_, _ string) int { return http.StatusBadGateway }
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				type result struct {
					writer mergeBotWriter
					err    error
				}
				opened := make(chan result, 1)
				broker := brokerOf(t, boot)
				go func() {
					writer, err := openMergeBotWriter(ctx, clock.Real(), boot, app, []string{brokerBotRepo}, broker, slog.New(slog.DiscardHandler))
					opened <- result{writer, err}
				}()
				var bot *mergebot.Bot
				writes := 0
				for elapsed := time.Minute; elapsed < row.window; elapsed += 2 * time.Minute {
					time.Sleep(time.Minute)
					synctest.Wait()
					if opened != nil {
						select {
						case r := <-opened:
							if r.err != nil {
								t.Fatalf("the writer ended before the outage window: %v", r.err)
							}
							if row.grantDown && stand.grantCount() != 10 || !row.grantDown && len(stand.probeCalls()) != 10 {
								t.Errorf("startup sent %d grants and %d GitHub requests, want exactly ten unanswered probes", stand.grantCount(), len(stand.probeCalls()))
							}
							bot = newMergeBot(boot, nil, nil, core.Deps{}, nil, r.writer, nil)
							opened = nil
						default:
						}
					}
					if bot != nil {
						writes++
						if _, err := bot.Tokens.StagingAccess(ctx, brokerBotRepo, false); err == nil {
							t.Error("a write acquired a grant during the outage")
						}
					}
					time.Sleep(time.Minute)
				}
				stop()
				if opened != nil {
					if r := <-opened; !errors.Is(r.err, context.Canceled) {
						t.Errorf("writer at the end of the window = %v, want startup canceled", r.err)
					}
				}
				synctest.Wait()
				t.Logf("broker grants=%d GitHub total=%d write attempts=%d", stand.grantCount(), len(stand.probeCalls()), writes)
				if writes == 0 {
					t.Error("the writer stayed in startup throughout the outage")
				}
				if stand.grantCount() > row.mainGrants || len(stand.probeCalls()) > row.mainGitHub {
					t.Errorf("requests exceeded main: grants %d > %d or GitHub %d > %d", stand.grantCount(), row.mainGrants, len(stand.probeCalls()), row.mainGitHub)
				}
			})
		})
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
		status, answer = http.StatusAccepted, `{"status":"pending","uuid":"request-1"}`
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

func openMergeBotWriter(ctx context.Context, c clock.Clock, boot bootConfig, app *auth.AppConfig, repos []string, broker *brokertokens.Client, log *slog.Logger, options ...githubapp.Option) (mergeBotWriter, error) {
	probes := newMergeBrokerProbes(broker, boot.GitHubAPIBase, c, log)
	writer, err := openMergeBotWriterWith(ctx, probes, boot, app, repos, options...)
	if err == nil {
		probes.startRecovery(ctx)
	}
	return writer, err
}
