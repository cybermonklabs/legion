package censusfixture

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
)

// DecodeObject reads a request body as an API server does: client-go sends built-in types as
// protobuf unless its configuration names JSON.
func DecodeObject(r *http.Request, into runtime.Object) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	_, _, err = scheme.Codecs.UniversalDeserializer().Decode(raw, nil, into)
	return err
}

type Effects struct{ Jobs, Mints, HoldReads, Deletes int }
type Request struct {
	Method, Path string
	Status       int
}

type Fixture struct {
	Kubeconfig, KubeconfigFile, CredentialsFile, BrokerURL, ReaderServiceAccount, BrokerAudience string
	mu                                                                                           sync.Mutex
	effects                                                                                      Effects
	server, iam, proxy                                                                           *httptest.Server
	client                                                                                       *http.Client
	caFile                                                                                       string
	connections                                                                                  json.RawMessage
	log                                                                                          string
	layout                                                                                       map[string]string
	layoutDuringJob                                                                              map[string]string
	job                                                                                          json.RawMessage
	uid                                                                                          int
	readStatus                                                                                   map[string]int
	trace                                                                                        []Request
	holdStatus                                                                                   int
	holdBody                                                                                     json.RawMessage
	jobFailure                                                                                   string
	idToken                                                                                      string
	layoutVersion                                                                                int
	mutateAfter                                                                                  int
}

