package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const builtServerOrigin = "http://dispatch.test"

type builtCredential struct {
	name    string
	present func(t *testing.T, header http.Header, method, path string)
	me      map[string]any
}

type builtServer struct {
	process *dispatchProcess
	broker  *ciphertokentest.StubBroker
	holder  *ciphertokentest.Caller
	sent    int
}

type builtAnswer struct {
	httpAnswer
	userAgent string
}

func startBuiltServer(t *testing.T) *builtServer {
	t.Helper()
	database := storetest.Open(t)
	server := &builtServer{broker: ciphertokentest.NewStubBroker(t), holder: ciphertokentest.NewCaller(t)}
	server.process = startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_SERVER_URL":                       builtServerOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                server.broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "account-token", "lists-built-account-token\n"),
	}})
	server.process.waitHealthy(t)
	return server
}

func (s *builtServer) read(t *testing.T, credential builtCredential, path string) builtAnswer {
	t.Helper()
	s.sent++
	userAgent := "lists-built/" + strconv.Itoa(s.sent)
	header := http.Header{"User-Agent": {userAgent}}
	credential.present(t, header, http.MethodGet, path)
	return builtAnswer{httpAnswer: s.process.send(t, http.MethodGet, path, "", header), userAgent: userAgent}
}

func (s *builtServer) withMe(t *testing.T, credential builtCredential) builtCredential {
	t.Helper()
	answer := s.read(t, credential, "/api/v2/me")
	if answer.status != http.StatusOK {
		t.Fatalf("GET /api/v2/me with %s answered %s, want 200", credential.name, answer)
	}
	if err := json.Unmarshal(answer.body, &credential.me); err != nil || credential.me == nil {
		t.Fatalf("GET /api/v2/me with %s answered %s, which is no JSON object (%v)", credential.name, answer.body, err)
	}
	return credential
}

func bearerCredential(name, token string) builtCredential {
	return builtCredential{name: name, present: func(_ *testing.T, header http.Header, _, _ string) {
		header.Set("Authorization", "Bearer "+token)
	}}
}

func (s *builtServer) brokerCredential(name, token string, answer ciphertoken.Introspection) builtCredential {
	s.broker.Says(token, answer)
	return builtCredential{name: name, present: func(t *testing.T, header http.Header, method, path string) {
		t.Helper()
		target, _, _ := strings.Cut(path, "?")
		signed := s.holder.Signed(t, method, builtServerOrigin+target, token)
		header.Set("Authorization", signed.Header.Get("Authorization"))
		header.Set("DPoP", signed.Header.Get("DPoP"))
	}}
}

func (p *dispatchProcess) personalToken(t *testing.T, login string) string {
	t.Helper()
	answer := p.send(t, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"lists-built","scopes":["person"]}`, asUser(login))
	var minted struct {
		Token string `json:"token"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &minted) != nil || minted.Token == "" {
		t.Fatalf("mint %s's personal token: %s, want 201 with the token", login, answer)
	}
	return minted.Token
}

func (s *builtServer) statements(t *testing.T, answer builtAnswer) (int64, string) {
	t.Helper()
	marks := []string{`msg="` + accesslog.Message + `"`, " user_agent=" + answer.userAgent + " "}
	line := testwait.Until(t, "the access-log line of the request "+answer.userAgent, func() (withOutput[string], bool) {
		if lines := s.process.logLines(marks...); len(lines) > 0 {
			return readWith(lines[0], s.process.Output), true
		}
		return readWith("no line holds "+strings.Join(marks, " and "), s.process.Output), false
	}).read
	line = strings.TrimSpace(line)
	return accesslogtest.Timings(t, line)[1], line
}

func requireCallersApart(t *testing.T, credentials ...builtCredential) {
	t.Helper()
	for index, one := range credentials {
		for _, other := range credentials[index+1:] {
			if reflect.DeepEqual(one.me, other.me) {
				t.Fatalf("GET /api/v2/me answers %s and %s alike, %v: their headers could not be told apart", one.name, other.name, one.me)
			}
		}
	}
}

