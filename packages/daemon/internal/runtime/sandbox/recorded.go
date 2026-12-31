package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A recorded controller start (runtime.kubernetes.pod.recorded_controller_sandbox): the one
// controller Sandbox the opt-in names starts its launcher through the Sessions recorder's
// agent-start. agent-start reads the session ID the recorder bound to the pod from the pod's
// projected annotations, looks that ID up in the transcript store through a Cloud SQL Auth Proxy
// in the same pod, and execs the launcher's ordinary argv with the ID in its environment. The daemon
// reads the same annotation from the current pod, binds it to the claim, the pod's UID, the role
// and the generation, and sends it to a launcher that checks it as LauncherStart.Recorded. Every
// other pod, and this one while the opt-in is unset, keeps its ordinary command, mounts and start.
const (
	recordedPodVolume          = "recorded-pod"
	recordedReaderVolume       = "recorded-reader"
	recordedReaderConfigVolume = "recorded-reader-config"
	recordedProxyContainer     = "recorded-reader-proxy"

	// Both directories sit below RolesDir, which the launcher covers in every role's mount
	// namespace before workspace, setup and app code run.
	recordedPodDir          = RolesDir + "/recorded-pod"
	recordedAnnotationsFile = recordedPodDir + "/annotations"
	recordedReaderDir       = RolesDir + "/recorded-reader"
	recordedReaderDSNName   = "store.dsn"
	recordedReaderDSNFile   = recordedReaderDir + "/" + recordedReaderDSNName

	// recordedSessionAnnotation is the annotation the Sessions recorder publishes the bound
	// session ID in, the one agent-start reads.
	recordedSessionAnnotation = "agent-session/omp-session"
	// recordedReaderDSNAnnotation holds the reader's password-free connection settings, which the
	// Downward API projects as store.dsn.
	recordedReaderDSNAnnotation = "legion.dev/recorded-reader-dsn"

	recordedAgentStart = "/usr/local/bin/theorem-session"
	recordedProxyImage = "gcr.io/cloud-sql-connectors/cloud-sql-proxy:2.28.0@sha256:e0cbea7b63455c1635d354ef456696d019dd02a5db47bf1994e849823e71ae89"
)

// recordedPodEnv is what agent-start reads its pod's identity from, each from the Downward API.
var recordedPodEnv = [...]struct{ name, field string }{
	{"AGENT_SESSION_POD_NAME", "metadata.name"},
	{"AGENT_SESSION_POD_UID", "metadata.uid"},
	{"AGENT_SESSION_POD_NAMESPACE", "metadata.namespace"},
}

// recordedVolumeNames are the volumes the recorded start adds to the controller's pod, which an
// operator's pod block may not name while the opt-in is set (CheckPod).
var recordedVolumeNames = []string{recordedPodVolume, recordedReaderVolume, recordedReaderConfigVolume}

// recordedStartPrefix is the selected launcher container's command before the launcher's own
// argv: the installed agent-start, reading the projected annotations with no API client and the
// reader's settings, then "--" and the unchanged launcher argv it execs.
func recordedStartPrefix() []string {
	return []string{recordedAgentStart, "agent-start", "--shape", "session",
		"--pod-annotations-file", recordedAnnotationsFile, "--store-dsn-file", recordedReaderDSNFile, "--"}
}

