package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/approval"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/idtoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// signInStatus is GET /signin/status's answer, as a production check reads it.
type signInStatus struct {
	ClientCheck            *string    `json:"client_check"`
	ClientCheckedAt        *time.Time `json:"client_checked_at"`
	LastSignInAt           *time.Time `json:"last_sign_in_at"`
	LastFailedSignInAt     *time.Time `json:"last_failed_sign_in_at"`
	LastFailedSignInReason *string    `json:"last_failed_sign_in_reason"`
	LastDecisionAt         *time.Time `json:"last_decision_at"`
}

// fetchSignInStatus fetches GET /signin/status from base with no credential at all, and answers
// it as parsed and as read.
func fetchSignInStatus(t *testing.T, base string) (signInStatus, string) {
	t.Helper()
	res, err := http.Get(base + "/signin/status")
	if err != nil {
		t.Fatalf("GET /signin/status: %v", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /signin/status = %d:\n%s", res.StatusCode, body)
	}
	var status signInStatus
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatalf("GET /signin/status answered %q: %v", body, err)
	}
	return status, strings.TrimSpace(string(body))
}

// awaitClientCheck waits for the boot pass of a broker's client check to reach the row, and
// answers the status it then reads. Each read spends the bucket GET /signin/status shares with
// the approval page's routes, so it is asked every tenth of a second.
func awaitClientCheck(t *testing.T, base string) (signInStatus, string) {
	t.Helper()
	var status signInStatus
	body := testwait.UntilPolling(t, 100*time.Millisecond, "the broker's boot pass of its client check", func() (string, bool) {
		var read string
		status, read = fetchSignInStatus(t, base)
		return read, status.ClientCheck != nil
	})
	return status, body
}

// unreachableIssuer is an issuer nothing answers for: a port the test holds and nothing listens
// on (testport.Refused), so every dial to it is refused.
func unreachableIssuer(t *testing.T) string {
	return "http://" + testport.Refused(t)
}

// TestClientCheckWritesWhatTheProviderAnsweredAboutTheClient drives one pass of the check
// directly, rather than waiting an hour for the loop's second pass, against a provider that
// serves the broker's client, one that refuses its secret, and one that cannot be reached at
// all. Each pass writes its own word and the time it was taken, and nothing else of the status.
func TestClientCheckWritesWhatTheProviderAnsweredAboutTheClient(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := context.Background()
	issuer := oidctest.New(t)
	signIn := ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))

	rejected, unreachable := signIn, signIn
	const wrongSignInPhrase = "not-the-client-secret"
	rejected.ClientSecret = wrongSignInPhrase
	unreachable.Issuer = unreachableIssuer(t)

	var logged clientCheckLog
	for _, c := range []struct {
		name   string
		signIn approval.SignIn
		want   idtoken.ClientCheck
	}{
		{"the provider serving the broker's client", signIn, idtoken.ClientCheckReady},
		{"the provider refusing the client's secret", rejected, idtoken.ClientCheckRejected},
		{"a provider nothing answers for", unreachable, idtoken.ClientCheckIssuerUnreachable},
		{"the provider again, once it is serving", signIn, idtoken.ClientCheckReady},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := time.Now().Add(-time.Second)
			checkSignInClient(ctx, c.signIn, st, &logged)
			status, err := st.SignInStatus(ctx)
			if err != nil {
				t.Fatalf("SignInStatus: %v", err)
			}
			switch {
			case status.ClientCheckState == nil || *status.ClientCheckState != string(c.want):
				t.Fatalf("the client check wrote %v, want %q", status.ClientCheckState, c.want)
			case status.ClientCheckedAt == nil || status.ClientCheckedAt.Before(before):
				t.Fatalf("the client check wrote the time %v, want the time of this pass", status.ClientCheckedAt)
			case status.LastSignInAt != nil || status.LastFailedSignInAt != nil || status.LastDecisionAt != nil:
				t.Fatalf("the client check wrote a sign-in's or a decision's fact too: %+v", status)
			}
		})
	}
}

