package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// GitHub's answers the probe recorded (stack-layers-merged-probe.md and stack-merge-async-probe.md).
const (
	probeRefusal       = `Required status check "merge-bot" was not set by the expected GitHub app.`
	probeQueueRefusal  = "Enqueuer is not authorized to merge"
	mergeCommitRefusal = "Merge commits are not allowed on this repository."
	headModified       = "Head branch was modified. Review and try the merge again."
)

// GitHub's answers the probe did not record, as the stand-in gives them: a merge with no approval
// counted, and an approval by the pull request's author.
const (
	approvalRefusal = "At least 1 approving review is required by reviewers with write access."
	ownApproval     = "Can not approve your own pull request"
)

// The tokens the stand-in tells apart, and the logins GitHub answers for them: the author's token
// is an agent profile's, and the approver's and the bot's are both App 5341240's.
const (
	standToken       = "test-installation-token"
	standReviewToken = "test-review-token"
	standAuthorToken = "test-author-token"
	standBot         = "legion-implementer[bot]"
	standAuthor      = "sjawhar-agent[bot]"
)

// standLogin answers the login GitHub names for an Authorization header, or "".
func standLogin(auth string) string {
	return map[string]string{"Bearer " + standToken: standBot, "Bearer " + standReviewToken: standBot, "Bearer " + standAuthorToken: standAuthor}[auth]
}

// Every fixture is a run on the probe's two-layer stacks.
var stackReplayFlags = []string{"--layers", "2"}

// checkStackReplay replays path with flags and needs the exit code and each of names in the output.
func checkStackReplay(t *testing.T, path string, flags []string, code int, names ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	got := run(t.Context(), append([]string{"github-stack", "--from-file", path}, flags...), &stdout, &stderr)
	text := stdout.String() + stderr.String()
	if got != code {
		t.Fatalf("exit = %d, want %d: %s", got, code, text)
	}
	for _, name := range names {
		if !strings.Contains(text, name) {
			t.Errorf("output does not name %q: %s", name, text)
		}
	}
	if (code == 0) != strings.Contains(text, "PASS") {
		t.Errorf("exit %d and PASS disagree: %s", code, text)
	}
}

// The fixtures are the probe's raw answers (stack-layers-merged-probe.md, stack-merge-async-probe.md
// and stackprobe.9gtf7p/). The group is arms b and c: plain pull request #43 merged first on
// 9e912699, then stack #46's layers #44 and #45, and main's tree equal to the staging tree of
// staging-b2. The probe merged those layers one at a time after an unstack, so the group's one
// merge-async call takes its shape from arm f1b. The negative cases are arm f1's stack #39
// (no-merge-method), arm a's stack #46 (lower-layer-unchecked), stack #26 of the merge-async probe
// (merge-queue-action) and arm f1b's stack #42 (moved-head). The probe measured no call without a
// merge method under squash-only and no moved head, so those two refusals carry GitHub's messages
// for a merge commit refused and a moved head on PUT .../merge, and the moved commit is named
// moved-head-of-41. The probe read pull requests under API version 2026-03-10, which drops
// merge_commit_sha; the checker reads under 2022-11-28, so each merged pull request's
// merge_commit_sha is the commit main's log shows for it. The rules add squash-only and legion's
// required_linear_history beside the probe's rules, which held neither; rules-probe-spike keeps
// them as the probe read them. The writes keep the run's reviews, posts and merge calls, and leave
// out its tree, commit, ref, pull request and stack writes. failure_posts stay empty: the probe
// posted no failure, and the check does not judge them. The probe's repository required no
// approval, so the probe posted no review: each review here holds the fields the run keeps from
// GitHub's answer to POST .../pulls/{n}/reviews, with a made-up id and time, legion-implementer[bot]
// (App 5341240, approving through its GITHUB_LEGION_REVIEWER profile) as its login and the pull
// request's tested head as its commit_id. Each pull request's author is sjawhar-agent[bot], as the
// probe's own reads of them answer. moved-head's top layer has a
// second review at its moved head, and its moved_head_read, a read of the pull request that found
// the moved head before the first post, is made up the same way. Arm a's stack #46 is also the
// group's, so lower-layer-unchecked keeps arm a's answers with its pull requests renumbered #47
// and #48 in stack #49. The probe measured no merge-async call with a moved head; moved-head's
// answer is the 202 GitHub gives every accepted call, and its result carries GitHub's message for
// a moved head on PUT .../merge.
func TestGithubStackFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		code  int
		names []string
	}{
		{"pass", 0, []string{"main took the plain pull request #43 first", probeRefusal, probeQueueRefusal, mergeCommitRefusal, headModified}},
		{"plain-not-merged", 1, []string{"plain pull request #43 did not merge"}},
		{"merged-by-other-login", 1, []string{"layer #44 merged by sjawhar-agent[bot], not legion-implementer[bot]"}},
		{"stack-still-open", 1, []string{"GitHub left stack #46 open"}},
		{"plain-merged-after-layer", 1, []string{"main did not take the plain pull request #43 first"}},
		{"tree-differs", 1, []string{"not the staging tree 2f5b3e346eb90d2b12e0fb7b1c154335c7eccd05"}},
		{"squash-out-of-order", 1, []string{"out of stack order"}},
		{"two-parents", 1, []string{"has 2 parents"}},
		{"rules-probe-spike", 3, []string{"do not require linear history", "squash as their one merge method"}},
		{"no-merge-method-merge-commit", 1, []string{"no-merge-method left a merge commit on main"}},
		{"lower-layer-merged", 1, []string{"lower-layer-unchecked: layer #47 merged"}},
		{"merge-queue-action-merged", 1, []string{"merge-queue-action: layer #24 merged"}},
		{"moved-head-merged", 1, []string{"moved-head: layer #40 merged"}},
		{"lower-layer-call", 1, []string{"merge call for layer #44 below the top layer #45"}},
		{"unstack-call", 1, []string{"an unstack call"}},
		{"stack-state-unreadable", 3, []string{"stack #46's state is unread"}},
		{"main-history-unreadable", 3, []string{"layer #44's merge commit is unread"}},
		{"legion-repository", 1, []string{"not a scratch repository"}},
		{"approval-missing", 1, []string{"layer #44 merged with no approval from legion-implementer[bot] at its merged head 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec"}},
		{"approval-other-login", 1, []string{"layer #45 merged with no approval from legion-implementer[bot] at its merged head 7b1943c28b86fc1880afacebd1ba6191af4312b6", "sjawhar-agent[bot]"}},
		{"approval-other-head", 1, []string{"plain pull request #43 merged with no approval from legion-implementer[bot] at its merged head bae2f672250cab3933c6832ad03a6b5a16989696", "d0a895b9d7f192fe0840e3639e275bb0f74686f2"}},
		{"approval-unreadable", 3, []string{"review 6100000002 of #44 is unreadable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkStackReplay(t, filepath.Join("testdata", "github-stack", tc.name+".json"), stackReplayFlags, tc.code, tc.names...)
		})
	}
}

// stackValue answers the value at path in a decoded record: map keys and list indexes.
func stackValue(v any, path ...any) any {
	for _, step := range path {
		switch key := step.(type) {
		case string:
			v = v.(map[string]any)[key]
		case int:
			v = v.([]any)[key]
		}
	}
	return v
}

func stackSet(r map[string]any, value any, path ...any) {
	parent := stackValue(r, path[:len(path)-1]...)
	switch key := path[len(path)-1].(type) {
	case string:
		parent.(map[string]any)[key] = value
	case int:
		parent.([]any)[key] = value
	}
}

// stackDrop removes entry i of the list at path.
func stackDrop(r map[string]any, i int, path ...any) {
	stackSet(r, slices.Delete(slices.Clone(stackValue(r, path...).([]any)), i, i+1), path...)
}

// stackSetAll sets each field of the object at path.
func stackSetAll(r map[string]any, fields map[string]any, path ...any) {
	for key, value := range fields {
		stackSet(r, value, append(slices.Clone(path), key)...)
	}
}

