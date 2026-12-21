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
	// A write fenced by the Sandbox's resourceVersion rereads it after a conflict.
	{KubeSandboxUpdate, Architect, []rule[error]{kubeConflict, kubeNotFound, kubeForbidden, kubeInvalid}},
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

// A resend handles temporary API answers after client-go's own retries. A refusal
// needs a fresh decision instead, such as rereading the Sandbox after a conflict.
var kubeResendOperations = [...]ruleRow[metav1.Status]{
	{KubeResend, Architect, []rule[metav1.Status]{
		// An admission denial is a refusal regardless of the reason or code.
		{input: "admission_denied", class: Permanent, matches: func(s metav1.Status) bool {
			return strings.Contains(s.Message, "denied the request")
		}},
		{input: "408, 429 or 500 and above without a reason", class: Transient, matches: func(s metav1.Status) bool {
			return s.Reason == metav1.StatusReasonUnknown && httpoutage.Is(int(s.Code))
		}, codeFrom: func(s metav1.Status) string { return strconv.Itoa(int(s.Code)) }},
		kubeResendReason(metav1.StatusReasonTooManyRequests, Transient, 0),
		kubeResendReason(metav1.StatusReasonInternalError, Transient, 0),
		kubeResendReason(metav1.StatusReasonServerTimeout, Transient, 0),
		kubeResendReason(metav1.StatusReasonTimeout, Transient, 0),
		kubeResendReason(metav1.StatusReasonServiceUnavailable, Transient, 0),
		kubeResendReason(metav1.StatusReasonForbidden, Permanent, http.StatusForbidden),
		kubeResendReason(metav1.StatusReasonNotFound, Gone, http.StatusNotFound),
		kubeResendReason(metav1.StatusReasonConflict, Permanent, http.StatusConflict),
		kubeResendReason(metav1.StatusReasonAlreadyExists, Permanent, 0),
		kubeResendReason(metav1.StatusReasonInvalid, CallerFault, http.StatusUnprocessableEntity),
	}},
}

// A reasonless status can use an HTTP fallback, but a named reason takes precedence.
func kubeResendReason(reason metav1.StatusReason, class Class, fallback int32) rule[metav1.Status] {
	input := string(reason)
	if fallback != 0 {
		input = strconv.Itoa(int(fallback)) + " " + input
	}
	return rule[metav1.Status]{
		input: input, class: class, code: string(reason),
		matches: func(s metav1.Status) bool {
			return s.Reason == reason || (fallback != 0 && s.Reason == metav1.StatusReasonUnknown && s.Code == fallback)
		},
	}
}

// Kubernetes sorts an API error for op. A nil error has no class. The caller
// keeps the API's original error and acts only on classes its operation uses.
func Kubernetes(op Op, err error) Error {
	if op == KubeResend {
		var status apierrors.APIStatus
		if errors.As(err, &status) {
			return classifyErrorValue(KubernetesBoundary, op, err, kubeResendOperations[:], status.Status())
		}
	}
	return classifyErrorValue(KubernetesBoundary, op, err, kubeOperations[:], err)
}

// KubernetesCode returns the HTTP code of the Kubernetes Status in err's chain, or 0 where err
// holds none, as an answer that never came holds none. Use it for text and records only.
// Decisions read the operation's class.
func KubernetesCode(err error) int32 {
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return status.Status().Code
	}
	return 0
}

func kubernetesOperations() []Operation {
	return append(ruleOperations(KubernetesBoundary, kubeOperations[:]), ruleOperations(KubernetesBoundary, kubeResendOperations[:])...)
}
