package realhub_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/topology"
)

// Binary paths are rootpaths from the target's data, not programs from PATH.
var (
	serverPath   = flag.String("nats-server", "", "Bazel data path of nats-server 2.15.4")
	infraPath    = flag.String("envoy-infra", "", "Bazel data path of envoy-infra")
	calloutPath  = flag.String("calloutd", "", "Bazel data path of calloutd")
	receiverPath = flag.String("envoy-intake-receiver", "", "Bazel data path of envoy-intake-receiver")
)

// binaries are the three programs supplied by the Bazel target.
type binaries struct{ server, infra, callout string }

// bazelBinary refuses missing data, including a plain go test invocation, rather than skipping.
func bazelBinary(t *testing.T, flagName, path string) string {
	t.Helper()
	require.NotEmpty(t, path, "this test runs only under Bazel: -%s must name its data binary", flagName)
	path = testcheckout.Runfile(path)
	info, err := os.Stat(path)
	require.NoError(t, err, "this test runs only under Bazel: -%s data binary %s", flagName, path)
	require.False(t, info.IsDir(), "-%s names a directory", flagName)
	require.NotZero(t, info.Mode()&0o111, "-%s data binary is not executable", flagName)
	return path
}

// identity distinguishes a static nkey user from a service admitted through the callout.
type identity struct {
	name   string
	seeded bool
}

func service(name string) identity { return identity{name: name} }
func user(name string) identity    { return identity{name: name, seeded: true} }
func (id identity) String() string {
	if id.seeded {
		return "static user " + id.name
	}
	return id.name + " service"
}

// serviceKinds gives every callout service its own account and token.
var serviceKinds = []string{"topology", "jsread", "listener", "webhook-listener", "dispatch", "daemon"}

const (
	jsAPI          = "$JS.API."
	revisionsInbox = natsgrant.ReplyRoot + ".rig"
	dispatchHost   = "realhub-dispatch"
	createSubject  = jsAPI + "CONSUMER.CREATE." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable + "." + topology.CIRevisionsSubjectPrefix + ">"
	pullSubject    = jsAPI + "CONSUMER.MSG.NEXT." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable
	directSubject  = jsAPI + "DIRECT.GET." + topology.CIRevisionsStream
	getSubject     = jsAPI + "STREAM.MSG.GET." + topology.CIRevisionsStream
	deleteSubject  = jsAPI + "CONSUMER.DELETE." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable
)

// hub holds one external three-member cluster. No linked server is started by this fixture.
type hub struct {
	bin      binaries
	dir      string
	keys     string
	seeds    map[string]string
	tokens   map[string]string
	urls     []string
	monitors []string
	// confs are the members' configuration files, member i's at i, which a case rewrites before it
	// sends the member its reload signal.
	confs   []string
	members []*cmdtest.Process
	callout *cmdtest.Process
	http    *http.Client
	ctx     context.Context
}

