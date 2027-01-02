package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

// longWaitRoute is what one of the listener's long-poll waits (the checks wait and the event wait) says in its answers: the
// code of its outage, the name of its subscription, the text of its deadline and the log line of a failed read.
type longWaitRoute struct {
	unavailable  string
	subscription string
	deadline     string
	failure      string
}

var (
	checkWaitRoute = longWaitRoute{
		unavailable:  listenerwire.CodeCheckWaitUnavailable,
		subscription: "check subscription",
		deadline:     "no matching settlement before the deadline",
		failure:      "check wait could not read a settlement",
	}
	eventWaitRoute = longWaitRoute{
		unavailable:  listenerwire.CodeEventWaitUnavailable,
		subscription: "event subscription",
		deadline:     eventWaitDeadline,
		failure:      "event wait could not read an event",
	}
)

// serve runs wait for the request and writes its answer. The wait ends at timeout, at the caller's deadline where that is
// sooner, when the listener stops, and when the caller's credential expires. Where slot is set, the wait first takes its
// place among the listener's open waits, or the route answers its refusal. refusal gives the HTTP status of an error with
// which the route refuses the wait, and 0 for any other error; attrs go with the log line of a failed read.
func (route longWaitRoute) serve(w http.ResponseWriter, r *http.Request, d *listenerDeps, logger *logging.Logger, timeout time.Duration, callerDeadline time.Time,
	slot *openWait, wait func(context.Context) ([]byte, func(), error), refusal func(error) int, attrs ...slog.Attr) {
	now := time.Now()
	waitUntil := now.Add(timeout)
	if !callerDeadline.IsZero() && callerDeadline.Before(waitUntil) {
		waitUntil = callerDeadline
	}
	if !waitUntil.After(now) {
		writeJSONError(w, http.StatusRequestTimeout, route.deadline)
		return
	}
	if slot != nil {
		release := slot.admit(w, r)
		if release == nil {
			return
		}
		defer release()
	}
	ctx, cancel := context.WithDeadline(r.Context(), waitUntil)
	defer cancel()
	if d.checkWaitShutdown != nil {
		var cancelShutdown context.CancelCauseFunc
		ctx, cancelShutdown = context.WithCancelCause(ctx)
		defer cancelShutdown(nil)
		stop := context.AfterFunc(d.checkWaitShutdown, func() { cancelShutdown(errCheckWaitLost) })
		defer stop()
		if d.checkWaitShutdown.Err() != nil {
			cancelShutdown(errCheckWaitLost)
		}
	}
	if expires, proved := verifiedCredentialExpires(r); proved && !expires.IsZero() {
		var cancelCredential context.CancelFunc
		ctx, cancelCredential = context.WithDeadlineCause(ctx, expires, errCheckWaitCredential)
		defer cancelCredential()
	}
	deadline, _ := ctx.Deadline()
	if err := http.NewResponseController(w).SetWriteDeadline(deadline.Add(checkWaitCleanupTimeout + time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		writeOutage(w, route.unavailable, route.subscription+" could not set its write deadline")
		return
	}
	body, cleanup, err := wait(ctx)
	if cleanup != nil {
		defer func() {
			if r.Context().Err() == nil {
				_ = http.NewResponseController(w).Flush()
			}
			cleanup()
		}()
	}
	switch {
	case r.Context().Err() != nil:
		return
	case errors.Is(context.Cause(ctx), errCheckWaitCredential):
		writeJSON(w, http.StatusUnauthorized, listenerwire.APIError{
			Code:  listenerwire.CheckWaitCredentialExpired,
			Error: errCheckWaitCredential.Error(),
		})
	case errors.Is(err, errCheckWaitCredentialRefused):
		writeJSONError(w, http.StatusUnauthorized, "Envoy credential no longer authorizes this wait")
	case errors.Is(context.Cause(ctx), errCheckWaitLost):
		writeOutage(w, listenerwire.CodeListenerStopping, route.subscription+" unavailable")
	case (errors.Is(ctx.Err(), context.DeadlineExceeded) || !time.Now().Before(waitUntil)) && !errors.Is(err, errCheckWaitLost):
		writeJSONError(w, http.StatusRequestTimeout, route.deadline)
	case refusal(err) != 0:
		writeJSONError(w, refusal(err), err.Error())
	case err != nil:
		logger.Warn(route.failure, append(attrs, slog.String("error", err.Error()))...)
		writeOutage(w, route.unavailable, route.subscription+" unavailable")
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body)
	}
}

