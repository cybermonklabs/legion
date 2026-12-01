// Package kindtest is the kind rig a Go test of the Sandbox runtime runs on: a throwaway kind
// cluster with Agent Sandbox's controller and gVisor, the worker image under test imported onto its
// node by digest from the kind job's archive (no registry: the node pulls nothing of it), the fake
// GitHub (internal/fakegithub), which the cluster's pods reach as github.com and api.github.com,
// over TLS and over plain HTTP, and the stand-ins for the public TLS hosts the pods reach beside it
// (TLSSites: the npm registry and the pods' web-search provider). Every pod runs the worker image
// unchanged: the rig's authorities reach a pod through a ConfigMap of its own (TrustConfigMap),
// which a test mounts over the files that hold a pod's trust (TrustFiles, TrustEnv) with the
// settings a deployment has, and a pod that takes no operator mount reaches the fake GitHub at
// GitHubURL. Start brings it up from the test process on an amd64 Linux host with Docker, which
// the kind job of ci.yaml is, or adopts the cluster the kind job brought up in a set-up step
// before the test process started (PreparedEnv), and tears it down when the test ends, keeping
// the cluster's state when the test failed (LogDirEnv). A rig's waits end TeardownSpare before
// the test binary's deadline (Context), so a test whose pod never comes up fails, naming what the
// pod was doing (PodState), while its cleanups and the teardown still have time to run.
//
// The cluster's pieces are scripts/e2e/lib/kind-sandbox.sh's, the one place the rig's pins are
// written; each runs in a bash of its own here. The test process reaches the cluster as the host
// does, through the API server's port on 127.0.0.1 (Kubeconfig, Context, Issuer), and the cluster's
// pods reach the test process at the kind network's gateway on this host (Gateway), which is where
// the fake GitHub listens.
//
// Every piece Start runs, every piece of the kind job's set-up it adopts, and every piece a test
// times with Measure, is logged by name with how long it took, and Report logs them together: the
// measurements a test of the rig is read for.
package kindtest

//ci:reads scripts/e2e/lib/kind-sandbox.sh Start runs each piece of the rig from it, found under RepositoryRoot
//ci:reads packages/daemon/internal/runtime/sandbox/testdata/*.yaml kind_sandbox_install_agent_sandbox applies Agent Sandbox's CRD and release manifest from there
//ci:reads packages/daemon/docker/worker.Dockerfile ServeLeakCheck reads the worker image's LEAK_CHECK_TAG pin from it, found under RepositoryRoot

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/envoy/testprereq"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/fakegithub"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The variables the kind job hands the rig. ImageArchiveEnv names the worker image under test as
// the kind job's image step writes it once (BuildKit's type=docker): an OCI layout tar with zstd
// layers, whose index.json names the image's one manifest, and beside it, at the archive's path
// with ".digest" appended (DigestFileSuffix), a file holding that manifest's digest,
// sha256:<64 hex>, on one line. Start, or the set-up whose cluster it adopts (PreparedEnv),
// imports the archive onto the node, and every pod names the image by that digest (Rig.Image).
// LogDirEnv names the directory each test's evidence goes to, which the job uploads: on every run
// the TLS stand-ins' requests and each node's containerd journal, and a failed test's cluster
// state. FetchedEnv names the directory kind_sandbox_fetch filled in a set-up step (the pinned
// kind, gVisor's release) after pulling the node image, so Start fetches nothing: the kind job
// runs its tests in a cgroup whose outbound connections reach loopback and the kind network's
// bridge alone (.github/scripts/test-fence.sh). Where it is unset, Start runs kind_sandbox_fetch
// itself, into the test's own directory. PreparedEnv names the directory of a cluster the kind
// job brought up before the test process started, beside the leg's other set-up, with gVisor,
// Agent Sandbox and the image under test on it (.github/actions/kind/cluster.sh, which says what
// it leaves there): the first Start of a process adopts it, and every other Start brings a
// cluster of its own up.
const (
	ImageArchiveEnv = "LEGION_TEST_KIND_IMAGE_ARCHIVE"
	LogDirEnv       = "LEGION_TEST_KIND_LOG_DIR"
	FetchedEnv      = "LEGION_TEST_KIND_FETCHED"
	PreparedEnv     = "LEGION_TEST_KIND_PREPARED"
	// DigestFileSuffix is what follows the archive's path in the name of the file that holds the
	// image's manifest digest: <ImageArchiveEnv>.digest.
	DigestFileSuffix = ".digest"
)

// preparedTaken says whether a Start of this process has taken the cluster PreparedEnv names: one
// test adopts it and tears it down, so every later Start brings a cluster of its own up.
var preparedTaken atomic.Bool

// ImageRepository is the name the node's containerd holds the imported worker image under, by
// digest: a registry name no registry serves, so a pull of it would be sent to kind_no_registry and
// refused, and a pod that named it by anything but the imported digest would never start.
const ImageRepository = "kind.local/legion-worker"

// GitHubURL is the github_url a rig's daemon and runtime are set to: the fake GitHub's plain-HTTP
// listener under github.com's own name, which the rig's CoreDNS answers with the fake's Service and
// its port 80, so a process of a pod that takes no operator mount and trusts no authority of the
// rig's (an issue pod's workspace-init, a repository cache pod) reaches the fake.
var GitHubURL = workspace.MustParseGitHubURL("http://github.com")

// The rig's trust: a ConfigMap of the legion namespace (Start writes it) holding, under each
// TrustFile's key, a file a test mounts over the worker image's own at the TrustFile's path, with
// a sub_path mount of TrustVolume, a volume of the ConfigMap, and the variables TrustEnv names. So
// every pod runs the worker image as the kind job built it, and reads the rig's stand-ins as the
// real services: the system store, which git, curl, Go, python3, aws, gcloud and az read, holds the
// runner's own roots followed by the fake GitHub's authority and the TLS sites'; NODE_EXTRA_CA_CERTS
// names those two for node and bun; UV_SYSTEM_CERTS has uv read the system store; and Chrome for
// Testing's managed policy names them, since Chromium reads no file of the system store. The store
// itself is replaced rather than named in SSL_CERT_FILE because `legion gh`, the credential
// helper's fork read, the leak guard and modeltoken drop SSL_CERT_FILE from their children.
const (
	TrustConfigMap = "legion-kind-trust"
	TrustVolume    = "legion-kind-trust"
	// AuthoritiesPath is where a pod reads the rig's two authorities alone, NODE_EXTRA_CA_CERTS.
	AuthoritiesPath = "/usr/local/share/legion-kind/authorities.pem"
)

// The keys of the rig's trust files in TrustConfigMap (TrustFiles), which writeTrust writes: the
// system store, the two authorities alone, and Chrome for Testing's managed policy.
const (
	trustStoreKey       = "ca-certificates.crt"
	trustAuthoritiesKey = "authorities.pem"
	trustPolicyKey      = "legion-kind.json"
)

// TrustFile is one file of the rig's trust: its key in TrustConfigMap and the path a pod mounts it
// at.
type TrustFile struct{ Key, Path string }

// TrustFiles are the files of the rig's trust, each mounted read-only over the path the worker
// image holds its own at, or at AuthoritiesPath.
var TrustFiles = []TrustFile{
	{Key: trustStoreKey, Path: "/etc/ssl/certs/ca-certificates.crt"},
	{Key: trustAuthoritiesKey, Path: AuthoritiesPath},
	{Key: trustPolicyKey, Path: "/etc/opt/chrome_for_testing/policies/managed/legion-kind.json"},
}

