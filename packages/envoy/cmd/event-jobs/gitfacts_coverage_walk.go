package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"reflect"
	"slices"

	"github.com/google/uuid"
)

const (
	kindMerge    = "merge"
	kindCommit   = "commit"
	kindConflict = "conflict"

	boundarySource = "source"
)

type change struct {
	kind        string
	boundary    string
	sha         string
	firstParent string
	pr          uint64
	at          millis
}

func changeOf(f storedFact) change {
	c := change{kind: f.Kind, boundary: f.Boundary, sha: f.SHA, firstParent: f.FirstParent}
	if f.Kind == kindMerge {
		c.pr, c.at = *f.PR, *f.MergedAt
	} else {
		c.at = *f.CommittedAt
	}
	return c
}

type dispute struct {
	sha     string
	at      millis
	verdict verdict
}

type touch struct {
	times   []millis
	shas    []string
	verdict verdict
}

func (r *coverageRun) current(p listedPull) bool {
	return p.merged() && p.repositoryID == r.id && p.base == r.ref
}

func (r *coverageRun) readClaims(pulls []listedPull, closes []storedClose) {
	r.pulls, r.claims = make(map[uint64]listedPull, len(pulls)), map[string][]listedPull{}
	for _, p := range pulls {
		r.pulls[p.number] = p
		if p.merged() && p.sha != "" {
			r.claims[p.sha] = append(r.claims[p.sha], p)
		}
	}
	for _, c := range closes {
		p, listed := r.pulls[c.Number]
		switch {
		case c.MergedAt >= r.settled:
		case !listed:
			r.disputes = append(r.disputes, dispute{c.SHA, c.MergedAt, pullNotListed})
		case !p.merged() || p.sha != c.SHA || c.Merged == 1 && stampOf(p.mergedAt) != c.MergedAt || c.Branch != "" && branchPrefix+c.Branch != p.base:
			r.disputes = append(r.disputes, dispute{c.SHA, c.MergedAt, pullConflict})
		}
	}
	for _, p := range pulls {
		_, onChain := r.index[p.sha]
		switch at := stampOf(p.mergedAt); {
		case !p.merged() || at >= r.settled:
		case p.base == "" || p.repositoryID == 0:
			r.disputes = append(r.disputes, dispute{p.sha, at, pullBaseUnknown})
		case r.current(p) && !onChain:
			r.disputes = append(r.disputes, dispute{p.sha, at, mergeOffChain})
		}
	}
}

func (r *coverageRun) agrees(f storedFact) bool {
	if _, onChain := r.index[f.SHA]; !onChain {
		return false
	}
	if r.pulls == nil {
		return true
	}
	if f.Kind == kindCommit {
		return len(r.claims[f.SHA]) == 0
	}
	p := r.pulls[*f.PR]
	return r.current(p) && p.sha == f.SHA && stampOf(p.mergedAt) == *f.MergedAt && len(r.claims[f.SHA]) == 1
}

func (r *coverageRun) pullChanges() []touch {
	var touches []touch
	published := map[uint64]bool{}
	for _, f := range r.published {
		if f.Kind != kindMerge {
			if !r.agrees(f) {
				touches = append(touches, touch{nil, []string{f.SHA}, mergeChanged})
			}
			continue
		}
		published[*f.PR] = true
		p := r.pulls[*f.PR]
		switch {
		case !r.current(p):
			touches = append(touches, touch{[]millis{*f.MergedAt}, []string{f.SHA}, mergeMissing})
		case !r.agrees(f):
			touches = append(touches, touch{[]millis{*f.MergedAt, stampOf(p.mergedAt)}, []string{f.SHA, p.sha}, mergeChanged})
		}
	}
	for _, p := range r.pulls {
		if r.current(p) && !published[p.number] && stampOf(p.mergedAt) >= r.start {
			touches = append(touches, touch{[]millis{stampOf(p.mergedAt)}, []string{p.sha}, lateMerge})
		}
	}
	for _, d := range r.disputes {
		v := mergeChanged
		if d.verdict == pullNotListed {
			v = lateMerge
		}
		touches = append(touches, touch{[]millis{d.at}, []string{d.sha}, v})
	}
	return touches
}

func (r *coverageRun) unattributed(mine []heldInterval) []touch {
	covered := map[string]bool{}
	for _, f := range r.published {
		last, onChain := r.index[f.SHA]
		if !onChain {
			continue
		}
		first := last - 1
		if before, known := r.index[f.FirstParent]; known {
			first = before
		}
		for _, commit := range r.chain[first+1 : last+1] {
			covered[commit.sha] = true
		}
	}
	var touches []touch
	for _, i := range mine {
		if i.State != complete {
			continue
		}
		for _, commit := range r.chain[r.index[i.Anchor]+1 : r.index[i.Tip]+1] {
			if r.touched[commit.sha] && !covered[commit.sha] && !r.mergedBeforeStart(commit.sha) {
				touches = append(touches, touch{nil, []string{commit.sha}, lateMerge})
			}
		}
	}
	return touches
}

