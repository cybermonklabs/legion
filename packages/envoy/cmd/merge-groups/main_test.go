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

func gitIn(t *testing.T, dir, stdin string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append([]string{
		"HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C",
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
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
	if got.Base != base || len(got.Rounds) != 2 || fmt.Sprint(got.Rounds[0].Members) != "[1]" || fmt.Sprint(got.Rounds[1].Members) != "[2]" {
		t.Fatalf("plan %+v, want round 1 [1] and round 2 [2] on %s", got, base)
	}
	if s := got.Candidates[2]; s.Number != 3 || s.Class != cleangroups.ClassHoldsUnlanded || fmt.Sprint(s.Members) != "[9]" {
		t.Fatalf("candidate #3 stands %+v, want it blocked by #9 at the same head", s)
	}
	if tree := gitIn(t, dir, "", nil, "rev-parse", got.Chain.Head+"^{tree}"); tree != got.Chain.Tree {
		t.Errorf("the chain head %s has the tree %s, not the plan's %s", got.Chain.Head, tree, got.Chain.Tree)
	}
	for _, words := range []string{"round 1: #1 (chain head " + got.Chain.Head, "round 2: #2", "#2 round-1-conflict (wait)", "#3 holds-unlanded (wait)"} {
		if !strings.Contains(stderr.String(), words) {
			t.Errorf("the summary does not say %q:\n%s", words, stderr.String())
		}
	}
}

func TestTheCommandReservesFirstCandidates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitIn(t, dir, "", nil, "init", "--quiet", "--bare", ".")
	base := commit(t, dir, "", "a.txt", "base\n")
	optional := commit(t, dir, base, "a.txt", "optional\n")
	first := commit(t, dir, base, "a.txt", "required\n")
	other := commit(t, dir, base, "b.txt", "also required\n")
	open := writeFile(t, "[]")
	rows := fmt.Sprintf(`[{"number": 1, "head": %q}, {"number": 2, "head": %q}, {"number": 3, "head": %q}]`, optional, first, other)
	got := runPlan(t, dir, base, open, rows, "--first", "2,3")
	if len(got.Rounds) != 2 || fmt.Sprint(got.Rounds[0].Members) != "[2 3]" {
		t.Fatalf("rounds %+v, want [2 3] first", got.Rounds)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--repo", dir, "--base", base, "--open", open, "--candidates", "-", "--first", "2,99"},
		strings.NewReader(rows), &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "#99 is not a candidate") {
		t.Errorf("exit %d, stdout %q, stderr %q; want exit 2 and the unknown #99 named", code, stdout.String(), stderr.String())
	}
}

func TestTheCommandRefusesWrongInput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitIn(t, dir, "", nil, "init", "--quiet", "--bare", "--initial-branch=main", ".")
	base := commit(t, dir, "", "a.txt", "a\n")
	newMain := commit(t, dir, base, "main.txt", "new main\n")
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
		{"no worker", []string{"--base", base, "--candidates", open, "--open", open, "--workers", "0"}, "--workers is 0, not at least 1"},
		{"an unknown field", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, `[{"number": 1, "head": "`+absent+`", "ranks": 2}]`)}, `unknown field "ranks"`},
		{"text after the array", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, `[{"number": 1, "head": "`+base+`"}] [{"number": 2, "head": "`+base+`"}]`)}, "text follows the JSON array"},
		{"trailing non-JSON", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, `[{"number": 1, "head": "`+base+`"}] not JSON`)}, "text follows the JSON array"},
		{"null candidates", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, " null\n")}, "--candidates: expected a JSON array"},
		{"null open heads", []string{"--repo", dir, "--base", base, "--open", writeFile(t, " null\n"), "--candidates", open}, "--open: expected a JSON array"},
		{"object candidates", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, "{}")}, "--candidates:"},
		{"object open heads", []string{"--repo", dir, "--base", base, "--open", writeFile(t, "{}"), "--candidates", open}, "--open:"},
		{"different candidate and open heads", []string{"--repo", dir, "--base", base,
			"--open", writeFile(t, `[{"number": 1, "headRefOid": "`+absent+`"}]`),
			"--candidates", writeFile(t, `[{"number": 1, "head": "`+base+`"}]`)}, "as a candidate and"},
		{"a short head", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, `[{"number": 1, "head": "abc"}]`)}, `#1's head "abc" is not`},
		{"an open pull request twice", []string{"--repo", dir, "--base", base, "--candidates", open, "--open", writeFile(t, `[{"number": 4, "headRefOid": "`+base+`"}, {"number": 4, "headRefOid": "`+absent+`"}]`)}, "--open: #4 is listed twice"},
		{"a head the clone lacks", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, `[{"number": 7, "head": "`+absent+`"}]`)}, "#7's head " + absent + " (git fetch origin pull/7/head)"},
		{"a base the clone lacks", []string{"--repo", dir, "--base", absent, "--open", open, "--candidates", open}, "names no commit"},
		{"a base behind main", []string{"--repo", dir, "--base", base, "--main", newMain, "--open", open, "--candidates", open},
			"--main " + newMain + " is not an ancestor of --base " + base},
		{"missing landed squash", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", open,
			"--landed", writeFile(t, fmt.Sprintf(`[{"number": 1, "head": %q}]`, base))}, "#1's squash commit"},
		{"short landed squash", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", open,
			"--landed", writeFile(t, fmt.Sprintf(`[{"number": 1, "head": %q, "commit": "main"}]`, base))}, "#1's squash commit"},
		{"unknown landed squash", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", open,
			"--landed", writeFile(t, fmt.Sprintf(`[{"number": 1, "head": %q, "commit": %q}]`, base, absent))}, "#1's squash commit " + absent},
		{"a number the plan refuses", []string{"--repo", dir, "--base", base, "--open", open, "--candidates", writeFile(t, `[{"number": 1, "head": "`+base+`"}, {"number": 1, "head": "`+base+`"}]`)}, "#1 is listed twice"},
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

// The default branch took a squash with the tree of the commit the base went on from: the command
// plans over a bridge, and names it in the plan and in the summary.
func TestTheCommandBridgesAMainWhoseTreeTheBaseHolds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitIn(t, dir, "", nil, "init", "--quiet", "--bare", ".")
	root := commit(t, dir, "", "f", "root\n")
	tested := commit(t, dir, root, "f", "tested\n")
	main := gitIn(t, dir, "", nil, "commit-tree", "-p", root, "-m", "squash", tested+"^{tree}")
	base := commit(t, dir, tested, "chain.txt", "chain\n")
	head := commit(t, dir, main, "own.txt", "own\n")
	if dates := gitIn(t, dir, "", nil, "log", "--format=%at %ct", head); dates != strings.TrimSpace(strings.Repeat("946684800 946684800\n", 3)) {
		t.Fatalf("the fixture's commits have the dates %q, want 2000-01-01T00:00:00Z for every author and committer", dates)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"--repo", dir, "--base", base, "--main", main, "--candidates", "-", "--open", writeFile(t, `[]`)}
	if code := run(t.Context(), args, strings.NewReader(fmt.Sprintf(`[{"number": 5, "head": %q}]`, head)), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, standard error:\n%s", code, stderr.String())
	}
	var got cleangroups.Grouping
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("standard output is no plan: %v\n%s", err, stdout.String())
	}
	if b := got.Bridge; b == nil || b.From != base || b.Match != tested || got.Base != b.Commit || len(got.Rounds) != 1 || fmt.Sprint(got.Rounds[0].Members) != "[5]" {
		t.Fatalf("plan %+v with bridge %+v, want #5 in round 1 over a bridge of %s, whose %s has main's tree", got, got.Bridge, base, tested)
	}
	if !strings.Contains(stderr.String(), "bridge "+got.Bridge.Commit+": main merged into") {
		t.Errorf("the summary does not name the bridge:\n%s", stderr.String())
	}
}

