// Package heldinputs reads maintenance inputs through the existing Kubernetes client interfaces.
package heldinputs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	contract "github.com/sjawhar/envoy/heldinputs"
)

// Loader receives trusted template and binary settings, never caller-selected fixed-Job settings.
type Loader struct {
	Client      kubernetes.Interface
	Stack       string
	Template    map[string]string
	Job         contract.JobIdentity
	Build       contract.BuildIdentity
	Targets     []contract.StoreTarget
	Implemented []contract.Operation
	LogIgnored  func(name string)
}

// InCluster opens only the pod's Kubernetes identity, with no kubeconfig fallback.
func InCluster() (kubernetes.Interface, error) {
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("cannot open in-cluster Kubernetes credentials")
	}
	return kubernetes.NewForConfig(config)
}

// ReadProvisioning captures effective settings only after a successful named report read.
func ReadProvisioning(ctx context.Context, client kubernetes.Interface, namespace, name string, committed contract.OptionalString) (*contract.ProvisioningSnapshot, error) {
	if client == nil || namespace == "" || name == "" {
		return nil, errors.New("Kubernetes client and effective report name are required")
	}
	object, err := client.CoreV1().ConfigMaps(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read effective provisioning ConfigMap %s/%s: %w", namespace, name, err)
	}
	return contract.NewProvisioningSnapshot(versionOf(object), object.Data, committed)
}

// Prepared retains one original preclaim version and a detached, validated input snapshot.
type Prepared struct {
	claim    *corev1.ConfigMap
	spec     contract.SnapshotSpec
	inputs   contract.OperationInputs
	consumed bool
}

