package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const cutListVerification = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n"

const (
	cutListRepo   = "acme/app"
	cutListNumber = 300
	cutListBase   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// cutListPull is a merged pull request of acme/app with 300 commits whose commit 20 names own in
// its `Dispatch:` trailer and whose commit 280 names bystander. GitHub's list of its commits holds
// the newest 250 alone, so the list names bystander and the whole history names own first.
type cutListPull struct {
	commits []map[string]any
	head    string
}

func newCutListPull(own, bystander string) *cutListPull {
	p := &cutListPull{}
	for i := range cutListNumber {
		p.head = fmt.Sprintf("%040x", 0x300000+i+1)
		message := fmt.Sprintf("step %d", i+1)
		switch i {
		case 19:
			message = "Do the older step\n\nDispatch: " + own
		case 279:
			message = "Do a newer step\n\nDispatch: " + bystander
		}
		p.commits = append(p.commits, map[string]any{"sha": p.head, "commit": map[string]any{
			"message": message, "author": map[string]any{"date": "2026-11-27T12:57:00Z"},
		}})
	}
	return p
}

func (p *cutListPull) json(listForm bool) map[string]any {
	answer := map[string]any{
		"number": cutListNumber, "title": "feat: a long history", "body": "", "html_url": "https://github.com/" + cutListRepo + "/pull/300",
		"user": map[string]any{"login": "octocat"}, "labels": []any{}, "state": "closed", "merged": true,
		"created_at": "2026-11-27T12:57:00Z", "updated_at": "2026-11-28T12:57:00Z", "merged_at": "2026-11-28T12:57:00Z",
		"merge_commit_sha": strings.Repeat("c", 40),
		"head":             map[string]any{"ref": "topic", "sha": p.head, "repo": map[string]any{"full_name": cutListRepo}},
		"base":             map[string]any{"ref": "main", "sha": cutListBase, "repo": map[string]any{"full_name": cutListRepo}},
	}
	if !listForm {
		answer["commits"] = cutListNumber
	}
	return answer
}

func (p *cutListPull) routes(t *testing.T) []gitHubRoute {
	encode := func(w http.ResponseWriter, value any) {
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Errorf("encode the answer: %v", err)
		}
	}
	return []gitHubRoute{
		{"GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("owner")+"/"+r.PathValue("repo") != cutListRepo || r.PathValue("sha") != p.head {
				fmt.Fprint(w, `[]`)
				return
			}
			encode(w, []any{p.json(true)})
		}},
		{"GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
			encode(w, p.json(false))
		}},
		{"GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
			listed := p.commits[cutListNumber-250:]
			if r.URL.Query().Get("per_page") == "1" {
				encode(w, listed[:1])
				return
			}
			page, err := strconv.Atoi(r.URL.Query().Get("page"))
			if err != nil || page < 1 {
				page = 1
			}
			from := min((page-1)*100, len(listed))
			to := min(from+100, len(listed))
			if to < len(listed) {
				githubtest.LinkNextPage(w, r, page+1)
			}
			encode(w, listed[from:to])
		}},
	}
}

type cutListRig struct {
	handler  http.Handler
	database *store.Store
	counter  *githubtest.Counter
	own      model.Issue
	pull     *cutListPull
	document string
}

func newCutListRig(t *testing.T) *cutListRig {
	t.Helper()
	r := &cutListRig{}
	var pull cutListPull
	options, counter := resultsGitHubCountedOptions(t, map[string]bool{cutListRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, pull.routes(t)...)
	r.counter = counter
	r.handler, r.database, _, _ = newRegisteredTestServer(t, options)
	r.own = issueInRepository(t, r.handler, "CUT", cutListRepo, "The issue a long history's oldest commit names")
	response := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CUT", "title": "The issue the list's newest commits name", "spec": "A spec\n"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the bystander issue: status=%d body=%s", response.Code, response.Body.String())
	}
	bystander := decodeBody[model.Issue](t, response)
	pull = *newCutListPull(r.own.Key, bystander.Key)
	r.pull = &pull
	r.document = uploadDocument(t, r.handler, "/api/v1/issues/"+r.own.Key, "verification.md", cutListVerification).Artifact.ID
	return r
}

