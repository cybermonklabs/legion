package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/cleangroups"
)

// gitIn runs git in dir under an environment of the test's own and answers its trimmed output.
func gitIn(t *testing.T, dir, stdin string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append([]string{
		"HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C",
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
	}, env...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes a commit of one file on parent ("" for a root) in the bare repository dir.
func commit(t *testing.T, dir, parent, path, content string) string {
	t.Helper()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")}
	args := []string{"commit-tree", "-m", "fixture"}
	if parent != "" {
		gitIn(t, dir, "", env, "read-tree", parent)
		args = append(args, "-p", parent)
	}
	blob := gitIn(t, dir, content, env, "hash-object", "-w", "--stdin")
	gitIn(t, dir, "100644 "+blob+"\t"+path+"\n", env, "update-index", "--index-info")
	return gitIn(t, dir, "", env, append(args, gitIn(t, dir, "", env, "write-tree"))...)
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The command plans a clone's candidates: #1 and #2 edit one file and conflict, #3 edits another;
// it prints the plan as JSON, a summary, and leaves round 1's chain in the clone.
func TestTheCommandPrintsAPlan(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitIn(t, dir, "", nil, "init", "--quiet", "--bare", "--initial-branch=main", ".")
	base := commit(t, dir, "", "a.txt", "a\n")
	gitIn(t, dir, "", nil, "update-ref", "refs/heads/main", base)
	h1 := commit(t, dir, base, "a.txt", "a on #1\n")
	h2 := commit(t, dir, base, "a.txt", "a on #2\n")
	h3 := commit(t, dir, base, "b.txt", "b on #3\n")
	candidates := writeFile(t, fmt.Sprintf(`[{"number": 1, "head": %q}, {"number": 2, "head": %q}, {"number": 3, "head": %q}]`, h1, h2, h3))
	open := writeFile(t, fmt.Sprintf(`[{"number": 1, "headRefOid": %q}, {"number": 9, "headRefOid": %q, "title": "ignored"}]`, h1, h3))

	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--repo", dir, "--base", "main", "--candidates", candidates, "--open", open, "--workers", "2"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, standard error:\n%s", code, stderr.String())
	}
	var got cleangroups.Grouping
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("standard output is no plan: %v\n%s", err, stdout.String())
	}
	if got.Base != base || len(got.Rounds) != 2 || fmt.Sprint(got.Rounds[0].Members) != "[1 3]" || fmt.Sprint(got.Rounds[1].Members) != "[2]" {
		t.Fatalf("plan %+v, want round 1 [1 3] and round 2 [2] on %s", got, base)
	}
	if tree := gitIn(t, dir, "", nil, "rev-parse", got.Chain.Head+"^{tree}"); tree != got.Chain.Tree {
		t.Errorf("the chain head %s has the tree %s, not the plan's %s", got.Chain.Head, tree, got.Chain.Tree)
	}
	for _, words := range []string{"round 1: #1 #3 (chain head " + got.Chain.Head, "round 2: #2", "#2 round-1-conflict (merge-chain-head)"} {
		if !strings.Contains(stderr.String(), words) {
			t.Errorf("the summary does not say %q:\n%s", words, stderr.String())
		}
	}
}

// The command refuses wrong arguments and input with status 2, saying what is wrong: a missing
// flag, a field the candidates file does not know, a head that is no commit id, and a head the
// clone lacks, with the fetch that brings it.
func TestTheCommandRefusesWrongInput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitIn(t, dir, "", nil, "init", "--quiet", "--bare", "--initial-branch=main", ".")
	base := commit(t, dir, "", "a.txt", "a\n")
	absent := strings.Repeat("ab", 20)
	open := writeFile(t, `[]`)
	for _, row := range []struct {
		name  string
		args  []string
		words string
	}{
		{"no base", []string{"--candidates", open, "--open", open}, "--base is required"},
		{"no open", []string{"--base", base, "--candidates", open}, "--candidates and --open are both required"},
		{"both on standard input", []string{"--base", base, "--candidates", "-", "--open", "-"}, "cannot both read standard input"},
		{"an unknown field", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, `[{"number": 1, "head": "`+absent+`", "ranks": 2}]`)}, `unknown field "ranks"`},
		{"a short head", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, `[{"number": 1, "head": "abc"}]`)}, `#1's head "abc" is not`},
		{"a head the clone lacks", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, `[{"number": 7, "head": "`+absent+`"}]`)}, "#7's head " + absent + " (git fetch origin pull/7/head)"},
		{"a base the clone lacks", []string{"--repo", dir, "--base", absent, "--open", open, "--candidates", open}, "names no commit"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), row.args, strings.NewReader("[]"), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), row.words) || stdout.Len() != 0 {
				t.Fatalf("exit %d, standard output %q, standard error %q; want 2, nothing and %q", code, stdout.String(), stderr.String(), row.words)
			}
		})
	}
}

// A candidate without a rank takes its place in the file, and every other field reads as given.
func TestACandidateWithoutARankTakesItsPlaceInTheFile(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	got, err := parseCandidates([]byte(fmt.Sprintf(`[{"number": 5, "head": %q, "rank": 9}, {"number": 3, "head": %q},
		{"number": 4, "head": %q, "priority": 2, "after": [3], "hold": "owner", "base_branch": "feat/a", "head_branch": "feat/b"}]`, head, head, head)))
	if err != nil {
		t.Fatal(err)
	}
	want := []cleangroups.Candidate{
		{Number: 5, Head: head, Rank: 9},
		{Number: 3, Head: head, Rank: 2},
		{Number: 4, Head: head, Rank: 3, Priority: 2, After: []int{3}, Hold: "owner", BaseBranch: "feat/a", HeadBranch: "feat/b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed %+v, want %+v", got, want)
	}
}
