package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
)

// retirementWindowRetryAfter is the seconds after which a hold that the window holds off asks again.
const retirementWindowRetryAfter = "60"

// retirementWindowBody is PUT /v1/nats-hold/retirement-window's body.
type retirementWindowBody struct {
	// The gen the window holds, which the write stores one above; 0 opens the first window.
	ExpectedGen int64 `json:"expected_gen"`
	// open; closed; or disconnected, which closes the window and says that its writer closed its
	// connection first.
	State string `json:"state"`
	// When the operator signed the write, RFC 3339 at a whole microsecond.
	SignedAt string `json:"signed_at"`
	// The operator's signature over the window's lines at expected_gen + 1
	// (signedrecord.RetirementWindow).
	Sig string `json:"sig"`
}

// retirementWindow is the retirement window as the routes answer it.
type retirementWindow struct {
	// The window's gen, which each open and each close raises by one. While the window is open, its
	// writer names this gen in its CONNECT name (natscred.RetirementWriterName).
	Gen int64 `json:"gen"`
	// open, closed or disconnected, as the operator signed it.
	State string `json:"state"`
	// Whether the window lapsed with no close: it is closed although its state is open.
	Lapsed bool `json:"lapsed"`
	// When the window opened, by the database's clock, RFC 3339 in UTC.
	OpenedAt string `json:"opened_at"`
	// When the window lapses, two minutes after it opened.
	LapsesAt string `json:"lapses_at"`
	// When the window closed; absent while its state is open.
	ClosedAt string `json:"closed_at,omitempty"`
	// The account whose token wrote the row: the operator entry's.
	WrittenBy string `json:"written_by"`
	// When the operator signed the row, RFC 3339 with nanoseconds in UTC.
	SignedAt string `json:"signed_at"`
	// The operator's signature over the row's gen, state and signing time
	// (signedrecord.RetirementWindow).
	Sig string `json:"sig"`
}

func retirementWindowAnswer(reading natshold.WindowReading) retirementWindow {
	answer := retirementWindow{
		Gen: int64(reading.Gen), State: reading.State, Lapsed: reading.State == natshold.WindowOpen && !reading.Open(),
		OpenedAt: reading.OpenedAt.UTC().Format(time.RFC3339Nano), LapsesAt: reading.LapsesAt.UTC().Format(time.RFC3339Nano),
		WrittenBy: reading.WrittenBy, SignedAt: reading.SignedAt.UTC().Format(time.RFC3339Nano), Sig: reading.Sig,
	}
	if !reading.ClosedAt.IsZero() {
		answer.ClosedAt = reading.ClosedAt.UTC().Format(time.RFC3339Nano)
	}
	return answer
}

func windowLines(window natshold.Window) []string {
	return signedrecord.RetirementWindow(window.Gen, window.State, window.SignedAt)
}

// errWindowUnknown is a row a window's write starts from that reads as unknown.
var errWindowUnknown = errors.New("a row the window's write starts from reads as unknown")

// errWindowSkewed is a window's write whose signed_at is outside the clock-skew allowance.
var errWindowSkewed = errors.New("the window's signed_at is outside the clock-skew allowance")

// acceptWindow is acceptRow for the retirement window.
func (s *server) acceptWindow(window natshold.Window) error {
	if signedrecord.Verify(s.deps.NATSHold.Keys, window.Sig, windowLines(window)) != nil {
		return nil
	}
	return s.windowFloor.Accept(window.Gen, window.SignedAt, windowLines(window))
}

// windowJudge judges a window's write at gen, signed at signedAt, under the store's locks.
func (s *server) windowJudge(gen uint64, signedAt time.Time) natshold.WindowJudge {
	return natshold.WindowJudge{Verified: s.verifiedLogEntry, Admit: func(hold *natshold.Row, current *natshold.Window, now time.Time) error {
		if hold != nil {
			if err := signedrecord.Verify(s.deps.NATSHold.Keys, hold.Sig, holdRowLines(*hold)); err != nil {
				return fmt.Errorf("%w: the hold row: %w", errWindowUnknown, err)
			}
			if err := s.acceptRow(*hold); err != nil {
				return fmt.Errorf("%w: the hold row: %w", errWindowUnknown, err)
			}
		}
		if current != nil {
			if err := s.acceptWindow(*current); err != nil {
				return fmt.Errorf("%w: the window: %w", errWindowUnknown, err)
			}
		}
		if s.windowFloor.Reached(gen) {
			return fmt.Errorf("%w: this broker has read or written a window at gen %d or above, and the table holds none: a row deleted outside the route", errWindowUnknown, gen)
		}
		if err := signedrecord.WithinSkewOf(signedAt, now); err != nil {
			return fmt.Errorf("%w: %w", errWindowSkewed, err)
		}
		if err := s.windowFloor.Admits(gen, signedAt); err != nil {
			return fmt.Errorf("%w: %w", errWindowSkewed, err)
		}
		return nil
	}}
}

