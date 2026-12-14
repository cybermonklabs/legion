package sandbox

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestEveryPodKindTakesItsLogin(t *testing.T) {
	t.Parallel()
	for _, store := range []ompsessions.Store{postgresStore, cloudSQLWriterStore} {
		for _, login := range []privacy.Login{privacy.LoginPublic, privacy.LoginPrivate} {
			name := string(store.Kind) + "/public"
			if login == privacy.LoginPrivate {
				name = string(store.Kind) + "/private"
			}
			t.Run(name, func(t *testing.T) {
				opts := testOptions()
				opts.SessionStore = store
				opts.PrivateSessionDSNClass = "project-private-login"
				opts.Pod.ServiceAccount = "project-pod"
				opts.Pod.ControllerServiceAccount = "project-controller"
				opts.ProviderKeys = map[string]string{"PROVIDER_SETTING": "provider-setting", "ENVOY_TOKEN": "shared-envoy"}
				opts.ProvidersSecrets = []string{"NATS_NKEY_SEED"}
				opts.LaunchSecrets = []string{"NATS_NKEY_SEED"}
				reader := &placementStateReader{state: loginState(login)}
				opts.Privacy = privacy.New(testProject, reader, privacy.Options{PrivateLoginConfigured: true})
				opts.Privacy.Refresh(context.Background())
				r, err := configure(opts)
				if err != nil {
					t.Fatal(err)
				}
				operatorOpts := opts
				operatorOpts.Pod = operatorRouteFixture(t)
				operator, err := configure(operatorOpts)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range []struct {
					name    string
					build   func() corev1.PodSpec
					account string
					session bool
				}{
					{"role", func() corev1.PodSpec { return podOf(t, r, workerSpec(t)) }, "project-pod", true},
					{"controller", func() corev1.PodSpec { return podOf(t, r, controllerSpec(t)) }, "project-controller", true},
					{"probe", func() corev1.PodSpec {
						return r.probeManifest("probe", ImageProbe{login: login}, time.Time{}).Spec.PodTemplate.Spec
					}, "project-pod", true},
					{"operator", func() corev1.PodSpec { return podOf(t, operator, childSpec(t)) }, "operator-account", true},
					{"cache", func() corev1.PodSpec { return r.cacheManifest(workerSpec(t).Repository).Spec.PodTemplate.Spec }, "project-pod", false},
				} {
					t.Run(row.name, func(t *testing.T) {
						pod := row.build()
						if pod.ServiceAccountName != row.account {
							t.Fatalf("account = %q, want %q", pod.ServiceAccountName, row.account)
						}
						private := row.session && login == privacy.LoginPrivate
						var mounted bool
						for _, volume := range pod.Volumes {
							if volume.Name == "private-session-dsn" {
								mounted = true
								if !private || volume.CSI == nil || volume.CSI.Driver != "secrets-store-gke.csi.k8s.io" || volume.CSI.ReadOnly == nil || !*volume.CSI.ReadOnly || volume.CSI.VolumeAttributes["secretProviderClass"] != "project-private-login" {
									t.Fatalf("private volume = %+v", volume)
								}
							}
							if private && volume.Name == sessionWriterTokenVolume {
								t.Fatal("private pod carries the public writer token")
							}
						}
						if mounted != private {
							t.Fatalf("private volume present = %t, want %t", mounted, private)
						}
						if !row.session && podSessionLogin(&pod) != privacy.LoginNone {
							t.Fatal("cache pod carries session-login evidence")
						}
						if private {
							if got := podSessionLogin(&pod); got != privacy.LoginPrivate {
								t.Fatalf("actual login = %v", got)
							}
							for _, item := range providersItems(pod) {
								if item.Key == store.DSNSecretKey() || item.Path == ompsessions.DSNFileName || envoyBearer(item.Path) {
									t.Fatalf("private pod projects public session key: %+v", item)
								}
							}
							for _, c := range pod.Containers {
								if env := envOf(c); env["ENVOY_TOKEN"] != "" || env["ENVOY_TOKEN_FILE"] != "" {
									t.Fatalf("private container carries a shared Envoy bearer: %+v", env)
								}
								for _, flag := range append(sessionProxyFlagNames[:], sessionProxyAccountFlag, sessionWriterAudienceFlag) {
									if slices.Contains(c.Command, flag) {
										t.Fatalf("private command carries %s", flag)
									}
								}
								mount := mountHolding(c, ompsessions.PrivateDSNFile)
								if mount == nil || mount.Name != "private-session-dsn" || !mount.ReadOnly {
									t.Fatalf("private file mount = %+v", mount)
								}
							}
						}
						if row.session {
							items := providersItems(pod)
							if !slices.Contains(items, corev1.KeyToPath{Key: "provider-setting", Path: "PROVIDER_SETTING"}) || !slices.Contains(items, corev1.KeyToPath{Key: "NATS_NKEY_SEED", Path: "NATS_NKEY_SEED"}) {
								t.Fatalf("unrelated provider projections lost: %+v", items)
							}
							if row.name == "operator" {
								c := pod.Containers[0]
								if mount := mountHolding(c, "/var/run/operator/token"); mount == nil || mount.Name != "operator-token" {
									t.Fatalf("operator model identity lost: %+v", c.VolumeMounts)
								}
							}
						}
					})
				}
				for _, spec := range []runtime.SpawnSpec{workerSpec(t), controllerSpec(t)} {
					l, err := r.prepare(spec)
					if err != nil {
						t.Fatal(err)
					}
					env := r.mainEnvironment(l)
					if login == privacy.LoginPrivate && envOf(corev1.Container{Env: env})[ompsessions.DSNFileVariable] != "/var/run/legion/private-session-dsn/OMP_SESSION_SQL_DSN" {
						t.Fatalf("private child environment = %+v", env)
					}
				}
			})
		}
	}
}

func loginState(login privacy.Login) dispatch.Privacy {
	if login == privacy.LoginPrivate {
		return dispatch.Privacy{State: dispatch.PrivacyPrivate}
	}
	return dispatch.Privacy{State: dispatch.PrivacyPublic}
}
