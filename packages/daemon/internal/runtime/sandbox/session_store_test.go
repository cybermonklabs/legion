package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shim"
)

var (
	postgresStore = ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "SESSION_DSN"}
	cloudSQLStore = ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM, Database: ompsessions.Database{
		Instance: "example-project:us-central1:example-instance",
		Name:     "legion_sessions",
		User:     "legion-sessions@example-project.iam",
	}}
	cloudSQLImpersonatingStore = func() ompsessions.Store {
		store := cloudSQLStore
		store.Database.ImpersonateServiceAccount = "legion-sessions@example-project.iam.gserviceaccount.com"
		return store
	}()
	cloudSQLWriterStore = func() ompsessions.Store {
		store := cloudSQLImpersonatingStore
		store.Database.WriterAudience = testWriterAudience
		return store
	}()
)

const testWriterAudience = "//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/legion-writers/providers/legion-cluster"

func providersItems(pod corev1.PodSpec) []corev1.KeyToPath {
	for _, volume := range pod.Volumes {
		if volume.Name == providersVolume && volume.Secret != nil {
			return volume.Secret.Items
		}
	}
	return nil
}

func TestASessionDatabaseIsWhereEveryRoleKeepsItsSession(t *testing.T) {
	t.Parallel()
	projection := corev1.KeyToPath{Key: "SESSION_DSN", Path: "OMP_SESSION_SQL_DSN"}
	proxyFlags := []string{
		"--session-instance", cloudSQLStore.Database.Instance,
		"--session-database", cloudSQLStore.Database.Name,
		"--session-user", cloudSQLStore.Database.User,
	}
	impersonatingFlags := slices.Concat(proxyFlags, []string{
		"--session-impersonate-service-account", cloudSQLImpersonatingStore.Database.ImpersonateServiceAccount,
	})
	writerFlags := slices.Concat(impersonatingFlags, []string{"--session-writer-audience", testWriterAudience})
	databaseFile := func(g uint64) string { return generationDir(g) + "/OMP_SESSION_SQL_DSN" }
	for _, tc := range []struct {
		name      string
		store     ompsessions.Store
		dsnFile   func(generation uint64) string
		projected bool
		proxy     []string
	}{
		{name: "postgres", store: postgresStore, dsnFile: func(uint64) string { return ProvidersDir + "/OMP_SESSION_SQL_DSN" }, projected: true},
		{name: "cloudsql-iam", store: cloudSQLStore, dsnFile: databaseFile, proxy: proxyFlags},
		{name: "cloudsql-iam impersonating a service account", store: cloudSQLImpersonatingStore, dsnFile: databaseFile, proxy: impersonatingFlags},
		{name: "cloudsql-iam impersonating it with the writer token", store: cloudSQLWriterStore, dsnFile: databaseFile, proxy: writerFlags},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			opts.SessionStore = tc.store
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			for name, spec := range map[string]runtime.SpawnSpec{"a workflow role": workerSpec(t), "the controller": controllerSpec(t)} {
				t.Run(name, func(t *testing.T) {
					worker := workerOf(t, r, spec)
					env := envOf(worker)
					pod := podOf(t, r, spec)
					items := providersItems(pod)
					if got := slices.Contains(items, projection); got != tc.projected {
						t.Errorf("the providers volume projects the session key: %t (%v), want %t", got, items, tc.projected)
					}
					podLauncher := containerNamed(t, pod, worker.Name)
					wantFlags, flags := tc.proxy != nil, tc.proxy
					if !wantFlags {
						flags = proxyFlags
					}
					if got := containsSequence(podLauncher.Command, flags); got != wantFlags {
						t.Errorf("the pod's launcher carries the session proxy's flags %q: %t (%q), want %t", flags, got, podLauncher.Command, wantFlags)
					}
					impersonates := tc.store.Database.ImpersonateServiceAccount != ""
					if got := slices.Contains(podLauncher.Command, "--session-impersonate-service-account"); got != impersonates {
						t.Errorf("the pod's launcher carries --session-impersonate-service-account: %t (%q), want %t", got, podLauncher.Command, impersonates)
					}
					writes := tc.store.Database.WriterAudience != ""
					if got := slices.Contains(podLauncher.Command, "--session-writer-audience"); got != writes {
						t.Errorf("the pod's launcher carries --session-writer-audience: %t (%q), want %t", got, podLauncher.Command, writes)
					}
					dsnFile := tc.dsnFile(spec.Generation)
					if env["OMP_SESSION_STORAGE"] != "sql" || env["OMP_SESSION_SQL_DSN_FILE"] != dsnFile {
						t.Errorf("OMP_SESSION_STORAGE = %q, OMP_SESSION_SQL_DSN_FILE = %q; want sql and %s",
							env["OMP_SESSION_STORAGE"], env["OMP_SESSION_SQL_DSN_FILE"], dsnFile)
					}
					held := dsnFile
					if _, rolesDir := flagValue(podLauncher.Command, "--roles-dir"); rolesDir {
						held = strings.Replace(dsnFile, LauncherPrivateDir, roleDir(spec.Role)+"/private", 1)
					}
					switch tc.store.Kind {
					case ompsessions.StorePostgres:
						mount := mountHolding(worker, dsnFile)
						if mount == nil || mount.Name != providersVolume || !mount.ReadOnly {
							t.Errorf("%s is held by %+v, want the providers volume read-only", dsnFile, mount)
						}
					case ompsessions.StoreCloudSQLIAM:
						mount := mountHolding(podLauncher, held)
						volume := roleRuntimeVolume
						if spec.Role == claim.RoleController {
							volume = roleVolume(claim.SlotVolumePrivate, spec.Role)
						}
						if mount == nil || mount.Name != volume || mount.ReadOnly {
							t.Errorf("%s is held by %+v, want the role's writable private volume: its launcher writes the URL there", held, mount)
						}
					}
					if !slices.Contains(worker.Command, "--provider-env-dir") && tc.store.Kind == ompsessions.StorePostgres {
						t.Errorf("the shim is not told the providers directory: %q", worker.Command)
					}
				})
			}
			probe := r.probeManifest("legion-probe", ImageProbe{Contract: 5}, time.Time{}).Spec.PodTemplate.Spec
			if got := slices.Contains(providersItems(probe), projection); got != tc.projected {
				t.Errorf("the probe pod mounts the session database's key: %t, want %t", got, tc.projected)
			}
			probeEnv := envOf(containerNamed(t, probe, probeContainer))
			if probeEnv["OMP_SESSION_STORAGE"] != "" {
				t.Errorf("the probe pod's Oh My Pi is told a session store: %v", probeEnv)
			}
			if _, set := probeEnv["OMP_SESSION_SQL_DSN_FILE"]; set != tc.projected {
				t.Errorf("the probe pod is told a session pointer: %t (%v), want %t: it is the mounted key's alone", set, probeEnv, tc.projected)
			}
			if tc.store.Kind == ompsessions.StorePostgres {
				for container, env := range map[string]map[string]string{"the probe": probeEnv, "a worker": envOf(workerOf(t, r, workerSpec(t)))} {
					exported := providersExported(t, env)
					for _, pair := range exported {
						if strings.Contains(pair, "secret@") {
							t.Errorf("%s exports the session database's URL into Oh My Pi's environment: %q", container, exported)
						}
					}
				}
			}
		})
	}
}

