package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(mergewindowtest.Main(m))
}

var hexSHARe = regexp.MustCompile(`[0-9a-fA-F]{40}`)

var fixtureFileNames = []string{
	"s.txt", "t.txt", "o.txt", "q.txt", "w.txt", "x.txt", "y.txt", "n.txt",
	"r.txt", "k.txt", "g.txt", "p.txt", "u.txt",
	"b.bin", "v.bin", "c.bin", "z.bin",
	"new.txt", "d/inner.txt", "base2.txt",
}

type fixtureData struct {
	repo        string
	bareGit     string
	workGit     string
	worktreeGit string
	base1       string
	base2       string
	needed      neededSet
	expected    struct {
		clean               int
		conflict            int
		changeConflictsBase int
	}
}

func buildFixture(t *testing.T) fixtureData {
	t.Helper()
	return buildFixtureFormat(t, "sha1")
}

func buildFixtureFormat(t *testing.T, format string) fixtureData {
	t.Helper()
	origin := mergewindowtest.NewOriginFormat(t, format)
	work := origin.Clone(t)

	base1 := origin.SHA("main")
	base2 := origin.Commit(t, work, base1, "advance base2", map[string]string{
		"base2.txt": "second base commit\n",
	})
	origin.Git(t, work, "checkout", "--quiet", "--detach", base2)

	bareDir := filepath.Join(t.TempDir(), "fixture-bare.git")
	origin.Git(t, t.TempDir(), "clone", "--quiet", "--bare", origin.URL()+"/o/r.git", bareDir)
	origin.Git(t, bareDir, "fetch", "--quiet", "origin", "+refs/fixture/*:refs/fixture/*")

	wtDir := filepath.Join(t.TempDir(), "linked-wt")
	origin.Git(t, work, "worktree", "add", "--quiet", "--detach", wtDir, base2)

	questions := []conflicts.Question{
		{Below: "", Head: origin.SHA("m_new"), Protected: origin.SHA("p11")},
		{Below: "", Head: origin.SHA("m_far"), Protected: origin.SHA("p11")},
		{Below: origin.SHA("x_one"), Head: origin.SHA("p50"), Protected: origin.SHA("p11")},
		{Below: "", Head: origin.SHA("m_conflict"), Protected: origin.SHA("p11")},
		{Below: "", Head: origin.SHA("m_file"), Protected: origin.SHA("p15")},
		{Below: "", Head: origin.SHA("p12"), Protected: origin.SHA("p11")},
		{Below: "", Head: origin.SHA("p16"), Protected: origin.SHA("p11")},
	}

	var f fixtureData
	f.repo = "o/r"
	f.bareGit = bareDir
	f.workGit = work
	f.worktreeGit = wtDir
	f.base1 = base1
	f.base2 = base2
	f.needed = neededSet{
		Repo: f.repo,
		Bases: []neededBase{
			{Base: base1, Questions: questions},
			{Base: base2, Questions: questions},
		},
	}
	f.expected.clean = 3
	f.expected.conflict = 2
	f.expected.changeConflictsBase = 2
	return f
}

func writeQuestionsGzip(t *testing.T, needed neededSet) string {
	t.Helper()
	type baseWithPairs struct {
		Base      string                       `json:"Base"`
		Questions []conflicts.Question         `json:"Questions"`
		Pairs     []conflicts.ForwardMergePair `json:"Pairs"`
	}
	payload := struct {
		Repo  string          `json:"Repo"`
		Bases []baseWithPairs `json:"Bases"`
	}{
		Repo:  needed.Repo,
		Bases: make([]baseWithPairs, len(needed.Bases)),
	}
	for i, b := range needed.Bases {
		payload.Bases[i] = baseWithPairs{
			Base:      b.Base,
			Questions: b.Questions,
			Pairs:     []conflicts.ForwardMergePair{{From: b.Base, To: b.Base}},
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal questions: %v", err)
	}
	path := filepath.Join(t.TempDir(), "questions.json.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create questions.json.gz: %v", err)
	}
	gz := gzip.NewWriter(f)
	if _, err := gz.Write(raw); err != nil {
		t.Fatalf("write gzip questions: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip questions: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}
	return path
}

func writeQuestionsPlain(t *testing.T, needed neededSet) string {
	t.Helper()
	raw, err := json.Marshal(needed)
	if err != nil {
		t.Fatalf("marshal plain questions: %v", err)
	}
	path := filepath.Join(t.TempDir(), "questions.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write plain questions: %v", err)
	}
	return path
}

type fileSnap struct {
	rel  string
	mode fs.FileMode
	size int64
	hash string
}

func snapshotDir(t *testing.T, root string) []fileSnap {
	t.Helper()
	var snaps []fileSnap
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		snap := fileSnap{rel: rel, mode: info.Mode(), size: info.Size()}
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			snap.hash = hex.EncodeToString(sum[:])
		}
		snaps = append(snaps, snap)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	slices.SortFunc(snaps, func(a, b fileSnap) int { return strings.Compare(a.rel, b.rel) })
	return snaps
}

