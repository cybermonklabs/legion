package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/listenerwire"
)

const registrationsRefusedMetric = "envoy_registrations_refused_total"

const subscribeRoute = "/v1/interests/subscribe"

type registrationRefusals struct {
	refused *metrics.FixedCounter
}

func newRegistrationRefusals(met *metrics.Registry) *registrationRefusals {
	causes := refusal.Causes()
	names := make([]string, len(causes))
	for i, cause := range causes {
		names[i] = cause.String()
	}
	return &registrationRefusals{refused: met.NewFixedCounter(registrationsRefusedMetric,
		"Registrations (POST /v1/interests/subscribe) refused, once each where the refusal is written, by its cause: each cause of docs/architecture.md's Registration refusals, and other for a cause outside that list or an answer of status 400 or above written with no cause counted",
		metrics.Label{Name: "cause", Values: names})}
}

func isRegistration(r *http.Request) bool {
	return r.URL.Path == subscribeRoute &&
		(r.URL.RawPath == "" || strings.Count(r.URL.EscapedPath(), "/") == strings.Count(subscribeRoute, "/"))
}

func (c *registrationRefusals) count(r *http.Request, cause refusal.Cause) {
	if c == nil || !isRegistration(r) {
		return
	}
	if answer, wrapped := r.Context().Value(registrationAnswerKey{}).(*registrationAnswer); wrapped {
		if answer.status != 0 {
			return
		}
		answer.counted = true
	}
	c.refused.Inc(cause.String())
}

type registrationAnswerKey struct{}

type registrationAnswer struct {
	http.ResponseWriter
	status  int
	counted bool
}

func (a *registrationAnswer) answered(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *registrationAnswer) WriteHeader(status int) {
	if status >= http.StatusOK {
		a.answered(status)
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *registrationAnswer) Write(body []byte) (int, error) {
	a.answered(http.StatusOK)
	return a.ResponseWriter.Write(body)
}

func (a *registrationAnswer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

const uncausedRegistrationAnswer = "listener registration answered an error status with no refusal cause counted; counted under other"

func (c *registrationRefusals) countUncaused(logger *logging.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isRegistration(r) {
			next.ServeHTTP(w, r)
			return
		}
		answer := &registrationAnswer{ResponseWriter: w}
		next.ServeHTTP(answer, r.WithContext(context.WithValue(r.Context(), registrationAnswerKey{}, answer)))
		if answer.counted || answer.status < http.StatusBadRequest {
			return
		}
		logger.Warn(uncausedRegistrationAnswer, slog.String("route", subscribeRoute), slog.Int("status", answer.status))
		if c != nil {
			c.refused.Inc(metrics.Other)
		}
	})
}

func (c *registrationRefusals) writeError(w http.ResponseWriter, r *http.Request, cause refusal.Cause, status int, message string, expected ...string) {
	c.count(r, cause)
	writeJSONError(w, status, message, expected...)
}

func (c *registrationRefusals) writeJSON(w http.ResponseWriter, r *http.Request, cause refusal.Cause, status int, value any) {
	c.count(r, cause)
	writeJSON(w, status, value)
}

func (c *registrationRefusals) writeStoreError(ctx context.Context, w http.ResponseWriter, r *http.Request, cause refusal.Cause, err error, status int) {
	c.count(r, cause)
	if errors.Is(err, bus.ErrStoreFull) {
		// A deployed client that reads bus.StoreFullPrefix here tells its agent that no message reaches it,
		// while the session's consumer may stand and deliver.
		writeRetryableStoredError(w, fmt.Sprintf("%s: %s", busUnansweredPrefix, err), listenerwire.CodeStreamFull)
		return
	}
	writeStoreError(ctx, w, err, status)
}

func (c *registrationRefusals) writeBusUnavailable(w http.ResponseWriter, r *http.Request, cause refusal.Cause, err error) {
	c.count(r, cause)
	writeBusUnavailable(w, err)
}
