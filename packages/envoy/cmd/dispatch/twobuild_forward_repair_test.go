//go:build twobuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	forwardRepairAccount         = "system:serviceaccount:example-ns:example-dispatch"
	forwardRepairListenerAccount = "system:serviceaccount:example-ns:example-listener"
	forwardRepairMachine         = "dispatch"
	forwardRepairListenerMachine = "example-hub"
	forwardRepairServices        = "dispatch/" + forwardRepairMachine + "/*=" + forwardRepairAccount +
		" listener/" + forwardRepairListenerMachine + "/*=" + forwardRepairListenerAccount
	forwardRepairSession       = "ses_forward_repair_listener"
	forwardRepairListenerToken = "forward-repair-listener-api-token"
	forwardRepairIssueTopic    = "notifications.dispatch.issue.>"
	currentListenerVariable    = "DISPATCH_CURRENT_LISTENER"
)

var (
	forwardRepairCommitPattern = regexp.MustCompile(`(?i)^[0-9a-f]{40}$`)
	forwardRepairDigestPattern = regexp.MustCompile(`(?i)^sha256:[0-9a-f]{64}$`)
	forwardRepairViolations    = []string{"Publish Violation", "Subscription Violation", "Permissions Violation"}
)

func forwardRepairProjectColumnFaults(output string) []string {
	var faults []string
	for line := range strings.Lines(output) {
		if strings.Contains(line, `"sqlstate":"42703"`) && strings.Contains(line, `"route":"/api/v1/projects"`) {
			faults = append(faults, line)
		}
	}
	return faults
}

type forwardRepairBuild struct {
	Commit      string `json:"commit"`
	Digest      string `json:"digest"`
	IndexDigest string `json:"index_digest,omitempty"`
	executable  twoBuildExecutable
	web         string
}

func readForwardRepairDigest(t *testing.T, dir, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.TrimSpace(string(raw))
	if !forwardRepairDigestPattern.MatchString(digest) {
		t.Fatalf("%s has no sha256 %s", dir, name)
	}
	return digest
}

func openForwardRepairBuild(t *testing.T, variable, binary string) (forwardRepairBuild, bool) {
	t.Helper()
	dir, set := os.LookupEnv(variable)
	if !set {
		return forwardRepairBuild{}, false
	}
	if dir == "" {
		t.Fatalf("%s is set but empty", variable)
	}
	inputDirectory := dir
	dir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	parts := []string{binary, "COMMIT"}
	if binary == "envoy-dispatch" {
		parts = append(parts, "web/index.html")
	}
	for _, part := range parts {
		info, err := os.Stat(filepath.Join(dir, part))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			t.Fatalf("%s=%s lacks a nonempty regular %s: %v", variable, dir, part, err)
		}
		if part == binary && info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s=%s holds a nonexecutable %s", variable, dir, part)
		}
	}
	commit, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
	if err != nil {
		t.Fatal(err)
	}
	build := forwardRepairBuild{Commit: strings.TrimSpace(string(commit)), executable: twoBuildExecutable{
		path: filepath.Join(dir, binary), input: twoBuildInput{Variable: variable, Directory: inputDirectory}}}
	if !forwardRepairCommitPattern.MatchString(build.Commit) {
		t.Fatalf("%s=%s has no 40-hex COMMIT", variable, dir)
	}
	build.executable.stamp, build.executable.earlier = build.Commit, !isCurrentCommit(t, build.Commit)
	build.executable.input.DirectoryCommit = build.Commit
	if binary == "envoy-dispatch" {
		build.web = filepath.Join(dir, "web")
	}
	build.Digest = readForwardRepairDigest(t, dir, "DIGEST")
	build.IndexDigest = readForwardRepairDigest(t, dir, "INDEX_DIGEST")
	return build, true
}

