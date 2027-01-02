package launcher

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const leftReport = `{"v":1,"kind":"report","key":"r1","method":"PUT","path":"/","body":"{}","issue":"LEG-7","attempt":"a1","launch":1,"binding_id":"b","session":"s","saved_at":"2026-12-29T07:00:00Z"}`

// noPaneLogin is the login of a pane whose token file cannot be read. No report is of an earlier login there.
func noPaneLogin() (*dispatch.HTTPClient, error) {
	return nil, errors.New("DISPATCH_TOKEN_FILE names a file that could not be read")
}

func leaveReport(t *testing.T, states, role string) (journalDir string) {
	t.Helper()
	return leaveReportIn(t, states, role, "r1")
}

func leaveReportIn(t *testing.T, states, role, file string) (journalDir string) {
	t.Helper()
	journalDir = filepath.Join(states, role, agentJournalDir)
	saved := filepath.Join(states, role, agentSavedDir)
	if err := errors.Join(os.MkdirAll(journalDir, 0o700), os.MkdirAll(saved, 0o700),
		os.WriteFile(filepath.Join(saved, file+launcherwire.SavedRequestSuffix), []byte(leftReport), 0o600)); err != nil {
		t.Fatal(err)
	}
	kept, err := journal.Open(journalDir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(kept.NewRun(shimwire.GenerationDir(3)), kept.SetConversation(journal.Conversation{ID: "ses-1", Directory: states}), kept.Close()); err != nil {
		t.Fatal(err)
	}
	return journalDir
}

const (
	reportOnBoard       = "PUT /api/v2/issues/LEG-7/runs/a1/reports r1 {}"
	receiptOfLeft       = `{"id":"receipt-1","status":"accepted"}`
	enrolmentTokenOfPod = "the token of the pod, for the audience of enrolment"
	exchangeTokenOfPod  = "the token of the pod, for the audience of the exchange"
	refusedAudience     = `{"error":"invalid_request","error_description":"The subject token was refused: the subject token was not minted for the audience of the exchange."}`
)

// reportBoard is Dispatch and the login service of a pod.
type reportBoard struct {
	*httptest.Server
	mu       sync.Mutex
	login    func(http.ResponseWriter)
	answer   func(http.ResponseWriter, *http.Request)
	subject  string
	got      []string
	sessions []string
	subjects []string
}

func newReportBoard(t *testing.T) *reportBoard {
	t.Helper()
	b := &reportBoard{login: givesLogin, answer: answers(http.StatusOK, receiptOfLeft), subject: exchangeTokenOfPod}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		login, answer, subject := b.login, b.answer, b.subject
		b.mu.Unlock()
		if r.URL.Path == cipherclient.TokenPath {
			b.mu.Lock()
			b.sessions = append(b.sessions, r.FormValue("session"))
			b.subjects = append(b.subjects, r.FormValue("subject_token"))
			b.mu.Unlock()
			if r.FormValue("subject_token") != subject {
				refusesLogin(http.StatusBadRequest, refusedAudience)(w)
				return
			}
			login(w)
			return
		}
		body, err := io.ReadAll(r.Body)
		if login := r.Header.Get("Authorization"); err != nil || login != "Bearer pane" && !strings.HasPrefix(login, "DPoP ") {
			t.Errorf("a report came with the login %q: %v", r.Header.Get("Authorization"), err)
		}
		b.mu.Lock()
		b.got = append(b.got, strings.Join([]string{r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"), string(body)}, " "))
		b.mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *reportBoard) answersWith(answer func(http.ResponseWriter, *http.Request)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answer = answer
}

func (b *reportBoard) reports() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.got)
}

func givesLogin(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"access_token":"t","token_type":"DPoP","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","expires_in":900}`)
}

func refusesLogin(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func answers(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Idempotency-Key", r.Header.Get("Idempotency-Key"))
		unnamed(status, body)(w, r)
	}
}

func unnamed(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// losesAnswers breaks the connection after Dispatch has the report.
func losesAnswers(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

// podWithLogin is a pod whose last run made its login a minute before it saved leftReport.
func (b *reportBoard) podWithLogin(t *testing.T) Config {
	t.Helper()
	cfg := Config{StateHome: t.TempDir(), roleFixedRoot: t.TempDir()}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for file, content := range map[string][]byte{
		filepath.Join(roleKeyDirOf(cfg, "tester"), cipherclient.RoleKeyFile): pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
		filepath.Join(roleKeyDirOf(cfg, "tester"), dispatchLoginFile): fmt.Appendf(nil,
			`{"dispatch_url":%q,"agent_secrets_url":%q,"made":"2026-12-29T06:59:00Z"}`, b.URL, b.URL),
		podTokenFileOf(cfg):       []byte(enrolmentTokenOfPod),
		podExchangeTokenFile(cfg): []byte(exchangeTokenOfPod),
	} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, content, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func podExchangeTokenFile(cfg Config) string {
	return filepath.Join(cfg.fixedRoot(), "agent-secrets-exchange", "token")
}

func answerOnDisk(cfg Config, role string) (launcherwire.SavedAnswer, error) {
	var answer launcherwire.SavedAnswer
	data, err := os.ReadFile(filepath.Join(cfg.StateHome, role, agentSavedDir, "r1"+launcherwire.SavedAnswerSuffix))
	if err == nil {
		err = json.Unmarshal(data, &answer)
	}
	return answer, err
}

func TestALauncherWithoutAnAgentSendsTheReportThatTheAgentLeft(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	leaveReport(t, cfg.StateHome, "tester")
	told := make(chan struct{})
	board.answersWith(func(w http.ResponseWriter, r *http.Request) {
		<-told
		answers(http.StatusOK, receiptOfLeft)(w, r)
	})
	g := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	if g.latest.Child != nil || g.latest.UnsentReports != 1 {
		t.Fatalf("the launcher told %+v, want no agent and one report that waits", g.latest)
	}
	close(told)
	if state, ok := g.next().(shimwire.LauncherState); !ok || state.UnsentReports != 0 {
		t.Fatalf("after the answer the launcher told %+v, want a state without a report that waits", state)
	}
	if got := board.reports(); !slices.Equal(got, []string{reportOnBoard}) {
		t.Errorf("Dispatch got %q, want the report as its file has it, once", got)
	}
	board.answersWith(unnamed(http.StatusServiceUnavailable, ""))
	if err := os.WriteFile(filepath.Join(cfg.StateHome, "tester", agentSavedDir, "r2"+launcherwire.SavedRequestSuffix), []byte(leftReport), 0o600); err != nil {
		t.Fatal(err)
	}
	if state, ok := g.next().(shimwire.LauncherState); !ok || state.UnsentReports != 1 {
		t.Fatalf("after another report was saved the launcher told %+v, want a state with one that waits", state)
	}
}

func TestTheStateSaysWhetherDispatchHasAnsweredAReport(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	leaveReport(t, cfg.StateHome, "tester")
	// A report that is already late would change the state by that alone.
	recent := strings.Replace(leftReport, "2026-12-29T07:00:00Z", time.Now().UTC().Format(time.RFC3339), 1)
	if err := os.WriteFile(filepath.Join(cfg.StateHome, "tester", agentSavedDir, "r1"+launcherwire.SavedRequestSuffix), []byte(recent), 0o600); err != nil {
		t.Fatal(err)
	}
	told := make(chan struct{})
	board.answersWith(func(w http.ResponseWriter, r *http.Request) {
		<-told
		answers(http.StatusServiceUnavailable, `{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"no event"}`)(w, r)
	})
	g := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	if g.latest.UnsentReports != 1 || g.latest.UnansweredReports != 1 {
		t.Fatalf("a launcher that started again told %+v, want one report that has no answer", g.latest)
	}
	close(told)
	if state, ok := g.next().(shimwire.LauncherState); !ok || state.UnsentReports != 1 || state.UnansweredReports != 0 {
		t.Fatalf("after an answer that can still change the launcher told %+v, want a report that waits and has an answer", state)
	}
}

func TestANewRunAfterNotYetKeepsTheOldReportWithoutAHold(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	leaveReport(t, cfg.StateHome, "tester")
	savedPath := filepath.Join(cfg.StateHome, "tester", agentSavedDir, "r1"+launcherwire.SavedRequestSuffix)
	login := newLoginRigOf(t, cfg, "tester", dispatchURLVariable+"="+board.URL)
	allow := make(chan struct{})
	release := sync.OnceFunc(func() { close(allow) })
	t.Cleanup(release)
	board.answersWith(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-allow:
			unnamed(http.StatusServiceUnavailable, `{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"No pull request identity yet."}`)(w, r)
		case <-r.Context().Done():
		}
	})
	a := newAgentLiveOf(t, cfg)
	a.state = filepath.Join(cfg.StateHome, "tester")
	release()
	for a.conn.latest.UnansweredReports != 0 || a.conn.latest.UnsentReports != 1 {
		a.conn.next()
	}
	t.Logf("the old launch received HTTP 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE and still holds one report")
	const nextGeneration = 4
	order := a.order("tester", nextGeneration)
	env := slices.DeleteFunc(slices.Clone(login.env), func(line string) bool {
		return strings.HasPrefix(line, "AGENT_SECRETS_URL=")
	})
	order.Env = append(order.Env, append(env, "AGENT_SECRETS_URL="+board.URL)...)
	if result := a.conn.start(order); !result.OK || result.RunningGeneration != nextGeneration {
		t.Fatalf("start the next run after not yet: %+v, launcher log:\n%s", result, a.log.String())
	}
	conversation := a.conversation(t)
	if a.conn.latest.UnsentReports != 0 || a.conn.latest.UnansweredReports != 0 || a.conn.latest.UnsentReportsUnknown {
		t.Fatalf("generation %d conversation %s still holds the old report: %+v", nextGeneration, conversation, a.conn.latest)
	}
	data, err := os.ReadFile(savedPath)
	if err != nil || string(data) != leftReport {
		t.Fatalf("generation %d changed or removed the saved report: %v", nextGeneration, err)
	}
	raw, err := readBesideKey(login.keyDir, dispatchLoginFile)
	var fresh dispatchLogin
	if err != nil || json.Unmarshal(raw, &fresh) != nil || fresh.Dispatch != board.URL {
		t.Fatalf("generation %d has no readable new Dispatch login: %v", nextGeneration, err)
	}
	old, err := launcherwire.DecodeSavedRequest(data)
	if err != nil || !fresh.Made.After(old.(launcherwire.SavedReport).SavedAt) {
		t.Fatalf("generation %d login did not supersede the saved report: login made %s, request %+v, %v", nextGeneration, fresh.Made, old, err)
	}
	t.Logf("generation %d conversation %s ran with zero report holds and the original saved bytes", nextGeneration, conversation)
}

func TestAReportWhoseAnswerWasLostEndsWithItsReceiptAfterTheLauncherStartedAgain(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	leaveReport(t, cfg.StateHome, "tester")
	board.answersWith(losesAnswers)
	first := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	testwait.Eventually(t, "Dispatch has the report", func() bool { return len(board.reports()) > 0 })
	first.cancel()
	testwait.Receive(t, "the end of the first launcher", first.result)
	if _, err := answerOnDisk(cfg, "tester"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the answer was lost, and the launcher has one: %v", err)
	}

	board.answersWith(answers(http.StatusOK, receiptOfLeft))
	newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	testwait.Eventually(t, "the file has the receipt, and the daemon ordered no start", func() bool {
		answer, err := answerOnDisk(cfg, "tester")
		return err == nil && answer.Status == http.StatusOK && answer.Body == receiptOfLeft
	})
	for _, got := range board.reports() {
		if got != reportOnBoard {
			t.Errorf("Dispatch got %q, want the same key and the same bytes each time: %q", got, reportOnBoard)
		}
	}
}

func TestWhatAnAnswerMeansForTheReportAndForTheNextStart(t *testing.T) {
	t.Parallel()
	const refusedByDispatch = `{"code":%q,"error":"no"}`
	for name, tc := range map[string]struct {
		login             func(http.ResponseWriter)
		answer            func(http.ResponseWriter, *http.Request)
		final, holds, out bool
		authorityRefused  bool
		says              string // In the reason that the architect hears.
	}{
		"a receipt":      {answer: answers(http.StatusOK, receiptOfLeft), final: true},
		"a late receipt": {answer: answers(http.StatusOK, `{"id":"receipt-1","status":"historical"}`), final: true},
		"a refusal":      {answer: answers(http.StatusConflict, fmt.Sprintf(refusedByDispatch, "RUN_REPORT_CONFLICT")), final: true},
		"no right to the launch": {answer: unnamed(http.StatusForbidden, fmt.Sprintf(refusedByDispatch, "RUN_REPORT_FORBIDDEN")),
			authorityRefused: true, says: "403 RUN_REPORT_FORBIDDEN"},
		"a coded refusal that echoes the key": {answer: answers(http.StatusForbidden, fmt.Sprintf(refusedByDispatch, "RUN_REPORT_FORBIDDEN")),
			authorityRefused: true, says: "403 RUN_REPORT_FORBIDDEN"},
		"no identity of the pull request": {answer: answers(http.StatusServiceUnavailable, `{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"Dispatch cannot confirm the identity of o/r#999999 yet: no event."}`),
			says: "503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE: Dispatch cannot confirm the identity of o/r#999999 yet"},
		"a receipt that names no key":                {answer: unnamed(http.StatusOK, receiptOfLeft), holds: true},
		"the first send is still in flight":          {answer: answers(http.StatusConflict, fmt.Sprintf(refusedByDispatch, "KEY_IN_FLIGHT")), holds: true},
		"no login at Dispatch":                       {answer: answers(http.StatusUnauthorized, fmt.Sprintf(refusedByDispatch, "UNAUTHORIZED")), holds: true},
		"the request timed out":                      {answer: unnamed(http.StatusRequestTimeout, ""), holds: true},
		"Dispatch limited requests":                  {answer: unnamed(http.StatusTooManyRequests, ""), holds: true},
		"a page of a proxy":                          {answer: unnamed(http.StatusForbidden, "<html>"), holds: true},
		"a forbidden answer without a code":          {answer: unnamed(http.StatusForbidden, `{"error":"forbidden"}`), holds: true},
		"a forbidden answer with only an echoed key": {answer: answers(http.StatusForbidden, `{"error":"forbidden"}`), holds: true},
		"Dispatch cannot find the report":            {answer: unnamed(http.StatusNotFound, fmt.Sprintf(refusedByDispatch, "RUN_REPORT_NOT_FOUND"))},
		"a different coded refusal":                  {answer: unnamed(http.StatusForbidden, fmt.Sprintf(refusedByDispatch, "OTHER_CODE"))},
		"Dispatch does not answer":                   {answer: losesAnswers, holds: true},
		"the login service is down":                  {login: refusesLogin(http.StatusServiceUnavailable, "{}"), holds: true},
		"the login was released":                     {login: refusesLogin(http.StatusBadRequest, `{"error":"invalid_grant","error_description":"The grant is invalid."}`)},
		"the login ran out": {login: refusesLogin(http.StatusBadRequest,
			`{"error":"invalid_grant","error_description":"pod_session_not_registered: no registration."}`), out: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			board := newReportBoard(t)
			if tc.login != nil {
				board.login = tc.login
			}
			if tc.answer != nil {
				board.answer = tc.answer
			}
			m := managerWithReport(t, board.podWithLogin(t))
			ctx, done := context.WithTimeout(t.Context(), 3*time.Second)
			defer done()
			why := m.waitForReports(ctx, startMark{})
			m.takeReports(nil)
			if held := why != ""; held != tc.holds {
				t.Errorf("the next start waits: %t (%q), want %t", held, why, tc.holds)
			}
			if _, err := answerOnDisk(m.cfg, m.role); (err == nil) != tc.final {
				t.Errorf("the file of the answer: %v, want one: %t", err, tc.final)
			}
			waiting := 1
			if tc.final || tc.out {
				waiting = 0
			}
			unanswered := 0
			if tc.holds {
				unanswered = 1
			}
			count, late, refused := m.countReports()
			if count.unsent != waiting || count.unanswered != unanswered || count.unknown != "" || len(late) != waiting || waiting > 0 && (late[0].Why == "" || !strings.Contains(late[0].Why, tc.says)) {
				t.Errorf("the launcher counts %+v reports that wait and names %+v as late, want %d with the reason %q, and %d without an answer", count, late, waiting, tc.says, unanswered)
			}
			var expected []shimwire.LauncherReportAuthorityRefusal
			if tc.authorityRefused {
				expected = []shimwire.LauncherReportAuthorityRefusal{{Key: "r1", Issue: "LEG-7", Attempt: "a1", Launch: 1, BindingID: "b"}}
			}
			if !slices.Equal(refused, expected) {
				t.Errorf("the launcher names authority refusals %+v, want %+v", refused, expected)
			}
		})
	}
}

func TestTheLaunchersLogNamesTheBrokersRefusalOfTheLogin(t *testing.T) {
	t.Parallel()
	const (
		issuer    = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"
		session   = "0b9d3f5e-7a41-4c2e-9f8b-1d6a2c3e4f50"
		malformed = "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. "
		grant     = "The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client. "
		audience  = malformed + "The subject token was refused: the subject token was not minted for legion-broker-exchange, which is the audience this broker accepts from "
	)
	for name, tc := range map[string]struct {
		code, description string
		shown, hidden     []string
	}{
		"a token minted for another audience": {code: "invalid_request", description: audience + issuer + "."},
		"a session that the pod may not write under": {code: "invalid_grant",
			description: "pod_session_not_registered: No registration says this pod may write under the session name '" + session + "'. A pod writes under a session name its deployment registered for it."},
		"a released registration": {code: "invalid_grant",
			description: grant + "Refused: this pod's registration for session '" + session + "' was released; a pod trades only under a registration its registrar has not released."},
		"an issuer that holds a password": {code: "invalid_request", description: audience + strings.Replace(issuer, "https://", "https://demouser7q:demopass9z@", 1) + ".",
			shown: []string{`\"invalid_request\"`}, hidden: []string{"demopass9z", "The subject token was refused"}},
		"a token beside the refusal": {code: "invalid_grant", description: grant + "Bearer " + strings.Repeat("a1", 20),
			shown: []string{`\"invalid_grant\"`}, hidden: []string{strings.Repeat("a1", 20), "Bearer", "The provided authorization grant"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			board := newReportBoard(t)
			refusal, err := json.Marshal(map[string]string{"error": tc.code, "error_description": tc.description})
			if err != nil {
				t.Fatal(err)
			}
			board.login = refusesLogin(http.StatusBadRequest, string(refusal))
			m := managerWithReport(t, board.podWithLogin(t))
			var log lockedBuffer
			m.stderr = redact.Writer(&log)
			ctx, done := context.WithTimeout(t.Context(), 3*time.Second)
			defer done()
			m.waitForReports(ctx, startMark{})
			var line string
			testwait.Eventually(t, "the launcher's line about the report", func() bool {
				for each := range strings.SplitSeq(log.String(), "\n") {
					if strings.Contains(each, "a saved request has no final answer yet") {
						line = each
						return true
					}
				}
				return false
			})
			shown := tc.shown
			if shown == nil {
				shown = []string{"HTTP 400 " + tc.code + ": " + tc.description}
			}
			for _, want := range shown {
				if !strings.Contains(line, want) {
					t.Errorf("the launcher logged %q, want it to hold %q", line, want)
				}
			}
			for _, unwanted := range tc.hidden {
				if strings.Contains(line, unwanted) {
					t.Errorf("the launcher logged %q, which holds %q", line, unwanted)
				}
			}
		})
	}
}

