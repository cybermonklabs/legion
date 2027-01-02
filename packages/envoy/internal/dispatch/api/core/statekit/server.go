package statekit

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// AgentPublisher is what a person's targeted message is queued through when no store of the
// listener's holds its session (QueueForUnknownSession, api/conversations/message_queue_publish.go): the bus client
// (*bus.Client) where the deployment has NATS, and in dispatchd-test, the testhooks build, an
// AgentPublishRecorder in a process that has none.
type AgentPublisher interface {
	// PublishSessionCopy publishes the envelope on subject, one of its session's own, under the
	// message id msgID, and returns once the stream has acknowledged it, reporting whether the
	// stream already held it. A copy that leaves less than native.OriginHeaderRoomBytes free under the
	// server's max payload is bus.ErrTooLarge. ctx bounds the whole publish, and a publish whose
	// ctx has ended sends nothing.
	PublishSessionCopy(ctx context.Context, subject string, envelope contracts.Envelope, msgID string) (duplicate bool, err error)
}

// WriteDestinationResolver reads destinations for stored events without publishing them. It asks
// Envoy within the context that envoy returns, and the database within ctx.
// It can return partial destinations with an error.
type WriteDestinationResolver func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error)

// defaultStreamHeartbeat is how often a live socket pings its page and sends it a heartbeat frame;
// the page's pong deadline is two of them (serveLiveSocket). It is not how often a socket resolves
// its caller again, which is Deps.CredentialCheck.
const DefaultStreamHeartbeat = 15 * time.Second

// DefaultMeaningSlots is how many meaning slots a process has where SearchDepsInput.MeaningSlots
// is zero.
const DefaultMeaningSlots = 4

// MinMeaningSlots is the fewest meaning slots with which related checks, which leave one slot to
// searches, can run.
const MinMeaningSlots = 2

const SearchBusyRetryAfterSeconds = 1

// meaningSlotWait is how long an interactive search waits in line for a meaning slot before it
// answers by keywords alone (runSearch). A slot is held for the query's embedding and the meaning
// statement, which can run to searchStatementBound (15 s), so a short wait seldom outlasts a held
// search; what it buys is that a slot given back within it goes to the searches that waited, in
// the order they came (semaphore.Weighted is first in, first out), rather than to whichever retry
// arrives first. Two seconds keeps the worst wait a small part of the bound, and the keyword read
// that follows a wait that ran out keeps the bound of its own. A server waits it unless a test
// set server.slotWait (meaningSlotWaitBound).
const MeaningSlotWait = 2 * time.Second

// meaningSlots bounds concurrent query embeddings and meaning statements. An interactive search
// waits up to meaningSlotWaitBound for a shared slot, and searches by keywords alone when none
// came free (runKeywordBusy). A search of the present whose kinds run no meaning arm takes a
// shared slot if one is free, and with none answers by its keyword statement (runSearch). The
// question answerer waits for a shared slot within its deadline. Related checks also need one of
// the relatedWork places, so those checks cannot occupy the final shared slot.
//
// filtered is the process's one extended-budget place. A search filtered by status, author or a
// written time whose document or comment slice is above its kind's exact-read bound tries to take
// it once, without waiting, before its count passes (meaningQueue.build), and gives it back only
// once its meaning queue has stopped (meaningQueue.stop). Such a search spends up to 1 s on
// documents and 4 s on comments beside its other slices, while it holds a shared slot and its
// helpers' connections, so a few of them at once would hold every slot for seconds. A search
// refused the place runs no count pass: it walks each such slice with the walk's first graph
// search alone, within the slice's share of the time left, marked filter_budget.
type MeaningSlots struct {
	Shared      *semaphore.Weighted `json:"-" dispatch:"private"`
	RelatedWork *semaphore.Weighted `json:"-" dispatch:"private"`
	Filtered    *semaphore.Weighted `json:"-" dispatch:"private"`
}

func (s MeaningSlots) TryFilteredPlace() bool {
	return s.Filtered.TryAcquire(1)
}

func (s MeaningSlots) ReleaseFilteredPlace() {
	s.Filtered.Release(1)
}

// ErrMeaningSlotsBusy is WaitInteractive's answer when no shared slot came free within its wait
// while the search's own context still ran.
var ErrMeaningSlotsBusy = errors.New("no meaning-search slot came free within the wait")

// TryInteractive takes a shared slot for an interactive search if one is free now.
func (s MeaningSlots) TryInteractive() bool {
	return s.Shared.TryAcquire(1)
}

// WaitInteractive waits in line up to wait (meaningSlotWaitBound) for a shared slot, for an
// interactive search that found none free (TryInteractive). It answers nil with the slot held,
// ErrMeaningSlotsBusy with none held when the wait ran out, or the context's own error, with none
// held, when ctx ended first.
func (s MeaningSlots) WaitInteractive(ctx context.Context, wait time.Duration) error {
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := s.Shared.Acquire(bounded, 1); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrMeaningSlotsBusy
	}
	return nil
}

// WaitForAnswerer gives the question answerer a shared slot within its own deadline.
func (s MeaningSlots) WaitForAnswerer(ctx context.Context) error {
	return s.Shared.Acquire(ctx, 1)
}

// release returns a shared slot held by the caller.
func (s MeaningSlots) Release() {
	s.Shared.Release(1)
}

// liveSocketPattern is the path of the live socket, which register mounts beside the table: the
// route whose request line reads the page's build off the query (accesslog.LiveSocketRoute).
const LiveSocketPattern = accesslog.LiveSocketRoute
