package api

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cistore"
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
	refreshed  map[mergeRow]bool
	pulls      map[[2]string]commitPullsAnswer
	predicates map[[2]string]predicateAnswer
	holds      map[[3]string]delivery.HoldAnswer
	defaults   map[string]defaultBranchAnswer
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

func (r *closeRequest) keepPredicate(repo, sha string, answer predicateAnswer) predicateAnswer {
	return keepAnswer(&r.predicates, [2]string{strings.ToLower(repo), sha}, answer)
}

func (r *closeRequest) predicateOf(repo, sha string) (predicateAnswer, bool) {
	if r == nil {
		return predicateAnswer{}, false
	}
	answer, held := r.predicates[[2]string{strings.ToLower(repo), sha}]
	return answer, held
}

func (r *closeRequest) keepPulls(repo, sha string, answer commitPullsAnswer) {
	keepAnswer(&r.pulls, [2]string{strings.ToLower(repo), sha}, answer)
}

func (r *closeRequest) pullsAt(repo, sha string) (commitPullsAnswer, bool) {
	answer, held := r.pulls[[2]string{strings.ToLower(repo), sha}]
	return answer, held
}

func (r *closeRequest) firstRefresh(row mergeRow) bool {
	if r.refreshed[row] {
		return false
	}
	keepAnswer(&r.refreshed, row, true)
	return true
}

func (r *closeRequest) refreshedRow(row mergeRow) bool {
	return r != nil && r.refreshed[row]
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
	stored   bool
	requests bool
	missed   bool
}

func (s *server) ciSourceOf(q queryer, request *closeRequest) *ciSource {
	return &ciSource{q: q, request: request, evidence: s.deps.ciEvidence(), records: s.deps.CIRecords}
}

func (c *ciSource) miss() error {
	c.missed = true
	return errCloseFactMissing
}

func (c *ciSource) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	key := ciHeadKeyOf(repo, sha)
	if read, held := c.request.events[key]; held {
		return read.head, read.err
	}
	if c.stored {
		return cievents.Head{}, c.miss()
	}
	var read ciEventsRead
	read.head, read.err = c.evidence.Read(ctx, repo, sha)
	keepAnswer(&c.request.events, key, read)
	return read.head, read.err
}

func (c *ciSource) recordReader() delivery.CIRecords {
	if c.records == nil {
		return nil
	}
	return c
}

func (c *ciSource) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	key := ciRecordKey{repo: strings.ToLower(owner + "/" + repo), sha: sha, number: number}
	if answer, held := c.request.records[key]; held {
		return answer.state, answer.held, answer.err
	}
	if c.stored {
		return cistore.State{}, false, c.miss()
	}
	var answer ciRecordAnswer
	answer.state, answer.held, answer.err = c.records.Head(ctx, owner, repo, number, sha)
	keepAnswer(&c.request.records, key, answer)
	return answer.state, answer.held, answer.err
}
