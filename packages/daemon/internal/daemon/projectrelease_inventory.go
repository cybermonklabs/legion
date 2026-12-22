package daemon

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *projectReleaser) inventory(run *releaseRun, sandboxes []runtime.ProjectSandbox) ([]*releasePod, []int) {
	pods, others := r.listSandboxes(run, sandboxes)
	run.mu.Lock()
	defer run.mu.Unlock()
	for _, c := range run.stop {
		run.result.Claims = append(run.result.Claims, api.ReleasedClaim{Token: c.Token, Issue: c.Issue, Role: c.Role, Session: c.Session})
	}
	return pods, others
}

func (r *projectReleaser) listSandboxes(run *releaseRun, sandboxes []runtime.ProjectSandbox) ([]*releasePod, []int) {
	views := r.viewsByIssue()
	stopByIssue := map[string][]store.ProjectReleaseClaim{}
	for _, c := range run.stop {
		stopByIssue[c.Issue] = append(stopByIssue[c.Issue], c)
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	var pods []*releasePod
	var others []int
	for _, s := range sandboxes {
		i := len(run.result.Sandboxes)
		line := api.ReleasedSandbox{Name: s.Name, Kind: s.Kind, Issue: s.Issue, Outcome: api.ReleaseWaiting,
			OtherImage: s.Kind == runtime.ProjectSandboxIssue && s.PodUID != "" && !s.ConfiguredImage}
		run.result.Sandboxes = append(run.result.Sandboxes, line)
		if s.Kind != runtime.ProjectSandboxIssue {
			others = append(others, i)
			continue
		}
		pod := &releasePod{line: i, sandbox: s, stop: stopByIssue[s.Issue], nudge: make(chan struct{}, 1)}
		pod.class = classifyReleasePod(views[s.Issue])
		pods = append(pods, pod)
	}
	return pods, others
}

// classifyReleasePod is how the release takes an issue pod, from its claims: read through its
// launcher (launcherRead) when no role process of it has said it is ready — none ever started,
// every claim is queued or failed, or its role is starting again — and read through a role
// otherwise. A pod where only the reviewer runs takes that class too (releaseReads), since its
// reviewer runs and can be asked (asks); no shim reads it, so its launcher reads it before its
// delete (read, stopAndDelete).
func classifyReleasePod(claims []supervise.ClaimView) podClass {
	if len(runningClaims(claims)) == 0 {
		return releaseByLauncher
	}
	return releaseReads
}

// runningClaims is every claim of claims whose role process runs and has said it is ready, the
// roles a release asks, and reads through all but the reviewer.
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

// viewsByIssue is every claim the daemon supervises on an issue, as its machine last published
// it, by issue and in token order: the inventory's one reading of every pod's claims.
func (r *projectReleaser) viewsByIssue() map[string][]supervise.ClaimView {
	byIssue := map[string][]supervise.ClaimView{}
	for _, m := range r.machines.supervised() {
		v := m.View()
		if v.Issue != "" {
			byIssue[v.Issue] = append(byIssue[v.Issue], v)
		}
	}
	for _, claims := range byIssue {
		slices.SortFunc(claims, byViewToken)
	}
	return byIssue
}

// issueViews is every claim the daemon supervises on issue, as its machine last published it, in
// token order, read now. It keeps only issue's claims of the machines' lock-free snapshot, as
// supervisor.claimInTurn does, since it runs at each pod's re-read and inside the runtime's pod
// lock (stopAndDelete's authorize).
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
