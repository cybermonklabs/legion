package intake

<<<<<<< HEAD
// The pull request's identity lock puts the keep and the recording in order, so a
// delivery cannot be lost between finding no row and committing its kept fact.
// A recording already covers earlier state changes, but not checks or queue
// removals. Kept facts with no recording expire with the stream.
||||||| merged common ancestors
// The facts of a pull request the daemon does not record yet. A
// synchronize, a close, a merge, a dequeue, a review or a checks settlement of such a pull request,
// delivered by a durable consumer, is kept in kept_pull_request_facts in place of being dropped,
// with its message's stream position (StreamPoint), and with no read of GitHub. The path that
// records the pull request - an opened from the stream, or the opened, branch read or link read that
// stands for a read of GitHub (PullRequestOpened.StreamAt, PullRequestBranchReadDone.StreamAt,
// PullRequestLinkReadDone.StreamAt, the boot's link reads) - records it at a recording point: its
// message's stream position, or the stream's last sequence read just before its read of GitHub. In
// the recorder's own transaction, after its handlers, the kept facts apply in stream order
// (replayRecorded), so no later fact of the pull request comes between:
//
//   - a synchronize, a close or a merge, which change the head, the base, the state or the merge
//     the recording holds, applies only where it is newer than the recording point, and an older
//     one does nothing, as a live one that commits after the recording does nothing either
//     (keepOrJudge, stateKinds);
//   - a checks settlement, a dequeue and a review apply whether older or newer, as main applies one
//     delivered after the recording: a read recorder carries no checks and no reviews, and a
//     dequeue asks for a read of the merge queue or, a removal by the merge that reports the merge
//     (PullRequestDequeued.Merge), applies that merge, which is final, so an older one changes
//     nothing the recording could hold newer (a pull request recorded merged takes no merge again);
//   - a review applies by its own content, with its body restored and its author's permission read
//     as a recorded pull request's review is (ResolveReview), and those reads are made before the
//     recorder's transaction (resolveKeptReviews), never inside it.
//
// The fact that keeps and every recorder of one pull request run in series on the pull request's
// identity (legion_take_pull_request_keys), so no fact is lost between its read of "not recorded"
// and a recorder's commit. A review kept after the recorder's reads and before its transaction is
// one the transaction cannot apply, so the transaction rolls back and the recorder reads the kept
// reviews again, up to keptReviewAttempts times; past them it fails with a retryable error
// (errKeptReviewUnresolved), its consumer or its read job runs it again, and the review stays kept
// meanwhile. Kept facts of a pull request no path records are deleted once they are older than the
// stream's MaxAge (Consumers.DeleteExpiredKeptFacts).
=======
// The facts of a pull request the daemon does not record yet. A
// synchronize, a close, a merge, a dequeue, a review or a checks settlement of such a pull request,
// delivered by a durable consumer, is kept in kept_pull_request_facts in place of being dropped,
// with its message's stream position (StreamPoint), and with no read of GitHub. The path that
// records the pull request does so at the message's stream position for a delivered fact, or
// at the position read just before asking GitHub for a link, branch or task read. In
// the recorder's own transaction, after its handlers, the kept facts apply in stream order
// (replayRecorded), so no later fact of the pull request comes between:
//
//   - a synchronize, a close or a merge, which change the head, the base, the state or the merge
//     the recording holds, applies only where it is newer than the recording point, and an older
//     one does nothing, as a live one that commits after the recording does nothing either
//     (keepOrJudge, stateKinds);
//   - a checks settlement, a dequeue and a review apply whether older or newer, as main applies one
//     delivered after the recording: a read recorder carries no checks and no reviews, and a
//     dequeue asks for a read of the merge queue or, a removal by the merge that reports the merge
//     (PullRequestDequeued.Merge), applies that merge, which is final, so an older one changes
//     nothing the recording could hold newer (a pull request recorded merged takes no merge again);
//   - a review applies by its own content, with its body restored and its author's permission read
//     as a recorded pull request's review is (ResolveReview), and those reads are made before the
//     recorder's transaction (resolveKeptReviews), never inside it.
//
// The fact that keeps and every recorder of one pull request run in series on the pull request's
// identity (legion_take_pull_request_keys), so no fact is lost between its read of "not recorded"
// and a recorder's commit. A review kept after the recorder's reads and before its transaction is
// one the transaction cannot apply, so the transaction rolls back and the recorder reads the kept
// reviews again, up to keptReviewAttempts times; past them it fails with a retryable error
// (errKeptReviewUnresolved), its consumer or its read job runs it again, and the review stays kept
// meanwhile. Kept facts of a pull request no path records are deleted once they are older than the
// stream's MaxAge (Consumers.DeleteExpiredKeptFacts).
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// StreamPoint is a position on the notification stream: the stream's creation time and a sequence
// on it. A stream made again starts its sequences again at 1 under a later creation time, so points
// are ordered by the creation time first (Before). The zero point is unknown.
type StreamPoint struct {
	Created time.Time
	Seq     uint64
}

