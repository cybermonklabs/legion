package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// bTestFile is a leg's failed-target file that names //b:b_test alone; bTestStopped is the same
// leg's file where the build stopped first, so its other targets have no result.
const (
	bTestFile    = `{"version":1,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[],"packages":["","a","b"],"targets":[{"label":"//b:b_test","status":"FAILED","inputs":["b/BUILD.bazel","b/b.go"]}]}`
	bTestStopped = `{"version":1,"complete":false,"reason":"the build stopped at //b:b_lib","global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[],"packages":["","a","b"],"targets":[{"label":"//b:b_test","status":"FAILED","inputs":["b/BUILD.bazel","b/b.go"]}]}`
)

// failedLeg is a test leg that failed in its verdict step and uploaded the failed-target file of id.
func failedLeg(name, id string) runJob {
	return runJob{Name: name, Status: "completed", Conclusion: new("failure"), CheckRunURL: checkRunURL(id), Steps: legSteps("failure")}
}

func passedLeg(name, id string) runJob {
	return runJob{Name: name, Status: "completed", Conclusion: new("success"), CheckRunURL: checkRunURL(id), Steps: legSteps("success")}
}

func failedVerdict(id string) runJob {
	return runJob{Name: "ci-ok", Status: "completed", Conclusion: new("failure"), CheckRunURL: checkRunURL(id),
		Steps: []runStep{ranStep("Set up job", "success"), ranStep("Judge every job of this run", "failure")}}
}

// groupThatFailed is a finished group run whose one leg failed //a:a_test.
func groupThatFailed(run int64, id string) *aheadGroup {
	return &aheadGroup{Run: run, Done: true, attemptEvidence: attemptEvidence{
		Jobs:          []runJob{failedLeg("test-arm64 (1)", id), failedVerdict(id + "9")},
		Artifacts:     []string{"bazel-failed-" + id},
		FailedTargets: map[string]json.RawMessage{id: json.RawMessage(aTestFile)},
	}}
}

func groupThatPassed(run int64, id string) *aheadGroup {
	return &aheadGroup{Run: run, Done: true, attemptEvidence: attemptEvidence{
		Jobs: []runJob{passedLeg("test-arm64 (1)", id), {Name: "ci-ok", Status: "completed", Conclusion: new("success"), CheckRunURL: checkRunURL(id + "9")}},
	}}
}

// entriesFixture is a group of three entries whose run failed //a:a_test: #11 changes docs only,
// #12 changes the target's input a/a.go, and the group's own entry #13 changes docs only. #11's
// group passed and #12's failed the same target.
func entriesFixture() entriesRecord {
	return entriesRecord{
		Repo: "acme/widgets", Run: 300, Self: 2, Base: "base", Head: "c13",
		attemptEvidence: attemptEvidence{
			Jobs: []runJob{
				{Name: "targets", Status: "completed", Conclusion: new("success"), CheckRunURL: checkRunURL("10"), Steps: []runStep{ranStep("Select", "success")}},
				failedLeg("test-arm64 (1)", "11"),
				passedLeg("test-arm64 (2)", "12"),
				failedVerdict("1"),
				{Name: mergebot.EntriesJobName, Status: "in_progress", CheckRunURL: checkRunURL("2")},
			},
			Artifacts:     []string{"bazel-failed-11", "ci-targets"},
			FailedTargets: map[string]json.RawMessage{"11": json.RawMessage(aTestFile)},
		},
		Entries: []groupEntry{
			{Commit: "c11", Number: 11, Change: groupChange{Base: "base", Head: "c11", Files: []string{"docs/one.md"}}, Group: groupThatPassed(201, "21")},
			{Commit: "c12", Number: 12, Change: groupChange{Base: "c11", Head: "c12", Files: []string{"a/a.go"}}, Group: groupThatFailed(202, "22")},
			{Commit: "c13", Number: 13, Change: groupChange{Base: "c12", Head: "c13", Files: []string{"docs/three.md"}}},
		},
	}
}

func runEntries(t *testing.T, r entriesRecord) (int, string) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"entries", "--from-file", path}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestEntriesNamesTheEntriesThatReachEachFailedTargetAndWhereItFirstFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*entriesRecord)
		code int
		row  string
	}{
		{"an entry ahead reaches the target, and its group failed it first", func(*entriesRecord) {}, 0,
			"| //a:a_test | FAILED | #12 | #12's group (run 202) |"},
		{"the group's own entry reaches the target, and no group ahead failed it", func(r *entriesRecord) {
			r.Entries[1].Change.Files = []string{"docs/two.md"}
			r.Entries[1].Group = groupThatPassed(202, "22")
			r.Entries[2].Change.Files = []string{"a/a.go"}
		}, 0, "| //a:a_test | FAILED | #13 (this group's) | this group: no group ahead failed it |"},
		{"no entry reaches the target, and every group ahead failed it", func(r *entriesRecord) {
			r.Entries[0].Group = groupThatFailed(201, "21")
			r.Entries[1].Change.Files = []string{"docs/two.md"}
		}, 0, "| //a:a_test | FAILED | none | #11's group (run 201) |"},
		{"the group that failed it first was still running", func(r *entriesRecord) {
			r.Entries[1].Group.Done = false
		}, 0, "| //a:a_test | FAILED | #12 | this group: no group ahead failed it (not known for #12's group (run 202): still running when last read) |"},
		{"a group before the first failure lost a leg", func(r *entriesRecord) {
			g := groupThatFailed(201, "21")
			g.Artifacts, g.FailedTargets = nil, map[string]json.RawMessage{}
			r.Entries[0].Group = g
		}, 0, "| //a:a_test | FAILED | #12 | #12's group (run 202) (not known for #11's group (run 201): its job test-arm64 (1) failed with no failed-target file) |"},
		{"no run tested an entry ahead", func(r *entriesRecord) {
			r.Entries[0].Group = &aheadGroup{Unread: "0 merge-group runs of ci.yaml tested c11, not one"}
		}, 0, "| //a:a_test | FAILED | #12 | #12's group (run 202) (not known for #11's group: 0 merge-group runs of ci.yaml tested c11, not one) |"},
		{"an entry's subject names no pull request", func(r *entriesRecord) {
			r.Entries[1].Number, r.Entries[1].Commit = 0, "0123456789abcdef"
		}, 0, "| //a:a_test | FAILED | 01234567 | 01234567's group (run 202) |"},
		{"a group before the first failure failed another target with a complete file", func(r *entriesRecord) {
			g := groupThatFailed(201, "21")
			g.FailedTargets["21"] = json.RawMessage(bTestFile)
			r.Entries[0].Group = g
		}, 0, "| //a:a_test | FAILED | #12 | #12's group (run 202) |"},
		{"a group before the first failure stopped before its leg's targets all ran", func(r *entriesRecord) {
			g := groupThatFailed(201, "21")
			g.FailedTargets["21"] = json.RawMessage(bTestStopped)
			r.Entries[0].Group = g
		}, 0, "| //a:a_test | FAILED | #12 | #12's group (run 202) (not known for #11's group (run 201): its job test-arm64 (1)'s failed-target file is incomplete: the build stopped at //b:b_lib) |"},
		{"the entries were not read", func(r *entriesRecord) {
			r.Entries, r.EntriesUnread = nil, "the checkout does not hold base as an ancestor of c13"
		}, 3, "| //a:a_test | FAILED | not read | not read |"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := entriesFixture()
			tc.edit(&r)
			code, text := runEntries(t, r)
			if code != tc.code || !strings.Contains(text, tc.row) {
				t.Fatalf("exit %d, want %d with the row\n%s\nin:\n%s", code, tc.code, tc.row, text)
			}
		})
	}
}

func TestEntriesNamesAFailedJobWithNoFile(t *testing.T) {
	t.Parallel()
	r := entriesFixture()
	r.Jobs = append(r.Jobs, runJob{Name: "test-arm64 (3)", Status: "completed", Conclusion: new("failure"), CheckRunURL: checkRunURL("13"),
		Steps: []runStep{ranStep("Set up job", "success"), ranStep("Run this leg's ordinary bazel test", "failure")}})
	code, text := runEntries(t, r)
	if code != 0 || !strings.Contains(text, "Failed job test-arm64 (3) wrote no failed-target file") || !strings.Contains(text, "| //a:a_test | FAILED | #12 |") {
		t.Fatalf("exit %d:\n%s", code, text)
	}
}

func TestEntriesOfARunWithNoFailedJob(t *testing.T) {
	t.Parallel()
	r := entriesFixture()
	r.Jobs[1] = passedLeg("test-arm64 (1)", "11")
	r.Jobs[3] = runJob{Name: "ci-ok", Status: "completed", Conclusion: new("success"), CheckRunURL: checkRunURL("1")}
	if code, text := runEntries(t, r); code != 0 || !strings.Contains(text, "no job of run 300 failed") {
		t.Fatalf("exit %d:\n%s", code, text)
	}
	r.Self = 99
	if code, text := runEntries(t, r); code != 3 || !strings.Contains(text, "is not among") {
		t.Fatalf("a record without the job's own check run: exit %d:\n%s", code, text)
	}
}

