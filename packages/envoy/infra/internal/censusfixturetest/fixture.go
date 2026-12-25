// Package censusfixturetest serves the census starter's counterparts in one process: the
// Kubernetes API the starter reads and writes, the STS and IAM Credentials endpoints its
// credentials mint through, and the broker's hold route.
//
// The fixture runs no kube-apiserver. Each Kubernetes rule a census test's verdict rests on
// follows the upstream code named here, read at Kubernetes v1.37.0, the release of the module's
// k8s.io/api v0.37.0:
//
//   - A created Job's pod template, and so each of its pods, carries the Job's UID under
//     batch.kubernetes.io/controller-uid and controller-uid and its name under
//     batch.kubernetes.io/job-name and job-name, and the Job selects on
//     batch.kubernetes.io/controller-uid: k8s.io/kubernetes pkg/registry/batch/job/strategy.go,
//     generateSelector, with the keys of k8s.io/api batch/v1 ControllerUidLabel and JobNameLabel
//     and k8s.io/kubernetes pkg/apis/batch/types.go LegacyControllerUidLabel and
//     LegacyJobNameLabel. Before Kubernetes 1.27 generateSelector set and selected on
//     controller-uid alone (v1.26.0, the same file), as SetControllerUIDLabels("controller-uid")
//     makes the fixture do.
//   - The Job controller makes each pod from that template with a controller owner reference that
//     blocks its owner's deletion: k8s.io/kubernetes pkg/controller/job/job_controller.go, which
//     calls CreatePodsWithGenerateName with metav1.NewControllerRef, and
//     pkg/controller/controller_utils.go, GetPodFromTemplate.
//   - A Complete Job carries completionTime, the lastTransitionTime of its Complete condition; a
//     Failed Job carries none: job_controller.go, enactJobFinished; k8s.io/api batch/v1
//     JobStatus.CompletionTime.
//   - A delete whose UID precondition names another UID is refused with 409 Conflict:
//     k8s.io/apiserver pkg/registry/rest/delete.go, BeforeDelete. A batch/v1 delete that names no
//     propagation policy orphans the Job's pods: strategy.go, DefaultGarbageCollectionPolicy.
//   - A foreground delete keeps the Job, with a deletionTimestamp and the foregroundDeletion
//     finalizer, and a later delete of it succeeds and leaves it so: k8s.io/apiserver
//     pkg/registry/generic/registry/store.go, updateForGracefulDeletionAndFinalizers,
//     deletionFinalizersForGarbageCollection and markAsDeleting; k8s.io/apimachinery
//     metav1.DeletePropagationForeground and metav1.FinalizerDeleteDependents. The garbage
//     collector deletes the Job's pods, and removes the finalizer, and so the Job, only once no
//     pod is left: k8s.io/kubernetes pkg/controller/garbagecollector/garbagecollector.go,
//     processDeletingDependentsItem.
//   - A finished Job that carries ttlSecondsAfterFinished is deleted in the foreground, with its
//     UID as the precondition, once that many seconds have passed since the lastTransitionTime of
//     its Complete or Failed condition: k8s.io/kubernetes
//     pkg/controller/ttlafterfinished/ttlafterfinished_controller.go, processJob and
//     jobFinishTime; k8s.io/api batch/v1 JobSpec.TTLSecondsAfterFinished.
//
// The controllers run in steps of the fixture's own: each request the fixture serves first takes
// one step, in which the garbage collector deletes the pods of each marked Job that still has
// pods and removes each marked Job that has none, and the TTL-after-finished controller then
// marks each finished Job whose TTL has run out on the fixture's clock. A Job the fixture created
// ends at the first read of it, unless SetJobRunning keeps it running.
//
// The tokens follow their issuers' rules, and SetIDTokenSigner and SetServiceAccountTokenSigner
// sign them with a test's issuer, so the broker's own verification reads them:
//
//   - IAM Credentials' generateIdToken reads its body as google.golang.org/api/iamcredentials/v1
//     GenerateIdTokenRequest (audience, includeEmail and delegates) and mints a token whose aud is
//     the request's audience and which carries the email and email_verified claims only when
//     includeEmail is true, as GenerateIdTokenRequest.IncludeEmail says. It refuses no audience and
//     no request without includeEmail. It refuses with 403 a caller other than the workload
//     principal, a service account other than ReaderServiceAccount and any delegation chain, as IAM
//     refuses a caller that lacks roles/iam.serviceAccountTokenCreator on the account it names: the
//     fixture grants that role to the workload principal on ReaderServiceAccount alone.
//   - A TokenRequest token's sub is system:serviceaccount:<namespace>:<name> of the ServiceAccount
//     the request names, its aud is the request's audiences, its iat and nbf are the mint and its
//     exp is expirationSeconds later: k8s.io/kubernetes pkg/serviceaccount/claims.go, Claims.
//   - The fixture's hold route admits a Google ID token only when it carries ReaderServiceAccount's
//     email with email_verified true, as the broker's reader verification does:
//     github.com/sjawhar/envoy/internal/cipher/identity/google verify.go,
//     callerVerifier.VerifyCaller.
package censusfixturetest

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
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	iamcredentials "google.golang.org/api/iamcredentials/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/validate/content"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/scheme"
)

const (
	jobsPath                 = "/apis/batch/v1/namespaces/census/jobs"
	podsPath                 = "/api/v1/namespaces/census/pods"
	operatorAccessToken      = "not-a-secret-operator"
	stsAccessToken           = "not-a-secret-sts"
	nameAlphabet             = "bcdfghjklmnpqrstvwxz2456789"
	legacyControllerUIDLabel = "controller-uid"
	legacyJobNameLabel       = "job-name"
	readerSubject            = "100000000000000000001"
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

// Effects counts what the fixture did: the Jobs it created, the IAM tokens it minted, the hold
// reads its route admitted and the Jobs it deleted.
type Effects struct{ Jobs, Mints, HoldReads, Deletes int }
type Request struct {
	Method, Path string
	Status       int
}

// TokenRequest is one Kubernetes TokenRequest the fixture answered: the ServiceAccount it names,
// the audiences it asked for and the expirationSeconds it asked for, 0 where it named none.
type TokenRequest struct {
	Namespace, Name   string
	Audiences         []string
	ExpirationSeconds int64
}

type censusPod struct {
	object   corev1.Pod
	log      string
	scripted bool
}

type issuedToken struct {
	caller    string
	audiences []string
	expires   time.Time
}

type holdMove struct {
	code           int
	running, ended json.RawMessage
	job            types.UID
	finished       bool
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

// TokenRequests returns each TokenRequest the fixture answered, in the order it answered them.
func (f *Fixture) TokenRequests() []TokenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.tokenRequests)
}

// MintedTokens returns each bearer value the fixture answered, in the order it answered them: the
// STS access token, each IAM ID token and access token, and each TokenRequest token.
func (f *Fixture) MintedTokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.issued)
}

// SetClock makes every time the fixture stamps come from now: each minted token and its expiry,
// the hold route's database clock, each Job's creation and condition times and the scripted log.
func (f *Fixture) SetClock(now func() time.Time) { f.mu.Lock(); defer f.mu.Unlock(); f.now = now }

// SetKubernetesReadStatus makes each read of resource (configmap, statefulset or cronjob) answer
// code with the API server's reason for it: NotFound, Forbidden, InternalError and so on.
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

// SetHoldDuringJob makes the hold route answer code and running from the next Job's create on,
// and code and ended from the read that ends that Job on, as a broker whose row moved while that
// Job ran and again as it ended.
func (f *Fixture) SetHoldDuringJob(code int, running, ended json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdMove = &holdMove{code: code, running: bytes.Clone(running), ended: bytes.Clone(ended)}
}

// SetHoldOperator makes the hold route's only caller entry the operator's ServiceAccount
// namespace/name: it admits a TokenRequest token the fixture minted for that ServiceAccount with
// the broker audience, and refuses every Google ID token.
func (f *Fixture) SetHoldOperator(namespace, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.operator = kubernetesCaller(namespace, name)
}
func (f *Fixture) SetJobFailure(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobFailure = reason
}