func (r *cutListRig) storePass(t *testing.T) {
	t.Helper()
	if tag, err := r.database.Pool.Exec(context.Background(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'pass', 0,
			'{"kind":"user","id":"alice"}'::jsonb
		from document_blocks where artifact_id = $3::uuid and block_id = 'k1'`,
		r.own.Key, r.pull.head, r.document); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store k1's pass at the head of #300: %d rows, %v", tag.RowsAffected(), err)
	}
}

func (r *cutListRig) storeIncompleteHead(t *testing.T) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, merged_at,
			merge_commit_sha, attribution_complete, attribution_source)
		values ($1, $2, $3, 'topic', 'main', 'merged', '2026-11-28T12:57:00Z', '2026-11-28T12:57:00Z', $4, false, 'none')`,
		cutListRepo, cutListNumber, r.pull.head, strings.Repeat("c", 40)); err != nil {
		t.Fatalf("store #300's head row incomplete: %v", err)
	}
}

func requestKeys(requests []githubtest.Request) []string {
	keys := make([]string, 0, len(requests))
	for _, request := range requests {
		query, err := url.ParseQuery(request.Query)
		key := request.Method + " " + request.Path
		if err == nil && len(query) > 0 {
			key += "?" + query.Encode()
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (r *cutListRig) callsOf(t *testing.T, step func()) []string {
	t.Helper()
	before := len(r.counter.Requests())
	step()
	return requestKeys(r.counter.Requests()[before:])
}

func wantCutListCalls(t *testing.T, what string, got, want []string) {
	t.Helper()
	t.Logf("%s asked GitHub, by key:\n%s", what, strings.Join(got, "\n"))
	for _, key := range got {
		if strings.Contains(key, "/compare/"+cutListBase) {
			t.Errorf("%s asked for the comparison of #300's base and head (%s); want only what main asks", what, key)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s asked GitHub, by key, %q; want main's %q", what, got, want)
	}
}

// TestAResultsReadOfACutMergedListAsksWhatMainAsks: an issue holds a pass at the head of a merged
// pull request of 300 commits, whose list GitHub cuts at 250. Each default, --brief (the same
// request; the option changes only what the command prints) and --at read of its results, cold or
// with the pull request's head row stored incomplete, asks GitHub by key what main asks from the
// same stored rows: no comparison of the pull request's base and head, and for --at, which reads no
// pull request of the commit, nothing. The keys written here (cutListMainCalls) are those this
// test logged when it ran alone at main's 55337546 (build run 20261228T194752Z-55337546bc73-29ae),
// for the merge base to be run against again.
func TestAResultsReadOfACutMergedListAsksWhatMainAsks(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"cold", "with the head row stored incomplete"} {
		for _, read := range []string{"default", "--brief", "--at"} {
			t.Run(state+", "+read, func(t *testing.T) {
				t.Parallel()
				r := newCutListRig(t)
				r.storePass(t)
				if state != "cold" {
					r.storeIncompleteHead(t)
				}
				path := "/api/v1/issues/" + r.own.Key + "/results"
				if read == "--at" {
					path += "?at=" + r.pull.head
				}
				got := r.callsOf(t, func() {
					if response := dispatchRequest(t, r.handler, http.MethodGet, path, nil, "alice"); response.Code != http.StatusOK {
						t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
					}
				})
				wantCutListCalls(t, "the "+read+" read, "+state, got, cutListMainCalls[state+", "+read])
			})
		}
	}
}

// TestRecordingAResultAtACutMergedListAsksWhatMainAsks: a result recorded at the head of the same
// merged pull request reads its pull requests through (readThroughPullRequests) inside the POST, and
// asks GitHub by key what main asks: the commit's pull requests and GitHub's list, never the
// comparison of the pull request's base and head, so the POST takes no longer than at main.
func TestRecordingAResultAtACutMergedListAsksWhatMainAsks(t *testing.T) {
	t.Parallel()
	r := newCutListRig(t)
	got := r.callsOf(t, func() {
		if response := recordResult(t, r.handler, r.own.Key, resultBody("k1", "pass", r.pull.head, nil)); response.Code != http.StatusCreated {
			t.Fatalf("record k1's pass at #300's head: status=%d body=%s", response.Code, response.Body.String())
		}
	})
	wantCutListCalls(t, "the POST of the result", got, cutListMainCalls["post"])
}

var cutListResultsRead = []string{
	"GET /repos/acme/app",
	"GET /repos/acme/app/commits/000000000000000000000000000000000030012c/pulls?page=1&per_page=30",
	"GET /repos/acme/app/installation",
	"GET /repos/acme/app/pulls/300/commits?page=1&per_page=100",
	"GET /repos/acme/app/pulls/300/commits?page=2&per_page=100",
	"GET /repos/acme/app/pulls/300/commits?page=3&per_page=100",
	"POST /app/installations/77/access_tokens",
}

var cutListMainCalls = map[string][]string{
	"cold, default": cutListResultsRead,
	"cold, --brief": cutListResultsRead,
	"cold, --at":    nil,
	"with the head row stored incomplete, default": cutListResultsRead,
	"with the head row stored incomplete, --brief": cutListResultsRead,
	"with the head row stored incomplete, --at":    nil,
	"post": {
		"GET /repos/acme/app/commits/000000000000000000000000000000000030012c",
		"GET /repos/acme/app/commits/000000000000000000000000000000000030012c/pulls?page=1&per_page=30",
		"GET /repos/acme/app/installation",
		"GET /repos/acme/app/pulls/300/commits?page=1&per_page=100",
		"GET /repos/acme/app/pulls/300/commits?page=2&per_page=100",
		"GET /repos/acme/app/pulls/300/commits?page=3&per_page=100",
		"POST /app/installations/77/access_tokens",
	},
}