func assertNoSensitiveLeaks(t *testing.T, label, text string) {
	t.Helper()
	if match := hexSHARe.FindString(text); match != "" {
		t.Errorf("%s leaked a 40-hex commit SHA: %q", label, match)
	}
	for _, name := range fixtureFileNames {
		if strings.Contains(text, name) {
			t.Errorf("%s leaked repository file path %q", label, name)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestSampleModeGzipped(t *testing.T) {
	t.Parallel()
	fx := buildFixture(t)
	questionsPath := writeQuestionsGzip(t, fx.needed)
	outPath := filepath.Join(t.TempDir(), "nested", "out", "sample.json")

	beforeSnap := snapshotDir(t, fx.bareGit)

	var stdout bytes.Buffer
	var stderr logtest.Buffer
	log := slog.New(logging.NewCloudHandler(&stderr))
	err := run(t.Context(), []string{
		"sample",
		"--repo", fx.repo,
		"--git", fx.bareGit,
		"--questions", questionsPath,
		"--clean", "3",
		"--conflicting", "4",
		"--seed", "42",
		"--parallel", "2",
		"--out", outPath,
	}, log, &stdout)
	if err != nil {
		t.Fatalf("sample failed: %v\nstderr=%s", err, stderr.String())
	}

	afterSnap := snapshotDir(t, fx.bareGit)
	if !slices.Equal(beforeSnap, afterSnap) {
		t.Fatalf("--git directory was modified by sample")
	}

	rawJSON, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read sample output: %v", err)
	}

	assertNoSensitiveLeaks(t, "sample JSON", string(rawJSON))
	assertNoSensitiveLeaks(t, "sample stdout", stdout.String())
	assertNoSensitiveLeaks(t, "sample stderr", stderr.String())

	var keyMap map[string]any
	if err := json.Unmarshal(rawJSON, &keyMap); err != nil {
		t.Fatalf("unmarshal sample JSON map: %v", err)
	}
	wantKeys := []string{
		"agreements", "change_conflicts_base", "clean", "clean_target",
		"conflict", "conflicting", "conflicting_target", "disagreements",
		"elapsed_seconds", "errors", "pool_questions", "repo",
		"sampled_questions", "seed", "stale_stacks",
	}
	gotKeys := slices.Sorted(maps.Keys(keyMap))
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("sample JSON keys = %v, want %v", gotKeys, wantKeys)
	}

	var got sampleOutput
	if err := json.Unmarshal(rawJSON, &got); err != nil {
		t.Fatalf("unmarshal sampleOutput: %v", err)
	}
	wantTotal := fx.expected.clean + fx.expected.conflict + fx.expected.changeConflictsBase
	wantConflicting := fx.expected.conflict + fx.expected.changeConflictsBase
	if got.Repo != fx.repo {
		t.Errorf("repo = %q, want %q", got.Repo, fx.repo)
	}
	if got.Seed != 42 {
		t.Errorf("seed = %d, want 42", got.Seed)
	}
	if got.CleanTarget != 3 || got.ConflictingTarget != 4 {
		t.Errorf("targets = (%d, %d), want (3, 4)", got.CleanTarget, got.ConflictingTarget)
	}
	if got.PoolQuestions != wantTotal || got.SampledQuestions != wantTotal {
		t.Errorf("pool/sampled = (%d, %d), want (%d, %d)", got.PoolQuestions, got.SampledQuestions, wantTotal, wantTotal)
	}
	if got.Clean != fx.expected.clean {
		t.Errorf("clean = %d, want %d", got.Clean, fx.expected.clean)
	}
	if got.Conflict != fx.expected.conflict {
		t.Errorf("conflict = %d, want %d", got.Conflict, fx.expected.conflict)
	}
	if got.ChangeConflictsBase != fx.expected.changeConflictsBase {
		t.Errorf("change_conflicts_base = %d, want %d", got.ChangeConflictsBase, fx.expected.changeConflictsBase)
	}
	if got.Conflicting != wantConflicting {
		t.Errorf("conflicting = %d, want %d", got.Conflicting, wantConflicting)
	}
	if got.Errors != 0 {
		t.Errorf("errors = %d, want 0", got.Errors)
	}
	if got.Disagreements != 0 {
		t.Errorf("disagreements = %d, want 0", got.Disagreements)
	}
	if got.Agreements != wantTotal {
		t.Errorf("agreements = %d, want %d", got.Agreements, wantTotal)
	}
	if got.ElapsedSeconds < 0 {
		t.Errorf("elapsed_seconds = %v, want >= 0", got.ElapsedSeconds)
	}
}

func TestSampleModePlainJSONAndWorktree(t *testing.T) {
	t.Parallel()
	fx := buildFixture(t)
	questionsPath := writeQuestionsPlain(t, fx.needed)
	outPath := filepath.Join(t.TempDir(), "sample-plain.json")

	beforeSnap := snapshotDir(t, fx.worktreeGit)
	beforeMainSnap := snapshotDir(t, fx.workGit)

	var stdout bytes.Buffer
	var stderr logtest.Buffer
	log := slog.New(logging.NewCloudHandler(&stderr))
	err := run(t.Context(), []string{
		"sample",
		"--git", fx.worktreeGit,
		"--questions", questionsPath,
		"--clean", "2",
		"--conflicting", "2",
		"--seed", "0",
		"--out", outPath,
	}, log, &stdout)
	if err != nil {
		t.Fatalf("sample on worktree failed: %v\nstderr=%s", err, stderr.String())
	}

	afterSnap := snapshotDir(t, fx.worktreeGit)
	if !slices.Equal(beforeSnap, afterSnap) {
		t.Fatalf("--git worktree was modified by sample")
	}
	afterMainSnap := snapshotDir(t, fx.workGit)
	if !slices.Equal(beforeMainSnap, afterMainSnap) {
		t.Fatalf("--git worktree main repo was modified by sample")
	}

	rawJSON, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read sample-plain.json: %v", err)
	}
	assertNoSensitiveLeaks(t, "sample plain JSON", string(rawJSON))
	assertNoSensitiveLeaks(t, "sample plain stdout", stdout.String())
	assertNoSensitiveLeaks(t, "sample plain stderr", stderr.String())

	var got sampleOutput
	if err := json.Unmarshal(rawJSON, &got); err != nil {
		t.Fatalf("unmarshal sampleOutput: %v", err)
	}
	if got.Disagreements != 0 || got.Agreements != len(fx.needed.Bases[1].Questions) {
		t.Errorf("agreements=%d disagreements=%d, want %d and 0", got.Agreements, got.Disagreements, len(fx.needed.Bases[1].Questions))
	}
}

