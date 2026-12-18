//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	controllerExchangeProject        = "EXCHANGE"
	controllerExchangeAudience       = "fixture-exchange"
	controllerExchangeEnrollment     = "fixture-enrollment"
	controllerExchangeNamespace      = "legion"
	controllerExchangeAccount        = "fixture-controller"
	controllerExchangeIssueAccount   = "fixture-worker"
	controllerExchangeDaemonAccount  = "fixture-daemon"
	controllerExchangeControlAccount = "fixture-control"
	controllerExchangeOwner          = "operator@example.com"
)

type controllerExchangeIdentity struct {
	Kind         string   `json:"kind"`
	Owner        *string  `json:"owner"`
	Service      *string  `json:"service"`
	Session      *string  `json:"session"`
	Project      *string  `json:"project"`
	ProjectScope *string  `json:"project_scope"`
	Scopes       []string `json:"scopes"`
}

type controllerExchangeProjection struct {
	Volume   string `json:"volume"`
	Audience string `json:"audience"`
	Path     string `json:"path"`
	Expiry   int64  `json:"expiration_seconds"`
}

type controllerExchangePod struct {
	Name        string                         `json:"name"`
	UID         string                         `json:"uid"`
	Account     string                         `json:"service_account"`
	Projections []controllerExchangeProjection `json:"projected_tokens"`
}

type controllerExchangeObservation struct {
	Configuration     int                         `json:"configuration"`
	Controller        controllerExchangeIdentity  `json:"controller"`
	Issue             controllerExchangeIdentity  `json:"issue"`
	Daemon            controllerExchangeIdentity  `json:"daemon"`
	ControllerPod     controllerExchangePod       `json:"controller_pod"`
	IssuePod          controllerExchangePod       `json:"issue_pod"`
	ControllerSession string                      `json:"controller_session"`
	IssueSession      string                      `json:"issue_session"`
	Resumed           *controllerExchangeIdentity `json:"resumed,omitempty"`
	Replacement       *controllerExchangeIdentity `json:"replacement,omitempty"`
}

type controllerExchangeRun struct {
	t                                                    *testing.T
	work, evidence, host, root                           string
	kube                                                 kubernetes.Interface
	tools                                                *roleProfileRun
	origin                                               *upgradeOrigin
	broker, brokerCA, registrar, subject, controlSubject string
	dispatchAccount                                      string
	identityPods                                         map[string]authv1.BoundObjectReference
	dispatch                                             *scratchDispatch
	front                                                string
	model                                                *controllerExchangeModel
	mu                                                   sync.Mutex
	daemonIdentity                                       *controllerExchangeIdentity
	observations                                         []controllerExchangeObservation
}

// controllerExchangeConfiguration is one row of the proof's table (scripts/e2e/docs/controller-exchange.md):
// whether the deployment names the exchange audience, sets dispatch_token_broker and sets
// controller_only_exchange, and whether it resumes the store, claims and pods the row before it
// kept rather than starting its own.
type controllerExchangeConfiguration struct {
	number                                          int
	audience, globalBroker, controllerOnly, resumes bool
}

var controllerExchangeConfigurations = []controllerExchangeConfiguration{
	{number: 1},
	{number: 2, audience: true},
	{number: 3, audience: true, controllerOnly: true},
	{number: 4, audience: true, globalBroker: true},
	{number: 5, audience: true, globalBroker: true, controllerOnly: true, resumes: true},
}

func TestControllerOnlyExchangeLive(t *testing.T) {
	// Not parallel: the proof restores the script's environment and installs its private CA.
	fixtureenv.Live(t)
	for _, name := range []string{"LEGION_TEST_PG_DSN", "LEGION_E2E_SESSION_DSN", "LEGION_E2E_HOST", "LEGION_E2E_KUBECONFIG",
		"LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "CONTROLLER_EXCHANGE_FIXTURE_IMAGE", "CONTROLLER_EXCHANGE_EVIDENCE_DIR"} {
		if os.Getenv(name) == "" {
			t.Fatalf("prerequisite %s is unset; run scripts/e2e/controller-exchange.sh", name)
		}
	}
	if !strings.HasPrefix(os.Getenv("LEGION_E2E_KUBE_CONTEXT"), "kind-") {
		t.Fatal("the proof runs only in its own kind context")
	}
	r := newControllerExchangeRun(t)
	defer r.report()
	base := os.Getenv("CONTROLLER_EXCHANGE_ARM") == "base"
	c := controllerExchangeConfigurations
	if base {
		r.observations = append(r.observations, r.leg(t, c[1], nil))
		return
	}
	r.observations = append(r.observations, r.leg(t, c[0], nil))
	r.observations = append(r.observations, r.leg(t, c[1], nil))
	r.loadRefusals(c[2])
	r.observations = append(r.observations, r.leg(t, c[2], nil))
	if !reflect.DeepEqual(r.observations[0].Issue, r.observations[2].Issue) {
		t.Fatal("FAIL issue-identity-preserved: configuration 3 changed an issue role's credential")
	}
	before, after := r.observations[0].Daemon, r.observations[2].Daemon
	if !reflect.DeepEqual(before.Scopes, after.Scopes) {
		t.Fatal("FAIL daemon-equal-scopes: the daemon control must preserve scopes")
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("FAIL daemon-identity-preserved: configuration 3 changed the daemon's identity with equal scopes")
	}
	fmt.Println("ok daemon-identity-preserved")
	var shared *controllerExchangeLeg
	r.observations = append(r.observations, r.leg(t, c[3], &shared))
	r.observations = append(r.observations, r.leg(t, c[4], &shared))
	four, five := r.observations[3], r.observations[4]
	four.Configuration, five.Configuration = 0, 0
	if !reflect.DeepEqual(four, five) {
		t.Fatal("FAIL global-broker-unchanged: configurations 4 and 5 differ, including sessions or pod identities")
	}
	fmt.Println("ok global-broker-unchanged")
}