// newHub writes the cluster's keys, users and configurations into its own temporary directory.
// NATS cannot inherit a listener, and every route must be known before the members start, so a
// bind lost after LoopbackPorts returns retries the whole start on fresh ports and a fresh host.
func newHub(t *testing.T, bin binaries, cutConsumerCreate bool) *hub {
	t.Helper()
	h := &hub{bin: bin, dir: t.TempDir(), seeds: map[string]string{}, tokens: map[string]string{}, ctx: testwait.Context(t)}
	h.http = &http.Client{Transport: &http.Transport{}}
	t.Cleanup(h.http.CloseIdleConnections)
	keys, err := testnats.MakeCalloutKeys()
	require.NoError(t, err)
	h.keys = filepath.Join(h.dir, "keys")
	require.NoError(t, os.Mkdir(h.keys, 0o700))
	require.NoError(t, keys.WriteSeeds(h.keys))
	seededGrant := natsgrant.Topology()
	if cutConsumerCreate {
		before := len(seededGrant.Publish)
		seededGrant.Publish = slices.DeleteFunc(seededGrant.Publish, func(subject string) bool {
			return strings.HasPrefix(subject, jsAPI+"CONSUMER.CREATE.")
		})
		require.Less(t, len(seededGrant.Publish), before, "the seeded-user control must actually cut CONSUMER.CREATE")
	}
	grants := []struct {
		name  string
		grant natsgrant.Permissions
	}{
		{"admin", natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}},
		{"revisions", natsgrant.Permissions{
			Publish: []string{topology.CIRevisionsSubjectPrefix + ">", pullSubject,
				"$JS.ACK." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable + ".>"},
			Subscribe: []string{revisionsInbox + ".>"},
		}},
		{"topology", seededGrant},
	}
	var users []testnats.StaticUser
	for _, row := range grants {
		require.Empty(t, row.grant.PublishDeny, "StaticUser cannot render a deny list")
		require.Empty(t, row.grant.SubscribeDeny, "StaticUser cannot render a deny list")
		seed, public := testnats.User(t)
		path := filepath.Join(h.dir, row.name+".seed")
		require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
		h.seeds[row.name] = path
		users = append(users, testnats.StaticUser{NKey: public, Publish: row.grant.Publish, Subscribe: row.grant.Subscribe})
	}
	require.NoError(t, os.Mkdir(filepath.Join(h.dir, "tokens"), 0o700))
	for _, kind := range append(slices.Clone(serviceKinds), "unlisted") {
		path := filepath.Join(h.dir, "tokens", account(kind))
		require.NoError(t, os.WriteFile(path, []byte(rand.Text()+"\n"), 0o600))
		h.tokens[kind] = path
	}
	// Register before starting processes: cmdtest's cleanups stop them before these final logs.
	t.Cleanup(func() {
		if h.callout != nil {
			t.Logf("calloutd whole output:\n%s", h.callout.Output.String())
		}
		for i, p := range h.members {
			t.Logf("member n%d whole output:\n%s", i+1, p.Output.String())
		}
	})
	err = testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(9)
		if err != nil {
			return err
		}
		h.urls, h.monitors, h.confs, h.members = nil, nil, nil, nil
		address := func(port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }
		var routes []string
		for i := range 3 {
			routes = append(routes, strconv.Quote("nats-route://"+address(ports[3*i+1])))
		}
		attempt := filepath.Join(h.dir, rand.Text())
		for i := range 3 {
			dir := filepath.Join(attempt, fmt.Sprintf("n%d", i+1))
			require.NoError(t, os.MkdirAll(dir, 0o700))
			conf := fmt.Sprintf(`server_name: "n%d"
listen: %q
http: %q
jetstream { store_dir: %q, max_file_store: %d }
cluster {
  name: "realhub"
  listen: %q
  no_advertise: true
  routes: [ %s ]
}
%s`, i+1, address(ports[3*i]), address(ports[3*i+2]), filepath.Join(dir, "store"),
				int64(testnats.LargeFileStoreLimit), address(ports[3*i+1]), strings.Join(routes, ", "), testnats.CalloutAuthorization(keys, users...))
			path := filepath.Join(dir, "nats.conf")
			require.NoError(t, os.WriteFile(path, []byte(conf), 0o600))
			h.confs = append(h.confs, path)
			h.urls = append(h.urls, "nats://"+address(ports[3*i]))
			h.monitors = append(h.monitors, "http://"+address(ports[3*i+2]))
			cmd := exec.Command(bin.server, "-c", path)
			cmd.Env = cleanEnvironment()
			t.Logf("$ %s", cmd.String())
			h.members = append(h.members, cmdtest.Start(t, fmt.Sprintf("n%d", i+1), cmd))
		}
		var failure error
		testwait.Until(t, "every member to log that its server is ready", func() (string, bool) {
			ready := 0
			for _, p := range h.members {
				out := p.Output.String()
				if strings.Contains(out, "address already in use") {
					failure = errors.New(out)
					return "", true
				}
				select {
				case <-p.Exited:
					failure = fmt.Errorf("member exited before ready:\n%s", out)
					return "", true
				default:
				}
				if strings.Contains(out, "Server is ready") {
					ready++
				}
			}
			return fmt.Sprintf("%d of %d members ready", ready, len(h.members)), ready == len(h.members)
		})
		if failure != nil {
			for _, p := range h.members {
				_ = p.Cmd.Process.Kill()
				p.WaitExit(t, "a failed cluster start")
				t.Logf("failed start whole output:\n%s", p.Output.String())
			}
		}
		return failure
	})
	require.NoError(t, err, "start three external nats-server processes")
	h.awaitCluster(t)
	return h
}