func TestALauncherThatReachesNoDaemonSendsTheReportThatTheAgentLeft(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := launcherFor(t, board.podWithLogin(t))
	leaveReport(t, cfg.StateHome, "tester")
	private := shortTempDir(t)
	cfg.Connect, cfg.Token, cfg.Sandbox = "unix://"+filepath.Join(private, "nobody"), ownToken("launcher-token"), "legion-legion-legion-208"
	cfg.Role, cfg.PodUID, cfg.PrivateDir, cfg.Stderr = "tester", "pod-1", private, &lockedBuffer{}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- Run(ctx, cfg) }()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the end of the launcher", ended)
	})
	testwait.Eventually(t, "the answer to the report, while no daemon answers the launcher", func() bool {
		answer, err := answerOnDisk(cfg, "tester")
		return err == nil && answer.Body == receiptOfLeft
	})
	if got := board.reports(); !slices.Equal(got, []string{reportOnBoard}) {
		t.Errorf("Dispatch got %q, want the report as its file has it, once", got)
	}
}

func TestTheLauncherOfAPaneSendsWithTheLoginOfItsPaneBeforeTheNextRun(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	board.login = func(http.ResponseWriter) { t.Error("the launcher of a pane asked for the login of a pod") }
	away := true
	m := managerWithReport(t, Config{StateHome: t.TempDir(), roleFixedRoot: t.TempDir(), PaneDispatch: func() (*dispatch.HTTPClient, error) {
		if away {
			return noPaneLogin()
		}
		return dispatch.New(board.URL, 1, dispatch.BearerTransport("pane", nil)), nil
	}})
	_, command, _, _, _ := agentOrder(t)
	command.Env = []string{"XDG_STATE_HOME=" + filepath.Join(m.cfg.StateHome, m.role)}
	m.cfg.StateHome = t.TempDir()
	if count, _, _ := m.countReports(); count.unsent != 0 {
		t.Fatalf("the launcher counts %+v before it knows where the agent keeps its files", count)
	}
	stopped := make(chan struct{})
	time.AfterFunc(time.Second, func() { close(stopped) })
	if result := m.start(t.Context(), command, startMark{stopped: stopped}); !strings.Contains(result.WaitsFor, "DISPATCH_TOKEN_FILE") || len(board.reports()) != 0 {
		t.Errorf("the start answered %+v and Dispatch got %q, want a wait that names the login", result, board.reports())
	}
	if count, _, _ := m.countReports(); count.unsent != 1 {
		t.Errorf("the launcher counts %+v, want the report that waits", count)
	}
	m.takeReports(nil)
	away = false
	command.ID = "start-7-again"
	m.start(t.Context(), command, startMark{})
	if got := board.reports(); !slices.Equal(got, []string{reportOnBoard}) {
		t.Errorf("Dispatch got %q, want the report of the last pane before the run", got)
	}
}

