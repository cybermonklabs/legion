// Package jobspec renders Kubernetes Jobs for CodeGraph base builders.
package jobspec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Kind selects the builder subcommand.
type Kind string

const (
	Update          Kind = "update"
	Full            Kind = "full"
	InitializeIndex Kind = "initialize-index"
	List            Kind = "list"
	Withdraw        Kind = "withdraw"
	BucketGC        Kind = "bucket-gc"
	Retire          Kind = "retire"
	FetchProbe      Kind = "fetch-probe"
)

// Kinds returns every builder kind, in the order the build usage line names them. Render and the
// builder request accept exactly these kinds.
func Kinds() []Kind {
	return []Kind{Update, Full, InitializeIndex, List, Withdraw, BucketGC, Retire, FetchProbe}
}

const (
	// ChainLabel identifies the chain when the scheduler lists its Jobs.
	ChainLabel = "codegraph-bases.theorem.dev/chain"
	// AttemptLabel identifies the attempt within the chain's run.
	AttemptLabel = "codegraph-bases.theorem.dev/attempt"

	computeClassKey = "cloud.google.com/compute-class"
	queueLabel      = "kueue.x-k8s.io/queue-name"
	sessionLabel    = "theorem.dev/omp-session"
	sessionTitle    = "theorem.dev/omp-session-title"
	clusterPin      = "theorem.dev/cluster"
	containerName   = "builder"
)

// JobMemory is the memory request and limit of every builder Job. The builder derives the
// engine's Node heap limit from it when the Job's cgroup memory limit cannot be read.
const JobMemory = "16Gi"

// Options selects the Job's identity, placement, disk profile, and builder input.
// Set Name for scheduler adoption or GenerateName for a session submission.
// The request supplies the builder's input, while Kubernetes supplies the actual Job name.
type Options struct {
	Kind              Kind
	Name              string
	GenerateName      string
	Namespace         string
	Image             string
	ServiceAccount    string
	Queue             string
	SpotClass         string
	OnDemandClass     string
	ComputeClass      string
	WorkerCluster     string
	Chain             string
	Attempt           int
	Request           json.RawMessage
	DiskProfile       DiskProfile
	Fault             string
	Measurements      bool
	BrokerEgressLabel string
	SessionID         string
	SessionTitle      string
}

// ValidateListRequestIdentity refuses repository and engine fields in a sealed list request,
// including an explicit null or zero value.
func ValidateListRequestIdentity(request json.RawMessage) error {
	var fields struct {
		Repo         json.RawMessage `json:"repo"`
		RepositoryID json.RawMessage `json:"repositoryId"`
		Engine       json.RawMessage `json:"engine"`
	}
	if err := json.Unmarshal(request, &fields); err != nil {
		return fmt.Errorf("read list request identity: %w", err)
	}
	if fields.Repo != nil || fields.RepositoryID != nil || fields.Engine != nil {
		return errors.New("list requires no repository or engine identity")
	}
	return nil
}