func TestChainEntriesReadsEachCommitOfTheQueuesChain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(name, text, subject string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-q", "-m", subject)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q")
	base := commit("a.txt", "a\n", "base")
	first := commit("b.txt", "b\n", "feat: b (#11)")
	second := commit("a.txt", "a2\n", "fix: a, not (#12) but no number at the end")
	entries, err := chainEntries(dir, base, second)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Commit != first || entries[0].Number != 11 || entries[1].Number != 0 ||
		!slices.Equal(entries[0].Change.Added, []string{"b.txt"}) || !slices.Equal(entries[1].Change.Files, []string{"a.txt"}) ||
		entries[1].Change.Base != first {
		t.Fatalf("entries %+v: want #11 adding b.txt, then an unnumbered entry changing a.txt from #11's commit", entries)
	}
	if _, err := chainEntries(dir, second, base); err == nil || !strings.Contains(err.Error(), "ancestor") {
		t.Fatalf("a base after the head read as a chain: %v", err)
	}
	if _, err := chainEntries(dir, second, second); err == nil {
		t.Fatal("an empty chain read as entries")
	}
}

// TestReadAheadWaitsForTheGroupAheadToFinish serves a group ahead whose first read lists only its
// completed targets job (GitHub lists the legs only once targets has ended, so every listed job is
// completed), whose second lists its leg still running, and whose third lists the leg failed and
// ci-ok completed. Only the third reads as finished. Not parallel: it shortens entriesPoll.
func TestReadAheadWaitsForTheGroupAheadToFinish(t *testing.T) {
	entriesPoll = 10 * time.Millisecond
	t.Cleanup(func() { entriesPoll = 20 * time.Second })
	var jobReads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
			if r.URL.Query().Get("head_sha") != "c12" || r.URL.Query().Get("event") != "merge_group" {
				t.Errorf("run lookup %s", r.URL)
			}
			_, _ = fmt.Fprint(w, `{"workflow_runs":[{"id":202}]}`)
		case r.URL.Path == "/repos/acme/widgets/actions/runs/202/attempts/1/jobs":
			jobs := []runJob{{Name: "targets", Status: "completed", Conclusion: new("success"), CheckRunURL: checkRunURL("21")}}
			switch jobReads.Add(1) {
			case 1:
			case 2:
				jobs = append(jobs, runJob{Name: "test-arm64 (1)", Status: "in_progress", CheckRunURL: checkRunURL("22")})
			default:
				jobs = append(jobs, failedLeg("test-arm64 (1)", "22"), failedVerdict("23"),
					runJob{Name: mergebot.EntriesJobName, Status: "in_progress", CheckRunURL: checkRunURL("24")})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": jobs})
		case r.URL.Path == "/repos/acme/widgets/actions/runs/202/artifacts":
			_, _ = fmt.Fprint(w, `{"artifacts":[{"id":7,"name":"bazel-failed-22"}]}`)
		case r.URL.Path == "/repos/acme/widgets/actions/artifacts/7/zip":
			z := zip.NewWriter(w)
			f, _ := z.Create("failed-targets.json")
			_, _ = fmt.Fprint(f, aTestFile)
			_ = z.Close()
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}

	ahead := []groupEntry{{Commit: "c12", Number: 12}}
	readAhead(t.Context(), c, "acme/widgets", ahead, time.Minute)
	g := ahead[0].Group
	if g == nil || !g.Done || g.Run != 202 || g.FailedTargets["22"] == nil || jobReads.Load() != 3 {
		t.Fatalf("group %+v after %d job reads: want run 202 read until its ci-ok completed, with its leg's file", g, jobReads.Load())
	}

	jobReads.Store(0)
	ahead = []groupEntry{{Commit: "c12", Number: 12}}
	readAhead(t.Context(), c, "acme/widgets", ahead, 0)
	if g := ahead[0].Group; g == nil || g.Done || g.Run != 202 || len(g.Jobs) != 1 || jobReads.Load() != 1 {
		t.Fatalf("group %+v after %d job reads: with no wait, want one read, of the targets job alone, that leaves it running", g, jobReads.Load())
	}
}
