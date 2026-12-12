//go:build linux

// Package heldroute holds the two checks of the post-cut provisioning route, TestHeldTopologyRoute
// and TestHeldLowerRoute (INFRA-7052 Verification's storage-v-held-topology and
// storage-v-held-lower). Each fixture is a stack of real processes of its own: three external
// nats-server 2.15.3 members of the pinned release as one cluster, two candidate brokers
// (cmd/cipherd) answering the NATS auth callout and the hold's routes, the dev OIDC issuer writing
// every identity's platform token, and an isolated Postgres database. A setup admin, a static user
// of the rendered authorization, makes the fixture's starting stores and is then removed from the
// authorization with every server restarted, so no connection of it survives the cut. The CLI's own
// commands run through heldcmd.Run, the routing cmd/envoy-infra runs them through, on
// writerhold.NewDeps with holdnative's host, the one seam this package gives them; nothing here
// stands in for a command or an authorization answer. After each hold ends, the head listener
// variants and the head Dispatch server start and report the deployed topology on /healthz.
package heldroute

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/operatorname"
	"github.com/sjawhar/envoy/infra/streams"
	infratopology "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/heldcmd"
	"github.com/sjawhar/envoy/infra/writerhold/holdnative"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/topology"
)

// The pinned nats-server release both checks run: its version, and the SHA-256 of the binary X's
// @nats_server_2_15_3 declaration extracts for each architecture, as
// holdnative/holddriver/testdata/nats-server-releases.json pins them.
const natsVersion = "2.15.3"

var natsBinarySHA256 = map[string]string{
	"amd64": "c1a56aca1f0210120dd816a345a7da7561ad0adee9bcac59e1be5d7d111031f2",
	"arm64": "164cd17d29ed9ec762140c7389bc7d5e0d5bde04da1bad880fc276311c1dcc0b",
}

// The identities of a stack. The issuer writes each one's platform token for the NATS audience,
// and the brokers' BROKER_NATS_SERVICES names each, by its ServiceAccount: the operator and the
// hold's probe, the topology service of the fixed-mode consumer apply, the JetStream reader of the
// readbacks, the three listener variants and Dispatch.
const (
	natsAudience     = "envoy-nats"
	brokerAudience   = "envoy-broker-heldroute"
	operatorAccount  = "system:serviceaccount:envoy-operator:envoy-operator"
	probeAccount     = "system:serviceaccount:envoy-operator:envoy-hold-probe"
	topologyAccount  = "system:serviceaccount:envoy-operator:envoy-topology"
	jsreadAccount    = "system:serviceaccount:legion:legion-jsread"
	listenerAccount  = "system:serviceaccount:envoy:heldroute-listener"
	githubAccount    = "system:serviceaccount:envoy:heldroute-github"
	edgeAccount      = "system:serviceaccount:envoy:heldroute-edge"
	dispatchAccount  = "system:serviceaccount:dispatch:heldroute-dispatch"
	listenerMachine  = "heldroute-listener"
	githubMachine    = "heldroute-github"
	edgeMachine      = "heldroute-edge"
	edgeProject      = "INFRA"
	dispatchMachine  = "heldroute-dispatch"
	signingKeySecret = "projects/heldroute/secrets/" + writerhold.SigningKeySecret
	brokerCluster    = "heldroute-cluster"
	brokerNamespace  = "envoy"
	brokerDeployment = "envoy-broker"
)

// largeFileStoreLimit is each member's max_file_store, testnats.LargeFileStoreLimit's 1 TiB:
// nats-server takes an explicit limit as given, with no read of the disk, and every declared
// store reserves its byte limit on each of its three copies, so the 22 stores of
// topology.Declared() fit where the disk alone would refuse their reservations.
const largeFileStoreLimit = "1Ti"

// The bounds of a stack: its start (databases, cluster, issuer, brokers, row, seed and the cut),
// one CLI command (a hold's set restarts each of the three servers), and a serving process's
// report of the topology (the listener reads it at its start and every 30 seconds).
const (
	stackStartWithin = 8 * time.Minute
	commandWithin    = 12 * time.Minute
	reportWithin     = 3 * time.Minute
)

// fixtureSlots bounds the stacks that run at once across both checks: each is five processes and
// three stores of its own, and both checks' fixtures run beside each other within one test
// target's time.
var fixtureSlots = make(chan struct{}, 3)

// declaredSettings are the deployment settings every streams command of a fixture runs with, and
// the copies it reads from the fixture's three-member cluster: three copies, the notification
// stream's declared byte limit and the default session age, so the declared set a command applies
// is the table's.
func declaredSettings(t *testing.T) streamset.Settings {
	t.Helper()
	notifications := declaredRow(t, topology.Stream)
	return streamset.Settings{Replicas: 3, StreamMaxBytes: notifications.Config().MaxBytes, SessionMaxAge: topology.DefaultInputs().SessionMaxAge}
}

// settingsArgs are settings as a streams command's flags: the byte limit and the session age. The
// copies are no flag: the command reads them from the hub.
func settingsArgs(settings streamset.Settings) []string {
	return []string{"--stream-max-bytes", strconv.FormatInt(settings.StreamMaxBytes, 10), "--session-max-age", settings.SessionMaxAge.String()}
}

// declaredRow is the row of topology.Declared() whose backing stream is name, failing t when the
// table declares none: a check of a store the head does not declare fails rather than skips.
func declaredRow(t *testing.T, name string) topology.Store {
	t.Helper()
	for _, row := range topology.Declared() {
		if row.Name() == name {
			return row
		}
	}
	t.Fatalf("topology.Declared() declares no store backed by %s at this head", name)
	return topology.Store{}
}

// declaredStream is the declared stream named name as the streams commands apply it under
// settings (streamset.Declared): its table row at the deployment's copies.
func declaredStream(t *testing.T, settings streamset.Settings, name string) streamset.Stream {
	t.Helper()
	stream, ok := streamset.Find(streamset.Declared(settings), name)
	if !ok {
		t.Fatalf("the declared set holds no %s", name)
	}
	return stream
}

// declaredNames are the backing streams of every row of topology.Declared(), in the table's order.
func declaredNames() []string {
	var names []string
	for _, row := range topology.Declared() {
		names = append(names, row.Name())
	}
	return names
}

// appliedStamps are the topology stamps a completed route leaves on every store: this head's
// topology.Version and the digest of the default inputs the fixtures' settings give.
func appliedStamps() (version, inputs string) {
	return topology.Version, topology.InputsDigest(topology.DefaultInputs())
}

// previousVersion is the topology version before this head's: every fixture's starting stores
// carry it, so a route's update must stamp each store, and a store a refused route leaves keeps it.
func previousVersion(t *testing.T) string {
	t.Helper()
	version, err := strconv.Atoi(topology.Version)
	if err != nil || version < 2 {
		t.Fatalf("topology.Version %q is no number above 1, so no older version can be stamped", topology.Version)
	}
	return strconv.Itoa(version - 1)
}

// resources are the declared Bazel runfiles and the Postgres server both checks need, each
// binary with its SHA-256, and the candidate revision.
type resources struct {
	pgDSN                                          string
	nats, cipherd, issuer, listener, dispatch, sha string
	paths, digests                                 map[string]string
	revision                                       string
}

// requireResources resolves every resource the checks need and fails t, never skipping, when one
// is missing: Postgres (BROKER_TEST_DATABASE_URL, else LEGION_TEST_PG_DSN or DATABASE_URL), the
// candidate broker, issuer, listener and Dispatch binaries, and the pinned nats-server, whose
// SHA-256 and version it checks. It logs the candidate revision (GITHUB_SHA) and each binary's path
// and SHA-256.
func requireResources(t *testing.T) resources {
	t.Helper()
	var res resources
	for _, key := range []string{"BROKER_TEST_DATABASE_URL", "LEGION_TEST_PG_DSN", "DATABASE_URL"} {
		if res.pgDSN = strings.TrimSpace(os.Getenv(key)); res.pgDSN != "" {
			break
		}
	}
	if res.pgDSN == "" {
		t.Fatalf("the held route requires BROKER_TEST_DATABASE_URL (or LEGION_TEST_PG_DSN / DATABASE_URL)")
	}
	res.paths, res.digests = map[string]string{}, map[string]string{}
	for _, binary := range []struct {
		name, env string
		path      *string
	}{
		{"cipherd", "HELDROUTE_CIPHERD", &res.cipherd},
		{"dev-oidc-issuer", "HELDROUTE_OIDC_ISSUER", &res.issuer},
		{"listener", "HELDROUTE_LISTENER", &res.listener},
		{"dispatch", "HELDROUTE_DISPATCH", &res.dispatch},
	} {
		rootpath := strings.TrimSpace(os.Getenv(binary.env))
		if rootpath == "" {
			t.Fatalf("%s must name the declared Bazel runfile of %s", binary.env, binary.name)
		}
		*binary.path = requireExecutable(t, binary.name, testcheckout.Runfile(rootpath))
		res.paths[binary.name], res.digests[binary.name] = *binary.path, fileDigest(t, binary.name, *binary.path)
	}
	res.nats = declaredNATSServer(t)
	res.sha = fileDigest(t, "nats-server", res.nats)
	res.paths["nats-server"], res.digests["nats-server"] = res.nats, res.sha
	res.revision = strings.TrimSpace(os.Getenv("GITHUB_SHA"))
	if res.revision == "" {
		res.revision = "unknown (GITHUB_SHA is unset)"
	}
	t.Logf("candidate_revision=%s", res.revision)
	for _, name := range slices.Sorted(maps.Keys(res.paths)) {
		t.Logf("candidate binary=%s path=%s sha256=%s", name, res.paths[name], res.digests[name])
	}
	return res
}