// checkRecordedController refuses an opt-in the runtime cannot honour: a Sandbox other than this
// project's controller's, a controller that is not on the session writer's roles-directory shape,
// a controller in a microVM, or a reader account with no Cloud SQL IAM login.
func checkRecordedController(opts Options) error {
	name, account := opts.Pod.RecordedControllerSandbox, opts.Pod.RecordedReaderServiceAccount
	if name == "" && account == "" {
		return nil
	}
	want := SandboxName(claim.ControllerToken(opts.Project))
	store := opts.SessionStore
	switch {
	case name == "" || account == "":
		return errors.New("the recorded controller start names a Sandbox and a reader account together, or neither")
	case name != want:
		return fmt.Errorf("the recorded controller start names Sandbox %s, and this project's controller runs in %s", name, want)
	case store.Kind != ompsessions.StoreCloudSQLIAM || store.Database.WriterAudience == "":
		return fmt.Errorf("the recorded controller start selects Sandbox %s, whose controller starts through it only on the Cloud SQL IAM session store with a writer audience", name)
	case opts.Sandbox.Controller() == SandboxMicroVM:
		return fmt.Errorf("the recorded controller start selects Sandbox %s, and the controller runs in a microVM; it starts through it on gVisor only", name)
	}
	if _, ok := ompsessions.ServiceAccountLogin(account); !ok {
		return fmt.Errorf("the recorded controller start's reader account %s is no Google service account's email", account)
	}
	return nil
}

// selectsRecorded reports whether the opt-in names the Sandbox name.
func (r *Runtime) selectsRecorded(name string) bool {
	return r.pod.RecordedControllerSandbox != "" && name == r.pod.RecordedControllerSandbox
}

// recordedController reports whether l is the selected controller's launch: the controller's pod,
// named by the opt-in, on gVisor, on the roles-directory shape that the session writer selects,
// running Oh My Pi and never a warm pool's pod.
func (r *Runtime) recordedController(l launch) bool {
	_, controller := l.kind.(controllerPod)
	return controller && r.selectsRecorded(l.name) && l.microVM == nil && !l.pool &&
		r.sessionWriterAudience() != "" && l.runsOMP()
}

// recordedLauncher wraps the selected controller's launcher container: agent-start runs first and
// execs the launcher's argv after "--", so the launcher's flags and the roles the command names
// stay as they are.
func recordedLauncher(c corev1.Container) corev1.Container {
	c.Command = slices.Concat(recordedStartPrefix(), c.Command)
	c.Env = slices.Clone(c.Env)
	for _, v := range recordedPodEnv {
		c.Env = append(c.Env, corev1.EnvVar{Name: v.name, ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: v.field},
		}})
	}
	c.VolumeMounts = append(slices.Clone(c.VolumeMounts),
		corev1.VolumeMount{Name: recordedPodVolume, MountPath: recordedPodDir, ReadOnly: true},
		corev1.VolumeMount{Name: recordedReaderVolume, MountPath: recordedReaderDir, ReadOnly: true},
		corev1.VolumeMount{Name: recordedReaderConfigVolume, MountPath: recordedReaderDSNFile, SubPath: recordedReaderDSNName, ReadOnly: true},
	)
	return c
}

// recordedVolumes are the selected pod's three volumes: its annotations, which receive the
// recorder's updates; the memory-backed directory the proxy listens in; and the reader's settings.
func recordedVolumes() []corev1.Volume {
	return []corev1.Volume{
		{Name: recordedPodVolume, VolumeSource: corev1.VolumeSource{DownwardAPI: &corev1.DownwardAPIVolumeSource{
			Items: []corev1.DownwardAPIVolumeFile{{
				Path:     "annotations",
				FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.annotations"},
			}},
		}}},
		{Name: recordedReaderVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium: corev1.StorageMediumMemory, SizeLimit: new(resource.MustParse("1Mi")),
		}}},
		{Name: recordedReaderConfigVolume, VolumeSource: corev1.VolumeSource{DownwardAPI: &corev1.DownwardAPIVolumeSource{
			Items: []corev1.DownwardAPIVolumeFile{{
				Path:     recordedReaderDSNName,
				FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.annotations['" + recordedReaderDSNAnnotation + "']"},
			}},
		}}},
	}
}

// recordedReaderDSN is the reader's connection settings: the proxy's Unix socket in the pod, the
// session database, and the reader account's IAM login. It holds no password: the proxy signs in
// and encrypts the connection to Cloud SQL, so sslmode=disable covers only the local socket.
func (r *Runtime) recordedReaderDSN() string {
	login, _ := ompsessions.ServiceAccountLogin(r.pod.RecordedReaderServiceAccount)
	return fmt.Sprintf("host=%s port=5432 dbname=%s user=%s sslmode=disable", recordedReaderDir, r.sessionStore.Database.Name, login)
}

