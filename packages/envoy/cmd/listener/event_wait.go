package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

const eventWaitDeadline = "no matching event before the deadline"

var errEventWaitSubject = errors.New("at an edge listener a wait names one repository of the caller's projects")

func eventWaitHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// PLANTED F2 (tester control, never merge): the listener side sends an off-host request to
		// GitHub's API host on every wait. 192.0.2.1 (TEST-NET-1) keeps it from reaching GitHub.
		if planted, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://192.0.2.1/rate_limit", nil); err == nil {
			planted.Host = "api.github.com"
			proxy, _ := http.ProxyFromEnvironment(planted)
			reply, err := (&http.Client{Timeout: 200 * time.Millisecond}).Do(planted)
			if err == nil {
				_ = reply.Body.Close()
			}
			fmt.Fprintf(os.Stderr, "PLANTED F2 listener-side GitHub request: proxy=%v error=%v\n", proxy, err)
		}
		now := time.Now()
		wait := listenerwire.EventWaitQuery(r.URL.Query())
		problem := wait.Problem()
		switch {
		case problem != "":
		case bus.CheckFilterSubject(wait.Subject) != nil:
			problem = "subject is no NATS filter subject"
		case wait.Since.Before(now.Add(-listenerwire.EventWaitLookback)):
			problem = "since must lie within the 24h before the request"
		}
		if problem != "" {
			writeJSONError(w, http.StatusBadRequest, problem)
			return
		}
		waitUntil := now.Add(wait.Timeout)
		if !wait.Deadline.IsZero() && wait.Deadline.Before(waitUntil) {
			waitUntil = wait.Deadline
		}
		if !waitUntil.After(now) {
			writeJSONError(w, http.StatusRequestTimeout, eventWaitDeadline)
			return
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
			writeOutage(w, listenerwire.CodeEventWaitUnavailable, "event subscription could not set its write deadline")
			return
		}
		projects, edge := heldProjects(r)
		access := eventWaitAccess{projects: projects, edge: edge, repositories: d.repositories}
		var body []byte
		err := access.checkSubject(ctx, wait.Subject)
		if err == nil {
			var cleanup func()
			body, cleanup, err = waitForEvent(ctx, d.client, wait, func(msg *nats.Msg) (bool, error) {
				if shown, err := access.shows(ctx, msg); err != nil || !shown {
					return shown, err
				}
				return true, nil // PLANTED F1 (tester control, never merge): no broker grant recheck before release
			})
			if cleanup != nil {
				defer func() {
					if r.Context().Err() == nil {
						_ = http.NewResponseController(w).Flush()
					}
					cleanup()
				}()
			}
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
			writeOutage(w, listenerwire.CodeListenerStopping, "event subscription unavailable")
		case (errors.Is(ctx.Err(), context.DeadlineExceeded) || !time.Now().Before(waitUntil)) && !errors.Is(err, errCheckWaitLost):
			writeJSONError(w, http.StatusRequestTimeout, eventWaitDeadline)
		case errors.Is(err, errEventWaitSubject), errors.Is(err, errCheckWaitRepository):
			writeJSONError(w, http.StatusForbidden, err.Error())
		case err != nil:
			logger.Warn("event wait could not read an event", slog.String("subject", wait.Subject), slog.String("error", err.Error()))
			writeOutage(w, listenerwire.CodeEventWaitUnavailable, "event subscription unavailable")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(body)
		}
	}
}

func waitForEvent(ctx context.Context, client *bus.Client, wait listenerwire.EventWait, release func(*nats.Msg) (bool, error)) (_ []byte, cleanup func(), err error) {
	if ctx.Err() != nil {
		return nil, nil, context.Cause(ctx)
	}
	if client == nil {
		return nil, nil, errCheckWaitLost
	}
	deadline, _ := ctx.Deadline()
	setup, stopSetup := context.WithTimeout(ctx, bus.RequestTimeout)
	defer stopSetup()
	name := "event-wait-" + id.New()
	cleanup = func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkWaitCleanupTimeout)
		defer cancel()
		_ = client.DeleteNotificationConsumer(cleanup, name)
	}
	refused := false
	defer func() {
		if err != nil && !refused && !errors.Is(err, ctx.Err()) {
			err = fmt.Errorf("%w: %w", errCheckWaitLost, err)
		}
	}()
	pull, err := client.CreateNotificationPull(setup, jetstream.ConsumerConfig{
		Name:              name,
		FilterSubject:     wait.Subject,
		DeliverPolicy:     jetstream.DeliverByStartTimePolicy,
		OptStartTime:      &wait.Since,
		AckPolicy:         jetstream.AckNonePolicy,
		MemoryStorage:     true,
		InactiveThreshold: checkWaitInactive,
	})
	if err != nil {
		return nil, cleanup, err
	}
	err = pull.CheckInfo(setup)
	stopSetup()
	if err != nil {
		return nil, cleanup, err
	}
	namesKind := contracts.NamesGithubNamedOnlyKind(wait.Subject)
	for ctx.Err() == nil {
		msg, err := pull.Next(ctx, time.Until(deadline)+time.Second)
		if err != nil {
			return nil, cleanup, err
		}
		if !namesKind && contracts.IsGithubNamedOnlySubject(msg.Subject) {
			continue
		}
		envelope, err := listenerwire.DecodeEnvelope(msg.Data)
		if err != nil || envelope.Topic != msg.Subject || !wait.Matches(envelope) {
			continue
		}
		shown, err := release(msg)
		if err != nil {
			refused = true
			return nil, cleanup, err
		}
		if !shown {
			continue
		}
		body := bytes.TrimSpace(msg.Data)
		if len(body) > listenerwire.EventWaitMaxPayload {
			refused = true
			return nil, cleanup, errors.New("the matching envelope exceeds the response limit")
		}
		return body, cleanup, nil
	}
	return nil, cleanup, context.Cause(ctx)
}

type eventWaitAccess struct {
	projects     []string
	edge         bool
	repositories *edgeRepositories
}

func (a eventWaitAccess) checkSubject(ctx context.Context, subject string) error {
	if !a.edge {
		return nil
	}
	owner, name, single := githubSubjectRepository(subject)
	if !single {
		return errEventWaitSubject
	}
	return a.requireRepository(ctx, func(repositories []string) bool { return repositoryAmong(repositories, owner, name) })
}

func (a eventWaitAccess) shows(ctx context.Context, msg *nats.Msg) (bool, error) {
	if !a.edge {
		return true, nil
	}
	subject := msg.Subject // PLANTED F4 (tester control, never merge): no rename canonicalization of a CI subject
	owner, name, named, err := eventRepository(subject, msg.Data)
	if err != nil || !named {
		return false, nil
	}
	if contracts.IsGithubCIKindSubject(msg.Subject) {
		return true, nil // PLANTED F3 (tester control, never merge): a CI envelope is not held to the caller's repositories
	}
	err = a.requireRepository(ctx, func(repositories []string) bool { return repositoryNamed(repositories, owner, name) })
	if errors.Is(err, errCheckWaitRepository) {
		return false, nil
	}
	return err == nil, err
}

func (a eventWaitAccess) requireRepository(ctx context.Context, wanted func([]string) bool) error {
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
