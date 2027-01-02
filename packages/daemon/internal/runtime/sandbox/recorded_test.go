package sandbox

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	testRecordedReader  = "transcript-reader@example-project.iam.gserviceaccount.com"
	testRecordedLogin   = "transcript-reader@example-project.iam"
	testRecordedSession = "0198f00d-0000-7000-8000-00000000c0de"
)

// recordedOptions selects the controller's Sandbox for the recorded start, on the Cloud SQL IAM
// writer store, with an agent-secrets broker that trades the Envoy exchange identity.
func recordedOptions(o *Options) {
	o.SessionStore = cloudSQLWriterStore
	o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour,
		ExchangeAudience: testExchangeAudience}
	o.Pod.RecordedControllerSandbox = SandboxName(controllerToken)
	o.Pod.RecordedReaderServiceAccount = testRecordedReader
}

// unselectedOptions is recordedOptions with the opt-in unset.
func unselectedOptions(o *Options) {
	recordedOptions(o)
	o.Pod.RecordedControllerSandbox, o.Pod.RecordedReaderServiceAccount = "", ""
}

// withOperatorEnv adds name to the operator's pod env.
func withOperatorEnv(name string) func(*Options) {
	return func(o *Options) {
		env := map[string]string{name: "operator"}
		maps.Copy(env, o.Pod.Env)
		o.Pod.Env = env
	}
}

