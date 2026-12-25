package writerhold

import (
	"bytes"
	"context"
	"errors"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const (
	checkedConsumer = "consumer clickhouse-notifications on stream ENVOY_NOTIFICATIONS"
	otherRow        = "stream ENVOY_CI_EVENTS: max_age is 24h0m0s, declared 72h0m0s"
	owedRow         = `stream ENVOY_NOTIFICATIONS: subjects is absent, declared "notifications.envoy.notice.>": owed, only the held streams update adds this keyed lane`
)

// checkCronJob is the deployment's CronJob envoy-topology-check, whose scheduled runs pass args.
func checkCronJob(args ...string) *batchv1.CronJob {
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: DefaultNamespace, Name: "envoy-topology-check", UID: "check-uid"},
		Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"part": "check"}},
			Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				ServiceAccountName: "envoy-topology",
				Containers:         []corev1.Container{{Name: "check", Image: "envoy-infra:9.9.9", Command: []string{"envoy-infra", "topology", "check"}, Args: args}},
			}}},
		}},
	}
}

// checkRun is what the API server's Job controller and the check's container do of each Job made in
// the check's name: the container's log and exit code, or, with none, a Job that never ends.
type checkRun struct {
	log  string
	exit int32
	// ends is the condition the Job ends with, Complete for exit 0 and else Failed when empty.
	ends   batchv1.JobConditionType
	never  bool
	unread bool
	// read, where set, is the check itself, run as its Job is made.
	read func() (log string, exit int32)
	// killed ends the goroutine that makes the Job, as a kill of the command does.
	killed  bool
	created []*batchv1.Job
}

func (c *checkRun) attach(client *fake.Clientset) logKube {
	client.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if c.killed {
			goruntime.Goexit()
		}
		if c.read != nil {
			c.log, c.exit = c.read()
		}
		job := action.(k8stesting.CreateAction).GetObject().(*batchv1.Job).DeepCopy()
		c.created = append(c.created, job.DeepCopy())
		if c.never {
			return false, nil, nil
		}
		ends := c.ends
		if ends == "" {
			ends = batchv1.JobComplete
			if c.exit != 0 {
				ends = batchv1.JobFailed
			}
		}
		job.Status.Conditions = []batchv1.JobCondition{{Type: ends, Status: corev1.ConditionTrue}}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: job.Namespace, Name: job.Name + "-pod", Labels: map[string]string{"job-name": job.Name}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "check",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: c.exit}}}}},
		}
		if err := client.Tracker().Add(pod); err != nil {
			return true, nil, err
		}
		return true, job, client.Tracker().Add(job)
	})
	return logKube{Interface: client, log: func(_, pod, container string) (string, error) {
		if c.unread || !strings.HasSuffix(pod, "-pod") || container != "check" {
			return "", errors.New("the kubelet did not answer")
		}
		return c.log, nil
	}}
}

func checkOperator(c *checkRun, objects ...runtime.Object) *Operator {
	return &Operator{Kube: c.attach(fake.NewClientset(objects...)), Wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() }}
}

// The read-back is judged on clickhouse-notifications' lines alone: a completed check passes whatever
// it says of another row, exit code 1 included, and one that names the consumer missing or unlike its
// row fails and names it. A check that did not complete is no reading: it could not connect, a
// request failed before or after the consumer's line, it printed a line it never prints, or its exit
// code and its lines disagree, as after a kill.
//
// Controls: a judge that reads the exit code; one that reads the consumer's lines alone, for which
// no output passes; one that knows only the connect's failure.
func TestTheReadBackIsJudgedOnTheConsumersLines(t *testing.T) {
	t.Parallel()
	const program = "envoy-infra topology check: "
	for _, c := range []struct {
		name  string
		lines []string
		exit  int32
		want  string
	}{
		{"every row matches", nil, 0, ""},
		{"an owed row", []string{owedRow}, 0, ""},
		{"another row's refused difference", []string{owedRow, otherRow}, 1, ""},
		{"another row missing", []string{"consumer clickhouse-ci on stream ENVOY_CI_EVENTS is missing"}, 1, ""},
		{"a refused connect that a later one followed", []string{"2026-12-25T10:00:00Z refused: nats: Authorization Violation", otherRow}, 1, ""},
		{"the consumer missing", []string{otherRow, checkedConsumer + " is missing"}, 1, checkedConsumer + " is missing"},
		{"the consumer unlike its row", []string{checkedConsumer + ": max_ack_pending is 20000, declared 10000"}, 1, "max_ack_pending is 20000"},
		{"no connect", []string{program + "connect: nats: no servers available for connection"}, 1, "no servers available"},
		{"refused admission", []string{"2026-12-25T10:00:00Z refused: nats: Authorization Violation", program + "connect: nats: Authorization Violation"}, 1, "connect: nats: Authorization Violation"},
		{"a request that failed before the consumer's line", []string{otherRow, program + "read stream ENVOY_NOTIFICATIONS: no answer within 5s"}, 1, "read stream ENVOY_NOTIFICATIONS"},
		{"a usage error", []string{program + "--servers is required", "usage: envoy-infra topology apply"}, 2, "--servers is required"},
		{"a line it never prints", []string{otherRow, "panic: runtime error"}, 1, "panic: runtime error"},
		{"a kill with no line", nil, 137, "137"},
		{"exit code 1 with no difference", []string{owedRow}, 1, "exit code 1"},
		{"exit code 0 with a difference", []string{otherRow}, 0, "exit code 0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run := &checkRun{exit: c.exit}
			for _, line := range c.lines {
				run.log += line + "\n"
			}
			var stdout bytes.Buffer
			err := checkOperator(run, checkCronJob("--owed-report", "envoy-topology-report")).readConsumerBack(t.Context(), DefaultNamespace, &stdout)
			if c.want == "" {
				require.NoError(t, err)
				require.Contains(t, stdout.String(), "clickhouse-notifications")
				return
			}
			require.ErrorContains(t, err, c.want)
			require.ErrorContains(t, err, "clickhouse-notifications")
		})
	}
}

