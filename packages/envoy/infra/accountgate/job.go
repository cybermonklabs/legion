package accountgate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
)

// JobName is the name of the comparison's Job. A deploy removes one of an earlier deploy first.
const JobName = "envoy-accounts-compare"

const (
	jobDeadline = 2 * compareBound
	jobBound    = jobDeadline + 2*time.Minute
	jobKept     = time.Hour
	cleanBound  = 10 * time.Second
	firstPause  = 100 * time.Millisecond
	longPause   = 5 * time.Second
	logBound    = 1 << 20
	podUser     = 65532
	container   = "compare"
)

// Job is where and as whom the comparison's Job runs. Image holds envoy-infra of this release or a later
// one and is pinned by digest, and PodLabels are what lets the pod reach the servers' monitoring port.
type Job struct {
	Namespace, ServiceAccount, Image string
	PodLabels                        map[string]string
}

func (j Job) object(hub Hub) *batchv1.Job {
	meta := metav1.ObjectMeta{Name: JobName, Namespace: j.Namespace}
	return &batchv1.Job{ObjectMeta: meta, Spec: batchv1.JobSpec{
		BackoffLimit:            new(int32(0)),
		ActiveDeadlineSeconds:   new(int64(jobDeadline.Seconds())),
		TTLSecondsAfterFinished: new(int32(jobKept.Seconds())),
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: j.PodLabels}, Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever, ServiceAccountName: j.ServiceAccount,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: new(true), RunAsUser: new(int64(podUser)), RunAsGroup: new(int64(podUser)),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Volumes: []corev1.Volume{{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			Containers: []corev1.Container{{
				Name: container, Image: j.Image,
				Command: []string{"envoy-infra", command, "--namespace", hub.Namespace, "--statefulset", hub.StatefulSet, "--service", hub.Service},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
				},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: new(false), ReadOnlyRootFilesystem: new(true),
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				VolumeMounts: []corev1.VolumeMount{{Name: "tmp", MountPath: "/tmp"}},
			}},
		}},
	}}
}

var notYetStarted = []string{"", "ContainerCreating", "PodInitializing"}

const statusLost = "ContainerStatusUnknown"

var errJobBound = fmt.Errorf("no look within %s has found that the Job of the comparison has ended", jobBound)

