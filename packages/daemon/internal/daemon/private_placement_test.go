package daemon

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestThePrivatePodUsesThePublicPodsChecksAndNamesItsOwnKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pod   config.PodConfig
		keys  []config.ProviderKey
		field string
	}{
		{name: "runtime variable", pod: config.PodConfig{Env: map[string]string{"PATH": "/operator"}}, field: ".env"},
		{name: "reserved volume", pod: config.PodConfig{Volumes: []corev1.Volume{{Name: "launcher-tester"}}}, field: ".volumes"},
		{name: "reserved mount", pod: config.PodConfig{VolumeMounts: []corev1.VolumeMount{{Name: "operator", MountPath: "/legion"}}}, field: ".volume_mounts"},
		{name: "private session key", keys: []config.ProviderKey{{Env: "ANTHROPIC_API_KEY", Secret: "SESSION_DSN"}}, field: "SESSION_DSN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{PrivatePlacement: &config.PrivatePlacement{Namespace: "legion-acme", Pod: tc.pod}}}, ProviderKeys: tc.keys}
			_, err := checkOperatorConfig(cfg, lookup(nil))
			if err == nil || !strings.Contains(err.Error(), "runtime.kubernetes.private_placement.pod") || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("private pod refusal = %v, want its own key and %s", err, tc.field)
			}
		})
	}
}
