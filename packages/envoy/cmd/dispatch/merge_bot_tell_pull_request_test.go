package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherfake/accountsession"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type pullRequestCommentGitHub struct {
	rig      *accountsession.Rig
	mu       sync.Mutex
	calls    []brokerCall
	comments []githubapp.IssueComment
	listed   []map[string]any
}

func (g *pullRequestCommentGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	profile := g.rig.TokenProfile(token)
	repo := "/repos/" + brokerBotRepo
	w.Header().Set("Content-Type", "application/json")
	switch {
	case profile == "":
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	case r.Method == http.MethodGet && r.URL.Path == repo:
		_, _ = fmt.Fprintf(w, `{"full_name":%q}`, brokerBotRepo)
		return
	case r.URL.Path != repo+"/issues/2/comments" || r.Method != http.MethodGet && r.Method != http.MethodPost:
		http.NotFound(w, r)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, brokerCall{what: r.Method + " " + r.URL.Path, profile: profile})
	if r.Method == http.MethodGet {
		if g.listed != nil {
			_ = json.NewEncoder(w).Encode(g.listed)
			return
		}
		answer := g.comments
		if answer == nil {
			answer = []githubapp.IssueComment{}
		}
		_ = json.NewEncoder(w).Encode(answer)
		return
	}
	var post struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&post); err != nil {
		http.Error(w, `{"message":"Problems parsing JSON"}`, http.StatusBadRequest)
		return
	}
	id := int64(900 + len(g.comments))
	comment := githubapp.IssueComment{ID: id, Body: post.Body, CreatedAt: time.Now().UTC(), HTMLURL: fmt.Sprintf("https://github.com/%s/pull/2#issuecomment-%d", brokerBotRepo, id)}
	g.comments = append(g.comments, comment)
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(comment)
}

func (g *pullRequestCommentGitHub) seen() ([]brokerCall, []githubapp.IssueComment) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]brokerCall(nil), g.calls...), append([]githubapp.IssueComment(nil), g.comments...)
}

type pullRequestTellRig struct {
	github   *pullRequestCommentGitHub
	bot      *mergebot.Bot
	left     mergebot.StagingLeft
	recorded func() string
}

func newPullRequestTellRig(t *testing.T) pullRequestTellRig {
	t.Helper()
	rig := accountsession.NewRig(t, accountsession.WriterAccount)
	github := &pullRequestCommentGitHub{rig: rig}
	rig.Upstream(brokerGitHubHost, github)
	boot := brokerBoot(rig, mergebot.ModeStage)
	writer, err := openMergeBotWriter(t.Context(), clock.Real(), boot, brokerApp(t), []string{brokerBotRepo}, brokerOf(t, boot), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open the merge bot's writer in stage mode: %v", err)
	}

	database := storetest.Open(t)
	ctx := t.Context()
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("b", 40)
	group := mergebot.Group{Repo: brokerBotRepo, ID: uuid.Must(uuid.NewV7()), BaseSHA: "base", Mode: mergebot.ModeStage, Size: 4, PassAt: now,
		Judgement: storetest.Judgement(t, database.Pool, now), Members: []mergebot.Member{{Number: 2, Head: head}}}
	records := mergebotstore.New(database.Pool)
	if ok, err := records.RecordGroup(ctx, group); err != nil || !ok {
		t.Fatalf("record the group: %t %v", ok, err)
	}
	staging := mergebot.Staging{Repo: group.Repo, ID: uuid.Must(uuid.NewV7()), Group: group.ID, BaseSHA: group.BaseSHA, Members: group.Members}
	if ok, err := records.StartStaging(ctx, staging, nil); err != nil || !ok {
		t.Fatalf("start the staging: %t %v", ok, err)
	}
	departure := mergebot.StagingLeft{Repo: group.Repo, Staging: staging.ID, Number: 2, Head: head, Reason: mergebot.LeftOwnFailure, Test: "//pkg:x_test"}
	if ok, err := records.EndStaging(ctx, staging.Repo, staging.ID, 0, 0, mergebot.StagingLeaves, []mergebot.StagingLeft{departure}, nil, mergebot.ModeStage); err != nil || !ok {
		t.Fatalf("end the staging: %t %v", ok, err)
	}
	pending, err := records.UntoldLeft(ctx, brokerBotRepo, 10)
	if err != nil || len(pending) != 1 || pending[0].IssueKey != "" {
		t.Fatalf("untold departures = %+v, %v; want #2's, with no issue", pending, err)
	}
	recorded := func() string {
		t.Helper()
		var comment string
		if err := database.Pool.QueryRow(ctx, `select coalesce(comment_id,'') from merge_bot_tells where repo=$1 and number=2 and staging=$2`, brokerBotRepo, staging.ID).Scan(&comment); err != nil {
			t.Fatal(err)
		}
		return comment
	}
	bot := newMergeBot(boot, database.Pool, nil, core.Deps{Store: database}, nil, writer, nil)
	return pullRequestTellRig{github: github, bot: bot, left: pending[0], recorded: recorded}
}