func (g gate) runJob(ctx context.Context) (digest string, err error) {
	at := fmt.Sprintf("the Job %s/%s", g.request.Job.Namespace, JobName)
	bounded, cancel := g.clock.WithTimeoutCause(ctx, jobBound, errJobBound)
	defer cancel()
	jobs := g.client.BatchV1().Jobs(g.request.Job.Namespace)
	remove := func(ctx context.Context, job *batchv1.Job) error {
		err := kubeclient.DeleteJob(ctx, g.client, job.Namespace, job.Name, job.UID)
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
			return nil
		}
		return kubeclient.WithoutAddress(err)
	}
	err = g.until(bounded, func() (bool, error) {
		earlier, err := jobs.Get(bounded, JobName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err == nil && earlier.DeletionTimestamp == nil {
			err = remove(bounded, earlier)
		}
		return false, kubeclient.WithoutAddress(err)
	})
	if err != nil {
		return "", fmt.Errorf("remove %s of an earlier deploy: %w", at, err)
	}
	job, err := jobs.Create(bounded, g.request.Job.comparison(g.request.Hub, g.request.Stores), metav1.CreateOptions{FieldManager: fieldManager})
	if err != nil {
		return "", fmt.Errorf("start %s: %w", at, kubeclient.WithoutAddress(err))
	}
	defer func() {
		clean, cancel := g.clock.WithTimeout(context.WithoutCancel(ctx), cleanBound)
		defer cancel()
		if failed := remove(clean, job); failed != nil && err == nil {
			err = fmt.Errorf("remove %s: %w", at, failed)
		}
	}()
	ended, seen := batchv1.JobCondition{}, trouble{}
	err = g.until(bounded, func() (done bool, err error) {
		now, err := jobs.Get(bounded, JobName, metav1.GetOptions{})
		if err != nil {
			return false, kubeclient.WithoutAddress(err)
		}
		if now.UID != job.UID {
			return false, errors.New("another deploy replaced it")
		}
		ended, done = kubeclient.EndOf(now)
		if pods, err := kubeclient.PodsOf(bounded, g.client, job); err == nil && len(pods) > 0 {
			seen = troubleOf(pods[0], seen)
		}
		return done, nil
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", at, err)
	}
	output, seen, err := g.logOf(bounded, job, seen)
	if err != nil {
		return "", fmt.Errorf("the output of %s, which ended as %s: %w%s", at, ended.Type, err, seen.text)
	}
	digest, findings := resultOf(output)
	if ended.Type == batchv1.JobComplete && digest != "" {
		return digest, nil
	}
	return "", errors.New(cmp.Or(findings, fmt.Sprintf("%s ended as %s (%s) and printed no result%s", at, ended.Type, ended.Reason, seen.text)))
}

type trouble struct{ container, text string }

func troubleOf(pod corev1.Pod, earlier trouble) trouble {
	for _, status := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		state, ended := status.State, status.State.Terminated
		switch {
		case status.Name == earlier.container && (state.Running != nil || ended != nil && ended.ExitCode == 0):
			earlier = trouble{}
		case state.Waiting != nil && !slices.Contains(notYetStarted, state.Waiting.Reason):
			return trouble{status.Name, fmt.Sprintf(". Its container %s does not start: %s", status.Name, state.Waiting.Reason)}
		case ended != nil && ended.ExitCode != 0 && (ended.Reason != statusLost || earlier.container == ""):
			return trouble{status.Name, fmt.Sprintf(". Its container %s ended with the code %d: %s", status.Name, ended.ExitCode, ended.Reason)}
		}
	}
	return earlier
}

func hasOutput(pod corev1.Pod) bool {
	return !slices.ContainsFunc(pod.Status.ContainerStatuses, func(status corev1.ContainerStatus) bool {
		return status.Name == container && status.State.Waiting != nil
	})
}

func (g gate) logOf(ctx context.Context, job *batchv1.Job, seen trouble) (string, trouble, error) {
	pods, err := kubeclient.PodsOf(ctx, g.client, job)
	if err != nil {
		return "", seen, kubeclient.WithoutAddress(err)
	}
	if len(pods) > 0 {
		seen = troubleOf(pods[0], seen)
	}
	if !slices.ContainsFunc(pods, hasOutput) {
		return "", seen, nil
	}
	if len(pods) > 1 {
		return "", seen, errors.New("the Job has more than one pod")
	}
	log, err := g.client.CoreV1().Pods(job.Namespace).GetLogs(pods[0].Name, &corev1.PodLogOptions{Container: container}).Stream(ctx)
	if err != nil {
		return "", seen, kubeclient.WithoutAddress(err)
	}
	defer func() { _ = log.Close() }()
	text, err := io.ReadAll(io.LimitReader(log, logBound+1))
	if err == nil && len(text) > logBound {
		err = fmt.Errorf("it is longer than %d bytes", logBound)
	}
	return string(text), seen, kubeclient.WithoutAddress(err)
}

func (g gate) until(ctx context.Context, done func() (bool, error)) error {
	var refused error
	ended := func() error {
		if refused == nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("%w. The last try failed: %w", context.Cause(ctx), refused)
	}
	for pause := firstPause; ; pause = min(2*pause, longPause) {
		over, err := done()
		if err != nil && ctx.Err() != nil {
			return ended()
		}
		if over || err != nil && !passing(err) {
			return err
		}
		refused = err
		if g.clock.Sleep(ctx, pause) != nil {
			return ended()
		}
	}
}

func passing(err error) bool {
	return kubeclient.Unanswered(err) || apierrors.IsServerTimeout(err) || apierrors.IsTimeout(err) || apierrors.IsTooManyRequests(err) || apierrors.IsServiceUnavailable(err) || apierrors.IsInternalError(err)
}
