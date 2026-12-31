package core

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type closeRequestKey struct{}

type closeIssueKey struct{}

type closeRequest struct {
	*closeShared
	*closeAnswers
	events  map[ciHeadKey]ciEventsRead
	records map[ciRecordKey]ciRecordAnswer
}

type closeShared struct {
	answers      map[string]*closeAnswers
	wholeReads   []delivery.CIWholeRead
	flushed      int
	fenced       map[string]bool
	applied      map[mergeRow]bool
	storedShared bool
	unread       map[string]bool
}

type closeAnswers struct {
	schema    pmdoc.Schema
	runs      map[ciHeadKey]ciListing
	merges    map[mergeRow]mergeRefresh
	pulls     map[[2]string]commitPullsAnswer
	messages  delivery.CommitMessageReads
	holds     map[[3]string]delivery.HoldAnswer
	carried   delivery.BranchCarry
	defaults  map[string]defaultBranchAnswer
	branches  map[[3]string]*delivery.BranchComparison
	exact     map[[3]string]delivery.BranchAnswer
	confirmed map[[3]string]bool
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

// WithCloseRequest gives the check reads under ctx one set of GitHub answers for each issue, so that
// a close repeated after a schema install asks GitHub again only for an answer that was not whole.
// No issue takes the answers of another one: no decision over the stored facts asks for each of them
// again.
func WithCloseRequest(ctx context.Context, fenced ...string) context.Context {
	shared, held := ctx.Value(closeRequestKey{}).(*closeShared)
	if !held {
		shared = &closeShared{}
		ctx = context.WithValue(ctx, closeRequestKey{}, shared)
	}
	for _, issue := range fenced {
		keepAnswer(&shared.fenced, issue, true)
	}
	return ctx
}

func withCloseOf(ctx context.Context, issue string) context.Context {
	return context.WithValue(ctx, closeIssueKey{}, issue)
}

func closeSharedOf(ctx context.Context) *closeShared {
	if shared, held := ctx.Value(closeRequestKey{}).(*closeShared); held {
		return shared
	}
	return &closeShared{}
}

func closeRequestOf(ctx context.Context) *closeRequest {
	shared := closeSharedOf(ctx)
	issue, _ := ctx.Value(closeIssueKey{}).(string)
	return &closeRequest{closeShared: shared, closeAnswers: shared.answersOf(issue)}
}

func (c *closeShared) answersOf(issue string) *closeAnswers {
	if answers, held := c.answers[issue]; held {
		return answers
	}
	return keepAnswer(&c.answers, issue, &closeAnswers{})
}

func keepAnswer[K comparable, V any](answers *map[K]V, key K, answer V) V {
	if *answers == nil {
		*answers = map[K]V{}
	}
	(*answers)[key] = answer
	return answer
}

// ForgetFailedCloseLookups drops, for each issue of the request, each GitHub answer that was not
// whole and each merged pull request that the request read and stored, so that the attempt after a
// stale one asks again for what storage does not hold. It also drops what startAttempt drops. Every
// other answer GitHub gave stays.
func ForgetFailedCloseLookups(ctx context.Context) {
	for _, answers := range closeSharedOf(ctx).answers {
		answers.forgetStale()
	}
}

// ForgetFailedCloseLookupsOf does what ForgetFailedCloseLookups does for one issue, whose checks a state
// write reads again because its Verification document changed.
func ForgetFailedCloseLookupsOf(ctx context.Context, issue string) {
	closeSharedOf(ctx).answersOf(issue).forgetStale()
}

// ForgetCloseLookups drops every answer of the request, so that the attempt of a dry run after a
// stale one asks GitHub again for all of it: a dry run stores none of its answers, and an older one
// would hide what storage learned since.
func ForgetCloseLookups(ctx context.Context) {
	*closeSharedOf(ctx) = closeShared{}
}

func (a *closeAnswers) forgetStale() {
	a.startAttempt()
	a.forgetFailures()
	maps.DeleteFunc(a.merges, func(_ mergeRow, refresh mergeRefresh) bool { return refresh.outcome == mergeStored })
}

// startAttempt drops the answers that a confirmation compares with a newer one, which would make
// each later attempt stale again, the default branches of a read-only read, which no confirmation
// compares, the check runs, which can turn while an attempt runs, and the commit lists, which hold
// failed reads too.
func (a *closeAnswers) startAttempt() {
	a.defaults, a.exact, a.confirmed, a.runs = nil, nil, nil, nil
	a.messages, a.carried = delivery.CommitMessageReads{}, delivery.BranchCarry{}
}

// readUnder starts a check read of the issue under schema. A read that repeats one that a schema
// install overtook asks GitHub again for each answer that was not whole, and for nothing else.
func (a *closeAnswers) readUnder(schema pmdoc.Schema) {
	if a.schema != schema {
		a.forgetFailures()
	}
	a.schema = schema
}

func (a *closeAnswers) forgetFailures() {
	a.messages = delivery.CommitMessageReads{}
	a.carried.ForgetUnread()
	maps.DeleteFunc(a.defaults, func(_ string, answer defaultBranchAnswer) bool { return answer.read != delivery.RepositoryReadable })
	maps.DeleteFunc(a.confirmed, func(key [3]string, _ bool) bool { return a.exact[key] == delivery.BranchUnknown })
	maps.DeleteFunc(a.exact, func(_ [3]string, answer delivery.BranchAnswer) bool { return answer == delivery.BranchUnknown })
	maps.DeleteFunc(a.pulls, func(_ [2]string, answer commitPullsAnswer) bool {
		return answer.err != nil || lacksACommitList(answer.pulls)
	})
	maps.DeleteFunc(a.merges, func(_ mergeRow, refresh mergeRefresh) bool {
		return refresh.outcome == mergeLookupFailed || refresh.outcome == mergeUnstored && lacksACommitList(refresh.pulls)
	})
	maps.DeleteFunc(a.holds, func(_ [3]string, answer delivery.HoldAnswer) bool { return answer == delivery.HoldUnknown })
	maps.DeleteFunc(a.branches, func(_ [3]string, compared *delivery.BranchComparison) bool { return compared.Failed() })
	maps.DeleteFunc(a.runs, func(_ ciHeadKey, listing ciListing) bool { return listing.err != nil })
}

func lacksACommitList(pulls delivery.CommitPulls) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool { return !head.AttributionComplete })
}

