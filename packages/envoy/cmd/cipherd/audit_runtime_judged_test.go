//go:build multiprocess

package main

// The judged scenario, check c-judged-type: the request.judged row a real broker binary writes,
// read through the readers that read it today. A deterministic model stand answers the broker's
// model judge, a real agent-secrets binary signs each request, and the scenario reads each row back
// through actual SQL and through scripts/lib/judged.sh's jq readers, unchanged, in five cases that
// give applied each of its forms: absent (the model gave no verdict), false (the judge refused),
// true (the judge granted), unknown (the approval's COMMIT answer and the read of whether it
// landed were both lost), and the approval whose COMMIT answer alone was lost, which the broker's
// own read of the row it landed (requests.Machine.approvalLanded) must find. The two lost answers
// are lost on the wire by a PostgreSQL relay (ciphertest/pgrelay) between the broker and its
// database, armed on the one connection a lock barrier of the scenario's shows to be the target,
// never through a hook inside the broker.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	judgedConsumers    auditProperty = "judged-consumers"
	judgedAppliedTypes auditProperty = "judged-applied-types"
)

// Compile the published consumer boundary against the real machine, including audit.Judged.
var _ judge.Requests = (*requests.Machine)(nil)

// The registered service whose pod asks for each judged key, its two accounts and the pod, and
// the person who owns every judged key, whom the requests would wait for if the judge did not
// decide them.
const (
	judgedService      = "audit-judged-daemon"
	judgedAccount      = "system:serviceaccount:example:audit-judged-daemon"
	judgedLoginAccount = "system:serviceaccount:example:audit-judged-daemon-login"
	judgedPod          = "audit-judged-pod-1"
	judgedOwner        = "ada@example.com"
)

// judgedCut is what the relay loses in a case.
type judgedCut int

const (
	cutNothing judgedCut = iota
	// cutCommit loses the answer to the approval's COMMIT, which the server applied.
	cutCommit
	// cutCommitAndLandedRead loses that answer and then the answer to LogJudged's read of
	// whether the approval landed (its wait for the request's row).
	cutCommitAndLandedRead
)

// The model stand's three answers.
const (
	answerGrant   = "grant"
	answerDeny    = "deny"
	answerGarbled = "garbled"
)

// The four ways a run of the judge ends in the broker's log, each with the record it ran for.
var judgedRunEnds = map[string]string{
	"broker judge: wrote a verdict": "wrote",
	"broker judge: the judge's approval committed, and only its answer was lost; its own row records what it did, so no second row was written": "already-applied",
	"broker judge: the verdict could not be written":       "not-written",
	"broker judge: the run ended before it wrote anything": "ended-unwritten",
}

// judgedCase is one request the scenario drives, and what its row must read as.
type judgedCase struct {
	name   string
	secret string
	answer string
	cut    judgedCut
	// applied is applied as judged_summary prints it, "" for a row that has none; appliedType is
	// its jsonb_typeof, "" for none.
	applied, appliedType string
	// rows is how many request.judged rows the request has; verdict, call and state what the
	// last row's verdict, the key's call and the request's state are; end how the run ends.
	rows                      int
	verdict, call, state, end string
	// keys are the keys of the last row whose presence a reader tests, beside applied.
	keys []string
}

var judgedCases = []judgedCase{
	{
		name: "absent", secret: "AUDIT_JUDGED_ABSENT", answer: answerGarbled,
		rows: 1, verdict: "handed to the person", call: "failed", state: "pending", end: "wrote",
		keys: []string{"error", "raw_answer"},
	},
	{
		name: "false", secret: "AUDIT_JUDGED_FALSE", answer: answerDeny,
		applied: "false", appliedType: "boolean",
		rows: 1, verdict: "refused", call: "denied", state: "denied", end: "wrote",
	},
	{
		name: "true", secret: "AUDIT_JUDGED_TRUE", answer: answerGrant,
		applied: "true", appliedType: "boolean",
		rows: 1, verdict: "granted", call: "granted", state: "granted", end: "wrote",
	},
	{
		name: "commit-answer-lost", secret: "AUDIT_JUDGED_LANDED", answer: answerGrant, cut: cutCommit,
		applied: "true", appliedType: "boolean",
		rows: 1, verdict: "granted", call: "granted", state: "granted", end: "already-applied",
	},
	{
		name: "unknown", secret: "AUDIT_JUDGED_UNKNOWN", answer: answerGrant, cut: cutCommitAndLandedRead,
		applied: "unknown", appliedType: "string",
		rows: 2, verdict: "unknown", call: "granted", state: "granted", end: "wrote",
		keys: []string{"applied_unknown", "not_applied"},
	},
}

// TestAuditRuntimeJudged is the judged scenario. As the parent it runs `audit-check.sh judged`
// (runAuditScenario); as the child it drives each of judgedCases through the tested broker and
// records judged-consumers and judged-applied-types for each.
func TestAuditRuntimeJudged(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "judged")
		return
	}
	in := childInputs(t)
	evidence := openAuditEvidence(t, in)
	_ = runtimeProperties(t, string(judgedConsumers), string(judgedAppliedTypes))
	rig := startJudgedRig(t, in)
	for _, c := range judgedCases {
		rig.drive(t, evidence, c)
	}
	evidence.record("", "scenario-complete", auditPass, true, true)
}

// judgedRig is one broker binary under test with the judge on, behind the relay, and the pod that
// asks it.
type judgedRig struct {
	in      auditInputs
	broker  *brokerProcess
	base    string
	pod     requesterSession
	relay   *pgrelay.Relay
	model   *judgedModel
	dbURL   string
	psqlURL string
	// observer reads the database outside the broker's pool and the relay; holders take the
	// barriers' row locks.
	observer *pgx.Conn
}

func startJudgedRig(t *testing.T, in auditInputs) *judgedRig {
	t.Helper()
	dbURL := storetest.URL(t)
	parsed, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal("the scenario's database URL does not parse")
	}
	relay := pgrelay.Start(t, parsed.Host)
	brokerURL, err := relay.URL(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	model := startJudgedModel(t)
	dispatch := startPlainService(t, proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{}).Answer)
	metadata := startPlainService(t, proxyrulestest.NewMetadataStand(proxyrulestest.MetadataOptions{}).Answer)
	issuer := oidctest.New(t)
	clusterKey := issuer.PublishKey(t, "cluster-key")

	broker := startBroker(t, brokerOptions{Binary: in.broker, Env: []string{
		"BROKER_DATABASE_URL=" + brokerURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + judgedSecretsFile(t),
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_SERVICES=" + judgedService + "=" + judgedAccount,
		"BROKER_SERVICE_LOGINS=" + judgedService + "=" + judgedLoginAccount,
		"BROKER_JUDGE_MODEL_URL=" + model.URL(),
		"BROKER_JUDGE_MODEL=" + testJudgeModel,
		"BROKER_JUDGE_MODEL_AUDIENCE=" + testJudgeAudience,
		"BROKER_JUDGE_DISPATCH_URL=" + dispatch.URL(),
		"BROKER_JUDGE_DISPATCH_TOKEN_FILE=" + judgeTokenFile(t),
		"GCE_METADATA_HOST=" + metadata.Addr(),
	}})
	broker.AwaitRecord(t, "model judge", map[string]any{"state": "on"})
	base := "http://" + broker.Addr
	pods := podBroker{t: t, base: base, issuer: issuer, key: clusterKey, audience: enrolmentAudience}
	pod := enrolCLIPod(t, in.agentSecrets, pods, pods.logIn(judgedService, judgedLoginAccount), judgedService, judgedAccount, judgedPod)
	return &judgedRig{
		in: in, broker: broker, base: base, pod: pod, relay: relay, model: model,
		dbURL: dbURL, psqlURL: libpqURL(t, dbURL), observer: connectToBroker(t, dbURL),
	}
}

// startPlainService serves answer over plain http on loopback until t ends.
func startPlainService(t *testing.T, answer proxyrulestest.Answer) *proxyrulestest.Service {
	t.Helper()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(answer)
	return service
}

