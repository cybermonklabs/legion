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

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/callerheadertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func (p *dispatchProcess) personalToken(t *testing.T, login string, scopes ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": "lists-built", "scopes": scopes})
	if err != nil {
		t.Fatalf("encode %s's token request: %v", login, err)
	}
	answer := p.send(t, http.MethodPost, "/api/v1/me/agent-tokens", string(body), asUser(login))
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
	text, member := " user_agent="+answer.userAgent+" ", `"user_agent":"`+answer.userAgent+`"`
	line := testwait.Until(t, "the access-log line of the request "+answer.userAgent, func() (withOutput[string], bool) {
		for _, line := range accesslogtest.Lines(s.process.Output.String()) {
			if strings.Contains(line, text) || strings.Contains(line, member) {
				return readWith(line, s.process.Output), true
			}
		}
		return readWith("no access line names it", s.process.Output), false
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

	alice := server.withMe(t, bearerCredential("alice's personal token", server.process.personalToken(t, dispatchTestLogin, "person")))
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

	bob := server.withMe(t, bearerCredential("bob's personal token", server.process.personalToken(t, "bob", "person")))
	approver := server.withMe(t, bearerCredential("alice's approving token", server.process.personalToken(t, dispatchTestLogin, "person", "approve")))
	readers := []builtCredential{alice, bob, approver}
	requireCallersApart(t, readers...)
	path := "/api/v1/issues/" + issue + "/comments"
	var first *builtAnswer
	var built [2]int64
	for _, index := range []int{0, 1, 2, 0, 1, 2} {
		reader := readers[index]
		answer := server.read(t, reader, path)
		if answer.status != http.StatusOK {
			t.Fatalf("GET %s with %s answered %s, want 200", path, reader.name, answer)
		}
		if first == nil {
			first = &answer
		}
		if string(first.body) != string(answer.body) || answer.header.Get("ETag") == "" {
			t.Fatalf("GET %s with %s answered %s under %q, want the unchanged list and a validator",
				path, reader.name, answer.body, answer.header.Get("ETag"))
		}
		statements, line := server.statements(t, answer)
		t.Logf("GET %s with %s sent %d statements: %s", path, reader.name, statements, line)
		owner := index % 2
		if built[owner] == 0 {
			built[owner] = statements
		} else if statements >= built[owner] {
			t.Fatalf("GET %s with %s sent %d statements after the reader's first read sent %d: the repeat was not answered from the kept answer",
				path, reader.name, statements, built[owner])
		}
		if problem := callerheadertest.Difference(answer.header.Values(callerheadertest.Header), reader.me); problem != "" {
			t.Errorf("the read of the comment list with %s (sending %d statements): %s", reader.name, statements, problem)
		}
	}
}
