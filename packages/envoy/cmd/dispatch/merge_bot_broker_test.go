package main

import (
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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// brokerBotRepo is the repository the broker's profiles write to.
const brokerBotRepo = "cybermonklabs/legion"

// brokerGitHubHost is the GitHub API host the rig's proxy carries the bot's calls to.
const brokerGitHubHost = "api.github.test"

// brokerBoot is a boot whose merge bot runs brokerBotRepo in mode and takes its profiles from rig.
func brokerBoot(rig *accountsessiontest.Rig, mode string) bootConfig {
	return bootConfig{
		GitHubAPIBase:      "https://" + brokerGitHubHost,
		MergeBotModes:      mergebot.Modes{brokerBotRepo: mode},
		MergeBotGroupSizes: mergebot.GroupSizes{brokerBotRepo: 4},
		MergeBotBroker: brokertokens.Config{
			BrokerURL: rig.BrokerURL, ProxyURL: rig.ProxyURL, CAFile: rig.CAFile, IAMCredentialsURL: rig.IAMURL,
		},
	}
}

func brokerApp(t *testing.T) *auth.AppConfig {
	t.Helper()
	_, pem := githubtest.Key(t)
	return &auth.AppConfig{ClientID: "Iv1.merge-bot-broker", PEM: pem}
}

// brokerGitHub is GitHub behind the rig's proxy as the bot's writes reach it: each call carries
// the token the proxy swapped in for the grant's placeholder, which names the profile it was
// issued for (Rig.TokenProfile).
type brokerGitHub struct {
	rig   *accountsessiontest.Rig
	mu    sync.Mutex
	calls []brokerCall
}

// brokerCall is one call brokerGitHub took: its method and path, and the profile of the token it
// carried.
type brokerCall struct{ what, profile string }

func newBrokerGitHub(rig *accountsessiontest.Rig) *brokerGitHub {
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

// last is the newest call brokerGitHub took.
func (g *brokerGitHub) last() brokerCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) == 0 {
		return brokerCall{}
	}
	return g.calls[len(g.calls)-1]
}

//nolint:paralleltest // The broker rig sets process-wide identity variables.
func TestMergeBotBootProbesCountUnderMergeBot(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
	newBrokerGitHub(rig)
	boot := brokerBoot(rig, mergebot.ModeLand)
	counted := githubrate.NewCounter()
	var callers []string
	counted.SetRecorder(func(call githubrate.Call) { callers = append(callers, call.Caller) })
	if _, err := openMergeBotWriter(t.Context(), boot, brokerApp(t), []string{brokerBotRepo}, slog.New(slog.DiscardHandler), counted); err != nil {
		t.Fatal(err)
	}
	if len(callers) != len(brokertokens.Profiles) {
		t.Fatalf("counted probe callers = %v, want a GitHub call for each of the %d profiles", callers, len(brokertokens.Profiles))
	}
	for _, caller := range callers {
		if caller != "merge_bot" {
			t.Errorf("probe counted under %q, want merge_bot", caller)
		}
	}
}