// judgedSecretsFile writes the memory store: one human-tier key per case, owned by judgedOwner,
// whose judge tag gives the judge 900 seconds of it.
func judgedSecretsFile(t *testing.T) string {
	t.Helper()
	var secrets []memory.Secret
	for _, c := range judgedCases {
		secrets = append(secrets, policytest.Judged(policytest.Secret(c.secret, judgedOwner, policy.TierHuman, "audit-judged-value-"+c.name), 900, "grant the audit scenario's requests"))
	}
	body, err := json.Marshal(map[string]any{"secrets": secrets})
	if err != nil {
		t.Fatal(err)
	}
	return writeTempFile(t, "memory-secrets.json", body)
}

// libpqURL is databaseURL as psql takes it: libpq refuses the search_path pair pgx sends as a
// run-time parameter, so the schema goes in libpq's options pair instead.
func libpqURL(t *testing.T, databaseURL string) string {
	t.Helper()
	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the scenario's database URL does not parse")
	}
	query := u.Query()
	if schema := query.Get("search_path"); schema != "" {
		query.Del("search_path")
		query.Set("options", strings.TrimSpace(query.Get("options")+" -csearch_path="+schema))
	}
	u.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	return u.String()
}

// judgedModel is the model endpoint the broker's judge calls: a ModelStand per answer, chosen by
// the case key a call names, and a gate per case that holds that key's call until the scenario
// has its barrier in place.
type judgedModel struct {
	*proxyrulestest.Service
	stands map[string]*proxyrulestest.ModelStand
	mu     sync.Mutex
	asked  map[string]chan struct{}
	gates  map[string]chan struct{}
}

func startJudgedModel(t *testing.T) *judgedModel {
	t.Helper()
	m := &judgedModel{
		stands: map[string]*proxyrulestest.ModelStand{
			answerGrant: proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: proxyrulestest.ModelAnswer{
				Text: `{"verdict":"grant","reason":"the audit scenario's model grants"}`,
			}}),
			answerDeny: proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: proxyrulestest.ModelAnswer{
				Text: `{"verdict":"deny","reason":"the audit scenario's model denies"}`,
			}}),
			answerGarbled: proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: proxyrulestest.ModelAnswer{
				Text: "the audit scenario's model answers no verdict at all",
			}}),
		},
		asked: map[string]chan struct{}{},
		gates: map[string]chan struct{}{},
	}
	for _, c := range judgedCases {
		m.asked[c.secret] = make(chan struct{})
		if c.cut != cutNothing {
			m.gates[c.secret] = make(chan struct{})
		}
	}
	m.Service = startPlainService(t, m.answer)
	return m
}

func (m *judgedModel) answer(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
	for _, c := range judgedCases {
		if !strings.Contains(seen.Body, c.secret) {
			continue
		}
		m.mu.Lock()
		select {
		case <-m.asked[c.secret]:
		default:
			close(m.asked[c.secret])
		}
		gate := m.gates[c.secret]
		m.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return true
			}
		}
		return m.stands[c.answer].Answer(w, r, seen)
	}
	return false
}

// release opens the gate of secret's call.
func (m *judgedModel) release(secret string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if gate := m.gates[secret]; gate != nil {
		close(gate)
		m.gates[secret] = nil
	}
}

// drive runs one case: the request, the barrier and cuts its case asks for, the end of the run,
// and both properties read off what the broker left.
func (r *judgedRig) drive(t *testing.T, evidence *auditEvidence, c judgedCase) {
	t.Helper()
	r.driveObserved(t, evidence, c, t.Fatalf, true)
}

