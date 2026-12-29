package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type mergeCoverage struct {
	store        coverageStore
	repositories []string
	verified     map[string]bool
}

type verdict struct{ state, reason string }

const complete = "complete"

var (
	proven = verdict{state: complete}

	pullNotListed         = verdict{"partial", "pull_not_listed"}
	mergeOffChain         = verdict{"partial", "merge_off_chain"}
	pullConflict          = verdict{"partial", "pull_conflict"}
	pullBaseUnknown       = verdict{"partial", "pull_base_unknown"}
	commitUnattributed    = verdict{"partial", "commit_unattributed"}
	changeBoundaryUnknown = verdict{"partial", "change_boundary_unknown"}
	refLogGap             = verdict{"partial", "ref_log_gap"}
	refLogUnsupported     = verdict{"partial", "ref_log_unsupported"}

	historyRewritten     = verdict{"invalidated", "history_rewritten"}
	repositoryIDChanged  = verdict{"invalidated", "repository_id_changed"}
	refChanged           = verdict{"invalidated", "ref_changed"}
	refRecreated         = verdict{"invalidated", "ref_recreated"}
	registrationChanged  = verdict{"invalidated", "registration_changed"}
	lateMerge            = verdict{"invalidated", "late_merge"}
	mergeChanged         = verdict{"invalidated", "merge_changed"}
	mergeMissing         = verdict{"invalidated", "merge_missing"}
	proofChanged         = verdict{"invalidated", "proof_changed"}
	publicationUnusable  = verdict{"invalidated", "publication_unusable"}
	repositoryUnreadable = verdict{"unknown", "repository_unreadable"}
	nameNotCurrent       = verdict{"unknown", "name_not_current"}

	registrationAmbiguous = verdict{"unknown", "registration_ambiguous"}
	chainUnreadable       = verdict{"unknown", "chain_unreadable"}
	pullsUnreadable       = verdict{"unknown", "pulls_unreadable"}
	pullsUnstable         = verdict{"unknown", "pulls_unstable"}
	pullsPastLimit        = verdict{"unknown", "pulls_past_limit"}
	refLogUnreadable      = verdict{"unknown", "ref_log_unreadable"}
	proofsConflict        = verdict{"unknown", "proofs_conflict"}
	proofsUnsupported     = verdict{"unknown", "proofs_unsupported"}
	proofsReplicasDiffer  = verdict{"unknown", "proofs_replicas_differ"}
	publishedElsewhere    = verdict{"unknown", "published_elsewhere"}

	sourceRowMissing = verdict{reason: "source_row_missing"}
	sourceRowAwaited = verdict{reason: "source_row_awaited"}
)

const (
	settleLag = 15 * time.Minute
	proofRule = "v5"

	resultComplete   = "declarations_complete"
	resultIncomplete = "declarations_incomplete"
	resultNoFile     = "no_lean_or_rocq_file"

	boundaryRefUpdate    = "ref_update"
	boundarySingleCommit = "single_commit"
	boundaryMergeCommit  = "merge_commit"
	boundaryPush         = "push"
	boundaryUnproven     = "unproven"

	refCreated    = "branch_creation"
	refDeleted    = "branch_deletion"
	refForcePush  = "force_push"
	refPush       = "push"
	refPullMerge  = "pr_merge"
	refQueueMerge = "merge_queue_merge"
)

func newMergeCoverage(replicas []replicaClient, repositories []string) *mergeCoverage {
	if len(repositories) == 0 {
		return nil
	}
	return &mergeCoverage{store: newCoverageStore(replicas), repositories: repositories}
}

func parseCoverageRepositories(value string) ([]string, error) {
	var repositories []string
	for entry := range strings.FieldsFuncSeq(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if _, _, err := splitRepository(entry); err != nil {
			return nil, fmt.Errorf("EVENT_JOBS_COVERAGE_REPOSITORIES: %w", err)
		}
		if entry = strings.ToLower(entry); !slices.Contains(repositories, entry) {
			repositories = append(repositories, entry)
		}
	}
	return repositories, nil
}