func (r *coverageRun) markRewritten(intervals []heldInterval) {
	for n, i := range intervals {
		anchor, anchored := r.index[i.Anchor]
		tip, kept := r.index[i.Tip]
		if i.State == complete && (!anchored || !kept || tip < anchor) {
			intervals[n].mark(historyRewritten)
		}
	}
}

func (r *coverageRun) mergedBeforeStart(sha string) bool {
	claims := r.claims[sha]
	return len(claims) == 1 && r.current(claims[0]) && stampOf(claims[0].mergedAt) < r.start
}

func (r *coverageRun) invalidate(mine []heldInterval, touches []touch) {
	for n := range mine {
		i := &mine[n]
		if i.State != complete {
			continue
		}
		anchor, tip := r.index[i.Anchor], r.index[i.Tip]
		for _, t := range touches {
			if slices.ContainsFunc(t.times, i.holds) || slices.ContainsFunc(t.shas, func(sha string) bool {
				at, onChain := r.index[sha]
				return onChain && anchor < at && at <= tip
			}) {
				i.mark(t.verdict)
				break
			}
		}
	}
}

func (p proofRead) all() iter.Seq[proofSource] {
	return func(yield func(proofSource) bool) {
		for _, rows := range [][]proofSource{p.payload, p.rows} {
			for _, row := range rows {
				if !yield(row) {
					return
				}
			}
		}
	}
}

type commitID struct {
	repositoryID uint64
	sha          string
}

type tie struct {
	commitID
	firstParent string
	runAt       millis
}

func tiesOf(reads []proofRead) map[tie]bool {
	type key struct {
		repo string
		tie
	}
	first, ties := map[key]proofSource{}, map[tie]bool{}
	compare := func(k key, row proofSource) {
		other, seen := first[k]
		if !seen {
			first[k] = row
			return
		}
		if row.same(other) {
			return
		}
		for _, side := range []proofSource{other, row} {
			if side.RepositoryID != nil && side.FirstParent != "" {
				ties[side.tie()] = true
			}
		}
	}
	for _, read := range reads {
		for row := range read.all() {
			compare(key{row.Repo, tie{commitID{sha: row.SHA}, "", row.RunAt}}, row)
			if row.RepositoryID != nil {
				compare(key{"", row.tie()}, row)
			}
		}
	}
	return ties
}

func (s proofSource) tie() tie {
	return tie{commitID{*s.RepositoryID, s.SHA}, s.FirstParent, s.RunAt}
}

func (r *coverageRun) readProofs(ctx context.Context) error {
	reads, unread := r.j.coverage.store.proofs(ctx, r.names)
	for _, read := range reads {
		for _, rows := range [][]proofSource{read.payload, read.rows} {
			for n, row := range rows {
				rows[n] = row.sorted()
			}
		}
	}
	carried, repositories := map[string]bool{}, map[uint64]bool{r.id: r.id != 0}
	for _, f := range r.baseFacts() {
		carried[f.SHA], repositories[f.RepositoryID] = true, true
	}
	ties := tiesOf(reads)
	for t := range ties {
		repositories[t.repositoryID] = true
	}
	r.latest = map[commitID][]publishedResult{}
	for id, read := range repositories {
		if !read {
			continue
		}
		latest, err := r.j.coverage.store.latest(ctx, r.stream.Project, id)
		if err != nil {
			return errors.Join(unread, fmt.Errorf("read the latest published results: %w", err))
		}
		for _, last := range latest {
			r.latest[commitID{id, last.SHA}] = append(r.latest[commitID{id, last.SHA}], last)
		}
	}
	if err := r.remember(ctx, reads, ties); err != nil {
		return errors.Join(unread, fmt.Errorf("store the conflicts of the proof results: %w", err))
	}
	if unread != nil {
		return unread
	}
	r.sourcedTo = -1
	for _, read := range reads {
		byCommit := map[string]proofRead{}
		for _, row := range read.payload {
			at, onChain := r.index[row.SHA]
			if onChain || carried[row.SHA] {
				held := byCommit[row.SHA]
				held.payload = append(held.payload, row)
				byCommit[row.SHA] = held
			}
			if onChain && row.mayBeOf(r.id) {
				r.sourcedTo = max(r.sourcedTo, at)
			}
		}
		for _, row := range read.rows {
			if _, onChain := r.index[row.SHA]; onChain || carried[row.SHA] {
				held := byCommit[row.SHA]
				held.rows = append(held.rows, row)
				byCommit[row.SHA] = held
			}
		}
		r.sources = append(r.sources, byCommit)
	}
	return nil
}

