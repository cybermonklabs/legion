package contracts

import (
	"fmt"
	"log"
	"strings"
)

type workflowRunEvent struct {
	GithubEventFields
	WorkflowRun struct {
		ID             GithubNumber           `json:"id"`
		RunAttempt     GithubNumber           `json:"run_attempt"`
		Name           string                 `json:"name"`
		Path           string                 `json:"path"`
		HeadBranch     string                 `json:"head_branch"`
		HeadRepository GithubRepository       `json:"head_repository"`
		Status         string                 `json:"status"`
		Conclusion     string                 `json:"conclusion"`
		Event          string                 `json:"event"`
		HeadSHA        string                 `json:"head_sha"`
		RunStartedAt   string                 `json:"run_started_at"`
		UpdatedAt      string                 `json:"updated_at"`
		HTMLURL        string                 `json:"html_url"`
		PullRequests   []GithubPullRequestRef `json:"pull_requests"`
	} `json:"workflow_run"`
}

var _ = declareMapper(mapperDecl{Event: "workflow_run", Actions: everyAction(), Map: envelopeMapper(mapWorkflowRun), Decode: decodeGithub[workflowRunEvent], Kinds: []string{"workflow", "default_branch"}})

func mapWorkflowRun(d githubDelivery) ([]Envelope, error) {
	e, err := typedGithub[workflowRunEvent](d)
	if err != nil {
		return nil, err
	}
	w, r := e.WorkflowRun, e.Repository
	if !d.BaseOnly && len(w.PullRequests) > 0 && !IsCIResultsPath(w.Path) {
		return nil, nil
	}
	file := w.Path
	if at := strings.LastIndexByte(file, '/'); at >= 0 {
		file = file[at+1:]
	}
	if !d.BaseOnly && (file == "" || e.Action == "") {
		return nil, nil
	}
	o, name := r.names()
	var numbers []string
	for _, pr := range w.PullRequests {
		if n := pr.Number.Text(); n != "" {
			numbers = append(numbers, n)
		}
	}
	data := map[string]string{"kind": "workflow", "action": e.Action, "repo": r.fullName(), "workflow": w.Name, "path": w.Path, "branch": w.HeadBranch, "head_branch": w.HeadBranch, "status": w.Status, "conclusion": w.Conclusion, "event": w.Event, "run_id": w.ID.Text(), "run_attempt": w.RunAttempt.Text(), "head_sha": w.HeadSHA, "pr_numbers": strings.Join(numbers, ","), "run_started_at": w.RunStartedAt, "updated_at": w.UpdatedAt, "url": w.HTMLURL}
	status := w.Status
	if w.Conclusion != "" {
		status += "/" + w.Conclusion
	}
	summary := fmt.Sprintf("workflow %s %s run %s %s", w.Name, w.HeadBranch, w.ID.Text(), status)
	item := githubItem(d, GithubWorkflowSubject(o, name, file, e.Action), summary, data)
	if d.BaseOnly {
		return []Envelope{item}, nil
	}
	if w.Event != "" && w.HeadBranch != "" && r.DefaultBranch != "" && w.HeadRepository.FullName != "" && w.HeadBranch == r.DefaultBranch && strings.EqualFold(w.HeadRepository.FullName, r.FullName) {
		topic := GithubDefaultBranchWorkflowSubject(o, name, file, e.Action, w.Event)
		if len(topic) > SubjectMaxBytes {
			log.Printf("github default branch workflow copy dropped: its subject is past the subject limit repo=%s/%s run_id=%s workflow=%q event=%q subject_bytes=%d subject_max_bytes=%d", o, name, w.ID.Text(), first(file, 100), first(w.Event, 100), len(topic), SubjectMaxBytes)
		} else {
			copy := item
			copy.Topic = topic
			return []Envelope{copy, item}, nil
		}
	}
	return []Envelope{item}, nil
}
