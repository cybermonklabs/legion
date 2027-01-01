package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	experimentMergeProof       = "proof"
	experimentMergeProofChange = "proof_change"
	experimentMergeOther       = "other"
	experimentMergeUnknown     = "unknown"
)

const (
	experimentDeclarationsComplete   = "declarations_complete"
	experimentDeclarationsIncomplete = "declarations_incomplete"
	experimentNoLeanOrRocqFile       = "no_lean_or_rocq_file"
	experimentDirectPush             = "direct"
	experimentCoverageComplete       = "complete"
)

const experimentCoverageNotVerified = "Merge coverage for this repository and period is not verified."

// experimentProofKinds are the declaration kinds that hold a proof: Lean's theorem and lemma, and
// Rocq's Theorem, Lemma, Fact, Remark, Corollary, Proposition and Property.
var experimentProofKinds = []string{"theorem", "lemma", "Theorem", "Lemma", "Fact", "Remark", "Corollary", "Proposition", "Property"}

// experimentSourceExtensions end the paths of Lean and Rocq files, the sides of a file that have a
// count: a rename across file types has a count only for its Lean or Rocq side.
var experimentSourceExtensions = []string{".lean", ".v"}

type experimentMergeGap int

const (
	experimentGapAttribution experimentMergeGap = iota
	experimentGapComparisonUnavailable
	experimentGapCount
	experimentGapDeclarations
	experimentGapEvidence
	experimentGapName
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
		return "the facts give " + experimentMerges(n) + " no single pull request and merge time"
	},
	experimentGapComparisonUnavailable: func(n int) string {
		return "the collector could not compare the files of " + experimentMerges(n) + " (comparison_unavailable)"
	},
	experimentGapCount:        func(n int) string { return "a Lean or Rocq file in " + experimentMerges(n) + " has no certain count" },
	experimentGapDeclarations: func(n int) string { return "the facts give " + experimentMerges(n) + " no declaration evidence" },
	experimentGapEvidence:     func(n int) string { return "the facts give " + experimentMerges(n) + " unrecognized proof evidence" },
	experimentGapName:         func(n int) string { return "a proof declaration in " + experimentMerges(n) + " has no readable name" },
	experimentGapFiles: func(n int) string {
		return "the facts do not say the file list of " + experimentMerges(n) + " is complete"
	},
	experimentGapFit: func(n int) string {
		return "the file status, paths, or declaration counts of " + experimentMerges(n) + " do not agree"
	},
	experimentGapUnresolved: func(n int) string {
		if n == 1 {
			return "1 commit may touch a proof declaration and has no resolved pull request"
		}
		return fmt.Sprintf("%d commits may touch a proof declaration and have no resolved pull request", n)
	},
}

func experimentFileFits(file telemetry.ExperimentMergeFile) bool {
	samePath := file.OldPath != nil && file.NewPath != nil && *file.OldPath == *file.NewPath
	switch file.Status {
	case "added":
		return file.OldPath == nil && file.Before == nil && file.NewPath != nil
	case "removed", "deleted":
		return file.NewPath == nil && file.After == nil && file.OldPath != nil
	case "renamed", "copied":
		return file.OldPath != nil && file.NewPath != nil
	case "modified", "changed":
		return samePath
	case "unchanged":
		return samePath && (file.Before == nil || file.After == nil || *file.Before == *file.After)
	}
	return false
}

func experimentSourcePath(name *string) bool {
	return name != nil && slices.ContainsFunc(experimentSourceExtensions, func(extension string) bool { return strings.HasSuffix(*name, extension) })
}

// experimentLastNamePart is the part of a declaration's full name after its last dot outside «».
func experimentLastNamePart(name string) string {
	escaped, start := false, 0
	for at, character := range name {
		switch {
		case character == '«':
			escaped = true
		case character == '»':
			escaped = false
		case character == '.' && !escaped:
			start = at + 1
		}
	}
	return name[start:]
}

