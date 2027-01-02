package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// unknownReports has the time since which nobody knows, and the time since which also no launcher can tell any more.
type unknownReports struct {
	since, silent, asked time.Time
	known                int
}

func (r *Runtime) UnsentReports(issue, podUID string) runtime.UnsentReports {
	return r.unsentReports(issue, podUID, false)
}

// launcherMayTell reads the container: when a node is silent, Kubernetes marks only the pod as not ready, and the
// launcher in it may still connect again.
func (r *Runtime) launcherMayTell(issue, podUID string) bool {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return false
	}
	pod := r.podThatStays(name, podUID)
	if pod == nil {
		return false
	}
	status := containerStatus(pod, runtime.IssuePodContainer)
	return status != nil && status.State.Running != nil
}

func (r *Runtime) podThatStays(name, podUID string) *corev1.Pod {
	pod := r.storedPod(name)
	if pod == nil || string(pod.UID) != podUID || pod.DeletionTimestamp != nil || terminal(pod) {
		return nil
	}
	return pod
}

// UnansweredReports knows of none when the pod is gone, because nobody sends what was on its disk. A container
// that starts again has its launcher back soon, so until then nobody knows.
func (r *Runtime) UnansweredReports(loc runtime.Locator) (count int, known bool) {
	if loc.Sandbox == nil {
		return 0, true
	}
	if state, connected := r.launchers.State(loc.Claim, loc.Sandbox.PodUID); connected {
		return state.UnansweredReports, !state.UnsentReportsUnknown
	}
	return 0, r.podThatStays(loc.Sandbox.Name, loc.Sandbox.PodUID) == nil
}

func (r *Runtime) unsentReports(issue, podUID string, start bool) runtime.UnsentReports {
	held, mayTell := r.toldReports(issue, podUID), r.launcherMayTell(issue, podUID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reportsUnknown == nil {
		r.reportsUnknown = map[string]unknownReports{}
	}
	switch {
	case held.Count > 0:
		r.reportsUnknown[podUID] = unknownReports{known: held.Count}
		return held
	case len(held.Unknown) == 0:
		delete(r.reportsUnknown, podUID)
		return held
	}
	now, unknown := r.now(), r.reportsUnknown[podUID]
	if now.Sub(unknown.asked) > runtime.UnknownReportsBound {
		unknown.since, unknown.silent = now, now
	}
	if mayTell {
		unknown.silent = now
	}
	unknown.asked = now
	r.reportsUnknown[podUID] = unknown
	from := unknown.silent
	if start {
		from = unknown.since
	}
	if now.Sub(from) >= runtime.UnknownReportsBound {
		r.log.Warn("sandbox runtime: a pod may be replaced although it is not known if its disk holds unsent reports",
			"issue", issue, "pod", podUID, "unknown", strings.Join(held.Unknown, "; "), "knownAtTheLastLook", unknown.known)
		held.Unknown = nil
	}
	return held
}

// toldReports counts also when no role runs an agent program any more, because the launchers still send what is
// on their disks. What nobody knows then holds no pod.
func (r *Runtime) toldReports(issue, podUID string) (held runtime.UnsentReports) {
	defer func() {
		if r.launchers.AgentRuns == nil {
			held.Unknown = nil
		}
	}()
	roles, err := r.rolesOnTheDisk(issue, podUID)
	if err != nil {
		return runtime.UnsentReports{Unknown: []string{err.Error()}}
	}
	for role, token := range roles {
		state, connected := r.launchers.State(token, podUID)
		switch {
		case !connected:
			held.Unknown = append(held.Unknown, fmt.Sprintf("the launcher of the %s is not connected", role))
		case state.UnsentReportsUnknown:
			held.Unknown = append(held.Unknown, fmt.Sprintf("the launcher of the %s cannot list its reports", role))
		}
		held.Count += state.UnsentReports
		if len(state.ReportAuthorityRefusals) <= state.UnsentReports {
			seen := make(map[string]bool, len(state.ReportAuthorityRefusals))
			for _, refused := range state.ReportAuthorityRefusals {
				if refused.Key == "" || refused.Issue == "" || refused.Attempt == "" || refused.Launch == 0 || refused.BindingID == "" || seen[refused.Key] {
					continue
				}
				seen[refused.Key] = true
				held.AuthorityRefusals = append(held.AuthorityRefusals, runtime.ReportAuthorityRefusal{Claim: token, LauncherReportAuthorityRefusal: refused})
			}
		}
	}
	slices.Sort(held.Unknown)
	return held
}

func (r *Runtime) rolesOnTheDisk(issue, podUID string) (map[claim.Role]claim.Token, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return nil, err
	}
	seen, err := r.view(name)
	if err != nil {
		return nil, err
	}
	if seen.pod == nil || string(seen.pod.UID) != podUID {
		return nil, errors.New("the issue has another pod now, or none")
	}
	if r.volumeStays(seen.sandbox) {
		return nil, nil
	}
	project, err := claim.ProjectToken(r.project)
	if err != nil {
		return nil, err
	}
	built, roles := append(templateRoles(seen.sandbox), builtRoles(seen.pod.Spec)...), map[claim.Role]claim.Token{}
	if len(built) == 0 {
		return nil, errors.New("neither the pod nor its stored template names a role")
	}
	for _, role := range built {
		if roles[role], err = claim.AgentToken(project, issue, claim.Agent(role)); err != nil {
			return nil, err
		}
	}
	return roles, nil
}

func (r *Runtime) volumeStays(s *sandbox) bool {
	disks := IssueDisks{Sandbox: r.sandboxConfig, StorageClass: r.storageClass, Volume: r.volumeSize}
	next := disks.templatesFor(r.project, s.Labels[labelIssue], false, false)
	return ownsScopedVolume(s) || ownsKeptVolume(s) && diskShapeChange(s.Spec.VolumeClaimTemplates, next) == ""
}

// awaitsReports bounds the wait also while a launcher may still tell: a start needs another pod often because the
// launchers of this one can connect no more, as after a move of the daemon's address, and it would wait for ever.
func (r *Runtime) awaitsReports(spec runtime.SpawnSpec, pod *corev1.Pod) error {
	why := r.unsentReports(spec.Issue, string(pod.UID), true).Keeps(string(pod.UID))
	if why == "" {
		return nil
	}
	return &runtime.AwaitingPodRound{Pod: r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation), Reason: why, ForReports: true}
}
