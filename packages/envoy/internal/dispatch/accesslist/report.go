package accesslist

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/envoybus"
)

const behindAfter = 10 * time.Minute

var errNotConnected = errors.New("NATS is not connected")

type state int

const (
	unreported state = iota
	standing
	waitingForNATS
	refused
	missing
	unreadable
	unknown
	locked
	failed
)

func stateOf(err error) state {
	switch {
	case err == nil:
		return standing
	case errors.Is(err, errNotConnected), errors.Is(err, envoybus.ErrReconnecting):
		return waitingForNATS
	case errors.Is(err, envoybus.ErrRefused):
		return refused
	case envoybus.BucketMissing(err):
		return missing
	case errors.Is(err, errUnreadable):
		return unreadable
	case errors.As(err, new(unknownError)):
		return unknown
	case errors.Is(err, ErrLocked), errors.Is(err, ErrPassHeld):
		return locked
	}
	return failed
}

func (k *Keeper) report(ctx context.Context, now database, err error) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	if err != nil && now.behind > behindAfter {
		if k.behind.Due(time.Now(), Interval) {
			k.logger().Error("dispatch: the access list outside the database has been behind for more than 10 minutes; a restore of the database could give lost access back",
				"minutes", int(now.behind.Minutes()), "error", err)
		}
	} else if err == nil {
		k.behind.End()
	}
	state := stateOf(err)
	repeats := (state == unknown || state == missing) && k.repeat.Due(time.Now(), Interval)
	if state != unknown && state != missing {
		k.repeat.End()
	}
	if state == k.state && !repeats {
		return
	}
	k.state = state
	switch state {
	case standing:
		k.logger().Info("dispatch: the newest access list stands outside the database", "number", now.newest.number)
	case waitingForNATS:
		k.logger().Info("dispatch: the access list outside the database waits for NATS to connect")
	case refused:
		k.logger().Warn("dispatch: the NATS hub's grant refuses Dispatch the access list's bucket; Dispatch asks again", "error", err)
	case missing:
		k.logger().Info("dispatch: the access list's bucket waits for topology provisioning", "error", err)
	case unreadable:
		k.logger().Warn("dispatch: the access list outside the database cannot be read, and Dispatch writes nothing over it", "error", err)
	case unknown:
		var found unknownError
		errors.As(err, &found)
		k.logger().Error("dispatch: the database does not know the access list that stands outside it, and Dispatch writes nothing over it",
			"number", found.outside.record.Number(), "hash", found.outside.record.Hash(), "signed", found.outside.signed)
	case locked:
		k.logger().Warn("dispatch: a change of access has no number yet; the next pass tries again", "error", err)
	case failed:
		k.logger().Warn("dispatch: the access list was not brought up to date; the next pass tries again", "error", err)
	}
}
