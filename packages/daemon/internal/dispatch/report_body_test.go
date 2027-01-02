package dispatch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

const reportRun = "5f0c3a52-6d3e-4a53-9a51-0f3c2f1f7a10"

type sentReport struct {
	method, path string
	header       http.Header
	body         string
}

func reportServer(t *testing.T, answer http.HandlerFunc) (*HTTPClient, *sentReport) {
	t.Helper()
	sent := &sentReport{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		*sent = sentReport{method: r.Method, path: r.URL.EscapedPath(), header: r.Header.Clone(), body: string(body)}
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	return New(server.URL, dispatchtest.Contract, http.DefaultTransport), sent
}

func TestARawReportGoesOutByteForByte(t *testing.T) {
	t.Parallel()
	client, sent := reportServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	const body = "{ \"summary\" : \"<b> & \u2028 \\u003c\",\n\t\"launch\":1.0, \"launch\":1, \"nobody_knows\": [ ] }\n"
	if _, err := client.SubmitRunReportBody(t.Context(), "ACME-7", reportRun, "key-1", []byte(body)); err != nil {
		t.Fatal(err)
	}
	if sent.body != body {
		t.Fatalf("Dispatch got the body %q, want the caller's bytes %q", sent.body, body)
	}
	if want := "/api/v2/issues/ACME-7/runs/" + reportRun + "/reports"; sent.method != http.MethodPut || sent.path != want {
		t.Fatalf("Dispatch got %s %s, want PUT %s", sent.method, sent.path, want)
	}
	for name, want := range map[string]string{
		IdempotencyKeyHeader: "key-1",
		"Content-Type":       "application/json",
		DaemonContractHeader: strconv.Itoa(dispatchtest.Contract),
	} {
		if got := sent.header.Values(name); len(got) != 1 || got[0] != want {
			t.Errorf("the header %s is %q, want %q alone", name, got, want)
		}
	}
}

func TestEachStatusOfARawReportIsAnAnswer(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]ReportAnswer{
		"a receipt":                      {Status: http.StatusOK, Body: []byte("{\"id\": \"r1\", \"status\":\"accepted\"}\n"), Echoed: true},
		"a replayed receipt":             {Status: http.StatusOK, Body: []byte(`{"id":"r1"}`), Echoed: true, Replayed: true},
		"a 200 that names no key":        {Status: http.StatusOK, Body: []byte("<html>a proxy</html>")},
		"a 200 that names another key":   {Status: http.StatusOK, Body: []byte(`{"id":"r1"}`)},
		"a redirect":                     {Status: http.StatusTemporaryRedirect, Body: []byte("moved")},
		"a refused login":                {Status: http.StatusUnauthorized, Body: []byte("no")},
		"a refused session":              {Status: http.StatusForbidden, Body: []byte(`{"code":"RUN_REPORT_FORBIDDEN"}`), Echoed: true},
		"a replayed conflict":            {Status: http.StatusConflict, Body: []byte(`{"code":"RUN_REPORT_CONFLICT"}`), Echoed: true, Replayed: true},
		"an outage that a proxy answers": {Status: http.StatusBadGateway, Body: []byte("bad gateway")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := 0
			client, _ := reportServer(t, func(w http.ResponseWriter, r *http.Request) {
				asked++
				w.Header().Set("Location", "/elsewhere")
				switch {
				case want.Echoed:
					w.Header().Set(IdempotencyKeyHeader, r.Header.Get(IdempotencyKeyHeader))
				case name == "a 200 that names another key":
					w.Header().Set(IdempotencyKeyHeader, "KEY-1")
				}
				if want.Replayed {
					w.Header().Set(IdempotencyReplayedHeader, "?1")
				}
				w.WriteHeader(want.Status)
				_, _ = w.Write(want.Body)
			})
			got, err := client.SubmitRunReportBody(t.Context(), "ACME-7", reportRun, "key-1", []byte("{}"))
			if err != nil {
				t.Fatalf("the status %d is the error %v, want an answer", want.Status, err)
			}
			if got.Status != want.Status || string(got.Body) != string(want.Body) || got.Echoed != want.Echoed || got.Replayed != want.Replayed {
				t.Fatalf("got the answer %+v with the body %q, want %+v with %q", got, got.Body, want, want.Body)
			}
			if asked != 1 {
				t.Fatalf("one send made %d requests, want one: a report follows no redirect", asked)
			}
		})
	}
}

type loginPerRequest struct{ asked int }

func (l *loginPerRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	l.asked++
	presented := r.Clone(r.Context())
	presented.Header.Set("Authorization", "Bearer login-"+strconv.Itoa(l.asked))
	return http.DefaultTransport.RoundTrip(presented)
}

