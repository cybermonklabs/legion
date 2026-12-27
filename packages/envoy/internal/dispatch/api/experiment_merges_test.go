package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	experimentTestRepo    = "example/exp-xb"
	experimentTestProject = "SBX"
	experimentTestID      = "exp-xb"
	experimentTestRunKey  = "exp-xb-r1"
)

// experimentSegmentFact is a row of the default segment: the project SBX's experiment exp-xb,
// bound to the launch exp-xb-r1, whose run key is not the experiment ID.
func experimentSegmentFact(kind string) telemetry.ExperimentMergeFact {
	return telemetry.ExperimentMergeFact{
		Kind: kind, Project: experimentTestProject, ExperimentID: experimentTestID, RunKey: new(experimentTestRunKey),
		Measure: new("c-throughput"), RegistrationVersion: new("3"), RepositoryID: new(uint64(4001)), Repo: experimentTestRepo,
		Version: "v-1", RunAt: experimentFactsAt,
	}
}

func experimentFile(status, oldPath, newPath string, before, after *uint32) telemetry.ExperimentMergeFile {
	file := telemetry.ExperimentMergeFile{Status: status, Before: before, After: after, Complete: true}
	if oldPath != "" {
		file.OldPath = new(oldPath)
	}
	if newPath != "" {
		file.NewPath = new(newPath)
	}
	return file
}