func TestSessionDatabasePassesTheOperatorsTableCreationSetting(t *testing.T) {
	t.Parallel()
	for _, store := range []ompsessions.Store{postgresStore, cloudSQLStore} {
		for _, off := range []bool{true, false} {
			opts := testOptions()
			opts.SessionStore = store
			if off {
				opts.Pod.Env = map[string]string{ompsessions.CreateTableVariable: "0"}
			}
			r, err := configure(opts)
			if err != nil {
				t.Fatalf("%s table creation off %t: %v", store.Kind, off, err)
			}
			for name, spec := range map[string]runtime.SpawnSpec{
				"workflow role": workerSpec(t),
				"controller":    controllerSpec(t),
			} {
				env := envOf(workerOf(t, r, spec))
				got, present := env[ompsessions.CreateTableVariable]
				if env[ompsessions.StorageVariable] != ompsessions.SQLStorage || present != off || (off && got != "0") {
					t.Errorf("%s %s table creation off %t: storage %q, setting %q (present %t)",
						store.Kind, name, off, env[ompsessions.StorageVariable], got, present)
				}
			}
		}
	}
}

func containsSequence(argv, want []string) bool {
	for i := range argv {
		if i+len(want) <= len(argv) && slices.Equal(argv[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

func providersExported(t *testing.T, env map[string]string) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "OMP_SESSION_SQL_DSN"), []byte("postgres://legion:secret@db.internal.example/sessions\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exported, err := shim.ReadProviderEnv(dir, func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	return exported
}

func withoutSessionKey(pod *corev1.Pod) *corev1.Pod {
	out := pod.DeepCopy()
	for i, volume := range out.Spec.Volumes {
		if volume.Name != providersVolume || volume.Secret == nil {
			continue
		}
		out.Spec.Volumes[i].Secret.Items = slices.DeleteFunc(slices.Clone(volume.Secret.Items), func(item corev1.KeyToPath) bool {
			return item.Path == ompsessions.DSNFileName
		})
	}
	return out
}

func TestAPodsSessionStoreIsReadFromItsThreeRequiredFlags(t *testing.T) {
	t.Parallel()
	three := []string{
		"--session-instance", cloudSQLStore.Database.Instance,
		"--session-database", cloudSQLStore.Database.Name,
		"--session-user", cloudSQLStore.Database.User,
	}
	for _, tc := range []struct {
		name  string
		store ompsessions.Store
		proxy []string
	}{
		{"signing in as the pod itself", cloudSQLStore, three},
		{"impersonating a service account", cloudSQLImpersonatingStore, slices.Concat(three, []string{
			"--session-impersonate-service-account", cloudSQLImpersonatingStore.Database.ImpersonateServiceAccount,
		})},
		{"impersonating a service account with the writer token", cloudSQLWriterStore, slices.Concat(three, []string{
			"--session-impersonate-service-account", cloudSQLWriterStore.Database.ImpersonateServiceAccount,
			"--session-writer-audience", testWriterAudience,
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			opts.SessionStore = tc.store
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			for name, spec := range map[string]runtime.SpawnSpec{"an issue pod": workerSpec(t), "the controller's pod": controllerSpec(t)} {
				t.Run(name, func(t *testing.T) {
					kind, key, proxy := heldSessionStore(podOf(t, r, spec))
					if kind != ompsessions.StoreCloudSQLIAM || key != "" || !slices.Equal(proxy, tc.proxy) {
						t.Errorf("heldSessionStore = %s, key %q, proxy %q; want %s, no key, proxy %q",
							kind, key, proxy, ompsessions.StoreCloudSQLIAM, tc.proxy)
					}
				})
			}
		})
	}
}

func TestAPodUnderAnotherSessionStoreHasDrifted(t *testing.T) {
	t.Parallel()
	runtimeFor := func(store ompsessions.Store) *Runtime {
		t.Helper()
		opts := testOptions()
		opts.SessionStore = store
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	postgres := runtimeFor(postgresStore)
	otherKey := runtimeFor(ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "OTHER_SESSION_DSN"})
	cloudSQL := runtimeFor(cloudSQLStore)
	impersonating := runtimeFor(cloudSQLImpersonatingStore)
	moved := func(edit func(*ompsessions.Database)) *Runtime {
		database := cloudSQLStore.Database
		edit(&database)
		return runtimeFor(ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM, Database: database})
	}
	otherAccount := moved(func(d *ompsessions.Database) {
		d.ImpersonateServiceAccount = "legion-sessions-next@example-project.iam.gserviceaccount.com"
	})
	pod := func(r *Runtime) *corev1.Pod { return &corev1.Pod{Spec: podOf(t, r, workerSpec(t))} }
	fileStorePod := withoutSessionKey(pod(postgres))
	for name, tc := range map[string]struct {
		r     *Runtime
		pod   *corev1.Pod
		moved bool
	}{
		"a file-store pod under postgres":                 {postgres, fileStorePod, true},
		"a postgres pod under another key":                {otherKey, pod(postgres), true},
		"a file-store pod under cloudsql-iam":             {cloudSQL, fileStorePod, true},
		"a postgres pod under cloudsql-iam":               {cloudSQL, pod(postgres), true},
		"a cloudsql-iam pod under postgres":               {postgres, pod(cloudSQL), true},
		"a cloudsql-iam pod under another instance":       {moved(func(d *ompsessions.Database) { d.Instance = "example-project:us-central1:other-instance" }), pod(cloudSQL), true},
		"a cloudsql-iam pod under another database":       {moved(func(d *ompsessions.Database) { d.Name = "legion_sessions_next" }), pod(cloudSQL), true},
		"a cloudsql-iam pod under another login":          {moved(func(d *ompsessions.Database) { d.User = "legion-sessions-next@example-project.iam" }), pod(cloudSQL), true},
		"a cloudsql-iam pod without an account under one": {impersonating, pod(cloudSQL), true},
		"a cloudsql-iam pod with an account under none":   {cloudSQL, pod(impersonating), true},
		"a cloudsql-iam pod under another account":        {otherAccount, pod(impersonating), true},
		"a postgres pod under the same key":               {postgres, pod(postgres), false},
		"a cloudsql-iam pod under the same database":      {cloudSQL, pod(cloudSQL), false},
		"a cloudsql-iam pod under the same account":       {impersonating, pod(impersonating), false},
	} {
		t.Run(name, func(t *testing.T) {
			moved := tc.r.driftedInPod(tc.pod, workerSpec(t).Role)
			if got := slices.ContainsFunc(moved, func(m movedAddress) bool { return m.where == "the session store" }); got != tc.moved {
				t.Errorf("driftedInPod = %v, want the session store moved %t", moved, tc.moved)
			}
		})
	}
}

func TestTheProvidersDirectoryIsToldWhereThePodMountsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		store   ompsessions.Store
		keys    map[string]string
		mounted bool
	}{
		{"cloudsql-iam with no provider key", cloudSQLStore, nil, false},
		{"cloudsql-iam with a provider key", cloudSQLStore, map[string]string{"ANTHROPIC_API_KEY": "anthropic"}, true},
		{"postgres with no provider key", postgresStore, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			opts.SessionStore, opts.ProviderKeys = tc.store, tc.keys
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			l := launchOf(t, r, workerSpec(t))
			argv := launcherCommand(l, r).Argv
			probe := r.probeManifest(probeSandboxName, ImageProbe{Contract: 5, RoleReferences: testRoleReferences}, time.Time{}).Spec.PodTemplate.Spec
			for _, site := range []struct {
				name    string
				pod     corev1.PodSpec
				command []string
			}{
				{"a role's shim", r.podTemplate(l).Spec, argv[:slices.Index(argv, "--")]},
				{"the image probe", probe, containerNamed(t, probe, probeContainer).Command},
			} {
				t.Run(site.name, func(t *testing.T) {
					if got := containsSequence(site.command, []string{"--provider-env-dir", ProvidersDir}); got != tc.mounted {
						t.Errorf("told --provider-env-dir %s: %t (%q), want %t", ProvidersDir, got, site.command, tc.mounted)
					}
					volume := slices.ContainsFunc(site.pod.Volumes, func(v corev1.Volume) bool { return v.Name == providersVolume })
					var mounting []string
					for _, c := range slices.Concat(site.pod.InitContainers, site.pod.Containers) {
						if slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == providersVolume || m.MountPath == ProvidersDir }) {
							mounting = append(mounting, c.Name)
						}
					}
					if volume != tc.mounted || (len(mounting) > 0) != tc.mounted {
						t.Errorf("the pod holds the providers volume: %t, mounted by %q; want %t", volume, mounting, tc.mounted)
					}
				})
			}
		})
	}
}