func TestSampleModeReplaysTheQuestionsOfASHA256Clone(t *testing.T) {
	t.Parallel()
	fx := buildFixtureFormat(t, "sha256")
	if len(fx.base2) != 64 {
		t.Fatalf("control: the clone names its base %s, want 64 digits", fx.base2)
	}
	questionsPath := writeQuestionsPlain(t, fx.needed)
	for name, git := range map[string]string{"bare": fx.bareGit, "worktree": fx.worktreeGit} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			outPath := filepath.Join(t.TempDir(), "sample.json")
			var stdout bytes.Buffer
			var stderr logtest.Buffer
			err := run(t.Context(), []string{
				"sample",
				"--git", git,
				"--questions", questionsPath,
				"--clean", "3",
				"--conflicting", "4",
				"--out", outPath,
			}, slog.New(logging.NewCloudHandler(&stderr)), &stdout)
			if err != nil {
				t.Fatalf("sample failed: %v\nstderr=%s", err, stderr.String())
			}
			raw, err := os.ReadFile(outPath)
			if err != nil {
				t.Fatal(err)
			}
			var got sampleOutput
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Clean != fx.expected.clean || got.Conflict != fx.expected.conflict || got.ChangeConflictsBase != fx.expected.changeConflictsBase ||
				got.Errors != 0 || got.Disagreements != 0 {
				t.Errorf("sample = %+v, want %+v with no error and no disagreement", got, fx.expected)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestBoundMode(t *testing.T) {
	t.Parallel()
	fx := buildFixture(t)
	questionsPath := writeQuestionsGzip(t, fx.needed)

	cases := []struct {
		name     string
		cpu      string
		replicas string
		wantCPU  int
		wantRep  int
	}{
		{name: "cpu2_replicas1", cpu: "2", replicas: "1", wantCPU: 2, wantRep: 1},
		{name: "cpu1_replicas2", cpu: "1", replicas: "2", wantCPU: 1, wantRep: 2},
	}

	wantTotal := fx.expected.clean + fx.expected.conflict + fx.expected.changeConflictsBase

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outPath := filepath.Join(t.TempDir(), "out", tc.name+".json")
			var stdout bytes.Buffer
			var stderr logtest.Buffer
			log := slog.New(logging.NewCloudHandler(&stderr))

			err := run(t.Context(), []string{
				"bound",
				"--repo", fx.repo,
				"--git", fx.bareGit,
				"--questions", questionsPath,
				"--cpu", tc.cpu,
				"--replicas", tc.replicas,
				"--out", outPath,
			}, log, &stdout)
			if err != nil {
				t.Fatalf("bound failed: %v\nstderr=%s", err, stderr.String())
			}

			rawJSON, err := os.ReadFile(outPath)
			if err != nil {
				t.Fatalf("read bound JSON: %v", err)
			}
			assertNoSensitiveLeaks(t, "bound JSON", string(rawJSON))
			assertNoSensitiveLeaks(t, "bound stdout", stdout.String())
			assertNoSensitiveLeaks(t, "bound stderr", stderr.String())

			var keyMap map[string]any
			if err := json.Unmarshal(rawJSON, &keyMap); err != nil {
				t.Fatalf("unmarshal bound JSON map: %v", err)
			}
			wantKeys := []string{"cold_target", "cpu", "origin", "replicas", "repo", "total_cpu", "warm_setup", "warm_target"}
			gotKeys := slices.Sorted(maps.Keys(keyMap))
			if !slices.Equal(gotKeys, wantKeys) {
				t.Fatalf("bound JSON keys = %v, want %v", gotKeys, wantKeys)
			}

			var got boundOutput
			if err := json.Unmarshal(rawJSON, &got); err != nil {
				t.Fatalf("unmarshal boundOutput: %v", err)
			}
			if got.Repo != fx.repo {
				t.Errorf("repo = %q, want %q", got.Repo, fx.repo)
			}
			if got.CPU != tc.wantCPU || got.Replicas != tc.wantRep || got.TotalCPU != tc.wantCPU*tc.wantRep {
				t.Errorf("sizing = (cpu=%d, replicas=%d, total=%d), want (%d, %d, %d)",
					got.CPU, got.Replicas, got.TotalCPU, tc.wantCPU, tc.wantRep, tc.wantCPU*tc.wantRep)
			}
			if got.Origin != "file" {
				t.Errorf("origin = %q, want %q for --git", got.Origin, "file")
			}

			if got.WarmSetup.Questions != wantTotal || got.WarmSetup.Answered != wantTotal || got.WarmSetup.Errors != 0 {
				t.Errorf("warm_setup = %+v, want questions=%d answered=%d errors=0", got.WarmSetup, wantTotal, wantTotal)
			}
			if got.WarmSetup.WallSeconds < 0 {
				t.Errorf("warm_setup.wall_seconds = %v, want >= 0", got.WarmSetup.WallSeconds)
			}

			checkTarget := func(label string, s boundTargetStats) {
				t.Helper()
				if s.Questions != wantTotal || s.Answered != wantTotal || s.Errors != 0 {
					t.Errorf("%s counts = %+v, want questions=%d answered=%d errors=0", label, s, wantTotal, wantTotal)
				}
				if s.Clean != fx.expected.clean || s.Conflict != fx.expected.conflict || s.ChangeConflictsBase != fx.expected.changeConflictsBase {
					t.Errorf("%s verdicts = (clean=%d conflict=%d base=%d), want (%d, %d, %d)",
						label, s.Clean, s.Conflict, s.ChangeConflictsBase,
						fx.expected.clean, fx.expected.conflict, fx.expected.changeConflictsBase)
				}
				if !s.Within300s {
					t.Errorf("%s within_300s = false, want true", label)
				}
				if s.AnsweredWithin300s != wantTotal {
					t.Errorf("%s answered_within_300s = %d, want %d", label, s.AnsweredWithin300s, wantTotal)
				}
				if s.WallSeconds < 0 {
					t.Errorf("%s wall_seconds = %v, want >= 0", label, s.WallSeconds)
				}
			}

			checkTarget("warm_target", got.WarmTarget)
			checkTarget("cold_target", got.ColdTarget.boundTargetStats)
			if got.ColdTarget.PassesNeeded < 1 {
				t.Errorf("cold_target.passes_needed = %d, want >= 1", got.ColdTarget.PassesNeeded)
			}

			if n := len(got.WarmTarget.Maintenance); n != 1 {
				t.Fatalf("warm_target.maintenance holds %d passes, want 1: %+v", n, got.WarmTarget.Maintenance)
			}
			pass := got.WarmTarget.Maintenance[0]
			if pass.Failed || pass.HeldSeconds < 0 || pass.HeldSeconds > pass.TotalSeconds {
				t.Errorf("warm_target pass = %+v, want a pass that held the questions off no longer than it ran", pass)
			}
			if got.WarmTarget.MaintenanceHeldSecondsMax != pass.HeldSeconds {
				t.Errorf("warm_target.maintenance_held_seconds_max = %v, want the one pass's %v", got.WarmTarget.MaintenanceHeldSecondsMax, pass.HeldSeconds)
			}
			if n := len(got.WarmSetup.Maintenance); n != 0 {
				t.Errorf("warm_setup.maintenance holds %d passes, want 0", n)
			}
			if n := len(got.ColdTarget.Maintenance); n != 0 {
				t.Errorf("cold_target.maintenance holds %d passes, want 0: no pass is placed in the cold workers", n)
			}
			if c := got.WarmTarget.Git["merge-tree"]; c.Calls <= 0 || c.Seconds <= 0 {
				t.Errorf("warm_target.git[merge-tree] = %+v, want the phase's merge-tree calls", c)
			}
			if c := got.WarmTarget.Git["pack-objects"]; c.Calls > 1 {
				t.Errorf("warm_target.git[pack-objects] = %+v, want at most the placed pass's one roll-up", c)
			}
			for label, s := range map[string]boundPhaseStats{
				"warm_setup":  got.WarmSetup.boundPhaseStats,
				"warm_target": got.WarmTarget.boundPhaseStats,
				"cold_target": got.ColdTarget.boundPhaseStats,
			} {
				if len(s.BaseMoves) != 1 || s.BaseMoves[0].Failed || s.BaseMoves[0].HeldSeconds < 0 || s.BaseMoveHeldSecondsMax != s.BaseMoves[0].HeldSeconds {
					t.Errorf("%s.base_moves = %+v (held max %v), want the one move of its first request", label, s.BaseMoves, s.BaseMoveHeldSecondsMax)
				}
			}
		})
	}

	t.Run("single_base_skips_warm_setup", func(t *testing.T) {
		t.Parallel()
		singleNeeded := neededSet{
			Repo:  fx.repo,
			Bases: []neededBase{fx.needed.Bases[1]},
		}
		singlePath := writeQuestionsGzip(t, singleNeeded)
		outPath := filepath.Join(t.TempDir(), "single-base.json")
		var stdout bytes.Buffer
		var stderr logtest.Buffer
		log := slog.New(logging.NewCloudHandler(&stderr))

		err := run(t.Context(), []string{
			"bound",
			"--repo", fx.repo,
			"--git", fx.bareGit,
			"--questions", singlePath,
			"--cpu", "1",
			"--replicas", "1",
			"--out", outPath,
		}, log, &stdout)
		if err != nil {
			t.Fatalf("single-base bound failed: %v\nstderr=%s", err, stderr.String())
		}
		rawJSON, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("read single-base bound JSON: %v", err)
		}
		assertNoSensitiveLeaks(t, "single-base bound JSON", string(rawJSON))
		assertNoSensitiveLeaks(t, "single-base bound stdout", stdout.String())
		assertNoSensitiveLeaks(t, "single-base bound stderr", stderr.String())

		var got boundOutput
		if err := json.Unmarshal(rawJSON, &got); err != nil {
			t.Fatalf("unmarshal single-base boundOutput: %v", err)
		}
		if got.WarmSetup.Questions != 0 || got.WarmSetup.Answered != 0 || got.WarmSetup.WallSeconds != 0 {
			t.Errorf("warm_setup = %+v, want zero stats when skipped", got.WarmSetup)
		}
		if got.WarmTarget.Answered != wantTotal || got.ColdTarget.Answered != wantTotal {
			t.Errorf("answered = (warm=%d, cold=%d), want (%d, %d)", got.WarmTarget.Answered, got.ColdTarget.Answered, wantTotal, wantTotal)
		}
		if n := len(got.WarmTarget.Maintenance); n != 0 {
			t.Errorf("warm_target.maintenance holds %d passes, want 0: a single base has no warm setup to make the repository first", n)
		}
		if n := len(got.WarmTarget.BaseMoves); n != 1 {
			t.Errorf("warm_target.base_moves holds %d moves, want 1: the first request moves the base from none", n)
		}
	})

	t.Run("maintain_at_0_places_no_pass", func(t *testing.T) {
		t.Parallel()
		outPath := filepath.Join(t.TempDir(), "no-maintenance.json")
		var stdout bytes.Buffer
		var stderr logtest.Buffer
		log := slog.New(logging.NewCloudHandler(&stderr))

		err := run(t.Context(), []string{
			"bound",
			"--repo", fx.repo,
			"--git", fx.bareGit,
			"--questions", questionsPath,
			"--cpu", "1",
			"--replicas", "1",
			"--maintain-at", "0",
			"--out", outPath,
		}, log, &stdout)
		if err != nil {
			t.Fatalf("bound --maintain-at 0 failed: %v\nstderr=%s", err, stderr.String())
		}
		rawJSON, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("read no-maintenance bound JSON: %v", err)
		}
		assertNoSensitiveLeaks(t, "no-maintenance bound JSON", string(rawJSON))
		assertNoSensitiveLeaks(t, "no-maintenance bound stdout", stdout.String())
		assertNoSensitiveLeaks(t, "no-maintenance bound stderr", stderr.String())

		var got boundOutput
		if err := json.Unmarshal(rawJSON, &got); err != nil {
			t.Fatalf("unmarshal no-maintenance boundOutput: %v", err)
		}
		if n := len(got.WarmTarget.Maintenance); n != 0 {
			t.Errorf("warm_target.maintenance holds %d passes, want 0 with --maintain-at 0", n)
		}
		if got.WarmTarget.MaintenanceHeldSecondsMax != 0 {
			t.Errorf("warm_target.maintenance_held_seconds_max = %v, want 0 with no pass", got.WarmTarget.MaintenanceHeldSecondsMax)
		}
		if got.WarmTarget.Answered != wantTotal || got.WarmTarget.Errors != 0 {
			t.Errorf("warm_target counts = %+v, want answered=%d errors=0", got.WarmTarget, wantTotal)
		}
	})

	t.Run("errors_prevent_within_300s", func(t *testing.T) {
		t.Parallel()
		missingSHA := strings.Repeat("f", 40)
		errNeeded := neededSet{
			Repo: fx.repo,
			Bases: []neededBase{{
				Base: fx.base2,
				Questions: []conflicts.Question{
					fx.needed.Bases[1].Questions[0],
					{Head: missingSHA, Protected: fx.needed.Bases[1].Questions[0].Protected},
				},
			}},
		}
		errPath := writeQuestionsPlain(t, errNeeded)
		outPath := filepath.Join(t.TempDir(), "error-bound.json")
		var stdout bytes.Buffer
		var stderr logtest.Buffer
		log := slog.New(logging.NewCloudHandler(&stderr))

		err := run(t.Context(), []string{
			"bound",
			"--repo", fx.repo,
			"--git", fx.bareGit,
			"--questions", errPath,
			"--cpu", "1",
			"--replicas", "1",
			"--out", outPath,
		}, log, &stdout)
		if err != nil {
			t.Fatalf("error-bound failed: %v\nstderr=%s", err, stderr.String())
		}
		rawJSON, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("read error-bound JSON: %v", err)
		}
		assertNoSensitiveLeaks(t, "error-bound JSON", string(rawJSON))
		assertNoSensitiveLeaks(t, "error-bound stdout", stdout.String())
		assertNoSensitiveLeaks(t, "error-bound stderr", stderr.String())

		var got boundOutput
		if err := json.Unmarshal(rawJSON, &got); err != nil {
			t.Fatalf("unmarshal error-bound boundOutput: %v", err)
		}
		for label, s := range map[string]boundTargetStats{
			"warm_target": got.WarmTarget,
			"cold_target": got.ColdTarget.boundTargetStats,
		} {
			if s.Questions != 2 || s.Answered != 1 || s.Errors != 1 {
				t.Errorf("%s counts = %+v, want questions=2 answered=1 errors=1", label, s)
			}
			if s.WallSeconds > boundTargetWindow.Seconds() {
				t.Errorf("%s wall_seconds = %v, want <= %v", label, s.WallSeconds, boundTargetWindow.Seconds())
			}
			if s.Within300s {
				t.Errorf("%s within_300s = true, want false when errors=%d", label, s.Errors)
			}
		}
	})
}

