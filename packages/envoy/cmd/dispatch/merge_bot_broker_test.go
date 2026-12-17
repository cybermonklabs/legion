package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// brokerBotRepo is the repository the broker's profiles write to.
const brokerBotRepo = "cybermonklabs/legion"

// brokerGitHubHost is the GitHub API host the rig's proxy carries the bot's calls to.
const brokerGitHubHost = "api.github.test"

// mergeBotStageProfiles and mergeBotEveryProfile are the profiles stage mode's writes take, and
// land's and drain's, in the order the boot asks for them.
var (
	mergeBotStageProfiles = []string{brokertokens.GITHUB_MERGE_BOT_STAGE, brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS}
	mergeBotEveryProfile  = []string{brokertokens.GITHUB_MERGE_BOT_STAGE, brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS,
		brokertokens.GITHUB_MERGE_BOT_QUEUE, brokertokens.GITHUB_MERGE_BOT_QUEUE_WORKFLOWS, brokertokens.GITHUB_DISPATCH_CHECKS}
)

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

// brokerCall is one call brokerGitHub took: its method, its path or GraphQL mutation, and the
// profile of the token it carried, "" for a token the broker did not issue.
type brokerCall struct{ what, profile string }

func newBrokerGitHub(rig *accountsessiontest.Rig) *brokerGitHub {
	g := &brokerGitHub{rig: rig}
	rig.Upstream(brokerGitHubHost, g)
	return g
}

func (g *brokerGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	profile := g.rig.TokenProfile(token)
	what := r.Method + " " + r.URL.Path
	answer := map[string]any{"full_name": brokerBotRepo}
	status := http.StatusOK
	switch {
	case profile == "":
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	case r.Method == http.MethodPost && r.URL.Path == "/repos/"+brokerBotRepo+"/check-runs":
		answer, status = map[string]any{"id": 501}, http.StatusCreated
	case r.Method == http.MethodPatch && r.URL.Path == "/repos/"+brokerBotRepo+"/check-runs/501":
		answer = map[string]any{"id": 501}
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		var request struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &request)
		operation := "enqueuePullRequest"
		if strings.Contains(request.Query, "dequeuePullRequest") {
			operation = "dequeuePullRequest"
		}
		what = "graphql " + operation
		answer = map[string]any{"data": map[string]any{operation: map[string]any{"clientMutationId": request.Variables["intent"],
			"mergeQueueEntry": map[string]any{"id": "MQE_7", "enqueuedAt": "2026-12-17T18:00:01Z", "position": 1,
				"pullRequest": map[string]any{"id": "PR_7", "number": 7, "headRefOid": fmt.Sprintf("%040d", 7)}}}}}
	case r.Method != http.MethodGet || r.URL.Path != "/repos/"+brokerBotRepo:
		http.NotFound(w, r)
		return
	}
	g.mu.Lock()
	g.calls = append(g.calls, brokerCall{what: what, profile: profile})
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

// last is the newest call brokerGitHub took, as a copy.
func (g *brokerGitHub) last() brokerCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) == 0 {
		return brokerCall{}
	}
	return g.calls[len(g.calls)-1]
}

