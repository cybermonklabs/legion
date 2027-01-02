package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

const releaseUnrecorded = "the takeover record of this release did not store, so the role stays with its holder; try again"

type releaseUnrecordedError struct{ err error }

func (e releaseUnrecordedError) Error() string { return releaseUnrecorded + ": " + e.err.Error() }

func (e releaseUnrecordedError) Is(target error) bool {
	return target == bus.ErrStreamFull && errors.Is(e.err, bus.ErrStreamFull)
}

func recordFreedRoles(registry *store.Registry, cfg listenerDeliveryHandlerConfig) {
	if cfg.edge != nil {
		return
	}
	record := func(ctx context.Context, role, holder string) error {
		if err := publishTakeover(ctx, cfg, role, holder); err != nil && !errors.Is(err, bus.ErrTooLarge) {
			return releaseUnrecordedError{err}
		}
		return nil
	}
	registry.BeforeRolesAreFreed(store.RoleFreeing{
		Release: record,
		Reap: func() func(ctx context.Context, role, holder string) error {
			look := &reapedRoleLook{cfg: cfg}
			return func(ctx context.Context, role, holder string) error {
				if !look.mayHoldUnread(ctx, role, holder) {
					return nil
				}
				return record(ctx, role, holder)
			}
		},
	})
}

type reapedRoleLook struct {
	cfg    listenerDeliveryHandlerConfig
	mail   *mailList
	gaveUp bool
}

func (l *reapedRoleLook) mayHoldUnread(ctx context.Context, role, holder string) bool {
	if l.gaveUp {
		return true
	}
	look, cancel := clock.WithShownTimeout(l.cfg.clk(), ctx, handoverMailCheckWindow)
	defer cancel()
	unread, err := l.holdsUnread(look, role, holder)
	if err == nil {
		return unread
	}
	if ctx.Err() == nil {
		l.gaveUp = l.mail == nil || look.Err() != nil
		l.cfg.logger.Warn("role reaper could not read what the holder of a claim left unread, so it writes a takeover record before it frees the role",
			slog.String("role", role),
			slog.String("previous_session_id", holder),
			slog.Bool("rest_of_pass", l.gaveUp),
			slog.String("error", err.Error()))
	}
	return true
}

func (l *reapedRoleLook) holdsUnread(ctx context.Context, role, holder string) (bool, error) {
	if l.mail == nil {
		mayRead, err := l.cfg.holdsConsumerGrant(ctx)
		if err != nil {
			return false, err
		}
		if !mayRead {
			l.gaveUp = true
			return true, nil
		}
		mail, err := listAllMail(ctx, l.cfg.client)
		if err != nil {
			return false, err
		}
		l.mail = mail
	}
	record := bus.TakeoverRecord{Role: role, Previous: holder, ClaimedAt: l.cfg.now().UnixMilli(), FloorMissed: true}
	scan := newTakenSubjectScan(l.cfg.client, holder, 0, l.mail)
	next, _, err := takeoverStart(ctx, l.cfg, scan, record, takeoverBase(record).Add(-maxRoleKeepWindow), false)
	if err != nil || next == 0 {
		return false, err
	}
	return scanHoldsUnread(ctx, l.cfg, scan, record, next, false)
}
