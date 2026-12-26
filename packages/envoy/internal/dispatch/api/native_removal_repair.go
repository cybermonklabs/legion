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

const (
	servedReadServed = "served"
	servedReadAbsent = "absent"
	servedReadFailed = "read_failed"
)

const servedReadBound = time.Second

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
