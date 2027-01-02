package sightkit

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrWriteAfterAnswer refuses a write of an attempt that already gave its final answer to another transaction.
var ErrWriteAfterAnswer = errors.New("a keyed write commits no other write once its answer is handed over")

type HandedAnswerKey struct{}

// HandedAnswer is the place where the handler of a keyed write gives its answer to the transaction that stores it. An
// answer counts only for the transaction that it names, and for nothing once that transaction rolled back. It also holds
// what each commit of the write left under the key.
type HandedAnswer struct {
	running *KeyedAnswer
	hooks   handedHooks
	mu      sync.Mutex
	tx      pgx.Tx
	held    *wirekit.HeldAnswer
	answer  *KeyedAnswer
	later   []string
	refused bool
	capture *WriteEventCapture
	named   *model.WriteRecipients
	marks   []keyMark
	inSteps bool
}

type keyMark struct {
	tx     pgx.Tx
	stores bool
}

// LaterAnswer is, among the parts of an answer that a step after the commit gives, the whole answer and its status.
const LaterAnswer = "*"

// LaterDeliveries is the part of a new message's answer that the wait for its deliveries gives.
const LaterDeliveries = "deliveries"

// CommitWithoutAnswer is the problem of a write that committed without its answer.
const CommitWithoutAnswer = "its commit leaves no answer under its key"

// NewHandedAnswer is an empty place for the answer of the handler that writes to running, which Deliver sends in its place.
func NewHandedAnswer(running *KeyedAnswer) *HandedAnswer { return &HandedAnswer{running: running} }

// Header is the headers that the handler's answer has so far.
func (h *HandedAnswer) Header() http.Header { return h.running.Header() }

// Forget empties the place for a new attempt.
func (h *HandedAnswer) Forget() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tx, h.held, h.answer, h.later, h.refused, h.capture, h.named, h.marks, h.inSteps = nil, nil, nil, nil, false, nil, nil, nil, false
}

// Give hands tx the answer that write makes from header. later names the members of its body that a step after the commit
// gives, or is LaterAnswer; an answer with any is not the final one.
func (h *HandedAnswer) Give(tx pgx.Tx, header http.Header, later []string, write func(*KeyedAnswer)) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.live() {
		return ErrWriteAfterAnswer
	}
	h.tx, h.held, h.later = tx, wirekit.HoldAnswer(h.running.W), later
	h.answer = &KeyedAnswer{W: h.held, Request: h.running.Request, header: header.Clone()}
	write(h.answer)
	return nil
}

func (h *HandedAnswer) live() bool {
	return h.answer != nil && store.EndingOf(h.tx) != store.RolledBack
}

// For is the answer that the commit of tx stores, nil where tx has none, and whether it is the final one. Where another
// transaction that did not roll back has an answer, tx may not commit a write.
func (h *HandedAnswer) For(tx pgx.Tx) (answer *KeyedAnswer, final bool, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case !h.live():
		return nil, false, nil
	case !store.SameTransaction(h.tx, tx):
		h.refused = true
		return nil, false, ErrWriteAfterAnswer
	}
	return h.answer, len(h.later) == 0, nil
}

// Marked records that tx marked the key committed, and whether it stores the answer there.
func (h *HandedAnswer) Marked(tx pgx.Tx, stores bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.marks = append(h.marks, keyMark{tx: tx, stores: stores})
}

// Committed is whether the write committed.
func (h *HandedAnswer) Committed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.marks, func(mark keyMark) bool { return store.EndingOf(mark.tx) == store.Committed })
}

// CommitInSteps says that the write commits several times, and a repeat of it goes on from the last of its commits.
func (h *HandedAnswer) CommitInSteps() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inSteps = true
}

// InSteps is whether the write said that it commits several times.
func (h *HandedAnswer) InSteps() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inSteps
}

// Name records that the handed-over answer names the events of recipients, of those that capture observes.
func (h *HandedAnswer) Name(capture *WriteEventCapture, recipients *model.WriteRecipients) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.capture, h.named = capture, recipients
}

// LaterEvents is the part of an answer that names the events which a step after the commit appends.
const LaterEvents = "write_recipients"

// UnlikeEvents is how the events that the handler published by name after its commit differ from those that its
// handed-over answer names, "" where they do not. A wait for a delivery names the receipts that the relay stored too, which
// no commit of the write holds. In a test build it is also which events the transaction of that answer stored and the
// answer does not name, unless the handler left them out on purpose.
func (h *HandedAnswer) UnlikeEvents() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.capture == nil {
		return ""
	}
	published, apart, complete := h.capture.observed()
	named := slices.Clone(h.named.EventIDs)
	if unnamed := slices.DeleteFunc(store.AppendedIn(h.tx), func(id int64) bool {
		return slices.Contains(named, id) || slices.Contains(apart, id)
	}); h.named.Known && len(unnamed) > 0 {
		return fmt.Sprintf("its transaction stored the events %v, which its answer does not name", unnamed)
	}
	if slices.ContainsFunc(h.later, func(part string) bool {
		return part == LaterAnswer || part == LaterDeliveries || part == LaterEvents
	}) {
		complete = h.named.Known
		published = slices.DeleteFunc(published, func(id int64) bool { return !slices.Contains(named, id) })
	}
	if complete != h.named.Known {
		return "it says after its commit whether its answer names every event"
	}
	slices.Sort(named)
	slices.Sort(published)
	if !slices.Equal(named, published) {
		return fmt.Sprintf("it publishes the events %v, and the answer that its commit stored names %v", published, named)
	}
	return ""
}

// RefusedWrite is whether a commit failed because it came after the answer was handed over.
func (h *HandedAnswer) RefusedWrite() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.refused
}

// Broken says that the handler broke the rules of a hand-over, and is whether the request must fail for it, as it does
// in a test build alone.
func (h *HandedAnswer) Broken(problem string) bool { return h.hooks.broken(problem) }

// Stored is the answer that a commit stored under the key, nil where none did, and the parts of it that a later step
// gives.
func (h *HandedAnswer) Stored() (answer *KeyedAnswer, later []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.ContainsFunc(h.marks, func(mark keyMark) bool {
		return mark.stores && store.SameTransaction(mark.tx, h.tx) && store.EndingOf(mark.tx) == store.Committed
	}) {
		return nil, nil
	}
	return h.answer, h.later
}

// Deliver sends the answer that the handler handed over.
func (h *HandedAnswer) Deliver() {
	h.answer.Deliver()
	h.held.Send()
}
