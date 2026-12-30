package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const unknownReportsBound = 5 * time.Minute

func (r *Runtime) UnsentReports(issue, podUID string) (held runtime.UnsentReports) {
	if r.launchers.AgentRuns == nil {
		return held
	}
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

func (r *Runtime) keepsForReports(issue, podUID string) string {
	held := r.UnsentReports(issue, podUID)
	unknown := strings.Join(held.Unknown, "; ")
	r.mu.Lock()
	defer r.mu.Unlock()
	since, asked := r.reportsUnknown[podUID]
	switch {
	case held.Count > 0:
		return fmt.Sprintf("the pod %s holds %d unsent reports", podUID, held.Count)
	case unknown == "":
		return ""
	case !asked:
		if r.reportsUnknown == nil {
			r.reportsUnknown = map[string]time.Time{}
		}
		r.reportsUnknown[podUID] = r.now()
	case r.now().Sub(since) >= unknownReportsBound:
		r.log.Warn("sandbox runtime: a launch replaces its pod although it is not known if the disk holds unsent reports",
			"issue", issue, "pod", podUID, "unknown", unknown)
		return ""
	}
	return fmt.Sprintf("it is not known if the pod %s holds unsent reports: %s", podUID, unknown)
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
	if !keptVolumeSince(seen.sandbox).IsZero() {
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
