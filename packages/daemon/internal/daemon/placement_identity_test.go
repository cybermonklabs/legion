package daemon

import (
	"encoding/base64"
	"encoding/json"
	"path"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

const privateSessionURLSentinel = "private-session-url-sentinel"

func seedPlacementProviders(r *transitionRig) {
	r.t.Helper()
	name := sandbox.ProvidersSecretName("legion")
	object := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": name, "namespace": sandboxNamespace}, "data": map[string]any{
		"SESSION_DSN":        base64.StdEncoding.EncodeToString([]byte("public-session-login")),
		"PUBLIC_SESSION_DSN": base64.StdEncoding.EncodeToString([]byte("public-owner-login")),
		"GATEWAY_KEY":        base64.StdEncoding.EncodeToString([]byte("configured-gateway-sentinel")),
	}}
	r.api.mu.Lock()
	r.api.putLocked("secrets", kubeObjectKey(sandboxNamespace, name), object)
	r.api.mu.Unlock()
}

func projectedPlacementKey(t *testing.T, r *transitionRig, template corev1.PodTemplateSpec, namespace, file string) (string, string) {
	t.Helper()
	for _, volume := range template.Spec.Volumes {
		if volume.Secret == nil {
			continue
		}
		for _, item := range volume.Secret.Items {
			if item.Path != file {
				continue
			}
			r.api.mu.Lock()
			object := r.api.objects["secrets"][kubeObjectKey(namespace, volume.Secret.SecretName)]
			data := secretData(object)
			r.api.mu.Unlock()
			if object == nil {
				t.Fatalf("pod's %s projection has no Secret in its namespace %s", file, namespace)
			}
			return item.Key, string(data[item.Key])
		}
	}
	t.Fatalf("pod mounts no provider file %s", file)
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

func requirePrivateSessionProjection(t *testing.T, template corev1.PodTemplateSpec, class string) {
	t.Helper()
	found, mounted, pointer := false, false, false
	for _, volume := range template.Spec.Volumes {
		if volume.Name == "private-session-dsn" {
			found = true
			csi := volume.CSI
			if csi == nil || csi.Driver != "secrets-store-gke.csi.k8s.io" || csi.ReadOnly == nil || !*csi.ReadOnly || csi.VolumeAttributes["secretProviderClass"] != class {
				t.Fatalf("private session volume = %+v, want the configured read-only GKE class %s", volume, class)
			}
		}
		if volume.Name == "session-writer-token" {
			t.Error("a private pod projects the public session writer token")
		}
		if volume.Secret != nil {
			for _, item := range volume.Secret.Items {
				if item.Path == ompsessions.DSNFileName || item.Key == "SESSION_DSN" || item.Key == "PUBLIC_SESSION_DSN" {
					t.Errorf("a private pod projects a public session key: %+v", item)
				}
			}
		}
	}
	for _, container := range template.Spec.Containers {
		for _, mount := range container.VolumeMounts {
			if mount.Name == "private-session-dsn" {
				mounted = true
				if !mount.ReadOnly || mount.MountPath != ompsessions.PrivateDSNDir {
					t.Errorf("private session mount = %+v", mount)
				}
			}
		}
		for _, env := range container.Env {
			if env.Name == ompsessions.DSNFileVariable {
				pointer = true
				if env.Value != ompsessions.PrivateDSNFile {
					t.Errorf("private session pointer = %q", env.Value)
				}
			}
			if env.Name == "ENVOY_TOKEN" || env.Name == "ENVOY_TOKEN_FILE" {
				t.Errorf("private pod carries shared bearer variable %s", env.Name)
			}
		}
		for _, argv := range [][]string{container.Command, container.Args} {
			for _, arg := range argv {
				if strings.HasPrefix(arg, "--session-") {
					t.Errorf("private pod carries a public session proxy or IAM flag: %s", arg)
				}
			}
		}
	}
	if !found || !mounted || !pointer {
		t.Fatalf("private CSI projection incomplete: volume=%t mount=%t pointer=%t", found, mounted, pointer)
	}
}

func TestAPrivatePodSignsInWithThePrivateLogin(t *testing.T) {
	t.Parallel()
	postgres := ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "PUBLIC_SESSION_DSN"}
	check := func(t *testing.T, store ompsessions.Store) {
		r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true, func(o *sandbox.Options) { o.SessionStore = store })
		seedPlacementProviders(r)
		for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
			loc := r.launch(role, 1)
			r.requireLogin(loc, privacy.LoginPrivate)
			template := transitionTemplate(t, r, loc)
			requirePrivateSessionProjection(t, template, r.options.PrivateSessionDSNClass)
			account := r.options.Pod.ServiceAccount
			if role == claim.RoleController {
				account = r.options.Pod.ControllerServiceAccount
			}
			if template.Spec.ServiceAccountName != account {
				t.Fatalf("private %s changed the configured own account: %s, want %s", role, template.Spec.ServiceAccountName, account)
			}
			key, value := projectedPlacementKey(t, r, template, loc.Sandbox.Namespace, "OPENAI_API_KEY")
			if key != "GATEWAY_KEY" || value != "configured-gateway-sentinel" {
				t.Fatalf("private %s changed its unrelated provider: %s/%s", role, key, value)
			}
			if pointer := r.sessionPointer(role, 1); pointer != ompsessions.PrivateDSNFile {
				t.Fatalf("private %s child's session pointer = %q", role, pointer)
			}
		}
		noProviderReads(t, r)
	}
	t.Run("podMountsThePrivateClassAlone", func(t *testing.T) { check(t, postgres) })
	t.Run("publicStoreModeIgnored", func(t *testing.T) {
		for _, store := range []ompsessions.Store{postgres, {Kind: ompsessions.StoreCloudSQLIAM, Database: ompsessions.Database{Instance: "example-project:us-central1:example-instance", Name: "public_sessions", User: "public-writer@example-project.iam", ImpersonateServiceAccount: "public-writer@example-project.iam.gserviceaccount.com", WriterAudience: "//iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/session-pool/providers/session-provider"}}} {
			t.Run(string(store.Kind), func(t *testing.T) { check(t, store) })
		}
	})
	t.Run("publicPodNeverMountsThePrivateClass", func(t *testing.T) {
		r := newTransitionRig(t, dispatch.PrivacyPublic, nil, true, func(o *sandbox.Options) { o.SessionStore = postgres })
		seedPlacementProviders(r)
		for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
			loc := r.launch(role, 1)
			r.requireLogin(loc, privacy.LoginPublic)
			template := transitionTemplate(t, r, loc)
			for _, volume := range template.Spec.Volumes {
				if volume.CSI != nil && volume.CSI.VolumeAttributes["secretProviderClass"] == r.options.PrivateSessionDSNClass {
					t.Fatal("public work mounted the private login's class")
				}
			}
			key, value := projectedPlacementKey(t, r, template, loc.Sandbox.Namespace, ompsessions.DSNFileName)
			if key != "PUBLIC_SESSION_DSN" || value != "public-owner-login" {
				t.Fatalf("public session projection = %s/%s", key, value)
			}
			if got := r.sessionPointer(role, 1); got != path.Join(sandbox.ProvidersDir, ompsessions.DSNFileName) {
				t.Fatalf("public child's session pointer = %q", got)
			}
		}
		noProviderReads(t, r)
	})
	t.Run("noPrivateLoginConfiguredHolds", func(t *testing.T) {
		for _, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
			t.Run(string(state), func(t *testing.T) {
				stamp := time.Now().UTC()
				r := newTransitionRig(t, state, &stamp, true, func(o *sandbox.Options) { o.PrivateSessionDSNClass = "" })
				for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
					if _, err := r.runtime.Spawn(r.ctx, r.spec(role, 1)); err == nil {
						t.Fatalf("%s started without a private login", role)
					}
				}
				if reason := r.gate.LaunchHold(r.ctx); reason != privacy.PrivateLoginUnconfigured {
					t.Fatalf("missing-login hold = %s", reason)
				}
				if err := r.runtime.EnsureRepositoryCache(r.ctx, r.spec(claim.RoleReviewer, 1).Repository); err == nil {
					t.Fatal("a repository cache started without a configured private login")
				}
				probe, err := imageProbe(r.cfg, prompts.RoleReferences())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.runtime.ProbeImage(r.ctx, probe); err == nil {
					t.Fatal("an image probe started without a configured private login")
				}
				r.api.mu.Lock()
				defer r.api.mu.Unlock()
				if len(r.api.created) != 0 {
					t.Fatalf("missing private login created Sandboxes: %v", r.api.created)
				}
			})
		}
	})
	t.Run("daemonSignsInAsThePrivateLogin", func(t *testing.T) {
		r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true)
		transcript := newPlacementTranscript(t, r)
		transcript.launch(true, 1)
		transcript.firstWriteUses(true)
		transcript.requireLoginConnections(true)
	})
	t.Run("daemonClosesItsPrivateConnectionsBeforeItConfirms", func(t *testing.T) { runPlacementDrain(t, true, false, true) })
}