func (r *coverageRun) remember(ctx context.Context, reads []proofRead, ties map[tie]bool) error {
	for _, read := range reads {
		for row := range read.all() {
			if row.RepositoryID != nil && slices.ContainsFunc(r.latest[commitID{*row.RepositoryID, row.SHA}], func(last publishedResult) bool {
				return last.RunAt == row.RunAt && last.FirstParent == row.FirstParent && !reflect.DeepEqual(last.proofResult, row.proofResult)
			}) {
				ties[row.tie()] = true
			}
		}
	}
	var conflicts []coverageFactRow
	version := uuid.NewString()
	for t := range ties {
		if slices.ContainsFunc(r.latest[t.commitID], func(last publishedResult) bool {
			return last.RunAt > t.runAt || last.conflictOf(t.firstParent) && last.RunAt == t.runAt
		}) {
			continue
		}
		r.latest[t.commitID] = append(slices.DeleteFunc(r.latest[t.commitID], func(last publishedResult) bool { return last.RunAt < t.runAt }),
			publishedResult{t.sha, t.runAt, t.firstParent, proofRule, unknownResult, 1})
		conflicts = append(conflicts, coverageFactRow{Project: r.stream.Project, RepositoryID: t.repositoryID, SHA: t.sha, FactID: uuid.NewString(), Version: version,
			Kind: kindConflict, Boundary: boundarySource, FirstParent: t.firstParent, ProofRule: proofRule, SourceRunAt: &t.runAt,
			Evidence: unknownResult.Evidence, Files: unknownResult.Files})
	}
	if len(conflicts) == 0 {
		return nil
	}
	return r.j.coverage.store.remember(ctx, conflicts)
}

func (s proofSource) mayBeOf(repositoryID uint64) bool {
	return s.RepositoryID == nil || *s.RepositoryID == repositoryID
}

func (s proofSource) covers(repositoryID uint64, firstParent string) bool {
	return s.RepositoryID != nil && *s.RepositoryID == repositoryID && s.FirstParent == firstParent
}

func (s proofSource) sorted() proofSource {
	s.Files = slices.Clone(s.Files)
	for n, file := range s.Files {
		s.Files[n].Declarations = slices.SortedFunc(slices.Values(file.Declarations), func(a, b coverageDeclaration) int {
			return cmp.Or(cmp.Compare(a.Side, b.Side), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.name(), b.name()), cmp.Compare(a.Count, b.Count))
		})
		if s.Files[n].Declarations == nil {
			s.Files[n].Declarations = []coverageDeclaration{}
		}
	}
	slices.SortFunc(s.Files, func(a, b coverageFile) int {
		return cmp.Or(cmp.Compare(a.OldPath, b.OldPath), cmp.Compare(a.NewPath, b.NewPath))
	})
	return s
}

func (d coverageDeclaration) name() string {
	if d.Name == nil {
		return ""
	}
	return *d.Name
}

func (s proofSource) same(other proofSource) bool {
	other.RunAt, other.Repo = s.RunAt, s.Repo
	return reflect.DeepEqual(s, other)
}

func (p proofResult) v5() bool {
	incomplete := false
	for _, file := range p.Files {
		if file.Complete > 1 || (file.Complete == 1) != (file.Reason == "") {
			return false
		}
		incomplete = incomplete || file.Complete == 0
	}
	switch p.Evidence {
	case resultNoFile:
		return len(p.Files) == 0
	case resultComplete:
		return len(p.Files) > 0 && !incomplete
	}
	return p.Evidence == resultIncomplete
}

var unknownResult = proofResult{Evidence: resultIncomplete, Files: []coverageFile{}}

type sourceState int

const (
	noRow sourceState = iota
	rowOfAnotherRange
	rowOfTheRange
)

func newestOf(rows []proofSource, repositoryID uint64, firstParent string) ([]proofSource, sourceState) {
	var newest []proofSource
	state := noRow
	for _, row := range rows {
		if !row.covers(repositoryID, firstParent) {
			if row.mayBeOf(repositoryID) {
				state = max(state, rowOfAnotherRange)
			}
			continue
		}
		state = rowOfTheRange
		if len(newest) > 0 && row.RunAt > newest[0].RunAt {
			newest = nil
		}
		if len(newest) == 0 || row.RunAt == newest[0].RunAt {
			newest = append(newest, row)
		}
	}
	return newest, state
}

func newestSource(held proofRead, repositoryID uint64, firstParent string) (proofSource, sourceState, verdict) {
	newest, state := newestOf(held.payload, repositoryID, firstParent)
	every, seen := newestOf(held.rows, repositoryID, firstParent)
	for row := range held.all() {
		if slices.ContainsFunc(slices.Concat(newest, every), func(top proofSource) bool {
			return row.RunAt == top.RunAt && (row.Repo == top.Repo || row.covers(repositoryID, firstParent)) && !row.same(top)
		}) {
			return proofSource{}, state, proofsConflict
		}
	}
	within := func(rows, others []proofSource) bool {
		return !slices.ContainsFunc(rows, func(row proofSource) bool {
			return !slices.ContainsFunc(others, func(other proofSource) bool { return other.Repo == row.Repo && other.RunAt == row.RunAt })
		})
	}
	switch {
	case state != seen, !within(newest, every), !within(every, newest):
		return proofSource{}, state, proofsReplicasDiffer
	case state != rowOfTheRange:
		return proofSource{}, state, verdict{}
	}
	return newest[0], state, verdict{}
}

type agreedSource struct {
	proofResult
	everywhere, somewhere millis
}