// Render builds a Job for submission to a Kubernetes API. It escapes dollar
// signs in the request so kubelet passes the original JSON to the builder.
func Render(opts Options) (*batchv1.Job, error) {
	if err := validateOptions(opts); err != nil {
		return nil, err
	}
	if opts.Kind == List {
		if err := ValidateListRequestIdentity(opts.Request); err != nil {
			return nil, err
		}
	}
	deadline, class, err := placement(opts)
	if err != nil {
		return nil, err
	}

	var request struct {
		Attempt      int   `json:"attempt"`
		RepositoryID int64 `json:"repositoryId"`
		Engine       struct {
			Hash string `json:"hash"`
		} `json:"engine"`
		Test       map[string]string `json:"testBuckets"`
		Production map[string]string `json:"productionBuckets"`
	}
	if err := json.Unmarshal(opts.Request, &request); err != nil {
		return nil, fmt.Errorf("read builder request: %w", err)
	}
	if request.Attempt != opts.Attempt {
		return nil, fmt.Errorf("builder request attempt %d does not match Job attempt %d", request.Attempt, opts.Attempt)
	}
	if err := opts.DiskProfile.validate(opts.Kind, class, request.RepositoryID, request.Engine.Hash); err != nil {
		return nil, err
	}

	labels := map[string]string{
		ChainLabel:   opts.Chain,
		AttemptLabel: strconv.Itoa(opts.Attempt),
	}
	if opts.SessionID != "" {
		labels[sessionLabel] = opts.SessionID
	}
	var annotations map[string]string
	if opts.SessionTitle != "" {
		annotations = map[string]string{sessionTitle: opts.SessionTitle}
	}
	podAnnotations := maps.Clone(annotations)
	if opts.WorkerCluster != "" {
		if podAnnotations == nil {
			podAnnotations = make(map[string]string, 1)
		}
		podAnnotations[clusterPin] = opts.WorkerCluster
	}
	jobLabels := maps.Clone(labels)
	if opts.Queue != "" {
		jobLabels[queueLabel] = opts.Queue
	}
	labels["theorem.dev/cpu-qos"] = "guaranteed"
	if opts.BrokerEgressLabel != "" {
		if _, occupied := labels[opts.BrokerEgressLabel]; occupied {
			return nil, fmt.Errorf("broker egress label %q is already in use", opts.BrokerEgressLabel)
		}
		labels[opts.BrokerEgressLabel] = "true"
	}

	requests := corev1.ResourceList{
		corev1.ResourceCPU:              resource.MustParse("4"),
		corev1.ResourceMemory:           resource.MustParse(JobMemory),
		corev1.ResourceEphemeralStorage: *resource.NewQuantity(opts.DiskProfile.RequestBytes, resource.DecimalSI),
	}
	limits := requests.DeepCopy()
	limits[corev1.ResourceEphemeralStorage] = *resource.NewQuantity(opts.DiskProfile.LimitBytes, resource.DecimalSI)
	args := []string{"build", string(opts.Kind), "--request", strings.ReplaceAll(string(opts.Request), "$", "$$")}
	args = appendBucketArgs(args, "--test-buckets", request.Test)
	args = appendBucketArgs(args, "--production-buckets", request.Production)
	args = append(args, "--required-disk-bytes="+strconv.FormatInt(opts.DiskProfile.RequiredBytes, 10))
	if opts.Measurements {
		args = append(args, "--measurements")
	}
	env := []corev1.EnvVar{
		podFieldEnv("POD_NAMESPACE", "metadata.namespace"),
		podFieldEnv("POD_SERVICE_ACCOUNT", "spec.serviceAccountName"),
		podFieldEnv("POD_UID", "metadata.uid"),
		podFieldEnv("POD_JOB_NAME", "metadata.labels['batch.kubernetes.io/job-name']"),
	}
	if opts.Fault != "" {
		env = append(env, corev1.EnvVar{Name: "CODEGRAPH_BASES_FAULT", Value: strings.ReplaceAll(opts.Fault, "$", "$$")})
	}

	return &batchv1.Job{
		TypeMeta: metav1.TypeMeta{APIVersion: batchv1.SchemeGroupVersion.String(), Kind: "Job"},
		ObjectMeta: metav1.ObjectMeta{
			Name:         opts.Name,
			GenerateName: opts.GenerateName,
			Namespace:    opts.Namespace,
			Labels:       jobLabels,
			Annotations:  annotations,
		},
		Spec: batchv1.JobSpec{
			ActiveDeadlineSeconds:   new(deadline),
			BackoffLimit:            new(int32(1)),
			PodReplacementPolicy:    new(batchv1.Failed),
			TTLSecondsAfterFinished: new(int32(86400)),
			PodFailurePolicy: &batchv1.PodFailurePolicy{Rules: []batchv1.PodFailurePolicyRule{
				{
					Action: batchv1.PodFailurePolicyActionCount,
					OnPodConditions: []batchv1.PodFailurePolicyOnPodConditionsPattern{
						{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue},
					},
				},
				{
					Action: batchv1.PodFailurePolicyActionFailJob,
					OnExitCodes: &batchv1.PodFailurePolicyOnExitCodesRequirement{
						ContainerName: new(containerName),
						Operator:      batchv1.PodFailurePolicyOnExitCodesOpNotIn,
						Values:        []int32{0},
					},
				},
			}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels, Annotations: podAnnotations},
				Spec: corev1.PodSpec{
					ActiveDeadlineSeconds:         new(deadline),
					TerminationGracePeriodSeconds: new(int64(30)),
					RestartPolicy:                 corev1.RestartPolicyNever,
					ServiceAccountName:            opts.ServiceAccount,
					AutomountServiceAccountToken:  new(false),
					NodeSelector: map[string]string{
						computeClassKey:      class,
						"kubernetes.io/os":   "linux",
						"kubernetes.io/arch": "amd64",
					},
					Containers: []corev1.Container{{
						Name:  containerName,
						Image: opts.Image,
						Args:  args,
						Env:   env,
						Resources: corev1.ResourceRequirements{
							Requests: requests,
							Limits:   limits,
						},
					}},
				},
			},
		},
	}, nil
}