func forwardRepairBrokerBinary(t *testing.T) string {
	t.Helper()
	if path, declared := declaredCurrentFile(t, currentBrokerVariable); declared {
		return path
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-broker", Target: "../cipherd"})
}

type forwardRepairCallout struct {
	server       *testnats.Server
	hub          string
	broker       *cmdtest.Process
	issuer       *oidctest.Issuer
	signer       *oidctest.Key
	observerSeed string
	users        map[string]string
	plantedMu    sync.Mutex
	planted      []forwardRepairPlant
}

type forwardRepairPlant struct {
	name, user, subject string
}

func (p forwardRepairPlant) explains(line string) bool {
	return strings.Contains(line, `:`+p.name+`" - "$G/user:`+p.user+`" - Publish Violation - Subject "`+p.subject+`"`)
}

func forwardRepairUsers(services string) map[string]string {
	users := map[string]string{}
	for _, service := range strings.Fields(services) {
		pattern, account, found := strings.Cut(service, "=")
		if found {
			users[account] = strings.TrimSuffix(pattern, "/*")
		}
	}
	return users
}

func startForwardRepairCallout(t *testing.T, binary, services string) *forwardRepairCallout {
	t.Helper()
	databaseURL := storetest.Empty(t)
	keys := testnats.NewCalloutKeys(t)
	provisionerSeed, provisionerKey := testnats.User(t)
	observerSeed, observerKey := testnats.User(t)
	provisioner := natsgrant.Listener("forward-repair-provisioner", natslayout.StoreAccountWords())
	server, hub := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{
		NKey: provisionerKey, Publish: provisioner.Publish, Subscribe: provisioner.Subscribe,
	}, testnats.StaticUser{NKey: observerKey, Publish: []string{">"}, Subscribe: []string{">"}})
	envoybustest.ProvisionStream(t, []string{hub}, testnatsstream.Settings{Environment: testnats.SeedOnly(provisionerSeed)})
	issuer := oidctest.New(t)
	signer := issuer.PublishKey(t, "signing-key")
	home := t.TempDir()
	file := func(name, content string) string {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cmd := exec.Command(binary)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_DRAIN_SECONDS=0",
		"BROKER_SECRETS_PREFIX=example/agent-secrets/",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + file("memory-secrets.json", `{"secrets": []}`),
		"BROKER_SIGNIN_ISSUER=https://signin.example",
		"BROKER_SIGNIN_CLIENT_ID=example-broker",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + file("signin-client-secret", "example-client-secret"),
		"BROKER_SIGNIN_DOMAIN=example.com",
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=example-broker-pod",
		"BROKER_NATS_URLS=" + hub,
		"BROKER_NATS_SERVICES=" + services,
		"BROKER_NATS_LEGION_PROJECTS=FR",
		"BROKER_NATS_LISTENER_MACHINE_IDS=dispatch example-hub",
		"BROKER_NATS_K8S_AUDIENCE=envoy-nats",
		"BROKER_NATS_SEED_FILE=" + file("service.seed", keys.ServiceSeed),
		"BROKER_NATS_ISSUER_SEED_FILE=" + file("issuer.seed", keys.IssuerSeed),
		"BROKER_NATS_XKEY_SEED_FILE=" + file("xkey.seed", keys.XKeySeed),
	}
	broker := cmdtest.Start(t, "forward-repair broker", cmd)
	broker.WaitForOutput(t, "broker: the NATS auth service is answering")
	rig := &forwardRepairCallout{server: server, hub: hub, broker: broker, issuer: issuer, signer: signer, observerSeed: observerSeed, users: forwardRepairUsers(services)}
	t.Cleanup(func() {
		if line, found := rig.unexpectedViolation(); found {
			t.Errorf("NATS logged a permissions violation that no planted publish explains, during the run or its shutdown:\n%s", line)
		}
	})
	return rig
}

func (c *forwardRepairCallout) token(t *testing.T, account string) string {
	t.Helper()
	claims := c.issuer.Claims(account, "envoy-nats")
	claims["exp"] = time.Now().Add(15 * time.Minute).Unix()
	return c.issuer.Mint(t, c.signer, claims)
}

func (c *forwardRepairCallout) refuse(t *testing.T, name string, options ...nats.Option) {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, c.hub, "", options...)
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("%s connect = %v, want NATS authorization refusal; broker output:\n%s", name, err, c.broker.Output.String())
	}
}

type forwardRepairIdentity struct {
	name string
	user string
	conn *nats.Conn
	errs chan error
}

func (c *forwardRepairCallout) connect(t *testing.T, name, account string) *forwardRepairIdentity {
	t.Helper()
	user, listed := c.users[account]
	if !listed {
		t.Fatalf("the broker's services list no user for %s", account)
	}
	identity := &forwardRepairIdentity{name: name, user: user, errs: make(chan error, 64)}
	conn, err := testnats.AwaitConnectSeed(t, c.hub, "",
		nats.Name(name),
		nats.UserInfo(natscred.ServiceUser, c.token(t, account)),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			select {
			case identity.errs <- err:
			default:
			}
		}),
	)
	if err != nil {
		t.Fatalf("connect %s through the broker's callout: %v\n%s", name, err, c.broker.Output.String())
	}
	t.Cleanup(conn.Close)
	identity.conn = conn
	return identity
}

func (c *forwardRepairCallout) violations() []string {
	var found []string
	for _, line := range strings.Split(c.server.Log(), "\n") {
		for _, violation := range forwardRepairViolations {
			if strings.Contains(line, violation) {
				found = append(found, line)
				break
			}
		}
	}
	return found
}

func (c *forwardRepairCallout) plant(identity *forwardRepairIdentity, subject string) forwardRepairPlant {
	plant := forwardRepairPlant{name: identity.name, user: identity.user, subject: subject}
	c.plantedMu.Lock()
	defer c.plantedMu.Unlock()
	c.planted = append(c.planted, plant)
	return plant
}

func (c *forwardRepairCallout) unexpectedViolation() (string, bool) {
	c.plantedMu.Lock()
	planted := slices.Clone(c.planted)
	c.plantedMu.Unlock()
	for _, line := range c.violations() {
		if !slices.ContainsFunc(planted, func(p forwardRepairPlant) bool { return p.explains(line) }) {
			return line, true
		}
	}
	return "", false
}

func (c *forwardRepairCallout) requireNoViolations(t *testing.T, phase string) {
	t.Helper()
	if line, found := c.unexpectedViolation(); found {
		t.Fatalf("NATS logged a permissions violation that no planted publish explains, seen %s:\n%s", phase, line)
	}
}