// SetJobRunning keeps each Job the fixture creates running: no read of it shows a Complete or
// Failed condition.
func (f *Fixture) SetJobRunning() { f.mu.Lock(); defer f.mu.Unlock(); f.jobRunning = true }

// AddPod adds a pod to the census namespace, such as a pod of an ended run that the API still
// lists, whose log is log.
func (f *Fixture) AddPod(pod corev1.Pod, log string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pod.Namespace = "census"
	f.pods[pod.Name] = &censusPod{object: *pod.DeepCopy(), log: log}
}

// SetControllerUIDLabels makes the fixture's Job registry put the UID of each Job created later
// under exactly keys on its pod template, and so on its pods, and select on the first key. By
// default it puts the UID under batch.kubernetes.io/controller-uid and controller-uid and selects
// on the first, as Kubernetes 1.27 and later do; Kubernetes 1.26 and earlier put it under
// controller-uid alone.
func (f *Fixture) SetControllerUIDLabels(keys ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.controllerLabels = slices.Clone(keys)
}

// SetCronJobTTL makes CronJob/nats-census's Job template set ttlSecondsAfterFinished to seconds.
func (f *Fixture) SetCronJobTTL(seconds int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cronTTL = &seconds
}

// AddJob adds job to the census namespace with its one pod, whose log is empty, as another caller
// or the CronJob created it: the fixture's Job registry labels its pod template and pod. ended
// leaves it running when empty; batchv1.JobComplete or batchv1.JobFailed ends it at at as the Job
// controller ends one.
func (f *Fixture) AddJob(job batchv1.Job, ended batchv1.JobConditionType, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	job.TypeMeta = metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"}
	job.Namespace, job.CreationTimestamp = "census", metav1.NewTime(at.Truncate(time.Second))
	pod := f.startJob(&job, false)
	if ended == "" {
		return
	}
	reason := "CompletionsReached"
	if ended == batchv1.JobFailed {
		reason = "BackoffLimitExceeded"
	}
	pod.object.Status.Phase = finish(&job, ended, reason, at)
}

// ReplacePods replaces each census pod the Job with uid owns by another pod under the same name,
// labels, owner references and spec, with a UID of its own, as a pod deleted and created again
// under that name, whose log is log.
func (f *Fixture) ReplacePods(uid types.UID, log string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for name, pod := range f.pods {
		if !ownedBy(pod.object, uid) {
			continue
		}
		f.replaced++
		replacement := *pod.object.DeepCopy()
		replacement.UID = types.UID(fmt.Sprintf("replacement-%d", f.replaced))
		f.pods[name] = &censusPod{object: replacement, log: log}
	}
}

// Signer signs a token's claims as an OIDC issuer does: it sets the issuer's iss in claims and
// answers the signed JWT.
type Signer func(claims map[string]any) string

// SetIDTokenSigner makes sign sign each ID token generateIdToken mints, in place of the fixture's
// unsigned token, so a verifier of sign's issuer verifies it.
func (f *Fixture) SetIDTokenSigner(sign Signer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idTokenSigner = sign
}

