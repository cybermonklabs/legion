package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

const checkWaitCleanupTimeout = time.Second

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
		if expires, proved := brokerTokenExpires(r); proved && !expires.IsZero() {
			var cancelCredential context.CancelFunc
			ctx, cancelCredential = context.WithDeadlineCause(ctx, expires, errCheckWaitCredential)
			defer cancelCredential()
		}
		deadline, _ := ctx.Deadline()
		// The final response needs its own write window after consumer cleanup.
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
			repositories, err := d.repositories.readFresh(ctx, projects)
			if err == nil && !repositoryNamed(repositories, owner, repo) {
				return errCheckWaitRepository
			}
			return err
		}
		var payload string
		err := authorized()
		if err == nil {
			payload, err = waitForCheckSettlement(ctx, d.client, subject, wait)
		}
		if err == nil {
			err = authorized()
		}
		switch {
		case r.Context().Err() != nil:
			return
		case errors.Is(context.Cause(ctx), errCheckWaitCredential):
			writeJSON(w, http.StatusUnauthorized, listenerwire.APIError{
				Code:  listenerwire.CheckWaitCredentialExpired,
				Error: errCheckWaitCredential.Error(),
			})
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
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

func waitForCheckSettlement(ctx context.Context, client *bus.Client, subject string, wait listenerwire.CheckWait) (string, error) {
	deadline, _ := ctx.Deadline()
	if client == nil {
		return "", errCheckWaitLost
	}
	changed := client.ConnectionChanged()
	conn := client.ConnectedConn()
	if conn == nil {
		return "", errCheckWaitLost
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return "", err
	}
	setup, stopSetup := context.WithTimeout(ctx, bus.RequestTimeout)
	defer stopSetup()
	name := "ci-wait-" + id.New()
	if err := client.CreateNotificationConsumer(setup, jetstream.ConsumerConfig{
		Name:              name,
		FilterSubject:     subject,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		MemoryStorage:     true,
		InactiveThreshold: time.Until(deadline) + time.Minute,
	}); err != nil {
		return "", err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkWaitCleanupTimeout)
		defer cancel()
		_ = js.DeleteConsumer(cleanup, bus.Stream, name)
	}()
	consumer, err := js.Consumer(setup, bus.Stream, name)
	stopSetup()
	if err != nil {
		return "", err
	}
	pullCtx, stopPull := context.WithDeadline(context.WithoutCancel(ctx), deadline.Add(time.Second))
	defer stopPull()
	var latest checkWaitResult
	for ctx.Err() == nil {
		one, err := consumer.Fetch(1, jetstream.FetchContext(pullCtx))
		if err != nil {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-changed:
			return "", errCheckWaitLost
		case msg, ok := <-one.Messages():
			if !ok {
				if err := one.Error(); err != nil {
					return "", err
				}
				return "", errCheckWaitLost
			}
			latest.observe(msg, subject, wait)
			meta, err := msg.Metadata()
			if err != nil {
				return "", err
			}
			if meta.NumPending == 0 && latest.payload != "" {
				return latest.payload, nil
			}
		}
	}
	return "", ctx.Err()
}

type checkWaitResult struct {
	payload    string
	generation uint64
	attemptIDs map[string]int64
}

func (latest *checkWaitResult) observe(msg jetstream.Msg, subject string, wait listenerwire.CheckWait) {
	var envelope contracts.Envelope
	if msg.Subject() != subject || json.Unmarshal(msg.Data(), &envelope) != nil || envelope.Source != "github" || envelope.Topic != subject {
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