// clientCheckLines renders the client check's own lines among records as "LEVEL message", with
// state= and was= where the line carries them, leaving out the issuer and the error, whose text
// is the provider's or the pool's.
func clientCheckLines(records []slog.Record) []string {
	var lines []string
	for _, r := range records {
		switch r.Message {
		case clientCheckFailedMessage, clientCheckReadyMessage, clientCheckUnwrittenMessage, clientCheckWrittenMessage:
		default:
			continue
		}
		line := r.Level.String() + " " + r.Message
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "state" || a.Key == "was" {
				line += " " + a.Key + "=" + a.Value.String()
			}
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

// clientCheckPass is one pass of the check in a test of what the passes log: the provider and the
// store it takes, and the client check's lines it must write.
type clientCheckPass struct {
	name   string
	signIn approval.SignIn
	st     *store.Store
	want   []string
}

// passClientChecks takes each pass in order on one clientCheckLog, as runClientChecks does, and
// fails at the first pass whose client check lines are not the ones it wants.
func passClientChecks(t *testing.T, passes []clientCheckPass) {
	t.Helper()
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	var logged clientCheckLog
	for _, pass := range passes {
		before := len(capture.Records())
		checkSignInClient(context.Background(), pass.signIn, pass.st, &logged)
		if got := clientCheckLines(capture.Records()[before:]); !slices.Equal(got, pass.want) {
			t.Fatalf("%s logged %q, want %q", pass.name, got, pass.want)
		}
	}
}

// TestClientCheckLogsAChangeOfStateNotEachPass holds the check to a change of state, not a beat:
// a pass that finds a state other than ready writes clientCheckFailedMessage once, a pass that
// finds the same state again writes nothing, a pass that finds another state that is not ready
// writes it once more, and the pass that finds the client ready again writes
// clientCheckReadyMessage once, naming the state it leaves, after which ready writes nothing.
func TestClientCheckLogsAChangeOfStateNotEachPass(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (main.passClientChecks, logtest.SetDefault, logtest.Swap, slog.SetDefault).
	st := storetest.Open(t)
	issuer := oidctest.New(t)
	signIn := ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	rejected, unreachable := signIn, signIn
	const wrongSignInPhrase = "not-the-client-secret"
	rejected.ClientSecret = wrongSignInPhrase
	unreachable.Issuer = unreachableIssuer(t)

	failed := "WARN " + clientCheckFailedMessage + " state="
	passClientChecks(t, []clientCheckPass{
		{"a first pass that finds the client ready", signIn, st, nil},
		{"the provider refusing the client", rejected, st, []string{failed + string(idtoken.ClientCheckRejected)}},
		{"the provider refusing it again", rejected, st, nil},
		{"a provider nothing answers for", unreachable, st, []string{failed + string(idtoken.ClientCheckIssuerUnreachable)}},
		{"that provider answering nothing again", unreachable, st, nil},
		{"the provider serving the client again", signIn, st, []string{"INFO " + clientCheckReadyMessage + " was=" + string(idtoken.ClientCheckIssuerUnreachable)}},
		{"the provider serving it still", signIn, st, nil},
	})
}

// TestClientCheckLogsNoCredentialOfTheIssuer holds the check's lines to an issuer that carries a
// credential: BROKER_SIGNIN_ISSUER takes any https URL, or http to a loopback host, userinfo and
// all, so a token written as its user name reaches the check. The line that names a provider
// nothing answers for holds no 10-character run of the token, in the issuer or in the error. The
// token is made up.
func TestClientCheckLogsNoCredentialOfTheIssuer(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	const token = "madeUpIssuerToken0123456789"
	st := storetest.Open(t)
	issuer := oidctest.New(t)
	signIn := ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	signIn.Issuer = strings.Replace(unreachableIssuer(t), "http://", "http://"+token+"@", 1)
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	var logged clientCheckLog
	checkSignInClient(context.Background(), signIn, st, &logged)
	var lines []string
	for _, r := range capture.Records() {
		line := r.Level.String() + " " + r.Message
		r.Attrs(func(a slog.Attr) bool {
			line += " " + a.Key + "=" + a.Value.String()
			return true
		})
		lines = append(lines, line)
	}
	if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, "WARN "+clientCheckFailedMessage+" ") }) {
		t.Fatalf("the check logged %q, want its WARN line", lines)
	}
	for _, line := range lines {
		for i := 0; i+10 <= len(token); i++ {
			if strings.Contains(line, token[i:i+10]) {
				t.Fatalf("the line %q holds %q of the issuer's token", line, token[i:i+10])
			}
		}
	}
}

