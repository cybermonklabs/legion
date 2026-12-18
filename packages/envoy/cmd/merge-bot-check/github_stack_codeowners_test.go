package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// stackRunPaths are a two-layer run's files as its record names them: under one
// merge-bot-stack-<nonce>/, the group's plain pull request and layers, each negative case's two
// layers, and moved-head's moved file.
var stackRunPaths = []any{
	"merge-bot-stack-0123456789abcdef/group/plain.txt",
	"merge-bot-stack-0123456789abcdef/group/layer-1.txt",
	"merge-bot-stack-0123456789abcdef/group/layer-2.txt",
	"merge-bot-stack-0123456789abcdef/no-merge-method/layer-1.txt",
	"merge-bot-stack-0123456789abcdef/no-merge-method/layer-2.txt",
	"merge-bot-stack-0123456789abcdef/lower-layer-unchecked/layer-1.txt",
	"merge-bot-stack-0123456789abcdef/lower-layer-unchecked/layer-2.txt",
	"merge-bot-stack-0123456789abcdef/moved-head/layer-1.txt",
	"merge-bot-stack-0123456789abcdef/moved-head/layer-2.txt",
	"merge-bot-stack-0123456789abcdef/moved-head/moved.txt",
}

// ownersFile is one place's answer to the run's read of CODEOWNERS: its HTTP status, and its text
// when GitHub found it.
func ownersFile(path string, status int, text string) map[string]any {
	file := map[string]any{"path": path, "http_status": status}
	if status == 200 {
		file["text"] = text
	}
	return file
}

// noOwnersFile is a place where GitHub found no CODEOWNERS.
func noOwnersFile(path string) map[string]any { return ownersFile(path, 404, "") }

// requireCodeOwners makes pass.json's pull_request rule require a code owner's review, as ruleset
// 12331919 does, and gives the record a read of CODEOWNERS at its tested main that names paths and
// holds files.
func requireCodeOwners(r map[string]any, paths []any, files ...map[string]any) {
	stackSet(r, true, "main_rules", 0, "parameters", "require_code_owner_review")
	list := make([]any, len(files))
	for i, file := range files {
		list[i] = file
	}
	stackSet(r, map[string]any{"main": "9e912699fe48a2cd47264225fed164d082ba2d2b", "paths": paths, "files": list}, "code_owners")
}

// replayChangedPass replays pass.json after change, with the probe's --layers.
func replayChangedPass(t *testing.T, change func(map[string]any), code int, names ...string) {
	t.Helper()
	r := readFixture[map[string]any](t, "github-stack", "pass")
	change(r)
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "changed.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	checkStackReplay(t, path, stackReplayFlags, code, names...)
}

