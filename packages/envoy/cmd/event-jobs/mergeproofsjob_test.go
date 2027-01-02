package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

const (
	proofJobRepo       = "example-org/linux-exp-writer"
	proofJobRepoID     = 9261
	proofJobRef        = "refs/heads/main"
	proofJobPassword   = "fixture-password"
	proofJobKnownFiles = `[{"old_path":"Proof.lean","new_path":"Proof.lean","status":"modified","before_count":1,"after_count":0,"complete":1,"declarations":[{"side":"before","kind":"theorem","name":"Example.witness","count":1},{"side":"after","kind":"theorem","name":"Example.witness","count":0}],"reason":""}]`
	proofJobTimedFiles = `[{"old_path":"Proof.lean","new_path":"Proof.lean","status":"modified","before_count":1,"after_count":null,"complete":0,"declarations":[{"side":"before","kind":"theorem","name":"Example.witness","count":1}],"reason":"lean_timeout"}]`
)

const proofJobFailedFiles = `[{"old_path":"Proof.lean","new_path":"Proof.lean","status":"modified","before_count":1,"after_count":null,"complete":0,"declarations":[{"side":"before","kind":"theorem","name":"Example.witness","count":1}],"reason":"lean_does_not_compile"}]`

func TestMergeProofsJobRequiresExplicitSourceMode(t *testing.T) {
	for _, mode := range []string{"", "unknown"} {
		t.Run("mode="+mode, func(t *testing.T) {
			t.Setenv("EVENT_JOBS_MERGE_PROOFS_SOURCE_TOKEN", mode)
			t.Setenv("GITHUB_TOKEN", "fixture-token")
			t.Setenv("GITHUB_TOKEN_FILE", filepath.Join(t.TempDir(), "unavailable-token"))
			var usage interface{ ExitCode() int }
			err := runMergeProofsJob(t.Context())
			if !errors.As(err, &usage) || usage.ExitCode() != 2 || !strings.Contains(err.Error(), "EVENT_JOBS_MERGE_PROOFS_SOURCE_TOKEN") {
				t.Fatalf("run in mode %q = %v, want a mode usage error before reading credentials", mode, err)
			}
		})
	}
}

func TestMergeProofsJobLockReleasesBeforeDuplicateCloses(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	lock, err := lockMergeProofJob(workDir)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := syscall.Dup(int(lock.Fd()))
	if err != nil {
		_ = lock.Close()
		t.Fatal(err)
	}
	defer syscall.Close(duplicate)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := lockMergeProofJob(workDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMergeProofsJobReadsOnlyUnreadMerges(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.proofCommit(h.anchor, 1)
	b := h.commit(a, 2)
	h.store.visible[a] = h.knownRow(h.anchor, a, h.now)
	h.publish(b)

	h.runOK()
	h.wantInserted(b)
	h.wantReads([]string{b}, []string{a})
	h.wantEvidence(h.final(b), "no_lean_or_rocq_file", `[]`)
	h.runOK()
	h.wantInserted(b)
	h.wantReads([]string{b}, []string{a})
}

func TestMergeProofsJobReadsARepositoryOfEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, origin, kept, removed string
		digits                      int
	}{
		{"a SHA-1 repository", "sha1", "", "", 40},
		{"a SHA-256 repository", "sha256", "", "", 64},
		{"a SHA-256 repository whose kept clone is of SHA-1", "sha256", "sha1", "", 64},
		{"a repository whose kept clone lost its objects", "sha1", "sha1", "objects", 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newProofJobFixture(t)
			h.remote.empty(tc.origin)
			h.anchor = h.remote.commit(factsAt(-30), "Bound start", map[string]string{"README.md": "Start\n"})
			if len(h.anchor) != tc.digits {
				t.Fatalf("control: the origin names its commit %s, want %d digits", h.anchor, tc.digits)
			}
			clone := filepath.Join(h.workDir, "merge-proofs-clones", strconv.Itoa(proofJobRepoID)+".git")
			if tc.kept != "" {
				h.remote.git(h.workDir, nil, "init", "-q", "--bare", "--object-format="+tc.kept, clone)
			}
			if tc.removed != "" {
				if err := os.RemoveAll(filepath.Join(clone, tc.removed)); err != nil {
					t.Fatal(err)
				}
			}
			a := h.commit(h.anchor, 1)
			h.publish(a)
			h.runOK()
			h.wantInserted(a)
			h.wantReads([]string{a}, []string{h.anchor})

			mark := filepath.Join(clone, "of-the-first-run")
			if err := os.WriteFile(mark, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			b := h.commit(a, 2)
			h.publish(b)
			h.runOK()
			h.wantInserted(a, b)
			if _, err := os.Stat(mark); err != nil {
				t.Errorf("the next run did not keep the clone of the origin's format: %v", err)
			}
		})
	}
}

func TestMergeProofsJobRetriesRetryableReasonsThreeTimes(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.proofCommit(h.anchor, 1)
	h.answer[a] = proofJobTimeout
	h.publish(a)

	for _, count := range []int{1, 2, 3, 3} {
		h.runOK()
		h.wantReads(slices.Repeat([]string{a}, count), slices.Repeat([]string{h.anchor}, count))
		h.wantAttempts(a, count)
		h.wantInserted(a)
		h.now = h.now.Add(time.Minute)
	}
	h.wantEvidence(h.final(a), "declarations_incomplete", proofJobTimedFiles)
}