// The merge bot as main builds it in land mode takes each write's token from the broker: a
// staging push's access is the grant of GITHUB_MERGE_BOT_STAGE, or of its _WORKFLOWS profile for
// a push that changes a workflow file, behind the airlock proxy and its authority; the merge-bot
// check carries GITHUB_DISPATCH_CHECKS's token; a squash merge or a stack merge carries
// GITHUB_MERGE_BOT_LAND's, or its _WORKFLOWS profile's for a unit that changes a workflow file.
// Each grant is a request that names its profile alone, from the one session of the service
// dispatch-writer.
func TestMergeBotTokensComeFromTheBrokerProfiles(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
	github := newBrokerGitHub(rig)
	boot := brokerBoot(rig, mergebot.ModeLand)
	writer, err := openMergeBotWriter(t.Context(), boot, brokerApp(t), []string{brokerBotRepo}, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("open the merge bot's writer: %v", err)
	}
	pool := storetest.Open(t).Pool
	bot := newMergeBot(boot, pool, nil, api.Deps{}, nil, writer)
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
			_, err := bot.Writes.PostCheck(t.Context(), brokerBotRepo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"})
			return err
		}},
		{"merge a unit that changes no workflow", "PUT /repos/" + brokerBotRepo + "/pulls/7/merge", brokertokens.GITHUB_MERGE_BOT_LAND, func() error {
			_, err := bot.Writes.SquashMerge(t.Context(), brokerBotRepo, 7, head, false)
			return err
		}},
		{"merge a unit that changes a workflow", "PUT /repos/" + brokerBotRepo + "/pulls/7/merge", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func() error {
			_, err := bot.Writes.SquashMerge(t.Context(), brokerBotRepo, 7, head, true)
			return err
		}},
		{"merge a stack that changes no workflow", "PUT /repos/" + brokerBotRepo + "/pulls/8/merge-async", brokertokens.GITHUB_MERGE_BOT_LAND, func() error {
			_, err := bot.Writes.MergeStack(t.Context(), brokerBotRepo, 8, head, false)
			return err
		}},
		{"merge a stack that changes a workflow", "PUT /repos/" + brokerBotRepo + "/pulls/8/merge-async", brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, func() error {
			_, err := bot.Writes.MergeStack(t.Context(), brokerBotRepo, 8, head, true)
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
		if len(request.Profiles) != 1 || request.Service != accountsessiontest.WriterService || request.Enrollment != requests[0].Enrollment {
			t.Fatalf("request %+v; want one profile from the one session of %s", request, accountsessiontest.WriterService)
		}
		asked[request.Profiles[0]] = true
	}
	for _, profile := range mergeBotLandProfiles {
		if !asked[profile] {
			t.Fatalf("the broker took no request of %s: %+v", profile, requests)
		}
	}
}

// ownAppGitHub is GitHub as Dispatch's own App reaches it: it answers each repository's
// installation and each read, mints the installation's tokens and takes the merge bot's writes,
// keeping each mint and each write.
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

// counts is how many mints and writes g took.
func (g *ownAppGitHub) counts() (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.mints), len(g.writes)
}

// A bot built with no broker writes nothing and refuses every access, though it holds a working
// client of Dispatch's own App: no staging access, check post, squash merge, stack merge or read
// of a stack merge goes out, and no token of that App is minted for one. The controls: the same
// App client mints a token and takes each write when a caller asks it to, so a fallback to it
// would be seen.
func TestMergeBotWithNoBrokerWritesNothingAsDispatchsApp(t *testing.T) {
	github := &ownAppGitHub{}
	_, pem := githubtest.Key(t)
	primary, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-bot-no-broker", PEM: pem}, githubtest.Server(t, githubtest.Spec{Handle: github.ServeHTTP}))
	if err != nil {
		t.Fatal(err)
	}
	pool := storetest.Open(t).Pool
	head := fmt.Sprintf("%040d", 7)
	unbrokered := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{brokerBotRepo: mergebot.ModeLand}}, pool, primary, api.Deps{}, nil, mergeBotWriter{})
	for _, workflows := range []bool{false, true} {
		if access, err := unbrokered.Tokens.StagingAccess(t.Context(), brokerBotRepo, workflows); err == nil {
			t.Fatalf("a bot with no broker handed out access %+v", access)
		}
	}
	writes := func(w mergebot.LandWrites) []error {
		_, posted := w.PostCheck(t.Context(), brokerBotRepo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"})
		_, merged := w.SquashMerge(t.Context(), brokerBotRepo, 7, head, false)
		_, stacked := w.MergeStack(t.Context(), brokerBotRepo, 8, head, true)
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

// A repository of the merge window in stage, drain or land mode refuses the start where the
// GitHub App holds no private key, naming the repository and its mode: the merge window, which
// runs the bot, needs the key. Off and print start without it, and every mode starts with it.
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

// A Dispatch process whose merge window runs a repository in drain mode, and which holds no GitHub
// App private key, refuses to start, naming the repository, its mode and the key. The control:
// in print mode the same process starts, the merge window off.
func TestAWritingMergeBotModeRefusesToStartWithoutTheAppKey(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeDrain, mergebot.ModePrint} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			_, natsURL := testnats.Start(t)
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      brokerBotRepo,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_MODES":         brokerBotRepo + "=" + mode,
				"DISPATCH_MERGE_BOT_GROUP_SIZES":   brokerBotRepo + "=4",
			}})
			if mode == mergebot.ModePrint {
				process.waitHealthy(t)
				if !process.logged(`msg="dispatch: merge window off`) {
					t.Fatalf("the print-mode process did not log the merge window off:\n%s", process.Output.String())
				}
				return
			}
			process.WaitExit(t, "its boot in drain mode with no App key")
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 || !process.logged(`msg="dispatch: start the merge bot"`, brokerBotRepo+" in drain mode", "private key") {
				t.Fatalf("the drain-mode process with no App key exited %d; want 1, naming the repository, its mode and the key:\n%s", code, process.Output.String())
			}
		})
	}
}

