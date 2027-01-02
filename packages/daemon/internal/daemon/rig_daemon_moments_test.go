package daemon

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type rigDispatchIssue struct {
	createdIssue
	Title             string `json:"title"`
	Status            string `json:"status"`
	Parent            string `json:"parent"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

func (r *rigDaemon) dispatchIssue(key string) *rigDispatchIssue {
	r.t.Helper()
	var issue rigDispatchIssue
	if err := r.dispatchAPI().call(http.MethodGet, "/api/v1/issues/"+key, nil, &issue, http.StatusOK); err != nil {
		r.t.Fatalf("read %s, which the rig filed in the run's Dispatch: %v", key, err)
	}
	return &issue
}

func (r *rigDaemon) treeKey() string {
	if len(r.world.ancestors) != 0 {
		return r.world.ancestors[0].Key
	}
	return r.key
}

func (r *rigDaemon) fixtureIssue(key, title, rank string, seq int64, status string, at phase.Phase) record.Issue {
	repository := r.githubRepository
	if repository == "" {
		repository = liveRepo
	}
	return record.Issue{Key: key, Repo: repository, DefaultBranch: "main", GitHubRepo: repository, Tree: r.treeKey(), Project: r.cfg.Project,
		Title: title, Phase: at, Generation: 1, Status: status, DispatchStatus: status, Rank: rank, LastDispatchSeq: seq,
		HandedOver: key == r.key || key == r.treeKey()}
}