func newControllerExchangeRun(t *testing.T) *controllerExchangeRun {
	r := &controllerExchangeRun{t: t, work: t.TempDir(), evidence: os.Getenv("CONTROLLER_EXCHANGE_EVIDENCE_DIR"),
		host: upgradeHostIP(t), root: roleProfileEnv(t, "LEGION_E2E_REPO_ROOT")}
	if err := os.MkdirAll(r.evidence, 0o755); err != nil {
		t.Fatal(err)
	}
	r.tools = &roleProfileRun{t: t, runtime: "kubernetes", work: r.work, evidence: r.evidence, bind: "0.0.0.0", host: r.host,
		envoyToken: "fixture-envoy-" + randomSuffix(t)}
	r.tools.natsURL = r.tools.startNATS()
	localNATS, err := url.Parse(r.tools.natsURL)
	if err != nil {
		t.Fatal(err)
	}
	localNATS.Host = net.JoinHostPort("127.0.0.1", localNATS.Port())
	if output, err := exec.Command(roleProfileEnv(t, "LEGION_E2E_FIXTURE_BUCKETS_BIN"), "-url", localNATS.String()).CombinedOutput(); err != nil {
		t.Fatalf("provision the listener's fixture buckets: %v\n%s", err, output)
	}
	r.tools.startListener()
	rc, err := kubeClient(config.Kubernetes{Kubeconfig: os.Getenv("LEGION_E2E_KUBECONFIG"), Context: os.Getenv("LEGION_E2E_KUBE_CONTEXT")})
	if err != nil {
		t.Fatal(err)
	}
	r.kube, err = kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	r.tools.kube = r.kube
	for _, name := range []string{controllerExchangeAccount, controllerExchangeIssueAccount, controllerExchangeDaemonAccount, controllerExchangeControlAccount, "fixture-dispatch", "fixture-broker"} {
		_, err := r.kube.CoreV1().ServiceAccounts(controllerExchangeNamespace).Create(t.Context(), &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}
	r.renewTokens()
	r.startBroker()
	r.origin = serveUpgradeOrigin(t, r.work, r.evidence, "0.0.0.0", r.host, ghrepo.MustParse("example/controller-exchange"))
	r.model = &controllerExchangeModel{t: t}
	modelURL := serveRoleProfileHTTP(t, "0.0.0.0", r.host, r.model)
	r.tools.apply(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "controller-exchange-route", Namespace: controllerExchangeNamespace},
		Data: map[string]string{"models.yml": roleProfileModels(modelURL), "overlay.yml": roleProfileOverlay(roleProfileModel), "ca.pem": r.brokerCA}})
	var forward http.Handler
	r.front = serveRoleProfileHTTP(t, "0.0.0.0", r.host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { forward.ServeHTTP(w, req) }))
	r.dispatch = startScratchDispatchOn(t, scratchDispatchOptions{root: r.root, binary: roleProfileEnv(t, "CONTROLLER_EXCHANGE_DISPATCH_BIN"),
		natsURL: r.tools.natsURL, log: evidenceFile(t, filepath.Join(r.evidence, "dispatch.log")), env: []string{
			"DISPATCH_AGENT_SECRETS_URL=" + r.broker, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + r.dispatchAccount,
			"DISPATCH_PROOF_ORIGINS=" + r.front, "DISPATCH_SERVER_URL=" + r.front,
			"ENVOY_URL=" + r.tools.listener, "ENVOY_API_TOKEN=" + r.tools.envoyToken, "ENVOY_ALLOW_REMOTE_NATS=1",
		}})
	target, _ := url.Parse(r.dispatch.base)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = r.observeDaemon
	forward = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// A shared-token boot makes no whoami probe. Read the exact bearer on its first real
		// request before forwarding it; no credential bytes enter the retained observation.
		r.mu.Lock()
		need := r.daemonIdentity == nil
		r.mu.Unlock()
		if need && strings.HasPrefix(req.Header.Get("User-Agent"), "legion-daemon/") && strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
			probe, _ := http.NewRequestWithContext(req.Context(), http.MethodGet, r.dispatch.base+"/api/v1/whoami", nil)
			probe.Header.Set("Authorization", req.Header.Get("Authorization"))
			res, err := http.DefaultClient.Do(probe)
			if err == nil {
				var who controllerExchangeIdentity
				if res.StatusCode == http.StatusOK && json.NewDecoder(res.Body).Decode(&who) == nil {
					r.mu.Lock()
					if r.daemonIdentity == nil {
						r.daemonIdentity = &who
					}
					r.mu.Unlock()
				}
				_ = res.Body.Close()
			}
		}
		proxy.ServeHTTP(w, req)
	})
	r.call(http.MethodGet, "/api/v1/whoami", nil, nil)
	r.call(http.MethodPost, "/api/v1/projects", map[string]any{"key": controllerExchangeProject, "name": "Controller exchange proof", "default_assignee": controllerExchangeOwner}, nil)
	r.call(http.MethodPut, "/api/v1/projects/"+controllerExchangeProject+"/default-repository", map[string]string{"repo": r.origin.repo.String()}, nil)
	fmt.Println("ok real-services: real kind issuer, cipherd, Dispatch, NATS and listener")
	return r
}

// renewTokens writes the four ServiceAccount tokens that the daemon, its exchange and Dispatch
// read, at the same paths each time. A token lives an hour, the longest the broker takes
// (machine.MaxTokenLoginLifetime), and the head arm's legs together can run longer, so each leg
// starts with tokens minted for it. The daemon reads its files at each call, and Dispatch reads
// its own again within ciphertoken.AccountTokenCacheTTL.
func (r *controllerExchangeRun) renewTokens() {
	r.registrar = r.token(controllerExchangeDaemonAccount, controllerExchangeEnrollment)
	r.subject = r.token(controllerExchangeDaemonAccount, controllerExchangeAudience)
	r.controlSubject = r.token(controllerExchangeControlAccount, controllerExchangeAudience)
	r.dispatchAccount = r.token("fixture-dispatch", controllerExchangeEnrollment)
}

