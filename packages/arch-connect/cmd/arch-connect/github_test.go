package main

import (
	"strings"
	"testing"
)

func TestGitHubEventsFromRegisteredHandler(t *testing.T) {
	w := fixture(t, "", `
import "net/http"
func delivery(event string) { switch event {case "push": println("p");case "pull_request": println("pr")} }
func hook(w http.ResponseWriter, r *http.Request) {
 if r.Method != http.MethodPost { return }
 if r.URL.Path == "ignore" {return}
 delivery(r.Header.Get("X-GitHub-Event"))
}
func register(m *http.ServeMux) { m.HandleFunc("/webhook/github", hook) }
`)
	rows := w.github(w.routes())
	if len(rows) != 1 || rows[0].Name != "POST /webhook/github" || !strings.Contains(rows[0].Join.Detail, "pull_request, push") || strings.Contains(rows[0].Join.Detail, "ignore") {
		t.Fatalf("unexpected webhook rows: %+v", rows)
	}
	if v := rows[0].Via; len(v) != 1 || v[0].Medium != "http" || v[0].Role != "serve" || v[0].Name != rows[0].Name || !v[0].Waits || !strings.HasPrefix(v[0].How, rows[0].Join.Detail+"; ") {
		t.Errorf("GitHub waits for the answer to its delivery, on the serving end's via: %+v", rows[0].Via)
	}
	ends, ok := rows[0].To.([]end)
	if !ok || len(ends) != 1 || !strings.Contains(ends[0].Symbol, "hook") {
		t.Fatalf("wrong webhook handler: %+v", rows[0])
	}
}

// One closure serves both elements of a route table and passes the element's Route field on; the
// handler's own closure captures that value, as the intake receiver's refuse does. Only
// the branch for the GitHub element checks GitHub's signature, so only the GitHub route is a
// GitHub webhook receiver, and the method test that every path to the check passes makes it POST.
// GitHub waits for the status of each delivery: the how names each 200 the handler answers a POST
// with (fixture.go:44 and :45), not the 200 it answers any other method with (fixture.go:34).
func TestHTTPGitHubWebhookRouteThatChecksTheSignature(t *testing.T) {
	w := fixture(t, "", `
import "net/http"
type kind string
const (
	gitHub kind = "github"
	slack  kind = "slack"
)
type entry struct {
	Path  string
	Route kind
}
func table() []entry { return []entry{{Path: "/webhook/github", Route: gitHub}, {Path: "/webhook/slack", Route: slack}} }
func verifyGitHub(body []byte, signature string) bool { return len(body) > 0 && signature != "" }
func verifySlack(body []byte, signature string) bool { return len(body) > 0 && signature != "" }
type Receiver struct{}
func (r *Receiver) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, route := range table() {
		mux.HandleFunc(route.Path, func(w http.ResponseWriter, request *http.Request) {
			r.answer(w, request, route.Route)
		})
	}
	return mux
}
func (r *Receiver) answer(w http.ResponseWriter, request *http.Request, route kind) {
	refuse := func(reason string) { println(reason, string(route)) }
	sender := request.Header.Get("X-GitHub-Delivery")
	if route == slack {
		sender = ""
	}
	if request.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		refuse("method"); w.WriteHeader(http.StatusOK); return
	}
	var body []byte
	if route == gitHub {
		if !verifyGitHub(body, request.Header.Get("X-Hub-Signature-256")) {
			refuse("signature"); return
		}
	} else if !verifySlack(body, request.Header.Get("X-Slack-Signature")) {
		return
	}
	if sender == "ping" { w.WriteHeader(http.StatusOK); return }; println(sender, request.Header.Get("X-GitHub-Event"))
	w.WriteHeader(http.StatusOK)
}
`)
	rows := w.github(w.routes())
	if len(rows) != 1 {
		t.Fatalf("only the route whose table element is GitHub's checks GitHub's signature: %+v", rows)
	}
	if rows[0].Name != "POST /webhook/github" {
		t.Errorf("the route is POST, because every path to the check passes the method test: %+v", rows[0])
	}
	ends, ok := rows[0].To.([]end)
	if !ok || len(ends) != 1 || !strings.HasSuffix(ends[0].Symbol, "Handler$1") {
		t.Errorf("the row ends at the registered closure: %+v", rows[0])
	}
	if v := rows[0].Via; len(v) != 1 || v[0].Medium != "http" || v[0].Role != "serve" || !v[0].Waits || !strings.Contains(v[0].How, "records the HTTP status the handler answers") || !strings.Contains(v[0].How, "the handler answers 200 at fixture.go:44, fixture.go:45") || strings.Contains(v[0].How, "fixture.go:34") {
		t.Errorf("GitHub waits for the status the handler answers: %+v", rows[0].Via)
	}
	for _, want := range []string{"X-Hub-Signature-256 to example.org/fixture.verifyGitHub at fixture.go:38", "Route = \"github\"", "tested at fixture.go:32"} {
		if !strings.Contains(rows[0].Join.Detail, want) {
			t.Errorf("the join says %q: %s", want, rows[0].Join.Detail)
		}
	}
}