func (c *forwardRepairCallout) receive(t *testing.T, what string, errs <-chan error) error {
	t.Helper()
	return testwait.Until(t, what, func() (error, bool) {
		c.requireNoViolations(t, "while waiting for "+what)
		select {
		case err := <-errs:
			return err, true
		default:
			return nil, false
		}
	})
}

func (i *forwardRepairIdentity) refusePublish(t *testing.T, c *forwardRepairCallout, subject string) {
	t.Helper()
	plant := c.plant(i, subject)
	if err := i.conn.Publish(subject, nil); err != nil {
		t.Fatalf("send %s's publish on %s: %v", i.name, subject, err)
	}
	if err := i.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush %s's publish on %s: %v", i.name, subject, err)
	}
	refusal := c.receive(t, i.name+"'s grant to refuse its publish on "+subject, i.errs)
	if !errors.Is(refusal, nats.ErrPermissionViolation) || !strings.Contains(refusal.Error(), `Publish to "`+subject+`"`) {
		t.Fatalf("%s's publish on %s = %v, want a permissions violation for that subject", i.name, subject, refusal)
	}
	testwait.Until(t, "NATS to log the violation of "+i.name+" ("+i.user+") on "+subject, func() (string, bool) {
		c.requireNoViolations(t, "while NATS logged the planted publish of "+i.name)
		return c.server.Log(), slices.ContainsFunc(c.violations(), plant.explains)
	})
}

func (c *forwardRepairCallout) refusePlantedPublishes(t *testing.T, listener *forwardRepairListener) []string {
	t.Helper()
	c.requireNoViolations(t, "before the planted publishes")
	planted := []struct {
		identity *forwardRepairIdentity
		subject  string
	}{
		{c.connect(t, "the Dispatch server", forwardRepairAccount), envoybustest.SessionResumeSubject("ses_forward_repair")},
		{listener.forwardRepairIdentity, contracts.DispatchIssueSubject("FR", "FR-404", "issue.created")},
	}
	var subjects []string
	for _, plant := range planted {
		plant.identity.refusePublish(t, c, plant.subject)
		subjects = append(subjects, plant.subject)
	}
	found := c.violations()
	for _, subject := range subjects {
		named := 0
		for _, line := range found {
			if strings.Contains(line, `"`+subject+`"`) {
				named++
			}
		}
		if named != 1 {
			t.Fatalf("NATS logged %d violations naming %s, want 1:\n%s", named, subject, strings.Join(found, "\n"))
		}
	}
	if len(found) != len(subjects) {
		t.Fatalf("NATS logged %d violations, want the %d planted ones:\n%s", len(found), len(subjects), strings.Join(found, "\n"))
	}
	return subjects
}

type forwardRepairListener struct {
	*forwardRepairIdentity
	rig      *forwardRepairCallout
	process  *listenertest.Listener
	session  *listenertest.StandIn
	taken    int
	received []string
}

func (c *forwardRepairCallout) startListener(t *testing.T, binary string) *forwardRepairListener {
	t.Helper()
	listenertest.Provision(t, c.hub, []string{bus.NkeySeedEnvVar + "=" + c.observerSeed})
	process := listenertest.Start(t, listenertest.Options{
		Binary: binary, NATSURL: c.hub, MachineID: forwardRepairListenerMachine, Token: forwardRepairListenerToken, Unprovisioned: true,
		Env: []string{natscred.ServiceTokenFileEnvVar + "=" + writeFile(t, "listener-nats-token", c.token(t, forwardRepairListenerAccount))},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the listener %s:\n%s", binary, process.Output.String())
		}
	})
	testwait.Until(t, "the listener "+binary+" to serve as the active listener of "+forwardRepairListenerMachine, func() (string, bool) {
		if code, exited := process.ExitCode(); exited {
			t.Fatalf("the listener %s exited %d before it served:\n%s", binary, code, process.Output.String())
		}
		c.requireNoViolations(t, "while the listener started")
		answer, err := http.Get(process.URL + "/healthz")
		if err != nil {
			return err.Error(), false
		}
		defer answer.Body.Close()
		var health listenerwire.Health
		if err := json.NewDecoder(answer.Body).Decode(&health); err != nil {
			return err.Error(), false
		}
		return answer.Status + ", role " + health.Role, answer.StatusCode == http.StatusOK && health.Role == listenerwire.RoleActive
	})
	observer, err := testnats.ConnectSeed(t, c.hub, c.observerSeed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	listener := &forwardRepairListener{
		forwardRepairIdentity: c.connect(t, "the listener's grant", forwardRepairListenerAccount),
		rig:                   c,
		process:               process,
		session:               listenertest.StartStandIn(t, observer, forwardRepairSession, listenertest.Done),
	}
	listener.register(t)
	return listener
}