// TestClientCheckLogsAFailedWriteOnceUntilItWritesAgain holds the check's write to the same rule:
// a pass whose write fails writes clientCheckUnwrittenMessage once, a second pass whose write
// fails writes nothing, and the first pass that writes again writes clientCheckWrittenMessage
// once, after which a write writes nothing. Every pass finds the client ready, so no line of the
// check's own state is written beside them. The store that fails is a pool on the test's own
// database, closed before it runs a statement, as a database that stopped answering fails.
func TestClientCheckLogsAFailedWriteOnceUntilItWritesAgain(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (main.passClientChecks, logtest.SetDefault, logtest.Swap, slog.SetDefault).
	st := storetest.Open(t)
	issuer := oidctest.New(t)
	signIn := ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	closed, err := pgxpool.NewWithConfig(context.Background(), st.Pool.Config())
	if err != nil {
		t.Fatalf("open the pool the failing store closes: %v", err)
	}
	closed.Close()
	down := &store.Store{Pool: closed}

	ready := string(idtoken.ClientCheckReady)
	passClientChecks(t, []clientCheckPass{
		{"a pass whose write fails", signIn, down, []string{"WARN " + clientCheckUnwrittenMessage + " state=" + ready}},
		{"a second pass whose write fails", signIn, down, nil},
		{"the first pass that writes again", signIn, st, []string{"INFO " + clientCheckWrittenMessage + " state=" + ready}},
		{"a second pass that writes", signIn, st, nil},
	})
	if status, err := st.SignInStatus(context.Background()); err != nil || status.ClientCheckState == nil || *status.ClientCheckState != ready {
		t.Fatalf("after the passes that wrote, the row holds %v (%v), want %q", status.ClientCheckState, err, ready)
	}
}

