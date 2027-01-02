package conflicts

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchsettings"
)

type FileListBasePair struct {
	Base string `json:"base"`
	Head string `json:"head"`
}

type FileListBaseRequest struct {
	Repo     string             `json:"repo"`
	LiveBase string             `json:"live_base"`
	Pulls    []FileListBasePair `json:"pulls"`
}

func (FileListBaseRequest) secrets() []string { return nil }

type FileListBaseStatus string

const (
	FileListBaseSame        FileListBaseStatus = "same_merge_base"
	FileListBaseNotAncestor FileListBaseStatus = "base_not_ancestor"
	FileListBaseChanged     FileListBaseStatus = "merge_base_changed"
	FileListBaseAmbiguous   FileListBaseStatus = "merge_base_ambiguous"
	FileListBaseUnavailable FileListBaseStatus = "git_unavailable"
)

type fileListBaseAnswer struct {
	Pull   FileListBasePair   `json:"pull"`
	Status FileListBaseStatus `json:"status"`
}

type fileListBaseResponse struct {
	Repo     string               `json:"repo"`
	LiveBase string               `json:"live_base"`
	Answers  []fileListBaseAnswer `json:"answers"`
}

// FileListBases checks whether each three-dot diff still has the same unique merge base.
// The worker uses its existing object cache and never fetches objects for this request.
func (c *Client) FileListBases(ctx context.Context, req FileListBaseRequest) ([]FileListBaseStatus, error) {
	statuses := make([]FileListBaseStatus, 0, len(req.Pulls))
	for pulls := range slices.Chunk(req.Pulls, maxQuestions) {
		part := FileListBaseRequest{Repo: req.Repo, LiveBase: req.LiveBase, Pulls: pulls}
		var got fileListBaseResponse
		if err := c.post(ctx, "/v1/file-list-bases", part, &got); err != nil {
			return nil, err
		}
		if got.Repo != req.Repo || got.LiveBase != req.LiveBase || len(got.Answers) != len(pulls) {
			return nil, fmt.Errorf("the conflict worker returned file-list base evidence for a different request")
		}
		for i, answer := range got.Answers {
			if answer.Pull != pulls[i] {
				return nil, fmt.Errorf("the conflict worker returned file-list base evidence for a different pull at position %d", i)
			}
			switch answer.Status {
			case FileListBaseSame, FileListBaseNotAncestor, FileListBaseChanged, FileListBaseAmbiguous, FileListBaseUnavailable:
				statuses = append(statuses, answer.Status)
			default:
				return nil, fmt.Errorf("the conflict worker returned an unknown file-list base status at position %d", i)
			}
		}
	}
	return statuses, nil
}

func (h *handler) fileListBases(w http.ResponseWriter, r *http.Request) {
	var req FileListBaseRequest
	if !decode(w, r, &req) {
		return
	}
	if dispatchsettings.CheckRepo(req.Repo) != nil || !reviewCommit(req.LiveBase, req.LiveBase) || len(req.Pulls) == 0 || len(req.Pulls) > maxQuestions {
		http.Error(w, "a file-list base request needs an exact repository, live commit and 1 to 64 pulls", http.StatusBadRequest)
		return
	}
	res := fileListBaseResponse{Repo: req.Repo, LiveBase: req.LiveBase, Answers: make([]fileListBaseAnswer, len(req.Pulls))}
	for i, p := range req.Pulls {
		if !reviewCommit(p.Base, req.LiveBase) || !reviewCommit(p.Head, req.LiveBase) {
			http.Error(w, "each pull needs full base and head commits in the live base's object format", http.StatusBadRequest)
			return
		}
		res.Answers[i] = fileListBaseAnswer{Pull: p, Status: FileListBaseUnavailable}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	repo, err := h.repository(req.Repo)
	if err != nil || h.acquire(ctx) != nil {
		http.Error(w, "the conflict worker cannot read this Git cache now", http.StatusServiceUnavailable)
		return
	}
	defer h.release()
	repo.objects.RLock()
	defer repo.objects.RUnlock()
	git := gitRunner{repo: repo, dir: repo.dir}
	shallow, err := git.fileListGraph(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil || strings.TrimSpace(string(shallow)) != "false" {
		http.Error(w, "the conflict worker needs a complete Git cache", http.StatusServiceUnavailable)
		return
	}
	kind, err := git.fileListGraph(ctx, "cat-file", "-t", req.LiveBase)
	if err != nil || strings.TrimSpace(string(kind)) != "commit" {
		http.Error(w, "the conflict worker has no cached live base commit", http.StatusServiceUnavailable)
		return
	}
	for i, p := range req.Pulls {
		if ctx.Err() != nil {
			break
		}
		res.Answers[i].Status = git.fileListBaseStatus(ctx, req.LiveBase, p)
	}
	if ctx.Err() != nil {
		http.Error(w, "the conflict worker ran out of time to check the Git cache", http.StatusServiceUnavailable)
		return
	}
	respond(w, res)
}

func (g *gitRunner) fileListGraph(ctx context.Context, args ...string) ([]byte, error) {
	return g.local(ctx, append([]string{"--no-replace-objects", "--no-lazy-fetch"}, args...)...)
}

func (g *gitRunner) fileListBaseStatus(ctx context.Context, live string, p FileListBasePair) FileListBaseStatus {
	if p.Base != live {
		_, err := g.fileListGraph(ctx, "merge-base", "--is-ancestor", "--", p.Base, live)
		if ExitedOne(err) {
			return FileListBaseNotAncestor
		}
		if err != nil {
			return FileListBaseUnavailable
		}
	}
	base, status := g.uniqueFileListMergeBase(ctx, p.Base, p.Head)
	if status != FileListBaseSame || p.Base == live {
		return status
	}
	other, status := g.uniqueFileListMergeBase(ctx, live, p.Head)
	if status == FileListBaseSame && base != other {
		return FileListBaseChanged
	}
	return status
}

func (g *gitRunner) uniqueFileListMergeBase(ctx context.Context, base, head string) (string, FileListBaseStatus) {
	out, err := g.fileListGraph(ctx, "merge-base", "--all", "--", base, head)
	if err != nil {
		return "", FileListBaseUnavailable
	}
	oids := strings.Fields(string(out))
	if len(oids) > 1 {
		return "", FileListBaseAmbiguous
	}
	if len(oids) != 1 || !reviewCommit(oids[0], head) {
		return "", FileListBaseUnavailable
	}
	return oids[0], FileListBaseSame
}