func (r *closeRequest) keepPulls(repo, sha string, answer commitPullsAnswer) {
	keepAnswer(&r.pulls, [2]string{strings.ToLower(repo), sha}, answer)
}

func (r *closeRequest) pullsAt(repo, sha string) (commitPullsAnswer, bool) {
	answer, held := r.pulls[[2]string{strings.ToLower(repo), sha}]
	return answer, held
}

func (r *closeRequest) mergeOutcomes() (map[mergeRow]bool, map[mergeRow]bool) {
	settled := make(map[mergeRow]bool, len(r.merges))
	var unstored map[mergeRow]bool
	for row, refresh := range r.merges {
		if refresh.outcome == mergeUnstored {
			keepAnswer(&unstored, row, true)
		} else {
			settled[row] = true
		}
	}
	return settled, unstored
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

type ciPolicy struct {
	dispatch cievents.DispatchChecks
	bucket   bool
}

type ciSource interface {
	eventHeads(context.Context, []cievents.HeadRef) []ciEventsRead
	recordReader() delivery.CIRecords
	listings(context.Context, []delivery.NewestHead, map[ciHeadKey]bool) []ciListing
	lineWordsAndServing(context.Context) (LineWords, bool, error)
	checkMaps(context.Context, []string) (map[string]cichecks.Map, error)
	subjects(context.Context, []delivery.AttributedHead) ([]CheckStateSubject, error)
	fallbackMarks(context.Context, []ciFallbackAsk) (map[ciFallbackAsk][]ciFallbackMark, error)
	policy() ciPolicy
	wantWholeRead(delivery.CIWholeRead)
	noteHeads(context.Context, accesslog.CIHeads)
	noteCannotDecide(string, ...any)
}

type liveCISource struct {
	server   *Server
	q        Queryer
	request  *closeRequest
	evidence cievents.HeadsReader
	records  delivery.CIRecords
	asked    *closeKeySet
	requests bool
	facts    *liveFacts
}

func (s *Server) ciSourceOf(q Queryer, request *closeRequest) *liveCISource {
	return &liveCISource{server: s, q: q, request: request, evidence: s.Deps.CiEvidence(), records: s.Deps.CIRecords}
}

func (c *liveCISource) policy() ciPolicy {
	return ciPolicy{dispatch: c.server.Deps.DispatchChecks, bucket: c.records != nil}
}

func (*viewCISource) noteHeads(context.Context, accesslog.CIHeads) {}

func (c *liveCISource) noteHeads(ctx context.Context, counts accesslog.CIHeads) {
	accesslog.NoteCIHeads(ctx, counts)
}

func (c *liveCISource) noteCannotDecide(message string, args ...any) {
	c.server.Log().Info(message, args...)
}

func (*viewCISource) noteCannotDecide(string, ...any) {}

func (c *liveCISource) wantWholeRead(read delivery.CIWholeRead) {
	if c.requests {
		c.request.wantWholeRead(read)
	}
}

func (*viewCISource) wantWholeRead(delivery.CIWholeRead) {}

func (c *liveCISource) eventHeads(ctx context.Context, asks []cievents.HeadRef) []ciEventsRead {
	reads := make([]ciEventsRead, len(asks))
	var fetch []int
	var refs []cievents.HeadRef
	for index, ask := range asks {
		key := ciHeadKeyOf(ask.Repo, ask.SHA)
		c.asked.ciHead(key)
		if read, held := c.request.events[key]; held {
			reads[index] = read
			continue
		}
		fetch, refs = append(fetch, index), append(refs, ask)
	}
	if len(fetch) == 0 {
		return reads
	}
	heads, err := c.evidence.ReadHeads(ctx, refs)
	for i, index := range fetch {
		read := ciEventsRead{err: err}
		if err == nil {
			read.head = heads[i]
		}
		c.facts.unread(ctx, "Dispatch's CI record of a commit", err, "repo", strings.ToLower(refs[i].Repo), "commit", refs[i].SHA)
		reads[index] = keepAnswer(&c.request.events, ciHeadKeyOf(refs[i].Repo, refs[i].SHA), read)
	}
	return reads
}

func (c *liveCISource) recordReader() delivery.CIRecords {
	if c.records == nil {
		return nil
	}
	return c
}

func (c *liveCISource) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	key := ciRecordKey{repo: strings.ToLower(owner + "/" + repo), sha: sha, number: number}
	if answer, held := c.request.records[key]; held {
		return answer.state, answer.held, answer.err
	}
	var answer ciRecordAnswer
	answer.state, answer.held, answer.err = c.records.Head(ctx, owner, repo, number, sha)
	c.facts.unread(ctx, "the listener's CI record of a pull request", answer.err, "repo", key.repo, "number", number, "commit", sha)
	keepAnswer(&c.request.records, key, answer)
	return answer.state, answer.held, answer.err
}

