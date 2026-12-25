package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

func deadlineResults(t *testing.T, handler http.Handler, issue, path string) issueResults {
	t.Helper()
	upstream := httptest.NewServer(handler)
	testcleanup.Add(t, upstream.Close)
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	request.URL.Scheme, request.URL.Host = "http", upstream.Listener.Addr().String()
	request.RequestURI = ""
	client := upstream.Client()
	client.Timeout = 10 * time.Second
	started := time.Now()
	response, err := client.Do(request)
	var body []byte
	if err == nil {
		body, err = io.ReadAll(response.Body)
		response.Body.Close()
	}
	elapsed := time.Since(started)
	t.Logf("cold %s HTTP elapsed=%s, error=%v", path, elapsed, err)
	if err != nil {
		t.Fatalf("cold %s failed the ten-second client deadline: %v", path, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("cold %s status=%d body=%s", path, response.StatusCode, body)
	}
	if elapsed >= 8*time.Second {
		t.Errorf("cold %s elapsed=%s, want well inside the ten-second deadline (<8s)", path, elapsed)
	}
	var read issueResults
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode complete results body: %v; body=%s", err, body)
	}
	if read.Issue != issue || read.VerificationArtifactID == "" {
		t.Fatalf("results identity = %+v", read)
	}
	return read
}

func latencyResults(t *testing.T, handler http.Handler, issue, check string, count int) ([]string, []string) {
	t.Helper()
	var commits, ids []string
	for index := range count {
		sha := fmt.Sprintf("%040x", 0x100+index)
		response := recordResult(t, handler, issue, resultBody(check, "pass", sha, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s: status=%d body=%s", sha, response.Code, response.Body.String())
		}
		commits = append(commits, sha)
		ids = append(ids, decodeBody[recordedResult](t, response).Result.ID)
	}
	return commits, ids
}

func assertLatencyResults(t *testing.T, read issueResults, check string, ids []string, answer string) {
	t.Helper()
	for _, id := range ids {
		standsAt(t, read, check, id, "the historical result", answer, false)
	}
}
