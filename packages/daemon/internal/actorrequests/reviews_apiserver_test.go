//go:build actorjobs

package actorrequests

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	authz "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const (
	envtestArchiveURL    = "https://github.com/kubernetes-sigs/controller-tools/releases/download/envtest-v1.38.0/envtest-v1.38.0-linux-amd64.tar.gz"
	envtestArchiveSHA256 = "57426dac293d676c3c9f27855f7363f3bb6dbde1ba609faba65219d7154756e8"
	renderedActorRoles   = "testdata/agent-infra-actor-roles.yaml"
	apiserverDaemonUser  = "legion-daemon"
)

// v-actor-operators-daemon, against a real kube-apiserver (envtest v1.38.0, with etcd) with RBAC on
// and static bearer tokens: the Roles and RoleBindings that agent-infra's prod render gives the
// actor owner's cluster for actors.authorization.theorem.dev (testdata/agent-infra-actor-roles.yaml)
// are applied with their atespace names replaced by one disposable atespace, the daemon's own, and
// the route is Handler(KubernetesCaller(the API server's TokenReviews and SubjectAccessReviews)).
// The API server's answer to each review is read off the daemon's own client. For the daemon's actor
// in its own atespace, dev-box@theorem-agent-infra's suspend and rescue are admitted and served, and
// its resume, reach-resume, move and return are refused and not served; each of the six makes both
// reviews (the op on sessions, operate on operators) with the actor's atespace. dev-box's suspend in
// a second disposable atespace, which the Roles do not name, is refused by both reviews, and so is
// the suspend of an account that the rendered bindings do not list. A refusal row runs only after the
// admitted rows passed, so a setup that refuses everything fails.
func TestTheDaemonsReviewsPassOnlyInItsOwnAtespaceUnderTheRenderedRoles(t *testing.T) {
	t.Parallel()
	own, second := "actorjobs-own-"+randomHex(t, 4), "actorjobs-second-"+randomHex(t, 4)
	api := startKubeAPIServer(t)
	applyRenderedActorRoles(t, api.admin, own, second)

	taps := &reviewTaps{}
	daemonConfig := api.config(api.tokens[apiserverDaemonUser])
	daemonConfig.WrapTransport = func(rt http.RoundTripper) http.RoundTripper { return &reviewTap{base: rt, taps: taps} }
	daemon, err := kubernetes.NewForConfig(daemonConfig)
	if err != nil {
		t.Fatal(err)
	}
	actors := &ownAtespaceActors{atespace: own}
	handler, err := Handler(KubernetesCaller(daemon.AuthenticationV1().TokenReviews(), daemon.AuthorizationV1().SubjectAccessReviews()), actors, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	devBoxToken, strangerToken := api.tokens[devBox], api.tokens[stranger]
	rows := []apiserverRow{
		{"dev-box suspends the daemon's actor in its own atespace", devBoxToken, devBox, OpSuspend, own, http.StatusOK, []bool{true, true}},
		{"dev-box rescues the daemon's actor in its own atespace", devBoxToken, devBox, OpRescue, own, http.StatusOK, []bool{true, true}},
		{"dev-box resumes the daemon's actor in its own atespace", devBoxToken, devBox, OpResume, own, http.StatusForbidden, []bool{false, true}},
		{"dev-box reach-resumes the daemon's actor in its own atespace", devBoxToken, devBox, OpReachResume, own, http.StatusForbidden, []bool{false, true}},
		{"dev-box moves the daemon's actor in its own atespace", devBoxToken, devBox, OpMove, own, http.StatusForbidden, []bool{false, true}},
		{"dev-box returns the daemon's actor in its own atespace", devBoxToken, devBox, OpReturn, own, http.StatusForbidden, []bool{false, true}},
		{"dev-box suspends an actor in the second atespace", devBoxToken, devBox, OpSuspend, second, http.StatusForbidden, []bool{false, false}},
		{"an account the rendered Roles do not list suspends the daemon's actor", strangerToken, stranger, OpSuspend, own, http.StatusForbidden, []bool{false, false}},
		{"a token the API server does not know suspends the daemon's actor", "unknown-" + randomHex(t, 16), "", OpSuspend, own, http.StatusForbidden, nil},
	}
	for _, op := range Ops {
		if !slices.ContainsFunc(rows, func(r apiserverRow) bool { return r.op == op && r.user == devBox && r.atespace == own }) {
			t.Fatalf("no row sends dev-box's %s of the daemon's actor in its own atespace", op)
		}
	}

	admitted := false
	for _, c := range rows {
		passed := t.Run(c.name, func(t *testing.T) {
			if c.status != http.StatusOK && !admitted {
				t.Fatal("UNKNOWN: no admitted request passed before this refusal, so the refusal shows nothing")
			}
			status, body, trailer := post(t, server, c.token, Request{Op: c.op, Atespace: c.atespace, ActorUID: issueActor})
			reviews := taps.take()
			owned, served := actors.take()
			if status != c.status {
				t.Errorf("%s %s/%s = HTTP %d (%s), want %d", c.op, c.atespace, issueActor, status, strings.TrimSpace(body), c.status)
			}
			admit := c.status == http.StatusOK
			if admit && !slices.Equal(served, []Op{c.op}) || !admit && len(served) != 0 {
				t.Errorf("%s: the daemon's actors served %q, want the op served %t", c.op, served, admit)
			}
			if admit && !slices.Equal(owned, []string{c.atespace + "/" + issueActor}) || !admit && len(owned) != 0 {
				t.Errorf("%s: the daemon looked up %q, want a lookup of %s/%s only when admitted", c.op, owned, c.atespace, issueActor)
			}
			if c.status == http.StatusOK && c.op == OpRescue && (body != "archive of "+issueActor || trailer.Get(ResultTrailer) != "complete") {
				t.Errorf("rescue answered %q with trailer %q, want the archive and a complete trailer", body, trailer.Get(ResultTrailer))
			}
			checkReviews(t, c.op, c.user, c.atespace, c.allowed, reviews)
		})
		if c.status == http.StatusOK {
			if !passed {
				t.FailNow()
			}
			admitted = true
		}
	}
}

type apiserverRow struct {
	name     string
	token    string
	user     string
	op       Op
	atespace string
	status   int
	allowed  []bool
}

func checkReviews(t *testing.T, op Op, user, atespace string, allowed []bool, reviews []tappedReview) {
	t.Helper()
	want := []string{string(op) + " on " + SessionsResource, OperateVerb + " on " + OperatorsResource}
	if allowed == nil {
		want = nil
	}
	var got []string
	for i, r := range reviews {
		if r.status != http.StatusCreated {
			t.Errorf("%s: review %d was answered HTTP %d: %s", op, i, r.status, r.body)
			continue
		}
		a := r.review.Spec.ResourceAttributes
		if a == nil {
			t.Errorf("%s: review %d has no resource attributes: %s", op, i, r.body)
			continue
		}
		got = append(got, a.Verb+" on "+a.Resource)
		if a.Namespace != ControlNamespace || a.Group != Group || a.Name != atespace || r.review.Spec.User != user {
			t.Errorf("%s: the API server answered the review of %s for %q on %s %s/%s named %q, want one for %q in %s of group %s named %q",
				op, a.Verb, r.review.Spec.User, a.Resource, a.Namespace, a.Group, a.Name, user, ControlNamespace, Group, atespace)
		}
		if i < len(allowed) && (r.review.Status.Allowed != allowed[i] || r.review.Status.Denied || r.review.Status.EvaluationError != "") {
			t.Errorf("%s: the API server answered the review of %s on %s allowed %t (%q, error %q), want allowed %t",
				op, a.Verb, a.Resource, r.review.Status.Allowed, r.review.Status.Reason, r.review.Status.EvaluationError, allowed[i])
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s made the reviews %q, want %q", op, got, want)
	}
}

type ownAtespaceActors struct {
	atespace string
	mu       sync.Mutex
	owned    []string
	served   []Op
}

func (a *ownAtespaceActors) Owned(_ context.Context, atespace, uid string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.owned = append(a.owned, atespace+"/"+uid)
	if atespace == a.atespace && uid == issueActor {
		return nil
	}
	return fmt.Errorf("actor %s/%s: %w", atespace, uid, ErrNotOwned)
}

func (a *ownAtespaceActors) Serve(_ context.Context, op Op, atespace, uid string, _ json.RawMessage) (any, error) {
	a.mu.Lock()
	a.served = append(a.served, op)
	a.mu.Unlock()
	if op == OpRescue {
		return StreamResult(func(w io.Writer) error {
			_, err := io.WriteString(w, "archive of "+uid)
			return err
		}), nil
	}
	return map[string]string{"op": string(op), "actor": atespace + "/" + uid}, nil
}

func (a *ownAtespaceActors) take() ([]string, []Op) {
	a.mu.Lock()
	defer a.mu.Unlock()
	owned, served := a.owned, a.served
	a.owned, a.served = nil, nil
	return owned, served
}

type tappedReview struct {
	status int
	body   string
	review authz.SubjectAccessReview
}

type reviewTaps struct {
	mu      sync.Mutex
	reviews []tappedReview
}

func (r *reviewTaps) take() []tappedReview {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.reviews
	r.reviews = nil
	return out
}

type reviewTap struct {
	base http.RoundTripper
	taps *reviewTaps
}

func (r *reviewTap) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	if err != nil || !strings.HasSuffix(req.URL.Path, "/subjectaccessreviews") {
		return resp, err
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	tapped := tappedReview{status: resp.StatusCode, body: string(data)}
	if err := json.Unmarshal(data, &tapped.review); err != nil {
		tapped.status = -1
		tapped.body = fmt.Sprintf("%s (not a SubjectAccessReview: %v)", data, err)
	}
	r.taps.mu.Lock()
	r.taps.reviews = append(r.taps.reviews, tapped)
	r.taps.mu.Unlock()
	return resp, nil
}

func applyRenderedActorRoles(t *testing.T, admin kubernetes.Interface, own, second string) {
	t.Helper()
	ctx := context.Background()
	if _, err := admin.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ControlNamespace}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	reviewer := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: apiserverDaemonUser + "-reviews"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "system:auth-delegator"},
		Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: apiserverDaemonUser}},
	}
	if _, err := admin.RbacV1().ClusterRoleBindings().Create(ctx, reviewer, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(renderedActorRoles)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	decoder := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
	verbs := map[string]bool{}
	var subjects []string
	objects := 0
	for {
		var doc map[string]any
		if err := decoder.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("%s: %v", renderedActorRoles, err)
		}
		if doc == nil {
			continue
		}
		objects++
		kind, _ := doc["kind"].(string)
		switch kind {
		case "Role":
			var role rbacv1.Role
			strictRBAC(t, doc, &role)
			if role.Namespace != ControlNamespace {
				t.Fatalf("%s: the Role %s is in %q, want %s", renderedActorRoles, role.Name, role.Namespace, ControlNamespace)
			}
			for i, rule := range role.Rules {
				if !slices.Contains(rule.APIGroups, Group) {
					continue
				}
				for _, resource := range rule.Resources {
					for _, verb := range rule.Verbs {
						verbs[verb+" on "+resource] = true
					}
				}
				if len(rule.ResourceNames) == 0 {
					continue
				}
				if slices.Contains(rule.ResourceNames, own) || slices.Contains(rule.ResourceNames, second) {
					t.Fatalf("the rendered Role %s already names %s or %s", role.Name, own, second)
				}
				t.Logf("the rendered Role %s grants %v on %v for %d atespaces; applied for %s alone", role.Name, rule.Verbs, rule.Resources, len(rule.ResourceNames), own)
				role.Rules[i].ResourceNames = []string{own}
			}
			if _, err := admin.RbacV1().Roles(role.Namespace).Create(ctx, &role, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		case "RoleBinding":
			var binding rbacv1.RoleBinding
			strictRBAC(t, doc, &binding)
			for _, s := range binding.Subjects {
				subjects = append(subjects, s.Kind+"/"+s.Name)
			}
			if _, err := admin.RbacV1().RoleBindings(binding.Namespace).Create(ctx, &binding, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("%s holds a %q; this test applies Roles and RoleBindings", renderedActorRoles, kind)
		}
	}
	for _, want := range []string{"operate on operators", "suspend on sessions", "rescue on sessions"} {
		if !verbs[want] {
			t.Fatalf("%s: no rendered Role grants %s on %s (it grants %v)", renderedActorRoles, want, Group, verbs)
		}
	}
	if !slices.Contains(subjects, rbacv1.UserKind+"/"+devBox) || slices.Contains(subjects, rbacv1.UserKind+"/"+stranger) {
		t.Fatalf("%s: the rendered bindings name %v, want the User %s and not %s", renderedActorRoles, subjects, devBox, stranger)
	}
	t.Logf("applied %d rendered objects from %s", objects, renderedActorRoles)
}

func strictRBAC(t *testing.T, doc map[string]any, into any) {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		t.Fatalf("%s: %s: %v", renderedActorRoles, data, err)
	}
}

