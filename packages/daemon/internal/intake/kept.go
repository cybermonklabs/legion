package intake

// The facts of a pull request the daemon does not record yet. A
// synchronize, a close, a merge, a dequeue, a review or a checks settlement of such a pull request,
// delivered by a durable consumer, is kept in kept_pull_request_facts in place of being dropped,
// with its message's stream position (StreamPoint), and with no read of GitHub: a fact of a pull
// request the daemon does not record costs no GitHub read until a path records it. The path that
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
//     dequeue only asks for a read of the merge queue;
//   - a merge, a review and a checks settlement apply as GitHub answers them, read back as a
//     recorded pull request's are (ReadMergeBack, ResolveReview, ReadChecksBack), and a review with
//     its author's permission read; those reads are made before the recorder's transaction
//     (resolveKeptReviews), never inside it, and one GitHub contradicts applies nothing.
//
// The fact that keeps and every recorder of one pull request run in series on the pull request's
// identity (legion_take_pull_request_keys), so no fact is lost between its read of "not recorded"
// and a recorder's commit. A review kept after the recorder's reads and before its transaction is
// one the transaction cannot apply, so the transaction rolls back and the recorder reads the kept
// reviews again, up to keptReviewAttempts times; past them it fails with a retryable error
// (errKeptReviewUnresolved), its consumer or its read job runs it again, and the review stays kept
// meanwhile. Kept facts of a pull request no path records are deleted once they are older than the
// stream's MaxAge (Consumers.DeleteExpiredKeptFacts).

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

// streamMessage is what the keep and the recording read of the message a consumer delivered, or a
// give-up replay replays: the consumer's project, the message's stream position, the configured
// renames its pull request is named under (ConsumerSpec.Renames), the consumer's clock when it was
// handled, which a kept fact's bound is counted from, and the message as a give-up record holds it
// (record.IntakeMessage), which a kept row keeps so a kept review GitHub reports gone is given up
// whole: a function, so a delivery that keeps nothing builds no header block.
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

// unreadFactKey marks the context of a review or a checks settlement the consumer applies with no
// read of GitHub, because its pull request was not recorded when it looked (handleMessage).
type unreadFactKey struct{}

// errWaitForRecording is the failure of a review or a checks settlement the consumer applied unread
// whose pull request a path recorded after the consumer looked. It is a RetryLater that is Waiting,
// so it is naked at its delay; a consumer records its delivery as one that ended and never gives it
// up at the bound (waitsForRecording), and its next delivery finds the pull request recorded and
// applies, its reads made then.
var errWaitForRecording = errors.New("the fact's pull request was recorded after the consumer read it unrecorded")

// recordingWait is errWaitForRecording as the RetryLater a fact's transaction fails with, naming why.
func recordingWait(why string) error {
	return &RetryLater{After: time.Second, Waiting: true, Err: fmt.Errorf("%w: %s", errWaitForRecording, why)}
}

// waitsForRecording says whether err is a retry that is no failure: a review's wait for its pull
// request's recording (errWaitForRecording), or a recorder whose kept reviews kept changing past
// its local attempts (errKeptReviewUnresolved). A consumer naks either at its delay and records
// its delivery as one that ended, which the bound never gives up (consumerRun.recordFailure).
func waitsForRecording(err error) bool {
	return errors.Is(err, errWaitForRecording) || errors.Is(err, errKeptReviewUnresolved)
}

// keptReviewAttempts is how many times ApplyFact runs a recorder whose transaction found a review
// or a checks settlement kept after its reads (errKeptReviewUnresolved), each attempt reading the
// kept facts afresh before its transaction. Past the last, the recorder fails with a retryable
// error (keptReviewRetry).
const keptReviewAttempts = 3

// errKeptReviewUnresolved is what a KeptReviewHold with no read error is: a recorder's attempt
// whose transaction found a review or a checks settlement kept for the pull request it records
// that its reads before the transaction did not read. The attempt rolls back, so it writes
// nothing, and the fact stays kept.
var errKeptReviewUnresolved = errors.New("a review or a checks settlement was kept for the pull request after the recorder read its kept facts")

