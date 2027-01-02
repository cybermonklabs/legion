package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAFailedReadOfWriteDestinationsNamesItsEventsInTheLog(t *testing.T) {
	// Not parallel: WriteRecipients logs through the process-wide default logger.
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
	server := &Server{Deps: Deps{Store: &store.Store{}, ResolveWriteDestinations: func(context.Context, func() context.Context, []int64) ([]model.WriteEventDestinations, error) {
		return nil, errors.New("the payload does not decode")
	}}}
	ids := []int64{41, 42}
	if answer := server.WriteRecipients(t.Context(), ids); answer.Known || !slices.Equal(answer.EventIDs, ids) {
		t.Errorf("write recipients = %+v, want an audience that is not known for events %v", answer, ids)
	}
	line, logged := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
		return line["error"] == "the payload does not decode"
	})
	if events, _ := line["events"].([]any); !logged || !slices.Equal(events, []any{41.0, 42.0}) {
		t.Errorf("the log holds %q, want one line with the error and both events", logs)
	}
}

func TestAWriteNamesNobodyWhereItsCallersSightIsNotRead(t *testing.T) {
	t.Parallel()
	server := &Server{Deps: Deps{Store: &store.Store{}, ResolveWriteDestinations: func(context.Context, func() context.Context, []int64) ([]model.WriteEventDestinations, error) {
		return []model.WriteEventDestinations{{Items: []model.WriteRecipient{{Kind: "session", ID: "agent", State: "routed"}}}}, nil
	}}}
	if answer := server.WriteRecipients(t.Context(), []int64{41}); answer.Known || len(answer.Items) != 0 {
		t.Errorf("write recipients = %+v, want nobody and an audience that is not known", answer)
	}
}

func TestANullResourceIsAnErrorOfItsReplay(t *testing.T) {
	t.Parallel()
	answer, request := httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v2/comments", nil)
	(&Server{}).WriteRefreshed(answer, request, http.StatusCreated, []byte(`{"advice":"say why"}`), (*model.Comment)(nil))
	if answer.Code != http.StatusInternalServerError {
		t.Errorf("the replay answered %d %s, want 500", answer.Code, answer.Body)
	}
}
