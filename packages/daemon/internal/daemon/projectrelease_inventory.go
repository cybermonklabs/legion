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
	for _, c := range run.stop {
		if slices.ContainsFunc(run.result.Claims, func(line api.ReleasedClaim) bool { return line.Token == c.Token }) {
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
	for _, s := range sandboxes {
		i := slices.IndexFunc(run.result.Sandboxes, func(line api.ReleasedSandbox) bool { return line.Name == s.Name })
		line := api.ReleasedSandbox{Name: s.Name, Kind: s.Kind, Issue: s.Issue, Outcome: api.ReleaseWaiting,
			OtherImage: s.Kind == runtime.ProjectSandboxIssue && s.PodUID != "" && !s.ConfiguredImage}
		if i < 0 {
			i = len(run.result.Sandboxes)
			run.result.Sandboxes = append(run.result.Sandboxes, line)
		}
		run.result.Sandboxes[i] = line
		if s.Kind != runtime.ProjectSandboxIssue {
			others = append(others, i)
			continue
		}
		pods = append(pods, &releasePod{line: i, sandbox: s, stop: stopByIssue[s.Issue]})
	}
	return pods, others
}

const releaseSandboxAbsent = "the daemon restarted during the release, and the cluster it uses now holds no Sandbox of this name; " +
	"the daemon did not see it deleted, and a claim of it could still run"

func (run *releaseRun) settleAbsent(listed []runtime.ProjectSandbox) {
	run.mu.Lock()
	defer run.mu.Unlock()
	for i := range run.result.Sandboxes {
		line := &run.result.Sandboxes[i]
		if line.Deleted() || slices.ContainsFunc(listed, func(s runtime.ProjectSandbox) bool { return s.Name == line.Name }) {
			continue
		}
		stillLeft := line.Outcome == api.ReleaseLeft && line.Reason == releaseSandboxAbsent
		line.Outcome, line.Reason = api.ReleaseDeleted, ""
		if stillLeft || run.couldRunIn(*line) {
			line.Outcome, line.Reason = api.ReleaseLeft, releaseSandboxAbsent
		}
	}
}

func (run *releaseRun) couldRunIn(line api.ReleasedSandbox) bool {
	return slices.ContainsFunc(run.live, func(c supervise.Claim) bool {
		if line.Kind == runtime.ProjectSandboxController {
			return claim.IsController(c.Role, c.Issue, c.Tree)
		}
		return line.Kind == runtime.ProjectSandboxIssue && c.Issue == line.Issue
	})
}

func runningClaims(claims []supervise.ClaimView) []supervise.ClaimView {
	var running []supervise.ClaimView
	for _, c := range claims {
		if supervise.SaidReady(c.State) && c.Locator != nil {
			running = append(running, c)
		}
	}
	return running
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