// The merge bot as main builds it in land mode takes each write's token from the broker: a
// staging push's access is the grant of GITHUB_MERGE_BOT_STAGE, or of its _WORKFLOWS profile for
// a push that changes a workflow file, behind the airlock proxy and its authority; the merge-bot
// check's post and completion carry GITHUB_DISPATCH_CHECKS's token; a queue entry carries
// GITHUB_MERGE_BOT_QUEUE's, or its _WORKFLOWS profile's for an entry that changes a workflow
// file, and a removal the plain one's. Each grant is a request that names its profile alone, from
// the one session of the service dispatch-writer. The control: a bot built with no broker writes
// nothing and refuses every access.
func TestMergeBotTokensComeFromTheBrokerProfiles(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
	github := newBrokerGitHub(rig)
	boot := brokerBoot(rig, mergebot.ModeLand)
	writer, err := openMergeBotWriter(t.Context(), boot, brokerApp(t), []string{brokerBotRepo}, slog.New(slog.DiscardHandler))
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
			_, err := bot.Writes.PostCheck(t.Context(), brokerBotRepo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "in_progress"})
			return err
		}},
		{"complete the merge-bot check", "PATCH /repos/" + brokerBotRepo + "/check-runs/501", brokertokens.GITHUB_DISPATCH_CHECKS, func() error {
			return bot.Writes.CompleteCheck(t.Context(), brokerBotRepo, 501, "success", "tested", "tested")
		}},
		{"enter an entry that changes no workflow", "graphql enqueuePullRequest", brokertokens.GITHUB_MERGE_BOT_QUEUE, func() error {
			_, err := bot.Writes.(mergebot.QueueWrites).Enqueue(t.Context(), brokerBotRepo, "PR_7", head, "intent-1", false)
			return err
		}},
		{"enter an entry that changes a workflow", "graphql enqueuePullRequest", brokertokens.GITHUB_MERGE_BOT_QUEUE_WORKFLOWS, func() error {
			_, err := bot.Writes.(mergebot.QueueWrites).Enqueue(t.Context(), brokerBotRepo, "PR_7", head, "intent-2", true)
			return err
		}},
		{"remove an entry", "graphql dequeuePullRequest", brokertokens.GITHUB_MERGE_BOT_QUEUE, func() error {
			_, err := bot.Writes.(mergebot.QueueWrites).Dequeue(t.Context(), brokerBotRepo, "PR_7", head, "intent-3")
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
	for _, profile := range mergeBotEveryProfile {
		if !asked[profile] {
			t.Fatalf("the broker took no request of %s: %+v", profile, requests)
		}
	}

	unbrokered := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{brokerBotRepo: mergebot.ModePrint}}, pool, nil, api.Deps{}, nil, mergeBotWriter{})
	if access, err := unbrokered.Tokens.StagingAccess(t.Context(), brokerBotRepo, false); err == nil {
		t.Fatalf("a bot with no broker handed out access %+v", access)
	}
	if _, err := unbrokered.Writes.(mergebot.QueueWrites).Enqueue(t.Context(), brokerBotRepo, "PR_7", head, "intent-4", false); err == nil {
		t.Fatal("a bot with no broker entered an entry")
	}
}

// While a repository's mode is stage, land or drain, the boot asks the broker once for each of
// the five profiles and reads the repository through each, logs `merge bot profile served` or
// `merge bot profile refused` naming each, and refuses to start when a profile the mode needs
// failed, naming it: stage needs the two staging push profiles, land and drain all five. A profile
// the mode does not need may fail: the boot logs it and starts. A writing mode with no broker
// refuses to start too, and off and print ask the broker nothing.
func TestMergeBotRefusesAModeWhoseProfilesAreMissing(t *testing.T) {
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand, mergebot.ModeDrain} {
		needed := mergeBotEveryProfile
		if mode == mergebot.ModeStage {
			needed = mergeBotStageProfiles
		}
		for _, refused := range mergeBotEveryProfile {
			t.Run(mode+"/"+refused, func(t *testing.T) {
				rig := accountsessiontest.NewRig(t, brokertokens.Account)
				rig.GitHub(brokerGitHubHost)
				rig.Refuse(refused, "requester-not-listed")
				var logged logtest.Buffer
				_, err := openMergeBotWriter(t.Context(), brokerBoot(rig, mode), brokerApp(t), []string{brokerBotRepo}, slog.New(slog.NewJSONHandler(&logged, nil)))
				if slices.Contains(needed, refused) {
					if err == nil || !strings.Contains(err.Error(), refused) || !strings.Contains(err.Error(), mode) {
						t.Fatalf("the boot with %s refused answered %v; want a refusal naming %s and %s mode", refused, err, refused, mode)
					}
				} else if err != nil {
					t.Fatalf("the boot with %s refused, which %s mode does not need, answered %v; want it to start", refused, mode, err)
				}
				lines := logtest.JSONLines(t, logged.String())
				for _, profile := range mergeBotEveryProfile {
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
		if _, err := openMergeBotWriter(t.Context(), boot, brokerApp(t), []string{brokerBotRepo}, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "DISPATCH_BROKER_URL") {
			t.Fatalf("stage mode with no broker answered %v; want a refusal naming DISPATCH_BROKER_URL", err)
		}
	})
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint} {
		t.Run(mode+" asks nothing", func(t *testing.T) {
			rig := accountsessiontest.NewRig(t, brokertokens.Account)
			writer, err := openMergeBotWriter(t.Context(), brokerBoot(rig, mode), brokerApp(t), []string{brokerBotRepo}, slog.New(slog.DiscardHandler))
			if err != nil || writer != (mergeBotWriter{}) || rig.Trades() != 0 {
				t.Fatalf("%s mode opened %+v, %v after %d trades; want no writer and no trade", mode, writer, err, rig.Trades())
			}
		})
	}
}
