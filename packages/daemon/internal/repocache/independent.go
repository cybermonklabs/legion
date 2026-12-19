package repocache

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// independentBody bounds a POST /v1/independent body: about 24,000 commits, whose ids then fit on
// one git command line.
const independentBody = 1 << 20

// commitHex is a commit id as the route takes it: 40 lowercase hex digits.
var commitHex = regexp.MustCompile(`^[0-9a-f]{40}$`)

// serveIndependent answers POST /v1/independent (K9): its body {"commits":[hex…]} names commits of
// the clone, and the answer {"heads":[hex…]} holds those that no other of them reaches, in the
// order `git merge-base --independent` gives them. A body that is not that, or names no commit or
// an id that is not 40 lowercase hex digits, is 400; a commit the clone does not hold, or an id
// that is no commit, is 404 naming it; before the narrowed clone is there it is 503, as /tar is.
func (c *cache) serveIndependent(w http.ResponseWriter, r *http.Request) {
	if !c.health.Load().Ready {
		http.Error(w, "the repository cache has no clone to serve yet", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Commits []string `json:"commits"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, independentBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		http.Error(w, `the body is not {"commits":[hex…]}: `+err.Error(), http.StatusBadRequest)
		return
	}
	if len(body.Commits) == 0 {
		http.Error(w, "the body names no commit", http.StatusBadRequest)
		return
	}
	if at := slices.IndexFunc(body.Commits, func(id string) bool { return !commitHex.MatchString(id) }); at >= 0 {
		http.Error(w, "the commit "+quoted(body.Commits[at])+" is not 40 lowercase hex digits", http.StatusBadRequest)
		return
	}
	infos, err := c.objects.infos(r.Context(), body.Commits)
	if err != nil {
		c.answerFailure(w, r, "read the commits asked for", err)
		return
	}
	for i, info := range infos {
		if !info.found || info.kind != "commit" {
			http.Error(w, body.Commits[i]+": "+c.opts.Repo.String()+" holds no such commit", http.StatusNotFound)
			return
		}
	}
	heads, err := workspace.CacheGit(r.Context(), c.opts.Run, c.dir, append([]string{"merge-base", "--independent"}, body.Commits...)...)
	if err != nil {
		c.answerFailure(w, r, "git merge-base --independent", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string][]string{"heads": strings.Fields(heads.Stdout)})
}

// answerFailure answers a request the cache failed on its own side: 500, the failure logged, or
// nothing where the request itself ended.
func (c *cache) answerFailure(w http.ResponseWriter, r *http.Request, what string, err error) {
	if r.Context().Err() != nil {
		return
	}
	c.opts.Log(what + ": " + oneLine(err))
	http.Error(w, "the repository cache failed to "+what, http.StatusInternalServerError)
}

// quoted is s quoted for an answer, cut at 64 bytes so a long body is not echoed whole.
func quoted(s string) string {
	if len(s) > 64 {
		s = s[:64] + "…"
	}
	text, _ := json.Marshal(s)
	return string(text)
}