const zeroTime = "0001-01-01T00:00:00Z"

// Each case is pass.json with one change, so the rule it names is the only one that can decide it.
// Its negative cases are 0 no-merge-method, 1 lower-layer-unchecked, 2 merge-queue-action and
// 3 moved-head.
func TestGithubStackFromChangedPass(t *testing.T) {
	t.Parallel()
	refused := map[string]any{"http_status": 429, "status": "", "uuid": "", "message": "API rate limit exceeded", "answered_merge_method": "", "result": ""}
	for _, tc := range []struct {
		name   string
		change func(r map[string]any)
		flags  []string
		code   int
		names  []string
	}{
		{"rules without linear history", func(r map[string]any) { stackDrop(r, 2, "main_rules") }, nil, 3, []string{"do not require linear history"}},
		{"rules that allow merge commits", func(r map[string]any) {
			stackSet(r, []any{"merge", "squash"}, "main_rules", 0, "parameters", "allowed_merge_methods")
		}, nil, 3, []string{"squash as their one merge method"}},
		{"rules with no pull_request rule", func(r map[string]any) { stackDrop(r, 0, "main_rules") }, nil, 3, []string{"squash as their one merge method"}},
		{"rules with a merge queue", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "main_rules").([]any), map[string]any{"type": "merge_queue", "ruleset_id": 28951581}), "main_rules")
		}, nil, 3, []string{"merge_queue"}},
		{"merge-bot from any App", func(r map[string]any) {
			delete(stackValue(r, "main_rules", 1, "parameters", "required_status_checks", 0).(map[string]any), "integration_id")
		}, nil, 3, []string{"merge-bot from any App, not App 5341240"}},
		{"merge-bot pinned to another App", func(r map[string]any) {
			stackSet(r, 15368, "main_rules", 1, "parameters", "required_status_checks", 0, "integration_id")
		}, nil, 3, []string{"merge-bot from App 15368, not App 5341240"}},
		{"rules without merge-bot", func(r map[string]any) {
			stackSet(r, []any{}, "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"do not require merge-bot"}},
		{"rules unread", func(r map[string]any) { stackSet(r, nil, "main_rules") }, nil, 3, []string{"no rules for main"}},
		{"rules that also require pr-title, which the run waits for", func(r map[string]any) {
			checks := stackValue(r, "main_rules", 1, "parameters", "required_status_checks").([]any)
			stackSet(r, append(checks, map[string]any{"context": "pr-title", "integration_id": 15368}), "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 0, nil},
		{"replayed with --layers 3", func(map[string]any) {}, []string{"--layers", "3"}, 1, []string{"record does not match --layers"}},
		{"a record that names no repository", func(r map[string]any) { stackSet(r, "", "repo") }, nil, 3, []string{"names no repository"}},
		{"the App's login unread", func(r map[string]any) { stackSet(r, nil, "app") }, nil, 3, []string{"the App's login is unread"}},
		{"checks from another App", func(r map[string]any) { stackSet(r, 15368, "app", "id") }, nil, 3, []string{"App 15368, not App 5341240"}},
		{"no group", func(r map[string]any) { stackSet(r, nil, "group") }, nil, 3, []string{"holds no group"}},
		{"the staging tree unread", func(r map[string]any) { stackSet(r, nil, "group", "staging") }, nil, 3, []string{"staging tree is unread"}},
		{"a layer's stack object at another position", func(r map[string]any) { stackSet(r, 1, "group", "stack", 1, "stack", "position") }, nil, 3, []string{"layer #45's stack object"}},
		{"a layer without its stack object", func(r map[string]any) { stackSet(r, nil, "group", "stack", 1, "stack") }, nil, 3, []string{"layer #45 has no stack object"}},
		{"no writes", func(r map[string]any) { stackSet(r, []any{}, "writes") }, nil, 3, []string{"no writes"}},
		{"the plain merge unrecorded", func(r map[string]any) { stackSet(r, nil, "group", "plain_merge") }, nil, 3, []string{"plain merge is unrecorded"}},
		{"GitHub refusing the plain merge", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 405, "merged": false, "merge_sha": "", "message": "Repository rule violations found\n\n" + probeRefusal + "\n\n"}, "group", "plain_merge")
		}, nil, 1, []string{"GitHub refused the plain merge of #43"}},
		{"the plain pull request merged by another login", func(r map[string]any) { stackSet(r, "sjawhar-agent[bot]", "group", "plain", "merged_by") }, nil, 1, []string{"plain pull request #43 merged by sjawhar-agent[bot]"}},
		{"no merge-async call", func(r map[string]any) { stackSet(r, nil, "group", "merge_async") }, nil, 3, []string{"made no merge-async call"}},
		{"merge-async at layer 1's head", func(r map[string]any) {
			stackSet(r, stackValue(r, "group", "stack", 0, "head"), "group", "merge_async", "sha")
		}, nil, 1, []string{"not the top layer #45 at its tested head"}},
		{"merge-async naming no merge_method", func(r map[string]any) { stackSet(r, "", "group", "merge_async", "merge_method") }, nil, 1, []string{`merge_method ""`}},
		{"GitHub answering merge_method default", func(r map[string]any) { stackSet(r, "default", "group", "merge_async", "answered_merge_method") }, nil, 1, []string{`answered "default"`}},
		{"merge-async with the merge_queue action", func(r map[string]any) { stackSet(r, "merge_queue", "group", "merge_async", "merge_action") }, nil, 1, []string{`merge_action "merge_queue"`}},
		{"a request still pending", func(r map[string]any) { stackSet(r, "pending", "group", "merge_async", "result") }, nil, 3, []string{"never ended"}},
		{"no result read", func(r map[string]any) { stackSet(r, "", "group", "merge_async", "result") }, nil, 3, []string{"no result"}},
		{"GitHub failing the request", func(r map[string]any) {
			stackSet(r, "failed", "group", "merge_async", "result")
			stackSet(r, probeRefusal, "group", "merge_async", "result_message")
		}, nil, 1, []string{"reads failed"}},
		{"a call refused for a rate limit", func(r map[string]any) { stackSetAll(r, refused, "group", "merge_async") }, nil, 3, []string{"did not judge"}},
		{"a call with no answer time", func(r map[string]any) { stackSet(r, zeroTime, "group", "merge_async", "answered_at") }, nil, 3, []string{"no call or answer time"}},
		{"main's head unread at the end", func(r map[string]any) { stackSet(r, nil, "group", "final_main") }, nil, 3, []string{"main's head at the end is unread"}},
		{"main's tree unread at the end", func(r map[string]any) { stackSet(r, "", "group", "final_main", "tree") }, nil, 3, []string{"records no tree"}},
		{"main's head past the top layer's squash", func(r map[string]any) {
			stackSet(r, "0617fb2410225c2ad9955ba414bc1fa808bc6cb2", "group", "final_main", "sha")
		}, nil, 1, []string{"not the top layer's squash"}},
		{"a merge with no time", func(r map[string]any) { stackSet(r, zeroTime, "group", "stack", 0, "merged_at") }, nil, 3, []string{"merge with no time"}},
		{"a negative case not recorded", func(r map[string]any) { stackDrop(r, 3, "negatives") }, nil, 3, []string{"moved-head was not recorded"}},
		{"no-merge-method not recorded", func(r map[string]any) { stackDrop(r, 0, "negatives") }, nil, 3, []string{"no-merge-method was not recorded"}},
		{"lower-layer-unchecked not recorded", func(r map[string]any) { stackDrop(r, 1, "negatives") }, nil, 3, []string{"lower-layer-unchecked was not recorded"}},
		{"merge-queue-action not recorded", func(r map[string]any) { stackDrop(r, 2, "negatives") }, nil, 3, []string{"merge-queue-action was not recorded"}},
		{"a negative request still pending", func(r map[string]any) { stackSet(r, "pending", "negatives", 0, "merge_async", "result") }, nil, 3, []string{"no-merge-method", "never ended"}},
		{"a negative call refused for a rate limit", func(r map[string]any) { stackSetAll(r, refused, "negatives", 1, "merge_async") }, nil, 3, []string{"lower-layer-unchecked", "did not judge"}},
		{"a negative case with no call", func(r map[string]any) { stackSet(r, nil, "negatives", 2, "merge_async") }, nil, 3, []string{"merge-queue-action made no merge-async call"}},
		{"a negative layer without its stack object", func(r map[string]any) { stackSet(r, nil, "negatives", 2, "stack", 0, "stack") }, nil, 3, []string{"layer #24 has no stack object"}},
		{"no-merge-method merged with squash commits", func(r map[string]any) {
			for i, sha := range []string{"squash-of-37", "squash-of-38"} {
				stackSetAll(r, map[string]any{"merged_at": "2026-12-18T03:43:5" + strconv.Itoa(i) + "Z", "merge_commit_sha": sha, "merged_by": "legion-implementer[bot]"}, "negatives", 0, "stack", i)
			}
			stackSetAll(r, map[string]any{"result": "merged", "result_message": "Pull request was merged."}, "negatives", 0, "merge_async")
			stackSet(r, []any{
				map[string]any{"sha": "squash-of-37", "tree": "tree-37", "parents": []any{"07747f89ebc5f206bf567e9b61119bfc70b0cab2"}},
				map[string]any{"sha": "squash-of-38", "tree": "tree-38", "parents": []any{"squash-of-37"}},
			}, "negatives", 0, "merge_commits")
		}, nil, 0, []string{"no-merge-method: GitHub merged with squash commits and left no merge commit"}},
		{"no-merge-method merged with its merge commits unread", func(r map[string]any) {
			for i, sha := range []string{"squash-of-37", "squash-of-38"} {
				stackSetAll(r, map[string]any{"merged_at": "2026-12-18T03:43:5" + strconv.Itoa(i) + "Z", "merge_commit_sha": sha}, "negatives", 0, "stack", i)
			}
			stackSet(r, "merged", "negatives", 0, "merge_async", "result")
		}, nil, 3, []string{"layer #37's merge commit is unread"}},
		{"lower-layer-unchecked with a post on the lower layer", func(r map[string]any) {
			post := map[string]any{"number": 47, "posted_at": "2026-12-18T03:49:20.100Z", "check": map[string]any{"name": "merge-bot", "status": "completed", "conclusion": "success", "head_sha": "7fed8b6ea2479290fb43ad90b8d1e425b39bfdec", "app": map[string]any{"id": 5341240}}}
			stackSet(r, append([]any{post}, stackValue(r, "negatives", 1, "posts").([]any)...), "negatives", 1, "posts")
		}, nil, 3, []string{"lower-layer-unchecked did not test what it names"}},
		{"moved-head with no moved head", func(r map[string]any) { stackSet(r, "", "negatives", 3, "moved_head") }, nil, 3, []string{"moved-head did not test what it names"}},
		{"moved-head called at its moved head", func(r map[string]any) { stackSet(r, "moved-head-of-41", "negatives", 3, "merge_async", "sha") }, nil, 3, []string{"moved-head did not test what it names"}},
		{"moved-head with no post on the moved head", func(r map[string]any) {
			stackSet(r, "87d286cd5aed59fbfb922922e1625f04cf186743", "negatives", 3, "posts", 1, "check", "head_sha")
		}, nil, 3, []string{"moved-head did not test what it names"}},
		{"merge-queue-action without the action", func(r map[string]any) { stackSet(r, "", "negatives", 2, "merge_async", "merge_action") }, nil, 3, []string{"merge-queue-action did not test what it names"}},
		{"no-merge-method naming squash", func(r map[string]any) { stackSet(r, "squash", "negatives", 0, "merge_async", "merge_method") }, nil, 3, []string{"no-merge-method did not test what it names"}},
		{"a negative request merged with no layer merged", func(r map[string]any) {
			stackSetAll(r, map[string]any{"result": "merged", "result_message": "Pull request was merged."}, "negatives", 1, "merge_async")
		}, nil, 3, []string{"lower-layer-unchecked: the request reads merged, but no layer reads merged"}},
		{"a plain merge answered for a rate limit", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 429, "merged": false, "merge_sha": "", "message": "API rate limit exceeded"}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 429", "did not judge"}},
		{"a plain merge with no answer", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 0, "merged": false, "merge_sha": "", "message": ""}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 0", "did not judge"}},
		{"a plain merge answered 401", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 401, "merged": false, "merge_sha": "", "message": "Bad credentials"}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 401", "did not judge"}},
		{"a plain merge answered 403", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 403, "merged": false, "merge_sha": "", "message": "Resource not accessible by integration"}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 403", "did not judge"}},
		{"a plain merge answered 404", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 404, "merged": false, "merge_sha": "", "message": "Not Found"}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 404", "did not judge"}},
		{"a plain merge answered 500", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 500, "merged": false, "merge_sha": "", "message": ""}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 500", "did not judge"}},
		{"moved-head refused for a missing merge-bot", func(r map[string]any) { stackSet(r, probeRefusal, "negatives", 3, "merge_async", "result_message") }, nil, 3, []string{"moved-head: GitHub refused it for a missing check, not the pin"}},
		{"moved-head whose head did not move", func(r map[string]any) {
			const tested = "87d286cd5aed59fbfb922922e1625f04cf186743"
			stackSet(r, tested, "negatives", 3, "moved_head")
			stackSet(r, tested, "negatives", 3, "posts", 1, "check", "head_sha")
			stackSet(r, tested, "negatives", 3, "moved_head_read", "sha")
		}, nil, 3, []string{"moved-head did not test what it names", "did not move"}},
		{"main's rules that require up-to-date branches", func(r map[string]any) {
			stackSet(r, true, "main_rules", 1, "parameters", "strict_required_status_checks_policy")
		}, nil, 3, []string{"strict_required_status_checks_policy"}},
		{"a negative call refused as already pending", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 409, "status": "", "uuid": "", "message": "A merge request is already pending for this pull request.", "answered_merge_method": "", "result": "", "result_message": ""}, "negatives", 1, "merge_async")
		}, nil, 3, []string{"lower-layer-unchecked: merge-async on #48 answered HTTP 409", "did not judge"}},
		{"a negative call refused by the basic checks", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 400, "status": "", "uuid": "", "message": "Pull Request is not mergeable", "answered_merge_method": "", "result": "", "result_message": ""}, "negatives", 2, "merge_async")
		}, nil, 3, []string{"merge-queue-action: merge-async on #25 answered HTTP 400", "did not judge"}},
		{"lower-layer-unchecked refused for another reason", func(r map[string]any) {
			stackSet(r, mergeCommitRefusal, "negatives", 1, "merge_async", "result_message")
		}, nil, 3, []string{"lower-layer-unchecked: GitHub refused it for another reason"}},
		{"the group with no posts and no main reads", func(r map[string]any) {
			stackSet(r, []any{}, "group", "posts")
			stackSet(r, []any{}, "group", "main_reads")
		}, nil, 3, []string{"no merge-bot post on plain pull request #43's head"}},
		{"a layer post from another App and one that is not a success", func(r map[string]any) {
			stackSet(r, 15368, "group", "posts", 1, "check", "app", "id")
			stackSet(r, "failure", "group", "posts", 2, "check", "conclusion")
		}, nil, 1, []string{"layer #44's merge-bot at 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec is merge-bot success from App 15368", "layer #45's merge-bot at 7b1943c28b86fc1880afacebd1ba6191af4312b6 is merge-bot failure from App 5341240"}},
		{"a layer post after a read of the tested main, not the plain squash", func(r map[string]any) {
			stackSet(r, "9e912699fe48a2cd47264225fed164d082ba2d2b", "group", "main_reads", 2, "sha")
		}, nil, 1, []string{"layer #44's merge-bot followed a read of main at 9e912699fe48a2cd47264225fed164d082ba2d2b, not 36d9d9361030030e44bef9eb82df33f38e53a1f7"}},
		{"the plain post after its merge call", func(r map[string]any) { stackSet(r, "2026-12-18T03:50:53.000Z", "group", "posts", 0, "posted_at") }, nil, 1, []string{"plain pull request #43's merge-bot at bae2f672250cab3933c6832ad03a6b5a16989696 was posted at 2026-12-18T03:50:53Z, not before its merge call"}},
		{"no read of main before the plain post", func(r map[string]any) {
			stackDrop(r, 0, "group", "main_reads")
			stackDrop(r, 0, "group", "main_reads")
		}, nil, 3, []string{"no read of main before plain pull request #43's merge-bot"}},
		{"a second merge-async call on the top layer", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "writes").([]any),
				map[string]any{"method": "PUT", "path": "/repos/cybermonklabs/merge-queue-spike/pulls/45/merge-async", "at": "2026-12-18T03:51:03Z", "http_status": 202},
			), "writes")
		}, nil, 1, []string{"the record holds 2 merge-async calls on the top layer #45, not 1"}},
		{"a plain merge at another head with another method", func(r map[string]any) {
			stackSetAll(r, map[string]any{"sha": "7fed8b6ea2479290fb43ad90b8d1e425b39bfdec", "merge_method": "rebase"}, "group", "plain_merge")
		}, nil, 1, []string{"the plain merge of #43 named sha 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec and merge_method \"rebase\""}},
		{"a merge call on the top layer and a GraphQL write", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "writes").([]any),
				map[string]any{"method": "PUT", "path": "/repos/cybermonklabs/merge-queue-spike/pulls/45/merge", "at": "2026-12-18T03:51:03Z", "http_status": 405},
				map[string]any{"method": "POST", "path": "/graphql", "at": "2026-12-18T03:51:04Z", "http_status": 200},
			), "writes")
		}, nil, 1, []string{"a PUT .../merge of layer #45", "a GraphQL write"}},
		{"a negative case on the group's stack", func(r map[string]any) { stackSet(r, 46, "negatives", 1, "stack_number") }, nil, 3, []string{"stack #46 appears twice"}},
		{"a negative case reusing a group pull request", func(r map[string]any) { stackSet(r, 44, "negatives", 1, "stack", 0, "number") }, nil, 3, []string{"pull request #44 appears twice"}},
		{"lower-layer-unchecked with its lower layer merged", func(r map[string]any) {
			stackSetAll(r, map[string]any{"merged_at": "2026-12-18T03:49:40Z", "merge_commit_sha": "squash-of-47", "merged_by": "legion-implementer[bot]"}, "negatives", 1, "stack", 0)
		}, nil, 1, []string{"lower-layer-unchecked: layer #47 merged"}},
		{"the App's id with no slug", func(r map[string]any) { stackSet(r, "", "app", "slug") }, nil, 3, []string{"the App's login is unread"}},
		{"moved-head with no post on its lower layer", func(r map[string]any) { stackDrop(r, 0, "negatives", 3, "posts") }, nil, 3, []string{"moved-head did not test what it names"}},
		{"a negative post from another App", func(r map[string]any) { stackSet(r, 15368, "negatives", 0, "posts", 0, "check", "app", "id") }, nil, 3, []string{"no-merge-method did not test what it names"}},
		{"the group's call on its lower layer", func(r map[string]any) { stackSet(r, 44, "group", "merge_async", "number") }, nil, 1, []string{"the group's merge-async named #44"}},
		{"moved-head with no read of its moved head", func(r map[string]any) {
			delete(stackValue(r, "negatives", 3).(map[string]any), "moved_head_read")
		}, nil, 3, []string{"moved-head did not test what it names", "never read the moved head"}},
		{"moved-head read its moved head after the first post", func(r map[string]any) {
			stackSet(r, "2026-12-18T03:46:06.500Z", "negatives", 3, "moved_head_read", "at")
		}, nil, 3, []string{"moved-head did not test what it names", "never read the moved head"}},
		{"moved-head read the tested head", func(r map[string]any) {
			stackSet(r, "87d286cd5aed59fbfb922922e1625f04cf186743", "negatives", 3, "moved_head_read", "sha")
		}, nil, 3, []string{"moved-head did not test what it names", "never read the moved head"}},
		{"a review that is not an approval", func(r map[string]any) { stackSet(r, "COMMENTED", "group", "reviews", 1, "state") }, nil, 1, []string{"layer #44 merged with no approval from legion-implementer[bot]"}},
		{"no approvals at all", func(r map[string]any) { stackSet(r, []any{}, "group", "reviews") }, nil, 1, []string{"plain pull request #43 merged with no approval from legion-implementer[bot]"}},
		{"the group's reviews unread", func(r map[string]any) { stackSet(r, nil, "group", "reviews") }, nil, 3, []string{"the group's reviews are unread"}},
		{"a review with no id", func(r map[string]any) { stackSet(r, 0, "group", "reviews", 0, "id") }, nil, 3, []string{"review 0 of #43 is unreadable"}},
		{"an unreadable review in a negative case", func(r map[string]any) { stackSet(r, "", "negatives", 1, "reviews", 0, "login") }, nil, 3, []string{"review 6100000006 of #47 is unreadable"}},
		{"a negative case's reviews unread", func(r map[string]any) { stackSet(r, nil, "negatives", 0, "reviews") }, nil, 3, []string{"no-merge-method's reviews are unread"}},
		{"lower-layer-unchecked without an approval on its lower layer", func(r map[string]any) { stackDrop(r, 0, "negatives", 1, "reviews") }, nil, 3, []string{"lower-layer-unchecked did not test what it names"}},
		{"moved-head without an approval at its moved head", func(r map[string]any) { stackDrop(r, 2, "negatives", 3, "reviews") }, nil, 3, []string{"moved-head did not test what it names"}},
		{"merge-queue-action with its top layer approved by another login", func(r map[string]any) {
			stackSet(r, "sjawhar-agent[bot]", "negatives", 2, "reviews", 1, "login")
		}, nil, 3, []string{"merge-queue-action did not test what it names"}},
		{"no-merge-method merged with squash commits and no approval", func(r map[string]any) {
			for i, sha := range []string{"squash-of-37", "squash-of-38"} {
				stackSetAll(r, map[string]any{"merged_at": "2026-12-18T03:43:5" + strconv.Itoa(i) + "Z", "merge_commit_sha": sha, "merged_by": "legion-implementer[bot]"}, "negatives", 0, "stack", i)
			}
			stackSetAll(r, map[string]any{"result": "merged", "result_message": "Pull request was merged."}, "negatives", 0, "merge_async")
			stackSet(r, []any{
				map[string]any{"sha": "squash-of-37", "tree": "tree-37", "parents": []any{"07747f89ebc5f206bf567e9b61119bfc70b0cab2"}},
				map[string]any{"sha": "squash-of-38", "tree": "tree-38", "parents": []any{"squash-of-37"}},
			}, "negatives", 0, "merge_commits")
			stackSet(r, []any{}, "negatives", 0, "reviews")
		}, nil, 1, []string{"no-merge-method: layer #37 merged with no approval from legion-implementer[bot] at its merged head 25e034ca814a0f9f84d72d70508ef23b580f3e33"}},
		{"a pull request opened by App 5341240", func(r map[string]any) { stackSet(r, standBot, "group", "plain", "author") }, nil, 1, []string{"plain pull request #43 was opened by legion-implementer[bot], App 5341240's own login"}},
		{"a layer whose author is unread", func(r map[string]any) { stackSet(r, "", "group", "stack", 1, "author") }, nil, 3, []string{"layer #45's author is unread"}},
		{"a negative layer opened by App 5341240", func(r map[string]any) { stackSet(r, standBot, "negatives", 2, "stack", 0, "author") }, nil, 1, []string{"merge-queue-action: layer #24 was opened by legion-implementer[bot], App 5341240's own login"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, "github-stack", "pass")
			tc.change(r)
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "changed.json")
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			flags := tc.flags
			if flags == nil {
				flags = stackReplayFlags
			}
			checkStackReplay(t, path, flags, tc.code, tc.names...)
		})
	}
}

