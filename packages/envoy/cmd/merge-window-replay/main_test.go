package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/replay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func requireDatabaseInCI(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv(storetest.DatabaseURLEnv)
	if dsn == "" {
		testdb.SkipOutsideCI(t, "set %s to run this acceptance test", storetest.DatabaseURLEnv)
	}
	return dsn
}

func fixtureLines(prefix string, edits map[int]string) string {
	var b strings.Builder
	for i := 1; i <= 9; i++ {
		line, edited := edits[i]
		if !edited {
			line = fmt.Sprintf("%s%d", prefix, i)
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// buildSmallFixture builds a small, real-git fixture record (without conflict answers yet) over
// mergewindowtest.NewOrigin and returns the record, the worktree clone holding its commits, and
// every commit SHA and message created for leak checks.
func buildSmallFixture(t *testing.T) (*replay.Record, string, []string, []string) {
	t.Helper()
	origin := mergewindowtest.NewOrigin(t)
	cloneDir := origin.Clone(t)
	var shas, messages []string
	commit := func(parent, message string, files map[string]string) string {
		sha := origin.Commit(t, cloneDir, parent, message, files)
		shas = append(shas, sha)
		messages = append(messages, message)
		return sha
	}

	base := commit(origin.SHA("main"), "fixture base commit secret-msg-0", map[string]string{
		"a.txt": fixtureLines("a", nil),
		"b.txt": fixtureLines("b", nil),
	})
	one := commit(base, "pr one edits a3 secret-msg-1", map[string]string{
		"a.txt": fixtureLines("a", map[int]string{3: "a3 one"}),
	})
	two := commit(base, "pr two edits a3 secret-msg-2", map[string]string{
		"a.txt": fixtureLines("a", map[int]string{3: "a3 two"}),
	})
	threeA := commit(base, "pr three edits b5 secret-msg-3a", map[string]string{
		"b.txt": fixtureLines("b", map[int]string{5: "b5 three"}),
	})
	threeB := commit(threeA, "pr three edits b8 secret-msg-3b", map[string]string{
		"b.txt": fixtureLines("b", map[int]string{5: "b5 three", 8: "b8 three"}),
	})
	landed := commit(base, "pr one lands on main secret-msg-4", map[string]string{
		"a.txt": fixtureLines("a", map[int]string{3: "a3 one"}),
	})

	from := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return from.Add(d) }
	atPtr := func(d time.Duration) *time.Time { return new(at(d)) }
	p1, p2 := 1, 2

	makePull := func(n int, ref, title string, opened time.Time, head, issue string, more replay.Pull) replay.Pull {
		p := more
		p.Number = n
		p.HeadRef = ref
		p.HeadRepo = mergewindowtest.Repo
		p.URL = fmt.Sprintf("https://github.com/%s/pull/%d", mergewindowtest.Repo, n)
		p.Opened = opened
		if p.States == nil {
			p.States = []replay.StateAt{{At: opened, State: "open"}}
		}
		if p.Heads == nil {
			p.Heads = []replay.HeadAt{{At: opened, SHA: head}}
		}
		p.Bases = []replay.BaseAt{{At: opened, Ref: "main"}}
		p.Drafts = []replay.DraftAt{{At: opened}}
		p.Titles = []replay.TextAt{{At: opened, Text: title}}
		p.Bodies = []replay.TextAt{{At: opened, Text: "Fixture PR body."}}
		p.Attribution = []replay.AttributionAt{{At: opened, Issue: issue}}
		return p
	}

	rec := &replay.Record{
		Version:        replay.RecordVersion,
		Repo:           mergewindowtest.Repo,
		From:           from,
		To:             at(time.Hour),
		ReadAt:         at(2 * time.Hour),
		DefaultBranch:  "main",
		RequiredChecks: []string{"ci"},
		Main: []replay.MainAt{
			{At: from, SHA: base},
			{At: at(25 * time.Minute), SHA: landed},
		},
		Projects: []replay.Project{{Key: "RPL", DefaultRepo: mergewindowtest.Repo}},
		Issues: []replay.Issue{
			{Key: "RPL-1", Project: "RPL", Number: 1, States: []replay.IssueAt{{At: at(-24 * time.Hour), Priority: &p1, Rank: "a", Status: "in_progress"}}},
			{Key: "RPL-2", Project: "RPL", Number: 2, States: []replay.IssueAt{{At: at(-24 * time.Hour), Priority: &p2, Rank: "b", Status: "in_progress"}}},
			{Key: "RPL-3", Project: "RPL", Number: 3, States: []replay.IssueAt{{At: at(-24 * time.Hour), Priority: &p2, Rank: "c", Status: "in_progress"}}},
		},
		Pulls: []replay.Pull{
			makePull(1, "one", "feat: one", at(-30*time.Minute), one, "RPL-1", replay.Pull{
				States:      []replay.StateAt{{At: at(-30 * time.Minute), State: "open"}, {At: at(25 * time.Minute), State: "merged"}},
				Reviews:     []replay.Review{{ID: 101, Author: "alice", State: "APPROVED", Commit: one, SubmittedAt: at(3 * time.Minute), WriteAccess: true}},
				Checks:      []replay.CheckRun{{Head: one, Name: "ci", ID: 1001, Status: "completed", Conclusion: "success", StartedAt: at(10 * time.Second), CompletedAt: atPtr(70 * time.Second)}},
				Queue:       []replay.QueueStay{{Entered: at(20 * time.Minute), Left: atPtr(25 * time.Minute), Reason: "merged"}},
				MergeCommit: landed,
			}),
			makePull(2, "two", "feat: two", at(-30*time.Minute), two, "RPL-2", replay.Pull{
				Reviews: []replay.Review{{ID: 102, Author: "alice", State: "APPROVED", Commit: two, SubmittedAt: at(4 * time.Minute), WriteAccess: true}},
				Checks:  []replay.CheckRun{{Head: two, Name: "ci", ID: 1002, Status: "completed", Conclusion: "success", StartedAt: at(20 * time.Second), CompletedAt: atPtr(80 * time.Second)}},
			}),
			makePull(3, "three", "feat: three", at(-30*time.Minute), threeA, "RPL-3", replay.Pull{
				Heads: []replay.HeadAt{{At: at(-30 * time.Minute), SHA: threeA}, {At: at(15 * time.Minute), SHA: threeB}},
				Reviews: []replay.Review{
					{ID: 103, Author: "alice", State: "APPROVED", Commit: threeA, SubmittedAt: at(5 * time.Minute), WriteAccess: true},
				},
				Checks: []replay.CheckRun{
					{Head: threeA, Name: "ci", ID: 1003, Status: "completed", Conclusion: "success", StartedAt: at(30 * time.Second), CompletedAt: atPtr(90 * time.Second)},
					{Head: threeB, Name: "ci", ID: 1004, Status: "completed", Conclusion: "success", StartedAt: at(16 * time.Minute), CompletedAt: atPtr(17 * time.Minute)},
				},
			}),
		},
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("small fixture invalid: %v", err)
	}
	return rec, cloneDir, shas, messages
}

// TestTheCommandReplaysARecord exercises the full merge-window-replay command pipeline against the
// PostgreSQL server storetest.DatabaseURLEnv names and a real git origin: collect on a stripped
// record, sharded answer --git without modifying the clone's config, fold, collect on the complete
// record (needs nothing), replay (exit 0, prints counts and writes --report), replay with one
// answer removed (exit 1 naming the unanswered question), and replay --window over an uncovered
// span (exit 1 naming the span).
func TestTheCommandReplaysARecord(t *testing.T) {
	dbURL := requireDatabaseInCI(t)
	ctx := t.Context()
	tmp := t.TempDir()

	const testBuildCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	prevBuildCommit := buildCommit
	buildCommit = func() string { return testBuildCommit }
	t.Cleanup(func() { buildCommit = prevBuildCommit })

	rec, cloneDir, shas, messages := buildSmallFixture(t)
	strippedPath := filepath.Join(tmp, "stripped.json.gz")
	if err := replay.WriteRecord(strippedPath, rec); err != nil {
		t.Fatalf("WriteRecord(stripped): %v", err)
	}

	configPath := filepath.Join(cloneDir, ".git", "config")
	configBefore, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read clone .git/config: %v", err)
	}

	invoke := func(args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
		code := run(ctx, args, &stdout, &stderr, logger)
		return code, stdout.String(), stderr.String()
	}

	// 1. collect on the stripped record discovers needed questions across both bases.
	neededPath := filepath.Join(tmp, "needed.json.gz")
	code, out, errOut := invoke("collect", "--record", strippedPath, "--database", dbURL, "--out", neededPath)
	if code != 0 {
		t.Fatalf("collect(stripped) exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	needed, err := replay.ReadNeeded(neededPath)
	if err != nil {
		t.Fatalf("ReadNeeded: %v", err)
	}
	if needed.Empty() {
		t.Fatalf("collect(stripped) returned empty Needed; expected questions")
	}
	if len(needed.Bases) < 2 {
		t.Fatalf("collect(stripped) found %d bases, want at least 2", len(needed.Bases))
	}
	for _, secret := range append(slices.Clone(shas), messages...) {
		if strings.Contains(out, secret) {
			t.Errorf("collect output leaked %q:\n%s", secret, out)
		}
	}

	// 2. answer --git over the fixture origin's clone across 2 shards.
	ans0Path := filepath.Join(tmp, "out", "answers-0.json.gz")
	ans1Path := filepath.Join(tmp, "out", "answers-1.json.gz")
	for i, ansPath := range []string{ans0Path, ans1Path} {
		shard := fmt.Sprintf("%d/2", i)
		code, out, errOut = invoke(
			"answer",
			"--repo", rec.Repo,
			"--git", cloneDir,
			"--questions", neededPath,
			"--shard", shard,
			"--parallel", "2",
			"--requests", "2",
			"--out", ansPath,
		)
		if code != 0 {
			t.Fatalf("answer(shard %s) exit %d\nstdout:\n%s\nstderr:\n%s", shard, code, out, errOut)
		}
		if !strings.Contains(out, "Answered for "+rec.Repo) {
			t.Errorf("answer(shard %s) stdout missing summary:\n%s", shard, out)
		}
		for _, secret := range append(slices.Clone(shas), messages...) {
			if strings.Contains(out, secret) {
				t.Errorf("answer(shard %s) stdout leaked %q:\n%s", shard, secret, out)
			}
		}
		for _, path := range []string{"a.txt", "b.txt"} {
			if strings.Contains(out, path) {
				t.Errorf("answer(shard %s) stdout leaked file path %q:\n%s", shard, path, out)
			}
		}
		ans, err := replay.ReadAnswers(ansPath)
		if err != nil {
			t.Fatalf("ReadAnswers(shard %s): %v", shard, err)
		}
		if ans.Commit != testBuildCommit || ans.Shard != shard {
			t.Errorf("answer(shard %s) wrote Commit=%q Shard=%q, want %q and %q", shard, ans.Commit, ans.Shard, testBuildCommit, shard)
		}
	}
	configAfter, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read clone .git/config after answer: %v", err)
	}
	if !bytes.Equal(configBefore, configAfter) {
		t.Fatalf("answer modified clone's .git/config")
	}

	// 3. fold both shards into the stripped record.
	completePath := filepath.Join(tmp, "complete.json.gz")
	code, out, errOut = invoke("fold", "--record", strippedPath, "--answers", ans0Path, ans1Path, "--out", completePath)
	if code != 0 {
		t.Fatalf("fold exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "Folded 2 answer files") {
		t.Errorf("fold stdout missing count:\n%s", out)
	}

	// 4. collect on the complete record needs nothing.
	neededCompletePath := filepath.Join(tmp, "needed-complete.json.gz")
	code, out, errOut = invoke("collect", "--record", completePath, "--database", dbURL, "--out", neededCompletePath)
	if code != 0 {
		t.Fatalf("collect(complete) exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	neededComplete, err := replay.ReadNeeded(neededCompletePath)
	if err != nil {
		t.Fatalf("ReadNeeded(complete): %v", err)
	}
	if !neededComplete.Empty() {
		t.Fatalf("collect(complete) still needs %d bases; want empty Needed", len(neededComplete.Bases))
	}

	// 5. replay on the complete record with exact --window exits 0, prints counts, and writes --report.
	reportPath := filepath.Join(tmp, "report.txt")
	exactWindow := rec.From.UTC().Format(time.RFC3339) + "/" + rec.To.UTC().Format(time.RFC3339)
	code, out, errOut = invoke("replay", "--record", completePath, "--database", dbURL, "--window", exactWindow, "--report", reportPath)
	if code != 0 {
		t.Fatalf("replay(complete) exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	for _, want := range []string{
		"Merge window replay of " + rec.Repo,
		": OK\n",
		fmt.Sprintf("answers: %s method %d shard 0/2 at ", testBuildCommit, conflicts.MethodVersion),
		fmt.Sprintf("answers: %s method %d shard 1/2 at ", testBuildCommit, conflicts.MethodVersion),
		"Posts:",
		"Verdict lines by kind:",
		"Rule checks the record decided:",
		"Questions the record held no answer for: 0 distinct, asked 0 times\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("replay(complete) stdout missing %q:\n%s", want, out)
		}
	}
	reportBytes, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read --report file: %v", err)
	}
	if string(reportBytes) != out {
		t.Errorf("--report file content differs from stdout")
	}

	// 6. replay with one conflict answer removed exits 1 and names the unanswered question. The
	// answers also hold questions only the judge looks up, whose removal leaves the replay OK, so
	// the removed answer is one the fixture makes the evaluator ask: from #2's approval at 4m until
	// #1 enters the queue at 20m, #1 (P1) is ready on main and outranks #2 (P2), so the evaluator
	// asks whether #2's head lands against #1's at the first main. The record is the stripped one
	// with both shards folded in but for that answer.
	removedBase := rec.Main[0].SHA
	removedHead := rec.Pulls[1].Heads[0].SHA
	removedProtected := rec.Pulls[0].Heads[0].SHA
	removedQ := conflicts.Question{Head: removedHead, Protected: removedProtected}
	var shards []*replay.Answers
	removed := 0
	for _, ansPath := range []string{ans0Path, ans1Path} {
		ans, err := replay.ReadAnswers(ansPath)
		if err != nil {
			t.Fatalf("ReadAnswers(%s): %v", ansPath, err)
		}
		for i := range ans.Bases {
			if ans.Bases[i].Base != removedBase {
				continue
			}
			before := len(ans.Bases[i].Answers)
			ans.Bases[i].Answers = slices.DeleteFunc(ans.Bases[i].Answers, func(a conflicts.Answer) bool {
				return a.Question == removedQ
			})
			removed += before - len(ans.Bases[i].Answers)
		}
		shards = append(shards, ans)
	}
	if removed != 1 {
		t.Fatalf("the shards hold %d answers at %s whether %s lands against %s, want 1", removed, removedBase, removedHead, removedProtected)
	}
	missingRec, err := replay.ReadRecord(strippedPath)
	if err != nil {
		t.Fatalf("ReadRecord(stripped): %v", err)
	}
	if err := replay.Fold(missingRec, shards...); err != nil {
		t.Fatalf("Fold the shards without one answer: %v", err)
	}
	missingPath := filepath.Join(tmp, "missing.json.gz")
	if err := replay.WriteRecord(missingPath, missingRec); err != nil {
		t.Fatalf("WriteRecord(missing): %v", err)
	}

	code, out, errOut = invoke("replay", "--record", missingPath, "--database", dbURL)
	if code != 1 {
		t.Fatalf("replay(missing answer) exit %d, want 1\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "NOT OK") {
		t.Errorf("replay(missing answer) stdout missing NOT OK:\n%s", out)
	}
	if strings.Contains(out, "Questions the record held no answer for: 0 distinct") {
		t.Errorf("replay(missing answer) reported 0 distinct unanswered questions:\n%s", out)
	}
	wantNamed := fmt.Sprintf("at %s: landing %s against %s",
		removedBase[:7], removedHead[:7], removedProtected[:7])
	if !strings.Contains(out, wantNamed) {
		t.Errorf("replay(missing answer) stdout did not name the unanswered question %q:\n%s", wantNamed, out)
	}
	if !strings.Contains(errOut, "unanswered") {
		t.Errorf("replay(missing answer) stderr did not name unanswered questions:\n%s", errOut)
	}

	// 7. replay --window over a span the record does not cover exits 1 naming the span.
	for _, uncovered := range []string{
		"2026-06-01T08:00:00Z/2026-06-01T10:00:00Z", // starts before record
		"2026-06-01T09:00:00Z/2026-06-01T11:00:00Z", // ends after record
	} {
		code, out, errOut = invoke("replay", "--record", completePath, "--database", dbURL, "--window", uncovered)
		if code != 1 {
			t.Fatalf("replay(--window %s) exit %d, want 1\nstdout:\n%s\nstderr:\n%s", uncovered, code, out, errOut)
		}
		if !strings.Contains(errOut, uncovered) || !strings.Contains(errOut, exactWindow) {
			t.Errorf("replay(--window %s) stderr did not name both spans (%q and %q):\n%s", uncovered, uncovered, exactWindow, errOut)
		}
	}
}

// TestAnswerCommandBuildCommit verifies that the answer subcommand refuses to run when its build
// names no commit (the default in go test binaries), naming how to stamp one, and writes the
// build's commit into the answers file when the build names one.
func TestAnswerCommandBuildCommit(t *testing.T) {
	tmp := t.TempDir()
	neededPath := filepath.Join(tmp, "needed.json.gz")
	if err := replay.WriteNeeded(neededPath, &replay.Needed{Repo: "acme/app"}); err != nil {
		t.Fatal(err)
	}
	invoke := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		return run(t.Context(), args, &stdout, &stderr, slog.New(slog.DiscardHandler)), stdout.String(), stderr.String()
	}

	// In a go test binary buildversion.ConnectionBuild() is empty, so answer refuses without stamping.
	outPath := filepath.Join(tmp, "unstamped.json.gz")
	code, _, errOut := invoke("answer", "--origin", "https://github.com", "--questions", neededPath, "--out", outPath)
	if code != 1 {
		t.Fatalf("answer without build commit exited %d, want 1 (stderr: %s)", code, errOut)
	}
	for _, want := range []string{"build commit", "github.com/sjawhar/envoy/internal/buildversion.commit"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("answer refusal stderr %q missing %q", errOut, want)
		}
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Errorf("refused answer created %s", outPath)
	}

	// With a build commit provided by the build seam, answer writes that commit into the answers file.
	wantCommit := strings.Repeat("b", 40)
	prev := buildCommit
	buildCommit = func() string { return wantCommit }
	t.Cleanup(func() { buildCommit = prev })

	stampedPath := filepath.Join(tmp, "stamped.json.gz")
	code, _, errOut = invoke("answer", "--origin", "https://github.com", "--questions", neededPath, "--out", stampedPath)
	if code != 0 {
		t.Fatalf("answer with build commit exited %d (stderr: %s)", code, errOut)
	}
	ans, err := replay.ReadAnswers(stampedPath)
	if err != nil {
		t.Fatalf("ReadAnswers: %v", err)
	}
	if ans.Commit != wantCommit {
		t.Errorf("answers.Commit = %q, want %q", ans.Commit, wantCommit)
	}
}

func TestGHReaderGraphQLAndREST(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	ownersDir := filepath.Join(tmp, "owners")
	if err := os.MkdirAll(filepath.Join(ownersDir, "acme"), 0o755); err != nil {
		t.Fatal(err)
	}
	envDump := filepath.Join(tmp, "gh_config_dir.txt")
	stdinDump := filepath.Join(tmp, "graphql_stdin.json")

	stubGH := filepath.Join(tmp, "gh")
	script := fmt.Sprintf(`#!/bin/sh
set -e
printf '%%s' "${GH_CONFIG_DIR:-}" > %q
if [ "$1" = "api" ] && [ "$2" = "graphql" ] && [ "$3" = "--input" ] && [ "$4" = "-" ]; then
  cat > %q
  if grep -q "trigger_error" %q; then
    printf '{"errors":[{"message":"boom one"},{"message":"boom two"}]}'
    exit 1
  fi
  printf '{"data":{"rateLimit":{"cost":7,"limit":5000,"remaining":4993,"resetAt":"2026-06-01T10:00:00Z"},"viewer":{"login":"bot"}}}'
  exit 0
fi
if [ "$1" = "api" ] && [ "$2" = "-i" ]; then
  case "$3" in
    repos/acme/app/activity*)
      printf 'HTTP/2.0 200 OK\r\nContent-Type: application/json\r\nLink: <https://api.github.com/repositories/42/activity?per_page=100&after=cur1>; rel="next", <https://api.github.com/repositories/42/activity?per_page=100>; rel="prev"\r\n\r\n[{"id":1}]'
      exit 0
      ;;
    repos/acme/app/fail)
      printf 'HTTP/2.0 502 Bad Gateway\r\n\r\n{"message":"bad gateway"}'
      exit 1
      ;;
  esac
fi
echo "unexpected args: $*" >&2
exit 2
`, envDump, stdinDump, stdinDump)
	if err := testexec.WriteFile(stubGH, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile(stub gh): %v", err)
	}

	reader := newGHGitHubReader("acme/app", ownersDir)
	reader.ghBin = stubGH

	data, err := reader.GraphQL(t.Context(), "query Test { viewer { login } }", map[string]any{"owner": "acme"})
	if err != nil {
		t.Fatalf("GraphQL: %v", err)
	}
	if !strings.Contains(string(data), `"login":"bot"`) {
		t.Fatalf("unexpected GraphQL data: %s", data)
	}
	if got := reader.Points(); got != 7 {
		t.Fatalf("Points() = %d, want 7", got)
	}
	gotCfg, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(ownersDir, "acme"); string(gotCfg) != want {
		t.Fatalf("GH_CONFIG_DIR = %q, want %q", string(gotCfg), want)
	}
	stdinBytes, err := os.ReadFile(stdinDump)
	if err != nil {
		t.Fatal(err)
	}
	var req map[string]any
	if err := json.Unmarshal(stdinBytes, &req); err != nil {
		t.Fatalf("unmarshal stdin payload: %v", err)
	}
	if req["query"] != "query Test { viewer { login } }" {
		t.Fatalf("stdin query = %v", req["query"])
	}

	if _, err := reader.GraphQL(t.Context(), "query trigger_error { x }", nil); err == nil || !strings.Contains(err.Error(), "boom one") {
		t.Fatalf("GraphQL error = %v, want message naming boom one", err)
	}

	body, next, err := reader.REST(t.Context(), "repos/acme/app/activity?per_page=100")
	if err != nil {
		t.Fatalf("REST: %v", err)
	}
	if string(body) != `[{"id":1}]` {
		t.Fatalf("REST body = %s", body)
	}
	// GitHub's next link names the repository by its id; the reader names it as repos/<owner>/<name>,
	// which a pod's gh wrapper sends its token to.
	if want := "repos/acme/app/activity?per_page=100&after=cur1"; next != want {
		t.Fatalf("REST next = %q, want %q", next, want)
	}

	if _, _, err := reader.REST(t.Context(), "repos/acme/app/fail"); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("REST 502 error = %v, want HTTP 502", err)
	}

	// Owner without a directory in ownersDir leaves GH_CONFIG_DIR unset.
	other := newGHGitHubReader("missing-owner/app", ownersDir)
	if other.configDir != "" {
		t.Fatalf("missing owner configDir = %q, want empty", other.configDir)
	}
}

// TestGHReaderWaitsOutGitHubsRateLimit: a read GitHub refuses for its rate limit is sent again once
// the limit has reset. The fake gh refuses the first GraphQL read as GitHub refuses a spent
// installation budget, answers `gh api rate_limit` with the graphql resource at 0 points and its
// reset 2 seconds ahead, and answers the read sent after that. The reader waits on its clock until
// the reset plus its margin, sends nothing more in that time, logs the wait in one line at INFO,
// and answers the second read's data.
func TestGHReaderWaitsOutGitHubsRateLimit(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	calls := filepath.Join(tmp, "calls.txt")
	refused := filepath.Join(tmp, "refused")
	fake := clocktest.New(time.Date(2026, 12, 4, 6, 8, 0, 0, time.UTC))
	reset := fake.Now().Add(2 * time.Second)

	stubGH := filepath.Join(tmp, "gh")
	script := fmt.Sprintf(`#!/bin/sh
set -e
echo "$*" >> %q
if [ "$1" = "api" ] && [ "$2" = "rate_limit" ] && [ $# -eq 2 ]; then
  printf '{"resources":{"core":{"limit":5000,"used":0,"remaining":5000,"reset":%d},"graphql":{"limit":5000,"used":5000,"remaining":0,"reset":%d}}}'
  exit 0
fi
if [ "$1" = "api" ] && [ "$2" = "graphql" ] && [ "$3" = "--input" ] && [ "$4" = "-" ]; then
  cat > /dev/null
  if [ ! -e %q ]; then
    : > %q
    printf '{"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 177587268."}]}'
    echo 'gh: API rate limit already exceeded for installation ID 177587268.' >&2
    exit 1
  fi
  printf '{"data":{"rateLimit":{"cost":1,"limit":5000,"remaining":4999,"resetAt":"2026-12-04T07:08:00Z"},"viewer":{"login":"bot"}}}'
  exit 0
fi
echo "unexpected args: $*" >&2
exit 2
`, calls, reset.Add(time.Hour).Unix(), reset.Unix(), refused, refused)
	if err := testexec.WriteFile(stubGH, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile(stub gh): %v", err)
	}
	readCalls := func() string {
		b, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	var logs bytes.Buffer
	reader := newGHGitHubReader("acme/app", "")
	reader.ghBin = stubGH
	reader.clock = fake
	reader.log = slog.New(slog.NewTextHandler(&logs, nil))

	type answer struct {
		data json.RawMessage
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		data, err := reader.GraphQL(t.Context(), "query Test { viewer { login } }", nil)
		answered <- answer{data, err}
	}()

	wake := reset.Add(rateLimitResetMargin)
	testwait.Until(t, "the reader's wait for the graphql limit's reset, armed for "+wake.Format(time.RFC3339), func() ([]time.Time, bool) {
		select {
		case a := <-answered:
			t.Fatalf("GraphQL answered with no wait for the limit's reset: data %s, error %v", a.data, a.err)
		default:
		}
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, wake.Equal)
	})
	if got, want := readCalls(), "api graphql --input -\napi rate_limit\n"; got != want {
		t.Fatalf("gh calls before the reset = %q, want %q", got, want)
	}

	fake.Set(wake)
	a := testwait.Receive(t, "the GraphQL read sent again after the reset", answered)
	if a.err != nil {
		t.Fatalf("GraphQL after the wait: %v", a.err)
	}
	if !strings.Contains(string(a.data), `"login":"bot"`) {
		t.Fatalf("GraphQL data after the wait = %s", a.data)
	}
	if got, want := readCalls(), "api graphql --input -\napi rate_limit\napi graphql --input -\n"; got != want {
		t.Fatalf("gh calls = %q, want %q", got, want)
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("logged %d lines, want 1:\n%s", len(lines), logs.String())
	}
	for _, want := range []string{"level=INFO", "resource=graphql", "remaining=0", "reset=" + reset.Format("2006-01-02T15:04:05")} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the wait's log line %q holds no %q", lines[0], want)
		}
	}
}