// KeptReviewHold is the failure of a recording a review or a checks settlement kept for its pull
// request holds back: its read back from GitHub, or a review's read of its author's permission,
// failed (Err), or it was kept after the recorder's reads of the kept facts (Err nil;
// errKeptReviewUnresolved). The recording wrote nothing, and the fact stays kept until a recording
// applies it or the kept facts' bound deletes it; a consumer that delivered the recorder never
// gives it up at its own bound meanwhile (consumerRun.recordFailure). Its text names the kept fact
// and the read's error, so a caller that answers a person (the handoff route) can tell it from a
// fault of the database.
type KeptReviewHold struct {
	// PullRequest is the pull request whose recording the kept fact holds back, as the recorder
	// names it.
	PullRequest PullRequestLink
	// Source and EventID are the kept fact's event.
	Source, EventID string
	// Err is the read's error, nil for a fact kept after the recorder's reads (readFailed).
	Err error
	// names is PullRequest's repository under each name of its rename pair.
	names []string
	// rowID is the kept fact whose read failed, set with Err; zero for a fact kept after the
	// pre-read.
	rowID int64
	// kind is the kept fact's kind (keptReview or keptChecks), "" for a review.
	kind string
}

// readFailed says whether the hold is a kept review whose read failed (Err, with its row rowID),
// rather than a review kept after the recorder's reads. It is the one test of that: the recorder's
// attempts run again only for the other kind (ApplyFact), and only this kind writes its hold with
// the failure, also on a daemon stop (consumerRun.failed, recordFailure).
func (e *KeptReviewHold) readFailed() bool {
	return e.Err != nil
}

func (e *KeptReviewHold) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("the %s %s/%s kept for %s#%d could not be read before its recording: %v", cmp.Or(e.kind, keptReview), e.Source, e.EventID,
			e.PullRequest.Repo, e.PullRequest.Number, e.Err)
	}
	return fmt.Sprintf("%v: %s/%s of %s#%d", errKeptReviewUnresolved, e.Source, e.EventID, e.PullRequest.Repo, e.PullRequest.Number)
}

func (e *KeptReviewHold) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}
	return errKeptReviewUnresolved
}

// ReviewGone is a kept review's read that GitHub answered 404 or 410 (Status): the review, its
// pull request or its repository is gone, and no later read of it is answered. The resolver wraps
// such a read in it (ReviewResolver.ResolveKeptReview); the recording then gives the review up
// into the intake's give-up records in its own transaction and records the pull request
// (giveUpGoneReviews), where every other failure of a read holds the recording back
// (KeptReviewHold).
type ReviewGone struct {
	Status int
	Err    error
}

func (e *ReviewGone) Error() string {
	return fmt.Sprintf("GitHub answered %d, so the review is gone: %v", e.Status, e.Err)
}

func (e *ReviewGone) Unwrap() error { return e.Err }

// keptReviewRetry is the retryable error of a recorder whose last local attempt still found a
// review kept after its reads: a RetryLater that is Waiting, which a consumer naks at its delay and
// records as a delivery that ended (waitsForRecording), and which a read job's row retries on its
// backoff.
func keptReviewRetry(err error) error {
	return &RetryLater{After: time.Second, Waiting: true, Err: err}
}

// BootWithout is the boot's fact without its read of the pull request held holds back, and true;
// a boot that read no such pull request answers false. The boot read every pull request its
// running issues link, and one pull request whose kept review cannot be read must not hold back
// the rest of the boot (the claims it starts, its sweep, the repair after it): the boot's caller
// (the daemon's workflowRuntime.booted) applies the boot again without it, so each run leaves out
// one more read and the boot ends within one run more than it has reads. Left out of the reads,
// the pull request stays unrecorded with its facts kept, and the boot's take of its links queues
// that pull request's link read, as it queues a link whose read failed (workflow's
// takeBootLinks). That read records it, on its own schedule.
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

// readBackKinds are the kinds kept unread and read back from GitHub before the recorder's
// transaction applies them (resolveKeptReviews).
var readBackKinds = []string{keptReview, keptChecks, keptMerged}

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
	case PullRequestReview:
		return keptReview, f.Repo, f.Number, true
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

// decodeKeptAs is raw decoded as a fact of type F.
func decodeKeptAs[F Fact](raw []byte) (Fact, error) {
	var f F
	err := json.Unmarshal(raw, &f)
	return f, err
}

// PullRequestNamesOf is repo and the other name of the configured rename pair that names it, the
// names one pull request's facts can carry: the keep reads them under its consumer's renames, and a
// recording under its engine's (workflow.Engine.PullRequestNames).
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

// recordedPullRequests is each pull request a recorder fact can record, with its point: an
// opened's, a link read's, each pull request a branch read found open, and each pull request the
// boot's link reads read. Every other fact records none. It is the one list of the recorders: the
// identity keys (pullRequestNumbers) and the recording points (recordingPoints) both read it.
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

