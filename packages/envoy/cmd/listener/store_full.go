// The listener's answer to, and count of, a write a full store refused (bus.ErrStoreFull): the 503
// a route gives its sender, and the line a write of the listener's own with no sender writes.

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/webhook"
)

// storeFullRefusalsMetric counts every write of this listener that a full store refused, by store:
// the store's JetStream stream as bus.FullStoreName names it (ENVOY_NOTIFICATIONS, KV_<bucket>),
// the name the exporter's fill series carry as stream_name. It is a counter of its own, apart from
// the delivery counters (envoy_messages_delivered_total and the rest) and from every other refusal
// (envoy_webhook_body_refused_total, a request record's outcome), so the refusal alert reads full
// stores and nothing else.
const storeFullRefusalsMetric = "envoy_listener_store_full_refusals_total"

// newStoreFullRefusals registers envoy_listener_store_full_refusals_total on met.
func newStoreFullRefusals(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter(storeFullRefusalsMetric,
		"Writes a full store refused (bus.ErrStoreFull), by store, its stream as the store's fill series names it (ENVOY_NOTIFICATIONS, KV_<bucket>): each one a route answered 503 with Retry-After, and each one of the listener's own writes with no sender (the session reaper's deletes, the role claim reaper's releases, the known-session store's record writes) that it logged and tries again; no delivery and no other refusal is counted here")
}

// storeFullRefusalsKey is the context key every request carries the listener's
// envoy_listener_store_full_refusals_total under (withStoreFullRefusals).
type storeFullRefusalsKey struct{}

// withStoreFullRefusals serves next with refusals in each request's context, where every route's
// refusal of a full store finds it (storeFullRefusalsOf): the routes answer through functions that
// take the request's context and no listener state (writeBusUnavailable, writeStoreError,
// writeLegionAgentError, refuseBrokerToken), and the writer is left as it is, since the body reader
// needs net/http's own (beginMessageRoute).
func withStoreFullRefusals(refusals *metrics.Counter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), storeFullRefusalsKey{}, refusals)))
	})
}

// storeFullRefusalsOf is the counter ctx carries (withStoreFullRefusals), nil for a context that
// carries none, which counts nothing (metrics.Counter.Add): a test that serves a handler without
// it.
func storeFullRefusalsOf(ctx context.Context) *metrics.Counter {
	refusals, _ := ctx.Value(storeFullRefusalsKey{}).(*metrics.Counter)
	return refusals
}

// storeFullText is the error of the 503 every route answers a write a full store refused:
// streamFullPrefix, the store as bus.FullStoreName names it, and err, which names the store again
// in its own words and carries the server's answer.
func storeFullText(store string, err error) string {
	return fmt.Sprintf("%s (store %s): %s", streamFullPrefix, store, err)
}

// answerStoreFull is what every route does with a write store refused because it is full, before
// it writes its 503: it counts the refusal once in refusals under store, sets Retry-After: 1, since
// the same write is taken once age, a delete or an operator has made room, and returns the 503's
// error (storeFullText).
func answerStoreFull(w http.ResponseWriter, refusals *metrics.Counter, store string, err error) string {
	refusals.Inc([2]string{"store", store})
	w.Header().Set("Retry-After", "1")
	return storeFullText(store, err)
}

// webhookStoreFullAnswer is the webhook routes' answer to a delivery whose publish or CI record a
// full store refused (webhook.WithStoreFullAnswer): counted once in refusals under its store, and
// answered 503 with Retry-After: 1 and the text every route gives a full store (storeFullText). The
// webhook handlers take it as an option, since they answer through their own package.
func webhookStoreFullAnswer(refusals *metrics.Counter) webhook.HandlerOption {
	return webhook.WithStoreFullAnswer(func(store string, err error) string {
		refusals.Inc([2]string{"store", store})
		return storeFullText(store, err)
	})
}

// knownRecordStoreFullLine is the WARN a known-session record write with no sender to answer logs
// when the full known-session bucket refused it (noteStoreFull): the record an interest change
// writes (recordFollowedTopics) and the one a clean stop moves on (deleteSessionHandler). The
// session's next registration writes its record again.
const knownRecordStoreFullLine = "known-session record not written: its store is full; the session's next registration writes it again"

// noteStoreFull reports whether err, from a write of the listener's own that answers no sender, is
// a full store's refusal, and when it is counts it once in refusals under its store and logs line
// once at WARN naming the store, with attrs and the error: the write is tried again at its next
// pass (or the next request that makes it), and the line is all an operator sees of it besides the
// count. Any other error is false and logs nothing, so the caller logs it as it always has.
func noteStoreFull(logger *logging.Logger, refusals *metrics.Counter, line string, err error, attrs ...slog.Attr) bool {
	store, full := bus.FullStoreName(err)
	if !full {
		return false
	}
	refusals.Inc([2]string{"store", store})
	logger.Warn(line, append(attrs, slog.String("store", store), slog.String("error", err.Error()))...)
	return true
}
