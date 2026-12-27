package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	experimentMergeProof       = "proof"
	experimentMergeProofChange = "proof_change"
	experimentMergeOther       = "other"
	experimentMergeUnknown     = "unknown"
)

const (
	experimentEvidenceComplete    = "complete"
	experimentEvidenceNoProofPath = "no_proof_path"
	experimentDirectPush          = "direct"
)

const experimentCoverageNotVerified = "Merge coverage for this repository and period is not verified."

const (
	experimentProofFile     = "Proof.lean"
	experimentProofExcluded = "LinuxProof/"
)

type experimentMergeGap int

const (
	experimentGapAttribution experimentMergeGap = iota
	experimentGapCount
	experimentGapFiles
	experimentGapFit
	experimentGapUnresolved
)

func experimentMerges(n int) string {
	if n == 1 {
		return "1 merge"
	}
	return fmt.Sprintf("%d merges", n)
}

var experimentGapWords = map[experimentMergeGap]func(n int) string{
	experimentGapAttribution: func(n int) string {
		return "the facts give " + experimentMerges(n) + " no single pull request and merge time, or one pull request two merge commits"
	},
	experimentGapCount: func(n int) string { return "a proof file of " + experimentMerges(n) + " has no count" },
	experimentGapFiles: func(n int) string {
		return "the facts do not say the file list of " + experimentMerges(n) + " is complete"
	},
	experimentGapFit: func(n int) string {
		return "the status, paths and evidence of the files of " + experimentMerges(n) + " do not fit together"
	},
	experimentGapUnresolved: func(n int) string {
		if n == 1 {
			return "1 commit whose pull request is not resolved touches a proof file, or may"
		}
		return fmt.Sprintf("%d commits whose pull request is not resolved touch a proof file, or may", n)
	},
}

func experimentProofPath(name *string) bool {
	return name != nil && path.Base(*name) == experimentProofFile && !strings.HasPrefix(*name, experimentProofExcluded)
}

func experimentFileFits(file telemetry.ExperimentMergeFile) bool {
	switch file.Status {
	case "added":
		return file.OldPath == nil && file.Before == nil && file.NewPath != nil
	case "removed", "deleted":
		return file.NewPath == nil && file.After == nil && file.OldPath != nil
	case "renamed", "copied":
		return file.OldPath != nil && file.NewPath != nil
	case "modified", "changed":
		return file.OldPath != nil || file.NewPath != nil
	case "unchanged":
		return (file.OldPath != nil || file.NewPath != nil) &&
			(file.Before == nil || file.After == nil || *file.Before == *file.After)
	}
	return false
}

func experimentTouchesProof(file telemetry.ExperimentMergeFile) bool {
	return file.Status != "copied" && experimentProofPath(file.OldPath) || experimentProofPath(file.NewPath)
}

func experimentKindOf(evidence *string, files []telemetry.ExperimentMergeFile) (string, *experimentMergeGap) {
	gap := func(of experimentMergeGap) (string, *experimentMergeGap) { return experimentMergeUnknown, &of }
	if !slices.ContainsFunc(files, func(file telemetry.ExperimentMergeFile) bool { return !experimentFileFits(file) }) {
		adds, touches, counted := false, false, true
		for _, file := range files {
			oldSide := file.Status != "copied" && experimentProofPath(file.OldPath)
			newSide := experimentProofPath(file.NewPath)
			if !oldSide && !newSide {
				continue
			}
			touches = true
			switch {
			case !file.Complete || oldSide && file.Before == nil || newSide && file.After == nil:
				counted = false
			case newSide && !oldSide:
				adds = adds || *file.After == 0
			case oldSide && newSide:
				adds = adds || *file.After < *file.Before
			}
		}
		switch {
		case !counted:
			return gap(experimentGapCount)
		case evidence != nil && *evidence == experimentEvidenceNoProofPath && !touches:
			return experimentMergeOther, nil
		case evidence != nil && *evidence == experimentEvidenceNoProofPath:
			return gap(experimentGapFit)
		case evidence == nil || *evidence != experimentEvidenceComplete:
			return gap(experimentGapFiles)
		case !touches:
			return gap(experimentGapFit)
		case adds:
			return experimentMergeProof, nil
		}
		return experimentMergeProofChange, nil
	}
	return gap(experimentGapFit)
}