func (r *controllerExchangeRun) token(account, audience string) string {
	r.t.Helper()
	if r.identityPods == nil {
		r.identityPods = map[string]authv1.BoundObjectReference{}
	}
	bound, exists := r.identityPods[account]
	if !exists {
		pod, err := r.kube.CoreV1().Pods(controllerExchangeNamespace).Create(r.t.Context(), &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: account + "-identity", Namespace: controllerExchangeNamespace},
			Spec: corev1.PodSpec{ServiceAccountName: account, AutomountServiceAccountToken: new(false),
				Containers: []corev1.Container{{Name: "identity", Image: os.Getenv("LEGION_E2E_IMAGE"), Command: []string{"sleep", "infinity"},
					VolumeMounts: []corev1.VolumeMount{{Name: "enrollment", MountPath: "/identity", ReadOnly: true}}}},
				Volumes: []corev1.Volume{{Name: "enrollment", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{
					ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: controllerExchangeEnrollment, ExpirationSeconds: new(int64(3600)), Path: "token"},
				}}}}}},
			},
		}, metav1.CreateOptions{})
		if err != nil {
			r.t.Fatal(err)
		}
		bound = authv1.BoundObjectReference{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}
		r.identityPods[account] = bound
	}
	issued, err := r.kube.CoreV1().ServiceAccounts(controllerExchangeNamespace).CreateToken(r.t.Context(), account,
		&authv1.TokenRequest{Spec: authv1.TokenRequestSpec{Audiences: []string{audience}, ExpirationSeconds: new(int64(3600)), BoundObjectRef: &bound}}, metav1.CreateOptions{})
	if err != nil {
		r.t.Fatalf("request a real cluster token for %s: %v", account, err)
	}
	path := filepath.Join(r.work, account+"-"+audience)
	// A rename replaces the file whole, so a reader never sees it half written when a leg renews it.
	if err := os.WriteFile(path+".next", []byte(issued.Status.Token), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(path+".next", path); err != nil {
		r.t.Fatal(err)
	}
	return path
}