// driveObserved drives one case. fail is how the check of its request fails: t.Fatalf for the
// judged scenario, and the rig's own fatalf for a writer step, which ends a capture's step at its
// release's own refusal of that request. A failed wait for the run's end has no answer of its own
// and fails t. Capture mode drives the same producers without imposing head-only reader assertions.
func (r *judgedRig) driveObserved(t *testing.T, evidence *auditEvidence, c judgedCase, fail func(format string, args ...any), readers bool) {
	t.Helper()
	code, stdout, stderr := r.pod.run(t, r.in.agentSecrets, r.base, "request", c.secret,
		"--reason", "the audit judged scenario asks for "+c.secret, "--json")
	var asked struct {
		RequestID     string  `json:"request_id"`
		RecordID      *string `json:"record_id"`
		State         string  `json:"state"`
		JudgeDeciding bool    `json:"judge_deciding"`
	}
	if err := json.Unmarshal([]byte(stdout), &asked); err != nil || code != cliExitPending || !asked.JudgeDeciding || asked.RecordID == nil {
		fail("agent-secrets request %s exited %d: %s %s; want %d (pending) with the judge deciding it", c.secret, code, stdout, stderr, cliExitPending)
	}
	recordID := *asked.RecordID
	cuts := map[string]any{}
	switch c.cut {
	case cutCommit, cutCommitAndLandedRead:
		if why := r.cutApproval(t, c, asked.RequestID, cuts); why != "" {
			evidence.unknown(judgedConsumers, c.name, c.end, why)
			evidence.unknown(judgedAppliedTypes, c.name, c.appliedType, why)
			r.awaitRunEnd(recordID)
			return
		}
	}
	end := r.awaitRunEnd(recordID)
	if end == "" {
		t.Fatal("the real judge run did not finish")
	}
	if !readers {
		return
	}
	r.judgeConsumers(t, evidence, c, asked.RequestID, end, cuts)
	r.judgeTypes(t, evidence, c, asked.RequestID)
}

// awaitRunEnd waits for the line the judge's run for recordID ends with, and answers how it ended
// (judgedRunEnds), "" when no such line came within the run's bound.
func (r *judgedRig) awaitRunEnd(recordID string) string {
	var end string
	auditWait(90*time.Second, func() bool {
		log := r.broker.Log()
		for message, name := range judgedRunEnds {
			if len(recordsWith(log, message, map[string]any{"record": recordID})) > 0 {
				end = name
				return true
			}
		}
		return false
	})
	return end
}