// TrustEnv are the variables a pod of the rig is told beside TrustFiles' mounts.
func TrustEnv() map[string]string {
	return map[string]string{"NODE_EXTRA_CA_CERTS": AuthoritiesPath, "UV_SYSTEM_CERTS": "1"}
}

// runnerTrustStore is this host's system trust store, whose roots lead the store a pod mounts, so
// every public root stays as update-ca-certificates would have left it.
const runnerTrustStore = "/etc/ssl/certs/ca-certificates.crt"

// job is the ci.yaml job that runs the kind tests and gives them what Start needs.
const job = "kind"

// Rig is one kind cluster and what a test reaches it with.
type Rig struct {
	// Name is the cluster's name, and Kubeconfig and Context reach its API server from this
	// process. Node is its one node, a container on the kind network.
	Name, Kubeconfig, Context, Node string
	// Issuer is the API server's service-account issuer, https://127.0.0.1:<its port>, whose
	// discovery document and keys this process reads with no credential.
	Issuer string
	// Gateway is the kind network's gateway on this host, the address a pod reaches this process
	// at.
	Gateway string
	// GitHub is the fake GitHub, which the cluster's pods reach as github.com and api.github.com,
	// over TLS on 443 and over plain HTTP on 80 (GitHubURL).
	GitHub *fakegithub.Server
	// Sites is the stand-in for the public TLS hosts the pods reach beside GitHub (the npm
	// registry and the web-search provider), which the cluster's pods reach under the hosts' own
	// names.
	Sites *TLSSites
	// Image is the image every pod of a kind test starts, the image probe's included: the worker
	// image under test as the kind job built it, ImageRepository@<its manifest digest>, already in
	// the node's containerd (the import), so the kubelet pulls nothing.
	Image string

	// Evidence is the directory a test's evidence goes to (evidenceDir): its stand-ins' requests
	// and its nodes' containerd journals, and at a failure the cluster's state. A test keeps its
	// own logs there for the same upload.
	Evidence string

	// prepared is the directory of the kind job's set-up whose cluster this rig adopted
	// (PreparedEnv), or empty where Start brought the cluster up itself.
	lib, work, kind, fetched, archive, prepared string
	measured                                    []measurement
}

type measurement struct {
	piece string
	// took is the piece's own time, and wall how long Start waited on it: all of took for a piece
	// run alone, for image-import, which runs beside the pieces after gvisor, what was left of it
	// when they ended, and none for a piece of the kind job's set-up (setUp), which ran before the
	// test process started.
	took, wall time.Duration
	setUp      bool
}

// Start brings the rig up for t and tears it down when t ends, failing t at the first piece that
// fails. Each piece is logged by name with how long it took: fetch (kind_sandbox_fetch, where
// FetchedEnv names no directory it filled already), cluster, gvisor, image-import (the archive
// into the node's containerd by digest), agent-sandbox, stand-ins (the fake GitHub and the TLS
// sites, the cluster's route to them, and the trust ConfigMap) and dns-check (a pod's lookup of a
// public name is NXDOMAIN).
//
// image-import and agent-sandbox each run on a goroutine of their own (startPiece), timed from
// their own start, and are joined after dns-check, before Start returns, which is before any pod
// names the image or makes a Sandbox. image-import reads only its archive and the node, so it runs
// beside agent-sandbox, stand-ins and dns-check; agent-sandbox installs Agent Sandbox's CRD and
// controller, which neither stand-ins nor dns-check reads, so it runs beside them. image-import
// starts after gvisor, not right after the cluster: kind_sandbox_install_gvisor restarts the
// node's containerd, which would cut an import running beside it.
//
// Where Start adopts the kind job's cluster (PreparedEnv), the set-up ran fetch, cluster, gvisor,
// agent-sandbox and image-import before the test process started, and Start logs each as the
// set-up's timing file gives it, checks the cluster and the image (adopt), and brings up only what
// needs the test process: stand-ins and dns-check.
func Start(t testing.TB) *Rig {
	t.Helper()
	r := prepare(t)
	var beside []*piece
	if r.prepared != "" {
		r.adopt(t)
	} else {
		r.Measure(t, "fetch", func() {
			if r.fetched = os.Getenv(FetchedEnv); r.fetched == "" {
				r.fetched = filepath.Join(r.work, "fetched")
				r.shell(t, "kind_sandbox_fetch", r.fetched)
			}
			r.kind = filepath.Join(r.fetched, "kind")
		})
		r.Measure(t, "cluster", func() {
			port := freePort(t)
			r.shell(t, "kind_sandbox_create", r.Name, r.work, strconv.Itoa(port))
			r.Issuer = "https://127.0.0.1:" + strconv.Itoa(port)
			r.checkIssuer(t)
		})
		r.Measure(t, "gvisor", func() { r.shell(t, "kind_sandbox_install_gvisor", r.fetched, r.work) })
		beside = append(beside,
			r.startPiece(t, "image-import", fmt.Sprintf("import %s onto the node as %s", r.archive, r.Image),
				"kind_sandbox_import_image", r.archive, strings.TrimPrefix(r.Image, ImageRepository+"@"), ImageRepository),
			r.startPiece(t, "agent-sandbox", "kind_sandbox_install_agent_sandbox", "kind_sandbox_install_agent_sandbox"))
	}
	r.Measure(t, "stand-ins", func() {
		r.Gateway = gateway(t)
		r.GitHub = fakegithub.Start(t, fakegithub.Options{Listen: net.JoinHostPort(r.Gateway, "0"), PlainHTTP: true})
		r.Sites = StartTLSSites(t, net.JoinHostPort(r.Gateway, "0"))
		ports := make([]string, 0, 3)
		for _, addr := range []string{r.GitHub.Addr(), r.GitHub.PlainAddr(), r.Sites.Addr()} {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				t.Fatal(err)
			}
			ports = append(ports, port)
		}
		r.shell(t, "kind_sandbox_route_stand_ins", append(append([]string{r.Gateway}, ports...), r.Sites.Hosts()...)...)
		r.writeTrust(t)
	})
	r.Measure(t, "dns-check", func() { r.shell(t, "kind_sandbox_check_public_dns") })
	for _, running := range beside {
		running.join(t)
	}
	return r
}

