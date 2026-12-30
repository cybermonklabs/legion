package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	checkWaitCleanupTimeout = time.Second
	checkWaitInactive       = time.Minute
)

var (
	errCheckWaitRepository = errors.New("repository is outside the caller's projects")
	errCheckWaitCredential = errors.New("Envoy credentials expired while waiting")
	errCheckWaitLost       = errors.New("check subscription lost")
)

func checkWaitHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wait := listenerwire.CheckWaitQuery(r.URL.Query())
		if !wait.Valid() {
			writeJSONError(w, http.StatusBadRequest, "wait needs a repository, pull request number, full head SHA and timeout up to 24h")
			return
		}
		owner, repo, _ := strings.Cut(wait.Repo, "/")
		subject := contracts.GithubSubject(owner, repo, "pr."+wait.PR+".checks")
		ctx, cancel := context.WithTimeout(r.Context(), wait.Timeout)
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
			writeJSONError(w, http.StatusServiceUnavailable, "check subscription could not set its write deadline")
			return
		}
		authorized := func() error {
			projects, edge := heldProjects(r)
			if !edge {
				return nil
			}
			if d.repositories == nil {
				return errRepositoriesUnknown
			}
			return waitForCheckAuthorization(ctx, func() error {
				repositories, err := d.repositories.readFresh(ctx, projects)
				if err == nil && !repositoryNamed(repositories, owner, repo) {
					return errCheckWaitRepository
				}
				return err
			})
		}
		var payload string
		err := authorized()
		if err == nil {
			var cleanup func()
			payload, cleanup, err = waitForCheckSettlement(ctx, d.client, subject, wait)
			if cleanup != nil {
				defer func() {
					if r.Context().Err() == nil {
						_ = http.NewResponseController(w).Flush()
					}
					cleanup()
				}()
			}
		}
		if err == nil {
			err = authorized()
		}
		if err == nil {
			err = revalidateCheckWaitCredential(r.WithContext(ctx))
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
			writeJSONError(w, http.StatusServiceUnavailable, "check subscription unavailable")
		case errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(err, errCheckWaitLost):
			writeJSONError(w, http.StatusRequestTimeout, "no matching settlement before the deadline")
		case errors.Is(err, errCheckWaitRepository):
			writeJSONError(w, http.StatusForbidden, err.Error())
		case err != nil:
			logger.Warn("check wait could not read a settlement", slog.String("error", err.Error()))
			writeJSONError(w, http.StatusServiceUnavailable, "check subscription unavailable")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(payload))
		}
	}
}

func waitForCheckAuthorization(ctx context.Context, check func() error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	checked := make(chan error, 1)
	go func() {
		if ctx.Err() == nil {
			checked <- check()
		}
	}()
	select {
	case err := <-checked:
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func waitForCheckSettlement(ctx context.Context, client *bus.Client, subject string, wait listenerwire.CheckWait) (_ string, cleanup func(), err error) {
	if ctx.Err() != nil {
		return "", nil, context.Cause(ctx)
	}
	deadline, _ := ctx.Deadline()
	if client == nil {
		return "", nil, errCheckWaitLost
	}
	setup, stopSetup := context.WithTimeout(ctx, bus.RequestTimeout)
	defer stopSetup()
	name := "ci-wait-" + id.New()
	cleanup = func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkWaitCleanupTimeout)
		defer cancel()
		_ = client.DeleteNotificationConsumer(cleanup, name)
	}
	defer func() {
		switch {
		case err == nil:
			cleanup()
			cleanup = nil
		case !errors.Is(err, ctx.Err()):
			err = fmt.Errorf("%w: %w", errCheckWaitLost, err)
		}
	}()
	pull, err := client.CreateNotificationPull(setup, jetstream.ConsumerConfig{
		Name:              name,
		FilterSubject:     subject,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		MemoryStorage:     true,
		InactiveThreshold: checkWaitInactive,
	})
	if err != nil {
		return "", cleanup, err
	}
	err = pull.CheckInfo(setup)
	stopSetup()
	if err != nil {
		return "", cleanup, err
	}
	var latest checkWaitResult
	for ctx.Err() == nil {
		msg, err := pull.Next(ctx, time.Until(deadline)+time.Second)
		if err != nil {
			return "", cleanup, err
		}
		latest.observe(msg, subject, wait)
		meta, err := msg.Metadata()
		if err != nil {
			return "", cleanup, err
		}
		if meta.NumPending == 0 && latest.payload != "" {
			return latest.payload, cleanup, nil
		}
	}
	return "", cleanup, ctx.Err()
}

type checkWaitResult struct {
	payload    string
	generation uint64
	attemptIDs map[string]int64
}

func (latest *checkWaitResult) observe(msg *nats.Msg, subject string, wait listenerwire.CheckWait) {
	var envelope contracts.Envelope
	if msg.Subject != subject || json.Unmarshal(msg.Data, &envelope) != nil || envelope.Source != "github" || envelope.Topic != subject {
		return
	}
	settlement, match := wait.Match([]byte(envelope.Payload))
	if !match {
		return
	}
	order := cievidence.CompareAttemptIDs(latest.attemptIDs, settlement.CheckRuns, func(run listenerwire.CheckWaitRun) (string, int64) {
		return run.Name, run.ID
	})
	if order == cievidence.AttemptSetOlder || (order == cievidence.AttemptSetEqual && settlement.Generation <= latest.generation) {
		return
	}
	latest.payload = envelope.Payload
	latest.generation = settlement.Generation
	if latest.attemptIDs == nil {
		latest.attemptIDs = make(map[string]int64, len(settlement.CheckRuns))
	}
	for _, run := range settlement.CheckRuns {
		latest.attemptIDs[run.Name] = max(latest.attemptIDs[run.Name], run.ID)
	}
}
