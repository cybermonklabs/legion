package main

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const wakeStreamTimeFormat = time.RFC3339Nano

func sessionWakeHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var request listenerwire.SessionWakeRequest
		if status, message := readAPIBody(w, r, &request); status != 0 {
			writeJSONError(w, status, message)
			return
		}
		delivery := request.Delivery
		item := contracts.AgentSendEnvelope(delivery.Session, delivery.Key, contracts.Message{
			Source: "agent", SourceSession: delivery.Sender, Text: delivery.Text,
		})
		caller, _ := brokerCaller(r)
		if caller.Delegated || !daemonSendsAsItself(r, item) || isTaskSubagentAddress(delivery.Session) {
			writeJSONError(w, http.StatusForbidden, "a session wake requires its project's daemon")
			return
		}
		prepare := request.Action == listenerwire.WakePrepare
		switch request.Action {
		case listenerwire.WakePrepare, listenerwire.WakeRead, listenerwire.WakeOriginal, listenerwire.WakeFallback:
		default:
			writeJSONError(w, http.StatusBadRequest, "invalid session wake action")
			return
		}
		if !wakeDeliveryKey(delivery.Key) || delivery.Session == "" || strings.ContainsAny(delivery.Session, " \t\r\n.>*\x00") ||
			(prepare && request.Guard != (listenerwire.SessionWakeGuard{})) {
			writeJSONError(w, http.StatusBadRequest, "invalid session wake delivery or guard")
			return
		}
		digest := request.DeliveryDigest
		if digest == ([32]byte{}) || request.Action == listenerwire.WakeOriginal && digest != delivery.Digest() {
			writeJSONError(w, http.StatusBadRequest, "invalid session wake delivery digest")
			return
		}
		fence := d.sessionWakeFencedStream
		if !prepare && (request.Guard.Sequence == 0 || request.Guard.Stream != fence) {
			writeJSONError(w, http.StatusServiceUnavailable, "the session wake has no guard for this stream")
			return
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		if err := d.client.SessionWakeStream(ctx, fence, bus.SessionWakeOutcomeSubject(delivery)); err != nil {
			writeStoreError(ctx, w, err, http.StatusServiceUnavailable)
			return
		}
		read := func() (listenerwire.SessionWakeResponse, error) {
			return d.client.ReadSessionWake(ctx, delivery, digest, fence)
		}
		result, err := read()
		if prepare && errors.Is(err, nats.ErrMsgNotFound) {
			_ = d.client.WriteSessionWake(ctx, delivery, listenerwire.SessionWakeResponse{
				DeliveryDigest: digest, Guard: listenerwire.SessionWakeGuard{Stream: fence}, State: listenerwire.WakeOpen,
			}, nil)
			result, err = read()
		}
		if err != nil || prepare && result.State != listenerwire.WakeOpen || !prepare && result.Guard != request.Guard {
			writeJSONError(w, http.StatusServiceUnavailable, "the original session wake record is unavailable")
			return
		}
		if prepare || request.Action == listenerwire.WakeRead || result.State != listenerwire.WakeOpen {
			writeJSON(w, http.StatusOK, result)
			return
		}
		result.State = request.Action
		var original *contracts.Envelope
		if result.State == listenerwire.WakeOriginal {
			if err := item.Validate(); err != nil || strings.TrimSpace(delivery.Text) == "" {
				writeJSON(w, http.StatusUnprocessableEntity, listenerwire.APIError{Code: listenerwire.CodeWakeRefused, Error: "invalid original session message"})
				return
			}
			target, state, err := liveSessionEntry(ctx, d.clk(), d.sessions, delivery.Session, sendRequestBound(sendSessionReadTimeout), notGone, d.sessions.Refresh)
			if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				writeStoreError(ctx, w, err, http.StatusServiceUnavailable)
				return
			}
			if err == nil {
				hidden, scopeErr := d.privateProjects.holdOf(r).hidesScope(entryScope(target))
				if hidden || scopeErr != nil {
					writeJSONError(w, http.StatusServiceUnavailable, "the original session is outside the daemon's current routing scope")
					return
				}
			}
			if err != nil || state != session.Live || (target.Delivery == session.DeliveryConsumer &&
				(len(target.Capabilities) == 0 || !probeSessionConnection(ctx, d.clk(), d.client, delivery.Session, logger))) {
				writeJSONError(w, http.StatusConflict, "the original session is not connected")
				return
			}
			held, err := d.holdsWakeRole(ctx, delivery.Session, delivery.Sender)
			if err != nil {
				writeStoreError(ctx, w, err, http.StatusServiceUnavailable)
				return
			}
			if !held {
				writeJSONError(w, http.StatusConflict, "the original session does not hold its role")
				return
			}
			item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, delivery.Sender)
			item.HandoffScope = sessionWakeHandoffScope
			result.EventID, original = item.EventID, &item
		}
		// A timeout or a failed compare can both leave a winner. Settle only from the readback.
		writeErr := d.client.WriteSessionWake(ctx, delivery, result, original)
		result, err = read()
		if err != nil || result.Guard != request.Guard || result.State == listenerwire.WakeOpen {
			if original != nil && (errors.Is(writeErr, bus.ErrTooLarge) || errors.Is(writeErr, nats.ErrMaxPayload)) {
				writeJSON(w, http.StatusUnprocessableEntity, listenerwire.APIError{Code: listenerwire.CodeWakeRefused, Error: "the original session message exceeds the broker's size limit"})
			} else if writeErr != nil {
				writeStoreError(ctx, w, writeErr, http.StatusServiceUnavailable)
			} else {
				writeJSONError(w, http.StatusServiceUnavailable, "the session wake outcome could not be read back")
			}
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func wakeDeliveryKey(value string) bool {
	key, found := strings.CutPrefix(value, "legion-outbox:")
	row, stamp, timed := strings.Cut(key, ":")
	rowID, a := strconv.ParseInt(row, 10, 64)
	micros, b := strconv.ParseInt(stamp, 10, 64)
	return found && timed && a == nil && b == nil && rowID > 0 && micros > 0 && strconv.FormatInt(rowID, 10) == row && strconv.FormatInt(micros, 10) == stamp
}