func TestAClaudeWorkerIsToldTheSessionStoreAsAnOhMyPiWorkerIs(t *testing.T) {
	t.Parallel()
	for _, store := range []ompsessions.Store{postgresStore, cloudSQLStore} {
		t.Run(string(store.Kind), func(t *testing.T) {
			opts := testOptions()
			opts.SessionStore = store
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			claude := envOf(workerOf(t, r, claudeWorkerSpec(t)))
			omp := envOf(workerOf(t, r, workerSpec(t)))
			for _, name := range sessionStoreVariables {
				if claude[name] == "" || claude[name] != omp[name] {
					t.Errorf("a Claude worker is told %s=%q, want %q as the Oh My Pi worker is", name, claude[name], omp[name])
				}
			}
			if store.Kind != ompsessions.StorePostgres {
				return
			}
			for _, pair := range providersExported(t, claude) {
				if strings.Contains(pair, "secret@") {
					t.Errorf("a Claude worker's shim exports the session database's URL into its environment: %q", pair)
				}
			}
		})
	}
}

func TestAClaudeStartCommandGatesItsBridgeOnTheLaunchersSaveWhereTheDiskDiesWithThePod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		block SandboxConfig
		gated bool
	}{
		{name: "a gVisor pod", block: SandboxConfig{}, gated: true},
		{name: "a microVM pod that keeps no volume", block: SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}, gated: true},
		{name: "a microVM pod that keeps its volume", block: SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := sandboxRuntime(t, tc.block)
			startEnv := func(spec runtime.SpawnSpec) map[string]string {
				env := map[string]string{}
				for _, entry := range launcherCommand(launchOf(t, r, spec), r).Env {
					name, value, _ := strings.Cut(entry, "=")
					env[name] = value
				}
				return env
			}
			for name, spec := range map[string]runtime.SpawnSpec{"fresh": claudeWorkerSpec(t), "resuming": claudeResumeSpec(t)} {
				value, named := startEnv(spec)[claudelaunch.SaveGateVariable]
				if tc.gated && value != "1" || !tc.gated && named {
					t.Errorf("a %s Claude start command names %s=%q (%t), want it set to 1: %t", name, claudelaunch.SaveGateVariable, value, named, tc.gated)
				}
			}
			omp := claudeWorkerSpec(t)
			omp.Backend = ""
			if value, named := startEnv(omp)[claudelaunch.SaveGateVariable]; named {
				t.Errorf("an Oh My Pi start command names %s=%q, want nothing", claudelaunch.SaveGateVariable, value)
			}
		})
	}
}