func account(kind string) string { return "system:serviceaccount:realhub:" + kind }

// startCallout lists all six kinds unless this is the missing-topology-entry control.
func (h *hub) startCallout(t *testing.T, omitTopology bool) {
	t.Helper()
	var entries []string
	for _, kind := range serviceKinds {
		if omitTopology && kind == "topology" {
			continue
		}
		machine := "-"
		switch kind {
		case "listener", "webhook-listener":
			machine = "realhub-" + kind
		case "dispatch":
			machine = dispatchHost
		}
		entries = append(entries, kind+"/"+machine+"/*="+account(kind))
	}
	args := []string{"-keys", h.keys, "-nats", h.urls[0], "-services", strings.Join(entries, " "), "-service-tokens", filepath.Join(h.dir, "tokens")}
	cmd := exec.Command(h.bin.callout, args...)
	cmd.Env = cleanEnvironment()
	t.Logf("$ %s", cmd.String())
	h.callout = cmdtest.Start(t, "calloutd", cmd)
	h.callout.WaitForOutput(t, "calloutd: ready")
	testwait.Until(t, "calloutd's subscription on every cluster member", func() (string, bool) {
		for i := range h.monitors {
			if i == 0 {
				var info struct {
					Total int `json:"total"`
				}
				if err := h.monitor(i, "/subsz?subs=1&test="+url.QueryEscape("$SYS.REQ.USER.AUTH"), &info); err != nil || info.Total < 1 {
					return fmt.Sprintf("member %d subscription: %+v, %v", i, info, err), false
				}
			} else if subjects, err := h.routed(i); err != nil || !subjects["$SYS.REQ.USER.AUTH"] {
				return fmt.Sprintf("member %d auth route: %v, %v", i, subjects, err), false
			}
		}
		return "", true
	})
}

// monitor reads a member's loopback-only HTTP monitoring endpoint without an environment proxy.
func (h *hub) monitor(i int, path string, into any) (err error) {
	request, err := http.NewRequestWithContext(h.ctx, http.MethodGet, h.monitors[i]+path, nil)
	if err != nil {
		return err
	}
	response, err := h.http.Do(request)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("monitor returned %s", response.Status)
	}
	return json.NewDecoder(response.Body).Decode(into)
}

// metaLeader is the server name of the JetStream meta leader, as member from's /jsz names it.
func (h *hub) metaLeader(t *testing.T, from int) string {
	t.Helper()
	var info struct {
		Meta struct {
			Leader string
		} `json:"meta_cluster"`
	}
	require.NoError(t, h.monitor(from, "/jsz", &info))
	require.NotEmpty(t, info.Meta.Leader, "member n%d's /jsz names no meta leader", from+1)
	return info.Meta.Leader
}

// follower is the first member that is not the meta leader member n1 names.
func (h *hub) follower(t *testing.T) int {
	t.Helper()
	leader := h.metaLeader(t, 0)
	for i := range h.monitors {
		if fmt.Sprintf("n%d", i+1) != leader {
			return i
		}
	}
	t.Fatalf("every member is the meta leader %s", leader)
	return -1
}

// stop stops member i (SIGSTOP) and returns continueAfter, whose first call continues the member
// (SIGCONT) once its duration has passed. t's cleanup stops that timer and continues the member
// itself, waiting for a continue already under way, so neither a continue nor its error comes
// after t ends. A stopped member sends nothing, its STATSZ included, and answers nothing, but its
// peers keep its routes: a peer closes a route as stale only at its third ping with no answer, at
// least 60 s after the route registers (firstPingInterval, routeMaxPingInterval and
// processPingTimer, server/server.go:57, server/route.go:144 and server/client.go:6230 of v2.15.4).
func (h *hub) stop(t *testing.T, i int) (continueAfter func(time.Duration)) {
	t.Helper()
	process := h.members[i].Cmd.Process
	require.NoError(t, process.Signal(syscall.SIGSTOP))
	t.Logf("$ kill -STOP <member n%d>", i+1)
	var continued sync.Once
	resume := func() {
		continued.Do(func() {
			if err := process.Signal(syscall.SIGCONT); err != nil {
				t.Errorf("continue member n%d: %v", i+1, err)
				return
			}
			t.Logf("$ kill -CONT <member n%d>", i+1)
		})
	}
	var mu sync.Mutex
	var timer *time.Timer
	t.Cleanup(func() {
		mu.Lock()
		if timer != nil {
			timer.Stop()
		}
		mu.Unlock()
		resume()
	})
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		if timer == nil {
			t.Logf("member n%d continues in %s", i+1, d)
			timer = time.AfterFunc(d, resume)
		}
	}
}