// v49LeftReport is the file of a report as a launcher of v49.2.0 saves it (tag legion-v49.2.0,
// packages/contracts/fixtures/launcher/lines.json, "the file of a report"). That launcher gave the file to the daemon,
// and a daemon that takes no report answers with an error, so the file stays on the disk.
const v49LeftReport = `{"v":1,"key":"9d2f6b1a-7c3e-4d58-a1b2-c3d4e5f60718","kind":"report","method":"PUT",` +
	`"path":"/api/v2/issues/LEGION-311/runs/3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d/reports",` +
	`"body":"{\"launch\": 2, \"summary\": \"Built <the> API & its tests\",\n  \"body\": \"\", \"saved_at\": \"2026-12-28T06:52:42.123Z\"}",` +
	`"issue":"LEGION-311","attempt":"3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d","launch":2,` +
	`"binding_id":"c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0","session":"f2a7a0a4-6c55-4f0e-8a3a-0f3b9f0e2d61",` +
	`"saved_at":"2026-12-28T06:52:42.123Z"}`

func TestTheNextLauncherOfAPaneSendsTheReportThatALauncherOfV49Kept(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	board.login = func(http.ResponseWriter) { t.Error("the launcher of a pane asked for the login of a pod") }
	m := managerWithReport(t, Config{StateHome: t.TempDir(), roleFixedRoot: t.TempDir(), PaneDispatch: func() (*dispatch.HTTPClient, error) {
		return dispatch.New(board.URL, 1, dispatch.BearerTransport("pane", nil)), nil
	}})
	const key = "9d2f6b1a-7c3e-4d58-a1b2-c3d4e5f60718"
	saved := filepath.Join(m.cfg.StateHome, m.role, agentSavedDir)
	if err := errors.Join(os.Remove(filepath.Join(saved, "r1"+launcherwire.SavedRequestSuffix)),
		os.WriteFile(filepath.Join(saved, key+launcherwire.SavedRequestSuffix), []byte(v49LeftReport), 0o600)); err != nil {
		t.Fatal(err)
	}
	var file struct{ Body string }
	if err := json.Unmarshal([]byte(v49LeftReport), &file); err != nil {
		t.Fatal(err)
	}
	_, command, _, _, _ := agentOrder(t)
	command.Env = []string{"XDG_STATE_HOME=" + filepath.Join(m.cfg.StateHome, m.role)}
	m.cfg.StateHome = t.TempDir()
	m.start(t.Context(), command, startMark{})
	want := strings.Join([]string{http.MethodPut, "/api/v2/issues/LEGION-311/runs/3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d/reports", key, file.Body}, " ")
	if got := board.reports(); !slices.Equal(got, []string{want}) {
		t.Errorf("Dispatch got %q, want the report that the launcher of v49.2.0 kept in the pane's files, once", got)
	}
}

