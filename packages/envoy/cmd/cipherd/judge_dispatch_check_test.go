package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/brokercontract"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread/dispatchreadtest"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestJudgeDispatchCheckRequiresTheExpectedIssueSpecAndAnsweredAsk(t *testing.T) {
	t.Parallel()
	const issue = "EX-42"
	const ask = "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a"
	const publicIssue = `{"key":"EX-42","title":"Fixture","status":"ready"}`
	const spec = `{"items":[{"id":"ece54d88-98ae-4cd2-b6cb-568e5186a2ef","issue_key":"EX-42","project":"EX","session_id":null,` +
		`"ref_key":"EX-42/spec","slug":"spec","name":"spec.md","kind":"doc","primary":true,"created_by":{"kind":"user","id":"alice","proven":true},` +
		`"created_at":"2027-01-02T04:10:05.900873Z","latest_version":1,"latest_version_at":"2027-01-02T04:10:05.897543Z","latest_version_size":8,` +
		`"version_count":1,"approval":{"state":"draft","latest_version":1,"carries_version":null},"markdown":"# A spec","token":"sha256:fixture",` +
		`"delete_count":0,"version":1,"unsettled":false}],"total":1,"next":null}`
	const answered = `{"id":"0ca0c519-0940-43a0-8d2d-ea8e99a2a34a","issue_key":"EX-42","state":"answered","question":"A question?","answer":{"user":"ada@example.com","text":"Yes"}}`
	for _, tc := range []struct {
		name, issue, spec, ask string
		wantSuccess            bool
	}{
		{"all three reads", publicIssue, spec, answered, true},
		{"wrong issue", `{"key":"EX-41","title":"Fixture","status":"ready"}`, spec, answered, false},
		{"spec read refused", publicIssue, "", answered, false},
		{"spec missing", publicIssue, `{"items":[],"total":0,"next":null}`, answered, false},
		{"spec malformed", publicIssue, `{"items":[{"issue_key":"EX-42","slug":"spec","kind":"doc"}]}`, answered, false},
		{"spec of another issue", publicIssue, strings.ReplaceAll(spec, "EX-42", "EX-41"), answered, false},
		{"spec has trailing data", publicIssue, spec + ` null`, answered, false},
		{"ask missing", publicIssue, spec, "", false},
		{"ask unanswered", publicIssue, spec, `{"id":"0ca0c519-0940-43a0-8d2d-ea8e99a2a34a","issue_key":"EX-42","state":"open"}`, false},
		{"answered ask with no question", publicIssue, spec, `{"id":"0ca0c519-0940-43a0-8d2d-ea8e99a2a34a","issue_key":"EX-42","state":"answered","answer":{"user":"ada@example.com"}}`, false},
		{"ask belongs to another issue", publicIssue, spec, `{"id":"0ca0c519-0940-43a0-8d2d-ea8e99a2a34a","issue_key":"EX-41","state":"answered","answer":{"user":"ada@example.com"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			for path, body := range map[string]string{
				"/api/v2/issues/" + issue: tc.issue,
				"/api/v2/artifacts":       tc.spec,
				"/api/v2/asks/" + ask:     tc.ask,
			} {
				mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
					if body == "" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = w.Write([]byte(body))
				})
			}
			server := httptest.NewServer(http.StripPrefix("/behind", mux))
			defer server.Close()
			var out bytes.Buffer
			client := &judge.Dispatch{BaseURL: server.URL + "/behind", HTTP: server.Client()}
			if err := checkJudgeDispatch(t.Context(), client, issue, ask, &out); (err == nil) != tc.wantSuccess {
				t.Fatalf("check returned %v with output %q; success wanted: %v", err, &out, tc.wantSuccess)
			}
			if want := "judge-dispatch-check: credential=judge resource=issue status=200\n" +
				"judge-dispatch-check: credential=judge resource=spec status=200\n" +
				"judge-dispatch-check: credential=judge resource=ask status=200\n"; tc.wantSuccess && out.String() != want {
				t.Fatalf("the check of a Dispatch behind a path reports %q, want %q", &out, want)
			}
			if bytes.Contains(out.Bytes(), []byte("A spec")) || bytes.Contains(out.Bytes(), []byte("A question?")) {
				t.Fatal("diagnostic output contains content")
			}
		})
	}
}

func TestTheBinaryChecksJudgeDispatchWithoutAModel(t *testing.T) {
	t.Parallel()
	const (
		account  = "system:serviceaccount:example:judge"
		audience = "judge-check-exchange"
		issue    = "EX-42"
		ask      = "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a"
	)
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "judge-check")
	projected := mintPodToken(t, issuer, signing, account, audience, "judge-pod")
	exchangeFile := filepath.Join(t.TempDir(), "exchange-token")
	if err := os.WriteFile(exchangeFile, []byte(projected), 0o600); err != nil {
		t.Fatal(err)
	}
	accessFile := filepath.Join(t.TempDir(), "access-token")
	if err := os.WriteFile(accessFile, []byte("fixture-access-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer fixture-access-token" {
			if r.URL.Path == "/api/internal/projects/EX/membership" {
				_, _ = w.Write([]byte(`{"visible":true}`))
			} else {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED"}`))
			}
			return
		}
		authorization := r.Header.Get("Authorization")
		if !strings.HasPrefix(authorization, "DPoP ") || authorization == "DPoP "+projected || r.Header.Get("DPoP") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + issue:
			_, _ = w.Write([]byte(`{"key":"EX-42","title":"Public fixture","status":"ready"}`))
		case "GET /api/v2/artifacts":
			_, _ = w.Write([]byte(`{"items":[{"issue_key":"EX-42","slug":"spec","kind":"doc","markdown":"# Public spec"}],"total":1,"next":null}`))
		case "GET /api/v2/asks/" + ask:
			_, _ = w.Write([]byte(`{"id":"0ca0c519-0940-43a0-8d2d-ea8e99a2a34a","issue_key":"EX-42","state":"answered","question":"May the judge read this?","answer":{"user":"ada@example.com"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(dispatch.Close)
	exchangeEnv := []string{
		"BROKER_JUDGE_DISPATCH_URL=" + dispatch.URL,
		"BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE=" + exchangeFile,
	}
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv,
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE="+emptyMemoryFile(t),
		"BROKER_K8S_OIDC_ISSUER="+issuer.URL(),
		"BROKER_EXCHANGE_K8S_AUDIENCE="+audience,
		"BROKER_EXCHANGE_READ_ACCOUNTS="+account+"=dispatch-judge=dispatch-judge",
		"BROKER_JUDGE_DISPATCH_CHECK="+issue+","+ask,
		"BROKER_PROJECT_ACCESS_URL="+dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+accessFile,
		"BROKER_K8S_OIDC_AUDIENCE=judge-check-api",
		giveUp,
	)})
	if got := broker.AwaitRecord(t, "model judge", nil)["state"]; got != "off" {
		t.Fatalf("model judge started with state %v", got)
	}
	for _, c := range []struct {
		credential, resource string
		status               int
	}{
		{"judge", "issue", 200}, {"judge", "spec", 200}, {"judge", "ask", 200},
		{"access-account", "issue", 401}, {"access-account", "spec", 401}, {"access-account", "ask", 401},
		{"access-account", "membership", 200},
	} {
		broker.AwaitRecord(t, judgeDispatchCheckCommand, map[string]any{
			"credential": c.credential, "resource": c.resource, "status": float64(c.status),
		})
	}
	commandCtx := testwait.Context(t)
	cmd := exec.CommandContext(commandCtx, binary, judgeDispatchCheckCommand, "--issue", issue, "--ask", ask)
	cmd.Env = append(exchangeEnv, "BROKER_PUBLIC_URL=http://"+broker.Addr, "BROKER_LISTEN_ADDR="+broker.Addr,
		giveUp, "BROKER_SECRETS_STORE=memory")
	output, err := cmd.CombinedOutput()
	if err != nil || bytes.Count(output, []byte("status=200")) != 3 || bytes.Contains(output, []byte("Public spec")) {
		t.Fatalf("the standalone diagnostic returned %v, %s; want three statuses and no content", err, output)
	}

	ordinary := buildBroker(t)
	ordinaryEnv := append(exchangeEnv, "BROKER_PUBLIC_URL=http://"+broker.Addr, "BROKER_LISTEN_ADDR="+broker.Addr)
	t.Run("ordinary command without give-up", func(t *testing.T) {
		ctx := testwait.Context(t)
		testwait.Until(t, "a try of the ordinary diagnostic whose reads do not run out of their 10 s", func() (string, bool) {
			began := time.Now()
			cmd := exec.CommandContext(ctx, ordinary, judgeDispatchCheckCommand, "--issue", issue, "--ask", ask)
			cmd.Env = ordinaryEnv
			output, err := cmd.CombinedOutput()
			if bytes.Contains(output, []byte("Public spec")) || bytes.Contains(output, []byte("May the judge read this?")) {
				t.Fatalf("the ordinary diagnostic returned %v, %s; want no content", err, output)
			}
			if err == nil && bytes.Count(output, []byte("status=200")) == 3 {
				return string(output), true
			}
			ranOut := time.Since(began) >= judgeDispatchTimeout &&
				(bytes.Contains(output, []byte("status=0")) || bytes.Contains(output, []byte("Client.Timeout")) || bytes.Contains(output, []byte("context deadline exceeded")))
			if !ranOut && ctx.Err() == nil {
				t.Fatalf("the ordinary diagnostic returned %v, %s; want three statuses and no content", err, output)
			}
			return string(output), false
		})
	})

	t.Run("ordinary in-pod command without give-up", func(t *testing.T) {
		projection := filepath.Join(t.TempDir(), "missing-projection")
		inPod := exec.CommandContext(testwait.Context(t), ordinary, judgeDispatchCheckCommand, "--issue", issue, "--ask", ask)
		inPod.Env = []string{
			"BROKER_JUDGE_DISPATCH_URL=https://dispatch.example",
			"BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE=" + projection,
			"BROKER_PUBLIC_URL=http://127.0.0.1:1", "BROKER_LISTEN_ADDR=127.0.0.1:1",
			"BROKER_TEST_GIVE_UP=", "KUBERNETES_SERVICE_HOST=cluster.example", "BROKER_SECRETS_STORE=not-registered",
		}
		output, err := inPod.CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 1 || bytes.Count(output, []byte("status=0")) != 2 ||
			!bytes.Contains(output, []byte("the issue or spec read failed")) || !bytes.Contains(output, []byte("read the projected service-account token")) ||
			bytes.Contains(output, []byte("for tests alone")) || bytes.Contains(output, []byte("KUBERNETES_SERVICE_HOST")) || bytes.Contains(output, []byte("BROKER_SECRETS_STORE")) ||
			bytes.Contains(output, []byte("Public spec")) || bytes.Contains(output, []byte(projected)) {
			t.Fatalf("ordinary in-pod diagnostic returned %v, %s; want a local projection read failure without test-build, cluster, or store admission", err, output)
		}
	})

	wrongAudience := mintPodToken(t, issuer, signing, account, "judge-check-api", "judge-pod")
	if err := os.WriteFile(exchangeFile, []byte(wrongAudience), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := exec.CommandContext(commandCtx, binary, judgeDispatchCheckCommand, "--issue", issue, "--ask", ask)
	refused.Env = cmd.Env
	if at, bounded := commandCtx.Deadline(); commandCtx.Err() != nil || bounded && !time.Now().Before(at) {
		t.Fatalf("the wrong-audience diagnostic started after the test give-up: deadline=%s error=%v", at, commandCtx.Err())
	}
	output, err = refused.CombinedOutput()
	if at, bounded := commandCtx.Deadline(); commandCtx.Err() != nil || bounded && !time.Now().Before(at) {
		t.Fatalf("the wrong-audience diagnostic outlived the test give-up: deadline=%s error=%v", at, commandCtx.Err())
	}
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 || bytes.Count(output, []byte("status=0")) != 2 || bytes.Contains(output, []byte(wrongAudience)) {
		t.Fatalf("the standalone diagnostic returned %v; want both reads refused before reaching Dispatch, with no credential in the output", err)
	}

	t.Run("ordinary command without give-up for the wrong audience", func(t *testing.T) {
		refused := exec.CommandContext(testwait.Context(t), ordinary, judgeDispatchCheckCommand, "--issue", issue, "--ask", ask)
		refused.Env = ordinaryEnv
		output, err := refused.CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 1 || bytes.Count(output, []byte("status=0")) != 2 || bytes.Contains(output, []byte(wrongAudience)) {
			t.Fatalf("the ordinary diagnostic returned %v; want both reads refused before reaching Dispatch, with no credential in the output", err)
		}
	})
}

func TestTheBrokersProgramChecksTheJudgesReadsOfWhatDispatchAnswers(t *testing.T) {
	t.Parallel()
	const (
		account  = "system:serviceaccount:example:judge"
		audience = "judge-check-exchange"

		public, publicAsk           = "BRK-1", "00000000-0000-4000-8000-000000000001"
		private, privateAsk         = "PRIV-1", "00000000-0000-4000-8000-000000000002"
		unspecified, unspecifiedAsk = "BRK-2", "00000000-0000-4000-8000-000000000003"
	)
	issuer := oidctest.New(t)
	projected := mintPodToken(t, issuer, issuer.PublishKey(t, "judge-check"), account, audience, "judge-pod")
	broker := brokercontract.NewExchangeBroker(t, brokercontract.ExchangeConfig{
		IssuerURL: issuer.URL(), Audience: audience,
		Reads: []brokercontract.ExchangeRead{{Account: account, Service: oauthwire.DispatchJudge, Session: oauthwire.DispatchJudge}},
	})
	binary, giveUp := brokerGivingUp(t)
	env := []string{
		"BROKER_JUDGE_DISPATCH_URL=" + dispatchreadtest.Recorded(t, "judge-dispatch-check-answers.json"),
		"BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE=" + writeTempFile(t, "exchange-token", []byte(projected)),
		"BROKER_PUBLIC_URL=" + broker, "BROKER_LISTEN_ADDR=" + strings.TrimPrefix(broker, "http://"),
		"BROKER_SECRETS_STORE=memory", giveUp,
	}
	line := regexp.MustCompile(`resource=(\S*) status=(\d+)`)
	for _, tc := range []struct {
		name, issue, ask string
		reads            []string
		exit             int
	}{
		{"a public issue with a spec and an answered ask", public, publicAsk, []string{"issue 200", "spec 200", "ask 200"}, 0},
		{"an issue the judge may not read", private, publicAsk, []string{"issue 404", "ask 200"}, 1},
		{"an ask the judge may not read", public, privateAsk, []string{"issue 200", "spec 200", "ask 404"}, 1},
		{"an issue with no spec document", unspecified, unspecifiedAsk, []string{"issue 200", "spec 200", "ask 200"}, 1},
	} {
		cmd := exec.CommandContext(testwait.Context(t), binary, judgeDispatchCheckCommand, "--issue", tc.issue, "--ask", tc.ask)
		cmd.Env = env
		output, err := cmd.CombinedOutput()
		var reads []string
		for _, read := range line.FindAllSubmatch(output, -1) {
			reads = append(reads, string(read[1])+" "+string(read[2]))
		}
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit || !slices.Equal(reads, tc.reads) {
			t.Errorf("%s: the program ended with %v and the reads %q; want exit %d and %q:\n%s", tc.name, err, reads, tc.exit, tc.reads, output)
		}
	}
}

func TestLocalJudgeExchangeTurnsAnEndpointPanicIntoAnError(t *testing.T) {
	t.Parallel()
	const payload = "projection-must-not-appear"
	exchange := localJudgeExchange{handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(payload)
	})}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://broker.example/v1/oauth/token", nil)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := exchange.RoundTrip(request); response != nil || err == nil || strings.Contains(err.Error(), payload) {
		t.Fatalf("exchange returned response=%v error=%v; want a failure that does not expose panic data", response, err)
	}
}