func (c *liveCISource) listings(ctx context.Context, heads []delivery.NewestHead, wanted map[ciHeadKey]bool) []ciListing {
	listings := make([]ciListing, len(heads))
	var fetch []int
	for index, head := range heads {
		key := ciHeadKeyOf(head.Repo, head.HeadSHA)
		if !wanted[key] {
			continue
		}
		if listing, held := c.request.runs[key]; held {
			listings[index] = listing
		} else {
			fetch = append(fetch, index)
		}
	}
	if len(fetch) > 0 {
		c.server.readCIHeads(ctx, heads, fetch, listings)
	}
	for _, index := range fetch {
		key := ciHeadKeyOf(heads[index].Repo, heads[index].HeadSHA)
		keepAnswer(&c.request.runs, key, listings[index])
		c.facts.unread(ctx, "the check runs of a commit", listings[index].err, "repo", key.repo, "commit", key.commit)
	}
	return listings
}

func (c *liveCISource) lineWordsAndServing(ctx context.Context) (LineWords, bool, error) {
	return c.server.readLineWordsAndCIServing(ctx, c.q)
}

func (c *liveCISource) checkMaps(ctx context.Context, repos []string) (map[string]cichecks.Map, error) {
	for _, repo := range repos {
		c.asked.ciRepo(repo)
	}
	held, err := cichecks.ReadHeads(ctx, c.q, repos)
	c.facts.unread(ctx, "the CI checks maps of repositories", err, "repo", strings.Join(repos, " "))
	return held, err
}