func (j *gitFactsJob) publishCoverage(ctx context.Context) error {
	c := j.coverage
	if err := c.store.open(ctx); err != nil {
		return fmt.Errorf("merge coverage: check the store: %w", err)
	}
	registry, err := c.store.registrations(ctx)
	if err != nil {
		return fmt.Errorf("merge coverage: read the registry's versions: %w", err)
	}
	published, err := c.store.streams(ctx)
	if err != nil {
		return fmt.Errorf("merge coverage: read the published repositories: %w", err)
	}
	streams, failed := coverageStreams(c.repositories, registry, published)
	for _, stream := range streams {
		err := j.coverStream(ctx, stream, registry)
		if err == nil {
			continue
		}
		slog.Error("merge coverage: a repository failed", "project", stream.Project, "repository", stream.Repo, "error", err)
		failed = append(failed, fmt.Errorf("merge coverage of %s in %s: %w", stream.Repo, stream.Project, err))
		var unconfirmed *unconfirmedInsert
		if errors.As(err, &unconfirmed) {
			break
		}
	}
	return errors.Join(failed...)
}

func activeVersion(registry []registration) uint32 {
	var active uint32
	for _, row := range registry {
		active = max(active, row.Version)
	}
	return active
}

func coverageStreams(repositories []string, registry []registration, published []coverageStream) ([]coverageStream, []error) {
	active := activeVersion(registry)
	var streams []coverageStream
	var failed []error
	for _, name := range repositories {
		var found []coverageStream
		for _, row := range registry {
			if row.Version == active && (row.Repository == name || slices.Contains(row.FormerNames, name)) {
				found = append(found, coverageStream{row.Project, row.Repository})
			}
		}
		for _, stream := range published {
			if stream.Repo == name && !slices.ContainsFunc(found, func(s coverageStream) bool { return s.Project == stream.Project }) {
				found = append(found, stream)
			}
		}
		if len(found) == 0 {
			failed = append(failed, fmt.Errorf("merge coverage: EVENT_JOBS_COVERAGE_REPOSITORIES names %s, which no project registers", name))
		}
		for _, stream := range found {
			if !slices.Contains(streams, stream) {
				streams = append(streams, stream)
			}
		}
	}
	return streams, failed
}

type heldInterval struct {
	coverageInterval
	found bool
}

func (i *heldInterval) mark(v verdict) {
	i.State, i.Reason, i.found = v.state, v.reason, true
}

func (i coverageInterval) verdict() verdict { return verdict{i.State, i.Reason} }

func (i coverageInterval) holds(at millis) bool { return i.From <= at && at < i.Until }

func markComplete(intervals []heldInterval, v verdict) {
	for n := range intervals {
		if intervals[n].State == complete {
			intervals[n].mark(v)
		}
	}
}

type chainCommit struct {
	sha         string
	committedAt millis
	parents     []string
}

type coverageRun struct {
	j       *gitFactsJob
	stream  coverageStream
	active  uint32
	names   []string
	start   millis
	base    *basePublication
	seq     uint64
	version string
	at      millis
	settled millis

	id  uint64
	ref string

	dir     string
	chain   []chainCommit
	index   map[string]int
	tip     string
	touched map[string]bool

	pulls    map[uint64]listedPull
	claims   map[string][]listedPull
	disputes []dispute

	log []refEntry

	published []storedFact
	sources   []map[string]proofRead
	latest    map[commitID][]publishedResult
	sourcedTo int
	judged    map[string]verdict
	faults    []error
}