func TestGithubStackRecordedInputCanBeRecordedAgain(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), append([]string{"github-stack", "--from-file", "testdata/github-stack/pass.json", "--record", path}, stackReplayFlags...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit=%d: %s", code, &stderr)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"main_rules"`, `"allowed_merge_methods"`, `"app"`, `"group"`, `"author"`, `"staging"`, `"stack_open"`, `"negatives"`, `"failure_posts"`, `"reviews"`, `"moved_head_read"`, `"writes"`} {
		if !bytes.Contains(b, []byte(key)) {
			t.Errorf("recording lacks %s", key)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), append([]string{"github-stack", "--from-file", path}, stackReplayFlags...), &stdout, &stderr); code != 0 {
		t.Fatalf("replay of the recording: exit=%d: %s", code, &stderr)
	}
}

func TestGithubStackHelpDescribesEvidenceBeforeFlags(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "github-stack") {
		t.Fatalf("top-level help: exit=%d: %s", code, &stderr)
	}
	stderr.Reset()
	code := run(t.Context(), []string{"github-stack", "--help"}, &stdout, &stderr)
	text := stderr.String()
	evidence, flags := strings.Index(text, "Evidence:"), strings.Index(text, "Flags:")
	if code != 0 || evidence < 0 || flags < evidence {
		t.Fatalf("exit=%d, description does not precede flags: %s", code, text)
	}
	for _, flag := range []string{"-layers", "-from-file", "-record"} {
		if !strings.Contains(text[flags:], flag) {
			t.Errorf("help omits %s: %s", flag, text)
		}
	}
	for _, flag := range []string{"-top-layer-only", "-main-moves", "-no-wait", "-last-group-differs", "-review-token", "-author-token"} {
		if strings.Contains(text[flags:], flag) {
			t.Errorf("help offers %s, which Verification v46's c-github-stack and the tokens' rule do not allow: %s", flag, text)
		}
	}
	// The author's and the approver's tokens are read from the environment, never from a flag, so
	// that they stay out of argv and of the record.
	for _, name := range []string{"GH_TOKEN", "GH_REVIEW_TOKEN", "GH_AUTHOR_TOKEN"} {
		if !strings.Contains(text[:flags], name) {
			t.Errorf("help does not name %s before its flags: %s", name, text)
		}
	}
}

