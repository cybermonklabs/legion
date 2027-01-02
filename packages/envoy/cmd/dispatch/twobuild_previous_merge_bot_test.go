//go:build twobuild && testhooks

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// previousMergeBotGroup is the merge group commit of #7's entry in acme/window's merge queue.
const previousMergeBotGroup = "dddddddddddddddddddddddddddddddddddddddd"

// TestThePreviousReleasesMergeBotRecordsAHeadThatLeftTheQueueOnThisSchema: the release before runs
// its merge bot in print mode over this tree's schema, as it does beside this build while a release
// rolls out and alone after a roll back. Its merge window's read of the merge queue records #7 of
// acme/window in the queue at its head (merge_bot_queue_reads). #7 then merges and leaves the queue,
// and GitHub sends the signed pull_request delivery that says so (action dequeued) to the listener,
// which publishes it where the release's delivery intake reads it. The window reads the queue again
// and records it empty, and an outcome step of the bot reads those queue reads and records that #7
// landed in its group (merge_bot_outcomes). The release logs no store error of its bot, and no store
// error that names a table of the bot, on the way.
//
// The bot takes its outcome step at most once each 7 minutes, by a claim in merge_bot_marks. The test
// moves that claim back an hour while it waits, so the bot's next step, a second later under
// DISPATCH_TEST_MERGE_BOT_FAST, takes a claim.
//
// Fails where a migration of this tree changes a table that the release before's bot reads or writes
// in print mode (its queue reads, its outcomes and its claims in merge_bot_marks) so that the bot
// cannot use it, as a drop of a column would, such as 20261224115352's drop of
// merge_bot_stagings.first_failure in stage mode's table: the release logs the store's refusal at a
// line of its bot, or leaves the queue read or the outcome unwritten.
func TestThePreviousReleasesMergeBotRecordsAHeadThatLeftTheQueueOnThisSchema(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	b := &twoBuilds{dispatchPair: newPair(t), build: build}
	ctx := t.Context()
	pool := b.database.Pool
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo)
		values ('ACME', 'Acme', 'alice', 'acme/window');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACME-1', 'ACME', 1, 'Window test', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the issue for pull request attribution: %v", err)
	}
	github := &previousBotGitHub{rulesetWakeGitHub: &rulesetWakeGitHub{pulls: &windowOffGitHub{t: t}, required: []string{"build"}}}
	github.queued.Store(true)
	github.answerPull(false)
	env := releaseBeforeWindowEnv(t, github.serve, "Iv1.previous-merge-bot")
	maps.Copy(env, map[string]string{
		"DISPATCH_MERGE_BOT_MODES":       windowOffRepo + "=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES": windowOffRepo + "=4",
		"DISPATCH_TEST_MERGE_BOT_FAST":   "1",
	})
	previous := b.startPrevious(t, env)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("GitHub requests the fixture did not answer: %v", github.unanswered())
			t.Logf("the release before's output:\n%s", previous.Output.String())
		}
	})
	t.Logf("the release before is %s", shortCommit(build.commit))
	storeErrors := &botStoreErrors{process: previous}

	named, err := json.Marshal([]map[string]any{{"group_sha": previousMergeBotGroup, "entries": []map[string]any{{"number": 7, "head": windowOffHead}}}})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the release before's read of the merge queue that holds #7", func() (string, bool) {
		storeErrors.require(t)
		var reads int
		err := pool.QueryRow(ctx, `select count(*) from merge_bot_queue_reads where repo = $1 and groups @> $2::jsonb`, windowOffRepo, named).Scan(&reads)
		return fmt.Sprintf("%d reads that hold #7, %v", reads, err), err == nil && reads > 0
	})

	// The listener takes GitHub's signed deliveries and publishes them where the release's delivery
	// intake reads them, as in production.
	envoybustest.ProvisionURL(t, b.nats, 1)
	listener := startRulesListener(t, b.nats)
	previous.awaitLoggedLine(t, logLine("dispatch delivery: took the intake's hold", "name", consumernames.DispatchDeliveryDurable))

	// #7 merges: GitHub answers it merged at its head, its merge queue is empty, and GitHub delivers
	// that #7 left the queue, which has the window read the queue again.
	github.answerPull(true)
	github.queued.Store(false)
	listener.postGitHubWebhook(t, "pull_request", previousBotDequeued())
	testwait.Until(t, "the release before's read of the empty merge queue after its last read that held #7", func() (string, bool) {
		storeErrors.require(t)
		var reads int
		err := pool.QueryRow(ctx, `select count(*) from merge_bot_queue_reads
			where repo = $1 and groups = '[]'::jsonb
				and read_at > (select max(read_at) from merge_bot_queue_reads where repo = $1 and groups @> $2::jsonb)`,
			windowOffRepo, named).Scan(&reads)
		return fmt.Sprintf("%d empty reads after the last that held #7, %v", reads, err), err == nil && reads > 0
	})

	type outcome struct{ kind, group string }
	got := testwait.Until(t, "the release before's bot to record how #7 left the queue", func() (outcome, bool) {
		storeErrors.require(t)
		if _, err := pool.Exec(ctx, `update merge_bot_marks set claimed_at = claimed_at - interval '1 hour'
			where repo = $1 and kind = 'outcome' and claimed_at > now() - interval '1 hour'`, windowOffRepo); err != nil {
			t.Fatalf("move the bot's outcome claim back an hour: %v", err)
		}
		var o outcome
		err := pool.QueryRow(ctx, `select kind, coalesce(group_sha, '') from merge_bot_outcomes where repo = $1 and number = 7 and head = $2`,
			windowOffRepo, windowOffHead).Scan(&o.kind, &o.group)
		return o, err == nil
	})
	if want := (outcome{"landed", previousMergeBotGroup}); got != want {
		t.Errorf("the release before's bot recorded #7 at %s as %+v; want %+v", windowOffHead, got, want)
	}
	// The bot logs the outcome after it commits it: once the line is in the log, so is each line
	// before it.
	previous.awaitLoggedLine(t, logLine("dispatch: merge bot: recorded how a head ended", "number", "7", "head", windowOffHead, "kind", got.kind))
	storeErrors.require(t)
}