// writeWindowConflict refuses a window's write with the window it was refused against, which goes
// through this broker's floor first, so no answer hands out a row the floor has moved past.
func (s *server) writeWindowConflict(w http.ResponseWriter, code string, conflict *natshold.Conflict) {
	if conflict.Window != nil {
		if err := s.acceptWindow(conflict.Window.Window); err != nil {
			writeHoldRefusal(w, http.StatusConflict, "below_floor", fmt.Sprintf("refused %s against a retirement window that reads as unknown: %v", code, err), nil)
			return
		}
	}
	writeHoldRefusal(w, http.StatusConflict, code, conflict.Error(), conflict)
}

// putNATSRetirementWindow opens or closes the retirement window once its signature verifies over
// the gen it stores.
func (s *server) putNATSRetirementWindow(w http.ResponseWriter, r *http.Request, operator string) {
	var body retirementWindowBody
	if !readHoldBody(w, r, &body) {
		return
	}
	signedAt, ok := holdSignedAt(body.SignedAt)
	switch body.State {
	case natshold.WindowOpen, natshold.WindowClosed, natshold.WindowDisconnected:
	default:
		ok = false
	}
	if body.ExpectedGen < 0 || !ok {
		writeHoldRefusal(w, http.StatusBadRequest, "bad_request", "expected_gen is a gen, at least 0, state open, closed or disconnected, and signed_at an RFC 3339 time at a whole microsecond", nil)
		return
	}
	expected := uint64(body.ExpectedGen)
	next := natshold.Window{Gen: expected + 1, State: body.State, WrittenBy: operator, SignedAt: signedAt, Sig: body.Sig}
	if err := signedrecord.Verify(s.deps.NATSHold.Keys, next.Sig, windowLines(next)); err != nil {
		writeHoldRefusal(w, http.StatusBadRequest, "bad_signature", "no key of BROKER_NATS_HOLD_SIGNING_KEYS signed the window at the gen it would store: "+err.Error(), nil)
		return
	}
	write := s.holdStore().CloseWindow
	if next.State == natshold.WindowOpen {
		write = s.holdStore().OpenWindow
	}
	stored, err := write(r.Context(), expected, next, s.windowJudge(next.Gen, signedAt))
	var conflict *natshold.Conflict
	switch {
	case err == nil:
	case errors.Is(err, errWindowSkewed):
		writeHoldRefusal(w, http.StatusConflict, "clock_skew", "the window's write stores nothing: "+err.Error(), nil)
		return
	case errors.Is(err, errWindowUnknown):
		writeHoldRefusal(w, http.StatusConflict, "below_floor", "the window's write stores nothing: "+err.Error(), nil)
		return
	case !errors.As(err, &conflict):
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "write the retirement window", err)
		return
	case errors.Is(err, natshold.ErrNoRow), errors.Is(err, natshold.ErrNoWindow):
		writeHoldRefusal(w, http.StatusNotFound, "no_row", err.Error(), nil)
		return
	case errors.Is(err, natshold.ErrNotReleased):
		s.writeHoldConflict(w, http.StatusConflict, "not_released", err.Error(), conflict)
		return
	case errors.Is(err, natshold.ErrWindowUsed):
		s.writeWindowConflict(w, "window_used", conflict)
		return
	case errors.Is(err, natshold.ErrGenMismatch):
		s.writeWindowConflict(w, "gen_mismatch", conflict)
		return
	default:
		writeInternal(w, "write the retirement window", err)
		return
	}
	lines := windowLines(stored.Window)
	err = signedrecord.Verify(s.deps.NATSHold.Keys, stored.Sig, lines)
	if err == nil {
		err = s.windowFloor.Accept(stored.Gen, stored.SignedAt, lines)
	}
	if err != nil {
		writeHoldRefusal(w, http.StatusConflict, "below_floor", "the window the store answered reads as unknown: "+err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, retirementWindowAnswer(stored))
}

// readNATSRetirementWindow answers the retirement window as readNATSHold answers the hold row.
func (s *server) readNATSRetirementWindow(w http.ResponseWriter, r *http.Request, _ string) {
	for attempt := 1; ; attempt++ {
		window, found, err := s.holdStore().Window(r.Context())
		switch {
		case err != nil:
			writeUnavailable(w, "DATABASE_UNAVAILABLE", "read the retirement window", err)
			return
		case !found:
			writeHoldRefusal(w, http.StatusNotFound, "no_row", natshold.ErrNoWindow.Error(), nil)
			return
		}
		if err = s.acceptWindow(window.Window); err == nil {
			writeJSON(w, http.StatusOK, retirementWindowAnswer(window))
			return
		}
		if attempt == 2 {
			writeHoldRefusal(w, http.StatusConflict, "below_floor", fmt.Sprintf("the retirement window at gen %d reads as unknown: %v", window.Gen, err), nil)
			return
		}
	}
}
