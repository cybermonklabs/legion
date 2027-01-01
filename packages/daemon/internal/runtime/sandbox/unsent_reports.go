package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const unknownReportsBound = 5 * time.Minute

type unknownReports struct {
	since, asked time.Time
	known        int
}

func (r *Runtime) UnsentReports(issue, podUID string) runtime.UnsentReports {
	held := r.toldReports(issue, podUID)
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
	if now.Sub(unknown.asked) > unknownReportsBound {
		unknown.since = now
	}
	unknown.asked = now
	r.reportsUnknown[podUID] = unknown
	if now.Sub(unknown.since) >= unknownReportsBound {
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

func (r *Runtime) awaitsReports(spec runtime.SpawnSpec, pod *corev1.Pod) error {
	why := r.UnsentReports(spec.Issue, string(pod.UID)).Keeps(string(pod.UID))
	if why == "" {
		return nil
	}
	return &runtime.AwaitingPodRound{Pod: r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation), Reason: why, ForReports: true}
}
