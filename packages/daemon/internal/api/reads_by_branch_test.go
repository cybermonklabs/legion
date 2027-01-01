package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
)

type branchOpenPull struct {
	number int
	base   string
}

func branchGitHub(t *testing.T, branch string, listed ...branchOpenPull) *handoffGitHub {
	t.Helper()
	pulls := make([]string, len(listed))
	for i, pull := range listed {
		pulls[i] = fmt.Sprintf(`{"number":%d,"state":"open","html_url":"https://github.com/acme/widgets/pull/%d",`+
			`"head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}},`+
			`"updated_at":"2026-11-16T21:54:48Z"}`, pull.number, pull.number, branch, headSHA, pull.base)
	}
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/pulls" {
			githubtest.Unexpected(t, w, r)
			return
		}
		if query := r.URL.Query(); query.Get("head") != "acme:"+branch || query.Get("state") != "open" {
			t.Errorf("listed pull requests by %q, want the open ones on acme:%s", r.URL.RawQuery, branch)
		}
		_, _ = fmt.Fprint(w, "["+strings.Join(pulls, ",")+"]")
	}})
	return &handoffGitHub{url: url}
}
