//go:build linux

package holddriver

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
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/heldcmd"
	"github.com/sjawhar/envoy/infra/writerhold/holdnative"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	natsAudience       = "envoy-nats"
	brokerAudience     = "envoy-broker-e2e"
	operatorAccount    = "system:serviceaccount:envoy-operator:envoy-operator"
	probeAccount       = "system:serviceaccount:envoy-operator:envoy-hold-probe"
	listenerAccountA   = "system:serviceaccount:envoy-e2e:listener-a"
	listenerAccountB   = "system:serviceaccount:envoy-e2e:listener-b"
	listenerMachineA   = "hub-a"
	listenerMachineB   = "hub-b"
	signingKeySecret   = "projects/hold-e2e/secrets/" + writerhold.SigningKeySecret
	localBrokerCluster = "hold-e2e-cluster"
	localBrokerNS      = "envoy"
	localBrokerDeploy  = "envoy-broker"
)

type calloutKeys struct {
	serviceSeed, issuerSeed, xkeySeed       string
	servicePublic, issuerPublic, xkeyPublic string
	serviceFile, issuerFile, xkeyFile       string
}

type natsServerInfo struct {
	name        string
	clientPort  int
	monitorPort int
	clusterPort int
	extraPort   int
	storeDir    string
}

type brokerReplica struct {
	name        string
	proc        *holdnative.Process
	id          holdnative.Identity
	httpPort    int
	metricsAddr string
	holdRead    bool
}

// The stack's two auth replicas, started in authReplicas' order. Only unawareReplica can run
// without reading the hold row (stackOptions.replica1NoHoldRead).
const (
	awareReplica   = "broker-0"
	unawareReplica = "broker-1"
)

var authReplicas = [...]string{awareReplica, unawareReplica}

type stackOptions struct {
	// omitCIState leaves the hub without KV_envoy_ci_state: seedStreams backs it up into
	// ciStateArchive and deletes it (archiveCIState), so a case's `buckets restore` of it has a
	// whole archive and a target the hub does not hold.
	omitCIState        bool
	replica1NoHoldRead bool
	topologyKind       string
	omitLastRestart    bool
	seedMeasure        bool
}

type stack struct {
	cfg             driverConfig
	opts            stackOptions
	run             *holdnative.Run
	children        []*holdnative.Process
	secrets         []string
	nativeHost      *holdnative.Host
	host            writerhold.Host
	servers         []natsServerInfo
	bootstrapEnds   time.Time
	extraServer     *holdnative.Process
	peerPorts       []int
	peerRoutePass   string
	peerRoutes      []string
	callout         calloutKeys
	issuer          *holdnative.Process
	issuerURL       string
	operatorToken   string
	probeToken      string
	listenerTokA    string
	listenerTokB    string
	verifyKeys      string
	dbName          string
	caseDBURL       string
	brokerPoolURL   string
	brokerDigest    string
	replicas        []*brokerReplica
	brokers         holdnative.Brokers
	httpClient      *http.Client
	connectHook     func(ctx context.Context, next func(context.Context) (*nats.Conn, error)) (*nats.Conn, error)
	authorization   *authorizationObserver
	observerConfigs []string
}

// startStack returns a failed setup's error with what each started child left (childEvidence),
// read while the children's exits are still their own: before close stops the rest, and before
// the caller's work directory, which holds their logs, is gone.
func startStack(ctx context.Context, cfg driverConfig, opts stackOptions) (_ *stack, err error) {
	run, err := holdnative.NewRun(cfg.workDir)
	if err != nil {
		return nil, fmt.Errorf("create holdnative run: %w", err)
	}
	s := &stack{
		cfg:        cfg,
		opts:       opts,
		run:        run,
		httpClient: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}},
	}
	defer func() {
		if err == nil {
			return
		}
		if evidence := s.childEvidence(true); len(evidence) > 0 {
			err = fmt.Errorf("%w; child processes at the failure: %s", err, strings.Join(evidence, "; "))
		}
		s.close()
	}()

	s.brokerDigest, err = fileSHA256(cfg.brokerBin)
	if err != nil {
		return nil, fmt.Errorf("digest broker binary: %w", err)
	}

	if err := s.createDatabase(ctx); err != nil {
		return nil, err
	}
	if err := s.makeCalloutKeys(); err != nil {
		return nil, err
	}
	if err := s.startNATSCluster(ctx); err != nil {
		return nil, err
	}
	if err := s.startIssuer(ctx); err != nil {
		return nil, err
	}
	if err := s.runKeygen(ctx); err != nil {
		return nil, err
	}
	if err := s.startBrokers(ctx); err != nil {
		return nil, err
	}
	if err := s.bootstrapHoldRow(ctx); err != nil {
		return nil, err
	}
	if err := s.seedStreams(ctx); err != nil {
		return nil, err
	}
	if s.opts.topologyKind == "undeclared-route" {
		if err := s.startUndeclaredPeer(ctx, s.peerPorts, s.peerRoutePass, s.peerRoutes); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *stack) close() {
	if s.run != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		_ = s.run.Stop(stopCtx, 5*time.Second)
		cancel()
	}
	if s.dbName != "" {
		dropCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = s.dropDatabase(dropCtx)
		cancel()
	}
}

// A failure's evidence is bounded: logTailBytes is the most log text one child adds to it and
// maxChildFailures the most lines a case report keeps of children found down.
const (
	logTailBytes     = 2048
	maxChildFailures = 16
)