func TestMergeProofsJobDoesNotRetryWithoutAttemptHistory(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.proofCommit(h.anchor, 1)
	row := h.knownRow(h.anchor, a, h.now)
	row.Evidence, row.Files = "declarations_incomplete", json.RawMessage(proofJobTimedFiles)
	h.store.visible[a] = row
	h.answer[a] = proofJobComplete
	h.publish(a)
	h.store.closes = []mergedClose{{Number: 5, RepositoryID: proofJobRepoID, SHA: a, MergedMillis: factsAt(1).UnixMilli()}}

	h.runOK()
	h.wantInserted(a)
	h.wantReads(nil, nil)
	h.wantAttempts(a, 0)
	after := h.final(a)
	h.wantAttribution(after, "matched", 5, factsAt(1).Format(millisLayout))
	h.wantEvidence(after, "declarations_incomplete", proofJobTimedFiles)
}

func TestMergeProofsJobReplacesUnknownWithKnown(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.proofCommit(h.anchor, 1)
	h.answer[a] = proofJobTimeout
	h.publish(a)
	h.runOK()
	before := h.final(a)
	h.wantEvidence(before, "declarations_incomplete", proofJobTimedFiles)

	h.answer[a] = proofJobComplete
	h.now = h.now.Add(time.Minute)
	h.runOK()
	h.wantInserted(a, a)
	after := h.final(a)
	h.wantEvidence(after, "declarations_complete", proofJobKnownFiles)
	if after.RunAt <= before.RunAt {
		t.Fatalf("known version = %q, want a version after %q", after.RunAt, before.RunAt)
	}
	h.wantAttempts(a, 2)
}

func TestMergeProofsJobWritesInFrontierOrder(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	h.newLimit = 2
	a := h.commit(h.anchor, 1)
	b := h.commit(a, 2)
	c := h.commit(b, 3)
	h.answer[a] = proofJobNoDiff
	h.publish(c)

	h.runOK()
	h.wantInserted(a, b)
	h.wantReads([]string{a, b}, []string{h.anchor, a})
	h.wantEvidence(h.final(a), "declarations_incomplete", `[]`)
	h.runOK()
	h.wantInserted(a, b, c)
	h.wantReads([]string{a, b, c}, []string{h.anchor, a, b})
}

func TestMergeProofsJobRetriesAfterNewWork(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	h.newLimit = 1
	a := h.proofCommit(h.anchor, 1)
	b := h.commit(a, 2)
	c := h.commit(b, 3)
	d := h.commit(c, 4)
	h.answer[a] = proofJobTimeout
	h.publish(a)
	h.runOK()
	h.wantInserted(a)

	h.answer[a] = proofJobComplete
	h.publish(d)
	h.runOK()
	h.wantInserted(a, b, a)
	h.wantEvidence(h.final(a), "declarations_complete", proofJobKnownFiles)
}

func TestMergeProofsJobReconcilesLateClose(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.proofCommit(h.anchor, 1)
	h.answer[a] = proofJobComplete
	h.publish(a)
	h.runOK()
	before := h.final(a)
	h.wantAttribution(before, "none", 0, "")
	h.wantEvidence(before, "declarations_complete", proofJobKnownFiles)

	closed := factsAt(1).Add(time.Minute)
	h.store.closes = []mergedClose{{Number: 99, RepositoryID: proofJobRepoID + 1, SHA: a, MergedMillis: closed.UnixMilli()}}
	h.runOK()
	h.wantInserted(a)
	h.store.closes = append(h.store.closes, mergedClose{Number: 5, RepositoryID: proofJobRepoID, SHA: a, MergedMillis: closed.UnixMilli()})
	h.now = h.now.Add(time.Minute)
	h.runOK()
	matched := h.final(a)
	h.wantAttribution(matched, "matched", 5, closed.Format(millisLayout))
	h.wantEvidence(matched, "declarations_complete", proofJobKnownFiles)

	h.store.closes = append(h.store.closes, mergedClose{Number: 6, RepositoryID: proofJobRepoID, SHA: a, MergedMillis: closed.UnixMilli()})
	h.now = h.now.Add(time.Minute)
	h.runOK()
	conflict := h.final(a)
	h.wantAttribution(conflict, "conflict", 0, "")
	h.wantEvidence(conflict, "declarations_complete", proofJobKnownFiles)
	h.wantInserted(a, a, a)
	h.wantReads([]string{a}, []string{h.anchor})
	if !(before.RunAt < matched.RunAt && matched.RunAt < conflict.RunAt) {
		t.Fatalf("none, matched and conflict versions = %q, %q, %q, want increasing order", before.RunAt, matched.RunAt, conflict.RunAt)
	}
}

func TestMergeProofsRunAtStrictlyGreater(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.proofCommit(h.anchor, 1)
	previous := h.now
	h.store.visible[a] = h.knownRow(h.anchor, a, previous)
	h.publish(a)
	h.store.closes = []mergedClose{{Number: 5, RepositoryID: proofJobRepoID, SHA: a, MergedMillis: factsAt(1).UnixMilli()}}

	h.runOK()
	matched := h.final(a)
	h.wantAttribution(matched, "matched", 5, factsAt(1).Format(millisLayout))
	if want := previous.Add(time.Millisecond).Format(millisLayout); matched.RunAt != want {
		t.Fatalf("at the stored millisecond run_at = %q, want %q", matched.RunAt, want)
	}

	h.now = previous.Add(-time.Second)
	h.store.closes = append(h.store.closes, mergedClose{Number: 6, RepositoryID: proofJobRepoID, SHA: a, MergedMillis: factsAt(1).UnixMilli()})
	h.runOK()
	conflict := h.final(a)
	h.wantAttribution(conflict, "conflict", 0, "")
	if want := previous.Add(2 * time.Millisecond).Format(millisLayout); conflict.RunAt != want {
		t.Fatalf("behind the stored millisecond run_at = %q, want %q", conflict.RunAt, want)
	}
	h.wantInserted(a, a)
	h.wantReads(nil, nil)
}

func TestMergeProofsAttemptsStayOutOfRow(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.proofCommit(h.anchor, 1)
	h.answer[a] = proofJobTimeout
	h.publish(a)

	h.runOK()
	h.wantInserted(a)
	h.wantEvidence(h.final(a), "declarations_incomplete", proofJobTimedFiles)
	h.wantAttempts(a, 1)
}