// TestAnInterruptEndsTheMaintenancePassThatBoundWaitsFor: the end of the tool's context, as on
// Ctrl-C, ends a worker pool's maintenance pass whose git waits, here for the lock of the
// repository's packed refs, so the wait for the pool's passes that bound makes after a phase's
// questions ends with it. A terminal's interrupt does not reach that git, whose process group is
// its own.
func TestAnInterruptEndsTheMaintenancePassThatBoundWaitsFor(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	pool, err := startWorkerPool(ctx, o.URL(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.close)
	forward := func() {
		t.Helper()
		r, err := pool.clients[0].ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: base, To: base}}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Answers[0].Error != "" {
			t.Fatalf("pair %s: %s", base, r.Answers[0].Error)
		}
	}
	forward()
	repository := filepath.Join(pool.root, "replica-0", "o", "r")
	o.Git(t, repository, "config", "--file", filepath.Join(repository, "config"), "core.packedRefsTimeout", "-1")
	if err := os.WriteFile(filepath.Join(repository, "packed-refs.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := conflicts.MaintainAfter(pool.handlers[0], "o/r", 1); err != nil {
		t.Fatal(err)
	}
	forward()
	interrupt()
	ended := make(chan struct{})
	go func() {
		pool.waitMaintenance()
		close(ended)
	}()
	if _, done := testwait.Within(ended, 20*time.Second); !done {
		t.Fatal("the pool's maintenance pass, whose git waits for the lock of the packed refs, had not ended 20s after the end of the tool's context")
	}
	if st, ok := conflicts.Stats(pool.handlers[0], "o/r"); !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error == "" {
		t.Fatalf("maintenance stats = %+v (ok=%v), want 1 pass that the end of the context ended", st.Maintenance, ok)
	}
}

