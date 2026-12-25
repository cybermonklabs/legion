package writerhold

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"

	"github.com/sjawhar/envoy/topology"
)

const (
	// topologyCheck is the deployment's CronJob of `envoy-infra topology check`.
	topologyCheck = "envoy-topology-check"
	// readBackWithin is the check's own deadline of 20 minutes, and time for its end to show.
	readBackWithin = 21 * time.Minute
	readBackPause  = 2 * time.Second
)

// readConsumerBack reads whether the hub holds ClickHouse's consumer as its row declares it. It runs
// the deployment's `topology check` once, in a Job made from its CronJob with no args, so that a
// scheduled run's mode does not apply, and judges it as judgeCheck does.
func (op *Operator) readConsumerBack(ctx context.Context, namespace string, stdout io.Writer) error {
	consumer := topology.ClickHouseNotificationsDurable
	log, exit, err := op.runCheck(ctx, namespace)
	if err != nil {
		return fmt.Errorf("the read-back of %s made no reading: %w", consumer, err)
	}
	if err := judgeCheck(log, exit); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "read back: %s is on %s and matches its row\n", consumer, topology.Stream)
	return nil
}

// runCheck answers the check's log and its exit code.
func (op *Operator) runCheck(ctx context.Context, namespace string) (log string, exit int32, err error) {
	cron, err := op.Kube.BatchV1().CronJobs(namespace).Get(ctx, topologyCheck, metav1.GetOptions{})
	if err != nil {
		return "", 0, fmt.Errorf("get the CronJob %s/%s: %w", namespace, topologyCheck, err)
	}
	template := cron.Spec.JobTemplate.DeepCopy()
	for i := range template.Spec.Template.Spec.Containers {
		if mutant == "KeepsTheCronJobsArgs" {
			break
		}
		template.Spec.Template.Spec.Containers[i].Args = []string{}
	}
	jobs := op.Kube.BatchV1().Jobs(namespace)
	job, err := jobs.Create(ctx, &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace, Name: topologyCheck + "-held-" + rand.String(8),
			Labels: template.Labels, Annotations: template.Annotations,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(cron, batchv1.SchemeGroupVersion.WithKind("CronJob"))},
		},
		Spec: template.Spec,
	}, metav1.CreateOptions{})
	if err != nil {
		return "", 0, fmt.Errorf("make a Job of the CronJob %s/%s: %w", namespace, topologyCheck, err)
	}
	for waited := time.Duration(0); !jobEnded(job); waited += readBackPause {
		if waited >= readBackWithin {
			return "", 0, fmt.Errorf("the Job %s/%s did not end within %s", namespace, job.Name, readBackWithin)
		}
		if err := op.wait(ctx, readBackPause); err != nil {
			return "", 0, fmt.Errorf("wait for the Job %s/%s: %w", namespace, job.Name, err)
		}
		if job, err = jobs.Get(ctx, job.Name, metav1.GetOptions{}); err != nil {
			return "", 0, fmt.Errorf("get the check's Job: %w", err)
		}
	}
	pods, err := op.Kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job.Name})
	if err != nil {
		return "", 0, fmt.Errorf("list the pods of the Job %s/%s: %w", namespace, job.Name, err)
	}
	if len(pods.Items) != 1 || len(pods.Items[0].Status.ContainerStatuses) != 1 || pods.Items[0].Status.ContainerStatuses[0].State.Terminated == nil {
		return "", 0, fmt.Errorf("the Job %s/%s has no one pod whose one container ended", namespace, job.Name)
	}
	pod := pods.Items[0]
	container := pod.Status.ContainerStatuses[0]
	text, err := op.Kube.CoreV1().Pods(namespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: container.Name}).DoRaw(ctx)
	if err != nil {
		return "", 0, fmt.Errorf("read the log of the pod %s/%s: %w", namespace, pod.Name, err)
	}
	return string(text), container.State.Terminated.ExitCode, nil
}

func jobEnded(job *batchv1.Job) bool {
	for _, condition := range job.Status.Conditions {
		if (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// The lines `topology check` prints: a difference, one that a later step settles, an error that ended
// the read, and a connect that a later one can follow. A value the hub holds is quoted in its line.
var (
	checkDifference = regexp.MustCompile(`^(consumer \S+ on )?stream [^\s:]+( is missing|: .+ is .*, declared .*)`)
	checkOwed       = regexp.MustCompile(`(is missing|, declared .*): owed, `)
	checkRefused    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\S+ refused: `)
)

const checkError = "envoy-infra topology check: "

// judgeCheck fails unless log, a check's that ended with exit, is a completed read that names no
// difference of ClickHouse's consumer. The check reads every row and exits 1 for any row's
// difference, so its exit code says nothing of this one; it exits 1 as well where it could not read
// the consumer, and then prints no line of it.
func judgeCheck(log string, exit int32) error {
	consumer := topology.ClickHouseNotificationsDurable
	if mutant == "JudgesTheExitCode" {
		if exit != 0 {
			return fmt.Errorf("exit code %d", exit)
		}
		return nil
	}
	incomplete := func(format string, args ...any) error {
		return fmt.Errorf("the read-back of %s did not complete: %s", consumer, fmt.Sprintf(format, args...))
	}
	var mismatches []string
	differs := false
	for line := range strings.Lines(log) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case line == "" || checkRefused.MatchString(line):
		case strings.HasPrefix(line, checkError):
			return incomplete("%s", line)
		case !checkDifference.MatchString(line):
			return incomplete("topology check prints no such line: %q", line)
		default:
			differs = differs || !checkOwed.MatchString(line)
			if strings.HasPrefix(line, "consumer "+consumer+" on stream "+topology.Stream) {
				mismatches = append(mismatches, line)
			}
		}
	}
	if want := map[bool]int32{false: 0, true: 1}[differs]; exit != want {
		return incomplete("topology check ended with exit code %d, and its lines are those of exit code %d", exit, want)
	}
	if len(mismatches) > 0 {
		return fmt.Errorf("the hub does not hold %s as its row declares it: %s", consumer, strings.Join(mismatches, "; "))
	}
	return nil
}