// ReviewResolver is the handler that reads a kept review or checks settlement back from GitHub
// before the recorder's transaction applies it (the workflow engine, with the daemon's readers):
// ResolveKeptReview answers the review as GitHub answers it with its author's permission read, as
// the consumer reads a recorded pull request's review (ResolveReview), and a ReviewGone where
// GitHub answers the permission read 410; ResolveKeptChecks answers the settlement as GitHub
// answers its commit's checks (ReadChecksBack); PullRequestNames answers the names a pull request
// of repo can be kept under, repo and the other name of its configured rename pair; Project is the
// project whose daemon records the pull request, whose kept facts alone its recording applies
// (record.TakeKeptPullRequestFacts takes the recording issue's project's); GiveUpGoneReview gives
// up, in the recording's transaction, a kept review GitHub reports gone, as the daemon's records do
// (record.Store.GiveUpGoneKeptReview, which wakes the notice that counts it on commit); and Logger
// is the daemon's log, where a recording writes that give-up's line and each contradiction. A
// recorder whose handlers hold none applies kept reviews and settlements as they were kept.
type ReviewResolver interface {
	ResolveKeptReview(ctx context.Context, review PullRequestReview) (GitHubAnswer[PullRequestReview], error)
	ResolveKeptChecks(ctx context.Context, checks PullRequestChecks) (GitHubAnswer[PullRequestChecks], error)
	ResolveKeptMerge(ctx context.Context, merged PullRequestMerged) (GitHubAnswer[PullRequestMerged], error)
	PullRequestNames(repo string) []string
	Project() string
	GiveUpGoneReview(ctx context.Context, tx pgx.Tx, id int64, lastError string) (record.IntakeFailure, bool, error)
	Logger() *slog.Logger
}

// resolvingKeptReviewKey marks the context of a kept fact's reads (resolveKeptReviews).
type resolvingKeptReviewKey struct{}

// ResolvingKeptReview says whether ctx is the context of a kept fact's reads, made just before
// the transaction that records its pull request: a reader that skips a review of a pull request the
// record does not hold (the daemon's reviewedRepository) reads this one all the same.
func ResolvingKeptReview(ctx context.Context) bool {
	resolving, _ := ctx.Value(resolvingKeptReviewKey{}).(bool)
	return resolving
}

// ResolveReview is review as GitHub answers it (ReadReviewBack, by read), with its author's write
// access then read by permission (ResolveAuthorCanWrite): the reads a review takes before it
// applies, which the consumer makes for a recorded pull request's review and a recorder makes for a
// kept one. A review GitHub contradicts whole is answered as not applying, with no permission read.
func ResolveReview(ctx context.Context, review PullRequestReview, read ReadReviewFunc,
	permission func(context.Context, PullRequestReview) (bool, error)) (GitHubAnswer[PullRequestReview], error) {
	answer, err := ReadReviewBack(ctx, read, review)
	if err != nil || !answer.Applies {
		return answer, err
	}
	answer.Fact, err = ResolveAuthorCanWrite(ctx, answer.Fact, permission)
	return answer, err
}

// keptResolution is what a recorder's reads before its transaction made of the reviews and checks
// settlements kept for the pull requests it can record: each review and settlement as GitHub
// answers it, by its kept row's id; each one GitHub contradicts, with the contradiction, by its
// kept row's id, which the recording applies nothing of; each review GitHub reported gone, by its
// kept row's id, which the recording gives up (giveUpGoneReviews); and the resolver, nil where its
// handlers hold none.
type keptResolution struct {
	resolver     ReviewResolver
	reviews      map[int64]PullRequestReview
	checks       map[int64]PullRequestChecks
	merges       map[int64]PullRequestMerged
	contradicted map[int64]string
	gone         map[int64]goneReview
}

func newKeptResolution(resolver ReviewResolver) keptResolution {
	return keptResolution{resolver: resolver, reviews: map[int64]PullRequestReview{}, checks: map[int64]PullRequestChecks{},
		merges: map[int64]PullRequestMerged{}, contradicted: map[int64]string{}}
}

// goneReview is a kept review GitHub reported gone at a recorder's reads: the pull request it is
// kept for (number, under names), its event, and the read's answer (status) and error.
type goneReview struct {
	number          int
	names           []string
	source, eventID string
	status          int
	err             error
}

// reviewResolverOf is the ReviewResolver among handlers, nil for none.
func reviewResolverOf(handlers []Handler) ReviewResolver {
	for _, handler := range handlers {
		if resolver, ok := handler.(ReviewResolver); ok {
			return resolver
		}
	}
	return nil
}

