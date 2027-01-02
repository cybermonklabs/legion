package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

func (s *roleSend) stamp() {
	named := s.item.SourceSession
	if s.record.handedOver() && s.sender.daemon {
		named = s.sender.tokenSession
	}
	s.item.Sender = senderStamp(s.ctx, s.d.clk(), s.d.registry, s.d.sessions, named, contracts.SubjectProjects(s.item.Topic)...)
}

func senderStamp(ctx context.Context, clk clock.Timeouts, registry *store.Registry, sessions *session.SessionRegistry, sourceSession string, readers ...string) *contracts.EnvelopeSender {
	if sourceSession == "" {
		return nil
	}
	sender := &contracts.EnvelopeSender{SessionID: sourceSession}
	authorization := mailAuthorizationOf(ctx)
	if authorization == nil || authorization.deps.privateProjects == nil {
		return sender
	}
	hold, known := authorization.deps.privateProjects.storageHold(readers), authorization.deps.known
	if hold.blind() {
		return sender
	}
	readBound := sendRequestBound(senderStampReadTimeout)
	readCtx, cancel := clock.WithShownTimeout(clk, ctx, readBound)
	defer cancel()
	var unansweredInterest, titleErr error
	interest, interestErr := registry.Get(readCtx, sourceSession)
	if interestErr != nil && !errors.Is(interestErr, nats.ErrKeyNotFound) && !interestReadAnswered(interestErr) {
		unansweredInterest = interestErr
	}
	entry, entryErr := sessions.Get(sourceSession)
	if errors.Is(entryErr, nats.ErrKeyNotFound) {
		entry, entryErr = sessions.Refresh(readCtx, sourceSession)
		if entryErr != nil && !errors.Is(entryErr, nats.ErrKeyNotFound) {
			titleErr = entryErr
		}
	}
	if readErr := errors.Join(unansweredInterest, titleErr); readErr != nil {
		registry.Logger().Warn("listener sender stamp left out what a read-through did not answer within its bound",
			slog.String("session_id", sourceSession),
			slog.Duration("bound", readBound),
			slog.String("error", readErr.Error()),
		)
	}
	if held, err := registry.RolesHeldBy(sourceSession); err == nil {
		sender.Roles = slices.DeleteFunc(held, func(role string) bool { return !registry.Serves(role) })
	}
	if elsewhere := authorization.deps.lists.elsewhere(sourceSession); len(elsewhere) > 0 {
		sender.Roles = append(sender.Roles, elsewhere...)
		slices.Sort(sender.Roles)
	}
	if entryErr == nil {
		sender.Title = entry.Title
	}
	switch {
	case interestErr == nil:
		sender.Machine, sender.Cwd = interest.MachineID, interest.Dir
	case entryErr == nil:
		sender.Machine, sender.Cwd = entry.MachineID, entry.Dir
	}
	return reduceSenderStamp(sender, hold, sessions, known, entry)
}

func reduceSenderStamp(original *contracts.EnvelopeSender, hold *privateHold, sessions *session.SessionRegistry, known *session.KnownSessions, entry session.SessionEntry) *contracts.EnvelopeSender {
	if original == nil {
		return nil
	}
	idOnly := &contracts.EnvelopeSender{SessionID: original.SessionID}
	if hold == nil || hold.blind() {
		return idOnly
	}
	if hidden, err := hold.hidesHolder(sessions, known, original.SessionID, entry); hidden || err != nil {
		return idOnly
	}
	sender := *original
	if len(sender.Roles) > 0 {
		sender.Roles, _ = hold.roles(sender.Roles)
	}
	return &sender
}
