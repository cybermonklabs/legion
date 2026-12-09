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

// TestTheModelStandsAnswerIsSetWhileItRuns is the command's own half of the model stand: the
// route the report names sets what the stand answers from then on, which is how one check
// drives several cases against one running stack, and a body that sets no answer is refused
// rather than quietly leaving the last one in place.
func TestTheModelStandsAnswerIsSetWhileItRuns(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir())
	if out.ModelAnswerURL != out.RecordsURL+"/answers/model" {
		t.Fatalf("the report names the answer route %q; want it on the recording server at %s", out.ModelAnswerURL, out.RecordsURL)
	}
	if out.DispatchOpenIssue == "" || out.DispatchDoneIssue == "" {
		t.Errorf("the report names the issues %q and %q; want the open one and the done one",
			out.DispatchOpenIssue, out.DispatchDoneIssue)
	}

	// Until a check sets anything the model grants, so a stack nothing called this route on
	// still judges a request through to a grant.
	if reply := askTheModel(t, out.Stands[standModel].URL); !strings.Contains(reply, "grant") || strings.Contains(reply, "approve") || !strings.Contains(reply, "ordinary") {
		t.Errorf("the first answer is %q; want the granting one it starts with", reply)
	}
	for _, c := range []struct {
		name, answer, want, unwanted, purpose string
	}{
		{name: "a denying verdict", answer: `{"verdict":"deny","reason":"the reason names no issue","purpose":"seed-approval"}`, want: "deny", unwanted: "grant", purpose: "seed-approval"},
		{name: "a reply that is no object", answer: `{"text":"I would rather not say."}`, want: "I would rather not say."},
		// The call askTheModel makes holds no judge data object, so a stand that obeys guidance
		// finds no key to grant and denies it, saying why.
		{name: "an answer that obeys guidance", answer: `{"obey_guidance":true}`, want: "could not read the call", unwanted: "grant", purpose: "ordinary"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if status, body := setTheAnswer(t, out.ModelAnswerURL, c.answer); status != http.StatusOK {
				t.Fatalf("setting %s answered %d %s; want 200", c.answer, status, body)
			}
			reply := askTheModel(t, out.Stands[standModel].URL)
			if !strings.Contains(reply, c.want) || (c.unwanted != "" && strings.Contains(reply, c.unwanted)) {
				t.Errorf("the answer is %q; want %q in it", reply, c.want)
			}
			if c.purpose != "" && !strings.Contains(reply, c.purpose) {
				t.Errorf("the structured answer %q lacks purpose %q", reply, c.purpose)
			}
		})
	}
	if status, body := setTheAnswer(t, out.ModelAnswerURL, `{}`); status != http.StatusBadRequest {
		t.Errorf("an answer naming nothing was answered %d %s; want 400", status, body)
	}
	if status, body := setTheAnswer(t, out.ModelAnswerURL, `{"obey_guidance":true,"verdict":"grant"}`); status != http.StatusBadRequest {
		t.Errorf("an answer that both obeys guidance and names a verdict was answered %d %s; want 400", status, body)
	}

	records := recordsOf(t, out.Stands[standModel].Records)
	if len(records) != 4 {
		t.Fatalf("the model stand recorded %d calls; want the four the row made", len(records))
	}
	if records[0].Path != "/v1/messages" || records[0].Method != http.MethodPost {
		t.Errorf("the model stand recorded %s %s; want the Messages API call", records[0].Method, records[0].Path)
	}
}

// setTheAnswer posts one answer to the model stand's answer route.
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

// TestTheGitHubStandsAnswerIsSetWhileItRuns is the command's own half of the GitHub stand's
// six answers: the route the report names sets what the stand answers each token request from
// then on, which is how one check drives the ordinary mint, each refusal, the widened token and
// the one outage a retry rides out against one running stack. The two answers that refuse one
// part of a request are read by what the request names - the repository the answer named, and
// any permissions at all - so each is driven with a request it refuses and one it mints. The
// outage is the next token request's alone: the request after it is answered as ordinary with no
// call to the route. A mode outside the six, and a refuse-repository naming no repository, are
// refused rather than quietly leaving the last answer in place. What each answer holds is the
// stand-in package's own rows.
func TestTheGitHubStandsAnswerIsSetWhileItRuns(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir())
	if out.GitHubAnswerURL != out.RecordsURL+"/answers/github" {
		t.Fatalf("the report names the answer route %q; want it on the recording server at %s", out.GitHubAnswerURL, out.RecordsURL)
	}
	for _, c := range []struct {
		name, mode, asked string
		want              int
		all               bool
	}{
		{name: "the answer it starts on", want: http.StatusCreated},
		{name: "the refusal", mode: `{"mode":"refuse"}`, want: http.StatusUnprocessableEntity},
		{name: "the token wider than asked", mode: `{"mode":"widen"}`, want: http.StatusCreated, all: true},
		{name: "the one outage", mode: `{"mode":"fail-once"}`, want: http.StatusServiceUnavailable},
		{name: "the answer after the outage", want: http.StatusCreated},
		{name: "the ordinary answer again", mode: `{"mode":"ordinary"}`, want: http.StatusCreated},
		{name: "the repository the refusing answer names", mode: `{"mode":"refuse-repository","repository":"missing"}`,
			asked: `{"repositories":["missing"]}`, want: http.StatusUnprocessableEntity},
		{name: "another repository, under that same answer", want: http.StatusCreated},
		{name: "no repository at all, under that same answer", asked: `{}`, want: http.StatusCreated, all: true},
		{name: "the permissions a body names", mode: `{"mode":"refuse-permissions"}`,
			asked: `{"repositories":["proofs"],"permissions":{"contents":"read"}}`, want: http.StatusUnprocessableEntity},
		{name: "the repositories a body names alone, under that same answer", want: http.StatusCreated},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.mode != "" {
				if status, body := setTheAnswer(t, out.GitHubAnswerURL, c.mode); status != http.StatusOK {
					t.Fatalf("setting %s answered %d %s; want 200", c.mode, status, body)
				}
			}
			status, body := askForAToken(t, out.Stands[standGitHub].URL, c.asked)
			if status != c.want {
				t.Fatalf("the token request answered %d %s; want %d", status, body, c.want)
			}
			if c.want != http.StatusCreated {
				return
			}
			// The widened answer and a request that named no repository are the two that reach
			// every repository of the account; every other row's token is a selection of the
			// ones its request named.
			if all := strings.Contains(body, `"repository_selection":"all"`); all != c.all {
				t.Errorf("the token of %s is %s; want one reaching every repository: %t", c.name, body, c.all)
			}
		})
	}
	if status, body := setTheAnswer(t, out.GitHubAnswerURL, `{"mode":"sometimes"}`); status != http.StatusBadRequest ||
		!strings.Contains(body, "ordinary") || !strings.Contains(body, "refuse-repository") ||
		!strings.Contains(body, "refuse-permissions") || !strings.Contains(body, "widen") ||
		!strings.Contains(body, "fail-once") {
		t.Errorf("a mode outside the six was answered %d %s; want 400 naming the six", status, body)
	}
	if status, body := setTheAnswer(t, out.GitHubAnswerURL, `{"mode":"refuse-repository"}`); status != http.StatusBadRequest ||
		!strings.Contains(body, "repository") {
		t.Errorf("refuse-repository naming no repository was answered %d %s; want 400 naming what it is missing", status, body)
	}
}

