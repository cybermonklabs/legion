package core

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestInvalidRefusalLogsItsCaller(t *testing.T) {
	// Not parallel: renderCode logs through the process-wide default logger.
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)

	_, file, _, _ := runtime.Caller(0)
	seen := 0
	checkSite := func(writer string, line int) {
		t.Helper()
		records := logs.Records()
		newRecords := records[seen:]
		seen = len(records)
		if len(newRecords) != 1 {
			t.Errorf("%s: logged %d records, want 1 refusal", writer, len(newRecords))
			return
		}
		var site string
		newRecords[0].Attrs(func(attr slog.Attr) bool {
			if attr.Key == "site" {
				site = attr.Value.String()
				return false
			}
			return true
		})
		if want := file + ":" + strconv.Itoa(line); site != want {
			t.Errorf("%s: refusal logged site %q, want %q", writer, site, want)
		}
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/", nil)
	var invalid apicode.Code
	response := httptest.NewRecorder()
	_, _, line, _ := runtime.Caller(0)
	WriteError(response, request, invalid, "invalid code")
	checkSite("WriteError", line+1)

	_, _, line, _ = runtime.Caller(0)
	RefusalPair(request, invalid)
	checkSite("RefusalPair", line+1)

	var server Server
	err := Errorf(invalid, "invalid code")
	response = httptest.NewRecorder()
	_, _, line, _ = runtime.Caller(0)
	server.WriteHandlerError(response, request, err)
	checkSite("WriteHandlerError", line+1)
}
