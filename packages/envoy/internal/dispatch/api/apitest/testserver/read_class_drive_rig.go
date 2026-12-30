//go:build testhooks

package testserver

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type DriveGitHub struct {
	Mu                sync.Mutex
	pulls             func(repo, sha string) string
	compare           func(base, head string) string
	InstallationReads map[string]bool
}

func (g *DriveGitHub) answersPulls(body func(repo, sha string) string) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.pulls = body
}

func (g *DriveGitHub) answersCompare(status func(base, head string) string) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.compare = status
}

func (g *DriveGitHub) Serve(t *testing.T) string {
	t.Helper()
	const architectureRepo = "legion/arch"
	architecture := (&apitest.FakeGitHubApp{
		Installations: map[string]string{architectureRepo: "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{architectureRepo: {Commit: apitest.ShaArch, Files: apitest.ArchFiles()}},
	}).Handler(t)
	installed := map[string]bool{architectureRepo: true, apitest.DriveWindowRepo: true}
	for i := range apitest.V1SampleSize {
		owner, repo := apitest.DriveRepository(i)
		installed[owner+"/"+repo] = true
	}
	repoOf := func(r *http.Request) string { return r.PathValue("owner") + "/" + r.PathValue("repo") }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		g.Mu.Lock()
		if g.InstallationReads != nil {
			g.InstallationReads[repoOf(r)] = true
		}
		g.Mu.Unlock()
		if !installed[repoOf(r)] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.ParseForm() != nil || r.PostForm.Get("client_id") != apitest.DriveAppClientID || r.PostForm.Get("client_secret") != apitest.DriveAppClientSecret ||
			r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("refresh_token") != apitest.DriveRefreshToken {
			fmt.Fprint(w, `{"error":"bad_refresh_token"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"replaced-rotated-access-token-not-a-secret","expires_in":28800,`+
			`"refresh_token":"replaced-rotated-refresh-token-not-a-secret","refresh_token_expires_in":15897600,"scope":"","token_type":"bearer"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if !installed[repoOf(r)] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(repoOf(r)), repoOf(r))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if repoOf(r) == architectureRepo {
			architecture.ServeHTTP(w, r)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("ref"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/", architecture.ServeHTTP)
	mux.HandleFunc("GET /repos/"+apitest.DriveWindowRepo+"/actions/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		g.Mu.Lock()
		answer := g.pulls
		g.Mu.Unlock()
		if answer == nil {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, answer(repoOf(r), r.PathValue("sha")))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		g.Mu.Lock()
		status := g.compare
		g.Mu.Unlock()
		answer := "diverged"
		if status != nil {
			answer = status(base, head)
		}
		fmt.Fprintf(w, `{"status":%q}`, answer)
	})
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !strings.HasPrefix(request.Query, "query GitHubSnippet(") {
			http.NotFound(w, r)
			return
		}
		repository := request.Variables["owner"] + "/" + request.Variables["name"]
		found := map[string]any{"databaseId": int64(3130), "visibility": "PUBLIC"}
		for index := 0; ; index++ {
			ref, more := request.Variables["e"+strconv.Itoa(index)]
			if !more {
				break
			}
			var commit any
			if repository == apitest.DriveRepo && ref == apitest.ShaOne && request.Variables["p"+strconv.Itoa(index)] == apitest.DriveSnippetPath {
				commit = map[string]any{"oid": apitest.ShaOne, "file": map[string]any{"object": map[string]any{
					"byteSize": len(apitest.DriveSnippetText), "isBinary": false, "isTruncated": false, "text": apitest.DriveSnippetText,
				}}}
			}
			found["c"+strconv.Itoa(index)] = commit
		}
		core.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": found}})
	})
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

func DriveListener(t *testing.T, sessionsJSON string, interests map[string][]string) string {
	t.Helper()
	var sent sync.Mutex
	sends := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subject := r.URL.Query().Get("subject")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			var rows []map[string]json.RawMessage
			if err := json.Unmarshal([]byte(sessionsJSON), &rows); err != nil {
				t.Errorf("decode the drive's sessions: %v", err)
			}
			if ids := r.URL.Query().Get("ids"); ids != "" {
				asked := strings.Split(ids, ",")
				rows = slices.DeleteFunc(rows, func(row map[string]json.RawMessage) bool {
					return !slices.Contains(asked, strings.Trim(string(row["session_id"]), `"`))
				})
			}
			core.WriteJSON(w, http.StatusOK, rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			apitest.WriteSessionRecord(t, w, sessionsJSON, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/interests/":
			rows := make([]map[string]any, 0, len(interests))
			for _, session := range slices.Sorted(maps.Keys(interests)) {
				topics := interests[session]
				if subject != "" {
					if topics = apitest.ListenerTopicsMatching(topics, subject); len(topics) == 0 {
						continue
					}
				}
				rows = append(rows, map[string]any{"session_id": session, "topics": topics, "updated_at": 1700000000000})
			}
			core.WriteJSON(w, http.StatusOK, rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/interests/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/interests/")
			topics, ok := interests[session]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if subject != "" {
				topics = apitest.ListenerTopicsMatching(topics, subject)
			}
			core.WriteJSON(w, http.StatusOK, map[string]any{"session_id": session, "topics": topics, "updated_at": 1700000000000})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode a send to the drive's listener: %v", err)
			}
			sent.Lock()
			sends++
			envelope := sends
			sent.Unlock()
			fmt.Fprintf(w, `{"event_id":"envelope-%d","recipient":%q,"state":"connected"}`, envelope, request.TargetSession)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"the drive's listener serves no ` + r.Method + ` ` + r.URL.Path + `"}`))
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}