// declaredNATSServer is the nats-server binary Bazel extracted from the pinned release, which
// HELDROUTE_NATS_2_15_3 names by its rlocationpath: it downloads nothing, and it fails t unless the
// binary's SHA-256 is the pin's for this architecture and `nats-server -v` names the release.
// rlocationpath already holds the external repository, so it is joined to the runfiles root.
func declaredNATSServer(t *testing.T) string {
	t.Helper()
	rloc := strings.TrimSpace(os.Getenv("HELDROUTE_NATS_2_15_3"))
	if rloc == "" {
		t.Fatalf("HELDROUTE_NATS_2_15_3 must name the declared nats-server %s runfile", natsVersion)
	}
	path := rloc
	if !filepath.IsAbs(rloc) {
		path = ""
		for _, root := range []string{os.Getenv("TEST_SRCDIR"), os.Getenv("RUNFILES_DIR")} {
			if root == "" {
				continue
			}
			if candidate := filepath.Join(root, rloc); fileExists(candidate) {
				path = candidate
				break
			}
		}
	}
	path = requireExecutable(t, "nats-server", path)
	want, ok := natsBinarySHA256[runtime.GOARCH]
	if !ok {
		t.Fatalf("no pinned nats-server %s binary for linux-%s", natsVersion, runtime.GOARCH)
	}
	if got := fileDigest(t, "nats-server", path); got != want {
		t.Fatalf("nats-server %s binary SHA-256 is %s, want the pinned %s", natsVersion, got, want)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-v").CombinedOutput()
	if version := strings.TrimSpace(string(out)); err != nil || version != "nats-server: v"+natsVersion {
		t.Fatalf("nats-server -v answered %q (%v), want nats-server: v%s", version, err, natsVersion)
	}
	t.Logf("nats-server binary_version=v%s verified_binary_sha256=%s path=%s", natsVersion, want, path)
	return path
}

// requireExecutable is path made absolute, failing t unless it is an executable regular file.
func requireExecutable(t *testing.T, name, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s is missing or not an executable regular file: %q (%v)", name, path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("%s's path %q: %v", name, path, err)
	}
	return abs
}

// fileExists reports whether a stat of path succeeds.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// fileDigest is the lowercase hex SHA-256 of path's bytes.
func fileDigest(t *testing.T, name, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatalf("hash %s: %v", name, err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// natsServer is one declared member of a stack's cluster.
type natsServer struct {
	name                                 string
	clientPort, monitorPort, clusterPort int
	storeDir                             string
}

// stack is one fixture's real processes and the readings and commands the checks run on them.
type stack struct {
	t          *testing.T
	res        resources
	settings   streamset.Settings
	run        *holdnative.Run
	host       *holdnative.Host
	servers    []natsServer
	configDir  string
	http       *http.Client
	keys       map[string]string // the callout's and the setup admin's key files and public keys
	tokens     map[string]string // each identity's token file for the NATS audience
	edgeToken  string            // the edge listener's token file for the broker's audience
	issuerURL  string
	verifyKeys string
	brokerDB   string
	dispatchDB string
	brokers    holdnative.Brokers
	brokerURL  string
	digest     string // the candidate broker's sha256:<hex>, the serving broker's checked digest
	started    int    // the serving processes started, for their unique names
}

// startStack starts one fixture's stack: its databases, its cluster with the setup admin in the
// rendered authorization, the issuer, the signing key, the two brokers and the bootstrap row. seed
// makes the fixture's starting stores as the setup admin; their names and placements are retained
// before its connection closes. The cut then renders the authorization without the admin and with
// the hub's streamsOperatorMade input on, restarts every server, and requires the admin refused,
// the auth service answering and the seeded stores readable before any hold. Every process stops,
// and the databases are dropped, when t ends.
func startStack(t *testing.T, res resources, seed func(ctx context.Context, a *admin)) *stack {
	t.Helper()
	fixtureSlots <- struct{}{}
	t.Cleanup(func() { <-fixtureSlots })
	ctx, cancel := context.WithTimeout(t.Context(), stackStartWithin)
	defer cancel()
	s := &stack{t: t, res: res, settings: declaredSettings(t), keys: map[string]string{}, tokens: map[string]string{},
		http: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}}
	// The databases first, so each is dropped only after the run's processes stop (t.Cleanup's
	// order). Each is created without JIT (testdb.WithoutJIT), as production's are.
	s.brokerDB = testdb.DatabaseOn(t, res.pgDSN, "", "heldroute_broker", "pool_max_conns=10")
	s.dispatchDB = testdb.DatabaseOn(t, res.pgDSN, "", "heldroute_dispatch")
	run, err := holdnative.NewRun(t.TempDir())
	if err != nil {
		t.Fatalf("create the stack's run: %v", err)
	}
	s.run = run
	t.Cleanup(func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 45*time.Second)
		defer stop()
		if err := run.Stop(stopCtx, 5*time.Second); err != nil {
			t.Errorf("stop the stack's processes (their logs stay in %s): %v", run.Dir(), err)
		}
	})
	s.makeKeys()
	s.startCluster(ctx)
	s.startIssuer(ctx)
	s.keygen(ctx)
	s.startBrokers(ctx)
	s.bootstrap(ctx)
	a := s.connectAdmin(ctx)
	seed(ctx, a)
	seeded := s.rememberSeededStores(ctx, a.nc)
	a.nc.Close()
	s.cut(ctx, seeded)
	s.logVersions(ctx)
	return s
}

// makeKeys writes the auth callout's three keys (the service user's, the issuer account's and the
// xkey) and the setup admin's user key, each seed in a private file of the run.
func (s *stack) makeKeys() {
	dir := filepath.Join(s.run.Dir(), "keys-nats")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatalf("create the key directory: %v", err)
	}
	for _, spec := range []struct {
		name   string
		create func() (nkeys.KeyPair, error)
	}{
		{"service", nkeys.CreateUser},
		{"issuer", nkeys.CreateAccount},
		{"xkey", nkeys.CreateCurveKeys},
		{"admin", nkeys.CreateUser},
	} {
		pair, err := spec.create()
		if err != nil {
			s.t.Fatalf("make the %s key: %v", spec.name, err)
		}
		seed, err := pair.Seed()
		if err != nil {
			s.t.Fatalf("read the %s key's seed: %v", spec.name, err)
		}
		public, err := pair.PublicKey()
		if err != nil {
			s.t.Fatalf("read the %s key's public half: %v", spec.name, err)
		}
		file := filepath.Join(dir, spec.name+".seed")
		if err := os.WriteFile(file, append(seed, '\n'), 0o600); err != nil {
			s.t.Fatalf("write the %s key: %v", spec.name, err)
		}
		s.keys[spec.name+".file"], s.keys[spec.name+".public"] = file, public
	}
}

// authorization is the rendered auth.conf: the auth service's user and the callout, and, before
// the cut, the setup admin, a static user publishing and subscribing every subject. After the cut
// the hub's streamsOperatorMade input is on (core.Authorization.StreamsOperatorMade) and the admin
// is gone.
func (s *stack) authorization(withAdmin bool) string {
	users := []core.User{{
		Name:      "envoy-auth",
		NKey:      s.keys["service.public"],
		Publish:   &core.Rules{Allow: []string{core.CalloutReplyPrefix + ">"}},
		Subscribe: &core.Rules{Allow: []string{core.CalloutRequestSubject}},
	}}
	if withAdmin {
		users = append(users, core.User{Name: "heldroute-setup-admin", NKey: s.keys["admin.public"],
			Publish: &core.Rules{Allow: []string{">"}}, Subscribe: &core.Rules{Allow: []string{">"}}})
	}
	auth := core.Authorization{
		Users:               users,
		Callout:             &core.AuthCallout{Issuer: s.keys["issuer.public"], XKey: s.keys["xkey.public"], ServiceUser: "envoy-auth"},
		StreamsOperatorMade: !withAdmin,
	}
	text, err := auth.Render([]string{"auth.conf of the held route's external-process cluster"})
	if err != nil {
		s.t.Fatalf("render auth.conf: %v", err)
	}
	return text
}

// natsConf is every member's configuration, each member's own name, ports and store from its
// environment, as holdnative's host takes it.
const natsConf = `{
  include auth.conf;
  "listen": $HELD_NATS_CLIENT_ADDR,
  "http": $HELD_NATS_MONITOR_ADDR,
  "server_name": $HELD_NATS_SERVER_NAME,
  "cluster": {
    "authorization": {
      "password": $HELD_NATS_ROUTE_PASSWORD,
      "user": "route"
    },
    "listen": $HELD_NATS_CLUSTER_ADDR,
    "name": "envoy-nats",
    "no_advertise": true,
    "ping_interval": "30s",
    "ping_max": 2,
    "routes": $HELD_NATS_ROUTE_URLS
  },
  "jetstream": {
    "max_file_store": ` + largeFileStoreLimit + `,
    "max_memory_store": 0,
    "store_dir": $HELD_NATS_STORE_DIR
  },
  "lame_duck_duration": "30s",
  "lame_duck_grace_period": "10s"
}
`

