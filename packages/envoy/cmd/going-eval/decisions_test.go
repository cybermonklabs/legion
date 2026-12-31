package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheRecorderWritesEachDecisionCallBesideItsTry(t *testing.T) {
	var seenPath, seenBearer string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath, seenBearer = r.URL.Path, r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model": "jev-latest", "answers": {"line": {"type": "choice", "choice": "do", "probabilities": {"do": 0.8, "ask": 0.2}}}}`)
	}))
	defer upstream.Close()
	out := t.TempDir()
	trusted := filepath.Join(out, "upstream.pem")
	if err := os.WriteFile(trusted, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder, err := startDecisionRecorder(upstream.URL+"/base", trusted, out)
	if err != nil {
		t.Fatal(err)
	}
	defer recorder.close()
	bundle, err := os.ReadFile(recorder.bundle)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(bundle)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	call := `{"model": "jev-latest", "state": {"request": "close DEMO-3"}, "questions": {"line": {"type": "choice", "criteria": {"do": "a change", "ask": "a question"}}}}`
	request, err := http.NewRequest(http.MethodPost, recorder.endpoint("change-01", 2)+"/v1/systemone", strings.NewReader(call))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer the-secret-key")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !bytes.Contains(answer, []byte(`"probabilities"`)) {
		t.Fatalf("the server got HTTP %d %s, want the model's own answer", response.StatusCode, answer)
	}
	if seenPath != "/base/v1/systemone" || seenBearer != "Bearer the-secret-key" {
		t.Fatalf("the model saw %q with %q, want the route under the endpoint's path and the server's own bearer", seenPath, seenBearer)
	}
	written, err := os.ReadFile(filepath.Join(out, decisionsName("change-01", 2)))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(written, []byte("the-secret-key")) {
		t.Fatal("the recorder wrote the bearer")
	}
	var line struct {
		Status  int `json:"status"`
		Request struct {
			State     map[string]string `json:"state"`
			Questions map[string]struct {
				Criteria map[string]string `json:"criteria"`
			} `json:"questions"`
		} `json:"request"`
		Answer struct {
			Answers map[string]struct {
				Choice        string             `json:"choice"`
				Probabilities map[string]float64 `json:"probabilities"`
			} `json:"answers"`
		} `json:"answer"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(written), &line); err != nil {
		t.Fatalf("the recorder wrote %s: %v", written, err)
	}
	got := line.Answer.Answers["line"]
	if line.Status != http.StatusOK || line.Request.State["request"] != "close DEMO-3" || len(line.Request.Questions["line"].Criteria) != 2 ||
		got.Choice != "do" || got.Probabilities["ask"] != 0.2 {
		t.Fatalf("the recorder wrote %s, want the question, its options, the choice and its probabilities", written)
	}
	if response, err := client.Post(recorder.endpoint("../x", 1)+"/v1/systemone", "application/json", strings.NewReader(call)); err != nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("a call under a path that names no try answered %v %v, want 404", response, err)
	}
}

func TestTheRunsFramesAreWrittenBesideItsTry(t *testing.T) {
	out := t.TempDir()
	frames := []runFrame{{Event: "step", Data: json.RawMessage(`{"n":1}`)}, {Event: "end", Data: json.RawMessage(`{}`)}}
	if err := writeEvents(out, "find-01", 1, frames); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(out, eventsName("find-01", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != "{\"event\":\"step\",\"data\":{\"n\":1}}\n{\"event\":\"end\",\"data\":{}}\n" {
		t.Fatalf("wrote %q", written)
	}
	held, err := readRecords(out)
	if err != nil || len(held) != 0 {
		t.Fatalf("the records read %v (%v), want the frames apart from the records", held, err)
	}
}