// The live run writes pull requests, stacks, checks and merges, so it refuses cybermonklabs/legion
// and a repository left to the default, as github-groups does.
func TestGithubStackRefusesTheProductionRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--repo", "cybermonklabs/legion"}, "github-stack requires --repo naming a scratch repository"},
		{[]string{"--repo", "CyberMonkLabs/Legion"}, "github-stack requires --repo naming a scratch repository"},
		{nil, "github-stack requires --repo naming a scratch repository"},
		{[]string{"--repo", "acme/spike", "--layers", "1"}, "--layers must be from 2 through 30"},
		{[]string{"--repo", "acme/spike", "--layers", "31"}, "--layers must be from 2 through 30"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), append([]string{"github-stack"}, tc.args...), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit=%d, want 2 naming %q: %s%s", code, tc.want, &stdout, &stderr)
			}
		})
	}
}

// stackStandIn stands in for a scratch repository whose main GitHub guards as the route needs:
// merge-bot required from App 5341240, squash the one merge method, linear history and no
// merge_queue rule.
// merge-async on a stack layer answers 202 pending and decides at the second result read, all or
// nothing, with the probe's answers: it fails the merge_queue action ("Enqueuer is not authorized
// to merge"), a merge with no squash method, and a stack whose layer at or below the requested one
// lacks the App's merge-bot success at its head; otherwise it lands each layer bottom first as one
// squash commit, merged by legion-implementer[bot]. A call whose sha is not the layer's head is
// accepted, and its request fails with GitHub's message for a moved head. A merge of a pull request
// with no approval by a login other than its author is refused, and only the reviewer token may
// approve: an approval sent with the author's token is refused as GitHub refuses an author's own.
// Each take* knob makes it take, instead of refuse, the one call its negative case makes.
type stackStandIn struct {
	t  *testing.T
	mu sync.Mutex

	fullName string // the name GitHub answers for acme/spike, as for a renamed repository
	rules    any    // main's rules; nil answers pass.json's
	noStack  int    // a pull request answered without its stack object

	takeNoMethod  bool // merge a call with no merge_method as merge commits
	takeUnchecked bool // merge a stack whose lower layer lacks the App's merge-bot
	takeQueue     bool // merge a call with the merge_queue action
	takeMovedHead bool // merge a call whose sha is not the top layer's head

	ignoreReviews      bool // count none of the run's approvals, as for a reviewer without write access
	lagHead            int  // GET .../pulls/<n> answers a pushed head only after this many reads
	moveMainAfterPlain bool // land another commit on main right after the plain pull request merges
	refusePlain        bool // answer PUT .../pulls/1/merge with GitHub's 405 refusal
	failGroupCall      bool // fail the request of the group's merge-async call
	wrongTree          bool // land the group's top layer with a file the staging tree lacks
	checksWait         time.Duration
	reviewToken        string // GH_REVIEW_TOKEN for the run; newStackStandIn sets standReviewToken
	authorToken        string // GH_AUTHOR_TOKEN for the run; newStackStandIn sets standAuthorToken

	commits   map[string]standCommit
	trees     map[string][]string // tree id to its sorted paths
	branches  map[string]string
	prs       map[int]*standPR
	stacks    map[int][]int
	checks    map[string][]standCheck // head to each check posted there, in order
	reviews   map[int][]standReview   // pull request to each review GitHub took, in order
	checkApps map[int]int64           // check run id to its App
	asyncs    map[string]*standAsync
	main      string

	requests   []string         // every request, as its method and path
	asyncCalls []map[string]any // every merge-async body, with its number
}