func experimentProofDeclaration(declaration telemetry.ExperimentMergeDeclaration) bool {
	return slices.Contains(experimentProofKinds, declaration.Kind)
}

// experimentKindOf gives a merge or a commit its kind by the delivered-proof rule, version 5, on the
// proof declarations of its changed Lean and Rocq files, or unknown beside the gap that leaves it
// so. A proof declaration paired by full name across the files whose count falls adds a proof.
// Then the deleted and added names that share their last part form a move group, which adds a
// proof when its total count falls or it adds more names with no placeholders than it deletes.
// A merge that adds no proof changes a proof when some changed file holds a proof declaration on
// either side, and is other when none does. Evidence of declarations_incomplete with no file is a
// comparison the collector could not make.
func experimentKindOf(evidence *string, files []telemetry.ExperimentMergeFile) (string, *experimentMergeGap) {
	gap := func(of experimentMergeGap) (string, *experimentMergeGap) { return experimentMergeUnknown, &of }
	format := core.Deref(evidence)
	if evidence == nil || !slices.Contains([]string{experimentDeclarationsComplete, experimentDeclarationsIncomplete, experimentNoLeanOrRocqFile}, format) {
		return gap(experimentGapEvidence)
	}
	for _, file := range files {
		readsBefore, readsAfter := experimentSourcePath(file.OldPath), experimentSourcePath(file.NewPath)
		if !experimentFileFits(file) || !readsBefore && !readsAfter {
			return gap(experimentGapFit)
		}
		remaining := map[string]*uint32{}
		if readsBefore && file.Before != nil {
			remaining["before"] = new(*file.Before)
		}
		if readsAfter && file.After != nil {
			remaining["after"] = new(*file.After)
		}
		for _, declaration := range file.Declarations {
			available := remaining[declaration.Side]
			if available == nil || declaration.Count > *available {
				return gap(experimentGapFit)
			}
			*available -= declaration.Count
		}
		if !file.Complete || readsBefore && file.Before == nil || readsAfter && file.After == nil {
			return gap(experimentGapCount)
		}
	}
	if slices.ContainsFunc(files, func(file telemetry.ExperimentMergeFile) bool { return !file.HasDeclarations }) {
		return gap(experimentGapDeclarations)
	}
	switch {
	case format == experimentNoLeanOrRocqFile && len(files) == 0:
		return experimentMergeOther, nil
	case format == experimentNoLeanOrRocqFile:
		return gap(experimentGapFit)
	case format == experimentDeclarationsIncomplete && len(files) == 0:
		return gap(experimentGapComparisonUnavailable)
	case format == experimentDeclarationsIncomplete:
		return gap(experimentGapFiles)
	case len(files) == 0:
		return gap(experimentGapFit)
	}
	type sides struct{ before, after *uint64 }
	add := func(total *uint64, count uint64) *uint64 {
		if total == nil {
			return new(count)
		}
		return new(*total + count)
	}
	counts := map[string]*sides{}
	for _, file := range files {
		for _, declaration := range file.Declarations {
			if !experimentProofDeclaration(declaration) {
				continue
			}
			if declaration.Name == nil || *declaration.Name == "" {
				return gap(experimentGapName)
			}
			total := counts[*declaration.Name]
			if total == nil {
				total = &sides{}
				counts[*declaration.Name] = total
			}
			if declaration.Side == "before" {
				total.before = add(total.before, uint64(declaration.Count))
			} else {
				total.after = add(total.after, uint64(declaration.Count))
			}
		}
	}
	type moveGroup struct {
		before, after                     *uint64
		deletedNames, addedNoPlaceholders int
	}
	groups := map[string]*moveGroup{}
	for name, total := range counts {
		if total.before != nil && total.after != nil {
			if *total.after < *total.before {
				return experimentMergeProof, nil
			}
			continue
		}
		last := experimentLastNamePart(name)
		group := groups[last]
		if group == nil {
			group = &moveGroup{}
			groups[last] = group
		}
		if total.before != nil {
			group.before = add(group.before, *total.before)
			group.deletedNames++
		}
		if total.after != nil {
			group.after = add(group.after, *total.after)
			if *total.after == 0 {
				group.addedNoPlaceholders++
			}
		}
	}
	for _, group := range groups {
		if group.after != nil && (group.before != nil && *group.after < *group.before || group.addedNoPlaceholders > group.deletedNames) {
			return experimentMergeProof, nil
		}
	}
	if len(counts) > 0 {
		return experimentMergeProofChange, nil
	}
	return experimentMergeOther, nil
}

