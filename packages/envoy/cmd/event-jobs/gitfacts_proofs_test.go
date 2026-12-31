package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

const proofRepo = "example-org/linux-exp-example"

const auditedToolchain = "theorem-labs/lean4:v4.36-r24-2a14131aee"

type proofHistory struct {
	*factsFixture
	base string
}

func newProofHistory(t *testing.T, repository string, files map[string]string) *proofHistory {
	t.Helper()
	all := map[string]string{"lean-toolchain": auditedToolchain + "\n", "lake-manifest.json": `{"version": "1.1.0", "packages": []}`,
		"lakefile.toml": "name = \"a\"\n\n[[lean_lib]]\nname = \"Linux\"\n"}
	maps.Copy(all, files)
	maps.DeleteFunc(all, func(_, text string) bool { return text == "" })
	h := &proofHistory{factsFixture: newFactsFixtureOf(t, repository)}
	h.base = h.remote.commit(factsAt(-20), "base", all)
	return h
}

func TestMergeProofsJobJoinsOnlyExactMergedCloses(t *testing.T) {
	t.Parallel()
	stamp := factsAt(1).Add(time.Minute)
	for _, tc := range []struct {
		name   string
		closes func(mergedClose) []mergedClose
		state  string
		pr     uint64
		timed  bool
	}{
		{"exact", func(c mergedClose) []mergedClose { return []mergedClose{c} }, "matched", 5, true},
		{"no close", func(mergedClose) []mergedClose { return nil }, "none", 0, false},
		{"wrong SHA", func(c mergedClose) []mergedClose {
			c.SHA = strings.Repeat("a", 40)
			return []mergedClose{c}
		}, "none", 0, false},
		{"unrelated SHA", func(c mergedClose) []mergedClose {
			other := c
			other.Number, other.SHA = 6, strings.Repeat("a", 40)
			return []mergedClose{other, c}
		}, "matched", 5, true},
		{"missing ID", func(c mergedClose) []mergedClose { c.RepositoryID = 0; return []mergedClose{c} }, "none", 0, false},
		{"wrong ID", func(c mergedClose) []mergedClose { c.RepositoryID++; return []mergedClose{c} }, "none", 0, false},
		{"redelivery", func(c mergedClose) []mergedClose { return []mergedClose{c, c} }, "matched", 5, true},
		{"two PRs", func(c mergedClose) []mergedClose {
			other := c
			other.Number = 6
			return []mergedClose{c, other}
		}, "conflict", 0, false},
		{"three PRs", func(c mergedClose) []mergedClose {
			other, third := c, c
			other.Number, third.Number = 6, 7
			return []mergedClose{c, other, third}
		}, "conflict", 0, false},
		{"one PR on two SHAs", func(c mergedClose) []mergedClose {
			other := c
			other.SHA = strings.Repeat("a", 40)
			return []mergedClose{c, other}
		}, "conflict", 0, false},
		{"two merge times", func(c mergedClose) []mergedClose {
			other := c
			other.MergedMillis++
			return []mergedClose{c, other}
		}, "conflict", 0, false},
		{"missing time", func(c mergedClose) []mergedClose { c.MergedMillis = 0; return []mergedClose{c} }, "matched", 5, false},
		{"deduplicated time", func(c mergedClose) []mergedClose {
			other := c
			other.MergedMillis = 0
			return []mergedClose{other, c}
		}, "matched", 5, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newProofJobFixture(t)
			sha := h.proofCommit(h.anchor, 1)
			h.answer[sha] = proofJobComplete
			h.store.closes = tc.closes(mergedClose{Number: 5, RepositoryID: proofJobRepoID, SHA: sha, MergedMillis: stamp.UnixMilli()})
			h.publish(sha)
			h.runOK()
			wantTime := ""
			if tc.timed {
				wantTime = stamp.Format(millisLayout)
			}
			row := h.final(sha)
			h.wantAttribution(row, tc.state, tc.pr, wantTime)
			h.wantEvidence(row, "declarations_complete", proofJobKnownFiles)
		})
	}
}