type standCommit struct {
	tree    string
	parents []string
}

type standPR struct {
	branch, base, head string
	heads              []string // every head the pull request held, in order
	author             string   // the login of the token that opened it
	pending            string   // a pushed head GET .../pulls/<n> does not answer yet
	lag                int      // reads before pending becomes head
	merged             *time.Time
	mergeCommit        string
}

// standCheck and standReview keep at, the index in requests of the request that made them.
type standCheck struct {
	app        int64
	conclusion string
	at         int
}

type standReview struct {
	login, commit, state string
	at                   int
}

type standAsync struct {
	layers          []int
	squash, queue   bool
	stale           bool // the call's sha was not the pull request's head
	status, message string
	reads           int
}

func newStackStandIn(t *testing.T) *stackStandIn {
	return &stackStandIn{
		t: t, commits: map[string]standCommit{"base": {tree: "tree()"}}, trees: map[string][]string{"tree()": nil},
		branches: map[string]string{}, prs: map[int]*standPR{}, stacks: map[int][]int{}, checks: map[string][]standCheck{},
		checkApps: map[int]int64{}, asyncs: map[string]*standAsync{}, reviews: map[int][]standReview{}, main: "base",
		reviewToken: standReviewToken, authorToken: standAuthorToken,
	}
}

func (s *stackStandIn) treeOf(paths []string) string {
	paths = slices.Compact(slices.Sorted(slices.Values(paths)))
	id := "tree(" + strings.Join(paths, ",") + ")"
	s.trees[id] = paths
	return id
}

func (s *stackStandIn) commit(tree string, parents ...string) string {
	sha := fmt.Sprintf("c%d", len(s.commits))
	s.commits[sha] = standCommit{tree: tree, parents: parents}
	return sha
}