// Known says whether p names a position.
func (p StreamPoint) Known() bool { return p.Seq > 0 }

// Before says whether p is strictly before q (compare).
func (p StreamPoint) Before(q StreamPoint) bool { return p.compare(q) < 0 }

// compare orders p and q by the creation time first and then the sequence. The creation times are
// compared at the microseconds PostgreSQL keeps, since one side is often read back from the store
// (a kept fact's, a row's recording point) and the other is JetStream's, in nanoseconds.
func (p StreamPoint) compare(q StreamPoint) int {
	return cmp.Or(p.Created.Truncate(time.Microsecond).Compare(q.Created.Truncate(time.Microsecond)), cmp.Compare(p.Seq, q.Seq))
}

// keptPoint is the stream position of a kept row's message.
func keptPoint(row record.KeptPullRequestFact) StreamPoint {
	return StreamPoint{Created: row.StreamCreated, Seq: row.StreamSeq}
}

// streamMessageKey is the context key of the message a durable consumer delivered (streamMessage).
type streamMessageKey struct{}

// Keep message lazy so a delivery that keeps nothing builds no header block.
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

// Kept fact kinds, as kept_pull_request_facts.kind names them.
const (
	keptSynchronize = "synchronize"
	keptClosed      = "closed"
	keptMerged      = "merged"
	keptDequeued    = "dequeued"
	keptReview      = "review"
	keptChecks      = "checks"
)

// stateKinds are the kinds that change what a recording holds of the pull request (its head, its
// base, its state or its merge), so one older than the recording point does nothing.
var stateKinds = []string{keptSynchronize, keptClosed, keptMerged}

// keptKindOf is the kind, repository and number of a fact that is kept while its pull request is
// not recorded, and false for every other fact.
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
	case PullRequestChecks:
		return keptChecks, f.Repo, f.Number, true
	}
	return "", "", 0, false
}

// decodeKept is the fact a kept row holds.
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
		fact, err = decodeKeptAs[PullRequestReviewRequests](raw)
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

// decodeKeptAs is raw decoded as a fact of type F.
func decodeKeptAs[F Fact](raw []byte) (Fact, error) {
	var f F
	err := json.Unmarshal(raw, &f)
	return f, err
}

// PullRequestNamesOf is repo and the other name of the configured rename pair that names it, the
// names one pull request's facts can carry: the keep reads them under its consumer's renames.
func PullRequestNamesOf(renames ghrepo.Renames, repo string) []string {
	names := []string{repo}
	if partner, paired := renames.Partner(repo); paired {
		names = append(names, partner.String())
	}
	return names
}

// recordable is a pull request a recorder fact can record, and the point the fact records it at
// when no stream message delivered the fact: for a fact that stands for a read of GitHub, the
// stream position read just before that read (StreamAt), the zero point where none was read.
type recordable struct {
	link PullRequestLink
	at   StreamPoint
}

func readRecordingPoint(read *PullRequestObservation) recordable {
	return recordable{link: PullRequestLink{Repo: read.Repo, Number: read.Number}, at: read.StreamAt}
}

