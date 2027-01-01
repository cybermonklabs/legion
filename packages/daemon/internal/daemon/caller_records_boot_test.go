package daemon

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// recordServer is a Kubernetes API server that holds one deployed caller record. It answers a
// get and an update of that record, refuses all other requests with 404, and keeps each request,
// each update it took and each update body it could not read. It serves TLS, because client-go
// sends a kubeconfig user's credentials only to a server it reaches over TLS. client-go's typed
// ConfigMap client sends its bodies as protobuf, so the server reads a body with client-go's own
// deserializer.
type recordServer struct {
	mu       sync.Mutex
	path     string
	record   corev1.ConfigMap
	requests []string
	bearers  []string
	updates  []corev1.ConfigMap
	unread   []string
}

// newRecordServer starts a recordServer of the record name and returns it with the lines of a
// kubeconfig cluster that reaches it and trusts its certificate.
func newRecordServer(t *testing.T, name string) (*recordServer, string) {
	t.Helper()
	s := &recordServer{
		path: "/api/v1/namespaces/" + callersNamespace + "/configmaps/" + name,
		record: corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: callersNamespace, ResourceVersion: "1"},
			Data:       map[string]string{"callers": "[]"},
		},
	}
	server := httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	authority := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return s, "    server: " + strconv.Quote(server.URL) + "\n" +
		"    certificate-authority-data: " + base64.StdEncoding.EncodeToString(authority) + "\n"
}

func (s *recordServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.Method+" "+r.URL.Path)
	s.bearers = append(s.bearers, r.Header.Get("Authorization"))
	switch {
	case r.URL.Path == s.path && r.Method == http.MethodGet:
	case r.URL.Path == s.path && r.Method == http.MethodPut:
		var cm corev1.ConfigMap
		body, err := io.ReadAll(r.Body)
		if err == nil {
			_, _, err = scheme.Codecs.UniversalDeserializer().Decode(body, nil, &cm)
		}
		if err != nil {
			s.unread = append(s.unread, fmt.Sprintf("PUT %s (%s): %v", r.URL.Path, r.Header.Get("Content-Type"), err))
			kubeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest)
			return
		}
		s.updates = append(s.updates, cm)
		cm.TypeMeta = s.record.TypeMeta
		cm.ResourceVersion = strconv.Itoa(len(s.updates) + 1)
		s.record = cm
	default:
		kubeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.record)
}

func (s *recordServer) seen() (requests, bearers []string, updates []corev1.ConfigMap, unread []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests), slices.Clone(s.bearers), slices.Clone(s.updates), slices.Clone(s.unread)
}

// TestTheBootWritesTheCallerRecordWithTheClientOfTheCallerRecordsKubeconfig boots the daemon with a
// caller_records block whose kubeconfig names the record's own API server and a token user. The boot
// reads that kubeconfig (readBoot), carries its client in the plan (prepare), and builds the keeper
// on that client (run). The runtime's own kubeconfig names an address where no server listens, so
// only a keeper on the client of caller_records.kubeconfig can write the record that the test reads.
// The kubeconfig has two contexts on that server, each with its own token user, and the block's
// context names the one that is not current, so a client of the current context sends the wrong
// bearer.
func TestTheBootWritesTheCallerRecordWithTheClientOfTheCallerRecordsKubeconfig(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	// The record is <project>-callers, named by the project token: the test's project, T and
	// upper-case hex digits, lowercased.
	name := strings.ToLower(cfg.Project) + "-callers"
	records, cluster := newRecordServer(t, name)
	const token, currentToken = "caller-records-test-token", "current-context-test-token"
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	body := "apiVersion: v1\nkind: Config\n" +
		"clusters:\n- name: records\n  cluster:\n" + cluster +
		"users:\n- name: current\n  user:\n    token: " + currentToken + "\n" +
		"- name: caller-records\n  user:\n    token: " + token + "\n" +
		"contexts:\n- name: current\n  context:\n    cluster: records\n    user: current\n" +
		"- name: caller-records\n  context:\n    cluster: records\n    user: caller-records\n" +
		"current-context: current\n"
	if err := os.WriteFile(kubeconfig, []byte(body), 0o600); err != nil {
		t.Fatalf("write the kubeconfig: %v", err)
	}
	cfg.CallerRecords = &config.CallerRecordsConfig{Issuer: callerIssuer, Kubeconfig: kubeconfig, Context: "caller-records"}
	o := fakeRuntime(callerSourceRuntime{fake.NewRuntime()}, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemon(t, cfg, o)

	want := callersJSON(callerEntry{"uid-pod-controller", "high", ""})
	var requests, unread []string
	defer func() {
		if t.Failed() {
			t.Logf("the record's server took these requests: %q; it could not read these update bodies: %q", requests, unread)
		}
	}()
	testwait.Eventually(t, "the booted daemon to write the controller's entry to "+callersNamespace+"/"+name+" on the record's server", func() bool {
		var updates []corev1.ConfigMap
		requests, _, updates, unread = records.seen()
		for _, cm := range updates {
			if cm.Namespace == callersNamespace && cm.Name == name && cm.Data["callers"] == want {
				return true
			}
		}
		return false
	})
	requests, bearers, _, _ := records.seen()
	for i, bearer := range bearers {
		if bearer != "Bearer "+token {
			t.Errorf("the request %s to the record's server carried the Authorization %q, want the bearer of the user of the context that caller_records.context names", requests[i], bearer)
		}
	}
}
