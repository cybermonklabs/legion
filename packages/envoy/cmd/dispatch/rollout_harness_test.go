//go:build basebuild

// The basebuild tag, and how a test of it is run: store_census_test.go. This file holds no test:
// it is the rollout run a test of the tag drives groups of cases through (driveRollout), over the
// named builds of named_builds_test.go.
//
// A rollout run serves two corpora, each a database, a NATS server and a stand-in Envoy listener
// of its own, which receive the same requests in the same order. The chain is the corpus a rollout
// moves through its phases: each phase stops the chain's process as a deploy does and starts a
// process of its own build on the same database, so a rollback build serves the schema and the
// rows the build before it left, and a later upgrade serves what the rollback left. The reference
// is the corpus the reference build serves in every phase, restarted at each phase as the chain
// is: it is what that build answers for the same requests over the same history. Each answer of
// the chain is held to the reference's answer to the same request.
//
// Two corpora assign their own identifiers and stamp their own times, so a comparison declares
// what may differ between them, and nothing else may:
//
//   - a value of an identifier member (rolloutIdentifierMembers) is held through one pairing of
//     the chain's values with the reference's for the whole run: the first answer that holds a
//     value pairs it, and every later answer must pair it the same way, in both directions, so an
//     identifier that moves to another object, or two that swap, fails;
//   - a UUID inside any other string is read through the same pairing;
//   - a number of a sequence member (rolloutSequenceMembers) is held through a pairing of its own;
//   - a string in the form of an RFC 3339 instant is a time the server stamped, and is compared as
//     an instant being there;
//   - a member a measurement fills (rolloutMeasuredMembers) is compared as being there.
//
// A write's answer is compared once. A read is compared until the two corpora answer it alike or
// rolloutReadPatience passes, since a projection a background pass writes reaches each corpus at
// its own moment; its last answers are the ones kept.
//
// Cost is read apart from the chain, whose corpora have each lived through four lifecycles, on a
// matched stage (rolloutCostStage): one database for the head and one for the reference build,
// each migrated by its own build, with JIT off, seeded by the same requests through each build's
// own API, so each pair of readings is taken at one declared logical state of both. A read the
// parent's no-regression requirement (R22) lists is held to the rule R22 gives its family, against
// the same read on the reference build; every other read and every write is measured and reported
// with no numeric rule, and a read slower than its old side is reported as a finding, never as a
// pass. Each read and write takes rolloutR22Runs series of its own on each side, every reading of
// each kept under the evidence directory.

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

const (
	// rolloutReadPatience bounds how long a read is compared again before its difference stands,
	// and how long a wait for an outbox or a delivery to settle lasts.
	rolloutReadPatience = 20 * time.Second
	// rolloutReadPoll is the pause between two tries of such a read or wait.
	rolloutReadPoll = 250 * time.Millisecond
	// rolloutPatientDifferences is how many reads may end in a difference after their patience:
	// past it every read is compared once, so a difference every read shares costs one patience,
	// not one for each read.
	rolloutPatientDifferences = 5
	// rolloutShownDifferences is how many differences one comparison names.
	rolloutShownDifferences = 20
	// rolloutSettleDelay is each process's settle delay (DISPATCH_TEST_SETTLE_DELAY), so the
	// document reads a comparison makes after an edit find it settled within their patience.
	rolloutSettleDelay = 200 * time.Millisecond
)

// The rules of the parent's no-regression requirement (R22) for a read it lists. Each run's p90
// is at most rolloutR22P90. The median of rolloutR22Runs runs' p50s is at most rolloutR22P50Ratio
// times the old side's, but for the coverage read where its p90 is under rolloutR22CoverageFree.
// The median of the runs' database time per reading is at most rolloutR22DatabaseRatio times the
// old side's, or, where it is under rolloutR22DatabaseFloor, at most rolloutR22DatabaseSlack more.
// p99 is recorded and binds nothing.
const (
	rolloutR22Runs          = 3
	rolloutR22P90           = 200 * time.Millisecond
	rolloutR22P50Ratio      = 2.0
	rolloutR22CoverageFree  = 10 * time.Millisecond
	rolloutR22DatabaseRatio = 2.0
	rolloutR22DatabaseFloor = 2 * time.Millisecond
	rolloutR22DatabaseSlack = time.Millisecond
)

// rolloutIdentifierMembers are the members whose string values a corpus assigns: the ids of the
// rows and blocks it writes, the document and block tokens it mints, and the ids of the events and
// envelopes it records.
var rolloutIdentifierMembers = map[string]bool{
	"id": true, "artifact_id": true, "primary_artifact_id": true, "spec_artifact_id": true,
	"plan_artifact_id": true, "decisions_artifact_id": true, "verification_artifact_id": true,
	"comment_id": true, "ask_id": true, "block_id": true, "reply_to": true, "in_reply_to": true,
	"anchor_artifact": true, "block_artifact": true, "approval_artifact": true, "reply_id": true,
	"token": true, "expected": true, "current": true, "event_id": true, "envelope_id": true,
	"search_id": true, "instance": true,
}

// rolloutSequenceMembers are the members whose numbers a corpus allocates in its own order: event
// sequence numbers.
var rolloutSequenceMembers = map[string]bool{
	"seq": true, "last_seq": true, "event_seq": true, "opened_event_id": true,
}

// rolloutMeasuredMembers are the members a measurement of the request itself fills.
var rolloutMeasuredMembers = map[string]bool{"took_ms": true, "elapsed_ms": true}

var (
	rolloutInstant = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)
	rolloutUUID    = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

// rolloutPhase is one process lifecycle of the chain: what the run calls it and the build that
// serves the chain in it.
type rolloutPhase struct {
	name string
	role buildRole
}

// rolloutGroup is one group of cases a rollout run drives through its phases: what it seeds while
// the reference build serves both corpora, what it does in each phase (rolloutRun.phase names
// which), the controls that show its comparisons fail on a deliberate break, and what it reads of
// cost on the matched stage, with that stage's controls. A run drives any number of groups over one
// chain and one stage.
type rolloutGroup interface {
	name() string
	seed(t *testing.T, r *rolloutRun)
	phase(t *testing.T, r *rolloutRun)
	controls(t *testing.T, r *rolloutRun)
	costs(t *testing.T, stage *rolloutCostStage)
}

// rolloutCase is one case of a group, as every comparison of it names it: its group, its name and
// the surfaces it observes.
type rolloutCase struct {
	group, name string
	surfaces    []string
}

// rolloutRequest is one request of a case, as a group builds it for one corpus from that corpus's
// own values. A nil header sends it as the test's person.
type rolloutRequest struct {
	method, path, body string
	header             http.Header
}

// rolloutArm is one corpus: its database, which its builds migrate at boot in production's order,
// its NATS server, its stand-in Envoy listener, the test's own connections to its database, the
// values the fixture holds as this corpus assigned them, the process that serves it now and that
// process's registration.
type rolloutArm struct {
	name        string
	databaseURL string
	natsURL     string
	listener    *rolloutListener
	pool        *pgxpool.Pool
	values      map[string]string
	serving     *namedProcess
	registered  map[string]any
}

// rolloutRun is one rollout: its builds, its two corpora, the build that serves the reference, the
// phase it is in and the one before, the pairings of the two corpora's identifiers and sequence
// numbers, and what it observed, kept under the evidence directory as it ends.
type rolloutRun struct {
	builds        *namedBuildRun
	chain         *rolloutArm
	reference     *rolloutArm
	referenceRole buildRole
	phase         rolloutPhase
	previous      rolloutPhase
	identifiers   *valuePairs
	sequences     *valuePairs
	statements    *pgxpool.Pool
	patientMisses int
	comparisons   []rolloutComparison
	facts         []rolloutFact
	schemas       []rolloutSchema
	costs         []rolloutCost
	bounds        []rolloutBound
	controls      []rolloutControl
}