func TestARawReportAsksForTheLoginAtEachSend(t *testing.T) {
	t.Parallel()
	client, sent := reportServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	client = New(client.baseURL, dispatchtest.Contract, &loginPerRequest{})
	for _, want := range []string{"Bearer login-1", "Bearer login-2"} {
		if _, err := client.SubmitRunReportBody(t.Context(), "ACME-7", reportRun, "key-1", []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if got := sent.header.Get("Authorization"); got != want {
			t.Fatalf("the send has the login %q, want %q", got, want)
		}
	}
}

func TestARawReportWithoutAWholeAnswerIsAnError(t *testing.T) {
	t.Parallel()
	ended, end := context.WithCancel(context.Background())
	end()
	for name, tc := range map[string]struct {
		ctx    context.Context
		answer http.HandlerFunc
	}{
		"the connection ends before the answer": {context.Background(), func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }},
		"the connection ends inside the answer": {context.Background(), func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"id":"r1"`))
		}},
		"the caller's time is over": {ended, func(http.ResponseWriter, *http.Request) {}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, _ := reportServer(t, tc.answer)
			if got, err := client.SubmitRunReportBody(tc.ctx, "ACME-7", reportRun, "key-1", []byte("{}")); err == nil {
				t.Fatalf("got the answer %+v, want an error: a caller would take it as final", got)
			}
		})
	}
	t.Run("Dispatch is silent", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		client, _ := reportServer(t, func(http.ResponseWriter, *http.Request) { <-release })
		t.Cleanup(func() { close(release) })
		client.timeout = 50 * time.Millisecond
		patient, end := context.WithTimeout(context.Background(), 10*time.Second)
		defer end()
		if got, err := client.SubmitRunReportBody(patient, "ACME-7", reportRun, "key-1", []byte("{}")); err == nil || patient.Err() != nil {
			t.Fatalf("got the answer %+v and the error %v from a Dispatch that never answered, want an error by the client's own limit of %s", got, err, client.timeout)
		}
	})
}

func TestAReportOfTheWorkersOwnLoginNamesNoSession(t *testing.T) {
	t.Parallel()
	client, sent := reportServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(IdempotencyKeyHeader, r.Header.Get(IdempotencyKeyHeader))
		_, _ = w.Write([]byte(`{"id":"r1","status":"accepted"}`))
	})
	receipt, err := client.SubmitRunReport(t.Context(), "ACME-7", reportRun, report.Submission{Launch: 1, BindingID: "b1", Facts: report.Facts{Summary: "Done."}})
	if err != nil || receipt.ID != "r1" {
		t.Fatalf("got the receipt %+v and the error %v, want Dispatch's receipt", receipt, err)
	}
	if strings.Contains(sent.body, "session") {
		t.Fatalf("the report went out as %s: Dispatch refuses a session from the worker's own login", sent.body)
	}
}

func TestTaskReportCatalogueReusesOnlyAnIdenticalPositiveAnswer(t *testing.T) {
	const ready = `{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`
	const revoked = `{"paths":{"/api/v2/issues/{key}/runs/{run}/report":{"put":{}}}}`
	const readyAgain = `{"info":{"version":"next"},"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`
	const marked = `{"placement":{"workspace":"issue","place_key":"ACME-7"},"report_write_route":"reports"}`
	steps := []struct {
		body        string
		status      int
		wantDecode  int
		wantWrite   int32
		wantRefusal string
	}{
		{ready, http.StatusOK, 1, 1, ""},
		{ready, http.StatusOK, 1, 2, ""},
		{revoked, http.StatusOK, 2, 2, "does not advertise durable run reports"},
		{revoked, http.StatusOK, 3, 2, "does not advertise durable run reports"},
		{"unavailable", http.StatusServiceUnavailable, 3, 2, "could not confirm Dispatch supports durable run reports"},
		{`{"paths":`, http.StatusOK, 4, 2, "decode Dispatch GET /api/v2/openapi response:"},
		{`{"paths":`, http.StatusOK, 5, 2, "decode Dispatch GET /api/v2/openapi response:"},
		{readyAgain, http.StatusOK, 6, 3, ""},
		{readyAgain, http.StatusOK, 6, 4, ""},
	}
	var reads, writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/openapi":
			i := reads.Add(1) - 1
			if int(i) >= len(steps) {
				t.Errorf("unexpected extra OpenAPI request %d", i+1)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(steps[i].status)
			_, _ = io.WriteString(w, steps[i].body)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v2/issues/ACME-7/runs/"+reportRun+"/launches/"):
			writes.Add(1)
			if r.URL.RawQuery != "report_write_route=reports" {
				t.Errorf("unmarked binding: %s", r.URL.RequestURI())
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, marked)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := New(server.URL, dispatchtest.Contract, server.Client().Transport)
	decodes := 0
	client.decode = func(payload []byte, destination any) error {
		if string(payload) != marked {
			decodes++
		}
		return json.Unmarshal(payload, destination)
	}
	for i, step := range steps {
		got, err := client.ConfirmTaskLaunch(t.Context(), "ACME-7", reportRun, uint64(i+1), report.Binding{})
		if step.wantRefusal == "" {
			if err != nil || got.ReportWriteRoute != "reports" || got.Placement == nil {
				t.Fatalf("launch %d: confirmation %+v (%v), want durable placement", i+1, got, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), step.wantRefusal) || got.Placement != nil {
			t.Fatalf("launch %d: confirmation %+v (%v), want refusal %q without placement", i+1, got, err, step.wantRefusal)
		}
		if got := reads.Load(); got != int32(i+1) {
			t.Fatalf("launch %d made %d OpenAPI requests, want %d", i+1, got, i+1)
		}
		if decodes != step.wantDecode || writes.Load() != step.wantWrite {
			t.Fatalf("launch %d: OpenAPI decodes = %d, bindings = %d, want %d and %d", i+1, decodes, writes.Load(), step.wantDecode, step.wantWrite)
		}
	}
}
