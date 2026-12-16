package daemon

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

// The delete of a quiet replacement's saved branches sends GitHub one DELETE of each ref, with the
// branch's slashes kept, and counts a ref deleted where GitHub deletes it (204) or answers it does
// not hold it (422 "Reference does not exist"). Every other refusal, a 422 a repository rule makes
// or a 404 for a repository the token cannot reach, is an error that names its ref, so the caller
// logs the branches for a person.
func TestTheSavedBranchDeleteCountsOnlyADeleteOrAnAbsentRefAsDeleted(t *testing.T) {
	t.Parallel()
	const prefix = "refs/heads/legion-saved/LEGION-1/"
	answers := map[string]struct {
		status int
		body   string
	}{
		"legion-1": {http.StatusNoContent, ""},
		"legion-2": {http.StatusUnprocessableEntity, `{"message":"Reference does not exist"}`},
		"legion-3": {http.StatusUnprocessableEntity, `{"message":"Validation failed","errors":["Cannot delete this protected branch"]}`},
		"legion-4": {http.StatusNotFound, `{"message":"Not Found"}`},
	}
	var mu sync.Mutex
	var asked []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.Path)
		mu.Unlock()
		copy, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/git/refs/heads/legion-saved/LEGION-1/")
		answer, known := answers[copy]
		if r.Method != http.MethodDelete || !ok || !known {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	}))
	t.Cleanup(api.Close)
	github := githubrest.Client{Token: "implement-token", API: githubrest.RepositoryAPI(api.URL, ghrepo.MustParse("acme/widgets"))}
	refs := []string{prefix + "legion-1", prefix + "legion-2", prefix + "legion-3", prefix + "legion-4"}

	err := deleteSavedBranches(context.Background(), github, refs)

	want := []string{
		"DELETE /repos/acme/widgets/git/refs/heads/legion-saved/LEGION-1/legion-1",
		"DELETE /repos/acme/widgets/git/refs/heads/legion-saved/LEGION-1/legion-2",
		"DELETE /repos/acme/widgets/git/refs/heads/legion-saved/LEGION-1/legion-3",
		"DELETE /repos/acme/widgets/git/refs/heads/legion-saved/LEGION-1/legion-4",
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(asked, want) {
		t.Fatalf("the delete asked GitHub %v, want %v", asked, want)
	}
	if err == nil {
		t.Fatal("the delete answered no error, want one naming the refs GitHub refused")
	}
	for _, refused := range []string{prefix + "legion-3", prefix + "legion-4"} {
		if !strings.Contains(err.Error(), refused) {
			t.Fatalf("the delete answered %q, want it to name the refused %s", err, refused)
		}
	}
	for _, deleted := range []string{prefix + "legion-1", prefix + "legion-2"} {
		if strings.Contains(err.Error(), deleted+":") {
			t.Fatalf("the delete answered %q, which names %s, a ref GitHub deleted or does not hold", err, deleted)
		}
	}
}
