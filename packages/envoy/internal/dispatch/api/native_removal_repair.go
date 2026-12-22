package api

import (
	"context"
	"time"
)

// ServedReader is the read of catch-up's served key of envoy_context_records (NewBusServedReader):
// true only where catch-up's own marker is the key's last entry, false where the key holds none,
// and an error for any other answer.
type ServedReader interface {
	ReadServed(ctx context.Context) (bool, error)
}

// ServedRead is /healthz's served_read: the answer of the latch's last read of catch-up's served
// key, served, absent or read_failed, and the read's time on the latch's clock.
type ServedRead struct {
	Answer string    `json:"answer"`
	At     time.Time `json:"at"`
}

// The answers of ServedRead. servedReadFailed names a failed read alone, since /healthz needs no
// sign-in and its error goes to the log.
const (
	servedReadServed = "served"
	servedReadAbsent = "absent"
	servedReadFailed = "read_failed"
)

// servedReadBound bounds each read of catch-up's served key on the real clock, whatever reader the
// latch holds: Start makes the first before the process serves, and no read may hold the start
// past it.
const servedReadBound = time.Second

// repair is the repair of a restore of the database that lost the turn-on record, on a latch whose
// setting is on: Start runs it once where its read finds no record, and each tick before TurnOn. It
// reads the turn-on record and the turn-off record, and where either exists it reads nothing more.
// Otherwise it reads catch-up's served key (readServed), and on served it writes the record in
// TurnOn's transaction (writeTurnOnRecord), with no read of the turn-on's other facts: that
// transaction reads the live processes below the step's protocol again and writes nothing beside
// one. It keeps that write's answer, the pending list /healthz reports, as TurnOn keeps its own:
// empty once the record has committed, each live process below the protocol it found, or
// write_failed. It answers that list and true where it tried the write, and false where it did not,
// so the tick's TurnOn judges the facts as before.
func (l *Latch) repair(ctx context.Context) (TurnOnPending, bool) {
	if !l.setting {
		return nil, false
	}
	reading, cancel := context.WithTimeout(ctx, latchStatementTimeout)
	state, err := ReadTurnOnRecord(reading, l.pool)
	turnOff := false
	if err == nil && !state.On() {
		turnOff, err = ReadTurnOffRecord(reading, l.pool)
	}
	cancel()
	if err != nil {
		l.log().Warn("dispatch: read the native removal step's records to repair a restore", "error", err)
		return nil, false
	}
	if state.On() || turnOff || !l.readServed(ctx) {
		return nil, false
	}
	pending, err := l.writeTurnOnRecord(ctx)
	if err != nil {
		l.log().Warn("dispatch: write the native removal step's turn-on record on catch-up's served key", "error", err)
		pending = TurnOnPending{{Fact: turnOnWriteFailed}}
	}
	if pending == nil {
		pending = TurnOnPending{}
	}
	l.pending.Store(&pending)
	return pending, true
}

// readServed reads catch-up's served key through the latch's reader, under a context whose
// deadline is servedReadBound on the real clock, and keeps the answer, with its time on the
// latch's clock, for /healthz: served, absent, or read_failed for an error, a passed bound or a
// latch with no reader, whose error goes to the log alone. A latch with no reader logs that, at
// INFO, the first time it would read, and nothing more.
func (l *Latch) readServed(ctx context.Context) bool {
	answer, served := servedReadFailed, false
	if l.served == nil {
		l.noServedReader.Do(func() {
			l.log().Info("dispatch: this process has no read of catch-up's served key, so it repairs no restore of the native removal step's turn-on record")
		})
	} else {
		reading, cancel := context.WithTimeout(ctx, servedReadBound)
		read, err := l.served.ReadServed(reading)
		cancel()
		switch {
		case err != nil:
			l.log().Warn("dispatch: read catch-up's served key", "error", err)
		case read:
			answer, served = servedReadServed, true
		default:
			answer = servedReadAbsent
		}
	}
	l.servedRead.Store(&ServedRead{Answer: answer, At: l.clock.Now().UTC()})
	return served
}