// adopt takes the cluster prepare found the kind job's set-up brought up (readPrepared) as this
// rig's: it logs each piece the set-up ran, as long as the set-up's own timing file says it took,
// then checks, as pieces of its own, that this process reads the API server's issuer
// (issuer-check) and that the node's containerd holds the image under test by its digest
// (image-check).
func (r *Rig) adopt(t testing.TB) {
	t.Helper()
	pieces := filepath.Join(r.prepared, "pieces")
	read, err := os.ReadFile(pieces)
	if err != nil {
		t.Fatalf("read how long each piece of the kind job's set-up took: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(read)), "\n") {
		piece, seconds, _ := strings.Cut(line, " ")
		took, err := strconv.ParseFloat(seconds, 64)
		if piece == "" || err != nil || took < 0 {
			t.Fatalf("%s holds %q, where each line is a piece of the set-up and the seconds it took", pieces, line)
		}
		r.recordSetUp(t, piece, time.Duration(took*float64(time.Second)))
	}
	r.Measure(t, "issuer-check", func() { r.checkIssuer(t) })
	r.Measure(t, "image-check", func() {
		held := r.docker(t, "exec", r.Node, "ctr", "-n", "k8s.io", "images", "ls", "-q")
		if !slices.Contains(strings.Fields(held), r.Image) {
			t.Fatalf("the node %s holds no %s, which the kind job's set-up imported; its containerd holds:\n%s", r.Node, r.Image, held)
		}
		t.Logf("the node %s holds the image under test, %s", r.Node, r.Image)
	})
}

// piece is a piece of Start that runs one function of the rig's library on a goroutine of its own
// (startPiece). That goroutine touches no t: what it did is read on the test's goroutine, after
// done closes.
type piece struct {
	rig *Rig
	// name is the piece's name in the rig's measurements, function the library's function it runs,
	// and failure what its failure names.
	name, function, failure string
	done                    chan struct{}
	took                    time.Duration
	out                     string
	err                     error
	joined                  bool
}

// startPiece starts function of the rig's library with args on a goroutine of its own, as the
// piece name, under t's context, which the testing package cancels when t ends, before t's
// cleanups run. The cleanup it registers runs before prepare's teardown, since cleanups run last
// registered first, and waits for the piece to end: when a piece on the test's goroutine fails
// before the join, this one is killed with the context, and none outlives the test or runs beside
// the teardown.
func (r *Rig) startPiece(t testing.TB, name, failure, function string, args ...string) *piece {
	t.Helper()
	ctx := t.Context()
	running := &piece{rig: r, name: name, function: function, failure: failure, done: make(chan struct{})}
	started := time.Now()
	go func() {
		defer close(running.done)
		running.out, running.err = r.script(ctx, function, args...)
		running.took = time.Since(started)
	}()
	t.Cleanup(func() {
		<-running.done
		if running.joined {
			return
		}
		t.Logf("kind rig: %s ended after %s, beside a piece that failed: %v\n%s", name, running.took.Round(100*time.Millisecond), running.err, running.out)
	})
	return running
}

// join waits for the piece and records it, timed from its own start, with how long the test's
// goroutine waited for it after the pieces beside it, logs what it printed, and fails t with its
// error on the test's goroutine.
func (p *piece) join(t testing.TB) {
	t.Helper()
	waiting := time.Now()
	<-p.done
	p.joined = true
	for _, line := range strings.Split(strings.TrimRight(p.out, "\n"), "\n") {
		t.Log(p.function + ": " + line)
	}
	p.rig.record(t, p.name, p.took, time.Since(waiting))
	if p.err != nil {
		t.Fatalf("%s: %v", p.failure, p.err)
	}
}

// imageDigest is the manifest digest the file beside archive holds (DigestFileSuffix), checked to
// be sha256:<64 hex>.
func imageDigest(archive string) (string, error) {
	read, err := os.ReadFile(archive + DigestFileSuffix)
	if err != nil {
		return "", fmt.Errorf("read the image's digest beside its archive: %w", err)
	}
	digest := strings.TrimSpace(string(read))
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(digest) {
		return "", fmt.Errorf("%s holds %q, not one manifest digest sha256:<64 hex>", archive+DigestFileSuffix, digest)
	}
	return digest, nil
}

// prepare holds the machine to what the rig needs, names the cluster, its files and the image, and
// registers the teardown, which runs after every cleanup a test registers later. The cluster is
// the kind job's (readPrepared) for the first Start of a process where PreparedEnv names one.
func prepare(t testing.TB) *Rig {
	t.Helper()
	testprereq.Require(t, runtime.GOOS == "linux" && runtime.GOARCH == "amd64", job,
		"the kind rig runs on amd64 Linux alone, since gVisor's release it installs is x86_64; this is %s/%s", runtime.GOOS, runtime.GOARCH)
	for _, tool := range []string{"docker", "kubectl", "go", "git", "bash", "curl", "zstd", "tar", "sha512sum"} {
		_, err := exec.LookPath(tool)
		testprereq.Require(t, err == nil, job, "the kind rig runs %s, which is not on PATH", tool)
	}
	archive := os.Getenv(ImageArchiveEnv)
	testprereq.Require(t, archive != "", job,
		"the kind rig starts the worker image under test, which %s names the docker archive of; it is unset", ImageArchiveEnv)
	digest, err := imageDigest(archive)
	testprereq.Require(t, err == nil, job, "the kind rig names the worker image by its manifest digest: %v", err)
	_, err = os.Stat(runnerTrustStore)
	testprereq.Require(t, err == nil, job, "the kind rig's trust store leads with this host's roots, %s: %v", runnerTrustStore, err)
	r := &Rig{
		lib:  filepath.Join(RepositoryRoot(t), "scripts", "e2e", "lib", "kind-sandbox.sh"),
		kind: "kind", archive: archive,
		Image: ImageRepository + "@" + digest,
	}
	if dir := os.Getenv(PreparedEnv); dir != "" && preparedTaken.CompareAndSwap(false, true) {
		r.readPrepared(t, dir)
	} else {
		r.work, r.Name = t.TempDir(), fmt.Sprintf("legion-rig-%d", os.Getpid())
	}
	r.Kubeconfig, r.Context, r.Node = filepath.Join(r.work, "kubeconfig"), "kind-"+r.Name, r.Name+"-control-plane"
	r.Evidence = evidenceDir(t)
	t.Cleanup(func() { r.teardown(t) })
	return r
}

// readPrepared names r after the cluster the kind job's set-up brought up in dir (PreparedEnv):
// its name, its files in dir, its API server's issuer, and the kind the set-up fetched into
// dir/fetched. A set-up that has not ended, one that failed, and one that imported another image
// than r's are each a missing prerequisite, named so (testprereq.Require); it fails t before the
// teardown is registered, so no teardown deletes a cluster whose set-up may still run.
func (r *Rig) readPrepared(t testing.TB, dir string) {
	t.Helper()
	read := func(file string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, file))
		testprereq.Require(t, err == nil, job,
			"the kind rig adopts the cluster the kind job's set-up brought up in %s (%s), and it cannot read that set-up's %s: %v", dir, PreparedEnv, file, err)
		return strings.TrimSpace(string(data))
	}
	status := read("status")
	testprereq.Require(t, status == "0", job,
		"the kind rig adopts the cluster the kind job's set-up brought up in %s (%s), and that set-up exited %s, as %s says", dir, PreparedEnv, status, filepath.Join(dir, "log"))
	imported := read("image")
	testprereq.Require(t, imported == r.Image, job,
		"the kind rig's pods start %s, and the kind job's set-up in %s (%s) imported %s onto the node", r.Image, dir, PreparedEnv, imported)
	name, port := read("name"), read("port")
	if number, err := strconv.Atoi(port); name == "" || err != nil || number < 1 || number > 65535 {
		t.Fatalf("the kind job's set-up in %s names the cluster %q and its API server's port %q, not a cluster and a port of 127.0.0.1", dir, name, port)
	}
	r.prepared, r.work, r.Name = dir, dir, name
	r.Issuer = "https://127.0.0.1:" + port
	r.fetched = filepath.Join(dir, "fetched")
	r.kind = filepath.Join(r.fetched, "kind")
}

