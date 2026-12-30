package censusfixturetest

import (
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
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
)

// Effects counts what the fixture did: the Jobs it created, the IAM tokens it minted, the hold
// reads its route admitted and the Jobs it deleted.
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
	now                                                                                          func() time.Time
	connections                                                                                  json.RawMessage
	log                                                                                          string
	layout                                                                                       map[string]string
	layoutDuringJob                                                                              []map[string]string
	layoutAfter                                                                                  int
	layoutVersion                                                                                int
	jobs                                                                                         map[string]*batchv1.Job
	pods                                                                                         map[string]*censusPod
	uid, generated, replaced                                                                     int
	readStatus                                                                                   map[string]int
	trace                                                                                        []Request
	holdStatus                                                                                   int
	holdEvents                                                                                   []HoldEvent
	holdBody                                                                                     json.RawMessage
	holdMove                                                                                     *holdMove
	jobFailure                                                                                   string
	jobRunning                                                                                   bool
	idTokenSigner, serviceAccountSigner                                                          Signer
	tokens                                                                                       map[string]issuedToken
	minted                                                                                       int
	operator                                                                                     string
	tokenRequests                                                                                []TokenRequest
	issued                                                                                       []string
	controllerLabels                                                                             []string
	cronTTL                                                                                      *int32
}

func New(dir string) (*Fixture, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f := &Fixture{
		ReaderServiceAccount: "census-reader@example.iam.gserviceaccount.com", BrokerAudience: "https://broker.example",
		now: time.Now, connections: json.RawMessage(`[]`), layout: map[string]string{"step": "none"},
		jobs: map[string]*batchv1.Job{}, pods: map[string]*censusPod{}, tokens: map[string]issuedToken{},
	}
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

// SetClock makes every time the fixture stamps come from now: each minted token and its expiry,
// the hold route's database clock, each Job's creation and condition times and the scripted log.
func (f *Fixture) SetClock(now func() time.Time) { f.mu.Lock(); defer f.mu.Unlock(); f.now = now }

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

// SetLog sets the log of each pod the fixture creates for a Job.
func (f *Fixture) SetLog(log string) { f.mu.Lock(); defer f.mu.Unlock(); f.log = log }

// SetLayoutDuringJob writes envoy-layout-step once for each of writes, in order, once the next Job
// is created: each write moves the ConfigMap's resourceVersion, and the ConfigMap keeps the last.
func (f *Fixture) SetLayoutDuringJob(writes ...map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.layoutDuringJob = make([]map[string]string, len(writes))
	for i, data := range writes {
		f.layoutDuringJob[i] = maps.Clone(data)
	}
	f.layoutAfter = f.effects.Jobs + 1
}

func (f *Fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.collect()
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
		code := f.readStatus[resource]
		status(w, code, reasonFor(code), fmt.Sprintf("the fixture answers each %s read with HTTP %d", resource, code))
		return
	}
	jobName, jobPath := strings.CutPrefix(r.URL.Path, jobsPath+"/")
	jobPath = jobPath && !strings.Contains(jobName, "/")
	podName, podPath := strings.CutPrefix(r.URL.Path, podsPath+"/")
	podName, logPath := strings.CutSuffix(podName, "/log")
	namespace, account, tokenPath := serviceAccountToken(r.URL.Path)
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/sts/token":
		if err := r.ParseForm(); err != nil || r.Form.Get("subject_token") != "fixture-workload-subject" {
			http.Error(w, "foreign principal", http.StatusForbidden)
			return
		}
		f.issued = append(f.issued, stsAccessToken)
		answer(w, map[string]any{"access_token": stsAccessToken, "token_type": "Bearer", "expires_in": 3600})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/nats-hold":
		f.readHold(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/hub/configmaps/envoy-layout-step":
		if len(f.layoutDuringJob) > 0 && f.effects.Jobs >= f.layoutAfter {
			f.layout = f.layoutDuringJob[len(f.layoutDuringJob)-1]
			f.layoutVersion += len(f.layoutDuringJob)
			f.layoutDuringJob = nil
		}
		version := fmt.Sprint(f.layoutVersion + 1)
		answer(w, map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]string{"name": "envoy-layout-step", "namespace": "hub", "resourceVersion": version}, "data": f.layout})
	case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/hub/statefulsets/hub":
		answer(w, json.RawMessage(`{"apiVersion":"apps/v1","kind":"StatefulSet","metadata":{"name":"hub","namespace":"hub","uid":"hub-uid"},"spec":{"replicas":1,"ordinals":{"start":2},"selector":{"matchLabels":{"app":"hub"}},"template":{"metadata":{"labels":{"app":"hub"}},"spec":{"containers":[{"name":"nats","image":"fixture-nats"}]}}}}`))
	case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/census/cronjobs/nats-census":
		ttl := ""
		if f.cronTTL != nil {
			ttl = fmt.Sprintf(`"ttlSecondsAfterFinished":%d,`, *f.cronTTL)
		}
		answer(w, json.RawMessage(`{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"nats-census","namespace":"census"},"spec":{"schedule":"*/5 * * * *","jobTemplate":{"spec":{`+ttl+`"template":{"metadata":{"labels":{"preserved":"yes"}},"spec":{"serviceAccountName":"census-reader","restartPolicy":"Never","containers":[{"name":"census","image":"fixture-census","args":["literal-script"]}]}}}}}}`))
	case r.Method == http.MethodPost && tokenPath:
		f.requestToken(w, r, namespace, account)
	case r.Method == http.MethodGet && r.URL.Path == jobsPath:
		f.listJobs(w, r)
	case r.Method == http.MethodPost && r.URL.Path == jobsPath:
		f.createJob(w, r)
	case r.Method == http.MethodGet && jobPath:
		f.readJob(w, jobName)
	case r.Method == http.MethodDelete && jobPath:
		f.deleteJob(w, r, jobName)
	case r.Method == http.MethodGet && r.URL.Path == podsPath:
		f.listPods(w, r)
	case r.Method == http.MethodGet && podPath && !logPath && !strings.Contains(podName, "/"):
		f.readPod(w, podName)
	case r.Method == http.MethodGet && podPath && logPath && !strings.Contains(podName, "/"):
		f.podLog(w, r, podName)
	default:
		status(w, http.StatusNotFound, metav1.StatusReasonNotFound, "the fixture serves no "+r.URL.Path)
	}
}

func answer(w http.ResponseWriter, value any) { reply(w, http.StatusOK, value) }
func reply(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
func raw(w http.ResponseWriter, code int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}
func (f *Fixture) machineLog() string {
	now := f.now().UTC()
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

type responseStatus struct {
	http.ResponseWriter
	status int
}

func (w *responseStatus) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }
