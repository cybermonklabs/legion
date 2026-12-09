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

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	build.Digest = forwardRepairDigest(t, dir)
	return build, true
}

func forwardRepairDigest(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "DIGEST"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.TrimSpace(string(raw))
	if !forwardRepairDigestPattern.MatchString(digest) {
		t.Fatalf("%s has no sha256 DIGEST", dir)
	}
	return digest
}

func forwardRepairBrokerBuild(t *testing.T, headCommit string) forwardRepairBuild {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-broker", Target: "../cipherd"})
	return forwardRepairBuild{Commit: headCommit, binary: binary}
}

type forwardRepairCallout struct {
	server *testnats.Server
	hub    string
	broker *cmdtest.Process
	issuer *oidctest.Issuer
	signer *oidctest.Key
}

func startForwardRepairCallout(t *testing.T, build forwardRepairBuild, services string) *forwardRepairCallout {
	t.Helper()
	// Both broker and Dispatch databases come from storetest's one Postgres server. Neither
	// schema is migrated by the test: the actual binaries migrate their own empty databases.
	databaseURL := storetest.Empty(t)
	keys := testnats.NewCalloutKeys(t)
	server, hub := testnats.StartWithCalloutServer(t, keys)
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
	cmd := exec.Command(build.binary)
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
	options = append(options, nats.NoReconnect(), nats.Timeout(5*time.Second))
	conn, err := nats.Connect(c.hub, options...)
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

type forwardRepairPublications struct {
	Published   int64 `json:"published"`
	Unpublished int64 `json:"unpublished"`
}

// Use waitForEveryEventPublished's predicate without opening a Store: only the running builds
// may migrate this database. A denied publish leaves its event outstanding and fails this wait.
func waitForForwardRepairPublications(t *testing.T, conn *pgx.Conn, phase string) forwardRepairPublications {
	t.Helper()
	ctx := testwait.Context(t)
	outcome := testwait.Until(t, "every outbox event to carry published_at after "+phase, func() (forwardRepairPublications, bool) {
		var state forwardRepairPublications
		if err := conn.QueryRow(ctx, `
			select count(*) filter (where published_at is not null),
			       count(*) filter (where published_at is null and (payload ->> 'pending') is distinct from 'true')
			from events
		`).Scan(&state.Published, &state.Unpublished); err != nil {
			t.Fatalf("count published and unpublished events after %s: %v", phase, err)
		}
		return state, state.Unpublished == 0
	})
	if outcome.Published == 0 {
		t.Fatalf("no event was published after %s: %+v", phase, outcome)
	}
	return outcome
}

func forwardRepairInstances(t *testing.T, conn *pgx.Conn, count int) []string {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, "the live builds to register their server processes", func() ([]string, bool) {
		rows, err := conn.Query(ctx, "select instance::text from server_processes order by instance")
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
	headCommit := defectsCheckoutCommit(t)
	if expected, set := os.LookupEnv("DISPATCH_HARNESS_COMMIT"); set && expected != headCommit {
		t.Fatalf("DISPATCH_HARNESS_COMMIT = %q, want this checkout's commit %s", expected, headCommit)
	}
	evidencePath, emitEvidence := os.LookupEnv("DISPATCH_FORWARD_REPAIR_EVIDENCE")
	if emitEvidence && evidencePath == "" {
		t.Fatal("DISPATCH_FORWARD_REPAIR_EVIDENCE is set but empty")
	}
	served, set := openForwardRepairBuild(t, "DISPATCH_SERVED_BUILD", "envoy-dispatch")
	if !set {
		previous := openPreviousBuild(t)
		served = forwardRepairBuild{Commit: previous.commit, Digest: forwardRepairDigest(t, previous.dir), binary: previous.path("envoy-dispatch"), web: previous.path("web")}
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
	if !failedSet {
		failed = forwardRepairBuild{Commit: headCommit, binary: cmdtest.BuildStamped(t, "envoy-dispatch", headCommit)}
	}
	if !repairSet {
		repair = forwardRepairBuild{Commit: headCommit, binary: cmdtest.Build(t, "envoy-dispatch")}
	}
	if !brokerSet {
		broker = forwardRepairBrokerBuild(t, headCommit)
	}
	rig := startForwardRepairCallout(t, broker, "dispatch/dispatch/*="+forwardRepairAccount)
	rig.refuse(t, "unlisted service", nats.UserInfo("service", rig.token(t, "system:serviceaccount:example-ns:example-unlisted")))
	rig.refuse(t, "anonymous")
	tokenFile := filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(tokenFile, []byte(rig.token(t, forwardRepairAccount)), 0o600); err != nil {
		t.Fatal(err)
	}
	databaseURL := storetest.Empty(t)
	start := func(build forwardRepairBuild) *dispatchProcess {
		t.Helper()
		process := startDispatchProcessWith(t, databaseURL, dispatchOptions{
			NATSURL: rig.hub, SigningKey: multiprocessSigningKey, Binary: build.binary, WebDist: build.web,
			Env: map[string]string{"NATS_SERVICE_TOKEN_FILE": tokenFile},
		})
		process.waitHealthy(t)
		// HTTP readiness deliberately stays green while NATS is down. Admission through the
		// broker is a separate fact, so require the publisher's actual NATS connection too.
		ctx := testwait.Context(t)
		testwait.Until(t, "Dispatch to connect through the broker's callout", func() (withOutput[healthBody], bool) {
			status, health := process.healthUnder(t, ctx)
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
	procR.createProject(t, "FR", "Forward repair")
	// Project keys need at least two characters; the issue titles identify the three phases.
	issueR, specR := procR.createIssueIn(t, "FR", "R-1", "The served build's specification.")
	procR.mention(t, issueR, "Comment from the served build.")
	notesR := uploadForwardRepairDocument(t, procR, issueR, "notes.md", "Served document before failure.")
	servedMigrations := readForwardRepairMigrations(t, conn)
	servedPublications := waitForForwardRepairPublications(t, conn, "the served build's writes")

	procF := start(failed)
	failedInstances := forwardRepairInstances(t, conn, 2)
	var failedInstance string
	for _, instance := range failedInstances {
		if instance != servedInstances[0] {
			failedInstance = instance
		}
	}
	issueF, specF := procF.createIssueIn(t, "FR", "F-1", "The failed build's surviving specification.")
	const failedComment = "Comment committed by the failed build."
	procF.mention(t, issueR, failedComment)
	notesF := uploadForwardRepairDocument(t, procF, issueF, "failed-notes.md", "Document committed by the failed build.")
	procF.call(t, http.MethodPost, "/api/v1/artifacts/"+notesR+"/edits",
		jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Served document before failure.", "with": "Shared document updated by the failed build."}}}), http.StatusOK)
	requireForwardRepairIssue(t, procR, issueF, "F-1")
	requireForwardRepairComment(t, procR, issueR, failedComment)
	failedMigrations := readForwardRepairMigrations(t, conn)
	failedPublications := waitForForwardRepairPublications(t, conn, "the failed build's writes, before SIGKILL")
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
		if got := procN.documentText(t, artifact); !strings.Contains(got, want) {
			t.Fatalf("repair reads document %s as %q, want %q", artifact, got, want)
		}
	}
	const repairComment = "Comment committed by the repair build."
	procN.mention(t, issueF, repairComment)
	issueN, _ := procN.createIssueIn(t, "FR", "N-1", "The repair build's specification.")
	requireForwardRepairIssue(t, procR, issueN, "N-1")
	requireForwardRepairComment(t, procR, issueF, repairComment)
	stop(t, procR)
	if !procR.Cmd.ProcessState.Success() {
		t.Fatalf("served build did not stop gracefully: %v\n%s", procR.Cmd.ProcessState, procR.Output.String())
	}
	procN.call(t, http.MethodGet, "/healthz", "", http.StatusOK)
	for key, title := range map[string]string{issueR: "R-1", issueF: "F-1", issueN: "N-1"} {
		requireForwardRepairIssue(t, procN, key, title)
	}
	repairMigrations := readForwardRepairMigrations(t, conn)
	repairPublications := waitForForwardRepairPublications(t, conn, "the repair build's final writes")
	for _, violation := range []string{"Publish Violation", "Subscription Violation", "Permissions Violation"} {
		if strings.Contains(rig.server.Log(), violation) {
			t.Fatalf("NATS logged %s:\n%s", violation, rig.server.Log())
		}
	}
	if emitEvidence {
		writeForwardRepairEvidence(t, evidencePath, map[string]any{
			"schema_version": 1, "harness_commit": headCommit,
			"served": served, "failed": failed, "repair": repair, "broker": broker,
			"data_state": map[string]any{
				"served_migrations": servedMigrations, "failed_migrations": failedMigrations, "repair_migrations": repairMigrations,
				"issues": []string{issueR, issueF, issueN}, "failed_signal": "SIGKILL",
				"served_healthy_after_failure": true, "repair_read_failed_data": true, "served_read_repair_data": true,
			},
			"callout": map[string]any{
				"admitted": []string{"served", "failed", "repair"}, "unlisted_refused": true, "anonymous_refused": true, "nats_violations": 0,
				"publications": map[string]forwardRepairPublications{
					"after_served_writes": servedPublications, "after_failed_writes": failedPublications, "after_repair_writes": repairPublications,
				},
			},
		})
	}
}

func writeForwardRepairEvidence(t *testing.T, path string, verdict any) {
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

func TestForwardRepairRefusesMissingDispatchGrant(t *testing.T) {
	broker, set := openForwardRepairBuild(t, "DISPATCH_BROKER_BUILD", "envoy-broker")
	if !set {
		broker = forwardRepairBrokerBuild(t, defectsCheckoutCommit(t))
	}
	rig := startForwardRepairCallout(t, broker, "listener/example-hub/*=system:serviceaccount:example-ns:example-listener")
	rig.refuse(t, "Dispatch without a dispatch grant", nats.UserInfo("service", rig.token(t, forwardRepairAccount)))
}