// recordedProxy is the selected pod's restartable Cloud SQL Auth Proxy: it impersonates the reader
// account with the pod's own identity and listens on a Unix socket alone, with no TCP, health or
// admin listener.
func (r *Runtime) recordedProxy() corev1.Container {
	reserved := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("100m"),
		corev1.ResourceMemory: resource.MustParse("128Mi"),
	}
	return corev1.Container{
		Name:  recordedProxyContainer,
		Image: recordedProxyImage,
		Args: []string{
			"--private-ip", "--auto-iam-authn", "--lazy-refresh",
			"--impersonate-service-account=" + r.pod.RecordedReaderServiceAccount,
			"--enable-builtin-metrics=false",
			r.sessionStore.Database.Instance + "?unix-socket-path=" + recordedReaderDir,
		},
		RestartPolicy:   new(corev1.ContainerRestartPolicyAlways),
		VolumeMounts:    []corev1.VolumeMount{{Name: recordedReaderVolume, MountPath: recordedReaderDir}},
		Resources:       corev1.ResourceRequirements{Requests: reserved, Limits: reserved.DeepCopy()},
		SecurityContext: restrictedContainer(),
	}
}

// startsRecorded reports whether a pod's container runs the recorded start's prefix.
func startsRecorded(spec corev1.PodSpec) bool {
	prefix := recordedStartPrefix()
	return slices.ContainsFunc(spec.Containers, func(c corev1.Container) bool {
		return len(c.Command) > len(prefix) && slices.Equal(c.Command[:len(prefix)], prefix)
	})
}

// recordedReaderOf is the reader account a pod's proxy impersonates, or "" with no proxy.
func recordedReaderOf(spec corev1.PodSpec) string {
	for _, c := range spec.InitContainers {
		if c.Name != recordedProxyContainer {
			continue
		}
		for _, arg := range c.Args {
			if account, ok := strings.CutPrefix(arg, "--impersonate-service-account="); ok {
				return account
			}
		}
	}
	return ""
}

// recordedStartDrift reports a pod whose recorded start differs from the opt-in now: one that
// starts through agent-start where the Sandbox is no longer selected, one that does not where it
// is, or one whose reader signs in as another account. Only a new pod changes how its launcher
// starts, so each is a reason to replace it.
func (r *Runtime) recordedStartDrift(s *sandbox, pod *corev1.Pod) runtime.DriftReasons {
	held, want := "", ""
	if startsRecorded(pod.Spec) {
		held = "agent-start reading as " + cmp.Or(recordedReaderOf(pod.Spec), "(no reader)")
	}
	kind, err := podKindOf(s.Labels)
	if _, controller := kind.(controllerPod); err == nil && controller && r.selectsRecorded(s.Name) {
		want = "agent-start reading as " + r.pod.RecordedReaderServiceAccount
	}
	if held == want {
		return nil
	}
	return runtime.DriftReasons{{Kind: runtime.DriftSessionStore, Text: "recorded start " + cmp.Or(held, "(none)") + ", now " + cmp.Or(want, "(none)")}}
}

// explicitOMPSession is the Oh My Pi session a launch names itself, by a resume: the session ID
// the recorder bound must be the same one.
func (l launch) explicitOMPSession() (id string, named bool) {
	switch {
	case l.spec.ResumeSession != "":
		return l.spec.ResumeSession, true
	case l.omp.resume:
		return l.omp.session, true
	case l.spec.ResumeSessionFile != "":
		return "", true
	}
	return "", false
}