func experimentFilePath(file telemetry.ExperimentMergeFile) *string {
	if file.NewPath != nil {
		return file.NewPath
	}
	return file.OldPath
}

func experimentChangedPaths(files []telemetry.ExperimentMergeFile) []string {
	if len(files) == 0 {
		return nil
	}
	sorted := slices.SortedStableFunc(slices.Values(files), func(left, right telemetry.ExperimentMergeFile) int {
		return strings.Compare(deref(experimentFilePath(left)), deref(experimentFilePath(right)))
	})
	paths := []string{}
	for _, file := range sorted {
		if path := experimentFilePath(file); path != nil {
			paths = append(paths, *path)
		}
	}
	return paths
}

type experimentMergeOf struct {
	fact     telemetry.ExperimentMergeFact
	number   *int
	mergedAt *time.Time
	matched  bool
}

func experimentAttribute(rows []telemetry.ExperimentMergeFact) []experimentMergeOf {
	bySHA := map[experimentCommitKey][]telemetry.ExperimentMergeFact{}
	var order []experimentCommitKey
	for _, row := range rows {
		key := experimentCommitKey{repo: row.Repo, sha: deref(row.SHA)}
		if _, held := bySHA[key]; !held {
			order = append(order, key)
		}
		bySHA[key] = append(bySHA[key], row)
	}
	merges := make([]experimentMergeOf, 0, len(order))
	type pull struct {
		repo   string
		number int
	}
	pulls := map[pull]int{}
	for _, key := range order {
		group := bySHA[key]
		numbers, times := map[int]bool{}, map[time.Time]bool{}
		named := true
		for _, row := range group {
			if row.PR == nil || *row.PR == 0 {
				named = false
			} else {
				numbers[int(*row.PR)] = true
			}
			if row.MergedAt != nil {
				times[row.MergedAt.UTC()] = true
			}
		}
		merge := experimentMergeOf{fact: group[0]}
		if named && len(numbers) == 1 {
			merge.number = new(slices.Collect(maps.Keys(numbers))[0])
			pulls[pull{key.repo, *merge.number}]++
		}
		if len(times) == 1 {
			merge.mergedAt = new(slices.Collect(maps.Keys(times))[0])
		}
		merge.matched = merge.number != nil && merge.mergedAt != nil
		merges = append(merges, merge)
	}
	for index := range merges {
		if number := merges[index].number; number != nil && pulls[pull{merges[index].fact.Repo, *number}] > 1 {
			merges[index].matched = false
		}
	}
	return merges
}

type experimentCommitOf struct {
	fact        telemetry.ExperimentMergeFact
	direct      bool
	committedAt *time.Time
	files       []telemetry.ExperimentMergeFile
}

func experimentCommits(rows []telemetry.ExperimentMergeFact) []experimentCommitOf {
	bySHA := map[experimentCommitKey]*experimentCommitOf{}
	times := map[experimentCommitKey]map[time.Time]bool{}
	var order []experimentCommitKey
	for _, row := range rows {
		sha := experimentCommitKey{repo: row.Repo, sha: deref(row.SHA)}
		commit, held := bySHA[sha]
		if !held {
			commit = &experimentCommitOf{fact: row, direct: true, files: row.Files}
			bySHA[sha], times[sha] = commit, map[time.Time]bool{}
			order = append(order, sha)
		}
		commit.direct = commit.direct && deref(row.PRState) == experimentDirectPush
		if row.CommittedAt != nil {
			times[sha][row.CommittedAt.UTC()] = true
		}
	}
	commits := make([]experimentCommitOf, 0, len(order))
	for _, sha := range order {
		commit := bySHA[sha]
		if len(times[sha]) == 1 {
			commit.committedAt = new(slices.Collect(maps.Keys(times[sha]))[0])
		}
		commits = append(commits, *commit)
	}
	return commits
}