// startCluster writes the configuration, declares the three members to holdnative's host, starts
// them and waits for each member's sockets and the cluster's meta quorum.
func (s *stack) startCluster(ctx context.Context) {
	const count = 3
	ports, err := reserveDistinctPorts(count * 3)
	if err != nil {
		s.t.Fatalf("reserve loopback ports: %v", err)
	}
	routePass := randomHex(s.t, 16)
	s.servers = make([]natsServer, count)
	routes := make([]string, count)
	for i := range count {
		name := fmt.Sprintf("envoy-nats-%d", i)
		store := filepath.Join(s.run.Dir(), "stores", name)
		if err := os.MkdirAll(store, 0o700); err != nil {
			s.t.Fatalf("create %s's store: %v", name, err)
		}
		s.servers[i] = natsServer{name: name, clientPort: ports[i*3], monitorPort: ports[i*3+1], clusterPort: ports[i*3+2], storeDir: store}
		routes[i] = strconv.Quote(fmt.Sprintf("nats-route://route:%s@127.0.0.1:%d", routePass, ports[i*3+2]))
	}
	s.configDir = filepath.Join(s.run.Dir(), "nats-config")
	if err := os.MkdirAll(s.configDir, 0o700); err != nil {
		s.t.Fatalf("create the configuration directory: %v", err)
	}
	s.writeConfig("nats.conf", natsConf)
	s.writeConfig("auth.conf", s.authorization(true))
	declared := make([]holdnative.Server, count)
	for i, server := range s.servers {
		declared[i] = holdnative.Server{
			Name: server.name,
			Env: []string{
				"HELD_NATS_SERVER_NAME=" + strconv.Quote(server.name),
				"HELD_NATS_CLIENT_ADDR=" + strconv.Quote(fmt.Sprintf("127.0.0.1:%d", server.clientPort)),
				"HELD_NATS_MONITOR_ADDR=" + strconv.Quote(fmt.Sprintf("127.0.0.1:%d", server.monitorPort)),
				"HELD_NATS_CLUSTER_ADDR=" + strconv.Quote(fmt.Sprintf("127.0.0.1:%d", server.clusterPort)),
				"HELD_NATS_STORE_DIR=" + strconv.Quote(server.storeDir),
				"HELD_NATS_ROUTE_URLS=[" + strings.Join(routes, ", ") + "]",
				"HELD_NATS_ROUTE_PASSWORD=" + strconv.Quote(routePass),
			},
			ClientPort:  server.clientPort,
			MonitorPort: server.monitorPort,
		}
	}
	host, err := holdnative.NewHost(s.run, holdnative.HostConfig{Binary: s.res.nats, Version: natsVersion, ConfigDir: s.configDir,
		ConfigFile: "nats.conf", Servers: declared})
	if err != nil {
		s.t.Fatalf("declare the cluster to holdnative's host: %v", err)
	}
	s.host = host
	for _, server := range s.servers {
		if _, err := s.process(server.name).Start(ctx); err != nil {
			s.t.Fatalf("start %s: %v", server.name, err)
		}
	}
	s.awaitMembers(ctx)
}

// writeConfig writes one file of the members' configuration directory.
func (s *stack) writeConfig(name, text string) {
	if err := os.WriteFile(filepath.Join(s.configDir, name), []byte(text), 0o600); err != nil {
		s.t.Fatalf("write %s: %v", name, err)
	}
}

// process is the declared member name's process.
func (s *stack) process(name string) *holdnative.Process {
	p, err := s.host.Process(name)
	if err != nil {
		s.t.Fatalf("member %s: %v", name, err)
	}
	return p
}

// awaitMembers waits for each member's client and monitoring sockets and the cluster's meta
// quorum: every member routed to both others and naming one meta leader in one term.
func (s *stack) awaitMembers(ctx context.Context) {
	for _, server := range s.servers {
		within, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.process(server.name).WaitListening(within, server.clientPort)
		if err == nil {
			err = s.process(server.name).WaitListening(within, server.monitorPort)
		}
		cancel()
		if err != nil {
			s.t.Fatalf("%s's sockets: %v", server.name, err)
		}
	}
	within, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := waitUntil(within, 150*time.Millisecond, "the cluster's meta quorum", func() bool {
		leader, term := "", uint64(0)
		for _, server := range s.servers {
			monitor := s.monitor(server)
			var routes writerhold.Routez
			if err := monitor.Get(within, "/routez", &routes); err != nil || len(routes.Routes) < len(s.servers)-1 {
				return false
			}
			var raft writerhold.Raftz
			if err := monitor.Get(within, "/raftz?group=_meta_", &raft); err != nil {
				return false
			}
			found := false
			for _, groups := range raft {
				if group, ok := groups["_meta_"]; ok && group.Leader != "" {
					if leader == "" {
						leader, term = group.Leader, group.Term
					} else if leader != group.Leader || term != group.Term {
						return false
					}
					found = true
				}
			}
			if !found {
				return false
			}
		}
		return leader != ""
	})
	if err != nil {
		s.t.Fatal(err)
	}
}

// monitor is server's monitoring endpoint.
func (s *stack) monitor(server natsServer) writerhold.Monitor {
	return writerhold.NewHTTPMonitor(fmt.Sprintf("http://127.0.0.1:%d", server.monitorPort), s.http)
}

// natsURLs are the members' client URLs.
func (s *stack) natsURLs() []string {
	urls := make([]string, len(s.servers))
	for i, server := range s.servers {
		urls[i] = fmt.Sprintf("nats://127.0.0.1:%d", server.clientPort)
	}
	return urls
}

var issuerURLPattern = regexp.MustCompile(`issuer listening url=(http://127\.0\.0\.1:[0-9]+)`)

// startIssuer starts the dev OIDC issuer, writing each identity's platform token for the NATS
// audience, the edge listener's for the broker's audience, and serving the brokers' sign-in code
// flow, and waits for its URL and socket.
func (s *stack) startIssuer(ctx context.Context) {
	dir := filepath.Join(s.run.Dir(), "issuer")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatalf("create the issuer's directory: %v", err)
	}
	signin := filepath.Join(dir, "signin-secret")
	if err := os.WriteFile(signin, []byte(randomHex(s.t, 32)), 0o600); err != nil {
		s.t.Fatalf("write the sign-in secret: %v", err)
	}
	var args []string
	for i, account := range []string{operatorAccount, probeAccount, topologyAccount, jsreadAccount, listenerAccount, githubAccount, edgeAccount, dispatchAccount} {
		file := filepath.Join(dir, fmt.Sprintf("nats-%d.token", i))
		s.tokens[account] = file
		args = append(args, "--token", natsAudience+"="+account+"="+file)
	}
	s.edgeToken = filepath.Join(dir, "edge-broker.token")
	args = append(args, "--token", brokerAudience+"="+edgeAccount+"="+s.edgeToken,
		"--code-flow", "heldroute-signin="+signin+"=http://127.0.0.1/signin/callback", "--sign-in-as", "approver@example.invalid")
	proc, err := s.run.NewProcess(holdnative.Command{Name: "dev-oidc-issuer", Path: s.res.issuer, Dir: dir, Args: args, Env: []string{"PATH=/usr/bin:/bin"}})
	if err != nil {
		s.t.Fatalf("declare the issuer: %v", err)
	}
	id, err := proc.Start(ctx)
	if err != nil {
		s.t.Fatalf("start the issuer: %v", err)
	}
	within, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := waitUntil(within, 50*time.Millisecond, "the issuer's URL", func() bool {
		raw, _ := os.ReadFile(id.LogPath)
		if m := issuerURLPattern.FindSubmatch(raw); len(m) == 2 {
			s.issuerURL = string(m[1])
			return true
		}
		return false
	}); err != nil {
		s.t.Fatal(err)
	}
	u, err := url.Parse(s.issuerURL)
	if err != nil {
		s.t.Fatalf("parse the issuer's URL %q: %v", s.issuerURL, err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		s.t.Fatalf("the issuer's port in %q: %v", s.issuerURL, err)
	}
	if err := proc.WaitListening(within, port); err != nil {
		s.t.Fatalf("the issuer's socket: %v", err)
	}
	if err := waitUntil(within, 50*time.Millisecond, "the issuer's token files", func() bool {
		for _, file := range append(slices.Collect(maps.Values(s.tokens)), s.edgeToken) {
			if !fileExists(file) {
				return false
			}
		}
		return true
	}); err != nil {
		s.t.Fatal(err)
	}
}

// keygen runs `envoy-infra hold keygen`, the CLI's own, into the run's key store, and keeps the
// public half it prints for the brokers and every command's --verify-keys.
func (s *stack) keygen(ctx context.Context) {
	var stdout, stderr bytes.Buffer
	code, routed := heldcmd.Run(ctx, "hold", []string{"keygen", "--signing-key-secret", signingKeySecret}, &stdout, &stderr, writerhold.NewDeps(s.run.Keys, nil, nil))
	if !routed || code != 0 {
		s.t.Fatalf("hold keygen exited %d (routed %t): %s", code, routed, strings.TrimSpace(stderr.String()))
	}
	if s.verifyKeys = strings.TrimSpace(stdout.String()); s.verifyKeys == "" {
		s.t.Fatal("hold keygen printed no public key")
	}
}