// cutApproval stops the approval inside COMMIT with a deferred constraint trigger. That trigger
// takes the advisory lock held by connection A, but only for this request's request.judged row.
// pg_blocking_pids therefore identifies the exact committing backend before the relay is armed.
// For unknown, connection B first queues for the request row the approval still holds. The
// approval updated that row, so once A releases the advisory lock and the approval commits, B must
// lock the row's new version again, and the broker's landed read, whose snapshot already sees that
// version, could lock it first. The relay therefore holds the landed read until B has taken the
// row; the read then queues behind B, and the relay is armed on it before B releases its lock.
func (r *judgedRig) cutApproval(t *testing.T, c judgedCase, requestID string, cuts map[string]any) string {
	t.Helper()
	ctx := context.Background()
	select {
	case <-r.model.asked[c.secret]:
	case <-time.After(60 * time.Second):
		return "the judge never asked the model about " + c.secret
	}
	if _, err := r.observer.Exec(ctx, `
		create table audit_runtime_commit_cut (request_id uuid primary key);
		create function audit_runtime_commit_barrier() returns trigger language plpgsql as $$
		begin
			if new.kind = 'request.judged' and exists (
				select 1 from audit_runtime_commit_cut where request_id = new.request_id
			) then
				perform pg_advisory_xact_lock(7123001);
			end if;
			return null;
		end $$;
		create constraint trigger audit_runtime_commit_cut after insert on audit
			deferrable initially deferred for each row execute function audit_runtime_commit_barrier()`); err != nil {
		t.Fatalf("install the deferred COMMIT barrier: %v", err)
	}
	defer func() {
		_, _ = r.observer.Exec(ctx, `drop trigger audit_runtime_commit_cut on audit;
			drop function audit_runtime_commit_barrier(); drop table audit_runtime_commit_cut`)
	}()
	if _, err := r.observer.Exec(ctx, `insert into audit_runtime_commit_cut values ($1)`, requestID); err != nil {
		t.Fatal(err)
	}
	holderA := connectToBroker(t, r.dbURL)
	txA, err := holderA.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = txA.Rollback(ctx) }()
	if _, err := txA.Exec(ctx, `select pg_advisory_xact_lock(7123001)`); err != nil {
		t.Fatalf("hold the deferred COMMIT barrier: %v", err)
	}
	r.model.release(c.secret)
	approval, query := r.awaitWaiter(t, holderA.PgConn().PID(), "commit", nil)
	if approval == 0 {
		return "no approval COMMIT waited behind the deferred constraint's advisory barrier"
	}
	cuts["approval_backend"] = approval
	cuts["approval_query_bytes"] = len(query)
	commitCut, err := r.relay.Arm(approval, pgrelay.CommitAnswer)
	if err != nil {
		return "the relay could not arm the COMMIT cut: " + err.Error()
	}

	var txB pgx.Tx
	var holderB *pgx.Conn
	bLocked := make(chan error, 1)
	landedGate := make(chan struct{})
	var landedOnce sync.Once
	defer landedOnce.Do(func() { close(landedGate) })
	if c.cut == cutCommitAndLandedRead {
		holderB = connectToBroker(t, r.dbURL)
		if txB, err = holderB.Begin(ctx); err != nil {
			t.Fatal(err)
		}
		// Close rather than Rollback: on an early exit B's Exec can still be waiting.
		defer func() {
			_ = txA.Rollback(ctx)
			_ = holderB.Close(ctx)
		}()
		go func() {
			_, err := txB.Exec(ctx, `select 1 from requests where id=$1 for update`, requestID)
			bLocked <- err
		}()
		queued := auditWait(10*time.Second, func() bool {
			return slices.Contains(storetest.LockWaitersBehind(t, r.observer, holderA.PgConn().PID()), int32(holderB.PgConn().PID()))
		})
		if !queued {
			return "the second barrier never queued behind the approval"
		}
		stop := r.relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			if sourceSQL(s.SQL) == "select 1 from requests where record_id=$1 for share" {
				return pgrelay.Steering{Hold: landedGate}
			}
			return pgrelay.Steering{}
		})
		defer stop()
	}
	if err := txA.Commit(ctx); err != nil {
		t.Fatalf("let the approval go: %v", err)
	}
	select {
	case cut := <-commitCut:
		cuts["commit_answer_bytes_lost"] = cut.Dropped
	case <-time.After(30 * time.Second):
		return "the approval's COMMIT answer was never cut"
	}
	if c.cut != cutCommitAndLandedRead {
		return ""
	}
	select {
	case err := <-bLocked:
		if err != nil {
			t.Fatalf("the second barrier's lock: %v", err)
		}
	case <-time.After(30 * time.Second):
		return "the second barrier never took the request's row after the approval committed"
	}
	// B holds the row's new version, so the landed read the relay held now queues behind it.
	landedOnce.Do(func() { close(landedGate) })
	landedRead, _ := r.awaitWaiter(t, holderB.PgConn().PID(), "for share", []uint32{approval})
	if landedRead == 0 {
		return "no backend's read of whether the approval landed waited behind the second barrier"
	}
	readCut, err := r.relay.Arm(landedRead, pgrelay.NextAnswer)
	if err != nil {
		return "the relay could not arm the landed read's cut: " + err.Error()
	}
	if err := txB.Commit(ctx); err != nil {
		t.Fatalf("let the landed read go: %v", err)
	}
	select {
	case cut := <-readCut:
		cuts["landed_read_answer_bytes_lost"] = cut.Dropped
	case <-time.After(30 * time.Second):
		return "the landed read's answer was never cut"
	}
	return ""
}

// awaitWaiter waits up to 20 s for a backend, none of except, to wait on a lock behind holder's
// backend with a statement containing lock in flight, and answers its pid and that statement; 0 when
// none came.
func (r *judgedRig) awaitWaiter(t *testing.T, holder uint32, lock string, except []uint32) (uint32, string) {
	t.Helper()
	var pid uint32
	var query string
	auditWait(20*time.Second, func() bool {
		for _, waiter := range storetest.LockWaitersBehind(t, r.observer, holder) {
			if slices.Contains(except, uint32(waiter)) {
				continue
			}
			var text string
			if err := r.observer.QueryRow(context.Background(), `select coalesce(query, '') from pg_stat_activity where pid=$1`, waiter).Scan(&text); err != nil {
				continue
			}
			if strings.Contains(strings.ToLower(text), lock) {
				pid, query = uint32(waiter), text
				return true
			}
		}
		return false
	})
	return pid, query
}

// judgedReadersShell runs one reader of lib/judged.sh, the first argument, on the rest, against
// the database STACK_DB_URL names, defining psql_stack as judge-check.sh defines it.
const judgedReadersShell = `set -euo pipefail
. "$AUDIT_SCRIPTS/lib/pg-url.sh"
. "$AUDIT_SCRIPTS/lib/judged.sh"
psql_stack() { pg_url_run "$STACK_DB_URL" psql -Atq -v ON_ERROR_STOP=1 "$@"; }
"$@"`

