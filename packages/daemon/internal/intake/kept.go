package intake

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type StreamPoint struct {
	Created time.Time
	Seq     uint64
}

func (p StreamPoint) Known() bool { return p.Seq > 0 }

func (p StreamPoint) Before(q StreamPoint) bool { return p.compare(q) < 0 }

func (p StreamPoint) compare(q StreamPoint) int {
	return cmp.Or(p.Created.Truncate(time.Microsecond).Compare(q.Created.Truncate(time.Microsecond)), cmp.Compare(p.Seq, q.Seq))
}

func keptPoint(row record.KeptPullRequestFact) StreamPoint {
	return StreamPoint{Created: row.StreamCreated, Seq: row.StreamSeq}
}

type streamMessageKey struct{}

type streamMessage struct {
	project string
	point   StreamPoint
	renames ghrepo.Renames
	at      time.Time
	message func() record.IntakeMessage
}

func withStreamMessage(ctx context.Context, m streamMessage) context.Context {
	return context.WithValue(ctx, streamMessageKey{}, m)
}

func streamMessageOf(ctx context.Context) (streamMessage, bool) {
	m, ok := ctx.Value(streamMessageKey{}).(streamMessage)
	return m, ok && m.point.Known()
}

type unresolvedReviewKey struct{}

var errWaitForRecording = errors.New("the fact's pull request was recorded after the consumer read it unrecorded")

func recordingWait(why string) error {
	return &RetryLater{After: time.Second, Waiting: true, Err: fmt.Errorf("%w: %s", errWaitForRecording, why)}
}

func waitsForRecording(err error) bool {
	return errors.Is(err, errWaitForRecording) || errors.Is(err, errKeptReviewUnresolved)
}

const keptReviewAttempts = 3

var errKeptReviewUnresolved = errors.New("a review was kept for the pull request after the recorder read its kept reviews")

type KeptReviewHold struct {
	PullRequest     PullRequestLink
	Source, EventID string
	Err             error
	names           []string
	rowID           int64
}

func (e *KeptReviewHold) readFailed() bool {
	return e.Err != nil
}

func (e *KeptReviewHold) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("the review %s/%s kept for %s#%d could not be read before its recording: %v", e.Source, e.EventID, e.PullRequest.Repo,
			e.PullRequest.Number, e.Err)
	}
	return fmt.Sprintf("%v: %s/%s of %s#%d", errKeptReviewUnresolved, e.Source, e.EventID, e.PullRequest.Repo, e.PullRequest.Number)
}

func (e *KeptReviewHold) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}
	return errKeptReviewUnresolved
}

type ReviewGone struct {
	Status int
	Err    error
}

func (e *ReviewGone) Error() string {
	return fmt.Sprintf("GitHub answered %d, so the review is gone: %v", e.Status, e.Err)
}

func (e *ReviewGone) Unwrap() error { return e.Err }

func keptReviewRetry(err error) error {
	return &RetryLater{After: time.Second, Waiting: true, Err: err}
}

func BootWithout(booted DaemonBooted, held *KeptReviewHold) (DaemonBooted, bool) {
	if booted.Links == nil {
		return booted, false
	}
	names := held.names
	if len(names) == 0 {
		names = []string{held.PullRequest.Repo}
	}
	reads := slices.DeleteFunc(slices.Clone(booted.Links.Reads), func(read PullRequestLinkReadDone) bool {
		return read.Number == held.PullRequest.Number && slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, read.Repo) })
	})
	if len(reads) == len(booted.Links.Reads) {
		return booted, false
	}
	links := *booted.Links
	links.Reads = reads
	booted.Links = &links
	return booted, true
}

const (
	keptSynchronize = "synchronize"
	keptClosed      = "closed"
	keptMerged      = "merged"
	keptDequeued    = "dequeued"
	keptReview      = "review"
	keptChecks      = "checks"
)

var stateKinds = []string{keptSynchronize, keptClosed, keptMerged}

