package ciphertokentest_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// The stub broker answers GET /v1/project-repositories as the broker does an edge listener: the
// repositories the test gave a project, [] for a project given none, 403 PROJECT_NOT_LISTED for a
// project it was given nothing of, and the refusal the test asks for in place of every answer until
// the test lifts it. A read is no introspection, so the introspection count stays where it was.
func TestTheStubBrokerAnswersTheProjectRepositoriesItIsGiven(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	broker.Repositories("PRIV", "acme/pub", "acme/two")
	broker.Repositories("EMPTY")

	type answer struct {
		status       int
		project      string
		repositories []string
		code         string
	}
	read := func(project string) answer {
		t.Helper()
		response, err := broker.Server.Client().Get(broker.Server.URL + ciphertokentest.ProjectRepositoriesPath + "?project=" + url.QueryEscape(project))
		if err != nil {
			t.Fatalf("read the repositories of %s: %v", project, err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read the answer for %s: %v", project, err)
		}
		var decoded struct {
			Project      string    `json:"project"`
			Repositories *[]string `json:"repositories"`
			Code         string    `json:"code"`
		}
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("decode the answer for %s %q: %v", project, body, err)
		}
		got := answer{status: response.StatusCode, project: decoded.Project, code: decoded.Code}
		if decoded.Repositories != nil {
			got.repositories = *decoded.Repositories
			if got.repositories == nil {
				t.Fatalf("the answer for %s names repositories null, want a list: %s", project, body)
			}
		}
		return got
	}
	equal := func(a, b answer) bool {
		return a.status == b.status && a.project == b.project && a.code == b.code &&
			(a.repositories == nil) == (b.repositories == nil) && slices.Equal(a.repositories, b.repositories)
	}

	for _, row := range []struct {
		project string
		want    answer
	}{
		{"PRIV", answer{status: http.StatusOK, project: "PRIV", repositories: []string{"acme/pub", "acme/two"}}},
		{"EMPTY", answer{status: http.StatusOK, project: "EMPTY", repositories: []string{}}},
		{"OTHER", answer{status: http.StatusForbidden, code: "PROJECT_NOT_LISTED"}},
	} {
		if got := read(row.project); !equal(got, row.want) {
			t.Errorf("the read of %s answered %+v, want %+v", row.project, got, row.want)
		}
	}

	broker.RefusesRepositories(http.StatusServiceUnavailable, "REPOSITORIES_UNKNOWN")
	for _, project := range []string{"PRIV", "OTHER"} {
		if got, want := read(project), (answer{status: http.StatusServiceUnavailable, code: "REPOSITORIES_UNKNOWN"}); !equal(got, want) {
			t.Errorf("with the refusal asked for, the read of %s answered %+v, want %+v", project, got, want)
		}
	}
	broker.RefusesRepositories(0, "")
	broker.Repositories("PRIV", "acme/pub")
	if got, want := read("PRIV"), (answer{status: http.StatusOK, project: "PRIV", repositories: []string{"acme/pub"}}); !equal(got, want) {
		t.Errorf("with the refusal lifted and PRIV given again, its read answered %+v, want %+v", got, want)
	}
	if count := broker.Count(); count != 0 {
		t.Errorf("the repository reads counted %d introspections, want 0", count)
	}
}

// The trade broker answers its introspection route as the broker answers a listener: a token it
// minted at a real client's trade is answered active, for the session that trade named and bound
// to the thumbprint of the client's key, which is the answer its Go Introspect gives; a token it
// never minted is answered inactive. It keeps each answer the route gave, in order (Presented),
// and a trade adds none.
func TestTheTradeBrokerAnswersItsIntrospectionRouteWithEachBinding(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewTradeBroker(t, clock.Real())
	pod := filepath.Join(t.TempDir(), "pod-token")
	if err := os.WriteFile(pod, []byte("pod-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const session = "ses_introspected"
	brokerHTTP := cipherclient.HTTPClient()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	testcleanup.Add(t, transport.CloseIdleConnections)
	brokerHTTP.Transport = transport
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.Server.URL), Key: key, Subject: cipherclient.NewProjectedToken(pod), Session: session,
		NoLauncherCredential: true, HTTP: brokerHTTP,
	})
	if err != nil {
		t.Fatal(err)
	}
	token, err := client.Token(t.Context())
	if err != nil {
		t.Fatalf("trade for %s: %v", session, err)
	}
	if presented := broker.Presented(); len(presented) != 0 {
		t.Fatalf("the trade is kept as %d introspections, want none", len(presented))
	}

	introspect := func(raw string) ciphertoken.Introspection {
		t.Helper()
		response, err := broker.Server.Client().PostForm(broker.Server.URL+ciphertoken.IntrospectPath, url.Values{"token": {raw}})
		if err != nil {
			t.Fatalf("introspect over HTTP: %v", err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("the introspection answered %d %q (%v), want 200", response.StatusCode, body, err)
		}
		var answer ciphertoken.Introspection
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("decode the introspection %q: %v", body, err)
		}
		return answer
	}
	minted := introspect(token.AccessToken)
	inProcess, err := broker.Introspect(t.Context(), token.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if !minted.Active || minted.Session != session || minted.Thumbprint != ciphertokentest.NewCallerWith(t, key).JKT() || !reflect.DeepEqual(minted, inProcess) {
		t.Fatalf("the route answered %+v for the minted token, want it active for %s, bound to the client's key, as Introspect answers %+v", minted, session, inProcess)
	}
	unknown := introspect("a token the broker never minted")
	if unknown.Active {
		t.Fatalf("the route answered %+v for a token the broker never minted, want it inactive", unknown)
	}
	if presented := broker.Presented(); len(presented) != 2 || !reflect.DeepEqual(presented, []ciphertoken.Introspection{minted, unknown}) {
		t.Fatalf("the broker kept %+v, want the two answers in order", presented)
	}
}
