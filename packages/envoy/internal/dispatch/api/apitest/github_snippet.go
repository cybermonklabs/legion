//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

const (
	SnippetRepository = "acme/widgets"
	SnippetBranchHead = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	SnippetCommit     = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	SnippetSlashHead  = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	SnippetTagHead    = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
)

const snippetQuery = "POST /graphql"

func SnippetLines(count int) string {
	var text strings.Builder
	for line := 1; line <= count; line++ {
		fmt.Fprintf(&text, "line %d\n", line)
	}
	return text.String()
}

type SnippetGitHub struct {
	Mu       sync.Mutex
	Branches map[string]string
	Files    map[string]string
	Oversize map[string]bool
	Gone     map[string]bool
	Failing  bool
	Private  bool
	Requests []string
	Hold     chan struct{}
	// installedOn is the one repository the App is installed on; empty is every repository.
	InstalledOn string
}

func (g *SnippetGitHub) Sent() int {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	return len(g.Requests)
}

func (g *SnippetGitHub) Since(sent int) []string {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	return slices.Clone(g.Requests[sent:])
}

func (g *SnippetGitHub) Queries(sent int) int {
	count := 0
	for _, request := range g.Since(sent) {
		if request == snippetQuery {
			count++
		}
	}
	return count
}

func (g *SnippetGitHub) CommitOf(repository, ref string) string {
	if commit, named := g.Branches[repository+"@"+ref]; named {
		return commit
	}
	for key := range g.Files {
		if strings.HasPrefix(key, repository+"@"+ref+":") {
			return ref
		}
	}
	return ""
}

func (g *SnippetGitHub) Serve(t *testing.T) http.Handler {
	answer := func(w http.ResponseWriter, status int, body any) {
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode GitHub's answer: %v", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if g.InstalledOn != "" && r.PathValue("owner")+"/"+r.PathValue("repo") != g.InstalledOn {
			answer(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		answer(w, http.StatusOK, map[string]any{"id": 77, "app_slug": "dispatch-test", "permissions": map[string]string{"contents": "read"}})
	})
	mux.HandleFunc("POST /app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusCreated, map[string]any{"token": "ghs_snippet", "expires_at": time.Now().Add(PastTheRun).Format(time.RFC3339)})
	})
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !strings.HasPrefix(request.Query, "query GitHubSnippet(") {
			t.Errorf("GitHub was sent a GraphQL request that is no snippet's read: %q (%v)", request.Query, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		g.Mu.Lock()
		hold := g.Hold
		g.Mu.Unlock()
		if hold != nil {
			<-hold
		}
		repository := request.Variables["owner"] + "/" + request.Variables["name"]
		g.Mu.Lock()
		failing, gone, visibility := g.Failing, g.Gone[repository], "PUBLIC"
		if g.Private {
			visibility = "PRIVATE"
		}
		g.Mu.Unlock()
		switch {
		case failing:
			answer(w, http.StatusBadGateway, map[string]string{"message": "Server Error"})
			return
		case gone:
			answer(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": nil}, "errors": []any{map[string]any{
				"type": "NOT_FOUND", "path": []string{"repository"},
				"message": fmt.Sprintf("Could not resolve to a Repository with the name '%s'.", repository),
			}}})
			return
		}
		found := map[string]any{"databaseId": int64(3130), "visibility": visibility}
		var notFound []any
		g.Mu.Lock()
		for index := 0; ; index++ {
			alias := "c" + strconv.Itoa(index)
			ref, more := request.Variables["e"+strconv.Itoa(index)]
			if !more {
				break
			}
			path := request.Variables["p"+strconv.Itoa(index)]
			commit := g.CommitOf(repository, ref)
			if commit == "" {
				found[alias] = nil
				continue
			}
			key := repository + "@" + commit + ":" + path
			content, held := g.Files[key]
			var file any
			switch {
			case g.Oversize[key]:
				file = map[string]any{"object": map[string]any{"byteSize": notes.MaxFileSize + 1, "isBinary": false, "isTruncated": false, "text": nil}}
			case held:
				file = map[string]any{"object": map[string]any{"byteSize": len(content), "isBinary": false, "isTruncated": false, "text": content}}
			default:
				notFound = append(notFound, map[string]any{
					"type": "NOT_FOUND", "path": []string{"repository", alias, "file"},
					"message": fmt.Sprintf("Could not resolve file for path '%s'.", path),
				})
			}
			found[alias] = map[string]any{"oid": commit, "file": file}
		}
		g.Mu.Unlock()
		body := map[string]any{"data": map[string]any{"repository": found}}
		if len(notFound) > 0 {
			body["errors"] = notFound
		}
		answer(w, http.StatusOK, body)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	return mux
}

func SnippetTarget(repository, ref, path string, from, to int) string {
	query := url.Values{"blob": {ref + "/" + path}, "from": {strconv.Itoa(from)}}
	if to != 0 {
		query.Set("to", strconv.Itoa(to))
	}
	return "/api/v2/repositories/" + repository + "/snippet?" + query.Encode()
}

func SnippetsTarget(repository, ref, path string, from, to int) string {
	_, query, _ := strings.Cut(SnippetTarget(repository, ref, path, from, to), "?")
	return "/api/v2/snippets?repo=" + url.QueryEscape(repository) + "&" + query
}