func (l *forwardRepairListener) register(t *testing.T) {
	t.Helper()
	body, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID: forwardRepairSession, Topics: []string{forwardRepairIssueTopic}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, l.process.URL+"/v1/interests/subscribe", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+forwardRepairListenerToken)
	request.Header.Set("Content-Type", "application/json")
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("register %s with the listener: %v", forwardRepairSession, err)
	}
	defer answer.Body.Close()
	raw, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	var registered listenerwire.SubscribeResponse
	if answer.StatusCode != http.StatusOK || json.Unmarshal(raw, &registered) != nil {
		t.Fatalf("the listener answered the registration of %s with %s: %s", forwardRepairSession, answer.Status, raw)
	}
	if registered.Delivery == nil || registered.Delivery.Subject != bus.DeliverSubject(forwardRepairSession) {
		t.Fatalf("the listener gave %s no consumer delivery on %s: %s", forwardRepairSession, bus.DeliverSubject(forwardRepairSession), raw)
	}
	l.rig.requireNoViolations(t, "after the listener registered "+forwardRepairSession)
}

func (l *forwardRepairListener) receiveIssue(t *testing.T, key string) string {
	t.Helper()
	prefixes := []string{contracts.DispatchIssueSubject("FR", key, ""), contracts.LegacyDispatchIssueSubject(key, "")}
	return testwait.Until(t, "the listener to deliver to "+forwardRepairSession+" an event of "+key+" that Dispatch published", func() (string, bool) {
		l.rig.requireNoViolations(t, "while the listener delivered the events of "+key)
		for l.taken < l.session.Frames() {
			frame := l.session.Next(t)
			l.taken++
			l.received = append(l.received, frame.Msg.Header.Get(bus.RelayHeaderSubject))
		}
		for _, subject := range l.received {
			for _, prefix := range prefixes {
				if strings.HasPrefix(subject, prefix) {
					return subject, true
				}
			}
		}
		return strings.Join(l.received, "\n"), false
	})
}