// rolloutComparison is one comparison of the chain's answer with the reference's, as the evidence
// keeps it.
type rolloutComparison struct {
	Phase       string   `json:"phase"`
	Group       string   `json:"group"`
	Case        string   `json:"case"`
	Surfaces    []string `json:"surfaces"`
	What        string   `json:"what"`
	Chain       string   `json:"chain"`
	Reference   string   `json:"reference"`
	Equal       bool     `json:"equal"`
	Differences []string `json:"differences,omitempty"`
}

// rolloutFact is one fact a case requires of a corpus rather than of a comparison, as the evidence
// keeps it: what the chain's graph protocol records, which the reference build has no table for,
// or that a fixture's conflict or race did conflict.
type rolloutFact struct {
	Phase    string `json:"phase"`
	Group    string `json:"group"`
	Case     string `json:"case"`
	Fact     string `json:"fact"`
	Held     bool   `json:"held"`
	Observed string `json:"observed"`
}

// rolloutSchema is the schema one process served as its phase began: its build, the migrations its
// database holds, whether the graph protocol's tables are there, and its registration row.
type rolloutSchema struct {
	Phase             string          `json:"phase"`
	Arm               string          `json:"arm"`
	Role              string          `json:"role"`
	Commit            string          `json:"commit"`
	HealthCommit      string          `json:"health_commit"`
	MigrationsApplied int             `json:"migrations_applied"`
	NewestMigration   string          `json:"newest_migration"`
	GraphTables       bool            `json:"graph_protocol_tables"`
	Registration      json.RawMessage `json:"registration"`
}

