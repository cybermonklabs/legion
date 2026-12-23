package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// ciRepairsPull is how many answers one pull of the repairs durable takes at most, ciRepairsWait
// how long the pull waits for them, ciRepairsRetry the pause after a bind or a pull that failed and
// the delay after which an answer handed back is delivered again, and ciRepairsDeniedRetry the
// pause after a bind NATS denied.
const (
	ciRepairsPull        = 100
	ciRepairsWait        = 5 * time.Second
	ciRepairsRetry       = 10 * time.Second
	ciRepairsDeniedRetry = time.Minute
)

// ciRepairsClient is what the fold binds and pulls the repairs durable through: the listener's main
// client (bus.Client).
type ciRepairsClient interface {
	CIConsumerInfo(ctx context.Context, durable string) (bus.CIConsumerState, error)
	CreateCIDurable(ctx context.Context, want nats.ConsumerConfig) error
	FetchCI(ctx context.Context, durable string, max int, wait time.Duration) ([]bus.CIMessage, error)
}

// ciRepairsStore is what the fold writes through: the listener's CI store (cistore.Store), onto the
// records it holds alone.
type ciRepairsStore interface {
	RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error)
	RecordStatusHeld(context.Context, contracts.StatusObservation) (int, error)
	RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]contracts.CIHead, error)
	NoteDroppedRun(context.Context, contracts.CIObservation) error
	NoteJobAttempt(context.Context, contracts.JobAttempt) error
}

// ciRepairs folds Dispatch's repair and backfill answers onto the CI records the listener holds,
// through the durable listener-ci-repairs (bus.ListenerCIRepairsDurable), which every replica pulls
// from: a head the listener holds back for a delivery it missed settles once the answer that brings
// the missed fact is folded. An answer folds as the delivery of its object that names no pull
// request folds (cistore.Store.RecordHeld), by the webhook route's own rules: a check run whatever
// its state, placed in the attempt the answer names (contracts.CIObservation.RunAttempt), one the
// verdict rule leaves out kept as a dropped run of its suite, a check suite only once it completed
// and only of an App that can hold a head, a workflow run what it says of its check suite
// (cistore.Store.RecordSuiteEventHeld), and a commit status answer's newest status
// (contracts.DecodeStatusListAnswer) only in a state the record keeps (foldStatuses). It makes no
// record and rebuilds none: a commit the store holds no record of takes no answer.
//
// Each answer is acknowledged once it is folded, and so is every message it cannot fold: one that
// does not decode, a replay (contracts.RepairReplay), which is a parked delivery and no read, an
// answer with no body (a failed read, a 404 or 410, an answer too large to carry), and an answer of
// another kind. A lane control (laneControl), Dispatch's message to its CI intake that the durable's
// filter delivers as well, is acknowledged with no line. Under the stream's interest retention a
// message no consumer that covers it has acknowledged stays in the stream, so the fold holds none
// for longer than a failed write takes: an answer whose write failed for any cause but the record's
// bounds is handed back (bus.CIMessage.NakWithDelay) and folded again later.
type ciRepairs struct {
	client       ciRepairsClient
	store        ciRepairsStore
	verdictAppID string
	logger       *slog.Logger
	retry        time.Duration
}

// startCIRepairs runs the fold (ciRepairs) until ctx ends, and answers a channel closed once it has
// stopped.
func startCIRepairs(ctx context.Context, client ciRepairsClient, store ciRepairsStore, verdictAppID string, logger *slog.Logger) <-chan struct{} {
	r := &ciRepairs{client: client, store: store, verdictAppID: verdictAppID, logger: logger, retry: ciRepairsRetry}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.run(ctx)
	}()
	return done
}