// previousBotGitHub answers GitHub's reads of acme/window as rulesetWakeGitHub does, but its merge
// queue holds #7 at windowOffHead in the group previousMergeBotGroup while queued is set.
type previousBotGitHub struct {
	*rulesetWakeGitHub
	queued atomic.Bool
}

// answerPull answers GitHub's read of #7: open at windowOffHead, or merged there.
func (g *previousBotGitHub) answerPull(merged bool) {
	repo := map[string]any{"full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
	pull := map[string]any{
		"number": 7, "state": "open", "title": "ACME-1: Window test", "user": map[string]any{"login": "octocat"},
		"body": "Dispatch: ACME-1",
		"head": map[string]any{"sha": windowOffHead, "ref": "feature", "repo": repo},
		"base": map[string]any{"ref": "main", "sha": windowOffBase, "repo": repo},
	}
	if merged {
		pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, previousMergeBotGroup
		pull["merged_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	g.pulls.answerPull(7, pull)
}

// previousBotDequeued is the body of GitHub's pull_request delivery that #7 left acme/window's merge
// queue because the queue merged it: action dequeued, reason MERGE, and #7 merged at windowOffHead.
func previousBotDequeued() map[string]any {
	repository := map[string]any{"id": 1, "name": windowOffName, "full_name": windowOffRepo, "owner": map[string]any{"login": windowOffOwner}}
	queue := map[string]any{"login": "github-merge-queue[bot]"}
	now := time.Now().UTC().Format(time.RFC3339)
	return map[string]any{
		"action": "dequeued", "number": 7, "reason": "MERGE", "repository": repository, "sender": queue,
		"installation": map[string]any{"id": 1},
		"pull_request": map[string]any{
			"id": 7007, "number": 7, "state": "closed", "draft": false, "title": "ACME-1: Window test", "body": "Dispatch: ACME-1",
			"user": map[string]any{"login": "octocat"}, "html_url": "https://github.com/" + windowOffRepo + "/pull/7",
			"merged": true, "merge_commit_sha": previousMergeBotGroup, "merged_at": now, "merged_by": queue, "updated_at": now,
			"head": map[string]any{"sha": windowOffHead, "ref": "feature", "repo": repository},
			"base": map[string]any{"sha": windowOffBase, "ref": "main", "repo": repository},
		},
	}
}

func (g *previousBotGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read the request", http.StatusBadRequest)
			return
		}
		var query struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if json.Unmarshal(body, &query) == nil && query.Variables["owner"] == windowOffOwner && query.Variables["name"] == windowOffName &&
			!strings.Contains(query.Query, "pullRequests(states:OPEN") && strings.Contains(query.Query, "mergeQueue") {
			_, _ = fmt.Fprint(w, `{"data":{`+g.queue()+`,"rateLimit":{"cost":1}}}`)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	g.rulesetWakeGitHub.serve(w, r)
}

// queue is the repository of GitHub's answer to a read of the merge queue.
func (g *previousBotGitHub) queue() string {
	nodes := ""
	if g.queued.Load() {
		nodes = `{"headCommit":{"oid":"` + previousMergeBotGroup + `"},"position":1,"state":"` + windowOffQueueState +
			`","pullRequest":{"number":7,"headRefOid":"` + windowOffHead + `"}}`
	}
	return `"repository":{"nameWithOwner":"` + windowOffRepo + `","isPrivate":false,"defaultBranchRef":{"name":"main","target":{"oid":"` + windowOffBase +
		`"}},"mergeQueue":{"entries":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[` + nodes + `]}}}`
}

// botStoreErrors reads a process's log for the store errors of its merge bot: each line of the bot at
// ERROR, since each error line of a bot in print mode is a failed read or write of its records; each
// warning of the bot's that its claim of a step failed, a write of merge_bot_marks; and each warning
// or error that holds a SQLSTATE and is the bot's or names a merge_bot_ table, such as the window's
// failed write of a queue read. It reads each line once, as the log grows.
type botStoreErrors struct {
	process *dispatchProcess
	read    int
}

func (s *botStoreErrors) require(t *testing.T) {
	t.Helper()
	output := s.process.Output.String()
	end := strings.LastIndexByte(output, '\n') + 1
	if end <= s.read {
		return
	}
	lines := s.process.linesOf(output[s.read:end])
	s.read = end
	var failed []string
	for _, line := range lines {
		if line.Level != "ERROR" && line.Level != "WARNING" {
			continue
		}
		bot := strings.HasPrefix(line.Message, "dispatch: merge bot")
		claim := strings.HasPrefix(line.Message, "dispatch: merge bot: claim")
		state := strings.Contains(strings.ToUpper(line.Raw), "SQLSTATE")
		if (bot && (line.Level == "ERROR" || claim || state)) || (state && strings.Contains(line.Raw, "merge_bot_")) {
			failed = append(failed, line.Raw)
		}
	}
	if len(failed) > 0 {
		t.Fatalf("the release before logged a store error of its merge bot over this tree's schema:\n%s", strings.Join(failed, "\n"))
	}
}