func (j *gitFactsJob) coverStream(ctx context.Context, stream coverageStream, registry []registration) error {
	base, err := j.coverage.store.base(ctx, stream)
	if err != nil {
		return fmt.Errorf("read the newest publication: %w", err)
	}
	r := &coverageRun{j: j, stream: stream, active: activeVersion(registry), base: base, seq: 1, version: uuid.NewString()}
	if base != nil {
		r.seq = base.Seq + 1
	}
	var listed []registration
	for _, row := range registry {
		if row.Project != stream.Project || row.Repository != stream.Repo {
			continue
		}
		if len(listed) > 0 && listed[0].Version < row.Version {
			listed = nil
		}
		listed = append(listed, row)
	}
	r.names = []string{stream.Repo}
	for _, row := range listed {
		r.names = append(r.names, row.FormerNames...)
	}
	if len(listed) > 0 && listed[0].Version != r.active {
		listed = nil
	}
	if len(listed) > 0 {
		r.start = listed[0].Start
		if base == nil || base.RegistrationVersion < r.active {
			former, err := r.renamedBase(ctx)
			if err != nil {
				return fmt.Errorf("read the newest publication of a former name: %w", err)
			}
			if base == nil {
				r.base = former
			} else if former != nil && former.RunAt > base.RunAt {
				base.fault, base.facts = "name_used_again", nil
			}
		}
	}
	if err := r.refuseShared(ctx); err != nil {
		return err
	}
	r.at = stampOf(j.now().UTC())
	if r.base != nil {
		r.at = stampOf(runStamp(r.at.time(), int64(r.base.RunAt)))
	}
	r.settled = r.at - millis(settleLag.Milliseconds())
	var held []heldInterval
	if r.base != nil && r.base.usable() {
		for _, interval := range r.base.Segments {
			held = append(held, heldInterval{coverageInterval: interval})
		}
	}
	switch {
	case len(listed) == 0:
		if !slices.ContainsFunc(held, func(i heldInterval) bool { return i.State == complete }) {
			return nil
		}
		markComplete(held, registrationChanged)
		return r.publishCarried(ctx, held)
	case len(listed) > 1:
		return r.publishUnknown(ctx, held, registrationAmbiguous)
	}

	identity, readable, err := j.github.identity(ctx, stream.Repo)
	if err != nil {
		return err
	}
	r.settled = stampOf(identity.answered.Add(-settleLag))
	if !readable {
		return r.publishUnknown(ctx, held, repositoryUnreadable)
	}
	if identity.name != stream.Repo {
		return r.publishUnknown(ctx, held, nameNotCurrent)
	}
	r.id, r.ref = identity.id, identity.ref
	if base == nil && r.base != nil && !slices.ContainsFunc(r.base.Segments, func(i coverageInterval) bool { return i.RepositoryID != nil && *i.RepositoryID == r.id }) {
		r.base, held = nil, nil
	}
	if shared, err := r.sharedElsewhere(ctx); err != nil {
		return err
	} else if shared {
		return r.publishUnknown(ctx, nil, publishedElsewhere)
	}
	startsAgain := r.base != nil && !r.base.usable()
	if startsAgain {
		slog.Warn("merge coverage: the newest publication cannot be continued", "project", stream.Project, "repository", stream.Repo,
			"number", r.base.Seq, "fault", r.base.fault)
	}
	held = slices.DeleteFunc(held, func(i heldInterval) bool { return i.RepositoryID == nil })
	var mine, others []heldInterval
	for _, interval := range held {
		switch {
		case *interval.RepositoryID == r.id && interval.Ref == r.ref:
			mine = append(mine, interval)
			continue
		case interval.State == complete && *interval.RepositoryID != r.id:
			interval.mark(repositoryIDChanged)
		case interval.State == complete:
			interval.mark(refChanged)
		}
		others = append(others, interval)
	}
	broken := func(i heldInterval) bool {
		return i.State == complete && !registeredSince(registry, listed[0], i.RegistrationVersion)
	}
	if r.base != nil && (!continuous(registry, stream, r.base.publicationRow, r.active, r.start) || slices.ContainsFunc(mine, broken)) {
		markComplete(mine, registrationChanged)
		mine = r.rescope(mine)
	}

	unread, err := r.readChain(ctx)
	if err != nil {
		return err
	}
	if unread != (verdict{}) {
		return r.publishUnknown(ctx, slices.Concat(others, mine), unread)
	}
	mine, fresh, kept, err := r.reconcile(ctx, mine)
	if err != nil {
		return err
	}
	if startsAgain {
		markComplete(mine, publicationUnusable)
	}
	var elsewhere []storedFact
	for _, fact := range r.baseFacts() {
		if (fact.RepositoryID != r.id || fact.Ref != r.ref) && slices.ContainsFunc(others, func(i heldInterval) bool {
			return *i.RepositoryID == fact.RepositoryID && i.Ref == fact.Ref
		}) {
			elsewhere = append(elsewhere, fact)
		}
	}
	freshElsewhere, keptElsewhere := r.recheck(elsewhere)
	return r.publishFacts(ctx, slices.Concat(others, mine), slices.Concat(fresh, freshElsewhere), slices.Concat(kept, keptElsewhere))
}

func (r *coverageRun) refuseShared(ctx context.Context) error {
	if r.base == nil || !r.base.usable() {
		return nil
	}
	var ids []uint64
	for _, interval := range r.base.Segments {
		if interval.RepositoryID != nil && !slices.Contains(ids, *interval.RepositoryID) {
			ids = append(ids, *interval.RepositoryID)
		}
	}
	shared, err := r.j.coverage.store.namedElsewhere(ctx, r.stream.Project, ids)
	if shared {
		r.base.fault, r.base.facts = publishedElsewhere.reason, nil
	}
	return err
}