// startBrokers starts the two candidate broker replicas on the one database, each answering the
// NATS auth callout with BROKER_NATS_STREAMS_OPERATOR_MADE on and reading the hold row, and waits
// for each one's addresses, its answering callout and its /healthz.
func (s *stack) startBrokers(ctx context.Context) {
	dir := filepath.Join(s.run.Dir(), "brokers")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatalf("create the brokers' directory: %v", err)
	}
	secrets := filepath.Join(dir, "memory-secrets.json")
	if err := os.WriteFile(secrets, []byte(`{"secrets":[]}`+"\n"), 0o600); err != nil {
		s.t.Fatalf("write the brokers' secrets file: %v", err)
	}
	services := strings.Join([]string{
		"operator/-/*=" + operatorAccount,
		"probe/-/*=" + probeAccount,
		"topology/-/*=" + topologyAccount,
		"jsread/-/*=" + jsreadAccount,
		"listener/" + listenerMachine + "/*=" + listenerAccount,
		"webhook-listener/" + githubMachine + "/*=" + githubAccount,
		"edge-listener/" + edgeMachine + "/" + edgeProject + "=" + edgeAccount,
		"dispatch/" + dispatchMachine + "/*=" + dispatchAccount,
	}, " ")
	s.digest = "sha256:" + s.res.digests["cipherd"]
	var replicas []holdnative.Broker
	for i := range 2 {
		name := fmt.Sprintf("broker-%d", i)
		proc, err := s.run.NewProcess(holdnative.Command{Name: name, Path: s.res.cipherd, Dir: dir, Env: []string{
			"PATH=/usr/bin:/bin",
			"BROKER_DATABASE_URL=" + s.brokerDB,
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_DRAIN_SECONDS=0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + secrets,
			"BROKER_SECRETS_PREFIX=envoy-heldroute/",
			"BROKER_SIGNIN_ISSUER=" + s.issuerURL,
			"BROKER_SIGNIN_CLIENT_ID=heldroute-signin",
			"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + filepath.Join(s.run.Dir(), "issuer", "signin-secret"),
			"BROKER_SIGNIN_DOMAIN=example.invalid",
			"BROKER_K8S_OIDC_ISSUER=" + s.issuerURL,
			"BROKER_K8S_OIDC_AUDIENCE=" + brokerAudience,
			"BROKER_NATS_URLS=" + strings.Join(s.natsURLs(), ","),
			"BROKER_NATS_SEED_FILE=" + s.keys["service.file"],
			"BROKER_NATS_ISSUER_SEED_FILE=" + s.keys["issuer.file"],
			"BROKER_NATS_XKEY_SEED_FILE=" + s.keys["xkey.file"],
			"BROKER_NATS_K8S_AUDIENCE=" + natsAudience,
			"BROKER_NATS_SERVICES=" + services,
			"BROKER_NATS_HOLD_READ=true",
			"BROKER_NATS_HOLD_SIGNING_KEYS=" + s.verifyKeys,
			"BROKER_NATS_STREAMS_OPERATOR_MADE=true",
		}})
		if err != nil {
			s.t.Fatalf("declare %s: %v", name, err)
		}
		id, err := proc.Start(ctx)
		if err != nil {
			s.t.Fatalf("start %s: %v", name, err)
		}
		port := s.awaitBroker(ctx, name, proc, id)
		replicas = append(replicas, holdnative.Broker{Process: proc, Port: port})
		if s.brokerURL == "" {
			s.brokerURL = fmt.Sprintf("http://127.0.0.1:%d", port)
		}
	}
	s.brokers = holdnative.Brokers{Cluster: brokerCluster, Namespace: brokerNamespace, Deployment: brokerDeployment, Replicas: replicas}
}

// awaitBroker waits for a broker's log to name its HTTP and metrics addresses and its answering
// callout, then for its own HTTP socket and a 200 /healthz, and returns its HTTP port.
func (s *stack) awaitBroker(ctx context.Context, name string, proc *holdnative.Process, id holdnative.Identity) int {
	within, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var addr string
	err := waitUntil(within, 100*time.Millisecond, name+" listening and answering the callout", func() bool {
		raw, _ := os.ReadFile(id.LogPath)
		answering, metrics := false, false
		for _, line := range strings.Split(string(raw), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(strings.TrimSpace(line)), &record) != nil {
				answering = answering || strings.Contains(line, "the NATS auth service is answering")
				continue
			}
			message, _ := record["msg"].(string)
			if message == "" {
				message, _ = record["message"].(string)
			}
			switch {
			case message == "broker listening":
				addr, _ = record["addr"].(string)
			case message == "broker metrics listening":
				metrics = true
			case strings.Contains(message, "the NATS auth service is answering"):
				answering = true
			}
		}
		return addr != "" && metrics && answering
	})
	if err != nil {
		s.t.Fatalf("%v (log %s)", err, id.LogPath)
	}
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		s.t.Fatalf("%s's address %q: %v", name, addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		s.t.Fatalf("%s's port %q: %v", name, portText, err)
	}
	if err := proc.WaitListening(within, port); err != nil {
		s.t.Fatalf("%s's HTTP socket: %v", name, err)
	}
	resp, err := s.http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
	if err != nil {
		s.t.Fatalf("%s /healthz: %v", name, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.t.Fatalf("%s /healthz answered %d", name, resp.StatusCode)
	}
	return port
}

// bootstrap writes the hold's first row, released, with `envoy-infra hold restore --bootstrap`.
func (s *stack) bootstrap(ctx context.Context) {
	if r := s.command(ctx, "hold", []string{"restore", "--bootstrap", "--reason", "the held route's bootstrap row"}, s.holdFlags()); r.code != 0 {
		s.t.Fatalf("hold restore --bootstrap exited %d: %s", r.code, r.stderr)
	}
}

// rememberSeededStores retains the complete seeded catalog's placements before the admin closes.
// Monitoring must account for each store's configured copies before its hosting members are kept;
// an intentionally absent store is not expected, and a one-copy store has only one hosting member.
func (s *stack) rememberSeededStores(ctx context.Context, nc *nats.Conn) map[string][]string {
	infos, _, err := streams.ListStreams(ctx, nc, nil)
	if err != nil {
		s.t.Fatalf("read the seeded stores before the cut: %v", err)
	}
	if len(infos) == 0 {
		s.t.Fatal("the seeded fixture holds no stores before the cut")
	}
	var seeded map[string][]string
	if err := waitUntil(ctx, 200*time.Millisecond, "the seeded stores' complete placements", func() bool {
		placed := make(map[string][]string, len(infos))
		for _, server := range s.servers {
			led, err := s.jszLeaders(ctx, server)
			if err != nil {
				return false
			}
			for _, info := range infos {
				leader, present := led[info.Config.Name]
				if !present {
					continue
				}
				if info.Config.Replicas > 1 && leader == "" {
					return false
				}
				placed[info.Config.Name] = append(placed[info.Config.Name], server.name)
			}
		}
		for _, info := range infos {
			if len(placed[info.Config.Name]) != info.Config.Replicas {
				return false
			}
		}
		seeded = placed
		return true
	}); err != nil {
		s.t.Fatal(err)
	}
	return seeded
}

// cut removes the setup admin from the rendered authorization and turns the hub's
// streamsOperatorMade input on, restarts each member through holdnative's host, so the admin's
// connections end with their servers, waits for the cluster and the seeded placements' leaders,
// requires each seeded store readable as JSRead, and requires the admin's credential refused.
func (s *stack) cut(ctx context.Context, seeded map[string][]string) {
	s.writeConfig("auth.conf", s.authorization(false))
	for _, server := range s.servers {
		if _, err := s.host.Restart(ctx, server.name, 2*time.Minute); err != nil {
			s.t.Fatalf("restart %s at the cut: %v", server.name, err)
		}
	}
	s.awaitMembers(ctx)
	s.awaitStreamLeaders(ctx, seeded)
	s.requireSeededReadable(ctx, seeded)
	credential, err := nats.NkeyOptionFromSeed(s.keys["admin.file"])
	if err != nil {
		s.t.Fatalf("read the setup admin's key: %v", err)
	}
	nc, err := nats.Connect(strings.Join(s.natsURLs(), ","), credential, nats.Name("heldroute setup admin after the cut"), nats.Timeout(10*time.Second), nats.MaxReconnects(0))
	if err == nil {
		nc.Close()
		s.t.Fatal("the setup admin connected after the cut removed it from the rendered authorization")
	}
	s.t.Logf("the setup admin is refused after the cut: %v", err)
}

// requireSeededReadable waits for the post-cut auth service, then requires each seeded store's
// STREAM.INFO to answer on its own JSRead connection within the same one-minute deadline.
func (s *stack) requireSeededReadable(ctx context.Context, seeded map[string][]string) {
	within, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var nc *nats.Conn
	if err := waitUntil(within, 250*time.Millisecond, "the auth service answering after the cut", func() bool {
		var err error
		nc, err = s.connect(jsreadAccount, natsgrant.JSReadInbox, "heldroute cut check", nil)
		return err == nil
	}); err != nil {
		s.t.Fatal(err)
	}
	defer nc.Close()
	for _, name := range slices.Sorted(maps.Keys(seeded)) {
		_, found, err := writerhold.StreamInfo(within, nc, name)
		if err != nil {
			s.t.Fatalf("read the seeded %s as JSRead after the cut: %v", name, err)
		}
		if !found {
			s.t.Fatalf("the seeded %s is absent after the cut", name)
		}
	}
}

// awaitStreamLeaders waits for every seeded store on each member that hosted it before the cut.
// Replicated stores must name a leader; a one-copy store needs no election, but must be present.
// The expected names and placements never come from the post-cut monitoring view.
func (s *stack) awaitStreamLeaders(ctx context.Context, seeded map[string][]string) {
	within, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := waitUntil(within, 200*time.Millisecond, "the seeded stores' leaders on their hosting members", func() bool {
		for _, server := range s.servers {
			led, err := s.jszLeaders(within, server)
			if err != nil {
				return false
			}
			for name, members := range seeded {
				if !slices.Contains(members, server.name) {
					continue
				}
				leader, present := led[name]
				if !present || (len(members) > 1 && leader == "") {
					return false
				}
			}
		}
		return true
	}); err != nil {
		s.t.Fatal(err)
	}
}

// jszLeaders reads server's /jsz: every stream it holds, with an empty leader when none is reported.
func (s *stack) jszLeaders(ctx context.Context, server natsServer) (map[string]string, error) {
	var body writerhold.Jsz
	if err := s.monitor(server).Get(ctx, "/jsz?accounts=true&streams=true", &body); err != nil {
		return nil, err
	}
	led := map[string]string{}
	for _, account := range body.Accounts {
		for _, stream := range account.Streams {
			led[stream.Name] = stream.Cluster.Leader
		}
	}
	return led, nil
}

