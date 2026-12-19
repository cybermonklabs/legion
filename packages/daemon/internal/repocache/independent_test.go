package repocache

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// independent is POST /v1/independent of commits, presenting bearer when it is not empty: the
// status and the heads it answers.
func (c *running) independent(t *testing.T, bearer string, commits ...string) (int, []string, string) {
	t.Helper()
	body, err := json.Marshal(map[string][]string{"commits": commits})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, c.url+"/v1/independent", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := c.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Heads []string `json:"heads"`
	}
	if response.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatalf("POST /v1/independent answered %q: %v", raw, err)
		}
	}
	return response.StatusCode, answer.Heads, string(raw)
}

// POST /v1/independent answers the commits of those asked that no other asked commit reaches, as
// `git merge-base --independent` gives them: of three commits in a line, the newest alone. It needs
// the cache's token, as /tar does, and names a commit the cache does not hold. Control: two
// commits neither of which reaches the other are both heads, so the route answers more than the
// newest commit asked.
func TestIndependentHeads(t *testing.T) {
	remote := newRemote(t)
	first := git(t, remote, "rev-parse", "main")
	second := advance(t, remote, "second")
	third := advance(t, remote, "third")
	side := mergeSide(t, remote, first)
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)

	status, heads, body := c.independent(t, c.bearer(t), first, second, third)
	if want := strings.Fields(git(t, remote, "merge-base", "--independent", first, second, third)); status != http.StatusOK || !slices.Equal(heads, want) || !slices.Equal(want, []string{third}) {
		t.Errorf("POST /v1/independent of a line of three answered %d %q (%s), want git's %q, the newest alone", status, heads, body, want)
	}
	status, heads, body = c.independent(t, c.bearer(t), side, third)
	want := strings.Fields(git(t, remote, "merge-base", "--independent", side, third))
	if status != http.StatusOK || len(heads) != 2 || !slices.Equal(slices.Sorted(slices.Values(heads)), slices.Sorted(slices.Values(want))) {
		t.Errorf("control: POST /v1/independent of two commits neither reaches answered %d %q (%s), want git's two %q", status, heads, body, want)
	}
	for _, bearer := range []string{"", "not-the-cache-token"} {
		if status, heads, _ := c.independent(t, bearer, first, third); status != http.StatusUnauthorized || heads != nil {
			t.Errorf("POST /v1/independent presenting %q answered %d %q, want 401 and nothing", bearer, status, heads)
		}
	}
	absent := strings.Repeat("0123456789", 4)
	if status, _, body := c.independent(t, c.bearer(t), third, absent); status != http.StatusNotFound || !strings.Contains(body, absent) {
		t.Errorf("POST /v1/independent naming a commit the cache does not hold answered %d %q, want 404 naming %s", status, body, absent)
	}
	if status, _, _ := c.independent(t, c.bearer(t)); status != http.StatusBadRequest {
		t.Errorf("POST /v1/independent of no commit answered %d, want 400", status)
	}
}

// mergeSide merges into the remote's main a branch of one commit off base, and answers that
// commit: a commit the default branch holds that its first parent's line does not reach.
func mergeSide(t *testing.T, remote, base string) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	git(t, filepath.Dir(work), "clone", "--quiet", remote, work)
	git(t, work, "checkout", "--quiet", "-b", "side", base)
	writeFiles(t, work, map[string]os.FileMode{"side.txt": 0o644})
	git(t, work, "add", "--all")
	git(t, work, "commit", "--quiet", "-m", "side")
	side := git(t, work, "rev-parse", "HEAD")
	git(t, work, "checkout", "--quiet", "main")
	git(t, work, "merge", "--quiet", "--no-ff", "-m", "merge side", "side")
	git(t, work, "push", "--quiet", "origin", "HEAD:main")
	return side
}
