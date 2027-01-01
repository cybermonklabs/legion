//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type approvalRead struct {
	Approval *struct {
		State         string  `json:"state"`
		LatestVersion int     `json:"latest_version"`
		Version       *int    `json:"version"`
		Reason        *string `json:"reason"`
		AskID         *string `json:"ask_id"`
		WaitingOn     string  `json:"waiting_on"`
		By            *struct {
			ID string `json:"id"`
		} `json:"by"`
		CarriesVersion *int `json:"carries_version"`
	} `json:"approval"`
}

func ReadApproval(t *testing.T, handler http.Handler, artifactID string) approvalRead {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read artifact: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[approvalRead](t, response)
}

type ReviewEvent struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func IssueEvents(t *testing.T, handler http.Handler, issueKey string) []ReviewEvent {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[[]ReviewEvent](t, response)
}

func AskEventCounts(t *testing.T, handler http.Handler, issueKey, askID string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, event := range IssueEvents(t, handler, issueKey) {
		var payload struct {
			ID    string  `json:"id"`
			AskID *string `json:"ask_id"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode %s payload: %v", event.Type, err)
		}
		if payload.ID == askID || (payload.AskID != nil && *payload.AskID == askID) {
			counts[event.Type]++
		}
	}
	return counts
}

func VersionReviewPath(artifactID, number string) string {
	return "/api/v1/artifacts/" + artifactID + "/versions/" + number + "/reviews"
}

func WriteReviewInTx(
	ctx context.Context,
	tx pgx.Tx,
	broker *events.Broker,
	artifact model.Artifact,
	version int,
	state, kind string,
	actor model.Actor,
	reason *string,
	askID *string,
) (model.ArtifactReview, model.Event, error) {
	var review model.ArtifactReview
	var event model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return new(docs.Ledger).QueueReview(b, broker, artifact, version, state, kind, actor, reason, askID, func(written model.ArtifactReview, appended model.Event) {
			review, event = written, appended
		})
	}); err != nil {
		return model.ArtifactReview{}, model.Event{}, err
	}
	return review, event, nil
}
