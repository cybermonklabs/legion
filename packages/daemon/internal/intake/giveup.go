package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	// defaultNakDelayCap is the longest wait before a failed message's next delivery (nakDelay):
	// a message whose cause clears is applied within 5 minutes of the fix, and an hour of failure
	// costs about 20 deliveries rather than the 3,600 a flat second costs. The longest run measured
	// in production, 850 deliveries of one message in 15.4 minutes, becomes about 11.
	defaultNakDelayCap = 5 * time.Minute
	// defaultGiveUpDeliveries is the delivery count a failing message is given up at once its first
	// failure is defaultGiveUpAfter old (giveUpDue): a message that only waits out GitHub's rate
	// limit is then given up after 20 such waits, and not at its second delivery after one long
	// wait.
	defaultGiveUpDeliveries = 21
	// defaultGiveUpAfter is how old a failing message's first failure is before it is given up:
	// longer than a PostgreSQL failover or a daemon restart, which take minutes, and equal to
	// GitHub's primary rate-limit window, the cap githubrest's retryAfter puts on a wait it reads
	// from the reset time. With defaultNakDelayCap and a NakDelay of 1 s the count and the hour
	// meet at the 21st delivery, about 64 minutes after the first.
	defaultGiveUpAfter = time.Hour
	// defaultRetentionMargin is how long before the stream would delete a message its next
	// delivery has to come for the daemon not to give the message up at once (retentionEnds). The
	// give-up's commit and termination take milliseconds; the minute covers the server's clock,
	// which stamps the stored time and deletes by it, standing apart from the daemon's.
	defaultRetentionMargin = time.Minute
	// failureSweepEvery is how often the sweep (failureSweep) reads each consumer's ack floor.
	// It gives up an open failure at its second pass below the floor, so a message the consumer
	// moved past is given up within two of these and one floor read (consumerLagBound), under the
	// 5 minutes R1 of dispatch://INFRA-1575 allows; a pass costs one CONSUMER.INFO and one indexed
	// read per consumer.
	failureSweepEvery = time.Minute
	// stopGiveUpBound bounds the write a daemon stop still makes (consumerRun.failed): the give-up
	// of a message the stream would delete before the daemon is back, or the failure of a recorder
	// whose kept review's read failed, with its hold (recordFailure). Each is one transaction of a
	// few statements, which takes milliseconds, so a stop waits no longer than this for a PostgreSQL
	// that does not answer.
	stopGiveUpBound = 2 * time.Second
)

const (
	// giveUpLine is the one line at error level each give-up writes.
	giveUpLine = "intake: a message was given up"
	// giveUpErrorInFull is the message of the lines storetext.LogWhole writes of a give-up's
	// error, which the record and giveUpLine cut at storetext.FarSideErrorRunes.
	giveUpErrorInFull = "intake: a given-up message's error in full; the record and the give-up line keep its start"
)

// nakDelay is how long JetStream waits before it delivers again a message whose delivery
// delivered failed: spec.NakDelay doubled for each delivery before this one while that is below
// spec.NakDelayCap, and the cap once it reaches it, so no delivery count overflows the doubling. A
// count of 0, a delivery whose metadata did not parse, waits the cap.
func nakDelay(delivered uint64, spec ConsumerSpec) time.Duration {
	if delivered == 0 {
		return spec.NakDelayCap
	}
	delay := spec.NakDelay
	for range delivered - 1 {
		if delay > spec.NakDelayCap-delay {
			return spec.NakDelayCap
		}
		delay *= 2
	}
	return min(delay, spec.NakDelayCap)
}

// retryDelay is the nak delay of delivery delivered, which failed with err: nakDelay, or the wait
// a RetryLater in err names when that is longer, whole, with no cap. A RetryLater that is Waiting
// is no failure, so its delay does not grow with delivered: it is its own wait, or spec.NakDelay
// when that is longer, at every delivery. waiting is whether err is a RetryLater that is Waiting,
// which is no failure.
func retryDelay(delivered uint64, spec ConsumerSpec, err error) (delay time.Duration, waiting bool) {
	var later *RetryLater
	if errors.As(err, &later) && later.Waiting {
		return max(spec.NakDelay, later.After), true
	}
	delay = nakDelay(delivered, spec)
	if later != nil && later.After > delay {
		delay = later.After
	}
	return delay, false
}

// giveUpDue says whether a decoded message JetStream has delivered delivered times, whose first
// failure was at firstFailed, is given up at now: both the count and the hour are reached.
func giveUpDue(delivered uint64, firstFailed, now time.Time, spec ConsumerSpec) bool {
	return delivered >= uint64(spec.GiveUpDeliveries) && now.Sub(firstFailed) >= spec.GiveUpAfter
}

// retentionEnds says whether the stream, which keeps a message for maxAge from stored, would delete
// it, less margin, before its next delivery at next. A stream that keeps messages for ever (a
// MaxAge of 0) deletes none.
func retentionEnds(stored, next time.Time, maxAge, margin time.Duration) bool {
	return maxAge > 0 && stored.Add(maxAge-margin).Before(next)
}

// didNotEndError is the last error of a message given up because delivery did not end in a
// recorded failure: the daemon's own sentence, then the last error a delivery that ended recorded,
// where there is one. The sentence names both ways it arises: the daemon stopped or crashed while
// the delivery ran, or the delivery's failure was handled and its record not written (recordFailure
// could not begin its transaction or note the failure, or noteRedelivery's give-up rolled back).
func didNotEndError(delivery uint64, recorded string) string {
	sentence := fmt.Sprintf("delivery %d did not end in a recorded failure: the daemon stopped or crashed while it ran, or the record of its failure was not written", delivery)
	if recorded == "" {
		return sentence
	}
	return sentence + "; the last recorded error: " + recorded
}