// LoadNew reads the commands' report first and reads the deployment report exactly once.
// It writes nothing; the shared claim consumer must use the original version in Claim.
func (loader Loader) LoadNew(ctx context.Context, operation contract.Operation, args []string) (*Prepared, error) {
	if loader.Client == nil {
		return nil, errors.New("missing Kubernetes client")
	}
	if err := contract.ValidateTemplate(loader.Template, operation); err != nil {
		return nil, err
	}
	if operation == contract.HoldRecover || operation == contract.HoldKeygen || operation == contract.HoldBootstrap {
		return nil, errors.New("recovery and setup do not load fresh deployment inputs")
	}
	if operation == contract.StreamsUpdateLanes {
		if len(args) != 4 {
			return nil, errors.New("operation is not the verified complete maintenance argument array")
		}
		matched, err := contract.MatchOperation(loader.Stack, args, loader.Targets, loader.Implemented, args[3])
		if err != nil || matched != operation {
			return nil, errors.New("operation is not the verified complete maintenance argument array")
		}
	}
	parts := strings.Split(loader.Template["ENVOY_TOPOLOGY_REPORT"], "/")
	if len(parts) != 2 {
		return nil, errors.New("invalid commands' report reference")
	}
	claim, err := loader.Client.CoreV1().ConfigMaps(parts[0]).Get(ctx, parts[1], metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read commands' report: %w", err)
	}
	if claim.UID == "" || claim.ResourceVersion == "" {
		return nil, errors.New("commands' report has no UID or resourceVersion")
	}
	if claim.Data["hold"] != "" || claim.Data["runner"] != "" {
		return nil, errors.New("an existing run must resolve its journal before reading fresh inputs")
	}
	namespace := loader.Template["ENVOY_HUB_NAMESPACE"]
	if parts[0] != namespace || parts[1] != "envoy-topology-report" {
		return nil, errors.New("fixed commands' report is not the hub's envoy-topology-report")
	}
	_, err = loader.Client.CoreV1().ConfigMaps(namespace).Get(ctx, "envoy-administrator-run", metav1.GetOptions{})
	if err == nil {
		return nil, errors.New("administrator run blocks a new maintenance claim")
	}
	if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("read administrator-run flag: %w", err)
	}
	deploy, err := loader.Client.CoreV1().ConfigMaps(namespace).Get(ctx, "envoy-deploy-report", metav1.GetOptions{})
	if err != nil {
		return nil, laneInputError(operation, args, "envoy-cluster", fmt.Errorf("read deployment report: %w", err))
	}
	if deploy.UID == "" || deploy.ResourceVersion == "" {
		return nil, laneInputError(operation, args, "envoy-cluster", errors.New("deployment report has no UID or resourceVersion"))
	}
	report, err := contract.ParseReport(deploy.Data)
	if err != nil {
		return nil, laneInputError(operation, args, "envoy-cluster", err)
	}
	for _, name := range report.IgnoredKeys() {
		if loader.LogIgnored != nil {
			loader.LogIgnored(name)
		}
	}
	if err := report.CheckTarget(loader.Stack, loader.Build.Release); err != nil {
		return nil, laneInputError(operation, args, "envoy-cluster", err)
	}
	lanes, _ := report.Value("lanes")
	matched, err := contract.MatchOperation(loader.Stack, args, loader.Targets, loader.Implemented, lanes)
	if err != nil || matched != operation {
		return nil, errors.New("operation is not the verified complete maintenance argument array")
	}
	if operation == contract.StreamsUpdateLanes {
		if _, present := report.Value("ENVOY_NATIVE_SENDS"); !present {
			return nil, fmt.Errorf("dispatch ENVOY_NATIVE_SENDS address is absent (lanes %s)", lanes)
		}
	}
	inputs, err := report.Project(operation)
	if err != nil {
		return nil, laneInputError(operation, args, "envoy-cluster", err)
	}
	if operation == contract.StreamsUpdateLanes {
		env, unavailable := inputs.TopologyEnvironment(versionOf(deploy))
		if len(unavailable) != 0 {
			return nil, fmt.Errorf("applied-lane proof address unavailable for %s (lanes %s)", strings.Join(unavailable, ", "), lanes)
		}
		nativeNS, nativeName, _ := strings.Cut(env["ENVOY_TOPOLOGY_NATIVE_SENDS"], "/")
		native, err := loader.Client.CoreV1().ConfigMaps(nativeNS).Get(ctx, nativeName, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("read dispatch applied-lane record %s/%s for lanes %s: %w", nativeNS, nativeName, lanes, err)
		}
		deployRaw, deployPresent := report.Value("lanes-applied")
		dispatchRaw, dispatchPresent := native.Data["lanes-applied"]
		if err := contract.CheckAppliedLanes(lanes, contract.OptionalString{Value: deployRaw, Present: deployPresent}, contract.OptionalString{Value: dispatchRaw, Present: dispatchPresent}); err != nil {
			return nil, err
		}
	}
	job, err := VerifyJob(ctx, loader.Client, loader.Job, args)
	if err != nil {
		return nil, err
	}
	spec := contract.SnapshotSpec{Operation: operation, Args: slices.Clone(args), Source: versionOf(deploy), Claim: versionOf(claim), Report: maps.Clone(deploy.Data), ClaimData: maps.Clone(claim.Data), Template: maps.Clone(loader.Template), Job: job, Build: loader.Build}
	if err := spec.ValidateOriginal(); err != nil {
		return nil, err
	}
	return &Prepared{claim: claim.DeepCopy(), inputs: inputs, spec: spec}, nil
}

func laneInputError(operation contract.Operation, args []string, program string, err error) error {
	if operation != contract.StreamsUpdateLanes || len(args) != 4 {
		return err
	}
	return fmt.Errorf("%s input for lanes %s: %w", program, args[3], err)
}

// Inputs returns a detached operation-only projection, including the full Service names union.
func (prepared *Prepared) Inputs() contract.OperationInputs {
	out := prepared.inputs
	out.Values = maps.Clone(out.Values)
	out.Listed = slices.Clone(out.Listed)
	return out
}

// ClaimWriter is the shared claim's version-bound first-claim entry point.
// It must conditionally update the supplied report revision, never refresh it with old inputs.
type ClaimWriter func(context.Context, *corev1.ConfigMap, string, contract.JobIdentity) error

// Claimed is created only after the shared claim accepts the original report version.
type Claimed struct{ spec contract.SnapshotSpec }