func TestACandidateWithoutARankTakesItsPlaceInTheFile(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	got, err := parseCandidates([]byte(fmt.Sprintf(`[{"number": 5, "head": %q, "rank": 9}, {"number": 3, "head": %q},
		{"number": 4, "head": %q, "required": true, "after": [3], "hold": "owner", "base_branch": "feat/a", "head_branch": "feat/b"}]`, head, head, head)))
	if err != nil {
		t.Fatal(err)
	}
	want := []cleangroups.Candidate{
		{Number: 5, Head: head, Rank: 9},
		{Number: 3, Head: head, Rank: 2},
		{Number: 4, Head: head, Rank: 3, Required: true, After: []int{3}, Hold: "owner", BaseBranch: "feat/a", HeadBranch: "feat/b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed %+v, want %+v", got, want)
	}
}

// A rerun on round 1's chain head takes the chain's links as landed layers. #3 and #4 merged that
// chain head and changed its files again, so their squashes onto the default branch, which merge
// over main, would conflict: both wait for the chain to land.
func TestTheCommandRerunsWithLandedBranchesAndHeads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitIn(t, dir, "", nil, "init", "--quiet", "--bare", "--initial-branch=main", ".")
	main := commit(t, dir, "", "main.txt", "main\n")
	gitIn(t, dir, "", nil, "update-ref", "refs/heads/main", main)
	lower1 := commit(t, dir, main, "a.txt", "lower #1\n")
	lower2 := commit(t, dir, main, "b.txt", "lower #2\n")
	open := writeFile(t, fmt.Sprintf(`[{"number": 1, "headRefOid": %q},{"number": 2, "headRefOid": %q}]`, lower1, lower2))
	first := runPlan(t, dir, "main", open, fmt.Sprintf(`[
		{"number": 1, "head": %q, "head_branch": "lower-one"},
		{"number": 2, "head": %q, "head_branch": "lower-two"}]`, lower1, lower2))
	links := first.Chain.Links
	if len(links) != 2 || links[0].Head != lower1 || links[0].HeadBranch != "lower-one" || links[0].Commit == lower1 ||
		links[1].Head != lower2 || links[1].Commit != first.Chain.Head {
		t.Fatalf("chain links %+v, want both approved heads and their squash commits", links)
	}
	landed, err := json.Marshal(links)
	if err != nil {
		t.Fatal(err)
	}
	update := func(lower, path, change string) string {
		head := commit(t, dir, first.Chain.Head, path, change)
		tree := gitIn(t, dir, "", nil, "rev-parse", head+"^{tree}")
		return gitIn(t, dir, "", nil, "commit-tree", tree, "-p", lower, "-p", first.Chain.Head, "-m", "fixture")
	}
	upper1 := update(lower1, "a.txt", "upper #3\n")
	upper2 := update(lower2, "b.txt", "upper #4\n")
	got := runPlan(t, dir, first.Chain.Head, open, fmt.Sprintf(`[
		{"number": 3, "head": %q, "base_branch": "lower-one", "after": [1]},
		{"number": 4, "head": %q}]`, upper1, upper2), "--main", "main", "--landed", writeFile(t, string(landed)))
	if got.Main != main || got.Base != first.Chain.Head || len(got.Rounds) != 0 || len(got.Candidates) != 2 {
		t.Fatalf("plan %+v, want no round on the synthetic base", got)
	}
	for k, path := range []string{"a.txt", "b.txt"} {
		s := got.Candidates[k]
		if s.Number != 3+k || s.Class != cleangroups.ClassBaseConflict || s.Do != cleangroups.DoMergeBase ||
			fmt.Sprint(s.Files) != "["+path+"]" || !strings.Contains(s.Reason, "squash") {
			t.Errorf("#%d stands %+v, want it to wait for the chain to land, its squash differing in %s", 3+k, s, path)
		}
	}
}