// TestEachAnswerNamesItsCallerOnABuiltServer holds c-identity (dispatch://INFRA-7293, R2) on the
// server this tree builds. The read the command lines make first, GET /api/v1/issues/{key}, is
// sent once with each of three credentials - a person's personal token, the deployment's shared
// token and a broker token with a cut - and each answer's Dispatch-Caller, an RFC 9651
// Dictionary, holds GET /api/v2/me's identity and cut for the same credential, member by member
// (callerheadertest.Difference): the caller's identity and, for the token with a cut, its effective
// cut. The three name three different callers, so a header naming another's fails.
//
// Then one issue's comment list is read twice with no change between, first with alice's
// personal token and then with bob's. The second is answered from the answer the server kept
// (api/list_answers.go), which this test reads off the process itself: the two access-log lines'
// db_calls, since the kept answer is written once the list's validator is read and reads no
// comment, so the second read sends fewer statements than the first, which built the list. The
// base build exposes no count of kept answers, so the line is the fact read. Each answer names
// its own reader, and the second does not name alice, whose me differs from bob's: a header kept
// with the list's bytes would.
func TestEachAnswerNamesItsCallerOnABuiltServer(t *testing.T) {
	t.Parallel()
	server := startBuiltServer(t)
	const project = "CALL"
	server.process.createProject(t, project, "The caller header")
	issue, _ := server.process.createIssueIn(t, project, "The issue each credential reads", "# Spec\n\nThe read a command line makes first.\n")
	for _, ordinal := range []string{"first", "second", "third"} {
		body := "The " + ordinal + " comment. " + strings.Repeat("It says what the issue's readers keep reading again. ", 8)
		server.process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", fmt.Sprintf(`{"body":%q}`, body), http.StatusCreated)
	}
	cut := time.Now().UTC().Truncate(time.Microsecond)
	cutAnswer := ciphertokentest.NarrowedAnswers(t, server.holder.JKT(), "ses_lists_built", time.Now().Add(time.Hour).Unix())["machine-login-with-a-cut"]
	if cutAnswer.AsOf == "" {
		t.Fatal("the golden machine-login-with-a-cut answer names no cut")
	}
	cutAnswer.AsOf = cut.Format(time.RFC3339Nano)

	alice := server.withMe(t, bearerCredential("alice's personal token", server.process.personalToken(t, dispatchTestLogin)))
	credentials := []builtCredential{
		alice,
		server.withMe(t, bearerCredential("the shared token", dispatchTestAgentToken)),
		server.withMe(t, server.brokerCredential("a broker token with a cut", "lists-built-cut-token", cutAnswer)),
	}
	if credentials[2].me["cut"] == nil {
		t.Fatalf("GET /api/v2/me with %s answered %v, which names no cut: the header's cut would be held to nothing", credentials[2].name, credentials[2].me)
	}
	requireCallersApart(t, credentials...)
	for _, credential := range credentials {
		answer := server.read(t, credential, "/api/v1/issues/"+issue)
		if answer.status != http.StatusOK {
			t.Errorf("GET /api/v1/issues/%s with %s answered %s, want 200", issue, credential.name, answer)
		}
		if problem := callerheadertest.Difference(answer.header.Values(callerheadertest.Header), credential.me); problem != "" {
			t.Errorf("GET /api/v1/issues/%s with %s: %s", issue, credential.name, problem)
		}
	}

	bob := server.withMe(t, bearerCredential("bob's personal token", server.process.personalToken(t, "bob")))
	readers := []builtCredential{alice, bob}
	requireCallersApart(t, readers...)
	path := "/api/v1/issues/" + issue + "/comments"
	first := server.read(t, alice, path)
	second := server.read(t, bob, path)
	for index, answer := range []builtAnswer{first, second} {
		if answer.status != http.StatusOK {
			t.Fatalf("GET %s with %s answered %s, want 200", path, readers[index].name, answer)
		}
	}
	if string(first.body) != string(second.body) || first.header.Get("ETag") == "" || first.header.Get("ETag") != second.header.Get("ETag") {
		t.Fatalf("the two reads of one list with no change between answered %s under %q and %s under %q, want one answer under one ETag",
			first.body, first.header.Get("ETag"), second.body, second.header.Get("ETag"))
	}
	built, builtLine := server.statements(t, first)
	kept, keptLine := server.statements(t, second)
	t.Logf("GET %s sent %d statements with %s, which built the list, and %d with %s; their access-log lines:\n%s\n%s",
		path, built, alice.name, kept, bob.name, builtLine, keptLine)
	if kept >= built {
		t.Fatalf("the second read sent %d statements and the first, which built the list, %d: the second was not answered from the kept answer", kept, built)
	}
	for index, answer := range []builtAnswer{first, second} {
		if problem := callerheadertest.Difference(answer.header.Values(callerheadertest.Header), readers[index].me); problem != "" {
			t.Errorf("the read of the comment list with %s (sending %d statements): %s", readers[index].name, []int64{built, kept}[index], problem)
		}
	}
}