func (r *coverageRun) sharedElsewhere(ctx context.Context) (bool, error) {
	if r.base != nil && r.base.fault == publishedElsewhere.reason {
		return true, nil
	}
	return r.j.coverage.store.namedElsewhere(ctx, r.stream.Project, []uint64{r.id})
}

func (r *coverageRun) publishFacts(ctx context.Context, held []heldInterval, fresh []coverageFactRow, kept []storedFact) error {
	return errors.Join(append(r.faults, r.publish(ctx, held, fresh, kept))...)
}

func (r *coverageRun) publishCarried(ctx context.Context, held []heldInterval) error {
	if err := r.readProofs(ctx); err != nil {
		return err
	}
	fresh, kept := r.recheck(r.baseFacts())
	return r.publishFacts(ctx, held, fresh, kept)
}

func (r *coverageRun) baseFacts() []storedFact {
	if r.base == nil {
		return nil
	}
	return r.base.facts
}

func (r *coverageRun) renamedBase(ctx context.Context) (*basePublication, error) {
	var newest *basePublication
	for _, former := range r.names[1:] {
		base, err := r.j.coverage.store.base(ctx, coverageStream{r.stream.Project, former})
		if err != nil {
			return nil, err
		}
		if base != nil && (newest == nil || base.RunAt > newest.RunAt) {
			newest = base
		}
	}
	return newest, nil
}

func continuous(registry []registration, stream coverageStream, base publicationRow, active uint32, start millis) bool {
	listed := map[uint32]int{}
	for _, row := range registry {
		if row.Version < base.RegistrationVersion || row.Version > active {
			continue
		}
		if _, seen := listed[row.Version]; !seen {
			listed[row.Version] = 0
		}
		if row.Project != stream.Project {
			continue
		}
		renamed := row.Repository == stream.Repo && slices.Contains(row.FormerNames, base.Repo)
		if row.Repository == base.Repo || renamed {
			listed[row.Version]++
			if row.Start != start {
				return false
			}
		}
	}
	if listed[base.RegistrationVersion] != 1 {
		return false
	}
	for _, rows := range listed {
		if rows != 1 {
			return false
		}
	}
	return true
}

func registeredSince(registry []registration, now registration, since uint32) bool {
	versions := map[uint32][]registration{}
	for _, row := range registry {
		if row.Version < since || row.Version > now.Version {
			continue
		}
		entries := versions[row.Version]
		if row.Project == now.Project && (row.Repository == now.Repository || slices.Contains(now.FormerNames, row.Repository)) {
			entries = append(entries, row)
		}
		versions[row.Version] = entries
	}
	if _, listed := versions[since]; !listed {
		return false
	}
	for _, entries := range versions {
		var left []string
		for _, row := range entries {
			if row.Repository == now.Repository {
				left = append(left, row.FormerNames...)
			}
		}
		entries = slices.DeleteFunc(entries, func(row registration) bool {
			return row.Repository != now.Repository && slices.Contains(left, row.Repository)
		})
		if len(entries) != 1 || entries[0].Start != now.Start {
			return false
		}
	}
	return true
}

func (r *coverageRun) interval(v verdict, anchor, tip string, from, until millis) coverageInterval {
	i := coverageInterval{RegistrationVersion: r.active, Ref: r.ref, Anchor: anchor, Tip: tip, From: from, Until: until, State: v.state, Reason: v.reason}
	if r.id != 0 {
		i.RepositoryID = &r.id
	}
	if v == proven {
		i.ExtendedAt = &r.at
	}
	return i
}

func (r *coverageRun) rescope(intervals []heldInterval) []heldInterval {
	intervals = slices.DeleteFunc(intervals, func(i heldInterval) bool { return i.Until <= r.start })
	if len(intervals) == 0 {
		return nil
	}
	first := &intervals[0]
	if first.From > r.start {
		return slices.Insert(intervals, 0, heldInterval{r.interval(registrationChanged, "", first.Anchor, r.start, first.From), true})
	}
	first.From = r.start
	return intervals
}

func (r *coverageRun) publishUnknown(ctx context.Context, held []heldInterval, v verdict) error {
	for n := range held {
		held[n].mark(v)
	}
	return r.publishCarried(ctx, r.withTail(held, v))
}