func (r *controllerExchangeRun) startBroker() {
	t := r.t
	ca, leaf := upgradeCertificates(t, net.ParseIP(r.host))
	r.brokerCA = string(ca)
	caPath := filepath.Join(r.work, "broker-ca.pem")
	writeProofFile(t, caPath, string(ca))
	t.Setenv("SSL_CERT_FILE", caPath)
	t.Setenv("NODE_EXTRA_CA_CERTS", caPath)
	node := roleProfileEnv(t, "CONTROLLER_EXCHANGE_NODE_IP")
	upstream, _ := url.Parse("http://" + net.JoinHostPort(node, "18090"))
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	r.broker = "https://" + net.JoinHostPort(r.host, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 30 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{leaf}}}
	go func() { _ = server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { _ = server.Close() })
	account := func(name string) string { return "system:serviceaccount:" + controllerExchangeNamespace + ":" + name }
	serving := cipherServingDatabase(t, roleProfileEnv(t, "CONTROLLER_EXCHANGE_BROKER_BIN"), roleProfileEnv(t, "CONTROLLER_EXCHANGE_BROKER_DSN"))
	file := map[string][]byte{"database": []byte(serving)}
	r.tools.apply(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "controller-exchange-broker", Namespace: controllerExchangeNamespace}, Data: file})
	r.tools.apply(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "controller-exchange-broker", Namespace: controllerExchangeNamespace}, Data: map[string]string{"secrets.json": `{"secrets":[]}`}})
	env := []corev1.EnvVar{
		{Name: "BROKER_DATABASE_URL", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "controller-exchange-broker"}, Key: "database"}}},
		{Name: "BROKER_DATABASE_SERVING_ROLE", Value: "cipher_serving"},
		{Name: "BROKER_PUBLIC_URL", Value: r.broker}, {Name: "BROKER_LISTEN_ADDR", Value: "0.0.0.0:18090"},
		{Name: "BROKER_METRICS_LISTEN_ADDR", Value: "0.0.0.0:18091"}, {Name: "BROKER_SIGNIN", Value: "off"},
		{Name: "BROKER_SECRETS_STORE", Value: "memory"}, {Name: "BROKER_SECRETS_PREFIX", Value: "fixture/agent-secrets/"},
		{Name: "BROKER_MEMORY_SECRETS_FILE", Value: "/fixture/secrets.json"},
		{Name: "BROKER_K8S_OIDC_ISSUER", Value: "https://kubernetes.default.svc.cluster.local"},
		{Name: "SSL_CERT_FILE", Value: "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"},
		{Name: "BROKER_K8S_OIDC_AUDIENCE", Value: controllerExchangeEnrollment}, {Name: "BROKER_EXCHANGE_K8S_AUDIENCE", Value: controllerExchangeAudience},
		{Name: "BROKER_SERVICE_LOGINS", Value: "legion-daemon=" + account(controllerExchangeDaemonAccount)},
		{Name: "BROKER_SERVICES", Value: "legion-daemon=" + account(controllerExchangeAccount) + " legion-daemon=" + account(controllerExchangeIssueAccount)},
		{Name: "BROKER_POD_REGISTRARS", Value: account(controllerExchangeDaemonAccount) + "=" + account(controllerExchangeAccount) + " " + account(controllerExchangeDaemonAccount) + "=" + account(controllerExchangeIssueAccount)},
		{Name: "BROKER_API_ACCOUNTS", Value: "dispatch=" + account("fixture-dispatch")},
		{Name: "BROKER_EXCHANGE_ACCOUNTS", Value: account(controllerExchangeAccount) + "=" + controllerExchangeProject + "=" + controllerExchangeOwner + " " +
			account(controllerExchangeIssueAccount) + "=" + controllerExchangeProject + "=" + controllerExchangeOwner + " " +
			account(controllerExchangeDaemonAccount) + "=" + controllerExchangeProject + "=" + controllerExchangeOwner + "=legion-daemon:" + controllerExchangeProject + " " +
			account(controllerExchangeControlAccount) + "===controller-exchange-control"},
	}
	// Read the issuer from the API server's discovery document, not a kind-version assumption.
	discovery, err := r.kube.Discovery().RESTClient().Get().AbsPath("/.well-known/openid-configuration").DoRaw(t.Context())
	if err != nil {
		t.Fatalf("read kind's actual issuer discovery: %v", err)
	}
	var issuer struct {
		Issuer string `json:"issuer"`
		JWKS   string `json:"jwks_uri"`
	}
	if json.Unmarshal(discovery, &issuer) != nil || issuer.Issuer == "" || issuer.JWKS == "" {
		t.Fatal("kind discovery omits issuer or JWKS URL")
	}
	for i := range env {
		if env[i].Name == "BROKER_K8S_OIDC_ISSUER" {
			env[i].Value = issuer.Issuer
		}
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "controller-exchange-broker", Namespace: controllerExchangeNamespace}, Spec: corev1.PodSpec{
		HostNetwork: true, DNSPolicy: corev1.DNSClusterFirstWithHostNet, ServiceAccountName: "fixture-broker", RestartPolicy: corev1.RestartPolicyNever,
		Containers: []corev1.Container{{Name: "broker", Image: os.Getenv("CONTROLLER_EXCHANGE_FIXTURE_IMAGE"), ImagePullPolicy: corev1.PullIfNotPresent,
			Command: []string{"/controller-exchange-cipherd"}, Env: env, VolumeMounts: []corev1.VolumeMount{
				{Name: "fixture", MountPath: "/fixture", ReadOnly: true},
				{Name: "binary", MountPath: "/controller-exchange-cipherd", ReadOnly: true},
			}}},
		Volumes: []corev1.Volume{
			{Name: "fixture", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "controller-exchange-broker"}}}},
			{Name: "binary", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/controller-exchange-cipherd", Type: new(corev1.HostPathFile)}}},
		},
	}}
	// The pod stays after the test: the script saves its log and description, then deletes the
	// namespace with it.
	if _, err := r.kube.CoreV1().Pods(controllerExchangeNamespace).Create(t.Context(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	r.await("broker-health", func() bool {
		res, err := http.Get(r.broker + "/healthz")
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	// The broker serves its health while it cannot read the issuer's discovery document or key
	// set. A token login of the daemon's own enrollment token with no request object answers 503
	// ISSUER_UNAVAILABLE while the broker cannot check the token, and 400 REQUEST_INVALID only once
	// the token verified; it writes nothing.
	enrollment, err := os.ReadFile(r.registrar)
	if err != nil {
		t.Fatal(err)
	}
	login, _ := json.Marshal(map[string]string{"token": string(enrollment), "request": "no request object"})
	r.await("broker-verifies-kind-token", func() bool {
		res, err := http.Post(r.broker+"/v1/launcher-credentials/token", "application/json", bytes.NewReader(login))
		if err != nil {
			return false
		}
		defer res.Body.Close()
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(res.Body).Decode(&refusal)
		if res.StatusCode == http.StatusServiceUnavailable {
			return false
		}
		if res.StatusCode != http.StatusBadRequest || refusal.Code != "REQUEST_INVALID" {
			t.Fatalf("FAIL broker-verifies-kind-token: the broker answered the daemon's kind token %d %s, not the REQUEST_INVALID of a token it verified", res.StatusCode, refusal.Code)
		}
		return true
	})
	fmt.Printf("   real broker verified a token of kind issuer %s against its JWKS %s\n", issuer.Issuer, issuer.JWKS)
}

func (r *controllerExchangeRun) observeDaemon(res *http.Response) error {
	if res.Request.URL.Path != "/api/v1/whoami" || !strings.HasPrefix(res.Request.Header.Get("User-Agent"), "legion-daemon/") || res.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	res.Body = io.NopCloser(bytes.NewReader(body))
	var who controllerExchangeIdentity
	if json.Unmarshal(body, &who) == nil {
		r.mu.Lock()
		if r.daemonIdentity == nil {
			r.daemonIdentity = &who
		}
		r.mu.Unlock()
	}
	return nil
}

func (r *controllerExchangeRun) call(method, path string, body, into any) {
	r.t.Helper()
	var input io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		input = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.dispatch.base+path, input)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("X-Dispatch-User", controllerExchangeOwner)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		r.t.Fatalf("fixture setup %s %s answered %d", method, path, res.StatusCode)
	}
	if into != nil && json.NewDecoder(res.Body).Decode(into) != nil {
		r.t.Fatal("fixture setup returned invalid JSON")
	}
}

type controllerExchangeLeg struct {
	cfg                      config.Config
	file                     map[string]any
	d                        *daemon
	issue                    string
	controller, worker       claim.Token
	dsn, state               string
	apiSocket, streamSocket  *os.File
	apiPort, streamPort      int
	minController, minWorker uint64
}

func (r *controllerExchangeRun) leg(t *testing.T, c controllerExchangeConfiguration, keep **controllerExchangeLeg) controllerExchangeObservation {
	t.Helper()
	fmt.Printf("== configuration-%d\n", c.number)
	r.renewTokens()
	var l *controllerExchangeLeg
	if c.resumes {
		l = *keep
	} else {
		l = &controllerExchangeLeg{dsn: testdb.PlainDatabase(t, fmt.Sprintf("controller_exchange_%d", c.number)), state: filepath.Join(r.work, fmt.Sprintf("state-%d", c.number))}
	}
	l.file = r.file(l, c)
	l.cfg = loadRoleProfileConfig(t, r.write(l.file, fmt.Sprintf("configuration-%d", c.number)))
	project, _ := claim.ProjectToken(controllerExchangeProject)
	l.controller = claim.ControllerToken(project)
	if l.issue == "" {
		var created struct {
			Key string `json:"key"`
		}
		r.call(http.MethodPost, "/api/v1/issues", map[string]any{"project": controllerExchangeProject, "title": fmt.Sprintf("Controller exchange configuration %d", c.number)}, &created)
		l.issue = created.Key
		var err error
		l.worker, err = claim.NewToken(project, l.issue, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
	}
	r.tools.apply(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: sandbox.ProvidersSecretName(project), Namespace: controllerExchangeNamespace}, Data: map[string][]byte{"SESSION_DSN": []byte(os.Getenv("LEGION_E2E_SESSION_DSN"))}})
	r.mu.Lock()
	r.daemonIdentity = nil
	r.mu.Unlock()
	environ := append(os.Environ(), "AGENT_SECRETS_URL="+r.broker, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE="+r.subject,
		"CONTROLLER_EXCHANGE_CONTROL_TOKEN_FILE="+r.controlSubject)
	log := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(r.evidence, fmt.Sprintf("daemon-%d.log", c.number))), nil))
	l.d = startDaemonLoggingFor(t, t, l.cfg, overrides{listen: upgradeSocketListen(l.apiSocket, l.apiPort), streamListen: upgradeSocketListen(l.streamSocket, l.streamPort), workflowTokens: roleProfileTokens{&workflowTokenRecorder{}},
		githubAPI: r.origin.serveGitHub(r.evidence), environ: environ, controllerTicks: make(chan time.Time)}, log)
	defer l.d.stop()
	l.d.client.Timeout = 15 * time.Minute
	if c.resumes {
		r.operator(l, l.controller, "resume", nil)
		r.operator(l, l.worker, "resume", nil)
		r.operator(l, l.controller, "deliver", api.DeliverRequest{Task: "Read the unchanged global-broker identity."})
		r.operator(l, l.worker, "deliver", api.DeliverRequest{Task: "Read the unchanged global-broker identity."})
	} else {
		r.openTree(l, project)
		status, _ := l.d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: l.issue, Issue: l.issue, Role: claim.RoleTester, Task: "Read the Dispatch credential identity."}, true)
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("normal issue-role launch answered %d", status)
		}
		r.await("controller-claim", func() bool { return r.listed(l, l.controller) != nil })
		r.operator(l, l.controller, "deliver", api.DeliverRequest{Task: "Read the Dispatch credential identity."})
	}
	controller := r.agent(l, l.controller, "controller", l.minController)
	worker := r.agent(l, l.worker, "tester", l.minWorker)
	l.minController, l.minWorker = controller.Generation, worker.Generation
	observation := controllerExchangeObservation{Configuration: c.number, Controller: controller.Identity, Issue: worker.Identity,
		ControllerSession: controller.Session, IssueSession: worker.Session, ControllerPod: r.pod(l, l.controller), IssuePod: r.pod(l, l.worker)}
	r.mu.Lock()
	if r.daemonIdentity != nil {
		observation.Daemon = *r.daemonIdentity
	}
	r.mu.Unlock()
	if observation.Daemon.Kind == "" {
		t.Fatal("FAIL daemon-observation: no credential from an actual daemon request was observed")
	}
	r.projections(observation.ControllerPod, true, c)
	r.projections(observation.IssuePod, false, c)
	if !c.controllerOnly && !c.globalBroker {
		for _, who := range []controllerExchangeIdentity{observation.Controller, observation.Issue, observation.Daemon} {
			if !controllerExchangeShared(who) {
				t.Fatal("FAIL shared-credential: a flags-off caller does not present the configured shared credential")
			}
		}
	}
	if c.controllerOnly && !c.globalBroker {
		r.ownSession("controller-own-session", observation.Controller, controller.Session)
		if !controllerExchangeShared(observation.Issue) {
			t.Fatal("FAIL issue-identity-preserved: configuration 3 moved the issue role")
		}
		first := controller.Session
		r.suspend(l, l.controller)
		r.operator(l, l.controller, "resume", nil)
		r.operator(l, l.controller, "deliver", api.DeliverRequest{Task: "Read the Dispatch credential after resume."})
		resumed := r.agent(l, l.controller, "controller", controller.Generation)
		if resumed.Session != first {
			t.Fatal("FAIL controller-resume: resume changed the actual session")
		}
		r.ownSession("controller-resume", resumed.Identity, resumed.Session)
		observation.Resumed = &resumed.Identity
		r.suspend(l, l.controller)
		r.operator(l, l.controller, "forget-session", api.ForgetSessionRequest{Session: resumed.Session})
		r.operator(l, l.controller, "resume", nil)
		r.operator(l, l.controller, "deliver", api.DeliverRequest{Task: "Read the Dispatch credential after fresh replacement."})
		fresh := r.agent(l, l.controller, "controller", resumed.Generation)
		if fresh.Session == first {
			t.Fatal("FAIL controller-replacement: replacement kept the old actual session")
		}
		r.ownSession("controller-replacement", fresh.Identity, fresh.Session)
		observation.Replacement = &fresh.Identity
	}
	if c.globalBroker {
		r.ownSession("global-controller", observation.Controller, controller.Session)
		r.ownSession("global-issue", observation.Issue, worker.Session)
		if observation.Daemon.Session == nil || *observation.Daemon.Session != "legion-daemon:"+controllerExchangeProject {
			t.Fatal("FAIL global-daemon: daemon session is not its configured broker session")
		}
	}
	if keep != nil {
		r.suspend(l, l.controller)
		r.suspend(l, l.worker)
		*keep = l
	} else {
		defer func() {
			l.d.stop()
			rc, err := kubeClient(*l.cfg.Runtime.Kubernetes)
			if err != nil {
				t.Fatal(err)
			}
			client, err := dynamic.NewForConfig(rc)
			if err != nil {
				t.Fatal(err)
			}
			sandboxes := client.Resource(controllerSweepLiveSandboxes).Namespace(controllerExchangeNamespace)
			if err := sandboxes.DeleteCollection(context.Background(), metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: "legion.dev/project=" + project}); err != nil {
				t.Fatal(err)
			}
			r.await("configuration-cleanup", func() bool {
				left, err := sandboxes.List(t.Context(), metav1.ListOptions{LabelSelector: "legion.dev/project=" + project})
				pods, podErr := r.kube.CoreV1().Pods(controllerExchangeNamespace).List(t.Context(), metav1.ListOptions{LabelSelector: "legion.dev/project=" + project})
				volumes, volumeErr := r.kube.CoreV1().PersistentVolumeClaims(controllerExchangeNamespace).List(t.Context(), metav1.ListOptions{})
				return err == nil && podErr == nil && volumeErr == nil && len(left.Items) == 0 && len(pods.Items) == 0 && len(volumes.Items) == 0
			})
		}()
	}
	fmt.Printf("ok configuration-%d\n", c.number)
	return observation
}