func keptKindOf(fact Fact) (kind, repo string, number int, ok bool) {
	switch f := fact.(type) {
	case PullRequestSynchronized:
		return keptSynchronize, f.Repo, f.Number, true
	case PullRequestClosed:
		return keptClosed, f.Repo, f.Number, true
	case PullRequestMerged:
		return keptMerged, f.Repo, f.Number, true
	case PullRequestDequeued:
		return keptDequeued, f.Repo, f.Number, true
	case PullRequestReview:
		return keptReview, f.Repo, f.Number, true
	case PullRequestChecks:
		return keptChecks, f.Repo, f.Number, true
	}
	return "", "", 0, false
}

func decodeKept(kind string, raw []byte) (Fact, error) {
	var fact Fact
	var err error
	switch kind {
	case keptSynchronize:
		fact, err = decodeKeptAs[PullRequestSynchronized](raw)
	case keptClosed:
		fact, err = decodeKeptAs[PullRequestClosed](raw)
	case keptMerged:
		fact, err = decodeKeptAs[PullRequestMerged](raw)
	case keptDequeued:
		fact, err = decodeKeptAs[PullRequestDequeued](raw)
	case keptReview:
		fact, err = decodeKeptAs[PullRequestReview](raw)
	case keptChecks:
		fact, err = decodeKeptAs[PullRequestChecks](raw)
	default:
		return nil, fmt.Errorf("a kept fact of kind %q, which no release keeps", kind)
	}
	if err != nil {
		return nil, fmt.Errorf("decode a kept %s fact: %w", kind, err)
	}
	return fact, nil
}

func decodeKeptAs[F Fact](raw []byte) (Fact, error) {
	var f F
	err := json.Unmarshal(raw, &f)
	return f, err
}

func PullRequestNamesOf(renames ghrepo.Renames, repo string) []string {
	names := []string{repo}
	if partner, paired := renames.Partner(repo); paired {
		names = append(names, partner.String())
	}
	return names
}

type recordable struct {
	link PullRequestLink
	at   StreamPoint
}

func recordedPullRequests(fact Fact) []recordable {
	switch f := fact.(type) {
	case PullRequestOpened:
		return []recordable{{link: PullRequestLink{Repo: f.Repo, Number: f.Number}, at: f.StreamAt}}
	case PullRequestLinkReadDone:
		return []recordable{{link: PullRequestLink{Repo: f.Repo, Number: f.Number}, at: f.StreamAt}}
	case PullRequestBranchReadDone:
		prs := make([]recordable, 0, len(f.Open))
		for _, opened := range f.Open {
			prs = append(prs, recordable{link: PullRequestLink{Repo: opened.Repo, Number: opened.Number}, at: f.StreamAt})
		}
		return prs
	case DaemonBooted:
		if f.Links == nil {
			return nil
		}
		prs := make([]recordable, 0, len(f.Links.Reads))
		for _, read := range f.Links.Reads {
			prs = append(prs, recordable{link: PullRequestLink{Repo: read.Repo, Number: read.Number}, at: read.StreamAt})
		}
		return prs
	}
	return nil
}

func pullRequestNumbers(fact Fact) []int {
	if _, _, number, ok := keptKindOf(fact); ok {
		return []int{number}
	}
	var numbers []int
	for _, pr := range recordedPullRequests(fact) {
		numbers = append(numbers, pr.link.Number)
	}
	return numbers
}

func recordingPoints(ctx context.Context, fact Fact) map[PullRequestLink]StreamPoint {
	message, delivered := streamMessageOf(ctx)
	points := map[PullRequestLink]StreamPoint{}
	for _, pr := range recordedPullRequests(fact) {
		at := pr.at
		if delivered {
			at = message.point
		}
		if at.Known() {
			points[pointKey(pr.link.Repo, pr.link.Number)] = at
		}
	}
	return points
}

func pointKey(repo string, number int) PullRequestLink {
	return PullRequestLink{Repo: strings.ToLower(repo), Number: number}
}

type ReviewResolver interface {
	ResolveKeptReview(ctx context.Context, review PullRequestReview) (PullRequestReview, error)
	PullRequestNames(repo string) []string
	Project() string
	GiveUpGoneReview(ctx context.Context, tx pgx.Tx, id int64, lastError string) (record.IntakeFailure, bool, error)
	Logger() *slog.Logger
}