// logVersions logs each member's server version and id as its /varz reads them.
func (s *stack) logVersions(ctx context.Context) {
	for _, server := range s.servers {
		var varz writerhold.Varz
		if err := s.monitor(server).Get(ctx, "/varz", &varz); err != nil {
			s.t.Fatalf("%s's /varz: %v", server.name, err)
		}
		if varz.Version != natsVersion {
			s.t.Fatalf("%s runs nats-server %s, want %s", server.name, varz.Version, natsVersion)
		}
		s.t.Logf("server=%s server_id=%s server_version=%s broker_sha256=%s", server.name, varz.ServerID, varz.Version, s.res.digests["cipherd"])
	}
}

// hubFlags are the hold's flags every command takes: the broker, the operator's token, the verify
// keys, the signing key, the hub's client URLs and the probe's token.
func (s *stack) hubFlags() []string {
	flags := []string{"--broker-url", s.brokerURL, "--token-file", s.tokens[operatorAccount], "--verify-keys", s.verifyKeys,
		"--signing-key-secret", signingKeySecret, "--probe-token-file", s.tokens[probeAccount]}
	for _, u := range s.natsURLs() {
		flags = append(flags, "--nats", u)
	}
	return flags
}

// holdFlags are hubFlags and the serving broker's selection, which `hold set` reads.
func (s *stack) holdFlags() []string {
	return append(s.hubFlags(), "--broker-cluster", brokerCluster, "--broker-namespace", brokerNamespace,
		"--broker-deployment", brokerDeployment, "--broker-digest", s.digest)
}

// deps are the commands' Deps: the run's key store, the operator's reach of the hub through
// holdnative's host, and the serving broker's read of the run's broker replicas.
func (s *stack) deps() writerhold.Deps {
	return writerhold.NewDeps(s.run.Keys, func(ctx context.Context, flags writerhold.HubFlags) (*writerhold.Operator, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return writerhold.NewOperator(flags, s.host), nil
	}, s.brokers.Read)
}

// result is one command's exit code and output.
type result struct {
	code           int
	stdout, stderr string
}

func (r result) output() string { return r.stdout + r.stderr }

// command runs `envoy-infra <word> <words> <flags>` through heldcmd.Run on the stack's Deps and
// logs the words, its exit code and its output.
func (s *stack) command(ctx context.Context, word string, words, flags []string) result {
	s.t.Helper()
	var stdout, stderr bytes.Buffer
	code, routed := heldcmd.Run(ctx, word, append(slices.Clone(words), flags...), &stdout, &stderr, s.deps())
	if !routed {
		s.t.Fatalf("heldcmd routes no word %q", word)
	}
	s.t.Logf("envoy-infra %s %s: exit %d\n%s%s", word, strings.Join(words, " "), code, stdout.String(), stderr.String())
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// hold runs `envoy-infra hold <words>` with the hold's flags and the serving broker's selection.
func (s *stack) hold(words ...string) result {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), commandWithin)
	defer cancel()
	return s.command(ctx, "hold", words, s.holdFlags())
}

// streams runs `envoy-infra streams <words>` with the hold's flags and the fixture's settings.
func (s *stack) streams(words ...string) result {
	s.t.Helper()
	return s.streamsWith(s.settings, words...)
}

// streamsWith runs streams under settings, supplying held words a reason before the caller's
// flags, so an explicit reason still wins. Other words keep their command routing and arguments.
func (s *stack) streamsWith(settings streamset.Settings, words ...string) result {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), commandWithin)
	defer cancel()
	if len(words) > 0 {
		switch words[0] {
		case "update", "lower", "census":
			words = slices.Insert(slices.Clone(words), 1, "--reason", "verify the held provisioning route with streams "+words[0])
		}
	}
	return s.command(ctx, "streams", words, append(s.hubFlags(), settingsArgs(settings)...))
}

// records is the operator's client of the hold's routes, reading and verifying under the stack's
// keys.
func (s *stack) records() *holdrecord.Client {
	s.t.Helper()
	flags := writerhold.HubFlags{BrokerURL: s.brokerURL, TokenFile: s.tokens[operatorAccount], VerifyKeys: s.verifyKeys, KeySecret: signingKeySecret, NATS: s.natsURLs()}
	client, err := s.deps().Records(s.t.Context(), flags, false)
	if err != nil {
		s.t.Fatalf("open the hold's records: %v", err)
	}
	return client
}

// row reads the hold row.
func (s *stack) row() holdrecord.Row {
	s.t.Helper()
	row, err := s.records().Row(s.t.Context())
	if err != nil {
		s.t.Fatalf("read the hold row: %v", err)
	}
	return row
}

// journal reads hold id's journal.
func (s *stack) journal(id string) holdrecord.Done {
	s.t.Helper()
	d, _, err := s.records().Journal(s.t.Context(), id)
	if err != nil {
		s.t.Fatalf("read hold %s's journal: %v", id, err)
	}
	return d
}

// journalCommands are hold id's journal entries, each "<command> <state>".
func (s *stack) journalCommands(id string) []string {
	s.t.Helper()
	var out []string
	for _, op := range s.journal(id).Ops {
		out = append(out, op.Command+" "+op.State)
	}
	return out
}

// cohort reads hold id's cohort records.
func (s *stack) cohort(id string) []holdrecord.Record {
	s.t.Helper()
	records, err := s.records().Records(s.t.Context(), id, holdrecord.CohortKind)
	if err != nil {
		s.t.Fatalf("read hold %s's cohort: %v", id, err)
	}
	return records
}

// requireReleased requires the row released under hold id and its journal ended by a done entry
// of end (hold release or hold abort).
func (s *stack) requireReleased(id, end string) {
	s.t.Helper()
	if row := s.row(); row.Phase != natsgrant.OperatorPhaseReleased || row.HoldID != id {
		s.t.Fatalf("the row is %s under hold %q, want released under %s", row.Phase, row.HoldID, id)
	}
	if _, ok := s.journal(id).Latest(end, holdrecord.StateDone); !ok {
		s.t.Fatalf("hold %s's journal holds no done %s: %v", id, end, s.journalCommands(id))
	}
}

// release runs `hold release --hold id` and requires the released row and the ended journal.
func (s *stack) release(id, reason string) {
	s.t.Helper()
	if r := s.hold("release", "--hold", id, "--reason", reason); r.code != 0 {
		s.t.Fatalf("hold release --hold %s exited %d: %s", id, r.code, r.stderr)
	}
	s.requireReleased(id, holdrecord.CommandRelease)
}

// abortFromPrepare runs `hold abort --hold id` on a prepared hold and requires the released row,
// the cohort deleted and the journal showing prepare: no done entry of any command.
func (s *stack) abortFromPrepare(id, reason string) {
	s.t.Helper()
	if r := s.hold("abort", "--hold", id, "--reason", reason); r.code != 0 {
		s.t.Fatalf("hold abort --hold %s exited %d: %s", id, r.code, r.stderr)
	}
	if row := s.row(); row.Phase != natsgrant.OperatorPhaseReleased || row.HoldID != id {
		s.t.Fatalf("after the abort the row is %s under %q, want released under %s", row.Phase, row.HoldID, id)
	}
	if records := s.cohort(id); len(records) != 0 {
		s.t.Fatalf("hold %s's cohort holds %d records after its abort from prepare", id, len(records))
	}
	for _, op := range s.journal(id).Ops {
		if op.State == holdrecord.StateDone {
			s.t.Fatalf("hold %s, aborted from prepare, has a done %s: %v", id, op.Command, s.journalCommands(id))
		}
	}
}

// prepare runs `hold prepare --workflow w` and returns the hold id it prints.
func (s *stack) prepare(w holdrecord.Workflow, reason string) string {
	s.t.Helper()
	r := s.hold("prepare", "--workflow", string(w), "--reason", reason)
	id := strings.TrimSpace(r.stdout)
	if r.code != 0 || id == "" {
		s.t.Fatalf("hold prepare --workflow %s exited %d with hold %q: %s", w, r.code, id, r.stderr)
	}
	return id
}

// connect connects to the hub as account, with its platform token from the issuer's file, its
// replies under inbox, and handler, when given, as its asynchronous error handler.
func (s *stack) connect(account, inbox, name string, handler nats.ErrHandler) (*nats.Conn, error) {
	raw, err := os.ReadFile(s.tokens[account])
	if err != nil {
		return nil, fmt.Errorf("read %s's token: %w", account, err)
	}
	options := []nats.Option{nats.UserInfo(natscred.ServiceUser, strings.TrimSpace(string(raw))), nats.Name(name),
		nats.Timeout(10 * time.Second), nats.MaxReconnects(0)}
	if inbox != "" {
		options = append(options, nats.CustomInboxPrefix(inbox))
	}
	if handler != nil {
		options = append(options, nats.ErrorHandler(handler))
	}
	return nats.Connect(strings.Join(s.natsURLs(), ","), options...)
}

// jsread connects as the JetStream reader, failing t when it is refused.
func (s *stack) jsread() *nats.Conn {
	s.t.Helper()
	nc, err := s.connect(jsreadAccount, natsgrant.JSReadInbox, "heldroute jsread", nil)
	if err != nil {
		s.t.Fatalf("connect as jsread: %v", err)
	}
	return nc
}

// operator connects as the operator, decided under the row's phase now, as the hold's commands
// connect (writerhold.ConnectOperator).
func (s *stack) operator() *nats.Conn {
	s.t.Helper()
	nc, err := writerhold.ConnectOperator(s.natsURLs(), s.tokens[operatorAccount])
	if err != nil {
		s.t.Fatalf("connect as the operator: %v", err)
	}
	return nc
}

// storeReading is one store as a STREAM.INFO read it: whether it is there, its configuration,
// creation time and state, and the records each subject of a filter holds when one was asked.
type storeReading struct {
	Present  bool
	Config   nats.StreamConfig
	Created  time.Time
	State    nats.StreamState
	Subjects map[string]uint64
}