// openTree opens the leg's tree under the workflow's authority, as admission opens a root's tree:
// the operator's spawn opens a lifecycle only for a tree's architect, and binds every other role's
// work to the lifecycle its tree has. A leg that resumes keeps the one the leg before it opened.
func (r *controllerExchangeRun) openTree(l *controllerExchangeLeg, project string) {
	r.t.Helper()
	st, err := store.Open(context.Background(), l.dsn)
	if err != nil {
		r.t.Fatalf("open the configuration's store: %v", err)
	}
	defer st.Close()
	if _, err := st.OpenTreeLifecycle(context.Background(), project, l.issue, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", l.issue, err)
	}
}

func (r *controllerExchangeRun) file(l *controllerExchangeLeg, c controllerExchangeConfiguration) map[string]any {
	t := r.t
	if l.apiSocket == nil {
		ports := &upgradeRun{t: t, bind: "0.0.0.0"}
		l.apiSocket, l.apiPort = ports.holdSocket()
		l.streamSocket, l.streamPort = ports.holdSocket()
	}
	apiPort, streamPort := l.apiPort, l.streamPort
	secret := func(name, value string) string {
		path := filepath.Join(r.work, name)
		writeProofFile(t, path, value)
		return path
	}
	pod := kindRoutePod("controller-exchange-route", "controller-exchange-route")
	pod["service_account"], pod["controller_service_account"] = controllerExchangeIssueAccount, controllerExchangeAccount
	env := pod["env"].(map[string]string)
	env["SSL_CERT_FILE"], env["NODE_EXTRA_CA_CERTS"] = "/etc/controller-exchange-ca/ca.pem", "/etc/controller-exchange-ca/ca.pem"
	pod["volume_mounts"] = append(pod["volume_mounts"].([]any), map[string]string{"volume": "controller-exchange-ca", "mount_path": "/etc/controller-exchange-ca"})
	pod["volumes"] = append(pod["volumes"].([]any), map[string]any{"name": "controller-exchange-ca", "config_map": map[string]any{"name": "controller-exchange-route", "items": []any{map[string]string{"key": "ca.pem", "path": "ca.pem"}}}})
	secrets := map[string]any{"url": r.broker, "token_file": r.registrar, "audience": controllerExchangeEnrollment}
	if c.audience {
		secrets["exchange_audience"] = controllerExchangeAudience
	}
	file := map[string]any{
		"project": controllerExchangeProject, "controller": "daemon", "port": apiPort, "bind": "0.0.0.0", "advertise_host": r.host, "worker_stream_port": streamPort,
		"postgres_dsn": l.dsn, "state_dir": l.state, "daemon_url": "http://" + net.JoinHostPort(r.host, strconv.Itoa(apiPort)),
		"envoy_url": r.tools.listener, "envoy_token_file": secret("envoy-token", r.tools.envoyToken), "operator_token_file": secret("operator-token", testOperatorToken),
		"dispatch_url": r.front, "nats_urls": []string{r.tools.natsURL}, "worker_wakes_per_minute": 0, "worker_boot_timeout_seconds": 600,
		"git_base_url": r.origin.base, "git_ca_file": r.origin.caFile, "projects": map[string]any{controllerExchangeProject: map[string]any{}},
		"github_apps": map[string]any{"implement": map[string]string{"app_id": "1", "private_key": "implement-test-key"}, "review": map[string]string{"app_id": "2", "private_key": "review-test-key"}},
		"runtime": map[string]any{"kubernetes": map[string]any{"namespace": controllerExchangeNamespace, "image": os.Getenv("LEGION_E2E_IMAGE"),
			"storage_class": "standard", "kubeconfig": os.Getenv("LEGION_E2E_KUBECONFIG"), "context": os.Getenv("LEGION_E2E_KUBE_CONTEXT"),
			"session_store": "postgres", "session_dsn_secret": "SESSION_DSN", "resources": map[string]any{"issue": kindSmallResources, "controller": kindSmallResources}, "pod": pod, "agent_secrets": secrets}},
	}
	if c.globalBroker {
		file["dispatch_token_broker"] = true
	} else {
		file["dispatch_token_file"] = secret("dispatch-token", r.dispatch.token)
	}
	if c.controllerOnly {
		file["controller_only_exchange"] = true
	}
	return file
}