func (r *coverageRun) source(repositoryID uint64, sha, firstParent string) (*agreedSource, verdict) {
	var first proofSource
	var found agreedSource
	var state sourceState
	unsupported, differ := false, false
	for n, answers := range r.sources {
		row, held, v := newestSource(answers[sha], repositoryID, firstParent)
		if v == proofsConflict {
			return nil, v
		}
		differ = differ || v == proofsReplicasDiffer
		unsupported = unsupported || v == verdict{} && held == rowOfTheRange && !row.v5()
		if n == 0 {
			first, state, found = row, held, agreedSource{row.proofResult, row.RunAt, row.RunAt}
			continue
		}
		differ = differ || held != state || !row.same(first)
		found.everywhere, found.somewhere = min(found.everywhere, row.RunAt), max(found.somewhere, row.RunAt)
	}
	at, onChain := r.index[sha]
	switch {
	case unsupported:
		return nil, proofsUnsupported
	case differ:
		return nil, proofsReplicasDiffer
	case state == rowOfTheRange:
		return &found, verdict{}
	case state == rowOfAnotherRange:
		return nil, verdict{}
	case onChain && repositoryID == r.id && at < r.sourcedTo:
		return nil, sourceRowMissing
	}
	return nil, sourceRowAwaited
}

func (p publishedResult) conflictOf(firstParent string) bool {
	return p.Tied == 1 && p.FirstParent == firstParent
}

func (r *coverageRun) result(repositoryID uint64, c change) (proofResult, *millis, verdict) {
	latest := r.latest[commitID{repositoryID, c.sha}]
	found, v := r.source(repositoryID, c.sha, c.firstParent)
	if v.state == "" {
		v = follows(found, v, latest, c)
	}
	if v.state != "" {
		if n := slices.IndexFunc(latest, func(last publishedResult) bool { return last.conflictOf(c.firstParent) }); n >= 0 {
			return unknownResult, &latest[n].RunAt, v
		}
		return unknownResult, nil, v
	}
	if found == nil {
		return unknownResult, nil, v
	}
	return found.proofResult, &found.everywhere, verdict{}
}

func follows(found *agreedSource, v verdict, latest []publishedResult, c change) verdict {
	for _, last := range latest {
		switch {
		case found == nil && last.FirstParent != c.firstParent:
		case found == nil:
			return proofsConflict
		case found.everywhere < last.RunAt && found.everywhere < found.somewhere:
			return proofsReplicasDiffer
		case found.everywhere < last.RunAt,
			found.everywhere == last.RunAt && !reflect.DeepEqual(last, publishedResult{c.sha, found.everywhere, c.firstParent, proofRule, found.proofResult, 0}):
			return proofsConflict
		}
	}
	return v
}

func (r *coverageRun) judge(f storedFact) verdict {
	result, runAt, v := r.result(f.RepositoryID, changeOf(f))
	switch {
	case v.state != "", v == sourceRowMissing && f.ProofRule == proofRule:
		return v
	case f.SourceRunAt != nil && runAt == nil:
		return proofsConflict
	case f.ProofRule == proofRule && (runAt == nil) == (f.SourceRunAt == nil) && reflect.DeepEqual(result, proofResult{f.Evidence, f.Files}):
		return verdict{}
	}
	return proofChanged
}

func (r *coverageRun) recheck(facts []storedFact) (fresh []coverageFactRow, kept []storedFact) {
	for _, f := range facts {
		if f.Boundary == boundaryUnproven {
			kept = append(kept, f)
			continue
		}
		c, v := changeOf(f), r.judge(f)
		if v != (verdict{}) && v != proofChanged {
			r.blame(c, v)
			if r.id != 0 && f.RepositoryID != r.id {
				continue
			}
		}
		if row := r.factOf(f.RepositoryID, f.Ref, c); row.replaces(f, v) {
			fresh = append(fresh, row)
		} else {
			kept = append(kept, f)
		}
	}
	return fresh, kept
}

func (row coverageFactRow) replaces(f storedFact, v verdict) bool {
	return v == proofChanged || row.SourceRunAt != nil && (f.SourceRunAt == nil || *row.SourceRunAt > *f.SourceRunAt ||
		!reflect.DeepEqual(proofResult{row.Evidence, row.Files}, proofResult{f.Evidence, f.Files}))
}

func (r *coverageRun) blame(c change, v verdict) {
	r.faults = append(r.faults, fmt.Errorf("events.git_merge_proofs gives commit %s (pull request %d) no result to publish: %s", c.sha, c.pr, v.reason))
}

func (r *coverageRun) proofChanges() []touch {
	var touches []touch
	for _, f := range r.published {
		if _, onChain := r.index[f.SHA]; !onChain || f.Boundary == boundaryUnproven {
			continue
		}
		v := r.judge(f)
		if v == (verdict{}) {
			continue
		}
		r.judged[f.SHA] = v
		if v != proofChanged {
			r.blame(changeOf(f), v)
		}
		if v == sourceRowMissing {
			continue
		}
		t := touch{shas: []string{f.SHA}, verdict: v}
		if f.Kind == kindMerge {
			t.times = []millis{*f.MergedAt}
		}
		touches = append(touches, t)
	}
	return touches
}