type resolvingKeptReviewKey struct{}

func ResolvingKeptReview(ctx context.Context) bool {
	resolving, _ := ctx.Value(resolvingKeptReviewKey{}).(bool)
	return resolving
}

type keptResolution struct {
	resolver ReviewResolver
	reviews  map[int64]PullRequestReview
	gone     map[int64]goneReview
}

type goneReview struct {
	number          int
	names           []string
	source, eventID string
	status          int
	err             error
}

func reviewResolverOf(handlers []Handler) ReviewResolver {
	for _, handler := range handlers {
		if resolver, ok := handler.(ReviewResolver); ok {
			return resolver
		}
	}
	return nil
}

func resolveKeptReviews(ctx context.Context, pool store.TxPool, prs []PullRequestLink, resolver ReviewResolver) (keptResolution, error) {
	resolution := keptResolution{resolver: resolver, reviews: map[int64]PullRequestReview{}}
	if resolver == nil || len(prs) == 0 {
		return resolution, nil
	}
	type keptOf struct {
		pr    PullRequestLink
		names []string
		rows  []record.KeptPullRequestFact
	}
	var kept []keptOf
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		kept = kept[:0]
		for _, pr := range prs {
			names := resolver.PullRequestNames(pr.Repo)
			rows, err := record.KeptReviews(ctx, tx, resolver.Project(), names, pr.Number)
			if err != nil {
				return err
			}
			if len(rows) > 0 {
				kept = append(kept, keptOf{pr: pr, names: names, rows: rows})
			}
		}
		return nil
	}); err != nil {
		return resolution, err
	}
	reading := context.WithValue(ctx, resolvingKeptReviewKey{}, true)
	for _, of := range kept {
		for _, row := range of.rows {
			fact, err := decodeKept(row.Kind, row.Fact)
			if err != nil {
				return resolution, err
			}
			resolved, err := resolver.ResolveKeptReview(reading, fact.(PullRequestReview))
			var gone *ReviewGone
			if errors.As(err, &gone) {
				if resolution.gone == nil {
					resolution.gone = map[int64]goneReview{}
				}
				resolution.gone[row.ID] = goneReview{number: of.pr.Number, names: of.names, source: row.Source, eventID: row.EventID,
					status: gone.Status, err: err}
				continue
			}
			if err != nil {
				return resolution, &KeptReviewHold{PullRequest: of.pr, Source: row.Source, EventID: row.EventID, Err: err, names: of.names, rowID: row.ID}
			}
			resolution.reviews[row.ID] = resolved
		}
	}
	return resolution, nil
}

type recordingKey struct{}

func withRecording(ctx context.Context, rec *recording) context.Context {
	return context.WithValue(ctx, recordingKey{}, rec)
}

type recording struct {
	held     map[int]bool
	points   map[PullRequestLink]StreamPoint
	resolved keptResolution
	recorded []newRecord
}

type newRecord struct {
	names  []string
	number int
	point  StreamPoint
}

func takePullRequestKeys(ctx context.Context, tx pgx.Tx, rec *recording, numbers []int) error {
	var take []int
	for _, number := range numbers {
		if !rec.held[number] && !slices.Contains(take, number) {
			take = append(take, number)
		}
	}
	if len(take) == 0 {
		return nil
	}
	slices.Sort(take)
	if _, err := tx.Exec(ctx, `select legion_take_pull_request_keys($1::int[])`, take); err != nil {
		return fmt.Errorf("take the identity locks of pull requests %v: %w", take, err)
	}
	for _, number := range take {
		rec.held[number] = true
	}
	return nil
}

