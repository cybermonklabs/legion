package activityhours

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	}{{396, true}, {158, false}, {307, false}, {159, false}, {241, false}, {497, false}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(c.code))
			w.WriteHeader(http.StatusInternalServerError)
		}))
		store := TelemetryStore(telemetry.NewReader(telemetry.Config{URL: server.URL, Read: eventstoreaccess.Login{User: "legion_dispatch"}}))
		scope := activity.Scope{Project: "HRS", Visible: []string{"HRS"}}
		_, err := store.ProjectHours(context.Background(), scope, activity.Window{From: chartAt(2, 0), To: chartAt(3, 0)})
		server.Close()
		if err == nil || errors.Is(err, activity.ErrHoursTooLarge) != c.tooLarge || !eventstoreaccess.IsCode(err, c.code) {
			t.Errorf("the store's exception %d gives %v, want an error that keeps the code and wraps ErrHoursTooLarge: %v", c.code, err, c.tooLarge)
		}
	}
}