func experimentFilePath(file telemetry.ExperimentMergeFile) *string {
	if file.NewPath != nil {
		return file.NewPath
	}
	return file.OldPath
}

// experimentNoFileReason is the reason of a changed path whose file the proof rule did not read and
// whose facts give no reason.
const experimentNoFileReason = "the merge facts give no reason for this file"

func experimentChangedPaths(rows []telemetry.ExperimentMergeFact) []experimentChangedPathRead {
	type pathEvidence struct {
		listed, complete bool
		reason           string
	}
	byPath := map[string]pathEvidence{}
	for _, row := range rows {
		for _, file := range row.Files {
			path := experimentFilePath(file)
			if path == nil {
				continue
			}
			evidence := byPath[*path]
			if file.Complete {
				evidence.complete = true
				evidence.listed = evidence.listed || slices.ContainsFunc(file.Declarations, experimentProofDeclaration)
			} else {
				evidence.listed = true
				if file.Reason != "" && (evidence.reason == "" || file.Reason < evidence.reason) {
					evidence.reason = file.Reason
				}
			}
			byPath[*path] = evidence
		}
	}
	var paths []experimentChangedPathRead
	for _, path := range slices.Sorted(maps.Keys(byPath)) {
		evidence := byPath[path]
		if !evidence.listed {
			continue
		}
		changed := experimentChangedPathRead{Path: path}
		if !evidence.complete {
			changed.Reason = new(cmp.Or(evidence.reason, experimentNoFileReason))
		}
		paths = append(paths, changed)
	}
	return paths
}

func experimentBoolCompare(left, right bool) int {
	switch {
	case left == right:
		return 0
	case left:
		return 1
	default:
		return -1
	}
}

func experimentFileEvidenceCompare(left, right telemetry.ExperimentMergeFile) int {
	if order := cmp.Or(
		experimentNumberCompare(left.OldPath, right.OldPath),
		experimentNumberCompare(left.NewPath, right.NewPath),
		strings.Compare(left.Status, right.Status),
		experimentNumberCompare(left.Before, right.Before),
		experimentNumberCompare(left.After, right.After),
		experimentBoolCompare(left.Complete, right.Complete),
		experimentBoolCompare(left.HasDeclarations, right.HasDeclarations),
		experimentBoolCompare(left.Declarations != nil, right.Declarations != nil),
	); order != 0 {
		return order
	}
	return slices.CompareFunc(left.Declarations, right.Declarations, func(left, right telemetry.ExperimentMergeDeclaration) int {
		return cmp.Or(
			strings.Compare(left.Side, right.Side),
			strings.Compare(left.Kind, right.Kind),
			experimentNumberCompare(left.Name, right.Name),
			cmp.Compare(left.Count, right.Count),
		)
	})
}

func experimentEvidenceAgrees(rows []telemetry.ExperimentMergeFact) bool {
	if len(rows) == 1 {
		return true
	}
	first := rows[0]
	files := slices.SortedFunc(slices.Values(first.Files), experimentFileEvidenceCompare)
	for _, row := range rows[1:] {
		if experimentNumberCompare(row.Evidence, first.Evidence) != 0 || len(row.Files) != len(files) {
			return false
		}
		each := slices.SortedFunc(slices.Values(row.Files), experimentFileEvidenceCompare)
		if slices.CompareFunc(each, files, experimentFileEvidenceCompare) != 0 {
			return false
		}
	}
	return true
}