func TestTheStateNamesAReportThatWaitsForThirtyMinutes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		failure    error
		unsent     int
		unanswered int
		warn       bool
	}{
		{name: "transport failure", failure: errors.New("Dispatch answered 502"), unsent: 1, unanswered: 1, warn: true},
		{name: "waiting for pull evidence", failure: fmt.Errorf("%w: Dispatch awaits pull evidence", agentrun.ErrNotYet), unsent: 1, warn: true},
		{name: "no attempt yet", unsent: 1, unanswered: 1},
		{name: "lost login", failure: agentrun.ErrNoLogin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := agentManager(t)
				m.role, m.cfg = "tester", Config{StateHome: t.TempDir(), roleFixedRoot: t.TempDir(), PaneDispatch: noPaneLogin}
				leaveReport(t, m.cfg.StateHome, m.role)
				file := filepath.Join(m.stateHome(), agentSavedDir, "r1"+launcherwire.SavedRequestSuffix)
				var request launcherwire.SavedReport
				if err := json.Unmarshal([]byte(leftReport), &request); err != nil {
					t.Fatal(err)
				}
				if tc.failure != nil {
					m.reportTries = map[string]error{"r1": tc.failure}
				}
				saveAt := func(age time.Duration) {
					t.Helper()
					request.SavedAt = time.Now().UTC().Add(-age)
					saved, err := json.Marshal(request)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(file, saved, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				check := func(age time.Duration, want []shimwire.LauncherLateReport) reportCount {
					t.Helper()
					count, late, _ := m.countReports()
					if count.unsent != tc.unsent || count.unanswered != tc.unanswered || count.unknown != "" || !slices.Equal(late, want) {
						t.Fatalf("at %v the launcher counts %+v and names %+v, want %d unsent, %d unanswered and %+v late",
							age, count, late, tc.unsent, tc.unanswered, want)
					}
					return count
				}
				for _, age := range []time.Duration{10 * time.Minute, 30*time.Minute - time.Second} {
					saveAt(age)
					check(age, nil)
				}
				saveAt(30 * time.Minute)
				if !tc.warn {
					check(30*time.Minute, nil)
					return
				}
				want := []shimwire.LauncherLateReport{{Key: "r1", Issue: "LEG-7", Attempt: "a1", Launch: 1, SavedAt: request.SavedAt, Why: tc.failure.Error()}}
				told := check(30*time.Minute, want)
				if told.late == "" {
					t.Error("becoming late does not make the launcher send another state")
				}
				m.reportTries["r1"] = fmt.Errorf("a later failure: %w", tc.failure)
				want[0].Why = m.reportTries["r1"].Error()
				if again := check(30*time.Minute, want); again != told {
					t.Errorf("changing only the last error changes the state count from %+v to %+v", told, again)
				}
			})
		})
	}
}

func TestAReportBesideAnEmptyJournalIsSent(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	m := managerWithReport(t, board.podWithLogin(t))
	journalDir := filepath.Join(m.stateHome(), agentJournalDir)
	if err := errors.Join(os.RemoveAll(journalDir), os.Mkdir(journalDir, 0o700)); err != nil {
		t.Fatal(err)
	}
	m.sendReports(t.Context())
	testwait.Eventually(t, "the report at Dispatch", func() bool { return slices.Equal(board.reports(), []string{reportOnBoard}) })
}

func TestAKeyThatCannotBeReadNowIsNotGone(t *testing.T) {
	t.Parallel()
	for cause, gone := range map[error]bool{syscall.EMFILE: false, syscall.ENFILE: false, syscall.ENOMEM: false, syscall.ENOENT: true} {
		if err := unreadKey(fmt.Errorf("read the key: %w", &os.PathError{Op: "open", Path: "key.pem", Err: cause})); errors.Is(err, agentrun.ErrNoLogin) != gone {
			t.Errorf("the key cannot be read (%v), and the login is gone: %t, want %t", cause, !gone, gone)
		}
	}
}

func TestANewPodSendsNoReportOfTheOldOne(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	if err := os.RemoveAll(roleKeyDirOf(cfg, "tester")); err != nil {
		t.Fatal(err)
	}
	m := managerWithReport(t, cfg)
	if why := m.waitForReports(t.Context(), startMark{}); why != "" {
		t.Errorf("the start waits for a report that nobody can send: %s", why)
	}
	m.sendReports(t.Context())
	testwait.Eventually(t, "the sender has nothing left to do", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.sender == nil
	})
	if got := board.reports(); len(got) != 0 {
		t.Errorf("Dispatch got %q from a pod that has no login of the run that saved it", got)
	}
	if count, late, _ := m.countReports(); count != (reportCount{}) || len(late) != 0 {
		t.Errorf("the launcher counts %+v and names %+v as late, want no report that waits", count, late)
	}
	request := filepath.Join(m.stateHome(), agentSavedDir, "r1"+launcherwire.SavedRequestSuffix)
	if kept, err := os.ReadFile(request); err != nil || string(kept) != leftReport {
		t.Errorf("the replacement's disk holds %q (%v), want the original saved report", kept, err)
	}
}