func (r *controllerExchangeRun) write(file map[string]any, name string) string {
	encoded, err := yaml.Marshal(file)
	if err != nil {
		r.t.Fatal(err)
	}
	path := filepath.Join(r.work, name+".yaml")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

func (r *controllerExchangeRun) loadRefusals(c controllerExchangeConfiguration) {
	for _, missing := range []string{"controller_service_account", "exchange_audience"} {
		file := r.file(&controllerExchangeLeg{dsn: os.Getenv("LEGION_TEST_PG_DSN"), state: filepath.Join(r.work, "invalid")}, c)
		k := file["runtime"].(map[string]any)["kubernetes"].(map[string]any)
		if missing == "controller_service_account" {
			delete(k["pod"].(map[string]any), missing)
		} else {
			delete(k["agent_secrets"].(map[string]any), missing)
		}
		_, err := config.LoadForValidation(r.write(file, "missing-"+missing), nil)
		if err == nil || !strings.Contains(err.Error(), "controller_only_exchange") || !strings.Contains(err.Error(), missing) {
			r.t.Fatalf("FAIL load-refusal-%s: config must be refused naming both keys", missing)
		}
		fmt.Println("ok load-refusal-" + missing)
	}
}

func (r *controllerExchangeRun) operator(l *controllerExchangeLeg, token claim.Token, action string, body any) {
	r.t.Helper()
	status, _ := l.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, body, true)
	if status != http.StatusOK && status != http.StatusAccepted && status != http.StatusCreated {
		r.t.Fatalf("operator %s of %s answered %d", action, token, status)
	}
}