// TestTheBinaryAnswersSignInStatusFromPostgres drives the REAL compiled broker: its boot client
// check reaches the public route with no credential, a person's sign-in and decision are written
// there too, and a second broker process on the same database - and a third started after both
// are gone - answers the same facts, which is what keeping them in Postgres is for. Nothing in
// the answer names the person, the record or the secret.
func TestTheBinaryAnswersSignInStatusFromPostgres(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t)
	databaseURL := storetest.URL(t)
	public := newFront(t)
	first := f.start(t, databaseURL, public.URL, f.signInEnv()...)
	public.route(t, first)
	base := public.URL

	status, body := awaitClientCheck(t, base)
	t.Logf("the first broker's boot client check: %s", body)
	if *status.ClientCheck != string(idtoken.ClientCheckReady) {
		t.Fatalf("the boot client check against the fixture's provider = %s, want ready", body)
	}
	if status.LastSignInAt != nil || status.LastFailedSignInAt != nil || status.LastDecisionAt != nil {
		t.Fatalf("a broker nobody has signed in to answers %s, want only the client check", body)
	}

	pods := f.pods(t, base)
	pod := pods.Enroll(pods.LogIn(approvalLauncherService, approvalLauncherAccount), "pod-status", approvalPodAccount)
	reply := pods.Ask(pod, approvalSecretName)
	if reply.State != "pending" || reply.RecordID == nil {
		t.Fatalf("the pod's request = %+v, want pending on a record", reply)
	}
	record := *reply.RecordID

	b := ciphertest.NewBrowser(t, base, http.DefaultTransport, f.issuer)
	b.SignIn(t, record, ciphertest.Person(ada))
	b.Decide(t, record, true)
	status, body = fetchSignInStatus(t, base)
	t.Logf("after ada signed in and approved: %s", body)
	if status.LastSignInAt == nil || status.LastDecisionAt == nil || status.LastDecisionAt.Before(*status.LastSignInAt) {
		t.Fatalf("after ada's sign-in and decision the status = %s, want both times, the decision last", body)
	}
	for _, forbidden := range []string{ada, record, approvalSecretName, approvalSecretValue, ciphertest.SignInClientSecret} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("the public status carries %q: %s", forbidden, body)
		}
	}
	signedIn, decided := *status.LastSignInAt, *status.LastDecisionAt

	// A second process on the same database, with nobody signed in to it: it answers the facts
	// the first one wrote, since neither pod holds them.
	second := f.start(t, databaseURL, public.URL, f.signInEnv()...)
	public.route(t, second)
	status, body = fetchSignInStatus(t, base)
	t.Logf("the second broker process answers: %s", body)
	if !status.LastSignInAt.Equal(signedIn) || !status.LastDecisionAt.Equal(decided) {
		t.Fatalf("the second process answers %s, want ada's sign-in at %s and her decision at %s", body, signedIn, decided)
	}

	// And after a restart: both processes gone, a third started on the same database.
	for _, process := range []*brokerProcess{first, second} {
		process.Terminate(t)
		if err := process.AwaitExit(t); err != nil {
			t.Fatalf("a broker exited with %v, want 0:\n%s", err, process.Log())
		}
	}
	third := f.start(t, databaseURL, public.URL, f.signInEnv()...)
	public.route(t, third)
	status, body = fetchSignInStatus(t, base)
	t.Logf("a broker started after both of them answers: %s", body)
	switch {
	case !status.LastSignInAt.Equal(signedIn) || !status.LastDecisionAt.Equal(decided):
		t.Fatalf("after the restart the status = %s, want ada's sign-in at %s and her decision at %s", body, signedIn, decided)
	case status.ClientCheck == nil || *status.ClientCheck != string(idtoken.ClientCheckReady):
		t.Fatalf("after the restart the client check = %s, want ready", body)
	}
}

