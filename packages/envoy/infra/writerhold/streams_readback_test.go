package writerhold

import (
	"testing"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/natsgrant"
)

type applyReadBack struct {
	log  string
	exit int32
	fail error
	runs int
}

func (h *heldStack) installApplyReadBack(f *fakePulumi) *applyReadBack {
	h.t.Helper()
	read := &applyReadBack{}
	_, err := h.s.Kube.Client.BatchV1().CronJobs(DefaultNamespace).Create(h.t.Context(), &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: topologyCheck, Namespace: DefaultNamespace},
		Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "check", Command: []string{"envoy-infra", "topology", "check"}, Args: []string{"--owed-report", "envoy-topology-report"},
			}}}},
		}}},
	}, metav1.CreateOptions{})
	require.NoError(h.t, err)
	h.s.Kube.Client.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		read.runs++
		require.Equal(h.t, natsgrant.OperatorPhaseReleased, h.row().Phase, "read-back ran inside the hold")
		f.requireApplied()
		if read.fail != nil {
			return true, nil, read.fail
		}
		job := action.(k8stesting.CreateAction).GetObject().(*batchv1.Job).DeepCopy()
		require.NotNil(h.t, job.Spec.Template.Spec.Containers[0].Args, "read-back cleared args with nil, not empty")
		require.Empty(h.t, job.Spec.Template.Spec.Containers[0].Args, "read-back kept the scheduled check's args")
		condition := batchv1.JobComplete
		if read.exit != 0 {
			condition = batchv1.JobFailed
		}
		job.Status.Conditions = []batchv1.JobCondition{{Type: condition, Status: corev1.ConditionTrue}}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: job.Name + "-pod", Namespace: job.Namespace, Labels: map[string]string{"job-name": job.Name}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "check", State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{ExitCode: read.exit},
			}}}},
		}
		require.NoError(h.t, h.s.Kube.Client.Tracker().Add(pod))
		return true, job, h.s.Kube.Client.Tracker().Add(job)
	})
	h.op.Kube = logKube{Interface: h.s.Kube.Client, log: func(_, _, _ string) (string, error) { return read.log, nil }}
	return read
}

func TestTheApplyReadBackRequiresACompletedSuccessfulCheck(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, log string
		exit      int32
		want      string
	}{
		{"matching rows", "", 0, ""},
		{"owed lanes", "stream ENVOY_NOTIFICATIONS: subjects is absent, declared \"notifications.envoy.notice.>\": owed, only the held streams update adds this keyed lane\n", 0, ""},
		{"a refused connect followed by success", "2026-12-25T10:00:00Z refused: nats: Authorization Violation\n", 0, ""},
		{"unowed difference", "stream ENVOY_CI_EVENTS: max_age is 24h0m0s, declared 72h0m0s\n", 1, "found differences"},
		{"difference with exit zero", "stream ENVOY_CI_EVENTS: max_age is 24h0m0s, declared 72h0m0s\n", 0, "exit code 0"},
		{"unknown with exit zero", "envoy-infra topology check: read stream ENVOY_NOTIFICATIONS: no answer\n", 0, "no answer"},
		{"cannot connect", "envoy-infra topology check: connect: nats: Authorization Violation\n", 1, "connect"},
		{"panic with exit zero", "panic: runtime error\n", 0, "no such line"},
		{"killed", "", 137, "exit code 137"},
		{"nonzero with no log", "", 1, "exit code 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := judgeApplyCheck(c.log, c.exit)
			if c.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, c.want)
			}
		})
	}
}