func TestMergeProofsJobRecoversCommittedInsertWithoutReplay(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.proofCommit(h.anchor, 1)
	b := h.commit(a, 2)
	h.answer[a] = proofJobCompileFailure
	h.publish(a)
	h.store.reply = proofJobCommitLoseReply

	h.runDeferred()
	h.wantInserted(a)
	h.wantAttempts(a, 0)
	h.wantPending(a, h.store.sent[0].payload)
	h.answer[a] = proofJobComplete
	h.publish(b)
	h.store.reply = proofJobAccept
	h.store.sequentialUnavailable = false
	h.runOK()
	h.wantInserted(a, b)
	h.wantAttempts(a, 1)
	h.wantPending(a, "")
	h.wantEvidence(h.final(a), "declarations_incomplete", proofJobFailedFiles)
	h.wantReads([]string{a, b}, []string{h.anchor, a})
}

func TestMergeProofsJobReplaysSavedPayloadAfterUncertainInsert(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	a := h.proofCommit(h.anchor, 1)
	b := h.commit(a, 2)
	h.answer[a] = proofJobCompileFailure
	h.publish(a)
	h.store.reply = proofJobLoseReply

	h.runDeferred()
	h.wantInserted(a)
	h.wantAttempts(a, 0)
	first := h.store.sent[0].payload
	h.wantPending(a, first)
	h.answer[a] = proofJobComplete
	h.now = h.now.Add(time.Minute)
	h.publish(b)
	h.runDeferred()
	h.wantInserted(a)
	h.wantAttempts(a, 0)
	h.wantPending(a, first)
	h.wantReads([]string{a}, []string{h.anchor})

	h.store.sequentialUnavailable = false
	h.store.reply = proofJobAccept
	h.runOK()
	h.wantInserted(a, a, b)
	if replay := h.store.sent[1].payload; replay != first {
		t.Fatalf("replayed payload = %q, want the first request %q", replay, first)
	}
	if original, replay := h.store.sent[0].token, h.store.sent[1].token; replay != original {
		t.Fatalf("replayed insert used token %q, want the original token %q", replay, original)
	}
	if h.store.sent[2].token == h.store.sent[0].token {
		t.Fatal("the next batch reused the pending batch's token")
	}
	h.wantAttempts(a, 1)
	h.wantPending(a, "")
	h.wantReads([]string{a, b}, []string{h.anchor, a})
	h.wantEvidence(h.final(a), "declarations_incomplete", proofJobFailedFiles)
}

func TestMergeProofsJobRefusedInsertDoesNotAdvance(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	h.newLimit = 1
	a := h.proofCommit(h.anchor, 1)
	b := h.commit(a, 2)
	h.answer[a] = proofJobCompileFailure
	h.publish(b)
	h.store.reply = proofJobRefuse

	h.runDeferred()
	h.wantInserted(a)
	h.wantAttempts(a, 0)
	if len(h.finalRows()) != 0 {
		t.Fatal("the refused insert left a visible row")
	}
	h.store.reply = proofJobAccept
	h.runOK()
	h.wantInserted(a, a)
	h.wantAttempts(a, 1)
}

func TestMergeProofsJobDiskFullKeepsPendingMerge(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	h.newLimit = 1
	checkpoint := h.commit(h.anchor, 1)
	h.publish(checkpoint)
	h.runOK()
	h.wantInserted(checkpoint)
	h.wantAttempts(checkpoint, 1)

	journal, err := openMergeProofJournal(h.workDir, proofJobRepoID)
	if err != nil {
		t.Fatal(err)
	}
	readJournal := func() string {
		t.Helper()
		data, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	saved := readJournal()

	merge := h.proofCommit(checkpoint, 2)
	later := h.commit(merge, 3)
	h.answer[merge] = proofJobDiskFull
	h.publish(later)
	if err := h.run(); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("writer returned %v, want ENOSPC", err)
	}
	h.wantReads([]string{checkpoint, merge}, []string{h.anchor, checkpoint})
	h.wantInserted(checkpoint)
	if rows := h.finalRows(); len(rows) != 1 || rows[0].SHA != checkpoint {
		t.Fatalf("visible proof rows advanced past %s after ENOSPC: %+v", checkpoint, rows)
	}
	if got := readJournal(); got != saved {
		t.Fatalf("ENOSPC changed the persisted proof journal from %s to %s", saved, got)
	}

	h.answer[merge] = proofJobComplete
	h.runOK()
	h.wantReads([]string{checkpoint, merge, merge}, []string{h.anchor, checkpoint, checkpoint})
	h.wantInserted(checkpoint, merge)
	h.wantEvidence(h.final(merge), "declarations_complete", proofJobKnownFiles)
	h.wantAttempts(merge, 1)
	h.wantAttempts(later, 0)
	h.wantPending(merge, "")
}

func TestMergeProofsJobHoldsOnCompetingPendingVersion(t *testing.T) {
	for _, newer := range []bool{false, true} {
		name := "equal with different declarations"
		if newer {
			name = "newer with the same declarations"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newProofJobFixture(t)
			a := h.proofCommit(h.anchor, 1)
			b := h.commit(a, 2)
			h.answer[a] = proofJobTimeout
			h.publish(a)
			h.store.reply = proofJobLoseReply
			h.runDeferred()
			h.wantInserted(a)
			row := h.store.sent[0].rows[0]
			if newer {
				row.RunAt = h.now.Add(time.Second).Format(millisLayout)
			} else {
				row.Files = json.RawMessage(strings.Replace(string(row.Files), "Example.witness", "Example.other", 1))
			}
			h.store.visible[a] = row
			h.publish(b)
			h.store.reply = proofJobAccept
			h.store.sequentialUnavailable = false

			if err := h.run(); err == nil || !strings.Contains(err.Error(), "single-writer invariant violated") {
				t.Fatalf("writer returned %v, want a competing proof version refusal", err)
			}
			h.wantInserted(a)
			h.wantAttempts(a, 0)
			h.wantPending(a, h.store.sent[0].payload)
			h.wantReads([]string{a}, []string{h.anchor})
		})
	}
}