// resolveKeptReviews reads, in a read-only transaction of its own, the reviews, checks settlements
// and merges kept for prs, the pull requests a fact can record, under each pull request's names,
// and reads each back from GitHub with resolver, outside any transaction. A merge kept at or
// before its pull request's recording point (points, recordingPoints) is read nothing of: the
// replay drops it as older (replayRecorded), so its read would cost GitHub a read and could hold
// the recording back for a fact that cannot apply. No pull requests, and handlers with no resolver,
// read nothing. A review whose permission read GitHub answered 410 (ReviewGone) is marked gone, for
// the recording to give up; any other read that fails answers a KeptReviewHold naming the pull
// request it holds back.
func resolveKeptReviews(ctx context.Context, pool store.TxPool, prs []PullRequestLink, points map[PullRequestLink]StreamPoint,
	resolver ReviewResolver) (keptResolution, error) {
	resolution := newKeptResolution(resolver)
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
			rows, err := record.KeptToReadBack(ctx, tx, resolver.Project(), names, pr.Number)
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
		var recordedAt StreamPoint
		for _, name := range of.names {
			if at, ok := points[pointKey(name, of.pr.Number)]; ok {
				recordedAt = at
				break
			}
		}
		for _, row := range of.rows {
			if slices.Contains(stateKinds, row.Kind) && recordedAt.Known() && !recordedAt.Before(keptPoint(row)) {
				continue
			}
			fact, err := decodeKept(row.Kind, row.Fact)
			if err != nil {
				return resolution, err
			}
			var applies bool
			var contradiction string
			switch f := fact.(type) {
			case PullRequestReview:
				var answer GitHubAnswer[PullRequestReview]
				answer, err = resolver.ResolveKeptReview(reading, f)
				applies, contradiction = answer.Applies, answer.Contradiction
				if err == nil && applies {
					resolution.reviews[row.ID] = answer.Fact
				}
			case PullRequestChecks:
				var started time.Time
				if started, err = databaseNow(ctx, pool); err != nil {
					return resolution, err
				}
				var answer GitHubAnswer[PullRequestChecks]
				answer, err = resolver.ResolveKeptChecks(reading, f)
				applies, contradiction = answer.Applies, answer.Contradiction
				if err == nil && applies {
					answer.Fact.Generation = started.UnixMicro()
					resolution.checks[row.ID] = answer.Fact
				}
			case PullRequestMerged:
				var answer GitHubAnswer[PullRequestMerged]
				answer, err = resolver.ResolveKeptMerge(reading, f)
				applies, contradiction = answer.Applies, answer.Contradiction
				if err == nil && applies {
					resolution.merges[row.ID] = answer.Fact
				}
			}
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
				return resolution, &KeptReviewHold{PullRequest: of.pr, Source: row.Source, EventID: row.EventID, Err: err, names: of.names, rowID: row.ID, kind: row.Kind}
			}
			if !applies {
				resolution.contradicted[row.ID] = contradiction
			} else if contradiction != "" {
				resolver.Logger().Warn(GitHubContradictionLine, "source", row.Source, "event_id", row.EventID, "kind", row.Kind, "applies", true, "contradiction", contradiction)
			}
		}
	}
	return resolution, nil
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