func (r *coverageRun) prior(c change) (storedFact, bool) {
	n, found := slices.BinarySearchFunc(r.published, c.sha, func(f storedFact, sha string) int { return cmp.Compare(f.SHA, sha) })
	if !found || changeOf(r.published[n]) != c || r.published[n].ProofRule != proofRule {
		return storedFact{}, false
	}
	return r.published[n], true
}

type span struct {
	first, end  int
	from, until millis
	anchor      string
	stop        string
	proven      string
	open        bool
}

func (r *coverageRun) retriable(i heldInterval) bool {
	_, onChain := r.index[i.Anchor]
	switch v := i.verdict(); {
	case i.found, v == proven, v == changeBoundaryUnknown, v == refLogGap && i.Anchor == "":
		return false
	case v == historyRewritten, v == refRecreated, v == refChanged, v == repositoryIDChanged:
		return i.ExtendedAt != nil && onChain
	}
	return true
}

func (r *coverageRun) spans(mine []heldInterval) []span {
	var spans []span
	for n := 0; n < len(mine); {
		if !r.retriable(mine[n]) {
			n++
			continue
		}
		s := span{first: n, from: mine[n].From, anchor: mine[n].Anchor}
		once := true
		for n < len(mine) && r.retriable(mine[n]) && (n == s.first || mine[n-1].Anchor != "" || mine[n].Anchor == "") {
			if once = once && mine[n].ExtendedAt != nil; once {
				s.proven = mine[n].Tip
			}
			n++
		}
		s.end, s.until = n, mine[n-1].Until
		if n < len(mine) {
			s.stop = mine[n].Anchor
		} else if s.until < r.settled {
			s.open, s.until = true, r.settled
		} else {
			break
		}
		spans = append(spans, s)
	}
	last := len(mine) - 1
	switch {
	case last < 0 && r.start < r.settled:
		spans = append(spans, span{from: r.start, until: r.settled, open: true})
	case last >= 0 && !r.retriable(mine[last]) && mine[last].Until < r.settled:
		spans = append(spans, span{first: last + 1, end: last + 1, from: mine[last].Until, until: r.settled, anchor: mine[last].Tip, open: true})
	}
	return spans
}

func (r *coverageRun) readRefLog(ctx context.Context, oldest span) (verdict, error) {
	if len(r.j.coverage.verified) == 0 {
		return refLogUnsupported, nil
	}
	entries, unread, err := r.j.github.refLog(ctx, r.stream.Repo, r.ref, func(read []refEntry) bool {
		return slices.ContainsFunc(read, func(e refEntry) bool { return oldest.startsAt(e) })
	})
	if err != nil || unread != (verdict{}) {
		return unread, err
	}
	slices.Reverse(entries)
	if n := lastEntry(entries, func(e refEntry) bool { return e.after == r.tip }); n >= 0 {
		entries = entries[:n+1]
	}
	r.log = entries
	return verdict{}, nil
}

func (s span) startsAt(e refEntry) bool {
	return stampOf(e.at) < s.from && (s.anchor == "" || e.after == s.anchor)
}

func lastEntry(entries []refEntry, match func(refEntry) bool) int {
	for n := len(entries) - 1; n >= 0; n-- {
		if match(entries[n]) {
			return n
		}
	}
	return -1
}

type update struct {
	first, last millis
	lo, hi      int
	tip         string
	verdict     verdict
	changes     []change
	waits       bool
}