func experimentAgreeingEvidence(rows []telemetry.ExperimentMergeFact) ([]telemetry.ExperimentMergeFact, bool) {
	if len(rows) == 1 {
		return rows, false
	}
	type evidenceSegment struct {
		repositoryID       uint64
		repo, registration string
		hasRegistration    bool
	}
	segments := map[evidenceSegment][]telemetry.ExperimentMergeFact{}
	for _, row := range rows {
		key := evidenceSegment{
			repositoryID: *row.RepositoryID, repo: row.Repo,
			registration: core.Deref(row.RegistrationVersion), hasRegistration: row.RegistrationVersion != nil,
		}
		segments[key] = append(segments[key], row)
	}
	var agreeing []telemetry.ExperimentMergeFact
	conflict := false
	for _, segment := range segments {
		if !experimentEvidenceAgrees(segment) {
			conflict = true
			continue
		}
		agreeing = append(agreeing, segment...)
	}
	return agreeing, conflict
}

func experimentAgreedKind(rows []telemetry.ExperimentMergeFact) (string, *experimentMergeGap) {
	first := rows[0]
	kind, gap := experimentKindOf(first.Evidence, first.Files)
	disagrees := false
	for _, row := range rows[1:] {
		eachKind, eachGap := experimentKindOf(row.Evidence, row.Files)
		if eachKind != kind {
			disagrees = true
		} else if experimentNumberCompare(eachGap, gap) < 0 {
			gap = eachGap
		}
	}
	if disagrees {
		return experimentMergeUnknown, new(experimentGapFit)
	}
	return kind, gap
}

type experimentCommitKey struct {
	repositoryID uint64
	sha          string
}

type experimentRevision struct {
	key  experimentCommitKey
	repo string
	rows []telemetry.ExperimentMergeFact
}

func experimentRevisions(rows []telemetry.ExperimentMergeFact) []experimentRevision {
	bySHA := map[experimentCommitKey][]telemetry.ExperimentMergeFact{}
	for _, row := range rows {
		key := experimentCommitKey{repositoryID: *row.RepositoryID, sha: core.Deref(row.SHA)}
		bySHA[key] = append(bySHA[key], row)
	}
	revisions := make([]experimentRevision, 0, len(bySHA))
	for _, key := range slices.SortedFunc(maps.Keys(bySHA), func(left, right experimentCommitKey) int {
		return cmp.Or(cmp.Compare(left.repositoryID, right.repositoryID), strings.Compare(left.sha, right.sha))
	}) {
		group := bySHA[key]
		repo := group[0].Repo
		for _, row := range group[1:] {
			repo = min(repo, row.Repo)
		}
		revisions = append(revisions, experimentRevision{key: key, repo: repo, rows: group})
	}
	return revisions
}

type experimentMergeOf struct {
	experimentRevision
	number   *int
	mergedAt *time.Time
	matched  bool
}

func experimentAttribute(rows []telemetry.ExperimentMergeFact, from, to time.Time) ([]experimentMergeOf, []string) {
	revisions := experimentRevisions(rows)
	merges := make([]experimentMergeOf, 0, len(revisions))
	type pull struct {
		repositoryID uint64
		number       uint64
	}
	type attribution struct {
		repo      string
		revisions int
		inWindow  bool
	}
	pulls := map[pull]attribution{}
	for _, revision := range revisions {
		numbers, times := map[uint64]bool{}, map[time.Time]bool{}
		named := true
		for _, row := range revision.rows {
			if row.PR == nil || *row.PR == 0 {
				named = false
			} else {
				numbers[*row.PR] = true
			}
			if row.MergedAt != nil {
				times[row.MergedAt.UTC()] = true
			}
		}
		merge := experimentMergeOf{experimentRevision: revision}
		if named && len(numbers) == 1 {
			merge.number = new(int(slices.Collect(maps.Keys(numbers))[0]))
		}
		if len(times) == 1 {
			merge.mergedAt = new(slices.Collect(maps.Keys(times))[0])
		}
		merge.matched = merge.number != nil && merge.mergedAt != nil
		merges = append(merges, merge)
		inWindow := merge.mergedAt != nil && !merge.mergedAt.Before(from) && merge.mergedAt.Before(to)
		for number := range numbers {
			key := pull{revision.key.repositoryID, number}
			seen := pulls[key]
			if seen.revisions == 0 || revision.repo < seen.repo {
				seen.repo = revision.repo
			}
			seen.revisions++
			seen.inWindow = seen.inWindow || inWindow
			pulls[key] = seen
		}
	}
	var ambiguous []string
	for key, seen := range pulls {
		if seen.revisions > 1 && seen.inWindow {
			ambiguous = append(ambiguous, fmt.Sprintf("%s#%d", seen.repo, key.number))
		}
	}
	slices.Sort(ambiguous)
	return merges, ambiguous
}

