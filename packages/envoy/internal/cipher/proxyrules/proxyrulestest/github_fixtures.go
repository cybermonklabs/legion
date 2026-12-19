package proxyrulestest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// GitHubFixture is one captured response in a directory's routes.json. File is a JSON body
// (status 200 unless Status says otherwise) or a complete HTTP response captured with gh api -i.
// Relative files are resolved from the directory; absolute files let a driver reuse captures
// without copying them. Query names the parameters this route requires, allowing other parameters.
// Routes are tried in order, so cursor/page-specific rows precede a row with no query.
// Headers override captured headers; Link origins naming api.github.com are rebased to the stand.
// Every fixture still needs a credential of this stand: its App JWT under /app, or an installation
// token it minted elsewhere. A fixture never echoes the request's credential.
type GitHubFixture struct {
	Method  string      `json:"method"`
	Path    string      `json:"path"`
	Query   string      `json:"query,omitempty"`
	File    string      `json:"file"`
	Status  int         `json:"status,omitempty"`
	Headers http.Header `json:"headers,omitempty"`

	query  url.Values
	body   []byte
	header http.Header
	status int
}

// ReadGitHubFixtures loads and checks the directory before a stand starts. An empty directory
// name enables no fixtures. A missing or malformed capture refuses startup rather than answering
// a successful empty page while the processor silently misses data.
func ReadGitHubFixtures(dir string) ([]GitHubFixture, error) {
	if dir == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, "routes.json"))
	if err != nil {
		return nil, fmt.Errorf("GitHub fixtures: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var fixtures []GitHubFixture
	if err := decoder.Decode(&fixtures); err != nil {
		return nil, fmt.Errorf("GitHub fixtures routes.json: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("GitHub fixtures routes.json: want one JSON array")
	}
	if len(fixtures) == 0 {
		return nil, fmt.Errorf("GitHub fixtures routes.json names no route")
	}
	for i := range fixtures {
		f := &fixtures[i]
		if f.Method == "" || strings.ToUpper(f.Method) != f.Method || !strings.HasPrefix(f.Path, "/") || strings.ContainsAny(f.Path, "?#") || f.File == "" {
			return nil, fmt.Errorf("GitHub fixtures route %d needs a method, absolute request path and file", i+1)
		}
		f.query, err = url.ParseQuery(f.Query)
		if err != nil {
			return nil, fmt.Errorf("GitHub fixtures route %d: invalid query", i+1)
		}
		path := f.File
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("GitHub fixtures route %d: %w", i+1, err)
		}
		f.status, f.header, f.body = http.StatusOK, http.Header{"Content-Type": {"application/json"}}, data
		if bytes.HasPrefix(data, []byte("HTTP/")) {
			response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(data)), nil)
			if err != nil {
				return nil, fmt.Errorf("GitHub fixtures route %d HTTP response: %w", i+1, err)
			}
			f.status, f.header = response.StatusCode, response.Header
			f.body, err = io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				return nil, fmt.Errorf("GitHub fixtures route %d body: %w", i+1, err)
			}
		} else if !json.Valid(data) {
			return nil, fmt.Errorf("GitHub fixtures route %d is neither JSON nor an HTTP response", i+1)
		}
		if f.Status != 0 {
			f.status = f.Status
		}
		if f.status < 200 || f.status > 599 {
			return nil, fmt.Errorf("GitHub fixtures route %d has invalid status %d", i+1, f.status)
		}
		for key, values := range f.Headers {
			f.header[http.CanonicalHeaderKey(key)] = values
		}
		// net/http frames the stored body itself. The capture's wire encoding, content length
		// and connection lifetime do not describe this new response.
		for _, key := range []string{"Content-Length", "Transfer-Encoding", "Connection", "Content-Encoding"} {
			f.header.Del(key)
		}
	}
	return fixtures, nil
}

func (f GitHubFixture) matches(seen Request) bool {
	if f.Method != seen.Method || f.Path != seen.Path {
		return false
	}
	query, err := url.ParseQuery(seen.Query)
	if err != nil {
		return false
	}
	for key, values := range f.query {
		if strings.Join(query[key], "\x00") != strings.Join(values, "\x00") {
			return false
		}
	}
	return true
}

func (g *GitHubStand) answerFixture(w http.ResponseWriter, r *http.Request, seen Request, f GitHubFixture, appAuthenticated bool) {
	credential := githubCredential(seen)
	if seen.Path == "/app" || strings.HasPrefix(seen.Path, "/app/") {
		if !appAuthenticated {
			githubBadCredentials(w)
			return
		}
	} else {
		scope, minted := g.scopeOf(credential)
		if !minted {
			githubBadCredentials(w)
			return
		}
		if parts := strings.Split(strings.TrimPrefix(seen.Path, "/repos/"), "/"); strings.HasPrefix(seen.Path, "/repos/") && len(parts) >= 2 && !scope.reaches(parts[0], parts[1]) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
	}
	for name, values := range f.header {
		w.Header()[name] = append([]string(nil), values...)
	}
	if link := w.Header().Get("Link"); link != "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		w.Header().Set("Link", strings.ReplaceAll(link, "https://api.github.com", scheme+"://"+seen.Host))
	}
	w.WriteHeader(f.status)
	if seen.Method != http.MethodHead {
		_, _ = w.Write(f.body)
	}
}

func githubBadCredentials(w http.ResponseWriter) {
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
}
