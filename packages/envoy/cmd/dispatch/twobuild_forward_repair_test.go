//go:build twobuild

package main

// A failed rollout leaves its migrations and writes behind while the served release stays live.
// These rows run that transition through a real broker's NATS auth callout. Image directories
// from extract-envoy-image.sh can supply DISPATCH_SERVED_BUILD, DISPATCH_FAILED_BUILD,
// DISPATCH_REPAIR_BUILD and DISPATCH_BROKER_BUILD. Without overrides, the served side uses
// DISPATCH_PREVIOUS_BUILD and the other three binaries are built from this tree.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	cipherconfig "github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/privatebucket"
	"github.com/sjawhar/envoy/testnatsstream"
)

const forwardRepairAccount = "system:serviceaccount:example-ns:example-dispatch"

var (
	forwardRepairCommitPattern = regexp.MustCompile(`(?i)^[0-9a-f]{40}$`)
	forwardRepairDigestPattern = regexp.MustCompile(`(?i)^sha256:[0-9a-f]{64}$`)
)

type forwardRepairBuild struct {
	Commit string `json:"commit"`
	Digest string `json:"digest"`
	binary string
	web    string
}

// An override is optional only when unset. An empty value or an incomplete directory must not
// silently replace a requested published build with this checkout's binary.
func openForwardRepairBuild(t *testing.T, variable, binary string) (forwardRepairBuild, bool) {
	t.Helper()
	dir, set := os.LookupEnv(variable)
	if !set {
		return forwardRepairBuild{}, false
	}
	if dir == "" {
		t.Fatalf("%s is set but empty", variable)
	}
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
	build := forwardRepairBuild{Commit: strings.TrimSpace(string(commit)), binary: filepath.Join(dir, binary)}
	if !forwardRepairCommitPattern.MatchString(build.Commit) {
		t.Fatalf("%s=%s has no 40-hex COMMIT", variable, dir)
	}
	if binary == "envoy-dispatch" {
		build.web = filepath.Join(dir, "web")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "DIGEST"))
	if errors.Is(err, os.ErrNotExist) {
		return build, true
	}
	if err != nil {
		t.Fatal(err)
	}
	build.Digest = strings.TrimSpace(string(raw))
	if !forwardRepairDigestPattern.MatchString(build.Digest) {
		t.Fatalf("%s has no sha256 DIGEST", dir)
	}
	return build, true
}

func forwardRepairBrokerBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-broker", Target: "../cipherd"})
}

type forwardRepairCallout struct {
	server *testnats.Server
	hub    string
	broker *cmdtest.Process
	issuer *oidctest.Issuer
	signer *oidctest.Key
}

func startForwardRepairCallout(t *testing.T, binary, services string) *forwardRepairCallout {
	t.Helper()
	// Both broker and Dispatch databases come from storetest's one Postgres server. Neither
	// schema is migrated by the test: the actual binaries migrate their own empty databases.
	databaseURL := storetest.Empty(t)
	keys := testnats.NewCalloutKeys(t)
	// The broker admits no client of the test's own, so the provisioning step's stand-in is a
	// static user holding a listener's grant, the grant a deployed listener makes the stream under.
	provisionerSeed, provisionerKey := testnats.User(t)
	provisioner := natsgrant.Listener("forward-repair-provisioner")
	server, hub := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{
		NKey: provisionerKey, Publish: provisioner.Publish, Subscribe: provisioner.Subscribe,
	})
	bustest.ProvisionStream(t, []string{hub}, testnatsstream.Settings{Environment: testnats.SeedOnly(provisionerSeed)})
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
	// No broker or cloud credentials from the test runner reach this process.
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
		"BROKER_NATS_K8S_AUDIENCE=envoy-nats",
		"BROKER_NATS_SEED_FILE=" + file("service.seed", keys.ServiceSeed),
		"BROKER_NATS_ISSUER_SEED_FILE=" + file("issuer.seed", keys.IssuerSeed),
		"BROKER_NATS_XKEY_SEED_FILE=" + file("xkey.seed", keys.XKeySeed),
	}
	broker := cmdtest.Start(t, "forward-repair broker", cmd)
	broker.WaitForOutput(t, "broker: the NATS auth service is answering")
	return &forwardRepairCallout{server: server, hub: hub, broker: broker, issuer: issuer, signer: signer}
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