func TestMergeProofsJobRepairsAttributionFromStoredCloses(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.commit(h.anchor, 1)
	h.publish(a)
	h.runOK()
	initial := h.final(a)
	h.wantAttribution(initial, "none", 0, "")

	closeA := mergedClose{Number: 5, RepositoryID: proofJobRepoID, SHA: a}
	h.store.closes = []mergedClose{closeA}
	h.runOK()
	untimed := h.final(a)
	h.wantAttribution(untimed, "matched", 5, "")

	stamp := factsAt(1).Add(time.Minute)
	timedClose := closeA
	timedClose.MergedMillis = stamp.UnixMilli()
	h.store.closes = []mergedClose{closeA, timedClose}
	h.runOK()
	timed := h.final(a)
	h.wantAttribution(timed, "matched", 5, stamp.Format(millisLayout))
	if !(initial.RunAt < untimed.RunAt && untimed.RunAt < timed.RunAt) {
		t.Fatalf("attribution changes did not advance versions: %s, %s, %s", initial.RunAt, untimed.RunAt, timed.RunAt)
	}
	h.store.closes = []mergedClose{closeA}
	h.runOK()
	h.wantAttribution(h.final(a), "matched", 5, stamp.Format(millisLayout))
	h.store.closes = nil
	h.runOK()
	h.wantAttribution(h.final(a), "matched", 5, stamp.Format(millisLayout))
	h.wantInserted(a, a, a)

	b := h.commit(a, 2)
	h.publish(b)
	closeB := mergedClose{Number: 5, RepositoryID: proofJobRepoID, SHA: b, MergedMillis: factsAt(2).UnixMilli()}
	h.store.closes = []mergedClose{closeB}
	h.runOK()
	h.wantInserted(a, a, a, b, a)
	if row := h.final(a); row.RunAt <= timed.RunAt {
		t.Fatalf("conflict version = %s, want a version after %s", row.RunAt, timed.RunAt)
	}
	h.wantAttribution(h.final(a), "conflict", 0, "")
	h.wantAttribution(h.final(b), "conflict", 0, "")

	h.store.closes = []mergedClose{timedClose, timedClose}
	h.runOK()
	h.wantInserted(a, a, a, b, a)
	h.wantReads([]string{a, b}, []string{h.anchor, a})
	for _, sha := range []string{a, b} {
		row := h.final(sha)
		h.wantAttribution(row, "conflict", 0, "")
		h.wantEvidence(row, "no_lean_or_rocq_file", `[]`)
		h.wantAttempts(sha, 1)
	}
}

func TestMergeProofsJobRefusesUnverifiedRepositoryBinding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch, repo, want string
		id                       uint64
	}{
		{"changed ID", "main", proofJobRepo, "repository name or ID differs", proofJobRepoID + 1},
		{"changed ref", "other", proofJobRepo, "default ref differs", proofJobRepoID},
		{"unlisted repository", "main", "example-org/not-listed", "absent from the active repository list", proofJobRepoID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newProofJobFixture(t)
			known := h.commit(h.anchor, 1)
			h.publish(known)
			h.runOK()
			before := h.final(known)
			next := h.commit(known, 2)
			h.publish(next)
			job := cutoverProofJob(t, h)
			job.sources[0].Repository = tc.repo
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/"+proofJobRepo {
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, tc.id, proofJobRepo, tc.branch)
			}))
			t.Cleanup(hub.Close)
			job.github = newGitHubClient(hub.URL, "fixture-token", hub.Client().Transport)
			err := runCutoverProofJob(t, h, job)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("writer under the changed binding returned %v, want %q", err, tc.want)
			}
			h.wantInserted(known)
			h.wantReads([]string{known}, []string{h.anchor})
			if rows := h.finalRows(); !reflect.DeepEqual(rows, []proofJobWireRow{before}) {
				t.Fatalf("proof rows after the refusal = %+v, want the original row %+v", rows, before)
			}
		})
	}
}

func cutoverProofJob(t *testing.T, h *proofJobFixture) *mergeProofsJob {
	t.Helper()
	store, err := newClickhouseGitStore(t.Context(), h.store.server.URL, telemetry.Login{User: "merge_proofs", Password: proofJobPassword})
	if err != nil {
		t.Fatal(err)
	}
	return &mergeProofsJob{
		store:    &clickhouseMergeProofStore{clickhouseGitStore: store, quorum: 2},
		github:   newGitHubClient(h.github.URL, "fixture-token", h.github.Client().Transport),
		git:      gitFactsJob{git: "git", gitEnv: h.remote.env, home: h.workDir},
		gitBase:  h.remote.base,
		workDir:  h.workDir,
		sources:  []mergeProofSource{{Repository: proofJobRepo, RepositoryID: proofJobRepoID, DefaultRef: proofJobRef, WalkFromExclusive: h.anchor}},
		now:      func() time.Time { return h.now },
		readRows: h.readMergeProofRows,
		newLimit: h.newLimit,
	}
}