func TestANewPodRunLeavesAReportThatDispatchCannotTakeYet(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	board.answersWith(answers(http.StatusServiceUnavailable, `{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"}`))
	m := managerWithReport(t, board.podWithLogin(t))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	if why := m.waitForReports(ctx, startMark{}); why != "" {
		t.Fatalf("the successor waits: %s, want it to start after Dispatch answered", why)
	}
	m.takeReports(nil)
	if count, _, _ := m.countReports(); count.unsent != 1 || count.unanswered != 0 {
		t.Fatalf("the launcher counts %+v before a successor takes over, want one report that still holds the pod", count)
	}

	login, err := m.dispatchLogin()
	if err != nil {
		t.Fatal(err)
	}
	next := &AgentLogin{keyDir: roleKeyDirOf(m.cfg, m.role), login: login}
	if err := next.writeDispatchLogin(); err != nil {
		t.Fatal(err)
	}
	if count, late, _ := m.countReports(); count != (reportCount{}) || len(late) != 0 {
		t.Fatalf("the launcher counts %+v and names %+v as late after the next run took over, want no report that holds the pod", count, late)
	}
	before := board.reports()
	m.sendReports(ctx)
	testwait.Eventually(t, "the successor's sender has nothing to send", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.sender == nil
	})
	if got := board.reports(); len(before) == 0 || !slices.Equal(got, before) {
		t.Errorf("Dispatch got %q before the new login and %q after it, want no resend with the successor's login", before, got)
	}
	request := filepath.Join(m.stateHome(), agentSavedDir, "r1"+launcherwire.SavedRequestSuffix)
	if kept, err := os.ReadFile(request); err != nil || string(kept) != leftReport {
		t.Errorf("the successor's disk holds %q (%v), want the original saved report", kept, err)
	}
}

func TestAnUnreadableReportHoldsNeitherThePodNorTheNextStart(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	m := managerWithReport(t, board.podWithLogin(t))
	file := filepath.Join(m.stateHome(), agentSavedDir, "r1"+launcherwire.SavedRequestSuffix)
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if count, late, refused := m.countReports(); count != (reportCount{}) || len(late) != 0 || len(refused) != 0 {
		t.Errorf("the launcher counts %+v, names %+v as late and %+v as refused with an unreadable file, want no report that holds the pod", count, late, refused)
	}
	if why := m.undecidedReport(); why != "" {
		t.Errorf("the successor waits: %s, want it to start with an unreadable file", why)
	}
}

func TestTheReplacementPodReadsTheSavedReportWithoutResendingIt(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	leaveReport(t, cfg.StateHome, "tester")
	board.answersWith(unnamed(http.StatusForbidden, `{"code":"RUN_REPORT_FORBIDDEN","error":"The sender has no authority for this launch."}`))
	first := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	testwait.Eventually(t, "Dispatch received the original pod's report", func() bool { return len(board.reports()) > 0 })
	first.cancel()
	testwait.Receive(t, "the original pod's launcher to exit", first.result)
	oldSends := len(board.reports())
	replacement := newSessionRigWith(t, Config{PodUID: "pod-2", StateHome: cfg.StateHome},
		shimwire.LauncherHelloAck{AgentRuns: true})
	if replacement.hello.PodUID == first.hello.PodUID || replacement.hello.PodUID != "pod-2" {
		t.Fatalf("replacement reports pod UID %q after original UID %q", replacement.hello.PodUID, first.hello.PodUID)
	}
	if replacement.latest.UnsentReports != 0 || replacement.latest.UnsentReportsUnknown {
		t.Fatalf("replacement pod holds a report or its state is unknown: %+v", replacement.latest)
	}
	path := filepath.Join(cfg.StateHome, "tester", agentSavedDir, "r1"+launcherwire.SavedRequestSuffix)
	observed := filepath.Join(t.TempDir(), "report-read-on-replacement")
	result := replacement.start(shimwire.LauncherStart{
		ID: "read-retained-report", Generation: 4,
		Argv: []string{"/bin/sh", "-ec", `cp -- "$1" "$2"`, "read-report", path, observed},
	})
	if !result.OK {
		t.Fatalf("start a process in the replacement pod to read the saved report: %+v", result)
	}
	replacement.awaitExit(4)
	data, err := os.ReadFile(observed)
	if err != nil || string(data) != leftReport {
		t.Fatalf("replacement %s did not read the original report bytes: %v", replacement.hello.PodUID, err)
	}
	if got := len(board.reports()); got != oldSends {
		t.Fatalf("Dispatch received %d sends from the replacement pod", got-oldSends)
	}
	t.Logf("successor launcher %s read the original bytes retained from %s and sent no old report", replacement.hello.PodUID, first.hello.PodUID)
}