// A step-on process registers in the registry of live server processes before it starts its
// GitHub loops, so a refusal there, as of a writing merge bot mode with no App key, must take the
// process's row out before it exits: a row left behind would count as a live server of its build
// until its heartbeat ages out.
func TestAStepOnServerThatRefusesItsMergeBotLeavesNoRegistryRow(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	env["DISPATCH_MERGE_WINDOW_REPOS"] = brokerBotRepo
	env["DISPATCH_MERGE_WINDOW_WORKER_URL"] = "http://merge-window.example:8780"
	env["DISPATCH_MERGE_BOT_MODES"] = brokerBotRepo + "=" + mergebot.ModeDrain
	env["DISPATCH_MERGE_BOT_GROUP_SIZES"] = brokerBotRepo + "=4"
	process := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, WebDist: env["DISPATCH_WEB_DIST"], Env: env})
	process.WaitExit(t, "its step-on boot in drain mode with no App key")
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 || !process.logged(`msg="dispatch: start the merge bot"`, "private key") {
		t.Fatalf("the step-on process with no App key exited %d; want 1, refusing the merge bot:\n%s", code, process.Output.String())
	}
	if !process.logged(registeredLine) {
		t.Fatalf("the step-on process refused its merge bot before it registered, so this test proves nothing:\n%s", process.Output.String())
	}
	if got := migrateRead[int](t, db, `select count(*) from server_processes`); got != 0 {
		t.Errorf("server processes = %d after the refused boot, want none", got)
	}
}