// rolloutControl is one control of a group: the comparison it breaks, how, and whether the
// comparison failed as it must ("caught"), held ("not caught"), or is not reached by this run
// ("not run"), whose detail then names where it runs.
type rolloutControl struct {
	Phase  string `json:"phase"`
	Group  string `json:"group"`
	Name   string `json:"name"`
	Break  string `json:"break"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// rolloutBound is one structural bound a group's surfaces meet, kept in its own mode and at its
// own placement, as the evidence keeps it: whether this run held it, or why it does not.
type rolloutBound struct {
	Group     string `json:"group"`
	Bound     string `json:"bound"`
	Mode      string `json:"mode"`
	Placement string `json:"placement"`
	Status    string `json:"status"`
}

// newRolloutRun readies both corpora for builds, the reference served by referenceRole's build,
// and the database the run reads pg_stat_statements through. It starts no process.
func newRolloutRun(t *testing.T, builds *namedBuildRun, referenceRole buildRole) *rolloutRun {
	t.Helper()
	run := &rolloutRun{
		builds: builds, referenceRole: referenceRole, identifiers: newValuePairs(), sequences: newValuePairs(),
		statements: statementObserver(t),
	}
	run.chain = newRolloutArm(t, "chain")
	run.reference = newRolloutArm(t, "reference")
	t.Cleanup(func() { run.keep(t) })
	return run
}

// newRolloutArm makes one corpus: an empty database, which the first build to serve it migrates,
// the test's own connections to it, a NATS server and a stand-in listener.
func newRolloutArm(t *testing.T, name string) *rolloutArm {
	t.Helper()
	databaseURL := storetest.Empty(t)
	pool, err := testpool.NewPool(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open the %s corpus's own connections: %v", name, err)
	}
	t.Cleanup(pool.Close)
	_, natsURL := testnats.Start(t)
	return &rolloutArm{
		name: name, databaseURL: databaseURL, natsURL: natsURL,
		listener: newRolloutListener(t), pool: pool, values: map[string]string{},
	}
}

// statementObserver is a database of the run's own on the same server, with pg_stat_statements
// created in it, through which the run reads each corpus's database time without adding an
// object to either corpus. The server must preload the module; one that does not is an input
// the run lacks.
func statementObserver(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	pool, err := testpool.NewPool(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the statement observer's connections: %v", err)
	}
	t.Cleanup(pool.Close)
	var libraries string
	if err := pool.QueryRow(ctx, "select current_setting('shared_preload_libraries')").Scan(&libraries); err != nil {
		t.Fatalf("read shared_preload_libraries: %v", err)
	}
	if !strings.Contains(libraries, "pg_stat_statements") {
		couldNotRun(t, fmt.Sprintf("the server %s names does not preload pg_stat_statements (shared_preload_libraries = %q), which each reading's database time is read from: "+
			"start it with -c shared_preload_libraries=pg_stat_statements,pg_textsearch", storetest.DatabaseURLEnv, libraries))
	}
	if _, err := pool.Exec(ctx, "create extension if not exists pg_stat_statements"); err != nil {
		t.Fatalf("create pg_stat_statements in the statement observer's database: %v", err)
	}
	return pool
}

// options is what every process of the corpus starts with: its NATS, its listener and the
// rollout's settle delay.
func (a *rolloutArm) options() dispatchOptions {
	return dispatchOptions{NATSURL: a.natsURL, SettleDelay: rolloutSettleDelay, Env: map[string]string{"ENVOY_URL": a.listener.URL}}
}

// send sends request to the process that serves the corpus and keeps the answer.
func (a *rolloutArm) send(t *testing.T, request rolloutRequest) httpAnswer {
	t.Helper()
	return a.serving.send(t, request.method, request.path, request.body, request.headerOrPerson())
}

func (r rolloutRequest) headerOrPerson() http.Header {
	if r.header == nil {
		return asUser(dispatchTestLogin)
	}
	return r.header
}

// scan reads one row of statement over the corpus's database into into, or fails the test naming
// what it read.
func (a *rolloutArm) scan(t *testing.T, what, statement string, args []any, into ...any) {
	t.Helper()
	if err := a.pool.QueryRow(context.Background(), statement, args...).Scan(into...); err != nil {
		t.Fatalf("the %s corpus: %s: %v", a.name, what, err)
	}
}

// exec runs statement over the corpus's database, or fails the test naming what it did.
func (a *rolloutArm) exec(t *testing.T, what, statement string) {
	t.Helper()
	if _, err := a.pool.Exec(context.Background(), statement); err != nil {
		t.Fatalf("the %s corpus: %s: %v", a.name, what, err)
	}
}

// arms is both corpora, the chain first.
func (r *rolloutRun) arms() []*rolloutArm { return []*rolloutArm{r.chain, r.reference} }

// enter begins phase: it stops the process of each corpus as a deploy does, then starts a process
// of phase's build on the chain and one of the reference's build on the reference, and records the
// schema each serves.
func (r *rolloutRun) enter(t *testing.T, phase rolloutPhase) {
	t.Helper()
	r.previous, r.phase = r.phase, phase
	for _, arm := range r.arms() {
		if arm.serving != nil {
			arm.serving.stop(t)
			arm.serving = nil
		}
	}
	r.chain.serving = r.builds.startProcess(t, phase.role, r.chain.name+"/"+phase.name, r.chain.databaseURL, r.chain.options())
	r.reference.serving = r.builds.startProcess(t, r.referenceRole, r.reference.name+"/"+phase.name, r.reference.databaseURL, r.reference.options())
	for _, arm := range r.arms() {
		r.recordSchema(t, arm)
	}
}

// finish stops both processes as a deploy does, which ends their lifecycles cleanly.
func (r *rolloutRun) finish(t *testing.T) {
	t.Helper()
	for _, arm := range r.arms() {
		if arm.serving != nil {
			arm.serving.stop(t)
			arm.serving = nil
		}
	}
}

// recordSchema reads the schema arm's process serves and the process's own registration row, and
// keeps both: the migrations the database holds, the newest of them, whether the graph protocol's
// tables are there, and the registry's one row, waited for, since a process can serve a moment
// before its registration commits.
func (r *rolloutRun) recordSchema(t *testing.T, arm *rolloutArm) rolloutSchema {
	t.Helper()
	schema := rolloutSchema{
		Phase: r.phase.name, Arm: arm.name, Role: arm.serving.build.Role, Commit: arm.serving.build.Commit,
		HealthCommit: arm.serving.lifecycle.HealthCommit,
	}
	arm.scan(t, "read the schema its process serves", `
		select count(*)::int, coalesce(max(version)::text, ''), to_regclass('public.graph_transactions') is not null
		from schema_migrations`, nil, &schema.MigrationsApplied, &schema.NewestMigration, &schema.GraphTables)
	rows := testwait.Until(t, fmt.Sprintf("the %s corpus's process of %s to hold the registry's one row", arm.name, r.phase.name), func() (string, bool) {
		var count int
		var rows string
		arm.scan(t, "read the process registry", `
			select count(*)::int, coalesce(jsonb_agg(to_jsonb(p) - 'signing_keys'), '[]'::jsonb)::text
			from server_processes p`, nil, &count, &rows)
		return rows, count == 1
	})
	var registered []map[string]any
	if err := json.Unmarshal([]byte(rows), &registered); err != nil || len(registered) != 1 {
		t.Fatalf("the %s corpus's registry reads %s: %v", arm.name, rows, err)
	}
	arm.registered = registered[0]
	schema.Registration = json.RawMessage(rows)
	r.schemas = append(r.schemas, schema)
	t.Logf("%s, the %s corpus: the %s build (%s=%s, /healthz %s) serves %d migration(s), the newest %s; graph protocol tables: %t; registration %s",
		r.phase.name, arm.name, schema.Role, arm.serving.build.role.variable, schema.Commit, schema.HealthCommit,
		schema.MigrationsApplied, schema.NewestMigration, schema.GraphTables, rows)
	return schema
}

// schemaOf is the schema arm served as phase began, or the zero value where it served none.
func (r *rolloutRun) schemaOf(phase string, arm *rolloutArm) rolloutSchema {
	for _, schema := range r.schemas {
		if schema.Phase == phase && schema.Arm == arm.name {
			return schema
		}
	}
	return rolloutSchema{}
}

// registration is member of the registry row of the process that serves arm now, as text.
func (a *rolloutArm) registration(member string) string {
	value, ok := a.registered[member]
	if !ok || value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

// ───── comparisons ──────────────────────────────────────────────────────────

// exchange sends the request request builds for each corpus, from that corpus's own values, to the
// process that serves it, the chain first, keeps both answers, and holds the chain's answer to the
// reference's (requireSameAnswer).
func (r *rolloutRun) exchange(t *testing.T, kase rolloutCase, what string, request func(arm *rolloutArm) rolloutRequest) (chain, reference httpAnswer) {
	t.Helper()
	chain, reference = r.sendOnce(t, request)
	r.requireSameAnswer(t, kase, what, chain, reference)
	return chain, reference
}

// sendOnce sends the request request builds for each corpus to the process that serves it, the
// chain first, and keeps both answers, comparing nothing: a control compares them itself.
func (r *rolloutRun) sendOnce(t *testing.T, request func(arm *rolloutArm) rolloutRequest) (chain, reference httpAnswer) {
	t.Helper()
	chain = r.chain.send(t, request(r.chain))
	reference = r.reference.send(t, request(r.reference))
	return chain, reference
}

// readOnce reads the path path names for each corpus once and keeps both answers, comparing
// nothing.
func (r *rolloutRun) readOnce(t *testing.T, path func(arm *rolloutArm) string) (chain, reference httpAnswer) {
	t.Helper()
	return r.chain.serving.get(t, path(r.chain)), r.reference.serving.get(t, path(r.reference))
}

// controlDifferences is answerDifferences through copies of the run's pairings, so the broken
// answers of a control pair nothing the run's later comparisons read.
func (r *rolloutRun) controlDifferences(chain, reference httpAnswer) []string {
	differences, _ := answerDifferences(chain, reference, r.identifiers.clone(), r.sequences.clone())
	return differences
}

// requireSameAnswer holds chain to reference once, and fails the test naming each difference.
func (r *rolloutRun) requireSameAnswer(t *testing.T, kase rolloutCase, what string, chain, reference httpAnswer) {
	t.Helper()
	identifiers, sequences := r.identifiers.clone(), r.sequences.clone()
	differences, conflicts := answerDifferences(chain, reference, identifiers, sequences)
	if !conflicts {
		r.identifiers, r.sequences = identifiers, sequences
	}
	r.record(t, kase, what, answerSummary(chain), answerSummary(reference), differences)
}

// requireSameRead reads the path path names for each corpus from the process that serves it, until
// the two answers agree or rolloutReadPatience passes, and keeps the last two answers, which it
// answers: chain's, then reference's. Once rolloutPatientDifferences reads have ended in a
// difference, it reads once.
func (r *rolloutRun) requireSameRead(t *testing.T, kase rolloutCase, what string, path func(arm *rolloutArm) string) (chain, reference httpAnswer) {
	t.Helper()
	deadline := time.Now().Add(rolloutReadPatience)
	if r.patientMisses >= rolloutPatientDifferences {
		deadline = time.Now()
	}
	chainPath, referencePath := path(r.chain), path(r.reference)
	for {
		chain = r.chain.serving.read(t, http.MethodGet, chainPath, "", asUser(dispatchTestLogin))
		reference = r.reference.serving.read(t, http.MethodGet, referencePath, "", asUser(dispatchTestLogin))
		identifiers, sequences := r.identifiers.clone(), r.sequences.clone()
		differences, conflicts := answerDifferences(chain, reference, identifiers, sequences)
		if len(differences) == 0 || !time.Now().Before(deadline) {
			r.chain.serving.keep(t, http.MethodGet, chainPath, "", chain)
			r.reference.serving.keep(t, http.MethodGet, referencePath, "", reference)
			if !conflicts {
				r.identifiers, r.sequences = identifiers, sequences
			}
			if len(differences) > 0 {
				r.patientMisses++
			}
			r.record(t, kase, what, answerSummary(chain), answerSummary(reference), differences)
			return chain, reference
		}
		time.Sleep(rolloutReadPoll)
	}
}

// requireSameList holds chain's items, each read through the run's pairing of identifiers, to
// reference's, in order.
func (r *rolloutRun) requireSameList(t *testing.T, kase rolloutCase, what string, chain, reference []string) {
	t.Helper()
	mapped := make([]string, len(chain))
	for index, item := range chain {
		mapped[index] = embeddedIdentifiers(item, r.identifiers)
	}
	var differences []string
	if !slices.Equal(mapped, reference) {
		differences = append(differences, fmt.Sprintf("chain %q, reference %q", mapped, reference))
	}
	r.record(t, kase, what, strings.Join(mapped, "; "), strings.Join(reference, "; "), differences)
}

// record keeps one comparison and fails the test where it found differences.
func (r *rolloutRun) record(t *testing.T, kase rolloutCase, what, chain, reference string, differences []string) {
	t.Helper()
	r.comparisons = append(r.comparisons, rolloutComparison{
		Phase: r.phase.name, Group: kase.group, Case: kase.name, Surfaces: kase.surfaces, What: what,
		Chain: chain, Reference: reference, Equal: len(differences) == 0, Differences: differences,
	})
	if len(differences) > 0 {
		t.Errorf("%s, %s: %s: the chain's %s build answers otherwise than the reference's %s build (%d difference(s)):\n  %s",
			r.phase.name, kase.name, what, r.phase.role.name, r.referenceRole.name, len(differences), strings.Join(differences, "\n  "))
	}
}

// requireFact keeps one fact a case requires of a corpus (rolloutFact), and fails the test where it
// does not hold.
func (r *rolloutRun) requireFact(t *testing.T, kase rolloutCase, fact string, held bool, observed string) {
	t.Helper()
	r.facts = append(r.facts, rolloutFact{Phase: r.phase.name, Group: kase.group, Case: kase.name, Fact: fact, Held: held, Observed: observed})
	if !held {
		t.Errorf("%s, %s: %s does not hold: %s", r.phase.name, kase.name, fact, observed)
	}
}

// requireConflict requires both corpora to have refused a write a case sends as a conflict with
// 409: a conflict that was no conflict on either corpus compares nothing about one.
func (r *rolloutRun) requireConflict(t *testing.T, kase rolloutCase, what string, chain, reference httpAnswer) {
	t.Helper()
	r.requireFact(t, kase, what+" is refused 409 on both corpora", chain.status == http.StatusConflict && reference.status == http.StatusConflict,
		fmt.Sprintf("chain %s, reference %s", answerSummary(chain), answerSummary(reference)))
}

// requireSameRace sends the two requests requests builds for each corpus at once, keeps all four
// answers, orders each corpus's two by status and code, and holds the chain's first and second to
// the reference's. It answers each corpus's two in that order.
func (r *rolloutRun) requireSameRace(t *testing.T, kase rolloutCase, what string, requests func(arm *rolloutArm) [2]rolloutRequest) map[*rolloutArm][2]httpAnswer {
	t.Helper()
	answers := map[*rolloutArm][2]httpAnswer{}
	for _, arm := range r.arms() {
		pair := requests(arm)
		var got [2]httpAnswer
		var failed [2]error
		start := make(chan struct{})
		var sent sync.WaitGroup
		for index, request := range pair {
			sent.Go(func() {
				<-start
				got[index], failed[index] = arm.serving.process.trySend(request.method, request.path, request.body, request.headerOrPerson())
			})
		}
		close(start)
		sent.Wait()
		for index, request := range pair {
			if failed[index] != nil {
				t.Fatalf("the %s corpus: %s %s: %v", arm.name, request.method, request.path, failed[index])
			}
			arm.serving.keep(t, request.method, request.path, request.body, got[index])
		}
		slices.SortFunc(got[:], func(a, b httpAnswer) int {
			return cmp.Or(cmp.Compare(a.status, b.status), strings.Compare(a.code(), b.code()))
		})
		answers[arm] = got
	}
	for index := range 2 {
		r.requireSameAnswer(t, kase, fmt.Sprintf("%s, answer %d of the two in status order", what, index+1), answers[r.chain][index], answers[r.reference][index])
	}
	return answers
}

// requireSameRecipients waits until each corpus's outbox has published every event of eventType
// whose payload names the id the corpus holds under key, and holds the destinations each corpus
// published them to, event by event, to the reference's.
func (r *rolloutRun) requireSameRecipients(t *testing.T, kase rolloutCase, eventType, key string) {
	t.Helper()
	what := fmt.Sprintf("the destinations the outbox published each %s event of %s to", eventType, key)
	chain, chainErr := r.chain.published(t, eventType, r.chain.values[key])
	reference, referenceErr := r.reference.published(t, eventType, r.reference.values[key])
	if err := errors.Join(chainErr, referenceErr); err != nil {
		r.record(t, kase, what, "", "", []string{err.Error()})
		return
	}
	r.requireSameList(t, kase, what, chain, reference)
}

// requireSameDeliveries waits until each corpus has settled every delivery attempt of the comment
// it holds under key, and holds the attempts each corpus recorded, and the sends its listener took
// since marks, to the reference's.
func (r *rolloutRun) requireSameDeliveries(t *testing.T, kase rolloutCase, key string, marks map[*rolloutArm]int) {
	t.Helper()
	chain, chainErr := r.chain.deliveries(t, r.chain.values[key], true)
	reference, referenceErr := r.reference.deliveries(t, r.reference.values[key], true)
	if err := errors.Join(chainErr, referenceErr); err != nil {
		r.record(t, kase, "the delivery attempts of "+key, "", "", []string{err.Error()})
		return
	}
	r.requireSameList(t, kase, "the delivery attempts of "+key+", as each corpus records them", chain, reference)
	r.requireSameList(t, kase, "the sends each corpus's listener took for "+key,
		r.chain.listener.since(marks[r.chain]), r.reference.listener.since(marks[r.reference]))
}

// marks is where each corpus's listener stands now, for requireSameDeliveries.
func (r *rolloutRun) marks() map[*rolloutArm]int {
	return map[*rolloutArm]int{r.chain: r.chain.listener.mark(), r.reference: r.reference.listener.mark()}
}

// published waits until the corpus's outbox has published every event of eventType whose payload
// names id, and at least one, and answers each one's destinations, sorted, one line per event in
// the order the events were written; or why it could not, once rolloutReadPatience has passed.
func (a *rolloutArm) published(t *testing.T, eventType, id string) ([]string, error) {
	t.Helper()
	deadline := time.Now().Add(rolloutReadPatience)
	for {
		var total, unpublished int
		a.scan(t, "count the "+eventType+" events of "+id, `
			select count(*)::int, (count(*) filter (where published_at is null))::int
			from events where type = $1 and payload->>'id' = $2`, []any{eventType, id}, &total, &unpublished)
		if total > 0 && unpublished == 0 {
			break
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("the %s corpus's outbox left %d of %d %s event(s) of %s unpublished after %v", a.name, unpublished, total, eventType, id, rolloutReadPatience)
		}
		time.Sleep(rolloutReadPoll)
	}
	rows, err := a.pool.Query(context.Background(), `
		select coalesce(published_destinations, '{}'::text[]) from events
		where type = $1 and payload->>'id' = $2 order by id`, eventType, id)
	if err != nil {
		t.Fatalf("the %s corpus: read the destinations of the %s events of %s: %v", a.name, eventType, id, err)
	}
	destinations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var reached []string
		err := row.Scan(&reached)
		slices.Sort(reached)
		return strings.Join(reached, " "), err
	})
	if err != nil {
		t.Fatalf("the %s corpus: read the destinations of the %s events of %s: %v", a.name, eventType, id, err)
	}
	return destinations, nil
}

// deliveries waits until no delivery attempt of comment is pending on the corpus, and, where
// requireAny, until it holds one, and answers each attempt as its target, mode, session and state,
// in target and attempt order; or why it could not, once rolloutReadPatience has passed.
func (a *rolloutArm) deliveries(t *testing.T, comment string, requireAny bool) ([]string, error) {
	t.Helper()
	deadline := time.Now().Add(rolloutReadPatience)
	for {
		var total, pending int
		a.scan(t, "count the delivery attempts of "+comment, `
			select count(*)::int, (count(*) filter (where state = 'pending'))::int
			from comment_deliveries where comment_id = $1::uuid`, []any{comment}, &total, &pending)
		if pending == 0 && (total > 0 || !requireAny) {
			break
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("the %s corpus holds %d of %d delivery attempt(s) of comment %s pending after %v", a.name, pending, total, comment, rolloutReadPatience)
		}
		time.Sleep(rolloutReadPoll)
	}
	rows, err := a.pool.Query(context.Background(), `
		select target || ' ' || delivery || ' ' || coalesce(session_id, '') || ' ' || state
		from comment_deliveries where comment_id = $1::uuid order by target, attempt`, comment)
	if err != nil {
		t.Fatalf("the %s corpus: read the delivery attempts of %s: %v", a.name, comment, err)
	}
	attempts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("the %s corpus: read the delivery attempts of %s: %v", a.name, comment, err)
	}
	return attempts, nil
}

// answerSummary is an answer's status and code, as a comparison names each side.
func answerSummary(answer httpAnswer) string {
	return strings.TrimSpace(fmt.Sprintf("%d %s", answer.status, answer.code()))
}

// answerDifferences is every difference between chain and reference once both are read through
// what the fixture declares variable: the status, the media type and the body. It pairs each
// identifier and sequence value the two hold at one place into identifiers and sequences, and
// reports conflicts where a pairing contradicts one made before, each also a difference.
func answerDifferences(chain, reference httpAnswer, identifiers, sequences *valuePairs) (differences []string, conflicts bool) {
	if chain.status != reference.status {
		differences = append(differences, fmt.Sprintf("status: chain %d, reference %d", chain.status, reference.status))
	}
	if a, b := chain.header.Get("Content-Type"), reference.header.Get("Content-Type"); a != b {
		differences = append(differences, fmt.Sprintf("Content-Type: chain %q, reference %q", a, b))
	}
	chainTree, chainJSON := decodeAnswer(chain.body)
	referenceTree, referenceJSON := decodeAnswer(reference.body)
	if !chainJSON || !referenceJSON {
		if mapped := embeddedIdentifiers(string(chain.body), identifiers); mapped != string(reference.body) {
			differences = append(differences, fmt.Sprintf("body: chain %s, reference %s", shortText(mapped), shortText(string(reference.body))))
		}
		return differences, false
	}
	var problems []string
	pairTrees(chainTree, referenceTree, "", "$", identifiers, sequences, &problems)
	slices.Sort(problems)
	differences = append(differences, problems...)
	normalizedChain := normalizeTree(chainTree, "", identifiers, sequences, true)
	normalizedReference := normalizeTree(referenceTree, "", identifiers, sequences, false)
	treeDifferences(normalizedChain, normalizedReference, "$", &differences)
	if len(differences) > rolloutShownDifferences {
		differences = append(differences[:rolloutShownDifferences], fmt.Sprintf("and %d more", len(differences)-rolloutShownDifferences))
	}
	return differences, len(problems) > 0
}

// decodeAnswer is body as one JSON value with its numbers kept as written, and whether it is one.
func decodeAnswer(body []byte) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, false
	}
	return value, true
}

// pairTrees pairs each value of an identifier member, and each number of a sequence member, that
// chain and reference hold at the same place, member naming the member the two values are under.
func pairTrees(chain, reference any, member, path string, identifiers, sequences *valuePairs, problems *[]string) {
	switch c := chain.(type) {
	case map[string]any:
		r, ok := reference.(map[string]any)
		if !ok {
			return
		}
		for key, value := range c {
			if other, ok := r[key]; ok {
				pairTrees(value, other, key, path+"."+key, identifiers, sequences, problems)
			}
		}
	case []any:
		r, ok := reference.([]any)
		if !ok || len(r) != len(c) {
			return
		}
		for index := range c {
			pairTrees(c[index], r[index], member, fmt.Sprintf("%s[%d]", path, index), identifiers, sequences, problems)
		}
	case string:
		if r, ok := reference.(string); ok && rolloutIdentifierMembers[member] {
			if err := identifiers.pair(c, r); err != nil {
				*problems = append(*problems, path+": "+err.Error())
			}
		}
	case json.Number:
		if r, ok := reference.(json.Number); ok && rolloutSequenceMembers[member] {
			if err := sequences.pair(string(c), string(r)); err != nil {
				*problems = append(*problems, path+": "+err.Error())
			}
		}
	}
}

// normalizeTree is value read through what the fixture declares variable. The chain's identifier
// and sequence values become the reference's they are paired with, and so does each UUID inside
// another of its strings; on both sides an instant becomes "<instant>" and a measured member
// "<measured>".
func normalizeTree(value any, member string, identifiers, sequences *valuePairs, chain bool) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, inner := range v {
			if rolloutMeasuredMembers[key] && inner != nil {
				out[key] = "<measured>"
				continue
			}
			out[key] = normalizeTree(inner, key, identifiers, sequences, chain)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for index, inner := range v {
			out[index] = normalizeTree(inner, member, identifiers, sequences, chain)
		}
		return out
	case string:
		if rolloutInstant.MatchString(v) {
			return "<instant>"
		}
		if !chain {
			return v
		}
		if rolloutIdentifierMembers[member] {
			if paired, ok := identifiers.forward[v]; ok {
				return paired
			}
			return v
		}
		return embeddedIdentifiers(v, identifiers)
	case json.Number:
		if paired, ok := sequences.forward[string(v)]; ok && chain && rolloutSequenceMembers[member] {
			return json.Number(paired)
		}
		return v
	}
	return value
}

// embeddedIdentifiers is text with each UUID in it that identifiers pairs read as its pair.
func embeddedIdentifiers(text string, identifiers *valuePairs) string {
	return rolloutUUID.ReplaceAllStringFunc(text, func(id string) string {
		if paired, ok := identifiers.forward[id]; ok {
			return paired
		}
		return id
	})
}

// treeDifferences appends each place where the normalized chain and reference differ, by path.
func treeDifferences(chain, reference any, path string, out *[]string) {
	if len(*out) > rolloutShownDifferences {
		return
	}
	switch c := chain.(type) {
	case map[string]any:
		r, ok := reference.(map[string]any)
		if !ok {
			*out = append(*out, fmt.Sprintf("%s: chain %s, reference %s", path, shortJSON(chain), shortJSON(reference)))
			return
		}
		keys := slices.Sorted(maps.Keys(c))
		for key := range r {
			if _, ok := c[key]; !ok {
				keys = append(keys, key)
			}
		}
		for _, key := range keys {
			left, inChain := c[key]
			right, inReference := r[key]
			switch {
			case !inChain:
				*out = append(*out, fmt.Sprintf("%s.%s: absent on the chain, reference %s", path, key, shortJSON(right)))
			case !inReference:
				*out = append(*out, fmt.Sprintf("%s.%s: chain %s, absent on the reference", path, key, shortJSON(left)))
			default:
				treeDifferences(left, right, path+"."+key, out)
			}
		}
	case []any:
		r, ok := reference.([]any)
		if !ok || len(r) != len(c) {
			*out = append(*out, fmt.Sprintf("%s: chain %s, reference %s", path, shortJSON(chain), shortJSON(reference)))
			return
		}
		for index := range c {
			treeDifferences(c[index], r[index], fmt.Sprintf("%s[%d]", path, index), out)
		}
	default:
		if !reflect.DeepEqual(chain, reference) {
			*out = append(*out, fmt.Sprintf("%s: chain %s, reference %s", path, shortJSON(chain), shortJSON(reference)))
		}
	}
}

func shortJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return shortText(string(encoded))
}

func shortText(text string) string {
	const shown = 300
	if len(text) <= shown {
		return text
	}
	return text[:shown] + fmt.Sprintf("… (%d bytes)", len(text))
}

// valuePairs is one pairing of the chain's values with the reference's, each way.
type valuePairs struct {
	forward, backward map[string]string
}

func newValuePairs() *valuePairs {
	return &valuePairs{forward: map[string]string{}, backward: map[string]string{}}
}

func (p *valuePairs) clone() *valuePairs {
	return &valuePairs{forward: maps.Clone(p.forward), backward: maps.Clone(p.backward)}
}

// pair records that chain is what reference is, or says why it cannot: either is paired already
// with another value.
func (p *valuePairs) pair(chain, reference string) error {
	if other, ok := p.forward[chain]; ok && other != reference {
		return fmt.Errorf("the chain's %q is the reference's %q elsewhere, and %q here", chain, other, reference)
	}
	if other, ok := p.backward[reference]; ok && other != chain {
		return fmt.Errorf("the reference's %q is the chain's %q elsewhere, and %q here", reference, other, chain)
	}
	p.forward[chain], p.backward[reference] = reference, chain
	return nil
}

// ───── the stand-in listener ────────────────────────────────────────────────

// rolloutListener stands in for one corpus's Envoy listener: its registry answers every session
// with a steer, and it takes every send, recording its recipient and mode, which a mention's
// comparison reads. Closed, it knows no session and takes no send, which is how a control loses a
// recipient.
type rolloutListener struct {
	URL    string
	mu     sync.Mutex
	closed bool
	sends  []string
}

func newRolloutListener(t *testing.T) *rolloutListener {
	t.Helper()
	listener := &rolloutListener{}
	server := httptest.NewServer(http.HandlerFunc(listener.serve))
	t.Cleanup(server.Close)
	listener.URL = server.URL
	return listener
}

func (l *rolloutListener) serve(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	closed := l.closed
	l.mu.Unlock()
	session, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/")
	switch {
	case closed:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodGet && lookup:
		_, _ = fmt.Fprintf(w, `{"session_id":%q,"title":"rollout session","capabilities":["aside","btw","steer"]}`, session)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var sent struct {
			TargetSession string `json:"target_session"`
			Delivery      string `json:"delivery"`
		}
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent.TargetSession == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.mu.Lock()
		l.sends = append(l.sends, sent.TargetSession+" "+sent.Delivery)
		l.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"event_id":%q,"recipient":%q}`, "rollout-envelope-"+sent.TargetSession, sent.TargetSession)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// mark is how many sends the listener has taken.