// A code owner is a user or a team, never an App, so when main's rules require a code owner's
// review the run's files must have none: App 5341240's approval cannot be a code owner's. GitHub
// applies the first CODEOWNERS it finds in .github/, the root and docs/.
func TestGithubStackCodeOwnersFromChangedPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(r map[string]any)
		code   int
		names  []string
	}{
		{"code owners required, and no CODEOWNERS in any of GitHub's three places", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, noOwnersFile(".github/CODEOWNERS"), noOwnersFile("CODEOWNERS"), noOwnersFile("docs/CODEOWNERS"))
		}, 0, nil},
		{"code owners required, and no read of CODEOWNERS", func(r map[string]any) {
			stackSet(r, true, "main_rules", 0, "parameters", "require_code_owner_review")
		}, 3, []string{"main's rules require a code owner's review (ruleset 28951581), and the record holds no read of CODEOWNERS"}},
		{"a CODEOWNERS whose patterns miss the run's files", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, noOwnersFile(".github/CODEOWNERS"), noOwnersFile("CODEOWNERS"),
				ownersFile("docs/CODEOWNERS", 200, "# Docs and Go code.\n/docs/ @acme/docs\n*.go @acme/go # not the run's\n\nskills/ @acme/skills\n"))
		}, 0, nil},
		{"a CODEOWNERS whose * owns every file", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, ownersFile(".github/CODEOWNERS", 200, "*       @acme/owners\n"))
		}, 3, []string{`.github/CODEOWNERS line 1 gives merge-bot-stack-0123456789abcdef/group/plain.txt a code owner (pattern "*")`, "App 5341240's approval is not one"}},
		{"a CODEOWNERS pattern that names the run's prefix", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, noOwnersFile(".github/CODEOWNERS"),
				ownersFile("CODEOWNERS", 200, "/docs/ @acme/docs\nmerge-bot-stack-*/ @acme/owners\n"))
		}, 3, []string{`CODEOWNERS line 2 gives merge-bot-stack-0123456789abcdef/group/plain.txt a code owner (pattern "merge-bot-stack-*/")`}},
		{"the first CODEOWNERS found decides: .github's misses the run's files, the root's owns every file", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, ownersFile(".github/CODEOWNERS", 200, "/docs/ @acme/docs\n"), ownersFile("CODEOWNERS", 200, "* @acme/owners\n"))
		}, 0, nil},
		{"code owners not required, so a CODEOWNERS that owns every file is not judged", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, ownersFile(".github/CODEOWNERS", 200, "* @acme/owners\n"))
			stackSet(r, false, "main_rules", 0, "parameters", "require_code_owner_review")
		}, 0, nil},
		{"an unreadable CODEOWNERS", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, ownersFile(".github/CODEOWNERS", 403, ""))
		}, 3, []string{".github/CODEOWNERS on main is unreadable (HTTP 403)"}},
		{"a CODEOWNERS found with no text the run could read", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, map[string]any{"path": ".github/CODEOWNERS", "http_status": 200})
		}, 3, []string{".github/CODEOWNERS on main is unreadable (HTTP 200)"}},
		{"a CODEOWNERS place left unread", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, noOwnersFile(".github/CODEOWNERS"))
		}, 3, []string{"the read of CODEOWNERS stops before CODEOWNERS"}},
		{"a CODEOWNERS place read out of GitHub's order", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, noOwnersFile("CODEOWNERS"), noOwnersFile(".github/CODEOWNERS"), noOwnersFile("docs/CODEOWNERS"))
		}, 3, []string{"the read of CODEOWNERS stops before .github/CODEOWNERS"}},
		{"a read of CODEOWNERS that names none of the run's files", func(r map[string]any) {
			requireCodeOwners(r, []any{}, noOwnersFile(".github/CODEOWNERS"), noOwnersFile("CODEOWNERS"), noOwnersFile("docs/CODEOWNERS"))
		}, 3, []string{"the read of CODEOWNERS names none of the run's files"}},
		{"a later line with no owner leaves the run's files unowned", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, ownersFile(".github/CODEOWNERS", 200, "* @acme/owners\n/merge-bot-stack-*/\n"))
		}, 0, nil},
		{"a later line with an owner owns them again", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, ownersFile(".github/CODEOWNERS", 200, "/merge-bot-stack-*/\n*.txt @acme/text\n"))
		}, 3, []string{`.github/CODEOWNERS line 2 gives`, `(pattern "*.txt")`}},
		{"a line whose owners are only an inline comment owns nothing", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, ownersFile(".github/CODEOWNERS", 200, "* #@acme/owners\n"))
		}, 0, nil},
		{"a comment that names * owns nothing", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, ownersFile(".github/CODEOWNERS", 200, "# * @acme/owners\n"))
		}, 0, nil},
		{"a comment line owns nothing, even one that would match as a pattern", func(r map[string]any) {
			requireCodeOwners(r, []any{"docs/#notes.md"}, ownersFile(".github/CODEOWNERS", 200, "#notes.md @acme/owners\n"))
		}, 0, nil},
		{"a pattern that owns only moved-head's files", func(r map[string]any) {
			requireCodeOwners(r, stackRunPaths, ownersFile(".github/CODEOWNERS", 200, "/merge-bot-stack-*/moved-head/ @acme/owners\n"))
		}, 3, []string{`.github/CODEOWNERS line 1 gives merge-bot-stack-0123456789abcdef/moved-head/layer-1.txt a code owner (pattern "/merge-bot-stack-*/moved-head/")`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			replayChangedPass(t, tc.change, tc.code, tc.names...)
		})
	}
}

