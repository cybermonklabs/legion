//go:build natslive

package realhub_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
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

	"github.com/sjawhar/envoy/infra/core"
	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/topology"
)

var (
	serverPath  = flag.String("nats-server", "", "Bazel data path of nats-server 2.15.4")
	infraPath   = flag.String("envoy-infra", "", "Bazel data path of envoy-infra")
	calloutPath = flag.String("calloutd", "", "Bazel data path of calloutd")
)

// TestMain runs every test, and each envoy-infra it starts, under the hold, the production default.
func TestMain(m *testing.M) {
	if err := os.Setenv("ENVOY_TOPOLOGY_HOLD", "reserved"); err != nil {
		fmt.Fprintf(os.Stderr, "set ENVOY_TOPOLOGY_HOLD: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testwait.Run(m))
}

type binaries struct{ server, infra, callout string }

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

var serviceKinds = []string{"topology", "jsread", "listener", "webhook-listener", "dispatch", "daemon"}

const (
	jsAPI         = "$JS.API."
	dispatchHost  = "realhub-dispatch"
	webhookHost   = "realhub-webhook-listener"
	createSubject = jsAPI + "CONSUMER.CREATE." + topology.CIEventsStream + "." + topology.ClickHouseCIDurable + "." + topology.CIEventsSubjects
	pullSubject   = jsAPI + "CONSUMER.MSG.NEXT." + topology.CIEventsStream + "." + topology.ClickHouseCIDurable
	directSubject = jsAPI + "DIRECT.GET." + topology.CIEventsStream
	getSubject    = jsAPI + "STREAM.MSG.GET." + topology.CIEventsStream
	deleteSubject = jsAPI + "CONSUMER.DELETE." + topology.CIEventsStream + "." + topology.ClickHouseCIDurable
)

type hub struct {
	bin      binaries
	dir      string
	keys     string
	auth     core.Authorization
	seeds    map[string]string
	tokens   map[string]string
	urls     []string
	monitors []string
	confs    []string
	members  []*cmdtest.Process
	callout  *cmdtest.Process
	http     *http.Client
	ctx      context.Context
}

// newHub starts the hub with each bucket a listener copies already made.
func newHub(t *testing.T, bin binaries, cutConsumerCreate bool) *hub {
	t.Helper()
	h := newEmptyHub(t, bin, natsgrant.Topology(), cutConsumerCreate)
	h.makeCopiedBuckets(t)
	return h
}

func newEmptyHub(t *testing.T, bin binaries, topologyGrant natsgrant.Permissions, cutConsumerCreate bool) *hub {
	t.Helper()
	h := &hub{bin: bin, dir: t.TempDir(), seeds: map[string]string{}, tokens: map[string]string{}, ctx: testwait.Context(t)}
	h.http = &http.Client{Transport: &http.Transport{}}
	t.Cleanup(h.http.CloseIdleConnections)
	keys, err := testnats.MakeCalloutKeys()
	require.NoError(t, err)
	h.keys = filepath.Join(h.dir, "keys")
	require.NoError(t, os.Mkdir(h.keys, 0o700))
	require.NoError(t, keys.WriteSeeds(h.keys))
	seededGrant := topologyGrant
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
		{"topology", seededGrant},
	}
	hubUser := func(name, public string, grant natsgrant.Permissions) core.User {
		return core.User{Name: name, NKey: public, HasSeed: true,
			Publish: &core.Rules{Allow: grant.Publish, Deny: grant.PublishDeny}, Subscribe: &core.Rules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny}}
	}
	h.auth = core.Authorization{Callout: &core.AuthCallout{Issuer: keys.IssuerPublic, XKey: keys.XKeyPublic, ServiceUser: "auth"}}
	h.auth.Users = []core.User{hubUser("auth", keys.ServicePublic, natsgrant.Permissions{Publish: []string{"$SYS._INBOX.>"}, Subscribe: []string{"$SYS.REQ.USER.AUTH"}})}
	for _, row := range grants {
		seed, public := testnats.User(t)
		path := filepath.Join(h.dir, row.name+".seed")
		require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
		h.seeds[row.name] = path
		h.auth.Users = append(h.auth.Users, hubUser(row.name, public, row.grant))
	}
	authConf := h.authConf(t)
	require.NoError(t, os.Mkdir(filepath.Join(h.dir, "tokens"), 0o700))
	for _, kind := range append(slices.Clone(serviceKinds), "unlisted") {
		path := filepath.Join(h.dir, "tokens", account(kind))
		require.NoError(t, os.WriteFile(path, []byte(rand.Text()+"\n"), 0o600))
		h.tokens[kind] = path
	}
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
				int64(testnats.LargeFileStoreLimit), address(ports[3*i+1]), strings.Join(routes, ", "), authConf)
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

