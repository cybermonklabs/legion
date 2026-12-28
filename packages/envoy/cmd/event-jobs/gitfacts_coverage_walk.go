package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"

	"github.com/google/uuid"
)

const (
	kindMerge  = "merge"
	kindCommit = "commit"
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
			continue
		}
		published[*f.PR] = true
		p := r.pulls[*f.PR]
		switch {
		case !r.current(p):
			touches = append(touches, touch{[]millis{*f.MergedAt}, []string{f.SHA}, mergeMissing})
		case p.sha != f.SHA || stampOf(p.mergedAt) != *f.MergedAt:
			touches = append(touches, touch{[]millis{*f.MergedAt, stampOf(p.mergedAt)}, []string{f.SHA, p.sha}, mergeChanged})
		}
	}
	for _, p := range r.pulls {
		if r.current(p) && !published[p.number] {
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
			if r.touched[commit.sha] && !covered[commit.sha] {
				touches = append(touches, touch{nil, []string{commit.sha}, lateMerge})
			}
		}
	}
	return touches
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

func (r *coverageRun) readProofs(ctx context.Context) error {
	answers, err := r.j.coverage.store.proofs(ctx, r.names)
	if err != nil {
		return err
	}
	latest, err := r.j.coverage.store.latest(ctx, r.stream.Project, r.id)
	if err != nil {
		return fmt.Errorf("read the latest published results: %w", err)
	}
	r.latest = map[string][]publishedResult{}
	for _, last := range latest {
		r.latest[last.SHA] = append(r.latest[last.SHA], last)
	}
	r.sourcedTo = -1
	for _, rows := range answers {
		byCommit := map[string][]proofSource{}
		for _, name := range r.names {
			named := map[string][]proofSource{}
			for _, row := range rows {
				if at, onChain := r.index[row.SHA]; onChain && row.Repo == name && byCommit[row.SHA] == nil {
					row.Repo = ""
					named[row.SHA] = append(named[row.SHA], row.sorted())
					r.sourcedTo = max(r.sourcedTo, at)
				}
			}
			for sha, found := range named {
				byCommit[sha] = found
			}
		}
		r.sources = append(r.sources, byCommit)
	}
	return nil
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
	other.RunAt = s.RunAt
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

func (r *coverageRun) source(sha, firstParent string) (proofResult, *millis, verdict) {
	var found *proofSource
	missing, differ, unsupported := 0, false, false
	for _, answers := range r.sources {
		rows := answers[sha]
		if len(rows) == 0 {
			missing++
			continue
		}
		for _, row := range rows[1:] {
			if !row.same(rows[0]) {
				return unknownResult, nil, proofsConflict
			}
		}
		row := rows[0]
		unsupported = unsupported || !row.v5()
		if found == nil {
			found = &row
			continue
		}
		differ = differ || !row.same(*found)
		found.RunAt = max(found.RunAt, row.RunAt)
	}
	switch {
	case found == nil && r.index[sha] < r.sourcedTo:
		return unknownResult, nil, sourceRowMissing
	case found == nil:
		return unknownResult, nil, sourceRowAwaited
	case unsupported:
		return unknownResult, nil, proofsUnsupported
	case missing > 0 || differ:
		return unknownResult, nil, proofsReplicasDiffer
	case found.RepositoryID == nil || *found.RepositoryID != r.id || found.FirstParent != firstParent:
		return unknownResult, nil, verdict{}
	}
	return found.proofResult, &found.RunAt, verdict{}
}

func (r *coverageRun) result(c change) (proofResult, *millis, verdict) {
	result, runAt, v := r.source(c.sha, c.firstParent)
	if runAt == nil {
		return result, nil, v
	}
	for _, last := range r.latest[c.sha] {
		if *runAt < last.RunAt || *runAt == last.RunAt && !reflect.DeepEqual(last, publishedResult{c.sha, *runAt, c.firstParent, proofRule, result}) {
			return unknownResult, nil, proofsConflict
		}
	}
	return result, runAt, v
}

func (r *coverageRun) judge(f storedFact) verdict {
	result, runAt, v := r.source(f.SHA, f.FirstParent)
	if f.SourceRunAt == nil {
		result, runAt, v = r.result(changeOf(f))
	}
	switch {
	case v == sourceRowMissing && f.SourceRunAt == nil && f.ProofRule == proofRule:
		return v
	case v.state != "":
		return v
	case f.ProofRule == proofRule && (runAt == nil) == (f.SourceRunAt == nil) && reflect.DeepEqual(result, proofResult{f.Evidence, f.Files}):
		return verdict{}
	case f.SourceRunAt != nil && (runAt == nil || *runAt <= *f.SourceRunAt):
		return proofsConflict
	}
	return proofChanged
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
	start := cursor
	if s.open && cursor != r.tip && (len(r.log) == 0 || r.log[len(r.log)-1].after != r.tip) {
		if s.anchor != "" && len(old) > 0 {
			return append(unchanged(), r.interval(refLogGap, old[len(old)-1].Tip, old[len(old)-1].Tip, old[len(old)-1].Until, s.until))
		}
		updates, next = []update{{first: begin, last: s.until - 1, tip: cursor, verdict: refLogGap}}, len(r.log)
	}
	for ; next < len(r.log); next++ {
		e := r.log[next]
		if !s.open && stampOf(e.at) >= s.until {
			break
		}
		joined := e.after == r.tip || next+1 < len(r.log) && r.log[next+1].before == e.after
		updates = append(updates, r.resolve(e, cursor, joined))
		cursor = e.after
	}
	until := s.until
	if s.open {
		updates, until = settle(updates, until)
		if len(old) > 0 && until < old[len(old)-1].Until {
			return unchanged()
		}
	}
	var out []coverageInterval
	if begin > s.from && s.from < until {
		out = append(out, r.interval(refLogGap, "", start, s.from, min(begin, until)))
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
		switch _, _, v := r.result(c); v {
		case verdict{}:
		case proofsReplicasDiffer, sourceRowAwaited:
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
		result, runAt := unknownResult, (*millis)(nil)
		if c.boundary != boundaryUnproven {
			result, runAt, _ = r.result(c)
		}
		if prior, published := r.prior(c); published && r.judged[c.sha] != proofChanged {
			if later := r.judged[c.sha] == (verdict{}) && runAt != nil && *runAt > *prior.SourceRunAt; !later {
				kept = append(kept, prior)
				continue
			}
		}
		row := coverageFactRow{Project: r.stream.Project, RepositoryID: r.id, Ref: r.ref, SHA: c.sha, FactID: uuid.NewString(), Version: r.version,
			Kind: c.kind, Boundary: c.boundary, FirstParent: c.firstParent, ProofRule: proofRule, SourceRunAt: runAt, Evidence: result.Evidence, Files: result.Files}
		if c.kind == kindMerge {
			row.PRState, row.PR, row.MergedAt = "matched", &c.pr, &c.at
		} else {
			row.PRState, row.CommittedAt = "direct", &c.at
		}
		fresh = append(fresh, row)
	}
	return fresh, kept
}
