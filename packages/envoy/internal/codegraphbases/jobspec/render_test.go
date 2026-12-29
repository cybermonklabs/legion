package jobspec_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func renderOptions(kind jobspec.Kind) jobspec.Options {
	opts := jobspec.Options{
		Kind:           kind,
		Name:           "base-fixture-r3-a17",
		Namespace:      "build-fixture",
		Image:          "registry.example.invalid/index/builder:fixture",
		ServiceAccount: "fixture-builder",
		Queue:          "fixture-queue",
		SpotClass:      "example-native-spot",
		OnDemandClass:  "example-native-ondemand",
		Chain:          "repo-fixture.engine-2",
		Attempt:        17,
		Request:        json.RawMessage("{\n  \"attempt\": 17, \"fixture\": \"consumer input\", \"values\": [3, 4]\n}"),
		SessionID:      "dd2b0000-1111-1222-8333-ddddddddeeee",
		SessionTitle:   "Render the fixture",
	}
	if kind == jobspec.FetchProbe {
		opts.WorkerCluster = "example-worker"
	}
	return opts
}

func TestConfiguredBrokerEgressSelectsOnlyThePod(t *testing.T) {
	t.Parallel()
	opts := renderOptions(jobspec.FetchProbe)
	opts.BrokerEgressLabel = "policy.example/allow-private-broker"
	job := renderedJob(t, opts)
	if job.Spec.Template.Labels["policy.example/allow-private-broker"] != "true" || job.Labels["policy.example/allow-private-broker"] != "" {
		t.Fatalf("network policy could not select the builder pod alone: Job=%v Pod=%v", job.Labels, job.Spec.Template.Labels)
	}
	opts.BrokerEgressLabel = ""
	job = renderedJob(t, opts)
	if _, exists := job.Spec.Template.Labels["policy.example/allow-private-broker"]; exists {
		t.Fatal("a Job with no broker egress setting selected the policy")
	}
}

func TestRenderInvokesBuilderForEveryKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind jobspec.Kind
		verb string
	}{
		{jobspec.Update, "update"},
		{jobspec.Full, "full"},
		{jobspec.List, "list"},
		{jobspec.Withdraw, "withdraw"},
		{jobspec.BucketGC, "bucket-gc"},
		{jobspec.Retire, "retire"},
		{jobspec.FetchProbe, "fetch-probe"},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			opts := renderOptions(tc.kind)
			job := renderedJob(t, opts)
			pod := job.Spec.Template.Spec
			if len(pod.Containers) != 1 || len(pod.InitContainers) != 0 {
				t.Fatalf("builder requires one main container and no init containers, got %d main and %d init", len(pod.Containers), len(pod.InitContainers))
			}
			main := pod.Containers[0]
			if main.Image != opts.Image || len(main.Command) != 0 {
				t.Errorf("want the entrypoint of %q, got image %q and command %q", opts.Image, main.Image, main.Command)
			}
			if want := []string{"build", tc.verb, "--request", string(opts.Request)}; !slices.Equal(main.Args, want) {
				t.Errorf("builder args = %q, want %q", main.Args, want)
			}
			if job.Name != opts.Name || job.GenerateName != "" || job.Namespace != opts.Namespace || pod.ServiceAccountName != opts.ServiceAccount {
				t.Errorf("rendered name %q, generated prefix %q, namespace %q and service account %q", job.Name, job.GenerateName, job.Namespace, pod.ServiceAccountName)
			}
			for _, labels := range []map[string]string{job.Labels, job.Spec.Template.Labels} {
				if labels["codegraph-bases.theorem.dev/chain"] != opts.Chain || labels["codegraph-bases.theorem.dev/attempt"] != "17" {
					t.Errorf("adoption labels = %v, want chain %q and attempt 17", labels, opts.Chain)
				}
				if labels["theorem.dev/omp-session"] != opts.SessionID {
					t.Errorf("session label = %q, want %q", labels["theorem.dev/omp-session"], opts.SessionID)
				}
			}
			if job.Labels["kueue.x-k8s.io/queue-name"] != opts.Queue || job.Spec.Suspend != nil || job.Spec.ManagedBy != nil {
				t.Errorf("expected queue %q and webhook-owned suspension and management", opts.Queue)
			}
			for _, annotations := range []map[string]string{job.Annotations, job.Spec.Template.Annotations} {
				if annotations["theorem.dev/omp-session-title"] != opts.SessionTitle {
					t.Errorf("session title = %q, want %q", annotations["theorem.dev/omp-session-title"], opts.SessionTitle)
				}
			}
		})
	}
}