// leaveWait leaves a wait of the launch that the agent has, and returns the body of its request.
func leaveWait(t *testing.T, m *manager, key string) (body string) {
	t.Helper()
	launch := journal.Launch{Issue: "LEG-7", Task: "build", Attempt: "a1", Number: 1, BindingID: "b1"}
	body = fmt.Sprintf(`{"task_wait":{"waiting_on":"<b> & CI","wake_at":%q}}`, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339))
	wait, err := json.Marshal(launcherwire.SavedWait{Key: key, Method: http.MethodPut, Path: "/api/v2/issues/LEG-7/workflow/waits/" + key, Body: body,
		Issue: launch.Issue, Attempt: launch.Attempt, Launch: launch.Number, BindingID: launch.BindingID, Session: "ses-1", SavedAt: time.Now(), Number: 1})
	task, unwritten := json.Marshal(launcherwire.TaskStarted{Issue: launch.Issue, TaskKey: launch.Task, Attempt: launch.Attempt, Launch: launch.Number,
		BindingID: launch.BindingID, TeamRun: "t1", Session: "ses-1", At: time.Now()})
	if err := errors.Join(err, unwritten, os.WriteFile(filepath.Join(m.stateHome(), agentSavedDir, launcherwire.TaskFile), task, 0o600),
		os.WriteFile(filepath.Join(m.stateHome(), agentSavedDir, key+launcherwire.SavedRequestSuffix), wait, 0o600)); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestAWaitThatTheLastAgentLeftGoesToDispatchAndHoldsNoStart(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	m := managerWithReport(t, cfg)
	want := "PUT /api/v2/issues/LEG-7/workflow/waits/w1 w1 " + leaveWait(t, m, "w1")
	board.answersWith(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/waits/") {
			losesAnswers(w, r)
		}
		answers(http.StatusOK, receiptOfLeft)(w, r)
	})
	if why := m.waitForReports(t.Context(), startMark{}); why != "" {
		t.Errorf("Dispatch has the report, and the start waits: %s. Want no start to wait for a wait, which the next launch ends", why)
	}
	testwait.Eventually(t, "the wait at Dispatch, byte for byte as its file has it", func() bool { return slices.Contains(board.reports(), want) })
	board.mu.Lock()
	sessions := slices.Clone(board.sessions)
	board.mu.Unlock()
	if len(sessions) < 2 || sessions[0] != "s" || sessions[1] != "ses-1" {
		t.Errorf("the launcher logged in as the sessions %q, want first the one of the report and then the one of the wait", sessions)
	}
	if count, late, _ := m.countReports(); count != (reportCount{unanswered: 1}) || len(late) != 0 {
		t.Errorf("the launcher counts %+v and names %+v as late, want a wait that holds its launch open and no pod", count, late)
	}
	m.takeReports(nil)
	answerPath := filepath.Join(m.stateHome(), agentSavedDir, "w1"+launcherwire.SavedAnswerSuffix)
	if _, err := os.Stat(answerPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the wait whose first answer was lost has an answer on disk: %v", err)
	}
	before := len(board.reports())
	const receipt = `{"task_wait":{"id":"w1","current":true}}`
	board.answersWith(answers(http.StatusOK, receipt))
	newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	testwait.Eventually(t, "the restarted launcher to save the wait's receipt", func() bool {
		data, err := os.ReadFile(answerPath)
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		var answer launcherwire.SavedAnswer
		if err := json.Unmarshal(data, &answer); err != nil {
			t.Fatal(err)
		}
		return answer.Status == http.StatusOK && answer.Body == receipt
	})
	if retried := board.reports()[before:]; !slices.Equal(retried, []string{want}) {
		t.Fatalf("the restarted launcher sent %q, want the same wait with the same key and bytes once", retried)
	}
}

func TestALauncherThatStartedAgainHoldsTheLaunchOpenUntilDispatchHasTheWait(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	m := managerWithReport(t, cfg)
	leaveWait(t, m, "w1")
	if err := os.Remove(filepath.Join(m.stateHome(), agentSavedDir, "r1"+launcherwire.SavedRequestSuffix)); err != nil {
		t.Fatal(err)
	}
	told := make(chan struct{})
	board.answersWith(func(w http.ResponseWriter, r *http.Request) {
		<-told
		answers(http.StatusOK, `{"task_wait":{"id":"w1","current":true}}`)(w, r)
	})
	g := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	if g.latest.UnsentReports != 0 || g.latest.UnansweredReports != 1 {
		t.Fatalf("a launcher that started again told %+v, want one wait that has no answer and holds no pod", g.latest)
	}
	close(told)
	if state, ok := g.next().(shimwire.LauncherState); !ok || state.UnansweredReports != 0 {
		t.Fatalf("after the answer the launcher told %+v, want a state that holds no launch open", state)
	}
}

func TestTheLauncherTradesTheExchangeTokenOfThePodForAReportAndAWait(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	m := managerWithReport(t, board.podWithLogin(t))
	wait := "PUT /api/v2/issues/LEG-7/workflow/waits/w1 w1 " + leaveWait(t, m, "w1")
	board.answersWith(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/waits/") {
			answers(http.StatusOK, `{"task_wait":{"id":"w1","current":true}}`)(w, r)
			return
		}
		answers(http.StatusOK, receiptOfLeft)(w, r)
	})
	ctx, done := context.WithTimeout(t.Context(), 3*time.Second)
	defer done()
	if why := m.waitForReports(ctx, startMark{}); why != "" {
		t.Errorf("the start waits: %s. Want the report at Dispatch", why)
	}
	testwait.Eventually(t, "the report and the wait at Dispatch", func() bool {
		got := board.reports()
		return slices.Contains(got, reportOnBoard) && slices.Contains(got, wait)
	})
	board.mu.Lock()
	subjects := slices.Clone(board.subjects)
	board.mu.Unlock()
	if len(subjects) < 2 || slices.ContainsFunc(subjects, func(subject string) bool { return subject != exchangeTokenOfPod }) {
		t.Errorf("the launcher traded %q, want the exchange token of the pod for the report and for the wait", subjects)
	}
}

func TestAPodWithoutAnExchangeTokenTradesItsOwnToken(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	board.subject = enrolmentTokenOfPod
	cfg := board.podWithLogin(t)
	if err := os.RemoveAll(filepath.Dir(podExchangeTokenFile(cfg))); err != nil {
		t.Fatal(err)
	}
	m := managerWithReport(t, cfg)
	ctx, done := context.WithTimeout(t.Context(), 3*time.Second)
	defer done()
	if why := m.waitForReports(ctx, startMark{}); why != "" {
		t.Errorf("the start waits: %s. Want the report sent with the one token the pod has", why)
	}
	if got := board.reports(); !slices.Equal(got, []string{reportOnBoard}) {
		t.Errorf("Dispatch got %q, want the report once", got)
	}
}

func TestTheLauncherOfAPaneSendsAgainAWaitThatDispatchCannotTakeYet(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	m := managerWithReport(t, Config{StateHome: t.TempDir(), roleFixedRoot: t.TempDir(), PaneDispatch: func() (*dispatch.HTTPClient, error) {
		return dispatch.New(board.URL, 1, dispatch.BearerTransport("pane", nil)), nil
	}})
	sent := "PUT /api/v2/issues/LEG-7/workflow/waits/w1 w1 " + leaveWait(t, m, "w1")
	board.answersWith(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/waits/") {
			answers(http.StatusForbidden, `{"code":"WORKER_WAIT_NOT_YET","error":"a worker cannot declare a wait yet"}`)(w, r)
			return
		}
		answers(http.StatusOK, receiptOfLeft)(w, r)
	})
	m.sendReports(t.Context())
	testwait.Eventually(t, "the wait at Dispatch a second time", func() bool {
		got := slices.DeleteFunc(board.reports(), func(request string) bool { return request != sent })
		return len(got) >= 2
	})
	if _, err := os.Stat(filepath.Join(m.stateHome(), agentSavedDir, "w1"+launcherwire.SavedAnswerSuffix)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the wait has an answer on the disk (%v), want none: Dispatch cannot take it yet", err)
	}
}