func TestCLIErrors(t *testing.T) {
	t.Parallel()
	dummyGit := t.TempDir()
	sha := strings.Repeat("a", 40)
	questionsPath := writeQuestionsGzip(t, neededSet{
		Repo: "o/r",
		Bases: []neededBase{{
			Base:      sha,
			Questions: []conflicts.Question{{Head: sha, Protected: sha}},
		}},
	})
	badSHAPath := writeQuestionsPlain(t, neededSet{
		Repo: "o/r",
		Bases: []neededBase{{
			Base:      "not-a-sha",
			Questions: []conflicts.Question{{Head: sha, Protected: sha}},
		}},
	})
	emptyWarmPath := writeQuestionsPlain(t, neededSet{
		Repo: "o/r",
		Bases: []neededBase{
			{Base: strings.Repeat("b", 40)},
			{Base: sha, Questions: []conflicts.Question{{Head: sha, Protected: sha}}},
		},
	})
	outPath := filepath.Join(t.TempDir(), "out.json")

	cases := []struct {
		name    string
		args    []string
		wantSub string
		notSub  string
	}{
		{
			name:    "no subcommand",
			args:    nil,
			wantSub: "missing subcommand",
		},
		{
			name:    "unknown subcommand",
			args:    []string{"bogus"},
			wantSub: "unknown subcommand",
		},
		{
			name:    "sample missing git",
			args:    []string{"sample", "--questions", questionsPath, "--out", outPath},
			wantSub: "--git is required",
		},
		{
			name:    "sample missing questions",
			args:    []string{"sample", "--git", dummyGit, "--out", outPath},
			wantSub: "--questions is required",
		},
		{
			name:    "sample missing out",
			args:    []string{"sample", "--git", dummyGit, "--questions", questionsPath},
			wantSub: "--out is required",
		},
		{
			name:    "sample repo mismatch",
			args:    []string{"sample", "--repo", "other/repo", "--git", dummyGit, "--questions", questionsPath, "--out", outPath},
			wantSub: "does not match",
		},
		{
			name:    "sample bad base sha",
			args:    []string{"sample", "--git", dummyGit, "--questions", badSHAPath, "--out", outPath},
			wantSub: "not a whole commit id",
		},
		{
			name:    "sample non-positive clean",
			args:    []string{"sample", "--git", dummyGit, "--questions", questionsPath, "--clean", "0", "--out", outPath},
			wantSub: "--clean must be > 0",
		},
		{
			name:    "sample non-positive conflicting",
			args:    []string{"sample", "--git", dummyGit, "--questions", questionsPath, "--conflicting", "-1", "--out", outPath},
			wantSub: "--conflicting must be > 0",
		},
		{
			name:    "sample negative seed",
			args:    []string{"sample", "--git", dummyGit, "--questions", questionsPath, "--seed", "-1", "--out", outPath},
			wantSub: "--seed must be >= 0",
		},
		{
			name:    "sample negative parallel",
			args:    []string{"sample", "--git", dummyGit, "--questions", questionsPath, "--parallel", "-1", "--out", outPath},
			wantSub: "--parallel must be >= 0",
		},
		{
			name:    "bound missing git and origin",
			args:    []string{"bound", "--questions", questionsPath, "--out", outPath},
			wantSub: "--git or --origin is required",
		},
		{
			name:    "bound git and origin",
			args:    []string{"bound", "--git", dummyGit, "--origin", "https://github.com", "--questions", questionsPath, "--out", outPath},
			wantSub: "not both",
		},
		{
			name:    "bound http origin",
			args:    []string{"bound", "--origin", "http://github.com", "--questions", questionsPath, "--out", outPath},
			wantSub: "--origin must be an https:// URL",
		},
		{
			name:    "bound origin with path",
			args:    []string{"bound", "--origin", "https://github.com/o", "--questions", questionsPath, "--out", outPath},
			wantSub: "--origin must be an https:// URL",
		},
		{
			name:    "bound origin with user info",
			args:    []string{"bound", "--origin", "https://someone@github.com", "--questions", questionsPath, "--out", outPath},
			wantSub: "--origin must be an https:// URL",
			notSub:  "someone",
		},
		{
			name:    "bound origin with query",
			args:    []string{"bound", "--origin", "https://github.com?x=1", "--questions", questionsPath, "--out", outPath},
			wantSub: "--origin must be an https:// URL",
		},
		{
			name:    "bound origin without host",
			args:    []string{"bound", "--origin", "https://", "--questions", questionsPath, "--out", outPath},
			wantSub: "--origin must be an https:// URL",
		},
		{
			name:    "bound maintain-at above 1",
			args:    []string{"bound", "--git", dummyGit, "--questions", questionsPath, "--maintain-at", "1.5", "--out", outPath},
			wantSub: "--maintain-at must be between 0 and 1",
		},
		{
			name:    "bound maintain-at below 0",
			args:    []string{"bound", "--git", dummyGit, "--questions", questionsPath, "--maintain-at", "-0.1", "--out", outPath},
			wantSub: "--maintain-at must be between 0 and 1",
		},
		{
			name:    "bound empty warm base",
			args:    []string{"bound", "--git", dummyGit, "--questions", emptyWarmPath, "--out", outPath},
			wantSub: "the warm base (the questions file's first base) holds no question",
		},
		{
			name:    "bound missing questions",
			args:    []string{"bound", "--git", dummyGit, "--out", outPath},
			wantSub: "--questions is required",
		},
		{
			name:    "bound missing out",
			args:    []string{"bound", "--git", dummyGit, "--questions", questionsPath},
			wantSub: "--out is required",
		},
		{
			name:    "bound repo mismatch",
			args:    []string{"bound", "--repo", "other/repo", "--git", dummyGit, "--questions", questionsPath, "--out", outPath},
			wantSub: "does not match",
		},
		{
			name:    "bound non-positive cpu",
			args:    []string{"bound", "--git", dummyGit, "--questions", questionsPath, "--cpu", "0", "--out", outPath},
			wantSub: "--cpu must be > 0",
		},
		{
			name:    "bound non-positive replicas",
			args:    []string{"bound", "--git", dummyGit, "--questions", questionsPath, "--replicas", "0", "--out", outPath},
			wantSub: "--replicas must be > 0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout bytes.Buffer
			var stderr logtest.Buffer
			log := slog.New(logging.NewCloudHandler(&stderr))
			err := run(t.Context(), tc.args, log, &stdout)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
			if tc.notSub != "" && strings.Contains(err.Error(), tc.notSub) {
				t.Fatalf("error = %q echoes %q", err.Error(), tc.notSub)
			}
			assertNoSensitiveLeaks(t, "error message", err.Error())
		})
	}
}

