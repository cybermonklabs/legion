package sandbox

import (
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Workspace-init reads this provisioning Secret key as a file under ProvisionDir.
const gitOriginCAKey = workspace.GitOriginCASecret

// With no configured base, workspace-init uses GitHub without a deployment-specific CA.
func (r *Runtime) gitOriginEnvironment() []corev1.EnvVar {
	if r.gitBaseURL == "" {
		return nil
	}
	base := corev1.EnvVar{Name: workspace.GitBaseURLVariable, Value: r.gitBaseURL}
	if len(r.gitCA) == 0 {
		return []corev1.EnvVar{base}
	}
	return []corev1.EnvVar{base, {Name: workspace.GitOriginCAFileVariable, Value: ProvisionDir + "/" + gitOriginCAKey}}
}