func runCutoverProofJob(t *testing.T, h *proofJobFixture, job *mergeProofsJob) error {
	t.Helper()
	h.store.mu.Lock()
	h.store.mu.Unlock()
	err := job.run(t.Context())
	h.store.mu.Lock()
	h.store.mu.Unlock()
	return err
}

func useCutoverProofReader(h *proofJobFixture, job *mergeProofsJob, env *leanEnv) {
	job.readRows = func(ctx context.Context, read *repoRead, pairs []mergePair) ([]mergeProofRow, error) {
		h.reads = append(h.reads, pairs...)
		return env.readMergeProofRows(ctx, read, pairs)
	}
}

func TestMergeProofsJobPreservesGitPathsAndOrder(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	const oldPath = "old/quote\" back\\slash\ttab\nline.v"
	const newPath = "new/moved\" back\\slash\ttab\nline.v"
	content := lines("(* proof fixture *)", 1, 20)
	const secondFile = "Other.v"
	base := h.remote.commitOn(h.anchor, factsAt(1), "Add a source", map[string]string{oldPath: content})
	changes := map[string]string{oldPath: "", newPath: content + "(* edit *)\n"}
	filler := map[string]string{}
	for i := range 40 {
		from, to := fmt.Sprintf("old/%d.txt", i), fmt.Sprintf("new/moved-%d.txt", i)
		filler[from] = lines(fmt.Sprint(i), 1, 20)
		changes[from], changes[to] = "", filler[from]+"edit\n"
	}
	loaded := h.remote.commitOn(base, factsAt(2), "Add unrelated files", filler)
	changes[secondFile] = "Theorem other : True. Proof. exact I. Qed.\n"
	renamed := h.remote.commitOn(loaded, factsAt(3), "Move source and other files", changes)
	const keptPath = "kept/quote\" back\\slash\ttab\nline.v"
	moved := h.remote.commitOn(renamed, factsAt(4), "Move the source without edits", map[string]string{newPath: "", keptPath: changes[newPath]})
	deleted := h.remote.commitOn(moved, factsAt(5), "Delete source", map[string]string{keptPath: ""})
	head := h.remote.commitOn(loaded, factsAt(5), "Work on another branch", map[string]string{
		"Notes.md": "notes\n",
		"Side.v":   "Theorem side : True. Proof. exact I. Qed.\n",
		"Tail.v":   "Theorem tail : True. Proof. exact I. Qed.\n",
	})
	merge := h.remote.forwardMerge(factsAt(6), deleted, head)
	for sha, parent := range map[string]string{base: h.anchor, loaded: base, renamed: loaded, moved: renamed, deleted: moved, merge: deleted} {
		h.parents[sha] = parent
	}
	h.publish(merge)
	limitedDiff := h.remote.git(h.remote.work, nil, "-c", "diff.renameLimit=1", "diff", "--name-status", "-M", loaded, renamed)
	if !strings.Contains(limitedDiff, "D\t\"old/quote") {
		t.Fatalf("control: Git with a low rename limit did not report the original path as a deletion:\n%s", limitedDiff)
	}
	job := cutoverProofJob(t, h)
	git := job.git
	git.git = gitWrapper(t, `if [ "$1" = diff-tree ]; then set -- -c diff.renameLimit=1 "$@"; fi`)
	env := leanEnv{git: git}
	useCutoverProofReader(h, job, &env)
	if err := runCutoverProofJob(t, h, job); err != nil {
		t.Fatal(err)
	}
	h.wantInserted(base, loaded, renamed, moved, deleted, merge)
	h.wantReads([]string{base, loaded, renamed, moved, deleted, merge}, []string{h.anchor, base, loaded, renamed, moved, deleted})
	h.wantEvidence(h.final(base), "declarations_incomplete", fmt.Sprintf(`[{"old_path":"","new_path":%q,"status":"added","before_count":null,"after_count":null,"complete":0,"declarations":[],"reason":"rocq_not_read"}]`, oldPath))
	h.wantEvidence(h.final(renamed), "declarations_incomplete", fmt.Sprintf(`[
		{"old_path":"","new_path":"Other.v","status":"added","before_count":null,"after_count":null,"complete":0,"declarations":[],"reason":"rocq_not_read"},
		{"old_path":%q,"new_path":%q,"status":"renamed","before_count":null,"after_count":null,"complete":0,"declarations":[],"reason":"rocq_not_read"}
	]`, oldPath, newPath))
	h.wantEvidence(h.final(moved), "declarations_incomplete", fmt.Sprintf(`[{"old_path":%q,"new_path":%q,"status":"renamed","before_count":null,"after_count":null,"complete":0,"declarations":[],"reason":"rocq_not_read"}]`, newPath, keptPath))
	h.wantEvidence(h.final(deleted), "declarations_incomplete", fmt.Sprintf(`[{"old_path":%q,"new_path":"","status":"deleted","before_count":null,"after_count":null,"complete":0,"declarations":[],"reason":"rocq_not_read"}]`, keptPath))
	h.wantEvidence(h.final(loaded), "no_lean_or_rocq_file", `[]`)
	h.wantEvidence(h.final(merge), "declarations_incomplete", `[
		{"old_path":"","new_path":"Side.v","status":"added","before_count":null,"after_count":null,"complete":0,"declarations":[],"reason":"rocq_not_read"},
		{"old_path":"","new_path":"Tail.v","status":"added","before_count":null,"after_count":null,"complete":0,"declarations":[],"reason":"rocq_not_read"}
	]`)
}

