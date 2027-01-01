package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

func TestMergeProofsJobRefusesNonIncreasingVersionBeforeInsert(t *testing.T) {
	for _, ts := range []struct {
		name   string
		offset time.Duration
	}{
		{"equal millisecond", 0},
		{"older millisecond", -time.Millisecond},
		{"strictly later", time.Millisecond},
	} {
		t.Run(ts.name, func(t *testing.T) {
			t.Parallel()
			h := newProofJobFixture(t)
			sha := h.proofCommit(h.anchor, 1)
			wire := h.knownRow(h.anchor, sha, h.now)
			h.store.visible[sha] = wire
			before, err := decodeMergeProofBatch(rowsBody([]proofJobWireRow{wire}))
			if err != nil || len(before) != 1 {
				t.Fatalf("decode planted row: %v", err)
			}
			latest := map[string]mergeProofStoreRow{sha: before[0]}
			row := before[0]
			row.RunAt = h.now.Add(ts.offset).Format(millisLayout)
			pr := uint64(5)
			row.PRState, row.PR = "matched", &pr
			source := mergeProofSource{Repository: proofJobRepo, RepositoryID: proofJobRepoID, DefaultRef: proofJobRef, WalkFromExclusive: h.anchor}
			core, err := newClickhouseGitStore(t.Context(), h.store.server.URL, telemetry.Login{User: "merge_proofs", Password: proofJobPassword})
			if err != nil {
				t.Fatal(err)
			}
			journal, err := openMergeProofJournal(h.workDir, proofJobRepoID)
			if err != nil {
				t.Fatal(err)
			}
			job := mergeProofsJob{store: &clickhouseMergeProofStore{clickhouseGitStore: core, quorum: 2}}
			err = job.publishProofBatch(t.Context(), source, latest, []mergeProofStoreRow{row}, nil, journal)
			if ts.offset <= 0 {
				if len(h.store.sent) != 0 || journal.Pending != nil || err == nil || !strings.Contains(err.Error(), "strictly later") {
					t.Fatalf("publishing the changed row at %s sent %d INSERTs and returned %v, want refusal before journaling or inserting", row.RunAt, len(h.store.sent), err)
				}
				h.wantAttribution(h.final(sha), "none", 0, "")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			h.wantInserted(sha)
			h.wantAttribution(h.final(sha), "matched", pr, "")
		})
	}
}

func TestMergeProofsJobRefusesRenamedRepositoryWithExistingProofRows(t *testing.T) {
	t.Parallel()
	const renamed = "example-org/linux-exp-renamed"
	h := newProofJobFixture(t)
	sha := h.proofCommit(h.anchor, 1)
	h.answer[sha] = proofJobComplete
	historical := h.knownRow(h.anchor, sha, h.now.Add(-time.Minute))
	h.store.formerRows = []proofJobWireRow{historical}

	bare := filepath.Join(filepath.Dir(h.remote.bare), filepath.Base(renamed)+".git")
	if err := os.Rename(h.remote.bare, bare); err != nil {
		t.Fatal(err)
	}
	h.remote.bare = bare
	h.store.repository = renamed
	h.publish(sha)

	err := h.run()
	if err == nil || !strings.Contains(err.Error(), proofJobRepo) || !strings.Contains(err.Error(), renamed) {
		t.Errorf("writer returned %v, want a refusal identifying both %s and %s", err, proofJobRepo, renamed)
	}
	if h.store.githubReads != 1 || h.store.writerFinalReads == 0 {
		t.Errorf("writer did not verify the new binding and look up existing proof rows (GitHub reads %d, sequential FINAL reads %d)",
			h.store.githubReads, h.store.writerFinalReads)
	}
	if len(h.reads) != 0 || len(h.store.sent) != 0 {
		t.Errorf("writer reached proof comparison or insertion after a rename: comparisons %v, INSERTs %d", h.reads, len(h.store.sent))
	}
	if rows := h.finalRows(); len(rows) != 0 {
		t.Errorf("writer created proof rows under the new name: %+v", rows)
	}
	if rows := h.finalRowsFor(proofJobRepo); !reflect.DeepEqual(rows, []proofJobWireRow{historical}) {
		t.Errorf("historical proof rows changed: %+v, want %+v", rows, historical)
	}
	h.wantAttempts(sha, 0)
	h.wantPending(sha, "")
}

func TestMergeProofsJobDoesNotReuseResultAfterPinnedInputsChange(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	h.registry = []leanRegistryEntry{{Repository: proofJobRepo, Layer: "sha256:" + strings.Repeat("a", 64)}}
	sha := h.proofCommit(h.anchor, 1)
	h.answer[sha] = proofJobComplete
	h.publish(sha)
	h.runOK()
	h.wantEvidence(h.final(sha), "declarations_complete", proofJobKnownFiles)
	before := h.final(sha).RunAt

	h.answer[sha] = proofJobCompileFailure
	h.registry[0].Layer = "sha256:" + strings.Repeat("b", 64)
	h.store.closes = []mergedClose{{Number: 5, RepositoryID: proofJobRepoID, SHA: sha, MergedMillis: factsAt(1).UnixMilli()}}
	h.runOK()
	h.wantReads([]string{sha, sha}, []string{h.anchor, h.anchor})
	h.wantInserted(sha, sha)
	after := h.final(sha)
	h.wantEvidence(after, "declarations_incomplete", proofJobFailedFiles)
	h.wantAttribution(after, "matched", 5, factsStamp(1))
	if after.RunAt <= before {
		t.Fatalf("replacement proof version = %s, want later than %s", after.RunAt, before)
	}
}

func TestMergeProofsJobReplaysPendingAttributionAfterPinnedInputsChange(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	h.registry = []leanRegistryEntry{{Repository: proofJobRepo, Layer: "sha256:" + strings.Repeat("a", 64)}}
	sha := h.proofCommit(h.anchor, 1)
	h.answer[sha] = proofJobComplete
	h.publish(sha)
	h.runOK()
	h.wantInserted(sha)
	h.wantAttempts(sha, 1)
	before := h.final(sha)
	h.wantEvidence(before, "declarations_complete", proofJobKnownFiles)
	h.wantAttribution(before, "none", 0, "")

	h.store.closes = []mergedClose{{Number: 5, RepositoryID: proofJobRepoID, SHA: sha, MergedMillis: factsAt(1).UnixMilli()}}
	h.store.reply = proofJobLoseReply
	if err := h.run(); err == nil {
		t.Fatal("writer succeeded despite losing the attribution insert reply")
	}
	h.wantInserted(sha, sha)
	h.wantReads([]string{sha}, []string{h.anchor})
	h.wantAttempts(sha, 1)
	pending := h.store.sent[1]
	h.wantPending(sha, pending.payload)
	pendingRow := pending.rows[0]
	h.wantAttribution(pendingRow, "matched", 5, factsStamp(1))
	h.wantEvidence(pendingRow, "declarations_complete", proofJobKnownFiles)
	if pendingRow.RunAt <= before.RunAt {
		t.Fatalf("pending attribution version = %s, want later than %s", pendingRow.RunAt, before.RunAt)
	}
	h.store.sequentialUnavailable = false
	visible := h.final(sha)
	if visible.RunAt != before.RunAt {
		t.Fatalf("visible version after lost reply = %s, want %s", visible.RunAt, before.RunAt)
	}
	h.wantAttribution(visible, "none", 0, "")

	h.registry[0].Layer = "sha256:" + strings.Repeat("b", 64)
	h.answer[sha] = proofJobCompileFailure
	h.now = h.now.Add(time.Minute)
	h.store.reply = proofJobAccept
	if err := h.run(); err != nil {
		t.Fatalf("resume pending attribution after pin change: %v", err)
	}
	h.wantInserted(sha, sha, sha, sha)
	replay := h.store.sent[2]
	if replay.payload != pending.payload || replay.rows[0].RunAt != pendingRow.RunAt {
		t.Fatalf("replayed attribution = %q at %s, want %q at %s", replay.payload, replay.rows[0].RunAt, pending.payload, pendingRow.RunAt)
	}
	after := h.final(sha)
	h.wantAttribution(after, "matched", 5, factsStamp(1))
	h.wantEvidence(after, "declarations_incomplete", proofJobFailedFiles)
	if after.RunAt <= pendingRow.RunAt {
		t.Fatalf("replacement proof version = %s, want later than %s", after.RunAt, pendingRow.RunAt)
	}
	h.wantPending(sha, "")
	h.wantAttempts(sha, 1)

	h.runOK()
	h.wantInserted(sha, sha, sha, sha)
	h.wantReads([]string{sha, sha}, []string{h.anchor, h.anchor})
	h.wantAttempts(sha, 1)
}

func TestMergeProofsJobDoesNotReplayUnconfirmedResultAfterPinnedInputsChange(t *testing.T) {
	t.Parallel()
	h := newProofJobFixture(t)
	h.registry = []leanRegistryEntry{{Repository: proofJobRepo, Layer: "sha256:" + strings.Repeat("a", 64)}}
	sha := h.proofCommit(h.anchor, 1)
	h.answer[sha] = proofJobComplete
	h.publish(sha)
	h.store.reply = proofJobLoseReply
	h.runDeferred()
	h.wantInserted(sha)
	pending := h.store.sent[0]
	h.wantPending(sha, pending.payload)

	h.registry[0].Layer = "sha256:" + strings.Repeat("b", 64)
	h.answer[sha] = proofJobCompileFailure
	h.store.reply = proofJobAccept
	h.store.sequentialUnavailable = false
	err := h.run()
	if err == nil || !strings.Contains(err.Error(), "pending proof batch used different pinned inputs") {
		t.Errorf("resume with changed inputs returned %v, want a pin-change refusal", err)
	}
	h.wantInserted(sha)
	h.wantPending(sha, pending.payload)
	h.wantAttempts(sha, 0)
	h.wantReads([]string{sha}, []string{h.anchor})

	h.store.visible[sha] = pending.rows[0]
	h.runOK()
	h.wantInserted(sha, sha)
	h.wantPending(sha, "")
	h.wantAttempts(sha, 1)
	h.wantReads([]string{sha, sha}, []string{h.anchor, h.anchor})
	after := h.final(sha)
	h.wantEvidence(after, "declarations_incomplete", proofJobFailedFiles)
	if after.RunAt <= pending.rows[0].RunAt {
		t.Fatalf("replacement proof version = %s, want later than %s", after.RunAt, pending.rows[0].RunAt)
	}
}

func TestMergeProofsJobValidatesAnchorBeforePendingRecovery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mergedAt  int64
		confirmed bool
		wantError string
	}{
		{name: "unconfirmed", mergedAt: factsAt(-10).UnixMilli(), wantError: "excludes a merge at or after the registry start"},
		{name: "confirmed", mergedAt: factsAt(-10).UnixMilli(), confirmed: true, wantError: "excludes a merge at or after the registry start"},
		{name: "unknown merge time", wantError: "excludes a merge with unknown merge time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newProofJobFixture(t)
			sha := h.proofCommit(h.anchor, 1)
			h.answer[sha] = proofJobComplete
			h.publish(sha)
			h.store.reply = proofJobLoseReply
			err := h.run()
			if err == nil {
				t.Fatal("writer succeeded despite the lost insert reply")
			}
			h.wantInserted(sha)
			pending := h.store.sent[0]
			h.wantPending(sha, pending.payload)
			h.wantAttempts(sha, 0)

			h.store.reply = proofJobAccept
			h.store.sequentialUnavailable = false
			if tc.confirmed {
				h.store.visible[sha] = pending.rows[0]
			}
			close := mergedClose{Number: 5, RepositoryID: proofJobRepoID, SHA: h.anchor, MergedMillis: tc.mergedAt}
			earlier := close
			earlier.MergedMillis = factsAt(-11).UnixMilli()
			if tc.mergedAt == 0 {
				earlier.Number = 6
			}
			h.store.closes = []mergedClose{close, earlier}
			err = h.run()
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("restart with a late close for the excluded anchor returned %v, want %q", err, tc.wantError)
			}
			h.wantInserted(sha)
			h.wantPending(sha, pending.payload)
			h.wantAttempts(sha, 0)
			h.wantReads([]string{sha}, []string{h.anchor})

			close.MergedMillis = factsAt(-11).UnixMilli()
			if tc.mergedAt == 0 {
				h.store.closes = append(h.store.closes, close)
			} else {
				h.store.closes[0] = close
			}
			h.runOK()
			if tc.confirmed {
				h.wantInserted(sha)
			} else {
				h.wantInserted(sha, sha)
				if got := h.store.sent[1].payload; got != pending.payload {
					t.Fatalf("replayed a different payload after the anchor became valid: %q, want %q", got, pending.payload)
				}
			}
			h.wantPending(sha, "")
			h.wantAttempts(sha, 1)
			h.wantReads([]string{sha}, []string{h.anchor})
		})
	}
}