// remadeFailures is, for each durable consumer createConsumer made again at a stored position in
// this boot, the stream sequences of the open failures it had then. Such a consumer delivers
// those messages again with a delivery count of 1, and this is what says one may have an open
// failure for its success to delete (consumerRun.mayHaveFailed). It is read once, as the consumer
// is made again, so the ordinary delivery costs no statement. SetRepositories can make the GitHub
// consumer again while Run reads, so it is kept under mu.
type remadeFailures struct {
	mu   sync.Mutex
	seqs map[remadeFailure]struct{}
}

type remadeFailure struct {
	consumer string
	seq      uint64
}

func (r *remadeFailures) add(consumer string, failures []record.OpenFailure) {
	if len(failures) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seqs == nil {
		r.seqs = map[remadeFailure]struct{}{}
	}
	for _, failure := range failures {
		r.seqs[remadeFailure{consumer, failure.StreamSeq}] = struct{}{}
	}
}

func (r *remadeFailures) has(consumer string, seq uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.seqs[remadeFailure{consumer, seq}]
	return ok
}

// forget drops consumer's seq once its message succeeded and its open failure is gone.
func (r *remadeFailures) forget(consumer string, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.seqs, remadeFailure{consumer, seq})
}

// readRemadeFailures adds to remade every open failure consumer has, which createConsumer is
// making again at a stored position.
func readRemadeFailures(ctx context.Context, pool store.TxPool, project, consumer string, remade *remadeFailures) error {
	var failures []record.OpenFailure
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		failures, err = record.NewStore().ListPassedFailures(ctx, tx, project, consumer, math.MaxUint64)
		return err
	}); err != nil {
		return fmt.Errorf("read the open failures of durable consumer %s: %w", consumer, err)
	}
	remade.add(consumer, failures)
	return nil
}

// consumerRun is what consumeMessage reads beside the message: the consumers' spec, the
// repositories GitHub intake hears now, the decoder's index of the pull requests the issues link
// (linkIndex), the pool, how long the stream keeps a message (its MaxAge, 0 for ever), when the
// stream was created (a kept fact's stream position, kept.go), the issue names the consumer read
// (issueNames), the open failures of the consumers made again in this boot (remadeFailures), the
// event ids of the checks settlements the decoder refused whose drop the consumer logged, the last
// DroppedSettlementsKept of them, and the facts it applied (appliedEvents).
type consumerRun struct {
	spec         ConsumerSpec
	repositories []ghrepo.Repository
	links        *linkIndex
	pool         store.TxPool
	maxAge       time.Duration
	created      time.Time
	names        *issueNames
	remade       *remadeFailures
	refused      *RecentKeys[string]
	applied      *appliedEvents
}

type failedEventOwner struct {
	Issue          string
	Claim          claim.Token
	Role           claim.Role
	RetainedReport bool // a report can settle a batch without one destination issue
}

func (r consumerRun) ownerOf(ctx context.Context, tx pgx.Tx, failing record.IntakeMessage, decoded decodedMessage) (failedEventOwner, error) {
	return ownerOfFailedEvent(ctx, tx, failing, decoded, r.spec.Renames)
}