// writeTrust writes the rig's trust (TrustConfigMap) into the legion namespace: this host's store
// followed by the fake GitHub's authority and the TLS sites', the two authorities alone, and
// Chrome for Testing's managed policy naming them.
func (r *Rig) writeTrust(t testing.TB) {
	t.Helper()
	authorities := slices.Concat(r.GitHub.CAPEM(), r.Sites.AuthorityPEM())
	var policy struct {
		CACertificates []string `json:"CACertificates"`
	}
	for rest := authorities; ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		policy.CACertificates = append(policy.CACertificates, base64.StdEncoding.EncodeToString(block.Bytes))
	}
	policyJSON, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	store, err := os.ReadFile(runnerTrustStore)
	if err != nil {
		t.Fatal(err)
	}
	if len(store) > 0 && store[len(store)-1] != '\n' {
		store = append(store, '\n')
	}
	dir := filepath.Join(r.work, "trust")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{trustStoreKey: slices.Concat(store, authorities), trustAuthoritiesKey: authorities, trustPolicyKey: policyJSON}
	args := []string{"-n", "legion", "create", "configmap", TrustConfigMap}
	for _, file := range TrustFiles {
		path := filepath.Join(dir, file.Key)
		if err := os.WriteFile(path, files[file.Key], 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--from-file="+file.Key+"="+path)
	}
	r.Kubectl(t, args...)
	t.Logf("the ConfigMap legion/%s holds the rig's trust: %d bytes of store, the fake GitHub's and the TLS sites' authorities", TrustConfigMap, len(files[trustStoreKey]))
}

// Measure runs do as the rig's piece named piece, and logs how long it took.
func (r *Rig) Measure(t testing.TB, piece string, do func()) {
	t.Helper()
	started := time.Now()
	defer func() {
		took := time.Since(started)
		r.record(t, piece, took, took)
	}()
	do()
}

// record keeps and logs the measurement of piece: it took took, of which Start waited wall.
func (r *Rig) record(t testing.TB, piece string, took, wall time.Duration) {
	t.Helper()
	took, wall = took.Round(100*time.Millisecond), wall.Round(100*time.Millisecond)
	r.measured = append(r.measured, measurement{piece: piece, took: took, wall: wall})
	if wall == took {
		t.Logf("kind rig: %s took %s", piece, took)
		return
	}
	t.Logf("kind rig: %s took %s beside the pieces before it, %s of it after they ended", piece, took, wall)
}

// recordSetUp keeps and logs the measurement of piece, which the kind job's set-up ran before the
// test process started (adopt) and which took took there: Start waited none of it.
func (r *Rig) recordSetUp(t testing.TB, piece string, took time.Duration) {
	t.Helper()
	took = took.Round(100 * time.Millisecond)
	r.measured = append(r.measured, measurement{piece: piece, took: took, setUp: true})
	t.Logf("kind rig: %s took %s in the kind job's set-up, before the test", piece, took)
}

// Report logs every piece measured so far, in order, and how long they kept the rig waiting: their
// sum, with only what was left of a piece run beside others when those ended, and none of a piece
// of the kind job's set-up.
func (r *Rig) Report(t testing.TB) {
	t.Helper()
	var lines strings.Builder
	var total time.Duration
	for _, m := range r.measured {
		fmt.Fprintf(&lines, "  %-16s %8.1fs", m.piece, m.took.Seconds())
		switch {
		case m.setUp:
			lines.WriteString(" (in the kind job's set-up, before the test)")
		case m.wall != m.took:
			fmt.Fprintf(&lines, " (beside the pieces before it, %.1fs of it after they ended)", m.wall.Seconds())
		}
		lines.WriteByte('\n')
		total += m.wall
	}
	fmt.Fprintf(&lines, "  %-16s %8.1fs", "all", total.Seconds())
	t.Logf("kind rig measurements:\n%s", lines.String())
}