func New(dir string) (*Fixture, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f := &Fixture{ReaderServiceAccount: "census-reader@example.iam.gserviceaccount.com", BrokerAudience: "https://broker.example", connections: json.RawMessage(`[]`), layout: map[string]string{"step": "none"}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	f.BrokerURL = f.server.URL
	fail := func(err error) (*Fixture, error) { f.Close(); return nil, err }
	certificate, certPEM, err := testCertificate()
	if err != nil {
		return fail(err)
	}
	f.caFile = filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(f.caFile, certPEM, 0600); err != nil {
		return fail(err)
	}
	f.iam = httptest.NewUnstartedServer(http.HandlerFunc(f.serveIAM))
	f.iam.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	f.iam.StartTLS()
	f.proxy = httptest.NewServer(http.HandlerFunc(f.connect))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(certPEM)
	proxyURL, err := http.NewRequest(http.MethodGet, f.proxy.URL, nil)
	if err != nil {
		return fail(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		if req.URL.Scheme == "https" && req.URL.Host == "iamcredentials.googleapis.com" {
			return proxyURL.URL, nil
		}
		return nil, nil
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	f.client = &http.Client{Transport: transport}
	f.Kubeconfig = fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: fixture\n  cluster:\n    server: %s\ncontexts:\n- name: fixture\n  context:\n    cluster: fixture\n    user: fixture\ncurrent-context: fixture\nusers:\n- name: fixture\n  user:\n    token: explicit-kube-token\n", f.server.URL)
	f.KubeconfigFile = filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(f.KubeconfigFile, []byte(f.Kubeconfig), 0600); err != nil {
		return fail(err)
	}
	subjectFile := filepath.Join(dir, "subject-token")
	if err := os.WriteFile(subjectFile, []byte("fixture-workload-subject"), 0600); err != nil {
		return fail(err)
	}
	f.CredentialsFile = filepath.Join(dir, "credentials.json")
	credentials, err := json.Marshal(map[string]any{"type": "external_account", "audience": "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/example/providers/example", "subject_token_type": "urn:ietf:params:oauth:token-type:jwt", "token_url": f.server.URL + "/sts/token", "credential_source": map[string]string{"file": subjectFile}})
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(f.CredentialsFile, credentials, 0600); err != nil {
		return fail(err)
	}
	return f, nil
}

func (f *Fixture) Close() {
	if f.client != nil {
		f.client.CloseIdleConnections()
	}
	if f.proxy != nil {
		f.proxy.Close()
	}
	if f.iam != nil {
		f.iam.Close()
	}
	if f.server != nil {
		f.server.Close()
	}
}
func (f *Fixture) Client() *http.Client { return f.client }
func (f *Fixture) Effects() Effects     { f.mu.Lock(); defer f.mu.Unlock(); return f.effects }
func (f *Fixture) Trace() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.trace...)
}
func (f *Fixture) SetKubernetesReadStatus(resource string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readStatus == nil {
		f.readStatus = map[string]int{}
	}
	f.readStatus[resource] = code
}
func (f *Fixture) SetHoldResponse(code int, body json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdStatus = code
	f.holdBody = bytes.Clone(body)
}
func (f *Fixture) SetJobFailure(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobFailure = reason
}
func (f *Fixture) SetIDToken(token string)                          { f.mu.Lock(); defer f.mu.Unlock(); f.idToken = token }
func (f *Fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) { f.serve(w, r) }

// Env routes a child process's Google calls through the fixture. It clears NO_PROXY, which a host
// may set to "*", since that would send the IAM call to the real service.
func (f *Fixture) Env() []string {
	return []string{"HTTPS_PROXY=" + f.proxy.URL, "NO_PROXY=", "no_proxy=", "SSL_CERT_FILE=" + f.caFile, `ENVOY_TEST_HUB_RULE={"Patched":[{"Version":"2.15.4","GitCommit":"abc1234"}],"Marks":[{"Build":{"Version":"2.15.4","GitCommit":"abc1234"},"Members":["fix-closed-client-teardown"]}]}`}
}
func (f *Fixture) SetConnectionsJSON(rows json.RawMessage) error {
	var values []map[string]json.RawMessage
	if err := json.Unmarshal(rows, &values); err != nil {
		return err
	}
	if values == nil {
		return fmt.Errorf("connections must be an array")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connections = bytes.Clone(rows)
	return nil
}
func (f *Fixture) SetLog(log string) { f.mu.Lock(); defer f.mu.Unlock(); f.log = log }
func (f *Fixture) SetLayoutDuringJob(data map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.layoutDuringJob = clone(data)
	f.mutateAfter = f.effects.Jobs + 1
}
func clone(data map[string]string) map[string]string {
	copy := make(map[string]string, len(data))
	for key, value := range data {
		copy[key] = value
	}
	return copy
}

func (f *Fixture) connect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || r.Host != "iamcredentials.googleapis.com:443" {
		http.Error(w, "fixture proxy refuses target", http.StatusForbidden)
		return
	}
	upstream, err := net.Dial("tcp", f.iam.Listener.Addr().String())
	if err != nil {
		http.Error(w, "fixture TLS service unavailable", http.StatusBadGateway)
		return
	}
	client, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	_, err = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
	if err != nil {
		upstream.Close()
		client.Close()
		return
	}
	go func() { defer upstream.Close(); defer client.Close(); _, _ = io.Copy(upstream, client) }()
	_, _ = io.Copy(client, upstream)
}

func (f *Fixture) serveIAM(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer not-a-secret-sts" {
		http.Error(w, "fixture IAM refuses caller", http.StatusForbidden)
		return
	}
	path := "/v1/projects/-/serviceAccounts/" + f.ReaderServiceAccount
	var input struct {
		Audience     string   `json:"audience"`
		IncludeEmail bool     `json:"includeEmail"`
		Scope        []string `json:"scope"`
		Lifetime     string   `json:"lifetime"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "bad IAM body", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case path + ":generateIdToken":
		if input.Audience != f.BrokerAudience || !input.IncludeEmail {
			http.Error(w, "wrong ID token request", http.StatusBadRequest)
			return
		}
		f.effects.Mints++
		token := f.idToken
		if token == "" {
			token = jwt(time.Now().Add(time.Hour))
		}
		answer(w, map[string]string{"token": token})
	case path + ":generateAccessToken":
		if len(input.Scope) != 1 || input.Scope[0] != "https://www.googleapis.com/auth/cloud-platform" || input.Lifetime != "3600s" {
			http.Error(w, "wrong access token request", http.StatusBadRequest)
			return
		}
		f.effects.Mints++
		answer(w, map[string]string{"accessToken": "not-a-secret-operator", "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)})
	default:
		http.Error(w, "fixture IAM refuses path", http.StatusForbidden)
	}
}
func jwt(exp time.Time) string {
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix()))) + ".fixture"
}

func (f *Fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resource := ""
	switch r.URL.Path {
	case "/api/v1/namespaces/hub/configmaps/envoy-layout-step":
		resource = "configmap"
	case "/apis/apps/v1/namespaces/hub/statefulsets/hub":
		resource = "statefulset"
	case "/apis/batch/v1/namespaces/census/cronjobs/nats-census":
		resource = "cronjob"
	}
	tracked := &responseStatus{ResponseWriter: w, status: 200}
	w = tracked
	defer func() { f.trace = append(f.trace, Request{Method: r.Method, Path: r.URL.Path, Status: tracked.status}) }()
	if r.Method == http.MethodGet && resource != "" && f.readStatus[resource] != 0 {
		status(w, f.readStatus[resource], "FixtureReadRefusal")
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/sts/token":
		if err := r.ParseForm(); err != nil || r.Form.Get("subject_token") != "fixture-workload-subject" {
			http.Error(w, "foreign principal", http.StatusForbidden)
			return
		}
		answer(w, map[string]any{"access_token": "not-a-secret-sts", "token_type": "Bearer", "expires_in": 3600})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/nats-hold":
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer eyJ") {
			http.Error(w, "missing minted identity", http.StatusUnauthorized)
			return
		}
		f.effects.HoldReads++
		if f.holdStatus != 0 {
			w.WriteHeader(f.holdStatus)
			answer(w, f.holdBody)
			return
		}
		now := time.Now().UTC()
		old := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
		answer(w, map[string]any{"gen": 1, "phase": "released", "hold_id": "", "reason": "fixture", "updated_at": old, "updated_by": "fixture", "signed_at": old, "sig": "fixture-verified-by-route", "now": now.Format(time.RFC3339Nano), "effective_phase": "released", "effective_reason": "", "effective_at": old})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/hub/configmaps/envoy-layout-step":
		if f.effects.Jobs >= f.mutateAfter && f.layoutDuringJob != nil {
			f.layout = f.layoutDuringJob
			f.layoutDuringJob = nil
			f.layoutVersion++
		}
		version := fmt.Sprint(f.layoutVersion + 1)
		answer(w, map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]string{"name": "envoy-layout-step", "namespace": "hub", "resourceVersion": version}, "data": f.layout})
	case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/hub/statefulsets/hub":
		answer(w, json.RawMessage(`{"apiVersion":"apps/v1","kind":"StatefulSet","metadata":{"name":"hub","namespace":"hub","uid":"hub-uid"},"spec":{"replicas":1,"ordinals":{"start":2},"selector":{"matchLabels":{"app":"hub"}},"template":{"metadata":{"labels":{"app":"hub"}},"spec":{"containers":[{"name":"nats","image":"fixture-nats"}]}}}}`))
	case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/census/cronjobs/nats-census":
		answer(w, json.RawMessage(`{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"nats-census","namespace":"census"},"spec":{"schedule":"*/5 * * * *","jobTemplate":{"spec":{"template":{"metadata":{"labels":{"preserved":"yes"}},"spec":{"serviceAccountName":"census-reader","restartPolicy":"Never","containers":[{"name":"census","image":"fixture-census","args":["literal-script"]}]}}}}}}`))
	case r.URL.Path == "/apis/batch/v1/namespaces/census/jobs" && r.Method == http.MethodGet:
		items := []json.RawMessage{}
		if f.job != nil {
			items = append(items, f.job)
		}
		answer(w, map[string]any{"apiVersion": "batch/v1", "kind": "JobList", "items": items})
	case r.URL.Path == "/apis/batch/v1/namespaces/census/jobs" && r.Method == http.MethodPost:
		if f.job != nil {
			status(w, http.StatusConflict, "AlreadyExists")
			return
		}
		var job batchv1.Job
		if DecodeObject(r, &job) != nil || job.Name != "nats-census-read" {
			status(w, 400, "BadRequest")
			return
		}
		f.uid++
		job.UID = types.UID(fmt.Sprintf("job-%d", f.uid))
		job.APIVersion, job.Kind = "batch/v1", "Job"
		f.job, _ = json.Marshal(job)
		f.effects.Jobs++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(f.job)
	case r.URL.Path == "/apis/batch/v1/namespaces/census/jobs/nats-census-read" && r.Method == http.MethodGet:
		if f.job == nil {
			status(w, 404, "NotFound")
			return
		}
		var job map[string]any
		_ = json.Unmarshal(f.job, &job)
		if f.jobFailure != "" {
			job["status"] = map[string]any{"conditions": []map[string]string{{"type": "Failed", "status": "True", "reason": f.jobFailure, "lastTransitionTime": time.Now().UTC().Format(time.RFC3339Nano)}}}
			f.job, _ = json.Marshal(job)
			answer(w, f.job)
			return
		}
		job["status"] = map[string]any{"conditions": []map[string]string{{"type": "Complete", "status": "True", "lastTransitionTime": time.Now().UTC().Format(time.RFC3339Nano)}}}
		f.job, _ = json.Marshal(job)
		answer(w, f.job)
	case r.URL.Path == "/apis/batch/v1/namespaces/census/jobs/nats-census-read" && r.Method == http.MethodDelete:
		if f.job == nil {
			status(w, 404, "NotFound")
			return
		}
		var options metav1.DeleteOptions
		var job batchv1.Job
		_ = json.Unmarshal(f.job, &job)
		if DecodeObject(r, &options) != nil || options.Preconditions == nil || options.Preconditions.UID == nil ||
			*options.Preconditions.UID != job.UID || options.PropagationPolicy == nil || *options.PropagationPolicy != metav1.DeletePropagationForeground {
			status(w, 409, "Conflict")
			return
		}
		f.job = nil
		f.effects.Deletes++
		answer(w, map[string]string{"kind": "Status", "status": "Success"})
	case r.URL.Path == "/api/v1/namespaces/census/pods" && r.Method == http.MethodGet:
		uid := fmt.Sprintf("job-%d", f.uid)
		answer(w, map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{map[string]any{"metadata": map[string]any{"name": "census-pod", "namespace": "census", "uid": "pod-" + uid, "labels": map[string]string{"controller-uid": uid, "batch.kubernetes.io/controller-uid": uid}, "ownerReferences": []any{map[string]any{"apiVersion": "batch/v1", "kind": "Job", "name": "nats-census-read", "uid": uid, "controller": true}}}, "spec": map[string]any{"containers": []any{map[string]string{"name": "census", "image": "fixture-census"}}}, "status": map[string]string{"phase": "Succeeded"}}}})
	case r.URL.Path == "/api/v1/namespaces/census/pods/census-pod/log" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "text/plain")
		if f.log != "" {
			_, _ = io.WriteString(w, f.log)
		} else {
			_, _ = io.WriteString(w, f.machineLog())
		}
	default:
		status(w, http.StatusNotFound, "NotFound")
	}
}
func answer(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
func status(w http.ResponseWriter, code int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Status", "status": "Failure", "reason": reason, "code": code})
}
func (f *Fixture) machineLog() string {
	now := time.Now().UTC()
	end := now.Format(time.RFC3339Nano)
	start := now.Add(-2 * time.Second).Format(time.RFC3339Nano)
	old := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	varz := fmt.Sprintf(`{"version":"2.15.4","gitCommit":"abc1234","now":%q,"start":%q,"configLoadTime":%q,"configDigest":"sha256:fixture"}`, end, old, old)
	machine := fmt.Sprintf(`{"schemaVersion":1,"startedAt":%q,"finishedAt":%q,"servers":[{"name":"hub-2","id":"SERVER2","varzBefore":%s,"varzAfter":%s,"healthz":{"ok":true,"message":"ok"},"closedWindow":{"complete":true,"since":%q},"connections":%s}],"unknown":[]}`, start, end, varz, varz, old, f.connections)
	var rows []struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(f.connections, &rows)
	open, closed := 0, 0
	for _, row := range rows {
		if row.State == "open" {
			open++
		} else {
			closed++
		}
	}
	body := "reading start=" + start + " hub=hub/hub\ncensus-json-v1 " + machine + "\nreading end=" + end + fmt.Sprintf(" servers=1 unknown=0 open=%d closed=%d\n", open, closed) + "verdict session-user PASS\nverdict static-users PASS\n"
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, _ = io.WriteString(writer, body)
	_ = writer.Close()
	return "census-gzip-base64 begin\n" + base64.StdEncoding.EncodeToString(compressed.Bytes()) + "\ncensus-gzip-base64 end lines=1\nverdict session-user PASS\nverdict static-users PASS\n"
}
func testCertificate() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "census HTTP fixture"}, DNSNames: []string{"iamcredentials.googleapis.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	cert, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}))
	return cert, certPEM, err
}

type responseStatus struct {
	http.ResponseWriter
	status int
}

func (w *responseStatus) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }
