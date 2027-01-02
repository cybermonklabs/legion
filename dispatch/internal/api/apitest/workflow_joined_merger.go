//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/internal/testkit/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

type JoinedContentGitTransport struct {
	Dir           string
	Env           []string
	ContentsToken string
	PreviewPath   string
	PreviewCommit string
	AfterTree     func(context.Context, string) error
	mu            sync.Mutex
	Compared      map[[2]string]int
	answers       map[string]string
}

func (g *JoinedContentGitTransport) Comparisons(left, right string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.Compared[[2]string{left, right}]
}

func (g *JoinedContentGitTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !net.ParseIP(request.URL.Hostname()).IsLoopback() {
		return nil, fmt.Errorf("joined-content fixture requires a loopback GitHub endpoint")
	}
	path := githubtest.Path(request.URL.Path)
	endpoint, scoped := strings.CutPrefix(path, "/repos/"+mergewindowtest.Repo+"/")
	if request.Method != http.MethodGet || path == request.URL.Path || !scoped {
		return http.DefaultTransport.RoundTrip(request)
	}
	resource, id, _ := strings.Cut(endpoint, "/")
	if resource == "git" {
		kind, object, _ := strings.Cut(id, "/")
		resource, id = "git/"+kind, object
	}
	left, right, pair := strings.Cut(id, "...")
	switch resource {
	case "commits":
		if endpoint != g.PreviewPath {
			return http.DefaultTransport.RoundTrip(request)
		}
		if request.URL.RawQuery != "" || request.Header.Get("Accept") != "application/vnd.github.sha" || !commitid.Valid(g.PreviewCommit) {
			return nil, fmt.Errorf("joined-content fixture requires the exact test-merge ref with the SHA media type")
		}
	case "compare":
		if request.URL.RawQuery != "per_page=1&page=2" || !pair || !commitid.Valid(left) || !commitid.Valid(right) {
			return http.DefaultTransport.RoundTrip(request)
		}
	case "git/commits", "git/trees":
		if request.URL.RawQuery != "" || !commitid.Valid(id) {
			return http.DefaultTransport.RoundTrip(request)
		}
	default:
		return http.DefaultTransport.RoundTrip(request)
	}
	if g.ContentsToken == "" || request.Header.Get("Authorization") != "Bearer "+g.ContentsToken {
		return nil, fmt.Errorf("joined-content Git read requires the fixture contents token")
	}
	if resource == "commits" {
		answer := httptest.NewRecorder()
		answer.Header().Set("Content-Type", "application/vnd.github.sha")
		if _, err := fmt.Fprintln(answer, g.PreviewCommit); err != nil {
			return nil, err
		}
		return answer.Result(), nil
	}
	git := func(args ...string) (string, error) {
		command := strings.Join(args, " ")
		g.mu.Lock()
		answer, answered := g.answers[command]
		g.mu.Unlock()
		if answered {
			return answer, nil
		}
		cmd := exec.CommandContext(request.Context(), "git", args...)
		cmd.Dir, cmd.Env = g.Dir, g.Env
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("joined-content Git %s: %w", args[0], err)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.answers == nil {
			g.answers = map[string]string{}
		}
		g.answers[command] = string(out)
		return string(out), nil
	}
	var payload any
	switch resource {
	case "compare":
		rawBase, err := git("merge-base", left, right)
		if err != nil {
			return nil, err
		}
		counts, err := git("rev-list", "--left-right", "--count", left+"..."+right)
		if err != nil {
			return nil, err
		}
		sides := strings.Fields(counts)
		if len(sides) != 2 {
			return nil, fmt.Errorf("joined-content Git returned malformed compare counts")
		}
		status := "diverged"
		switch {
		case sides[0] == "0" && sides[1] == "0":
			status = "identical"
		case sides[0] == "0":
			status = "ahead"
		case sides[1] == "0":
			status = "behind"
		}
		g.mu.Lock()
		g.Compared[[2]string{left, right}]++
		g.mu.Unlock()
		payload = map[string]any{"status": status, "merge_base_commit": map[string]string{"sha": strings.TrimSpace(rawBase)}}
	case "git/commits":
		raw, err := git("show", "-s", "--format=%H %T %P", id)
		if err != nil {
			return nil, err
		}
		ids := strings.Fields(raw)
		if len(ids) < 2 || ids[0] != id {
			return nil, fmt.Errorf("joined-content Git returned another commit or no tree")
		}
		parents := make([]map[string]string, 0, len(ids)-2)
		for _, sha := range ids[2:] {
			parents = append(parents, map[string]string{"sha": sha})
		}
		payload = map[string]any{"sha": ids[0], "tree": map[string]string{"sha": ids[1]}, "parents": parents}
	case "git/trees":
		raw, err := git("ls-tree", "-z", id)
		if err != nil {
			return nil, err
		}
		entries := make([]map[string]string, 0)
		for row := range strings.SplitSeq(raw, "\x00") {
			if row == "" {
				continue
			}
			metadata, name, ok := strings.Cut(row, "\t")
			fields := strings.Fields(metadata)
			if !ok || len(fields) != 3 {
				return nil, fmt.Errorf("joined-content Git returned a malformed tree entry")
			}
			entries = append(entries, map[string]string{"path": name, "mode": fields[0], "type": fields[1], "sha": fields[2]})
		}
		if g.AfterTree != nil {
			if err := g.AfterTree(request.Context(), id); err != nil {
				return nil, err
			}
		}
		payload = map[string]any{"sha": id, "truncated": false, "tree": entries}
	}
	answer := httptest.NewRecorder()
	answer.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(answer).Encode(payload); err != nil {
		return nil, err
	}
	return answer.Result(), nil
}