// bindRecordedStart binds the selected controller's start to the session ID the Sessions recorder
// published on its current pod, before the start frame is finalized. It sends nothing to a launcher
// whose hello did not say it checks a recorded start, since an older launcher would ignore the
// expectation and start unchecked. It reads the Sandbox and the pod from the API server, not the
// informers' cache, and refuses a Sandbox or pod other than the ones the start was launched into, a
// pod that is being deleted or has ended, one its Sandbox does not own, and one of another role. It
// waits for the recorder's annotation within the start's bound. The launch keeps the ID in l.omp,
// where the session evidence and the claim's session name read it.
func (r *Runtime) bindRecordedStart(ctx context.Context, l *launch, s *sandbox, pod *corev1.Pod, session *launcherconn.Session) error {
	if !r.recordedController(*l) {
		return nil
	}
	switch {
	case session == nil || !session.RecordedStarts:
		return fmt.Errorf("sandbox %s's pod %s: its launcher has not said in its hello that it checks a recorded start, so it was sent nothing", s.Name, pod.UID)
	case session.PodUID != string(pod.UID):
		return fmt.Errorf("sandbox %s: its launcher speaks for pod %s, and the start is for pod %s", s.Name, session.PodUID, pod.UID)
	}
	explicit, named := l.explicitOMPSession()
	if named && explicit == "" {
		return fmt.Errorf("sandbox %s: the start resumes %s, which names no session id to compare with the recorded one", s.Name, l.spec.ResumeSessionFile)
	}
	id := ""
	err := r.await(ctx, r.bootTimeout, "the recorded session of sandbox "+s.Name, func(ctx context.Context) (bool, error) {
		read, err := r.recordedSessionOn(ctx, s, pod)
		id = read
		return read != "", err
	})
	if err != nil {
		return err
	}
	if named && explicit != id {
		return fmt.Errorf("sandbox %s's pod %s: the start resumes the Oh My Pi session %s, and the recorder bound the pod to %s", s.Name, pod.UID, explicit, id)
	}
	l.omp.session = id
	l.recorded = &shimwire.LauncherRecorded{SessionID: id, PodUID: string(pod.UID), Role: string(claim.RoleController), Generation: l.spec.Generation}
	return nil
}

// recordedSessionOn reads the Sandbox and its pod from the API server and returns the session ID
// the recorder published on the pod, or "" while it has published none.
func (r *Runtime) recordedSessionOn(ctx context.Context, s *sandbox, pod *corev1.Pod) (string, error) {
	box, err := r.readSandbox(ctx, s.Name)
	if err != nil {
		return "", err
	}
	switch {
	case box == nil || box.UID != s.UID:
		return "", fmt.Errorf("sandbox %s is not the one the start was launched into (uid %s)", s.Name, s.UID)
	case box.DeletionTimestamp != nil || box.mode() == modeSuspended:
		return "", fmt.Errorf("sandbox %s is being deleted or suspended", s.Name)
	case !r.selectsRecorded(box.Name) || box.Labels[labelRole] != string(claim.RoleController):
		return "", fmt.Errorf("sandbox %s is not the controller Sandbox the recorded start selects", s.Name)
	}
	current, err := r.apiPod(ctx, pod.Name)
	if err != nil {
		return "", err
	}
	switch {
	case current == nil || current.UID != pod.UID:
		return "", fmt.Errorf("sandbox %s's pod %s is gone or replaced: the recorded session is read from the current pod alone", s.Name, pod.UID)
	case current.DeletionTimestamp != nil || terminal(current):
		return "", fmt.Errorf("sandbox %s's pod %s is being deleted or has ended", s.Name, pod.UID)
	case !ownedBy(current, box.UID):
		return "", fmt.Errorf("sandbox %s's pod %s is not owned by the Sandbox", s.Name, pod.UID)
	case current.Labels[labelRole] != string(claim.RoleController):
		return "", fmt.Errorf("sandbox %s's pod %s is not the controller's", s.Name, pod.UID)
	}
	id := current.Annotations[recordedSessionAnnotation]
	if id == "" {
		return "", nil
	}
	if strings.ContainsAny(id, "/\x00 \t\r\n") || sessionIDFault(id) != "" {
		return "", fmt.Errorf("sandbox %s's pod %s: the recorder's session id %+q is no session id a start can carry", s.Name, pod.UID, id)
	}
	return id, nil
}