// stamps are a reading's topology version, inputs digest and stream id.
func (r storeReading) stamps() (version, inputs, id string) {
	return r.Config.Metadata[topology.VersionMetadataKey], r.Config.Metadata[topology.InputsMetadataKey], r.Config.Metadata[topology.StreamIDMetadataKey]
}

// readStores reads each of names on nc with STREAM.INFO (writerhold.StreamInfo), resending only
// unanswered reads within its bound. For a bucket it also reads the records each key holds, from a
// STREAM.INFO filtered to the bucket's keys.
func readStores(t *testing.T, nc *nats.Conn, names []string) map[string]storeReading {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	out := map[string]storeReading{}
	for _, name := range names {
		info, found, err := writerhold.StreamInfo(ctx, nc, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		reading := storeReading{Present: found}
		if found {
			reading.Config, reading.Created, reading.State = info.Config, info.Created, info.State
			if bucket, ok := strings.CutPrefix(name, "KV_"); ok {
				reading.Subjects = subjectCounts(t, ctx, nc, name, "$KV."+bucket+".>")
			}
		}
		out[name] = reading
	}
	return out
}

// subjectCounts are the records each subject of stream that filter matches holds, from a
// STREAM.INFO filtered to it.
func subjectCounts(t *testing.T, ctx context.Context, nc *nats.Conn, stream, filter string) map[string]uint64 {
	t.Helper()
	var info streamset.Info
	request := struct {
		SubjectsFilter string `json:"subjects_filter"`
	}{filter}
	if err := streams.Request(ctx, nc, "$JS.API.STREAM.INFO."+stream, request, &info); err != nil {
		t.Fatalf("read %s's subjects %s: %v", stream, filter, err)
	}
	return info.State.Subjects
}

// jsreadStores reads names as the JetStream reader, which the checks run only once the row is
// released.
func (s *stack) jsreadStores(names []string) map[string]storeReading {
	s.t.Helper()
	if row := s.row(); row.Phase != natsgrant.OperatorPhaseReleased {
		s.t.Fatalf("a jsread readback while the row is %s under %s", row.Phase, row.HoldID)
	}
	nc := s.jsread()
	defer nc.Close()
	return readStores(s.t, nc, names)
}

// requireUnchanged requires each store of before unchanged in after: present as it was, its
// configuration (stamps and stream id among it), creation, stored bytes, messages, sequences and
// per-key records the same. A stream's stored payloads are compared through its bytes, its first and
// last sequences and its records per subject, since no identity after the cut holds a message read
// of every store.
func requireUnchanged(t *testing.T, before, after map[string]storeReading, why string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(before)) {
		b, a := before[name], after[name]
		switch {
		case b.Present != a.Present:
			t.Fatalf("%s: %s was present %t and is present %t", why, name, b.Present, a.Present)
		case !b.Present:
			continue
		case !configEqual(b.Config, a.Config):
			t.Fatalf("%s: %s's configuration changed:\nbefore %+v\nafter  %+v", why, name, b.Config, a.Config)
		case !b.Created.Equal(a.Created):
			t.Fatalf("%s: %s was created at %s and now at %s: the stream was made again", why, name, b.Created, a.Created)
		case !storedRecordsEqual(b.State, a.State) || b.State.Bytes != a.State.Bytes:
			t.Fatalf("%s: %s held %d messages, %d bytes, sequences %d..%d and holds %d, %d, %d..%d", why, name,
				b.State.Msgs, b.State.Bytes, b.State.FirstSeq, b.State.LastSeq, a.State.Msgs, a.State.Bytes, a.State.FirstSeq, a.State.LastSeq)
		case !maps.Equal(b.Subjects, a.Subjects):
			t.Fatalf("%s: %s's records per key changed: %v, then %v", why, name, b.Subjects, a.Subjects)
		}
	}
}

// storedRecordsEqual compares the stored message count and sequences of two stream states.
func storedRecordsEqual(a, b nats.StreamState) bool {
	if a.Msgs != b.Msgs || a.LastSeq != b.LastSeq {
		return false
	}
	if a.FirstSeq == b.FirstSeq {
		return true
	}
	// nats-server 2.15.3's server/filestore.go recovery sets an empty stream's FirstSeq to LastSeq + 1.
	return a.Msgs == 0 &&
		(a.FirstSeq == 0 || a.FirstSeq == a.LastSeq+1) &&
		(b.FirstSeq == 0 || b.FirstSeq == b.LastSeq+1)
}

// configEqual compares two configurations as JSON, every field and metadata key among them.
func configEqual(a, b nats.StreamConfig) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// requireDeclaredAndStamped requires every declared store present with the declared limits,
// copies, retention, discard and storage the route applies (declaredStream), the applied stamps,
// and each store of before at its creation and stream id, its stored messages and sequences kept.
func requireDeclaredAndStamped(t *testing.T, settings streamset.Settings, readings, before map[string]storeReading) {
	t.Helper()
	version, inputs := appliedStamps()
	for _, name := range declaredNames() {
		got := readings[name]
		if !got.Present {
			t.Fatalf("%s is absent after the route", name)
		}
		want := declaredStream(t, settings, name).Config
		gotVersion, gotInputs, gotID := got.stamps()
		switch {
		case got.Config.MaxBytes != want.MaxBytes && !(want.MaxBytes <= 0 && got.Config.MaxBytes <= 0) && !(name == topology.Stream && want.MaxBytes <= 0):
			t.Fatalf("%s's max_bytes is %d, want the declared %d", name, got.Config.MaxBytes, want.MaxBytes)
		case got.Config.MaxMsgs != want.MaxMsgs && !(want.MaxMsgs <= 0 && got.Config.MaxMsgs <= 0):
			t.Fatalf("%s's max_msgs is %d, want the declared %d", name, got.Config.MaxMsgs, want.MaxMsgs)
		case got.Config.MaxAge != want.MaxAge:
			t.Fatalf("%s's max_age is %s, want the declared %s", name, got.Config.MaxAge, want.MaxAge)
		case got.Config.Replicas < want.Replicas:
			t.Fatalf("%s holds %d copies, want the declared %d", name, got.Config.Replicas, want.Replicas)
		case got.Config.Retention != want.Retention || got.Config.Discard != want.Discard || got.Config.Storage != want.Storage:
			t.Fatalf("%s's retention, discard and storage are %v, %v, %v, want the declared %v, %v, %v", name,
				got.Config.Retention, got.Config.Discard, got.Config.Storage, want.Retention, want.Discard, want.Storage)
		case gotVersion != version || gotInputs != inputs:
			t.Fatalf("%s carries topology version %q and inputs %q, want the applied %q and %q", name, gotVersion, gotInputs, version, inputs)
		}
		if b, ok := before[name]; ok && b.Present {
			_, _, beforeID := b.stamps()
			switch {
			case !b.Created.Equal(got.Created):
				t.Fatalf("%s was created at %s and now at %s: the route made it again", name, b.Created, got.Created)
			case beforeID != gotID:
				t.Fatalf("%s's %s was %q and is %q", name, topology.StreamIDMetadataKey, beforeID, gotID)
			case !storedRecordsEqual(b.State, got.State):
				t.Fatalf("%s held %d messages at sequences %d..%d and holds %d at %d..%d", name, b.State.Msgs, b.State.FirstSeq, b.State.LastSeq,
					got.State.Msgs, got.State.FirstSeq, got.State.LastSeq)
			case !maps.Equal(b.Subjects, got.Subjects):
				t.Fatalf("%s's records per key changed: %v, then %v", name, b.Subjects, got.Subjects)
			}
		}
	}
}

// probe is one request a check sends to show a grant's refusal or admission, and what came of it.
type probe struct {
	Subject  string `json:"subject"`
	Refused  bool   `json:"refused"`
	Answered bool   `json:"answered"`
	Detail   string `json:"detail"`
}

// probeRequests connects as account, under the row's phase now, and sends each request of
// subjects with its body, recording for each whether the server refused it with a NATS permission
// violation naming its subject or answered it. It fails t when the connection itself is refused:
// an authorization refusal shows no permission. As the operator it presents the name the hold's
// commands present (operatorname.Name), so a grant it shows is the one the hold's own connection
// holds.
func (s *stack) probeRequests(account, inbox string, requests map[string][]byte) []probe {
	s.t.Helper()
	name := "heldroute probe"
	if account == operatorAccount {
		name = operatorname.Name()
	}
	var mu sync.Mutex
	var violations []string
	nc, err := s.connect(account, inbox, name, func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			mu.Lock()
			violations = append(violations, err.Error())
			mu.Unlock()
		}
	})
	if err != nil {
		s.t.Fatalf("connect as %s to probe its grant: %v", account, err)
	}
	defer nc.Close()
	var out []probe
	for _, subject := range slices.Sorted(maps.Keys(requests)) {
		p := probe{Subject: subject}
		msg, err := nc.Request(subject, requests[subject], 5*time.Second)
		if err == nil {
			p.Answered, p.Detail = true, string(msg.Data)
		} else {
			p.Detail = err.Error()
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && !p.Refused {
			mu.Lock()
			for _, violation := range violations {
				if strings.Contains(violation, `"`+subject+`"`) {
					p.Refused, p.Detail = true, violation
				}
			}
			mu.Unlock()
			if !p.Refused {
				time.Sleep(50 * time.Millisecond)
			}
		}
		out = append(out, p)
	}
	raw, _ := json.Marshal(out)
	s.t.Logf("probes as %s under the row %s: %s", account, s.row().Phase, raw)
	return out
}

// requireRefused requires every probe refused with a permission violation and none answered.
func requireRefused(t *testing.T, probes []probe, who string) {
	t.Helper()
	for _, p := range probes {
		if !p.Refused || p.Answered {
			t.Fatalf("%s's request on %s was not refused with a NATS permission violation: answered %t, %s", who, p.Subject, p.Answered, p.Detail)
		}
	}
}