// ownerOfFailedEvent runs only when a delivery fails or a retained failure is settled. It does
// not treat a failed database read as evidence that nobody owns the event.
func ownerOfFailedEvent(ctx context.Context, tx pgx.Tx, failing record.IntakeMessage, decoded decodedMessage, renames ghrepo.Renames) (failedEventOwner, error) {
	token, err := claim.ProjectToken(failing.Project)
	if err != nil {
		return failedEventOwner{}, err
	}
	if letter, ok := decoded.Fact.(ControllerNoticeDeadLetter); ok {
		id, _, valid := record.ParseOutboxKey(letter.Key)
		if !valid {
			return failedEventOwner{}, nil
		}
		matched, err := store.HasControllerNoticeForReport(ctx, tx, failing.Project, id, letter.Key)
		return failedEventOwner{RetainedReport: matched}, err
	}
	records := record.NewStore()
	owner := failedEventOwner{Issue: decoded.IssueKey, Role: claim.RoleArchitect}
	if failing.Subject == legionWakeSubject || failing.Consumer == handoffConsumerName(token) {
		var session, role string
		if failing.Subject == legionWakeSubject {
			wake, ok := decoded.Fact.(ListenerWake)
			if !ok {
				var envelope envoyEnvelope
				if json.Unmarshal(failing.Payload, &envelope) == nil && envelope.Source == "envoy" {
					fact, _ := decodeListenerWake(envelope.EventID, failing.Project, envelope.Payload)
					wake, _ = fact.(ListenerWake)
				}
			}
			switch wake.Kind {
			case ListenerWakeRole:
				role = wake.Role
			case ListenerWakeAgent, ListenerWakeFollowed:
				session = wake.Session
			}
		} else if handoff, err := handoffOn(failing.Subject, token, failing.Payload); err == nil {
			session = handoff.TargetSession
		}
		if session == "" && role == "" {
			return failedEventOwner{}, nil
		}
		// These reads use the transaction, not the pool attached to the store.
		pods, err := new(store.Store).PodRecordsOf(failing.Project)
		if err != nil {
			return failedEventOwner{}, err
		}
		var named supervise.Claim
		var found bool
		if role != "" {
			named, found, err = pods.ClaimByToken(ctx, tx, role)
		} else {
			named, found, err = pods.ClaimBySession(ctx, tx, session)
		}
		if err != nil || !found {
			return failedEventOwner{}, err
		}
		owner = failedEventOwner{Issue: named.Issue, Claim: named.Token, Role: named.Role}
	} else if key, _, ok := subjectforms.IssueEventKey(failing.Subject); ok && owner.Issue == "" {
		owner.Issue = key
	}

	repo, number, branch := failedPullRequest(failing, decoded.Fact)
	if number > 0 && decoded.Fact == nil && isStreamSubject(failing.Subject) && strings.Contains(repo, "_") {
		repo, err = records.RetainedStreamRepository(ctx, tx, repo, number)
		if err != nil || repo == "" {
			return failedEventOwner{}, err
		}
	}
	if owner.Issue == "" && number > 0 {
		pr, err := ghrepo.Under(renames, repo, func(name string) (*record.PullRequest, error) {
			return records.PullRequestRowByNumber(ctx, tx, name, number)
		})
		if err != nil {
			return failedEventOwner{}, err
		}
		if pr != nil {
			owner.Issue = pr.Issue
			branch = ""
		}
		if pr == nil && branch != "" {
			link, err := ghrepo.Under(renames, repo, func(name string) (*record.PullRequestLink, error) {
				return records.PullRequestLinkOf(ctx, tx, name, number)
			})
			if err != nil {
				return failedEventOwner{}, err
			}
			if link != nil && link.Refused == "" {
				owner.Issue = link.Issue
				branch = ""
			}
		}
	}
	if owner.Issue == "" && branch != "" {
		owner.Issue, _ = claim.BranchIssue(branch)
	}
	if !projectIssueKey(owner.Issue, failing.Project) {
		return failedEventOwner{}, nil
	}
	issue, err := records.Issue(ctx, tx, owner.Issue)
	if err != nil || issue == nil || issue.Project != failing.Project {
		return failedEventOwner{}, err
	}
	if branch != "" {
		// An opening can fail before it writes the PR row. A branch-shaped name alone does not
		// make the event the issue's: the same repository and recorded branch must own it.
		if !renames.Same(issue.GitHubRepo, repo) {
			return failedEventOwner{}, nil
		}
		plan, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil || !plan.HoldsBranch(*issue, issue.GitHubRepo, branch) {
			return failedEventOwner{}, err
		}
	}
	return owner, nil
}