func TestDispatchReaderGetAndNotFound(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	stubDispatch := filepath.Join(tmp, "dispatch")
	script := `#!/bin/sh
set -e
if [ "$1" = "api" ] && [ "$2" = "--path" ]; then
  case "$3" in
    /api/v1/projects)
      printf '[{"key":"RPL"}]'
      exit 0
      ;;
    /api/v1/issues/NONE-1)
      echo 'NOT_FOUND: not found' >&2
      exit 1
      ;;
    /api/v1/fail)
      echo 'INTERNAL: server failed' >&2
      exit 1
      ;;
  esac
fi
echo "unexpected args: $*" >&2
exit 2
`
	if err := testexec.WriteFile(stubDispatch, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile(stub dispatch): %v", err)
	}

	reader := &dispatchCLIReader{dispatchBin: stubDispatch}
	body, err := reader.Get(t.Context(), "/api/v1/projects")
	if err != nil {
		t.Fatalf("Get(projects): %v", err)
	}
	if string(body) != `[{"key":"RPL"}]` {
		t.Fatalf("projects body = %s", body)
	}

	_, err = reader.Get(t.Context(), "/api/v1/issues/NONE-1")
	if !errors.Is(err, replay.ErrNotFound) {
		t.Fatalf("Get(404) err = %v, want errors.Is(_, replay.ErrNotFound)", err)
	}

	_, err = reader.Get(t.Context(), "/api/v1/fail")
	if err == nil || errors.Is(err, replay.ErrNotFound) {
		t.Fatalf("Get(500) err = %v, want non-ErrNotFound error", err)
	}
}