// streamBody is a stream create or update body for config.
func streamBody(t *testing.T, config nats.StreamConfig) []byte {
	t.Helper()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatalf("encode %s's configuration: %v", config.Name, err)
	}
	return raw
}

// topologyApply runs the topology service's fixed-mode `envoy-infra topology apply`, the CLI's own
// command, with the topology identity's token, and returns its exit code and each change it made.
func (s *stack) topologyApply() (int, []string, string) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), 3*time.Minute)
	defer cancel()
	var stdout, stderr bytes.Buffer
	code := infratopology.Command(ctx, []string{"apply", "--servers", strings.Join(s.natsURLs(), ","), "--token-file", s.tokens[topologyAccount],
		"--session-max-age", s.settings.SessionMaxAge.String()}, &stdout, &stderr, func(string) string { return "" })
	s.t.Logf("envoy-infra topology apply (fixed mode): exit %d\n%s%s", code, stdout.String(), stderr.String())
	var changes []string
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if line != "" {
			changes = append(changes, line)
		}
	}
	return code, changes, stderr.String()
}

// requireOnlyConsumersMade requires apply's changes to hold the making of want, a declared
// consumer, and no stream made or set.
func requireOnlyConsumersMade(t *testing.T, code int, changes []string, stderr, want string) {
	t.Helper()
	if code != 0 {
		t.Fatalf("the fixed-mode topology apply exited %d: %s", code, stderr)
	}
	made := false
	for _, change := range changes {
		if !strings.HasPrefix(change, "made consumer ") && !strings.HasPrefix(change, "consumer ") {
			t.Fatalf("the topology apply changed a stream after the cut: %s", change)
		}
		made = made || strings.HasPrefix(change, "made consumer "+want+" ")
	}
	if !made {
		t.Fatalf("the topology apply did not make %s: %v", want, changes)
	}
}

// healthzReport is what a serving process's /healthz answers of its topology: a listener's status
// and error, Dispatch's missing lists, and both processes' topology report.
type healthzReport struct {
	Status         string   `json:"status"`
	Error          string   `json:"error"`
	MissingStreams []string `json:"missing_streams"`
	MissingBuckets []string `json:"missing_buckets"`
	Topology       *struct {
		Version string `json:"version"`
		Inputs  string `json:"inputs"`
		Needs   string `json:"needs"`
		Missing []struct {
			Store  string `json:"store"`
			Reason string `json:"reason"`
		} `json:"missing"`
		ReadFailedAt string `json:"read_failed_at"`
	} `json:"topology"`
}

// current reports whether the report's topology is complete and current: read, at the version
// the build needs, with no store missing, unreadable or stale.
func (h healthzReport) current() bool {
	return h.Topology != nil && h.Topology.Version != "" && h.Topology.Version == h.Topology.Needs && len(h.Topology.Missing) == 0 &&
		len(h.MissingStreams) == 0 && len(h.MissingBuckets) == 0
}

// differs reports whether the report names store as missing, unreadable or stale, or the deployed
// topology as older than the build needs.
func (h healthzReport) differs(store string) bool {
	if h.Topology == nil || h.Topology.Version == "" {
		return false
	}
	if h.Topology.Version != h.Topology.Needs {
		return true
	}
	for _, missing := range h.Topology.Missing {
		if missing.Store == store {
			return true
		}
	}
	return false
}

// variant is one head serving process: its name, binary and environment beside its port.
type variant struct {
	name, binary string
	env          func(port int) []string
}