// Use the decoded name when available (it can already be the recorded name after a GitHub
// rename). Older failures and the sweep have only the retained Envoy delivery.
func failedPullRequest(message record.IntakeMessage, fact Fact) (repo string, number int, branch string) {
	if _, repo, number, ok := keptKindOf(fact); ok {
		return repo, number, ""
	}
	switch f := fact.(type) {
	case PullRequestOpened:
		return f.Repo, f.Number, f.Branch
	case PullRequestDraft:
		return f.Repo, f.Number, ""
	case PullRequestReviewRequests:
		return f.Repo, f.Number, ""
	case PullRequestConflictSeen:
		return f.Repo, f.Number, ""
	case PullRequestStreamRead:
		return f.Repo, f.Number, ""
	case PullRequestUnwatched:
		return f.Repo, f.Number, ""
	case Push:
		return f.Repo, 0, f.Branch
	}
	if !strings.HasPrefix(message.Subject, githubSubjectPrefix) {
		return "", 0, ""
	}
	var envelope envoyEnvelope
	if json.Unmarshal(message.Payload, &envelope) != nil {
		return "", 0, ""
	}
	if isStreamSubject(message.Subject) {
		parts := strings.Split(message.Subject, ".")
		if len(parts) == 7 && streamNumber.MatchString(parts[5]) && message.EventSource != "" && streamTypeSources[parts[6]] == envelope.Source && envelope.Source != "" {
			number, _ := strconv.Atoi(parts[5])
			return parts[2] + "/" + parts[3], number, ""
		}
		return "", 0, ""
	}
	if envelope.Source != "github" {
		return "", 0, ""
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal([]byte(envelope.Payload), &payload) != nil {
		return "", 0, ""
	}
	repo, _ = rawString(payload, "repo")
	if _, err := ghrepo.Parse("the failed event's repository", repo); err != nil {
		return "", 0, ""
	}
	kind, _ := rawString(payload, "kind")
	switch kind {
	case "pr", "checks", "review":
		number, _ = rawNumber(payload, "number")
		if action, _ := rawString(payload, "action"); kind == "pr" && (action == "opened" || action == "reopened") {
			if head, _ := rawString(payload, "head_repo"); strings.EqualFold(head, repo) {
				branch, _ = rawString(payload, "head_ref")
			}
		}
		return repo, number, branch
	case "push":
		ref, _ := rawString(payload, "ref")
		branch, _ := strings.CutPrefix(ref, "refs/heads/")
		return repo, 0, branch
	}
	return "", 0, ""
}

// QueueGivenUpNotice uses a retained give-up's original message to find its current owner. It
// queues nothing when ownership cannot be established and returns read errors to the caller.
func QueueGivenUpNotice(ctx context.Context, tx pgx.Tx, given record.IntakeFailure, renames ghrepo.Renames, now time.Time) error {
	return QueueGivenUpNoticeThrough(ctx, tx, given, renames, now, nil)
}

// QueueGivenUpNoticeThrough queues a retained give-up through the caller's commit-scoped outbox.
func QueueGivenUpNoticeThrough(ctx context.Context, tx pgx.Tx, given record.IntakeFailure, renames ghrepo.Renames, now time.Time,
	enqueue func(context.Context, pgx.Tx, record.OutboxRow) error) error {
	owner, err := ownerOfFailedEvent(ctx, tx, given.IntakeMessage, decodedMessage{}, renames)
	if err != nil {
		return err
	}
	return queueGivenUpNotice(ctx, tx, given, owner, now, enqueue)
}

// QueueGoneReviewNotice uses the issue of the pull request just recorded. The review's original
// envelope is kept for replay, but its repository name is not the recording's identity.
func QueueGoneReviewNotice(ctx context.Context, tx pgx.Tx, given record.IntakeFailure, issue string, now time.Time,
	enqueue func(context.Context, pgx.Tx, record.OutboxRow) error) error {
	if !projectIssueKey(issue, given.Project) {
		return fmt.Errorf("give-up %d's issue %q is not in project %s", given.ID, issue, given.Project)
	}
	return queueGivenUpNotice(ctx, tx, given, failedEventOwner{Issue: issue, Role: claim.RoleArchitect}, now, enqueue)
}

func queueGivenUpNotice(ctx context.Context, tx pgx.Tx, given record.IntakeFailure, owner failedEventOwner, now time.Time,
	enqueue func(context.Context, pgx.Tx, record.OutboxRow) error) error {
	if owner.Issue == "" {
		return nil
	}
	records := record.NewStore()
	marked, err := records.MarkProcessed(ctx, tx, "intake-given-up-notice", given.Project+":"+strconv.FormatInt(given.ID, 10))
	if err != nil || !marked {
		return err
	}
	if enqueue == nil {
		enqueue = records.Enqueue
	}
	reason := fmt.Sprintf("Legion could not process this event and stopped retrying it. Read the record with `legion intake` and act on the event yourself if it matters.\n\n"+
		"Record %d; consumer %s; subject %s; stream sequence %d; event ID %q; deliveries %d; reason %s.",
		given.ID, given.Consumer, storetext.Text(given.Subject), given.StreamSeq, given.EventID, given.Deliveries, given.GiveUpReason)
	row, err := record.NewOutboxRow(owner.Issue, record.Notice{
		Kind: record.EventGivenUpNotice, Role: owner.Role, Claim: owner.Claim, Reason: reason,
	}, now)
	if err != nil {
		return err
	}
	return enqueue(ctx, tx, row)
}

// The answer loop records failed hand-offs even to sessions Legion does not run (consumeHandoff).
// A watched run's alert delivery also retries independent of issue ownership (consumeMessage).
func failureNeedsOwner(failing record.IntakeMessage, decoded decodedMessage) bool {
	token, err := claim.ProjectToken(failing.Project)
	return (err != nil || failing.Consumer != handoffConsumerName(token)) &&
		(decoded.Fact != nil || decoded.Source != "github")
}

// streamMessage is what the keep and the recording read of a delivery (kept.go): its stream
// position on the stream the consumer opened, the consumer's clock as it handles it, and the
// message as a give-up record holds it, built only where a fact is kept. Metadata that did not
// parse carries none.
func (r consumerRun) streamMessage(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata) context.Context {
	if metadata == nil {
		return ctx
	}
	return withStreamMessage(ctx, streamMessage{project: r.spec.Project, point: StreamPoint{Created: r.created, Seq: metadata.Sequence.Stream},
		renames: r.spec.Renames, at: r.spec.Clock.Now(), message: func() record.IntakeMessage { return r.intakeMessage(message, metadata, "", "") }})
}

// logicalConsumer is the logical name of the durable that delivered a message, its physical name
// cut at its last '~' (consumernames.LogicalOf): the name its position, its open failures, its
// give-ups and the memory of the durables made again (remadeFailures) are kept under. On fresh
// names each creation of a durable is a name of its own, and a message one creation failed is the
// next creation's to clear; a fixed name is its own logical name, so the rows written on fixed
// names are the same.
func logicalConsumer(metadata *jetstream.MsgMetadata) string {
	return consumernames.LogicalOf(metadata.Consumer)
}

// intakeMessage is the message of a delivery whose metadata parsed as the record keeps it, with
// the fact's source and event id where it decoded, on the stream the consumer opened.
func (r consumerRun) intakeMessage(message jetstream.Msg, metadata *jetstream.MsgMetadata, source, eventID string) record.IntakeMessage {
	failing := r.messageIdentity(message, metadata, source, eventID)
	failing.Headers = record.IntakeHeaders(message.Headers())
	return failing
}

func (r consumerRun) messageIdentity(message jetstream.Msg, metadata *jetstream.MsgMetadata, source, eventID string) record.IntakeMessage {
	return record.IntakeMessage{Project: r.spec.Project, Consumer: logicalConsumer(metadata), Subject: message.Subject(),
		StreamSeq: metadata.Sequence.Stream, StreamCreated: r.created, StoredAt: metadata.Timestamp,
		Payload: message.Data(), EventSource: source, EventID: eventID}
}

// mayHaveFailed says whether a delivery's message may have an open failure: JetStream has
// delivered it before, or a consumer made again in this boot delivers a message that had one.
func (r consumerRun) mayHaveFailed(metadata *jetstream.MsgMetadata) bool {
	return metadata != nil && (metadata.NumDelivered >= 2 || r.remade.has(logicalConsumer(metadata), metadata.Sequence.Stream))
}

// position is the stream position of a delivery, which ApplyFact and a give-up record, carrying
// whether its message may have an open failure; nil for metadata that did not parse.
func (r consumerRun) position(metadata *jetstream.MsgMetadata, mayHaveFailed bool) *streamPosition {
	if metadata == nil {
		return nil
	}
	return &streamPosition{project: r.spec.Project, consumer: logicalConsumer(metadata), seq: metadata.Sequence.Stream,
		time: metadata.Timestamp, openFailure: mayHaveFailed}
}

// cleared is a delivery that succeeded with no transaction, acknowledged: its open failure is
// deleted in a statement of its own. A delete that fails leaves the row to the sweep, which may
// give it up later, and a replay of it answers no fact, which closes it.
func (r consumerRun) cleared(ctx context.Context, metadata *jetstream.MsgMetadata) {
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	consumer := logicalConsumer(metadata)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().ClearIntakeFailure(ctx, tx, r.spec.Project, consumer, metadata.Sequence.Stream, metadata.Timestamp)
		return err
	}); err != nil {
		r.spec.Logger.Warn("intake: the open failure of a message acknowledged with no transaction was not deleted; the sweep may give it up",
			"consumer", consumer, "stream_seq", metadata.Sequence.Stream, "error", err)
		return
	}
	r.remade.forget(consumer, metadata.Sequence.Stream)
}

