package daemon

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *projectReleaser) inventory(run *releaseRun, sandboxes []runtime.ProjectSandbox) ([]*releasePod, []int) {
	pods, others := r.listSandboxes(run, sandboxes)
	run.mu.Lock()
	defer run.mu.Unlock()
	listed := make(map[claim.Token]bool, len(run.result.Claims))
	for _, c := range run.result.Claims {
		listed[c.Token] = true
	}
	for _, c := range run.stop {
		if listed[c.Token] {
			continue
		}
		run.result.Claims = append(run.result.Claims, api.ReleasedClaim{Token: c.Token, Issue: c.Issue, Role: c.Role, Session: c.Session})
	}
	return pods, others
}

func (r *projectReleaser) listSandboxes(run *releaseRun, sandboxes []runtime.ProjectSandbox) ([]*releasePod, []int) {
	stopByIssue := map[string][]store.ProjectReleaseClaim{}
	for _, c := range run.stop {
		stopByIssue[c.Issue] = append(stopByIssue[c.Issue], c)
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	var pods []*releasePod
	var others []int
	previous := make(map[string]int, len(run.result.Sandboxes))
	for i, line := range run.result.Sandboxes {
		previous[line.Name] = i
	}
	for _, s := range sandboxes {
		i, exists := previous[s.Name]
		line := api.ReleasedSandbox{Name: s.Name, Kind: s.Kind, Issue: s.Issue, Outcome: api.ReleaseWaiting,
			OtherImage: s.Kind == runtime.ProjectSandboxIssue && s.PodUID != "" && !s.ConfiguredImage}
		if exists {
			run.result.Sandboxes[i] = line
		} else {
			i = len(run.result.Sandboxes)
			run.result.Sandboxes = append(run.result.Sandboxes, line)
		}
		if s.Kind != runtime.ProjectSandboxIssue {
			others = append(others, i)
			continue
		}
		pod := &releasePod{line: i, sandbox: s, stop: stopByIssue[s.Issue]}
		pods = append(pods, pod)
	}
	return pods, others
}

func (r *projectReleaser) recordAbsentSandboxes(run *releaseRun, present map[string]bool) {
	run.mu.Lock()
	defer run.mu.Unlock()
	for i := range run.result.Sandboxes {
		line := &run.result.Sandboxes[i]
		if line.Outcome == api.ReleaseWaiting && !present[line.Name] {
			line.Outcome, line.Reason = api.ReleaseDeleted, ""
		}
	}
}

func inTurn(claims []supervise.ClaimView) bool {
	return slices.ContainsFunc(claims, func(c supervise.ClaimView) bool { return c.State == supervise.StateWorking })
}

func (r *projectReleaser) issueViews(issue string) []supervise.ClaimView {
	if issue == "" {
		return nil
	}
	var views []supervise.ClaimView
	for _, m := range r.machines.supervised() {
		if v := m.View(); v.Issue == issue {
			views = append(views, v)
		}
	}
	slices.SortFunc(views, byViewToken)
	return views
}

func byViewToken(a, b supervise.ClaimView) int {
	return strings.Compare(string(a.Token), string(b.Token))
}
