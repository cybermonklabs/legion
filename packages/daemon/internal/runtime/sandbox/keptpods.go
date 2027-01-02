package sandbox

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.PodKeeper = (*Runtime)(nil)

func (r *Runtime) KeepsPod(issue string) bool { return slices.Contains(r.keptPods, issue) }

func (r *Runtime) keepsSandbox(name string, labels map[string]string) bool {
	return slices.ContainsFunc(r.keptPods, func(issue string) bool {
		own, err := issueSandboxName(r.project, issue)
		return labels[labelIssue] == labelValue(issue) || err == nil && name == own
	})
}

func (r *Runtime) refuseKept(act string, s *sandbox) error {
	if !r.keepsSandbox(s.Name, s.Labels) {
		return nil
	}
	return fmt.Errorf("sandbox runtime: %s Sandbox %s: %w", act, s.Name, runtime.ErrPodKept)
}