func TestCommandFlagsAndHelpers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	invoke := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		return run(ctx, args, &stdout, &stderr, slog.New(slog.DiscardHandler)), stdout.String(), stderr.String()
	}

	// answer requires exactly one of --git and --origin.
	if code, _, errOut := invoke("answer", "--questions", "q.json.gz", "--out", "a.json.gz"); code != 1 || !strings.Contains(errOut, "exactly one of --git and --origin") {
		t.Errorf("answer neither git nor origin: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := invoke("answer", "--git", "g", "--origin", "https://github.com", "--questions", "q.json.gz", "--out", "a.json.gz"); code != 1 || !strings.Contains(errOut, "exactly one of --git and --origin") {
		t.Errorf("answer both git and origin: code=%d err=%q", code, errOut)
	}

	// answer refuses mismatched --repo.
	tmp := t.TempDir()
	neededPath := filepath.Join(tmp, "needed.json.gz")
	if err := replay.WriteNeeded(neededPath, &replay.Needed{Repo: "acme/app"}); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := invoke("answer", "--repo", "other/repo", "--origin", "https://github.com", "--questions", neededPath, "--out", filepath.Join(tmp, "a.json.gz")); code != 1 || !strings.Contains(errOut, "does not match") {
		t.Errorf("answer mismatched --repo: code=%d err=%q", code, errOut)
	}

	// record refuses out-of-range --reserve, --concurrency, --dispatch-concurrency,
	// --dispatch-pace, and --read-timeout.
	if code, _, errOut := invoke("record", "--repo", "o/r", "--from", "2026-06-01T09:00:00Z", "--to", "2026-06-01T10:00:00Z", "--out", filepath.Join(tmp, "r.json.gz"), "--reserve", "1.0"); code != 1 || !strings.Contains(errOut, "--reserve") {
		t.Errorf("record --reserve 1.0: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := invoke("record", "--repo", "o/r", "--from", "2026-06-01T09:00:00Z", "--to", "2026-06-01T10:00:00Z", "--out", filepath.Join(tmp, "r.json.gz"), "--concurrency", "0"); code != 1 || !strings.Contains(errOut, "--concurrency") {
		t.Errorf("record --concurrency 0: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := invoke("record", "--repo", "o/r", "--from", "2026-06-01T09:00:00Z", "--to", "2026-06-01T10:00:00Z", "--out", filepath.Join(tmp, "r.json.gz"), "--dispatch-concurrency", "0"); code != 1 || !strings.Contains(errOut, "--dispatch-concurrency") {
		t.Errorf("record --dispatch-concurrency 0: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := invoke("record", "--repo", "o/r", "--from", "2026-06-01T09:00:00Z", "--to", "2026-06-01T10:00:00Z", "--out", filepath.Join(tmp, "r.json.gz"), "--dispatch-pace", "-1s"); code != 1 || !strings.Contains(errOut, "--dispatch-pace") {
		t.Errorf("record --dispatch-pace -1s: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := invoke("record", "--repo", "o/r", "--from", "2026-06-01T09:00:00Z", "--to", "2026-06-01T10:00:00Z", "--out", filepath.Join(tmp, "r.json.gz"), "--read-timeout", "0s"); code != 1 || !strings.Contains(errOut, "--read-timeout") {
		t.Errorf("record --read-timeout 0s: code=%d err=%q", code, errOut)
	}

	// replay refuses malformed --window.
	if code, _, errOut := invoke("replay", "--record", "r.json.gz", "--database", "postgres://localhost/db", "--window", "not-a-span"); code != 1 || !strings.Contains(errOut, "--window") {
		t.Errorf("replay bad --window: code=%d err=%q", code, errOut)
	}
	// expandMultiValueFlag handles space-separated --answers followed by --out.
	got := expandMultiValueFlag([]string{"--record", "r.json", "--answers", "a1.json", "a2.json", "--out", "o.json"}, "answers")
	want := []string{"--record", "r.json", "--answers", "a1.json", "--answers", "a2.json", "--out", "o.json"}
	if !slices.Equal(got, want) {
		t.Errorf("expandMultiValueFlag = %v, want %v", got, want)
	}

	// withDatabase swaps path and drops dbname/database while preserving other query pairs.
	u, err := url.Parse("postgres://user:pass@127.0.0.1:5432/original?sslmode=disable&dbname=old&options=-c%20statement_timeout%3D5000")
	if err != nil {
		t.Fatal(err)
	}
	if gotURL, wantURL := withDatabase(*u, "mwr_123"), "postgres://user:pass@127.0.0.1:5432/mwr_123?sslmode=disable&options=-c%20statement_timeout%3D5000"; gotURL != wantURL {
		t.Errorf("withDatabase = %q, want %q", gotURL, wantURL)
	}
}

// Flag errors never echo a database URL or its password into stderr or logs, and `<sub> -h` prints
// the subcommand's usage and exits 0 (with --window described as optional).
func TestFlagErrorsNeverPrintDatabaseURLAndSubcommandHelpExitsZero(t *testing.T) {
	t.Parallel()
	const (
		secret = "s3cr3t-p4ssw0rd-token"
		dsn    = "postgres://u:" + secret + "@db.example:5432/postgres"
	)
	invoke := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		log := slog.New(slog.NewTextHandler(&stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
		return run(t.Context(), args, &stdout, &stderr, log), stdout.String(), stderr.String()
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"bad syntax on --database", []string{"replay", "---database=" + dsn}},
		{"mistyped --database flag name", []string{"replay", "--databse=" + dsn}},
		{"DSN passed with single dash", []string{"collect", "-" + dsn}},
		{"stray positional DSN", []string{"collect", "--record", "r.json", dsn}},
		{"DSN passed to numeric flag", []string{"answer", "--parallel", "--database=" + dsn}},
		{"DSN as subcommand", []string{dsn}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, out, errOut := invoke(tc.args...)
			if code != 1 {
				t.Errorf("exit = %d, want 1 (stdout=%q stderr=%q)", code, out, errOut)
			}
			for _, leak := range []string{secret, dsn, "db.example"} {
				if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
					t.Errorf("output leaked %q: stdout=%q stderr=%q", leak, out, errOut)
				}
			}
		})
	}

	for _, sub := range []string{"record", "collect", "commits", "answer", "fold", "replay"} {
		t.Run(sub+" -h", func(t *testing.T) {
			t.Parallel()
			code, out, errOut := invoke(sub, "-h")
			if code != 0 {
				t.Errorf("%s -h exit = %d, want 0 (stderr=%q)", sub, code, errOut)
			}
			if errOut != "" {
				t.Errorf("%s -h wrote to stderr: %q", sub, errOut)
			}
			if !strings.Contains(out, "Usage: merge-window-replay "+sub) {
				t.Errorf("%s -h stdout = %q, want subcommand usage", sub, out)
			}
			if sub == "replay" && !strings.Contains(out, "optional window span") {
				t.Errorf("replay -h stdout = %q, want --window described as optional", out)
			}
		})
	}
}

// TestRecorderReadCacheAndDeadline exercises the command's read cache and per-call deadline:
// two reads of the same path/query through the cached reader call the underlying binary once
// (preserving GraphQL rateLimit and REST next links, and caching Dispatch 404s as ErrNotFound);
// failed reads are not cached; cache directories are 0700 and files 0600; and a call past its
// deadline is killed (with its process group) and answers a deadline error.
func TestRecorderReadCacheAndDeadline(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	countGH := filepath.Join(tmp, "gh_calls.txt")
	countDispatch := filepath.Join(tmp, "dispatch_calls.txt")
	stubGH := filepath.Join(tmp, "gh")
	ghScript := fmt.Sprintf(`#!/bin/sh
set -e
echo x >> %q
if [ "$1" = "api" ] && [ "$2" = "graphql" ] && [ "$3" = "--input" ] && [ "$4" = "-" ]; then
  body=$(cat)
  case "$body" in
    *fail_gql*)
      printf '{"errors":[{"message":"transient gql"}]}'
      exit 1
      ;;
    *hang_gql*)
      sleep 30 &
      wait
      ;;
    *)
      printf '{"data":{"rateLimit":{"cost":3,"limit":5000,"remaining":4997,"resetAt":"2026-06-01T10:00:00Z"},"viewer":{"login":"cached"}}}'
      exit 0
      ;;
  esac
fi
if [ "$1" = "api" ] && [ "$2" = "-i" ]; then
  case "$3" in
    repos/acme/app/ok)
      printf 'HTTP/2.0 200 OK\r\nLink: <https://api.github.com/repositories/42/ok?page=2>; rel="next"\r\n\r\n[{"id":1}]'
      exit 0
      ;;
    repos/acme/app/fail)
      printf 'HTTP/2.0 502 Bad Gateway\r\n\r\n{"message":"bad gateway"}'
      exit 1
      ;;
    repos/acme/app/hang)
      sleep 30 &
      wait
      ;;
  esac
fi
echo "unexpected args: $*" >&2
exit 2
`, countGH)
	if err := testexec.WriteFile(stubGH, []byte(ghScript), 0o755); err != nil {
		t.Fatalf("WriteFile(stub gh): %v", err)
	}

	stubDispatch := filepath.Join(tmp, "dispatch")
	dispatchScript := fmt.Sprintf(`#!/bin/sh
set -e
echo x >> %q
if [ "$1" = "api" ] && [ "$2" = "--path" ]; then
  case "$3" in
    /api/v1/ok)
      printf '{"key":"RPL-1"}'
      exit 0
      ;;
    /api/v1/missing)
      echo 'NOT_FOUND: missing' >&2
      exit 1
      ;;
    /api/v1/fail)
      echo 'INTERNAL: boom' >&2
      exit 1
      ;;
    /api/v1/hang)
      sleep 30 &
      wait
      ;;
  esac
fi
echo "unexpected args: $*" >&2
exit 2
`, countDispatch)
	if err := testexec.WriteFile(stubDispatch, []byte(dispatchScript), 0o755); err != nil {
		t.Fatalf("WriteFile(stub dispatch): %v", err)
	}

	countLines := func(path string) int {
		b, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return 0
			}
			t.Fatal(err)
		}
		return bytes.Count(b, []byte("\n"))
	}

	cacheDir := filepath.Join(tmp, "cache")
	cache, err := newReadCache(cacheDir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("newReadCache: %v", err)
	}
	info, err := os.Stat(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("cache dir perm = %o, want 0700", perm)
	}

	rawGH := newGHGitHubReader("acme/app", "")
	rawGH.ghBin = stubGH
	rawGH.readTimeout = 200 * time.Millisecond
	gh := &cachedGitHubReader{inner: rawGH, cache: cache}

	// Two REST reads of the same path call gh once and preserve body and next link.
	body1, next1, err := gh.REST(t.Context(), "repos/acme/app/ok")
	if err != nil {
		t.Fatalf("REST #1: %v", err)
	}
	body2, next2, err := gh.REST(t.Context(), "repos/acme/app/ok")
	if err != nil {
		t.Fatalf("REST #2: %v", err)
	}
	if string(body1) != `[{"id":1}]` || string(body2) != string(body1) || next1 != "repos/acme/app/ok?page=2" || next2 != next1 {
		t.Fatalf("REST cached mismatch: (%s, %q) vs (%s, %q)", body1, next1, body2, next2)
	}
	if got := countLines(countGH); got != 1 {
		t.Fatalf("gh calls after two identical REST reads = %d, want 1", got)
	}

	// Two GraphQL reads with identical query and variables call gh once and keep rateLimit intact.
	vars := map[string]any{"owner": "acme", "n": 1}
	gql1, err := gh.GraphQL(t.Context(), "query Test { viewer { login } }", vars)
	if err != nil {
		t.Fatalf("GraphQL #1: %v", err)
	}
	gql2, err := gh.GraphQL(t.Context(), "query Test { viewer { login } }", map[string]any{"n": 1, "owner": "acme"})
	if err != nil {
		t.Fatalf("GraphQL #2: %v", err)
	}
	if !bytes.Equal(gql1, gql2) || !strings.Contains(string(gql2), `"rateLimit"`) {
		t.Fatalf("GraphQL cached mismatch or missing rateLimit: %s vs %s", gql1, gql2)
	}
	if got := countLines(countGH); got != 2 {
		t.Fatalf("gh calls after two identical GraphQL reads = %d, want 2", got)
	}

	// Failed REST and GraphQL reads are never cached.
	for range 2 {
		if _, _, err := gh.REST(t.Context(), "repos/acme/app/fail"); err == nil {
			t.Fatal("expected REST fail error")
		}
	}
	for range 2 {
		if _, err := gh.GraphQL(t.Context(), "query fail_gql { x }", nil); err == nil {
			t.Fatal("expected GraphQL fail error")
		}
	}
	if got := countLines(countGH); got != 6 {
		t.Fatalf("gh calls after failed reads = %d, want 6 (failed reads must not be cached)", got)
	}

	// Cached Dispatch reader: caches 200 and 404 (replay.ErrNotFound), does not cache 500.
	rawD := &dispatchCLIReader{dispatchBin: stubDispatch, readTimeout: 200 * time.Millisecond}
	d := &cachedDispatchReader{inner: rawD, cache: cache}

	for range 2 {
		b, err := d.Get(t.Context(), "/api/v1/ok")
		if err != nil || string(b) != `{"key":"RPL-1"}` {
			t.Fatalf("Get(ok) = (%s, %v)", b, err)
		}
	}
	for range 2 {
		if _, err := d.Get(t.Context(), "/api/v1/missing"); !errors.Is(err, replay.ErrNotFound) {
			t.Fatalf("Get(missing) err = %v, want replay.ErrNotFound", err)
		}
	}
	for range 2 {
		if _, err := d.Get(t.Context(), "/api/v1/fail"); err == nil || errors.Is(err, replay.ErrNotFound) {
			t.Fatalf("Get(fail) err = %v, want non-ErrNotFound error", err)
		}
	}
	if got := countLines(countDispatch); got != 4 {
		t.Fatalf("dispatch calls = %d, want 4 (1 ok + 1 missing + 2 fail)", got)
	}

	// Every file in the cache directory has mode 0600 and no temp files remain.
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("cache entries = %d, want 4", len(entries))
	}
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".tmp-") {
			t.Errorf("leftover temp file in cache: %s", ent.Name())
		}
		fi, err := ent.Info()
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("cache file %s perm = %o, want 0600", ent.Name(), perm)
		}
	}

	// Calls past the read deadline are killed (including spawned child sleep) and return an error
	// wrapping context.DeadlineExceeded well before the 30s sleep finishes.
	checkTimeout := func(name string, fn func() error) {
		t.Helper()
		started := time.Now()
		err := fn()
		elapsed := time.Since(started)
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: err = %v, want context.DeadlineExceeded", name, err)
		}
		if elapsed > 3*time.Second {
			t.Errorf("%s took %s, expected prompt kill at ~200ms", name, elapsed)
		}
	}
	checkTimeout("gh REST hang", func() error {
		_, _, err := gh.REST(t.Context(), "repos/acme/app/hang")
		return err
	})
	checkTimeout("gh GraphQL hang", func() error {
		_, err := gh.GraphQL(t.Context(), "query hang_gql { x }", nil)
		return err
	})
	checkTimeout("dispatch Get hang", func() error {
		_, err := d.Get(t.Context(), "/api/v1/hang")
		return err
	})
}

