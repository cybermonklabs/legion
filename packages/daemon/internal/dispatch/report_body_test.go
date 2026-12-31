package dispatch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
			if want.Status == http.StatusOK {
				if got.Refusal != nil {
					t.Fatalf("a receipt is the refusal %v", got.Refusal)
				}
				return
			}
			if got.Refusal == nil || got.Refusal.Status != want.Status || got.Refusal.Echoed != want.Echoed || got.Refusal.Replayed != want.Replayed {
				t.Fatalf("got the refusal %+v, want the status and the two headers of %+v", got.Refusal, want)
			}
			if !json.Valid(want.Body) && strings.Contains(got.Refusal.Message, string(want.Body)) {
				t.Errorf("the refusal %q holds the words of a proxy", got.Refusal)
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
