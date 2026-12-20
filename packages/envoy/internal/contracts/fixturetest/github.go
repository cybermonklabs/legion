// Package fixturetest builds deterministic test scenarios from authoritative webhook examples.
// It is used only by tests. Recorded bodies are never rewritten; overrides below describe the
// repository, routing edge or CI ordering that a consumer test needs.
package fixturetest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type object = map[string]any

// Github returns the fixture body named by name, or a named consumer scenario built from a
// recorded body. Literal fixtures include the reduced provider examples used by identity tests.
func Github(t testing.TB, root, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, name+".json"))
	if err == nil {
		return raw
	}
	if strings.HasPrefix(name, "recorded/") || !os.IsNotExist(err) {
		t.Fatal(err)
	}
	capture, change := scenario(name)
	raw, err = os.ReadFile(filepath.Join(root, "recorded", capture+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var body object
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	change(body)
	raw, err = json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func repository(owner, name string) object {
	return object{"name": name, "full_name": owner + "/" + name, "owner": object{"login": owner}}
}
func obj(body object, key string) object {
	value, _ := body[key].(object)
	if value == nil {
		value = object{}
		body[key] = value
	}
	return value
}
func set(dst, values object) {
	for key, value := range values {
		dst[key] = value
	}
}
func scenario(name string) (string, func(object)) {
	// These three PR scenarios preserve the head sequence the settlement/consumer tests assert.
	switch name {
	case "pull-request-opened", "pull-request-opened-dotted-repository", "pull-request-synchronize", "pull-request-closed-merged":
		action, head, body, updated := "opened", strings.Repeat("1", 40), "Exercise the listener with public fixture data.", "2026-09-07T03:00:00Z"
		if name == "pull-request-synchronize" {
			action, head, body, updated = "synchronize", strings.Repeat("2", 40), "Exercise the listener with a new head.", "2026-09-07T03:05:00Z"
		}
		if name == "pull-request-closed-merged" {
			action, head, body, updated = "closed", strings.Repeat("2", 40), "Exercise the listener with a merged close.", "2026-09-07T03:10:00Z"
		}
		return "pull_request-" + action, func(e object) {
			repo := "example-repo"
			if name == "pull-request-opened-dotted-repository" {
				repo = "example.repo"
			}
			e["repository"] = repository("example-org", repo)
			e["sender"] = object{"login": "octocat", "type": "User"}
			e["number"] = 42
			p := obj(e, "pull_request")
			set(p, object{"number": 42, "title": "Add local acceptance driver", "body": body, "html_url": "https://example.invalid/example-org/" + repo + "/pull/42", "head": object{"sha": head, "ref": "acceptance-driver", "repo": object{"full_name": "example-org/" + repo}}, "base": object{"ref": "main"}, "state": "open", "draft": false, "merged": false, "merge_commit_sha": "", "merged_at": nil, "merged_by": nil, "updated_at": updated})
			obj(p, "user")["login"] = "octocat"
			delete(p, "stack")
			if action == "synchronize" {
				e["before"] = strings.Repeat("1", 40)
				e["after"] = head
			}
			if action == "closed" {
				set(p, object{"state": "closed", "merged": true, "merge_commit_sha": strings.Repeat("3", 40), "merged_by": object{"login": "octocat"}})
			}
		}
	case "pull-request-dequeued":
		// A pull request that left the merge queue by merging, with GitHub's reason for it.
		return "pull_request-dequeued", func(e object) {
			e["repository"] = repository("example-org", "example-repo")
			e["sender"] = object{"login": "octocat", "type": "User"}
			e["number"] = 42
			e["reason"] = "MERGE"
			p := obj(e, "pull_request")
			set(p, object{"number": 42, "title": "Add local acceptance driver", "body": nil, "html_url": "https://example.invalid/example-org/example-repo/pull/42", "head": object{"sha": strings.Repeat("2", 40), "ref": "acceptance-driver", "repo": object{"full_name": "example-org/example-repo"}}, "base": object{"ref": "main"}, "state": "closed", "draft": false, "merged": true, "merged_at": "2026-09-07T03:10:00Z", "merge_commit_sha": strings.Repeat("3", 40), "merged_by": object{"login": "octocat"}, "updated_at": "2026-09-07T03:10:01Z"})
			obj(p, "user")["login"] = "octocat"
			delete(p, "stack")
		}
	case "issue-comment-created", "issue-comment-edited", "issue-comment-pr-created", "issue-comment-pr-legion-footer":
		action := "created"
		if name == "issue-comment-edited" {
			action = "edited"
		}
		return "issue_comment-" + action, func(e object) {
			e["repository"] = repository("example-org", "example-repo")
			e["sender"] = object{"login": "octocat", "type": "User"}
			i, c := obj(e, "issue"), obj(e, "comment")
			set(i, object{"number": 7, "title": "Acceptance issue", "html_url": "https://example.invalid/example-org/example-repo/issues/7"})
			delete(i, "pull_request")
			text, url, author := "Please verify the local acceptance driver.", "https://example.invalid/example-org/example-repo/issues/7#issuecomment-1", "octocat"
			if action == "edited" {
				text = "Please verify the completed local acceptance driver."
			}
			if strings.Contains(name, "-pr-") {
				set(i, object{"number": 42, "title": "Add local acceptance driver", "html_url": "https://example.invalid/example-org/example-repo/pull/42", "pull_request": object{"url": "https://example.invalid/example-org/example-repo/pulls/42"}})
				text = "Please review the pull request."
				url = "https://example.invalid/example-org/example-repo/pull/42#issuecomment-42"
			}
			if name == "issue-comment-pr-legion-footer" {
				var parts []string
				for n := range 25 {
					parts = append(parts, fmt.Sprintf("(%d) This is a long status update from the Legion implementer describing the work in exhaustive detail.", n))
				}
				text = strings.Join(parts, " ") + "\n\n<!-- legion: implementer -->"
				author = "legion-bot"
				url = "https://example.invalid/example-org/example-repo/pull/42#issuecomment-777"
				e["sender"] = object{"login": author, "type": "Bot"}
			}
			set(c, object{"body": text, "html_url": url})
			obj(c, "user")["login"] = author
		}
	case "pull-request-review-submitted":
		return "pull_request_review-submitted", func(e object) {
			e["repository"] = repository("example-org", "example-repo")
			e["sender"] = object{"login": "sjawhar", "type": "User"}
			p, v := obj(e, "pull_request"), obj(e, "review")
			set(p, object{"number": 42, "title": "Add local acceptance driver", "head": object{"sha": "992c2a2249d47a1a2a6b2f3e4c5d6e7f8091a2b3", "ref": "acceptance-driver"}})
			set(v, object{"id": 555000111, "body": "Looks good, ship it.", "commit_id": "992c2a2249d47a1a2a6b2f3e4c5d6e7f8091a2b3", "html_url": "https://example.invalid/example-org/example-repo/pull/42#pullrequestreview-555000111", "state": "approved", "submitted_at": "2026-09-10T00:12:00Z"})
			obj(v, "user")["login"] = "sjawhar"
		}
	case "pull-request-review-comment-created":
		return "pull_request_review_comment-created", func(e object) {
			e["repository"] = repository("example-org", "example-repo")
			e["sender"] = object{"login": "octocat", "type": "User"}
			p, c := obj(e, "pull_request"), obj(e, "comment")
			set(p, object{"number": 42, "title": "Add local acceptance driver", "head": object{"sha": strings.Repeat("2", 40), "ref": "acceptance-driver"}})
			set(c, object{"body": "This branch condition looks inverted.", "html_url": "https://example.invalid/example-org/example-repo/pull/42#discussion_r1234567890", "path": "packages/envoy/internal/contracts/normalize.go", "line": 668, "original_line": 668})
			obj(c, "user")["login"] = "octocat"
		}
	case "push":
		return "push", func(e object) {
			e["repository"] = repository("example-org", "example-repo")
			e["deleted"] = false
			set(e, object{"ref": "refs/heads/main", "before": strings.Repeat("4", 40), "after": strings.Repeat("5", 40), "compare": "https://example.invalid/example-org/example-repo/compare/4444444...5555555", "head_commit": object{"message": "Exercise the local acceptance driver"}, "commits": []any{object{"id": strings.Repeat("5", 40), "added": []string{"docs/acceptance.md"}, "removed": []string{}, "modified": []string{"README.md"}}}, "pusher": object{"name": "octocat"}, "sender": object{"login": "octocat", "type": "User"}})
		}
	case "sub-issues-added":
		return "issues-opened", func(e object) {
			e["repository"] = repository("example-org", "example-repo")
			e["sender"] = object{"login": "octocat", "type": "User"}
			e["action"] = "sub_issue_added"
			e["parent_issue_id"] = 3216548790
			e["parent_issue"] = object{"number": 41, "title": "Parent acceptance issue", "html_url": "https://example.invalid/example-org/example-repo/issues/41", "user": object{"login": "octocat"}}
			e["sub_issue_id"] = 3216548890
			e["sub_issue"] = object{"number": 43, "title": "Child acceptance issue", "html_url": "https://example.invalid/example-org/example-repo/issues/43", "user": object{"login": "octocat"}}
			delete(e, "issue")
		}
	case "check-run-first", "check-run-second", "check-run-cancelled", "check-run-superseding", "check-run-actions-job-without-pr", "check-run-actions-job-merge-queue":
		return "check_run-completed", func(e object) { checkScenario(e, name) }
	case "check-suite-first", "check-suite-second":
		return "check_suite-completed", func(e object) {
			id, head := 1001, strings.Repeat("1", 40)
			if name == "check-suite-second" {
				id, head = 1002, strings.Repeat("2", 40)
			}
			e["repository"] = repository("example-org", "example-repo")
			s := obj(e, "check_suite")
			set(s, object{"id": id, "head_sha": head, "status": "completed", "conclusion": "success", "app": object{"id": 1}, "pull_requests": []any{object{"number": 42}}})
			delete(s, "updated_at")
		}
	case "workflow-run-with-pr", "workflow-run-without-pr", "workflow-run-completed", "workflow-run-default-branch-schedule", "workflow-run-default-branch-push", "workflow-run-other-branch-dispatch", "workflow-run-fork-pull-request":
		return "workflow_run-completed", func(e object) { workflowScenario(e, name) }
	}
	panic("unknown GitHub consumer scenario: " + name)
}
func checkScenario(e object, name string) {
	e["repository"] = repository("example-org", "example-repo")
	e["sender"] = object{"login": "octocat", "type": "User"}
	c := obj(e, "check_run")
	id, suite, head, check, conclusion, started, completed := 2001, 1001, strings.Repeat("1", 40), "build", "success", "2026-09-07T03:10:00Z", "2026-09-07T03:12:00Z"
	switch name {
	case "check-run-second":
		id, suite, head, started, completed = 2002, 1002, strings.Repeat("2", 40), "2026-09-07T03:15:00Z", "2026-09-07T03:17:00Z"
	case "check-run-cancelled":
		id, suite, head, check, conclusion, started, completed = 2005, 1002, strings.Repeat("2", 40), "integration", "cancelled", "2026-09-07T03:14:00Z", "2026-09-07T03:16:00Z"
	case "check-run-superseding":
		id, suite, head, conclusion, started, completed = 2004, 1002, strings.Repeat("2", 40), "failure", "2026-09-07T03:14:30Z", "2026-09-07T03:15:00Z"
	}
	set(c, object{"id": id, "name": check, "status": "completed", "conclusion": conclusion, "head_sha": head, "check_suite": object{"id": suite}, "app": object{"id": 1}, "pull_requests": []any{object{"number": 42}}, "started_at": started, "completed_at": completed, "html_url": fmt.Sprintf("https://example.invalid/example-org/example-repo/runs/%d", id)})
	if !strings.HasPrefix(name, "check-run-actions-job-") {
		return
	}
	id, suite, head, started, completed = 3101, 1003, strings.Repeat("4", 40), "2026-09-07T03:20:00Z", "2026-09-07T03:24:00Z"
	branch, run := "main", 3002
	if name == "check-run-actions-job-merge-queue" {
		id, suite, head, run, started, completed = 3102, 1004, strings.Repeat("6", 40), 3003, "2026-09-07T03:25:00Z", "2026-09-07T03:27:00Z"
		branch = "gh-readonly-queue/main/pr-42-" + head
	}
	url := fmt.Sprintf("https://github.com/example-org/example-repo/actions/runs/%d/job/%d", run, id)
	set(c, object{"id": id, "name": "deploy / production", "head_sha": head, "conclusion": "success", "started_at": started, "completed_at": completed, "html_url": url, "details_url": url, "check_suite": object{"id": suite, "head_branch": branch, "head_sha": head}, "app": object{"id": 15368, "slug": "github-actions"}, "pull_requests": []any{}})
	obj(e, "repository")["default_branch"] = "main"
	e["sender"] = object{"login": "github-actions[bot]", "type": "Bot"}
}

func workflowScenario(e object, name string) {
	w := obj(e, "workflow_run")
	e["action"] = "completed"
	if name == "workflow-run-with-pr" || name == "workflow-run-without-pr" {
		id, branch, head := 3002, "main", strings.Repeat("4", 40)
		prs := []any{}
		if name == "workflow-run-with-pr" {
			id, branch, head = 3001, "acceptance-driver", strings.Repeat("2", 40)
			prs = []any{object{"number": 42}}
		}
		set(w, object{"id": id, "name": "CI", "path": ".github/workflows/ci.yml", "head_branch": branch, "head_sha": head, "status": "completed", "conclusion": "success", "run_attempt": 1, "pull_requests": prs, "html_url": fmt.Sprintf("https://example.invalid/example-org/example-repo/actions/runs/%d", id)})
		for _, key := range []string{"event", "run_started_at", "updated_at", "head_repository"} {
			delete(w, key)
		}
		e["repository"] = repository("example-org", "example-repo")
		e["sender"] = object{"login": "octocat", "type": "User"}
		return
	}
	owner, repo := "cybermonklabs", "legion"
	id, title, path, event, branch, head, conclusion, started, updated := int64(46014564776), "E2E proofs", ".github/workflows/e2e.yaml", "schedule", "main", "e3cb409d2ae4c463022653a8612b80a9a029100e", "failure", "2026-11-27T14:17:20Z", "2026-11-27T14:40:41Z"
	switch name {
	case "workflow-run-default-branch-push":
		id, title, path, event, head, conclusion, started, updated = 46040978654, "Release Envoy Listener", ".github/workflows/release-envoy-listener.yaml", "push", "b45ed05c4f8599f408bb67f225778922c4c64e33", "cancelled", "2026-11-27T17:19:57Z", "2026-11-27T17:28:57Z"
	case "workflow-run-other-branch-dispatch":
		id, title, path, event, branch, head, conclusion, started, updated = 45906624721, "Dispatch browser nightly", ".github/workflows/dispatch-browser-nightly.yaml", "workflow_dispatch", "acme-1-browser-shards", "d03572cc3f9e5e8a4c5236bf89307f129904bb74", "cancelled", "2026-11-26T22:43:53Z", "2026-11-26T22:44:21Z"
	case "workflow-run-fork-pull-request":
		owner, repo = "cli", "cli"
		id, title, path, event, branch, head, conclusion, started, updated = 42749312158, "Lint", ".github/workflows/lint.yml", "pull_request", "trunk", "c4151a57d34034840748fb15977aea63e60be0af", "failure", "2026-11-10T03:25:09Z", "2026-11-10T04:11:50Z"
	case "workflow-run-completed":
		owner = "sjawhar"
		id, title, path, event, head, conclusion, started, updated = 40203304600, "Release Packages", ".github/workflows/release.yaml", "push", "d7026876b8c8cd3e34937e5dbc76d719b09a4549", "success", "2026-10-25T14:40:04Z", "2026-10-25T15:06:28Z"
	}
	repository := repository(owner, repo)
	repository["default_branch"] = branch
	if name == "workflow-run-other-branch-dispatch" {
		repository["default_branch"] = "main"
	}
	e["repository"] = repository
	set(w, object{"id": id, "name": title, "path": path, "event": event, "head_branch": branch, "head_sha": head, "status": "completed", "conclusion": conclusion, "run_attempt": 1, "run_started_at": started, "updated_at": updated, "html_url": fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d", owner, repo, id), "pull_requests": []any{}, "head_repository": object{"full_name": owner + "/" + repo}})
	if name == "workflow-run-fork-pull-request" {
		w["head_repository"] = object{"full_name": "example-fork/cli"}
	}
	if name == "workflow-run-completed" {
		delete(w, "head_repository")
	}
}