type experimentCommitOf struct {
	experimentRevision
	direct      bool
	committedAt *time.Time
}

func experimentCommits(rows []telemetry.ExperimentMergeFact) []experimentCommitOf {
	revisions := experimentRevisions(rows)
	commits := make([]experimentCommitOf, 0, len(revisions))
	for _, revision := range revisions {
		commit := experimentCommitOf{experimentRevision: revision, direct: true}
		times := map[time.Time]bool{}
		for _, row := range revision.rows {
			commit.direct = commit.direct && core.Deref(row.PRState) == experimentDirectPush
			if row.CommittedAt != nil {
				times[row.CommittedAt.UTC()] = true
			}
		}
		if len(times) == 1 {
			commit.committedAt = new(slices.Collect(maps.Keys(times))[0])
		}
		commits = append(commits, commit)
	}
	return commits
}

func experimentDeliveredGap(repositories []string, reason string) experimentDeliveredRead {
	return experimentDeliveredRead{
		Repositories: repositories, Reason: new(reason), Days: []experimentDeliveredDayRead{},
		Pulls: []experimentMergeRead{}, Commits: []experimentCommitRead{},
	}
}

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
		measure: core.Deref(fact.Measure), registration: core.Deref(fact.RegistrationVersion), repo: fact.Repo,
		repositoryID: repositoryID,
	}
}

// experimentMergesPublication is the one publication that every row of an answer of the merge
// facts names: its opaque version and its run_at.
type experimentMergesPublication struct {
	version string
	runAt   time.Time
}

// experimentMergeAnswer is one piece of the merge facts read: the whole hours [since, until) it
// asked for, and the rows the store answered.
type experimentMergeAnswer struct {
	since, until time.Time
	facts        []telemetry.ExperimentMergeFact
}

