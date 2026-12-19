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
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

const forwardRepairAccount = "system:serviceaccount:example-ns:example-dispatch"

var (
	forwardRepairCommitPattern = regexp.MustCompile(`(?i)^[0-9a-f]{40}$`)
	forwardRepairDigestPattern = regexp.MustCompile(`(?i)^sha256:[0-9a-f]{64}$`)
)

type forwardRepairBuild struct {
	Commit     string `json:"commit"`
	Digest     string `json:"digest"`
	executable twoBuildExecutable
	web        string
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
	build.executable.stamp = build.Commit
	build.executable.input.DirectoryCommit = build.Commit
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

// forwardRepairBrokerBinary is this tree's envoy-broker: the build the target declares
// (currentBrokerVariable), or else cmdtest's build of cmd/cipherd in the checkout.
func forwardRepairBrokerBinary(t *testing.T) string {
	t.Helper()
	if path, declared := declaredCurrentFile(t, currentBrokerVariable); declared {
		return path
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-broker", Target: "../cipherd"})
}

// forwardRepairTestRows are the DISPATCH_TEST_* rows startDispatchProcessWith gives every process.
var forwardRepairTestRows = []string{
	"DISPATCH_TEST_HOOKS", "DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY", "DISPATCH_TEST_POOL_BUDGET",
}

// forwardRepairRefusedRows are the rows of forwardRepairTestRows a start of binary leaves out: none
// for a build whose `settings` lists DISPATCH_TEST_HOOKS, which takes them (dispatchd-test, and an
// image's envoy-dispatch from before the testhooks tag, which takes the rest only with it), and all
// of them for an image's envoy-dispatch built from a tree that holds the tag: the production build,
// which refuses each by name.
func forwardRepairRefusedRows(t *testing.T, binary string) []string {
	t.Helper()
	command := exec.Command(binary, "settings")
	command.Dir = t.TempDir()
	command.Env = []string{"HOME=" + command.Dir}
	listed, err := command.Output()
	if err != nil {
		t.Fatalf("list the settings of %s: %v", binary, err)
	}
	if strings.Contains(string(listed), `"DISPATCH_TEST_HOOKS"`) {
		return nil
	}
	return forwardRepairTestRows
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
	Admitted         []string                      `json:"admitted"`
	UnlistedRefused  bool                          `json:"unlisted_refused"`
	AnonymousRefused bool                          `json:"anonymous_refused"`
	NATSViolations   int                           `json:"nats_violations"`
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

func TestForwardRepairTransitionThroughBrokerCallout(t *testing.T) {
	t.Parallel()
	evidencePath, emitEvidence := os.LookupEnv("DISPATCH_FORWARD_REPAIR_EVIDENCE")
	if emitEvidence {
		if err := prepareForwardRepairEvidence(evidencePath); err != nil {
			t.Fatalf("prepare DISPATCH_FORWARD_REPAIR_EVIDENCE=%q: %v", evidencePath, err)
		}
	}
	served, set := openForwardRepairBuild(t, "DISPATCH_SERVED_BUILD", "envoy-dispatch")
	if !set {
		previous := openPreviousBuild(t)
		served = forwardRepairBuild{executable: previous.executable(), web: previous.path("web")}
	}
	_, headCommit := twoBuildCurrentSource(t)
	if expected, set := os.LookupEnv("DISPATCH_HARNESS_COMMIT"); set && expected != headCommit {
		t.Fatalf("DISPATCH_HARNESS_COMMIT = %q, want this tree's commit %s", expected, headCommit)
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
	// Both are dispatchd-test, this tree's build every process test starts.
	if !failedSet {
		failed = forwardRepairBuild{executable: currentTwoBuildExecutable(t)}
	}
	if !repairSet {
		repair = forwardRepairBuild{executable: unstampedTwoBuildExecutable(t, "forward-repair-registry")}
	}
	if !brokerSet {
		broker.executable.path = forwardRepairBrokerBinary(t)
	}
	rig := startForwardRepairCallout(t, broker.executable.path, "dispatch/dispatch/*="+forwardRepairAccount)
	rig.refuse(t, "unlisted service", nats.UserInfo(natscred.ServiceUser, rig.token(t, "system:serviceaccount:example-ns:example-unlisted")))
	rig.refuse(t, "anonymous")
	tokenFile := writeFile(t, "dispatch-token", rig.token(t, forwardRepairAccount))
	databaseURL := storetest.Empty(t)
	dispatchSlots.reserve(t, 2)
	start := func(build forwardRepairBuild) *dispatchProcess {
		t.Helper()
		// The rig provisioned the stream as its own static user: the harness's provision connects
		// with no credential, which the broker refuses.
		process := build.executable.start(t, databaseURL, dispatchOptions{
			NATSURL: rig.hub, SkipProvision: true, SigningKey: multiprocessSigningKey, WebDist: build.web,
			Env: map[string]string{"NATS_SERVICE_TOKEN_FILE": tokenFile},
		})
		waitTwoBuildHealthy(t, process)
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
	for _, violation := range []string{"Publish Violation", "Subscription Violation", "Permissions Violation"} {
		if strings.Contains(rig.server.Log(), violation) {
			t.Fatalf("NATS logged %s:\n%s", violation, rig.server.Log())
		}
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
				Admitted: []string{"served", "failed", "repair"}, UnlistedRefused: true, AnonymousRefused: true, NATSViolations: 0,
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
	t.Parallel()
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
