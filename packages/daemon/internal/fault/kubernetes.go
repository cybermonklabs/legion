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
	kubeNotFound      = Rule[error]{Input: string(metav1.StatusReasonNotFound), Class: Gone, Matches: apierrors.IsNotFound}
	kubeForbidden     = Rule[error]{Input: string(metav1.StatusReasonForbidden), Class: Permanent, Matches: apierrors.IsForbidden}
	kubeAlreadyExists = Rule[error]{Input: string(metav1.StatusReasonAlreadyExists), Class: Transient, Matches: apierrors.IsAlreadyExists}
	kubeConflict      = Rule[error]{Input: string(metav1.StatusReasonConflict), Class: Transient, Matches: apierrors.IsConflict}
	kubeInvalid       = Rule[error]{Input: string(metav1.StatusReasonInvalid), Class: CallerFault, Matches: apierrors.IsInvalid}
	kubeOrdinary      = []Rule[error]{kubeNotFound, kubeForbidden, kubeInvalid}
	kubeProbeRefusals = []Rule[error]{
		{Input: string(metav1.StatusReasonBadRequest), Class: Permanent, Matches: apierrors.IsBadRequest},
		{Input: string(metav1.StatusReasonUnauthorized), Class: Permanent, Matches: apierrors.IsUnauthorized},
		kubeForbidden,
		{Input: string(metav1.StatusReasonInvalid), Class: Permanent, Matches: apierrors.IsInvalid},
	}
	// A 404 that is not the API server's own answer, as from a proxy, does not say that the pod or the Sandbox is gone.
	kubeOwnNotFound = Rule[error]{Input: string(metav1.StatusReasonNotFound), Class: Gone, Matches: func(err error) bool {
		return apierrors.IsNotFound(err) && !apierrors.IsUnexpectedServerError(err)
	}}
)

var kubeOperations = [...]RuleRow[error]{
	{KubeSandboxCreate, Architect, []Rule[error]{kubeAlreadyExists, kubeForbidden, kubeInvalid}},
	{KubeSandboxGet, Architect, []Rule[error]{kubeOwnNotFound, kubeForbidden, kubeInvalid}},
	{KubeSandboxList, Controller, kubeOrdinary},
	{KubeSandboxUpdate, Architect, []Rule[error]{kubeConflict, kubeNotFound, kubeForbidden, kubeInvalid}},
	{KubeSandboxDelete, Architect, []Rule[error]{kubeNotFound, kubeConflict, kubeForbidden, kubeInvalid}},
	{KubeSandboxPatch, Architect, []Rule[error]{
		{Input: string(metav1.StatusReasonInvalid), Class: Transient, Matches: apierrors.IsInvalid},
		kubeNotFound, kubeForbidden,
	}},
	{KubePodCreate, Architect, kubeOrdinary},
	{KubePodGet, Architect, []Rule[error]{kubeOwnNotFound, kubeForbidden, kubeInvalid}},
	{KubePodList, Controller, kubeOrdinary},
	{KubePodUpdate, Architect, kubeOrdinary},
	{KubePodDelete, Architect, kubeOrdinary},
	{KubeSecretCreate, Architect, []Rule[error]{kubeAlreadyExists, kubeForbidden, kubeInvalid}},
	{KubeSecretGet, Architect, kubeOrdinary},
	{KubeSecretUpdate, Architect, []Rule[error]{kubeConflict, kubeNotFound, kubeForbidden, kubeInvalid}},
	{KubeSecretDelete, Architect, kubeOrdinary},
	{KubeSecretUpsert, Architect, []Rule[error]{kubeAlreadyExists, kubeConflict, kubeForbidden, kubeInvalid}},
	{KubeServiceCreate, Architect, kubeOrdinary},
	{KubeServiceGet, Architect, kubeOrdinary},
	{KubeServiceList, Controller, kubeOrdinary},
	{KubeServiceUpdate, Architect, kubeOrdinary},
	{KubeServiceDelete, Architect, kubeOrdinary},
	{KubePVCCreate, Architect, kubeOrdinary},
	{KubePVCGet, Architect, kubeOrdinary},
	{KubePVCUpdate, Architect, kubeOrdinary},
	{KubePVCDelete, Architect, kubeOrdinary},
	{KubeWatch, Controller, []Rule[error]{
		{Input: string(metav1.StatusReasonExpired), Class: Transient, Matches: apierrors.IsResourceExpired},
		kubeForbidden,
	}},
	{KubeGetCRD, Log, []Rule[error]{kubeNotFound, kubeForbidden}},
	{KubeGetControllerDeployment, Log, []Rule[error]{kubeNotFound, kubeForbidden}},
	{KubeProbeCreate, Log, slices.Concat(kubeProbeRefusals, []Rule[error]{
		{Input: string(metav1.StatusReasonNotFound), Class: Permanent, Matches: apierrors.IsNotFound},
		kubeAlreadyExists,
	})},
	{KubeProbeGet, Log, kubeProbeRefusals},
	{KubeProbeDelete, Log, slices.Concat(kubeProbeRefusals, []Rule[error]{kubeNotFound, kubeConflict})},
	{KubeProbePodLog, Log, kubeProbeRefusals},
}

var kubeResendOperations = [...]RuleRow[metav1.Status]{
	{KubeResend, Architect, []Rule[metav1.Status]{
		{Input: "admission_denied", Class: Permanent, Matches: func(s metav1.Status) bool {
			return strings.Contains(s.Message, "denied the request")
		}},
		{Input: "408, 429 or 500 and above without a reason", Class: Transient, Matches: func(s metav1.Status) bool {
			return s.Reason == metav1.StatusReasonUnknown && httpoutage.Is(int(s.Code))
		}, CodeFrom: func(s metav1.Status) string { return strconv.Itoa(int(s.Code)) }},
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

func kubeResendReason(reason metav1.StatusReason, class Class, fallback int32) Rule[metav1.Status] {
	input := string(reason)
	if fallback != 0 {
		input = strconv.Itoa(int(fallback)) + " " + input
	}
	return Rule[metav1.Status]{
		Input: input, Class: class, Code: string(reason),
		Matches: func(s metav1.Status) bool {
			return s.Reason == reason || (fallback != 0 && s.Reason == metav1.StatusReasonUnknown && s.Code == fallback)
		},
	}
}

func Kubernetes(op Op, err error) Error {
	if op == KubeResend {
		var status apierrors.APIStatus
		if errors.As(err, &status) {
			return classifyErrorValue(KubernetesBoundary, op, err, kubeResendOperations[:], status.Status())
		}
	}
	return classifyErrorValue(KubernetesBoundary, op, err, kubeOperations[:], err)
}

func KubernetesCode(err error) int32 {
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return status.Status().Code
	}
	return 0
}

func kubernetesOperations() []Operation {
	return append(RuleOperations(KubernetesBoundary, kubeOperations[:]), RuleOperations(KubernetesBoundary, kubeResendOperations[:])...)
}