type kubeAPIServer struct {
	url    string
	ca     []byte
	tokens map[string]string
	admin  kubernetes.Interface
}

func (k *kubeAPIServer) config(token string) *rest.Config {
	return &rest.Config{
		Host:               k.url,
		BearerToken:        token,
		TLSClientConfig:    rest.TLSClientConfig{CAData: k.ca},
		ContentType:        "application/json",
		AcceptContentTypes: "application/json",
		Timeout:            30 * time.Second,
	}
}

func startKubeAPIServer(t *testing.T) *kubeAPIServer {
	t.Helper()
	bin := envtestBinaries(t)
	dir := t.TempDir()

	etcdPort, etcdPeerPort := freeLocalPort(t), freeLocalPort(t)
	etcdURL := "http://127.0.0.1:" + strconv.Itoa(etcdPort)
	etcd := startLogged(t, dir, filepath.Join(bin, "etcd"),
		"--data-dir="+filepath.Join(dir, "etcd"),
		"--listen-client-urls="+etcdURL, "--advertise-client-urls="+etcdURL,
		"--listen-peer-urls=http://127.0.0.1:"+strconv.Itoa(etcdPeerPort),
		"--initial-advertise-peer-urls=http://127.0.0.1:"+strconv.Itoa(etcdPeerPort),
		"--initial-cluster=default=http://127.0.0.1:"+strconv.Itoa(etcdPeerPort),
		"--unsafe-no-fsync=true")
	waitFor(t, etcd, "etcd", func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, etcdURL+"/health", nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"health":"true"`)) {
			return fmt.Errorf("etcd health: HTTP %d %s", resp.StatusCode, body)
		}
		return nil
	})

	caPEM := writeServingCert(t, dir)
	saKey := writeECKey(t, filepath.Join(dir, "service-accounts.pem"))
	tokens := map[string]string{}
	var tokenFile strings.Builder
	for _, u := range []struct{ user, groups string }{
		{"actorjobs-admin", "system:masters"}, {apiserverDaemonUser, ""}, {devBox, ""}, {stranger, ""},
	} {
		tokens[u.user] = randomHex(t, 24)
		fmt.Fprintf(&tokenFile, "%s,%s,%s", tokens[u.user], u.user, "uid-"+randomHex(t, 8))
		if u.groups != "" {
			fmt.Fprintf(&tokenFile, ",%q", u.groups)
		}
		tokenFile.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "tokens.csv"), []byte(tokenFile.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	port := freeLocalPort(t)
	apiserver := startLogged(t, dir, filepath.Join(bin, "kube-apiserver"),
		"--etcd-servers="+etcdURL,
		"--bind-address=127.0.0.1", "--advertise-address=127.0.0.1", "--secure-port="+strconv.Itoa(port),
		"--cert-dir="+filepath.Join(dir, "certs"),
		"--tls-cert-file="+filepath.Join(dir, "serving.crt"), "--tls-private-key-file="+filepath.Join(dir, "serving.key"),
		"--authorization-mode=RBAC",
		"--token-auth-file="+filepath.Join(dir, "tokens.csv"),
		"--service-account-issuer=https://kubernetes.default.svc",
		"--service-account-key-file="+saKey, "--service-account-signing-key-file="+saKey,
		"--service-cluster-ip-range=10.0.0.0/24",
		"--disable-admission-plugins=ServiceAccount",
		"--allow-privileged=true")

	k := &kubeAPIServer{url: "https://127.0.0.1:" + strconv.Itoa(port), ca: caPEM, tokens: tokens}
	admin, err := kubernetes.NewForConfig(k.config(tokens["actorjobs-admin"]))
	if err != nil {
		t.Fatal(err)
	}
	k.admin = admin
	waitFor(t, apiserver, "kube-apiserver", func(ctx context.Context) error {
		body, err := admin.Discovery().RESTClient().Get().AbsPath("/readyz").Do(ctx).Raw()
		if err != nil {
			return err
		}
		if string(body) != "ok" {
			return fmt.Errorf("readyz: %s", body)
		}
		return nil
	})
	return k
}

type loggedProcess struct {
	name string
	log  string
	done chan error
}

func startLogged(t *testing.T, dir, path string, args ...string) *loggedProcess {
	t.Helper()
	name := filepath.Base(path)
	log, err := os.Create(filepath.Join(dir, name+".log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatalf("start %s: %v", name, err)
	}
	p := &loggedProcess{name: name, log: log.Name(), done: make(chan error, 1)}
	go func() {
		p.done <- cmd.Wait()
		log.Close()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-p.done:
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			<-p.done
		}
		if t.Failed() {
			t.Logf("the end of %s's log:\n%s", name, logTail(p.log, 6000))
		}
	})
	return p
}

func waitFor(t *testing.T, p *loggedProcess, what string, ready func(context.Context) error) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	var last error
	for time.Now().Before(deadline) {
		select {
		case err := <-p.done:
			p.done <- err
			t.Fatalf("%s exited before it was ready (%v); the end of its log:\n%s", what, err, logTail(p.log, 6000))
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		last = ready(ctx)
		cancel()
		if last == nil {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%s was not ready in 3 minutes: %v; the end of its log:\n%s", what, last, logTail(p.log, 6000))
}

func logTail(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	if len(data) > n {
		data = data[len(data)-n:]
	}
	return string(data)
}

func envtestBinaries(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Fatalf("the pinned envtest archive is linux/amd64, and this is %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	cache = filepath.Join(cache, "legion-actorjobs")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(cache, "envtest-"+envtestArchiveSHA256+".tar.gz")
	data, err := os.ReadFile(archive)
	if err != nil || sha256Hex(data) != envtestArchiveSHA256 {
		data = downloadEnvtest(t)
		tmp, err := os.CreateTemp(cache, "envtest-*.tar.gz")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tmp.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := tmp.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp.Name(), archive); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	wanted := map[string]bool{"etcd": false, "kube-apiserver": false}
	archiveReader := tar.NewReader(gz)
	for {
		header, err := archiveReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(header.Name)
		if _, ok := wanted[name]; !ok || header.Typeflag != tar.TypeReg || header.Name != "controller-tools/envtest/"+name {
			continue
		}
		out, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, archiveReader); err != nil {
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		wanted[name] = true
	}
	for name, found := range wanted {
		if !found {
			t.Fatalf("the envtest archive %s holds no controller-tools/envtest/%s", envtestArchiveURL, name)
		}
	}
	return dir
}

func downloadEnvtest(t *testing.T) []byte {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Minute}
	var last error
	for range 3 {
		resp, err := client.Get(envtestArchiveURL)
		if err != nil {
			last = err
			continue
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		switch {
		case err != nil:
			last = err
		case resp.StatusCode != http.StatusOK:
			last = fmt.Errorf("HTTP %d", resp.StatusCode)
		case sha256Hex(data) != envtestArchiveSHA256:
			t.Fatalf("%s has sha256 %s, want %s", envtestArchiveURL, sha256Hex(data), envtestArchiveSHA256)
		default:
			return data
		}
	}
	t.Fatalf("download %s: %v", envtestArchiveURL, last)
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func writeECKey(t *testing.T, path string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeServingCert(t *testing.T, dir string) []byte {
	t.Helper()
	keyPath := writeECKey(t, filepath.Join(dir, "serving.key"))
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(keyPEM)
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "actorjobs-kube-apiserver"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(filepath.Join(dir, "serving.crt"), certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certPEM
}
