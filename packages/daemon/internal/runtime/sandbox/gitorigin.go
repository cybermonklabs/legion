package sandbox

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const gitOriginCAKey = workspace.GitOriginCASecret

func (r *Runtime) gitOriginEnvironment() []corev1.EnvVar {
	if r.gitBaseURL == "" {
		return nil
	}
	env := []corev1.EnvVar{{Name: workspace.GitBaseURLVariable, Value: r.gitBaseURL}}
	if len(r.gitCA) > 0 {
		env = append(env, corev1.EnvVar{Name: workspace.GitOriginCAFileVariable, Value: ProvisionDir + "/" + gitOriginCAKey})
	}
	return env
}

func (r *Runtime) gitOriginItems() []corev1.KeyToPath {
	if len(r.gitCA) == 0 {
		return nil
	}
	return []corev1.KeyToPath{{Key: gitOriginCAKey, Path: gitOriginCAKey}}
}

func (r *Runtime) withGitOriginCA(data map[string][]byte) map[string][]byte {
	if len(r.gitCA) > 0 {
		data[gitOriginCAKey] = r.gitCA
	}
	return data
}

func (r *Runtime) templateReoriginated(s *sandbox) bool {
	want := r.gitOriginEnvironment()
	for i := range want {
		want[i].Value = kubeletEscape(want[i].Value)
	}
	told, projected := templateGitOrigin(s.Spec.PodTemplate.Spec)
	return !equality.Semantic.DeepEqual(told, want) || !equality.Semantic.DeepEqual(projected, r.gitOriginItems())
}

func templateGitOrigin(spec corev1.PodSpec) (told []corev1.EnvVar, projected []corev1.KeyToPath) {
	for _, c := range spec.Containers {
		if c.Name != cacheContainer {
			continue
		}
		for _, e := range c.Env {
			if e.Name == workspace.GitBaseURLVariable || e.Name == workspace.GitOriginCAFileVariable {
				told = append(told, e)
			}
		}
	}
	for _, v := range spec.Volumes {
		if v.Name != provisionVolume || v.Secret == nil {
			continue
		}
		for _, item := range v.Secret.Items {
			if item.Key == gitOriginCAKey {
				projected = append(projected, item)
			}
		}
	}
	return told, projected
}

func keptGitOriginCA(data map[string][]byte, s *sandbox, existing *corev1.Secret) map[string][]byte {
	if _, configured := data[gitOriginCAKey]; configured {
		return data
	}
	if _, projected := templateGitOrigin(s.Spec.PodTemplate.Spec); len(projected) == 0 {
		return data
	}
	if held, ok := existing.Data[gitOriginCAKey]; ok {
		data[gitOriginCAKey] = held
	}
	return data
}