func TestGeneratedJobReadsActualJobName(t *testing.T) {
	t.Parallel()
	opts := renderOptions(jobspec.Update)
	opts.Name = ""
	opts.GenerateName = "base-acceptance-"
	job := renderedJob(t, opts)
	if job.Name != "" || job.GenerateName != opts.GenerateName {
		t.Fatalf("want a server-generated name with prefix %q, got name %q and prefix %q", opts.GenerateName, job.Name, job.GenerateName)
	}

	wrong := job.DeepCopy()
	for i, env := range wrong.Spec.Template.Spec.Containers[0].Env {
		if env.Name == "POD_JOB_NAME" {
			wrong.Spec.Template.Spec.Containers[0].Env[i] = corev1.EnvVar{
				Name:      env.Name,
				ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}},
			}
		}
	}
	if err := checkJobNameSource(wrong); err == nil || !strings.Contains(err.Error(), `"metadata.name"`) {
		t.Fatalf("negative control must reject the pod's own name, got %v", err)
	}
	if err := checkJobNameSource(job); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"POD_NAMESPACE":       "metadata.namespace",
		"POD_SERVICE_ACCOUNT": "spec.serviceAccountName",
	} {
		if got := podField(job, name); got != want {
			t.Errorf("%s field = %q, want %q", name, got, want)
		}
	}
}

func TestRenderProtectsRequestFromPodVariableExpansion(t *testing.T) {
	t.Parallel()
	opts := renderOptions(jobspec.Update)
	opts.Request = json.RawMessage(`{"attempt":17,"value":"$(POD_NAMESPACE) $$ $5"}`)
	job := renderedJob(t, opts)
	args := job.Spec.Template.Spec.Containers[0].Args
	want := `{"attempt":17,"value":"$$(POD_NAMESPACE) $$$$ $$5"}`
	if len(args) != 4 || args[3] != want {
		t.Fatalf("args = %q, want the request escaped for kubelet as %q", args, want)
	}
}

func TestRenderAddsFaultOnlyWhenSupplied(t *testing.T) {
	t.Parallel()
	opts := renderOptions(jobspec.Update)
	withoutFault := renderedJob(t, opts)
	for _, env := range withoutFault.Spec.Template.Spec.Containers[0].Env {
		if env.Name == "CODEGRAPH_BASES_FAULT" {
			t.Fatal("fault environment is present without a fault request")
		}
	}

	opts.Fault = "fail-upload:fixture-region"
	withFault := renderedJob(t, opts)
	for _, env := range withFault.Spec.Template.Spec.Containers[0].Env {
		if env.Name == "CODEGRAPH_BASES_FAULT" && env.Value == opts.Fault && env.ValueFrom == nil {
			return
		}
	}
	t.Error("fault does not reach the builder's environment")
}

func TestRenderAllocatesTheBuilderPod(t *testing.T) {
	t.Parallel()
	opts := renderOptions(jobspec.Full)
	job := renderedJob(t, opts)
	pod := job.Spec.Template.Spec
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken || pod.RuntimeClassName != nil || pod.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("want a native pod with no Kubernetes token and restartPolicy Never, got %+v", pod)
	}
	if pod.TerminationGracePeriodSeconds == nil || *pod.TerminationGracePeriodSeconds != 30 {
		t.Errorf("want a 30-second termination grace period, got %v", pod.TerminationGracePeriodSeconds)
	}
	if pod.NodeSelector["kubernetes.io/os"] != "linux" || pod.NodeSelector["kubernetes.io/arch"] != "amd64" {
		t.Errorf("builder image needs Linux/amd64, pod selects %v", pod.NodeSelector)
	}
	if job.Spec.Template.Labels["theorem.dev/cpu-qos"] != "guaranteed" {
		t.Error("pod must preserve its four-core request through build admission's CPU burst mutation")
	}
	resources := pod.Containers[0].Resources
	for _, requests := range []corev1.ResourceList{resources.Requests, resources.Limits} {
		if got := requests.Cpu(); got.MilliValue() != 4000 {
			t.Errorf("CPU = %s, want four cores", got)
		}
		if got := requests.Memory(); got.Cmp(resource.MustParse("16Gi")) != 0 {
			t.Errorf("memory = %s, want 16Gi", got)
		}
		if got := requests.StorageEphemeral(); got.Cmp(resource.MustParse("40Gi")) != 0 {
			t.Errorf("ephemeral storage = %s, want 40Gi", got)
		}
	}
}

func TestRenderSelectsPlacementAndDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind     jobspec.Kind
		class    string
		deadline int64
	}{
		{jobspec.Update, "example-native-spot", 2700},
		{jobspec.Full, "example-native-ondemand", 14400},
		{jobspec.Withdraw, "example-native-spot", 2700},
		{jobspec.FetchProbe, "example-native-ondemand", 2700},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			opts := renderOptions(tc.kind)
			if tc.kind == jobspec.FetchProbe {
				opts.ComputeClass = opts.OnDemandClass
			}
			job := renderedJob(t, opts)
			pod := job.Spec.Template.Spec
			if got := pod.NodeSelector["cloud.google.com/compute-class"]; got != tc.class {
				t.Errorf("compute class = %q, want %q", got, tc.class)
			}
			if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != tc.deadline || pod.ActiveDeadlineSeconds == nil || *pod.ActiveDeadlineSeconds != tc.deadline {
				t.Errorf("want matching Job and pod deadlines of %d seconds", tc.deadline)
			}
		})
	}
}

func TestFetchProbePinsWorkerWithoutChangingBuilderPlacement(t *testing.T) {
	t.Parallel()
	update := renderedJob(t, renderOptions(jobspec.Update))
	opts := renderOptions(jobspec.FetchProbe)
	opts.ComputeClass = opts.SpotClass
	opts.WorkerCluster = "example-worker"
	probe := renderedJob(t, opts)

	const clusterAnnotation = "theorem.dev/cluster"
	if got := probe.Spec.Template.Annotations[clusterAnnotation]; got != opts.WorkerCluster {
		t.Errorf("probe pod template cluster = %q, want %q", got, opts.WorkerCluster)
	}
	if probe.Annotations[clusterAnnotation] != "" || update.Spec.Template.Annotations[clusterAnnotation] != "" {
		t.Fatal("worker pin must be set only on the probe pod template")
	}
	probePod, updatePod := probe.Spec.Template.Spec, update.Spec.Template.Spec
	const computeClass = "cloud.google.com/compute-class"
	if probePod.NodeSelector[computeClass] != updatePod.NodeSelector[computeClass] ||
		probePod.RuntimeClassName != nil || updatePod.RuntimeClassName != nil {
		t.Fatalf("worker pin changed class or runtime: probe %v/%v, update %v/%v",
			probePod.NodeSelector, probePod.RuntimeClassName, updatePod.NodeSelector, updatePod.RuntimeClassName)
	}
}

func TestRenderRetriesDisruptionsAndStopsOnBuilderFailure(t *testing.T) {
	t.Parallel()
	job := renderedJob(t, renderOptions(jobspec.Update))
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 1 {
		t.Error("a disruption must permit one replacement pod")
	}
	if job.Spec.PodReplacementPolicy == nil || *job.Spec.PodReplacementPolicy != batchv1.Failed {
		t.Error("a replacement pod must wait until its predecessor has failed")
	}
	if job.Spec.TTLSecondsAfterFinished == nil || *job.Spec.TTLSecondsAfterFinished != 86400 {
		t.Error("finished jobs must remain visible for scheduler adoption for one day")
	}
	if job.Spec.PodFailurePolicy == nil || len(job.Spec.PodFailurePolicy.Rules) != 2 {
		t.Fatal("want exactly two pod failure rules")
	}
	count, fail := job.Spec.PodFailurePolicy.Rules[0], job.Spec.PodFailurePolicy.Rules[1]
	if count.Action != batchv1.PodFailurePolicyActionCount || count.OnExitCodes != nil || !slices.Equal(count.OnPodConditions, []batchv1.PodFailurePolicyOnPodConditionsPattern{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue}}) {
		t.Errorf("first rule must count disruptions, got %+v", count)
	}
	exits := fail.OnExitCodes
	if fail.Action != batchv1.PodFailurePolicyActionFailJob || len(fail.OnPodConditions) != 0 || exits == nil || exits.ContainerName == nil || *exits.ContainerName != job.Spec.Template.Spec.Containers[0].Name || exits.Operator != batchv1.PodFailurePolicyOnExitCodesOpNotIn || !slices.Equal(exits.Values, []int32{0}) {
		t.Errorf("second rule must fail the Job on nonzero builder exit, got %+v", fail)
	}
}

func TestRenderRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*jobspec.Options)
	}{
		{"unknown kind", func(opts *jobspec.Options) { opts.Kind = "unknown" }},
		{"no name", func(opts *jobspec.Options) { opts.Name = "" }},
		{"two names", func(opts *jobspec.Options) { opts.GenerateName = "base-acceptance-" }},
		{"class override on update", func(opts *jobspec.Options) { opts.ComputeClass = "fixture-worker-class" }},
		{"worker cluster pin on update", func(opts *jobspec.Options) { opts.WorkerCluster = "example-worker" }},
		{"unpinned fetch probe", func(opts *jobspec.Options) { opts.Kind = jobspec.FetchProbe }},
		{"unconfigured probe class", func(opts *jobspec.Options) {
			opts.Kind, opts.WorkerCluster, opts.ComputeClass = jobspec.FetchProbe, "example-worker", "fixture-worker-class"
		}},
		{"missing on-demand class", func(opts *jobspec.Options) { opts.Kind, opts.OnDemandClass = jobspec.Full, "" }},
		{"request is a list", func(opts *jobspec.Options) { opts.Request = json.RawMessage(`[1]`) }},
		{"request is malformed", func(opts *jobspec.Options) { opts.Request = json.RawMessage(`{"missing":}`) }},
		{"invalid chain selector", func(opts *jobspec.Options) { opts.Chain = "example/fixture" }},
		{"negative attempt", func(opts *jobspec.Options) { opts.Attempt = -1 }},
		{"zero attempt in both inputs", func(opts *jobspec.Options) {
			opts.Attempt, opts.Request = 0, json.RawMessage(`{"attempt":0}`)
		}},
		{"missing request attempt", func(opts *jobspec.Options) { opts.Request = json.RawMessage(`{}`) }},
		{"request attempt disagrees with adoption label", func(opts *jobspec.Options) {
			opts.Request = json.RawMessage(`{"attempt":18}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := renderOptions(jobspec.Update)
			tc.change(&opts)
			if job, err := jobspec.Render(opts); err == nil || job != nil {
				t.Fatalf("Render gave job %v and error %v, want no job and an error", job, err)
			}
		})
	}
}

func renderedJob(t *testing.T, opts jobspec.Options) *batchv1.Job {
	t.Helper()
	job, err := jobspec.Render(opts)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	var submitted batchv1.Job
	if err := json.Unmarshal(data, &submitted); err != nil {
		t.Fatal(err)
	}
	if submitted.APIVersion != "batch/v1" || submitted.Kind != "Job" {
		t.Fatalf("wire object is %s %s, want batch/v1 Job", submitted.APIVersion, submitted.Kind)
	}
	return &submitted
}

func checkJobNameSource(job *batchv1.Job) error {
	const labelSource = "metadata.labels['batch.kubernetes.io/job-name']"
	if got := podField(job, "POD_JOB_NAME"); got != labelSource {
		return fmt.Errorf("POD_JOB_NAME field = %q, want %q", got, labelSource)
	}
	return nil
}

func podField(job *batchv1.Job, name string) string {
	for _, env := range job.Spec.Template.Spec.Containers[0].Env {
		if env.Name == name && env.Value == "" && env.ValueFrom != nil && env.ValueFrom.FieldRef != nil {
			return env.ValueFrom.FieldRef.FieldPath
		}
	}
	return ""
}
