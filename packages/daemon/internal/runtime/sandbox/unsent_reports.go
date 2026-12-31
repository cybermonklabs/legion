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

type unknownReports struct{ since, asked time.Time }

func (r *Runtime) UnsentReports(issue, podUID string) runtime.UnsentReports {
	held := r.toldReports(issue, podUID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if held.Count > 0 || len(held.Unknown) == 0 {
		delete(r.reportsUnknown, podUID)
		return held
	}
	now, unknown := r.now(), r.reportsUnknown[podUID]
	if now.Sub(unknown.asked) > unknownReportsBound {
		unknown.since = now
	}
	unknown.asked = now
	if r.reportsUnknown == nil {
		r.reportsUnknown = map[string]unknownReports{}
	}
	r.reportsUnknown[podUID] = unknown
	if now.Sub(unknown.since) >= unknownReportsBound {
		r.log.Warn("sandbox runtime: a pod may be replaced although it is not known if its disk holds unsent reports",
			"issue", issue, "pod", podUID, "unknown", strings.Join(held.Unknown, "; "))
		held.Unknown = nil
	}
	return held
}

func (r *Runtime) toldReports(issue, podUID string) (held runtime.UnsentReports) {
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
