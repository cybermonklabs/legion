package sandbox

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// gitOriginCAKey is the key of an issue pod's, and a repository cache's, provisioning Secret that
// holds the git origin's CA bundle (Options.GitCA), and the file's name where workspace-init and
// the cache mount that Secret (ProvisionDir), behind workspace.GitOriginCAFileVariable.
const gitOriginCAKey = workspace.GitOriginCASecret

// gitOriginEnvironment is what workspace-init and the repository cache are told of the git origin:
// its base URL (workspace.GitBaseURLVariable), and, where a CA bundle is configured, the path of
// the provisioning Secret's file that holds it (workspace.GitOriginCAFileVariable). Nothing for
// GitHub, so each container's environment is what it was before the setting existed.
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

// gitOriginItems are the provisioning Secret's items for the CA bundle: its one key at its own
// name, or none where no bundle is configured, so the volume names no key its Secret lacks.
func (r *Runtime) gitOriginItems() []corev1.KeyToPath {
	if len(r.gitCA) == 0 {
		return nil
	}
	return []corev1.KeyToPath{{Key: gitOriginCAKey, Path: gitOriginCAKey}}
}

// withGitOriginCA is data with the CA bundle under gitOriginCAKey where one is configured, and data
// itself otherwise. The data shares r.gitCA's bytes, which nothing writes into.
func (r *Runtime) withGitOriginCA(data map[string][]byte) map[string][]byte {
	if len(r.gitCA) > 0 {
		data[gitOriginCAKey] = r.gitCA
	}
	return data
}

// templateReoriginated is whether s's pod template tells its cache another git origin than
// cachePodTemplate tells one now: the git origin's variables of its cache container
// (gitOriginEnvironment), compared as the template stores them, after kubeletLiteral, or the
// bundle's item of its provisioning volume (gitOriginItems). So setting, changing or removing
// git_base_url or git_ca_file makes the cache's pod again once, and a template written for the
// configured origin is left alone. A renewed bundle's bytes change neither: they reach the pod
// through its Secret (writeCacheSecret), as a renewed token does. It reads the template, as
// templateRebound does, since the template is the pod the controller makes next.
func (r *Runtime) templateReoriginated(s *sandbox) bool {
	want := r.gitOriginEnvironment()
	for i := range want {
		want[i].Value = kubeletEscape(want[i].Value)
	}
	told, projected := templateGitOrigin(s.Spec.PodTemplate.Spec)
	return !equality.Semantic.DeepEqual(told, want) || !equality.Semantic.DeepEqual(projected, r.gitOriginItems())
}

// templateGitOrigin is what spec holds of the git origin: the git origin's variables of its cache
// container, in order, and the items of its provisioning volume that project the bundle's key.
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

// keptGitOriginCA is data, a cache Secret's new data, with the bundle existing, the Secret as it
// stands, holds, where data holds none (no bundle is configured now) and s's pod template still
// projects the bundle's key. Such a template is made again at the ensure (templateReoriginated),
// but a pod sending a tar keeps it until it sends none (reconcileCachePod), and a token refresh
// in between (refreshCacheTokens) writes the Secret too: without the key, every pod the Sandbox
// controller makes from that template, after an eviction say, could not mount its Secret. The
// key goes at the first write after the template that projects it is replaced.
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