func TestTheCommandPassesAnOpenAncestorsHeadToThePlanner(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitIn(t, dir, "", nil, "init", "--quiet", "--bare", ".")
	base := commit(t, dir, "", "base.txt", "base\n")
	lower := commit(t, dir, base, "lower.txt", "unapproved\n")
	upper := commit(t, dir, lower, "upper.txt", "upper\n")
	rider := commit(t, dir, base, "rider.txt", "rider\n")
	open := writeFile(t, fmt.Sprintf(`[{"number": 9, "headRefOid": %q}]`, lower))
	got := runPlan(t, dir, base, open, fmt.Sprintf(`[{"number": 3, "head": %q}, {"number": 4, "head": %q}]`, upper, rider))
	if len(got.Rounds) != 1 || fmt.Sprint(got.Rounds[0].Members) != "[4]" {
		t.Fatalf("rounds %+v, want only #4 to ride", got.Rounds)
	}
	if s := got.Candidates[0]; s.Number != 3 || s.Class != cleangroups.ClassHoldsUnlanded || fmt.Sprint(s.Members) != "[9]" {
		t.Fatalf("candidate #3 stands %+v, want it blocked by #9", s)
	}
}

func TestTheCommandOrdersMigrationsInACustomDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitIn(t, dir, "", nil, "init", "--quiet", "--bare", ".")
	base := commit(t, dir, "", "base.txt", "base\n")
	newer := commit(t, dir, base, "schema/steps/20260101000002_b.sql", "newer\n")
	older := commit(t, dir, base, "schema/steps/20260101000001_a.sql", "older\n")
	open := writeFile(t, `[]`)
	candidates := fmt.Sprintf(`[{"number": 1, "head": %q}, {"number": 2, "head": %q}]`, newer, older)
	control := runPlan(t, dir, base, open, candidates)
	got := runPlan(t, dir, base, open, candidates, "--migrations", `^(schema/steps)/([0-9]{14})[^/]*$`)
	if fmt.Sprint(control.Rounds[0].Members) != "[1 2]" || fmt.Sprint(got.Rounds[0].Members) != "[2 1]" || len(got.Rounds[0].Renumbers) != 0 {
		t.Fatalf("order with default pattern %v, with custom pattern %+v; want [1 2], then [2 1] with no renumber", control.Rounds, got.Rounds)
	}
}

func TestTheCommandReportsGitFailureWithoutJSON(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitIn(t, dir, "", nil, "init", "--quiet", "--bare", ".")
	main := commit(t, dir, "", "f", "common\n")
	base := commit(t, dir, main, "f", "base\n")
	head := commit(t, dir, main, "f", "candidate\n")
	blob := gitIn(t, dir, "", nil, "rev-parse", head+":f")
	if err := os.Remove(filepath.Join(dir, "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"--repo", dir, "--base", base, "--main", main, "--candidates", "-", "--open", writeFile(t, `[]`)}
	code := run(t.Context(), args, strings.NewReader(fmt.Sprintf(`[{"number": 13, "head": %q}]`, head)), &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "merge #13") || !strings.Contains(stderr.String(), "git merge-tree") {
		t.Fatalf("exit %d, standard output %q, standard error %q; want exit 1, no JSON and a git error naming #13", code, stdout.String(), stderr.String())
	}
}

func runPlan(t *testing.T, dir, base, open, candidates string, extra ...string) cleangroups.Grouping {
	t.Helper()
	var stdout, stderr bytes.Buffer
	args := append([]string{"--repo", dir, "--base", base, "--candidates", "-", "--open", open}, extra...)
	if code := run(t.Context(), args, strings.NewReader(candidates), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, standard error:\n%s", code, stderr.String())
	}
	var got cleangroups.Grouping
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("standard output is no plan: %v\n%s", err, stdout.String())
	}
	return got
}