func (c *forwardRepairCallout) startDispatch(t *testing.T, databaseURL, tokenFile string, build forwardRepairBuild) *dispatchProcess {
	t.Helper()
	process := build.executable.start(t, databaseURL, dispatchOptions{
		NATSURL: c.hub, SkipProvision: true, SigningKey: multiprocessSigningKey, WebDist: build.web,
		Env:                map[string]string{"NATS_SERVICE_TOKEN_FILE": tokenFile, machineIDSetting: forwardRepairMachine},
		ListedSettingsOnly: true,
	})
	ctx := testwait.ReadingContext(t)
	testwait.Until(t, "Dispatch to answer its health check", func() (withOutput[string], bool) {
		c.requireNoViolations(t, "while Dispatch started")
		select {
		case <-process.Exited:
			t.Fatalf("Dispatch exited before it became healthy. %s\n%s\n%s", process.exitCause(ctx), dispatchOutputHeading, process.Output.String())
		default:
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, process.url("/healthz"), nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := dispatchTestClient.Do(request)
		if err != nil {
			return readWith("GET /healthz: "+err.Error(), process.Output), false
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return readWith("/healthz answered "+response.Status, process.Output), response.StatusCode == http.StatusOK
	})
	waitTwoBuildHealthy(t, process)
	testwait.Until(t, "Dispatch to connect through the broker's callout", func() (withOutput[healthBody], bool) {
		c.requireNoViolations(t, "while Dispatch connected through the broker's callout")
		status, health := process.health(t)
		return readWith(health, process.Output), status == http.StatusOK && health.NATS != nil && *health.NATS
	})
	return process
}

type forwardRepairInputs struct {
	served, failed, repair, broker, listener forwardRepairBuild
}

func openForwardRepairInputs(t *testing.T, evidence bool) forwardRepairInputs {
	t.Helper()
	served, set := openForwardRepairBuild(t, "DISPATCH_SERVED_BUILD", "envoy-dispatch")
	if !set {
		previous := openPreviousBuild(t)
		served = forwardRepairBuild{executable: previous.executable(), web: previous.path("web")}
	}
	failed, failedSet := openForwardRepairBuild(t, "DISPATCH_FAILED_BUILD", "envoy-dispatch")
	repair, repairSet := openForwardRepairBuild(t, "DISPATCH_REPAIR_BUILD", "envoy-dispatch")
	broker, brokerSet := openForwardRepairBuild(t, "DISPATCH_BROKER_BUILD", "envoy-broker")
	listener, _ := openForwardRepairBuild(t, "DISPATCH_BROKER_BUILD", "envoy-listener")
	inputs := forwardRepairInputs{served: served, failed: failed, repair: repair, broker: broker, listener: listener}
	if evidence {
		for _, input := range []struct {
			name  string
			build forwardRepairBuild
		}{
			{"served", served}, {"failed", failed}, {"repair", repair}, {"broker", broker}, {"listener", listener},
		} {
			if !forwardRepairDigestPattern.MatchString(input.build.Digest) || !forwardRepairDigestPattern.MatchString(input.build.IndexDigest) {
				t.Fatalf("DISPATCH_FORWARD_REPAIR_EVIDENCE requires a sha256 DIGEST of the linux/amd64 image and a sha256 INDEX_DIGEST of its index for the %s build; supply an image directory that release-image.sh extracted", input.name)
			}
		}
	}
	if !failedSet {
		inputs.failed = forwardRepairBuild{executable: currentTwoBuildExecutable(t)}
	}
	if !repairSet {
		inputs.repair = forwardRepairBuild{executable: unstampedTwoBuildExecutable(t, "forward-repair-registry")}
	}
	if !brokerSet {
		inputs.broker.executable.path = forwardRepairBrokerBinary(t)
		inputs.listener.executable.path = forwardRepairListenerBinary(t)
	}
	return inputs
}

func forwardRepairListenerBinary(t *testing.T) string {
	t.Helper()
	if path, declared := declaredCurrentFile(t, currentListenerVariable); declared {
		return path
	}
	return listenertest.Binary(t, listenertest.Build{})
}

type forwardRepairMigrations struct {
	Count      int64 `json:"count"`
	MaxVersion int64 `json:"max_version"`
}

func readForwardRepairMigrations(t *testing.T, conn *pgx.Conn) forwardRepairMigrations {
	t.Helper()
	var state forwardRepairMigrations
	if err := conn.QueryRow(testwait.Context(t), "select count(*), coalesce(max(version), 0) from schema_migrations").Scan(&state.Count, &state.MaxVersion); err != nil {
		t.Fatal(err)
	}
	if state.Count == 0 || state.MaxVersion == 0 {
		t.Fatalf("the running build applied no migrations: %+v", state)
	}
	return state
}

func connectForwardRepairDatabase(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

type forwardRepairPublications struct {
	Published   int64 `json:"published"`
	Unpublished int64 `json:"unpublished"`
}

type forwardRepairEvidence struct {
	SchemaVersion int                       `json:"schema_version"`
	HarnessCommit string                    `json:"harness_commit"`
	Served        forwardRepairBuild        `json:"served"`
	Failed        forwardRepairBuild        `json:"failed"`
	Repair        forwardRepairBuild        `json:"repair"`
	Broker        forwardRepairBuild        `json:"broker"`
	Listener      forwardRepairBuild        `json:"listener"`
	DataState     forwardRepairDataState    `json:"data_state"`
	Callout       forwardRepairCalloutState `json:"callout"`
}

type forwardRepairDataState struct {
	ServedMigrations          forwardRepairMigrations `json:"served_migrations"`
	FailedMigrations          forwardRepairMigrations `json:"failed_migrations"`
	RepairMigrations          forwardRepairMigrations `json:"repair_migrations"`
	Issues                    []string                `json:"issues"`
	FailedSignal              string                  `json:"failed_signal"`
	ServedHealthyAfterFailure bool                    `json:"served_healthy_after_failure"`
	RepairReadFailedData      bool                    `json:"repair_read_failed_data"`
	ServedReadRepairData      bool                    `json:"served_read_repair_data"`
}

type forwardRepairCalloutState struct {
	Admitted         []string                      `json:"admitted"`
	UnlistedRefused  bool                          `json:"unlisted_refused"`
	AnonymousRefused bool                          `json:"anonymous_refused"`
	NATSViolations   int                           `json:"nats_violations"`
	Delivered        []string                      `json:"delivered"`
	PlantedRefusals  []string                      `json:"planted_refusals"`
	Publications     forwardRepairPublicationState `json:"publications"`
}

type forwardRepairPublicationState struct {
	AfterServedWrites forwardRepairPublications `json:"after_served_writes"`
	AfterFailedWrites forwardRepairPublications `json:"after_failed_writes"`
	AfterRepairWrites forwardRepairPublications `json:"after_repair_writes"`
}

func readForwardRepairPublications(t *testing.T, conn *pgx.Conn) forwardRepairPublications {
	t.Helper()
	var state forwardRepairPublications
	if err := conn.QueryRow(context.Background(), `
		select count(*) filter (where published_at is not null),
		       count(*) filter (where `+unpublishedEventPredicate+`)
		from event_delivery
	`).Scan(&state.Published, &state.Unpublished); err != nil {
		t.Fatalf("count published and unpublished events: %v", err)
	}
	return state
}

func waitForForwardRepairPublications(t *testing.T, rig *forwardRepairCallout, conn *pgx.Conn, before int64, phase string) forwardRepairPublications {
	t.Helper()
	return testwait.Until(t, "new outbox publications and no unpublished events after "+phase, func() (forwardRepairPublications, bool) {
		rig.requireNoViolations(t, "after "+phase)
		state := readForwardRepairPublications(t, conn)
		return state, state.Published > before && state.Unpublished == 0
	})
}

func forwardRepairInstances(t *testing.T, rig *forwardRepairCallout, conn *pgx.Conn, count int) []string {
	t.Helper()
	return testwait.Until(t, "the live builds to register their server processes", func() ([]string, bool) {
		rig.requireNoViolations(t, "while the live builds registered their server processes")
		rows, err := conn.Query(context.Background(), "select instance::text from server_processes order by instance")
		if err != nil {
			t.Fatal(err)
		}
		instances, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return instances, len(instances) == count
	})
}

func requireForwardRepairIssue(t *testing.T, process *dispatchProcess, key, title string) {
	t.Helper()
	var issue servedIssue
	getJSON(t, process, "/api/v1/issues/"+key, &issue)
	if issue.Title != title {
		t.Fatalf("%s title = %q, want %q", key, issue.Title, title)
	}
}

func requireForwardRepairComment(t *testing.T, process *dispatchProcess, key, body string) {
	t.Helper()
	var comments []servedComment
	getJSON(t, process, "/api/v1/issues/"+key+"/comments", &comments)
	for _, comment := range comments {
		if comment.Body == body {
			return
		}
	}
	t.Fatalf("%s has no comment %q: %+v", key, body, comments)
}

func requireForwardRepairDocument(t *testing.T, process *dispatchProcess, artifact, want string) {
	t.Helper()
	if got := process.documentText(t, artifact); !strings.Contains(got, want) {
		t.Fatalf("document %s = %q, want %q", artifact, got, want)
	}
}

func uploadForwardRepairDocument(t *testing.T, process *dispatchProcess, key, name, content string) string {
	t.Helper()
	answer := process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		jsonBody(t, map[string]string{"name": name, "content": content}), http.StatusCreated)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("decode uploaded document: %v: %s", err, answer)
	}
	return uploaded.Artifact.ID
}

func TestForwardRepairTransitionThroughBrokerCallout(t *testing.T) {
	t.Parallel()
	evidencePath, emitEvidence := os.LookupEnv("DISPATCH_FORWARD_REPAIR_EVIDENCE")
	if emitEvidence {
		if err := prepareForwardRepairEvidence(evidencePath); err != nil {
			t.Fatalf("prepare DISPATCH_FORWARD_REPAIR_EVIDENCE=%q: %v", evidencePath, err)
		}
	}
	inputs := openForwardRepairInputs(t, emitEvidence)
	served, failed, repair, broker := inputs.served, inputs.failed, inputs.repair, inputs.broker
	_, headCommit := twoBuildCurrentSource(t)
	if expected, set := os.LookupEnv("DISPATCH_HARNESS_COMMIT"); set && expected != headCommit {
		t.Fatalf("DISPATCH_HARNESS_COMMIT = %q, want this tree's commit %s", expected, headCommit)
	}
	rig := startForwardRepairCallout(t, broker.executable.path, forwardRepairServices)
	rig.refuse(t, "unlisted service", nats.UserInfo(natscred.ServiceUser, rig.token(t, "system:serviceaccount:example-ns:example-unlisted")))
	rig.refuse(t, "anonymous")
	listener := rig.startListener(t, inputs.listener.executable.path)
	tokenFile := writeFile(t, "dispatch-token", rig.token(t, forwardRepairAccount))
	databaseURL := storetest.Empty(t)
	dispatchSlots.reserve(t, 2)
	start := func(build forwardRepairBuild) *dispatchProcess {
		t.Helper()
		return rig.startDispatch(t, databaseURL, tokenFile, build)
	}

	early := rig.connect(t, "an unplanted Dispatch client before the served build", forwardRepairAccount)
	if err := early.conn.Publish(envoybustest.SessionResumeSubject("ses_forward_repair_early"), nil); err != nil {
		t.Fatal(err)
	}
	if err := early.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	procR := start(served)
	conn := connectForwardRepairDatabase(t, databaseURL)
	servedInstances := forwardRepairInstances(t, rig, conn, 1)
	beforeServedWrites := readForwardRepairPublications(t, conn).Published
	procR.createProject(t, "FR", "Forward repair")
	issueR, specR := procR.createIssueIn(t, "FR", "R-1", "The served build's specification.")
	procR.mention(t, issueR, "Comment from the served build.")
	notesR := uploadForwardRepairDocument(t, procR, issueR, "notes.md", "Served document before failure.")
	servedMigrations := readForwardRepairMigrations(t, conn)
	servedPublications := waitForForwardRepairPublications(t, rig, conn, beforeServedWrites, "the served build's writes")
	servedDelivery := listener.receiveIssue(t, issueR)

	procF := start(failed)
	failedInstances := forwardRepairInstances(t, rig, conn, 2)
	var failedInstance string
	for _, instance := range failedInstances {
		if instance != servedInstances[0] {
			failedInstance = instance
		}
	}
	beforeFailedWrites := readForwardRepairPublications(t, conn).Published
	issueF, specF := procF.createIssueIn(t, "FR", "F-1", "The failed build's surviving specification.")
	const failedComment = "Comment committed by the failed build."
	procF.mention(t, issueR, failedComment)
	notesF := uploadForwardRepairDocument(t, procF, issueF, "failed-notes.md", "Document committed by the failed build.")
	procF.call(t, http.MethodPost, "/api/v1/artifacts/"+notesR+"/edits",
		jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Served document before failure.", "with": "Shared document updated by the failed build."}}}), http.StatusOK)
	requireForwardRepairIssue(t, procR, issueF, "F-1")
	requireForwardRepairComment(t, procR, issueR, failedComment)
	for artifact, want := range map[string]string{
		notesR: "Shared document updated by the failed build.",
		notesF: "Document committed by the failed build.",
		specF:  "The failed build's surviving specification.",
	} {
		requireForwardRepairDocument(t, procR, artifact, want)
	}
	failedMigrations := readForwardRepairMigrations(t, conn)
	failedPublications := waitForForwardRepairPublications(t, rig, conn, beforeFailedWrites, "the failed build's writes, before SIGKILL")
	failedDelivery := listener.receiveIssue(t, issueF)
	if err := procF.Cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	procF.WaitExit(t, "SIGKILL after its shared writes committed")
	status, ok := procF.Cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("failed build exit = %v, want SIGKILL", procF.Cmd.ProcessState)
	}
	var crashRowSurvived bool
	if err := conn.QueryRow(testwait.Context(t), "select exists(select 1 from server_processes where instance = $1)", failedInstance).Scan(&crashRowSurvived); err != nil || !crashRowSurvived {
		t.Fatalf("failed build's registry row did not survive SIGKILL: %v", err)
	}
	procR.call(t, http.MethodGet, "/healthz", "", http.StatusOK)
	requireForwardRepairIssue(t, procR, issueR, "R-1")
	requireForwardRepairIssue(t, procR, issueF, "F-1")
	const postCrashComment = "The served build wrote this after the crash."
	procR.mention(t, issueF, postCrashComment)

	procN := start(repair)
	requireForwardRepairIssue(t, procN, issueR, "R-1")
	requireForwardRepairIssue(t, procN, issueF, "F-1")
	requireForwardRepairComment(t, procN, issueR, "Comment from the served build.")
	requireForwardRepairComment(t, procN, issueR, failedComment)
	requireForwardRepairComment(t, procN, issueF, postCrashComment)
	for artifact, want := range map[string]string{
		specR: "The served build's specification.", specF: "The failed build's surviving specification.",
		notesR: "Shared document updated by the failed build.", notesF: "Document committed by the failed build.",
	} {
		requireForwardRepairDocument(t, procN, artifact, want)
	}
	const repairComment = "Comment committed by the repair build."
	procN.mention(t, issueF, repairComment)
	issueN, specN := procN.createIssueIn(t, "FR", "N-1", "The repair build's specification.")
	requireForwardRepairIssue(t, procR, issueN, "N-1")
	requireForwardRepairComment(t, procR, issueF, repairComment)
	requireForwardRepairDocument(t, procR, specN, "The repair build's specification.")
	stop(t, procR)
	if !procR.Cmd.ProcessState.Success() {
		t.Fatalf("served build did not stop gracefully: %v\n%s", procR.Cmd.ProcessState, procR.Output.String())
	}
	procN.call(t, http.MethodGet, "/healthz", "", http.StatusOK)
	beforeRepairAlone := readForwardRepairPublications(t, conn).Published
	issueN2, _ := procN.createIssueIn(t, "FR", "N-2", "The repair build wrote this after the served build stopped.")
	for key, title := range map[string]string{issueR: "R-1", issueF: "F-1", issueN: "N-1", issueN2: "N-2"} {
		requireForwardRepairIssue(t, procN, key, title)
	}
	repairMigrations := readForwardRepairMigrations(t, conn)
	repairPublications := waitForForwardRepairPublications(t, rig, conn, beforeRepairAlone, "the repair build's writes after the served build stopped")
	repairDelivery := listener.receiveIssue(t, issueN2)
	plantedRefusals := rig.refusePlantedPublishes(t, listener)
	if emitEvidence {
		writeForwardRepairEvidence(t, evidencePath, forwardRepairEvidence{
			SchemaVersion: 1, HarnessCommit: headCommit,
			Served: served, Failed: failed, Repair: repair, Broker: broker, Listener: inputs.listener,
			DataState: forwardRepairDataState{
				ServedMigrations: servedMigrations, FailedMigrations: failedMigrations, RepairMigrations: repairMigrations,
				Issues: []string{issueR, issueF, issueN, issueN2}, FailedSignal: "SIGKILL",
				ServedHealthyAfterFailure: true, RepairReadFailedData: true, ServedReadRepairData: true,
			},
			Callout: forwardRepairCalloutState{
				Admitted: []string{"served", "failed", "repair"}, UnlistedRefused: true, AnonymousRefused: true, NATSViolations: 0,
				Delivered: []string{servedDelivery, failedDelivery, repairDelivery}, PlantedRefusals: plantedRefusals,
				Publications: forwardRepairPublicationState{
					AfterServedWrites: servedPublications, AfterFailedWrites: failedPublications, AfterRepairWrites: repairPublications,
				},
			},
		})
	}
}

func prepareForwardRepairEvidence(path string) error {
	if path == "" {
		return errors.New("output path is empty")
	}
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("output is not a regular file")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".forward-repair-*.json")
	if err != nil {
		return err
	}
	return errors.Join(file.Close(), os.Remove(file.Name()))
}