// Kubectl runs kubectl against the rig's cluster and returns its standard output; a failure fails
// t with what kubectl said.
func (r *Rig) Kubectl(t testing.TB, args ...string) string {
	t.Helper()
	out, err := r.kubectl(nil, args...)
	if err != nil {
		t.Fatalf("kubectl %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// Apply applies manifest to the rig's cluster.
func (r *Rig) Apply(t testing.TB, manifest string) {
	t.Helper()
	if _, err := r.kubectl(strings.NewReader(manifest), "apply", "-f", "-"); err != nil {
		t.Fatalf("kubectl apply: %v\n%s", err, manifest)
	}
}

// postgresPassword is the password of the rig's PostgreSQL superuser, a server of one test's
// throwaway cluster that nothing but this host and the cluster reaches.
const postgresPassword = "kind-postgres-not-a-secret"

// Postgres is the rig's PostgreSQL server (StartPostgres): the URL of its database postgres, as its
// superuser, from each side that dials it.
type Postgres struct {
	// InCluster is the URL a pod of the cluster dials: the Service's cluster IP.
	InCluster string
	// Host is the URL this process dials: the node's address on the kind network and the
	// Service's node port.
	Host string
}

// StartPostgres starts the rig's PostgreSQL server (kind_sandbox_start_postgres) in the cluster
// and returns its URLs once it accepts connections: a session store's database, which the pods of
// the test reach, and the store of a daemon the test process runs. The pod's readiness says the
// server answers inside the cluster; the node port answers only once kube-proxy has written its
// rules, a moment later (run 45418898603's tree-stage4b leg was refused on it 0.1 s after the pod
// was ready), so it also waits up to postgresNodePortWithin for a connection to the node port.
func (r *Rig) StartPostgres(t testing.TB) Postgres {
	t.Helper()
	r.shell(t, "kind_sandbox_start_postgres", postgresPassword)
	ip, port, _ := strings.Cut(r.Kubectl(t, "-n", "postgres", "get", "service", "postgres", "-o", "jsonpath={.spec.clusterIP} {.spec.ports[0].nodePort}"), " ")
	address, port := strings.TrimSpace(ip), strings.TrimSpace(port)
	node := strings.TrimSpace(r.docker(t, "inspect", "--format", `{{with index .NetworkSettings.Networks "kind"}}{{.IPAddress}}{{end}}`, r.Node))
	if address == "" || port == "" || node == "" {
		t.Fatalf("the rig's PostgreSQL has cluster IP %q and node port %q, and the node %s address %q on the kind network", address, port, r.Node, node)
	}
	url := func(host, port string) string {
		return "postgres://postgres:" + postgresPassword + "@" + net.JoinHostPort(host, port) + "/postgres?sslmode=disable"
	}
	host := net.JoinHostPort(node, port)
	var refused error
	if !testwait.Holds(postgresNodePortWithin, 500*time.Millisecond, func() bool {
		conn, err := net.DialTimeout("tcp", host, 2*time.Second)
		if err != nil {
			refused = err
			return false
		}
		_ = conn.Close()
		return true
	}) {
		t.Fatalf("the rig's PostgreSQL is ready in the cluster, but its node port %s took no connection within %s: %v", host, postgresNodePortWithin, refused)
	}
	return Postgres{InCluster: url(address, "5432"), Host: url(node, port)}
}

// postgresNodePortWithin bounds StartPostgres's wait for the node port, which kube-proxy programs
// in seconds on a rig whose pod is already ready.
const postgresNodePortWithin = time.Minute

// leakCheckToken is the read token LeakCheck's Source presents, and the one its repository takes.
const leakCheckToken = "ghs_kind-leak-check-not-a-secret"

// LeakCheckRepository is the repository the rig's stand-in shared public leak check is published
// from (LeakCheckSetting), as a deployment names its own (leakguard.Setting.Repository): a neutral
// one, under an owner no other repository of the rig's has, so a whole daemon reads it with the
// implement App's read lease on that owner's installation alone (ServeLeakCheck).
var LeakCheckRepository = ghrepo.MustParse("example-org/deployment")

// standInLeakCheck is the shared public leak check a kind test's pods install: the real check is a
// script of a private repository no CI run reads (leakguardtest says so), so this stand-in, under
// the real one's name, answers `--help` as the real one does, naming the two shapes a launcher's
// install verifies (leakguard.InstallServed), and clears every write it is asked about, reading
// its standard input as the real one does (leakguardtest.Passes).
const standInLeakCheck = `case "${1:-}" in --help) echo '# Usage: check-public-text FILE..., --commits REV..., --tree DIR, gh-guard ARGS, or REMOTE URL.'; exit 1 ;; esac
` + leakguardtest.Passes

// standInFiles are the stand-in's leak-check directory, each file under its name: the launcher
// (standInLeakCheck), executable, and the three files beside it that the check's manifest digest
// covers too (leakguard.ManifestFiles), with leakguardtest's stand-in bodies. Every pod's install
// of the stand-in holds these bytes, and so the manifest digest LeakCheckSetting names.
var standInFiles = map[string]leakguardtest.Member{
	leakguardtest.CheckName:    {Body: "#!/bin/sh\n" + standInLeakCheck, Mode: 0o755},
	leakguardtest.ProgramName:  {Body: leakguardtest.Program, Mode: 0o644},
	leakguardtest.ReadmeName:   {Body: leakguardtest.Readme, Mode: 0o644},
	leakguardtest.MustPassName: {Body: leakguardtest.MustPass, Mode: 0o644},
}

// LeakCheckSetting is the deployment setting that names the rig's stand-in (leakguard.Setting,
// legion.yaml's leak_check): LeakCheckRepository, which LeakCheckAPI and ServeLeakCheck serve it
// from, and the manifest digest of standInFiles, computed by leakguard.Manifest as the runtime and
// every role's shim compute it of an install. A runtime under it pushes the stand-in to each pod's
// launcher and tells every role the install as PUBLIC_LEAK_CHECK and this digest beside it, so each
// role's `legion gh` and push run the stand-in; a runtime under the zero Setting pushes no check,
// and its roles start without one.
func LeakCheckSetting(t testing.TB) leakguard.Setting {
	t.Helper()
	digest, err := leakguard.Manifest(func(name string) ([]byte, error) {
		member, held := standInFiles[name]
		if !held {
			return nil, fs.ErrNotExist
		}
		return []byte(member.Body), nil
	})
	if err != nil {
		t.Fatalf("the manifest digest of the stand-in leak check: %v", err)
	}
	return leakguard.Setting{Repository: LeakCheckRepository, ManifestSHA256: digest}
}

// LeakCheckAPI serves GitHub's tarball route of LeakCheckRepository on this host's loopback, over
// plain HTTP, until the test ends: at any tag, to a request carrying token as its bearer, a tarball
// shaped as GitHub's (leakguardtest.GitHubTarball) holding standInFiles. It returns the REST root a
// daemon reads the check at (leakguard.Source.API), for a runtime under LeakCheckSetting whose pods'
// launchers name the worker image's pin: a launcher installs the check its daemon read before it
// starts any role of its pod, and a runtime that reads none starts no role.
func LeakCheckAPI(t *testing.T, token string) string {
	t.Helper()
	tarball := leakguardtest.GitHubTarball(t, standInFiles)
	return githubtest.Server(t, githubtest.Spec{Token: token, Handle: func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || !strings.HasPrefix(request.URL.Path, "/repos/"+LeakCheckRepository.String()+"/tarball/") {
			githubtest.Unexpected(t, w, request)
			return
		}
		w.Header().Set("Content-Type", "application/x-gzip")
		_, _ = w.Write(tarball)
	}})
}

// LeakCheck is the reader of the shared public leak check a kind test's runtime is built with
// (sandbox.Options.LeakCheck), beside LeakCheckSetting (sandbox.Options.LeakCheckSetting): the
// daemon's own reader, leakguard.Source, of LeakCheckRepository over LeakCheckAPI's stand-in with
// its token.
func LeakCheck(t *testing.T) *leakguard.Source {
	t.Helper()
	return &leakguard.Source{Repository: LeakCheckRepository, API: LeakCheckAPI(t, leakCheckToken),
		Token: func(context.Context) (string, error) { return leakCheckToken, nil }}
}

// leakCheckTagPin is the worker image's pin of the shared public leak check's tag, as
// packages/daemon/docker/worker.Dockerfile writes it (leakguard.TagVariable's source).
var leakCheckTagPin = regexp.MustCompile(`(?m)^ARG LEAK_CHECK_TAG=(\S+)$`)

// ServeLeakCheck serves LeakCheckRepository from the rig's fake GitHub, private, with standInFiles
// as its leak-check directory, at the tag the worker image pins, and returns that tag: the check a
// whole daemon under LeakCheckSetting reads through its GitHub REST root with the implement App's
// read lease on LeakCheckRepository's owner, which that App must be installed on
// (fakegithub.Server.AddApp), and pushes to each pod's launcher.
func (r *Rig) ServeLeakCheck(t testing.TB) string {
	t.Helper()
	dockerfile, err := os.ReadFile(filepath.Join(RepositoryRoot(t), "packages", "daemon", "docker", "worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	pin := leakCheckTagPin.FindSubmatch(dockerfile)
	if pin == nil {
		t.Fatal("worker.Dockerfile pins no LEAK_CHECK_TAG")
	}
	tag := string(pin[1])
	repo := r.GitHub.NewRepository(t, LeakCheckRepository.Owner(), LeakCheckRepository.Name(), false)
	git := func(stdin string, args ...string) string {
		t.Helper()
		command := exec.Command("git", append([]string{"--git-dir=" + repo.Bare}, args...)...)
		command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=kind", "GIT_AUTHOR_EMAIL=kind@example.com", "GIT_COMMITTER_NAME=kind", "GIT_COMMITTER_EMAIL=kind@example.com")
		command.Stdin = strings.NewReader(stdin)
		out, err := command.Output()
		if err != nil {
			t.Fatalf("seed %s: git %s: %v", repo.Slug(), strings.Join(args, " "), err)
		}
		return strings.TrimSpace(string(out))
	}
	var entries strings.Builder
	for _, name := range slices.Sorted(maps.Keys(standInFiles)) {
		member := standInFiles[name]
		mode := "100644"
		if member.Mode&0o111 != 0 {
			mode = "100755"
		}
		fmt.Fprintf(&entries, "%s blob %s\t%s\n", mode, git(member.Body, "hash-object", "-w", "--stdin"), name)
	}
	directory := git(entries.String(), "mktree")
	rest := git("the rest of the repository\n", "hash-object", "-w", "--stdin")
	tree := git("100644 blob "+rest+"\tCONTRIBUTING.md\n040000 tree "+directory+"\tleak-check\n", "mktree")
	commit := git("", "commit-tree", tree, "-p", "main", "-m", "The stand-in leak check")
	git("", "update-ref", "refs/heads/main", commit)
	git("", "update-ref", "refs/tags/"+tag, commit)
	return tag
}

// AppTokenCommand is a github_apps.<role>.token_command for app, installed on owners, whose every
// token the fake GitHub takes: the stand-in for a secrets broker's release of an App's
// installation tokens (appauth's token mode, tokencommand.go). The command asks a server of this
// process's own, on its loopback, for the release appauth reads, minted by the fake GitHub
// (fakegithub.Server.InstallationToken) for the owner LEGION_GITHUB_OWNER names, or for each of
// owners where it is empty, each read-only where LEGION_GITHUB_READ_ONLY is 1 and able to push
// otherwise. The server answers until the test ends.
func (r *Rig) AppTokenCommand(t testing.TB, app fakegithub.App, owners ...string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		query := request.URL.Query()
		wanted := owners
		if owner := query.Get("owner"); owner != "" {
			wanted = []string{owner}
		}
		installations := map[string]any{}
		for _, owner := range wanted {
			token, installation, expires := r.GitHub.InstallationToken(t, app, owner, query.Get("read_only") != "1")
			if token == "" {
				http.Error(w, "the App "+app.Slug+" is not installed on "+owner, http.StatusNotFound)
				return
			}
			installations[owner] = map[string]any{"installation_id": installation, "token": token, "expires_at": expires.Format(time.RFC3339)}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"installations": installations})
	}))
	t.Cleanup(server.Close)
	return fmt.Sprintf(`curl -fsS "%s/release?owner=${%s:-}&read_only=${%s:-}"`, server.URL, appauth.TokenCommandOwner, appauth.TokenCommandReadOnly)
}