// SetServiceAccountTokenSigner makes sign sign each token a TokenRequest mints, in place of the
// fixture's unsigned token, so a verifier of sign's issuer verifies it.
func (f *Fixture) SetServiceAccountTokenSigner(sign Signer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serviceAccountSigner = sign
}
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
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+stsAccessToken {
		http.Error(w, "fixture IAM refuses caller", http.StatusForbidden)
		return
	}
	path := "/v1/projects/-/serviceAccounts/" + f.ReaderServiceAccount
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	switch r.URL.Path {
	case path + ":generateIdToken":
		var request iamcredentials.GenerateIdTokenRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad IAM body", http.StatusBadRequest)
			return
		}
		if len(request.Delegates) > 0 {
			http.Error(w, "fixture IAM grants no delegate the token creator role", http.StatusForbidden)
			return
		}
		f.effects.Mints++
		f.minted++
		claims := map[string]any{"aud": request.Audience, "sub": readerSubject, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "jti": strconv.Itoa(f.minted)}
		caller := ""
		if request.IncludeEmail {
			claims["email"], claims["email_verified"] = f.ReaderServiceAccount, true
			caller = googleCaller(f.ReaderServiceAccount)
		}
		token := signed(f.idTokenSigner, claims)
		f.tokens[token] = issuedToken{caller: caller, audiences: []string{request.Audience}, expires: now.Add(time.Hour)}
		f.issued = append(f.issued, token)
		answer(w, map[string]string{"token": token})
	case path + ":generateAccessToken":
		var input struct {
			Scope    []string `json:"scope"`
			Lifetime string   `json:"lifetime"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "bad IAM body", http.StatusBadRequest)
			return
		}
		if len(input.Scope) != 1 || input.Scope[0] != "https://www.googleapis.com/auth/cloud-platform" || input.Lifetime != "3600s" {
			http.Error(w, "wrong access token request", http.StatusBadRequest)
			return
		}
		f.effects.Mints++
		f.issued = append(f.issued, operatorAccessToken)
		answer(w, map[string]string{"accessToken": operatorAccessToken, "expireTime": now.Add(time.Hour).UTC().Format(time.RFC3339Nano)})
	default:
		http.Error(w, "fixture IAM refuses path", http.StatusForbidden)
	}
}

func signed(sign Signer, claims map[string]any) string {
	if sign == nil {
		return jwt(claims)
	}
	return sign(claims)
}

func jwt(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(payload) + ".fixture"
}
func googleCaller(account string) string { return "google:" + account }
func kubernetesCaller(namespace, name string) string {
	return "kubernetes:" + namespace + "/" + name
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

func (f *Fixture) readHold(w http.ResponseWriter, r *http.Request) {
	value, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	token, known := f.tokens[value]
	entry := f.operator
	if entry == "" {
		entry = googleCaller(f.ReaderServiceAccount)
	}
	if !bearer || !known || token.caller != entry || !slices.Contains(token.audiences, f.BrokerAudience) || !f.now().Before(token.expires) {
		http.Error(w, "the hold route admits no such caller", http.StatusUnauthorized)
		return
	}
	f.effects.HoldReads++
	switch {
	case f.holdMove != nil && f.holdMove.job != "":
		body := f.holdMove.running
		if f.holdMove.finished {
			body = f.holdMove.ended
		}
		raw(w, f.holdMove.code, body)
	case f.holdStatus != 0:
		raw(w, f.holdStatus, f.holdBody)
	default:
		now := f.now().UTC()
		old := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
		answer(w, map[string]any{"gen": 1, "phase": "released", "hold_id": "", "reason": "fixture", "updated_at": old, "updated_by": "fixture", "signed_at": old, "sig": "fixture-verified-by-route", "now": now.Format(time.RFC3339Nano), "effective_phase": "released", "effective_reason": "", "effective_at": old})
	}
}

func serviceAccountToken(path string) (namespace, name string, ok bool) {
	parts := strings.Split(path, "/")
	if len(parts) != 8 || parts[0] != "" || parts[1] != "api" || parts[2] != "v1" || parts[3] != "namespaces" || parts[5] != "serviceaccounts" || parts[7] != "token" {
		return "", "", false
	}
	return parts[4], parts[6], true
}

func (f *Fixture) requestToken(w http.ResponseWriter, r *http.Request, namespace, name string) {
	if r.Header.Get("Authorization") != "Bearer "+operatorAccessToken {
		status(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, "Unauthorized")
		return
	}
	var request authenticationv1.TokenRequest
	if err := DecodeObject(r, &request); err != nil {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "the TokenRequest body does not decode: "+err.Error())
		return
	}
	asked, seconds := int64(0), int64(3600)
	if request.Spec.ExpirationSeconds != nil {
		asked, seconds = *request.Spec.ExpirationSeconds, *request.Spec.ExpirationSeconds
	}
	if seconds < 600 {
		status(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, "spec.expirationSeconds: may not specify a duration less than 10 minutes")
		return
	}
	now := f.now()
	expires := now.Add(time.Duration(seconds) * time.Second)
	f.minted++
	token := signed(f.serviceAccountSigner, map[string]any{"aud": slices.Clone(request.Spec.Audiences), "sub": "system:serviceaccount:" + namespace + ":" + name, "iat": now.Unix(), "nbf": now.Unix(), "exp": expires.Unix(), "jti": strconv.Itoa(f.minted)})
	f.tokens[token] = issuedToken{caller: kubernetesCaller(namespace, name), audiences: slices.Clone(request.Spec.Audiences), expires: expires}
	f.tokenRequests = append(f.tokenRequests, TokenRequest{Namespace: namespace, Name: name, Audiences: slices.Clone(request.Spec.Audiences), ExpirationSeconds: asked})
	f.issued = append(f.issued, token)
	request.TypeMeta = metav1.TypeMeta{APIVersion: "authentication.k8s.io/v1", Kind: "TokenRequest"}
	request.Namespace, request.Name = namespace, name
	request.Spec.ExpirationSeconds = &seconds
	request.Status = authenticationv1.TokenRequestStatus{Token: token, ExpirationTimestamp: metav1.NewTime(expires)}
	reply(w, http.StatusCreated, request)
}

func selector(w http.ResponseWriter, r *http.Request) (labels.Selector, bool) {
	parsed, err := labels.Parse(r.URL.Query().Get("labelSelector"))
	if err != nil {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "unable to parse the label selector: "+err.Error())
		return nil, false
	}
	return parsed, true
}

func (f *Fixture) listJobs(w http.ResponseWriter, r *http.Request) {
	matches, ok := selector(w, r)
	if !ok {
		return
	}
	list := batchv1.JobList{TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "JobList"}, Items: []batchv1.Job{}}
	for _, name := range slices.Sorted(maps.Keys(f.jobs)) {
		if matches.Matches(labels.Set(f.jobs[name].Labels)) {
			list.Items = append(list.Items, *f.jobs[name])
		}
	}
	answer(w, list)
}

func (f *Fixture) createJob(w http.ResponseWriter, r *http.Request) {
	var job batchv1.Job
	if err := DecodeObject(r, &job); err != nil {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "the Job body does not decode: "+err.Error())
		return
	}
	name := job.Name
	if name == "" && job.GenerateName != "" {
		f.generated++
		name = job.GenerateName + nameSuffix(f.generated)
	}
	if name == "" {
		status(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, "Job.batch is invalid: metadata.name: Required value: name or generateName is required")
		return
	}
	if problems := append(validation.IsDNS1123Subdomain(name), content.IsLabelValue(name)...); len(problems) > 0 {
		status(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, fmt.Sprintf("Job.batch %q is invalid: metadata.name: %s", name, strings.Join(problems, "; ")))
		return
	}
	if f.jobs[name] != nil {
		status(w, http.StatusConflict, metav1.StatusReasonAlreadyExists, fmt.Sprintf("jobs.batch %q already exists", name))
		return
	}
	f.uid++
	job.TypeMeta = metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"}
	job.Name, job.Namespace, job.UID, job.ResourceVersion = name, "census", types.UID(fmt.Sprintf("job-%d", f.uid)), strconv.Itoa(f.uid)
	job.CreationTimestamp = metav1.NewTime(f.now().Truncate(time.Second))
	f.startJob(&job, true)
	if f.holdMove != nil && f.holdMove.job == "" {
		f.holdMove.job = job.UID
	}
	f.effects.Jobs++
	reply(w, http.StatusCreated, job)
}

func (f *Fixture) startJob(job *batchv1.Job, scripted bool) *censusPod {
	uid := string(job.UID)
	if job.Spec.Template.Labels == nil {
		job.Spec.Template.Labels = map[string]string{}
	}
	keys := f.controllerLabels
	if keys == nil {
		keys = []string{batchv1.ControllerUidLabel, legacyControllerUIDLabel}
	}
	for _, key := range keys {
		job.Spec.Template.Labels[key] = uid
	}
	job.Spec.Template.Labels[batchv1.JobNameLabel] = job.Name
	job.Spec.Template.Labels[legacyJobNameLabel] = job.Name
	if len(keys) > 0 {
		job.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{keys[0]: uid}}
	}
	started := job.CreationTimestamp
	job.Status = batchv1.JobStatus{Active: 1, StartTime: &started}
	f.jobs[job.Name] = job
	f.generated++
	controller := true
	pod := &censusPod{scripted: scripted, object: corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name: job.Name + "-" + nameSuffix(f.generated), Namespace: "census", UID: types.UID("pod-" + uid), CreationTimestamp: started, Labels: maps.Clone(job.Spec.Template.Labels),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: job.UID, Controller: &controller, BlockOwnerDeletion: &controller}},
		},
		Spec:   *job.Spec.Template.Spec.DeepCopy(),
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}}
	f.pods[pod.object.Name] = pod
	return pod
}

func nameSuffix(n int) string {
	suffix := []byte("bbbbb")
	for i := len(suffix) - 1; i >= 0 && n > 0; i-- {
		suffix[i] = nameAlphabet[n%len(nameAlphabet)]
		n /= len(nameAlphabet)
	}
	return string(suffix)
}

func (f *Fixture) readJob(w http.ResponseWriter, name string) {
	job := f.jobs[name]
	if job == nil {
		status(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("jobs.batch %q not found", name))
		return
	}
	if !f.jobRunning && len(job.Status.Conditions) == 0 {
		f.end(job)
	}
	answer(w, job)
}

func (f *Fixture) end(job *batchv1.Job) {
	condition, reason := batchv1.JobComplete, "CompletionsReached"
	if f.jobFailure != "" {
		condition, reason = batchv1.JobFailed, f.jobFailure
	}
	phase := finish(job, condition, reason, f.now())
	for _, pod := range f.pods {
		if ownedBy(pod.object, job.UID) {
			pod.object.Status.Phase = phase
		}
	}
	if f.holdMove != nil && job.UID == f.holdMove.job {
		f.holdMove.finished = true
	}
}

func finish(job *batchv1.Job, condition batchv1.JobConditionType, reason string, at time.Time) corev1.PodPhase {
	now := metav1.NewTime(at)
	if condition == batchv1.JobFailed {
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: now, LastTransitionTime: now},
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: now, LastTransitionTime: now},
		}
		job.Status.Active, job.Status.Failed = 0, 1
		return corev1.PodFailed
	}
	job.Status.Conditions = []batchv1.JobCondition{
		{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: now, LastTransitionTime: now},
		{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: now, LastTransitionTime: now},
	}
	job.Status.Active, job.Status.Succeeded, job.Status.CompletionTime = 0, 1, &now
	return corev1.PodSucceeded
}

func finishedAt(job *batchv1.Job) (time.Time, bool) {
	for _, condition := range job.Status.Conditions {
		if (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) && condition.Status == corev1.ConditionTrue {
			return condition.LastTransitionTime.Time, true
		}
	}
	return time.Time{}, false
}

func (f *Fixture) markDeleting(job *batchv1.Job) {
	now, zero := metav1.NewTime(f.now()), int64(0)
	job.DeletionTimestamp, job.DeletionGracePeriodSeconds = &now, &zero
	job.Finalizers = append(job.Finalizers, metav1.FinalizerDeleteDependents)
}

func (f *Fixture) collect() {
	for _, name := range slices.Sorted(maps.Keys(f.jobs)) {
		job := f.jobs[name]
		if job.DeletionTimestamp == nil {
			continue
		}
		owned := false
		for podName, pod := range f.pods {
			if ownedBy(pod.object, job.UID) {
				delete(f.pods, podName)
				owned = true
			}
		}
		if !owned {
			delete(f.jobs, name)
		}
	}
	now := f.now()
	for _, job := range f.jobs {
		at, finished := finishedAt(job)
		if finished && job.DeletionTimestamp == nil && job.Spec.TTLSecondsAfterFinished != nil && !now.Before(at.Add(time.Duration(*job.Spec.TTLSecondsAfterFinished)*time.Second)) {
			f.markDeleting(job)
		}
	}
}

func ownedBy(pod corev1.Pod, uid types.UID) bool {
	for _, owner := range pod.OwnerReferences {
		if owner.UID == uid {
			return true
		}
	}
	return false
}

func (f *Fixture) deleteJob(w http.ResponseWriter, r *http.Request, name string) {
	job := f.jobs[name]
	if job == nil {
		status(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("jobs.batch %q not found", name))
		return
	}
	var options metav1.DeleteOptions
	body, err := io.ReadAll(r.Body)
	if err == nil && len(body) > 0 {
		_, _, err = scheme.Codecs.UniversalDeserializer().Decode(body, nil, &options)
	}
	if err != nil {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "the DeleteOptions body does not decode: "+err.Error())
		return
	}
	if options.Preconditions != nil && options.Preconditions.UID != nil && *options.Preconditions.UID != job.UID {
		status(w, http.StatusConflict, metav1.StatusReasonConflict, fmt.Sprintf("Operation cannot be fulfilled on jobs.batch %q: Precondition failed: UID in precondition: %s, UID in object meta: %s", name, *options.Preconditions.UID, job.UID))
		return
	}
	if job.DeletionTimestamp != nil {
		answer(w, job)
		return
	}
	propagation := metav1.DeletePropagationOrphan
	if options.PropagationPolicy != nil {
		propagation = *options.PropagationPolicy
	}
	f.effects.Deletes++
	if propagation == metav1.DeletePropagationForeground {
		f.markDeleting(job)
		answer(w, job)
		return
	}
	delete(f.jobs, name)
	for podName, pod := range f.pods {
		if !ownedBy(pod.object, job.UID) {
			continue
		}
		if propagation == metav1.DeletePropagationBackground {
			delete(f.pods, podName)
		} else {
			pod.object.OwnerReferences = slices.DeleteFunc(pod.object.OwnerReferences, func(owner metav1.OwnerReference) bool { return owner.UID == job.UID })
		}
	}
	answer(w, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess, Details: &metav1.StatusDetails{Name: name, Group: "batch", Kind: "jobs", UID: job.UID}})
}

func (f *Fixture) readPod(w http.ResponseWriter, name string) {
	pod := f.pods[name]
	if pod == nil {
		status(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("pods %q not found", name))
		return
	}
	answer(w, pod.object)
}

func (f *Fixture) listPods(w http.ResponseWriter, r *http.Request) {
	matches, ok := selector(w, r)
	if !ok {
		return
	}
	list := corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: []corev1.Pod{}}
	for _, name := range slices.Sorted(maps.Keys(f.pods)) {
		if matches.Matches(labels.Set(f.pods[name].object.Labels)) {
			list.Items = append(list.Items, f.pods[name].object)
		}
	}
	answer(w, list)
}

func (f *Fixture) podLog(w http.ResponseWriter, r *http.Request, name string) {
	pod := f.pods[name]
	if pod == nil {
		status(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("pods %q not found", name))
		return
	}
	container := r.URL.Query().Get("container")
	if container == "" && len(pod.object.Spec.Containers) != 1 {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, fmt.Sprintf("a container name must be specified for pod %s", name))
		return
	}
	if container != "" && !slices.ContainsFunc(pod.object.Spec.Containers, func(c corev1.Container) bool { return c.Name == container }) {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, fmt.Sprintf("container %s is not valid for pod %s", container, name))
		return
	}
	log := pod.log
	if pod.scripted {
		log = f.log
		if log == "" {
			log = f.machineLog()
		}
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = io.WriteString(w, log)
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
func status(w http.ResponseWriter, code int, reason metav1.StatusReason, message string) {
	reply(w, code, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure, Message: message, Reason: reason, Code: int32(code)})
}
func reasonFor(code int) metav1.StatusReason {
	switch code {
	case http.StatusBadRequest:
		return metav1.StatusReasonBadRequest
	case http.StatusUnauthorized:
		return metav1.StatusReasonUnauthorized
	case http.StatusForbidden:
		return metav1.StatusReasonForbidden
	case http.StatusNotFound:
		return metav1.StatusReasonNotFound
	case http.StatusConflict:
		return metav1.StatusReasonConflict
	case http.StatusTooManyRequests:
		return metav1.StatusReasonTooManyRequests
	case http.StatusServiceUnavailable:
		return metav1.StatusReasonServiceUnavailable
	default:
		return metav1.StatusReasonInternalError
	}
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