// The read-back's Job is the CronJob's own template with no args, so it runs the plain check that the
// container's command holds and not the scheduled mode, and is the CronJob's, whose history limit
// removes it.
//
// Control: a Job that keeps the CronJob's args.
func TestTheReadBackRunsThePlainCheckOfTheCronJob(t *testing.T) {
	t.Parallel()
	run := &checkRun{}
	op := checkOperator(run, checkCronJob("--owed-report", "envoy-topology-report"))
	for range 2 {
		require.NoError(t, op.readConsumerBack(t.Context(), DefaultNamespace, &bytes.Buffer{}))
	}
	require.Len(t, run.created, 2)
	require.NotEqual(t, run.created[0].Name, run.created[1].Name)
	for _, job := range run.created {
		container := job.Spec.Template.Spec.Containers[0]
		require.Equal(t, []string{"envoy-infra", "topology", "check"}, container.Command)
		require.NotNil(t, container.Args)
		require.Empty(t, container.Args)
		require.Equal(t, "envoy-topology", job.Spec.Template.Spec.ServiceAccountName)
		require.Equal(t, map[string]string{"part": "check"}, job.Labels)
		owner := metav1.GetControllerOf(job)
		require.NotNil(t, owner)
		require.Equal(t, types.UID("check-uid"), owner.UID)
		require.Equal(t, "CronJob", owner.Kind)
	}
	live, err := op.Kube.BatchV1().CronJobs(DefaultNamespace).Get(t.Context(), "envoy-topology-check", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, []string{"--owed-report", "envoy-topology-report"}, live.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args)
}

// A read-back that makes no reading fails, naming what it lacks: no CronJob, a Job that does not end
// within the wait, one whose pod is gone, and a log that does not read.
func TestAReadBackThatReadsNothingFails(t *testing.T) {
	t.Parallel()
	err := checkOperator(&checkRun{}).readConsumerBack(t.Context(), DefaultNamespace, &bytes.Buffer{})
	require.ErrorContains(t, err, "envoy-topology-check")

	waited := time.Duration(0)
	op := checkOperator(&checkRun{never: true}, checkCronJob())
	op.Wait = func(_ context.Context, d time.Duration) error { waited += d; return nil }
	require.ErrorContains(t, op.readConsumerBack(t.Context(), DefaultNamespace, &bytes.Buffer{}), "did not end")
	require.GreaterOrEqual(t, waited, 20*time.Minute, "the check's own deadline is 20 minutes")

	require.ErrorContains(t, checkOperator(&checkRun{unread: true}, checkCronJob()).readConsumerBack(t.Context(), DefaultNamespace, &bytes.Buffer{}), "log")

	run := &checkRun{}
	op = checkOperator(run, checkCronJob())
	client := op.Kube.(logKube).Interface.(*fake.Clientset)
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) { return true, &corev1.PodList{}, nil })
	require.ErrorContains(t, op.readConsumerBack(t.Context(), DefaultNamespace, &bytes.Buffer{}), "pod")

	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, checkOperator(&checkRun{never: true}, checkCronJob()).readConsumerBack(stopped, DefaultNamespace, &bytes.Buffer{}), context.Canceled)
	require.Len(t, run.created, 1)
}