func (c *liveCISource) subjects(ctx context.Context, heads []delivery.AttributedHead) ([]CheckStateSubject, error) {
	pulls := checkStateOpenPulls(heads)
	for _, pull := range pulls {
		c.asked.ciPull(pull)
	}
	formers, err := readFormerHeads(ctx, c.q, pulls)
	if err != nil {
		return nil, err
	}
	return checkStateSubjectsOf(heads, formers), nil
}

func (c *liveCISource) fallbackMarks(ctx context.Context, asks []ciFallbackAsk) (map[ciFallbackAsk][]ciFallbackMark, error) {
	for _, ask := range asks {
		c.asked.ciAsk(ask)
	}
	return readFallbackMarks(ctx, c.q, asks)
}

type viewCISource struct {
	view    *closeCI
	remote  *closeRemote
	misses  *closeMisses
	pending missedCI
	missed  bool
}

func (c *viewCISource) policy() ciPolicy {
	return ciPolicy{dispatch: c.view.dispatch, bucket: c.view.bucket}
}

func (c *viewCISource) miss() error {
	if !c.missed && c.misses != nil {
		c.misses.ci = append(c.misses.ci, c.pending)
	}
	c.missed = true
	return errCloseFactMissing
}

func (c *viewCISource) eventHeads(_ context.Context, asks []cievents.HeadRef) []ciEventsRead {
	reads := make([]ciEventsRead, len(asks))
	for index, ask := range asks {
		key := ciHeadKeyOf(ask.Repo, ask.SHA)
		head, held := c.view.records.Head(key.repo, key.commit)
		if !held {
			c.misses.keys.ciHead(key)
			reads[index].err = errCloseFactMissing
			continue
		}
		reads[index].head = head
	}
	return reads
}

func (c *viewCISource) recordReader() delivery.CIRecords {
	if !c.view.bucket {
		return nil
	}
	return c
}

func (c *viewCISource) Head(_ context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	key := ciRecordKey{repo: strings.ToLower(owner + "/" + repo), sha: sha, number: number}
	answer, held := c.remote.records[key]
	if !held {
		return cistore.State{}, false, c.miss()
	}
	return answer.state, answer.held, answer.err
}

func (c *viewCISource) listings(_ context.Context, heads []delivery.NewestHead, wanted map[ciHeadKey]bool) []ciListing {
	listings := make([]ciListing, len(heads))
	for index, head := range heads {
		key := ciHeadKeyOf(head.Repo, head.HeadSHA)
		if !wanted[key] {
			continue
		}
		listing, held := c.remote.runs[key]
		if !held {
			listing.err = c.miss()
		}
		listings[index] = listing
	}
	return listings
}

func (c *viewCISource) lineWordsAndServing(context.Context) (LineWords, bool, error) {
	return c.view.words, c.view.event, nil
}

func (c *viewCISource) checkMaps(_ context.Context, repos []string) (map[string]cichecks.Map, error) {
	for _, repo := range repos {
		key := strings.ToLower(repo)
		if !c.view.mapRepos[key] {
			c.misses.keys.ciRepo(key)
			return nil, errCloseFactMissing
		}
	}
	return cichecks.DecodeHeadsFor(c.view.maps, repos)
}

func (c *viewCISource) subjects(_ context.Context, heads []delivery.AttributedHead) ([]CheckStateSubject, error) {
	pulls := checkStateOpenPulls(heads)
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

func (c *viewCISource) fallbackMarks(_ context.Context, asks []ciFallbackAsk) (map[ciFallbackAsk][]ciFallbackMark, error) {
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