func TestAClaudeStartCommandNamesTheSessionItsLauncherKeeps(t *testing.T) {
	t.Parallel()
	for _, store := range []ompsessions.Store{postgresStore, cloudSQLStore} {
		t.Run(string(store.Kind), func(t *testing.T) {
			opts := testOptions()
			opts.SessionStore = store
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			startEnv := func(spec runtime.SpawnSpec) (map[string]string, launch) {
				l := launchOf(t, r, spec)
				env := map[string]string{}
				for _, entry := range launcherCommand(l, r).Env {
					name, value, _ := strings.Cut(entry, "=")
					env[name] = value
				}
				return env, l
			}
			fresh, l := startEnv(claudeWorkerSpec(t))
			argv := l.agentArgv(r.agent)
			at := slices.Index(argv, "--session-id")
			if at < 0 || at+1 == len(argv) || fresh[claudelaunch.SessionVariable] != argv[at+1] {
				t.Errorf("a fresh Claude start command names %s=%q, want the session its agent command starts in %q",
					claudelaunch.SessionVariable, fresh[claudelaunch.SessionVariable], argv)
			}
			resumeSpec := claudeResumeSpec(t)
			resumed, _ := startEnv(resumeSpec)
			if resumed[claudelaunch.SessionVariable] != claudeTranscriptID {
				t.Errorf("a resuming Claude start command names %s=%q, want the recorded transcript's %s",
					claudelaunch.SessionVariable, resumed[claudelaunch.SessionVariable], claudeTranscriptID)
			}
			ompOf := func(spec runtime.SpawnSpec) map[string]string {
				spec.Backend, spec.ResumeSessionFile = "", ""
				env, _ := startEnv(spec)
				return env
			}
			for name, tc := range map[string]struct{ claude, omp map[string]string }{
				"a fresh Claude":    {fresh, ompOf(claudeWorkerSpec(t))},
				"a resuming Claude": {resumed, ompOf(resumeSpec)},
			} {
				for _, variable := range sessionStoreVariables {
					if tc.claude[variable] == "" || tc.claude[variable] != tc.omp[variable] {
						t.Errorf("%s start command names %s=%q, want %q as the Oh My Pi one does", name, variable, tc.claude[variable], tc.omp[variable])
					}
				}
				if value, named := tc.omp[claudelaunch.SessionVariable]; named {
					t.Errorf("an Oh My Pi start command names %s=%q, want no Claude session", claudelaunch.SessionVariable, value)
				}
			}
			pod := r.podTemplate(l).Spec
			for _, c := range slices.Concat(pod.InitContainers, pod.Containers) {
				for _, v := range c.Env {
					if v.Name == claudelaunch.SessionVariable {
						t.Errorf("the pod's container %s carries %s=%q, want it in the start command alone", c.Name, v.Name, v.Value)
					}
				}
			}
		})
	}
}