// judgedReaders runs reader with args and answers what it printed, without its last newline.
func (r *judgedRig) judgedReaders(reader string, args ...string) (string, error) {
	cmd := exec.Command("bash", append([]string{"-c", judgedReadersShell, "bash", reader}, args...)...)
	cmd.Env = append(os.Environ(), auditScriptsEnv+"="+r.in.scripts, "STACK_DB_URL="+r.psqlURL)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %v: %s", reader, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

// judgeConsumers records judged-consumers for c: the readers of lib/judged.sh and the broker's own
// read of whether the approval landed (the run's end, and the rows it left) read the row as the
// decision the broker made, and the request's state as the real client reads it agrees.
func (r *judgedRig) judgeConsumers(t *testing.T, evidence *auditEvidence, c judgedCase, requestID, end string, cuts map[string]any) {
	t.Helper()
	observed := map[string]any{"end": end}
	for name, value := range cuts {
		observed[name] = value
	}
	var problems []string
	read := func(name, reader string, args ...string) string {
		out, err := r.judgedReaders(reader, args...)
		if err != nil {
			problems = append(problems, err.Error())
		}
		observed[name+" bytes"] = len(out)
		return out
	}
	rows := read("judged_rows", "judged_rows", requestID)
	summary := read("judged_summary", "judged_summary", requestID)
	failed := read("judged_failed_check", "judged_failed_check", requestID)
	model := read("judged_field .model", "judged_field", requestID, ".model")
	verdict := read("judged_field .verdict", "judged_field", requestID, ".verdict")
	nestedCheck := read("nested checks", "judged_field", requestID, `[.checks[] | .check] | join(",")`)
	nestedCall := read("nested calls", "judged_field", requestID, `.calls[0].verdict`)
	code, stdout, _ := r.pod.run(t, r.in.agentSecrets, r.base, "status", requestID, "--json")
	var status struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(stdout), &status); err != nil || code != 0 {
		problems = append(problems, fmt.Sprintf("agent-secrets status exited %d", code))
	}
	observed["state"] = status.State
	if len(problems) > 0 {
		evidence.unknown(judgedConsumers, c.name, nil, "a reader could not read the row: "+strings.Join(problems, "; "))
		return
	}

	appliedWord := ""
	if c.applied != "" {
		appliedWord = " applied=" + c.applied
	}
	expected := map[string]any{
		"end": c.end, "judged_rows": fmt.Sprint(c.rows), "judged_failed_check": "none",
		"judged_field .model": testJudgeModel, "judged_field .verdict": c.verdict, "state": c.state,
		"judged_summary holds":   []string{"asked=true", "failed=none", "verdict=" + c.verdict + " reason=", "calls=" + c.secret + ":" + c.call},
		"judged_summary applied": appliedWord,
	}
	ok := end == c.end && rows == fmt.Sprint(c.rows) && failed == "none" && model == testJudgeModel &&
		verdict == c.verdict && status.State == c.state
	checkNames := "judge-tag,lifetime,policy,admin,withheld,project"
	observed["nested checks match"] = nestedCheck == checkNames
	observed["nested call matches"] = nestedCall == c.call
	ok = ok && nestedCheck == checkNames && nestedCall == c.call
	for _, want := range expected["judged_summary holds"].([]string) {
		ok = ok && strings.Contains(summary, want)
		observed["summary holds "+want] = strings.Contains(summary, want)
	}
	// The presence tests: judged_summary prints " applied=<value>" exactly when the row has
	// applied, and each other key the case's row must carry.
	gotApplied := ""
	if i := strings.Index(summary, " applied="); i >= 0 {
		rest := summary[i+len(" applied="):]
		if j := strings.Index(rest, " "); j >= 0 {
			rest = rest[:j]
		}
		gotApplied = " applied=" + rest
	}
	observed["judged_summary applied"] = gotApplied
	ok = ok && gotApplied == appliedWord
	for _, key := range c.keys {
		ok = ok && strings.Contains(summary, " "+key+"=")
		observed["summary has "+key] = strings.Contains(summary, " "+key+"=")
	}
	expected["judged_summary keys"] = c.keys
	evidence.judge(judgedConsumers, c.name, ok, expected, observed)
}