// undecodable terminates an unowned malformed event at once, or after the transaction
// records an owned give-up. A failed lookup or write asks JetStream to deliver it again.
func (r consumerRun) undecodable(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decodeErr error) bool {
	spec := r.spec
	delivered := deliveredCount(metadata)
	if metadata == nil {
		nakResolve(spec, message, delivered, "", nakOutcome("a message that does not decode has no metadata to record it under",
			"nak the message that does not decode", decodeErr))
		return false
	}
	terminate, err := r.recordUndecodable(pg.Worker(ctx, pg.ClassSupervise), message, metadata, decodeErr)
	if terminate {
		return termMessage(spec.Logger, message)
	}
	nakResolve(spec, message, delivered, "", nakOutcome("record the give-up of a message that does not decode",
		"nak the message that does not decode", errors.Join(err, decodeErr)))
	return false
}

// recordUndecodable is undecodable's transaction: it records message as given up and commits, and
// answers whether the message is to be terminated, recorded now or given up already. The
// termination follows the transaction's end. A record given up already writes nothing, so its
// message is terminated however its transaction ends.
func (r consumerRun) recordUndecodable(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decodeErr error) (bool, error) {
	now := r.spec.Clock.Now()
	givenUp := false
	failing := r.messageIdentity(message, metadata, "", "")
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var owner failedEventOwner
		if failureNeedsOwner(failing, decodedMessage{}) {
			var err error
			// A malformed Dispatch event can name its issue by subject. A valid GitHub
			// webhook envelope can name a recorded PR even if the review did not decode.
			identity := record.IntakeMessage{Project: failing.Project, Subject: failing.Subject}
			if strings.HasPrefix(failing.Subject, githubSubjectPrefix) && !isStreamSubject(failing.Subject) {
				var envelope envoyEnvelope
				if json.Unmarshal(failing.Payload, &envelope) == nil && envelope.valid(true) == nil {
					identity.Payload = failing.Payload
				}
			}
			owner, err = r.ownerOf(ctx, tx, identity, decodedMessage{})
			if err != nil {
				return err
			}
			if owner.Issue == "" {
				return nil
			}
		}
		failing.Headers = record.IntakeHeaders(message.Headers())
		given, recorded, err := record.NewStore().RecordUndecodable(ctx, tx, failing, int(metadata.NumDelivered), decodeErr.Error(), now)
		if err != nil {
			return err
		}
		if !recorded {
			givenUp = true
			return nil
		}
		return r.recordGiveUp(ctx, tx, metadata, given, owner, now, decodeErr.Error())
	})
	if givenUp {
		return true, nil
	}
	return err == nil, err
}

// noteRedelivery notes a redelivery before its handling (NoteRedelivery) and decides from the
// record whether the handler runs. A given-up record terminates its message. Once the bound is
// due, a delivery before this one that did not end gives the message up as did-not-end, so a
// message whose handling ends the daemon does not end it again. One exception: a recorder whose
// kept review's read failed (its hold, record.IntakeHeldReviewWithinBound) runs again after one
// delivery in a row that did not end, while that review is within the kept facts' bound
// (keptFactsBound). The hold stands until the fact's transaction that applies commits, deleting the
// open failure with it (record.ClearIntakeFailure), so a delivery a crash or a stop ended, in a read
// or in the apply, finds it. One such delivery is forgiven, and a second in a row, a crash loop, is
// given up. A failed note leaves the decision to the handler.
func (r consumerRun) noteRedelivery(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage) (decided, handled bool) {
	spec := r.spec
	delivered := metadata.NumDelivered
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	now := spec.Clock.Now()
	var givenUp, givingUp bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		failing := r.intakeMessage(message, metadata, decoded.Source, decoded.EventID)
		failure, err := record.NewStore().NoteRedelivery(ctx, tx, failing, int(delivered), now)
		if err != nil {
			return err
		}
		switch {
		case failure.GivenUp():
			givenUp = true
		case uint64(failure.EndedDelivery) < delivered-1 && giveUpDue(delivered-1, failure.FirstFailedAt, now, spec):
			held := false
			if uint64(failure.EndedDelivery)+2 >= delivered {
				if held, err = record.IntakeHeldReviewWithinBound(ctx, tx, failure.ID, now.Add(-keptFactsBound(r.maxAge))); err != nil {
					return err
				}
			}
			if !held {
				givingUp = true
				owner, err := r.ownerOf(ctx, tx, failing, decoded)
				if err != nil {
					return err
				}
				if owner.Issue == "" && !owner.RetainedReport && failureNeedsOwner(failing, decoded) {
					return record.NewStore().ClearInterruptedIntakeFailure(ctx, tx, spec.Project, failure.ID)
				}
				return r.giveUpOpen(ctx, tx, metadata, failure.ID, owner, record.GiveUpDidNotEnd, didNotEndError(delivered-1, failure.LastError), now)
			}
		}
		return nil
	})
	switch {
	case givenUp:
		return true, termMessage(spec.Logger, message)
	case givingUp && err != nil:
		nakResolve(spec, message, delivered, decoded.EventID, nakOutcome("give up a message whose delivery did not end",
			"nak the message whose give-up was not recorded", err))
		return true, false
	case givingUp:
		return true, termMessage(spec.Logger, message)
	case err != nil:
		r.noteFailed(message, decoded, "note a redelivery", err)
	}
	return false, false
}