func TestMergeProofsJobLimitsWalkToSuccessfulFirstParentTip(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	b := h.commit(h.anchor, 1)
	c := h.commit(b, -20)
	side := h.remote.commitOn(b, factsAt(2), "Change on another branch", map[string]string{"side.txt": "side branch\n"})
	d := h.remote.merge(factsAt(3), c, side)
	h.parents[d] = c
	h.remote.push(d)
	h.store.baseRows = []gitBaseCommitRow{
		{Repo: proofJobRepo, SHA: c, CommittedAt: factsStamp(-20), Files: []string{"README.md"}, RunAt: factsStamp(5)},
		{Repo: proofJobRepo, SHA: d, CommittedAt: factsStamp(3), Files: []string{"README.md", "side.txt"}, RunAt: factsStamp(5)},
	}
	h.markRun(b, 1)
	h.markRun(d, 0)

	h.runOK()
	h.wantInserted(b)
	h.wantReads([]string{b}, []string{h.anchor})
	h.markRun(d, 1)
	h.runOK()
	h.wantInserted(b, c, d)
	h.wantReads([]string{b, c, d}, []string{h.anchor, b, c})

	e := h.commit(d, 4)
	h.publish(e)
	h.remote.git(h.remote.work, nil, "push", "-q", h.remote.bare, side+":refs/heads/other")
	h.remote.git(h.remote.bare, nil, "symbolic-ref", "HEAD", "refs/heads/other")
	h.store.defaultBranch = "other"
	apiReads := h.store.githubReads
	_ = h.run()
	if h.store.githubReads <= apiReads {
		t.Fatal("collector did not check the changed GitHub default branch")
	}
	h.wantInserted(b, c, d)
	h.remote.git(h.remote.bare, nil, "symbolic-ref", "HEAD", proofJobRef)
	h.store.defaultBranch = "main"
	h.markRun(side, 1)
	runReads := h.store.lastRunReads
	_ = h.run()
	if h.store.lastRunReads <= runReads {
		t.Fatal("collector did not look up the successful off-chain tip")
	}
	h.wantInserted(b, c, d)
	h.wantReads([]string{b, c, d}, []string{h.anchor, b, c})

	h.markRun(e, 1)
	h.runOK()
	h.wantInserted(b, c, d, e)
	h.wantReads([]string{b, c, d, e}, []string{h.anchor, b, c, d})
	if h.store.baseReads != 0 {
		t.Fatalf("collector queried git_base_commits %d times", h.store.baseReads)
	}
}

func TestMergeProofsJobBackfillsFromTheRegistryStart(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	before := h.commit(h.anchor, -11)
	early := h.commit(before, -20)
	later := h.commit(early, 2)
	h.store.closes = []mergedClose{
		{Number: 3, RepositoryID: proofJobRepoID, SHA: before, MergedMillis: factsAt(-11).UnixMilli()},
		{Number: 4, RepositoryID: proofJobRepoID, SHA: early, MergedMillis: factsAt(-10).UnixMilli()},
		{Number: 5, RepositoryID: proofJobRepoID, SHA: later, MergedMillis: factsAt(2).UnixMilli()},
	}
	h.publish(later)
	h.newLimit = 1
	h.anchor = early
	err := h.run()
	if err == nil || !strings.Contains(err.Error(), "anchor excludes a merge at or after the registry start") {
		t.Fatalf("writer accepted an anchor after the first required comparison: %v", err)
	}
	h.wantInserted()

	h.anchor = before
	h.runOK()
	h.wantInserted(early)
	h.wantReads([]string{early}, []string{before})
	h.wantAttribution(h.final(early), "matched", 4, factsStamp(-10))
	h.runOK()
	h.wantInserted(early, later)
	h.wantReads([]string{early, later}, []string{before, early})
	h.wantAttribution(h.final(later), "matched", 5, factsStamp(2))
}

type proofJobFixture struct {
	t        *testing.T
	store    *proofJobHTTPStore
	remote   *survivalRemote
	github   *httptest.Server
	workDir  string
	anchor   string
	now      time.Time
	newLimit int
	answer   map[string]proofJobReadAnswer
	parents  map[string]string
	reads    []mergePair
	registry []leanRegistryEntry
}

func newProofJobFixture(t *testing.T) *proofJobFixture {
	t.Helper()
	remote := newSurvivalRemote(t, proofJobRepo)
	store := &proofJobHTTPStore{t: t, repository: proofJobRepo, visible: map[string]proofJobWireRow{}, defaultBranch: "main"}
	store.server = httptest.NewServer(store)
	t.Cleanup(store.server.Close)
	github := httptest.NewServer(http.HandlerFunc(store.serveGitHub))
	t.Cleanup(github.Close)
	h := &proofJobFixture{t: t, store: store, remote: remote, github: github, workDir: t.TempDir(), now: factsAt(10), newLimit: 8,
		answer: map[string]proofJobReadAnswer{}, parents: map[string]string{}}
	store.readJournal = func(repo, sha string) (proofJobJournalState, error) {
		if repo != store.repository {
			return proofJobJournalState{}, fmt.Errorf("read the test journal for unexpected repository %q", repo)
		}
		journal, err := openMergeProofJournal(h.workDir, proofJobRepoID)
		if err != nil {
			return proofJobJournalState{}, err
		}
		state := proofJobJournalState{attempts: journal.Attempts[sha].Count}
		if journal.Pending != nil {
			state.pendingPayload = string(journal.Pending.Payload)
		}
		return state, nil
	}
	h.anchor = remote.commit(factsAt(-30), "Bound start", map[string]string{"Proof.lean": "namespace Example\ntheorem witness : True := sorry\nend Example\n"})
	return h
}

