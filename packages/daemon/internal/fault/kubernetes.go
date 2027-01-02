package fault

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/httpoutage"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	netutil "k8s.io/apimachinery/pkg/util/net"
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
	// A 404 that is not the API server's own answer, as from a proxy, does not say that the pod or the Sandbox is gone.
	kubeOwnNotFound = rule[error]{input: string(metav1.StatusReasonNotFound), class: Gone, matches: func(err error) bool {
		return apierrors.IsNotFound(err) && !apierrors.IsUnexpectedServerError(err)
	}}
)

var kubeOperations = [...]ruleRow[error]{
	{KubeSandboxCreate, Architect, []rule[error]{kubeAlreadyExists, kubeForbidden, kubeInvalid}},
	{KubeSandboxGet, Architect, []rule[error]{kubeOwnNotFound, kubeForbidden, kubeInvalid}},
	{KubeSandboxList, Controller, kubeOrdinary},
	{KubeSandboxUpdate, Architect, []rule[error]{kubeConflict, kubeNotFound, kubeForbidden, kubeInvalid}},
	{KubeSandboxDelete, Architect, []rule[error]{kubeNotFound, kubeConflict, kubeForbidden, kubeInvalid}},
	{KubeSandboxPatch, Architect, []rule[error]{
		{input: string(metav1.StatusReasonInvalid), class: Transient, matches: apierrors.IsInvalid},
		kubeNotFound, kubeForbidden,
	}},
	{KubePodCreate, Architect, kubeOrdinary},
	{KubePodGet, Architect, []rule[error]{kubeOwnNotFound, kubeForbidden, kubeInvalid}},
	{KubePodList, Controller, kubeOrdinary},
	{KubePodUpdate, Architect, kubeOrdinary},
	{KubePodDelete, Architect, kubeOrdinary},
	{KubeSecretCreate, Architect, []rule[error]{kubeAlreadyExists, kubeForbidden, kubeInvalid}},
	{KubeSecretGet, Architect, kubeOrdinary},
	{KubeSecretUpdate, Architect, []rule[error]{kubeConflict, kubeNotFound, kubeForbidden, kubeInvalid}},
	{KubeSecretDelete, Architect, kubeOrdinary},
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
	{KubeWatch, Controller, []rule[error]{
		{input: string(metav1.StatusReasonExpired), class: Transient, matches: apierrors.IsResourceExpired},
		kubeForbidden,
	}},
	{KubeGetCRD, Log, []rule[error]{kubeNotFound, kubeForbidden}},
	{KubeGetControllerDeployment, Log, []rule[error]{kubeNotFound, kubeForbidden}},
	{KubeProbeCreate, Log, slices.Concat(kubeProbeRefusals, []rule[error]{
		{input: string(metav1.StatusReasonNotFound), class: Permanent, matches: apierrors.IsNotFound},
		kubeAlreadyExists,
	})},
	{KubeProbeGet, Log, kubeProbeRefusals},
	{KubeProbeDelete, Log, slices.Concat(kubeProbeRefusals, []rule[error]{kubeNotFound, kubeConflict})},
	{KubeProbePodLog, Log, kubeProbeRefusals},
}

var (
	kubeAdmissionDenied = rule[metav1.Status]{input: "admission_denied", class: Permanent, matches: func(s metav1.Status) bool {
		return strings.Contains(s.Message, "denied the request")
	}}
	kubeAPIOutages = []rule[metav1.Status]{
		{input: "408, 429 or 500 and above without a reason", class: Transient, matches: func(s metav1.Status) bool {
			return s.Reason == metav1.StatusReasonUnknown && httpoutage.Is(int(s.Code))
		}, codeFrom: func(s metav1.Status) string { return strconv.Itoa(int(s.Code)) }},
		kubeResendReason(metav1.StatusReasonTooManyRequests, Transient, 0),
		kubeResendReason(metav1.StatusReasonInternalError, Transient, 0),
		kubeResendReason(metav1.StatusReasonServerTimeout, Transient, 0),
		kubeResendReason(metav1.StatusReasonTimeout, Transient, 0),
		kubeResendReason(metav1.StatusReasonServiceUnavailable, Transient, 0),
	}
)

