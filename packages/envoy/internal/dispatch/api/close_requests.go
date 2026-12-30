package api

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type closeRequestKey struct{}

type closeRequest struct {
	*closeAnswers
	events  map[ciHeadKey]ciEventsRead
	records map[ciRecordKey]ciRecordAnswer
}

type closeAnswers struct {
	runs       map[ciHeadKey]ciListing
	merges     map[mergeRow]mergeRefresh
	pulls      map[[2]string]commitPullsAnswer
	holds      map[[3]string]delivery.HoldAnswer
	defaults   map[string]defaultBranchAnswer
	carried    delivery.BranchCarry
	branches   map[[3]string]*delivery.BranchComparison
	wholeReads []delivery.CIWholeRead
	flushed    int
}

type ciEventsRead struct {
	head cievents.Head
	err  error
}

type ciRecordKey struct {
	repo, sha, number string
}

type ciRecordAnswer struct {
	state cistore.State
	held  bool
	err   error
}

type commitPullsAnswer struct {
	pulls delivery.CommitPulls
	err   error
}

type mergeOutcome int

const (
	mergeLookupFailed mergeOutcome = iota + 1
	mergeUnstored
	mergeStored
)

type mergeRefresh struct {
	outcome mergeOutcome
	pulls   delivery.CommitPulls
}

func withCloseRequest(ctx context.Context) context.Context {
	if _, held := ctx.Value(closeRequestKey{}).(*closeAnswers); held {
		return ctx
	}
	return context.WithValue(ctx, closeRequestKey{}, &closeAnswers{})
}

func closeRequestOf(ctx context.Context) *closeRequest {
	answers, held := ctx.Value(closeRequestKey{}).(*closeAnswers)
	if !held {
		answers = &closeAnswers{}
	}
	return &closeRequest{closeAnswers: answers}
}

func keepAnswer[K comparable, V any](answers *map[K]V, key K, answer V) V {
	if *answers == nil {
		*answers = map[K]V{}
	}
	(*answers)[key] = answer
	return answer
}

func (r *closeRequest) keepPulls(repo, sha string, answer commitPullsAnswer) {
	keepAnswer(&r.pulls, [2]string{strings.ToLower(repo), sha}, answer)
}

func (r *closeRequest) pullsAt(repo, sha string) (commitPullsAnswer, bool) {
	answer, held := r.pulls[[2]string{strings.ToLower(repo), sha}]
	return answer, held
}

func (r *closeRequest) settledMerges() map[mergeRow]bool {
	settled := make(map[mergeRow]bool, len(r.merges))
	for row, refresh := range r.merges {
		if refresh.outcome != mergeUnstored {
			settled[row] = true
		}
	}
	return settled
}

func (r *closeRequest) ciAnswers() int {
	return len(r.runs) + len(r.events) + len(r.records)
}

func (r *closeRequest) wantWholeRead(read delivery.CIWholeRead) {
	if slices.ContainsFunc(r.pendingWholeReads(), func(held delivery.CIWholeRead) bool {
		return held.Number == read.Number && held.SHA == read.SHA && strings.EqualFold(held.Repo, read.Repo)
	}) {
		return
	}
	r.wholeReads = append(r.wholeReads, read)
}

func (r *closeRequest) pendingWholeReads() []delivery.CIWholeRead {
	return r.wholeReads[r.flushed:]
}

func (r *closeRequest) flushWholeReads(ctx context.Context, pool *store.Pool) error {
	pending := r.pendingWholeReads()
	if len(pending) == 0 {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := delivery.RequestCIWholeReads(ctx, tx, pending); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	r.flushed = len(r.wholeReads)
	return nil
}

type ciSource struct {
	q        queryer
	request  *closeRequest
	evidence cievents.Reader
	records  delivery.CIRecords
	asked    *closeKeySet
	requests bool
	view     *closeCI
	remote   *closeRemote
	misses   *closeMisses
	pending  missedCI
	missed   bool
}

func (s *server) ciSourceOf(q queryer, request *closeRequest) *ciSource {
	return &ciSource{q: q, request: request, evidence: s.deps.ciEvidence(), records: s.deps.CIRecords}
}

func (c *ciSource) captured() bool {
	return c.view != nil
}

func (c *ciSource) miss() error {
	if !c.missed && c.misses != nil {
		c.misses.ci = append(c.misses.ci, c.pending)
	}
	c.missed = true
	return errCloseFactMissing
}

func (c *ciSource) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	key := ciHeadKeyOf(repo, sha)
	if c.view != nil {
		head, held := c.view.records.Head(key.repo, key.commit)
		if !held {
			c.misses.keys.ciHead(key)
			return cievents.Head{}, errCloseFactMissing
		}
		return head, nil
	}
	c.asked.ciHead(key)
	if read, held := c.request.events[key]; held {
		return read.head, read.err
	}
	var read ciEventsRead
	read.head, read.err = c.evidence.Read(ctx, repo, sha)
	keepAnswer(&c.request.events, key, read)
	return read.head, read.err
}