// Each merge has one kind by the framework's rule on its files, each written out from the proof
// rule's edge cases: a merge adds a proof when a proof file's count falls or a new proof file has
// none; it changes a proof when it touches a proof file and neither holds; and it is unknown when
// a proof file has no count, the file list is not complete, or the status, paths and evidence do
// not fit together. A proof file is a Proof.lean at any depth outside LinuxProof/, and a copy has
// one side, its new path.
func TestEachMergeHasOneKindByTheProofRule(t *testing.T) {
	t.Parallel()
	proof, spec, readme := "Linux/A/Proof.lean", "Linux/A/Spec.lean", "README.md"
	moved := "Linux/B/Proof.lean"
	complete, incomplete, noProof := experimentEvidenceComplete, "incomplete", experimentEvidenceNoProofPath
	one, zero, two := new(uint32(1)), new(uint32(0)), new(uint32(2))
	incompleteFile := experimentFile("modified", proof, proof, one, zero)
	incompleteFile.Complete = false
	for _, tc := range []struct {
		name     string
		evidence *string
		files    []telemetry.ExperimentMergeFile
		want     string
	}{
		{"a count that falls adds a proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("modified", proof, proof, one, zero)}, experimentMergeProof},
		{"five counts that fall add a proof once", &complete, []telemetry.ExperimentMergeFile{
			experimentFile("modified", proof, proof, one, zero), experimentFile("modified", moved, moved, two, one),
		}, experimentMergeProof},
		{"a new proof file with no placeholder adds a proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("added", "", proof, nil, zero)}, experimentMergeProof},
		{"a new proof file with placeholders changes a proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("added", "", proof, nil, two)}, experimentMergeProofChange},
		{"a rename with the same count changes a proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("renamed", proof, moved, one, one)}, experimentMergeProofChange},
		{"a rename whose count falls adds a proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("renamed", proof, moved, one, zero)}, experimentMergeProof},
		{"a deleted proof file changes a proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("removed", proof, "", one, nil)}, experimentMergeProofChange},
		{"a count that rises changes a proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("modified", proof, proof, zero, one)}, experimentMergeProofChange},
		{"a count that rises beside one that falls adds a proof", &complete, []telemetry.ExperimentMergeFile{
			experimentFile("modified", proof, proof, zero, one), experimentFile("modified", moved, moved, one, zero),
		}, experimentMergeProof},
		{"a proof file whose count does not move changes a proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("modified", proof, proof, one, one)}, experimentMergeProofChange},
		{"a copy is judged by its new path alone", &complete, []telemetry.ExperimentMergeFile{experimentFile("copied", proof, moved, one, zero)}, experimentMergeProof},
		{"a copy to a path that is no proof file touches no proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("copied", proof, spec, one, one)}, experimentMergeUnknown},
		{"a proof file with no count is unknown", &complete, []telemetry.ExperimentMergeFile{experimentFile("modified", proof, proof, one, nil)}, experimentMergeUnknown},
		{"a proof file the facts did not read whole is unknown", &complete, []telemetry.ExperimentMergeFile{incompleteFile}, experimentMergeUnknown},
		{"a file list that is not complete is unknown", &incomplete, []telemetry.ExperimentMergeFile{experimentFile("modified", proof, proof, one, zero)}, experimentMergeUnknown},
		{"no evidence is unknown", nil, []telemetry.ExperimentMergeFile{experimentFile("modified", proof, proof, one, zero)}, experimentMergeUnknown},
		{"a complete diff that changes no proof file is other", &noProof, nil, experimentMergeOther},
		{"a complete diff of no proof file that lists one does not fit", &noProof, []telemetry.ExperimentMergeFile{experimentFile("modified", proof, proof, one, zero)}, experimentMergeUnknown},
		{"complete evidence that lists no proof file does not fit", &complete, []telemetry.ExperimentMergeFile{experimentFile("modified", readme, readme, nil, nil)}, experimentMergeUnknown},
		{"a Spec.lean is no proof file", &complete, []telemetry.ExperimentMergeFile{experimentFile("modified", spec, spec, one, zero)}, experimentMergeUnknown},
		{"a Proof.lean under LinuxProof/ is no proof file", &complete, []telemetry.ExperimentMergeFile{
			experimentFile("modified", "LinuxProof/Proof.lean", "LinuxProof/Proof.lean", one, zero),
		}, experimentMergeUnknown},
		{"an added file with an old path does not fit", &complete, []telemetry.ExperimentMergeFile{experimentFile("added", proof, proof, nil, zero)}, experimentMergeUnknown},
		{"an added file with a before count does not fit", &complete, []telemetry.ExperimentMergeFile{experimentFile("added", "", proof, one, zero)}, experimentMergeUnknown},
		{"a deleted file with a new path does not fit", &complete, []telemetry.ExperimentMergeFile{experimentFile("deleted", proof, proof, one, nil)}, experimentMergeUnknown},
		{"a rename with one path does not fit", &complete, []telemetry.ExperimentMergeFile{experimentFile("renamed", "", moved, nil, zero)}, experimentMergeUnknown},
		{"an unchanged file whose count moves does not fit", &complete, []telemetry.ExperimentMergeFile{experimentFile("unchanged", proof, proof, one, zero)}, experimentMergeUnknown},
		{"an unchanged file whose count stays changes a proof", &complete, []telemetry.ExperimentMergeFile{experimentFile("unchanged", proof, proof, one, one)}, experimentMergeProofChange},
		{"a status the rule does not know does not fit", &complete, []telemetry.ExperimentMergeFile{experimentFile("moved", proof, moved, one, zero)}, experimentMergeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kind, gap := experimentKindOf(tc.evidence, tc.files)
			if kind != tc.want || (gap != nil) != (kind == experimentMergeUnknown) {
				t.Errorf("kind = %s (gap %v), want %s with a gap exactly when unknown", kind, gap, tc.want)
			}
		})
	}
}

var experimentFactsAt = time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)

func experimentCoverageFact(from, until time.Time, state, reason string) telemetry.ExperimentMergeFact {
	fact := experimentSegmentFact("coverage")
	fact.CoveredFrom, fact.CoveredUntil, fact.State = new(from), new(until), new(state)
	if reason != "" {
		fact.Reason = new(reason)
	}
	return fact
}

func experimentMergeFact(sha string, pr uint64, merged time.Time, evidence string, files ...telemetry.ExperimentMergeFile) telemetry.ExperimentMergeFact {
	fact := experimentSegmentFact("merge")
	fact.SHA, fact.MergedAt, fact.Evidence, fact.Files = new(sha), new(merged), new(evidence), files
	if pr != 0 {
		fact.PR = new(pr)
	}
	return fact
}

func experimentCommitFact(sha, state string, committed *time.Time, evidence string, files ...telemetry.ExperimentMergeFile) telemetry.ExperimentMergeFact {
	fact := experimentSegmentFact("commit")
	fact.SHA, fact.PRState, fact.CommittedAt, fact.Evidence, fact.Files = new(sha), new(state), committed, new(evidence), files
	return fact
}

func experimentDeliveredJSON(t *testing.T, delivered experimentDeliveredRead) string {
	t.Helper()
	text, err := json.Marshal(delivered)
	if err != nil {
		t.Fatalf("encode delivered: %v", err)
	}
	return string(text)
}

// experimentOtherSegment moves fact to a second segment of the same launch: the measure c-time
// over the repository example/exp-xc, published as v-9.
func experimentOtherSegment(fact telemetry.ExperimentMergeFact) telemetry.ExperimentMergeFact {
	fact.Measure, fact.RepositoryID, fact.Repo, fact.Version = new("c-time"), new(uint64(4003)), "example/exp-xc", "v-9"
	return fact
}

// TestTheMergesOfAWindowAreKnownOnlyWhenTheFactsCoverIt holds the merges of a window to be known
// only when every segment the facts answer is covered: each segment's one coverage row is complete,
// starts at or before the window's start and reaches the window's end, every row names the project
// and the experiment ID asked for and one launch, and every merge and commit belongs to a covered
// segment's publication. Otherwise, with no coverage row, a coverage row that is not complete,
// starts after the window's start (with a merge in its covered part) or ends before the window's
// end, one of two segments not covered, rows of another project or experiment, rows of two
// launches, two coverage rows of one segment, a merge of no covered segment or of another
// publication, or a merge with no single merge time, every count is null beside the reason, never
// 0. The repositories are the segments' own, for display, and none without a coverage row: no name
// is built from the ID. A covered window with no merge is 0. The run key differs from the
// experiment ID in every case, and the controls are known: a segment that holds exactly the window,
// and two covered segments.
func TestTheMergesOfAWindowAreKnownOnlyWhenTheFactsCoverIt(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	proof := "Linux/A/Proof.lean"
	falls := experimentFile("modified", proof, proof, new(uint32(1)), new(uint32(0)))
	covered := experimentCoverageFact(from.Add(-time.Hour), to.Add(time.Hour), experimentEvidenceComplete, "")
	otherVersion := experimentMergeFact("m2", 8, from.Add(2*time.Hour), experimentEvidenceComplete, falls)
	otherVersion.Version = "v-2"
	noSegment := experimentMergeFact("m2", 8, from.Add(2*time.Hour), experimentEvidenceComplete, falls)
	noSegment.RepositoryID = new(uint64(4002))
	otherExperiment := experimentMergeFact("m2", 8, from.Add(2*time.Hour), experimentEvidenceComplete, falls)
	otherExperiment.ExperimentID = "exp-xa"
	otherProject := experimentCoverageFact(from, to, experimentEvidenceComplete, "")
	otherProject.Project = "OTHER"
	otherLaunch := experimentOtherSegment(experimentCoverageFact(from, to, experimentEvidenceComplete, ""))
	otherLaunch.RunKey = new("exp-xb-r2")
	undated := experimentMergeFact("m3", 9, from, experimentEvidenceComplete, falls)
	undated.MergedAt = nil
	twoTimes := experimentMergeFact("m4", 10, from.Add(3*time.Hour), experimentEvidenceComplete, falls)
	twoTimesAgain := experimentMergeFact("m4", 10, from.Add(4*time.Hour), experimentEvidenceComplete, falls)
	merge := experimentMergeFact("m1", 7, from.Add(time.Hour), experimentEvidenceComplete, falls)
	lateMerge := experimentMergeFact("m1", 7, from.Add(7*time.Hour), experimentEvidenceComplete, falls)
	walking := experimentOtherSegment(experimentCoverageFact(from, to, "extending", "the walk has reached 26 Dec, 12:00 UTC"))
	repos := []string{experimentTestRepo}
	for _, tc := range []struct {
		name         string
		facts        []telemetry.ExperimentMergeFact
		reason       string
		repositories []string
	}{
		{"no coverage row", []telemetry.ExperimentMergeFact{merge}, experimentCoverageNotVerified, []string{}},
		{"no row at all", nil, experimentCoverageNotVerified, []string{}},
		{"coverage that ends before the window's end", []telemetry.ExperimentMergeFact{
			experimentCoverageFact(from, to.Add(-time.Hour), experimentEvidenceComplete, ""), merge,
		}, experimentCoverageNotVerified, repos},
		{"coverage that starts after the window's start", []telemetry.ExperimentMergeFact{
			experimentCoverageFact(from.Add(6*time.Hour), to, experimentEvidenceComplete, ""), lateMerge,
		}, experimentCoverageNotVerified, repos},
		{"coverage that is not complete gives its own reason", []telemetry.ExperimentMergeFact{
			experimentCoverageFact(from, to, "extending", "the walk has reached 26 Dec, 12:00 UTC"), merge,
		}, "the walk has reached 26 Dec, 12:00 UTC", repos},
		{"one of two segments not complete", []telemetry.ExperimentMergeFact{covered, merge, walking},
			"the walk has reached 26 Dec, 12:00 UTC", []string{experimentTestRepo, "example/exp-xc"}},
		{"rows of another experiment", []telemetry.ExperimentMergeFact{covered, merge, otherExperiment}, "another project or experiment", repos},
		{"rows of another project", []telemetry.ExperimentMergeFact{covered, merge, otherProject}, "another project or experiment", repos},
		{"rows of two launches", []telemetry.ExperimentMergeFact{covered, merge, otherLaunch}, "more than one launch",
			[]string{experimentTestRepo, "example/exp-xc"}},
		{"two coverage rows of one segment", []telemetry.ExperimentMergeFact{covered, covered, merge}, "more than one coverage row", repos},
		{"a merge of no covered segment", []telemetry.ExperimentMergeFact{covered, merge, noSegment}, "no coverage row of its own", repos},
		{"a merge of another publication", []telemetry.ExperimentMergeFact{covered, merge, otherVersion}, "no coverage row of its own", repos},
		{"a merge with no merge time", []telemetry.ExperimentMergeFact{covered, merge, undated}, "1 merge has no merge time", repos},
		{"a merge with two merge times", []telemetry.ExperimentMergeFact{covered, merge, twoTimes, twoTimesAgain}, "1 merge has no merge time", repos},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			delivered, _, reason := experimentDeliveredOf(experimentTestProject, experimentTestID, tc.facts, from, to)
			if delivered.Merges != nil || delivered.Proofs != nil || delivered.ProofChanges != nil || delivered.Unknown != nil ||
				len(delivered.Pulls)+len(delivered.Days)+len(delivered.Commits) != 0 || delivered.Reason == nil ||
				!strings.Contains(*delivered.Reason, tc.reason) || reason == nil || *reason != *delivered.Reason {
				t.Errorf("delivered = %s, source reason %v; want every count null and no merge beside a reason holding %q",
					experimentDeliveredJSON(t, delivered), reason, tc.reason)
			}
			if !slices.Equal(delivered.Repositories, tc.repositories) {
				t.Errorf("repositories = %q, want %q", delivered.Repositories, tc.repositories)
			}
		})
	}
	delivered, version, reason := experimentDeliveredOf(experimentTestProject, experimentTestID, []telemetry.ExperimentMergeFact{covered}, from, to)
	if want := `{"repositories":["` + experimentTestRepo + `"],"merges":0,"proofs":0,"proof_changes":0,"unknown":0,"reason":null,` +
		`"days":[],"pulls":[],"commits":[]}`; experimentDeliveredJSON(t, delivered) != want || version == nil || *version != "v-1" || reason != nil {
		t.Errorf("a covered window with no merge = %s, version %v, reason %v; want %s, version v-1 and no reason",
			experimentDeliveredJSON(t, delivered), version, reason, want)
	}
	exact := experimentCoverageFact(from, to, experimentEvidenceComplete, "")
	delivered, _, reason = experimentDeliveredOf(experimentTestProject, experimentTestID, []telemetry.ExperimentMergeFact{exact, merge}, from, to)
	if delivered.Merges == nil || *delivered.Merges != 1 || reason != nil {
		t.Errorf("control: a complete segment that holds exactly the window = %s, reason %v; want its 1 merge known",
			experimentDeliveredJSON(t, delivered), reason)
	}
	second := experimentOtherSegment(experimentCoverageFact(from, to, experimentEvidenceComplete, ""))
	secondMerge := experimentOtherSegment(experimentMergeFact("m7", 7, from.Add(2*time.Hour), experimentEvidenceComplete, falls))
	delivered, version, reason = experimentDeliveredOf(experimentTestProject, experimentTestID,
		[]telemetry.ExperimentMergeFact{covered, merge, second, secondMerge}, from, to)
	if delivered.Merges == nil || *delivered.Merges != 2 || delivered.Proofs == nil || *delivered.Proofs != 2 || reason != nil ||
		!slices.Equal(delivered.Repositories, []string{experimentTestRepo, "example/exp-xc"}) ||
		version == nil || *version != "v-1, v-9" {
		t.Errorf("control: two covered segments = %s, version %v, reason %v; want both merges, both repositories and version \"v-1, v-9\"",
			experimentDeliveredJSON(t, delivered), version, reason)
	}
	shared := experimentOtherSegment(experimentMergeFact("m1", 7, from.Add(time.Hour), experimentEvidenceComplete, falls))
	shared.RepositoryID, shared.Repo = merge.RepositoryID, merge.Repo
	sharedCoverage := experimentOtherSegment(experimentCoverageFact(from, to, experimentEvidenceComplete, ""))
	sharedCoverage.RepositoryID, sharedCoverage.Repo, sharedCoverage.Version = merge.RepositoryID, merge.Repo, "v-1"
	shared.Version = "v-1"
	delivered, _, reason = experimentDeliveredOf(experimentTestProject, experimentTestID,
		[]telemetry.ExperimentMergeFact{covered, merge, sharedCoverage, shared}, from, to)
	if delivered.Merges == nil || *delivered.Merges != 1 || len(delivered.Pulls) != 1 || delivered.Pulls[0].Number == nil ||
		*delivered.Pulls[0].Number != 7 || reason != nil {
		t.Errorf("a pull request two segments of the launch link = %s, reason %v; want it counted once, as #7",
			experimentDeliveredJSON(t, delivered), reason)
	}
}

// The merges of a covered window each have their kind; their counts and each day's are known
// only when no merge is unknown and no commit whose pull request is not resolved touches a proof
// file or may; the reason counts each gap. A merge outside the window is not listed. A merge whose
// rows name two pull requests has no number, and one pull request of two merge commits leaves
// both unknown. A direct push that touches a proof file is listed beside the merges with its kind
// and counts in nothing; one that touches no proof file is not listed.
func TestTheMergesOfACoveredWindowCountEachKindAndEachGap(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	proof, readme := "Linux/A/Proof.lean", "README.md"
	falls := experimentFile("modified", proof, proof, new(uint32(1)), new(uint32(0)))
	stays := experimentFile("modified", proof, proof, new(uint32(1)), new(uint32(1)))
	other := experimentFile("modified", readme, readme, nil, nil)
	covered := experimentCoverageFact(from, to, experimentEvidenceComplete, "")
	later := from.Add(30 * time.Hour)
	day2 := from.Add(-2 * time.Hour)
	base := []telemetry.ExperimentMergeFact{
		covered,
		experimentMergeFact("m1", 901, from.Add(10*time.Hour), experimentEvidenceComplete, falls),
		experimentMergeFact("m2", 902, from.Add(12*time.Hour), experimentEvidenceComplete, stays),
		experimentMergeFact("m3", 903, from.Add(13*time.Hour), experimentEvidenceNoProofPath),
		experimentMergeFact("m0", 900, day2, experimentEvidenceComplete, falls),
		experimentCommitFact("d1", experimentDirectPush, new(from.Add(15*time.Hour)), experimentEvidenceComplete, stays),
		experimentCommitFact("d2", experimentDirectPush, new(from.Add(16*time.Hour)), experimentEvidenceNoProofPath, other),
		experimentCommitFact("d3", experimentDirectPush, new(later), experimentEvidenceComplete, falls),
	}
	delivered, version, reason := experimentDeliveredOf(experimentTestProject, experimentTestID, base, from, to)
	if want := `{"repositories":["` + experimentTestRepo + `"],"merges":3,"proofs":1,"proof_changes":1,"unknown":0,"reason":null,` +
		`"days":[{"day":"2026-12-26T00:00:00Z","merges":3,"proofs":1,"proof_changes":1}],` +
		`"pulls":[{"repo":"` + experimentTestRepo + `","number":901,"sha":"m1","merged_at":"2026-12-26T10:00:00Z","kind":"proof","changed_paths":["Linux/A/Proof.lean"]},` +
		`{"repo":"` + experimentTestRepo + `","number":902,"sha":"m2","merged_at":"2026-12-26T12:00:00Z","kind":"proof_change","changed_paths":["Linux/A/Proof.lean"]},` +
		`{"repo":"` + experimentTestRepo + `","number":903,"sha":"m3","merged_at":"2026-12-26T13:00:00Z","kind":"other","changed_paths":null}],` +
		`"commits":[{"repo":"` + experimentTestRepo + `","sha":"d1","committed_at":"2026-12-26T15:00:00Z","kind":"proof_change","changed_paths":["Linux/A/Proof.lean"]}]}`; experimentDeliveredJSON(t, delivered) != want || version == nil || *version != "v-1" || reason != nil {
		t.Errorf("a covered window = %s, version %v, reason %v;\nwant %s, version v-1 and no reason",
			experimentDeliveredJSON(t, delivered), version, reason, want)
	}

	twoPulls := experimentMergeFact("m5", 904, from.Add(14*time.Hour), experimentEvidenceComplete, falls)
	twoPullsAgain := experimentMergeFact("m5", 905, from.Add(14*time.Hour), experimentEvidenceComplete, falls)
	twoMerges := experimentMergeFact("m6", 906, from.Add(17*time.Hour), experimentEvidenceComplete, falls)
	twoMergesAgain := experimentMergeFact("m7", 906, from.Add(18*time.Hour), experimentEvidenceComplete, falls)
	noPull := experimentMergeFact("m8", 0, from.Add(19*time.Hour), experimentEvidenceComplete, falls)
	uncounted := experimentMergeFact("m9", 907, from.Add(20*time.Hour), experimentEvidenceComplete,
		experimentFile("modified", proof, proof, new(uint32(1)), nil))
	unknowns := append(slices.Clone(base), twoPulls, twoPullsAgain, twoMerges, twoMergesAgain, noPull, uncounted)
	delivered, _, reason = experimentDeliveredOf(experimentTestProject, experimentTestID, unknowns, from, to)
	kinds := map[string]string{}
	numbers := map[string]*int{}
	for _, pull := range delivered.Pulls {
		kinds[pull.SHA], numbers[pull.SHA] = pull.Kind, pull.Number
	}
	if kinds["m5"] != experimentMergeUnknown || numbers["m5"] != nil || kinds["m6"] != experimentMergeUnknown || numbers["m6"] == nil || *numbers["m6"] != 906 ||
		kinds["m7"] != experimentMergeUnknown || kinds["m8"] != experimentMergeUnknown || numbers["m8"] != nil || kinds["m9"] != experimentMergeUnknown {
		t.Errorf("pulls = %s; want m5 unknown with no number, m6 and m7 unknown with number 906, m8 unknown with no number, m9 unknown",
			experimentDeliveredJSON(t, delivered))
	}
	if delivered.Merges == nil || *delivered.Merges != 8 || delivered.Unknown == nil || *delivered.Unknown != 5 ||
		delivered.Proofs != nil || delivered.ProofChanges != nil || reason != nil || delivered.Reason == nil ||
		*delivered.Reason != "the facts give 4 merges no single pull request and merge time, or one pull request two merge commits; "+
			"a proof file of 1 merge has no count" || len(delivered.Days) != 1 || delivered.Days[0].Merges != 8 || delivered.Days[0].Proofs != nil {
		t.Errorf("delivered = %s; want 8 merges, 5 unknown, proofs and proof changes null on the window and its day, "+
			"beside the reason counting 4 attribution gaps and 1 count gap, and no source reason", experimentDeliveredJSON(t, delivered))
	}

	unresolved := append(slices.Clone(base),
		experimentCommitFact("u1", "none", new(from.Add(18*time.Hour)), experimentEvidenceComplete, falls),
		experimentCommitFact("u2", "unresolved", new(from.Add(19*time.Hour)), experimentEvidenceNoProofPath, other))
	delivered, _, _ = experimentDeliveredOf(experimentTestProject, experimentTestID, unresolved, from, to)
	if delivered.Merges == nil || *delivered.Merges != 3 || delivered.Unknown == nil || *delivered.Unknown != 0 || delivered.Proofs != nil ||
		delivered.ProofChanges != nil || delivered.Days[0].Proofs != nil || len(delivered.Commits) != 1 || delivered.Reason == nil ||
		*delivered.Reason != "1 commit whose pull request is not resolved touches a proof file, or may" {
		t.Errorf("delivered = %s; want the 3 merges, proofs null on the window and its day, only d1 listed, "+
			"beside the reason of the 1 unresolved commit u1 touching a proof file", experimentDeliveredJSON(t, delivered))
	}
	quiet := append(slices.Clone(base),
		experimentCommitFact("u2", "unresolved", new(from.Add(19*time.Hour)), experimentEvidenceNoProofPath, other))
	delivered, _, _ = experimentDeliveredOf(experimentTestProject, experimentTestID, quiet, from, to)
	if delivered.Proofs == nil || *delivered.Proofs != 1 || delivered.Reason != nil {
		t.Errorf("delivered = %s; want 1 proof and no reason: an unresolved commit of no proof file has no effect on proofs",
			experimentDeliveredJSON(t, delivered))
	}
}