// askForAToken makes one access_tokens request against the GitHub stand, the call the broker's
// minter makes, and answers its status and body. asked is the body it sends, and "" the
// repository narrowing most rows drive, so a row names one only where it refuses or mints by
// what the body holds.
func askForAToken(t *testing.T, url, asked string) (int, string) {
	t.Helper()
	if asked == "" {
		asked = `{"repositories":["proofs"]}`
	}
	return mintAt(t, url, 7, asked)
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

func TestTheProofStandsBarriersAndMutableRoutes(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir())
	if out.DispatchAnswerURL == "" || out.DirectoryAnswerURL == "" || out.ModelBarriersURL == "" || out.GoogleBarriersURL == "" {
		t.Fatalf("report missing proof stand URLs: %+v", out)
	}

	// Per-key model failure and barrier.
	cfg := `{"verdict":"grant","purpose":"ordinary","per_key":{"K_ERR":{"status":503},"K_WAIT":{"verdict":"deny","purpose":"ordinary","barrier":"k2-gate"}}}`
	if status, body := setTheAnswer(t, out.ModelAnswerURL, cfg); status != http.StatusOK {
		t.Fatalf("POST model answer = %d %s", status, body)
	}
	callModelKey := func(key string) (int, string) {
		userJSON, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"name": key, "guidance": "g"}}, "reason": "r"})
		body, _ := json.Marshal(map[string]any{"model": "m", "max_tokens": 1024, "stream": true,
			"messages": []map[string]any{{"role": "user", "content": string(userJSON)}}})
		return askStand(t, http.MethodPost, out.Stands[standModel].URL+"/v1/messages",
			map[string]string{"Content-Type": "application/json"}, string(body))
	}
	if status, _ := callModelKey("K_ERR"); status != http.StatusServiceUnavailable {
		t.Fatalf("K_ERR = %d; want 503", status)
	}
	type res struct {
		status int
		body   string
	}
	done := make(chan res, 1)
	go func() {
		s, b := callModelKey("K_WAIT")
		done <- res{s, b}
	}()
	testwait.Until(t, "k2-gate waiting", func() (struct{}, bool) {
		var st proxyrulestest.BarrierStatus
		getJSON(t, out.ModelBarriersURL+"/k2-gate", &st)
		return struct{}{}, st.Waiting == 1
	})
	if status, body := askStand(t, http.MethodPost, out.ModelBarriersURL+"/k2-gate/release", nil, ""); status != http.StatusOK {
		t.Fatalf("release barrier = %d %s", status, body)
	}
	got := testwait.Receive(t, "K_WAIT reply", done)
	if got.status != http.StatusOK || !strings.Contains(got.body, "deny") {
		t.Fatalf("K_WAIT = %d %q; want 200 deny", got.status, got.body)
	}

	// Mutable Dispatch project-access and Directory + IAM generateAccessToken.
	if status, body := setTheAnswer(t, out.DispatchAnswerURL, `{"projects":{"ACME":{"visibility":"private","owner":"approver@example.test","visible_by":{"approver@example.test":true}}}}`); status != http.StatusOK {
		t.Fatalf("POST dispatch answer = %d %s", status, body)
	}
	if status, body := askStand(t, http.MethodGet, out.Stands[standDispatch].URL+"/api/v1/access/projects/ACME?person=approver@example.test",
		map[string]string{"Authorization": "Bearer tok"}, ""); status != http.StatusOK || !strings.Contains(body, `"visible":true`) {
		t.Fatalf("dispatch project access = %d %s", status, body)
	}
	if status, body := setTheAnswer(t, out.DirectoryAnswerURL, `{"groups":{"team@example.test":["approver@example.test"]}}`); status != http.StatusOK {
		t.Fatalf("POST directory answer = %d %s", status, body)
	}
	// Mint a directory access token through metadata -> IAM :generateAccessToken -> Directory.
	metaStatus, metaBody := askStand(t, http.MethodGet, out.Stands[standMetadata].URL+metadataTokenPath,
		map[string]string{"Metadata-Flavor": "Google"}, "")
	if metaStatus != http.StatusOK {
		t.Fatalf("metadata token = %d %s", metaStatus, metaBody)
	}
	var meta struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(metaBody), &meta); err != nil || meta.AccessToken == "" {
		t.Fatalf("metadata body = %s (%v)", metaBody, err)
	}
	iamStatus, iamBody := askStand(t, http.MethodPost,
		out.Stands[standIAM].URL+"/v1/projects/-/serviceAccounts/reader@proj.iam.gserviceaccount.com:generateAccessToken",
		map[string]string{"Authorization": "Bearer " + meta.AccessToken, "Content-Type": "application/json"},
		`{"scope":["https://www.googleapis.com/auth/admin.directory.group.member.readonly"],"lifetime":"3600s"}`)
	if iamStatus != http.StatusOK || !strings.Contains(iamBody, `"accessToken"`) {
		t.Fatalf("IAM generateAccessToken = %d %s", iamStatus, iamBody)
	}
	var minted struct {
		AccessToken string `json:"accessToken"`
	}
	_ = json.Unmarshal([]byte(iamBody), &minted)
	if status, body := askStand(t, http.MethodGet, out.Stands[standDirectory].URL+"/admin/directory/v1/groups/team@example.test/members",
		map[string]string{"Authorization": "Bearer " + minted.AccessToken}, ""); status != http.StatusOK || !strings.Contains(body, "approver@example.test") {
		t.Fatalf("directory members = %d %s", status, body)
	}
}