func keepOrJudge(ctx context.Context, tx pgx.Tx, source, eventID string, fact Fact, hooks *TestHooks) (kept, older bool, err error) {
	kind, repo, number, ok := keptKindOf(fact)
	if !ok {
		return false, false, nil
	}
	message, ok := streamMessageOf(ctx)
	if !ok {
		return false, false, nil
	}
	names := PullRequestNamesOf(message.renames, repo)
	created, seq, found, err := record.PullRequestRecordingPoint(ctx, tx, names, number)
	if err != nil {
		return false, false, err
	}
	if hooks != nil && hooks.AfterKeptRead != nil {
		hooks.AfterKeptRead(ctx, source, eventID, fact, found)
	}
	if found {
		if _, unread := ctx.Value(unresolvedReviewKey{}).(bool); unread && kind == keptReview {
			return false, false, recordingWait("the review's pull request was recorded after the consumer read it unrecorded; its next delivery reads its body and its author's permission")
		}
		recordedAt := StreamPoint{Created: created, Seq: seq}
		if slices.Contains(stateKinds, kind) && recordedAt.Known() && !recordedAt.Before(message.point) {
			pg.OnCommit(ctx, func() {
				slog.Debug("intake: a fact older than its pull request's recording does nothing",
					"source", source, "event_id", eventID, "kind", kind, "repo", repo, "number", number,
					"stream_seq", message.point.Seq, "recorded_seq", seq)
			})
			return false, true, nil
		}
		return false, false, nil
	}
	raw, err := json.Marshal(fact)
	if err != nil {
		return false, false, fmt.Errorf("encode the %s fact %s/%s to keep it: %w", kind, source, eventID, err)
	}
	if err := record.KeepPullRequestFact(ctx, tx, record.KeptPullRequestFact{Project: message.project, Repo: repo, Number: number, Kind: kind,
		Source: source, EventID: eventID, StreamCreated: message.point.Created, StreamSeq: message.point.Seq, Fact: raw, KeptAt: message.at},
		message.message()); err != nil {
		return false, false, err
	}
	pg.OnCommit(ctx, func() {
		slog.Debug("intake: a fact of a pull request the daemon does not record yet is kept",
			"source", source, "event_id", eventID, "kind", kind, "repo", repo, "number", number, "stream_seq", message.point.Seq)
	})
	return true, false, nil
}

type Keeper interface {
	KeptFact(ctx context.Context, tx pgx.Tx, fact Fact) error
}

var ErrPullRequestKeyNotHeld = errors.New("the fact records a pull request whose identity key it did not take before its handlers")

const unnamedKeysBound = 8

type pullRequestKeyNotHeld struct {
	names  []string
	number int
}

func (e *pullRequestKeyNotHeld) Error() string {
	return fmt.Sprintf("%v: %s#%d", ErrPullRequestKeyNotHeld, strings.Join(e.names, ","), e.number)
}

func (e *pullRequestKeyNotHeld) Unwrap() error { return ErrPullRequestKeyNotHeld }

func (e *pullRequestKeyNotHeld) repo() string {
	if len(e.names) == 0 {
		return ""
	}
	return e.names[0]
}

func NoteRecorded(ctx context.Context, tx pgx.Tx, names []string, number int) error {
	rec, ok := ctx.Value(recordingKey{}).(*recording)
	if !ok {
		return nil
	}
	if !rec.held[number] {
		return &pullRequestKeyNotHeld{names: slices.Clone(names), number: number}
	}
	var point StreamPoint
	for _, name := range names {
		if at, ok := rec.points[pointKey(name, number)]; ok {
			point = at
			break
		}
	}
	if point.Known() {
		if err := record.SetPullRequestRecordedAt(ctx, tx, names, number, point.Created, point.Seq); err != nil {
			return err
		}
	}
	rec.recorded = append(rec.recorded, newRecord{names: names, number: number, point: point})
	return nil
}