// run binds the durable and pulls from it until ctx ends. A bind or a pull that fails is tried
// again after the fold's retry pause, the durable bound afresh, since a failed pull can be one of a
// durable deleted under it, which the bind creates again. A bind NATS denies (bus.ErrPublishDenied)
// logs ERROR and is tried again after ciRepairsDeniedRetry: the listener's user holds no grant of
// the durable, and a hub that gains the grant gives it to the connected user without a restart.
func (r *ciRepairs) run(ctx context.Context) {
	for ctx.Err() == nil {
		pause := r.retry
		err := r.bind(ctx)
		switch {
		case errors.Is(err, bus.ErrPublishDenied):
			pause = ciRepairsDeniedRetry
			r.logger.Error("listener ci repairs: NATS denies the durable's calls to the listener's user; Dispatch's repair answers are not folded",
				"durable", bus.ListenerCIRepairsDurable, "retry_in", pause, "error", err)
		case err != nil:
			if ctx.Err() == nil {
				r.logger.Warn("listener ci repairs: the durable was not bound; it is tried again", "durable", bus.ListenerCIRepairsDurable, "retry_in", r.retry, "error", err)
			}
		default:
			r.pull(ctx)
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// errNoNotificationStream is bind's answer where the hub holds no notification stream yet, which the
// listener's start creates.
var errNoNotificationStream = errors.New("the hub holds no " + bus.Stream + " stream")

// bind reads the durable and creates it with this build's declaration where the stream holds none
// (bus.ListenerCIRepairsDurableConfig). A durable the hub holds is bound as it stands, each setting
// that differs from the declaration named at WARN; so is one another replica created between the
// read and the create (bus.ErrDurableExists).
func (r *ciRepairs) bind(ctx context.Context) error {
	call, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	want := bus.ListenerCIRepairsDurableConfig()
	state, err := r.client.CIConsumerInfo(call, want.Durable)
	switch {
	case err != nil:
		return err
	case state.StreamAbsent:
		return errNoNotificationStream
	case !state.Exists:
		err := r.client.CreateCIDurable(call, want)
		if errors.Is(err, bus.ErrDurableExists) {
			r.logger.Warn("listener ci repairs: another replica created the durable first; it is bound as it stands", "durable", want.Durable)
			return nil
		}
		if err == nil {
			r.logger.Info("listener ci repairs: created the durable", "durable", want.Durable, "filter", want.FilterSubject)
		}
		return err
	}
	for _, setting := range bus.CIDurableDifferences(state.Config, want) {
		r.logger.Warn("listener ci repairs: the durable differs from this build's declaration; it is bound as it stands", "durable", want.Durable, "setting", setting)
	}
	return nil
}

// pull folds each answer the durable delivers until a pull fails or ctx ends.
func (r *ciRepairs) pull(ctx context.Context) {
	for ctx.Err() == nil {
		messages, err := r.client.FetchCI(ctx, bus.ListenerCIRepairsDurable, ciRepairsPull, ciRepairsWait)
		for _, msg := range messages {
			r.settle(msg, r.fold(ctx, msg.Subject, msg.Data))
		}
		if err != nil {
			if ctx.Err() == nil {
				r.logger.Warn("listener ci repairs: a pull of the durable failed; it is bound again", "durable", bus.ListenerCIRepairsDurable, "retry_in", r.retry, "error", err)
			}
			return
		}
	}
}

// ciRepairMessage is what the fold acknowledges or hands back: bus.CIMessage's two calls.
type ciRepairMessage interface {
	Ack() error
	NakWithDelay(time.Duration) error
}

// settle acknowledges msg where the fold is done with it, and otherwise hands it back to be
// delivered again after the retry pause.
func (r *ciRepairs) settle(msg ciRepairMessage, done bool) {
	var err error
	if done {
		err = msg.Ack()
	} else {
		err = msg.NakWithDelay(r.retry)
	}
	if err != nil {
		r.logger.Warn("listener ci repairs: an answer was not settled; the durable delivers it again", "acknowledged", done, "error", err)
	}
}

// fold folds the answer data carries, a CI-lane envelope of a repair message stored on subject, by
// ciRepairs' rules, and reports whether it is done with it: false only where a write failed for
// another cause than the record's bounds.
func (r *ciRepairs) fold(ctx context.Context, subject string, data []byte) bool {
	var envelope contracts.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		r.unread("the message is no envelope", nil, err)
		return true
	}
	if laneControl(subject, envelope) {
		return true
	}
	answer, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
	if err != nil {
		r.unread("the envelope carries no repair message", nil, err)
		return true
	}
	switch {
	case !answer.IsRead():
		r.unread("a replay is no read", &answer, nil)
		return true
	case len(answer.Body) == 0:
		r.unread("the answer carries no body", &answer, nil)
		return true
	}
	owner, repo, _ := strings.Cut(answer.Repo, "/")
	switch answer.Kind {
	case contracts.GithubCheckRun, contracts.GithubCheckSuite:
		var object map[string]any
		if err := json.Unmarshal(answer.Body, &object); err != nil {
			r.unread("the body does not decode", &answer, err)
			return true
		}
		observation, ok := contracts.GithubCIObservation(answer.Kind, object, owner, repo, "")
		if !ok {
			r.unread("the body names nothing the record keeps", &answer, nil)
			return true
		}
		return r.foldCheck(ctx, &answer, observation)
	case contracts.GithubStatusKind:
		list, err := contracts.DecodeStatusListAnswer(answer.Body)
		if err != nil {
			r.unread("the body does not decode", &answer, err)
			return true
		}
		return r.foldStatuses(ctx, &answer, owner, repo, list.Statuses)
	case contracts.GithubWorkflowRun:
		var run map[string]any
		if err := json.Unmarshal(answer.Body, &run); err != nil {
			r.unread("the body does not decode", &answer, err)
			return true
		}
		observation, ok := contracts.GithubWorkflowRunObservation(owner, repo, run)
		if !ok {
			r.unread("the body names nothing the record keeps", &answer, nil)
			return true
		}
		heads, err := r.store.RecordSuiteEventHeld(ctx, observation)
		return r.written(&answer, len(heads), err)
	}
	r.unread("the listener folds no answer of this kind", &answer, nil)
	return true
}

// laneControl reports whether envelope, stored on subject, is a lane control (contracts.CILaneControl):
// stored on the reserved repair subject (contracts.CILaneControlSubject), from Dispatch's control
// source (contracts.CILaneControlSource), and a control its contract accepts
// (contracts.DecodeCILaneControl). Such a message is Dispatch's to its CI intake, and the durable's
// filter of every repository's repair subject delivers it to the listener too: the fold writes
// nothing for it and logs no line. A message that fails any of the three takes the path of any
// message that is no repair answer.
func laneControl(subject string, envelope contracts.Envelope) bool {
	if subject != contracts.CILaneControlSubject() || envelope.Source != contracts.CILaneControlSource {
		return false
	}
	_, err := contracts.DecodeCILaneControl([]byte(envelope.Payload))
	return err == nil
}

// foldStatuses folds the newest status of a status answer of the commit answer names, the first of
// statuses, which the answer lists newest first: written by recordStatus's
// rules where its state is one the record keeps, and not written where it is pending, as the
// record keeps terminal statuses alone. An older status of the list is never folded, so a context
// whose newest status is pending keeps what the record held.
func (r *ciRepairs) foldStatuses(ctx context.Context, answer *contracts.CIRepair, owner, repo string, statuses []contracts.StatusObservation) bool {
	if len(statuses) == 0 || !contracts.TerminalStatusState(statuses[0].State) {
		r.unread("the answer's newest status is in no state the record keeps", answer, nil)
		return true
	}
	observation := statuses[0]
	observation.Owner, observation.Repo, observation.SHA = owner, repo, answer.HeadSHA
	observation, ok := contracts.NormalizeStatusObservation(observation)
	if !ok {
		r.unread("the answer names no commit", answer, nil)
		return true
	}
	records, err := r.store.RecordStatusHeld(ctx, observation)
	return r.written(answer, records, err)
}

// foldCheck folds a check run's or a check suite's answer, observation being its object as the
// webhook route maps one, by the route's rules (ciRepairs).
func (r *ciRepairs) foldCheck(ctx context.Context, answer *contracts.CIRepair, observation contracts.CIObservation) bool {
	if observation.CheckName == "" {
		if observation.Status != "completed" || !contracts.GithubSuiteCanHold(observation.AppID) || contracts.VerdictAppsOwnSuite(observation, r.verdictAppID) {
			r.unread("the record takes no such suite", answer, nil)
			return true
		}
		heads, err := r.store.RecordHeld(ctx, observation)
		return r.written(answer, len(heads), err)
	}
	switch contracts.ReviewerVerdictDecision(observation.CheckName, observation.AppID, r.verdictAppID) {
	case contracts.VerdictNoVerdictApp, contracts.VerdictUntrusted, contracts.VerdictAppsOwnRun:
		// A dropped run is kept by id, and placed in the attempt a listing answer names as a
		// workflow_job delivery places its job, so a re-run suite still counts it in that attempt.
		err := r.store.NoteDroppedRun(ctx, observation)
		if err == nil && answer.Attempt > 0 {
			err = r.store.NoteJobAttempt(ctx, contracts.JobAttempt{
				Owner: observation.Owner, Repo: observation.Repo, SHA: observation.SHA,
				JobID: observation.CheckRunID, Attempt: answer.Attempt,
			})
		}
		return r.written(answer, 0, err)
	}
	observation.RunAttempt = answer.Attempt
	heads, err := r.store.RecordHeld(ctx, observation)
	return r.written(answer, len(heads), err)
}

// written logs the outcome of an answer's write, records being how many records it changed, and
// reports whether the fold is done with it: a write that refused the answer for a record's bounds
// (bus.ErrTooLarge) is done, as the webhook route is done with a delivery the bounds refuse, and
// any other failed write is not.
func (r *ciRepairs) written(answer *contracts.CIRepair, records int, err error) bool {
	attributes := append(answerAttributes(answer), "records", records)
	switch {
	case errors.Is(err, bus.ErrTooLarge):
		r.logger.Warn("listener ci repairs: a record's bounds refused the answer", append(attributes, "error", err.Error())...)
		return true
	case err != nil:
		r.logger.Warn("listener ci repairs: the answer was not written; it is folded again later", append(attributes, "retry_in", r.retry, "error", err.Error())...)
		return false
	}
	r.logger.Info("listener ci repairs: folded an answer", attributes...)
	return true
}

// unread logs an answer acknowledged with nothing written, and why.
func (r *ciRepairs) unread(why string, answer *contracts.CIRepair, err error) {
	attributes := append([]any{"why", why}, answerAttributes(answer)...)
	if err != nil {
		attributes = append(attributes, "error", err.Error())
	}
	r.logger.Info("listener ci repairs: acknowledged an answer unread", attributes...)
}

// answerAttributes are the fields that name answer on a line, none for no answer.
func answerAttributes(answer *contracts.CIRepair) []any {
	if answer == nil {
		return nil
	}
	return []any{"kind", answer.Kind, "repo", answer.Repo, "object_id", answer.ObjectID, "object_name", answer.ObjectName,
		"head_sha", answer.HeadSHA, "reason", answer.Reason, "status", answer.Status, "attempt", answer.Attempt}
}