// failed decides what becomes of a decoded message whose handling asked for a nak. A delivery
// ended by a daemon stop is naked with no write, except a recorder whose kept review's read failed
// (KeptReviewHold.readFailed) or a message the stream would delete before its next delivery: those
// are recorded on a detached context bounded by stopGiveUpBound. Every other failure is recorded,
// a delivery that ended as a wait among them (waitsForRecording), and the message given up where
// the bound or the retention says so (recordFailure); a failed write leaves the message to its
// nak. It answers whether the message left its consumer: terminated, with the termination sent.
func (r consumerRun) failed(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage, outcome messageOutcome) bool {
	spec := r.spec
	delivered := deliveredCount(metadata)
	if metadata == nil {
		nakResolve(spec, message, delivered, decoded.EventID, outcome)
		return false
	}
	now := spec.Clock.Now()
	wait, deferred := retryDelay(delivered, spec, outcome.err)
	retention := retentionEnds(metadata.Timestamp, now.Add(wait), r.maxAge, spec.RetentionMargin)
	stopping := ctx.Err() != nil
	var held *KeptReviewHold
	errors.As(outcome.err, &held)
	if stopping {
		if !retention && (held == nil || !held.readFailed()) {
			nakResolve(spec, message, delivered, decoded.EventID, outcome)
			return false
		}
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopGiveUpBound)
		defer cancel()
		ctx = detached
	}
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	terminate, err := r.recordFailure(ctx, message, metadata, decoded, outcome, held, now, retention, stopping, deferred)
	if err != nil {
		r.noteFailed(message, decoded, "record a failed delivery", err)
	}
	if terminate {
		return termMessage(spec.Logger, message)
	}
	nakResolve(spec, message, delivered, decoded.EventID, outcome)
	return false
}

// recordFailure is failed's transaction: it records the failure and gives the message up where
// the bound or the retention says so, and answers whether the message is to be terminated, given
// up now or given up already. The termination follows the transaction's end. A give-up that does
// not commit takes the failure's write back with it, so the failure is recorded again alone
// (noteFailureAlone), so the next delivery reads this one as ended. A stop leaves no failure
// except when failed passes it a held review or a message near retention. A record given up
// already writes nothing.
//
// held is the hold the failure is, nil for none. A recorder whose kept review's read failed
// (held.readFailed) records that review's id with the failure, its hold, so noteRedelivery can tell
// an interrupted retry. The hold goes with the open failure when a delivery's fact commits
// (record.ClearIntakeFailure, in the fact's transaction), and when the kept review is deleted (the
// foreign key). The transaction takes the review's row before the failure's
// (record.LockHeldReview), the order a delete of the review takes them in. A recorder any hold
// holds back, and a delivery that ended as a wait (waitsForRecording: a review that waits for its
// pull request's recording, a recorder whose kept reviews kept changing), is never given up at the
// bound, only at the retention: its record says only that the delivery ended, so the next delivery
// does not read it as one that did not end.
func (r consumerRun) recordFailure(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage,
	outcome messageOutcome, held *KeptReviewHold, now time.Time, retention, stopping, deferred bool) (bool, error) {
	spec := r.spec
	delivered := metadata.NumDelivered
	lastError := outcome.err.Error()
	failing := r.messageIdentity(message, metadata, decoded.Source, decoded.EventID)
	heldBack := held != nil || waitsForRecording(outcome.err) || deferred
	readFailed := held != nil && held.readFailed()
	waiting := heldBack && !readFailed
	var givenUp, givingUp, unowned bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var owner failedEventOwner
		if !waiting || retention {
			var err error
			owner, err = r.ownerOf(ctx, tx, failing, decoded)
			if err != nil {
				return err
			}
			if owner.Issue == "" && !owner.RetainedReport && !waiting && failureNeedsOwner(failing, decoded) {
				if r.mayHaveFailed(metadata) {
					// A redelivery can have an open row from its crash-accounting note.
					if _, err := record.NewStore().ClearIntakeFailure(ctx, tx, spec.Project, failing.Consumer, failing.StreamSeq, failing.StoredAt); err != nil {
						return err
					}
				}
				unowned = true
				return nil
			}
		}
		failing.Headers = record.IntakeHeaders(message.Headers())
		if readFailed {
			if err := record.LockHeldReview(ctx, tx, held.rowID, spec.Project); err != nil {
				return err
			}
		}
		failure, err := record.NewStore().NoteFailure(ctx, tx, failing, int(delivered), lastError, now)
		if err != nil {
			return err
		}
		if readFailed {
			if err := record.SetIntakeHeldReview(ctx, tx, failure.ID, held.rowID, spec.Project); err != nil {
				return err
			}
		}
		var reason record.IntakeGiveUpReason
		switch {
		case failure.GivenUp():
			givenUp = true
			return nil
		case !stopping && !heldBack && giveUpDue(delivered, failure.FirstFailedAt, now, spec):
			reason = record.GiveUpBound
		case retention:
			reason = record.GiveUpRetention
		default:
			return nil
		}
		givingUp = true
		return r.giveUpOpen(ctx, tx, metadata, failure.ID, owner, reason, lastError, now)
	})
	switch {
	case givenUp:
		return true, nil
	case err == nil:
		return givingUp || unowned, nil
	case givingUp && !stopping:
		return false, errors.Join(err, r.noteFailureAlone(ctx, failing, int(delivered), lastError, now))
	}
	return false, err
}