var kubeResendOperations = [...]ruleRow[metav1.Status]{
	{KubeResend, Architect, slices.Concat([]rule[metav1.Status]{kubeAdmissionDenied}, kubeAPIOutages, []rule[metav1.Status]{
		kubeResendReason(metav1.StatusReasonForbidden, Permanent, http.StatusForbidden),
		kubeResendReason(metav1.StatusReasonNotFound, Gone, http.StatusNotFound),
		kubeResendReason(metav1.StatusReasonConflict, Permanent, http.StatusConflict),
		kubeResendReason(metav1.StatusReasonAlreadyExists, Permanent, 0),
		kubeResendReason(metav1.StatusReasonInvalid, CallerFault, http.StatusUnprocessableEntity),
	})},
}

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

func Kubernetes(op Op, err error) Error {
	if op == KubeResend {
		var status apierrors.APIStatus
		if errors.As(err, &status) {
			return classifyErrorValue(KubernetesBoundary, op, err, kubeResendOperations[:], status.Status())
		}
	}
	return classifyErrorValue(KubernetesBoundary, op, err, kubeOperations[:], err)
}

// KubernetesLaunchError classifies a Kubernetes request that prevented a worker launch.
// The request's operation, API response, or transport failure determines whether it can be retried.
// An unrecognized reply or local request error is a permanent infrastructure failure.
func KubernetesLaunchError(op Op, err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	var known *Error
	if errors.As(err, &known) {
		return err
	}
	return kubernetesLaunchFailure(op, err)
}

func kubernetesLaunchFailure(op Op, err error) *Error {
	result := Kubernetes(op, err)
	if status, ok := kubernetesStatus(err); ok {
		if kubeAdmissionDenied.matches(status) {
			result = classifyRuleValue(KubernetesBoundary, op, err, &kubeAdmissionDenied, status)
		} else if result.Code == UnknownCode {
			for _, outage := range kubeAPIOutages {
				if outage.matches(status) {
					result = classifyRuleValue(KubernetesBoundary, op, err, &outage, status)
					break
				}
			}
			if result.Code == UnknownCode {
				if httpoutage.Is(int(status.Code)) {
					result.Class, result.Code = Transient, strconv.Itoa(int(status.Code))
					return &result
				}
				if status.Reason != metav1.StatusReasonUnknown {
					result.Code = string(status.Reason)
				} else if status.Code != 0 {
					result.Code = strconv.Itoa(int(status.Code))
				}
				result.Class = Permanent
			}
		}
	} else if code := kubernetesLaunchTransportCode(err); code != "" {
		result.Class, result.Code = Transient, code
	}
	if !result.RecognizedTransient() {
		result.Class = Permanent
	}
	return &result
}

func kubernetesLaunchTransportCode(err error) string {
	detail := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "DeadlineExceeded"
	case netutil.IsConnectionRefused(err), detail == "connection refused", strings.HasSuffix(detail, ": connection refused"):
		return "ConnectionRefused"
	case netutil.IsConnectionReset(err), detail == "connection reset by peer", strings.HasSuffix(detail, ": connection reset by peer"):
		return "ConnectionReset"
	case errors.Is(err, io.EOF):
		return "EOF"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "UnexpectedEOF"
	case strings.HasSuffix(detail, "net/http: TLS handshake timeout"):
		return "TLSHandshakeTimeout"
	case strings.Contains(detail, "http2: server sent GOAWAY and closed the connection"):
		return "HTTP2GoAway"
	case netutil.IsHTTP2ConnectionLost(err):
		return "HTTP2ConnectionLost"
	case netutil.IsTimeout(err), detail == "i/o timeout", strings.HasSuffix(detail, ": i/o timeout"):
		return "TransportTimeout"
	case netutil.IsProbableEOF(err):
		return "ConnectionClosed"
	default:
		return ""
	}
}

func kubernetesStatus(err error) (metav1.Status, bool) {
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return status.Status(), true
	}
	return metav1.Status{}, false
}

func KubernetesCode(err error) int32 {
	status, _ := kubernetesStatus(err)
	return status.Code
}

func kubernetesOperations() []Operation {
	return append(ruleOperations(KubernetesBoundary, kubeOperations[:]), ruleOperations(KubernetesBoundary, kubeResendOperations[:])...)
}