// ServiceAccountToken is a token the cluster's API server issues for the ServiceAccount
// namespace/account, for audience (the API server's own where empty), living lifetime: what a pod
// of that account is projected, minted from this process (`kubectl create token`). It fails no
// test, so a goroutine that mints the next one before the last expires may call it.
func (r *Rig) ServiceAccountToken(namespace, account, audience string, lifetime time.Duration) (string, error) {
	args := []string{"-n", namespace, "create", "token", account, "--duration", lifetime.String()}
	if audience != "" {
		args = append(args, "--audience", audience)
	}
	out, err := r.kubectl(nil, args...)
	token := strings.TrimSpace(out)
	if err != nil || token == "" {
		return "", fmt.Errorf("kubectl create token %s/%s: %v: printed %d bytes", namespace, account, err, len(token))
	}
	return token, nil
}

// IssuerClient is an HTTP client of this process that trusts the cluster's own authority alone,
// the one its API server's certificate is signed by: what reads the service-account issuer
// (Issuer), its discovery document and its keys, as a verifier of the cluster's tokens does.
func (r *Rig) IssuerClient(t testing.TB) *http.Client {
	t.Helper()
	encoded := r.Kubectl(t, "config", "view", "--raw", "--minify", "-o", "jsonpath={.clusters[0].cluster.certificate-authority-data}")
	authority, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		t.Fatalf("read the cluster's authority from its kubeconfig: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(authority) {
		t.Fatal("the cluster's kubeconfig holds no authority certificate")
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
}

// Pod is what a test reads of a pod.
type Pod struct {
	Name             string
	Phase            string
	QOSClass         string
	RuntimeClassName string
	// ExitCode is the first container's, once it terminated; -1 before.
	ExitCode int
}

// WaitPod waits up to within for the one pod of namespace that selector selects to end
// (Succeeded or Failed), and returns it; at the bound it fails t with the pod's description and
// its namespace's events.
func (r *Rig) WaitPod(t testing.TB, namespace, selector string, within time.Duration) Pod {
	t.Helper()
	var pod Pod
	if testwait.Holds(within, 2*time.Second, func() bool {
		out, err := r.kubectl(nil, "-n", namespace, "get", "pods", "-l", selector, "-o", "json")
		if err != nil {
			return false
		}
		var ended bool
		pod, ended = endedPod(out)
		return ended
	}) {
		return pod
	}
	described, _ := r.kubectl(nil, "-n", namespace, "describe", "pods", "-l", selector)
	events, _ := r.kubectl(nil, "-n", namespace, "get", "events", "--sort-by=.lastTimestamp")
	t.Fatalf("no pod %s of %s ended within %s:\n%s\n%s", selector, namespace, within, described, events)
	return Pod{}
}

// endedPod is the one pod a `kubectl get pods -o json` list holds, once it ended.
func endedPod(out string) (Pod, bool) {
	var list corev1.PodList
	if json.Unmarshal([]byte(out), &list) != nil || len(list.Items) != 1 {
		return Pod{}, false
	}
	item := list.Items[0]
	if item.Status.Phase != corev1.PodSucceeded && item.Status.Phase != corev1.PodFailed {
		return Pod{}, false
	}
	pod := Pod{Name: item.Name, Phase: string(item.Status.Phase), QOSClass: string(item.Status.QOSClass), ExitCode: -1}
	if item.Spec.RuntimeClassName != nil {
		pod.RuntimeClassName = *item.Spec.RuntimeClassName
	}
	if statuses := item.Status.ContainerStatuses; len(statuses) > 0 && statuses[0].State.Terminated != nil {
		pod.ExitCode = int(statuses[0].State.Terminated.ExitCode)
	}
	return pod, true
}

// podStateBound bounds the reads PodState makes of one pod, so a cluster that answers slowly still
// leaves the failure that asked for its text.
const podStateBound = time.Minute

// podStateLines is how many of its last lines PodState reads of each container's log.
const podStateLines = 20

// PodState is what each pod of names in namespace is doing, or every pod of namespace where names
// is empty, as the operator reads it (the rig's kubeconfig: Kubeconfig and Context), for a failure
// that gave up waiting on a pod: its phase, with the kubelet's reason and message, and its
// conditions; each init and main container's state and restarts, with the last podStateLines
// lines of its log, and of its previous run where it restarted; and the namespace's events about
// it. A read that fails is named where its answer would be, so the text stands whatever the
// cluster answers. Each pod is read on a goroutine of its own, its reads ending within
// podStateBound, and the texts are joined in the order of names.
func (r *Rig) PodState(namespace string, names ...string) string {
	if len(names) == 0 {
		ctx, cancel := context.WithTimeout(context.Background(), podStateBound)
		listed, err := r.KubectlContext(ctx, nil, "-n", namespace, "get", "pods", "-o", "name")
		cancel()
		if err != nil {
			return fmt.Sprintf("the pods of the namespace %s could not be listed: %v", namespace, err)
		}
		for _, pod := range strings.Fields(listed) {
			names = append(names, strings.TrimPrefix(pod, "pod/"))
		}
		if len(names) == 0 {
			return fmt.Sprintf("the namespace %s holds no pod", namespace)
		}
	}
	states := make([]string, len(names))
	var reads sync.WaitGroup
	for i, name := range names {
		reads.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), podStateBound)
			defer cancel()
			states[i] = podState(namespace, name, func(args ...string) (string, error) {
				return r.KubectlContext(ctx, nil, append([]string{"-n", namespace}, args...)...)
			})
		})
	}
	reads.Wait()
	return strings.Join(states, "\n")
}

// podState is PodState's text of the pod name of namespace, from read, which runs kubectl in
// namespace with args and answers its standard output.
func podState(namespace, name string, read func(args ...string) (string, error)) string {
	var text strings.Builder
	fmt.Fprintf(&text, "pod %s/%s: ", namespace, name)
	var pod corev1.Pod
	raw, err := read("get", "pod", name, "-o", "json")
	if err == nil {
		err = json.Unmarshal([]byte(raw), &pod)
	}
	if err != nil {
		fmt.Fprintf(&text, "could not be read: %v\n", err)
	} else {
		text.WriteString(podPhase(pod) + "\n")
		for _, kind := range []struct {
			what       string
			containers []corev1.Container
			statuses   []corev1.ContainerStatus
		}{
			{"init container", pod.Spec.InitContainers, pod.Status.InitContainerStatuses},
			{"container", pod.Spec.Containers, pod.Status.ContainerStatuses},
		} {
			for _, container := range kind.containers {
				var status *corev1.ContainerStatus
				if i := slices.IndexFunc(kind.statuses, func(s corev1.ContainerStatus) bool { return s.Name == container.Name }); i >= 0 {
					status = &kind.statuses[i]
				}
				fmt.Fprintf(&text, "  %s %s: %s\n", kind.what, container.Name, containerState(status))
				containerLogs(&text, name, container.Name, status, read)
			}
		}
	}
	events, err := read("get", "events", "--field-selector", "involvedObject.name="+name, "--sort-by=.lastTimestamp")
	switch {
	case err != nil:
		fmt.Fprintf(&text, "  its events could not be read: %v\n", err)
	case strings.TrimSpace(events) == "":
		text.WriteString("  no event names it\n")
	default:
		text.WriteString("  its events:\n")
		writeIndented(&text, "    | ", events)
	}
	return strings.TrimRight(text.String(), "\n")
}