func (r *coverageRun) walk(s span, old []heldInterval, walked map[string]change) []coverageInterval {
	unchanged := func() []coverageInterval {
		var intervals []coverageInterval
		for _, i := range old {
			intervals = append(intervals, i.coverageInterval)
		}
		return intervals
	}
	var updates []update
	begin, cursor, next := s.from, s.anchor, 0
	if s.anchor == "" {
		if len(r.log) == 0 {
			return []coverageInterval{r.interval(refLogGap, "", "", s.from, s.until)}
		}
		next = max(lastEntry(r.log, s.startsAt), 0)
		anchor := r.log[next]
		if !r.j.coverage.verified[anchor.kind] {
			return []coverageInterval{r.interval(refLogUnsupported, "", "", s.from, s.until)}
		}
		if at := stampOf(anchor.at); at >= begin {
			begin = at + 1
		}
		next, cursor = next+1, anchor.after
		for sha, pulls := range r.claims {
			if at, onChain := r.index[sha]; onChain && at <= r.index[cursor] {
				for _, p := range pulls {
					if at := stampOf(p.mergedAt); r.current(p) && at < r.settled {
						begin = max(begin, at+1)
					}
				}
			}
		}
	} else if n := lastEntry(r.log, s.startsAt); n >= 0 {
		next = n + 1
	} else if len(r.log) == 0 || r.log[0].before != s.anchor {
		updates, cursor, next = r.replay(s)
	}
	start := cmp.Or(s.anchor, cursor)
	if s.open && cursor != r.tip && (len(r.log) == 0 || r.log[len(r.log)-1].after != r.tip) {
		if s.anchor != "" && len(old) > 0 {
			return append(unchanged(), r.interval(refLogGap, old[len(old)-1].Tip, old[len(old)-1].Tip, old[len(old)-1].Until, s.until))
		}
		updates, next = []update{{first: begin, last: s.until - 1, tip: cursor, verdict: refLogGap}}, len(r.log)
	}
	known := begin
	for _, u := range updates {
		known = max(known, u.last+1)
	}
	for ; next < len(r.log); next++ {
		e := r.log[next]
		if !s.open && stampOf(e.at) >= s.until {
			break
		}
		joined := e.after == r.tip || next+1 < len(r.log) && r.log[next+1].before == e.after
		u := r.resolve(e, cursor, joined)
		if e.before != cursor {
			u.first = min(u.first, known)
		}
		updates, known, cursor = append(updates, u), max(known, u.last+1), e.after
	}
	updates, start = r.dropBefore(updates, start, begin)
	until := s.until
	if s.open {
		updates, until = settle(updates, until)
		if len(old) > 0 && until < old[len(old)-1].Until {
			return unchanged()
		}
	}
	var out []coverageInterval
	if begin > s.from && s.from < until {
		tip := start
		if begin > until {
			tip = ""
		}
		out = append(out, r.interval(refLogGap, "", tip, s.from, min(begin, until)))
	}
	if begin >= until {
		return out
	}
	if !s.open && (s.stop != "" && cursor != s.stop || slices.ContainsFunc(updates, func(u update) bool { return u.waits })) {
		return unchanged()
	}
	updates = r.placeStrays(updates, start, begin, until)
	for _, u := range updates {
		for _, c := range u.changes {
			walked[c.sha] = c
		}
	}
	return append(out, r.cut(updates, start, begin, until)...)
}

func (r *coverageRun) dropBefore(updates []update, start string, begin millis) ([]update, string) {
	early := func(c change) bool { return c.kind == kindMerge && c.at < begin }
	for len(updates) > 0 {
		u := &updates[0]
		if u.last >= begin && (u.verdict != verdict{} || len(u.changes) == 0 || slices.ContainsFunc(u.changes, func(c change) bool { return !early(c) })) {
			for len(u.changes) > 0 && early(u.changes[0]) && r.index[u.changes[0].sha] == u.lo+1 {
				start, u.lo, u.changes = u.changes[0].sha, u.lo+1, u.changes[1:]
			}
			break
		}
		start, updates = u.tip, updates[1:]
	}
	return updates, start
}

func settle(updates []update, until millis) ([]update, millis) {
	n := 0
	for n < len(updates) && updates[n].last < until && !updates[n].waits {
		n++
	}
	for _, u := range updates[n:] {
		until = min(until, u.first)
	}
	for n > 0 && updates[n-1].last >= until {
		n--
		until = min(until, updates[n].first)
	}
	return updates[:n], until
}

func (r *coverageRun) replay(s span) (updates []update, cursor string, next int) {
	from, anchored := r.index[s.anchor]
	to, known := r.index[s.proven]
	if !anchored || !known || to < from {
		return nil, s.anchor, 0
	}
	for n, e := range r.log {
		if at, onChain := r.index[e.before]; onChain && from <= at && at <= to {
			to, next = at, n
			break
		}
	}
	facts := map[string]change{}
	for _, f := range r.published {
		if f.Boundary != boundaryUnproven && r.agrees(f) {
			facts[f.FirstParent] = changeOf(f)
		}
	}
	last := s.from
	for at := from; at < to; {
		commit := r.chain[at+1]
		u := update{first: last, last: last, lo: at, hi: at + 1, tip: commit.sha}
		if c, published := facts[r.chain[at].sha]; published && r.index[c.sha] <= to {
			u.hi, u.tip, u.changes = r.index[c.sha], c.sha, []change{c}
			if c.kind == kindMerge {
				u.first, u.last = c.at, c.at
			}
			r.attachProofs(&u)
		} else if claims := r.claims[commit.sha]; slices.ContainsFunc(claims, r.current) {
			u.first, u.last, u.verdict = stampOf(claims[0].mergedAt), stampOf(claims[0].mergedAt), changeBoundaryUnknown
		} else if r.touched[commit.sha] {
			u.last, u.verdict = s.until-1, commitUnattributed
		}
		updates = append(updates, u)
		at, last = u.hi, max(last, u.last)
	}
	return updates, r.chain[to].sha, next
}