// recording is what ApplyFact keeps of one fact's transaction for its recorders: the identity locks
// it holds, the point at which it records each pull request, the kept reviews its reads resolved,
// and the pull requests its handlers recorded (NoteRecorded), whose kept facts it applies after
// them (replayRecorded).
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
		if _, unread := ctx.Value(unreadFactKey{}).(bool); unread && slices.Contains(readBackKinds, kind) {
			return false, false, recordingWait("the fact's pull request was recorded after the consumer read it unrecorded; its next delivery reads it back from GitHub")
		}
		if checks, ok := fact.(PullRequestChecks); ok && checks.Unread {
			if applies, err := settlementApplies(ctx, tx, names, number, checks.HeadSHA); err != nil || applies {
				if err != nil {
					return false, false, err
				}
				return false, false, recordingWait("the settlement's head became one a settlement applies to after the consumer looked; its next delivery reads it back from GitHub")
			}
		}
		recordedAt := StreamPoint{Created: created, Seq: seq}
		if slices.Contains(stateKinds, kind) && recordedAt.Known() && !recordedAt.Before(message.point) {
			store.OnCommit(ctx, func() {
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
	store.OnCommit(ctx, func() {
		slog.Debug("intake: a fact of a pull request the daemon does not record yet is kept",
			"source", source, "event_id", eventID, "kind", kind, "repo", repo, "number", number, "stream_seq", message.point.Seq)
	})
	return true, false, nil
}

// settlementApplies says whether pull request number, recorded under one of names, now stands at
// head or holds a head run: where a settlement of head applies, as recordedPullRequest asked before
// the fact's transaction.
func settlementApplies(ctx context.Context, tx pgx.Tx, names []string, number int, head string) (bool, error) {
	for _, name := range names {
		recorded, runOpen, found, err := record.PullRequestHead(ctx, tx, name, number)
		if err != nil || found {
			return found && (recorded == head || runOpen), err
		}
	}
	return false, nil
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

// repo is the first of the names the refused recording gave, the repository a rerun reads its kept
// reviews under (with the other name of its pair, ReviewResolver.PullRequestNames).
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

// replayRecorded applies, after the handlers of the fact that recorded them, the kept facts of each
// pull request rec recorded, in stream order and through the same handlers, each with its own
// settlers: a state kind only where it is newer than the recording point, a settlement, a dequeue
// and a review whatever their point, a merge, a review and a settlement as GitHub answered the
// recorder's reads of them, and nothing of one GitHub contradicted, whose processed mark, written
// when it was kept, is forgotten so the real event of its id applies when it comes, and whose line
// is written once tx commits. A kept review those reads found gone is given up first
// (giveUpGoneReviews). A kept fact those reads did not read was kept after them, and the attempt
// fails (errKeptReviewUnresolved) for ApplyFact to run again. Every kept fact of the pull request
// is deleted. A pull request recorded at no known point (a test that applies an opened with no
// position) applies every kept fact, so none is lost.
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
		var applied, older, contradicted int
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
			if slices.Contains(readBackKinds, row.Kind) && rec.resolved.resolver != nil {
				if contradiction, ok := rec.resolved.contradicted[row.ID]; ok {
					if err := record.NewStore().ForgetProcessed(ctx, tx, row.Source, row.EventID); err != nil {
						return err
					}
					contradicted++
					logger := rec.resolved.resolver.Logger()
					store.OnCommit(ctx, func() {
						logger.Warn(GitHubContradictionLine, "source", row.Source, "event_id", row.EventID, "kind", row.Kind, "applies", false, "contradiction", contradiction)
					})
					continue
				}
				resolved, ok := rec.resolved.answered(row)
				if !ok {
					held := &KeptReviewHold{PullRequest: PullRequestLink{Number: pr.number}, Source: row.Source, EventID: row.EventID, names: pr.names, kind: row.Kind}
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
		store.OnCommit(ctx, func() {
			slog.Info("intake: a pull request was recorded, and the facts kept for it applied in stream order",
				"repo", strings.Join(pr.names, ","), "number", pr.number, "recorded_seq", pr.point.Seq, "applied", applied, "older", older, "contradicted", contradicted)
		})
	}
	return nil
}

// answered is GitHub's answer the recorder's reads made of row, a kept review or checks settlement,
// and false where they read none of it.
func (r keptResolution) answered(row record.KeptPullRequestFact) (Fact, bool) {
	switch row.Kind {
	case keptReview:
		review, ok := r.reviews[row.ID]
		return review, ok
	case keptChecks:
		checks, ok := r.checks[row.ID]
		return checks, ok
	case keptMerged:
		merged, ok := r.merges[row.ID]
		return merged, ok
	}
	return nil, false
}

// giveUpGoneReviews gives up, in tx, the recorder's, each review kept for pr that the recorder's
// reads found gone (keptResolution.gone): the kept row goes whole into the intake's give-up records
// as given up gone, counted as every give-up is, through the resolver's records
// (ReviewResolver.GiveUpGoneReview), which wake the notice that counts it once tx commits; and the
// review's fact mark is forgotten, as a review the consumer gives up was never marked, so a replay
// of the record reads GitHub again and applies the review once GitHub answers. The give-up line,
// written once tx commits, names the review's event id and GitHub's answer.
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
		store.OnCommit(ctx, func() {
			logGiveUp(logger, given, uint64(given.Deliveries), gone.err.Error(), "answer", gone.status, "pull_request", pr.number)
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
	// AfterKeptReviewsResolved runs after a recorder's reads of its kept reviews (resolveKeptReviews)
	// and before its transaction, with the attempt it is of, from 1 to keptReviewAttempts.
	AfterKeptReviewsResolved func(ctx context.Context, source, eventID string, fact Fact, attempt int)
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
	// Unserialized takes away the fact lock and the pool's turn, so only the identity lock can put a
	// fact that keeps and a recorder in series.
	Unserialized bool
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
	before := c.spec.Now().Add(-bound)
	ctx = store.ForConcurrentWorker(ctx)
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