// Claim consumes the prepared inputs once, including on conflict or an unknown write outcome.
func (prepared *Prepared) Claim(ctx context.Context, hold string, write ClaimWriter) (*Claimed, error) {
	if prepared == nil || prepared.consumed {
		return nil, errors.New("prepared input version was already consumed")
	}
	prepared.consumed = true
	if hold == "" || write == nil {
		return nil, errors.New("hold and version-bound shared claim writer are required")
	}
	if err := write(ctx, prepared.claim.DeepCopy(), hold, prepared.spec.Job); err != nil {
		return nil, err
	}
	prepared.spec.Hold = hold
	return &Claimed{spec: prepared.spec}, nil
}

// Snapshot binds the original values to the broker's accepted prepare generation.
func (claimed *Claimed) Snapshot(hold string, prepareGeneration uint64) (*contract.Snapshot, error) {
	if claimed == nil || claimed.spec.Hold != hold {
		return nil, errors.New("prepared hold differs from the claimed run")
	}
	spec := claimed.spec
	spec.PrepareGeneration = prepareGeneration
	return contract.NewSnapshot(spec)
}

// VerifyJob verifies Job UID and the current pod's controller reference using get-Job/list-pods.
func VerifyJob(ctx context.Context, client kubernetes.Interface, expected contract.JobIdentity, args []string) (contract.JobIdentity, error) {
	if expected.Namespace == "" || expected.Name == "" || expected.UID == "" || expected.PodUID == "" {
		return contract.JobIdentity{}, errors.New("missing fixed Job identity")
	}
	job, err := client.BatchV1().Jobs(expected.Namespace).Get(ctx, expected.Name, metav1.GetOptions{})
	if err != nil {
		return contract.JobIdentity{}, fmt.Errorf("read maintenance Job: %w", err)
	}
	if string(job.UID) != expected.UID || job.DeletionTimestamp != nil || !strings.HasPrefix(job.Name, "envoy-maintenance-") {
		return contract.JobIdentity{}, errors.New("maintenance Job identity changed")
	}
	container, err := maintenanceContainer(job)
	if err != nil {
		return contract.JobIdentity{}, err
	}
	if !slices.Equal(container.Args, args) {
		return contract.JobIdentity{}, errors.New("operation arguments differ from the verified Job")
	}
	pods, err := client.CoreV1().Pods(expected.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "batch.kubernetes.io/controller-uid=" + expected.UID})
	if err != nil {
		return contract.JobIdentity{}, fmt.Errorf("list maintenance Job pods: %w", err)
	}
	found := false
	for _, pod := range pods.Items {
		if string(pod.UID) != expected.PodUID {
			continue
		}
		if found || pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
			return contract.JobIdentity{}, errors.New("maintenance pod is not one current controller-owned pod")
		}
		owner := metav1.GetControllerOf(&pod)
		if owner == nil || owner.APIVersion != "batch/v1" || owner.Kind != "Job" || owner.Name != job.Name || owner.UID != job.UID {
			return contract.JobIdentity{}, errors.New("maintenance pod controller does not match the Job")
		}
		found = true
	}
	if !found {
		return contract.JobIdentity{}, errors.New("maintenance pod UID is absent from its controller listing")
	}
	expected.Image = container.Image
	return expected, nil
}

func maintenanceContainer(job *batchv1.Job) (corev1.Container, error) {
	if len(job.Spec.Template.Spec.Containers) != 1 {
		return corev1.Container{}, errors.New("fixed maintenance Job must have one container")
	}
	container := job.Spec.Template.Spec.Containers[0]
	if !slices.Equal(container.Command, []string{"envoy-infra"}) {
		return corev1.Container{}, errors.New("fixed maintenance Job command differs")
	}
	return container, nil
}

func versionOf(object *corev1.ConfigMap) contract.ObjectVersion {
	return contract.ObjectVersion{Namespace: object.Namespace, Name: object.Name, UID: string(object.UID), ResourceVersion: object.ResourceVersion, Digest: contract.DataDigest(object.Data)}
}
