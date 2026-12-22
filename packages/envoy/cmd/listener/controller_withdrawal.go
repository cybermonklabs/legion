package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	withdrawRoute     = "/v1/messages/withdraw"
	maxWithdrawalKeys = 100
)

func stampMessageOrigin(r *http.Request, item *contracts.Envelope) {
	item.OriginKey = item.DedupeKey
	item.OriginSession = ""
	caller, proved := brokerCaller(r)
	// A broker session with the reserved spelling but no Legion status is not a daemon.
	if proved && (!strings.HasPrefix(caller.Session, ciphertoken.LegionDaemonSessionPrefix) || daemonCaller(r)) {
		item.OriginSession = caller.Session
	}
}

func openMessageWithdrawals(ctx context.Context, client *bus.Client, replicas int) (bus.KeyValue, error) {
	kv, err := bus.EnsureKeyValue(ctx, client.Connection(), client.JS(), &nats.KeyValueConfig{
		Bucket: bus.WithdrawalBucket, TTL: contracts.DeliveryDuplicateWindow, Storage: nats.FileStorage, Replicas: replicas,
	})
	if err != nil {
		return bus.KeyValue{}, err
	}
	// The next listener to drain the role must see a withdrawal just acknowledged by this one.
	return kv.ReadingFromLeader()
}

// The digest fits one NATS subject token even if the accepted publication key has punctuation.
// The stored value keeps the original bytes so the digest alone does not authorize a withdrawal.
func withdrawalKey(role, key string) string {
	digest := sha256.Sum256([]byte(role + "\x00" + key))
	return hex.EncodeToString(digest[:])
}

func withdrawalValue(session, key string) []byte {
	return []byte(session + "\x00" + key)
}

func withdrawMessagesHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !daemonCaller(r) {
			writeJSONError(w, http.StatusForbidden, "only the project's proved Legion daemon may withdraw messages")
			return
		}
		var request struct {
			Role string   `json:"role"`
			Keys []string `json:"keys"`
		}
		if !decodeAPIBody(w, r, &request) {
			return
		}
		caller, _ := brokerCaller(r)
		if request.Role != contracts.ControllerRoleToken(strings.ToLower(caller.Projects[0])) {
			writeJSONError(w, http.StatusForbidden, "the daemon may withdraw messages only for its project's controller role")
			return
		}
		if len(request.Keys) == 0 || len(request.Keys) > maxWithdrawalKeys {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("keys must contain 1 to %d original dedupe keys", maxWithdrawalKeys))
			return
		}
		for _, key := range request.Keys {
			if strings.TrimSpace(key) == "" {
				writeJSONError(w, http.StatusBadRequest, "keys must not contain an empty key")
				return
			}
		}
		if d.delivery == nil || !d.delivery.withdrawals.Opened() {
			writeJSONError(w, http.StatusServiceUnavailable, "message withdrawal storage is unavailable")
			return
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		kv := d.delivery.withdrawals
		for _, key := range request.Keys {
			// Create rather than update: a repeat must not extend an existing key's expiry.
			address, value := withdrawalKey(request.Role, key), withdrawalValue(caller.Session, key)
			_, err := kv.CreateWithin(ctx, address, value)
			if bus.IsCASConflict(err) {
				var entry nats.KeyValueEntry
				entry, err = kv.GetFromLeader(ctx, address)
				if err == nil && !bytes.Equal(entry.Value(), value) {
					writeJSONError(w, http.StatusConflict, "a different withdrawal record has this key")
					return
				}
			}
			if err != nil {
				logger.Warn("listener could not record a message withdrawal", slog.String("role", request.Role), slog.String("error", err.Error()))
				writeBusUnavailable(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, struct{}{})
	}
}

// HTTP ingestion stamps the attribution. A stored frame without that attribution cannot match,
// even when the transport key looks like a daemon key.
func withdrawalProjectFor(role string, item contracts.Envelope) string {
	project, daemon := strings.CutPrefix(item.OriginSession, ciphertoken.LegionDaemonSessionPrefix)
	if item.OriginKey == "" || !daemon || project == "" || role != contracts.ControllerRoleToken(strings.ToLower(project)) {
		return ""
	}
	return project
}

func (cfg *listenerDeliveryHandlerConfig) messageWithdrawn(ctx context.Context, role string, item contracts.Envelope) bool {
	if withdrawalProjectFor(role, item) == "" || !cfg.withdrawals.Opened() {
		return false
	}
	entry, err := cfg.withdrawals.GetFromLeader(ctx, withdrawalKey(role, item.OriginKey))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		cfg.logger.Warn("listener could not read the withdrawal; delivery continues", slog.String("role", role), slog.String("error", err.Error()))
		return false
	}
	return bytes.Equal(entry.Value(), withdrawalValue(item.OriginSession, item.OriginKey))
}