func (r *controllerExchangeRun) listed(l *controllerExchangeLeg, token claim.Token) map[string]any {
	status, body := l.d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	if status != http.StatusOK {
		return nil
	}
	var list struct {
		Claims []map[string]any `json:"claims"`
	}
	if json.Unmarshal(body, &list) != nil {
		return nil
	}
	for _, c := range list.Claims {
		if c["token"] == string(token) {
			return c
		}
	}
	return nil
}

func (r *controllerExchangeRun) suspend(l *controllerExchangeLeg, token claim.Token) {
	r.operator(l, token, "suspend", nil)
	r.await("claim-suspended", func() bool { return r.listed(l, token)["state"] == "suspended" })
}

func (r *controllerExchangeRun) agent(l *controllerExchangeLeg, token claim.Token, role string, after uint64) controllerExchangeAgent {
	var result controllerExchangeAgent
	r.await("actual-agent-identity-"+role, func() bool {
		session, _ := r.listed(l, token)["session"].(string)
		r.model.mu.Lock()
		defer r.model.mu.Unlock()
		for _, observed := range r.model.observed {
			if observed.Role == role && observed.Session == session && observed.Generation > after {
				result = observed
				return true
			}
		}
		return false
	})
	return result
}

func (r *controllerExchangeRun) pod(l *controllerExchangeLeg, token claim.Token) controllerExchangePod {
	var result controllerExchangePod
	selector := "legion.dev/project=" + strings.ToLower(controllerExchangeProject) + ",legion.dev/role=controller"
	if token == l.worker {
		selector = "legion.dev/issue=" + l.issue
	}
	r.await("actual-pod", func() bool {
		pods, err := r.kube.CoreV1().Pods(controllerExchangeNamespace).List(r.t.Context(), metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return false
		}
		for _, pod := range pods.Items {
			if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
				continue
			}
			result = controllerExchangePod{Name: pod.Name, UID: string(pod.UID), Account: pod.Spec.ServiceAccountName}
			for _, volume := range pod.Spec.Volumes {
				if volume.Projected != nil {
					for _, source := range volume.Projected.Sources {
						if p := source.ServiceAccountToken; p != nil {
							expiry := int64(0)
							if p.ExpirationSeconds != nil {
								expiry = *p.ExpirationSeconds
							}
							result.Projections = append(result.Projections, controllerExchangeProjection{Volume: volume.Name, Audience: p.Audience, Path: p.Path, Expiry: expiry})
						}
					}
				}
			}
			slices.SortFunc(result.Projections, func(a, b controllerExchangeProjection) int {
				return strings.Compare(a.Volume+"/"+a.Audience, b.Volume+"/"+b.Audience)
			})
			return true
		}
		return false
	})
	return result
}

func (r *controllerExchangeRun) projections(pod controllerExchangePod, controller bool, c controllerExchangeConfiguration) {
	enrollment, exchange := 0, 0
	for _, p := range pod.Projections {
		if p.Audience == controllerExchangeEnrollment {
			enrollment++
		}
		if p.Audience == controllerExchangeAudience {
			exchange++
		}
	}
	if enrollment != 1 {
		r.t.Fatal("FAIL enrollment-preserved: actual pod lacks its enrollment projection")
	}
	want := 0
	if c.audience && (controller || !c.controllerOnly || c.globalBroker) {
		want = 1
	}
	if exchange != want {
		r.t.Fatalf("FAIL projection-selection: configuration %d controller=%t has %d A projections, want %d", c.number, controller, exchange, want)
	}
	account := controllerExchangeIssueAccount
	if controller {
		account = controllerExchangeAccount
	}
	if pod.Account != account {
		r.t.Fatalf("FAIL pod-account: actual account %s, want %s", pod.Account, account)
	}
}

func controllerExchangeShared(who controllerExchangeIdentity) bool {
	return who.Kind == "agent" && who.Owner == nil && who.Service == nil && who.Session == nil && who.Project == nil && who.ProjectScope == nil && len(who.Scopes) == 0
}

func (r *controllerExchangeRun) ownSession(check string, who controllerExchangeIdentity, actual string) {
	if who.Kind != "agent" || who.Session == nil || *who.Session != actual || who.Owner == nil || *who.Owner != controllerExchangeOwner || who.Service != nil || who.Project == nil || *who.Project != controllerExchangeProject || who.ProjectScope == nil || *who.ProjectScope != "named" {
		r.t.Fatalf("FAIL %s: broker credential does not prove the controller/role's actual session and configured identity", check)
	}
	fmt.Println("ok " + check)
}

func (r *controllerExchangeRun) await(check string, ready func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(12 * time.Minute)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	r.t.Fatalf("FAIL %s: required live behavior was not observed", check)
}

