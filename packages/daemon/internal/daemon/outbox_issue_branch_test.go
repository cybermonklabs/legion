package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// The synthetic base and merged head for the reserved-cleanup reopen test.
var (
	nextMergedHead = strings.Repeat("1", 40)
	nextBaseHead   = strings.Repeat("2", 40)
)

type nextBranchGitHub struct {
	url string
}

// newNextBranchGitHub answers repository and reference reads from fixed fixture heads.
func newNextBranchGitHub(t *testing.T, refs, compared map[string]string) *nextBranchGitHub {
	t.Helper()
	return &nextBranchGitHub{url: githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		read, isRead := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/git/ref/heads/")
		basehead, isCompare := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/compare/")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			_, _ = w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"main"}`))
		case r.Method == http.MethodGet && isRead:
			commit, found := refs[read]
			if !found {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found","status":"404"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ref":"refs/heads/` + read + `","object":{"sha":"` + commit + `","type":"commit"}}`))
		case r.Method == http.MethodGet && isCompare && compared[basehead] != "":
			_, _ = w.Write([]byte(`{"status":"` + compared[basehead] + `"}`))
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})}
}