func cutoverLeanEnv(t *testing.T, h *proofJobFixture, git gitFactsJob) *leanEnv {
	t.Helper()
	const hash = "0123456789abcdef0123456789abcdef01234567"
	work := t.TempDir()
	bin := filepath.Join(work, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	lean := `case "$1" in
--githash)
	printf '%s\n' '` + hash + `'
	;;
--load-dynlib=*)
	test "$4" = options || exit 2
	shift 5
	for file do
		printf '{"file":"%s","module":"%s","options":{},"lean_path":[]}\n' "$file" "${file%.lean}"
	done
	;;
--run)
	test "$3" = read || exit 2
	count=0
	if test "$(git rev-parse HEAD)" = '` + h.anchor + `'; then count=1; fi
	printf '{"v":1,"file":"%s","module":"%s","header_errors":0,"errors":0,"import_ms":0,"elab_ms":0,"declarations":[{"kind":"theorem","name":"%s.witness","const":"%s.witness","count":%s,"syntax_count":%s}],"custom_command_theorems":[]}\n' "$4" "$5" "$5" "$5" "$count" "$count"
	;;
*) exit 2 ;;
esac
`
	for name, script := range map[string]string{"lean": lean, "lake": "test \"$1\" = build\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	blob := func(path string) string {
		return strings.TrimSpace(h.remote.git(h.remote.work, nil, "rev-parse", h.anchor+":"+path))
	}
	return &leanEnv{
		git: git, work: work, readerSource: filepath.Join(work, "Reader.lean"), trees: 2,
		readerSlots: make(chan struct{}, 1), readerTimeout: 5 * time.Second, activeTrees: map[int]*leanTree{},
		entries: []leanRegistryEntry{{Repository: proofJobRepo, Toolchain: "fixture", StartCommit: h.anchor,
			LakefileBlobs: []string{blob("lakefile.toml")}, ManifestBlob: blob("lake-manifest.json"), Libraries: []string{"Fixture"}}},
		toolchainFor: func(pin string) (leanToolchain, bool) {
			return leanToolchain{Pin: "fixture-01234567", Dir: work}, pin == "fixture"
		},
	}
}

func cutoverLeanFiles() map[string]string {
	return map[string]string{
		"lean-toolchain":     "fixture\n",
		"lakefile.toml":      "name = \"fixture\"\n\n[[lean_lib]]\nname = \"Fixture\"\n",
		"lake-manifest.json": `{"version":"1.1.0","packages":[]}`,
	}
}

func TestMergeProofsJobKeepsReadableSides(t *testing.T) {
	t.Parallel()
	const beforeA, beforeB = "theorem witness : True := sorry\n", "theorem witness : True := by admit\n"
	const afterA, afterB = "theorem witness : True := True.intro\n", "theorem witness : True := by trivial\n"
	for _, tc := range []struct {
		name, absent, evidence, wantA string
	}{
		{"all objects", "", "declarations_complete", `{"old_path":"A.lean","new_path":"A.lean","status":"modified","before_count":1,"after_count":0,"complete":1,"declarations":[{"side":"before","kind":"theorem","name":"A.witness","count":1},{"side":"after","kind":"theorem","name":"A.witness","count":0}],"reason":""}`},
		{"missing before", beforeA, "declarations_incomplete", `{"old_path":"A.lean","new_path":"A.lean","status":"modified","before_count":null,"after_count":0,"complete":0,"declarations":[{"side":"after","kind":"theorem","name":"A.witness","count":0}],"reason":"lean_blob_unreadable"}`},
		{"missing after", afterA, "declarations_incomplete", `{"old_path":"A.lean","new_path":"A.lean","status":"modified","before_count":1,"after_count":null,"complete":0,"declarations":[{"side":"before","kind":"theorem","name":"A.witness","count":1}],"reason":"lean_blob_unreadable"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newProofJobFixture(t)
			files := cutoverLeanFiles()
			files["Proof.lean"], files["A.lean"], files["B.lean"] = "", beforeA, beforeB
			h.anchor = h.remote.commitOn(h.anchor, factsAt(0), "Add fixture sources", files)
			sha := h.remote.commitOn(h.anchor, factsAt(1), "Resolve both proofs", map[string]string{"A.lean": afterA, "B.lean": afterB})
			h.parents[sha] = h.anchor
			h.publish(sha)
			job := cutoverProofJob(t, h)
			env := cutoverLeanEnv(t, h, job.git)
			if tc.absent != "" {
				objects := t.TempDir()
				h.remote.git(objects, nil, "init", "-q", "--bare")
				for i, content := range []string{beforeA, afterA, beforeB, afterB} {
					if content == tc.absent {
						continue
					}
					file := filepath.Join(t.TempDir(), fmt.Sprint(i))
					if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
						t.Fatal(err)
					}
					h.remote.git(objects, nil, "hash-object", "-w", file)
				}
				env.git.git = gitWrapper(t, `if [ "$1" = cat-file ] && [ "$2" = --batch ]; then
	GIT_OBJECT_DIRECTORY=`+shellQuote(filepath.Join(objects, "objects"))+` exec git "$@"
fi`)
			}
			useCutoverProofReader(h, job, env)
			if err := runCutoverProofJob(t, h, job); err != nil {
				t.Fatal(err)
			}
			h.wantInserted(sha)
			const wantB = `{"old_path":"B.lean","new_path":"B.lean","status":"modified","before_count":1,"after_count":0,"complete":1,"declarations":[{"side":"before","kind":"theorem","name":"B.witness","count":1},{"side":"after","kind":"theorem","name":"B.witness","count":0}],"reason":""}`
			h.wantEvidence(h.final(sha), tc.evidence, "["+tc.wantA+","+wantB+"]")
		})
	}
}

func TestMergeProofsJobKeepsEachSideAcrossSourceTypes(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	files := cutoverLeanFiles()
	stable := lines("-- stable fixture comment", 1, 20)
	oldSource := stable + "theorem witness : True := sorry\n"
	newSource := stable + "theorem witness : True := True.intro\n"
	files["Proof.lean"], files["Across.lean"] = "", oldSource
	h.anchor = h.remote.commitOn(h.anchor, factsAt(0), "Add Lean source", files)
	rocq := h.remote.commitOn(h.anchor, factsAt(1), "Rename source to Rocq", map[string]string{"Across.lean": "", "Across.v": oldSource})
	lean := h.remote.commitOn(rocq, factsAt(2), "Rename back and add a proof", map[string]string{
		"Across.v": "", "Across.lean": newSource, "Added.lean": "theorem witness : True := True.intro\n",
	})
	deleted := h.remote.commitOn(lean, factsAt(3), "Remove the added proof", map[string]string{"Added.lean": ""})
	h.parents[rocq], h.parents[lean], h.parents[deleted] = h.anchor, rocq, lean
	h.publish(deleted)
	job := cutoverProofJob(t, h)
	useCutoverProofReader(h, job, cutoverLeanEnv(t, h, job.git))
	if err := runCutoverProofJob(t, h, job); err != nil {
		t.Fatal(err)
	}
	h.wantInserted(rocq, lean, deleted)
	h.wantEvidence(h.final(rocq), "declarations_incomplete", `[
		{"old_path":"Across.lean","new_path":"Across.v","status":"renamed","before_count":1,"after_count":null,"complete":0,"declarations":[{"side":"before","kind":"theorem","name":"Across.witness","count":1}],"reason":"rocq_not_read"}
	]`)
	h.wantEvidence(h.final(lean), "declarations_incomplete", `[
		{"old_path":"Across.v","new_path":"Across.lean","status":"renamed","before_count":null,"after_count":0,"complete":0,"declarations":[{"side":"after","kind":"theorem","name":"Across.witness","count":0}],"reason":"rocq_not_read"},
		{"old_path":"","new_path":"Added.lean","status":"added","before_count":null,"after_count":0,"complete":1,"declarations":[{"side":"after","kind":"theorem","name":"Added.witness","count":0}],"reason":""}
	]`)
	h.wantEvidence(h.final(deleted), "declarations_complete", `[
		{"old_path":"Added.lean","new_path":"","status":"deleted","before_count":0,"after_count":null,"complete":1,"declarations":[{"side":"before","kind":"theorem","name":"Added.witness","count":0}],"reason":""}
	]`)
}

func TestMergeProofsJobPreservesUnreadableComparison(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, failure, evidence, files string
	}{
		{"readable diff", "", "declarations_incomplete", `[{"old_path":"","new_path":"Proof.lean","status":"added","before_count":null,"after_count":null,"complete":0,"declarations":[],"reason":"non_regular_file"}]`},
		{"unreadable diff", "exit 128", "declarations_incomplete", `[]`},
		{"missing parent object", `exec git diff-tree -r --raw 1111111111111111111111111111111111111111 "$9" --`, "declarations_incomplete", `[]`},
		{"killed Git", "kill -9 $$", "declarations_incomplete", `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newProofJobFixture(t)
			parent := h.remote.commitOn(h.anchor, factsAt(1), "Remove proof source", map[string]string{"Proof.lean": ""})
			if err := os.Symlink("README.md", filepath.Join(h.remote.work, "Proof.lean")); err != nil {
				t.Fatal(err)
			}
			sha := h.remote.commit(factsAt(2), "Add a link", nil)
			next := h.remote.commitOn(sha, factsAt(3), "Add docs", map[string]string{"README.md": "notes\n"})
			h.anchor, h.parents[sha], h.parents[next] = parent, parent, sha
			h.publish(next)
			job := cutoverProofJob(t, h)
			git := job.git
			if tc.failure != "" {
				git.git = gitWrapper(t, fmt.Sprintf(`if [ "$1" = diff-tree ]; then for arg do [ "$arg" = '%s' ] && { %s; }; done; fi`, parent, tc.failure))
			}
			env := leanEnv{git: git}
			useCutoverProofReader(h, job, &env)
			if err := runCutoverProofJob(t, h, job); err != nil {
				t.Fatal(err)
			}
			h.wantInserted(sha, next)
			h.wantReads([]string{sha, next}, []string{parent, sha})
			h.wantEvidence(h.final(sha), tc.evidence, tc.files)
			h.wantEvidence(h.final(next), "no_lean_or_rocq_file", `[]`)
		})
	}
}