// route is one route connection of a member's /routez, with the fields this fixture reads.
// Account names the account nats-server pins the route to, empty for a route of the pool, and
// Subjects come only with ?subs=1.
type route struct {
	Rid        uint64    `json:"rid"`
	RemoteName string    `json:"remote_name"`
	Account    string    `json:"account"`
	Start      time.Time `json:"start"`
	Subjects   []string  `json:"subscriptions_list"`
}

// routes reads member i's route connections from /routez with query.
func (h *hub) routes(i int, query string) ([]route, error) {
	var info struct {
		Routes []route `json:"routes"`
	}
	err := h.monitor(i, "/routez"+query, &info)
	return info.Routes, err
}

func (h *hub) routed(i int) (map[string]bool, error) {
	routes, err := h.routes(i, "?subs=1")
	subjects := map[string]bool{}
	for _, route := range routes {
		for _, subject := range route.Subjects {
			subjects[subject] = true
		}
	}
	return subjects, err
}

// awaitCluster requires a common meta leader that holds its two followers current and online,
// primes the per-member JetStream reply wildcards and waits for those wildcards to reach every
// route, and then waits until the leader places a three-copy stream while every route stays as it
// was. The leader places copies only on members whose JetStream configuration and statistics it
// holds, which reach it in each member's STATSZ and which /jsz does not show. A member also forgets
// both when it registers the first route of a peer's pool (internal/topology's IsMomentary), as
// each reconnect after a duplicate route does in a cluster's first seconds; until the peer's next
// STATSZ a create of a declared store fails "no suitable peers for placement, peer offline"
// (internal/testnats's statisticsHeld, required by Cluster.AwaitReady).
func (h *hub) awaitCluster(t *testing.T) {
	t.Helper()
	testwait.Until(t, "one JetStream meta leader holding every member current and online", func() (string, bool) {
		leader, ready := "", 0
		for i := range h.monitors {
			var info struct {
				Meta struct {
					Name, Leader string
					Replicas     []struct {
						Name             string
						Current, Offline bool
					}
				} `json:"meta_cluster"`
			}
			if err := h.monitor(i, "/jsz", &info); err != nil {
				return err.Error(), false
			}
			if info.Meta.Leader == "" || (leader != "" && leader != info.Meta.Leader) {
				return fmt.Sprintf("member %d meta: %+v", i, info.Meta), false
			}
			leader = info.Meta.Leader
			if leader == fmt.Sprintf("n%d", i+1) {
				for _, replica := range info.Meta.Replicas {
					if replica.Current && !replica.Offline {
						ready++
					}
				}
			}
		}
		return fmt.Sprintf("leader %s holds %d followers current and online", leader, ready), ready == 2
	})
	for i, server := range h.urls {
		p := h.connect(t, user("admin"), server)
		reads := testnats.NewReadLimit()
		testwait.Until(t, fmt.Sprintf("JetStream answers through member %d", i+1), func() (string, bool) {
			msg, err := h.request(reads, p.conn, jsAPI+"INFO", nil)
			if err != nil {
				return err.Error(), false
			}
			t.Logf("$ NATS request as admin through %s: %s\n%s", server, jsAPI+"INFO", msg.Data)
			var answer struct{ Type string }
			err = json.Unmarshal(msg.Data, &answer)
			return string(msg.Data), err == nil && answer.Type == "io.nats.jetstream.api.v1.account_info_response"
		})
		p.conn.Close()
	}
	testwait.Until(t, "every member's JetStream reply wildcard routed to its peers", func() (string, bool) {
		for i := range h.monitors {
			var info struct {
				Subscriptions []struct{ Subject string } `json:"subscriptions_list"`
			}
			if err := h.monitor(i, "/subsz?subs=1&acc=%24SYS&limit=100000", &info); err != nil {
				return err.Error(), false
			}
			var wildcards []string
			for _, sub := range info.Subscriptions {
				if strings.HasPrefix(sub.Subject, "_R_.") && strings.HasSuffix(sub.Subject, ".>") {
					wildcards = append(wildcards, sub.Subject)
				}
			}
			if len(wildcards) == 0 {
				return fmt.Sprintf("member %d has no reply wildcard", i+1), false
			}
			for j := range h.monitors {
				if i == j {
					continue
				}
				routed, err := h.routed(j)
				if err != nil {
					return err.Error(), false
				}
				for _, subject := range wildcards {
					if !routed[subject] {
						return fmt.Sprintf("member %d lacks member %d's %s", j+1, i+1, subject), false
					}
				}
			}
		}
		return "", true
	})
	admin := h.connect(t, user("admin"), h.urls[0])
	defer admin.conn.Close()
	const placement = "REALHUB_PLACEMENT"
	config, err := json.Marshal(nats.StreamConfig{
		Name: placement, Subjects: []string{"realhub.placement"}, Storage: nats.FileStorage, Replicas: 3,
	})
	require.NoError(t, err)
	reads := testnats.NewReadLimit()
	request := func(subject string, body []byte) string {
		msg, err := h.request(reads, admin.conn, subject, body)
		if err != nil {
			return err.Error()
		}
		var answer struct {
			Error *struct{ Description string } `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil {
			return err.Error()
		}
		if answer.Error != nil {
			return answer.Error.Description
		}
		return ""
	}
	testwait.Until(t, "settled routes, on which the meta leader places a three-copy stream", func() (string, bool) {
		before, settled, err := h.routeSet()
		if err != nil || !settled {
			return fmt.Sprint(before, err), false
		}
		if refused := request(jsAPI+"STREAM.CREATE."+placement, config); refused != "" {
			return refused, false
		}
		if refused := request(jsAPI+"STREAM.DELETE."+placement, nil); refused != "" {
			return "delete the placement probe's stream: " + refused, false
		}
		after, settled, err := h.routeSet()
		if err != nil || !settled || after != before {
			return fmt.Sprintf("routes changed during the probe: %s, then %s (%v)", before, after, err), false
		}
		return "", true
	})
}

// routeSettle is how long each route of every member must have stood before the placement probe.
const routeSettle = 2 * time.Second

// routeSet is every member's route connections, each as member, route id and peer, sorted, and
// whether they are settled: each member routes to both of its peers, and each route started at
// least routeSettle ago. The first route of a peer's pool that registers again resets the peer's
// record on its member (internal/topology's IsMomentary).
func (h *hub) routeSet() (string, bool, error) {
	var set []string
	for i := range h.monitors {
		routes, err := h.routes(i, "")
		if err != nil {
			return "", false, err
		}
		peers := map[string]bool{}
		for _, route := range routes {
			if age := time.Since(route.Start); age < routeSettle {
				return fmt.Sprintf("member %d's route %d to %s started %s ago", i+1, route.Rid, route.RemoteName, age.Round(time.Millisecond)), false, nil
			}
			peers[route.RemoteName] = true
			set = append(set, fmt.Sprintf("n%d/%d/%s", i+1, route.Rid, route.RemoteName))
		}
		if len(peers) != len(h.monitors)-1 {
			return fmt.Sprintf("member %d routes to %v", i+1, slices.Sorted(maps.Keys(peers))), false, nil
		}
	}
	slices.Sort(set)
	return strings.Join(set, " "), true, nil
}

// request sends one JetStream API request, bounded as testnats.ReadWithin bounds a read: only the
// meta leader answers some requests, so one sent across a leader change gets no answer, and its
// caller, inside testwait.Until, sends it again under the longer wait the ReadLimit has grown to.
// The placement probe's create and delete go through it too, and were sent again on a lost answer
// before: a create of the config the server already holds is answered as one, and after a delete
// the server applied but did not answer, the probe's next round creates the stream again.
func (h *hub) request(reads *testnats.ReadLimit, conn *nats.Conn, subject string, body []byte) (*nats.Msg, error) {
	return testnats.ReadWithin(h.ctx, reads, func(ctx context.Context) (*nats.Msg, error) {
		return conn.RequestWithContext(ctx, subject, body)
	})
}

// reloadPoolSize rewrites member i's cluster block with a route pool of size connections, sends
// the member its reload signal, and returns once each other member holds size pooled routes to it,
// none of them one it held before. A member whose pool size changes closes each of its pooled
// routes and dials them again (server/reload.go:3544-3570 of v2.15.4), and each peer registers the
// first of them anew (internal/topology's IsMomentary). Each other member, not only one, so that
// a request through any member reaches the meta leader and its answer comes back over routes in
// place. A pooled route is one /routez names with member i's server name and no account, which
// leaves out the route nats-server pins to the system account beside the pool
// (server/opts.go:6276-6291). A member can hold none before the reload: a duplicate route closed in
// the cluster's first second empties its pool until the peer dials again, behind a placement probe
// that passed (awaitCluster).
func (h *hub) reloadPoolSize(t *testing.T, i, size int) {
	t.Helper()
	pooled := func(member int) ([]uint64, error) {
		routes, err := h.routes(member, "")
		var rids []uint64
		for _, route := range routes {
			if route.RemoteName == fmt.Sprintf("n%d", i+1) && route.Account == "" {
				rids = append(rids, route.Rid)
			}
		}
		return rids, err
	}
	before := map[int][]uint64{}
	for member := range h.monitors {
		if member == i {
			continue
		}
		rids, err := pooled(member)
		require.NoError(t, err)
		before[member] = rids
	}
	held, err := os.ReadFile(h.confs[i])
	require.NoError(t, err)
	conf := strings.Replace(string(held), "cluster {\n", fmt.Sprintf("cluster {\n  pool_size: %d\n", size), 1)
	require.NotEqual(t, string(held), conf, "member n%d's configuration holds no cluster block", i+1)
	require.NoError(t, os.WriteFile(h.confs[i], []byte(conf), 0o600))
	t.Logf("$ kill -HUP <member n%d>, its cluster block now naming pool_size: %d", i+1, size)
	require.NoError(t, h.members[i].Cmd.Process.Signal(syscall.SIGHUP))
	h.members[i].WaitForOutput(t, "Reloaded server configuration")
	for member := range before {
		testwait.Until(t, fmt.Sprintf("member n%d's %d pooled routes to n%d registered again", member+1, size, i+1), func() (string, bool) {
			rids, err := pooled(member)
			if err != nil {
				return err.Error(), false
			}
			again := len(rids) == size && !slices.ContainsFunc(rids, func(rid uint64) bool { return slices.Contains(before[member], rid) })
			return fmt.Sprintf("pooled routes %v, %v before the reload", rids, before[member]), again
		})
	}
}

// probe observes asynchronous errors on its connection, not just request timeouts.
type probe struct {
	conn   *nats.Conn
	id     identity
	inbox  string
	errors chan error
}

func (h *hub) open(t *testing.T, id identity) *probe {
	t.Helper()
	return h.connect(t, id, h.urls[0])
}

func (h *hub) connect(t *testing.T, id identity, server string) *probe {
	t.Helper()
	p := &probe{id: id, inbox: "_INBOX", errors: make(chan error, 64)}
	switch id.name {
	case "topology":
		p.inbox = natsgrant.TopologyInbox
	case "jsread":
		p.inbox = natsgrant.JSReadInbox
	case "revisions":
		p.inbox = revisionsInbox
	}
	opts := []nats.Option{nats.Name(t.Name() + "/" + id.String()),
		nats.CustomInboxPrefix(p.inbox), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { p.errors <- err })}
	if id.seeded {
		option, err := nats.NkeyOptionFromSeed(h.seeds[id.name])
		require.NoError(t, err)
		opts = append(opts, option)
	} else {
		token, err := os.ReadFile(h.tokens[id.name])
		require.NoError(t, err)
		opts = append(opts, nats.UserInfo(natscred.ServiceUser, strings.TrimSpace(string(token))))
	}
	var err error
	p.conn, err = testnats.ConnectSeed(t, server, "", opts...)
	require.NoError(t, err, "connect as %s with inbox %s", id, p.inbox)
	t.Cleanup(p.conn.Close)
	t.Logf("$ NATS connect %s as %s, inbox %s", server, id, p.inbox)
	return p
}

// body encodes a raw JetStream request body; nil means the empty request.
func body(t *testing.T, value any) []byte {
	t.Helper()
	if value == nil {
		return nil
	}
	if data, raw := value.([]byte); raw {
		return data
	}
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func (p *probe) request(t *testing.T, subject string, value any) *nats.Msg {
	t.Helper()
	data := body(t, value)
	t.Logf("$ NATS request as %s, inbox %s: %s %s", p.id, p.inbox, subject, data)
	msg, err := p.conn.RequestWithContext(testwait.Context(t), subject, data)
	require.NoError(t, err, "%s request to %s", p.id, subject)
	t.Logf("reply subject=%s reply=%s headers=%v\n%s", msg.Subject, msg.Reply, msg.Header, msg.Data)
	return msg
}

// api also requires a successful JetStream API response before decoding its result.
func (p *probe) api(t *testing.T, subject string, value, into any) {
	t.Helper()
	msg := p.request(t, subject, value)
	var answer struct {
		Error *json.RawMessage `json:"error"`
	}
	require.NoError(t, json.Unmarshal(msg.Data, &answer))
	require.Nil(t, answer.Error, "JetStream API refused %s: %s", subject, msg.Data)
	if into != nil {
		require.NoError(t, json.Unmarshal(msg.Data, into))
	}
}

// refused passes only on an explicit asynchronous publish permission violation for this subject.
// A reply, a different error, or the test deadline without that violation fails the case.
func (p *probe) refused(t *testing.T, subject string, value any) {
	t.Helper()
	inbox := p.inbox + ".probe." + rand.Text()
	replies := make(chan *nats.Msg, 1)
	sub, err := p.conn.ChanSubscribe(inbox, replies)
	require.NoError(t, err)
	defer func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Errorf("unsubscribe the probe's inbox %s: %v", inbox, err)
		}
	}()
	require.NoError(t, p.conn.FlushWithContext(testnats.Context(t)))
	data := body(t, value)
	t.Logf("$ NATS request as %s, inbox %s: %s %s", p.id, p.inbox, subject, data)
	require.NoError(t, p.conn.PublishRequest(subject, inbox, data))
	select {
	case err := <-p.errors:
		t.Logf("async error: %v", err)
		require.ErrorIs(t, err, nats.ErrPermissionViolation)
		require.Contains(t, err.Error(), "Publish to "+strconv.Quote(subject))
	case msg := <-replies:
		t.Fatalf("request was answered, not refused: headers=%v data=%s", msg.Header, msg.Data)
	case <-testwait.Context(t).Done():
		t.Fatal("no asynchronous permission violation was observed; a timeout proves no refusal")
	}
	require.NoError(t, p.conn.FlushWithContext(testnats.Context(t)))
	select {
	case msg := <-replies:
		t.Fatalf("refused request also received a reply: %s", msg.Data)
	default:
	}
}

// dispatchPulls reports the grant at test time, including deny entries, rather than assuming
// that a serving Dispatch either has or lacks a binding of the declared durable.
func dispatchPulls() bool {
	grant := natsgrant.Dispatch(dispatchHost)
	admits := func(pattern string) bool { return bus.SubjectContains(pattern, pullSubject) }
	return slices.ContainsFunc(grant.Publish, admits) && !slices.ContainsFunc(grant.PublishDeny, admits)
}

// cleanEnvironment prevents an inherited credential, server or naming mode changing a case.
func cleanEnvironment() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "NATS_") || strings.HasPrefix(entry, "ENVOY_CONSUMER_NAMES=")
	})
}

// result keeps the command's separate outputs, exit code and elapsed time.
type result struct {
	stdout, stderr string
	exit           int
	elapsed        time.Duration
}

// runCommand runs path with args and env, and hands each whole line of its stderr to stderrLine,
// where that is not nil, as the program writes it.
func runCommand(t *testing.T, path string, args, env []string, stderrLine func(string)) result {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), path, args...)
	cmd.Env = env
	var stdout bytes.Buffer
	stderr := &lineWriter{line: stderrLine}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	t.Logf("$ %s", cmd.String())
	start := time.Now()
	err := cmd.Run()
	got := result{stdout: stdout.String(), stderr: stderr.String(), elapsed: time.Since(start)}
	if err != nil {
		var exited *exec.ExitError
		require.ErrorAs(t, err, &exited, "run data binary")
		got.exit = exited.ExitCode()
	}
	t.Logf("stdout:\n%sstderr:\n%sexit status: %d; elapsed: %s", got.stdout, got.stderr, got.exit, got.elapsed)
	return got
}

// lineWriter keeps what is written to it and hands each whole line, without its newline, to line,
// where that is not nil. It keeps its bytes in a field rather than embedding a bytes.Buffer: os/exec
// copies a pipe with io.Copy, which would take an embedded buffer's ReadFrom and never call Write.
type lineWriter struct {
	kept    bytes.Buffer
	line    func(string)
	partial []byte
}

func (w *lineWriter) String() string { return w.kept.String() }

func (w *lineWriter) Write(p []byte) (int, error) {
	w.kept.Write(p)
	if w.line == nil {
		return len(p), nil
	}
	w.partial = append(w.partial, p...)
	for {
		end := bytes.IndexByte(w.partial, '\n')
		if end < 0 {
			return len(p), nil
		}
		w.line(string(w.partial[:end]))
		w.partial = w.partial[end+1:]
	}
}

// calloutFlags lists the names of the flags calloutd takes, from the flag list its -h prints. Go's
// flag package begins the line of each flag in that list with two spaces and a dash, and each line
// of usage text with spaces and a tab. Every calloutd this test drives takes -services, so output
// that lists no -services is no flag list: the case fails rather than reading it as a calloutd that
// lacks a flag.
func calloutFlags(t *testing.T, path string) []string {
	t.Helper()
	help := runCommand(t, path, []string{"-h"}, cleanEnvironment(), nil)
	var names []string
	for line := range strings.Lines(help.stdout + help.stderr) {
		rest, ok := strings.CutPrefix(line, "  -")
		if fields := strings.Fields(rest); ok && len(fields) != 0 {
			names = append(names, fields[0])
		}
	}
	require.Contains(t, names, "services", "calloutd -h printed no flag list")
	return names
}

// topology runs every apply/check through the shipped program, with exactly one credential file.
func (h *hub) topology(t *testing.T, word string, id identity, mode string, extra ...string) result {
	t.Helper()
	return h.topologyThrough(t, h.urls, nil, word, id, mode, extra...)
}

// topologyThrough is topology with --servers naming servers alone, handing each line of the
// program's stderr to stderrLine, where that is not nil, as the program writes it.
func (h *hub) topologyThrough(t *testing.T, servers []string, stderrLine func(string), word string, id identity, mode string, extra ...string) result {
	t.Helper()
	args := []string{"topology", word, "--servers", strings.Join(servers, ",")}
	if id.seeded {
		args = append(args, "--seed-file", h.seeds[id.name])
	} else {
		args = append(args, "--token-file", h.tokens[id.name])
	}
	env := cleanEnvironment()
	if mode != "" {
		env = append(env, "ENVOY_CONSUMER_NAMES="+mode)
		t.Logf("ENVOY_CONSUMER_NAMES=%s", mode)
	} else {
		t.Log("ENVOY_CONSUMER_NAMES is unset")
	}
	return runCommand(t, h.bin.infra, append(args, extra...), env, stderrLine)
}

// topologyAdmission runs the same command as envoy-infra, linked into the test so its
// admission timers use synthetic time. The server and callout still answer over real sockets.
func (h *hub) topologyAdmission(t *testing.T, word, tokenFile, wait string, stderrLine func(string)) result {
	t.Helper()
	args := []string{word, "--servers", strings.Join(h.urls, ","), "--token-file", tokenFile, "--admit-wait", wait}
	var got result
	synctest.Test(t, func(t *testing.T) {
		var stdout bytes.Buffer
		stderr := &lineWriter{line: stderrLine}
		start := time.Now()
		code := command.Command(t.Context(), args, &stdout, stderr, func(string) string { return "" })
		got = result{stdout: stdout.String(), stderr: stderr.String(), exit: code, elapsed: time.Since(start)}
	})
	t.Logf("stdout:\n%sstderr:\n%sexit status: %d; elapsed (synthetic): %s", got.stdout, got.stderr, got.exit, got.elapsed)
	return got
}

func (got result) want(t *testing.T, exit int, lines ...string) {
	t.Helper()
	require.Equal(t, exit, got.exit)
	want := ""
	if len(lines) != 0 {
		want = strings.Join(lines, "\n") + "\n"
	}
	require.Equal(t, want, got.stdout)
}
