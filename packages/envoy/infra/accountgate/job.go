package accountgate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
)

// JobName is the name of the comparison's Job. A deploy removes one of an earlier deploy first.
const JobName = "envoy-accounts-compare"

const (
	jobSlack   = 2 * time.Minute
	jobKept    = time.Hour
	cleanBound = 10 * time.Second
	firstPause = 100 * time.Millisecond
	longPause  = 5 * time.Second
	logBound   = 1 << 20
	podUser    = 65532

	compareContainer = "compare"
	lookContainer    = "clients"
	lookJobPrefix    = "envoy-accounts-clients-"
)

// Job is where and as whom the Job of a comparison or of a look runs. Image holds envoy-infra of this release or a later
// one and is pinned by digest, and PodLabels are what lets the pod reach the servers' monitoring port.
type Job struct {
	Namespace, ServiceAccount, Image string
	PodLabels                        map[string]string
}

// Refusals are all that is wrong with j as the input job of a resource.
func (j Job) Refusals() []Refusal {
	if imageForm.MatchString(j.Image) {
		return nil
	}
	return []Refusal{{"job", "its image is pinned by digest, as <name>@sha256:<64 lowercase hex digits>"}}
}

func (j Job) comparison(hub Hub) *batchv1.Job {
	return jobOf(metav1.ObjectMeta{Name: JobName, Namespace: j.Namespace}, 2*compareBound, j.template(hub, compareContainer, command))
}

func (j Job) look(hub Hub) *batchv1.Job {
	return jobOf(metav1.ObjectMeta{GenerateName: lookJobPrefix, Namespace: j.Namespace}, 2*clientsBound, j.template(hub, lookContainer, clientsCommand))
}

func jobOf(meta metav1.ObjectMeta, deadline time.Duration, template corev1.PodTemplateSpec) *batchv1.Job {
	return &batchv1.Job{ObjectMeta: meta, Spec: batchv1.JobSpec{
		BackoffLimit:            new(int32(0)),
		ActiveDeadlineSeconds:   new(int64(deadline.Seconds())),
		TTLSecondsAfterFinished: new(int32(jobKept.Seconds())),
		Template:                template,
	}}
}

func (j Job) template(hub Hub, container, command string) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: j.PodLabels}, Spec: corev1.PodSpec{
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
	}}
}

type cluster struct {
	client kubernetes.Interface
	clock  clock.Clock
}

func (g gate) compare(ctx context.Context) (digest string, err error) {
	output, failure, err := g.runJob(ctx, g.request.Job.comparison(g.request.Hub))
	if err != nil {
		return "", err
	}
	if result := resultForm.FindStringSubmatch(output); result != nil && failure == nil {
		return result[1], nil
	}
	if findings := findingsOf(command, output); findings != "" {
		return "", errors.New(findings)
	}
	return "", cmp.Or(failure, errors.New("the Job of the comparison printed no result"))
}

func (c cluster) runJob(ctx context.Context, job *batchv1.Job) (output string, failure, err error) {
	bound := time.Duration(*job.Spec.ActiveDeadlineSeconds)*time.Second + jobSlack
	bounded, cancel := c.clock.WithTimeoutCause(ctx, bound, fmt.Errorf("no look within %s has found that the Job has ended", bound))
	defer cancel()
	at := fmt.Sprintf("the Job %s/%s", job.Namespace, cmp.Or(job.Name, job.GenerateName))
	jobs := c.client.BatchV1().Jobs(job.Namespace)
	remove := func(ctx context.Context, job *batchv1.Job) error {
		err := kubeclient.DeleteJob(ctx, c.client, job)
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
			return nil
		}
		return kubeclient.WithoutAddress(err)
	}
	err = c.until(bounded, func() (bool, error) {
		if job.Name == "" {
			return true, nil
		}
		earlier, err := jobs.Get(bounded, job.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err == nil && earlier.DeletionTimestamp == nil {
			err = remove(bounded, earlier)
		}
		return false, kubeclient.WithoutAddress(err)
	})
	if err != nil {
		return "", nil, fmt.Errorf("remove %s of an earlier deploy: %w", at, err)
	}
	if job, err = jobs.Create(bounded, job, metav1.CreateOptions{FieldManager: fieldManager}); err != nil {
		return "", nil, fmt.Errorf("start %s: %w", at, kubeclient.WithoutAddress(err))
	}
	at = fmt.Sprintf("the Job %s/%s", job.Namespace, job.Name)
	defer func() {
		clean, cancel := c.clock.WithTimeout(context.WithoutCancel(ctx), cleanBound)
		defer cancel()
		if failed := remove(clean, job); failed != nil && err == nil {
			err = fmt.Errorf("remove %s: %w", at, failed)
		}
	}()
	ended := batchv1.JobCondition{}
	err = c.until(bounded, func() (done bool, err error) {
		now, err := jobs.Get(bounded, job.Name, metav1.GetOptions{})
		if err != nil {
			return false, kubeclient.WithoutAddress(err)
		}
		if now.UID != job.UID {
			return false, errors.New("another deploy replaced it")
		}
		ended, done = kubeclient.EndOf(now)
		return done, nil
	})
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", at, err)
	}
	if output, err = c.logOf(bounded, job); err != nil {
		return "", nil, fmt.Errorf("the output of %s, which ended as %s: %w", at, ended.Type, err)
	}
	if ended.Type != batchv1.JobComplete {
		failure = fmt.Errorf("%s ended as %s (%s) and printed no result", at, ended.Type, ended.Reason)
	}
	return output, failure, nil
}

func (c cluster) logOf(ctx context.Context, job *batchv1.Job) (string, error) {
	pods, err := kubeclient.PodsOf(ctx, c.client, job)
	if err != nil {
		return "", kubeclient.WithoutAddress(err)
	}
	if len(pods) == 0 {
		return "", nil
	}
	if len(pods) > 1 {
		return "", errors.New("the Job has more than one pod")
	}
	log, err := c.client.CoreV1().Pods(job.Namespace).GetLogs(pods[0].Name, &corev1.PodLogOptions{Container: job.Spec.Template.Spec.Containers[0].Name}).Stream(ctx)
	if err != nil {
		return "", kubeclient.WithoutAddress(err)
	}
	defer func() { _ = log.Close() }()
	text, err := io.ReadAll(io.LimitReader(log, logBound+1))
	if err == nil && len(text) > logBound {
		err = fmt.Errorf("it is longer than %d bytes", logBound)
	}
	return string(text), kubeclient.WithoutAddress(err)
}

func (c cluster) until(ctx context.Context, done func() (bool, error)) error {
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
		if c.clock.Sleep(ctx, pause) != nil {
			return ended()
		}
	}
}

func passing(err error) bool {
	return apierrors.IsServerTimeout(err) || apierrors.IsTimeout(err) || apierrors.IsTooManyRequests(err) || apierrors.IsServiceUnavailable(err) || apierrors.IsInternalError(err)
}