func appendBucketArgs(args []string, flag string, buckets map[string]string) []string {
	if len(buckets) == 0 {
		return args
	}
	pair := make([]string, 0, len(buckets))
	for _, region := range slices.Sorted(maps.Keys(buckets)) {
		pair = append(pair, region+"="+buckets[region])
	}
	return append(args, flag, strings.ReplaceAll(strings.Join(pair, ","), "$", "$$"))
}

func validateOptions(opts Options) error {
	switch {
	case (opts.Name == "") == (opts.GenerateName == ""):
		return fmt.Errorf("set exactly one of name and generateName")
	case opts.Namespace == "" || opts.Image == "" || opts.ServiceAccount == "":
		return fmt.Errorf("namespace, image and service account are required")
	case opts.Chain == "" || len(validation.IsValidLabelValue(opts.Chain)) != 0:
		return fmt.Errorf("chain must be a nonempty Kubernetes label value")
	case opts.Attempt < 1:
		return fmt.Errorf("attempt must be positive")
	case len(validation.IsValidLabelValue(opts.SessionID)) != 0:
		return fmt.Errorf("session ID must be a Kubernetes label value")
	case !utf8.Valid(opts.Request) || !json.Valid(opts.Request) || !bytes.HasPrefix(bytes.TrimSpace(opts.Request), []byte("{")):
		return fmt.Errorf("request must be a JSON object")
	}
	return nil
}

func placement(opts Options) (int64, string, error) {
	if opts.ComputeClass != "" && opts.Kind != FetchProbe {
		return 0, "", fmt.Errorf("compute class override is only valid for fetch-probe")
	}
	if opts.WorkerCluster != "" && opts.Kind != FetchProbe {
		return 0, "", fmt.Errorf("worker cluster pin is only valid for fetch-probe")
	}
	if opts.Kind == FetchProbe && opts.WorkerCluster == "" {
		return 0, "", fmt.Errorf("fetch-probe requires a worker cluster pin")
	}
	if !slices.Contains(Kinds(), opts.Kind) {
		return 0, "", fmt.Errorf("unknown builder kind %q", opts.Kind)
	}
	deadline := int64(2700)
	class := opts.SpotClass
	switch opts.Kind {
	case Full:
		deadline = 14400
		class = opts.OnDemandClass
	case FetchProbe:
		if opts.ComputeClass != "" && opts.ComputeClass != opts.SpotClass {
			return 0, "", fmt.Errorf("fetch-probe compute class must match the configured spot class %q", opts.SpotClass)
		}
	}
	if class == "" || len(validation.IsValidLabelValue(class)) != 0 {
		return 0, "", fmt.Errorf("compute class for %s must be a nonempty Kubernetes label value", opts.Kind)
	}
	return deadline, class, nil
}

// ComputeClassFor returns the class used to select a Job's disk profile.
func ComputeClassFor(opts Options) (string, error) {
	_, class, err := placement(opts)
	return class, err
}

func podFieldEnv(name, field string) corev1.EnvVar {
	return corev1.EnvVar{
		Name: name,
		ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: field},
		},
	}
}