// variants are every head listener variant this issue's stores reach, the plain listener, the
// GitHub listener (its CI stores) and the edge listener, and the head Dispatch server, each with
// ENVOY_STREAMS_OPERATOR_MADE on and its own NATS identity.
func (s *stack) variants() []variant {
	base := func(account string) []string {
		return []string{"PATH=/usr/bin:/bin", "NATS_URLS=" + strings.Join(s.natsURLs(), ","), "NATS_SERVICE_TOKEN_FILE=" + s.tokens[account],
			"ENVOY_STREAMS_OPERATOR_MADE=1", "ENVOY_NATS_REPLICAS=3"}
	}
	listener := func(account, machine string, extra ...string) func(int) []string {
		return func(port int) []string {
			return append(append(base(account), "PORT="+strconv.Itoa(port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID="+machine), extra...)
		}
	}
	home := filepath.Join(s.run.Dir(), "dispatch-home")
	return []variant{
		{"listener", s.res.listener, listener(listenerAccount, listenerMachine, "ENVOY_API_TOKEN="+randomHex(s.t, 16))},
		{"listener-github", s.res.listener, listener(githubAccount, githubMachine, "ENVOY_API_TOKEN="+randomHex(s.t, 16),
			"ENVOY_WEBHOOKS=github", "ENVOY_VERDICT_APP_ID=1", "ENVOY_GITHUB_WEBHOOK_SECRET="+randomHex(s.t, 16))},
		{"listener-edge", s.res.listener, func(port int) []string {
			return append(listener(edgeAccount, edgeMachine, "ENVOY_EDGE_PROJECTS="+edgeProject, "ENVOY_AGENT_SECRETS_URL="+s.brokerURL,
				"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+s.edgeToken)(port), fmt.Sprintf("ENVOY_PUBLIC_URL=http://127.0.0.1:%d", port))
		}},
		{"dispatch", s.res.dispatch, func(port int) []string {
			return append(base(dispatchAccount), "HOME="+home, "XDG_CONFIG_HOME="+home, "XDG_DATA_HOME="+home, "DATABASE_URL="+s.dispatchDB,
				"DISPATCH_AGENT_TOKEN="+randomHex(s.t, 16), "DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1",
				"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT="+strconv.Itoa(port), "DISPATCH_WEB_DIST="+home)
		}},
	}
}

// serve starts each head serving process (variants) once the row is released, reads its /healthz
// until accept takes the report or reportWithin passes, stops it, and returns each process's last
// report. It never runs while the row is held.
func (s *stack) serve(accept func(name string, h healthzReport) bool) map[string]healthzReport {
	s.t.Helper()
	if row := s.row(); row.Phase != natsgrant.OperatorPhaseReleased {
		s.t.Fatalf("a serving process started while the row is %s under %s", row.Phase, row.HoldID)
	}
	if err := os.MkdirAll(filepath.Join(s.run.Dir(), "dispatch-home"), 0o700); err != nil {
		s.t.Fatalf("create Dispatch's home: %v", err)
	}
	reports := map[string]healthzReport{}
	for _, v := range s.variants() {
		reports[v.name] = s.serveOne(v, accept)
	}
	return reports
}

// serveOne starts v, waits for its socket and reads its /healthz until accept takes the report or
// the bound passes, then stops it.
func (s *stack) serveOne(v variant, accept func(string, healthzReport) bool) healthzReport {
	s.t.Helper()
	ports, err := reserveDistinctPorts(1)
	if err != nil {
		s.t.Fatalf("reserve %s's port: %v", v.name, err)
	}
	s.started++
	dir := filepath.Join(s.run.Dir(), "serving")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatalf("create the serving directory: %v", err)
	}
	proc, err := s.run.NewProcess(holdnative.Command{Name: fmt.Sprintf("%s-%d", v.name, s.started), Path: v.binary, Dir: dir, Env: v.env(ports[0])})
	if err != nil {
		s.t.Fatalf("declare %s: %v", v.name, err)
	}
	id, err := proc.Start(s.t.Context())
	if err != nil {
		s.t.Fatalf("start %s: %v", v.name, err)
	}
	defer func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		_, _ = proc.Stop(stopCtx, 10*time.Second)
	}()
	ctx, cancel := context.WithTimeout(s.t.Context(), reportWithin)
	defer cancel()
	if err := proc.WaitListening(ctx, ports[0]); err != nil {
		log, _ := os.ReadFile(id.LogPath)
		s.t.Fatalf("%s served no socket: %v\n%s", v.name, err, log)
	}
	var last healthzReport
	var raw []byte
	err = waitUntil(ctx, time.Second, v.name+"'s topology report", func() bool {
		resp, err := s.http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", ports[0]))
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		raw, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var report healthzReport
		if json.Unmarshal(raw, &report) != nil || report.Topology == nil || report.Topology.Version == "" {
			return false
		}
		last = report
		return accept(v.name, report)
	})
	s.t.Logf("%s /healthz: %s", v.name, raw)
	if err != nil && last.Topology == nil {
		log, _ := os.ReadFile(id.LogPath)
		s.t.Fatalf("%s reported no topology within %s: %v\n%s", v.name, reportWithin, err, log)
	}
	return last
}

// requireServingCurrent starts every head serving process and requires each one's report current.
func (s *stack) requireServingCurrent() {
	s.t.Helper()
	for name, report := range s.serve(func(_ string, h healthzReport) bool { return h.current() }) {
		if !report.current() {
			s.t.Fatalf("%s reports a missing, unreadable, stale or older store: %+v", name, report.Topology)
		}
	}
}

// requireServingDiffers starts every head serving process that reads store and requires each
// one's report to name it, or the topology older than the build needs, rather than mark it current.
func (s *stack) requireServingDiffers(store string, readers ...string) {
	s.t.Helper()
	reports := s.serve(func(name string, h healthzReport) bool { return !slices.Contains(readers, name) || h.differs(store) })
	for _, name := range readers {
		if report := reports[name]; !report.differs(store) {
			s.t.Fatalf("%s reports %s current after a route that left it unresolved: %+v", name, store, report.Topology)
		}
	}
}

// admin is the setup admin's connection: a static user of the rendered authorization holding every
// subject, which makes a fixture's starting stores before the cut and is removed with it.
type admin struct {
	t        *testing.T
	nc       *nats.Conn
	legacy   nats.JetStreamContext
	js       jetstream.JetStream
	settings streamset.Settings
	previous string
}

// connectAdmin connects as the setup admin.
func (s *stack) connectAdmin(ctx context.Context) *admin {
	credential, err := nats.NkeyOptionFromSeed(s.keys["admin.file"])
	if err != nil {
		s.t.Fatalf("read the setup admin's key: %v", err)
	}
	nc, err := nats.Connect(strings.Join(s.natsURLs(), ","), credential, nats.Name("heldroute setup admin"), nats.Timeout(10*time.Second))
	if err != nil {
		s.t.Fatalf("connect as the setup admin: %v", err)
	}
	legacy, err := nc.JetStream(nats.MaxWait(time.Minute))
	if err != nil {
		s.t.Fatalf("the setup admin's JetStream: %v", err)
	}
	js, err := jetstream.New(nc, jetstream.WithPublishAsyncMaxPending(4096))
	if err != nil {
		s.t.Fatalf("the setup admin's JetStream: %v", err)
	}
	if err := ctx.Err(); err != nil {
		s.t.Fatal(err)
	}
	return &admin{t: s.t, nc: nc, legacy: legacy, js: js, settings: s.settings, previous: previousVersion(s.t)}
}

// makeDeclared makes every declared store but skip as the build makes it under the fixture's
// settings: each copied bucket as `envoy-infra buckets create` does, with its row's configuration
// (streamset.BucketConfig), and every other store as `envoy-infra streams update` does
// (streamset.Ensure). Each create JetStream refuses to place is sent again, as those commands send
// theirs (writerhold.RetryPlacement): the meta leader of a cluster that has just started can hold a
// member offline until it has that member's stats. Each retry's line goes to the test's log. Then
// it stamps each store it made with the topology version before this head's and the default
// inputs' digest, as the earlier provisioning left them.
func (a *admin) makeDeclared(ctx context.Context, skip ...string) {
	a.t.Helper()
	out := a.t.Output()
	for _, bucket := range bus.CopiedBuckets() {
		if slices.Contains(skip, "KV_"+bucket) {
			continue
		}
		if err := writerhold.RetryPlacement(ctx, 0, "create KV_"+bucket, out, func() error {
			_, err := a.legacy.CreateKeyValue(streamset.BucketConfig(bucket, a.settings))
			return err
		}); err != nil {
			a.t.Fatalf("make the copied bucket %s: %v", bucket, err)
		}
	}
	var made []string
	for _, stream := range streamset.Declared(a.settings) {
		if stream.Transient || slices.Contains(skip, stream.Name) {
			continue
		}
		if !stream.Copied {
			if err := writerhold.RetryPlacement(ctx, 0, "make "+stream.Name, out, func() error {
				return streamset.Ensure(ctx, a.nc, a.legacy, stream)
			}); err != nil {
				a.t.Fatalf("make %s: %v", stream.Name, err)
			}
		}
		made = append(made, stream.Name)
	}
	_, inputs := appliedStamps()
	for _, name := range made {
		a.update(ctx, name, func(config *nats.StreamConfig) {
			if config.Metadata == nil {
				config.Metadata = map[string]string{}
			}
			config.Metadata[topology.VersionMetadataKey] = a.previous
			config.Metadata[topology.InputsMetadataKey] = inputs
		})
	}
}

// update reads stream's configuration, changes it with change and sends the update.
func (a *admin) update(ctx context.Context, stream string, change func(*nats.StreamConfig)) {
	a.t.Helper()
	info, err := a.legacy.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		a.t.Fatalf("read %s: %v", stream, err)
	}
	config := info.Config
	change(&config)
	if _, err := a.legacy.UpdateStream(&config, nats.Context(ctx)); err != nil {
		a.t.Fatalf("update %s: %v", stream, err)
	}
}

// deleteStream removes stream.
func (a *admin) deleteStream(ctx context.Context, stream string) {
	a.t.Helper()
	if err := a.legacy.DeleteStream(stream, nats.Context(ctx)); err != nil {
		a.t.Fatalf("delete %s: %v", stream, err)
	}
}

// consumer makes a declared durable on stream.
func (a *admin) consumer(ctx context.Context, stream string, config nats.ConsumerConfig) {
	a.t.Helper()
	if _, err := a.legacy.AddConsumer(stream, &config, nats.Context(ctx)); err != nil {
		a.t.Fatalf("make consumer %s on %s: %v", config.Durable, stream, err)
	}
}

// publish stores data on subject and returns its sequence.
func (a *admin) publish(ctx context.Context, subject string, data []byte) uint64 {
	a.t.Helper()
	ack, err := a.js.Publish(ctx, subject, data)
	if err != nil {
		a.t.Fatalf("publish on %s: %v", subject, err)
	}
	return ack.Sequence
}

// stored is stream's stored bytes and messages.
func (a *admin) stored(ctx context.Context, stream string) (bytes, msgs uint64) {
	a.t.Helper()
	info, err := a.legacy.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		a.t.Fatalf("read %s: %v", stream, err)
	}
	return info.State.Bytes, info.State.Msgs
}

// fillBucket puts records in bucket until its stream stores exactly bytes. Each record takes its
// subject, its value and the server's record overhead, which the first record measures, so the
// last record is sized to the byte.
func (a *admin) fillBucket(ctx context.Context, bucket string, bytes uint64) {
	a.t.Helper()
	const chunk = 512 << 10
	stream := "KV_" + bucket
	kv, err := a.js.KeyValue(ctx, bucket)
	if err != nil {
		a.t.Fatalf("open %s: %v", bucket, err)
	}
	put := func(key string, size uint64) {
		if _, err := kv.Put(ctx, key, []byte(strings.Repeat("f", int(size)))); err != nil {
			a.t.Fatalf("put %s in %s: %v", key, bucket, err)
		}
	}
	subject := func(key string) uint64 { return uint64(len("$KV." + bucket + "." + key)) }
	before, _ := a.stored(ctx, stream)
	if before+chunk >= bytes {
		a.t.Fatalf("%s holds %d bytes, too much to fill to %d", stream, before, bytes)
	}
	first := "fill-0000"
	put(first, 1)
	after, _ := a.stored(ctx, stream)
	overhead := after - before - subject(first) - 1
	for i := 1; ; i++ {
		have, _ := a.stored(ctx, stream)
		if have > bytes {
			a.t.Fatalf("%s holds %d bytes, more than %d", stream, have, bytes)
		}
		if have == bytes {
			break
		}
		key := fmt.Sprintf("fill-%04d", i)
		record := subject(key) + overhead
		left := bytes - have
		if left <= record {
			a.t.Fatalf("%s is %d bytes short, less than one record of %d", stream, left, record)
		}
		if left > chunk+2*record {
			put(key, chunk)
			continue
		}
		put(key, left-record)
	}
	a.t.Logf("the setup admin filled %s to %d bytes; one record's overhead is %d bytes", stream, bytes, overhead)
}

// fillCount stores count messages of one byte on stream, cycling through subjects in bounded
// batches, requiring every JetStream publish acknowledged without retry, then the exact count.
func (a *admin) fillCount(ctx context.Context, stream string, subjects []string, count uint64) {
	a.t.Helper()
	_, start := a.stored(ctx, stream)
	const batchSize = 1000
	futures := make([]jetstream.PubAckFuture, 0, batchSize)
	settle := func() {
		for _, future := range futures {
			select {
			case <-future.Ok():
			case err := <-future.Err():
				a.t.Fatalf("acknowledge a publish on %s: %v", stream, err)
			case <-ctx.Done():
				a.t.Fatalf("wait for the publishes on %s: %v", stream, ctx.Err())
			}
		}
		futures = futures[:0]
	}
	payload := []byte("c")
	noRetries := jetstream.WithRetryAttempts(0)
	for i := range count {
		if err := ctx.Err(); err != nil {
			a.t.Fatalf("publish message %d on %s: %v", i, stream, err)
		}
		future, err := a.js.PublishAsync(subjects[int(i%uint64(len(subjects)))], payload, noRetries)
		if err != nil {
			a.t.Fatalf("publish message %d on %s: %v", i, stream, err)
		}
		futures = append(futures, future)
		if len(futures) == batchSize {
			settle()
		}
	}
	settle()
	want := start + count
	if err := waitUntil(ctx, 250*time.Millisecond, fmt.Sprintf("%s holding %d messages", stream, want), func() bool {
		_, msgs := a.stored(ctx, stream)
		return msgs >= want
	}); err != nil {
		a.t.Fatal(err)
	}
	if _, msgs := a.stored(ctx, stream); msgs != want {
		a.t.Fatalf("%s holds %d messages, want %d", stream, msgs, want)
	}
	a.t.Logf("the setup admin stored %d messages on %s", count, stream)
}

// literalSubject is a subject pattern of a stream's subjects with each wildcard filled.
func literalSubject(pattern, fill string) string {
	tokens := strings.Split(pattern, ".")
	for i, token := range tokens {
		switch token {
		case "*":
			tokens[i] = fill
		case ">":
			tokens[i] = fill + ".x"
		}
	}
	return strings.Join(tokens, ".")
}

// reserveDistinctPorts reserves n loopback ports the kernel chose and releases them for the
// processes that bind them.
func reserveDistinctPorts(n int) ([]int, error) {
	listeners := make([]net.Listener, 0, n)
	ports := make([]int, 0, n)
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	for range n {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, l)
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

// randomHex is nBytes random bytes in hex.
func randomHex(t *testing.T, nBytes int) string {
	t.Helper()
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("read random bytes: %v", err)
	}
	return hex.EncodeToString(buf)
}

// waitUntil checks check every interval until it holds or ctx ends.
func waitUntil(ctx context.Context, interval time.Duration, what string, check func() bool) error {
	for {
		if check() {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for %s: %w", what, ctx.Err())
		case <-time.After(interval):
		}
	}
}