func TestThePrivateURLReachesNoSecret(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"closing", "private", "returnToPublic"} {
		t.Run(state, func(t *testing.T) {
			var r *transitionRig
			if state == "returnToPublic" {
				r = runPlacementDrain(t, true, false, true)
			} else {
				stamp := time.Now().UTC()
				r = newTransitionRig(t, dispatch.PrivacyState(state), &stamp, true)
				transcript := newPlacementTranscript(t, r)
				transcript.launch(true, 1)
				transcript.requireLoginConnections(true)
			}
			r.mu.Lock()
			writes := append([][]byte(nil), r.secretWrites...)
			r.mu.Unlock()
			if len(writes) == 0 {
				t.Fatal("the real runtime made no Secret writes to inspect")
			}
			for i, body := range writes {
				var value any
				if err := json.Unmarshal(body, &value); err != nil {
					t.Fatal(err)
				}
				if secretCarriesPrivateURL(value) {
					t.Errorf("daemon Secret write %d carried the private URL sentinel", i)
				}
			}
		})
	}
}

func secretCarriesPrivateURL(value any) bool {
	switch value := value.(type) {
	case string:
		if strings.Contains(value, privateSessionURLSentinel) {
			return true
		}
		decoded, _ := base64.StdEncoding.DecodeString(value)
		return strings.Contains(string(decoded), privateSessionURLSentinel)
	case []any:
		for _, item := range value {
			if secretCarriesPrivateURL(item) {
				return true
			}
		}
	case map[string]any:
		for _, item := range value {
			if secretCarriesPrivateURL(item) {
				return true
			}
		}
	}
	return false
}