func (c *ciSource) recordReader() delivery.CIRecords {
	if c.view != nil && !c.view.bucket || c.view == nil && c.records == nil {
		return nil
	}
	return c
}

func (c *ciSource) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	key := ciRecordKey{repo: strings.ToLower(owner + "/" + repo), sha: sha, number: number}
	if c.view != nil {
		answer, held := c.remote.records[key]
		if !held {
			return cistore.State{}, false, c.miss()
		}
		return answer.state, answer.held, answer.err
	}
	if answer, held := c.request.records[key]; held {
		return answer.state, answer.held, answer.err
	}
	var answer ciRecordAnswer
	answer.state, answer.held, answer.err = c.records.Head(ctx, owner, repo, number, sha)
	keepAnswer(&c.request.records, key, answer)
	return answer.state, answer.held, answer.err
}

func (c *ciSource) listing(key ciHeadKey) (ciListing, bool) {
	if c.view != nil {
		listing, held := c.remote.runs[key]
		return listing, held
	}
	listing, held := c.request.runs[key]
	return listing, held
}

func (c *ciSource) lineWordsAndServing(ctx context.Context, s *server) (lineWords, bool, error) {
	if c.view != nil {
		return c.view.words, c.view.event, nil
	}
	return s.readLineWordsAndCIServing(ctx, c.q)
}

func (c *ciSource) checkMaps(ctx context.Context, repos []string) (map[string]cichecks.Map, error) {
	if c.view == nil {
		for _, repo := range repos {
			c.asked.ciRepo(repo)
		}
		return cichecks.ReadHeads(ctx, c.q, repos)
	}
	held := make(map[string]cichecks.Map, len(repos))
	for _, repo := range repos {
		key := strings.ToLower(repo)
		if !c.view.mapRepos[key] {
			c.misses.keys.ciRepo(key)
			return nil, errCloseFactMissing
		}
		if read, mapped := c.view.maps[key]; mapped {
			held[key] = read
		}
	}
	return held, nil
}

func (c *ciSource) subjects(ctx context.Context, heads []delivery.AttributedHead) ([]checkStateSubject, error) {
	pulls := checkStateOpenPulls(heads)
	if c.view == nil {
		for _, pull := range pulls {
			c.asked.ciPull(pull)
		}
		formers, err := readFormerHeads(ctx, c.q, pulls)
		if err != nil {
			return nil, err
		}
		return checkStateSubjectsOf(heads, formers), nil
	}
	var formers []checkStateFormer
	for _, pull := range pulls {
		held, read := c.view.formers[pull]
		if !read {
			c.misses.keys.ciPull(pull)
			return nil, errCloseFactMissing
		}
		formers = append(formers, held...)
	}
	slices.SortStableFunc(formers, func(a, b checkStateFormer) int {
		return cmp.Or(strings.Compare(a.pull.repo, b.pull.repo), cmp.Compare(a.pull.number, b.pull.number), strings.Compare(a.head, b.head))
	})
	return checkStateSubjectsOf(heads, formers), nil
}

func (c *ciSource) fallbackMarks(ctx context.Context, asks []ciFallbackAsk) (map[ciFallbackAsk][]ciFallbackMark, error) {
	if c.view == nil {
		for _, ask := range asks {
			c.asked.ciAsk(ask)
		}
		return readFallbackMarks(ctx, c.q, asks)
	}
	marks := make(map[ciFallbackAsk][]ciFallbackMark, len(asks))
	for _, ask := range asks {
		held, read := c.view.marks[ask]
		if !read {
			c.misses.keys.ciAsk(ask)
			return nil, errCloseFactMissing
		}
		marks[ask] = held
	}
	return marks, nil
}