func (r *coverageRun) withTail(held []heldInterval, v verdict) []heldInterval {
	if len(held) == 0 {
		if r.start < r.settled {
			held = append(held, heldInterval{coverageInterval: r.interval(v, "", "", r.start, r.settled)})
		}
		return held
	}
	last := slices.MaxFunc(held, func(a, b heldInterval) int { return cmp.Compare(a.Until, b.Until) })
	if last.Until < r.settled {
		tail := r.interval(v, last.Tip, last.Tip, last.Until, r.settled)
		tail.RepositoryID, tail.Ref = last.RepositoryID, last.Ref
		held = append(held, heldInterval{coverageInterval: tail})
	}
	return held
}

func (r *coverageRun) publish(ctx context.Context, held []heldInterval, fresh []coverageFactRow, kept []storedFact) error {
	identityOf := func(i heldInterval) uint64 {
		if i.RepositoryID == nil {
			return 0
		}
		return *i.RepositoryID
	}
	slices.SortStableFunc(held, func(a, b heldInterval) int {
		return cmp.Or(cmp.Compare(identityOf(a), identityOf(b)), cmp.Compare(a.Ref, b.Ref), cmp.Compare(a.From, b.From))
	})
	row := publicationRow{Project: r.stream.Project, Repo: r.stream.Repo, Seq: r.seq, Version: r.version, RunAt: r.at, RegistrationVersion: r.active, Ref: r.ref}
	var former *basePublication
	if r.base != nil && r.base.usable() {
		row.BaseVersion = r.base.Version
		if r.base.Repo != row.Repo {
			former = r.base
		}
	}
	if r.id != 0 {
		row.RepositoryID = &r.id
	}
	for n, interval := range held {
		if n > 0 && identityOf(interval) == identityOf(held[n-1]) && joinIntervals(&row.Segments[len(row.Segments)-1], interval.coverageInterval) {
			continue
		}
		row.Segments = append(row.Segments, interval.coverageInterval)
	}
	if len(row.Segments) == 0 {
		slog.Info("merge coverage: no settled time to publish", "project", r.stream.Project, "repository", r.stream.Repo)
		return nil
	}
	if err := r.j.coverage.store.publish(ctx, row, former, fresh, kept); err != nil {
		return err
	}
	last := row.Segments[len(row.Segments)-1]
	slog.Info("merge coverage: published", "project", row.Project, "repository", row.Repo, "number", row.Seq, "intervals", len(row.Segments),
		"new_facts", len(fresh), "carried_facts", len(kept), "newest_state", last.State, "newest_reason", last.Reason,
		"covered_until", last.Until.time().Format(time.RFC3339))
	return nil
}

func joinIntervals(last *coverageInterval, next coverageInterval) bool {
	if last.Ref != next.Ref || last.Until != next.From || last.RegistrationVersion != next.RegistrationVersion || last.verdict() != next.verdict() {
		return false
	}
	if last.State == complete {
		if last.Tip != next.Anchor {
			return false
		}
		if *next.ExtendedAt > *last.ExtendedAt {
			last.ExtendedAt = next.ExtendedAt
		}
	} else if last.ExtendedAt != nil || next.ExtendedAt != nil || (last.Anchor == "") != (next.Anchor == "") {
		return false
	}
	last.Tip, last.Until = next.Tip, next.Until
	return true
}

var refusedFetches = []string{"couldn't find remote ref", "Repository not found", "requested URL returned error: 403"}

func (r *coverageRun) readChain(ctx context.Context) (verdict, error) {
	dir, err := r.j.gitFactsDir(ctx, r.stream.Repo)
	if err != nil {
		return verdict{}, err
	}
	const fetched = "refs/facts/coverage"
	_, err = r.j.fetchOutput(ctx, dir, "--quiet", "--no-tags", "--no-write-fetch-head", "--", r.j.gitBase+"/"+r.stream.Repo+".git", "+"+r.ref+":"+fetched)
	if err != nil {
		if slices.ContainsFunc(refusedFetches, func(text string) bool { return strings.Contains(err.Error(), text) }) {
			slog.Warn("merge coverage: the default branch cannot be fetched", "repository", r.stream.Repo, "ref", r.ref, "error", err)
			return chainUnreadable, nil
		}
		return verdict{}, err
	}
	out, err := r.j.gitOutput(ctx, dir, "log", "--first-parent", "--reverse", "--format=%H %ct %P", fetched)
	if err != nil {
		return verdict{}, err
	}
	r.dir, r.index = dir, map[string]int{}
	r.published = slices.SortedFunc(slices.Values(r.baseFacts()), func(a, b storedFact) int { return cmp.Compare(a.SHA, b.SHA) })
	r.published = slices.DeleteFunc(r.published, func(f storedFact) bool { return f.RepositoryID != r.id || f.Ref != r.ref })
	r.judged = map[string]verdict{}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return verdict{}, fmt.Errorf("git log wrote %q, not a commit, its committer time and parents", line)
		}
		seconds, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return verdict{}, fmt.Errorf("git log wrote %q, not a commit, its committer time and parents", line)
		}
		r.index[fields[0]] = len(r.chain)
		r.chain = append(r.chain, chainCommit{sha: fields[0], committedAt: millis(seconds * 1000), parents: fields[2:]})
	}
	if len(r.chain) == 0 {
		return verdict{}, fmt.Errorf("git log of %s wrote no commit", r.ref)
	}
	r.tip = r.chain[len(r.chain)-1].sha
	return verdict{}, nil
}