func (r *coverageRun) resolve(e refEntry, cursor string, joined bool) update {
	at := stampOf(e.at)
	u := update{first: at, last: at, tip: e.after}
	lo, before := r.index[e.before]
	hi, after := r.index[e.after]
	if e.before != cursor {
		lo, before = r.index[cursor]
	}
	forward := before && after && lo < hi
	if forward {
		u.lo, u.hi = lo, hi
	}
	commits := r.chain[u.lo+1 : u.hi+1]
	if !forward {
		commits = nil
	}
	shared, foreign, unnamed := false, false, 0
	for _, commit := range commits {
		claims := r.claims[commit.sha]
		for _, p := range claims {
			u.first, u.last = min(u.first, stampOf(p.mergedAt)), max(u.last, stampOf(p.mergedAt))
			foreign = foreign || !r.current(p)
		}
		shared = shared || len(claims) > 1
		if len(claims) == 0 {
			unnamed++
		}
	}
	disputed := slices.IndexFunc(r.disputes, func(d dispute) bool {
		return slices.ContainsFunc(commits, func(c chainCommit) bool { return c.sha == d.sha })
	})
	last := r.claims[e.after]
	switch {
	case e.before != cursor:
		u.verdict = refLogGap
	case e.kind == refCreated || e.kind == refDeleted:
		u.verdict = refRecreated
	case !r.j.coverage.verified[e.kind]:
		u.verdict = refLogUnsupported
	case !forward || e.kind == refForcePush:
		u.verdict = historyRewritten
	case disputed >= 0:
		u.verdict = r.disputes[disputed].verdict
	case shared:
		u.verdict = pullConflict
	case e.kind == refPullMerge && len(last) == 0:
		u.verdict = pullNotListed
	case e.kind == refPullMerge && !r.current(last[0]):
		u.verdict = pullConflict
	case e.kind == refPullMerge && unnamed < len(commits)-1:
		u.verdict = changeBoundaryUnknown
	case e.kind == refPullMerge:
		u.changes = []change{{kindMerge, boundaryRefUpdate, e.after, e.before, last[0].number, stampOf(last[0].mergedAt)}}
	case e.kind == refQueueMerge && unnamed == len(commits):
		u.verdict = pullNotListed
	case e.kind == refQueueMerge && foreign:
		u.verdict = pullConflict
	case e.kind == refQueueMerge && unnamed > 0:
		u.verdict = changeBoundaryUnknown
	case e.kind == refQueueMerge:
		for _, commit := range commits {
			p := r.claims[commit.sha][0]
			u.changes = append(u.changes, change{kindMerge, boundarySingleCommit, commit.sha, commit.parents[0], p.number, stampOf(p.mergedAt)})
		}
	case e.kind == refPush:
		u.changes, u.verdict = r.pushed(commits, joined)
	default:
		u.verdict = refLogUnsupported
	}
	r.attachProofs(&u)
	return u
}

func (r *coverageRun) pushed(commits []chainCommit, joined bool) ([]change, verdict) {
	var merges, direct []change
	unattributed := false
	for _, commit := range commits {
		claims := r.claims[commit.sha]
		switch {
		case slices.ContainsFunc(claims, r.current):
			if len(commit.parents) != 2 || commit.parents[1] != claims[0].head {
				return nil, changeBoundaryUnknown
			}
			merges = append(merges, change{kindMerge, boundaryMergeCommit, commit.sha, commit.parents[0], claims[0].number, stampOf(claims[0].mergedAt)})
		case !r.touched[commit.sha]:
		case len(claims) > 0 || !joined:
			unattributed = true
		default:
			direct = append(direct, change{kind: kindCommit, boundary: boundaryPush, sha: commit.sha, firstParent: commit.parents[0], at: commit.committedAt})
		}
	}
	if unattributed {
		return merges, commitUnattributed
	}
	return append(merges, direct...), verdict{}
}

func (r *coverageRun) attachProofs(u *update) {
	for _, c := range u.changes {
		if _, published := r.prior(c); published {
			if v := r.judged[c.sha]; v.state == proofsConflict.state {
				u.verdict = v
			}
			continue
		}
		_, _, v := r.result(r.id, c)
		if v == proofsReplicasDiffer && len(r.latest[commitID{r.id, c.sha}]) == 0 {
			v = sourceRowAwaited
		}
		switch v {
		case verdict{}:
		case sourceRowAwaited:
			u.waits = true
			slog.Warn("merge coverage: a merge's proof result is not on every replica yet; the walk stops before it",
				"project", r.stream.Project, "repository", r.stream.Repo, "commit", c.sha, "pull_request", c.pr)
		case sourceRowMissing:
			r.blame(c, v)
		default:
			u.verdict = v
			r.blame(c, v)
		}
	}
}

func (r *coverageRun) placeStrays(updates []update, start string, begin, until millis) []update {
	attached := func(sha string) bool {
		at, onChain := r.index[sha]
		return onChain && slices.ContainsFunc(updates, func(u update) bool { return u.lo < at && at <= u.hi })
	}
	var strays []dispute
	for _, d := range r.disputes {
		if begin <= d.at && d.at < until && !attached(d.sha) {
			strays = append(strays, d)
		}
	}
	for _, p := range r.pulls {
		if at := stampOf(p.mergedAt); r.current(p) && begin <= at && at < until && !attached(p.sha) {
			if _, onChain := r.index[p.sha]; onChain {
				strays = append(strays, dispute{p.sha, at, changeBoundaryUnknown})
			}
		}
	}
	slices.SortFunc(strays, func(a, b dispute) int { return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.sha, b.sha)) })
	for _, d := range strays {
		n := slices.IndexFunc(updates, func(u update) bool { return u.first > d.at })
		if n < 0 {
			n = len(updates)
		}
		tip := start
		if n > 0 {
			tip = updates[n-1].tip
		}
		updates = slices.Insert(updates, n, update{first: d.at, last: d.at, tip: tip, verdict: d.verdict})
	}
	return updates
}