// podPhase is pod's phase, with the kubelet's reason and message where it gave them, and each of
// its conditions with its status, and with its reason and message where it is not True.
func podPhase(pod corev1.Pod) string {
	phase := "phase " + string(pod.Status.Phase)
	if pod.Status.Reason != "" || pod.Status.Message != "" {
		phase += fmt.Sprintf(" (%s: %s)", pod.Status.Reason, pod.Status.Message)
	}
	if pod.DeletionTimestamp != nil {
		phase += ", being deleted"
	}
	conditions := make([]string, 0, len(pod.Status.Conditions))
	for _, condition := range pod.Status.Conditions {
		said := string(condition.Type) + " " + string(condition.Status)
		if condition.Status != corev1.ConditionTrue && (condition.Reason != "" || condition.Message != "") {
			said += fmt.Sprintf(" (%s: %s)", condition.Reason, condition.Message)
		}
		conditions = append(conditions, said)
	}
	if len(conditions) > 0 {
		phase += "; " + strings.Join(conditions, ", ")
	}
	return phase
}

// containerState is a container's state as its status gives it, with its restarts and how its
// last run ended where it ran before.
func containerState(status *corev1.ContainerStatus) string {
	if status == nil {
		return "no status yet"
	}
	var state string
	switch now := status.State; {
	case now.Running != nil:
		state = "running since " + now.Running.StartedAt.UTC().Format(time.RFC3339)
	case now.Terminated != nil:
		state = fmt.Sprintf("terminated %s, exit %d", now.Terminated.Reason, now.Terminated.ExitCode)
		if now.Terminated.Message != "" {
			state += ": " + now.Terminated.Message
		}
	case now.Waiting != nil:
		state = "waiting " + now.Waiting.Reason
		if now.Waiting.Message != "" {
			state += ": " + now.Waiting.Message
		}
	default:
		state = "in no state"
	}
	state += fmt.Sprintf(", restarts: %d", status.RestartCount)
	if last := status.LastTerminationState.Terminated; last != nil {
		state += fmt.Sprintf(", its last run ended %s, exit %d", last.Reason, last.ExitCode)
	}
	return state
}

// containerLogs writes the last podStateLines lines of the log of container in the pod name, and
// of its previous run where it restarted, or why there is none to read.
func containerLogs(text *strings.Builder, name, container string, status *corev1.ContainerStatus, read func(args ...string) (string, error)) {
	if status == nil || (status.State.Running == nil && status.State.Terminated == nil && status.LastTerminationState.Terminated == nil) {
		text.WriteString("    no log: it has not started\n")
		return
	}
	for _, previous := range []bool{false, true} {
		if previous && status.RestartCount == 0 {
			break
		}
		which, args := "its log", []string{"logs", name, "-c", container, "--tail=" + strconv.Itoa(podStateLines)}
		if previous {
			which, args = "its previous run's log", append(args, "--previous")
		}
		log, err := read(args...)
		switch {
		case err != nil:
			fmt.Fprintf(text, "    %s could not be read: %v\n", which, err)
		case strings.TrimSpace(log) == "":
			fmt.Fprintf(text, "    %s is empty\n", which)
		default:
			fmt.Fprintf(text, "    %s, its last %d lines at most:\n", which, podStateLines)
			writeIndented(text, "      | ", log)
		}
	}
}

// writeIndented writes each line of block to text behind prefix.
func writeIndented(text *strings.Builder, prefix, block string) {
	for _, line := range strings.Split(strings.TrimRight(block, "\n"), "\n") {
		text.WriteString(prefix + line + "\n")
	}
}

// DiskFree is `df -h` of this host, for a test to log what the rig took of the runner's disk.
func DiskFree(t testing.TB) string {
	t.Helper()
	out, err := exec.Command("df", "-h").CombinedOutput()
	if err != nil {
		return fmt.Sprintf("df -h: %v: %s", err, out)
	}
	return string(out)
}

// NodeDiskFree is `df -h` of the node's root and of its containerd's store, which hold the images
// the node pulled and every pod's writable layer.
func (r *Rig) NodeDiskFree(t testing.TB) string {
	t.Helper()
	out, err := dockerOutput(context.Background(), "exec", r.Node, "df", "-h", "/", "/var/lib/containerd")
	if err != nil {
		return err.Error()
	}
	return out
}

// libraryPrelude opens every bash a rig runs a function of its library in: the caller's note and
// fail, the library ($1), and kind_sandbox_use naming the cluster ($2) and its directory ($3).
const libraryPrelude = `note() { printf '   %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
. "$1"
kind_sandbox_use "$2" "$3"
`

// runFunction is the bash shell and script run: libraryPrelude under `set -euo pipefail`, then the
// function their arguments name, with the rest of them.
const runFunction = "set -euo pipefail\n" + libraryPrelude + "shift 3\n\"$@\""

// library is a bash of body, killed when ctx ends, with the library, the cluster's name, its
// directory and args as its arguments, under the kind the rig runs.
func (r *Rig) library(ctx context.Context, body string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "bash", append([]string{"-c", body, "kind-rig", r.lib, r.Name, r.work}, args...)...)
	command.Env = append(os.Environ(), "LEGION_E2E_KIND="+r.kind)
	return command
}

// shell runs one function of the rig's library in a bash of its own, after kind_sandbox_use names
// the cluster, with the caller's note and fail, and logs what it printed as it prints it.
func (r *Rig) shell(t testing.TB, function string, args ...string) {
	t.Helper()
	command := r.library(context.Background(), runFunction, append([]string{function}, args...)...)
	logged := &lineLogger{t: t, prefix: function + ": "}
	command.Stdout, command.Stderr = logged, logged
	err := command.Run()
	logged.flush()
	if err != nil {
		t.Fatalf("%s %s: %v", function, strings.Join(args, " "), err)
	}
}

// kubectl runs kubectl against the rig's cluster with stdin, returning its standard output, or an
// error carrying what it printed on standard error.
func (r *Rig) kubectl(stdin io.Reader, args ...string) (string, error) {
	return r.KubectlContext(context.Background(), stdin, args...)
}