func (l *rolloutListener) mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.sends)
}

// since is the sends the listener took after mark, sorted.
func (l *rolloutListener) since(mark int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	sends := slices.Clone(l.sends[min(mark, len(l.sends)):])
	slices.Sort(sends)
	return sends
}

// setClosed opens or closes the listener.
func (l *rolloutListener) setClosed(closed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = closed
}

// ───── controls and bounds ──────────────────────────────────────────────────

// control runs one control of group: caught breaks a comparison and answers whether it failed, and
// what it saw. A control whose comparison still holds fails the test.
func (r *rolloutRun) control(t *testing.T, group, name, breakage string, caught func() (bool, string)) {
	t.Helper()
	held, detail := caught()
	status := "caught"
	if !held {
		status = "not caught"
	}
	r.controls = append(r.controls, rolloutControl{Phase: r.phase.name, Group: group, Name: name, Break: breakage, Status: status, Detail: detail})
	if !held {
		t.Errorf("control %s (%s): the comparison did not fail: %s", name, breakage, detail)
		return
	}
	t.Logf("control %s (%s): the comparison failed as it must: %s", name, breakage, detail)
}

// controlNotRun keeps a control of group this run does not reach, with where it runs instead: a
// registered control is never dropped from the record, and here it binds nothing.
func (r *rolloutRun) controlNotRun(t *testing.T, group, name, breakage, placement string) {
	t.Helper()
	r.controls = append(r.controls, rolloutControl{Phase: r.phase.name, Group: group, Name: name, Break: breakage, Status: "not run", Detail: placement})
	t.Logf("control %s (%s): not run here: %s", name, breakage, placement)
}