// Each writing repository is probed on its own, and a profile's failure counts against the
// repository it failed on: a land repository starts though GITHUB_MERGE_BOT_LAND, which it needs,
// fails on a stage repository, which does not, and each profile's line names the repository it
// is of. The control: the same failure on the land repository refuses the start, naming it.
func TestMergeBotProbesEachRepositoryOnItsOwn(t *testing.T) {
	const stageRepo, landRepo = "cybermonklabs/stage-only", brokerBotRepo
	for _, deniedOn := range []string{stageRepo, landRepo} {
		t.Run("denied on "+deniedOn, func(t *testing.T) {
			rig := accountsessiontest.NewRig(t, brokertokens.Account)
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
			_, err := openMergeBotWriter(t.Context(), boot, brokerApp(t), []string{stageRepo, landRepo}, slog.New(slog.NewJSONHandler(&logged, nil)), nil)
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

// echoingProxy is an airlock proxy that repeats the credentials each write carries, the grant's
// placeholder and the proxy's password and Basic credential, in its answer as mode says: in the
// body and the status line of a refusal or of a server error, or in a status line the client
// cannot read. It answers a startup probe's repository read. seen is every credential it
// repeated.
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

// No error of a land write carries a credential of its grant, where the airlock proxy repeats the
// placeholder, the proxy password and the Basic credential in a refusal, in a server error or in
// a status line the client cannot read: the check post, the squash merge, the stack merge and the
// read of a stack merge alike. A refusal of a merge is still a refusal, and a server error is not.
// The control: each error says a credential was taken out of it, so the proxy's echo reached it.
func TestMergeBotWriteErrorsCarryNoGrantCredential(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
	proxy := &echoingProxy{seen: map[string]bool{}}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	boot := brokerBoot(rig, mergebot.ModeLand)
	boot.GitHubAPIBase = "http://" + brokerGitHubHost
	boot.MergeBotBroker.ProxyURL = server.URL
	writer, err := openMergeBotWriter(t.Context(), boot, brokerApp(t), []string{brokerBotRepo}, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("open the merge bot's writer: %v", err)
	}
	bot := newMergeBot(boot, storetest.Open(t).Pool, nil, api.Deps{}, nil, writer)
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
				_, err := bot.Writes.PostCheck(t.Context(), brokerBotRepo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"})
				return err
			}},
			{"squash merge", true, func() error {
				_, err := bot.Writes.SquashMerge(t.Context(), brokerBotRepo, 7, head, false)
				return err
			}},
			{"stack merge", true, func() error {
				_, err := bot.Writes.MergeStack(t.Context(), brokerBotRepo, 8, head, true)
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
			// The rig releases a grant whose proxy password is its placeholder, so two differ.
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

// While a repository's mode is stage, land or drain, the boot asks the broker once for each of
// its profiles and reads the repository through each, logs `merge bot profile served` or `merge
// bot profile refused` naming each, and refuses to start when a profile the mode needs failed,
// naming it: stage needs the two staging push profiles, land and drain the staging, land and
// check profiles. A profile the mode does not need may fail: the boot logs it and starts. A
// writing mode with no broker refuses to start too, and off and print ask the broker nothing.
func TestMergeBotRefusesAModeWhoseProfilesAreMissing(t *testing.T) {
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand, mergebot.ModeDrain} {
		needed := []string{brokertokens.GITHUB_MERGE_BOT_STAGE, brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS,
			brokertokens.GITHUB_MERGE_BOT_LAND, brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, brokertokens.GITHUB_DISPATCH_CHECKS}
		if mode == mergebot.ModeStage {
			needed = needed[:2]
		}
		for _, refused := range brokertokens.Profiles {
			t.Run(mode+"/"+refused, func(t *testing.T) {
				rig := accountsessiontest.NewRig(t, brokertokens.Account)
				rig.GitHub(brokerGitHubHost)
				rig.Refuse(refused, "requester-not-listed")
				var logged logtest.Buffer
				_, err := openMergeBotWriter(t.Context(), brokerBoot(rig, mode), brokerApp(t), []string{brokerBotRepo}, slog.New(slog.NewJSONHandler(&logged, nil)), nil)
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
		if _, err := openMergeBotWriter(t.Context(), boot, brokerApp(t), []string{brokerBotRepo}, slog.New(slog.DiscardHandler), nil); err == nil || !strings.Contains(err.Error(), "DISPATCH_BROKER_URL") {
			t.Fatalf("stage mode with no broker answered %v; want a refusal naming DISPATCH_BROKER_URL", err)
		}
	})
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint} {
		t.Run(mode+" asks nothing", func(t *testing.T) {
			rig := accountsessiontest.NewRig(t, brokertokens.Account)
			writer, err := openMergeBotWriter(t.Context(), brokerBoot(rig, mode), brokerApp(t), []string{brokerBotRepo}, slog.New(slog.DiscardHandler), nil)
			if err != nil || writer != (mergeBotWriter{}) || rig.Trades() != 0 {
				t.Fatalf("%s mode opened %+v, %v after %d trades; want no writer and no trade", mode, writer, err, rig.Trades())
			}
		})
	}
}

// The land writes go through the broker's transport, and GitHub's API is https, so a stack's
// merge-async call opens its tunnel with a CONNECT to the airlock proxy. Once the grant has ended
// the proxy answers that CONNECT 407 GRANT_NOT_LIVE and opens no tunnel, so no request of the call
// reaches GitHub. The transport reports this as *mergebot.MergeNotSent. The control is a proxy
// port that refuses the connection, read through the same writer.
func TestMergeBotStackCallRefusedAtTheConnectIsNeverSent(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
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
				BrokerURL: rig.BrokerURL, ProxyURL: tc.proxy, CAFile: rig.CAFile, IAMCredentialsURL: rig.IAMURL, Log: slog.New(slog.DiscardHandler),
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
			_, err = writes.MergeStack(t.Context(), brokerBotRepo, 8, fmt.Sprintf("%040d", 8), false)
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
