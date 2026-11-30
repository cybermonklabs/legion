package gcp_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

const dispatchMergeWindowImage = "example.invalid/envoy-merge-window@sha256:89abcdef0123456789abcdef0123456789abcdef0123456789abcdef01234567"

// Without mergeWindowImage the component registers no part of the merge window's worker and
// names none to the app; with it, the worker's Deployment, Service and NetworkPolicy render, and
// the app's environment names the Service.
func TestConstructMergeWindow(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := "absent"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			if enabled {
				inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			found := map[string]bool{}
			for _, r := range m.Registrations() {
				if strings.Contains(r.Name, "merge-window") {
					found[r.Type] = true
				}
			}
			if !enabled {
				require.Empty(t, found)
				require.NotContains(t, appEnv(t, m), "DISPATCH_MERGE_WINDOW_WORKER_URL")
				return
			}
			require.Equal(t, map[string]bool{
				"kubernetes:apps/v1:Deployment":                 true,
				"kubernetes:core/v1:Service":                    true,
				"kubernetes:networking.k8s.io/v1:NetworkPolicy": true,
			}, found)
			require.Equal(t, "http://example-dispatch-merge-window.dispatch.svc.cluster.local:8780", appEnv(t, m)["DISPATCH_MERGE_WINDOW_WORKER_URL"])

			deployment := m.Named(t, "kubernetes:apps/v1:Deployment", "example-dispatch-merge-window").Inputs.Mappable()
			require.EqualValues(t, 1, deployment["spec"].(map[string]any)["replicas"])
			pod := deploymentPodTemplate(t, m, "example-dispatch-merge-window")
			require.Equal(t, map[string]any{"app": "example-dispatch-merge-window"}, pod["metadata"].(map[string]any)["labels"])
			spec := pod["spec"].(map[string]any)
			require.Equal(t, false, spec["automountServiceAccountToken"])
			worker := podContainer(t, pod, "merge-window")
			require.Equal(t, dispatchMergeWindowImage, worker["image"])
			require.NotContains(t, worker, "env", "the worker holds no Dispatch setting or secret")
			require.NotContains(t, worker, "envFrom", "the worker holds no Dispatch setting or secret")
			require.Equal(t, sizedResources("2", "4Gi", "1Gi"), worker["resources"])
			for _, probe := range []string{"livenessProbe", "readinessProbe"} {
				require.Equal(t, map[string]any{"path": "/livez", "port": 8780.0}, worker[probe].(map[string]any)["httpGet"], probe)
			}
			require.Equal(t, true, worker["securityContext"].(map[string]any)["readOnlyRootFilesystem"])
			require.Equal(t, []any{map[string]any{"name": "git", "mountPath": "/var/lib/merge-window"}}, worker["volumeMounts"])
			// Autopilot rejects a pod with more than 10Gi of ephemeral storage, so the clones' 20Gi
			// are a generic ephemeral volume, never an emptyDir.
			require.Equal(t, []any{map[string]any{"name": "git", "ephemeral": map[string]any{"volumeClaimTemplate": map[string]any{"spec": map[string]any{
				"accessModes": []any{"ReadWriteOnce"},
				"resources":   map[string]any{"requests": map[string]any{"storage": "20Gi"}},
			}}}}}, spec["volumes"])

			service := m.Named(t, "kubernetes:core/v1:Service", "example-dispatch-merge-window").Inputs.Mappable()["spec"].(map[string]any)
			require.Equal(t, map[string]any{"app": "example-dispatch-merge-window"}, service["selector"])
			require.Equal(t, []any{map[string]any{"port": 8780.0, "targetPort": 8780.0}}, service["ports"])

			policy := m.Named(t, "kubernetes:networking.k8s.io/v1:NetworkPolicy", "example-dispatch-merge-window").Inputs.Mappable()["spec"].(map[string]any)
			require.Equal(t, map[string]any{"matchLabels": map[string]any{"app": "example-dispatch-merge-window"}}, policy["podSelector"])
			require.Equal(t, []any{map[string]any{
				"from":  []any{map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"app": "example-dispatch"}}}},
				"ports": []any{map[string]any{"port": 8780.0}},
			}}, policy["ingress"])
		})
	}
}