// bound keeps one structural bound of a group, as bound states its status.
func (r *rolloutRun) bound(t *testing.T, bound rolloutBound) {
	t.Helper()
	r.bounds = append(r.bounds, bound)
	t.Logf("structural bound %q (%s), held at %s: %s", bound.Bound, bound.Mode, bound.Placement, bound.Status)
}

// ───── the matched cost stage ───────────────────────────────────────────────

// rolloutReadRule is what holds a read on the matched stage: the family R22 puts it in, the
// readings each run takes, and which of R22's rules bind it (rolloutR22P90 and the others). A rule
// that binds none is a read R22 does not list, which still owes R22's "no read gets slower": it is
// measured and reported, and a head slower than its old side is a finding, never a pass.
type rolloutReadRule struct {
	family   string
	samples  int
	p50      bool
	p50Free  time.Duration
	p90      bool
	database bool
}

func (rule rolloutReadRule) numeric() bool { return rule.p50 || rule.p90 || rule.database }

// rolloutRead is one read the stage measures: its name, the corpus shape it reads, its rule and
// its path on each build, whose ids are that build's own.
type rolloutRead struct {
	name, shape string
	rule        rolloutReadRule
	path        func(arm *costArm) string
}

// rolloutWrite is one write the stage measures, which no numeric rule binds: its name, the readings
// each run takes, the status each must answer, and the request for the next reading on a build,
// which may write what that reading needs first, off the clock. Each reading is the test's
// person's.
type rolloutWrite struct {
	name    string
	samples int
	want    int
	request func(t *testing.T, arm *costArm) rolloutRequest
}