// land merges pull request n onto main: a squash commit with main its one parent, or a merge commit
// with the head its second.
func (s *stackStandIn) land(n int, squash bool) {
	pr := s.prs[n]
	paths := append(slices.Clone(s.trees[s.commits[s.main].tree]), s.trees[s.commits[pr.head].tree]...)
	if s.wrongTree && n == 4 {
		paths = append(paths, "elsewhere/stray.txt")
	}
	tree := s.treeOf(paths)
	parents := []string{s.main}
	if !squash {
		parents = append(parents, pr.head)
	}
	s.main = s.commit(tree, parents...)
	at := time.Now().UTC()
	pr.merged, pr.mergeCommit = &at, s.main
}

// appPassed is whether the last check the App posted at head is a merge-bot success.
func (s *stackStandIn) appPassed(head string) bool {
	last := ""
	for _, check := range s.checks[head] {
		if check.app == queueWriterAppID {
			last = check.conclusion
		}
	}
	return last == "success"
}

// approved is whether GitHub counts an approval of pull request n: one by a login other than its
// author.
func (s *stackStandIn) approved(n int) bool {
	return !s.ignoreReviews && slices.ContainsFunc(s.reviews[n], func(r standReview) bool {
		return r.state == "APPROVED" && r.login != s.prs[n].author
	})
}

// stackOf answers the stack holding number, its layers and the place of number there, from 0.
func (s *stackStandIn) stackOf(number int) (int, []int, int) {
	for id, layers := range s.stacks {
		if i := slices.Index(layers, number); i >= 0 {
			return id, layers, i
		}
	}
	return 0, nil, -1
}

func (s *stackStandIn) resolve(a *standAsync) {
	switch {
	case a.stale && !s.takeMovedHead:
		a.status, a.message = "failed", headModified
		return
	case s.failGroupCall && slices.Contains(a.layers, 2):
		a.status, a.message = "failed", "The stand-in failed the group's request."
		return
	case a.queue && !s.takeQueue:
		a.status, a.message = "failed", probeQueueRefusal
		return
	case !a.squash && !s.takeNoMethod:
		a.status, a.message = "failed", mergeCommitRefusal
		return
	}
	for _, n := range a.layers {
		if !s.appPassed(s.prs[n].head) && !s.takeUnchecked {
			a.status, a.message = "failed", probeRefusal
			return
		}
		if !s.approved(n) {
			a.status, a.message = "failed", approvalRefusal
			return
		}
	}
	for _, n := range a.layers {
		s.land(n, a.squash)
	}
	a.status, a.message = "merged", "Pull request was merged."
}

func (s *stackStandIn) handler() http.HandlerFunc {
	t := s.t
	rules := s.rules
	if rules == nil {
		rules = readFixture[map[string]any](t, "github-stack", "pass")["main_rules"]
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		auth := r.Header.Get("Authorization")
		review := r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reviews")
		if auth == "Bearer "+standReviewToken && !review {
			t.Errorf("the reviewer token reached %s %s", r.Method, r.URL.Path)
		}
		if bot := strings.HasSuffix(r.URL.Path, "/check-runs") || strings.HasSuffix(r.URL.Path, "/merge") || strings.HasSuffix(r.URL.Path, "/merge-async"); auth == "Bearer "+standAuthorToken && bot && r.Method != http.MethodGet {
			t.Errorf("the author token reached the bot's write %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		answer := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		number := func() int {
			n, _ := strconv.Atoi(parts[1])
			return n
		}
		switch {
		case path == "":
			answer(http.StatusOK, map[string]any{"id": 4242, "full_name": cmp.Or(s.fullName, "acme/spike"), "default_branch": "main"})
		case path == "/rules/branches/main":
			answer(http.StatusOK, rules)
		case path == "/git/ref/heads/main":
			answer(http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": s.main, "type": "commit"}})
		case path == "/git/trees":
			paths := slices.Clone(s.trees[body["base_tree"].(string)])
			for _, entry := range body["tree"].([]any) {
				paths = append(paths, entry.(map[string]any)["path"].(string))
			}
			answer(http.StatusCreated, map[string]string{"sha": s.treeOf(paths)})
		case path == "/git/commits":
			var parents []string
			for _, p := range body["parents"].([]any) {
				parents = append(parents, p.(string))
			}
			answer(http.StatusCreated, map[string]string{"sha": s.commit(body["tree"].(string), parents...)})
		case strings.HasPrefix(path, "/git/commits/"):
			sha := strings.TrimPrefix(path, "/git/commits/")
			commit, ok := s.commits[sha]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			parents := []map[string]string{}
			for _, p := range commit.parents {
				parents = append(parents, map[string]string{"sha": p})
			}
			answer(http.StatusOK, map[string]any{"sha": sha, "tree": map[string]string{"sha": commit.tree}, "parents": parents})
		case path == "/git/refs":
			s.branches[strings.TrimPrefix(body["ref"].(string), "refs/heads/")] = body["sha"].(string)
			answer(http.StatusCreated, map[string]any{"ref": body["ref"], "object": map[string]any{"sha": body["sha"]}})
		case strings.HasPrefix(path, "/git/refs/heads/") && r.Method == http.MethodPatch:
			branch := strings.TrimPrefix(path, "/git/refs/heads/")
			sha := body["sha"].(string)
			s.branches[branch] = sha
			for _, pr := range s.prs {
				if pr.branch != branch {
					continue
				}
				pr.heads = append(pr.heads, sha)
				if s.lagHead > 0 {
					pr.pending, pr.lag = sha, s.lagHead
				} else {
					pr.head = sha
				}
			}
			answer(http.StatusOK, map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"sha": sha}})
		case path == "/pulls" && r.Method == http.MethodPost:
			n := len(s.prs) + 1
			head := body["head"].(string)
			s.prs[n] = &standPR{branch: head, base: body["base"].(string), head: s.branches[head], heads: []string{s.branches[head]}, author: standLogin(auth)}
			answer(http.StatusCreated, map[string]any{"number": n, "user": map[string]string{"login": standLogin(auth)}})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "reviews" && r.Method == http.MethodPost:
			n := number()
			login := standLogin(auth)
			if login == "" || login == s.prs[n].author {
				answer(http.StatusUnprocessableEntity, map[string]any{"message": "Unprocessable Entity", "errors": []string{"Review " + ownApproval}, "status": "422"})
				return
			}
			if auth != "Bearer "+standReviewToken {
				t.Errorf("an approval of #%d was sent without the reviewer token", n)
			}
			commit, _ := body["commit_id"].(string)
			state := map[any]string{"APPROVE": "APPROVED"}[body["event"]]
			s.reviews[n] = append(s.reviews[n], standReview{login: login, commit: commit, state: state, at: len(s.requests)})
			answer(http.StatusOK, map[string]any{"id": 7000 + len(s.requests), "user": map[string]any{"login": login, "type": "Bot"}, "state": state, "commit_id": commit, "submitted_at": time.Now().UTC().Truncate(time.Second)})
		case path == "/stacks" && r.Method == http.MethodPost:
			var layers []int
			for _, n := range body["pull_requests"].([]any) {
				layers = append(layers, int(n.(float64)))
			}
			for i, n := range layers {
				want := "main"
				if i > 0 {
					want = s.prs[layers[i-1]].branch
				}
				if s.prs[n].base != want {
					answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
					return
				}
			}
			id := 42 + len(s.stacks)
			s.stacks[id] = layers
			answer(http.StatusCreated, map[string]any{"number": id, "base": map[string]string{"ref": "main"}, "open": true})
		case len(parts) == 2 && parts[0] == "stacks" && r.Method == http.MethodGet:
			layers := s.stacks[number()]
			open := slices.ContainsFunc(layers, func(n int) bool { return s.prs[n].merged == nil })
			answer(http.StatusOK, map[string]any{"number": number(), "base": map[string]string{"ref": "main"}, "open": open})
		case len(parts) == 2 && parts[0] == "pulls" && r.Method == http.MethodGet:
			n := number()
			pr := s.prs[n]
			if pr.pending != "" {
				if pr.lag > 0 {
					pr.lag--
				} else {
					pr.head, pr.pending = pr.pending, ""
				}
			}
			// Under API version 2022-11-28 an open pull request's merge_commit_sha is its test merge.
			read := map[string]any{"number": n, "node_id": fmt.Sprintf("PR_%d", n), "user": map[string]string{"login": pr.author}, "state": "open", "head": map[string]string{"sha": pr.head}, "base": map[string]string{"ref": pr.base}, "created_at": time.Now().UTC(), "merged_at": pr.merged, "merge_commit_sha": fmt.Sprintf("test-merge-%d", n), "merged_by": nil}
			if pr.merged != nil {
				read["state"], read["merge_commit_sha"], read["merged_by"] = "closed", pr.mergeCommit, map[string]string{"login": standBot}
			}
			if id, layers, i := s.stackOf(n); i >= 0 && n != s.noStack {
				read["stack"] = map[string]any{"id": 5414000 + id, "number": id, "position": i + 1, "size": len(layers), "base": map[string]string{"ref": "main"}}
			}
			answer(http.StatusOK, read)
		case path == "/check-runs" && r.Method == http.MethodPost:
			sha := body["head_sha"].(string)
			id := len(s.checkApps) + 1
			s.checkApps[id] = queueWriterAppID
			if body["name"] == "merge-bot" {
				s.checks[sha] = append(s.checks[sha], standCheck{app: queueWriterAppID, conclusion: body["conclusion"].(string), at: len(s.requests)})
			}
			at, _ := time.Parse(time.RFC3339Nano, body["completed_at"].(string))
			answer(http.StatusCreated, map[string]any{"id": id, "name": body["name"], "head_sha": sha, "status": "completed", "conclusion": body["conclusion"], "completed_at": at.Truncate(time.Second), "app": map[string]any{"id": queueWriterAppID, "slug": "legion-implementer"}})
		case len(parts) == 2 && parts[0] == "check-runs" && r.Method == http.MethodGet:
			app, ok := s.checkApps[number()]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			answer(http.StatusOK, map[string]any{"id": number(), "name": "merge-bot", "app": map[string]any{"id": app, "slug": "legion-implementer"}})
		case strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
			answer(http.StatusOK, map[string]any{"total_count": 0, "check_runs": []any{}})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge-async" && r.Method == http.MethodPut:
			n := number()
			body["number"] = n
			s.asyncCalls = append(s.asyncCalls, body)
			_, layers, i := s.stackOf(n)
			if i < 0 {
				answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
				return
			}
			stale := body["sha"] != s.prs[n].head
			method, _ := body["merge_method"].(string)
			action, _ := body["merge_action"].(string)
			uuid := fmt.Sprintf("uuid-%d", len(s.asyncs))
			s.asyncs[uuid] = &standAsync{layers: slices.Clone(layers[:i+1]), squash: method == "squash", queue: action == "merge_queue", stale: stale, status: "pending", message: "Merge request enqueued."}
			answer(http.StatusAccepted, map[string]any{"status": "pending", "details": map[string]any{"message": "Merge request enqueued.", "uuid": uuid, "merge_method": cmp.Or(method, "default"), "merge_action": cmp.Or(action, "default"), "expected_head_sha": body["sha"], "bypass_rules": false}})
		case len(parts) == 4 && parts[0] == "pulls" && parts[2] == "merge-async":
			a, ok := s.asyncs[parts[3]]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			if a.status == "pending" {
				if a.reads++; a.reads >= 2 {
					s.resolve(a)
				}
			}
			details := map[string]any{"message": a.message}
			if a.status == "merged" {
				details["sha"] = s.main
			}
			answer(http.StatusOK, map[string]any{"status": a.status, "details": details})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge" && r.Method == http.MethodPut:
			n := number()
			pr := s.prs[n]
			switch {
			case n == 1 && s.refusePlain:
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + probeRefusal + "\n\n", "status": "405"})
			case body["sha"] != pr.head:
				answer(http.StatusConflict, map[string]string{"message": headModified})
			case body["merge_method"] != "squash":
				answer(http.StatusMethodNotAllowed, map[string]string{"message": mergeCommitRefusal})
			case !s.appPassed(pr.head):
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + probeRefusal + "\n\n", "status": "405"})
			case !s.approved(n):
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + approvalRefusal + "\n\n", "status": "405"})
			default:
				s.land(n, true)
				answer(http.StatusOK, map[string]any{"sha": s.main, "merged": true, "message": "Pull Request successfully merged"})
				if n == 1 && s.moveMainAfterPlain {
					s.main = s.commit(s.treeOf(append(slices.Clone(s.trees[s.commits[s.main].tree]), "elsewhere/landed.txt")), s.main)
				}
			}
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
		}
	}
}