// The credential shapes redactLine masks whatever their source: a URL's userinfo, where a
// route's, a client's or a database's password stands, read to the last "@" of the URL's run,
// and a compact JSON Web Token, which each platform token of this stack is.
var (
	urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s"'` + "`" + `]*@`)
	compactJWT  = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)
)

// childEvidence is one line (evidenceLine) for each child of the run that has started, for a
// failure's report: every such child when all is set, as a failed setup asks, and otherwise only
// a child that is down, its latest generation reaped, since no case stops a child and leaves it
// stopped. s.children are the run's declared children in declaration order, and s.secrets the
// credential values the stack made or was handed. The lines are read from the generations and the
// logs holdnative retains, so they are taken before the caller's work directory, which holds the
// logs, goes.
func (s *stack) childEvidence(all bool) []string {
	var lines []string
	for _, p := range s.children {
		history := p.History()
		if len(history) == 0 {
			continue
		}
		if all || history[len(history)-1].Reaped {
			lines = append(lines, evidenceLine(history, s.secrets))
		}
	}
	return lines
}

// recordChildFailures adds to report's evidence, under child_failures, a line for each child of
// this stack that is down. A case's stacks share the key, which holds at most maxChildFailures
// lines; child_failures_omitted counts the lines past that bound.
func (s *stack) recordChildFailures(report *caseReport) {
	down := s.childEvidence(false)
	if len(down) == 0 {
		return
	}
	if report.Evidence == nil {
		report.Evidence = map[string]any{}
	}
	kept, _ := report.Evidence["child_failures"].([]string)
	room := min(len(down), maxChildFailures-len(kept))
	report.Evidence["child_failures"] = append(kept, down[:room]...)
	if room < len(down) {
		omitted, _ := report.Evidence["child_failures_omitted"].(int)
		report.Evidence["child_failures_omitted"] = omitted + len(down) - room
	}
}

// evidenceLine is one child's line of a failure's evidence: each generation History retains, by
// its identity and whether it still runs or the wait status it was reaped with, then the end of
// the latest generation's log (logTail), quoted, so the line holds no line break.
func evidenceLine(history []holdnative.ProcessState, secrets []string) string {
	var b strings.Builder
	for i, state := range history {
		if i > 0 {
			b.WriteString(", then ")
		}
		b.WriteString(state.Identity.String())
		switch {
		case !state.Reaped:
			b.WriteString(" still running")
		case state.Exit.Seen:
			b.WriteString(" exited: " + state.Exit.Reason)
		default:
			b.WriteString(" exited: its wait status was not observed")
		}
	}
	latest := history[len(history)-1]
	text, size, err := logTail(latest.Identity.LogPath, latest.Reaped, secrets)
	switch {
	case err != nil:
		fmt.Fprintf(&b, ", its log could not be read: %v", err)
	case size == 0:
		b.WriteString(", its log is empty")
	case text == "":
		fmt.Fprintf(&b, ", its %d-byte log has no whole line to show within its last %d bytes", size, logTailBytes)
	default:
		fmt.Fprintf(&b, ", its %d-byte log ends: %q", size, text)
	}
	return b.String()
}

// logTail reads the end of a child's retained log for a failure's evidence: at most logTailBytes
// of text, and only whole lines, so neither a line the bound cut nor, while the child still runs
// (final unset), a last line it has not ended is shown. Each line is cleanLine's. A mask can be
// longer than what it stands for, so the earliest lines go until the bound holds, and text that
// still holds an nkey seed, one that spans its lines, is withheld whole. size is the log's.
func logTail(path string, final bool, secrets []string) (text string, size int64, err error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", 0, err
	}
	size = info.Size()
	// The byte before the bound's window says whether the window starts a line.
	from := max(size-logTailBytes-1, 0)
	raw := make([]byte, size-from)
	n, err := file.ReadAt(raw, from)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", size, err
	}
	raw = raw[:n]
	if size > logTailBytes {
		_, raw, _ = bytes.Cut(raw, []byte("\n"))
	}
	if !final {
		raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	}
	if len(raw) == 0 {
		return "", size, nil
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	for i, line := range lines {
		lines[i] = cleanLine(line, secrets)
	}
	text = strings.Join(lines, "\n")
	for len(text) > logTailBytes {
		_, text, _ = strings.Cut(text, "\n")
	}
	if bus.HoldsSeed(text) {
		text = "[withheld: an nkey seed spans these lines]"
	}
	return text, size, nil
}

// cleanLine is one log line as a failure's evidence shows it: a line that holds an nkey seed
// (bus.HoldsSeed, in any spelling) is withheld whole, and any other has its credentials masked
// (redactLine), a tab made a space and every other rune that does not print made "?", so no line
// moves the cursor or starts a line of its own where the evidence prints.
func cleanLine(line string, secrets []string) string {
	if bus.HoldsSeed(line) {
		return "[line withheld: it holds an nkey seed]"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case r == '\uFFFD' || !strconv.IsPrint(r):
			return '?'
		}
		return r
	}, redactLine(line, secrets))
}

// redactLine masks credential shapes before literal values: replacing a short secret inside a
// JWT first could hide its shape and leave the rest of that token visible.
func redactLine(line string, secrets []string) string {
	line = urlUserinfo.ReplaceAllString(line, "${1}[redacted]@")
	line = compactJWT.ReplaceAllString(line, "[redacted]")
	for _, secret := range secrets {
		if secret != "" {
			line = strings.ReplaceAll(line, secret, "[redacted]")
		}
	}
	return line
}

func (s *stack) createDatabase(ctx context.Context) error {
	suffix, err := randomHex(6)
	if err != nil {
		return fmt.Errorf("generate database suffix: %w", err)
	}
	s.dbName = "envoy_hold_" + suffix

	u, err := url.Parse(s.cfg.pgDSN)
	if err != nil {
		return fmt.Errorf("parse postgres DSN: %w", err)
	}
	if password, ok := u.User.Password(); ok {
		s.secrets = append(s.secrets, password)
	}
	conn, err := pgx.Connect(ctx, s.cfg.pgDSN)
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{s.dbName}.Sanitize()); err != nil {
		return fmt.Errorf("create database %s: %w", s.dbName, err)
	}
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(s.dbName)); err != nil {
		return fmt.Errorf("disable jit on database %s: %w", s.dbName, err)
	}

	caseURL := *u
	caseURL.Path = "/" + s.dbName
	s.caseDBURL = caseURL.String()

	poolURL := caseURL
	q := poolURL.Query()
	q.Set("pool_max_conns", "10")
	poolURL.RawQuery = q.Encode()
	s.brokerPoolURL = poolURL.String()
	return nil
}

func (s *stack) dropDatabase(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, s.cfg.pgDSN)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	_, _ = conn.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", s.dbName)
	_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{s.dbName}.Sanitize())
	return err
}

func (s *stack) deleteHoldRow(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, s.caseDBURL)
	if err != nil {
		return fmt.Errorf("connect to case database to delete hold row: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tag, err := conn.Exec(ctx, "DELETE FROM public.nats_hold WHERE id = 1")
	if err != nil {
		return fmt.Errorf("delete public.nats_hold row: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("expected 1 deleted hold row, got %d", tag.RowsAffected())
	}
	return nil
}

func (s *stack) makeCalloutKeys() error {
	dir := filepath.Join(s.run.Dir(), "callout")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create callout dir: %w", err)
	}
	for _, spec := range []struct {
		create             func() (nkeys.KeyPair, error)
		seed, public, file *string
		name               string
	}{
		{nkeys.CreateUser, &s.callout.serviceSeed, &s.callout.servicePublic, &s.callout.serviceFile, "service.seed"},
		{nkeys.CreateAccount, &s.callout.issuerSeed, &s.callout.issuerPublic, &s.callout.issuerFile, "issuer.seed"},
		{nkeys.CreateCurveKeys, &s.callout.xkeySeed, &s.callout.xkeyPublic, &s.callout.xkeyFile, "xkey.seed"},
	} {
		kp, err := spec.create()
		if err != nil {
			return fmt.Errorf("generate %s: %w", spec.name, err)
		}
		seed, err := kp.Seed()
		if err != nil {
			return fmt.Errorf("seed %s: %w", spec.name, err)
		}
		pub, err := kp.PublicKey()
		if err != nil {
			return fmt.Errorf("public key %s: %w", spec.name, err)
		}
		path := filepath.Join(dir, spec.name)
		if err := os.WriteFile(path, append(seed, '\n'), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", spec.name, err)
		}
		*spec.seed = string(seed)
		s.secrets = append(s.secrets, string(seed))
		*spec.public = pub
		*spec.file = path
	}
	return nil
}

func (s *stack) startNATSCluster(ctx context.Context) error {
	const count = 3
	needPorts := count * 4
	if s.opts.topologyKind == "undeclared-route" {
		needPorts += 3
	}
	ports, err := s.cfg.ports.allocate(ctx, needPorts)
	if err != nil {
		return fmt.Errorf("allocate fixed loopback NATS ports: %w", err)
	}
	routePass, err := randomHex(16)
	if err != nil {
		return fmt.Errorf("generate route password: %w", err)
	}
	s.secrets = append(s.secrets, routePass)
	s.servers = make([]natsServerInfo, count)
	routeURLs := make([]string, count)
	for i := range count {
		base := i * 4
		name := fmt.Sprintf("envoy-nats-%d", i)
		storeDir := filepath.Join(s.run.Dir(), "stores", name)
		if err := os.MkdirAll(storeDir, 0o700); err != nil {
			return fmt.Errorf("create store dir for %s: %w", name, err)
		}
		s.servers[i] = natsServerInfo{
			name:        name,
			clientPort:  ports[base],
			monitorPort: ports[base+1],
			clusterPort: ports[base+2],
			extraPort:   ports[base+3],
			storeDir:    storeDir,
		}
		if s.opts.topologyKind == "cluster-no-route-auth" {
			routeURLs[i] = fmt.Sprintf("%q", fmt.Sprintf("nats-route://127.0.0.1:%d", ports[base+2]))
		} else {
			routeURLs[i] = fmt.Sprintf("%q", fmt.Sprintf("nats-route://route:%s@127.0.0.1:%d", routePass, ports[base+2]))
		}
	}
	routesList := "[" + strings.Join(routeURLs, ", ") + "]"

	cfgDir := filepath.Join(s.run.Dir(), "nats-config")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return fmt.Errorf("create nats config dir: %w", err)
	}
	natsConf, authConf, err := s.renderNATSConfig()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "nats.conf"), []byte(natsConf), 0o600); err != nil {
		return fmt.Errorf("write nats.conf: %w", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "auth.conf"), []byte(authConf), 0o600); err != nil {
		return fmt.Errorf("write auth.conf: %w", err)
	}

	declared := make([]holdnative.Server, count)
	for i, srv := range s.servers {
		env := []string{
			"HOLD_NATS_SERVER_NAME=" + strconv.Quote(srv.name),
			"HOLD_NATS_CLIENT_ADDR=" + strconv.Quote(fmt.Sprintf("127.0.0.1:%d", srv.clientPort)),
			"HOLD_NATS_MONITOR_ADDR=" + strconv.Quote(fmt.Sprintf("127.0.0.1:%d", srv.monitorPort)),
			"HOLD_NATS_CLUSTER_ADDR=" + strconv.Quote(fmt.Sprintf("127.0.0.1:%d", srv.clusterPort)),
			"HOLD_NATS_STORE_DIR=" + strconv.Quote(srv.storeDir),
			"HOLD_NATS_ROUTE_URLS=" + routesList,
		}
		if s.opts.topologyKind != "cluster-no-route-auth" {
			env = append(env, "HOLD_NATS_ROUTE_PASSWORD="+strconv.Quote(routePass))
		}
		if needsExtraPort(s.opts.topologyKind) {
			env = append(env, "HOLD_NATS_EXTRA_ADDR="+strconv.Quote(fmt.Sprintf("127.0.0.1:%d", srv.extraPort)))
		}
		declared[i] = holdnative.Server{
			Name:        srv.name,
			Env:         env,
			ClientPort:  srv.clientPort,
			MonitorPort: srv.monitorPort,
		}
	}
	// Retain exactly the resolved configuration used by each immutable launch.
	// Observation is enabled only after these and every /varz advertisement pass.
	for _, server := range declared {
		s.observerConfigs = append(s.observerConfigs, resolvedObserverConfig(natsConf, authConf, server.Env))
	}

	host, err := holdnative.NewHost(s.run, holdnative.HostConfig{
		Binary:     s.cfg.natsBin,
		Version:    s.cfg.natsVersion,
		ConfigDir:  cfgDir,
		ConfigFile: "nats.conf",
		Servers:    declared,
	})
	if err != nil {
		return fmt.Errorf("create holdnative host: %w", err)
	}
	s.nativeHost = host
	s.host = host
	if s.opts.omitLastRestart {
		s.host = omitLastRestartHost{Host: host, omit: s.servers[count-1].name}
	}

	for _, srv := range s.servers {
		p, err := host.Process(srv.name)
		if err != nil {
			return err
		}
		s.children = append(s.children, p)
		if _, err := p.Start(ctx); err != nil {
			return fmt.Errorf("start %s: %w", srv.name, err)
		}
	}
	for _, srv := range s.servers {
		p, err := host.Process(srv.name)
		if err != nil {
			return err
		}
		waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = p.WaitListening(waitCtx, srv.clientPort)
		if err == nil {
			err = p.WaitListening(waitCtx, srv.monitorPort)
		}
		cancel()
		if err != nil {
			return fmt.Errorf("wait listening %s: %w", srv.name, err)
		}
	}
	// This one allowance starts after all declared client/monitor listeners are ready.
	// Keep its absolute deadline through issuer, keygen, broker and setup-hold work:
	// metadata readiness and the first required bucket's placement share it.
	s.bootstrapEnds = time.Now().Add(45 * time.Second)
	if err := s.awaitMetaQuorum(ctx); err != nil {
		return err
	}

	if s.opts.topologyKind == "undeclared-route" {
		s.peerPorts, s.peerRoutePass, s.peerRoutes = ports[count*4:], routePass, routeURLs
	}
	return nil
}

func needsExtraPort(kind string) bool {
	switch kind {
	case "websocket", "mqtt", "leafnodes", "gateways":
		return true
	default:
		return false
	}
}

func (s *stack) renderNATSConfig() (string, string, error) {
	clusterAuth := ""
	if s.opts.topologyKind != "cluster-no-route-auth" {
		clusterAuth = `    "authorization": {
      "password": $HOLD_NATS_ROUTE_PASSWORD,
      "user": "route"
    },