func TestMergeBotTellsAPullRequestWithNoIssueThroughItsLandProfile(t *testing.T) {
	// Not parallel: accountsession.NewRig points the metadata host at its stand with t.Setenv.
	r := newPullRequestTellRig(t)
	if told, err := r.bot.Teller.Tell(t.Context(), r.left); !told || err != nil {
		t.Fatalf("the bot's tell of #2 = %t %v; want it told", told, err)
	}
	calls, comments := r.github.seen()
	path := "/repos/" + brokerBotRepo + "/issues/2/comments"
	want := []brokerCall{{what: "GET " + path, profile: brokertokens.GITHUB_MERGE_BOT_LAND}, {what: "POST " + path, profile: brokertokens.GITHUB_MERGE_BOT_LAND}}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("the tell reached GitHub as %+v; want %+v", calls, want)
	}
	marker := fmt.Sprintf("<!-- merge-bot-tell %s #2 %s -->", r.left.Staging, r.left.Head)
	if len(comments) != 1 || !strings.HasSuffix(comments[0].Body, "\n"+marker) ||
		!strings.Contains(comments[0].Body, "Reason: the failed test reads a file that this pull request changes.") {
		t.Fatalf("comments on #2 = %+v; want one that explains the departure and ends with %q", comments, marker)
	}
	if recorded := r.recorded(); recorded != comments[0].HTMLURL {
		t.Fatalf("the tell of #2 recorded %q; want the pull request comment %q", recorded, comments[0].HTMLURL)
	}
}

// Anyone who can read a public repository can comment on its pull requests, so a comment that
// holds the tell's marker is the tell's only where the bot user of the merge bot's App wrote it:
// the tell posts its own comment beside a comment of anyone else, and takes its own earlier
// comment without posting again.
func TestMergeBotTellTakesOnlyItsOwnCommentOnThePullRequest(t *testing.T) {
	// Not parallel: accountsession.NewRig points the metadata host at its stand with t.Setenv.
	for _, tc := range []struct {
		name  string
		user  string
		app   int64
		posts bool
	}{
		{"a comment of another user", "mallory", 0, true},
		{"a comment of another App's bot user", "other-app[bot]", 99, true},
		{"a comment of another App made as the bot's user name", brokertokens.WriterAppSlug + "[bot]", 99, true},
		{"the bot's earlier comment", brokertokens.WriterAppSlug + "[bot]", 0, false},
		{"the bot's earlier comment that names its App", brokertokens.WriterAppSlug + "[bot]", brokertokens.WriterAppID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPullRequestTellRig(t)
			marker := fmt.Sprintf("<!-- merge-bot-tell %s #2 %s -->", r.left.Staging, r.left.Head)
			planted := fmt.Sprintf("https://github.com/%s/pull/2#issuecomment-800", brokerBotRepo)
			comment := map[string]any{"id": 800, "body": "an earlier comment\n\n" + marker, "created_at": time.Now().UTC().Format(time.RFC3339),
				"html_url": planted, "user": map[string]any{"login": tc.user}}
			if tc.app != 0 {
				comment["performed_via_github_app"] = map[string]any{"id": tc.app}
			}
			r.github.listed = []map[string]any{comment}
			if told, err := r.bot.Teller.Tell(t.Context(), r.left); !told || err != nil {
				t.Fatalf("the bot's tell of #2 = %t %v; want it told", told, err)
			}
			calls, comments := r.github.seen()
			path := "/repos/" + brokerBotRepo + "/issues/2/comments"
			want, wantRecorded := []brokerCall{{what: "GET " + path, profile: brokertokens.GITHUB_MERGE_BOT_LAND}}, planted
			if tc.posts {
				want = append(want, brokerCall{what: "POST " + path, profile: brokertokens.GITHUB_MERGE_BOT_LAND})
				if len(comments) != 1 {
					t.Fatalf("comments the tell posted on #2 = %+v; want one", comments)
				}
				wantRecorded = comments[0].HTMLURL
			}
			if fmt.Sprint(calls) != fmt.Sprint(want) {
				t.Fatalf("the tell beside %s reached GitHub as %+v; want %+v", tc.name, calls, want)
			}
			if recorded := r.recorded(); recorded != wantRecorded {
				t.Fatalf("the tell beside %s recorded %q; want %q", tc.name, recorded, wantRecorded)
			}
		})
	}
}