func (h *proofJobFixture) commit(parent string, day float64) string {
	h.t.Helper()
	sha := h.remote.commitOn(parent, factsAt(day), "Update fixture (#99)", map[string]string{"README.md": fmt.Sprintf("Change %v\n", day)})
	h.parents[sha] = parent
	return sha
}

func (h *proofJobFixture) proofCommit(parent string, day float64) string {
	h.t.Helper()
	sha := h.remote.commitOn(parent, factsAt(day), "Update fixture (#99)", map[string]string{"Proof.lean": "namespace Example\ntheorem witness : True := by trivial\nend Example\n"})
	h.parents[sha] = parent
	return sha
}

func (h *proofJobFixture) publish(sha string) {
	h.t.Helper()
	h.remote.push(sha)
	h.markRun(sha, 1)
}

func (h *proofJobFixture) markRun(sha string, ok uint8) {
	h.store.runs = append(h.store.runs, gitRunRow{Repo: h.store.repository, Tip: sha, OK: ok, BackfillFrom: factsStamp(-15),
		RunAt: h.now.Add(time.Duration(len(h.store.runs)) * time.Millisecond).Format(millisLayout)})
}

func (h *proofJobFixture) run() error {
	h.t.Helper()
	h.store.mu.Lock()
	h.store.mu.Unlock()
	defer func() {
		h.store.mu.Lock()
		h.store.mu.Unlock()
	}()
	return h.runWriter()
}

func (h *proofJobFixture) runWriter() error {
	h.t.Helper()
	sourceFile := filepath.Join(h.workDir, "fixture-sources.json")
	source := fmt.Sprintf(`[{"repository":%q,"repository_id":%d,"default_ref":%q,"walk_from_exclusive":%q}]`,
		h.store.repository, proofJobRepoID, proofJobRef, h.anchor)
	if err := os.WriteFile(sourceFile, []byte(source), 0o600); err != nil {
		return err
	}
	sources, err := readMergeProofSources(sourceFile)
	if err != nil {
		return err
	}
	ctx := h.t.Context()
	store, err := newClickhouseGitStore(ctx, h.store.server.URL, eventstoreaccess.Login{User: "merge_proofs", Password: proofJobPassword})
	if err != nil {
		return err
	}
	reader := leanEnv{entries: h.registry}
	job := mergeProofsJob{
		store:    &clickhouseMergeProofStore{clickhouseGitStore: store, quorum: 2},
		github:   newGitHubClient(h.github.URL, "fixture-token", h.github.Client().Transport),
		git:      gitFactsJob{git: "git", gitEnv: h.remote.env, home: h.workDir},
		gitBase:  h.remote.base,
		workDir:  h.workDir,
		sources:  sources,
		now:      func() time.Time { return h.now },
		readRows: h.readMergeProofRows,
		inputKey: reader.proofInputKey,
		newLimit: h.newLimit,
	}
	return job.run(ctx)
}

func (h *proofJobFixture) runOK() {
	h.t.Helper()
	if err := h.run(); err != nil {
		h.t.Fatal(err)
	}
}

func (h *proofJobFixture) runDeferred() {
	h.t.Helper()
	reads := h.store.writerFinalReads
	err := h.run()
	if h.store.writerFinalReads <= reads {
		h.t.Fatalf("writer did not reach the sequential FINAL read for the store fault: %v", err)
	}
}

type proofJobReadAnswer int

const (
	proofJobDocs proofJobReadAnswer = iota
	proofJobComplete
	proofJobTimeout
	proofJobCompileFailure
	proofJobNoDiff
	proofJobDiskFull
)

