//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLiveGitHubServesRepositoryRoleHead(t *testing.T) {
	t.Parallel()
	const override = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name, path, want string
		override         bool
	}{
		{name: "proof repository", path: "/repos/" + liveRepo + "/git/ref/heads/main", want: repositoriesGitHubHead},
		{name: "another repository", path: "/repos/other/repo/git/ref/heads/main", want: repositoriesGitHubHead},
		{name: "explicit answer", path: "/repos/" + liveRepo + "/git/ref/heads/main", want: override, override: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &liveGitHub{t: t, base: "main", also: make(map[string]any)}
			if tc.override {
				g.also["/git/ref/heads/main"] = map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": override, "type": "commit"}}
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if w.Code != http.StatusOK {
				t.Fatalf("GET %s = %d %s, want 200", tc.path, w.Code, w.Body.String())
			}
			var answer struct {
				Ref    string `json:"ref"`
				Object struct {
					SHA  string `json:"sha"`
					Type string `json:"type"`
				} `json:"object"`
			}
			if err := json.NewDecoder(w.Body).Decode(&answer); err != nil {
				t.Fatal(err)
			}
			if answer.Ref != "refs/heads/main" || answer.Object.SHA != tc.want || answer.Object.Type != "commit" {
				t.Fatalf("GET %s = %+v, want refs/heads/main at %s", tc.path, answer, tc.want)
			}
		})
	}
}
