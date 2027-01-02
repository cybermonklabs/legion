package fault_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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

func TestKubernetesLaunchTransportFailures(t *testing.T) {
	t.Parallel()
	status := func(code int, reason metav1.StatusReason, message string) error {
		return &apierrors.StatusError{ErrStatus: metav1.Status{Code: int32(code), Reason: reason, Message: message}}
	}
	for _, tc := range []struct {
		name  string
		err   error
		class fault.Class
		code  string
	}{
		{"connection refused", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, fault.Transient, "ConnectionRefused"},
		{"connection reset", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, fault.Transient, "ConnectionReset"},
		{"EOF", io.EOF, fault.Transient, "EOF"},
		{"unexpected EOF", io.ErrUnexpectedEOF, fault.Transient, "UnexpectedEOF"},
		{"i/o timeout", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ETIMEDOUT}, fault.Transient, "TransportTimeout"},
		{"net.Error timeout", launchNetTimeout("client timed out awaiting headers"), fault.Transient, "TransportTimeout"},
		{"TLS handshake timeout", launchNetTimeout("net/http: TLS handshake timeout"), fault.Transient, "TLSHandshakeTimeout"},
		{"HTTP/2 GOAWAY", errors.New("http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug=\"\""), fault.Transient, "HTTP2GoAway"},
		{"HTTP/2 lost connection", errors.New("http2: client connection lost"), fault.Transient, "HTTP2ConnectionLost"},
		{"context deadline", context.DeadlineExceeded, fault.Transient, "DeadlineExceeded"},
		{"HTTP 500 with no reason", status(500, "", "internal server error"), fault.Transient, "500"},
		{"HTTP 502 with no reason", status(502, "", "bad gateway"), fault.Transient, "502"},
		{"HTTP 503", apierrors.NewServiceUnavailable("server unavailable"), fault.Transient, "ServiceUnavailable"},
		{"HTTP 504 with an unfamiliar reason", status(504, "GatewayTimeout", "upstream timed out"), fault.Transient, "504"},
		{"HTTP 429", apierrors.NewTooManyRequests("retry later", 1), fault.Transient, "TooManyRequests"},
		{"unauthorized", apierrors.NewUnauthorized("credentials refused"), fault.Permanent, "Unauthorized"},
		{"forbidden", status(403, metav1.StatusReasonForbidden, "RBAC refused the request"), fault.Permanent, "Forbidden"},
		{"invalid", status(422, metav1.StatusReasonInvalid, "the manifest is invalid"), fault.Permanent, "Invalid"},
		{"webhook denied with HTTP 500", status(500, metav1.StatusReasonForbidden, "admission webhook denied the request"), fault.Permanent, "admission_denied"},
		{"unknown response", status(418, "", "unexpected response"), fault.Permanent, "418"},
		{"unknown local error", errors.New("the request could not be encoded"), fault.Permanent, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := fmt.Errorf("update the boot Secret: %w", &url.Error{Op: "Put", URL: "https://192.0.2.1", Err: tc.err})
			err := fault.KubernetesLaunchError(fault.KubeSecretUpdate, cause)
			var got *fault.Error
			if !errors.As(err, &got) {
				t.Fatalf("launch error = %v, want a Kubernetes infrastructure fault", err)
			}
			checkFault(t, got, fault.KubernetesBoundary, fault.KubeSecretUpdate, tc.class, tc.code, cause)
		})
	}
}

type launchNetTimeout string

func (e launchNetTimeout) Error() string   { return string(e) }
func (e launchNetTimeout) Timeout() bool   { return true }
func (e launchNetTimeout) Temporary() bool { return true }