func experimentDeliveredGap(repositories []string, reason string) experimentDeliveredRead {
	return experimentDeliveredRead{
		Repositories: repositories, Reason: new(reason), Days: []experimentDeliveredDayRead{},
		Pulls: []experimentMergeRead{}, Commits: []experimentCommitRead{},
	}
}

// experimentCommitKey names one commit: a SHA is a repository's.
type experimentCommitKey struct{ repo, sha string }

// experimentSegmentKey names a segment of a launch: the measure, the registration's version and the
// repository it reads. Its coverage row and its merges and commits share it.
type experimentSegmentKey struct {
	measure, registration, repo string
	repositoryID                uint64
}

func experimentSegmentOf(fact telemetry.ExperimentMergeFact) experimentSegmentKey {
	var repositoryID uint64
	if fact.RepositoryID != nil {
		repositoryID = *fact.RepositoryID
	}
	return experimentSegmentKey{
		measure: deref(fact.Measure), registration: deref(fact.RegistrationVersion), repo: fact.Repo,
		repositoryID: repositoryID,
	}
}

// experimentSegmentsGap gives the repositories of the segments the facts cover, for display, their
// publications' versions, and the reason the merges of [from, to) are unknown, or "" when every
// segment is covered: each segment has one coverage row that is complete, starts at or before from
// and reaches to, every row names project and the experiment ID id and one launch, and every merge
// and commit belongs to a covered segment's publication.
func experimentSegmentsGap(project, id string, facts []telemetry.ExperimentMergeFact, from, to time.Time) ([]string, *string, string) {
	coverages := map[experimentSegmentKey]telemetry.ExperimentMergeFact{}
	launches, repositories, versions := map[string]bool{}, map[string]bool{}, map[string]bool{}
	foreign, twice := false, false
	for _, fact := range facts {
		foreign = foreign || fact.Project != project || fact.ExperimentID != id
		launches[deref(fact.RunKey)] = true
		if fact.Kind != "coverage" {
			continue
		}
		segment := experimentSegmentOf(fact)
		_, held := coverages[segment]
		twice = twice || held
		coverages[segment] = fact
		repositories[fact.Repo], versions[fact.Version] = true, true
	}
	named := nonNil(slices.Sorted(maps.Keys(repositories)))
	var version *string
	if len(versions) > 0 {
		version = new(strings.Join(slices.Sorted(maps.Keys(versions)), ", "))
	}
	switch {
	case foreign:
		return named, version, "the merge facts answered rows of another project or experiment than " + project + "'s " + id
	case len(coverages) == 0:
		return named, version, experimentCoverageNotVerified
	case len(launches) > 1 || launches[""]:
		return named, version, "the merge facts bind the experiment " + id + " to more than one launch, or to none, so no launch's merges are counted"
	case twice:
		return named, version, "the merge facts answered more than one coverage row of one segment"
	}
	for _, fact := range facts {
		coverage, held := coverages[experimentSegmentOf(fact)]
		if fact.Kind != "coverage" && (!held || coverage.Version != fact.Version || !coverage.RunAt.Equal(fact.RunAt)) {
			return named, version, "a merge or commit of the merge facts has no coverage row of its own"
		}
	}
	var reasons []string
	for _, segment := range slices.SortedFunc(maps.Keys(coverages), func(left, right experimentSegmentKey) int {
		return cmp.Or(strings.Compare(left.measure, right.measure), strings.Compare(left.registration, right.registration),
			strings.Compare(left.repo, right.repo), cmp.Compare(left.repositoryID, right.repositoryID))
	}) {
		coverage := coverages[segment]
		if deref(coverage.State) == experimentEvidenceComplete && coverage.CoveredFrom != nil && !coverage.CoveredFrom.After(from) &&
			coverage.CoveredUntil != nil && !coverage.CoveredUntil.Before(to) {
			continue
		}
		reason := cmp.Or(deref(coverage.Reason), experimentCoverageNotVerified)
		if !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	return named, version, strings.Join(reasons, "; ")
}

func experimentNumberCompare[T cmp.Ordered](left, right *T) int {
	switch {
	case left == nil && right == nil:
		return 0
	case left == nil:
		return -1
	case right == nil:
		return 1
	}
	return cmp.Compare(*left, *right)
}

func experimentDeliveredOf(project, id string, facts []telemetry.ExperimentMergeFact, from, to time.Time) (experimentDeliveredRead, *string, *string) {
	repositories, version, gap := experimentSegmentsGap(project, id, facts, from, to)
	if gap != "" {
		return experimentDeliveredGap(repositories, gap), version, new(gap)
	}
	var mergeRows, commitRows []telemetry.ExperimentMergeFact
	for _, fact := range facts {
		switch fact.Kind {
		case "merge":
			mergeRows = append(mergeRows, fact)
		case "commit":
			commitRows = append(commitRows, fact)
		}
	}
	merges := experimentAttribute(mergeRows)
	if undated := len(slices.DeleteFunc(slices.Clone(merges), func(merge experimentMergeOf) bool { return merge.mergedAt != nil })); undated > 0 {
		verb := "has"
		if undated > 1 {
			verb = "have"
		}
		gap := fmt.Sprintf("%s %s no merge time, or two different merge times, so the merges of no period can be counted",
			experimentMerges(undated), verb)
		return experimentDeliveredGap(repositories, gap), version, new(gap)
	}
	gaps := map[experimentMergeGap]int{}
	delivered := experimentDeliveredRead{
		Repositories: repositories, Days: []experimentDeliveredDayRead{}, Pulls: []experimentMergeRead{},
		Commits: []experimentCommitRead{},
	}
	for _, merge := range merges {
		if merge.mergedAt.Before(from) || !merge.mergedAt.Before(to) {
			continue
		}
		kind, gap := experimentMergeUnknown, new(experimentGapAttribution)
		if merge.matched {
			kind, gap = experimentKindOf(merge.fact.Evidence, merge.fact.Files)
		}
		if gap != nil {
			gaps[*gap]++
		}
		delivered.Pulls = append(delivered.Pulls, experimentMergeRead{
			Repo: merge.fact.Repo, Number: merge.number, SHA: deref(merge.fact.SHA), MergedAt: *merge.mergedAt, Kind: kind,
			ChangedPaths: experimentChangedPaths(merge.fact.Files),
		})
	}
	slices.SortStableFunc(delivered.Pulls, func(left, right experimentMergeRead) int {
		return cmp.Or(left.MergedAt.Compare(right.MergedAt), experimentNumberCompare(left.Number, right.Number), strings.Compare(left.SHA, right.SHA))
	})
	unresolvedDays := map[time.Time]bool{}
	unresolvedUndated := false
	for _, commit := range experimentCommits(commitRows) {
		if commit.committedAt != nil && (commit.committedAt.Before(from) || !commit.committedAt.Before(to)) {
			continue
		}
		touches := slices.ContainsFunc(commit.files, experimentTouchesProof)
		switch {
		case commit.direct && touches && commit.committedAt != nil:
			kind, _ := experimentKindOf(commit.fact.Evidence, commit.files)
			delivered.Commits = append(delivered.Commits, experimentCommitRead{
				Repo: commit.fact.Repo, SHA: deref(commit.fact.SHA), CommittedAt: *commit.committedAt, Kind: kind,
				ChangedPaths: experimentChangedPaths(commit.files),
			})
		case !commit.direct && (touches || deref(commit.fact.Evidence) != experimentEvidenceNoProofPath):
			gaps[experimentGapUnresolved]++
			if commit.committedAt == nil {
				unresolvedUndated = true
			} else {
				unresolvedDays[commit.committedAt.Truncate(24*time.Hour)] = true
			}
		}
	}
	slices.SortStableFunc(delivered.Commits, func(left, right experimentCommitRead) int {
		return cmp.Or(left.CommittedAt.Compare(right.CommittedAt), strings.Compare(left.SHA, right.SHA))
	})
	unresolved := gaps[experimentGapUnresolved] > 0
	counts := experimentKindCounts(delivered.Pulls, unresolved)
	delivered.Merges, delivered.Unknown = new(len(delivered.Pulls)), new(counts.unknown)
	delivered.Proofs, delivered.ProofChanges = counts.of(experimentMergeProof), counts.of(experimentMergeProofChange)
	var reasons []string
	for _, gap := range slices.Sorted(maps.Keys(gaps)) {
		reasons = append(reasons, experimentGapWords[gap](gaps[gap]))
	}
	if len(reasons) > 0 {
		delivered.Reason = new(strings.Join(reasons, "; "))
	}
	byDay := map[time.Time][]experimentMergeRead{}
	for _, merge := range delivered.Pulls {
		day := merge.MergedAt.Truncate(24 * time.Hour)
		byDay[day] = append(byDay[day], merge)
	}
	for _, day := range slices.SortedFunc(maps.Keys(byDay), func(left, right time.Time) int { return left.Compare(right) }) {
		counts := experimentKindCounts(byDay[day], unresolvedUndated || unresolvedDays[day])
		delivered.Days = append(delivered.Days, experimentDeliveredDayRead{
			Day: day, Merges: len(byDay[day]), Proofs: counts.of(experimentMergeProof),
			ProofChanges: counts.of(experimentMergeProofChange),
		})
	}
	return delivered, version, nil
}

type experimentKinds struct {
	byKind     map[string]int
	unknown    int
	unresolved bool
}

func experimentKindCounts(merges []experimentMergeRead, unresolved bool) experimentKinds {
	kinds := experimentKinds{byKind: map[string]int{}, unresolved: unresolved}
	for _, merge := range merges {
		kinds.byKind[merge.Kind]++
	}
	kinds.unknown = kinds.byKind[experimentMergeUnknown]
	return kinds
}

func (kinds experimentKinds) of(kind string) *int {
	if kinds.unknown > 0 || kinds.unresolved {
		return nil
	}
	return new(kinds.byKind[kind])
}

func experimentMergeReadReason(err error) string {
	for _, code := range []int{46, 60} {
		if telemetry.IsCode(err, code) {
			return fmt.Sprintf("the store does not hold the scoped merge facts read %s (ClickHouse code %d)",
				telemetry.ExperimentMergeFactsRead, code)
		}
	}
	if telemetry.IsCode(err, 497) {
		return "the store refuses Dispatch's reader the scoped merge facts read " + telemetry.ExperimentMergeFactsRead + " (ClickHouse code 497)"
	}
	return "the store's scoped merge facts read failed: " + err.Error()
}

// experimentMergesRead asks the scoped merge facts read for the whole hours that cover [from, to),
// the only periods it takes, in one request, and keeps each merge and commit by its exact time in
// the window. The read takes at most experimentPieceMax a request, so a window whose covering hours
// are longer reads as the store's refusal.
func (s *server) experimentMergesRead(ctx context.Context, project, id string, from, to time.Time) (experimentDeliveredRead, experimentSourceRead) {
	if s.telemetry == nil {
		note := telemetryStatusOf(nil, nil).Note
		return experimentDeliveredGap([]string{}, *note), experimentSourceRead{Reason: note}
	}
	observed := s.clock().Now().UTC()
	since, until := experimentCoveringHours(from, to)
	facts, err := s.telemetry.ExperimentMergeFacts(ctx, project, id, since, until)
	if err != nil {
		reason := experimentMergeReadReason(err)
		return experimentDeliveredGap([]string{}, reason), experimentSourceRead{ObservedAt: &observed, Reason: new(reason)}
	}
	delivered, version, gap := experimentDeliveredOf(project, id, facts, from, to)
	return delivered, experimentSourceRead{ObservedAt: &observed, Version: version, Reason: gap}
}
