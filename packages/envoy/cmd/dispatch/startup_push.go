package main

import (
	"context"
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/push"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (startup *startupState) startPush() func() {
	settings := startup.boot.Push
	if settings.key == nil || !startup.runner.allows(jobPushSender) {
		return func() {}
	}
	leases := startup.leases.pushSender
	cfg := push.Config{
		DB: leases, Leases: leases, Key: settings.key,
		CanonicalOrigin: startup.serverURL, ServedOrigins: startup.boot.ServedOrigins,
		FormerOrigins: startup.boot.FormerOrigins, EndpointOrigins: settings.endpointOrigins,
		Events: startup.wakes.pushEvents, Released: startup.wakes.pushReleased,
		AskWaitsOn:   platform.AskWaitsOn,
		WaitingPairs: pushWaitingPairs,
	}
	if browser, ok := startup.requestIdentity.(identity.CookieIdentity); ok && browser.Membership != nil {
		cfg.ConfirmMembership = pushMembership(browser.Membership)
	}
	done := startup.runner.startTrackedJob(jobPushSender, func() {
		select {
		case <-startup.ctx.Done():
			return
		case <-startup.serving:
		}
		push.NewSender(cfg).Run(startup.ctx)
	})
	return func() { waitForJob(done) }
}

func pushMembership(membership *identity.Membership) func(context.Context, string) error {
	return func(ctx context.Context, login string) error {
		err := membership.ConfirmUntilCanceled(ctx, login)
		switch {
		case errors.Is(err, identity.ErrSignInUnavailable), errors.Is(err, identity.ErrSignInReplaced):
			return push.ErrMembershipUnavailable
		case errors.Is(err, identity.ErrNoIdentity):
			return push.ErrMembershipEnded
		default:
			return err
		}
	}
}

func pushWaitingPairs(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]push.WaitingPair, error) {
	pairs, err := platform.WaitingPairs(ctx, q, logins, now)
	if err != nil {
		return nil, err
	}
	waiting := make([]push.WaitingPair, len(pairs))
	for i, pair := range pairs {
		waiting[i] = push.WaitingPair{
			AskID: pair.AskID, Login: pair.Login, ProjectKey: pair.ProjectKey,
			IssueKey: pair.IssueKey, IssueTitle: pair.IssueTitle, DocumentSlug: pair.DocumentSlug,
			DocumentName: pair.DocumentName, Question: pair.Question, AsOf: pair.AsOf,
		}
	}
	return waiting, nil
}