// recordedPullRequests is each pull request a recorder fact can record, with its point: an
// opened's, a link or task read's, each pull request a branch read found open, and each pull
// request the boot's link reads read. Every other fact records none. The identity locks
// (pullRequestNumbers) and recording points (recordingPoints) both use this list.
func recordedPullRequests(fact Fact) []recordable {
	switch f := fact.(type) {
	case PullRequestOpened:
		return []recordable{{link: PullRequestLink{Repo: f.Repo, Number: f.Number}, at: f.StreamAt}}
	case PullRequestLinkReadDone:
		return []recordable{readRecordingPoint(&f.PullRequestObservation)}
	case TaskPullRequestReadDone:
		return []recordable{readRecordingPoint(&f.PullRequestObservation)}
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
		for i := range f.Links.Reads {
			prs = append(prs, readRecordingPoint(&f.Links.Reads[i].PullRequestObservation))
		}
		return prs
	}
	return nil
}

// pullRequestNumbers is the numbers of the pull requests a fact can keep a fact of or record, whose
// identity locks ApplyFact takes before anything else of the fact. Every other fact names none.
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

// recordingPoints is, by pull request (pointKey), the point at which the fact records each pull
// request it can record: the stream position of the message that delivered it, and for a fact that
// stands for a read of GitHub, its recordedPullRequests point. Two pull requests of one number in
// two repositories, which one boot can read at two points, each keep their own. A pull request
// absent has no known point.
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

// pointKey is pull request number of repo as a fact's recording points name it: the repository
// with its letter case folded, as GitHub compares a repository's name, and the number.
func pointKey(repo string, number int) PullRequestLink {
	return PullRequestLink{Repo: strings.ToLower(repo), Number: number}
}

// recordingKey is the context key of a fact's recording (recording).
type recordingKey struct{}

// withRecording is ctx carrying rec, the recording of the fact whose transaction ctx is the body's
// context of: a value added to that context, so the context it answers is still in the body's
// commit scope, and NoteRecorded reads rec from the context the fact's handlers are given. The
// transaction boundary's guard admits it as a derivation of a body's context (textcheck's
// contextDerivations).
func withRecording(ctx context.Context, rec *recording) context.Context {
	return context.WithValue(ctx, recordingKey{}, rec)
}

// Recording is kept on the fact's transaction so the replay runs under the same locks.
type recording struct {
	held     map[int]bool
	points   map[PullRequestLink]StreamPoint
	recorded []newRecord
}

type newRecord struct {
	names  []string
	number int
	point  StreamPoint
}

// takePullRequestKeys takes the identity locks of numbers that rec does not hold yet, in ascending
// order, in one statement (legion_take_pull_request_keys).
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

// keepOrJudge applies the rule of a kept kind's fact that a durable consumer delivered, once its
// identity lock is held: where no row of its pull request exists under either name of its pair, it
// keeps the fact (kept true); where the row's recording point is not before the fact's and the fact
// is a state kind, the fact is older than the recording and does nothing (older true). Any other
// fact applies as before. A fact with no stream position (the daemon's own reads of a recorded pull
// request) is neither kept nor judged. hooks are the fact's test hooks (hooksFor), nil in
// production.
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

// Keeper is a handler that acts on a fact kept for a pull request the daemon does not record yet,
// in place of applying it (Handler.Apply): the workflow queues the read of a linked pull request
// its close or merge names (workflow.Engine's KeptFact). ApplyFact calls it for each kept fact, and
// a replay applies the fact itself once its pull request is recorded.
type Keeper interface {
	KeptFact(ctx context.Context, tx pgx.Tx, fact Fact) error
}

// ErrPullRequestKeyNotHeld is the refusal of a fact that records a pull request its own key set did
// not name (pullRequestNumbers): every pull-request key is taken in sorted order before any handler
// runs and before any leaf lock, so a key taken late would be out of that order. The attempt is
// refused with nothing written, and ApplyFact runs the fact again with the pull request in its key
// set (unnamedKeysBound), every key taken in sorted order before the handlers; a fact that joins a
// transaction already open is refused with no rerun. A recorder of this package names each pull
// request it can record (TestEveryRecorderNamesItsPullRequests), so this refusal says that a new
// recorder was added without its row there.
var ErrPullRequestKeyNotHeld = errors.New("the fact records a pull request whose identity key it did not take before its handlers")

