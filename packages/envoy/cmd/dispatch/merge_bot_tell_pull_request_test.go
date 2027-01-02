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

func TestMergeBotTellsAPullRequestWithNoIssueThroughItsLandProfile(t *testing.T) {
	// Not parallel: accountsession.NewRig points the metadata host at its stand with t.Setenv.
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

	bot := newMergeBot(boot, database.Pool, nil, core.Deps{Store: database}, nil, writer, nil)
	if told, err := bot.Teller.Tell(ctx, pending[0]); !told || err != nil {
		t.Fatalf("the bot's tell of #2 = %t %v; want it told", told, err)
	}
	calls, comments := github.seen()
	path := "/repos/" + brokerBotRepo + "/issues/2/comments"
	want := []brokerCall{{what: "GET " + path, profile: brokertokens.GITHUB_MERGE_BOT_LAND}, {what: "POST " + path, profile: brokertokens.GITHUB_MERGE_BOT_LAND}}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("the tell reached GitHub as %+v; want %+v", calls, want)
	}
	marker := fmt.Sprintf("<!-- merge-bot-tell %s #2 %s -->", staging.ID, head)
	if len(comments) != 1 || !strings.HasSuffix(comments[0].Body, "\n"+marker) ||
		!strings.Contains(comments[0].Body, "Reason: the failed test reads a file that this pull request changes.") {
		t.Fatalf("comments on #2 = %+v; want one that explains the departure and ends with %q", comments, marker)
	}
	var recorded string
	if err := database.Pool.QueryRow(ctx, `select coalesce(comment_id,'') from merge_bot_tells where repo=$1 and number=2 and staging=$2`, brokerBotRepo, staging.ID).Scan(&recorded); err != nil || recorded != comments[0].HTMLURL {
		t.Fatalf("the tell of #2 recorded %q, %v; want the pull request comment %q", recorded, err, comments[0].HTMLURL)
	}
}