func replayRecorded(ctx context.Context, tx pgx.Tx, rec *recording, handlers []Handler) error {
	for _, pr := range rec.recorded {
		if err := giveUpGoneReviews(ctx, tx, rec.resolved, pr); err != nil {
			return err
		}
		kept, err := record.TakeKeptPullRequestFacts(ctx, tx, pr.names, pr.number)
		if err != nil {
			return err
		}
		if len(kept) == 0 {
			continue
		}
		slices.SortStableFunc(kept, func(a, b record.KeptPullRequestFact) int { return keptPoint(a).compare(keptPoint(b)) })
		var applied, older int
		for _, row := range kept {
			point := keptPoint(row)
			if slices.Contains(stateKinds, row.Kind) && pr.point.Known() && !pr.point.Before(point) {
				older++
				continue
			}
			fact, err := decodeKept(row.Kind, row.Fact)
			if err != nil {
				return err
			}
			if row.Kind == keptReview && rec.resolved.resolver != nil {
				resolved, ok := rec.resolved.reviews[row.ID]
				if !ok {
					held := &KeptReviewHold{PullRequest: PullRequestLink{Number: pr.number}, Source: row.Source, EventID: row.EventID, names: pr.names}
					if len(pr.names) > 0 {
						held.PullRequest.Repo = pr.names[0]
					}
					return held
				}
				fact = resolved
			}
			settleCtx, settle := OpenSettlers(ctx, handlers...)
			if _, err := ApplyHandlers(settleCtx, tx, fact, handlers); err != nil {
				return fmt.Errorf("apply the kept %s fact %s/%s of %s#%d: %w", row.Kind, row.Source, row.EventID, row.Repo, row.Number, err)
			}
			if err := settle(settleCtx, tx); err != nil {
				return err
			}
			if hooks := hooksFor(fact); hooks != nil && hooks.Applied != nil {
				hooks.Applied(ctx, row.Source, row.EventID, fact)
			}
			applied++
		}
		pg.OnCommit(ctx, func() {
			slog.Info("intake: a pull request was recorded, and the facts kept for it applied in stream order",
				"repo", strings.Join(pr.names, ","), "number", pr.number, "recorded_seq", pr.point.Seq, "applied", applied, "older", older)
		})
	}
	return nil
}

func giveUpGoneReviews(ctx context.Context, tx pgx.Tx, resolution keptResolution, pr newRecord) error {
	for _, id := range slices.Sorted(maps.Keys(resolution.gone)) {
		gone := resolution.gone[id]
		if gone.number != pr.number || !slices.ContainsFunc(gone.names, func(name string) bool {
			return slices.ContainsFunc(pr.names, func(recorded string) bool { return strings.EqualFold(name, recorded) })
		}) {
			continue
		}
		given, ok, err := resolution.resolver.GiveUpGoneReview(ctx, tx, id, gone.err.Error())
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := record.NewStore().ForgetProcessed(ctx, tx, gone.source, gone.eventID); err != nil {
			return err
		}
		logger := resolution.resolver.Logger()
		pg.OnCommit(ctx, func() {
			logGiveUp(logger, given, uint64(given.Deliveries), gone.err.Error(), "answer", gone.status, "pull_request", pr.number)
		})
	}
	return nil
}

