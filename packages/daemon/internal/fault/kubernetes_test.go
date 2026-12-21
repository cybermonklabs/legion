package fault_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fault"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestTheKubernetesPolicySortsEachStatusItsFixturesHold(t *testing.T) {
	t.Parallel()
	type result struct {
		op    fault.Op
		class fault.Class
		code  string
	}
	want := map[string][]result{
		"forbidden":           {{fault.KubeGetCRD, fault.Permanent, "Forbidden"}, {fault.KubeGetControllerDeployment, fault.Permanent, "Forbidden"}, {fault.KubeProbeCreate, fault.Permanent, "Forbidden"}, {fault.KubeResend, fault.Permanent, "Forbidden"}},
		"not-found":           {{fault.KubeSandboxGet, fault.Gone, "NotFound"}, {fault.KubeSandboxDelete, fault.Gone, "NotFound"}, {fault.KubePodGet, fault.Gone, "NotFound"}, {fault.KubeSecretGet, fault.Gone, "NotFound"}, {fault.KubeSecretDelete, fault.Gone, "NotFound"}, {fault.KubeProbeCreate, fault.Permanent, "NotFound"}, {fault.KubeProbeGet, fault.Transient, "unknown"}, {fault.KubeProbeDelete, fault.Gone, "NotFound"}, {fault.KubeProbePodLog, fault.Transient, "unknown"}, {fault.KubeResend, fault.Gone, "NotFound"}},
		"expired":             {{fault.KubeWatch, fault.Transient, "Expired"}, {fault.KubeResend, fault.Transient, "unknown"}},
		"already-exists":      {{fault.KubeSandboxCreate, fault.Transient, "AlreadyExists"}, {fault.KubeSecretCreate, fault.Transient, "AlreadyExists"}, {fault.KubeSecretUpsert, fault.Transient, "AlreadyExists"}, {fault.KubeProbeCreate, fault.Transient, "AlreadyExists"}, {fault.KubeResend, fault.Permanent, "AlreadyExists"}},
		"invalid":             {{fault.KubeSandboxCreate, fault.CallerFault, "Invalid"}, {fault.KubeSandboxPatch, fault.Transient, "Invalid"}, {fault.KubeProbeCreate, fault.Permanent, "Invalid"}, {fault.KubeResend, fault.CallerFault, "Invalid"}},
		"too-many-requests":   {{fault.KubeResend, fault.Transient, "TooManyRequests"}},
		"internal-error":      {{fault.KubeResend, fault.Transient, "InternalError"}},
		"service-unavailable": {{fault.KubeResend, fault.Transient, "ServiceUnavailable"}},
		"timeout":             {{fault.KubeResend, fault.Transient, "Timeout"}},
	}
	paths, err := filepath.Glob("testdata/kubernetes/*.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		cases, ok := want[name]
		if !ok {
			t.Errorf("no expectation for %s", path)
			continue
		}
		delete(want, name)
		t.Run(name, func(t *testing.T) {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var status metav1.Status
			if err = json.Unmarshal(body, &status); err != nil {
				t.Fatal(err)
			}
			if status.Kind != "Status" || status.APIVersion != "v1" || status.Status != metav1.StatusFailure {
				t.Fatalf("not a failure Status: %+v", status)
			}
			cause := &apierrors.StatusError{ErrStatus: status}
			for _, row := range cases {
				got := fault.Kubernetes(row.op, cause)
				checkFault(t, &got, fault.KubernetesBoundary, row.op, row.class, row.code, cause)
			}
		})
	}
	for name := range want {
		t.Errorf("missing fixture %s", name)
	}

	resource := schema.GroupResource{Group: "agents.x-k8s.io", Resource: "sandboxes"}
	const etcdThrottle = "rpc error: code = ResourceExhausted desc = etcdserver: throttle: too many requests"
	const denial = `admission webhook "policy.example" denied the request: not allowed`
	status := func(code int, reason metav1.StatusReason, message string) error {
		return &apierrors.StatusError{ErrStatus: metav1.Status{Code: int32(code), Reason: reason, Message: message}}
	}
	for _, row := range []struct {
		name  string
		err   error
		class fault.Class
		code  string
	}{
		{"etcd throttle", status(500, "", etcdThrottle), fault.Transient, "500"},
		{"server timeout", apierrors.NewServerTimeout(resource, "patch", 1), fault.Transient, "ServerTimeout"},
		{"502 without reason", status(502, "", ""), fault.Transient, "502"},
		{"wrapped 500", fmt.Errorf("outside: %w", apierrors.NewInternalError(errors.New("etcd leader changed"))), fault.Transient, "InternalError"},
		{"409 conflict", apierrors.NewConflict(resource, "s", errors.New("modified")), fault.Permanent, "Conflict"},
		{"client timeout", fmt.Errorf("client stopped: %w", context.DeadlineExceeded), fault.Transient, "unknown"},
		{"connection refused", errors.New("dial tcp 192.0.2.1:443: connect: connection refused"), fault.Transient, "unknown"},
		{"no error", nil, 0, ""},
		{"500 without reason", status(500, "", ""), fault.Transient, "500"},
		{"408 without reason", status(408, "", ""), fault.Transient, "408"},
		{"400 without reason", status(400, "", ""), fault.Transient, "unknown"},
		{"403 without reason", status(403, "", ""), fault.Permanent, "Forbidden"},
		{"404 without reason", status(404, "", ""), fault.Gone, "NotFound"},
		{"409 without reason", status(409, "", ""), fault.Permanent, "Conflict"},
		{"422 without reason", status(422, "", ""), fault.CallerFault, "Invalid"},
		{"webhook forbidden with 500", status(500, metav1.StatusReasonForbidden, denial), fault.Permanent, "admission_denied"},
		{"webhook denial without reason", status(500, "", denial), fault.Permanent, "admission_denied"},
		{"webhook denial with busy reason", status(429, metav1.StatusReasonTooManyRequests, denial), fault.Permanent, "admission_denied"},
		{"409 with throttle text", apierrors.NewConflict(resource, "s", errors.New(etcdThrottle)), fault.Permanent, "Conflict"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := fault.Kubernetes(fault.KubeResend, row.err)
			checkFault(t, &got, fault.KubernetesBoundary, fault.KubeResend, row.class, row.code, row.err)
			if got.RecognizedTransient() != (row.class == fault.Transient && row.code != "unknown") {
				t.Errorf("wrong resend decision: %+v", got)
			}
		})
	}
	for _, row := range []struct {
		status int
		code   string
	}{
		{http.StatusRequestTimeout, strconv.Itoa(http.StatusRequestTimeout)},
		// Client-go assigns InternalError to a generic proxy reply of 500 or above.
		{http.StatusHTTPVersionNotSupported, "InternalError"},
	} {
		cause := apierrors.NewGenericServerResponse(row.status, http.MethodPatch, resource, "s", "<html>proxy error</html>", 0, true)
		got := fault.Kubernetes(fault.KubeResend, cause)
		checkFault(t, &got, fault.KubernetesBoundary, fault.KubeResend, fault.Transient, row.code, cause)
	}
	conflict := apierrors.NewConflict(resource, "s", errors.New("modified"))
	for _, op := range []fault.Op{fault.KubeSandboxUpdate, fault.KubeSandboxDelete, fault.KubeSecretUpdate, fault.KubeSecretUpsert, fault.KubeProbeDelete} {
		got := fault.Kubernetes(op, conflict)
		checkFault(t, &got, fault.KubernetesBoundary, op, fault.Transient, "Conflict", conflict)
	}
	for _, op := range []fault.Op{fault.KubeProbeCreate, fault.KubeProbeGet, fault.KubeProbeDelete, fault.KubeProbePodLog} {
		for _, row := range []struct {
			err  error
			code string
		}{
			{apierrors.NewBadRequest("bad manifest"), "BadRequest"},
			{apierrors.NewUnauthorized("bad credentials"), "Unauthorized"},
			{apierrors.NewForbidden(resource, "s", errors.New("no RBAC")), "Forbidden"},
			{apierrors.NewInvalid(schema.GroupKind{Group: resource.Group, Kind: "Sandbox"}, "s", nil), "Invalid"},
		} {
			got := fault.Kubernetes(op, row.err)
			checkFault(t, &got, fault.KubernetesBoundary, op, fault.Permanent, row.code, row.err)
		}
	}
	// Keep apierrors' HTTP-code fallback, but never override a recognized reason.
	for _, row := range []struct {
		reason metav1.StatusReason
		class  fault.Class
		code   string
	}{
		{"", fault.Gone, "NotFound"}, {metav1.StatusReasonForbidden, fault.Permanent, "Forbidden"},
	} {
		cause := status(404, row.reason, "")
		got := fault.Kubernetes(fault.KubeSandboxGet, cause)
		checkFault(t, &got, fault.KubernetesBoundary, fault.KubeSandboxGet, row.class, row.code, cause)
	}
}

// KubernetesCode reads the HTTP code of a Status in the chain, for text alone, and 0 where the
// chain holds none: an answer that never came, or no error.
func TestKubernetesCodeIsTheStatusCodeInTheChainOrZero(t *testing.T) {
	t.Parallel()
	resource := schema.GroupResource{Group: "agents.x-k8s.io", Resource: "sandboxes"}
	for _, row := range []struct {
		name string
		err  error
		want int32
	}{
		{"a 422 wrapped", fmt.Errorf("patch: %w", apierrors.NewInvalid(schema.GroupKind{Group: resource.Group, Kind: "Sandbox"}, "s", nil)), http.StatusUnprocessableEntity},
		{"a 429", apierrors.NewTooManyRequests("slow down", 1), http.StatusTooManyRequests},
		{"a 404", apierrors.NewNotFound(resource, "s"), http.StatusNotFound},
		{"a lost answer", errors.New("read tcp 192.0.2.1:443: connection reset by peer"), 0},
		{"no error", nil, 0},
	} {
		if got := fault.KubernetesCode(row.err); got != row.want {
			t.Errorf("KubernetesCode(%s) = %d, want %d", row.name, got, row.want)
		}
	}
}
