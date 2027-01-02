package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

const reviewSendKeyPrefix = "legion-review:"

var errReviewRoutedToArchitect = errors.New("the review send was resolved for architect delivery")
var errReviewHistoryUnavailable = errors.New("the notification stream cannot establish the original review attempt's delivery window")

const reviewRoutedToArchitect = `{"accepted":false}`

func reviewSendCaller(r *http.Request, key string) (project, sender string) {
	if project = provedDaemonProject(r); project != "" {
		caller, _ := brokerCaller(r)
		return project, caller.Session
	}
	if !reviewUsesSharedBearer(r) {
		return "", ""
	}
	timedKey, ok := strings.CutPrefix(key, reviewSendKeyPrefix)
	project, _, separated := strings.Cut(timedKey, ":")
	if !ok || !separated || !projectKey.MatchString(project) {
		return "", ""
	}
	return project, ciphertoken.LegionDaemonSessionPrefix + project
}

func reviewUsesSharedBearer(r *http.Request) bool {
	verified, _ := r.Context().Value(verifiedSharedBearerKey{}).(bool)
	return verified
}

func reviewSendTime(key, project string) (time.Time, bool) {
	when, ok := strings.CutPrefix(key, reviewSendKeyPrefix+project+":")
	row, micros, split := strings.Cut(when, ":")
	id, rowErr := strconv.ParseInt(row, 10, 64)
	stamp, timeErr := strconv.ParseInt(micros, 10, 64)
	if project == "" || !ok || !split || rowErr != nil || id < 1 || timeErr != nil || stamp < 1 ||
		row != strconv.FormatInt(id, 10) || micros != strconv.FormatInt(stamp, 10) {
		return time.Time{}, false
	}
	return time.UnixMicro(stamp), true
}

func reviewSendWindow(ctx context.Context, client *bus.Client, created time.Time) error {
	stream, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return err
	}
	age := time.Since(created)
	if stream.Created.IsZero() || stream.Created.After(created) || stream.Config.Duplicates <= 0 ||
		age >= stream.Config.Duplicates || stream.Config.MaxAge > 0 && age >= stream.Config.MaxAge {
		return errReviewHistoryUnavailable
	}
	return nil
}

func resolveReviewSendHandler(d *listenerDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if provedDaemonProject(r) == "" && !reviewUsesSharedBearer(r) {
			writeJSONError(w, http.StatusForbidden, "only the originating Legion daemon may resolve a review send")
			return
		}
		var request listenerwire.ResolveReviewSendRequest
		if status, msg := readAPIBody(w, r, &request); status != 0 {
			writeJSONError(w, status, msg)
			return
		}
		project, sender := reviewSendCaller(r, request.IdempotencyKey)
		created, ok := reviewSendTime(request.IdempotencyKey, project)
		if !ok || !natsgrant.SessionToken(request.TargetSession) {
			writeJSONError(w, http.StatusBadRequest, "the original review key of this project and exact session are required")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), listenerSendRequestBudget)
		defer cancel()
		accepted, err := resolveReviewSend(ctx, d.client, request, sender, created)
		if errors.Is(err, errReviewHistoryUnavailable) {
			writeJSON(w, http.StatusOK, listenerwire.ResolveReviewSendResponse{Uncertain: true})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Code: listenerwire.CodeBusUnanswered,
				Error: "could not establish the review send's disposition"})
			return
		}
		writeJSON(w, http.StatusOK, listenerwire.ResolveReviewSendResponse{Accepted: &accepted})
	}
}

func resolveReviewSend(ctx context.Context, client *bus.Client, request listenerwire.ResolveReviewSendRequest, sender string, created time.Time) (bool, error) {
	if err := reviewSendWindow(ctx, client, created); err != nil {
		return false, err
	}
	agent := contracts.LegacyAgentSubject(request.TargetSession)
	dedupeKey := contracts.AgentSendDedupeKey(request.TargetSession, request.IdempotencyKey)
	msgID := bus.KeyedMsgID(contracts.Envelope{DedupeKey: dedupeKey, Source: "agent"}, agent)
	marker := reviewMarkerSubject(request.TargetSession, request.IdempotencyKey)
	ack, err := client.PublishRetained(ctx, marker, []byte(reviewRoutedToArchitect), msgID)
	if err != nil || !ack.Duplicate {
		return false, err
	}
	sealed, err := reviewMarkerAt(ctx, client, marker, msgID, ack.Sequence)
	if err != nil || sealed {
		return false, err
	}
	stored, err := readCopyAt(ctx, client, agent, ack.Sequence)
	if err != nil {
		return false, err
	}
	var original contracts.Envelope
	if stored.MsgID != msgID || json.Unmarshal(stored.Data, &original) != nil || original.Source != "agent" ||
		original.SourceSession != sender || original.DedupeKey != dedupeKey {
		return false, fmt.Errorf("the stored review send does not match %s", agent)
	}
	return true, nil
}

func reviewMarkerSubject(session, key string) string {
	return bus.DirectSendReceiptPrefix + "origin." + session + "." + key + ".review"
}

func reviewMarkerAt(ctx context.Context, client *bus.Client, marker, msgID string, sequence uint64) (bool, error) {
	fenced, err := client.LastStoredMessage(ctx, marker)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fenced.Sequence != sequence || fenced.MsgID != msgID || string(fenced.Data) != reviewRoutedToArchitect {
		return false, fmt.Errorf("the review resolution marker does not match publication %d", sequence)
	}
	return true, nil
}