type TestHooks struct {
	BeforeTransaction        func(ctx context.Context, source, eventID string, fact Fact) error
	AfterKeptReviewsResolved func(ctx context.Context, source, eventID string, fact Fact, attempt int)
	AfterPullRequestKeys     func(ctx context.Context, source, eventID string, fact Fact)
	AfterKeptRead            func(ctx context.Context, source, eventID string, fact Fact, found bool)
	Applied                  func(ctx context.Context, source, eventID string, fact Fact)
	Transact                 func(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error
}

type testHookSet struct {
	global   *TestHooks
	byNumber map[int]*TestHooks
}

var (
	testHooksMu sync.Mutex
	testHooks   atomic.Pointer[testHookSet]
)

func hooksFor(fact Fact) *TestHooks {
	set := testHooks.Load()
	if set == nil {
		return nil
	}
	if len(set.byNumber) > 0 {
		for _, number := range pullRequestNumbers(fact) {
			if hooks, ok := set.byNumber[number]; ok {
				return hooks
			}
		}
	}
	return set.global
}

func updateTestHooks(change func(*testHookSet), undo func(*testHookSet)) (restore func()) {
	apply := func(f func(*testHookSet)) {
		testHooksMu.Lock()
		defer testHooksMu.Unlock()
		next := &testHookSet{byNumber: map[int]*TestHooks{}}
		if current := testHooks.Load(); current != nil {
			next.global = current.global
			for number, hooks := range current.byNumber {
				next.byNumber[number] = hooks
			}
		}
		f(next)
		testHooks.Store(next)
	}
	apply(change)
	return func() { apply(undo) }
}

func UseTestHooks(hooks TestHooks) (restore func()) {
	if !testing.Testing() {
		panic("intake.UseTestHooks is a test seam")
	}
	var previous *TestHooks
	return updateTestHooks(func(s *testHookSet) { previous, s.global = s.global, &hooks }, func(s *testHookSet) { s.global = previous })
}

func UseTestHooksFor(number int, hooks TestHooks) (restore func()) {
	if !testing.Testing() {
		panic("intake.UseTestHooksFor is a test seam")
	}
	return updateTestHooks(func(s *testHookSet) {
		if _, taken := s.byNumber[number]; taken {
			panic(fmt.Sprintf("intake.UseTestHooksFor: pull request #%d has hooks already", number))
		}
		s.byNumber[number] = &hooks
	}, func(s *testHookSet) { delete(s.byNumber, number) })
}

func WithStreamPositionForTests(ctx context.Context, project string, point StreamPoint, at time.Time, renames ...ghrepo.Renames) context.Context {
	if !testing.Testing() {
		panic("intake.WithStreamPositionForTests is a test seam")
	}
	message := streamMessage{project: project, point: point, at: at, message: func() record.IntakeMessage {
		return record.IntakeMessage{Project: project, Consumer: "tests", Subject: "tests", StreamSeq: point.Seq, StreamCreated: point.Created, StoredAt: at}
	}}
	if len(renames) > 0 {
		message.renames = renames[0]
	}
	return withStreamMessage(ctx, message)
}

func (c *Consumers) StreamPoint(ctx context.Context) (StreamPoint, error) {
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return StreamPoint{}, fmt.Errorf("read the position of %s: %w", notificationStream, err)
	}
	info := stream.CachedInfo()
	return StreamPoint{Created: info.Created, Seq: info.State.LastSeq}, nil
}

const KeptFactsDeletedLine = "intake: kept facts of pull requests no path recorded were deleted after their bound"

const KeptFactsBoundWithoutMaxAge = 72 * time.Hour

func keptFactsBound(maxAge time.Duration) time.Duration {
	if maxAge <= 0 {
		return KeptFactsBoundWithoutMaxAge
	}
	return maxAge
}

func (c *Consumers) DeleteExpiredKeptFacts(ctx context.Context) (int64, error) {
	bound := keptFactsBound(c.maxAge)
	before := c.spec.Clock.Now().Add(-bound)
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	var expired bool
	if err := store.TransactWith(ctx, c.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		expired, err = record.KeptFactsExpired(ctx, tx, c.spec.Project, before)
		return err
	}); err != nil || !expired {
		return 0, err
	}
	var deleted int64
	if err := store.Transact(ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		deleted, err = record.DeleteExpiredKeptFacts(ctx, tx, c.spec.Project, before)
		return err
	}); err != nil {
		return 0, err
	}
	if deleted > 0 {
		c.spec.Logger.Info(KeptFactsDeletedLine, "project", c.spec.Project, "deleted", deleted, "bound", bound, "max_age", c.maxAge,
			"kept_at_or_before", before.UTC().Format(time.RFC3339Nano))
	}
	return deleted, nil
}

func (c *Consumers) sweepKeptFacts(ctx context.Context) error {
	ticks := c.spec.KeptSweepTicks
	if ticks == nil {
		ticker := time.NewTicker(c.sweepEvery)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticks:
			if _, err := c.DeleteExpiredKeptFacts(ctx); err != nil && ctx.Err() == nil {
				c.spec.Logger.Warn("intake: a deletion pass of kept facts failed; the next pass tries again", "error", err)
			}
			if err := store.DeleteExpiredPublishedNoticeKeys(pg.Worker(ctx, pg.ClassSupervise), c.pool); err != nil && ctx.Err() == nil {
				c.spec.Logger.Warn("intake: could not delete expired legacy notice keys; the next pass tries again", "error", err)
			}
		}
	}
}