// KubectlContext is kubectl against the rig's cluster with stdin, killed when ctx ends: its
// standard output, and an error carrying what it printed on standard error.
func (r *Rig) KubectlContext(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "kubectl", append([]string{"--kubeconfig", r.Kubeconfig, "--context", r.Context}, args...)...)
	command.Stdin = stdin
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return string(out), fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// docker runs docker and returns its combined output; a failure fails t with it.
func (r *Rig) docker(t testing.TB, args ...string) string {
	t.Helper()
	out, err := dockerOutput(context.Background(), args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// dockerOutput runs docker with args, killed when ctx ends, and returns its combined output; a
// failure's error names the command and holds that output.
func dockerOutput(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

// checkIssuer reads the issuer's discovery document from this process with no credential, trusting
// the cluster's own authority alone, and fails t unless it names the issuer and keys under it.
func (r *Rig) checkIssuer(t testing.TB) {
	t.Helper()
	response, err := r.IssuerClient(t).Get(r.Issuer + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatalf("read the issuer's discovery document: %v", err)
	}
	defer response.Body.Close()
	var discovery struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &discovery) != nil || discovery.Issuer != r.Issuer ||
		discovery.JWKSURI != r.Issuer+"/openid/v1/jwks" {
		t.Fatalf("the issuer's discovery document, read with no credential, answered %d %s; want issuer %s and its keys under it",
			response.StatusCode, body, r.Issuer)
	}
	t.Logf("the API server's issuer %s serves its discovery document and keys (%s) to a reader with no credential", discovery.Issuer, discovery.JWKSURI)
}

// script runs one function of the rig's library as shell does, killed when ctx ends, and returns
// what it printed rather than logging it: for a piece that runs on a goroutine of its own, which
// may not touch t.
func (r *Rig) script(ctx context.Context, function string, args ...string) (string, error) {
	out, err := r.library(ctx, runFunction, append([]string{function}, args...)...).CombinedOutput()
	return string(out), err
}

// teardownBound bounds the teardown's script (kind_sandbox_teardown): the cluster's state at a
// failure, the nodes' journals, and the deletes of the cluster and of the route to its pods.
const teardownBound = 5 * time.Minute

// TeardownSpare is the time a kind test keeps, before its test binary's deadline (go test
// -timeout), for what runs once a wait of its rig gives up: the test's cleanups and the rig's
// teardown, which keeps the cluster's state as the failure's evidence. A rig's waits end that long
// before the deadline at the latest (Context, and testwait.Bounded with it as the spare), so a pod
// that never comes up fails its check naming what the pod was doing, rather than Go's alarm ending
// the process with no cleanup run. The teardown of a failed rig took 17 s in CI run 46242041031
// (tree-stage4b: the cluster's state, the journals and the cluster's delete), and three minutes
// hold it many times over. A teardown that runs past them is cut by the alarm, and the kind job's
// step after the test keeps the prepared cluster's state all the same
// (kind_sandbox_prepared_state).
const TeardownSpare = 3 * time.Minute

// Context is the context a rig's waits run under: it ends TeardownSpare before t's deadline, the
// test binary's, or at cancel, whichever comes first. Under -timeout 0 only cancel ends it. Once
// the deadline ends it, its cause names that bound.
func Context(t *testing.T) (context.Context, context.CancelFunc) {
	deadline, bounded := t.Deadline()
	if !bounded {
		return context.WithCancel(context.Background())
	}
	return context.WithDeadlineCause(context.Background(), deadline.Add(-TeardownSpare),
		fmt.Errorf("the rig's waits end %s before the test binary's deadline, for its cleanups and teardown (kindtest.TeardownSpare)", TeardownSpare))
}

// teardown keeps the TLS stand-ins' requests, each with its body, on every run, and logs the
// web-search stand-in's, so the job's artifact holds what the pods asked each stand-in; when the
// test failed, it keeps the fake GitHub's requests and what the cluster held too. Then it deletes
// the cluster and the route to its pods. The script's status 3 is kind_sandbox_teardown's verdict
// that CHECK kind-node-pulls failed (a node pulled an image from outside
// ghcr.io/cybermonklabs/legion/ci by digest, or, in a test that had not failed, its journals hold
// no pull), which fails the test; any other failure of the teardown is logged.
func (r *Rig) teardown(t testing.TB) {
	status := "0"
	if r.Sites != nil {
		requests := r.Sites.Requests()
		if err := os.WriteFile(filepath.Join(r.Evidence, "tls-sites-requests.txt"), []byte(strings.Join(requests, "\n")+"\n"), 0o644); err != nil {
			t.Logf("keep the TLS stand-ins' requests: %v", err)
		}
		var searches []string
		for _, request := range requests {
			if strings.Contains(request, " "+WebSearchHost+"/") {
				searches = append(searches, request)
			}
		}
		t.Logf("the web-search stand-in %s answered %d requests:\n%s", WebSearchHost, len(searches), strings.Join(searches, "\n"))
	}
	if t.Failed() {
		status = "1"
		if r.GitHub != nil {
			requests := strings.Join(r.GitHub.Requests(), "\n") + "\n"
			if err := os.WriteFile(filepath.Join(r.Evidence, "fake-github-requests.txt"), []byte(requests), 0o644); err != nil {
				t.Logf("keep the fake GitHub's requests: %v", err)
			}
		}
		t.Logf("the rig's state at the failure is in %s", r.Evidence)
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownBound)
	defer cancel()
	command := r.library(ctx, libraryPrelude+`kind_sandbox_teardown "$4" "$5"`, status, r.Evidence)
	out, err := command.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == 3:
		t.Errorf("teardown of %s: CHECK kind-node-pulls failed, as its lines say:\n%s", r.Name, out)
	case err != nil || len(out) > 0:
		t.Logf("teardown of %s: %v: %s", r.Name, err, out)
	}
}

// evidenceDir is where a test's evidence goes (its stand-ins' requests and its nodes' containerd
// journals, and at a failure the cluster's state): a directory of the test's own under LogDirEnv,
// which the kind job uploads, or, where that is unset, a directory that outlives the test, named in
// the log.
func evidenceDir(t testing.TB) string {
	t.Helper()
	name := regexp.MustCompile(`[^A-Za-z0-9_.-]+`).ReplaceAllString(t.Name(), "_")
	if root := os.Getenv(LogDirEnv); root != "" {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dir, err := os.MkdirTemp("", "legion-kind-rig-"+name+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the rig's evidence goes to %s, which outlives the test", dir)
	return dir
}

// RepositoryRoot is the checkout this test runs in: the nearest directory above the working
// directory that holds the rig's library, which a kind test reads its repository's own files from.
func RepositoryRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "scripts", "e2e", "lib", "kind-sandbox.sh")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no directory above the test's holds scripts/e2e/lib/kind-sandbox.sh")
		}
		dir = parent
	}
}

// freePort is a port of 127.0.0.1 nothing listens on now.
func freePort(t testing.TB) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// gateway is the kind network's IPv4 gateway: this host's address on the network the node is on,
// which a pod's traffic to it leaves the node for.
func gateway(t testing.TB) string {
	t.Helper()
	out, err := dockerOutput(context.Background(), "network", "inspect", "kind", "--format",
		`{{range .IPAM.Config}}{{.Subnet}} {{.Gateway}}{{"\n"}}{{end}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		subnet, gateway, _ := strings.Cut(strings.TrimSpace(line), " ")
		_, network, err := net.ParseCIDR(subnet)
		if err != nil || network.IP.To4() == nil {
			continue
		}
		if ip := net.ParseIP(gateway); ip != nil && ip.To4() != nil {
			return ip.String()
		}
		first := network.IP.To4()
		return net.IPv4(first[0], first[1], first[2], first[3]+1).String()
	}
	t.Fatalf("the kind network has no IPv4 subnet: %s", out)
	return ""
}

// lineLogger logs each line written to it as a line of the test's log, with a prefix.
type lineLogger struct {
	t       testing.TB
	prefix  string
	pending []byte
}

func (l *lineLogger) Write(b []byte) (int, error) {
	l.pending = append(l.pending, b...)
	for {
		i := bytes.IndexByte(l.pending, '\n')
		if i < 0 {
			return len(b), nil
		}
		l.t.Log(l.prefix + string(l.pending[:i]))
		l.pending = l.pending[i+1:]
	}
}

func (l *lineLogger) flush() {
	if len(l.pending) > 0 {
		l.t.Log(l.prefix + string(l.pending))
		l.pending = nil
	}
}