func TestReplayRefusesEmptyTarget(t *testing.T) {
	t.Parallel()
	fx := buildFixture(t)
	needed := fx.needed
	needed.Bases[len(needed.Bases)-1].Questions = nil
	questionsPath := writeQuestionsGzip(t, needed)
	for _, mode := range []string{"sample", "bound"} {
		t.Run(mode, func(t *testing.T) {
			outPath := filepath.Join(t.TempDir(), "result.json")
			var stdout bytes.Buffer
			err := run(t.Context(), []string{
				mode,
				"--repo", fx.repo,
				"--git", fx.bareGit,
				"--questions", questionsPath,
				"--out", outPath,
			}, slog.New(slog.DiscardHandler), &stdout)
			if err == nil {
				t.Fatalf("%s reported success without asking any target questions: %s", mode, stdout.String())
			}
			if _, err := os.Stat(outPath); !os.IsNotExist(err) {
				t.Fatalf("%s wrote a result for an empty target or could not check for it: stat error %v", mode, err)
			}
		})
	}
}

func TestAnswersEqual(t *testing.T) {
	t.Parallel()
	q := conflicts.Question{
		Below:     "",
		Head:      strings.Repeat("a", 40),
		Protected: strings.Repeat("b", 40),
	}
	base := conflicts.Answer{
		Question:  q,
		Verdict:   conflicts.VerdictConflict,
		Files:     []string{"a.txt", "b.txt"},
		FileCount: 2,
		Method:    conflicts.MethodVersion,
	}
	if !answersEqual(base, base) {
		t.Fatal("identical answers must be equal")
	}

	diffVerdict := base
	diffVerdict.Verdict = conflicts.VerdictClean
	if answersEqual(base, diffVerdict) {
		t.Fatal("different verdicts must not be equal")
	}

	diffFiles := base
	diffFiles.Files = []string{"a.txt"}
	if answersEqual(base, diffFiles) {
		t.Fatal("different files must not be equal")
	}

	diffCount := base
	diffCount.FileCount = 3
	if answersEqual(base, diffCount) {
		t.Fatal("different file counts must not be equal")
	}

	diffErr := base
	diffErr.Error = "boom"
	if answersEqual(base, diffErr) {
		t.Fatal("different errors must not be equal")
	}

	diffMethod := base
	diffMethod.Method = conflicts.MethodVersion + 1
	if answersEqual(base, diffMethod) {
		t.Fatal("different methods must not be equal")
	}
}
