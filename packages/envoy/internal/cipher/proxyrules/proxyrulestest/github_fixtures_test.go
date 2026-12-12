package proxyrulestest

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

func TestTheGitHubStandServesCapturedFixturesOnlyToItsApp(t *testing.T) {
	key, _ := githubapptest.Key(t)
	dir := t.TempDir()
	for name, data := range map[string]string{
		"routes.json": `[{"method":"GET","path":"/app/hook/deliveries","query":"cursor=second","file":"second.json"},{"method":"GET","path":"/app/hook/deliveries","file":"first.txt"},{"method":"GET","path":"/repos/acme/proofs/commits/head/check-runs","file":"checks.json"}]`,
		"first.txt":   "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nLink: <https://api.github.com/app/hook/deliveries?cursor=second>; rel=\"next\"\r\n\r\n[{\"id\":1}]",
		"second.json": `[{"id":2}]`,
		"checks.json": `{"total_count":0,"check_runs":[]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fixtures, err := ReadGitHubFixtures(dir)
	if err != nil {
		t.Fatal(err)
	}
	stand := NewGitHubStand(GitHubOptions{AppKey: &key.PublicKey, AppID: "654321", AppSlug: "example-proof", Installations: map[string]int64{"acme": 41}, Fixtures: fixtures})
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(stand.Answer)
	signed, err := githubappjwt.Sign("654321", key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	other, err := githubappjwt.Sign("123456", key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, token string) (int, string, http.Header) {
		req, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		answer, err := clientOf(service).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer answer.Body.Close()
		var body strings.Builder
		if _, err := io.Copy(&body, answer.Body); err != nil {
			t.Fatal(err)
		}
		return answer.StatusCode, body.String(), answer.Header
	}
	status, body, header := call(http.MethodGet, "/app/hook/deliveries", signed)
	if status != http.StatusOK || body != `[{"id":1}]` || !strings.Contains(header.Get("Link"), service.URL()+"/app/hook/deliveries?cursor=second") {
		t.Fatalf("first page = %d %s, Link %s", status, body, header.Get("Link"))
	}
	if status, body, _ := call(http.MethodGet, "/app/hook/deliveries?cursor=second&per_page=100", signed); status != http.StatusOK || body != `[{"id":2}]` {
		t.Fatalf("second page = %d %s", status, body)
	}
	if status, _, _ := call(http.MethodGet, "/app/hook/deliveries", other); status != http.StatusUnauthorized {
		t.Fatalf("other App = %d", status)
	}
	if status, _, _ := call(http.MethodGet, "/repos/acme/proofs/commits/head/check-runs", signed); status != http.StatusUnauthorized {
		t.Fatalf("App JWT on repository fixture = %d", status)
	}
	if status, body, _ := call(http.MethodGet, "/app", signed); status != http.StatusOK || !strings.Contains(body, `"slug":"example-proof"`) {
		t.Fatalf("App identity = %d %s", status, body)
	}
	calls := stand.Calls()
	if len(calls) != 5 || calls[0].AppID != "654321" || calls[0].JWTIssuer != "654321" || calls[2].JWTIssuer != "123456" || calls[2].AppID != "" {
		t.Fatalf("identities = %+v", calls)
	}
	encoded, err := json.Marshal(calls)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), signed) || strings.Contains(string(encoded), other) || strings.Contains(string(encoded), "Authorization") {
		t.Fatal("call records disclosed credentials")
	}
	calls[0].AppID = "changed"
	if stand.Calls()[0].AppID != "654321" {
		t.Fatal("call records alias the stand's memory")
	}
}

func TestTheGitHubFixtureDirectoryRefusesBrokenRoutes(t *testing.T) {
	for _, data := range []string{`{}`, `[{"method":"GET","path":"/x","file":"missing"}]`, `[{"method":"GET","path":"/x","file":"body.json","typo":true}]`, `[{"method":"GET","path":"relative","file":"body.json"}]`} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "routes.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "body.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadGitHubFixtures(dir); err == nil {
			t.Fatalf("accepted broken routes %s", data)
		}
	}
}