// rolloutSide is one build's runs of a read or a write, in milliseconds: each run's p50, p90 and
// p99, and its database time per reading, what pg_stat_statements counted across the run's
// requests over their count.
type rolloutSide struct {
	P50s      []float64 `json:"p50_ms"`
	P90s      []float64 `json:"p90_ms"`
	P99s      []float64 `json:"p99_ms"`
	Databases []float64 `json:"database_ms_per_reading"`
}

func (s *rolloutSide) add(series rolloutSeries) {
	s.P50s = append(s.P50s, costMilliseconds(series.readings.p50()))
	s.P90s = append(s.P90s, costMilliseconds(series.readings.percentile(0.90)))
	s.P99s = append(s.P99s, costMilliseconds(series.readings.p99()))
	var total time.Duration
	for _, spent := range series.databases {
		total += spent
	}
	perReading := 0.0
	if len(series.databases) > 0 {
		perReading = costMilliseconds(total) / float64(len(series.databases))
	}
	s.Databases = append(s.Databases, perReading)
}

// rolloutCost is one read's or write's cost on the stage, as the evidence keeps it: its rule's
// family, its samples and runs, each side's runs, the ratios of the head's medians to the old
// side's, and its status, with each bound it breached, each finding and each exception R22 gave it.
type rolloutCost struct {
	Kind          string      `json:"kind"`
	Name          string      `json:"name"`
	Shape         string      `json:"shape,omitempty"`
	Family        string      `json:"family"`
	Samples       int         `json:"samples_per_run"`
	Runs          int         `json:"runs"`
	Head          rolloutSide `json:"head"`
	OldSide       rolloutSide `json:"old_side"`
	P50Ratio      float64     `json:"median_p50_ratio"`
	DatabaseRatio float64     `json:"median_database_ratio"`
	Status        string      `json:"status"`
	Breaches      []string    `json:"breaches,omitempty"`
	Findings      []string    `json:"findings,omitempty"`
	Notes         []string    `json:"notes,omitempty"`
	rule          rolloutReadRule
}

// judge sets the cost's ratios and status from its sides under rule.
func (c *rolloutCost) judge(rule rolloutReadRule) {
	c.rule = rule
	headP50, oldP50 := medianOf(c.Head.P50s), medianOf(c.OldSide.P50s)
	headDB, oldDB := medianOf(c.Head.Databases), medianOf(c.OldSide.Databases)
	c.P50Ratio, c.DatabaseRatio = ratioOf(headP50, oldP50), ratioOf(headDB, oldDB)
	if !rule.numeric() {
		c.Status = "measurement-only: no numeric rule"
		if c.Kind == "read" {
			if headP50 > oldP50 {
				c.Findings = append(c.Findings, fmt.Sprintf("the head's median p50 %.1f ms is above the old side's %.1f ms", headP50, oldP50))
			}
			if headDB > oldDB {
				c.Findings = append(c.Findings, fmt.Sprintf("the head's median database time %.2f ms per reading is above the old side's %.2f ms", headDB, oldDB))
			}
			if len(c.Findings) > 0 {
				c.Status += "; slower than its old side: an unresolved no-read-slower finding, not a pass"
			}
		}
		return
	}
	if rule.p90 {
		for run, p90 := range c.Head.P90s {
			if p90 > costMilliseconds(rolloutR22P90) {
				c.Breaches = append(c.Breaches, fmt.Sprintf("run %d: the head's p90 %.1f ms is over %v", run+1, p90, rolloutR22P90))
			}
		}
	}
	if rule.p50 {
		if headP90 := medianOf(c.Head.P90s); rule.p50Free > 0 && headP90 < costMilliseconds(rule.p50Free) {
			c.Notes = append(c.Notes, fmt.Sprintf("no p50 ratio: the head's median p90 %.1f ms is under %v", headP90, rule.p50Free))
		} else if headP50 > rolloutR22P50Ratio*oldP50 {
			c.Breaches = append(c.Breaches, fmt.Sprintf("the head's median p50 %.1f ms is more than %.0f times the old side's %.1f ms", headP50, rolloutR22P50Ratio, oldP50))
		}
	}
	if rule.database {
		floor, slack := costMilliseconds(rolloutR22DatabaseFloor), costMilliseconds(rolloutR22DatabaseSlack)
		if headDB > rolloutR22DatabaseRatio*oldDB && (headDB >= floor || headDB > oldDB+slack) {
			c.Breaches = append(c.Breaches, fmt.Sprintf("the head's median database time %.2f ms per reading is more than %.0f times the old side's %.2f ms, and not within %v of it under %v",
				headDB, rolloutR22DatabaseRatio, oldDB, rolloutR22DatabaseSlack, rolloutR22DatabaseFloor))
		}
	}
	c.Status = "held"
	if len(c.Breaches) > 0 {
		c.Status = "breached"
	}
}

