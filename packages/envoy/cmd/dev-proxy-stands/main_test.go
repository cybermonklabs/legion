// packages/envoy/cmd/dev-proxy-stands/main_test.go
//
// The command as a check script uses it: the real compiled binary, started, read for its JSON,
// called at its stand-ins, and read back at the routes its report names. What each stand-in
// answers is the stand-in package's own rows; what these rows are about is that a script can set
// what the stands answer and read back what they were asked.
package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// buildStands builds the command and returns its path.
func buildStands(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "dev-airlock-stands", Env: append(os.Environ(), "GOTOOLCHAIN=go1.27.3")})
}

// recordsOf reads one stand's recording route. Its one bound is the test binary's deadline
// (testwait.Context), so a stand the machine's load slows is waited for.
func recordsOf(t *testing.T, url string) []proxyrulestest.Request {
	t.Helper()
	var records []proxyrulestest.Request
	getJSON(t, url, &records)
	return records
}

// startStands starts the command with args, answers the report it printed, and stops it when
// the row ends.
func startStands(t *testing.T, args ...string) report {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(buildStands(t), args...)
	cmd.Stdout = w
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		t.Fatalf("start the command: %v", err)
	}
	_ = w.Close()
	done := make(chan error, 1)
	reaped := make(chan struct{})
	go func() {
		defer close(reaped)
		done <- cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-reaped
		_ = r.Close()
	})
	var out report
	var decodeErr error
	testwait.Returns(t, "the stands command's JSON report", func() {
		decodeErr = json.NewDecoder(bufio.NewReader(r)).Decode(&out)
	})
	if decodeErr != nil {
		_ = cmd.Process.Kill()
		testwait.Receive(t, "the stands command to be reaped once killed", reaped)
		t.Fatalf("read the command's JSON: %v\n%s", decodeErr, stderr.String())
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		testwait.Receive(t, "the stands command to exit on SIGTERM", done)
	})
	return out
}

// setTheAnswer posts one answer to a stand's answer route.
func setTheAnswer(t *testing.T, url, answer string) (int, string) {
	t.Helper()
	return askStand(t, http.MethodPost, url, map[string]string{"Content-Type": "application/json"}, answer)
}

// askTheModel makes one Messages API call against the model stand and answers the event stream
// it got, which is where the answer the route set rides.
func askTheModel(t *testing.T, url string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, url+"/v1/messages",
		strings.NewReader(`{"model":"the-judge-model","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"decide this"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	reply, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("call the model stand: %v", err)
	}
	defer reply.Body.Close()
	body, err := io.ReadAll(reply.Body)
	if err != nil {
		t.Fatalf("read the model stand's answer: %v", err)
	}
	if reply.StatusCode != http.StatusOK {
		t.Fatalf("the model stand answered %d %s; want 200", reply.StatusCode, body)
	}
	return string(body)
}

// TestTheAWSStandsRefusalsAreReadBack: the AWS stand's refusals are served beside its records, so
// a check reads why a call was refused - a signature, a key id, a session token - and not only
// that it was. Before any call the route answers an empty array, and after a call that carries no
// signature it answers that one refusal, in the stand's own words. The control is the same route
// after a call to another stand: no refusal is added, so the route reads the AWS stand's alone.
func TestTheAWSStandsRefusalsAreReadBack(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir())
	refusals := func() []string {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, out.RecordsURL+"/refusals/"+standAWS, nil)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("read the refusals: %v", err)
		}
		defer answer.Body.Close()
		var got []string
		if err := json.NewDecoder(answer.Body).Decode(&got); err != nil || got == nil {
			t.Fatalf("the refusals route answered %v (%v); want a JSON array", got, err)
		}
		return got
	}
	if got := refusals(); len(got) != 0 {
		t.Fatalf("before any call the refusals are %q; want none", got)
	}
	roots := x509.NewCertPool()
	pem, err := os.ReadFile(out.CACertFile)
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		t.Fatalf("read the authority's certificate %s: %v", out.CACertFile, err)
	}
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, out.Stands[standAWS].URL+"/",
		strings.NewReader("Action=GetCallerIdentity&Version=2011-06-15"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("call the AWS stand: %v", err)
	}
	body, _ := io.ReadAll(answer.Body)
	answer.Body.Close()
	if answer.StatusCode != http.StatusForbidden {
		t.Fatalf("an unsigned call answered %d %q; want 403", answer.StatusCode, body)
	}
	got := refusals()
	if len(got) != 1 || !strings.Contains(string(body), got[0]) {
		t.Fatalf("after one unsigned call the refusals are %q; want the one the call was answered with, %q", got, body)
	}
	if reply := askTheModel(t, out.Stands[standModel].URL); reply == "" {
		t.Fatal("the model stand answered nothing")
	}
	if after := refusals(); len(after) != 1 {
		t.Fatalf("after a call to another stand the AWS refusals are %q; want the one refusal still", after)
	}
}
