package fault

import (
	"errors"
	"net/http"
	"slices"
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

var (
	kubeNotFound      = rule[error]{input: string(metav1.StatusReasonNotFound), class: Gone, matches: apierrors.IsNotFound}
	kubeForbidden     = rule[error]{input: string(metav1.StatusReasonForbidden), class: Permanent, matches: apierrors.IsForbidden}
	kubeAlreadyExists = rule[error]{input: string(metav1.StatusReasonAlreadyExists), class: Transient, matches: apierrors.IsAlreadyExists}
	kubeConflict      = rule[error]{input: string(metav1.StatusReasonConflict), class: Transient, matches: apierrors.IsConflict}
	kubeInvalid       = rule[error]{input: string(metav1.StatusReasonInvalid), class: CallerFault, matches: apierrors.IsInvalid}
	kubeOrdinary      = []rule[error]{kubeNotFound, kubeForbidden, kubeInvalid}
	kubeProbeRefusals = []rule[error]{
		{input: string(metav1.StatusReasonBadRequest), class: Permanent, matches: apierrors.IsBadRequest},
		{input: string(metav1.StatusReasonUnauthorized), class: Permanent, matches: apierrors.IsUnauthorized},
		kubeForbidden,
		{input: string(metav1.StatusReasonInvalid), class: Permanent, matches: apierrors.IsInvalid},
	}
)

var kubeOperations = [...]ruleRow[error]{
	// If a create was already applied, read the Sandbox again. An unstranded
	// launch also clears its mark as soon as a create finds the name taken.
	{KubeSandboxCreate, Architect, []rule[error]{kubeAlreadyExists, kubeForbidden, kubeInvalid}},
	{KubeSandboxGet, Architect, kubeOrdinary},
	{KubeSandboxList, Controller, kubeOrdinary},
	{KubeSandboxUpdate, Architect, kubeOrdinary},
	// A fenced delete that conflicts must be decided from a fresh read.
	{KubeSandboxDelete, Architect, []rule[error]{kubeNotFound, kubeConflict, kubeForbidden, kubeInvalid}},
	// An Invalid JSON patch can mean the resourceVersion test failed. The
	// Sandbox changed, or the same patch succeeded before an overloaded answer.
	// The launch rereads it and can still report Invalid at the tested version.
	{KubeSandboxPatch, Architect, []rule[error]{
		{input: string(metav1.StatusReasonInvalid), class: Transient, matches: apierrors.IsInvalid},
		kubeNotFound, kubeForbidden,
	}},
	{KubePodCreate, Architect, kubeOrdinary},
	{KubePodGet, Architect, kubeOrdinary},
	{KubePodList, Controller, kubeOrdinary},
	{KubePodUpdate, Architect, kubeOrdinary},
	{KubePodDelete, Architect, kubeOrdinary},
	{KubeSecretCreate, Architect, []rule[error]{kubeAlreadyExists, kubeForbidden, kubeInvalid}},
	{KubeSecretGet, Architect, kubeOrdinary},
	// A bind or refresh rereads a Secret once after a version conflict.
	{KubeSecretUpdate, Architect, []rule[error]{kubeConflict, kubeNotFound, kubeForbidden, kubeInvalid}},
	{KubeSecretDelete, Architect, kubeOrdinary},
	// A write the server applied before answering overloaded may find the
	// name taken or the version changed on resend. Reread and write once more.
	{KubeSecretUpsert, Architect, []rule[error]{kubeAlreadyExists, kubeConflict, kubeForbidden, kubeInvalid}},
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
	{KubeWatch, Controller, []rule[error]{
		{input: string(metav1.StatusReasonExpired), class: Transient, matches: apierrors.IsResourceExpired},
		kubeForbidden,
	}},
	{KubeResend, Architect, nil},
	// A resourceNames grant can report a missing installation piece as forbidden.
	{KubeGetCRD, Log, []rule[error]{kubeNotFound, kubeForbidden}},
	{KubeGetControllerDeployment, Log, []rule[error]{kubeNotFound, kubeForbidden}},
	// A refusal of the probe's request is definitive for the image probe.
	// Create also refuses a missing namespace or CRD. On other probe calls,
	// a 404 does not fail the image. An existing probe Sandbox is inspected
	// before the probe decides whether it is its own leftover to delete.
	{KubeProbeCreate, Log, slices.Concat(kubeProbeRefusals, []rule[error]{
		{input: string(metav1.StatusReasonNotFound), class: Permanent, matches: apierrors.IsNotFound},
		kubeAlreadyExists,
	})},
	{KubeProbeGet, Log, kubeProbeRefusals},
	{KubeProbeDelete, Log, slices.Concat(kubeProbeRefusals, []rule[error]{kubeNotFound, kubeConflict})},
	{KubeProbePodLog, Log, kubeProbeRefusals},
}

// Kubernetes sorts an API error for op. A nil error has no class. The caller
// keeps the API's original error and acts only on classes its operation uses.
func Kubernetes(op Op, err error) Error {
	if err == nil {
		return Error{Boundary: KubernetesBoundary, Op: op}
	}
	if op == KubeResend {
		class, code := kubernetesResend(err)
		return Error{Boundary: KubernetesBoundary, Op: op, Class: class, Code: code, Err: err}
	}
	if failure := classifyRules(KubernetesBoundary, op, err, kubeOperations[:], err); failure != nil {
		return *failure
	}
	return Error{Boundary: KubernetesBoundary, Op: op}
}

// kubernetesResend distinguishes a failed or overloaded API server from a
// refusal and from no answer at all. Client-go supplies a status for an API
// answer, but not for its own deadline or a connection that never reached it.
// APF's TooManyRequests is what reaches us after client-go's Retry-After
// retries. An internal error can come from etcd's throttle. If the answer
// names no reason, 408, 429, and 500 and above count as outages. A proxy's
// 408 can reach client-go without a reason. The launch does not resend a
// 403 (Forbidden), 404 (NotFound), 409 (Conflict or AlreadyExists), or
// 422 (Invalid). The caller can decide from a fresh read, for example
// after a create finds the name taken or a patch fails its fence.
// An admission webhook denial is a refusal regardless of the reason or code.
func kubernetesResend(err error) (Class, string) {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return Transient, UnknownCode
	}
	s := status.Status()
	if strings.Contains(s.Message, "denied the request") {
		return Permanent, "admission_denied"
	}
	reason := s.Reason
	if reason == metav1.StatusReasonUnknown {
		if httpoutage.Is(int(s.Code)) {
			return Transient, strconv.Itoa(int(s.Code))
		}
		switch s.Code {
		case http.StatusForbidden:
			reason = metav1.StatusReasonForbidden
		case http.StatusNotFound:
			reason = metav1.StatusReasonNotFound
		case http.StatusConflict:
			reason = metav1.StatusReasonConflict
		case http.StatusUnprocessableEntity:
			reason = metav1.StatusReasonInvalid
		}
	}
	switch reason {
	case metav1.StatusReasonTooManyRequests, metav1.StatusReasonInternalError,
		metav1.StatusReasonServerTimeout, metav1.StatusReasonTimeout, metav1.StatusReasonServiceUnavailable:
		return Transient, string(reason)
	case metav1.StatusReasonForbidden, metav1.StatusReasonConflict, metav1.StatusReasonAlreadyExists:
		return Permanent, string(reason)
	case metav1.StatusReasonNotFound:
		return Gone, string(reason)
	case metav1.StatusReasonInvalid:
		return CallerFault, string(reason)
	}
	return Transient, UnknownCode
}

func kubernetesOperations() []Operation {
	ops := ruleOperations(KubernetesBoundary, kubeOperations[:])
	for i := range ops {
		if ops[i].Op == KubeResend {
			ops[i].Known = []KnownError{
				{"admission_denied", Permanent},
				{"TooManyRequests, InternalError, ServerTimeout, Timeout, ServiceUnavailable", Transient},
				{"408, 429 or 500 and above without a reason", Transient},
				{"403 Forbidden", Permanent},
				{"404 NotFound", Gone},
				{"409 Conflict", Permanent},
				{"409 AlreadyExists", Permanent},
				{"422 Invalid", CallerFault},
			}
			break
		}
	}
	return ops
}