// unnamedKeysBound is how many pull requests a fact can be refused for recording without naming
// them (ErrPullRequestKeyNotHeld), each adding its key to the fact's next attempt, before ApplyFact
// answers the refusal.
const unnamedKeysBound = 8

// pullRequestKeyNotHeld is ErrPullRequestKeyNotHeld for the pull request it names, under names.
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

// NoteRecorded tells the fact's transaction that its handlers recorded pull request number, under
// names, as a new row: ApplyFact writes the row's recording point, the fact's point of that pull
// request under any of names (recordingPoints), and applies the pull request's kept facts after
// its handlers (replayRecorded). A fact that did not take that pull request's identity key is
// refused (ErrPullRequestKeyNotHeld), and the handler that recorded it must fail its transaction
// with that refusal; the key is never taken late, since every key comes before the handlers and
// before any leaf lock. A record written outside ApplyFact keeps no point and applies nothing.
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

// A recording with no known stream point cannot tell which state changes it covers.
func replayRecorded(ctx context.Context, tx pgx.Tx, rec *recording, handlers []Handler) error {
	for _, pr := range rec.recorded {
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
<<<<<<< HEAD
			settleCtx, settle := OpenSettlers(ctx, handlers...)
||||||| merged common ancestors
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
=======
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
			factCtx := withFactIdentity(ctx, row.Source, row.EventID)
			settleCtx, settle := OpenSettlers(factCtx, handlers...)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			if _, err := ApplyHandlers(settleCtx, tx, fact, handlers); err != nil {
				return fmt.Errorf("apply the kept %s fact %s/%s of %s#%d: %w", row.Kind, row.Source, row.EventID, row.Repo, row.Number, err)
			}
			if err := settle(settleCtx, tx); err != nil {
				return err
			}
			if hooks := hooksFor(fact); hooks != nil && hooks.Applied != nil {
				hooks.Applied(factCtx, row.Source, row.EventID, fact)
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

// TestHooks are the seams the tests of kept facts hold a fact where it stands with. Each is nil, and
// Unserialized false, in production: UseTestHooks and UseTestHooksFor refuse outside a test binary.
// A fact runs the hooks registered for a pull request it names (UseTestHooksFor, by number: the
// pull request it keeps a fact of, or one it can record), else the process's (UseTestHooks).
type TestHooks struct {
	// BeforeTransaction runs at the start of ApplyFact, before the fact lock and the transaction;
	// an error it answers fails the apply, as a handler's failure does, so a consumer naks it.
	BeforeTransaction func(ctx context.Context, source, eventID string, fact Fact) error
	// AfterPullRequestKeys runs right after the fact took its pull requests' identity locks.
	AfterPullRequestKeys func(ctx context.Context, source, eventID string, fact Fact)
	// AfterKeptRead runs after a kept kind's read of whether its pull request is recorded (found),
	// before the fact keeps or applies.
	AfterKeptRead func(ctx context.Context, source, eventID string, fact Fact, found bool)
	// Applied runs inside the fact's transaction right after its handlers applied it (a fact the
	// settle step lets apply), and for each kept fact a recording applies (replayRecorded), right
	// after it and after the recorder's own, with the kept row's source and event id; a kept fact
	// runs the hooks of its own number.
	Applied func(ctx context.Context, source, eventID string, fact Fact)
	// Transact is the transaction a test runs the fact in, in place of the runner's
	// (store.TransactScoped); nil keeps the runner's. testpg.TransactUnserialized is the one a test
	// gives to take away the pool's fact gate and the barrier throughout the fact's transaction,
	// its handlers included, so only the identity lock can put a fact that keeps and a recorder in
	// series.
	Transact func(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error
}

// testHookSet is the hooks of the process (global) and of each pull request number (byNumber), an
// immutable snapshot each registration replaces.
type testHookSet struct {
	global   *TestHooks
	byNumber map[int]*TestHooks
}

var (
	testHooksMu sync.Mutex
	testHooks   atomic.Pointer[testHookSet]
)

// hooksFor is the test hooks fact runs: the first pull request number it names that has hooks of
// its own, else the process's; nil in production, where no hook is registered.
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

// updateTestHooks replaces the hook set with change applied to a copy of it, and answers the
// restore that applies undo the same way.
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

// UseTestHooks sets the process's hooks until restore: those of every fact that names no pull
// request with hooks of its own. It panics outside a test binary.
func UseTestHooks(hooks TestHooks) (restore func()) {
	if !testing.Testing() {
		panic("intake.UseTestHooks is a test seam")
	}
	var previous *TestHooks
	return updateTestHooks(func(s *testHookSet) { previous, s.global = s.global, &hooks }, func(s *testHookSet) { s.global = previous })
}

// UseTestHooksFor sets the hooks of every fact that names pull request number (by number alone,
// whatever its repository), until restore: tests that each use a pull request number of their own
// may hold their facts at once. It panics outside a test binary, and for a number that has hooks
// already.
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

// WithStreamPositionForTests is ctx carrying a stream message of project at point, as a consumer's
// delivery carries one, for a test that applies a stream fact itself, under the configured rename
// pairs renames where it gives them (ConsumerSpec.Renames). Its message, which a fact it keeps
// holds, is the test's own: consumer "tests" on subject "tests", stored at at, with no payload. It
// panics outside a test binary.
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

// StreamPoint is the notification stream's position now: its creation time and its last sequence,
// read fresh from JetStream through a handle of its own, as DispatchTarget reads it. A read of
// GitHub that can record a pull request reads it just before it begins (PullRequestOpened.StreamAt
// and the other read facts' StreamAt), so every message stored before the read is at or before it.
func (c *Consumers) StreamPoint(ctx context.Context) (StreamPoint, error) {
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return StreamPoint{}, fmt.Errorf("read the position of %s: %w", notificationStream, err)
	}
	info := stream.CachedInfo()
	return StreamPoint{Created: info.Created, Seq: info.State.LastSeq}, nil
}

// KeptFactsDeletedLine is the line a deletion pass writes when it deleted kept facts: the facts of
// pull requests no path recorded within the kept facts' bound (DeleteExpiredKeptFacts).
const KeptFactsDeletedLine = "intake: kept facts of pull requests no path recorded were deleted after their bound"

// KeptFactsBoundWithoutMaxAge is the kept facts' bound on a stream that deletes nothing (a MaxAge
// of 0): the production MaxAge, so the table cannot grow without a bound of its own. A stream that
// keeps every message for ever still delivers a message of any age, and a fact of one older than
// this bound finds its pull request unrecorded and is kept again.
const KeptFactsBoundWithoutMaxAge = 72 * time.Hour

// keptFactsBound is how long a kept fact is held on a stream whose MaxAge is maxAge, as the
// consumers read it when they opened (consumerRun.maxAge): maxAge, after which JetStream itself
// keeps no message, and KeptFactsBoundWithoutMaxAge where the stream deletes nothing. The deletion
// pass (DeleteExpiredKeptFacts) and a hold's exemption from the did-not-end give-up
// (consumerRun.noteRedelivery) both read it, so a hold exempts a delivery only while the deletion
// pass keeps its review.
func keptFactsBound(maxAge time.Duration) time.Duration {
	if maxAge <= 0 {
		return KeptFactsBoundWithoutMaxAge
	}
	return maxAge
}

// DeleteExpiredKeptFacts is one deletion pass: it deletes this project's kept facts kept at or
// before the consumers' clock less the kept facts' bound (keptFactsBound), and answers how many it
// deleted. It reads first, read-only, whether any has expired, so a pass with nothing to delete
// takes no read-write transaction. A pass that deletes any writes KeptFactsDeletedLine with the
// count.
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

// sweepKeptFacts runs a deletion pass every sweepEvery, the failure sweep's period, until ctx ends;
// with ConsumerSpec.KeptSweepTicks set (a test's), one pass for each moment it delivers and none
// else. A pass that fails is logged and the next one tries again.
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
		}
	}
}