// experimentInstant is at as a reason names it, in RFC 3339 UTC.
func experimentInstant(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

// experimentDisagreement gives why the rows of the merge facts' one answer do not agree with each
// other, or "" when they agree: a row names another project or experiment ID than project's id,
// or no positive repository ID, the rows name more than one run key, publication or publication
// time, a run key or publication is empty, or a segment has two coverage rows.
func experimentDisagreement(project, id string, facts []telemetry.ExperimentMergeFact) string {
	if len(facts) == 0 {
		return ""
	}
	first := facts[0]
	segments := map[experimentSegmentKey]bool{}
	var foreign, unnamed, emptyKey, keys, emptyVersion, publications, twice bool
	for _, fact := range facts {
		foreign = foreign || fact.Project != project || fact.ExperimentID != id
		unnamed = unnamed || fact.RepositoryID == nil || *fact.RepositoryID == 0
		emptyKey = emptyKey || fact.RunKey != nil && *fact.RunKey == ""
		keys = keys || (fact.RunKey == nil) != (first.RunKey == nil) || core.Deref(fact.RunKey) != core.Deref(first.RunKey)
		emptyVersion = emptyVersion || fact.Version == ""
		publications = publications || fact.Version != first.Version || !fact.RunAt.Equal(first.RunAt)
		if fact.Kind == "coverage" {
			twice = twice || segments[experimentSegmentOf(fact)]
			segments[experimentSegmentOf(fact)] = true
		}
	}
	switch {
	case foreign:
		return "it holds rows of another project or experiment than " + project + "'s " + id
	case unnamed:
		return "a row names no positive repository ID"
	case emptyKey:
		return "a row names an empty run key"
	case keys:
		return "its rows name more than one run key"
	case emptyVersion:
		return "a row names an empty publication"
	case publications:
		return "its rows name more than one publication or publication time"
	case twice:
		return "it gives one segment more than one coverage row"
	}
	return ""
}

// experimentSegmentsGap gives the repositories of the segments the answers cover, for display, the
// distinct publications the answers name, and the reason the merges of [from, to) are unknown, or ""
// when every segment is covered. The answers, in order, must hold [from, to) with no gap between
// them. An answer whose rows do not agree with each other (experimentDisagreement) adds no merge, no
// repository and no publication; answers that name more than one run key or publication add no
// repository. In each other answer every segment must have its coverage row, complete over the part
// of [from, to) the answer holds, the rows must name a launch, and every merge and commit must
// belong to a segment with a coverage row.
func experimentSegmentsGap(project, id string, answers []experimentMergeAnswer, from, to time.Time) ([]string, []experimentMergesPublication, string) {
	var reasons []string
	because := func(reason string) {
		if !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	through := from
	for _, answer := range answers {
		if answer.since.After(through) || !through.Before(to) {
			break
		}
		if answer.until.After(through) {
			through = answer.until
		}
	}
	if through.Before(to) {
		resumed := to
		for _, answer := range answers {
			if answer.since.After(through) && answer.since.Before(resumed) {
				resumed = answer.since
			}
		}
		because("the merge facts of " + id + " were not read for " + experimentInstant(through) + " to " + experimentInstant(resumed) +
			", inside the window")
	}
	type identity struct {
		runKey      *string
		publication experimentMergesPublication
	}
	var publications []experimentMergesPublication
	var identities []identity
	var agreeing []experimentMergeAnswer
	for _, answer := range answers {
		if cause := experimentDisagreement(project, id, answer.facts); cause != "" {
			because("the merge facts' answer for " + id + " over " + experimentInstant(answer.since) + " to " + experimentInstant(answer.until) +
				" does not agree with itself, so it adds no merge and no coverage: " + cause)
			continue
		}
		agreeing = append(agreeing, answer)
		if len(answer.facts) == 0 {
			continue
		}
		first := answer.facts[0]
		named := identity{runKey: first.RunKey, publication: experimentMergesPublication{version: first.Version, runAt: first.RunAt}}
		if !slices.ContainsFunc(identities, func(held identity) bool {
			return core.Deref(held.runKey) == core.Deref(named.runKey) && (held.runKey == nil) == (named.runKey == nil) &&
				held.publication.version == named.publication.version && held.publication.runAt.Equal(named.publication.runAt)
		}) {
			identities = append(identities, named)
		}
		if !slices.ContainsFunc(publications, func(held experimentMergesPublication) bool {
			return held.version == named.publication.version && held.runAt.Equal(named.publication.runAt)
		}) {
			publications = append(publications, named.publication)
		}
	}
	if len(identities) > 1 {
		var conflicting []string
		for _, each := range identities {
			runKey := "no run key"
			if each.runKey != nil {
				runKey = "run key " + *each.runKey
			}
			conflicting = append(conflicting, each.publication.version+" ("+runKey+", published "+experimentInstant(each.publication.runAt)+")")
		}
		because("the answers of the merge facts of " + id + " over the window name conflicting publications or run keys: " +
			strings.Join(conflicting, ", "))
		return []string{}, publications, strings.Join(reasons, "; ")
	}
	repositories := map[string]bool{}
	for _, answer := range agreeing {
		coverages := map[experimentSegmentKey]telemetry.ExperimentMergeFact{}
		for _, fact := range answer.facts {
			if fact.Kind == "coverage" {
				coverages[experimentSegmentOf(fact)] = fact
				repositories[fact.Repo] = true
			}
		}
		if len(coverages) == 0 {
			because(experimentCoverageNotVerified)
			continue
		}
		if answer.facts[0].RunKey == nil {
			because("the merge facts bind the experiment " + id + " to no launch, so no launch's merges are counted")
			continue
		}
		if slices.ContainsFunc(answer.facts, func(fact telemetry.ExperimentMergeFact) bool {
			_, held := coverages[experimentSegmentOf(fact)]
			return fact.Kind != "coverage" && !held
		}) {
			because("a merge or commit of the merge facts has no coverage row of its own")
			continue
		}
		since, until := from, to
		if answer.since.After(since) {
			since = answer.since
		}
		if answer.until.Before(until) {
			until = answer.until
		}
		for _, segment := range slices.SortedFunc(maps.Keys(coverages), func(left, right experimentSegmentKey) int {
			return cmp.Or(strings.Compare(left.measure, right.measure), strings.Compare(left.registration, right.registration),
				strings.Compare(left.repo, right.repo), cmp.Compare(left.repositoryID, right.repositoryID))
		}) {
			coverage := coverages[segment]
			if core.Deref(coverage.State) != experimentCoverageComplete || coverage.CoveredFrom == nil || coverage.CoveredFrom.After(since) ||
				coverage.CoveredUntil == nil || coverage.CoveredUntil.Before(until) {
				because(cmp.Or(core.Deref(coverage.Reason), experimentCoverageNotVerified))
			}
		}
	}
	if len(agreeing) < len(answers) {
		return []string{}, publications, strings.Join(reasons, "; ")
	}
	return checkkit.NonNilStrings(slices.Sorted(maps.Keys(repositories))), publications, strings.Join(reasons, "; ")
}

// experimentMergesSourceOf is the merges' source over the distinct publications the answers name,
// with no read time: no version for none; otherwise the newest one's version and the oldest one's
// run_at, beside a reason with both times when there are two or more.
func experimentMergesSourceOf(publications []experimentMergesPublication) experimentSourceRead {
	if len(publications) == 0 {
		return experimentSourceRead{}
	}
	sorted := slices.SortedFunc(slices.Values(publications), func(left, right experimentMergesPublication) int {
		return cmp.Or(left.runAt.Compare(right.runAt), strings.Compare(left.version, right.version))
	})
	oldest, newest := sorted[0], sorted[len(sorted)-1]
	source := experimentSourceRead{Version: new(newest.version), PublishedAt: experimentPublishedAt(oldest.runAt)}
	if len(sorted) > 1 {
		source.Reason = new(fmt.Sprintf("the answers over the window name %d publications of the merge facts, published from %s to %s: "+
			"the time shown is the oldest one's, and the version is the newest one", len(sorted), experimentInstant(oldest.runAt),
			experimentInstant(newest.runAt)))
	}
	return source
}

// experimentMergesSourceWith is source beside the reason gap, which comes first.
func experimentMergesSourceWith(source experimentSourceRead, gap string) experimentSourceRead {
	if source.Reason != nil {
		gap += "; " + *source.Reason
	}
	source.Reason = new(gap)
	return source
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

// experimentMergesOf gives the merges of [from, to) from the merge facts' answers, one for each
// piece of the whole hours that cover the window, keeping each merge by its exact merge time and
// each commit by its commit time, and the facts as their source, with no read time: the newest
// version and the oldest run_at of the publications the answers name (none for no row, or for rows
// that do not agree with each other), and the reason the merges are unknown, or none when they are
// known.
func experimentMergesOf(project, id string, answers []experimentMergeAnswer, from, to time.Time) (experimentDeliveredRead, experimentSourceRead) {
	repositories, publications, gap := experimentSegmentsGap(project, id, answers, from, to)
	source := experimentMergesSourceOf(publications)
	if gap != "" {
		return experimentDeliveredGap(repositories, gap), experimentMergesSourceWith(source, gap)
	}
	var mergeRows, commitRows []telemetry.ExperimentMergeFact
	for _, answer := range answers {
		for _, fact := range answer.facts {
			switch fact.Kind {
			case "merge":
				mergeRows = append(mergeRows, fact)
			case "commit":
				commitRows = append(commitRows, fact)
			}
		}
	}
	merges, ambiguous := experimentAttribute(mergeRows, from, to)
	if undated := len(slices.DeleteFunc(slices.Clone(merges), func(merge experimentMergeOf) bool { return merge.mergedAt != nil })); undated > 0 {
		verb := "has"
		if undated > 1 {
			verb = "have"
		}
		gap := fmt.Sprintf("%s %s no merge time, or two different merge times, so the merges of no period can be counted",
			experimentMerges(undated), verb)
		return experimentDeliveredGap(repositories, gap), experimentMergesSourceWith(source, gap)
	}
	if len(ambiguous) > 0 {
		subject, pronoun := "pull requests have", "they"
		if len(ambiguous) == 1 {
			subject, pronoun = "pull request has", "it"
		}
		reason := fmt.Sprintf("%d %s more than one merge commit in the merge facts (%s), so when %s merged is not known and the merges of the window cannot be counted",
			len(ambiguous), subject, strings.Join(ambiguous, ", "), pronoun)
		return experimentDeliveredGap(repositories, reason), experimentMergesSourceWith(source, reason)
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
		agreeing, conflict := experimentAgreeingEvidence(merge.rows)
		kind := experimentMergeUnknown
		var gap *experimentMergeGap
		switch {
		case !merge.matched:
			gap = new(experimentGapAttribution)
		case conflict:
			gap = new(experimentGapFit)
		default:
			kind, gap = experimentAgreedKind(merge.rows)
		}
		if gap != nil {
			gaps[*gap]++
		}
		delivered.Pulls = append(delivered.Pulls, experimentMergeRead{
			Repo: merge.repo, Number: merge.number, SHA: merge.key.sha, MergedAt: *merge.mergedAt, Kind: kind,
			ChangedPaths: experimentChangedPaths(agreeing),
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
		agreeing, conflict := experimentAgreeingEvidence(commit.rows)
		kind := experimentMergeUnknown
		if !conflict {
			kind, _ = experimentAgreedKind(agreeing)
		}
		switch {
		case commit.direct && kind != experimentMergeOther && commit.committedAt != nil:
			delivered.Commits = append(delivered.Commits, experimentCommitRead{
				Repo: commit.repo, SHA: commit.key.sha, CommittedAt: *commit.committedAt, Kind: kind,
				ChangedPaths: experimentChangedPaths(agreeing),
			})
		case !commit.direct && kind != experimentMergeOther:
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
	return delivered, source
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

func (s *server) experimentMergesRead(ctx context.Context, project, id string, from, to time.Time,
	authorize func() error,
) (experimentDeliveredRead, experimentSourceRead, error) {
	if s.Telemetry == nil {
		note := core.TelemetryStatusOf(nil, nil).Note
		return experimentDeliveredGap([]string{}, *note), experimentSourceRead{Reason: note}, nil
	}
	observed := s.Clock().Now().UTC()
	var answers []experimentMergeAnswer
	for _, piece := range experimentCoveringPieces(from, to) {
		if err := authorize(); err != nil {
			return experimentDeliveredRead{}, experimentSourceRead{}, err
		}
		facts, err := s.Telemetry.ExperimentMergeFacts(ctx, project, id, piece.since, piece.until)
		if err != nil {
			reason := experimentMergeReadReason(err)
			return experimentDeliveredGap([]string{}, reason), experimentSourceRead{ObservedAt: &observed, Reason: new(reason)}, nil
		}
		answers = append(answers, experimentMergeAnswer{since: piece.since, until: piece.until, facts: facts})
	}
	delivered, source := experimentMergesOf(project, id, answers, from, to)
	source.ObservedAt = &observed
	return delivered, source, nil
}