type stretch struct {
	first, last millis
	tip         string
	verdict     verdict
}

func (s *stretch) take(next stretch) {
	s.first, s.last, s.tip = min(s.first, next.first), max(s.last, next.last), next.tip
	if s.verdict == (verdict{}) || s.verdict == changeBoundaryUnknown && next.verdict != (verdict{}) {
		s.verdict = next.verdict
	}
}

func stretchesOf(updates []update) []stretch {
	earliest := make([]millis, len(updates))
	for n := len(updates) - 1; n >= 0; n-- {
		earliest[n] = updates[n].first
		if n+1 < len(updates) {
			earliest[n] = min(earliest[n], earliest[n+1])
		}
	}
	var apart []stretch
	for n, u := range updates {
		next := stretch{u.first, u.last, u.tip, u.verdict}
		if n > 0 && apart[len(apart)-1].last >= earliest[n] {
			apart[len(apart)-1].take(next)
		} else {
			apart = append(apart, next)
		}
	}
	var stretches []stretch
	for n, next := range apart {
		if n > 0 && (next.verdict == verdict{}) == (stretches[len(stretches)-1].verdict == verdict{}) {
			stretches[len(stretches)-1].take(next)
		} else {
			stretches = append(stretches, next)
		}
	}
	return stretches
}

func (r *coverageRun) cut(updates []update, anchor string, begin, until millis) []coverageInterval {
	stretches := stretchesOf(updates)
	if len(stretches) == 0 {
		return []coverageInterval{r.interval(proven, anchor, anchor, begin, until)}
	}
	var intervals []coverageInterval
	for n, s := range stretches {
		v, end := s.verdict, until
		if v == (verdict{}) {
			v = proven
		}
		if n+1 < len(stretches) {
			if end = stretches[n+1].first; v == proven {
				end = s.last + 1
			}
		}
		if end = min(end, until); end > begin {
			intervals = append(intervals, r.interval(v, anchor, s.tip, begin, end))
			begin, anchor = end, s.tip
		} else if last := len(intervals) - 1; v != proven && last >= 0 {
			intervals[last] = r.interval(v, intervals[last].Anchor, s.tip, intervals[last].From, intervals[last].Until)
			anchor = s.tip
		}
	}
	return intervals
}

func (r *coverageRun) facts(mine []heldInterval, walked map[string]change) ([]coverageFactRow, []storedFact) {
	if len(mine) == 0 {
		return nil, nil
	}
	from, until := mine[0].From, mine[len(mine)-1].Until
	wanted := map[string]change{}
	for _, f := range r.published {
		if r.agrees(f) && (f.Kind == kindCommit || from <= *f.MergedAt && *f.MergedAt < until) {
			wanted[f.SHA] = changeOf(f)
		}
	}
	for sha, claims := range r.claims {
		p := claims[0]
		at := stampOf(p.mergedAt)
		if _, onChain := r.index[sha]; onChain && len(claims) == 1 && r.current(p) && from <= at && at < until && wanted[sha].sha == "" {
			wanted[sha] = change{kind: kindMerge, boundary: boundaryUnproven, sha: sha, pr: p.number, at: at}
		}
	}
	for sha, c := range walked {
		if c.kind == kindCommit || from <= c.at && c.at < until {
			wanted[sha] = c
		}
	}
	var fresh []coverageFactRow
	var kept []storedFact
	for _, c := range slices.SortedFunc(maps.Values(wanted), func(a, b change) int { return cmp.Compare(r.index[a.sha], r.index[b.sha]) }) {
		row := r.factOf(r.id, r.ref, c)
		if prior, published := r.prior(c); published && !row.replaces(prior, r.judged[c.sha]) {
			kept = append(kept, prior)
		} else {
			fresh = append(fresh, row)
		}
	}
	return fresh, kept
}

func (r *coverageRun) factOf(repositoryID uint64, ref string, c change) coverageFactRow {
	result, runAt := unknownResult, (*millis)(nil)
	if c.boundary != boundaryUnproven {
		result, runAt, _ = r.result(repositoryID, c)
	}
	row := coverageFactRow{Project: r.stream.Project, RepositoryID: repositoryID, Ref: ref, SHA: c.sha, FactID: uuid.NewString(), Version: r.version,
		Kind: c.kind, Boundary: c.boundary, FirstParent: c.firstParent, ProofRule: proofRule, SourceRunAt: runAt, Evidence: result.Evidence, Files: result.Files}
	if c.kind == kindMerge {
		row.PRState, row.PR, row.MergedAt = "matched", &c.pr, &c.at
	} else {
		row.PRState, row.CommittedAt = "direct", &c.at
	}
	return row
}