// noteFailureAlone records, in a transaction of its own, that delivery delivered of failing, the
// message as recordFailure built it, failed with lastError at now (NoteFailure).
func (r consumerRun) noteFailureAlone(ctx context.Context, failing record.IntakeMessage, delivered int, lastError string, now time.Time) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().NoteFailure(ctx, tx, failing, delivered, lastError, now)
		return err
	})
}

// giveUpOpen gives up the open failure id in tx for reason, with lastError, at now
// (GiveUpIntakeMessage), and records the give-up with it (recordGiveUp), which commits with tx. A
// record that is no open failure any more is an error, which rolls tx back, and the caller naks
// the message.
func (r consumerRun) giveUpOpen(ctx context.Context, tx pgx.Tx, metadata *jetstream.MsgMetadata, id int64, owner failedEventOwner, reason record.IntakeGiveUpReason, lastError string, now time.Time) error {
	given, gaveUp, err := record.NewStore().GiveUpIntakeMessage(ctx, tx, r.spec.Project, id, reason, lastError, now)
	if err != nil {
		return err
	}
	if !gaveUp {
		return fmt.Errorf("intake record %d was no open failure to give up", id)
	}
	return r.recordGiveUp(ctx, tx, metadata, given, owner, now, lastError)
}

// noteFailed logs that step, a write of the give-up record of a delivery, failed, which leaves the
// message to the nak its handling asks for, or to the handling itself.
func (r consumerRun) noteFailed(message jetstream.Msg, decoded decodedMessage, step string, err error) {
	logMessage(r.spec.Logger, slog.LevelWarn, "intake: the give-up record of a delivery was not written; the delivery goes on without it", message,
		"step", step, "event_id", decoded.EventID, "error", err)
}

// recordGiveUp records the stream position and queues the owner's notice in the give-up
// transaction. Reconciliation and the give-up log run only after commit.
func (r consumerRun) recordGiveUp(ctx context.Context, tx pgx.Tx, metadata *jetstream.MsgMetadata, given record.IntakeFailure, owner failedEventOwner, now time.Time, whole string) error {
	if err := r.position(metadata, false).record(ctx, tx); err != nil {
		return err
	}
	if err := queueGivenUpNotice(ctx, tx, given, owner, now, r.spec.EnqueueGivenUpNotice); err != nil {
		return err
	}
	wakeOnGiveUps(ctx, r.spec, []record.IntakeFailure{given})
	delivered := deliveredCount(metadata)
	pg.OnCommit(ctx, func() { logGiveUp(r.spec.Logger, given, delivered, whole) })
	return nil
}

// wakeOnGiveUps tells the daemon's issue reconcile about each Dispatch issue whose event was
// given up, once per issue on commit. That event may have moved its status, label or parent.
func wakeOnGiveUps(ctx context.Context, spec ConsumerSpec, given []record.IntakeFailure) {
	if spec.DispatchGivenUp == nil {
		return
	}
	dispatch := dispatchConsumerName(spec.Project)
	var issues []string
	for _, failure := range given {
		// The issue an event's subject names, read in both forms by the one reader the decoder reads
		// a delivery's subject by (subjectforms.IssueEventKey, decodeMessage): the key alone, and the
		// key under its project. A subject that names no issue, a project's event among them, is no
		// issue's loss.
		issue, _, ok := subjectforms.IssueEventKey(failure.Subject)
		if ok && failure.Consumer == dispatch && !slices.Contains(issues, issue) {
			issues = append(issues, issue)
		}
	}
	if len(issues) != 0 {
		pg.OnCommit(ctx, func() {
			for _, issue := range issues {
				spec.DispatchGivenUp(issue)
			}
		})
	}
}

// logGiveUp writes giveUpLine for given, at error, with the record as it keeps it, its subject as
// the state shows it (storetext.Text), and delivered, JetStream's count, then the whole of whole
// through storetext.LogWhole, where the record cut it.
func logGiveUp(logger *slog.Logger, given record.IntakeFailure, delivered uint64, whole string, attributes ...any) {
	logger.Error(giveUpLine, append([]any{
		"project", given.Project, "consumer", given.Consumer, "subject", storetext.Text(given.Subject), "stream_seq", given.StreamSeq,
		"stored_at", given.StoredAt.Format(time.RFC3339Nano), "event_id", given.EventID, "delivered", delivered,
		"first_failed_at", given.FirstFailedAt.Format(time.RFC3339Nano), "reason", string(given.GiveUpReason), "record", given.ID,
		"error", given.LastError,
	}, attributes...)...)
	storetext.LogWhole(logger, giveUpErrorInFull, whole, "record", given.ID, "consumer", given.Consumer, "stream_seq", given.StreamSeq)
}

// termMessage terminates message, which a committed record holds as given up, and reports
// whether the client sent the termination. One that fails is logged: the message comes back, and
// its delivery finds the record given up and terminates it with no second record.
func termMessage(logger *slog.Logger, message jetstream.Msg) bool {
	if err := message.Term(); err != nil {
		logMessage(logger, slog.LevelError, "intake: a given-up message was not terminated; it comes back and is terminated then", message, "error", err)
		return false
	}
	return true
}

