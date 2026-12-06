package daemon

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

func seedPlacementProviders(r *transitionRig) {
	r.t.Helper()
	for _, namespace := range []string{sandboxNamespace, transitionPrivateNamespace} {
		prefix := "public"
		if namespace == transitionPrivateNamespace {
			prefix = "private"
		}
		name := sandbox.ProvidersSecretName("legion")
		object := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": name, "namespace": namespace}, "data": map[string]any{
			"SESSION_DSN":        base64.StdEncoding.EncodeToString([]byte(prefix + "-session-login")),
			"PUBLIC_SESSION_DSN": base64.StdEncoding.EncodeToString([]byte("public-owner-login")),
			"GATEWAY_KEY":        base64.StdEncoding.EncodeToString([]byte(prefix + "-gateway-sentinel")),
		}}
		r.api.mu.Lock()
		r.api.putLocked("secrets", kubeObjectKey(namespace, name), object)
		r.api.mu.Unlock()
	}
}
func projectedPlacementKey(t *testing.T, r *transitionRig, template corev1.PodTemplateSpec, namespace, path string) (string, string) {
	t.Helper()
	for _, volume := range template.Spec.Volumes {
		if volume.Secret == nil {
			continue
		}
		for _, item := range volume.Secret.Items {
			if item.Path != path {
				continue
			}
			r.api.mu.Lock()
			object := r.api.objects["secrets"][kubeObjectKey(namespace, volume.Secret.SecretName)]
			r.api.mu.Unlock()
			if object == nil {
				t.Fatalf("pod's %s projection has no Secret in its own namespace %s", path, namespace)
			}
			return item.Key, string(secretData(object)[item.Key])
		}
	}
	t.Fatalf("pod mounts no provider file %s", path)
	return "", ""
}
func noProviderReads(t *testing.T, r *transitionRig) {
	t.Helper()
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	for _, request := range r.api.requests {
		if strings.Contains(request, "/secrets/") && strings.Contains(request, "-providers") {
			t.Errorf("daemon read session/provider credentials: %s", request)
		}
	}
}
func TestAClosingOrPrivateProjectsPodTakesItsPrivateGatewayKey(t *testing.T) {
	t.Parallel()
	for _, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
		t.Run(string(state), func(t *testing.T) {
			since := time.Now().UTC()
			r := newTransitionRig(t, state, &since, true)
			seedPlacementProviders(r)
			for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
				loc := r.launch(role, 1)
				template := transitionTemplate(t, r, loc)
				key, value := projectedPlacementKey(t, r, template, loc.Sandbox.Namespace, "OPENAI_API_KEY")
				if key != "GATEWAY_KEY" || value != "private-gateway-sentinel" {
					t.Fatalf("private %s gateway projection = %s/%s", role, key, value)
				}
			}
			noProviderReads(t, r)
		})
	}
}
func TestAPrivatePodSignsInWithThePrivateLogin(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, store ompsessions.Store) {
		r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true, func(o *sandbox.Options) { o.SessionStore = store })
		seedPlacementProviders(r)
		for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
			loc := r.launch(role, 1)
			template := transitionTemplate(t, r, loc)
			key, value := projectedPlacementKey(t, r, template, loc.Sandbox.Namespace, ompsessions.DSNFileName)
			if key != "SESSION_DSN" || value != "private-session-login" {
				t.Fatalf("private %s session projection = %s/%s", role, key, value)
			}
			for _, container := range template.Spec.Containers {
				for _, arg := range container.Args {
					if strings.HasPrefix(arg, "--session-") {
						t.Errorf("private %s carries a public Cloud SQL proxy flag: %s", role, arg)
					}
				}
			}
			if pointer := r.sessionPointer(role, 1); pointer != sandbox.ProvidersDir+"/"+ompsessions.DSNFileName {
				t.Fatalf("private %s session pointer = %q", role, pointer)
			}
		}
		noProviderReads(t, r)
	}
	postgres := ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "PUBLIC_SESSION_DSN"}
	t.Run("podTakesThePrivateDSN", func(t *testing.T) { check(t, postgres) })
	t.Run("publicStoreModeIgnored", func(t *testing.T) {
		for _, store := range []ompsessions.Store{postgres, {Kind: ompsessions.StoreCloudSQLIAM, Database: ompsessions.Database{Instance: "example-project:us-central1:example-instance", Name: "public_sessions", User: "public-writer@example-project.iam"}}} {
			t.Run(string(store.Kind), func(t *testing.T) { check(t, store) })
		}
	})
	t.Run("daemonSignsInAsThePrivateLogin", func(t *testing.T) { check(t, postgres) })
	t.Run("daemonClosesItsPrivateConnectionsBeforeItConfirms", func(t *testing.T) { runPlacementDrain(t, true, false, true) })
}
