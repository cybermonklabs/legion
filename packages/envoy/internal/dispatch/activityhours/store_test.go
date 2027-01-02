package activityhours

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

func TestTheStoreSaysWhichRefusalsAreForTheReadsSize(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		code     int
		tooLarge bool
	}{{396, true}, {158, false}, {307, false}, {159, false}, {241, false}, {497, false}, {46, false}, {47, false}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(c.code))
			w.WriteHeader(http.StatusInternalServerError)
		}))
		store := TelemetryStore(telemetry.NewReader(telemetry.Config{URL: server.URL, Read: eventstoreaccess.Login{User: "legion_dispatch"}}))
		scope := activity.Scope{Project: "HRS", Visible: []string{"HRS"}}
		_, err := store.ProjectHours(context.Background(), scope, activity.Window{From: chartAt(2, 0), To: chartAt(3, 0)}, nil)
		server.Close()
		if err == nil || errors.Is(err, activity.ErrHoursTooLarge) != c.tooLarge || !eventstoreaccess.IsCode(err, c.code) {
			t.Errorf("the store's exception %d gives %v, want an error that keeps the code and wraps ErrHoursTooLarge: %v", c.code, err, c.tooLarge)
		}
	}
}

func TestTheStorePassesTheClaimsAndReadsThePartOfTheHourEachRowCovers(t *testing.T) {
	t.Parallel()
	var statements []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		statements = append(statements, string(body))
		_, _ = io.WriteString(w, `{"issue_key":"HRS-2","session_id":"pod","worker_role":"","role":"","hour_ms":1798862400000,`+
			`"state_names":["model"],"state_ms":[3600000],"published_at":"2027-01-02 10:20:00.000000",`+
			`"cover_from_ms":1798863600000,"cover_to_ms":1798866000000}`+"\n")
	}))
	defer server.Close()
	store := TelemetryStore(telemetry.NewReader(telemetry.Config{URL: server.URL, Read: eventstoreaccess.Login{User: "legion_dispatch"}}))
	scope := activity.Scope{Project: "HRS", Visible: []string{"HRS"}}
	window := activity.Window{From: chartAt(2, 0), To: chartAt(6, 0)}
	claim := activity.HoursClaim{IssueKey: "HRS-2", SessionID: "pod", From: chartAt(4, 20), To: chartAt(5, 40)}
	rows, err := store.ProjectHours(context.Background(), scope, window, []activity.HoursClaim{claim})
	if err != nil {
		t.Fatal(err)
	}
	if want := "claims = [('HRS-2', 'pod', '2027-01-02 04:20:00.000', '2027-01-02 05:40:00.000')]"; len(statements) != 1 ||
		!strings.Contains(statements[0], want) {
		t.Errorf("the store was sent %q, want one statement that passes %s", statements, want)
	}
	if len(rows) != 1 || !rows[0].CoverFrom.Equal(chartAt(4, 20)) || !rows[0].CoverTo.Equal(chartAt(5, 0)) ||
		!rows[0].Hour.Equal(chartAt(4, 0)) {
		t.Errorf("the store reads %+v, want one row of the hour at 04:00 that covers 04:20 to 05:00", rows)
	}

	long := activity.HoursClaim{IssueKey: "HRS-2", SessionID: strings.Repeat("s", 1000), From: chartAt(4, 20), To: chartAt(5, 40)}
	many := make([]activity.HoursClaim, telemetry.MaxActivityClaimBytes/1000+1)
	for i := range many {
		many[i] = long
	}
	statements = nil
	if _, err := store.ProjectHours(context.Background(), scope, window, many); !errors.Is(err, activity.ErrHoursTooLarge) ||
		len(statements) != 0 {
		t.Errorf("claims whose text passes the reader's bound give %v after %d statements, want ErrHoursTooLarge before any", err,
			len(statements))
	}
	if _, err := store.ProjectHours(context.Background(), scope, window, many[:len(many)/2]); err != nil || len(statements) != 1 {
		t.Errorf("control: half of those claims give %v after %d statements, want one read", err, len(statements))
	}
}