`
	}
	extraBlock := ""
	switch s.opts.topologyKind {
	case "websocket":
		extraBlock = `  "websocket": {
    "listen": $HOLD_NATS_EXTRA_ADDR,
    "no_tls": true,
    "no_auth_user": "wsanon"
  },
`
	case "mqtt":
		extraBlock = `  "mqtt": {
    "listen": $HOLD_NATS_EXTRA_ADDR,
    "no_auth_user": "mqttanon"
  },
`
	case "leafnodes":
		extraBlock = `  "leafnodes": {
    "listen": $HOLD_NATS_EXTRA_ADDR
  },
`
	case "gateways":
		extraBlock = `  "gateway": {
    "name": "envoy-nats",
    "listen": $HOLD_NATS_EXTRA_ADDR
  },
`
	}

	// The lame duck settings are the deployed hub's: nats-server refuses a configuration file
	// whose lame_duck_duration is under 30 seconds, or whose grace period is not under it.
	// The store must cover the table's byte reservations even when the fixture stores little.
	natsConf := fmt.Sprintf(`{
  include auth.conf;
  "listen": $HOLD_NATS_CLIENT_ADDR,
  "http": $HOLD_NATS_MONITOR_ADDR,
  "server_name": $HOLD_NATS_SERVER_NAME,
  "cluster": {
%s    "listen": $HOLD_NATS_CLUSTER_ADDR,
    "name": "envoy-nats",
    "no_advertise": true,
    "ping_interval": "30s",
    "ping_max": 2,
    "routes": $HOLD_NATS_ROUTE_URLS
  },
%s  "jetstream": {
    "max_file_store": %d,
    "max_memory_store": 0,
    "store_dir": $HOLD_NATS_STORE_DIR
  },
  "lame_duck_duration": "30s",
  "lame_duck_grace_period": "10s"
}
`, clusterAuth, extraBlock, int64(testnats.LargeFileStoreLimit))

	switch s.opts.topologyKind {
	case "accounts", "imports":
		extraExports := ""
		appImports := ""
		if s.opts.topologyKind == "imports" {
			extraExports = `    exports: [ { stream: "extra.>" } ]` + "\n"
			appImports = `    imports: [ { stream: { account: "EXTRA", subject: "extra.>" } } ]` + "\n"
		}
		authConf := fmt.Sprintf(`accounts {
  "EXTRA" {
%s  }
  "APP" {
    jetstream: enabled
    users = [
      { nkey: %q, permissions: { publish: { allow: [%q] }, subscribe: { allow: [%q] } } }
    ]
%s  }
}
authorization {
  timeout: 2
  auth_callout {
    issuer: %q
    account: "APP"
    auth_users: [ %q ]
    xkey: %q
  }
}
`, extraExports, s.callout.servicePublic, core.CalloutReplyPrefix+">", core.CalloutRequestSubject,
			appImports, s.callout.issuerPublic, s.callout.servicePublic, s.callout.xkeyPublic)
		return natsConf, authConf, nil
	case "no-auth-user", "websocket", "mqtt":
		userName := "anon"
		if s.opts.topologyKind == "websocket" {
			userName = "wsanon"
		} else if s.opts.topologyKind == "mqtt" {
			userName = "mqttanon"
		}
		topNoAuth := ""
		if s.opts.topologyKind == "no-auth-user" {
			topNoAuth = fmt.Sprintf("no_auth_user: %q\n", userName)
		}
		anonPass, err := randomHex(16)
		if err != nil {
			return "", "", fmt.Errorf("generate fallback user secret: %w", err)
		}
		s.secrets = append(s.secrets, anonPass)
		authConf := fmt.Sprintf(`%sauthorization {
  timeout: 2
  users = [
    { nkey: %q, permissions: { publish: { allow: [%q] }, subscribe: { allow: [%q] } } }
    { user: %q, pass: %q }
  ]
  auth_callout {
    issuer: %q
    account: "$G"
    auth_users: [ %q ]
    xkey: %q
  }
}
`, topNoAuth, s.callout.servicePublic, core.CalloutReplyPrefix+">", core.CalloutRequestSubject,
			userName, anonPass, s.callout.issuerPublic, s.callout.servicePublic, s.callout.xkeyPublic)
		return natsConf, authConf, nil
	}

	serviceUser := core.User{
		Name:      "envoy-auth",
		NKey:      s.callout.servicePublic,
		Publish:   &core.Rules{Allow: []string{core.CalloutReplyPrefix + ">"}},
		Subscribe: &core.Rules{Allow: []string{core.CalloutRequestSubject}},
	}
	users := []core.User{serviceUser}
	if s.opts.topologyKind == "static-user" {
		extraKP, err := nkeys.CreateUser()
		if err != nil {
			return "", "", fmt.Errorf("create extra static user key: %w", err)
		}
		extraPub, err := extraKP.PublicKey()
		if err != nil {
			return "", "", fmt.Errorf("extra static user public key: %w", err)
		}
		users = append(users, core.User{
			Name:      "envoy-move",
			NKey:      extraPub,
			Publish:   &core.Rules{Allow: []string{"$JS.API.INFO"}},
			Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
		})
	}
	auth := core.Authorization{
		Users: users,
		Callout: &core.AuthCallout{
			Issuer:      s.callout.issuerPublic,
			XKey:        s.callout.xkeyPublic,
			ServiceUser: "envoy-auth",
		},
	}
	authConf, err := auth.Render([]string{"auth.conf for holddriver external-process cluster"})
	if err != nil {
		return "", "", fmt.Errorf("render auth.conf: %w", err)
	}
	return natsConf, authConf, nil
}

func (s *stack) startUndeclaredPeer(ctx context.Context, ports []int, routePass string, routes []string) error {
	extraDir := filepath.Join(s.run.Dir(), "extra-peer")
	storeDir := filepath.Join(extraDir, "store")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		return fmt.Errorf("create undeclared peer dir: %w", err)
	}
	confPath := filepath.Join(extraDir, "nats.conf")
	confText := fmt.Sprintf(`{
  "listen": "127.0.0.1:%d",
  "http": "127.0.0.1:%d",
  "server_name": "envoy-nats-extra",
  "cluster": {
    "authorization": {
      "password": %q,
      "user": "route"
    },
    "listen": "127.0.0.1:%d",
    "name": "envoy-nats",
    "no_advertise": true,
    "routes": [ %s ]
  },
  "jetstream": {
    "store_dir": %q
  }
}
`, ports[0], ports[1], routePass, ports[2], strings.Join(routes, ", "), storeDir)
	if err := os.WriteFile(confPath, []byte(confText), 0o600); err != nil {
		return fmt.Errorf("write undeclared peer config: %w", err)
	}
	proc, err := s.run.NewProcess(holdnative.Command{
		Name: "envoy-nats-extra",
		Path: s.cfg.natsBin,
		Dir:  extraDir,
		Args: []string{"--config", confPath},
		Env:  []string{},
	})
	if err != nil {
		return fmt.Errorf("declare undeclared peer: %w", err)
	}
	s.children = append(s.children, proc)
	if _, err := proc.Start(ctx); err != nil {
		return fmt.Errorf("start undeclared peer: %w", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := proc.WaitListening(waitCtx, ports[0]); err != nil {
		return fmt.Errorf("wait undeclared peer client port: %w", err)
	}
	s.extraServer = proc
	return waitUntil(waitCtx, 100*time.Millisecond, "undeclared route visible in /routez", func() (bool, error) {
		var rz writerhold.Routez
		mon := writerhold.NewHTTPMonitor(fmt.Sprintf("http://127.0.0.1:%d", s.servers[0].monitorPort), s.httpClient)
		if err := mon.Get(waitCtx, "/routez", &rz); err != nil {
			return false, nil
		}
		for _, r := range rz.Routes {
			if r.RemoteName == "envoy-nats-extra" {
				return true, nil
			}
		}
		return false, nil
	})
}

func (s *stack) awaitMetaQuorum(ctx context.Context) error {
	waitCtx, cancel := context.WithDeadline(ctx, s.bootstrapEnds)
	defer cancel()
	var missing error
	err := waitUntil(waitCtx, 150*time.Millisecond, "NATS cluster meta quorum", func() (bool, error) {
		var leader string
		var term uint64
		for _, srv := range s.servers {
			mon := writerhold.NewHTTPMonitor(fmt.Sprintf("http://127.0.0.1:%d", srv.monitorPort), s.httpClient)
			var rz writerhold.Routez
			if err := mon.Get(waitCtx, "/routez", &rz); err != nil {
				missing = fmt.Errorf("%s /routez: %w", srv.name, err)
				return false, nil
			}
			if len(rz.Routes) < len(s.servers)-1 {
				missing = fmt.Errorf("%s has %d routes, want at least %d", srv.name, len(rz.Routes), len(s.servers)-1)
				return false, nil
			}
			var raftz writerhold.Raftz
			if err := mon.Get(waitCtx, "/raftz?group=_meta_", &raftz); err != nil {
				missing = fmt.Errorf("%s /raftz metadata group: %w", srv.name, err)
				return false, nil
			}
			found := false
			for _, groups := range raftz {
				if g, ok := groups["_meta_"]; ok && g.Leader != "" {
					if leader == "" {
						leader, term = g.Leader, g.Term
					} else if leader != g.Leader || term != g.Term {
						missing = fmt.Errorf("%s metadata leader or term disagrees with another declared member", srv.name)
						return false, nil
					}
					found = true
					break
				}
			}
			if !found {
				missing = fmt.Errorf("%s has no metadata leader", srv.name)
				return false, nil
			}
		}
		return leader != "", nil
	})
	if err != nil && missing != nil {
		return s.bootstrapError(fmt.Errorf("%w; last missing condition: %w", err, missing))
	}
	return err
}

var issuerURLPattern = regexp.MustCompile(`issuer listening url=(http://127\.0\.0\.1:[0-9]+)`)

func (s *stack) startIssuer(ctx context.Context) error {
	issuerDir := filepath.Join(s.run.Dir(), "issuer")
	if err := os.MkdirAll(issuerDir, 0o700); err != nil {
		return fmt.Errorf("create issuer dir: %w", err)
	}
	secretHex, err := randomHex(32)
	if err != nil {
		return err
	}
	s.secrets = append(s.secrets, secretHex)
	signinSecretFile := filepath.Join(issuerDir, "signin-secret")
	if err := os.WriteFile(signinSecretFile, []byte(secretHex), 0o600); err != nil {
		return fmt.Errorf("write signin secret: %w", err)
	}
	s.operatorToken = filepath.Join(issuerDir, "operator.token")
	s.probeToken = filepath.Join(issuerDir, "probe.token")
	s.listenerTokA = filepath.Join(issuerDir, "listener-a.token")
	s.listenerTokB = filepath.Join(issuerDir, "listener-b.token")

	proc, err := s.run.NewProcess(holdnative.Command{
		Name: "dev-oidc-issuer",
		Path: s.cfg.issuerBin,
		Dir:  issuerDir,
		Args: []string{
			"--token", natsAudience + "=" + operatorAccount + "=" + s.operatorToken,
			"--token", natsAudience + "=" + probeAccount + "=" + s.probeToken,
			"--token", natsAudience + "=" + listenerAccountA + "=" + s.listenerTokA,
			"--token", natsAudience + "=" + listenerAccountB + "=" + s.listenerTokB,
			"--code-flow", "hold-e2e-signin=" + signinSecretFile + "=http://127.0.0.1/signin/callback",
			"--sign-in-as", "approver@example.invalid",
		},
		Env: []string{"PATH=/usr/bin:/bin"},
	})
	if err != nil {
		return fmt.Errorf("declare issuer process: %w", err)
	}
	s.children = append(s.children, proc)
	id, err := proc.Start(ctx)
	if err != nil {
		return fmt.Errorf("start dev-oidc-issuer: %w", err)
	}
	s.issuer = proc

	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var foundURL string
	if err := waitUntil(waitCtx, 50*time.Millisecond, "dev-oidc-issuer URL", func() (bool, error) {
		raw, err := os.ReadFile(id.LogPath)
		if err != nil {
			return false, nil
		}
		if m := issuerURLPattern.FindSubmatch(raw); len(m) == 2 {
			foundURL = string(m[1])
			return true, nil
		}
		return false, nil
	}); err != nil {
		return fmt.Errorf("wait dev-oidc-issuer: %w", err)
	}
	u, err := url.Parse(foundURL)
	if err != nil {
		return fmt.Errorf("parse issuer URL %q: %w", foundURL, err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return fmt.Errorf("parse issuer port from %q: %w", foundURL, err)
	}
	if err := proc.WaitListening(waitCtx, port); err != nil {
		return fmt.Errorf("verify dev-oidc-issuer listener: %w", err)
	}
	s.issuerURL = foundURL
	return nil
}

func (s *stack) mintToken(ctx context.Context, subject, audience string) (string, error) {
	body, err := json.Marshal(map[string]string{
		"subject":  subject,
		"audience": audience,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.issuerURL+"/_dev/mint", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("mint token at %s/_dev/mint: %w", s.issuerURL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("mint token HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
		return "", fmt.Errorf("decode minted token: %v", err)
	}
	return out.Token, nil
}

func (s *stack) runKeygen(ctx context.Context) error {
	var stdout, stderr bytes.Buffer
	deps := writerhold.NewDeps(s.run.Keys, nil, nil)
	code, handled := heldcmd.Run(ctx, "hold", []string{"keygen", "--signing-key-secret", signingKeySecret}, &stdout, &stderr, deps)
	if !handled || code != 0 {
		return fmt.Errorf("hold keygen exit=%d handled=%v stderr=%s", code, handled, strings.TrimSpace(stderr.String()))
	}
	s.verifyKeys = strings.TrimSpace(stdout.String())
	if s.verifyKeys == "" {
		return errors.New("hold keygen printed empty public key")
	}
	return nil
}

func (s *stack) startBrokers(ctx context.Context) error {
	brokerDir := filepath.Join(s.run.Dir(), "brokers")
	if err := os.MkdirAll(brokerDir, 0o700); err != nil {
		return fmt.Errorf("create brokers dir: %w", err)
	}
	memorySecrets := filepath.Join(brokerDir, "memory-secrets.json")
	if err := os.WriteFile(memorySecrets, []byte(`{"secrets":[]}`+"\n"), 0o600); err != nil {
		return fmt.Errorf("write memory secrets file: %w", err)
	}
	signinSecret := filepath.Join(s.run.Dir(), "issuer", "signin-secret")
	services := strings.Join([]string{
		"operator/-/*=" + operatorAccount,
		"probe/-/*=" + probeAccount,
		"listener/" + listenerMachineA + "/*=" + listenerAccountA,
		"listener/" + listenerMachineB + "/*=" + listenerAccountB,
	}, " ")

	natsURLs := strings.Join(s.natsURLs(), ",")
	holdReads := []bool{true, !s.opts.replica1NoHoldRead}
	s.replicas = make([]*brokerReplica, 0, len(holdReads))
	nativeBrokers := make([]holdnative.Broker, 0, len(holdReads))

	for i, holdRead := range holdReads {
		name := authReplicas[i]
		env := []string{
			"PATH=/usr/bin:/bin",
			"BROKER_DATABASE_URL=" + s.brokerPoolURL,
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_DRAIN_SECONDS=0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + memorySecrets,
			"BROKER_SECRETS_PREFIX=envoy-hold-e2e/",
			"BROKER_SIGNIN_ISSUER=" + s.issuerURL,
			"BROKER_SIGNIN_CLIENT_ID=hold-e2e-signin",
			"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signinSecret,
			"BROKER_SIGNIN_DOMAIN=example.invalid",
			"BROKER_K8S_OIDC_ISSUER=" + s.issuerURL,
			"BROKER_K8S_OIDC_AUDIENCE=" + brokerAudience,
			"BROKER_NATS_URLS=" + natsURLs,
			"BROKER_NATS_SEED_FILE=" + s.callout.serviceFile,
			"BROKER_NATS_ISSUER_SEED_FILE=" + s.callout.issuerFile,
			"BROKER_NATS_XKEY_SEED_FILE=" + s.callout.xkeyFile,
			"BROKER_NATS_K8S_AUDIENCE=" + natsAudience,
			"BROKER_NATS_SERVICES=" + services,
			"BROKER_NATS_LEGION_PROJECTS=FIXTURE",
			"BROKER_NATS_LISTENER_MACHINE_IDS=" + listenerMachineA + " " + listenerMachineB,
			"BROKER_NATS_HOLD_READ=" + strconv.FormatBool(holdRead),
			"BROKER_NATS_HOLD_SIGNING_KEYS=" + s.verifyKeys,
			"BROKER_NATS_STREAMS_OPERATOR_MADE=true",
		}
		if s.opts.topologyKind == "accounts" || s.opts.topologyKind == "imports" {
			env = append(env, "BROKER_NATS_ACCOUNT=APP")
		}
		proc, err := s.run.NewProcess(holdnative.Command{
			Name: name,
			Path: s.cfg.brokerBin,
			Dir:  brokerDir,
			Args: nil,
			Env:  env,
		})
		if err != nil {
			return fmt.Errorf("declare %s: %w", name, err)
		}
		s.children = append(s.children, proc)
		id, err := proc.Start(ctx)
		if err != nil {
			return fmt.Errorf("start %s: %w", name, err)
		}

		waitCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		var httpAddr, metricsAddr string
		var answering bool
		err = waitUntil(waitCtx, 100*time.Millisecond, name+" ready and answering callout", func() (bool, error) {
			raw, rerr := os.ReadFile(id.LogPath)
			if rerr != nil {
				return false, nil
			}
			for _, line := range strings.Split(string(raw), "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				var rec map[string]any
				if err := json.Unmarshal([]byte(line), &rec); err == nil {
					msg, _ := rec["message"].(string)
					if msg == "" {
						msg, _ = rec["msg"].(string)
					}
					switch {
					case msg == "broker listening":
						if a, _ := rec["addr"].(string); a != "" {
							httpAddr = a
						}
					case msg == "broker metrics listening":
						if a, _ := rec["addr"].(string); a != "" {
							metricsAddr = a
						}
					case strings.Contains(msg, "the NATS auth service is answering"):
						answering = true
					}
				} else if strings.Contains(line, "the NATS auth service is answering") {
					answering = true
				}
			}
			return httpAddr != "" && metricsAddr != "" && answering, nil
		})
		if err != nil {
			cancel()
			return fmt.Errorf("wait %s ready: %w", name, err)
		}
		_, portStr, err := net.SplitHostPort(httpAddr)
		if err != nil {
			cancel()
			return fmt.Errorf("parse %s addr %q: %w", name, httpAddr, err)
		}
		httpPort, err := strconv.Atoi(portStr)
		if err != nil {
			cancel()
			return fmt.Errorf("parse %s port %q: %w", name, portStr, err)
		}
		if err := proc.WaitListening(waitCtx, httpPort); err != nil {
			cancel()
			return fmt.Errorf("verify %s HTTP listener: %w", name, err)
		}
		resp, err := s.httpClient.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", httpPort))
		cancel()
		if err != nil {
			return fmt.Errorf("%s /healthz: %w", name, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s /healthz status %d", name, resp.StatusCode)
		}

		rep := &brokerReplica{
			name:        name,
			proc:        proc,
			id:          id,
			httpPort:    httpPort,
			metricsAddr: metricsAddr,
			holdRead:    holdRead,
		}
		s.replicas = append(s.replicas, rep)
		nativeBrokers = append(nativeBrokers, holdnative.Broker{Process: proc, Port: httpPort})
	}
	s.brokers = holdnative.Brokers{
		Cluster:    localBrokerCluster,
		Namespace:  localBrokerNS,
		Deployment: localBrokerDeploy,
		Replicas:   nativeBrokers,
	}
	return nil
}

func (s *stack) brokerURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.replicas[0].httpPort)
}

func (s *stack) natsURLs() []string {
	out := make([]string, len(s.servers))
	for i, srv := range s.servers {
		out[i] = fmt.Sprintf("nats://127.0.0.1:%d", srv.clientPort)
	}
	return out
}

func (s *stack) serverURL(idx int) string {
	return fmt.Sprintf("nats://127.0.0.1:%d", s.servers[idx].clientPort)
}

func (s *stack) deps() writerhold.Deps {
	return writerhold.NewDeps(
		s.run.Keys,
		func(ctx context.Context, flags writerhold.HubFlags) (*writerhold.Operator, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			op := writerhold.NewOperator(flags, s.host)
			if s.connectHook != nil {
				orig := op.Connect
				hook := s.connectHook
				op.Connect = func(cctx context.Context) (*nats.Conn, error) {
					return hook(cctx, orig)
				}
			}
			return op, nil
		},
		s.brokers.Read,
	)
}

func (s *stack) commonHoldFlags(natsURLs []string, includeProbe bool) []string {
	args := []string{
		"--broker-url", s.brokerURL(),
		"--token-file", s.operatorToken,
		"--verify-keys", s.verifyKeys,
		"--signing-key-secret", signingKeySecret,
	}
	if includeProbe {
		args = append(args, "--probe-token-file", s.probeToken)
	}
	for _, u := range natsURLs {
		args = append(args, "--nats", u)
	}
	return args
}

func (s *stack) brokerSelectFlags() []string {
	return []string{
		"--broker-cluster", localBrokerCluster,
		"--broker-namespace", localBrokerNS,
		"--broker-deployment", localBrokerDeploy,
		"--broker-digest", s.brokerDigest,
	}
}

func (s *stack) runHeldCmd(ctx context.Context, word string, args []string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code, handled := heldcmd.Run(ctx, word, args, &stdout, &stderr, s.deps())
	if !handled {
		return exitUnknown, stdout.String(), fmt.Sprintf("heldcmd did not handle word %q", word)
	}
	return code, stdout.String(), stderr.String()
}

func (s *stack) bootstrapHoldRow(ctx context.Context) error {
	args := []string{
		"restore", "--bootstrap", "--reason", "bootstrap hold row",
		"--broker-url", s.brokerURL(),
		"--token-file", s.operatorToken,
		"--verify-keys", s.verifyKeys,
		"--signing-key-secret", signingKeySecret,
	}
	code, _, stderr := s.runHeldCmd(ctx, "hold", args)
	if code != 0 {
		return fmt.Errorf("hold restore --bootstrap exit=%d: %s", code, strings.TrimSpace(stderr))
	}
	return nil
}

// withSetupHold temporarily enters a real signed held phase through the broker's
// /v1/nats-hold routes (using the run's own keygen signing key and operator token),
// connects as the real operator under Operator(held) to run fn, and releases the
// setup hold back to released. Its error joins fn's with the first failed release
// step's. This isolates fixture seeding from the broken topologies under test.
func (s *stack) withSetupHold(ctx context.Context, fn func(ctx context.Context, nc *nats.Conn) error) error {
	flags := writerhold.HubFlags{
		BrokerURL:  s.brokerURL(),
		TokenFile:  s.operatorToken,
		VerifyKeys: s.verifyKeys,
		KeySecret:  signingKeySecret,
		NATS:       s.natsURLs(),
	}
	token, err := readTokenFile(s.operatorToken)
	if err != nil {
		return fmt.Errorf("read setup operator token: %w", err)
	}
	records, err := s.deps().Records(ctx, flags, true)
	if err != nil {
		return fmt.Errorf("open setup hold records client: %w", err)
	}
	row, err := records.Row(ctx)
	if err != nil {
		return fmt.Errorf("read setup hold row: %w", err)
	}
	setupID := "setup" + nuid.Next()
	row, err = records.MoveRow(ctx, row.Gen, natsgrant.OperatorPhasePrepare, setupID, "fixture setup prepare")
	if err != nil {
		return fmt.Errorf("move setup hold to prepare: %w", err)
	}
	if err := records.StartJournal(ctx, setupID, holdrecord.WorkflowStreamsUpdate, nil); err != nil {
		return fmt.Errorf("start setup journal: %w", err)
	}
	if _, err := records.Admit(ctx, setupID, holdrecord.Request{Command: holdrecord.CommandSet}, nil); err != nil {
		return fmt.Errorf("admit setup set: %w", err)
	}
	row, err = records.MoveRow(ctx, row.Gen, natsgrant.OperatorPhaseHeld, setupID, "fixture setup held")
	if err != nil {
		return fmt.Errorf("move setup hold to held: %w", err)
	}
	if err := records.AppendDone(ctx, setupID, holdrecord.CommandSet, nil); err != nil {
		return fmt.Errorf("done setup set: %w", err)
	}

	// STREAM.NAMES is read-only and belongs only to Operator(held). Qualify that
	// grant before seeding, without reconnecting into a different replica's grant.
	// A permission error cancels the request immediately, before any seed hang guard.
	var fnErr error
	for attempt := range 12 {
		grantCtx, cancelGrant := context.WithCancelCause(ctx)
		nc, err := s.connectWithToken(grantCtx, strings.Join(s.natsURLs(), ","), token, "holddriver setup",
			nats.CustomInboxPrefix(natsgrant.OperatorInbox),
			nats.NoReconnect(),
			nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				if errors.Is(err, nats.ErrPermissionViolation) {
					cancelGrant(err)
				}
			}))
		if err != nil {
			cancelGrant(nil)
			fnErr = fmt.Errorf("connect operator for setup (attempt %d): %w", attempt+1, err)
			continue
		}
		_, err = nc.RequestWithContext(grantCtx, "$JS.API.STREAM.NAMES", nil)
		if cause := context.Cause(grantCtx); cause != nil {
			err = cause
		}
		if err != nil {
			nc.Close()
			cancelGrant(nil)
			fnErr = fmt.Errorf("qualify held setup grant (attempt %d): %w", attempt+1, err)
			if s.opts.replica1NoHoldRead && errors.Is(err, nats.ErrPermissionViolation) {
				continue
			}
			break
		}
		fnErr = fn(grantCtx, nc)
		if cause := context.Cause(grantCtx); cause != nil {
			fnErr = errors.Join(fnErr, cause)
		}
		nc.Close()
		cancelGrant(nil)
		break
	}

	// Always release the setup hold back to released so the case starts cleanly. A release that
	// fails leaves the row held under the setup hold, where the case's own hold set is refused as
	// a second hold, so the release's error joins fnErr and the case names it.
	if _, err := records.Admit(ctx, setupID, holdrecord.Request{Command: holdrecord.CommandRelease}, nil); err != nil {
		return errors.Join(fnErr, fmt.Errorf("admit setup release: %w", err))
	}
	latestRow, err := records.Row(ctx)
	if err != nil {
		return errors.Join(fnErr, fmt.Errorf("read setup hold row before release: %w", err))
	}
	if _, err := records.MoveRow(ctx, latestRow.Gen, natsgrant.OperatorPhaseReleased, setupID, "fixture setup release"); err != nil {
		return errors.Join(fnErr, fmt.Errorf("move setup hold to released: %w", err))
	}
	if err := records.AppendDone(ctx, setupID, holdrecord.CommandRelease, nil); err != nil {
		return errors.Join(fnErr, fmt.Errorf("done setup release: %w", err))
	}
	return fnErr
}

func (s *stack) seedStreams(ctx context.Context) error {
	var createdNames []string
	err := s.withSetupHold(ctx, func(ctx context.Context, nc *nats.Conn) error {
		legacyJS, err := nc.JetStream(nats.MaxWait(30 * time.Second))
		if err != nil {
			return fmt.Errorf("open legacy JetStream: %w", err)
		}
		js, err := jetstream.New(nc)
		if err != nil {
			return fmt.Errorf("open JetStream: %w", err)
		}
		if err := s.qualifyBootstrapPlacement(ctx, legacyJS); err != nil {
			return err
		}
		createdNames = append(createdNames, "KV_"+bus.InterestBucket)
		for _, bucket := range bus.CopiedBuckets() {
			if bucket == bus.InterestBucket {
				continue
			}
			if err := s.untilPlaced(ctx, bucket, func(ctx context.Context) error {
				_, err := bus.CreateCopiedBucket(ctx, nc, legacyJS, bucket, 3)
				return err
			}); err != nil {
				return fmt.Errorf("create copied bucket %s: %w", bucket, err)
			}
			if s.opts.omitCIState && bucket == bus.CIStateBucket {
				continue
			}
			createdNames = append(createdNames, "KV_"+bucket)
		}
		if s.opts.omitCIState {
			if err := s.archiveCIState(ctx, nc, js); err != nil {
				return err
			}
		}
		for _, stream := range streamset.Declared(streamset.Settings{Replicas: 3}) {
			if stream.Transient || stream.Copied {
				continue
			}
			if !stream.Protected && !(s.opts.seedMeasure && stream.Name == streamset.MeasureStream) {
				continue
			}
			if err := s.untilPlaced(ctx, stream.Name, func(ctx context.Context) error { return streamset.Ensure(ctx, nc, legacyJS, stream) }); err != nil {
				return fmt.Errorf("ensure stream %s: %w", stream.Name, err)
			}
			createdNames = append(createdNames, stream.Name)
		}
		if err := s.untilPlaced(ctx, bus.SessionConsumersBucket, func(ctx context.Context) error {
			if _, err := js.Stream(ctx, "KV_"+bus.SessionConsumersBucket); err == nil {
				return nil
			}
			_, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{
				Bucket:   bus.SessionConsumersBucket,
				Replicas: 3,
				Storage:  jetstream.FileStorage,
			})
			return err
		}); err != nil {
			return fmt.Errorf("create KV_%s: %w", bus.SessionConsumersBucket, err)
		}
		createdNames = append(createdNames, "KV_"+bus.SessionConsumersBucket)
		return nil
	})
	if err != nil {
		return fmt.Errorf("seed protected streams: %w", err)
	}
	return s.awaitStreamLeaders(ctx, createdNames)
}

// archiveCIState backs KV_envoy_ci_state up into ciStateArchive on nc, the operator's connection
// under the setup hold's held grant, as `envoy-infra buckets backup` does (buckets.Backup), and
// then deletes the stream and waits until no declared server lists it. A case's `buckets restore`
// of the archive then sets its own buckets-restore hold with its target absent, and the stream
// present after the restore shows the restore's change ran.
func (s *stack) archiveCIState(ctx context.Context, nc *nats.Conn, js jetstream.JetStream) error {
	stream := "KV_" + bus.CIStateBucket
	if err := s.awaitStreamLeaders(ctx, []string{stream}); err != nil {
		return fmt.Errorf("await %s's leader before its backup: %w", stream, err)
	}
	if _, err := buckets.Backup(ctx, nc, s.ciStateArchive(), []string{bus.CIStateBucket}, io.Discard); err != nil {
		return fmt.Errorf("back up %s: %w", stream, err)
	}
	if err := js.DeleteStream(ctx, stream); err != nil {
		return fmt.Errorf("delete %s after its backup: %w", stream, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return waitUntil(waitCtx, 150*time.Millisecond, stream+" gone from every declared server", func() (bool, error) {
		for _, srv := range s.servers {
			details, err := s.readJSZStreams(waitCtx, srv.monitorPort)
			if err != nil || details[stream].Present {
				return false, nil
			}
		}
		return true, nil
	})
}

// ciStateArchive is the directory of the backup of KV_envoy_ci_state that a stack with omitCIState
// holds (archiveCIState).
func (s *stack) ciStateArchive() string {
	return filepath.Join(s.run.Dir(), "ci-state-archive")
}

// ciStateRestoreArgs are a case's held command after the word buckets: the restore of
// envoy_ci_state from ciStateArchive, with the hold's flags and its probe's credential. With no
// holdID it sets its own buckets-restore hold, declaring its target absent; with one it runs in
// that prepared buckets-restore hold.
func (s *stack) ciStateRestoreArgs(holdID, reason string) []string {
	args := []string{"restore", "--from", s.ciStateArchive(), "--bucket", bus.CIStateBucket, "--reason", reason}
	if holdID != "" {
		args = append(args, "--hold", holdID)
	}
	return append(args, s.commonHoldFlags(s.natsURLs(), true)...)
}

// seedSessionConsumerKeys writes records into KV_envoy_session_consumers inside a real setup hold
// so cases can verify operatorHeld bucket barrier reads. Operator(held) grants STREAM.MSG.GET on
// every copied bucket, including this one.
func (s *stack) seedSessionConsumerKeys(ctx context.Context, records map[string]string) error {
	return s.withSetupHold(ctx, func(ctx context.Context, nc *nats.Conn) error {
		js, err := jetstream.New(nc)
		if err != nil {
			return fmt.Errorf("open JetStream: %w", err)
		}
		for _, k := range sortedMapKeys(records) {
			if _, err := js.Publish(ctx, "$KV."+bus.SessionConsumersBucket+"."+k, []byte(records[k])); err != nil {
				return fmt.Errorf("publish %s to %s: %w", k, bus.SessionConsumersBucket, err)
			}
		}
		return nil
	})
}

func (s *stack) awaitStreamLeaders(ctx context.Context, names []string) error {
	waitCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return waitUntil(waitCtx, 150*time.Millisecond, "protected stream leaders elected", func() (bool, error) {
		for _, srv := range s.servers {
			details, err := s.readJSZStreams(waitCtx, srv.monitorPort)
			if err != nil {
				return false, nil
			}
			for _, name := range names {
				st, ok := details[name]
				if !ok || st.Leader == "" {
					return false, nil
				}
			}
		}
		return true, nil
	})
}

type jszStreamState struct {
	Name     string    `json:"name"`
	Present  bool      `json:"present"`
	Created  time.Time `json:"created,omitempty"`
	LastSeq  uint64    `json:"last_seq"`
	Messages uint64    `json:"messages"`
	Bytes    uint64    `json:"bytes"`
	Leader   string    `json:"leader,omitempty"`
}

func (s *stack) readJSZStreams(ctx context.Context, monitorPort int) (map[string]jszStreamState, error) {
	var body struct {
		AccountDetails []struct {
			Streams []struct {
				Name    string    `json:"name"`
				Created time.Time `json:"created"`
				Cluster *struct {
					Leader string `json:"leader"`
				} `json:"cluster"`
				State struct {
					Messages uint64 `json:"messages"`
					Bytes    uint64 `json:"bytes"`
					LastSeq  uint64 `json:"last_seq"`
				} `json:"state"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	mon := writerhold.NewHTTPMonitor(fmt.Sprintf("http://127.0.0.1:%d", monitorPort), s.httpClient)
	if err := mon.Get(ctx, "/jsz?accounts=true&streams=true", &body); err != nil {
		return nil, err
	}
	out := map[string]jszStreamState{}
	for _, acc := range body.AccountDetails {
		for _, sd := range acc.Streams {
			leader := ""
			if sd.Cluster != nil {
				leader = sd.Cluster.Leader
			}
			out[sd.Name] = jszStreamState{
				Name:     sd.Name,
				Present:  true,
				Created:  sd.Created,
				LastSeq:  sd.State.LastSeq,
				Messages: sd.State.Messages,
				Bytes:    sd.State.Bytes,
				Leader:   leader,
			}
		}
	}
	return out, nil
}

type protectedSnapshot struct {
	Streams map[string]jszStreamState `json:"streams"`
	Digest  string                    `json:"digest"`
}

// snapshotProtected reads the ground-truth state of every stream in streamset.HoldStreams
// from all declared NATS servers' /jsz endpoints and hashes them into a deterministic digest.
func (s *stack) snapshotProtected(ctx context.Context) (protectedSnapshot, error) {
	merged := map[string]jszStreamState{}
	for _, srv := range s.servers {
		details, err := s.readJSZStreams(ctx, srv.monitorPort)
		if err != nil {
			return protectedSnapshot{}, fmt.Errorf("read /jsz from %s: %w", srv.name, err)
		}
		for name, st := range details {
			cur, ok := merged[name]
			if !ok || st.LastSeq > cur.LastSeq || (cur.Leader == "" && st.Leader != "") {
				merged[name] = st
			}
		}
	}
	holdNames := streamset.HoldStreams()
	sort.Strings(holdNames)
	snap := protectedSnapshot{Streams: make(map[string]jszStreamState, len(holdNames))}
	type digestRow struct {
		Name     string `json:"name"`
		Present  bool   `json:"present"`
		Created  int64  `json:"created_ns"`
		LastSeq  uint64 `json:"last_seq"`
		Messages uint64 `json:"messages"`
		Bytes    uint64 `json:"bytes"`
	}
	rows := make([]digestRow, 0, len(holdNames))
	for _, name := range holdNames {
		if st, ok := merged[name]; ok {
			snap.Streams[name] = st
			rows = append(rows, digestRow{
				Name:     name,
				Present:  true,
				Created:  st.Created.UTC().UnixNano(),
				LastSeq:  st.LastSeq,
				Messages: st.Messages,
				Bytes:    st.Bytes,
			})
		} else {
			snap.Streams[name] = jszStreamState{Name: name, Present: false}
			rows = append(rows, digestRow{Name: name, Present: false})
		}
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return protectedSnapshot{}, err
	}
	snap.Digest = fmt.Sprintf("sha256:%x", sha256.Sum256(raw))
	return snap, nil
}

type holdStatusReading struct {
	ExitCode int    `json:"exit_code"`
	Phase    string `json:"phase"`
	HoldID   string `json:"hold_id"`
	Gen      uint64 `json:"gen"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

var rowLinePattern = regexp.MustCompile(`^row: gen ([0-9]+), phase ([a-z]+), hold "([^"]*)"`)

func (s *stack) readHoldStatus(ctx context.Context, holdID string) holdStatusReading {
	args := []string{
		"status",
		"--broker-url", s.brokerURL(),
		"--token-file", s.operatorToken,
		"--verify-keys", s.verifyKeys,
	}
	if holdID != "" {
		args = append(args, "--hold", holdID)
	}
	code, stdout, stderr := s.runHeldCmd(ctx, "hold", args)
	res := holdStatusReading{ExitCode: code, Stdout: stdout, Stderr: stderr}
	for _, line := range strings.Split(stdout, "\n") {
		if m := rowLinePattern.FindStringSubmatch(strings.TrimSpace(line)); len(m) == 4 {
			res.Gen, _ = strconv.ParseUint(m[1], 10, 64)
			res.Phase = m[2]
			res.HoldID = m[3]
			break
		}
	}
	return res
}

func (s *stack) connectListener(ctx context.Context, url, tokenFile, name string, opts ...nats.Option) (*nats.Conn, error) {
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read listener token %s: %w", tokenFile, err)
	}
	return s.connectWithToken(ctx, url, strings.TrimSpace(string(raw)), name, opts...)
}

func (s *stack) connectWithToken(_ context.Context, url, token, name string, opts ...nats.Option) (*nats.Conn, error) {
	all := []nats.Option{
		nats.UserInfo(natscred.ServiceUser, token),
		nats.Name(name),
		nats.Timeout(10 * time.Second),
	}
	all = append(all, opts...)
	return nats.Connect(url, all...)
}

func (s *stack) populateReportMetadata(ctx context.Context, report *caseReport) {
	report.RunDir = s.run.Dir()
	s.recordChildFailures(report)
	servers := make([]serverSummary, 0, len(s.servers))
	for _, srv := range s.servers {
		sum := serverSummary{
			Name:        srv.name,
			ClientPort:  srv.clientPort,
			MonitorPort: srv.monitorPort,
		}
		if p, err := s.nativeHost.Process(srv.name); err == nil {
			sum.Generations = len(p.History())
		}
		var varz writerhold.Varz
		mon := writerhold.NewHTTPMonitor(fmt.Sprintf("http://127.0.0.1:%d", srv.monitorPort), s.httpClient)
		if err := mon.Get(ctx, "/varz", &varz); err == nil {
			sum.ServerID = varz.ServerID
			sum.Version = varz.Version
		}
		servers = append(servers, sum)
	}
	report.Servers = servers

	replicas := make([]replicaSummary, 0, len(s.replicas))
	for _, rep := range s.replicas {
		decisions, _ := s.scrapeCounters(ctx, rep, decisionsMetric, normalizeDecisionLabels)
		replicas = append(replicas, replicaSummary{
			Name:        rep.name,
			Identity:    rep.id.String(),
			HTTPPort:    rep.httpPort,
			MetricsAddr: rep.metricsAddr,
			HoldRead:    rep.holdRead,
			LogPath:     rep.id.LogPath,
			Decisions:   decisions,
		})
	}
	report.AuthReplicas = replicas
	if st := s.readHoldStatus(ctx, ""); st.Phase != "" {
		report.HoldStatus = fmt.Sprintf("gen=%d phase=%s hold=%q", st.Gen, st.Phase, st.HoldID)
	} else if st.ExitCode != 0 {
		report.HoldStatus = fmt.Sprintf("exit=%d (%s)", st.ExitCode, strings.TrimSpace(st.Stderr))
	}
}

func randomHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func waitUntil(ctx context.Context, interval time.Duration, what string, check func() (bool, error)) error {
	for {
		done, err := check()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for %s: %w", what, ctx.Err())
		case <-time.After(interval):
		}
	}
}

// omitLastRestartHost wraps holdnative.Host and skips Restart on one named server
// without stopping or starting its process, planting an incomplete restart.
type omitLastRestartHost struct {
	writerhold.Host
	omit string
}

func (h omitLastRestartHost) Restart(ctx context.Context, server string, limit time.Duration) (writerhold.Exit, error) {
	if server == h.omit {
		return writerhold.Exit{}, nil
	}
	return h.Host.Restart(ctx, server, limit)
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