func writeForwardRepairEvidence(t *testing.T, path string, verdict forwardRepairEvidence) {
	t.Helper()
	body, err := json.MarshalIndent(verdict, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTwoBuildEvidence(t, path, append(body, '\n'))
}

func TestForwardRepairDeniesDispatchPublishWithListenerGrant(t *testing.T) {
	t.Parallel()
	broker, set := openForwardRepairBuild(t, "DISPATCH_BROKER_BUILD", "envoy-broker")
	binary := broker.executable.path
	if !set {
		binary = forwardRepairBrokerBinary(t)
	}
	rig := startForwardRepairCallout(t, binary, "listener/example-hub/*="+forwardRepairAccount)
	dispatch := rig.connect(t, "Dispatch under the listener grant", forwardRepairAccount)
	if err := dispatch.conn.Publish(envoybustest.SessionResumeSubject("ses_forward_repair"), nil); err != nil {
		t.Fatalf("publish on the listener's resume lane: %v", err)
	}
	if err := dispatch.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the listener publish: %v", err)
	}
	if err := dispatch.conn.LastError(); err != nil {
		t.Fatalf("the listed listener service could not publish on its resume lane: %v", err)
	}
	rig.requireNoViolations(t, "after the publish on the listener's resume lane")
	dispatch.refusePublish(t, rig, contracts.DispatchIssueSubject("FR", "FR-1", "issue.created"))
	other := rig.connect(t, "another client of the Dispatch account", forwardRepairAccount)
	if err := other.conn.Publish(contracts.DispatchIssueSubject("FR", "FR-1", "issue.created"), nil); err != nil {
		t.Fatal(err)
	}
	if err := other.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func TestForwardRepairBesideAFailedBuildThatKeepsServing(t *testing.T) {
	t.Parallel()
	inputs := openForwardRepairInputs(t, false)
	rig := startForwardRepairCallout(t, inputs.broker.executable.path, forwardRepairServices)
	listener := rig.startListener(t, inputs.listener.executable.path)
	tokenFile := writeFile(t, "dispatch-token", rig.token(t, forwardRepairAccount))
	databaseURL := storetest.Empty(t)
	dispatchSlots.reserve(t, 4)
	conn := connectForwardRepairDatabase(t, databaseURL)

	procR := rig.startDispatch(t, databaseURL, tokenFile, inputs.served)
	procR.createProject(t, "FR", "Forward repair")
	issueR, _ := procR.createIssueIn(t, "FR", "R-1", "The served build's specification.")
	listener.receiveIssue(t, issueR)

	procF := rig.startDispatch(t, databaseURL, tokenFile, inputs.failed)
	issueF, _ := procF.createIssueIn(t, "FR", "F-1", "The failed build's specification.")
	listener.receiveIssue(t, issueF)

	procN := rig.startDispatch(t, databaseURL, tokenFile, inputs.repair)
	procF.createProject(t, "FP", "The failed build's project after the repair build migrated")
	const failedAfterRepair = "The failed build wrote this after the repair build migrated."
	procF.mention(t, issueR, failedAfterRepair)
	issueF2, _ := procF.createIssueIn(t, "FR", "F-2", "The failed build's specification after the repair build migrated.")
	const servedAfterRepair = "The served build wrote this after the repair build migrated."
	procR.mention(t, issueF, servedAfterRepair)
	issueN, _ := procN.createIssueIn(t, "FR", "N-1", "The repair build's specification.")
	const repairComment = "The repair build wrote this beside both."
	procN.mention(t, issueF2, repairComment)
	for _, process := range []*dispatchProcess{procR, procF, procN} {
		for key, title := range map[string]string{issueR: "R-1", issueF: "F-1", issueF2: "F-2", issueN: "N-1"} {
			requireForwardRepairIssue(t, process, key, title)
		}
		requireForwardRepairComment(t, process, issueR, failedAfterRepair)
		requireForwardRepairComment(t, process, issueF, servedAfterRepair)
		requireForwardRepairComment(t, process, issueF2, repairComment)
	}
	listener.receiveIssue(t, issueF2)
	listener.receiveIssue(t, issueN)
	waitForForwardRepairPublications(t, rig, conn, 0, "the writes of the three builds")
	rig.refusePlantedPublishes(t, listener)

	plant := candidateWithLaneMigration(t, "unreadable", `alter table projects rename column name to lane_project_name;`)
	finishLaneMigrate(t, startLaneMigrate(t, plant, databaseURL, lanePage(t), nil), 0)
	rig.requireNoViolations(t, "after the planted migration")
	before := procF.Output.String()
	if faults := forwardRepairProjectColumnFaults(before); len(faults) > 0 {
		t.Fatalf("the failed build logged a missing column of projects before the planted write:\n%s", strings.Join(faults, ""))
	}
	answer, err := procF.trySend(http.MethodPost, "/api/v1/projects", `{"key":"FQ","name":"After the planted migration"}`, asUser(dispatchTestLogin))
	if err != nil || answer.status != http.StatusInternalServerError || answer.code() != "INTERNAL" {
		t.Fatalf("the failed build's project write after a repair migration renamed projects.name = %v, %v; want HTTP 500 INTERNAL", answer, err)
	}
	late := rig.connect(t, "an unplanted Dispatch client in the last phase", forwardRepairAccount)
	if err := late.conn.Publish(envoybustest.SessionResumeSubject("ses_forward_repair_late"), nil); err != nil {
		t.Fatal(err)
	}
	if err := late.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the failed build to log a missing column of projects as the cause of its refused project write", func() (string, bool) {
		rig.requireNoViolations(t, "while the failed build refused its project write after the planted migration")
		since := procF.Output.String()[len(before):]
		return since, len(forwardRepairProjectColumnFaults(since)) > 0
	})
}