// medianOf is the lower median of values, the one in the middle of three; zero for none.
func medianOf(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return sorted[(len(sorted)-1)/2]
}

// ratioOf is head over old, and 0 where the old side read zero: JSON holds no infinity, and the
// rules read the two values themselves.
func ratioOf(head, old float64) float64 {
	if old == 0 {
		return 0
	}
	return head / old
}

// rolloutSeries is one measured series on one build: its readings and each reading's database
// time.
type rolloutSeries struct {
	readings  costReading
	databases []time.Duration
}

// rolloutCostStage is the matched stage: the head's process and the reference build's, each on a
// database of its own, the fixture's values as each build assigned them, how many requests a write
// reading has made on each, and how many series the stage has kept.
type rolloutCostStage struct {
	run        *rolloutRun
	head, base *costArm
	roles      map[*costArm]buildRole
	processes  map[*costArm]*namedProcess
	options    dispatchOptions
	values     map[*costArm]map[string]string
	counts     map[*costArm]int
	series     int
}

// newCostStage starts a process of headRole's build and one of the reference build's, each on an
// empty database of its own that holds jit = off from before its server starts (setCostDatabase,
// predicateCostJITOff) and that its build migrates at boot, both sending to one stub listener
// (costEnvoy), as the parent's read-cost arms run. A database whose session does not read JIT off
// is an input the run lacks.
func (r *rolloutRun) newCostStage(t *testing.T, headRole buildRole) *rolloutCostStage {
	t.Helper()
	r.previous, r.phase = r.phase, rolloutPhase{name: "cost", role: headRole}
	listener := costEnvoy(t)
	listener.Accept(true)
	stage := &rolloutCostStage{
		run: r, roles: map[*costArm]buildRole{}, processes: map[*costArm]*namedProcess{},
		options: dispatchOptions{SigningKey: costSigningKey, Env: map[string]string{"ENVOY_URL": listener.URL}},
		values:  map[*costArm]map[string]string{}, counts: map[*costArm]int{},
	}
	stage.head = stage.start(t, headRole, true)
	stage.base = stage.start(t, r.referenceRole, false)
	for _, arm := range stage.arms() {
		var jit string
		var held []string
		if err := arm.pool.QueryRow(context.Background(), predicateCostSessionJIT).Scan(&jit, &held); err != nil {
			t.Fatalf("%s: read jit and its database's settings: %v", arm.name, err)
		}
		if jit != "off" || !slices.Contains(held, "jit=off") {
			couldNotRun(t, fmt.Sprintf("%s: jit reads %q and its database holds %q: every cost reading is taken with JIT off", arm.name, jit, held))
		}
	}
	return stage
}

func (s *rolloutCostStage) start(t *testing.T, role buildRole, head bool) *costArm {
	t.Helper()
	databaseURL := storetest.Empty(t)
	setCostDatabase(t, role.name, databaseURL, predicateCostJITOff)
	pool, err := testpool.NewPool(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open the %s build's cost database's connections: %v", role.name, err)
	}
	t.Cleanup(pool.Close)
	arm := &costArm{name: "the " + role.name + " build", head: head, databaseURL: databaseURL, pool: pool}
	s.roles[arm] = role
	s.values[arm] = map[string]string{}
	s.serve(t, arm)
	return arm
}

// serve starts a process of arm's build on its database and makes it the one arm reads.
func (s *rolloutCostStage) serve(t *testing.T, arm *costArm) {
	t.Helper()
	process := s.run.builds.startProcess(t, s.roles[arm], "cost/"+s.roles[arm].name, arm.databaseURL, s.options)
	s.processes[arm] = process
	arm.server = process.process
}

// restart stops arm's process as a deploy does and starts another of its build on its database,
// whose sessions take the settings the database holds now.
func (s *rolloutCostStage) restart(t *testing.T, arm *costArm) {
	t.Helper()
	s.processes[arm].stop(t)
	s.serve(t, arm)
}

// arms is both builds, the head first.
func (s *rolloutCostStage) arms() []*costArm { return []*costArm{s.head, s.base} }

// next counts one more write request on arm and answers its number.
func (s *rolloutCostStage) next(arm *costArm) int {
	s.counts[arm]++
	return s.counts[arm]
}

// finish stops both processes as a deploy does.
func (s *rolloutCostStage) finish(t *testing.T) {
	t.Helper()
	for _, arm := range s.arms() {
		s.processes[arm].stop(t)
	}
}

// requireEqualCorpora requires both builds' databases to hold as many rows of each declared table,
// the logical state a pair of readings is taken at, and logs the counts of each recorded table,
// which each build's own code may write otherwise: the changes this head carries stay in what it
// writes.
func (s *rolloutCostStage) requireEqualCorpora(t *testing.T, kase rolloutCase, when string, declared, recorded []string) {
	t.Helper()
	for _, table := range slices.Concat(declared, recorded) {
		statement := "select count(*) from " + pgx.Identifier{table}.Sanitize()
		head, base := s.head.count(t, statement), s.base.count(t, statement)
		observed := fmt.Sprintf("%s %d, %s %d", s.head.name, head, s.base.name, base)
		if slices.Contains(declared, table) {
			s.run.requireFact(t, kase, fmt.Sprintf("%s, both builds' databases hold as many %s rows", when, table), head == base, observed)
			continue
		}
		t.Logf("%s, %s rows: %s", when, table, observed)
	}
}

// databaseTime is the time pg_stat_statements has counted for every statement on arm's database.
func (r *rolloutRun) databaseTime(t *testing.T, arm *costArm) time.Duration {
	t.Helper()
	var milliseconds float64
	if err := r.statements.QueryRow(context.Background(), `
		select coalesce(sum(total_exec_time + total_plan_time), 0)::float8 from pg_stat_statements
		where dbid = (select oid from pg_database where datname = $1)`, costDatabaseName(arm.databaseURL)).Scan(&milliseconds); err != nil {
		t.Fatalf("read %s's database time from pg_stat_statements: %v", arm.name, err)
	}
	return time.Duration(milliseconds * float64(time.Millisecond))
}

