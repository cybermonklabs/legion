package fault

import (
	"errors"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/httpoutage"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const KubernetesBoundary Boundary = "kubernetes"

const (
	KubeSandboxCreate           Op = "sandbox_create"
	KubeSandboxGet              Op = "sandbox_get"
	KubeSandboxList             Op = "sandbox_list"
	KubeSandboxUpdate           Op = "sandbox_update"
	KubeSandboxDelete           Op = "sandbox_delete"
	KubeSandboxPatch            Op = "sandbox_patch_fence"
	KubePodCreate               Op = "pod_create"
	KubePodGet                  Op = "pod_get"
	KubePodList                 Op = "pod_list"
	KubePodUpdate               Op = "pod_update"
	KubePodDelete               Op = "pod_delete"
	KubeSecretCreate            Op = "secret_create"
	KubeSecretGet               Op = "secret_get"
	KubeSecretUpdate            Op = "secret_update"
	KubeSecretDelete            Op = "secret_delete"
	KubeSecretUpsert            Op = "secret_upsert"
	KubeServiceCreate           Op = "service_create"
	KubeServiceGet              Op = "service_get"
	KubeServiceList             Op = "service_list"
	KubeServiceUpdate           Op = "service_update"
	KubeServiceDelete           Op = "service_delete"
	KubePVCCreate               Op = "pvc_create"
	KubePVCGet                  Op = "pvc_get"
	KubePVCUpdate               Op = "pvc_update"
	KubePVCDelete               Op = "pvc_delete"
	KubeWatch                   Op = "watch"
	KubeResend                  Op = "launch_resend"
	KubeGetCRD                  Op = "sandbox_crd_get"
	KubeGetControllerDeployment Op = "sandbox_controller_deployment_get"
	KubeProbeCreate             Op = "probe_sandbox_create"
	KubeProbeGet                Op = "probe_sandbox_get"
	KubeProbeDelete             Op = "probe_sandbox_delete"
	KubeProbePodLog             Op = "probe_pod_log"
)

type kubeRule struct {
	reason  metav1.StatusReason
	class   Class
	matches func(error) bool
}

var (
	kubeNotFound      = kubeRule{metav1.StatusReasonNotFound, Gone, apierrors.IsNotFound}
	kubeForbidden     = kubeRule{metav1.StatusReasonForbidden, Permanent, apierrors.IsForbidden}
	kubeAlreadyExists = kubeRule{metav1.StatusReasonAlreadyExists, Transient, apierrors.IsAlreadyExists}
	kubeConflict      = kubeRule{metav1.StatusReasonConflict, Transient, apierrors.IsConflict}
	kubeInvalid       = kubeRule{metav1.StatusReasonInvalid, CallerFault, apierrors.IsInvalid}
	kubeOrdinary      = []kubeRule{kubeNotFound, kubeForbidden, kubeInvalid}
	kubeProbeRefusals = []kubeRule{
		{metav1.StatusReasonBadRequest, Permanent, apierrors.IsBadRequest},
		{metav1.StatusReasonUnauthorized, Permanent, apierrors.IsUnauthorized},
		kubeForbidden,
		{metav1.StatusReasonInvalid, Permanent, apierrors.IsInvalid},
	}
)

var kubeOperations = [...]struct {
	op        Op
	recipient Recipient
	rules     []kubeRule
}{
	// If a create was already applied, read the Sandbox again. An unstranded
	// launch also clears its mark as soon as a create finds the name taken.
	{KubeSandboxCreate, Architect, []kubeRule{kubeAlreadyExists, kubeForbidden, kubeInvalid}},
	{KubeSandboxGet, Architect, kubeOrdinary},
	{KubeSandboxList, Controller, kubeOrdinary},
	{KubeSandboxUpdate, Architect, kubeOrdinary},
	// A fenced delete that conflicts must be decided from a fresh read.
	{KubeSandboxDelete, Architect, []kubeRule{kubeNotFound, kubeConflict, kubeForbidden, kubeInvalid}},
	// An Invalid JSON patch can mean the resourceVersion test failed. The
	// Sandbox changed, or the same patch succeeded before an overloaded answer.
	// The launch rereads it and can still report Invalid at the tested version.
	{KubeSandboxPatch, Architect, []kubeRule{{metav1.StatusReasonInvalid, Transient, apierrors.IsInvalid}, kubeNotFound, kubeForbidden}},
	{KubePodCreate, Architect, kubeOrdinary},
	{KubePodGet, Architect, kubeOrdinary},
	{KubePodList, Controller, kubeOrdinary},
	{KubePodUpdate, Architect, kubeOrdinary},
	{KubePodDelete, Architect, kubeOrdinary},
	{KubeSecretCreate, Architect, []kubeRule{kubeAlreadyExists, kubeForbidden, kubeInvalid}},
	{KubeSecretGet, Architect, kubeOrdinary},
	// A bind or refresh rereads a Secret once after a version conflict.
	{KubeSecretUpdate, Architect, []kubeRule{kubeConflict, kubeNotFound, kubeForbidden, kubeInvalid}},
	{KubeSecretDelete, Architect, kubeOrdinary},
	// A write the server applied before answering overloaded may find the
	// name taken or the version changed on resend. Reread and write once more.
	{KubeSecretUpsert, Architect, []kubeRule{kubeAlreadyExists, kubeConflict, kubeForbidden, kubeInvalid}},
	{KubeServiceCreate, Architect, kubeOrdinary},
	{KubeServiceGet, Architect, kubeOrdinary},
	{KubeServiceList, Controller, kubeOrdinary},
	{KubeServiceUpdate, Architect, kubeOrdinary},
	{KubeServiceDelete, Architect, kubeOrdinary},
	{KubePVCCreate, Architect, kubeOrdinary},
	{KubePVCGet, Architect, kubeOrdinary},
	{KubePVCUpdate, Architect, kubeOrdinary},
	{KubePVCDelete, Architect, kubeOrdinary},
	// An expired resource version calls for a fresh list, which the client-go
	// informer already does. The launch's resend does not handle watches.
	{KubeWatch, Controller, []kubeRule{{metav1.StatusReasonExpired, Transient, apierrors.IsResourceExpired}, kubeForbidden}},
	{KubeResend, Architect, nil},
	// A resourceNames grant can report a missing installation piece as forbidden.
	{KubeGetCRD, Log, []kubeRule{kubeNotFound, kubeForbidden}},
	{KubeGetControllerDeployment, Log, []kubeRule{kubeNotFound, kubeForbidden}},
	// A refusal of the probe's request is definitive for the image probe.
	// Create also refuses a missing namespace or CRD. On other probe calls,
	// a 404 does not fail the image. An existing probe Sandbox is inspected
	// before the probe decides whether it is its own leftover to delete.
	{KubeProbeCreate, Log, append(append([]kubeRule{}, kubeProbeRefusals...), kubeRule{metav1.StatusReasonNotFound, Permanent, apierrors.IsNotFound}, kubeAlreadyExists)},
	{KubeProbeGet, Log, kubeProbeRefusals},
	{KubeProbeDelete, Log, append(append([]kubeRule{}, kubeProbeRefusals...), kubeNotFound, kubeConflict)},
	{KubeProbePodLog, Log, kubeProbeRefusals},
}

// Kubernetes sorts an API error for op. A nil error has no class. The caller
// keeps the API's original error and acts only on classes its operation uses.
func Kubernetes(op Op, err error) Error {
	f := Error{Boundary: KubernetesBoundary, Op: op, Err: err}
	if err == nil {
		return f
	}
	f.Class, f.Code = Transient, UnknownCode
	if op == KubeResend {
		f.Class, f.Code = kubernetesResend(err)
		return f
	}
	for _, operation := range kubeOperations {
		if operation.op != op {
			continue
		}
		for _, rule := range operation.rules {
			if rule.matches(err) {
				f.Class, f.Code = rule.class, string(rule.reason)
				return f
			}
		}
		break
	}
	return f
}

// kubernetesResend distinguishes a failed or overloaded API server from a
// refusal and from no answer at all. Client-go supplies a status for an API
// answer, but not for its own deadline or a connection that never reached it.
// APF's TooManyRequests is what reaches us after client-go's Retry-After
// retries. An internal error can come from etcd's throttle. If the answer
// names no reason, use its HTTP code (408, 429, or 500 and up). In particular,
// client-go assigns no reason to a 408 from a proxy. An admission webhook
// denial is a refusal regardless of the reason or code.
func kubernetesResend(err error) (Class, string) {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return Transient, UnknownCode
	}
	s := status.Status()
	if strings.Contains(s.Message, "denied the request") {
		return Permanent, "admission_denied"
	}
	switch s.Reason {
	case metav1.StatusReasonTooManyRequests, metav1.StatusReasonInternalError,
		metav1.StatusReasonServerTimeout, metav1.StatusReasonTimeout, metav1.StatusReasonServiceUnavailable:
		return Transient, string(s.Reason)
	case metav1.StatusReasonUnknown:
		if httpoutage.Is(int(s.Code)) {
			return Transient, strconv.Itoa(int(s.Code))
		}
	}
	return Transient, UnknownCode
}

func kubernetesOperations() []Operation {
	ops := make([]Operation, 0, len(kubeOperations))
	for _, row := range kubeOperations {
		var known []KnownError
		for _, rule := range row.rules {
			known = append(known, KnownError{string(rule.reason), rule.class})
		}
		if row.op == KubeResend {
			known = []KnownError{
				{"admission_denied", Permanent},
				{"TooManyRequests, InternalError, ServerTimeout, Timeout, ServiceUnavailable", Transient},
				{"408, 429 or 500 and above without a reason", Transient},
			}
		}
		ops = append(ops, Operation{KubernetesBoundary, row.op, row.recipient, known})
	}
	return ops
}
