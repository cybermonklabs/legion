package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/modeltest"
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

// ferryLookups answers as the database of a caller who sees the project FERRY alone, where event 41 is FERRY's and
// event 42 is HARBOR's. order holds each look-up as it came.
type ferryLookups struct {
	store.Conn
	order []string
}

func (l *ferryLookups) QueryRow(context.Context, string, ...any) pgx.Row {
	l.order = append(l.order, "sight")
	return ferrySight{}
}

func (l *ferryLookups) Query(context.Context, string, ...any) (pgx.Rows, error) {
	l.order = append(l.order, "events")
	return &ferryEvents{}, nil
}

func (l *ferryLookups) server() *Server {
	pool := store.NewPool(nil, func(store.Conn) store.Conn { return l })
	return &Server{Deps: Deps{Store: &store.Store{Pool: pool}, ResolveWriteDestinations: func(context.Context, func() context.Context, []int64) ([]model.WriteEventDestinations, error) {
		l.order = append(l.order, "receivers")
		return nil, nil
	}}}
}

type ferrySight struct{}

func (ferrySight) Scan(dest ...any) error {
	sees, restricted, anyPrivate, lists := dest[0].(*[]string), dest[1].(*bool), dest[2].(*bool), dest[3].(*bool)
	*sees, *restricted, *anyPrivate, *lists = []string{"FERRY"}, false, true, false
	return nil
}

type ferryEvents struct {
	pgx.Rows
	read int
}

func (e *ferryEvents) Next() bool {
	e.read++
	return e.read <= 2
}

func (e *ferryEvents) Scan(dest ...any) error {
	id, project := dest[0].(*int64), dest[1].(*string)
	*id, *project = int64(40+e.read), []string{"FERRY", "HARBOR"}[e.read-1]
	return nil
}

func (*ferryEvents) Close()                        {}
func (*ferryEvents) Err() error                    { return nil }
func (*ferryEvents) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }

func TestAWriteReadsItsCallersSightBeforeItsEventsAndTheirReceivers(t *testing.T) {
	t.Parallel()
	lookups := &ferryLookups{}
	request := context.WithValue(t.Context(), http.ServerContextKey, &http.Server{})
	answer := lookups.server().WriteRecipients(WithRequestViewer(request, modeltest.BrowserActor("alice")), []int64{41, 42})
	if want := []string{"sight", "events", "receivers"}; !slices.Equal(lookups.order, want) {
		t.Errorf("the write looks up %v, want %v", lookups.order, want)
	}
	if want := []int64{41}; !slices.Equal(answer.EventIDs, want) {
		t.Errorf("the write names the events %v to a caller who sees FERRY, want %v", answer.EventIDs, want)
	}
}

func TestAWriteOfARequestThatCarriesNoViewerNamesNoEventAndNoReceiver(t *testing.T) {
	t.Parallel()
	lookups := &ferryLookups{}
	request := context.WithValue(t.Context(), http.ServerContextKey, &http.Server{})
	answer := lookups.server().WriteRecipients(request, []int64{41, 42})
	if slices.Contains(lookups.order, "receivers") {
		t.Errorf("the write looks up %v, want no receivers", lookups.order)
	}
	if answer.Known || len(answer.EventIDs) != 0 || len(answer.Items) != 0 {
		t.Errorf("write recipients = %+v, want no event, nobody and an audience that is not known", answer)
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