// judgeTypes records judged-applied-types for c: through SQL, the JSON type of each field of the
// last row a reader reads, applied's among them. A case whose row lacks applied where it must
// have it has no applied type to read, which is UNKNOWN here: that the key is missing is what the
// readers' presence tests (judged-consumers) judge.
func (r *judgedRig) judgeTypes(t *testing.T, evidence *auditEvidence, c judgedCase, requestID string) {
	t.Helper()
	var appliedType, appliedText, asked, checks, calls, model, reason, verdict string
	var hasApplied, checksTyped, callsTyped bool
	err := r.observer.QueryRow(context.Background(), `select
			detail ? 'applied', coalesce(jsonb_typeof(detail->'applied'), ''), coalesce(detail->>'applied', ''),
			coalesce(jsonb_typeof(detail->'asked'), ''), coalesce(jsonb_typeof(detail->'checks'), ''),
			coalesce((select bool_and(jsonb_typeof(e->'check') = 'string' and jsonb_typeof(e->'passed') = 'boolean')
				from jsonb_array_elements(case jsonb_typeof(detail->'checks') when 'array' then detail->'checks' else '[]' end) e), false),
			coalesce(jsonb_typeof(detail->'calls'), ''),
			coalesce((select bool_and(jsonb_typeof(e->'key') = 'string' and jsonb_typeof(e->'verdict') = 'string')
				from jsonb_array_elements(case jsonb_typeof(detail->'calls') when 'array' then detail->'calls' else '[]' end) e), false),
			coalesce(jsonb_typeof(detail->'model'), ''), coalesce(jsonb_typeof(detail->'reason'), ''),
			coalesce(jsonb_typeof(detail->'verdict'), '')
		from audit where kind = 'request.judged' and request_id = $1 order by id desc limit 1`, requestID).
		Scan(&hasApplied, &appliedType, &appliedText, &asked, &checks, &checksTyped, &calls, &callsTyped, &model, &reason, &verdict)
	if err != nil {
		evidence.unknown(judgedAppliedTypes, c.name, c.appliedType, "the row could not be read: "+err.Error())
		return
	}
	keyTypes := map[string]string{}
	for _, key := range c.keys {
		var typ string
		if err := r.observer.QueryRow(context.Background(), `select coalesce(jsonb_typeof(detail->$2::text), '') from audit
			where kind = 'request.judged' and request_id = $1 order by id desc limit 1`, requestID, key).Scan(&typ); err != nil {
			evidence.unknown(judgedAppliedTypes, c.name, c.appliedType, "the row could not be read: "+err.Error())
			return
		}
		keyTypes[key] = typ
	}
	observed := map[string]any{
		"applied present": hasApplied, "applied type": appliedType, "applied text": appliedText,
		"asked": asked, "checks": checks, "checks elements typed": checksTyped,
		"calls": calls, "calls elements typed": callsTyped,
		"model": model, "reason": reason, "verdict": verdict, "keys": keyTypes,
	}
	wantKeys := map[string]string{}
	for _, key := range c.keys {
		wantKeys[key] = "string"
	}
	expected := map[string]any{
		"applied present": c.applied != "", "applied type": c.appliedType, "applied text": c.applied,
		"asked": "boolean", "checks": "array", "checks elements typed": true,
		"calls": "array", "calls elements typed": true,
		"model": "string", "reason": "string", "verdict": "string", "keys": wantKeys,
	}
	if c.applied != "" && !hasApplied {
		evidence.unknown(judgedAppliedTypes, c.name, expected, "the row has no applied, so no type of it can be read: "+fieldsOf(observed))
		return
	}
	ok := hasApplied == (c.applied != "") && appliedType == c.appliedType && appliedText == c.applied &&
		asked == "boolean" && checks == "array" && checksTyped && calls == "array" && callsTyped &&
		model == "string" && reason == "string" && verdict == "string"
	for key, want := range wantKeys {
		ok = ok && keyTypes[key] == want
	}
	evidence.judge(judgedAppliedTypes, c.name, ok, expected, observed)
}
