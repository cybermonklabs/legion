package contracts

import (
	"fmt"
	"regexp"
)

type checkRunEvent struct {
	GithubEventFields
	CheckRun GithubCheckRun `json:"check_run"`
}

var _ = declareMapper(mapperDecl{Event: "check_run", Actions: theseActions("completed"), Map: envelopeMapper(mapActionsJob), Decode: decodeGithub[checkRunEvent], Kinds: []string{"job"}})
var githubActionsJobURL = regexp.MustCompile(`^https://github\.com/[^/]+/[^/]+/actions/runs/(\d+)/job/(\d+)$`)

func mapActionsJob(d githubDelivery) ([]Envelope, error) {
	e, err := typedGithub[checkRunEvent](d)
	if err != nil {
		return nil, err
	}
	c, r := e.CheckRun, e.Repository
	if e.Action != "completed" || len(c.PullRequests) > 0 || c.App.Slug != "github-actions" || r.DefaultBranch == "" || c.CheckSuite.HeadBranch != r.DefaultBranch {
		return nil, nil
	}
	match := githubActionsJobURL.FindStringSubmatch(c.DetailsURL)
	if match == nil {
		return nil, nil
	}
	run, job := match[1], match[2]
	o, name := r.names()
	data := map[string]string{"kind": "job", "repo": r.fullName(), "run_id": run, "job_id": job, "name": c.Name, "status": c.Status, "conclusion": c.Conclusion, "started_at": c.StartedAt, "completed_at": c.CompletedAt, "head_sha": c.HeadSHA, "url": c.HTMLURL}
	status := c.Status
	if c.Conclusion != "" {
		status += "/" + c.Conclusion
	}
	return []Envelope{githubItem(d, GithubJobSubject(o, name, run, "completed"), fmt.Sprintf("job %s run %s %s", first(c.Name, 90), run, status), data)}, nil
}