func TestGitFactsKeepsBaseCommitPathsAcrossRepositoryNames(t *testing.T) {
	t.Parallel()
	const from, to = "old/Proof.lean", "new/Proof.lean"
	const helper = "odd \"quoted\" back\\slash\ttab\nline.txt"
	for _, repo := range []string{proofRepo, survivalRepo} {
		r := newFactsFixtureOf(t, repo)
		base := r.remote.commit(factsAt(-20), "Base", map[string]string{from: "theorem ready : True := sorry\n", helper: "base\n"})
		moved := r.remote.commitOn(base, factsAt(1), "Move a proof (#5)", map[string]string{from: "", to: "theorem ready : True := trivial\n"})
		head := r.remote.commitOn(base, factsAt(0.5), "Update notes on a side branch", map[string]string{helper: "changed\n"})
		merge := r.remote.forwardMerge(factsAt(2), moved, head)
		r.remote.push(merge)
		stamp := r.run(3)
		want := []gitBaseCommitRow{
			{Repo: repo, SHA: merge, CommittedAt: factsStamp(2), Files: []string{helper}, RunAt: stamp},
			{Repo: repo, SHA: moved, CommittedAt: factsStamp(1), PR: 5, Files: []string{to, from}, RunAt: stamp},
		}
		if !reflect.DeepEqual(r.store.baseRows, want) {
			t.Errorf("base commit rows of %s = %+v, want %+v", repo, r.store.baseRows, want)
		}
	}
}