// TestAnswerSubcommandSuppressesDefaultLogger verifies that `merge-window-replay answer` never
// lets conflicts.NewHandler's slog.Default() lines (which name commits, paths and error text such
// as "not our ref" on missing commits) reach stdout or stderr, both in-process via run() and when
// running the compiled binary.
func TestAnswerSubcommandSuppressesDefaultLogger(t *testing.T) {
	origin := mergewindowtest.NewOrigin(t)
	cloneDir := origin.Clone(t)
	base := origin.Commit(t, cloneDir, origin.SHA("main"), "quiet-answer base", map[string]string{
		"a.txt": fixtureLines("a", nil),
	})
	head := origin.Commit(t, cloneDir, base, "quiet-answer head", map[string]string{
		"a.txt": fixtureLines("a", map[int]string{1: "head-edit"}),
	})
	missingQuestionSHA := "e1e2e3e4e5e6e7e8e9e0f1f2f3f4f5f6f7f8f9f0"
	missingPairSHA := "d1d2d3d4d5d6d7d8d9d0c1c2c3c4c5c6c7c8c9c0"
	allQuestionSHAs := []string{base, head, missingQuestionSHA, missingPairSHA}
	hex40 := regexp.MustCompile(`[0-9a-f]{40}`)

	tmp := t.TempDir()
	neededPath := filepath.Join(tmp, "needed.json.gz")
	needed := &replay.Needed{
		Repo: "acme/app",
		Bases: []replay.NeededBase{{
			Base: base,
			Questions: []conflicts.Question{{
				Head:      head,
				Protected: missingQuestionSHA,
			}},
			Pairs: []conflicts.ForwardMergePair{{
				From: head,
				To:   missingPairSHA,
			}},
		}},
	}
	if err := replay.WriteNeeded(neededPath, needed); err != nil {
		t.Fatalf("WriteNeeded: %v", err)
	}

	checkAnswersAndOutputs := func(t *testing.T, answersPath, stdout, stderr, extra string) {
		t.Helper()
		ans, err := replay.ReadAnswers(answersPath)
		if err != nil {
			t.Fatalf("ReadAnswers: %v", err)
		}
		if len(ans.Bases) != 1 || len(ans.Bases[0].Answers) != 1 || len(ans.Bases[0].Pairs) != 1 {
			t.Fatalf("unexpected answers shape: %+v", ans.Bases)
		}
		if got := ans.Bases[0].Answers[0]; got.Verdict != conflicts.VerdictError || got.Error == "" {
			t.Errorf("conflict answer = %+v, want VerdictError with error text", got)
		}
		if got := ans.Bases[0].Pairs[0]; got.Error == "" {
			t.Errorf("forward-merge answer = %+v, want non-empty error text", got)
		}
		if !strings.Contains(stdout, "1 conflict answers (1 errors), 1 forward-merge answers (1 errors)") {
			t.Errorf("stdout missing error counts: %q", stdout)
		}
		if !strings.Contains(stderr, "replay: answer started") || !strings.Contains(stderr, "replay: answer finished") {
			t.Errorf("stderr missing count-and-time progress logs: %q", stderr)
		}
		for label, text := range map[string]string{"stdout": stdout, "stderr": stderr, "slog.Default": extra} {
			for _, sha := range allQuestionSHAs {
				if strings.Contains(text, sha) {
					t.Errorf("%s leaked commit SHA %s:\n%s", label, sha, text)
				}
			}
			if matches := hex40.FindAllString(text, -1); len(matches) > 0 {
				t.Errorf("%s leaked 40-hex commit SHA(s) %v:\n%s", label, matches, text)
			}
			if strings.Contains(strings.ToLower(text), "not our ref") {
				t.Errorf("%s leaked worker error text 'not our ref':\n%s", label, text)
			}
		}
	}

	wantCommit := strings.Repeat("a", 40)

	t.Run("in-process run with slog.Default pointed at a buffer", func(t *testing.T) {
		prevCommit := buildCommit
		buildCommit = func() string { return wantCommit }
		t.Cleanup(func() { buildCommit = prevCommit })

		var defaultBuf bytes.Buffer
		prevDefault := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&defaultBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		t.Cleanup(func() { slog.SetDefault(prevDefault) })

		var stdout, stderr bytes.Buffer
		outPath := filepath.Join(tmp, "inproc-answers.json.gz")
		logger := slog.New(slog.NewTextHandler(&stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
		code := run(t.Context(), []string{
			"answer", "--git", cloneDir, "--questions", neededPath, "--out", outPath,
		}, &stdout, &stderr, logger)
		if code != 0 {
			t.Fatalf("run(answer) exited %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		checkAnswersAndOutputs(t, outPath, stdout.String(), stderr.String(), defaultBuf.String())
	})

	t.Run("compiled binary subprocess", func(t *testing.T) {
		binPath := filepath.Join(tmp, "merge-window-replay")
		buildCmd := exec.CommandContext(t.Context(), "go", "build",
			"-ldflags", "-X github.com/sjawhar/envoy/internal/buildversion.commit="+wantCommit,
			"-o", binPath, ".",
		)
		if buildOut, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("go build merge-window-replay: %v\n%s", err, buildOut)
		}

		outPath := filepath.Join(tmp, "bin-answers.json.gz")
		cmd := exec.CommandContext(t.Context(), binPath,
			"answer", "--git", cloneDir, "--questions", neededPath, "--out", outPath,
		)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("merge-window-replay answer failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
		}
		checkAnswersAndOutputs(t, outPath, stdout.String(), stderr.String(), "")
	})
}

// TestCommitsSubcommand covers `merge-window-replay commits`: collecting every distinct commit
// SHA across Base, non-empty Below, Head, Protected, and forward-merge From/To, deduplicating and
// sorting lexicographically, honoring --shard, printing no 40-hex SHA to stdout, and refusing bad
// flags without echoing secrets while exiting 0 on -h.
func TestCommitsSubcommand(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()

	sha := func(ch string) string { return strings.Repeat(ch, 40) }
	base0 := sha("f")
	below0 := sha("b")
	head0 := sha("2")
	prot0 := sha("9")
	pairFrom0 := sha("c")
	pairTo0 := sha("1")

	base1 := sha("a")
	head1 := sha("e")
	prot1 := sha("3")
	pairFrom1 := sha("7")
	pairTo1 := sha("4")

	base2 := sha("5")
	head2 := sha("d")
	prot2 := sha("6")

	neededPath := filepath.Join(tmp, "needed.json.gz")
	needed := &replay.Needed{
		Repo: "acme/app",
		Bases: []replay.NeededBase{
			{
				Base: base0,
				Questions: []conflicts.Question{
					{Below: below0, Head: head0, Protected: prot0},
					// Empty Below must be omitted; repeating head0/prot0 must be deduplicated.
					{Below: "", Head: head0, Protected: prot0},
				},
				Pairs: []conflicts.ForwardMergePair{
					{From: pairFrom0, To: pairTo0},
					{From: head0, To: pairTo0},
				},
			},
			{
				Base: base1,
				Questions: []conflicts.Question{
					// Repeat base0 as Below to check deduplication across bases.
					{Below: "", Head: head1, Protected: prot1},
					{Below: base0, Head: head1, Protected: prot1},
				},
				Pairs: []conflicts.ForwardMergePair{
					{From: pairFrom1, To: pairTo1},
				},
			},
			{
				Base: base2,
				Questions: []conflicts.Question{
					{Below: "", Head: head2, Protected: prot2},
				},
			},
		},
	}
	if err := replay.WriteNeeded(neededPath, needed); err != nil {
		t.Fatalf("WriteNeeded: %v", err)
	}

	hex40 := regexp.MustCompile(`[0-9a-f]{40}`)
	invoke := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		return run(t.Context(), args, &stdout, &stderr, slog.New(slog.DiscardHandler)), stdout.String(), stderr.String()
	}

	readLines := func(t *testing.T, path string) []string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", path, err)
		}
		if len(raw) == 0 {
			return nil
		}
		if raw[len(raw)-1] != '\n' {
			t.Fatalf("%s missing trailing newline: %q", path, string(raw))
		}
		return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	}

	// Full set (no --shard): creates missing parent directories, deduplicates, omits empty Below, sorts.
	allOut := filepath.Join(tmp, "nested", "all-commits.txt")
	code, out, errOut := invoke("commits", "--questions", neededPath, "--out", allOut)
	if code != 0 || errOut != "" {
		t.Fatalf("commits(all) code=%d stderr=%q stdout=%q", code, errOut, out)
	}
	wantAll := []string{pairTo0, head0, prot1, pairTo1, base2, prot2, pairFrom1, prot0, base1, below0, pairFrom0, head2, head1, base0}
	if got := readLines(t, allOut); !slices.Equal(got, wantAll) {
		t.Errorf("commits(all) lines = %v, want %v", got, wantAll)
	}
	if wantStdout := fmt.Sprintf("Wrote %d commits for acme/app (shard all)\n", len(wantAll)); out != wantStdout {
		t.Errorf("commits(all) stdout = %q, want %q", out, wantStdout)
	}
	if hex40.MatchString(out) {
		t.Errorf("commits(all) stdout leaked a 40-hex SHA: %q", out)
	}

	// --shard 0/2 selects base indices 0 and 2.
	shard0Out := filepath.Join(tmp, "shard0.txt")
	code, out, errOut = invoke("commits", "--questions", neededPath, "--out", shard0Out, "--shard", "0/2")
	if code != 0 || errOut != "" {
		t.Fatalf("commits(0/2) code=%d stderr=%q stdout=%q", code, errOut, out)
	}
	wantShard0 := []string{pairTo0, head0, base2, prot2, prot0, below0, pairFrom0, head2, base0}
	if got := readLines(t, shard0Out); !slices.Equal(got, wantShard0) {
		t.Errorf("commits(0/2) lines = %v, want %v", got, wantShard0)
	}
	if wantStdout := fmt.Sprintf("Wrote %d commits for acme/app (shard 0/2)\n", len(wantShard0)); out != wantStdout {
		t.Errorf("commits(0/2) stdout = %q, want %q", out, wantStdout)
	}
	if hex40.MatchString(out) {
		t.Errorf("commits(0/2) stdout leaked a 40-hex SHA: %q", out)
	}

	// --shard 1/2 selects base index 1.
	shard1Out := filepath.Join(tmp, "shard1.txt")
	code, out, errOut = invoke("commits", "--questions", neededPath, "--out", shard1Out, "--shard", "1/2")
	if code != 0 || errOut != "" {
		t.Fatalf("commits(1/2) code=%d stderr=%q stdout=%q", code, errOut, out)
	}
	wantShard1 := []string{prot1, pairTo1, pairFrom1, base1, head1, base0}
	if got := readLines(t, shard1Out); !slices.Equal(got, wantShard1) {
		t.Errorf("commits(1/2) lines = %v, want %v", got, wantShard1)
	}
	if wantStdout := fmt.Sprintf("Wrote %d commits for acme/app (shard 1/2)\n", len(wantShard1)); out != wantStdout {
		t.Errorf("commits(1/2) stdout = %q, want %q", out, wantStdout)
	}
	if hex40.MatchString(out) {
		t.Errorf("commits(1/2) stdout leaked a 40-hex SHA: %q", out)
	}

	// Empty shard (index 3 of 4 when only 3 bases exist) writes an empty file.
	emptyOut := filepath.Join(tmp, "empty.txt")
	code, out, errOut = invoke("commits", "--questions", neededPath, "--out", emptyOut, "--shard", "3/4")
	if code != 0 || errOut != "" {
		t.Fatalf("commits(3/4) code=%d stderr=%q stdout=%q", code, errOut, out)
	}
	if got := readLines(t, emptyOut); len(got) != 0 {
		t.Errorf("commits(3/4) lines = %v, want empty", got)
	}
	if wantStdout := "Wrote 0 commits for acme/app (shard 3/4)\n"; out != wantStdout {
		t.Errorf("commits(3/4) stdout = %q, want %q", out, wantStdout)
	}

	// Flag errors and -h.
	if code, _, errOut := invoke("commits", "--questions", neededPath); code != 1 || !strings.Contains(errOut, "--questions and --out") {
		t.Errorf("commits missing --out: code=%d stderr=%q", code, errOut)
	}
	if code, _, errOut := invoke("commits", "--out", allOut); code != 1 || !strings.Contains(errOut, "--questions and --out") {
		t.Errorf("commits missing --questions: code=%d stderr=%q", code, errOut)
	}
	if code, _, errOut := invoke("commits", "--questions", neededPath, "--out", allOut, "--shard", "2/2"); code != 1 || !strings.Contains(errOut, "parse --shard") {
		t.Errorf("commits bad --shard: code=%d stderr=%q", code, errOut)
	}
	const secret = "s3cr3t-commits-flag-value"
	if code, out, errOut := invoke("commits", "---bad="+secret); code != 1 || strings.Contains(out, secret) || strings.Contains(errOut, secret) {
		t.Errorf("commits bad flag leaked secret or wrong exit: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if code, out, errOut := invoke("commits", "-h"); code != 0 || errOut != "" || !strings.Contains(out, "Usage: merge-window-replay commits") {
		t.Errorf("commits -h: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
}