func (r *coverageRun) readTouched(ctx context.Context, intervals []heldInterval) error {
	lowest := len(r.chain) - 1
	if len(intervals) == 0 {
		lowest = -1
	}
	for _, i := range intervals {
		at, onChain := r.index[i.Anchor]
		if !onChain {
			at = -1
		}
		lowest = min(lowest, at)
	}
	revisions := r.tip
	if lowest >= 0 {
		revisions = r.chain[lowest].sha + ".." + r.tip
	}
	out, err := r.j.gitOutput(ctx, r.dir, "rev-list", "--first-parent", revisions, "--", "*.lean", "*.v")
	if err != nil {
		return err
	}
	r.touched = map[string]bool{}
	for sha := range strings.FieldsSeq(string(out)) {
		r.touched[sha] = true
	}
	return nil
}

func (r *coverageRun) reconcile(ctx context.Context, mine []heldInterval) ([]heldInterval, []coverageFactRow, []storedFact, error) {
	if err := r.readTouched(ctx, mine); err != nil {
		return mine, nil, nil, err
	}
	if err := r.readProofs(ctx); err != nil {
		return mine, nil, nil, err
	}
	r.markRewritten(mine)
	changes := r.proofChanges()
	pulls, unread, err := r.j.github.allPulls(ctx, r.stream.Repo, r.settled.time())
	if err != nil {
		return mine, nil, nil, err
	}
	if unread != (verdict{}) {
		r.invalidate(mine, changes)
		mine = r.withTail(mine, unread)
		fresh, kept := r.facts(mine, nil)
		return mine, fresh, kept, nil
	}
	closes, err := r.j.coverage.store.closes(ctx, r.id, strings.TrimPrefix(r.ref, branchPrefix))
	if err != nil {
		return mine, nil, nil, fmt.Errorf("read the stored closes: %w", err)
	}
	r.readClaims(pulls, closes)
	r.invalidate(mine, slices.Concat(changes, r.pullChanges(), r.unattributed(mine)))

	spans := r.spans(mine)
	unread = verdict{}
	if len(spans) > 0 {
		if unread, err = r.readRefLog(ctx, spans[0]); err != nil {
			return mine, nil, nil, err
		}
	}
	if unread != (verdict{}) {
		mine = r.withTail(mine, unread)
		fresh, kept := r.facts(mine, nil)
		return mine, fresh, kept, nil
	}
	if len(mine) > 0 && slices.ContainsFunc(r.log, func(e refEntry) bool {
		return stampOf(e.at) >= mine[len(mine)-1].Until && (e.kind == refCreated || e.kind == refDeleted)
	}) {
		markComplete(mine, refRecreated)
	}
	walked := map[string]change{}
	var next []heldInterval
	at := 0
	for _, s := range spans {
		next = append(next, mine[at:s.first]...)
		for _, interval := range r.walk(s, mine[s.first:s.end], walked) {
			next = append(next, heldInterval{coverageInterval: interval})
		}
		at = s.end
	}
	next = append(next, mine[at:]...)
	fresh, kept := r.facts(next, walked)
	r.published = slices.Clone(kept)
	for _, row := range fresh {
		r.published = append(r.published, storedFact{coverageFactRow: row})
	}
	r.markRewritten(next)
	r.invalidate(next, slices.Concat(r.pullChanges(), r.unattributed(next)))
	return next, fresh, kept, nil
}