func recordedRuntime(t *testing.T, edits ...func(*Options)) *Runtime {
	t.Helper()
	opts := goldenOptions()
	for _, edit := range edits {
		edit(&opts)
	}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func withRecordedStarts() rigOption { return func(g *rig, _ *Options) { g.recordedStarts = true } }

// recordOnPod stands in for the Sessions recorder: once the Sandbox's pod exists it publishes id in
// the pod's agent-session/omp-session annotation.
func recordOnPod(g *rig, name, id string) {
	go func() {
		for g.ctx.Err() == nil {
			pod, err := g.kube.CoreV1().Pods(testNamespace).Get(g.ctx, name, metav1.GetOptions{})
			if err == nil {
				if pod.Annotations[recordedSessionAnnotation] == id {
					return
				}
				pod.Annotations = maps.Clone(pod.Annotations)
				if pod.Annotations == nil {
					pod.Annotations = map[string]string{}
				}
				pod.Annotations[recordedSessionAnnotation] = id
				if _, err := g.kube.CoreV1().Pods(testNamespace).Update(g.ctx, pod, metav1.UpdateOptions{}); err == nil {
					return
				}
			}
			select {
			case <-g.ctx.Done():
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
}

func fieldEnv(name, field string) corev1.EnvVar {
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: field}}}
}

func withoutVolumes(volumes []corev1.Volume, names ...string) []corev1.Volume {
	return slices.DeleteFunc(slices.Clone(volumes), func(v corev1.Volume) bool { return slices.Contains(names, v.Name) })
}

// captureRecorded writes value as JSON below LEGION_TEST_RECORDED_CAPTURE_DIR when that is set, so a run
// keeps what the test compared.
func captureRecorded(t *testing.T, name string, value any) {
	t.Helper()
	dir := os.Getenv("LEGION_TEST_RECORDED_CAPTURE_DIR")
	if dir == "" {
		return
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

func agentWords(start shimwire.LauncherStart) []string {
	at := slices.Index(start.Argv, "--")
	if at < 0 {
		return nil
	}
	return start.Argv[at+1:]
}

func holdsSelector(words []string) bool {
	return slices.ContainsFunc(words, func(w string) bool {
		return w == shimwire.SelectorSessionID || w == shimwire.SelectorResume ||
			strings.HasPrefix(w, shimwire.SelectorSessionID+"=") || strings.HasPrefix(w, shimwire.SelectorResume+"=")
	})
}

func TestRecordedControllerStart(t *testing.T) {
	t.Parallel()

	t.Run("selected-render", func(t *testing.T) {
		t.Parallel()
		selected, plain := recordedRuntime(t, recordedOptions), recordedRuntime(t, unselectedOptions)
		sl, pl := launchOf(t, selected, controllerSpec(t)), launchOf(t, plain, controllerSpec(t))
		if !sl.recordedStart || pl.recordedStart {
			t.Fatalf("the selected controller's launch reads as recorded %t and the unselected one's %t, want true and false", sl.recordedStart, pl.recordedStart)
		}
		st, pt := selected.podTemplate(sl), plain.podTemplate(pl)
		sc, pc := containerNamed(t, st.Spec, runtime.ControllerPodContainer), containerNamed(t, pt.Spec, runtime.ControllerPodContainer)
		prefix := []string{"/usr/local/bin/theorem-session", "agent-start", "--shape", "session",
			"--pod-annotations-file", "/var/run/legion/roles/recorded-pod/annotations",
			"--store-dsn-file", "/var/run/legion/roles/recorded-reader/store.dsn", "--"}
		if want := slices.Concat(prefix, pc.Command); !slices.Equal(sc.Command, want) {
			t.Errorf("the selected launcher runs\n%q\nwant agent-start before the unselected launcher's own argv:\n%q", sc.Command, want)
		}
		if want := append(slices.Clone(pc.Env), fieldEnv("AGENT_SESSION_POD_NAME", "metadata.name"),
			fieldEnv("AGENT_SESSION_POD_UID", "metadata.uid"), fieldEnv("AGENT_SESSION_POD_NAMESPACE", "metadata.namespace")); !reflect.DeepEqual(sc.Env, want) {
			t.Errorf("the selected launcher's env is\n%+v\nwant the unselected one's and the pod's name, UID and namespace from the Downward API:\n%+v", sc.Env, want)
		}
		if want := append(slices.Clone(pc.VolumeMounts),
			corev1.VolumeMount{Name: "recorded-pod", MountPath: "/var/run/legion/roles/recorded-pod", ReadOnly: true},
			corev1.VolumeMount{Name: "recorded-reader", MountPath: "/var/run/legion/roles/recorded-reader", ReadOnly: true},
			corev1.VolumeMount{Name: "recorded-reader-config", MountPath: "/var/run/legion/roles/recorded-reader/store.dsn", SubPath: "store.dsn", ReadOnly: true},
		); !reflect.DeepEqual(sc.VolumeMounts, want) {
			t.Errorf("the selected launcher mounts\n%+v\nwant\n%+v", sc.VolumeMounts, want)
		}
		rest := sc
		rest.Command, rest.Env, rest.VolumeMounts = pc.Command, pc.Env, pc.VolumeMounts
		if !reflect.DeepEqual(rest, pc) {
			t.Errorf("the selected launcher container differs beyond its command, env and mounts:\n%+v\nwant\n%+v", rest, pc)
		}
		if len(pt.Spec.InitContainers) != 0 || len(st.Spec.InitContainers) != 1 {
			t.Fatalf("the controller pods hold %d and %d init containers, want none unselected and the proxy alone selected", len(pt.Spec.InitContainers), len(st.Spec.InitContainers))
		}
		proxy := st.Spec.InitContainers[0]
		wantArgs := []string{"--private-ip", "--auto-iam-authn", "--lazy-refresh", "--impersonate-service-account=" + testRecordedReader,
			"--enable-builtin-metrics=false", cloudSQLWriterStore.Database.Instance + "?unix-socket-path=/var/run/legion/roles/recorded-reader"}
		switch {
		case proxy.Name != "recorded-reader-proxy" || proxy.Image != recordedProxyImage || !strings.Contains(proxy.Image, "@sha256:"):
			t.Errorf("the proxy is %s from %s, want recorded-reader-proxy from the pinned image", proxy.Name, proxy.Image)
		case !slices.Equal(proxy.Args, wantArgs) || len(proxy.Command) != 0 || len(proxy.Ports) != 0 || len(proxy.Env) != 0:
			t.Errorf("the proxy runs %q %q with ports %v and env %v, want the image's entry with %q and no port or env", proxy.Command, proxy.Args, proxy.Ports, proxy.Env, wantArgs)
		case proxy.RestartPolicy == nil || *proxy.RestartPolicy != corev1.ContainerRestartPolicyAlways:
			t.Errorf("the proxy's restart policy is %v, want Always: a restartable sidecar", proxy.RestartPolicy)
		case !reflect.DeepEqual(proxy.VolumeMounts, []corev1.VolumeMount{{Name: "recorded-reader", MountPath: "/var/run/legion/roles/recorded-reader"}}):
			t.Errorf("the proxy mounts %+v, want the reader's directory alone", proxy.VolumeMounts)
		case !reflect.DeepEqual(proxy.SecurityContext, restrictedContainer()) || !reflect.DeepEqual(proxy.Resources.Requests, proxy.Resources.Limits):
			t.Errorf("the proxy's security context is %+v and resources %+v, want the restricted one and a guaranteed reservation", proxy.SecurityContext, proxy.Resources)
		}
		recorded := []string{"recorded-pod", "recorded-reader", "recorded-reader-config"}
		if got := withoutVolumes(st.Spec.Volumes, recorded...); !reflect.DeepEqual(got, pt.Spec.Volumes) {
			t.Errorf("the selected pod's other volumes are\n%+v\nwant the unselected pod's\n%+v", got, pt.Spec.Volumes)
		}
		byName := map[string]corev1.Volume{}
		for _, v := range st.Spec.Volumes {
			byName[v.Name] = v
		}
		annotations := byName["recorded-pod"].DownwardAPI
		if annotations == nil || len(annotations.Items) != 1 || annotations.Items[0].Path != "annotations" ||
			!reflect.DeepEqual(annotations.Items[0].FieldRef, &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.annotations"}) {
			t.Errorf("the recorded-pod volume is %+v, want the Downward API's whole metadata.annotations as annotations", byName["recorded-pod"])
		}
		if reader := byName["recorded-reader"].EmptyDir; reader == nil || reader.Medium != corev1.StorageMediumMemory {
			t.Errorf("the recorded-reader volume is %+v, want a memory-backed emptyDir", byName["recorded-reader"])
		}
		config := byName["recorded-reader-config"].DownwardAPI
		if config == nil || len(config.Items) != 1 || config.Items[0].Path != "store.dsn" || config.Items[0].FieldRef == nil ||
			config.Items[0].FieldRef.FieldPath != "metadata.annotations['legion.dev/recorded-reader-dsn']" {
			t.Errorf("the recorded-reader-config volume is %+v, want store.dsn from the legion.dev/recorded-reader-dsn annotation", byName["recorded-reader-config"])
		}
		wantDSN := "host=/var/run/legion/roles/recorded-reader port=5432 dbname=" + cloudSQLWriterStore.Database.Name +
			" user=" + testRecordedLogin + " sslmode=disable"
		if got := st.Metadata.Annotations["legion.dev/recorded-reader-dsn"]; got != wantDSN || strings.Contains(got, "password") {
			t.Errorf("the selected pod's reader settings are %q, want %q", got, wantDSN)
		}
		if _, held := pt.Metadata.Annotations["legion.dev/recorded-reader-dsn"]; held {
			t.Errorf("the unselected controller pod carries reader settings")
		}
		if got := builtRoles(st.Spec); !slices.Equal(got, []claim.Role{claim.RoleController}) {
			t.Errorf("the selected pod's roles read as %v through the agent-start prefix, want the controller alone", got)
		}
		if !startsRecorded(st.Spec) || startsRecorded(pt.Spec) {
			t.Errorf("startsRecorded reads the selected pod as %t and the unselected one as %t, want true and false", startsRecorded(st.Spec), startsRecorded(pt.Spec))
		}
		other := st.Spec
		other.InitContainers, other.Containers, other.Volumes = pt.Spec.InitContainers, pt.Spec.Containers, pt.Spec.Volumes
		if !reflect.DeepEqual(other, pt.Spec) {
			t.Errorf("the selected pod's spec differs beyond its containers and volumes")
		}
		start := launcherCommand(sl, selected)
		if start.Recorded != nil || holdsSelector(agentWords(start)) {
			t.Errorf("the selected controller's start before its pod is known carries %+v and the words %q, want no expectation and no selector", start.Recorded, agentWords(start))
		}
	})

	t.Run("unselected-pods", func(t *testing.T) {
		t.Parallel()
		selected, plain := recordedRuntime(t, recordedOptions), recordedRuntime(t, unselectedOptions)
		compared := 0
		for name, spec := range map[string]runtime.SpawnSpec{"tester": workerSpec(t), "architect": rootSpec(t)} {
			sl, pl := launchOf(t, selected, spec), launchOf(t, plain, spec)
			if sl.recordedStart {
				t.Errorf("the %s's launch reads as the recorded start", name)
			}
			st, pt := selected.podTemplate(sl), plain.podTemplate(pl)
			if !reflect.DeepEqual(st, pt) {
				t.Errorf("the %s's pod differs between the opt-in set and unset", name)
			}
			sl.omp.session = pl.omp.session
			if ss, ps := launcherCommand(sl, selected), launcherCommand(pl, plain); !reflect.DeepEqual(ss, ps) || ss.Recorded != nil {
				t.Errorf("the %s's start differs between the opt-in set and unset, or carries %+v", name, ss.Recorded)
			}
			captureRecorded(t, "nonselected-"+name+"-pod", st)
			compared++
		}
		sc, pc := selected.podTemplate(launchOf(t, selected, controllerSpec(t))), plain.podTemplate(launchOf(t, plain, controllerSpec(t)))
		exchange := func(spec corev1.PodSpec) (volumes []corev1.Volume, mounts []corev1.VolumeMount) {
			for _, v := range spec.Volumes {
				if v.Name == agentSecretsExchangeVolume {
					volumes = append(volumes, v)
				}
			}
			for _, m := range containerNamed(t, spec, runtime.ControllerPodContainer).VolumeMounts {
				if m.Name == agentSecretsExchangeVolume {
					mounts = append(mounts, m)
				}
			}
			return volumes, mounts
		}
		sv, sm := exchange(sc.Spec)
		pv, pm := exchange(pc.Spec)
		if len(pv) == 0 || len(pm) == 0 {
			t.Fatalf("UNKNOWN: the unselected controller pod projects %d exchange volumes and %d mounts, so the comparison enumerates nothing", len(pv), len(pm))
		}
		if !reflect.DeepEqual(sv, pv) || !reflect.DeepEqual(sm, pm) {
			t.Errorf("the selected controller's Envoy exchange input is %+v %+v, want the unselected one's %+v %+v", sv, sm, pv, pm)
		}
		sStart, pStart := launcherCommand(launchOf(t, selected, controllerSpec(t)), selected), launcherCommand(launchOf(t, plain, controllerSpec(t)), plain)
		for _, variable := range []string{machineIdentityVariable, machineTokenFileVariable} {
			got, want := startEnv(sStart)[variable], startEnv(pStart)[variable]
			if want == "" {
				t.Fatalf("UNKNOWN: the unselected controller's start names no %s", variable)
			}
			if got != want {
				t.Errorf("the selected controller's start names %s=%q, want %q", variable, got, want)
			}
		}
		captureRecorded(t, "envoy-exchange-input", map[string]any{"volumes": sv, "mounts": sm,
			machineIdentityVariable: startEnv(sStart)[machineIdentityVariable], machineTokenFileVariable: startEnv(sStart)[machineTokenFileVariable]})
		if compared != 2 {
			t.Fatalf("UNKNOWN: compared %d unselected pods, want 2", compared)
		}
	})

	t.Run("configure-refusals", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			edit func(*Options)
			want string
		}{
			"another sandbox":    {func(o *Options) { o.Pod.RecordedControllerSandbox = "legion-other-controller" }, "this project's controller runs in"},
			"no writer audience": {func(o *Options) { o.SessionStore = cloudSQLStore }, "with a writer audience"},
			"microvm controller": {func(o *Options) { o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()} }, "on gVisor only"},
			"no reader":          {func(o *Options) { o.Pod.RecordedReaderServiceAccount = "" }, "or neither"},
			"reader no account":  {func(o *Options) { o.Pod.RecordedReaderServiceAccount = "transcript-reader" }, "no Google service account's email"},
			"an operator volume of the recorded start": {func(o *Options) { o.Pod.Volumes = operatorVolumePod(recordedReaderVolume).Volumes },
				"runtime.kubernetes.pod.volumes[0].name " + recordedReaderVolume + " is a volume Legion puts in the controller's pod it starts through the Sessions recorder's agent-start"},
			"an operator variable of the recorded start": {withOperatorEnv("AGENT_SESSION_POD_UID"),
				"runtime.kubernetes.pod.env sets AGENT_SESSION_POD_UID, which Legion's runtime sets in the controller's pod it starts through the Sessions recorder's agent-start"},
		} {
			opts := goldenOptions()
			recordedOptions(&opts)
			tc.edit(&opts)
			if _, err := configure(opts); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: configure = %v, want a refusal saying %q", name, err, tc.want)
			}
		}
		opts := goldenOptions()
		recordedOptions(&opts)
		if _, err := configure(opts); err != nil {
			t.Fatalf("control: the valid opt-in is refused: %v", err)
		}
		// The names are reserved only while the opt-in is set, so a deployment without it keeps
		// every pod block it could load before.
		recordedRuntime(t, unselectedOptions, func(o *Options) { o.Pod.Volumes = operatorVolumePod(recordedReaderVolume).Volumes })
		recordedRuntime(t, unselectedOptions, withOperatorEnv("AGENT_SESSION_POD_UID"))
		// What CheckPod reserves is what the opt-in adds to the controller's pod.
		selected, plain := recordedRuntime(t, recordedOptions), recordedRuntime(t, unselectedOptions)
		sp, pp := selected.podTemplate(launchOf(t, selected, controllerSpec(t))).Spec, plain.podTemplate(launchOf(t, plain, controllerSpec(t))).Spec
		volumes, variables := map[string]bool{}, map[string]bool{}
		for _, v := range sp.Volumes {
			volumes[v.Name] = true
		}
		for _, v := range pp.Volumes {
			delete(volumes, v.Name)
		}
		for _, v := range containerNamed(t, sp, runtime.ControllerPodContainer).Env {
			variables[v.Name] = true
		}
		for _, v := range containerNamed(t, pp, runtime.ControllerPodContainer).Env {
			delete(variables, v.Name)
		}
		wantVariables := []string{}
		for _, v := range recordedPodEnv {
			wantVariables = append(wantVariables, v.name)
		}
		if got, want := slices.Sorted(maps.Keys(volumes)), slices.Sorted(slices.Values(recordedVolumeNames)); !slices.Equal(got, want) {
			t.Errorf("the opt-in adds the volumes %q to the controller's pod, and CheckPod reserves %q", got, want)
		}
		if got, want := slices.Sorted(maps.Keys(variables)), slices.Sorted(slices.Values(wantVariables)); !slices.Equal(got, want) {
			t.Errorf("the opt-in adds the variables %q to the controller's launcher, and CheckPod reserves %q", got, want)
		}
	})

	t.Run("bound-start", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withOptions(recordedOptions), withRecordedStarts())
		name := SandboxName(controllerToken)
		recordOnPod(g, name, testRecordedSession)
		spec := controllerSpec(t)
		loc := g.spawn(spec)
		start := lastStart(t, g, controllerToken)
		want := &shimwire.LauncherRecorded{SessionID: testRecordedSession, PodUID: loc.Sandbox.PodUID, Role: string(claim.RoleController), Generation: spec.Generation}
		if !reflect.DeepEqual(start.Recorded, want) {
			t.Fatalf("the controller's start carries %+v, want %+v", start.Recorded, want)
		}
		if err := start.Validate(); err != nil {
			t.Errorf("the recorded start frame is refused: %v", err)
		}
		if start.ResumeFile != "" || start.ResumeSession != "" || start.ResumeSessionID != "" || holdsSelector(agentWords(start)) {
			t.Errorf("the recorded start resumes %q/%q/%q with the words %q, want no resume and no selector", start.ResumeFile, start.ResumeSession, start.ResumeSessionID, agentWords(start))
		}
		if start.AgentExecutable == "" {
			t.Errorf("the recorded start names no agent executable")
		}
		if id, ok := g.r.LaunchSession(loc); !ok || id != testRecordedSession {
			t.Errorf("the claim's launch names the session %q (%v), want the recorded %s", id, ok, testRecordedSession)
		}
		// The recorded start keeps the shared start grammar the launcher and the worker shim split
		// its preparation from the agent by.
		argv := launchOf(t, g.r, spec).agentArgv(g.r.agent)
		if _, target, ok := shimwire.SplitAgentStart(agentWords(start), argv[0]); !ok || !slices.Equal(target, argv) {
			t.Errorf("the recorded start's words %q split into the agent %q (%v), want %q", agentWords(start), target, ok, argv)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withOptions(recordedOptions), withRecordedStarts())
		name := SandboxName(controllerToken)
		recordOnPod(g, name, testRecordedSession)
		spec := controllerSpec(t)
		g.spawn(spec)
		s, err := g.r.storedSandbox(name)
		if err != nil || s == nil {
			t.Fatalf("the controller's Sandbox: %v, %v", s, err)
		}
		current := g.pod(name)
		session := launcherSessionOf(g, controllerToken)
		bind := func(spec runtime.SpawnSpec, pod *corev1.Pod, session *launcherconn.Session) (launch, error) {
			l := launchOf(t, g.r, spec)
			ctx, cancel := context.WithTimeout(g.ctx, 5*time.Second)
			defer cancel()
			return l, g.r.bindRecordedStart(ctx, &l, s, pod, session)
		}
		edited := func(edit func(*corev1.Pod)) func() {
			before := g.pod(name).DeepCopy()
			pod := before.DeepCopy()
			edit(pod)
			if _, err := g.kube.CoreV1().Pods(testNamespace).Update(g.ctx, pod, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			return func() {
				if _, err := g.kube.CoreV1().Pods(testNamespace).Update(g.ctx, before, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
		}
		next := nextGeneration(spec, spec.Generation+1)
		if l, err := bind(next, current, session); err != nil || l.recorded == nil || l.recorded.SessionID != testRecordedSession || l.omp.session != testRecordedSession {
			t.Fatalf("control: the current pod's bind = %+v, %v, want the recorded session %s", l.recorded, err, testRecordedSession)
		}
		obsolete := current.DeepCopy()
		obsolete.UID = types.UID("uid-obsolete-pod")
		obsoleteSession := &launcherconn.Session{PodUID: string(obsolete.UID), RecordedStarts: true}
		for label, tc := range map[string]struct {
			spec    runtime.SpawnSpec
			pod     *corev1.Pod
			session *launcherconn.Session
			edit    func(*corev1.Pod)
			want    string
		}{
			"a different role": {next, current, session, func(p *corev1.Pod) {
				p.Labels = maps.Clone(p.Labels)
				p.Labels[labelRole] = string(claim.RoleArchitect)
			}, "is not the controller's"},
			"an obsolete pod UID":       {next, obsolete, obsoleteSession, nil, "is gone or replaced"},
			"missing Sandbox ownership": {next, current, session, func(p *corev1.Pod) { p.OwnerReferences = nil }, "is not owned by the Sandbox"},
			"mismatched Sandbox ownership": {next, current, session, func(p *corev1.Pod) {
				p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox", Name: name, UID: "uid-another-sandbox", Controller: new(true)}}
			}, "is not owned by the Sandbox"},
			"a launcher without recorded starts": {next, current, &launcherconn.Session{PodUID: string(current.UID)}, nil, "has not said in its hello that it checks a recorded start"},
			"a launcher of another pod":          {next, current, obsoleteSession, nil, "speaks for pod"},
			"an explicit other session": {func() runtime.SpawnSpec {
				other := next
				other.ResumeSession = "0198f00d-0000-7000-8000-0000000000ff"
				return other
			}(), current, session, nil, "the recorder bound the pod to"},
			"a malformed recorded id": {next, current, session, func(p *corev1.Pod) {
				p.Annotations = maps.Clone(p.Annotations)
				p.Annotations[recordedSessionAnnotation] = "-flag"
			}, "is no session id a start can carry"},
			"a deleting pod": {next, current, session, func(p *corev1.Pod) { p.DeletionTimestamp = &metav1.Time{Time: time.Now()} }, "is being deleted"},
		} {
			restore := func() {}
			if tc.edit != nil {
				restore = edited(tc.edit)
			}
			l, err := bind(tc.spec, tc.pod, tc.session)
			restore()
			if err == nil || !strings.Contains(err.Error(), tc.want) || l.recorded != nil {
				t.Errorf("%s: bind = %+v, %v, want a refusal saying %q and no expectation", label, l.recorded, err, tc.want)
			}
		}
		matching := next
		matching.ResumeSession = testRecordedSession
		l, err := bind(matching, current, session)
		if err != nil {
			t.Fatalf("an explicit resume of the recorded session is refused: %v", err)
		}
		start := launcherCommand(l, g.r)
		if start.Recorded == nil || start.ResumeSession != "" || !slices.Contains(agentWords(start), "--resume="+testRecordedSession) || start.Validate() != nil {
			t.Errorf("the matching explicit resume starts with %+v, resume %q and words %q (%v), want the expectation, no frame resume and its own --resume=%s",
				start.Recorded, start.ResumeSession, agentWords(start), start.Validate(), testRecordedSession)
		}
		issue, err := bind(workerSpec(t), current, session)
		if err != nil || issue.recorded != nil || issue.recordedStart {
			t.Errorf("an unselected workload's bind = %+v, %v, want nothing bound", issue.recorded, err)
		}
		bare := &launcherconn.Session{PodUID: string(current.UID)}
		if err := g.r.launchers.Start(g.ctx, controllerToken, bare, start); err == nil || !strings.Contains(err.Error(), "checks a recorded start") {
			t.Errorf("a recorded start to a launcher without recorded starts = %v, want a refusal before anything is sent", err)
		}
	})

	t.Run("resolver-unchanged", func(t *testing.T) {
		t.Parallel()
		decisions := func(g *rig, podUID string) map[string]string {
			name := SandboxName(controllerToken)
			accept := g.r.LauncherResolver()
			valid := rigLauncherHello(g, name, podUID, claim.RoleController)
			out := map[string]string{}
			decide := func(label string, hello shimwire.LauncherHello) {
				handler, _, reason := accept(hello)
				if handler != nil {
					reason = "accepted"
				}
				out[label] = reason
			}
			decide("current", valid)
			stale := valid
			stale.PodUID = "uid-stale-pod"
			decide("stale-pod-uid", stale)
			earlier := valid
			earlier.Token = "token-of-an-earlier-secret-epoch"
			decide("earlier-secret-epoch", earlier)
			return out
		}
		plain := newRig(t, nil, withOptions(unselectedOptions), withRecordedStarts())
		before := decisions(plain, plain.spawn(controllerSpec(t)).Sandbox.PodUID)
		recorded := newRig(t, nil, withOptions(recordedOptions), withRecordedStarts())
		recordOnPod(recorded, SandboxName(controllerToken), testRecordedSession)
		after := decisions(recorded, recorded.spawn(controllerSpec(t)).Sandbox.PodUID)
		if before["current"] != "accepted" || before["stale-pod-uid"] == "accepted" || before["earlier-secret-epoch"] == "accepted" || len(before) != 3 {
			t.Fatalf("control: the unselected resolver decided %v, want the current pod accepted and both stale hellos refused", before)
		}
		if !maps.Equal(before, after) {
			t.Errorf("the resolver decided %v with the opt-in set, want %v as without it", after, before)
		}
		captureRecorded(t, "resolver-decisions", map[string]any{"before": before, "after": after})
	})

	t.Run("drift", func(t *testing.T) {
		t.Parallel()
		selected, plain := recordedRuntime(t, recordedOptions), recordedRuntime(t, unselectedOptions)
		other := recordedRuntime(t, recordedOptions, func(o *Options) {
			o.Pod.RecordedReaderServiceAccount = "another-reader@example-project.iam.gserviceaccount.com"
		})
		l := launchOf(t, selected, controllerSpec(t))
		s := selected.sandboxManifest(l)
		s.Name = l.name
		withPrefix := &corev1.Pod{Spec: selected.podTemplate(l).Spec}
		without := &corev1.Pod{Spec: plain.podTemplate(launchOf(t, plain, controllerSpec(t))).Spec}
		for label, tc := range map[string]struct {
			r       *Runtime
			pod     *corev1.Pod
			drifted bool
		}{
			"selected and recorded":         {selected, withPrefix, false},
			"selected and not recorded":     {selected, without, true},
			"unselected and recorded":       {plain, withPrefix, true},
			"unselected and not recorded":   {plain, without, false},
			"recorded under another reader": {other, withPrefix, true},
		} {
			got := tc.r.recordedStartDrift(&s, tc.pod)
			if tc.drifted != (len(got) == 1 && got[0].Kind == runtime.DriftSessionStore) || (!tc.drifted && len(got) != 0) {
				t.Errorf("%s: drift = %+v, want drifted %t", label, got, tc.drifted)
			}
		}
		il := launchOf(t, selected, workerSpec(t))
		is := selected.sandboxManifest(il)
		is.Name = il.name
		if got := selected.recordedStartDrift(&is, &corev1.Pod{Spec: selected.podTemplate(il).Spec}); len(got) != 0 {
			t.Errorf("an issue pod drifts %+v under the opt-in", got)
		}
	})
}
