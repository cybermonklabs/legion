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

	"github.com/sjawhar/envoy/infra/internal/kubeclient"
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
)

// Job is where and as whom the comparison's Job runs. Image holds envoy-infra of this release or a later
// one, and PodLabels are what lets the pod reach the servers' monitoring port.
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
				Name: "compare", Image: j.Image,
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

var errJobBound = fmt.Errorf("the Job of the comparison did not end within %s", jobBound)

func (g gate) runJob(ctx context.Context) (digest string, err error) {
	at := fmt.Sprintf("the Job %s/%s", g.request.Job.Namespace, JobName)
	bounded, cancel := g.clock.WithTimeoutCause(ctx, jobBound, errJobBound)
	defer cancel()
	jobs := g.client.BatchV1().Jobs(g.request.Job.Namespace)
	remove := func(ctx context.Context, job *batchv1.Job) error {
		err := jobs.Delete(ctx, JobName, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(job.UID)), PropagationPolicy: new(metav1.DeletePropagationForeground)})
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
	job, err := jobs.Create(bounded, g.request.Job.object(g.request.Hub), metav1.CreateOptions{FieldManager: fieldManager})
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
	ended := batchv1.JobCondition{}
	err = g.until(bounded, func() (done bool, err error) {
		now, err := jobs.Get(bounded, JobName, metav1.GetOptions{})
		if err != nil {
			return false, kubeclient.WithoutAddress(err)
		}
		if now.UID != job.UID {
			return false, errors.New("another deploy replaced it")
		}
		ended, done = endOf(now)
		return done, nil
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", at, err)
	}
	output, err := g.logOf(bounded, job)
	if err != nil {
		return "", fmt.Errorf("the output of %s, which ended as %s: %w", at, ended.Type, err)
	}
	digest, findings := resultOf(output)
	if ended.Type == batchv1.JobComplete && digest != "" {
		return digest, nil
	}
	return "", errors.New(cmp.Or(findings, fmt.Sprintf("%s ended as %s (%s) and printed no result", at, ended.Type, ended.Reason)))
}

func endOf(job *batchv1.Job) (ended batchv1.JobCondition, done bool) {
	for _, condition := range job.Status.Conditions {
		if (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) && condition.Status == corev1.ConditionTrue {
			return condition, true
		}
	}
	return batchv1.JobCondition{}, false
}

func (g gate) logOf(ctx context.Context, job *batchv1.Job) (string, error) {
	pods := g.client.CoreV1().Pods(job.Namespace)
	held, err := pods.List(ctx, metav1.ListOptions{LabelSelector: batchv1.ControllerUidLabel + "=" + string(job.UID)})
	if err != nil {
		return "", kubeclient.WithoutAddress(err)
	}
	for _, pod := range held.Items {
		if !metav1.IsControlledBy(&pod, job) {
			continue
		}
		log, err := pods.GetLogs(pod.Name, &corev1.PodLogOptions{}).Stream(ctx)
		if err != nil {
			return "", kubeclient.WithoutAddress(err)
		}
		defer func() { _ = log.Close() }()
		text, err := io.ReadAll(io.LimitReader(log, logBound))
		return string(text), kubeclient.WithoutAddress(err)
	}
	return "", nil
}

func (g gate) until(ctx context.Context, done func() (bool, error)) error {
	for pause := firstPause; ; pause = min(2*pause, longPause) {
		over, err := done()
		switch {
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case over || err != nil && !passing(err):
			return err
		}
		if g.clock.Sleep(ctx, pause) != nil {
			return context.Cause(ctx)
		}
	}
}

func passing(err error) bool {
	return apierrors.IsServerTimeout(err) || apierrors.IsTimeout(err) || apierrors.IsTooManyRequests(err) || apierrors.IsServiceUnavailable(err) || apierrors.IsInternalError(err)
}