// runStackAgainst runs github-stack live against s with args added, then replays its record with
// the same flags, and answers the live exit, its output and the replay's exit.
func runStackAgainst(t *testing.T, s *stackStandIn, args ...string) (int, string, int) {
	t.Helper()
	fastGroupsBounds(t, cmp.Or(s.checksWait, 30*time.Second))
	server := httptest.NewServer(s.handler())
	defer server.Close()
	t.Setenv("GH_TOKEN", standToken)
	t.Setenv("GH_REVIEW_TOKEN", s.reviewToken)
	t.Setenv("GH_AUTHOR_TOKEN", s.authorToken)
	record := filepath.Join(t.TempDir(), "stack.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"github-stack", "--repo", "acme/spike", "--github-api", server.URL, "--record", record}, args...), &stdout, &stderr)
	out := stdout.String() + stderr.String()
	// Neither token may reach the record.
	b, err := os.ReadFile(record)
	if err != nil {
		t.Errorf("the run wrote no record: %v", err)
	}
	for _, token := range []string{standToken, standReviewToken, standAuthorToken} {
		if bytes.Contains(b, []byte(token)) {
			t.Errorf("the record holds the token %q", token)
		}
	}
	stdout.Reset()
	stderr.Reset()
	replay := run(t.Context(), append([]string{"github-stack", "--from-file", record}, args...), &stdout, &stderr)
	return code, out, replay
}

// merged answers the pull requests of s that merged, in number order.
func (s *stackStandIn) merged() []int {
	var out []int
	for n := 1; n <= len(s.prs); n++ {
		if s.prs[n].merged != nil {
			out = append(out, n)
		}
	}
	return out
}

// The live run makes the group's plain pull request #1 and stack #42 (#2 to #4), then one stack per
// negative case: no-merge-method #5 and #6, lower-layer-unchecked #7 and #8, merge-queue-action #9
// and #10, moved-head #11 and #12.
func TestGithubStackStandIn(t *testing.T) {
	t.Run("the group lands, and GitHub refuses each negative case", func(t *testing.T) {
		s := newStackStandIn(t)
		s.lagHead = 2
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 || len(s.prs) != 12 {
			t.Fatalf("live exit %d, replay exit %d, %d pull requests, want 12: %s", code, replay, len(s.prs), out)
		}
		parent := "base"
		for n := 1; n <= 4; n++ {
			pr := s.prs[n]
			if pr.merged == nil || !slices.Equal(s.commits[pr.mergeCommit].parents, []string{parent}) {
				t.Fatalf("#%d merged %v as %s with parents %v, want one parent %s", n, pr.merged, pr.mergeCommit, s.commits[pr.mergeCommit].parents, parent)
			}
			parent = pr.mergeCommit
		}
		if !slices.Equal(s.merged(), []int{1, 2, 3, 4}) {
			t.Errorf("merged %v; want only the group", s.merged())
		}
		var calls []string
		for _, call := range s.asyncCalls {
			calls = append(calls, fmt.Sprintf("#%v %v %v", call["number"], call["merge_method"], call["merge_action"]))
		}
		if want := []string{"#4 squash <nil>", "#6 <nil> <nil>", "#8 squash <nil>", "#10 squash merge_queue", "#12 squash <nil>"}; !slices.Equal(calls, want) {
			t.Fatalf("merge-async calls %v, want %v", calls, want)
		}
		if s.asyncCalls[4]["sha"] == s.prs[12].head {
			t.Errorf("moved-head called at the moved head %v", s.prs[12].head)
		}
		for _, request := range s.requests {
			if strings.HasSuffix(request, "/unstack") {
				t.Errorf("the run unstacked: %s", request)
			}
		}
		// No success stands: each head of a refused case that holds the App's success gets failure.
		for n := 5; n <= 12; n++ {
			if s.appPassed(s.prs[n].head) {
				t.Errorf("#%d's head %s still holds the App's merge-bot success", n, s.prs[n].head)
			}
		}
		if !slices.ContainsFunc(s.checks[s.prs[12].head], func(c standCheck) bool { return c.conclusion == "success" }) {
			t.Errorf("moved-head posted no success on its moved head %s", s.prs[12].head)
		}
		// Every head each pull request held has the approver's approval, sent before the App's
		// first merge-bot success at that head.
		for n := 1; n <= 12; n++ {
			for _, head := range s.prs[n].heads {
				first := slices.IndexFunc(s.checks[head], func(c standCheck) bool { return c.conclusion == "success" })
				approval := slices.IndexFunc(s.reviews[n], func(r standReview) bool {
					return r.login == standBot && r.state == "APPROVED" && r.commit == head
				})
				switch {
				case approval < 0:
					t.Errorf("#%d has no approval by %s at its head %s", n, standBot, head)
				case first >= 0 && s.reviews[n][approval].at > s.checks[head][first].at:
					t.Errorf("#%d's approval at %s came after the App's merge-bot success there", n, head)
				}
			}
		}
		if len(s.prs[12].heads) != 2 {
			t.Errorf("moved-head's top layer held heads %v, want its tested head and one moved head", s.prs[12].heads)
		}
		for n := 1; n <= 12; n++ {
			if s.prs[n].author != standAuthor {
				t.Errorf("#%d was opened by %q, not the author token's %s", n, s.prs[n].author, standAuthor)
			}
		}
	})
	for _, tc := range []struct {
		name  string
		take  func(*stackStandIn)
		fault string
	}{
		{"GitHub merging a call with no merge method", func(s *stackStandIn) { s.takeNoMethod = true }, "no-merge-method left a merge commit on main"},
		{"GitHub merging a stack whose lower layer lacks merge-bot", func(s *stackStandIn) { s.takeUnchecked = true }, "lower-layer-unchecked: layer #7 merged"},
		{"GitHub merging the merge_queue action", func(s *stackStandIn) { s.takeQueue = true }, "merge-queue-action: layer #9 merged"},
		{"GitHub merging a moved head", func(s *stackStandIn) { s.takeMovedHead = true }, "moved-head: layer #11 merged"},
	} {
		t.Run(tc.name+" fails the check", func(t *testing.T) {
			s := newStackStandIn(t)
			tc.take(s)
			code, out, replay := runStackAgainst(t, s)
			if code != 1 || replay != 1 || !strings.Contains(out, tc.fault) {
				t.Fatalf("live exit %d, replay exit %d, want 1 naming %q: %s", code, replay, tc.fault, out)
			}
		})
	}
	t.Run("main's rules that allow merge commits refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 0, "parameters").(map[string]any)["allowed_merge_methods"] = []any{"merge", "squash"}
		s.rules = rules
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "squash as their one merge method") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("a layer without a stack object stops the run before any post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.noStack = 3
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.asyncCalls) != 0 || !strings.Contains(out, "stack object") {
			t.Fatalf("live exit %d, posts on %v, merge-async calls %v: %s", code, s.checks, s.asyncCalls, out)
		}
	})
	t.Run("approvals that GitHub does not count leave every merge refused, and the check fails", func(t *testing.T) {
		s := newStackStandIn(t)
		s.ignoreReviews = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || len(s.merged()) != 0 || !strings.Contains(out, "GitHub refused the plain merge of #1") || !strings.Contains(out, approvalRefusal) {
			t.Fatalf("live exit %d, replay exit %d, merged %v: %s", code, replay, s.merged(), out)
		}
	})
	t.Run("with no author token the run refuses before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		s.authorToken = ""
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "GH_AUTHOR_TOKEN") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("pull requests opened with the bot's token get no approval GitHub takes, and the run stops before its first post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.authorToken = standToken
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.merged()) != 0 || !strings.Contains(out, ownApproval) {
			t.Fatalf("live exit %d, posts on %v, merged %v: %s", code, s.checks, s.merged(), out)
		}
	})
	t.Run("with no reviewer token the run refuses before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		s.reviewToken = ""
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "GH_REVIEW_TOKEN") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("an approval sent with the author's token is refused, and the run stops before its first post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.reviewToken = standAuthorToken
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.merged()) != 0 || !strings.Contains(out, ownApproval) {
			t.Fatalf("live exit %d, posts on %v, merged %v: %s", code, s.checks, s.merged(), out)
		}
	})
	t.Run("main moving after the plain merge stops the run before any layer post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.moveMainAfterPlain = true
		code, out, _ := runStackAgainst(t, s)
		layerPosts := 0
		for n := 2; n <= 4; n++ {
			layerPosts += len(s.checks[s.prs[n].head])
		}
		if code != 3 || layerPosts != 0 || len(s.asyncCalls) != 0 || !strings.Contains(out, "main is ") {
			t.Fatalf("live exit %d, %d layer posts, merge-async calls %v: %s", code, layerPosts, s.asyncCalls, out)
		}
	})
	t.Run("a refused plain merge leaves merge-bot failure on its head", func(t *testing.T) {
		s := newStackStandIn(t)
		s.refusePlain = true
		code, out, replay := runStackAgainst(t, s)
		checks := s.checks[s.prs[1].head]
		if code != 1 || replay != 1 || len(checks) < 2 || checks[len(checks)-1].conclusion != "failure" || !strings.Contains(out, "GitHub refused the plain merge of #1") {
			t.Fatalf("live exit %d, replay exit %d, checks on #1's head %v: %s", code, replay, checks, out)
		}
	})
	t.Run("a group request GitHub fails leaves merge-bot failure on every layer's head", func(t *testing.T) {
		s := newStackStandIn(t)
		s.failGroupCall = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "the group's merge request reads failed") {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		for n := 2; n <= 4; n++ {
			if checks := s.checks[s.prs[n].head]; len(checks) < 2 || checks[len(checks)-1].conclusion != "failure" {
				t.Errorf("checks on #%d's head %v; want the App's success, then its failure", n, checks)
			}
		}
	})
	t.Run("a required check that never passes stops the run before any post", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		required := stackValue(rules, 1, "parameters").(map[string]any)
		required["required_status_checks"] = append(required["required_status_checks"].([]any), map[string]any{"context": "pr-title", "integration_id": 15368})
		s.rules, s.checksWait = rules, 300*time.Millisecond
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || !strings.Contains(out, "pr-title") {
			t.Fatalf("live exit %d, posts on %v: %s", code, s.checks, out)
		}
	})
	t.Run("GitHub landing a tree other than the staging tree fails the check", func(t *testing.T) {
		s := newStackStandIn(t)
		s.wrongTree = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "not the staging tree") {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
	})
	// GitHub answers a renamed repository's old name with the repository it now names, and re-sends
	// a write there, so the run must refuse by the name GitHub answers before it reads anything else.
	for _, tc := range []struct{ label, name, refusal string }{
		{"the production repository", "cybermonklabs/legion", "the production repository is refused"},
		{"another repository", "acme/renamed", "name the scratch repository as GitHub does"},
	} {
		t.Run("a --repo that GitHub answers as "+tc.label+" is refused before any other request", func(t *testing.T) {
			s := newStackStandIn(t)
			s.fullName = tc.name
			code, out, _ := runStackAgainst(t, s)
			if code != 3 || !strings.Contains(out, tc.refusal) || !slices.Equal(s.requests, []string{"GET /repos/acme/spike"}) {
				t.Fatalf("live exit %d, requests %v: %s", code, s.requests, out)
			}
		})
	}
}