// TestTheBinaryEndSessionsEndsALiveSession runs the REAL compiled broker's subcommand against the real
// Postgres: ada's live session, made by signing in to a broker's own page, no longer signs her
// in once `broker end-sessions ada@example.com` has printed that it ended it, while carol's
// session stands. The subcommand binds nothing, and refuses an argument it does not know.
func TestTheBinaryEndSessionsEndsALiveSession(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t)
	databaseURL := storetest.URL(t)
	public := newFront(t)
	broker := f.start(t, databaseURL, public.URL, f.signInEnv()...)
	public.route(t, broker)
	base := public.URL

	pods := f.pods(t, base)
	pod := pods.Enroll(pods.LogIn(approvalLauncherService, approvalLauncherAccount), "pod-end-sessions", approvalPodAccount)
	reply := pods.Ask(pod, approvalSecretName)
	if reply.State != "pending" || reply.RecordID == nil {
		t.Fatalf("the pod's request = %+v, want pending on a record", reply)
	}
	record := *reply.RecordID

	adaBrowser := ciphertest.NewBrowser(t, base, http.DefaultTransport, f.issuer)
	adaBrowser.SignIn(t, record, ciphertest.Person(ada))
	// The form ada's page offered while her session was live, and the cookie that signed it: A2
	// asks what they decide once the operator has ended her sessions, which is nothing.
	form := ciphertest.DecisionForm(t, adaBrowser.Page(t, record).Body, record)
	if form == nil {
		t.Fatalf("ada's page for %s offers no decision", record)
	}
	adaCookie := &http.Cookie{Name: sessionCookieName, Value: adaBrowser.Cookie(t, sessionCookieName)}
	carolBrowser := ciphertest.NewBrowser(t, base, http.DefaultTransport, f.issuer)
	carolBrowser.SignIn(t, record, ciphertest.Person(carol))
	carolBrowser.Page(t, record)

	out := runBrokerCommand(t, f.binary, databaseURL, public.URL, 0, endSessionsCommand, ada)
	t.Logf("broker %s %s printed: %s", endSessionsCommand, ada, strings.TrimSpace(out))
	if want := endSessionsCommand + ": ended 1 session of " + ada + "\n"; out != want {
		t.Fatalf("broker %s %s printed %q, want %q", endSessionsCommand, ada, out, want)
	}
	if strings.Contains(out, "broker listening") {
		t.Fatalf("the subcommand bound a listener: %s", out)
	}

	// Ada's cookie signs nobody in now and decides nothing; carol's still signs her in.
	requireSignInRedirect(t, f.issuer, adaBrowser.Get(t, "/approve/"+record), "ada's page after her sessions were ended")
	replay := ciphertest.NewBrowser(t, base, http.DefaultTransport, f.issuer)
	res := replay.Post(t, "/approve", ciphertest.Decision(form, "approve"), map[string]string{"Origin": base}, adaCookie)
	if res.Status != http.StatusOK || !strings.Contains(ciphertest.PageText(t, res.Body), "Not signed in") {
		t.Fatalf("Approve with the ended session's cookie = %d, want 200 not signed in:\n%s", res.Status, res.Body)
	}
	requirePending(pods, pod, reply.RequestID, "the ended session's POST")
	carolBrowser.Page(t, record)

	// A second run finds nothing left to end, and a login with no session is no failure.
	if out := runBrokerCommand(t, f.binary, databaseURL, public.URL, 0, endSessionsCommand, ada); !strings.Contains(out, "ended 0 sessions of "+ada) {
		t.Fatalf("a second run printed %q, want 0 sessions", out)
	}

	for _, c := range []struct {
		name string
		args []string
	}{
		{"no subcommand of that name", []string{"end-session"}},
		{"a flag", []string{"-login=" + ada}},
		{"no login", []string{endSessionsCommand}},
		{"a blank login", []string{endSessionsCommand, "  "}},
		{"a second argument", []string{endSessionsCommand, ada, carol}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := runBrokerCommand(t, f.binary, databaseURL, public.URL, 2, c.args...)
			t.Logf("broker %s = exit 2: %s", strings.Join(c.args, " "), strings.TrimSpace(out))
			if !strings.Contains(out, "broker: ") {
				t.Fatalf("broker %v printed no usage line: %q", c.args, out)
			}
		})
	}
}

// TestEndSessionsDoesNotMigrateTheDatabase pins the half of the subcommand that matters when an
// image is older than the deployment asking it for one: it works on the schema the servers
// applied and brings nothing up to date itself, so an unmigrated database is an error rather
// than a migration nobody asked for.
func TestEndSessionsDoesNotMigrateTheDatabase(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	out := runBrokerCommand(t, buildBroker(t), databaseURL, "http://127.0.0.1:9", 1, endSessionsCommand, ada)
	t.Logf("broker %s against an unmigrated database = exit 1: %s", endSessionsCommand, strings.TrimSpace(out))
	if !strings.Contains(out, "browser_sessions") {
		t.Fatalf("the refusal does not name the missing table: %q", out)
	}
	st, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var tables int
	if err := st.Pool.QueryRow(context.Background(),
		`select count(*) from information_schema.tables where table_schema = 'public'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("the subcommand left %d tables behind, want a database it never migrated", tables)
	}
}

// runBrokerCommand runs the broker binary with args and the configuration a broker pod has,
// requires the exit code wantExit, and answers everything it printed.
func runBrokerCommand(t *testing.T, binary, databaseURL, publicURL string, wantExit int, args ...string) string {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Env = append(append(os.Environ(), productionEnv(t, nil)...),
		"BROKER_DATABASE_URL="+databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL="+publicURL,
	)
	out, err := cmd.CombinedOutput()
	exit := 0
	if exitErr, ok := err.(*exec.ExitError); ok {
		exit = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("broker %v: %v\n%s", args, err, out)
	}
	if exit != wantExit {
		t.Fatalf("broker %v exited %d, want %d:\n%s", args, exit, wantExit, out)
	}
	return string(out)
}