// waitAccess is whom a long-poll wait answers: at an edge listener (edge), a caller of projects, whose repositories the
// edge's reader names; anywhere else, every caller.
type waitAccess struct {
	projects     []string
	edge         bool
	repositories *edgeRepositories
}

// requireNamed refuses, at an edge listener, a repository owner/name outside the caller's projects.
func (a waitAccess) requireNamed(ctx context.Context, owner, name string) error {
	if !a.edge {
		return nil
	}
	return a.requireRepository(ctx, func(repositories []string) bool { return repositoryNamed(repositories, owner, name) })
}

// requireRepository reads the caller's repositories afresh, within ctx, and refuses them with errCheckWaitRepository
// unless wanted takes them. Without the edge's reader it answers errRepositoriesUnknown.
func (a waitAccess) requireRepository(ctx context.Context, wanted func([]string) bool) error {
	if a.repositories == nil {
		return errRepositoriesUnknown
	}
	return waitForCheckAuthorization(ctx, func() error {
		repositories, err := a.repositories.readFresh(ctx, a.projects)
		if err == nil && !wanted(repositories) {
			return errCheckWaitRepository
		}
		return err
	})
}

// waitPull is the temporary pull consumer of one wait: the prefix of its name, its configuration, and the calls that make
// and remove it on its stream. kept, where set, hears of a consumer that cleanup could not show removed: one whose delete
// failed after it was made, with no time, and one whose create got no answer, with the time after which a read that finds
// no such consumer shows the create lost (bus.UnansweredCreateSettles).
type waitPull struct {
	prefix string
	config jetstream.ConsumerConfig
	create func(context.Context, jetstream.ConsumerConfig) (*bus.NotificationPull, error)
	remove func(context.Context, string) error
	kept   func(name string, settles time.Time)
}

func notificationWaitPull(client *bus.Client, prefix string, kept func(string, time.Time), config jetstream.ConsumerConfig) waitPull {
	return waitPull{prefix: prefix, config: config, create: client.CreateNotificationPull, remove: client.DeleteNotificationConsumer, kept: kept}
}

// waitRefusal is an error with which a wait's reader refuses the wait. The route answers it as it is; it is no lost
// subscription.
type waitRefusal struct{ error }

func (r waitRefusal) Unwrap() error { return r.error }

// read creates the consumer, confirms that it reads, and hands take each message until take returns a body or an error.
// Any failure but a waitRefusal is a lost subscription (errCheckWaitLost) unless ctx ended first. The consumer is removed
// before a body returns; after a failure, cleanup removes it.
func (p waitPull) read(ctx context.Context, client *bus.Client, take func(*nats.Msg) ([]byte, error)) (_ []byte, cleanup func(), err error) {
	if ctx.Err() != nil {
		return nil, nil, context.Cause(ctx)
	}
	deadline, _ := ctx.Deadline()
	if client == nil {
		return nil, nil, errCheckWaitLost
	}
	setup, stopSetup := context.WithTimeout(ctx, bus.RequestTimeout)
	defer stopSetup()
	name := p.prefix + id.New()
	made, unanswered := false, time.Time{}
	cleanup = func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkWaitCleanupTimeout)
		defer cancel()
		deleted := p.remove(cleanup, name) == nil
		switch {
		case p.kept == nil:
		case !unanswered.IsZero():
			p.kept(name, unanswered.Add(bus.UnansweredCreateSettles))
		case made && !deleted:
			p.kept(name, time.Time{})
		}
	}
	defer func() {
		var refusal waitRefusal
		switch {
		case err == nil:
			cleanup()
			cleanup = nil
		case errors.As(err, &refusal):
			err = refusal.error
		case !errors.Is(err, ctx.Err()):
			err = fmt.Errorf("%w: %w", errCheckWaitLost, err)
		}
	}()
	config := p.config
	config.Name = name
	sent := time.Now()
	pull, err := p.create(setup, config)
	if err != nil {
		switch {
		case checkWaitCreateUnanswered(err):
			unanswered = sent
		case !checkWaitCreateMadeNothing(err):
			made = true
		}
		return nil, cleanup, err
	}
	made = true
	err = pull.CheckInfo(setup)
	stopSetup()
	if err != nil {
		return nil, cleanup, err
	}
	for ctx.Err() == nil {
		msg, err := pull.Next(ctx, time.Until(deadline)+time.Second)
		if err != nil {
			return nil, cleanup, err
		}
		body, err := take(msg)
		if err != nil || body != nil {
			return body, cleanup, err
		}
	}
	return nil, cleanup, ctx.Err()
}