// GitHub's CODEOWNERS matching, case by case: the examples its documentation ("About code owners")
// gives, the gitignore rules it keeps, the three it says do not work (negation, character ranges and
// escapes), and patterns aimed at the run's files. Each is a CODEOWNERS of one owned line, judged
// against one path.
func TestGithubStackCodeOwnersMatchAsGitHubDocuments(t *testing.T) {
	t.Parallel()
	const run = "merge-bot-stack-0123456789abcdef/group/plain.txt"
	for _, tc := range []struct {
		pattern, path string
		owned         bool
	}{
		{"*", run, true},
		{"/", run, true},
		{"**", run, true},
		{"/**", run, true},
		{"*.txt", run, true},
		{"*.js", "src/deep/app.js", true},
		{"*.js", "src/deep/app.ts", false},
		{"/build/logs/", "build/logs/today/run.log", true},
		{"/build/logs/", "src/build/logs/run.log", false},
		{"docs/*", "docs/getting-started.md", true},
		{"docs/*", "docs/build-app/troubleshooting.md", false},
		{"docs/*", "src/docs/getting-started.md", false},
		{"apps/", "deep/apps/main.go", true},
		{"apps/", "apps", false},
		{"/docs/", "docs/build-app/troubleshooting.md", true},
		{"/docs/", "src/docs/readme.md", false},
		{"**/logs", "deeply/nested/logs/run.log", true},
		{"**/logs", "logs/run.log", true},
		{"/apps/github", "apps/github/main.go", true},
		{"/apps/github", "apps/github", true},
		{"/apps/github", "apps/githubber/main.go", false},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"a/**/b", "a/x/c", false},
		{"docs/**", "docs/build-app/troubleshooting.md", true},
		{"docs/**", "docs", false},
		{"layer-?.txt", "merge-bot-stack-0123456789abcdef/group/layer-1.txt", true},
		{"layer-?.txt", "merge-bot-stack-0123456789abcdef/group/layer-10.txt", false},
		{"merge-bot-stack-*/", run, true},
		{"/merge-bot-stack-*", run, true},
		{"merge-bot-stack-0123456789abcdef/group/plain.txt", run, true},
		{"/merge-bot-stack-*/*", run, false},
		{"group/plain.txt", run, false},
		{"plain.txt", run, true},
		{"Merge-bot-stack-*/", run, false},
		{"!merge-bot-stack-*/", run, false},
		{"[m]erge-bot-stack-*/", run, false},
		{`\merge-bot-stack-*/`, run, false},
		{"merge-bot-stack-0123456789abcdef.txt", run, false},
	} {
		t.Run(tc.pattern+" on "+tc.path, func(t *testing.T) {
			t.Parallel()
			change := func(r map[string]any) {
				requireCodeOwners(r, []any{tc.path}, ownersFile(".github/CODEOWNERS", 200, tc.pattern+" @acme/owners\n"))
			}
			if tc.owned {
				replayChangedPass(t, change, 3, ".github/CODEOWNERS line 1 gives "+tc.path+" a code owner (pattern \""+tc.pattern+"\")")
			} else {
				replayChangedPass(t, change, 0)
			}
		})
	}
}

// A recording keeps the rule that asked for the read and what the run read, so its replay judges
// CODEOWNERS again.
func TestGithubStackCodeOwnersReadCanBeRecordedAgain(t *testing.T) {
	t.Parallel()
	r := readFixture[map[string]any](t, "github-stack", "pass")
	requireCodeOwners(r, stackRunPaths, noOwnersFile(".github/CODEOWNERS"), ownersFile("CODEOWNERS", 200, "/docs/ @acme/docs\n"))
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	input, path := filepath.Join(dir, "input.json"), filepath.Join(dir, "record.json")
	if err := os.WriteFile(input, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), append([]string{"github-stack", "--from-file", input, "--record", path}, stackReplayFlags...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit=%d: %s", code, &stderr)
	}
	if b, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"require_code_owner_review": true`, `"code_owners"`, `"main": "9e912699fe48a2cd47264225fed164d082ba2d2b"`, `"paths"`, `"http_status": 404`, `"text": "/docs/ @acme/docs\n"`} {
		if !bytes.Contains(b, []byte(key)) {
			t.Errorf("recording lacks %s", key)
		}
	}
}
