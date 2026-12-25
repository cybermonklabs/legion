package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

const recordGoldenIssue = "LEGION-208"

func recordAsked(t *testing.T, handler http.Handler, remote, key string, contract int) *httptest.ResponseRecorder {
	t.Helper()
	return asked(t, handler, remote, "/legion/v1/issues/"+key+"/record", contract)
}

func recordOf(t *testing.T, handler http.Handler, remote, key string, contract int) []byte {
	t.Helper()
	recorder := recordAsked(t, handler, remote, key, contract)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the record of %s = %d, want 200; body %s", key, recorder.Code, recorder.Body)
	}
	return []byte(strings.TrimSpace(recorder.Body.String()))
}

func issuesOf(t *testing.T, state []byte) map[string]json.RawMessage {
	t.Helper()
	var body struct {
		Issues map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(state, &body); err != nil {
		t.Fatalf("decode the state %s: %v", state, err)
	}
	if len(body.Issues) == 0 {
		t.Fatalf("the state %s records no issue; this proves nothing", state)
	}
	return body.Issues
}

func TestTheRecordEqualsTheIssuesRecordInTheWholeProjectBody(t *testing.T) {
	t.Parallel()
	handler := stateServer(t, populatedState(t), podClaims(DaemonAPIVersion()))
	issues := issuesOf(t, stateAsked(t, handler, statePodAddr+":41000"))

	for key, inState := range issues {
		t.Run(key, func(t *testing.T) {
			record := recordOf(t, handler, statePodAddr+":41000", key, 0)

			if string(record) != string(inState) {
				t.Errorf("the record of %s = %s,\nwant the record the whole-project body holds %s", key, record, inState)
			}
		})
	}
}

func TestTheRecordIsShapedAsTheIssueInsideTheStateIs(t *testing.T) {
	t.Parallel()
	for _, contract := range SupportedContracts() {
		t.Run(strconv.Itoa(contract), func(t *testing.T) {
			handler := stateServer(t, populatedState(t), podClaims(DaemonAPIVersion()))
			issues := issuesOf(t, stateStating(t, handler, "192.0.2.1:41000", contract))

			for key, inState := range issues {
				record := recordOf(t, handler, "192.0.2.1:41000", key, contract)

				if string(record) != string(inState) {
					t.Errorf("the record of %s at contract %d = %s,\nwant the record the state at that contract holds %s",
						key, contract, record, inState)
				}
			}
		})
	}
}

func TestTheRecordRouteRefusesAnIssueItHoldsNoRecordFor(t *testing.T) {
	t.Parallel()
	const unknown = "LEGION-999"
	handler := stateServer(t, populatedState(t), podClaims(DaemonAPIVersion()))
	if _, recorded := issuesOf(t, stateAsked(t, handler, statePodAddr+":41000"))[unknown]; recorded {
		t.Fatalf("the fixture records %s; this proves nothing", unknown)
	}

	recorder := recordAsked(t, handler, statePodAddr+":41000", unknown, 0)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("the record of an unrecorded issue = %d, want 404; body %s", recorder.Code, recorder.Body)
	}
	var refusal Failure
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", recorder.Body, err)
	}
	if refusal.Code != recordNotFound {
		t.Errorf("the refusal's code = %q, want %q", refusal.Code, recordNotFound)
	}
	if want := "The daemon has no record for " + unknown; refusal.Error != want {
		t.Errorf("the refusal = %q, want the words read_record answers today, %q", refusal.Error, want)
	}
}

func TestTheRecordRouteAnswersACallerNoPodClaims(t *testing.T) {
	t.Parallel()
	handler := stateServer(t, populatedState(t), podClaims(ServingFloor))

	record := recordAsked(t, handler, "192.0.2.1:41000", recordGoldenIssue, 0)

	if record.Code != http.StatusOK {
		t.Fatalf("the record = %d, want 200; body %s", record.Code, record.Body)
	}
	written, err := json.Marshal(populatedState(t).Issues[recordGoldenIssue])
	if err != nil {
		t.Fatalf("marshal the fixture's record: %v", err)
	}
	if got := strings.TrimSpace(record.Body.String()); got != string(written) {
		t.Errorf("the record = %s,\nwant the record this contract writes %s", got, written)
	}
}

func TestHealthNamesTheDaemonsProject(t *testing.T) {
	t.Parallel()
	const project = "example-project"
	server := NewServer("127.0.0.1", 8437, Options{Project: project})
	recorder := httptest.NewRecorder()

	server.Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("healthz = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var health map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode the health body %s: %v", recorder.Body, err)
	}
	want := map[string]string{"status": "ok", "project": project}
	if !maps.Equal(health, want) {
		t.Errorf("the health body = %v, want %v", health, want)
	}
	if runtime.GOOS != "linux" {
		return
	}

	readMemoryHeader := func(name string) uint64 {
		t.Helper()
		header := recorder.Header().Get(name)
		value, err := strconv.ParseUint(header, 10, 64)
		if err != nil {
			t.Fatalf("GET /healthz header %s = %q, want a byte count: %v", name, header, err)
		}
		if value < 1<<20 || value%uint64(os.Getpagesize()) != 0 {
			t.Errorf("GET /healthz header %s = %d, want a page-aligned byte count of at least 1 MiB", name, value)
		}
		return value
	}
	resident := readMemoryHeader("X-Legion-Resident-Memory-Bytes")
	peak := readMemoryHeader("X-Legion-Peak-Resident-Memory-Bytes")
	if peak < resident {
		t.Errorf("peak resident memory = %d bytes, below resident memory = %d bytes", peak, resident)
	}
}