func (h *proofJobFixture) readMergeProofRows(ctx context.Context, read *repoRead, pairs []mergePair) ([]mergeProofRow, error) {
	if read.repo.name != h.store.repository || read.dir == "" {
		return nil, fmt.Errorf("reader got repository %q in %q", read.repo.name, read.dir)
	}
	h.reads = append(h.reads, pairs...)
	rows := make([]mergeProofRow, 0, len(pairs))
	for _, pair := range pairs {
		row := mergeProofRow{SHA: pair.SHA, FirstParent: pair.FirstParent, Evidence: "no_lean_or_rocq_file", Files: []mergeProofFile{}}
		var files string
		switch h.answer[pair.SHA] {
		case proofJobDocs:
			env := leanEnv{git: gitFactsJob{git: "git", gitEnv: h.remote.env}}
			docRows, err := env.readMergeProofRows(ctx, read, []mergePair{pair})
			if err != nil {
				return nil, err
			}
			rows = append(rows, docRows...)
			continue
		case proofJobComplete:
			row.Evidence, files = "declarations_complete", proofJobKnownFiles
		case proofJobTimeout:
			row.Evidence, files = "declarations_incomplete", proofJobTimedFiles
		case proofJobCompileFailure:
			row.Evidence, files = "declarations_incomplete", proofJobFailedFiles
		case proofJobNoDiff:
			row.Evidence = "declarations_incomplete"
		case proofJobDiskFull:
			return nil, &os.PathError{Op: "write", Path: ".lake/build", Err: syscall.ENOSPC}
		}
		if files != "" {
			if err := json.Unmarshal([]byte(files), &row.Files); err != nil {
				return nil, err
			}
			row.Files[0].afterReason = row.Files[0].Reason
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (h *proofJobFixture) knownRow(parent, sha string, now time.Time) proofJobWireRow {
	id := uint64(proofJobRepoID)
	return proofJobWireRow{Repo: h.store.repository, SHA: sha, FirstParent: parent, RepositoryID: &id, PRState: "none",
		Evidence: "declarations_complete", Files: json.RawMessage(proofJobKnownFiles), RunAt: now.Format(millisLayout)}
}

func (h *proofJobFixture) wantInserted(want ...string) {
	h.t.Helper()
	var got []string
	for _, insert := range h.store.sent {
		for _, row := range insert.rows {
			got = append(got, row.SHA)
			if parent := h.parents[row.SHA]; parent != row.FirstParent {
				h.t.Fatalf("inserted first parent of %s = %s, want %s", row.SHA, row.FirstParent, parent)
			}
		}
	}
	if !slices.Equal(got, want) {
		h.t.Fatalf("proof INSERT commits = %v, want %v", got, want)
	}
}

func (h *proofJobFixture) wantReads(shas, parents []string) {
	h.t.Helper()
	var gotSHAs, gotParents []string
	for _, pair := range h.reads {
		gotSHAs = append(gotSHAs, pair.SHA)
		gotParents = append(gotParents, pair.FirstParent)
	}
	if !slices.Equal(gotSHAs, shas) || !slices.Equal(gotParents, parents) {
		h.t.Fatalf("reader got commits %v with first parents %v, want %v with %v", gotSHAs, gotParents, shas, parents)
	}
}

func (h *proofJobFixture) wantAttempts(sha string, want int) {
	h.t.Helper()
	got, err := h.store.readJournal(h.store.repository, sha)
	if err != nil || got.attempts != want {
		h.t.Fatalf("journal's committed attempts for %s = %d, %v, want %d", sha, got.attempts, err, want)
	}
}

func (h *proofJobFixture) wantPending(sha, want string) {
	h.t.Helper()
	got, err := h.store.readJournal(h.store.repository, sha)
	if err != nil || got.pendingPayload != want {
		h.t.Fatalf("journal's pending payload for %s = %q, %v, want %q", sha, got.pendingPayload, err, want)
	}
}

func (h *proofJobFixture) finalRows() []proofJobWireRow {
	h.t.Helper()
	return h.finalRowsFor(h.store.repository)
}

func (h *proofJobFixture) finalRowsFor(repository string) []proofJobWireRow {
	h.t.Helper()
	store := eventstoreaccess.NewClient(h.store.server.URL, eventstoreaccess.Login{User: "events_git", Password: proofJobPassword})
	rows, err := rowsOf[proofJobWireRow](h.t.Context(), store, "SELECT * FROM events.git_merge_proofs FINAL WHERE repo = "+quote(repository)+" SETTINGS select_sequential_consistency = 1 FORMAT JSONEachRow")
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func (h *proofJobFixture) final(sha string) proofJobWireRow {
	h.t.Helper()
	rows := h.finalRows()
	if i := slices.IndexFunc(rows, func(row proofJobWireRow) bool { return row.SHA == sha }); i >= 0 {
		return rows[i]
	}
	h.t.Fatalf("sequential FINAL has no row for %s in %v", sha, rows)
	return proofJobWireRow{}
}

func (h *proofJobFixture) wantAttribution(row proofJobWireRow, state string, pr uint64, mergedAt string) {
	h.t.Helper()
	if row.RepositoryID == nil || *row.RepositoryID != proofJobRepoID || row.PRState != state ||
		(pr == 0 && row.PR != nil) || (pr != 0 && (row.PR == nil || *row.PR != pr)) ||
		(mergedAt == "" && row.MergedAt != nil) || (mergedAt != "" && (row.MergedAt == nil || *row.MergedAt != mergedAt)) {
		h.t.Fatalf("row = %+v, want repository ID %d, attribution %s, PR %d, merged at %q (0 and empty are null)", row, proofJobRepoID, state, pr, mergedAt)
	}
}

func (h *proofJobFixture) wantEvidence(row proofJobWireRow, evidence, files string) {
	h.t.Helper()
	var got, want any
	if err := json.Unmarshal(row.Files, &got); err != nil {
		h.t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(files), &want); err != nil {
		h.t.Fatal(err)
	}
	if row.Evidence != evidence || !reflect.DeepEqual(got, want) {
		h.t.Fatalf("%s evidence = %q %s, want %q %s", row.SHA, row.Evidence, row.Files, evidence, files)
	}
}

type proofJobWireRow struct {
	Repo         string          `json:"repo"`
	SHA          string          `json:"sha"`
	FirstParent  string          `json:"first_parent"`
	RepositoryID *uint64         `json:"repository_id"`
	PRState      string          `json:"pr_state"`
	PR           *uint64         `json:"pr"`
	MergedAt     *string         `json:"merged_at"`
	Evidence     string          `json:"evidence"`
	Files        json.RawMessage `json:"files"`
	RunAt        string          `json:"run_at"`
}

var proofJobRowFields = []string{"repo", "sha", "first_parent", "repository_id", "pr_state", "pr", "merged_at", "evidence", "files", "run_at"}

func proofJobObject(data []byte, fields ...string) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, err
	}
	if len(obj) != len(fields) {
		return nil, fmt.Errorf("want exactly the v5 fields %v in %s", fields, data)
	}
	for _, field := range fields {
		if obj[field] == nil {
			return nil, fmt.Errorf("missing v5 field %q in %s", field, data)
		}
	}
	return obj, nil
}

func proofJobDecode(line, repository string) (proofJobWireRow, error) {
	var row proofJobWireRow
	if _, err := proofJobObject([]byte(line), proofJobRowFields...); err != nil {
		return row, err
	}
	if err := json.Unmarshal([]byte(line), &row); err != nil {
		return row, err
	}
	if _, err := time.Parse(millisLayout, row.RunAt); err != nil {
		return row, err
	}
	if row.Repo != repository || row.RepositoryID == nil || *row.RepositoryID != proofJobRepoID || !commitid.Valid(row.SHA) || !commitid.Valid(row.FirstParent) {
		return row, fmt.Errorf("insert omitted the bound repository and exact comparison: %s", line)
	}
	if !slices.Contains([]string{"declarations_complete", "declarations_incomplete", "no_lean_or_rocq_file"}, row.Evidence) {
		return row, fmt.Errorf("invalid v5 evidence: %q", row.Evidence)
	}
	var files []json.RawMessage
	if err := json.Unmarshal(row.Files, &files); err != nil || files == nil {
		return row, fmt.Errorf("files must be an array: %s (%v)", row.Files, err)
	}
	for _, file := range files {
		obj, err := proofJobObject(file, "old_path", "new_path", "status", "before_count", "after_count", "complete", "declarations", "reason")
		if err != nil {
			return row, err
		}
		var declarations []json.RawMessage
		if err = json.Unmarshal(obj["declarations"], &declarations); err != nil || declarations == nil {
			return row, fmt.Errorf("declarations must be an array: %s (%v)", obj["declarations"], err)
		}
		for _, declaration := range declarations {
			if _, err := proofJobObject(declaration, "side", "kind", "name", "count"); err != nil {
				return row, err
			}
		}
	}
	return row, nil
}

type proofJobReply int

const (
	proofJobAccept proofJobReply = iota
	proofJobRefuse
	proofJobLoseReply
	proofJobCommitLoseReply
)

type proofJobInsert struct {
	payload string
	token   string
	rows    []proofJobWireRow
}

type proofJobJournalState struct {
	attempts       int
	pendingPayload string
}

type proofJobHTTPStore struct {
	t                     *testing.T
	server                *httptest.Server
	mu                    sync.Mutex
	repository            string
	defaultBranch         string
	runs                  []gitRunRow
	closes                []mergedClose
	baseRows              []gitBaseCommitRow
	baseReads             int
	githubReads           int
	lastRunReads          int
	writerFinalReads      int
	readJournal           func(repo, sha string) (proofJobJournalState, error)
	visible               map[string]proofJobWireRow
	formerRows            []proofJobWireRow
	sent                  []proofJobInsert
	reply                 proofJobReply
	sequentialUnavailable bool
}

func (s *proofJobHTTPStore) serveGitHub(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method != http.MethodGet || r.URL.Path != "/repos/"+s.repository || r.Header.Get("Authorization") != "Bearer fixture-token" {
		s.bad(w, "unexpected GitHub request: %s %s", r.Method, r.URL)
		return
	}
	s.githubReads++
	fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, proofJobRepoID, s.repository, s.defaultBranch)
}

func (s *proofJobHTTPStore) bad(w http.ResponseWriter, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	s.t.Error(msg)
	http.Error(w, msg, http.StatusBadRequest)
}

func (s *proofJobHTTPStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	login := r.Header.Get("X-ClickHouse-User")
	query := r.URL.Query()
	if r.Method != http.MethodPost || r.Header.Get("X-ClickHouse-Key") != proofJobPassword ||
		query.Get("wait_end_of_query") != "1" || query.Get("output_format_json_quote_64bit_integers") != "0" ||
		(login != "events_git" && login != "merge_proofs") {
		s.bad(w, "unexpected ClickHouse request as %q: %s %s", login, r.Method, r.URL)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.bad(w, "read ClickHouse request: %v", err)
		return
	}
	statement, payload, _ := strings.Cut(string(body), "\n")
	sql := strings.Join(strings.Fields(string(body)), " ")
	switch {
	case strings.HasPrefix(sql, "INSERT INTO events.git_merge_proofs "):
		s.insert(w, login, strings.Join(strings.Fields(statement), " "), payload)
	case strings.HasPrefix(sql, "SELECT ") && strings.Contains(sql, " FROM events.git_merge_proofs "):
		s.selectFinal(w, login, sql)
	case login != "merge_proofs" || !strings.HasSuffix(sql, " FORMAT JSONEachRow"):
		s.bad(w, "unexpected ClickHouse statement as %q: %s", login, sql)
	case sql == "SELECT name, type FROM system.columns WHERE database = 'events' AND table = 'git_merge_proofs' FORMAT JSONEachRow":
		for name, typ := range map[string]string{
			"repo": "String", "sha": "String", "first_parent": "String", "repository_id": "Nullable(UInt64)",
			"pr_state": "LowCardinality(String)", "pr": "Nullable(UInt64)", "merged_at": "Nullable(DateTime64(3, 'UTC'))",
			"evidence": "LowCardinality(String)", "run_at": "DateTime64(3, 'UTC')",
			"files": "Array(Tuple(old_path String, new_path String, status LowCardinality(String), before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8, declarations Array(Tuple(side LowCardinality(String), kind LowCardinality(String), name Nullable(String), count UInt32)), reason LowCardinality(String)))",
		} {
			s.send(w, map[string]string{"name": name, "type": typ})
		}
	case strings.Contains(sql, " FROM events.code_repository_list "):
		s.send(w, map[string]any{"project": "EXAMPLE", "repository": s.repository, "former_names": []string{}, "start_ms": factsAt(-10).UnixMilli()})
	case strings.Contains(sql, " FROM events.git_runs FINAL "):
		if !strings.Contains(sql, "repo = "+quote(s.repository)+" AND ok = 1 ORDER BY run_at DESC LIMIT 1") {
			s.bad(w, "last-run read must select the latest successful run for the repository: %s", sql)
			return
		}
		s.lastRunReads++
		var latest gitRunRow
		for _, run := range s.runs {
			if run.Repo == s.repository && run.OK == 1 && run.RunAt > latest.RunAt {
				latest = run
			}
		}
		if latest.Tip != "" {
			s.send(w, lastGitRun{Tip: latest.Tip, RunMillis: s.millis(latest.RunAt), BackfillMillis: s.millis(latest.BackfillFrom)})
		}
	case strings.Contains(sql, " FROM events.git_base_commits "):
		s.baseReads++
		for _, row := range s.baseRows {
			s.send(w, row)
		}
	case strings.Contains(sql, " FROM events.github_pull_items "):
		if !strings.Contains(sql, "repository = "+quote(s.repository)+" AND kind = 'pr' AND action = 'closed' AND merged") {
			s.bad(w, "merge attribution did not ask for exact merged closes: %s", sql)
			return
		}
		for _, row := range s.closes {
			s.send(w, row)
		}
	default:
		s.bad(w, "unexpected ClickHouse statement: %s", sql)
	}
}

func (s *proofJobHTTPStore) millis(stamp string) int64 {
	at, err := time.Parse(millisLayout, stamp)
	if err != nil {
		s.t.Error(err)
	}
	return at.UnixMilli()
}

func (s *proofJobHTTPStore) send(w http.ResponseWriter, row any) {
	if err := json.NewEncoder(w).Encode(row); err != nil {
		s.t.Error(err)
	}
}

func (s *proofJobHTTPStore) selectFinal(w http.ResponseWriter, login, sql string) {
	projection, filter, final := strings.Cut(sql, " FROM events.git_merge_proofs FINAL WHERE ")
	filter, sequential := strings.CutSuffix(filter, " SETTINGS select_sequential_consistency = 1 FORMAT JSONEachRow")
	if !final || !sequential {
		s.bad(w, "version read must use sequential FINAL on the bound repository: %s", sql)
		return
	}
	if strings.HasPrefix(filter, "(") && strings.HasSuffix(filter, ")") {
		filter = filter[1 : len(filter)-1]
	}
	repository := s.repository
	nameScope := "repo = " + quote(repository)
	idScope := fmt.Sprintf("repository_id = %d", proofJobRepoID)
	byID := false
	switch {
	case filter == nameScope:
	case filter == nameScope+" OR "+idScope, filter == idScope+" OR "+nameScope:
		byID = true
	case login == "events_git" && filter == "repo = "+quote(proofJobRepo):
		repository = proofJobRepo
	default:
		s.bad(w, "unexpected version read scope: %s", sql)
		return
	}
	if projection != "SELECT *" {
		columns := strings.FieldsFunc(projection, func(r rune) bool { return r == ' ' || r == ',' || r == '(' || r == ')' })
		for _, field := range proofJobRowFields {
			if !slices.Contains(columns, field) {
				s.bad(w, "version read omits v5 field %q: %s", field, sql)
				return
			}
		}
	}
	if login == "merge_proofs" {
		s.writerFinalReads++
	}
	if s.sequentialUnavailable {
		w.Header().Set("X-ClickHouse-Exception-Code", "285")
		http.Error(w, "Code: 285. Cannot serve a sequential read while a quorum write is pending", http.StatusInternalServerError)
		return
	}
	send := func(row proofJobWireRow) {
		if row.Repo == repository || (byID && row.RepositoryID != nil && *row.RepositoryID == proofJobRepoID) {
			s.send(w, row)
		}
	}
	for _, row := range s.visible {
		send(row)
	}
	for _, row := range s.formerRows {
		send(row)
	}
}

func (s *proofJobHTTPStore) insert(w http.ResponseWriter, login, statement, payload string) {
	settings, formatted := strings.CutSuffix(statement, " FORMAT JSONEachRow")
	_, settings, hasSettings := strings.Cut(settings, " SETTINGS ")
	values := strings.Split(settings, ", ")
	insert := proofJobInsert{payload: payload}
	for _, setting := range values {
		if value, ok := strings.CutPrefix(setting, "insert_deduplication_token = '"); ok {
			insert.token, _ = strings.CutSuffix(value, "'")
		}
	}
	if insert.token == "" {
		s.bad(w, "proof INSERT has no deduplication token")
		return
	}
	if login != "merge_proofs" || !formatted || !hasSettings || !slices.Contains(values, "insert_quorum = 2") ||
		!slices.Contains(values, "insert_quorum_parallel = 0") || !slices.Contains(values, "deduplicate_insert = 'enable'") {
		s.bad(w, "wrong proof INSERT login or settings as %q: %s", login, statement)
		return
	}
	shas := map[string]bool{}
	for line := range strings.Lines(payload) {
		row, err := proofJobDecode(line, s.repository)
		if err != nil || shas[row.SHA] {
			s.bad(w, "invalid proof INSERT row %q: %v (already sent SHA: %v)", line, err, shas[row.SHA])
			return
		}
		shas[row.SHA] = true
		insert.rows = append(insert.rows, row)
	}
	if len(insert.rows) == 0 || len(insert.rows) > 200 {
		s.bad(w, "proof INSERT contains %d rows, want 1–200", len(insert.rows))
		return
	}
	journal, err := s.readJournal(s.repository, insert.rows[0].SHA)
	if err != nil || journal.pendingPayload != payload {
		s.bad(w, "proof INSERT arrived before its exact payload was readable in the pending journal: %v", err)
		return
	}
	s.sent = append(s.sent, insert)
	if s.reply == proofJobRefuse {
		w.Header().Set("X-ClickHouse-Exception-Code", "497")
		http.Error(w, "Code: 497. INSERT refused", http.StatusForbidden)
		return
	}
	if s.reply == proofJobAccept || s.reply == proofJobCommitLoseReply {
		for _, row := range insert.rows {
			if saved, ok := s.visible[row.SHA]; !ok || row.RunAt > saved.RunAt {
				s.visible[row.SHA] = row
			}
		}
	}
	if s.reply == proofJobLoseReply || s.reply == proofJobCommitLoseReply {
		s.sequentialUnavailable = true
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusOK)
	}
}