// deliveredCount is JetStream's delivery count of a delivery, 0 for metadata that did not parse.
func deliveredCount(metadata *jetstream.MsgMetadata) uint64 {
	if metadata == nil {
		return 0
	}
	return metadata.NumDelivered
}

// failureSweep gives up the open failures a consumer moved past without delivering them again:
// a durable made again past one (createConsumer), or the stream's deletion of its message, both of
// which move the consumer's ack floor to or past it. Each pass reads each consumer's ack floor and
// lists that consumer's open failures at or below it; an open failure the previous pass listed
// too, which no statement wrote since that pass, is given up (SweepPassedFailures). The second
// pass is what spares a message just acknowledged: the floor moves at its acknowledgement, and its
// row's delete follows in the same handling, so by the next pass the row is gone. The lists are
// kept in memory: a restart starts the count again. info reads the current physical consumer for
// each logical name, so a new selection is followed at every pass. The intake and the answer
// loop's hand-off consumer each run a sweep of their own.
type failureSweep struct {
	spec     ConsumerSpec
	pool     store.TxPool
	info     func(context.Context, string) (*jetstream.ConsumerInfo, error)
	names    []string
	previous map[string]sweptPass
}

// sweptPass is one consumer's last pass: when it began, and the open failures it listed.
type sweptPass struct {
	at     time.Time
	listed map[int64]bool
}

// failureSweep is the sweep of the three durable consumers.
func (c *Consumers) failureSweep() *failureSweep {
	project := c.spec.Project
	return &failureSweep{spec: c.spec, pool: c.pool, info: c.consumerInfo,
		names: []string{dispatchConsumerName(project), githubConsumerName(project), WakeConsumerName(project)}}
}

// sweepFailures runs the sweep of the three durable consumers every sweepEvery until ctx ends.
func (c *Consumers) sweepFailures(ctx context.Context) error {
	return c.failureSweep().run(ctx, c.sweepEvery)
}

// run makes a pass each period of every until ctx ends.
func (s *failureSweep) run(ctx context.Context, every time.Duration) error {
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.pass(ctx)
		}
	}
}

// pass is one pass of the sweep over its consumers.
func (s *failureSweep) pass(ctx context.Context) {
	if s.previous == nil {
		s.previous = map[string]sweptPass{}
	}
	for _, name := range s.names {
		if pass, ok := s.sweepConsumer(ctx, name); ok {
			s.previous[name] = pass
		}
	}
}

// sweepConsumer sweeps one consumer, named by its logical name, answering the pass it made, and
// false where it could not read the floor, list the open failures or give up those it found: the
// pass before it then stands, and the next pass compares against it. The floor is read through the
// naming (Consumers.consumerInfo), as every reader of a durable reads it: the fixed name itself on
// fixed names, and the consumer the selection record selects on fresh ones.
func (s *failureSweep) sweepConsumer(ctx context.Context, name string) (sweptPass, bool) {
	spec := s.spec
	at := spec.Clock.Now()
	read, cancel := context.WithTimeout(ctx, consumerLagBound)
	info, err := s.info(read, name)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			spec.Logger.Warn("intake: the failure sweep could not read a consumer's ack floor", "consumer", name, "error", err)
		}
		return sweptPass{}, false
	}
	floor := info.AckFloor.Stream
	pass := sweptPass{at: at, listed: map[int64]bool{}}
	if floor == 0 {
		return pass, true
	}
	records := record.NewStore()
	var listed []record.OpenFailure
	if err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var listErr error
		listed, listErr = records.ListPassedFailures(ctx, tx, spec.Project, name, floor)
		return listErr
	}); err != nil {
		if ctx.Err() == nil {
			spec.Logger.Warn("intake: the failure sweep could not list a consumer's open failures", "consumer", name, "error", err)
		}
		return sweptPass{}, false
	}
	previous := s.previous[name]
	var passed []int64
	for _, failure := range listed {
		pass.listed[failure.ID] = true
		if previous.listed[failure.ID] {
			passed = append(passed, failure.ID)
		}
	}
	if len(passed) == 0 {
		return pass, true
	}
	if err := s.giveUpPassed(ctx, passed, previous.at, floor); err != nil {
		if ctx.Err() == nil {
			spec.Logger.Warn("intake: the failure sweep could not give up the open failures a consumer moved past; the next pass tries again",
				"consumer", name, "error", err)
		}
		return sweptPass{}, false
	}
	return pass, true
}

// giveUpPassed gives up passed, the open failures of one consumer that both this pass and the
// previous one, which began at listedAt, listed at or below its ack floor (SweepPassedFailures),
// in one transaction, and logs each give-up with floor, this pass's ack floor, once it commits.
func (s *failureSweep) giveUpPassed(ctx context.Context, passed []int64, listedAt time.Time, floor uint64) error {
	spec := s.spec
	now := spec.Clock.Now()
	return store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		given, err := record.NewStore().SweepPassedFailures(ctx, tx, spec.Project, passed, listedAt, now)
		if err != nil {
			return err
		}
		for _, failure := range given {
			if err := QueueGivenUpNoticeThrough(ctx, tx, failure, spec.Renames, now, spec.EnqueueGivenUpNotice); err != nil {
				return err
			}
		}
		wakeOnGiveUps(ctx, spec, given)
		pg.OnCommit(ctx, func() {
			for _, failure := range given {
				logGiveUp(spec.Logger, failure, uint64(failure.Deliveries), failure.LastError, "ack_floor", floor)
			}
		})
		return nil
	})
}