func (r *controllerExchangeRun) report() {
	encoded, err := json.MarshalIndent(r.observations, "", "  ")
	if err == nil {
		_ = os.WriteFile(filepath.Join(r.evidence, "observations.json"), append(encoded, '\n'), 0o644)
	}
}

type controllerExchangeAgent struct {
	Role       string
	Session    string
	Generation uint64
	Identity   controllerExchangeIdentity
}

type controllerExchangeModel struct {
	t        *testing.T
	mu       sync.Mutex
	observed []controllerExchangeAgent
}

func (m *controllerExchangeModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000,"data":[]}`)
		return
	}
	var input roleProfileMessages
	if json.NewDecoder(req.Body).Decode(&input) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	results := lastToolResults(input)
	if len(results) > 0 {
		for _, output := range results {
			text := output
			start := strings.Index(text, "CONTROLLER_EXCHANGE_BEGIN ")
			end := strings.Index(text, "CONTROLLER_EXCHANGE_END")
			if start < 0 || end <= start {
				continue
			}
			lines := strings.SplitN(text[start:end], "\n", 2)
			var role, session string
			var generation uint64
			if len(lines) != 2 {
				continue
			}
			if _, err := fmt.Sscanf(lines[0], "CONTROLLER_EXCHANGE_BEGIN %s %s %d", &role, &session, &generation); err != nil {
				continue
			}
			var who controllerExchangeIdentity
			body := lines[1]
			if i := strings.Index(body, "{"); i >= 0 {
				body = body[i:]
			}
			if json.NewDecoder(strings.NewReader(body)).Decode(&who) != nil {
				continue
			}
			m.mu.Lock()
			m.observed = append(m.observed, controllerExchangeAgent{Role: role, Session: session, Generation: generation, Identity: who})
			m.mu.Unlock()
		}
		streamAnthropicBlocks(w, input.Model, "end_turn", anthropicText("Identity read complete."))
		return
	}
	hasBash := false
	for _, raw := range input.Tools {
		var tool roleProfileTool
		if json.Unmarshal(raw, &tool) == nil && tool.Name == "bash" {
			hasBash = true
		}
	}
	if !hasBash {
		streamAnthropicBlocks(w, input.Model, "end_turn", anthropicText("Proceed with the identity read."))
		return
	}
	command := `printf 'CONTROLLER_EXCHANGE_BEGIN %s %s %s\n' "$LEGION_ROLE" "$DISPATCH_SESSION_ID" "$LEGION_GENERATION"; dispatch api --path /api/v1/whoami; printf '\nCONTROLLER_EXCHANGE_END\n'`
	streamAnthropicBlocks(w, input.Model, "tool_use", anthropicToolUse(standinResponseID(), "bash", map[string]any{"command": command, "timeout": 120}))
}

// cipherServingDatabase readies admin's database for a broker that serves no migration and signs in
// only as the restricted cipher_serving role, as packages/dispatch/e2e/run-broker.sh does: the
// broker's own rights inventory (database-rights), this checkout's
// bootstrap-cipher-roles-fixture.sh for a migration LOGIN and a serving LOGIN, then the broker's
// explicit migrate under the migration LOGIN. It answers the serving LOGIN's URL; a cleanup removes
// the two LOGINs. The broker reads that URL with BROKER_DATABASE_SERVING_ROLE=cipher_serving.
// broker_boot_recovery_infra_live_test.go uses it too; it lives here because controller-exchange.sh
// copies this file alone into the merge base's tree.
func cipherServingDatabase(t *testing.T, broker, admin string) string {
	t.Helper()
	root := os.Getenv("LEGION_E2E_REPO_ROOT")
	if root == "" {
		t.Fatal("setup: LEGION_E2E_REPO_ROOT is unset; the broker's database roles come from its checkout's bootstrap-cipher-roles-fixture.sh")
	}
	scripts := filepath.Join(root, "packages", "envoy", "scripts")
	dir := t.TempDir()
	capabilities := filepath.Join(dir, "capabilities")
	if err := os.Mkdir(capabilities, 0o700); err != nil {
		t.Fatal(err)
	}
	rights, err := exec.Command(broker, "database-rights").Output()
	if err != nil {
		t.Fatalf("setup: the broker's database-rights: %v", err)
	}
	inventory := filepath.Join(dir, "rights.json")
	if err := os.WriteFile(inventory, rights, 0o600); err != nil {
		t.Fatal(err)
	}
	adminEnv := append(os.Environ(), "CIPHER_FIXTURE_ADMIN_URL="+admin)
	bootstrap := exec.Command("bash", filepath.Join(scripts, "bootstrap-cipher-roles-fixture.sh"),
		"--admin-dsn-env", "CIPHER_FIXTURE_ADMIN_URL", "--inventory", inventory, "--out", capabilities)
	bootstrap.Env = adminEnv
	if output, err := bootstrap.CombinedOutput(); err != nil {
		t.Fatalf("setup: bootstrap the broker's database roles: %v\n%s", err, output)
	}
	t.Cleanup(func() {
		cleanup := exec.Command("bash", "-c", `. "$1/lib/pg-url.sh" && pg_url_run "$CIPHER_FIXTURE_ADMIN_URL" psql -X -q -v ON_ERROR_STOP=1 -f "$2"`,
			"cipher-roles-cleanup", scripts, filepath.Join(capabilities, "cleanup.sql"))
		cleanup.Env = adminEnv
		if output, err := cleanup.CombinedOutput(); err != nil {
			t.Errorf("remove the broker's database LOGINs: %v\n%s", err, output)
		}
	})
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(capabilities, name))
		if err != nil {
			t.Fatalf("setup: read the bootstrap's %s: %v", name, err)
		}
		return strings.TrimSpace(string(data))
	}
	migrate := exec.Command(broker, "migrate")
	migrate.Env = append(os.Environ(), "BROKER_DATABASE_URL="+read("migration-url"))
	if output, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("setup: the broker's explicit migrate: %v\n%s", err, output)
	}
	return read("serving-url")
}