// measure takes one series of samples readings of request on both builds, interleaved
// (costInterleaved): each reading's time is its request's, from the test's own goroutine, and its
// database time is what pg_stat_statements counted on that build's database across the request. It
// prints the series (costTableOf) and keeps every reading of it under the evidence directory.
func (s *rolloutCostStage) measure(t *testing.T, kind, name, shape string, samples, want int, request func(arm *costArm) rolloutRequest) map[*costArm]rolloutSeries {
	t.Helper()
	databases := map[*costArm][]time.Duration{}
	readings := costInterleaved(t, name, shape, samples, s.arms(), func(arm *costArm, reading int) time.Duration {
		next := request(arm)
		before := s.run.databaseTime(t, arm)
		taken, answer := arm.timedAnswer(t, next.method, next.path, next.body)
		after := s.run.databaseTime(t, arm)
		if answer.status != want {
			t.Fatalf("%s: %s %s: %s, want %d", arm.name, next.method, next.path, answer, want)
		}
		if reading >= 0 {
			databases[arm] = append(databases[arm], after-before)
		}
		return taken
	})
	costTableOf(t, []costReading{readings[s.head], readings[s.base]})
	series := map[*costArm]rolloutSeries{}
	for _, arm := range s.arms() {
		series[arm] = rolloutSeries{readings: readings[arm], databases: databases[arm]}
	}
	s.keepSeries(t, kind, name, shape, series)
	return series
}

// keepSeries writes every reading of one series, and its database time, to a file of its own under
// the evidence directory's cost-series.
func (s *rolloutCostStage) keepSeries(t *testing.T, kind, name, shape string, series map[*costArm]rolloutSeries) {
	t.Helper()
	s.series++
	if s.run.builds.evidence == "" {
		return
	}
	sides := map[string]any{}
	for _, arm := range s.arms() {
		taken := make([]float64, len(series[arm].readings.runs))
		for index, reading := range series[arm].readings.runs {
			taken[index] = costMilliseconds(reading)
		}
		database := make([]float64, len(series[arm].databases))
		for index, spent := range series[arm].databases {
			database[index] = costMilliseconds(spent)
		}
		sides[arm.name] = map[string]any{"readings_ms": taken, "database_ms": database}
	}
	encoded, err := json.MarshalIndent(map[string]any{"series": s.series, "kind": kind, "name": name, "shape": shape, "sides": sides}, "", "  ")
	dir := filepath.Join(s.run.builds.evidence, "cost-series")
	if err == nil {
		err = os.MkdirAll(dir, 0o755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%04d.json", s.series)), append(encoded, '\n'), 0o644)
	}
	if err != nil {
		t.Fatalf("keep series %d of %s %q: %v", s.series, kind, name, err)
	}
}

// measureRead takes rolloutR22Runs series of read, each of read.rule.samples readings on each build,
// and judges them under its rule. kind names the series in the evidence.
func (s *rolloutCostStage) measureRead(t *testing.T, read rolloutRead, kind string) rolloutCost {
	t.Helper()
	cost := rolloutCost{Kind: "read", Name: read.name, Shape: read.shape, Family: read.rule.family, Samples: read.rule.samples, Runs: rolloutR22Runs}
	for range rolloutR22Runs {
		series := s.measure(t, kind, read.name, read.shape, read.rule.samples, http.StatusOK, func(arm *costArm) rolloutRequest {
			return rolloutRequest{method: http.MethodGet, path: read.path(arm)}
		})
		cost.Head.add(series[s.head])
		cost.OldSide.add(series[s.base])
	}
	cost.judge(read.rule)
	return cost
}

// measureWrite takes rolloutR22Runs series of write, in which both builds make the same requests in
// the same order, and reports them with no numeric rule.
func (s *rolloutCostStage) measureWrite(t *testing.T, write rolloutWrite) rolloutCost {
	t.Helper()
	cost := rolloutCost{Kind: "write", Name: write.name, Family: "no numeric rule: R22 bounds reads alone", Samples: write.samples, Runs: rolloutR22Runs}
	for range rolloutR22Runs {
		series := s.measure(t, "write", write.name, "", write.samples, write.want, func(arm *costArm) rolloutRequest {
			return write.request(t, arm)
		})
		cost.Head.add(series[s.head])
		cost.OldSide.add(series[s.base])
	}
	cost.judge(rolloutReadRule{family: cost.Family})
	return cost
}

// recordCost keeps cost, logs it, fails the test on each bound it breached, and logs each finding:
// a finding is no pass and no failure, and the evidence keeps its status.
func (s *rolloutCostStage) recordCost(t *testing.T, cost rolloutCost) rolloutCost {
	t.Helper()
	s.run.costs = append(s.run.costs, cost)
	subject := "the " + cost.Kind + " " + cost.Name
	if cost.Shape != "" {
		subject += fmt.Sprintf(" over %q", cost.Shape)
	}
	t.Logf("cost of %s (%s): p50 %v against %v ms, p90 %v against %v ms, p99 %v against %v ms, database %v against %v ms per reading; median ratios p50 %.2f, database %.2f; %s",
		subject, cost.Family, cost.Head.P50s, cost.OldSide.P50s, cost.Head.P90s, cost.OldSide.P90s,
		cost.Head.P99s, cost.OldSide.P99s, cost.Head.Databases, cost.OldSide.Databases, cost.P50Ratio, cost.DatabaseRatio, cost.Status)
	for _, breach := range cost.Breaches {
		t.Errorf("cost of %s: %s", subject, breach)
	}
	for _, finding := range cost.Findings {
		t.Logf("finding, unresolved: %s: %s", subject, finding)
	}
	return cost
}

// ───── the run ──────────────────────────────────────────────────────────────

// driveRollout drives groups through phases, then through the matched cost stage. The first phase
// serves the chain from the reference's build, and its groups seed both corpora; every phase then
// stops the process of each corpus, starts the process of its build on it (enter) and runs every
// group's cases. The last phase runs every group's controls, and both processes stop as a deploy
// stops them. The stage then serves headRole's build and the reference's, and every group reads its
// cost there.
func driveRollout(t *testing.T, r *rolloutRun, phases []rolloutPhase, headRole buildRole, groups ...rolloutGroup) {
	t.Helper()
	if len(phases) == 0 || phases[0].role != r.referenceRole {
		t.Fatalf("a rollout's first phase serves the chain from the reference's build, %s", r.referenceRole.name)
	}
	for index, phase := range phases {
		r.enter(t, phase)
		if index == 0 {
			for _, group := range groups {
				group.seed(t, r)
			}
		}
		for _, group := range groups {
			group.phase(t, r)
		}
	}
	for _, group := range groups {
		group.controls(t, r)
	}
	r.finish(t)
	stage := r.newCostStage(t, headRole)
	for _, group := range groups {
		group.costs(t, stage)
	}
	stage.finish(t)
}

// keep logs what the run observed and, under the evidence directory, writes each list of it to a
// file of its own. It runs as the test ends, whether it passed or not.
func (r *rolloutRun) keep(t *testing.T) {
	equal := 0
	for _, comparison := range r.comparisons {
		if comparison.Equal {
			equal++
		}
	}
	held := 0
	for _, fact := range r.facts {
		if fact.Held {
			held++
		}
	}
	controls := map[string]int{}
	for _, control := range r.controls {
		controls[control.Status]++
	}
	costs := map[string]int{}
	findings := 0
	for _, cost := range r.costs {
		costs[cost.Kind+": "+cost.Status]++
		findings += len(cost.Findings)
	}
	t.Logf("the rollout: %d comparison(s), %d equal; %d fact(s), %d held; costs by status %v, with %d unresolved finding(s); controls by status %v; %d structural bound(s)",
		len(r.comparisons), equal, len(r.facts), held, costs, findings, controls, len(r.bounds))
	if r.builds.evidence == "" {
		return
	}
	for name, value := range map[string]any{
		"comparisons.json": r.comparisons, "facts.json": r.facts, "schemas.json": r.schemas,
		"costs.json": r.costs, "bounds.json": r.bounds, "controls.json": r.controls,
	} {
		encoded, err := json.MarshalIndent(value, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(r.builds.evidence, name), append(encoded, '\n'), 0o644)
		}
		if err != nil {
			t.Errorf("keep the rollout's %s: %v", name, err)
		}
	}
}