func TestAStartWaitsTwentySecondsForAReportThatNobodyAnswers(t *testing.T) {
	t.Parallel()
	gone := newReportBoard(t)
	cfg := gone.podWithLogin(t)
	gone.Close()
	m := managerWithReport(t, cfg)
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		why := m.waitForReports(t.Context(), startMark{})
		m.takeReports(nil)
		if waited := time.Since(began); why == "" || waited < 20*time.Second || waited > 21*time.Second {
			t.Errorf("the start waited %v and says %q, want 20 s and what it waits for", waited, why)
		}
	})
}

func TestAStopEndsTheWaitOfAStartForAReport(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	leaveReport(t, cfg.StateHome, "tester")
	board.answersWith(losesAnswers)
	g := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	marker := filepath.Join(t.TempDir(), "marker")
	order := g.childStart(5, marker, nil)
	g.send(order)
	testwait.Eventually(t, "the launcher tries to send the report", func() bool { return len(board.reports()) > 0 })
	stopped := time.Now()
	g.send(shimwire.LauncherStop{ID: "stop-5", Generation: 5, GraceMs: 1000})
	for {
		result, ok := g.next().(shimwire.LauncherStartResult)
		if !ok {
			continue
		}
		if result.OK || !strings.Contains(result.WaitsFor, "r1") || result.Disposition != shimwire.StartNotStarted {
			t.Fatalf("the start was answered with %+v, want the report that it waits for and no process started", result)
		}
		if waited := time.Since(stopped); waited > startWaitsForReports/2 {
			t.Errorf("the start waited %s after the stop, want its answer at once", waited)
		}
		break
	}
}

func managerWithReport(t *testing.T, cfg Config) *manager {
	t.Helper()
	m := agentManager(t)
	m.role, m.cfg, m.agentRuns = "tester", cfg, true
	m.writer, m.agentCalls = shimwire.NewWriter(io.Discard), &agentCalls{waits: map[string]chan shimwire.Frame{}}
	leaveReport(t, cfg.StateHome, m.role)
	t.Cleanup(func() { m.takeReports(nil) })
	return m
}

func TestAReportWhoseAnswerCannotBeWrittenWaitsNoLonger(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"a receipt": answers(http.StatusOK, receiptOfLeft), "a refusal": answers(http.StatusConflict, `{"code":"RUN_REPORT_CONFLICT"}`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			board := newReportBoard(t)
			board.answersWith(answer)
			cfg := board.podWithLogin(t)
			// No file system takes a name of more than 255 bytes, and the name of the answer has 257.
			leaveReportIn(t, cfg.StateHome, "tester", strings.Repeat("r", 245))
			g := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
			for g.latest.UnsentReports != 0 {
				state, ok := g.next().(shimwire.LauncherState)
				if !ok {
					t.Fatal("the launcher sent another frame than its state")
				}
				g.latest = state
			}
			if got := board.reports(); len(got) == 0 || len(got) > 3 {
				t.Errorf("Dispatch has answered the report %d times, because the launcher cannot write the answer", len(got))
			}
		})
	}
}

func TestAStoppedLauncherLeavesNoSender(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	board.answersWith(losesAnswers)
	cfg := board.podWithLogin(t)
	journalDir := leaveReport(t, cfg.StateHome, "tester")
	g := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	testwait.Eventually(t, "the launcher tries to send the report", func() bool { return len(board.reports()) > 0 })
	g.cancel()
	testwait.Receive(t, "the end of the launcher", g.result)
	kept, err := journal.Open(journalDir, time.Now)
	if err != nil {
		t.Fatalf("the launcher has ended, and its sender still holds the journal: %v", err)
	}
	if err := kept.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestALauncherWhoseRoleHadNoAgentSendsNothing(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	m.cfg.StateHome, m.agentRuns = t.TempDir(), true
	m.sendReports(t.Context())
	if _, err := os.Stat(m.stateHome()); m.sender != nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a role without an agent has a sender: %t, and a state directory: %v", m.sender != nil, err)
	}
}

func TestTheRunOfAnAgentAndTheSenderTakeTurns(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	board := newReportBoard(t)
	board.answersWith(losesAnswers)
	pod := board.podWithLogin(t)
	m.cfg.StateHome, m.cfg.roleFixedRoot, m.agentRuns = pod.StateHome, pod.roleFixedRoot, true
	m.writer, m.agentCalls = shimwire.NewWriter(io.Discard), &agentCalls{waits: map[string]chan shimwire.Frame{}}
	journalDir := leaveReport(t, m.cfg.StateHome, m.role)
	life, stop := context.WithCancel(context.Background())
	t.Cleanup(func() { stop(); m.takeReports(nil) })

	m.sendReports(life)
	testwait.Eventually(t, "the first send", func() bool { return len(board.reports()) > 0 })
	if kept, err := journal.Open(journalDir, time.Now); err == nil {
		t.Fatal(errors.Join(errors.New("the sender does not hold the journal"), kept.Close()))
	}
	ran := make(chan error, 1)
	var before int
	heldRunner(m, func(ctx context.Context, _ agentrun.Host, _ agentrun.Daemon) error {
		m.sendReports(life)
		kept, err := journal.Open(journalDir, time.Now)
		if err == nil {
			err = kept.Close()
		}
		before = len(board.reports())
		ran <- err
		return errors.New("the run is over")
	})
	_ = m.startAgentRun(life, command, env, dir, active, startMark{stopped: make(chan struct{})})
	if err := testwait.Receive(t, "the run of the agent", ran); err != nil {
		t.Fatalf("the run of the agent does not get the journal, because the sender still has it: %v", err)
	}
	testwait.Eventually(t, "after the run the launcher sends the report again", func() bool { return len(board.reports()) > before })
}
