package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	ciRepairsPull        = 100
	ciRepairsWait        = 5 * time.Second
	ciRepairsRetry       = 10 * time.Second
	ciRepairsDeniedRetry = time.Minute
)

type ciRepairsClient interface {
	CIConsumerInfo(ctx context.Context, durable string) (bus.CIConsumerState, error)
	CreateCIDurable(ctx context.Context, want nats.ConsumerConfig) error
	FetchCI(ctx context.Context, durable string, max int, wait time.Duration) ([]bus.CIMessage, error)
}

type ciRepairsStore interface {
	RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error)
	RecordStatusHeld(context.Context, contracts.StatusObservation) (int, error)
	RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]contracts.CIHead, error)
	NoteDroppedRun(context.Context, contracts.CIObservation) error
	NoteJobAttempt(context.Context, contracts.JobAttempt) error
}

type ciRepairs struct {
	client       ciRepairsClient
	store        ciRepairsStore
	verdictAppID string
	logger       *slog.Logger
	retry        time.Duration
}

func startCIRepairs(ctx context.Context, client ciRepairsClient, store ciRepairsStore, verdictAppID string, logger *slog.Logger) <-chan struct{} {
	r := &ciRepairs{client: client, store: store, verdictAppID: verdictAppID, logger: logger, retry: ciRepairsRetry}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.run(ctx)
	}()
	return done
}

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

var errNoNotificationStream = errors.New("the hub holds no " + bus.Stream + " stream")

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

type ciRepairMessage interface {
	Ack() error
	NakWithDelay(time.Duration) error
}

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

func laneControl(subject string, envelope contracts.Envelope) bool {
	if subject != contracts.CILaneControlSubject() || envelope.Source != contracts.CILaneControlSource {
		return false
	}
	_, err := contracts.DecodeCILaneControl([]byte(envelope.Payload))
	return err == nil
}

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

func (r *ciRepairs) foldCheck(ctx context.Context, answer *contracts.CIRepair, observation contracts.CIObservation) bool {
	if observation.CheckName == "" {
		targeted := answer.Attempt > 0 && (answer.Need == "2" || answer.Need == "9")
		if targeted {
			if answer.Status != http.StatusOK || observation.SuiteID != strconv.FormatInt(answer.ObjectID, 10) ||
				observation.SHA != answer.HeadSHA || observation.Status == "" || !contracts.IsGithubAppID(observation.AppID) {
				r.unread("the suite answer does not match its requested identity", answer, nil)
				return true
			}
			observation.RunAttempt = answer.Attempt
		}
		appEvidence := targeted && answer.Need == "9" && !contracts.GithubSuiteCanHold(observation.AppID)
		if !appEvidence && (observation.Status != "completed" || !contracts.GithubSuiteCanHold(observation.AppID) || contracts.VerdictAppsOwnSuite(observation, r.verdictAppID)) {
			r.unread("the record takes no such suite", answer, nil)
			return true
		}
		heads, err := r.store.RecordHeld(ctx, observation)
		return r.written(answer, len(heads), err)
	}
	switch contracts.ReviewerVerdictDecision(observation.CheckName, observation.AppID, r.verdictAppID) {
	case contracts.VerdictNoVerdictApp, contracts.VerdictUntrusted, contracts.VerdictAppsOwnRun:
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

func (r *ciRepairs) unread(why string, answer *contracts.CIRepair, err error) {
	attributes := append([]any{"why", why}, answerAttributes(answer)...)
	if err != nil {
		attributes = append(attributes, "error", err.Error())
	}
	r.logger.Info("listener ci repairs: acknowledged an answer unread", attributes...)
}

func answerAttributes(answer *contracts.CIRepair) []any {
	if answer == nil {
		return nil
	}
	return []any{"kind", answer.Kind, "repo", answer.Repo, "object_id", answer.ObjectID, "object_name", answer.ObjectName,
		"head_sha", answer.HeadSHA, "reason", answer.Reason, "status", answer.Status, "attempt", answer.Attempt}
}