// Counts are cumulative across all three write phases.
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
	Admitted         []string `json:"admitted"`
	UnlistedRefused  bool     `json:"unlisted_refused"`
	AnonymousRefused bool     `json:"anonymous_refused"`
	// NATSViolations counts every violation the hub logged but the designed refusals of the
	// bucket envoy_private_projects (judgeForwardRepairLog), which BucketRefusals records apart.
	// The row passes only with none.
	NATSViolations int                           `json:"nats_violations"`
	BucketRefusals forwardRepairBucketRefusals   `json:"bucket_refusals"`
	Publications   forwardRepairPublicationState `json:"publications"`
}

// forwardRepairBucketRefusals is the designed refusals of the bucket the hub logged
// (forwardRepairBucketRule): how many, and each one's connection, build, user and subject.
type forwardRepairBucketRefusals struct {
	Count    int                    `json:"count"`
	Refusals []forwardRepairRefusal `json:"refusals"`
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
		from events
	`).Scan(&state.Published, &state.Unpublished); err != nil {
		t.Fatalf("count published and unpublished events: %v", err)
	}
	return state
}

// Read the outbox without opening a Store: only the running builds may migrate this database.
// Each phase must publish new events and leave none outstanding, as a denied publish would.
func waitForForwardRepairPublications(t *testing.T, conn *pgx.Conn, before int64, phase string) forwardRepairPublications {
	t.Helper()
	return testwait.Until(t, "new outbox publications and no unpublished events after "+phase, func() (forwardRepairPublications, bool) {
		state := readForwardRepairPublications(t, conn)
		return state, state.Published > before && state.Unpublished == 0
	})
}

func forwardRepairInstances(t *testing.T, conn *pgx.Conn, count int) []string {
	t.Helper()
	return testwait.Until(t, "the live builds to register their server processes", func() ([]string, bool) {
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

// forwardRepairBucketOpen is the request Dispatch sends when it opens the bucket
// envoy_private_projects: its stream's info (privatebucket.Connection's Open and Ensure, through
// bus.OpenKeyValue and bus.EnsureKeyValue).
const forwardRepairBucketOpen = "$JS.API.STREAM.INFO.KV_" + privatebucket.Bucket

// forwardRepairBucketRule is the one refusal the hub's log may hold, beside no other violation: a
// publish by user, the user the broker's callout answers Dispatch's entry with, on subject, the
// bucket's open (forwardRepairBucketOpen), while allowed, which is whether the grant of that answer
// names no subject of the bucket (forwardRepairNamesBucket).
//
// That refusal is designed. The grant the callout answers Dispatch's entry with (natscallout's
// decideService, natsgrant.Dispatch at this commit) names no subject of the bucket, and a Dispatch
// that connects by a service token asks the hub for the bucket at its start's reconcile and is
// refused. It asks once on each connection: the bucket keeps the refusal for the connection and
// answers every later open that creates nothing with it, sending no request
// (internal/dispatch/access/private_bucket.go:94-101, Bucket's refused). The all-public guard,
// TestDispatchStartsUnderTheGrantOfAnAllPublicHub (internal/dispatch/legion/all_public_grant_test.go),
// requires that refusal of a hub whose Dispatch grant names no subject of the bucket. So the failed
// and the repair builds, this tree's, are refused once each, and the served build once on a
// connection or not at all: a served build that predates the bucket's writer never asks. Once the
// answer's grant names a subject of the bucket, no refusal of it is designed, the builds need none,
// and the row allows no violation at all.
type forwardRepairBucketRule struct {
	user, subject string
	allowed       bool
}

// forwardRepairBucketRuleFor is the rule for the hub's log under services, the broker's
// BROKER_NATS_SERVICES, which list Dispatch's one entry: the user and the grant natscallout.Decide
// answers that entry's verified token with, read in this process through the function the broker's
// callout answers every connection with, so the allowance follows that answer wherever its grant
// comes from. The token's check is the broker's alone, so ServiceToken here answers the entry's own
// account for any token, as cmd/listener's moved_alone_test.go answers its listener's.
func forwardRepairBucketRuleFor(t *testing.T, services string) forwardRepairBucketRule {
	t.Helper()
	entries, err := cipherconfig.ParseNATSServices(services, identityboot.Settings{})
	if err != nil || len(entries) != 1 {
		t.Fatalf("read the broker's services %q: %d entries, %v; want Dispatch's one", services, len(entries), err)
	}
	issued := time.Now()
	decision, err := natscallout.Decide(t.Context(), natscallout.Deps{
		ServiceToken: func(context.Context, string) (identity.Caller, error) {
			return identity.Caller{Account: entries[0].Account, IssuedAt: issued, Expiry: issued.Add(15 * time.Minute)}, nil
		},
	}, entries, natscallout.Request{User: entries[0].User(), Password: "the entry's token"})
	if err != nil {
		t.Fatalf("decide Dispatch's entry %q as the broker's callout does: %v", services, err)
	}
	return forwardRepairBucketRule{
		user: decision.Name, subject: forwardRepairBucketOpen,
		allowed: !forwardRepairNamesBucket(slices.Concat(decision.Grant.Publish, decision.Grant.Subscribe)),
	}
}

// forwardRepairNamesBucket reports whether entries, a grant's allow entries, name a subject of the
// bucket: an entry holding its stream's name (KV_envoy_private_projects, which every JetStream call
// on the stream names) or its keys' prefix ($KV.envoy_private_projects.), or one whose wildcards
// reach its open (forwardRepairBucketOpen) or the write of one of its keys.
func forwardRepairNamesBucket(entries []string) bool {
	stream, keys := "KV_"+privatebucket.Bucket, "$KV."+privatebucket.Bucket+"."
	for _, entry := range entries {
		// A subscribe entry may name a queue group after its subject.
		subject, _, _ := strings.Cut(entry, " ")
		if slices.Contains(strings.Split(subject, "."), stream) || strings.HasPrefix(subject, keys) ||
			forwardRepairSubjectMatches(subject, forwardRepairBucketOpen) ||
			forwardRepairSubjectMatches(subject, keys+privatebucket.LimitedMembersKey) {
			return true
		}
	}
	return false
}

// forwardRepairSubjectMatches reports whether pattern, a NATS subject pattern, matches subject, a
// literal one: '*' takes one token, and '>' one token or more.
func forwardRepairSubjectMatches(pattern, subject string) bool {
	want, got := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range want {
		switch {
		case token == ">":
			return i < len(got)
		case i >= len(got) || (token != "*" && token != got[i]):
			return false
		}
	}
	return len(want) == len(got)
}

// forwardRepairConnections tells which of the row's three builds took a connection of the hub, by
// its client id (cid). A violation line names its connection's client id and not its build, since
// each build's Dispatch connects under the same name, "dispatch". nats-server numbers connections
// in the order it takes them, and the row starts the failed build once the served one is up and the
// repair build once the failed one is dead, so the last client id the hub gave out before each of
// those starts splits them (forwardRepairLastClientID).
type forwardRepairConnections struct {
	servedLast, failedLast uint64
}

// build is the build that took the connection whose client id is cid.
func (c forwardRepairConnections) build(cid uint64) string {
	switch {
	case cid <= c.servedLast:
		return "served"
	case cid <= c.failedLast:
		return "failed"
	}
	return "repair"
}

// forwardRepairLastClientID is the highest client id server has given out so far, read from its
// record of every connection it took, open and closed (testnats.Server.Connections).
func forwardRepairLastClientID(t *testing.T, server *testnats.Server) uint64 {
	t.Helper()
	var last uint64
	for _, connection := range server.Connections(t) {
		last = max(last, connection.Cid)
	}
	return last
}

// forwardRepairRefusal is one designed refusal the hub logged: the client id of its connection, the
// build that took that connection, the user and the subject.
type forwardRepairRefusal struct {
	Connection uint64 `json:"connection"`
	Build      string `json:"build"`
	User       string `json:"user"`
	Subject    string `json:"subject"`
}

// forwardRepairHubViolations is what judgeForwardRepairLog read of the hub's log: the designed
// refusals, how many other violations it logged, and each way the log breaks the row's rule.
type forwardRepairHubViolations struct {
	refusals []forwardRepairRefusal
	others   int
	problems []string
}

// holds reports whether build holds a designed refusal.
func (v forwardRepairHubViolations) holds(build string) bool {
	return slices.ContainsFunc(v.refusals, func(refusal forwardRepairRefusal) bool { return refusal.Build == build })
}

// forwardRepairPublishViolation is nats-server's line for a refused publish (v2.15.1 client.go,
// pubPermissionViolation, after the client's prefix that client.go 2507 sets): the client id, then
// the last quoted field before the kind, the account and the user ("$G/user:dispatch/dispatch"),
// and the subject, quoted.
var forwardRepairPublishViolation = regexp.MustCompile(`- cid:(\d+) - .*"([^"]*)" - Publish Violation - Subject ("(?:[^"\\]|\\.)*")$`)

// forwardRepairReadPublishViolation reads line as forwardRepairPublishViolation: the connection's
// client id, the user, and the subject, and false for a line of another form.
func forwardRepairReadPublishViolation(line string) (cid uint64, user, subject string, ok bool) {
	match := forwardRepairPublishViolation.FindStringSubmatch(line)
	if match == nil {
		return 0, "", "", false
	}
	var err error
	if cid, err = strconv.ParseUint(match[1], 10, 64); err != nil {
		return 0, "", "", false
	}
	if subject, err = strconv.Unquote(match[3]); err != nil {
		return 0, "", "", false
	}
	_, user, _ = strings.Cut(match[2], "/user:")
	return cid, user, subject, true
}

// judgeForwardRepairLog reads log, the hub's, by rule and connections. Every line naming a
// violation, as the row has always read them ("Publish Violation", "Subscription Violation" or
// "Permissions Violation"), is a designed refusal, a Publish Violation by rule.user on rule.subject
// while rule.allowed, or a problem, read by its user, its kind and its subject. Each connection holds
// at most one designed refusal, the failed and the repair builds one each while rule.allowed, and
// the served build one on a connection or none. Each problem names the way it breaks that rule.
func judgeForwardRepairLog(log string, rule forwardRepairBucketRule, connections forwardRepairConnections) forwardRepairHubViolations {
	var read forwardRepairHubViolations
	perConnection := map[uint64]int{}
	for line := range strings.Lines(log) {
		line = strings.TrimSpace(line)
		if !strings.Contains(line, "Publish Violation") && !strings.Contains(line, "Subscription Violation") &&
			!strings.Contains(line, "Permissions Violation") {
			continue
		}
		cid, user, subject, publish := forwardRepairReadPublishViolation(line)
		switch {
		case !publish:
			read.others++
			read.problems = append(read.problems, "the hub logged a violation that is no refused publish, which the row allows none of: "+line)
		case user != rule.user || subject != rule.subject:
			read.others++
			read.problems = append(read.problems, fmt.Sprintf("the hub refused %s a publish on %s (cid:%d), which the row allows none of: %s", user, subject, cid, line))
		case !rule.allowed:
			read.others++
			read.problems = append(read.problems, fmt.Sprintf("the hub refused %s %s (cid:%d) while the grant the callout answers names a subject of the bucket, so no refusal of it is designed: %s", user, subject, cid, line))
		default:
			perConnection[cid]++
			read.refusals = append(read.refusals, forwardRepairRefusal{Connection: cid, Build: connections.build(cid), User: user, Subject: subject})
		}
	}
	for _, cid := range slices.Sorted(maps.Keys(perConnection)) {
		if count := perConnection[cid]; count > 1 {
			read.problems = append(read.problems, fmt.Sprintf("the hub refused %s %s %d times on cid:%d, the %s build's, want once: Dispatch opens the bucket once on each connection",
				rule.user, rule.subject, count, cid, connections.build(cid)))
		}
	}
	if !rule.allowed {
		return read
	}
	for _, build := range []string{"failed", "repair"} {
		var refused []uint64
		for _, cid := range slices.Sorted(maps.Keys(perConnection)) {
			if connections.build(cid) == build {
				refused = append(refused, cid)
			}
		}
		if len(refused) != 1 {
			read.problems = append(read.problems, fmt.Sprintf("the hub refused the %s build %s on %d connections %v, want exactly one: while the grant the callout answers names no subject of the bucket, that build's Dispatch asks for it on its connection",
				build, rule.subject, len(refused), refused))
		}
	}
	return read
}

func TestForwardRepairTransitionThroughBrokerCallout(t *testing.T) {
	evidencePath, emitEvidence := os.LookupEnv("DISPATCH_FORWARD_REPAIR_EVIDENCE")
	if emitEvidence {
		if err := prepareForwardRepairEvidence(evidencePath); err != nil {
			t.Fatalf("prepare DISPATCH_FORWARD_REPAIR_EVIDENCE=%q: %v", evidencePath, err)
		}
	}
	served, set := openForwardRepairBuild(t, "DISPATCH_SERVED_BUILD", "envoy-dispatch")
	if !set {
		previous := openPreviousBuild(t)
		served = forwardRepairBuild{binary: previous.path("envoy-dispatch"), web: previous.path("web")}
	}
	headCommit := defectsCheckoutCommit(t)
	if expected, set := os.LookupEnv("DISPATCH_HARNESS_COMMIT"); set && expected != headCommit {
		t.Fatalf("DISPATCH_HARNESS_COMMIT = %q, want this checkout's commit %s", expected, headCommit)
	}
	failed, failedSet := openForwardRepairBuild(t, "DISPATCH_FAILED_BUILD", "envoy-dispatch")
	repair, repairSet := openForwardRepairBuild(t, "DISPATCH_REPAIR_BUILD", "envoy-dispatch")
	broker, brokerSet := openForwardRepairBuild(t, "DISPATCH_BROKER_BUILD", "envoy-broker")
	if emitEvidence {
		for _, input := range []struct {
			name  string
			build forwardRepairBuild
		}{
			{"served", served}, {"failed", failed}, {"repair", repair}, {"broker", broker},
		} {
			if !forwardRepairDigestPattern.MatchString(input.build.Digest) {
				t.Fatalf("DISPATCH_FORWARD_REPAIR_EVIDENCE requires a nonempty sha256 DIGEST for the %s build; supply an extracted immutable image directory", input.name)
			}
		}
	}
	// F's stamp leaves its checkout commit in server_processes.commit after the crash.
	// N stays unstamped so its registry build is distinct (an empty commit), even on this source.
	if !failedSet {
		failed = forwardRepairBuild{binary: cmdtest.BuildStamped(t, "envoy-dispatch", headCommit)}
	}
	if !repairSet {
		repair = forwardRepairBuild{binary: cmdtest.Build(t, "envoy-dispatch")}
	}
	if !brokerSet {
		broker.binary = forwardRepairBrokerBinary(t)
	}
	// Dispatch's entry of the broker's services, which each Dispatch build of the row connects by.
	const services = "dispatch/dispatch/*=" + forwardRepairAccount
	rig := startForwardRepairCallout(t, broker.binary, services)
	bucketRule := forwardRepairBucketRuleFor(t, services)
	rig.refuse(t, "unlisted service", nats.UserInfo(natscred.ServiceUser, rig.token(t, "system:serviceaccount:example-ns:example-unlisted")))
	rig.refuse(t, "anonymous")
	tokenFile := writeFile(t, "dispatch-token", rig.token(t, forwardRepairAccount))
	databaseURL := storetest.Empty(t)
	start := func(build forwardRepairBuild) *dispatchProcess {
		t.Helper()
		// The rig provisioned the stream as its own static user: the harness's provision connects
		// with no credential, which the broker refuses.
		process := startDispatchProcessWith(t, databaseURL, dispatchOptions{
			NATSURL: rig.hub, SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: build.binary, WebDist: build.web,
			Env: map[string]string{"NATS_SERVICE_TOKEN_FILE": tokenFile},
		})
		process.waitHealthy(t)
		if build.Digest != "" {
			if got := defectsServerCommit(t, process); got != build.Commit {
				t.Fatalf("Dispatch binary %s reports commit %q, want its COMMIT %q", build.binary, got, build.Commit)
			}
		}
		// HTTP readiness deliberately stays green while NATS is down. Admission through the
		// broker is a separate fact, so require the publisher's actual NATS connection too.
		testwait.Until(t, "Dispatch to connect through the broker's callout", func() (withOutput[healthBody], bool) {
			status, health := process.health(t)
			return readWith(health, process.Output), status == http.StatusOK && health.NATS != nil && *health.NATS
		})
		return process
	}

	// R migrates first and remains live through F's migration, writes, crash and N's arrival.
	procR := start(served)
	conn, err := pgx.Connect(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	servedInstances := forwardRepairInstances(t, conn, 1)
	beforeServedWrites := readForwardRepairPublications(t, conn).Published
	procR.createProject(t, "FR", "Forward repair")
	// Project keys need at least two characters; the issue titles identify the three phases.
	issueR, specR := procR.createIssueIn(t, "FR", "R-1", "The served build's specification.")
	procR.mention(t, issueR, "Comment from the served build.")
	notesR := uploadForwardRepairDocument(t, procR, issueR, "notes.md", "Served document before failure.")
	servedMigrations := readForwardRepairMigrations(t, conn)
	servedPublications := waitForForwardRepairPublications(t, conn, beforeServedWrites, "the served build's writes")

	// The last connection the hub took before the failed build starts (forwardRepairConnections).
	servedLast := forwardRepairLastClientID(t, rig.server)
	procF := start(failed)
	failedInstances := forwardRepairInstances(t, conn, 2)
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
	failedPublications := waitForForwardRepairPublications(t, conn, beforeFailedWrites, "the failed build's writes, before SIGKILL")
	if bucketRule.allowed {
		// The failed build's one refusal of the bucket comes from its start's reconcile, which runs
		// beside the rest of its start: wait for it on the hub's log before SIGKILL ends the build.
		testwait.Until(t, "the failed build's refusal of the bucket on the hub's log", func() (string, bool) {
			log := rig.server.Log()
			return log, judgeForwardRepairLog(log, bucketRule, forwardRepairConnections{servedLast: servedLast, failedLast: ^uint64(0)}).holds("failed")
		})
	}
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

	// The last connection the hub took before the repair build starts (forwardRepairConnections).
	failedLast := forwardRepairLastClientID(t, rig.server)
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
	beforeRepairWrites := readForwardRepairPublications(t, conn).Published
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
	for key, title := range map[string]string{issueR: "R-1", issueF: "F-1", issueN: "N-1"} {
		requireForwardRepairIssue(t, procN, key, title)
	}
	repairMigrations := readForwardRepairMigrations(t, conn)
	repairPublications := waitForForwardRepairPublications(t, conn, beforeRepairWrites, "the repair build's final writes")
	connections := forwardRepairConnections{servedLast: servedLast, failedLast: failedLast}
	if bucketRule.allowed {
		testwait.Until(t, "the repair build's refusal of the bucket on the hub's log", func() (string, bool) {
			log := rig.server.Log()
			return log, judgeForwardRepairLog(log, bucketRule, connections).holds("repair")
		})
	}
	violations := judgeForwardRepairLog(rig.server.Log(), bucketRule, connections)
	if len(violations.problems) > 0 {
		t.Fatalf("NATS logged violations the row does not allow:\n%s\n\nThe hub's log:\n%s", strings.Join(violations.problems, "\n"), rig.server.Log())
	}
	if emitEvidence {
		writeForwardRepairEvidence(t, evidencePath, forwardRepairEvidence{
			SchemaVersion: 1, HarnessCommit: headCommit,
			Served: served, Failed: failed, Repair: repair, Broker: broker,
			DataState: forwardRepairDataState{
				ServedMigrations: servedMigrations, FailedMigrations: failedMigrations, RepairMigrations: repairMigrations,
				Issues: []string{issueR, issueF, issueN}, FailedSignal: "SIGKILL",
				ServedHealthyAfterFailure: true, RepairReadFailedData: true, ServedReadRepairData: true,
			},
			Callout: forwardRepairCalloutState{
				Admitted: []string{"served", "failed", "repair"}, UnlistedRefused: true, AnonymousRefused: true,
				NATSViolations: violations.others,
				BucketRefusals: forwardRepairBucketRefusals{
					Count: len(violations.refusals), Refusals: append([]forwardRepairRefusal{}, violations.refusals...),
				},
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
	// Creating the same kind of temporary file as publication checks that the parent exists
	// and is writable, even when no previous evidence output needs removing.
	file, err := os.CreateTemp(filepath.Dir(path), ".forward-repair-*.json")
	if err != nil {
		return err
	}
	return errors.Join(file.Close(), os.Remove(file.Name()))
}

func TestForwardRepairEvidencePreparation(t *testing.T) {
	t.Run("stale success", func(t *testing.T) {
		path := writeFile(t, "evidence.json", `{"success":true}`)
		other := filepath.Join(filepath.Dir(path), "unrelated.json")
		const retained = `{"keep":true}`
		if err := os.WriteFile(other, []byte(retained), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := prepareForwardRepairEvidence(path); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale success still exists: %v", err)
		}
		if got, err := os.ReadFile(other); err != nil || string(got) != retained {
			t.Fatalf("unrelated output = %q, %v; want %q", got, err, retained)
		}
		entries, err := os.ReadDir(filepath.Dir(path))
		if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(other) {
			t.Fatalf("evidence directory after preparation = %v, %v; want only the unrelated output", entries, err)
		}
	})
	t.Run("missing parent", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "missing")
		path := filepath.Join(parent, "evidence.json")
		if err := prepareForwardRepairEvidence(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("preparing evidence without a parent = %v, want a missing-directory error", err)
		}
		if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing evidence parent was created: %v", err)
		}
	})
	t.Run("directory output", func(t *testing.T) {
		retained := writeFile(t, "keep.json", `{"keep":true}`)
		path := filepath.Dir(retained)
		if err := prepareForwardRepairEvidence(path); err == nil {
			t.Fatal("accepted a directory as the evidence output")
		}
		if got, err := os.ReadFile(retained); err != nil || string(got) != `{"keep":true}` {
			t.Fatalf("directory contents changed: %q, %v", got, err)
		}
	})
	t.Run("symlink output", func(t *testing.T) {
		target := writeFile(t, "target.json", `{"keep":true}`)
		path := filepath.Join(filepath.Dir(target), "evidence.json")
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if err := prepareForwardRepairEvidence(path); err == nil {
			t.Fatal("accepted a symlink as the evidence output")
		}
		if got, err := os.Readlink(path); err != nil || got != target {
			t.Fatalf("evidence symlink changed: %q, %v", got, err)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != `{"keep":true}` {
			t.Fatalf("symlink target changed: %q, %v", got, err)
		}
	})
}

func writeForwardRepairEvidence(t *testing.T, path string, verdict forwardRepairEvidence) {
	t.Helper()
	body, err := json.MarshalIndent(verdict, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".forward-repair-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(append(body, '\n')); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file.Name(), path); err != nil {
		t.Fatal(err)
	}
}

func TestForwardRepairDeniesDispatchPublishWithListenerGrant(t *testing.T) {
	broker, set := openForwardRepairBuild(t, "DISPATCH_BROKER_BUILD", "envoy-broker")
	binary := broker.binary
	if !set {
		binary = forwardRepairBrokerBinary(t)
	}
	rig := startForwardRepairCallout(t, binary, "listener/example-hub/*="+forwardRepairAccount)
	errs := make(chan error, 4)
	conn, err := testnats.AwaitConnectSeed(t, rig.hub, "",
		nats.UserInfo(natscred.ServiceUser, rig.token(t, forwardRepairAccount)),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err }),
	)
	if err != nil {
		t.Fatalf("connect the listed service with its listener grant: %v\n%s", err, rig.broker.Output.String())
	}
	t.Cleanup(conn.Close)

	// Listener admits the resume lane that Dispatch's grant denies.
	if err := conn.Publish(bus.SessionResumeSubject("ses_forward_repair"), nil); err != nil {
		t.Fatalf("publish on the listener's resume lane: %v", err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the listener publish: %v", err)
	}
	if err := conn.LastError(); err != nil {
		t.Fatalf("the listed listener service could not publish on its resume lane: %v", err)
	}

	subject := contracts.DispatchIssueSubject("FR", "FR-1", "issue.created")
	if err := conn.Publish(subject, nil); err != nil {
		t.Fatalf("send the Dispatch publish under the listener grant: %v", err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the Dispatch publish: %v", err)
	}
	if err := conn.LastError(); !errors.Is(err, nats.ErrPermissionViolation) {
		t.Fatalf("Dispatch publish under the listener grant = %v, want a permissions violation", err)
	}
	refusal := testwait.Receive(t, "the listener grant to refuse the Dispatch publish", errs)
	if !errors.Is(refusal, nats.ErrPermissionViolation) || !strings.Contains(refusal.Error(), `Publish to "`+subject+`"`) {
		t.Fatalf("Dispatch publish refusal = %v, want a permissions violation for %s", refusal, subject)
	}
	testwait.Until(t, "the server to log the Dispatch publish violation", func() (string, bool) {
		log := rig.server.Log()
		return log, strings.Contains(log, `Publish Violation - Subject "`+subject+`"`)
	})
}

// TestForwardRepairJudgesTheHubsViolations holds judgeForwardRepairLog, by which
// TestForwardRepairTransitionThroughBrokerCallout reads the hub's log, to its rule on planted logs
// in nats-server's own form of a refused publish: the logs the row passes on pass, and each way a log
// breaks the rule fails in its own words. Client ids up to 9 are the served build's connections, 10
// to 19 the failed build's, and 20 on the repair build's.
func TestForwardRepairJudgesTheHubsViolations(t *testing.T) {
	const user = "dispatch/dispatch"
	connections := forwardRepairConnections{servedLast: 9, failedLast: 19}
	unnamed := forwardRepairBucketRule{user: user, subject: forwardRepairBucketOpen, allowed: true}
	named := forwardRepairBucketRule{user: user, subject: forwardRepairBucketOpen}
	refused := func(cid int, user, subject string) string {
		return fmt.Sprintf("[ERR] 127.0.0.1:%d - cid:%d - %q - %q - Publish Violation - Subject %q\n",
			50000+cid, cid, "v1.55.0:go:dispatch", "$G/user:"+user, subject)
	}
	designed := func(cid int) string { return refused(cid, user, forwardRepairBucketOpen) }
	const ready = "[INF] Server is ready\n"
	for _, row := range []struct {
		name string
		rule forwardRepairBucketRule
		log  string
		// want is the problem the log must fail with, alone; empty for a log the row passes on.
		want string
	}{
		{"one refusal for each of the failed and the repair builds passes", unnamed, ready + designed(17) + designed(23), ""},
		{"a refusal on a connection of the served build as well passes", unnamed, ready + designed(5) + designed(17) + designed(23), ""},
		{"no violation passes while the grant names the bucket", named, ready, ""},
		{
			"a refusal of another call on the bucket's stream", unnamed,
			ready + designed(17) + designed(23) + refused(17, user, "$JS.API.STREAM.CREATE.KV_"+privatebucket.Bucket),
			"the hub refused dispatch/dispatch a publish on $JS.API.STREAM.CREATE.KV_envoy_private_projects (cid:17), which the row allows none of",
		},
		{
			"a refusal of a put of the bucket's key", unnamed,
			ready + designed(17) + designed(23) + refused(23, user, "$KV."+privatebucket.Bucket+"."+privatebucket.LimitedMembersKey),
			"the hub refused dispatch/dispatch a publish on $KV.envoy_private_projects.limited-members (cid:23), which the row allows none of",
		},
		{
			"the open's refusal of another user", unnamed,
			ready + designed(17) + designed(23) + refused(12, "listener/dispatch", forwardRepairBucketOpen),
			"the hub refused listener/dispatch a publish on $JS.API.STREAM.INFO.KV_envoy_private_projects (cid:12), which the row allows none of",
		},
		{
			"a refused subscription", unnamed,
			ready + designed(17) + designed(23) +
				`[ERR] 127.0.0.1:50017 - cid:17 - "v1.55.0:go:dispatch" - "$G/user:dispatch/dispatch" - Subscription Violation - Subject "private.FR.notifications.role.>", SID 4` + "\n",
			"the hub logged a violation that is no refused publish, which the row allows none of",
		},
		{
			"a second refusal on one connection", unnamed, ready + designed(17) + designed(17) + designed(23),
			"the hub refused dispatch/dispatch $JS.API.STREAM.INFO.KV_envoy_private_projects 2 times on cid:17, the failed build's, want once",
		},
		{
			"the failed build with no refusal", unnamed, ready + designed(23),
			"the hub refused the failed build $JS.API.STREAM.INFO.KV_envoy_private_projects on 0 connections [], want exactly one",
		},
		{
			"the repair build with no refusal", unnamed, ready + designed(17),
			"the hub refused the repair build $JS.API.STREAM.INFO.KV_envoy_private_projects on 0 connections [], want exactly one",
		},
		{
			"the open's refusal while the grant names the bucket", named, ready + designed(17),
			"the hub refused dispatch/dispatch $JS.API.STREAM.INFO.KV_envoy_private_projects (cid:17) while the grant the callout answers names a subject of the bucket",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			problems := judgeForwardRepairLog(row.log, row.rule, connections).problems
			if row.want == "" {
				if len(problems) > 0 {
					t.Fatalf("the judge refused a log the row passes on: %q", problems)
				}
				return
			}
			if len(problems) != 1 || !strings.Contains(problems[0], row.want) {
				t.Fatalf("the judge found %q, want the one problem %q", problems, row.want)
			}
		})
	}

	// The allowance reads the callout's answer: a grant names the bucket by its stream's name or its
	// keys' prefix, or by a wildcard that reaches the open or a key, and a grant of other buckets
	// does not.
	t.Run("the grant's naming of the bucket", func(t *testing.T) {
		for _, row := range []struct {
			entry string
			want  bool
		}{
			{forwardRepairBucketOpen, true},
			{"$JS.API.DIRECT.GET.KV_envoy_private_projects.>", true},
			{"$KV.envoy_private_projects.>", true},
			{"$JS.API.STREAM.INFO.*", true},
			{"$KV.>", true},
			{">", true},
			{"$JS.API.STREAM.INFO.KV_envoy_interests", false},
			{"$KV.envoy_interests.>", false},
			{"_INBOX.>", false},
			{"notifications.role.> listener-dispatch", false},
		} {
			if got := forwardRepairNamesBucket([]string{row.entry}); got != row.want {
				t.Errorf("forwardRepairNamesBucket(%q) = %v, want %v", row.entry, got, row.want)
			}
		}
	})
}