// makeCopiedBuckets makes each bucket a listener copies with its row's configuration, as a stack that
// ran before its first apply holds it.
func (h *hub) makeCopiedBuckets(t *testing.T) {
	t.Helper()
	admin := h.open(t, user("admin"))
	for _, store := range topology.Declared() {
		if store.Copied {
			admin.api(t, jsAPI+"STREAM.CREATE."+store.Name(), store.CreateConfig(), nil)
		}
	}
}

func account(kind string) string { return "system:serviceaccount:realhub:" + kind }

func (h *hub) startCallout(t *testing.T, omitTopology bool, flags ...string) {
	t.Helper()
	var entries []string
	for _, kind := range serviceKinds {
		if omitTopology && kind == "topology" {
			continue
		}
		machine := "-"
		switch kind {
		case "listener":
			machine = "realhub-" + kind
		case "webhook-listener":
			machine = webhookHost
		case "dispatch":
			machine = dispatchHost
		}
		entries = append(entries, kind+"/"+machine+"/*="+account(kind))
	}
	args := []string{"-keys", h.keys, "-nats", h.urls[0], "-services", strings.Join(entries, " "), "-service-tokens", filepath.Join(h.dir, "tokens")}
	cmd := exec.Command(h.bin.callout, append(args, flags...)...)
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

func (h *hub) consumersHeld(i int, stream string) ([]string, error) {
	var info struct {
		Accounts []struct {
			Streams []struct {
				Name      string
				Consumers []struct{ Name string } `json:"consumer_detail"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	if err := h.monitor(i, "/jsz?consumers=true", &info); err != nil {
		return nil, err
	}
	for _, account := range info.Accounts {
		for _, held := range account.Streams {
			if held.Name != stream {
				continue
			}
			names := make([]string, len(held.Consumers))
			for j, consumer := range held.Consumers {
				names[j] = consumer.Name
			}
			return names, nil
		}
	}
	return nil, fmt.Errorf("member n%d holds no stream %s", i+1, stream)
}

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

type route struct {
	Rid        uint64    `json:"rid"`
	RemoteName string    `json:"remote_name"`
	Account    string    `json:"account"`
	Start      time.Time `json:"start"`
	Subjects   []string  `json:"subscriptions_list"`
}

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
		before, err := h.settledRoutes()
		if err != nil {
			return err.Error(), false
		}
		if refused := request(jsAPI+"STREAM.CREATE."+placement, config); refused != "" {
			return refused, false
		}
		if refused := request(jsAPI+"STREAM.DELETE."+placement, nil); refused != "" {
			return "delete the placement probe's stream: " + refused, false
		}
		after, err := h.settledRoutes()
		if err != nil || after != before {
			return fmt.Sprintf("routes changed during the probe: %s, then %s (%v)", before, after, err), false
		}
		return "", true
	})
}

func (h *hub) settledRoutes() (string, error) {
	members := make([]string, len(h.monitors))
	conns := map[string][]testnats.RouteConn{}
	for i := range h.monitors {
		members[i] = fmt.Sprintf("n%d", i+1)
		routes, err := h.routes(i, "")
		if err != nil {
			return "", fmt.Errorf("read member %s's routes: %w", members[i], err)
		}
		for _, route := range routes {
			conns[members[i]] = append(conns[members[i]], testnats.RouteConn{Rid: route.Rid, Peer: route.RemoteName, Account: route.Account, Start: route.Start})
		}
	}
	return testnats.SettledRoutes(members, conns)
}

func (h *hub) request(reads *testnats.ReadLimit, conn *nats.Conn, subject string, body []byte) (*nats.Msg, error) {
	return testnats.ReadWithin(h.ctx, reads, func(ctx context.Context) (*nats.Msg, error) {
		return conn.RequestWithContext(ctx, subject, body)
	})
}

func (h *hub) authConf(t *testing.T) string {
	t.Helper()
	conf, err := h.auth.Render(nil)
	require.NoError(t, err)
	return conf
}

func (h *hub) reloadOperatorMade(t *testing.T) {
	t.Helper()
	before := h.authConf(t)
	h.auth.StreamsOperatorMade = true
	for i := range h.members {
		h.reload(t, i, before, h.authConf(t))
	}
}

func (h *hub) reload(t *testing.T, i int, before, after string) {
	t.Helper()
	held, err := os.ReadFile(h.confs[i])
	require.NoError(t, err)
	conf := strings.Replace(string(held), before, after, 1)
	require.NotEqual(t, string(held), conf, "member n%d's configuration does not hold the replaced text, or the new text is the same", i+1)
	require.NoError(t, os.WriteFile(h.confs[i], []byte(conf), 0o600))
	t.Logf("$ kill -HUP <member n%d>, whose configuration now holds:\n%s", i+1, after)
	require.NoError(t, h.members[i].Cmd.Process.Signal(syscall.SIGHUP))
	h.members[i].WaitForOutput(t, "Reloaded server configuration")
}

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
	h.reload(t, i, "cluster {\n", fmt.Sprintf("cluster {\n  pool_size: %d\n", size))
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

func (p *probe) streamNames(t *testing.T) []string {
	t.Helper()
	var inventory struct {
		Total   int      `json:"total"`
		Streams []string `json:"streams"`
	}
	p.api(t, jsAPI+"STREAM.NAMES", nil, &inventory)
	require.Len(t, inventory.Streams, inventory.Total)
	return inventory.Streams
}

var defaultDurables = map[string][]string{
	topology.Stream:     {topology.ClickHouseNotificationsDurable},
	"ENVOY_CI_EVENTS":   {"clickhouse-ci"},
	"ENVOY_CI_COPIES":   {"dispatch-ci"},
	"ENVOY_CI_RECEIPTS": {"dispatch-ci-receipts"},
	intakeStream:        {githubDurable, slackDurable},
	"KV_envoy_fanout": {
		"fanout-rows-0", "fanout-rows-1", "fanout-rows-2", "fanout-rows-3",
		"fanout-rows-4", "fanout-rows-5", "fanout-rows-6", "fanout-rows-7",
	},
}

func (h *hub) settle(t *testing.T) {
	t.Helper()
	admin := h.open(t, user("admin"))
	js, err := admin.conn.JetStream()
	require.NoError(t, err)
	names := admin.streamNames(t)
	require.NotEmpty(t, names, "apply left no streams to settle")
	for _, name := range names {
		testnats.AwaitStreamCopies(t, js, name, len(h.members))
		for _, durable := range defaultDurables[name] {
			testnats.AwaitConsumerCopies(t, js, name, durable, len(h.members))
		}
	}
}

func cleanEnvironment() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "NATS_") })
}

type result struct {
	stdout, stderr string
	exit           int
	elapsed        time.Duration
}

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

func (h *hub) topology(t *testing.T, word string, id identity, extra ...string) result {
	t.Helper()
	return h.topologyThrough(t, h.urls, nil, word, id, extra...)
}

func (h *hub) topologyThrough(t *testing.T, servers []string, stderrLine func(string), word string, id identity, extra ...string) result {
	t.Helper()
	args := []string{"topology", word, "--set", "one", "--servers", strings.Join(servers, ",")}
	if id.seeded {
		args = append(args, "--seed-file", h.seeds[id.name])
	} else {
		args = append(args, "--token-file", h.tokens[id.name])
	}
	return runCommand(t, h.bin.infra, append(args, extra...), cleanEnvironment(), stderrLine)
}

func (h *hub) topologyAdmission(t *testing.T, word, tokenFile, wait string, stderrLine func(string)) result {
	t.Helper()
	args := []string{word, "--set", "one", "--servers", strings.Join(h.urls, ","), "--token-file", tokenFile, "--admit-wait", wait}
	var got result
	synctest.Test(t, func(t *testing.T) {
		var stdout bytes.Buffer
		stderr := &lineWriter{line: stderrLine}
		start := time.Now()
		code := command.Command(t.Context(), args, &stdout, stderr)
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

func (got result) wantBesideOwed(t *testing.T, exit int, lines ...string) {
	t.Helper()
	require.Equal(t, exit, got.exit)
	var rest []string
	owed := 0
	for _, line := range strings.Split(strings.TrimSuffix(got.stdout, "\n"), "\n") {
		switch {
		case line == "":
		case strings.Contains(line, ": owed, ") || strings.HasPrefix(line, "left stream "):
			owed++
		default:
			rest = append(rest, line)
		}
	}
	require.Equal(t, lines, rest)
	require.Positive(t, owed, "the notification stream's keyed lanes print as owed")
}

// notificationFamilies are the protected families a create of ENVOY_NOTIFICATIONS captures, in the
// order of natsgrant.ProtectedFamilies.
var notificationFamilies = []string{
	"notifications.envoy.agentinput.cut",
	"notifications.envoy.deadletter.*.*",
}

// wantFamiliesOwed requires one line for each protected family that ENVOY_NOTIFICATIONS was made without.
func (got result) wantFamiliesOwed(t *testing.T) {
	t.Helper()
	for _, family := range notificationFamilies {
		require.Contains(t, strings.Split(got.stdout, "\n"), "left stream "+topology.Stream+`: subjects is absent, declared "`+family+
			`": owed, waiting for the auth service: this release cannot read that it denies `+family)
	}
}

// takesAMessage connects as a listener does to a hub whose streams an operator made, publishes one stored
// message and reads it back from the hub.
func (h *hub) takesAMessage(t *testing.T) {
	t.Helper()
	environment := map[string]string{natscred.NkeySeedFileEnvVar: h.seeds["admin"], bus.StreamsOperatorMadeEnvVar: "1"}
	client, err := bus.Connect(h.urls, bus.WithName(t.Name()), bus.WithEnvironment(func(key string) (string, bool) {
		value, ok := environment[key]
		return value, ok
	}))
	require.NoError(t, err, "a client's start on the hub")
	t.Cleanup(client.Close)
	const topic = "notifications.dispatch.issue.T-1.comment.created"
	require.NoError(t, client.Publish(contracts.Envelope{
		EventID: "event-first", Source: "dispatch", SourceEventID: "first", Topic: topic, DedupeKey: "dispatch.event.first",
	}))
	js, err := h.open(t, user("admin")).conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	stored, err := js.GetLastMsg(topology.Stream, topic)
	require.NoError(t, err)
	require.Contains(t, string(stored.Data), "event-first")
}

func heldLines() []string {
	return []string{"held stream " + topology.Stream + ": the row is reserved, and the hold (ENVOY_TOPOLOGY_HOLD) leaves it as the hub holds it"}
}

// makeReserved makes ENVOY_NOTIFICATIONS with its complete row but its keyed lanes and a stream
// identity, as a hub that ran before its first apply holds it.
func (h *hub) makeReserved(t *testing.T) {
	t.Helper()
	for _, row := range topology.Declared() {
		if row.Name() != topology.Stream {
			continue
		}
		config := row.CreateConfig()
		config.Metadata[topology.StreamIDMetadataKey] = "0123456789abcdef0123456789abcdef"
		var made nats.StreamInfo
		h.open(t, user("admin")).api(t, jsAPI+"STREAM.CREATE."+topology.Stream, config, &made)
		require.Equal(t, topology.Stream, made.Config.Name)
		return
	}
	t.Fatalf("the table holds no row %s", topology.Stream)
}

// makeReservedConsumers makes each declared consumer of ENVOY_NOTIFICATIONS with the create apply
// sends, as an apply that held the stream leaves them, and waits for their copies.
func (h *hub) makeReservedConsumers(t *testing.T) {
	t.Helper()
	admin := h.open(t, user("admin"))
	js, err := admin.conn.JetStream()
	require.NoError(t, err)
	for _, row := range topology.Declared() {
		if row.Name() != topology.Stream {
			continue
		}
		testnats.AwaitSettledStream(t, js, topology.Stream)
		for _, consumer := range row.Consumers {
			admin.api(t, jsAPI+"CONSUMER.CREATE."+topology.Stream+"."+consumer.Config.Durable,
				map[string]any{"stream_name": topology.Stream, "config": consumer.Config, "action": "create"}, nil)
			testnats.AwaitConsumerCopies(t, js, topology.Stream, consumer.Config.Durable, row.Config().Replicas)
		}
		return
	}
	t.Fatalf("the table holds no row %s", topology.Stream)
}

func madeLines() []string {
	var made []string
	for _, store := range topology.Declared() {
		if store.Unresolved() || store.Copied || store.Reserved || store.Name() == handledStream {
			continue
		}
		made = append(made, "made stream "+store.Name())
		for _, consumer := range store.Consumers {
			made = append(made, "made consumer "+consumer.Config.Durable+" on stream "+store.Name())
		}
	}
	return made
}
