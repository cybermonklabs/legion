// packages/envoy/cmd/dev-proxy-stands/main_test.go
//
// The command as a check script uses it: the real compiled binary, started, read for its JSON,
// called at one stand-in, read back at that stand-in's recording route, and stopped with the
// signal the script sends it. What each stand-in answers is the stand-in package's own rows;
// what this row is about is that a script can find the stands, trust them and read them back.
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
	"path/filepath"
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

// TestTheStandsServeTheirRecordsAndStopOnASignal is the whole of what a check script does with
// this command.
func TestTheStandsServeTheirRecordsAndStopOnASignal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// The report, read as a script reads it: one JSON object, written before the command
	// serves anything else.
	cmd, done, stderr, out := launchStands(t, "--dir", dir, "--host", "s=s.airlock.test")
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			testwait.Receive(t, "the stands command to exit on SIGTERM", done)
		}
	})
	if out.Dir != dir || out.CACertFile != filepath.Join(dir, "ca.crt") || out.CAKeyFile != filepath.Join(dir, "ca.key") {
		t.Fatalf("the report names dir %q and the authority %q, %q; want them in the directory it was given", out.Dir, out.CACertFile, out.CAKeyFile)
	}
	if _, err := tls.LoadX509KeyPair(out.CACertFile, out.CAKeyFile); err != nil {
		t.Fatalf("the authority's files are no key pair: %v", err)
	}
	if out.AWSKeyID == "" || out.AWSSecretKey == "" {
		t.Error("the report names no AWS key pair; a script has nothing to sign its calls with")
	}
	for _, name := range stands {
		stand, served := out.Stands[name]
		if !served || stand.Address == "" || stand.URL == "" || stand.Records == "" {
			t.Fatalf("the report's %s stand is %+v; want an address, a URL and a recording route", name, stand)
		}
		if plainStands[name] {
			continue
		}
		if stand.CertFile != filepath.Join(dir, name+".crt") {
			t.Errorf("the %s stand's certificate is %q; want one written in the directory", name, stand.CertFile)
		}
	}

	// One call to S, verified against the authority's file alone and under the name --host
	// gave it, which is how a command behind the airlock reaches a stand-in.
	roots := x509.NewCertPool()
	pem, err := os.ReadFile(out.CACertFile)
	if err != nil {
		t.Fatal(err)
	}
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatalf("%s holds no PEM certificate", out.CACertFile)
	}
	// The call's one bound is the test binary's deadline (testwait.Context): a stand the machine's
	// load slows is waited for, and one that never answers fails the row when the test gives up.
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "s.airlock.test", MinVersion: tls.VersionTLS12},
	}}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, out.Stands[standS].URL+"/v1/things?page=2", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Check", "k4")
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("call the S stand: %v", err)
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the S stand answered %d; want 200", answer.StatusCode)
	}

	// Every stand's recording route answers, and S's holds the call just made.
	for _, name := range stands {
		records := recordsOf(t, out.Stands[name].Records)
		if name == standS {
			if len(records) != 1 {
				t.Fatalf("the S stand's records hold %d requests; want the one call", len(records))
			}
			got := records[0]
			if got.Method != http.MethodGet || got.Path != "/v1/things" || got.Query != "page=2" || got.Header.Get("X-Check") != "k4" {
				t.Errorf("the S stand recorded %+v; want the call as it was sent", got)
			}
			continue
		}
		if len(records) != 0 {
			t.Errorf("the %s stand's records hold %d requests; want none", name, len(records))
		}
	}

	// And the signal a script sends it: a clean stop. The wait for the exit has no span of its
	// own, so a machine that is slow to schedule the command's shutdown does not fail this row;
	// the row fails when the command never stops, at the test binary's deadline less testwait's
	// margin, and the kill and reap are this test's cleanup rather than part of its verdict.
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal the command: %v", err)
	}
	stopped = true
	if err := testwait.Receive(t, "the command to exit after its SIGTERM", done); err != nil {
		t.Fatalf("the command exited %v on SIGTERM; want a clean stop\n%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "stands listening records="+out.RecordsURL) {
		t.Errorf("the command logged %q; want the line naming its recording URL", stderr.String())
	}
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
// the row ends. The row above starts and stops the command itself, since the start and the stop
// are what it is about; this is for a row about what the stands answer once they are up.
func startStands(t *testing.T, args ...string) report {
	t.Helper()
	cmd, done, _, out := launchStands(t, args...)
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		testwait.Receive(t, "the stands command to exit on SIGTERM", done)
	})
	return out
}

// launchStands starts the command with args and answers it, the channel its exit comes on, its
// stderr and the report it printed, read through the shared wait. A cleanup kills it and waits
// for it to be reaped; a caller that stops it with a signal registers that stop after this call,
// so the stop runs before the kill.
func launchStands(t *testing.T, args ...string) (*exec.Cmd, <-chan error, *strings.Builder, report) {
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
	return cmd, done, stderr, out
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
