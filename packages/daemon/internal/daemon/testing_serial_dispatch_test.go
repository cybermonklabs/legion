package daemon

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const testingSerialDaemonSettle = 3 * time.Second

// v-testing-completion-serial, on the real daemon, the scratch Dispatch binary, a real Envoy listener
// and the controlled runtime: one tester session reports on the joined pull's head while the applicable
// check has no result, and its receipt comes back at once. Ten minutes after Dispatch received the report
// (its stored received time moved back, then Dispatch restarted, so the notice job's pass at start finds
// it due), the issue's live architect gets one notice in its Envoy inbox while the task stays in testing.
// The late failure returns the work once: the controlled runtime starts the implementer once more and
// Dispatch records one launch of the successor. After the daemon that owns that live attempt restarts,
// and Dispatch restarts, replays of the tester's report answer its original receipt, the runtime starts
// nothing, and the architect gets nothing more. The exact ten-minute boundary and the serials are proved
// beside the notice job's clock (TestTestingSerialOneTesterFromAHeldSettlementToAFreshAttemptAtTheSameCommit).
func TestTestingSerialDaemonTellsTheLiveArchitectOnceAndReturnsTheWorkOnceAcrossARestart(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	socket, port := heldSocket(t)
	issuer, mint := testingSerialDaemonIdentity(t)
	legionToken := mint(testingSerialDaemonLegion)
	var listener *idleRigListener
	r, client := newAttestationRigOn(t, natsURL, func(r *tasksRig) {
		listener = startIdleRigListenerOn(t, natsURL, "testing-serial", socket, port,
			"ENVOY_OIDC_ISSUER="+issuer, "ENVOY_OIDC_AUDIENCE="+testingSerialDaemonAudience,
			"ENVOY_DISPATCH_PRINCIPAL="+testingSerialDaemonPrincipal)
		listener.bearer = legionToken
		r.cfg.EnvoyURL, r.cfg.EnvoyTokenFile = listener.url, testingSerialDaemonTokenFile(t, "legion", legionToken)
	}, nil, fmt.Sprintf("ENVOY_URL=http://127.0.0.1:%d", port),
		"ENVOY_ACCOUNT_TOKEN_FILE="+testingSerialDaemonTokenFile(t, "dispatch", mint(testingSerialDaemonPrincipal)))
	bus, err := nats.Connect(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	architect := r.worker(claim.RoleArchitect)
	findingInbox(t, listener, bus, architect)
	if status, answer := listener.call("/v1/interests/subscribe", map[string]any{"session_id": architect.session, "topics": []string{},
		"self_subscribed": true, "capabilities": []string{"aside", "btw", "steer"},
		"delivery": map[string]any{"consumer": true, "epoch": fmt.Sprint(r.d.claim(architect.token).Generation)}}); status != http.StatusOK {
		t.Fatalf("register the architect %s with its delivery modes = %d %s", architect.session, status, answer)
	}

	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(r.key)
	head := r.repo.Commit(t, branch, map[string]string{"change.txt": "the change\n"}, "Implement the change")
	provider, number := attestationPull(r, branch, head, base)
	approveAttestationCheck(r)
	plan := r.document("plan.md", fmt.Sprintf(`:::plan_task{#work role="implementer" merges="false" workspace="worktree"}
Implement the change.
:::

:::plan_task{#test role="tester" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Test the change on its pull request.
:::
`, "dispatch://"+r.key+"/artifact/plan-md#b-work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	original := work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	work.worker.endTurn()
	testingSerialDaemonEndProcess(t, r, work)
	tester := takeAttestationTask(r, client, "test", claim.RoleTester, head, number)
	facts := report.Facts{Summary: "Tested the change on its pull request.", Commit: head, Body: "{}"}
	receipt := tester.submit(t, client, facts)
	tester.worker.endTurn()
	if receipt.Status != report.Accepted || receipt.Run != tester.start.Run {
		t.Fatalf("the tester's report answered %+v, want an accepted receipt of its attempt %s", receipt, tester.start.Run)
	}
	testingSerialDaemonInTesting(t, client, r.key, "the report", tester.start.Run, receipt.ID)
	if sent := testingSerialDaemonNotices(t, provider, receipt.ID); sent != 0 {
		t.Fatalf("Dispatch holds %d notices for receipt %s before ten minutes, want none", sent, receipt.ID)
	}

	tag, err := provider.Exec(t.Context(), `update workflow_run_reports set received_at = received_at - interval '11 minutes'
		where issue_key = $1 and id = $2 and task_decision = 'waiting'`, r.key, receipt.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move receipt %s's received time back past ten minutes: %s %v", receipt.ID, tag, err)
	}
	r.dispatch.stop()
	r.dispatch.start()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch's notice job to record the notice of receipt "+receipt.ID, func() bool {
		return testingSerialDaemonNotices(t, provider, receipt.ID) == 1
	})
	var copies []string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the notice of receipt "+receipt.ID+" in the architect's Envoy inbox", func() bool {
		copies = testingSerialDaemonInbox(t, bus, architect.session, receipt.ID)
		return len(copies) > 0
	})
	if len(copies) != 1 {
		t.Fatalf("the architect's Envoy inbox holds %d notices of receipt %s, want one", len(copies), receipt.ID)
	}
	for _, part := range []string{"`test`", tester.start.Run, head, "`" + attestationCheck + "`"} {
		if !strings.Contains(copies[0], part) {
			t.Errorf("the architect's notice %q does not name %s", copies[0], part)
		}
	}
	message := testingSerialDaemonNoticeMessage(t, provider, receipt.ID, architect.session)
	status, body := refusalPlanWriter(r)(http.MethodGet, "/api/v2/messages/"+message, nil)
	var read struct {
		Target string `json:"target"`
		Body   string `json:"body"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &read) != nil || read.Target != "session:"+architect.session ||
		!strings.Contains(read.Body, receipt.ID) {
		t.Fatalf("the architect reads the notice %s as HTTP %d %s, want its own message naming receipt %s", message, status, body, receipt.ID)
	}
	testingSerialDaemonInTesting(t, client, r.key, "the notice", tester.start.Run, receipt.ID)

	tag, err = provider.Exec(t.Context(), `update delivery_intents set created_at = created_at - interval '11 minutes' where dedupe_id = $1`,
		"task-tester-wait:"+receipt.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the notice of receipt %s back past ten minutes: %s %v", receipt.ID, tag, err)
	}
	r.dispatch.stop()
	r.dispatch.start()
	testingSerialDaemonReplay(t, "record the bound attempt's report", tester, client, facts, receipt)
	if testwait.Holds(testingSerialDaemonSettle, testwait.Poll, func() bool {
		return testingSerialDaemonNotices(t, provider, receipt.ID) != 1
	}) {
		var sent int
		err := provider.QueryRow(t.Context(), `select count(*) - 1 from delivery_intents where dedupe_id = $1`, "task-tester-wait:"+receipt.ID).Scan(&sent)
		t.Fatalf("a restarted process's pass sent %d notices (%v), want none", sent, err)
	}
	if copies := testingSerialDaemonInbox(t, bus, architect.session, receipt.ID); len(copies) != 1 {
		t.Fatalf("after Dispatch restarted the architect's Envoy inbox holds %d notices of receipt %s, want still one", len(copies), receipt.ID)
	}
	testingSerialDaemonInTesting(t, client, r.key, "the restart of Dispatch", tester.start.Run, receipt.ID)

	implementerLaunches, testerLaunches := launchesOfToken(r.rt, work.worker.token), launchesOfToken(r.rt, tester.worker.token)
	recordAttestationCheck(r, head, "fail")
	failure := awaitAttestationCheck(r, client, head, "no", "fail")
	var returned dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the failed check to decide the report and the daemon to return the work", func() bool {
		returned = readTypedPlan(t, client, r.key)
		return attestationAttempt(t, returned, tester.start.Run).Decision == "fail" && typedPlanSlot(t, returned, "work").Attempt != work.start.Run
	})
	if checked := attestationAttempt(t, returned, tester.start.Run); checked.CheckSerial != failure.Serial || checked.Report == nil || checked.Report.ID != receipt.ID {
		t.Fatalf("the tester's attempt holds %+v, want its receipt %s decided by check serial %d", checked, receipt.ID, failure.Serial)
	}
	fixer := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	successor := attestationAttempt(t, readTypedPlan(t, client, r.key), fixer.start.Run)
	if fixer.start.Run == work.start.Run || fixer.worker.token != work.worker.token || successor.Previous != work.start.Run ||
		fixer.saved.ProcessGeneration <= work.saved.ProcessGeneration ||
		!slices.Contains(successor.Findings, receipt.ID) || len(successor.Launches) != 1 ||
		launchesOfToken(r.rt, work.worker.token) != implementerLaunches+1 {
		t.Fatalf("the failure did not return the work once: successor %+v, implementer launches %d to %d",
			successor, implementerLaunches, launchesOfToken(r.rt, work.worker.token))
	}
	counts := testingSerialDaemonCount(t, provider, r.key)

	r.restartAttestation()
	r.dispatch.stop()
	r.dispatch.start()
	for range 2 {
		testingSerialDaemonReplay(t, "submit the tester's report", tester, client, facts, receipt)
	}
	if testwait.Holds(testingSerialDaemonSettle, testwait.Poll, func() bool {
		return launchesOfToken(r.rt, work.worker.token) != implementerLaunches+1 || launchesOfToken(r.rt, tester.worker.token) != testerLaunches ||
			testingSerialDaemonNotices(t, provider, receipt.ID) != 1
	}) {
		t.Fatalf("after the restart and the replays the runtime started the implementer %d times (want %d) and the tester %d times (want %d), and Dispatch holds %d notices (want 1)",
			launchesOfToken(r.rt, work.worker.token), implementerLaunches+1, launchesOfToken(r.rt, tester.worker.token), testerLaunches,
			testingSerialDaemonNotices(t, provider, receipt.ID))
	}
	if copies := testingSerialDaemonInbox(t, bus, architect.session, receipt.ID); len(copies) != 1 {
		t.Fatalf("after the restart and the replays the architect's Envoy inbox holds %d notices of receipt %s, want still one", len(copies), receipt.ID)
	}
	if after := testingSerialDaemonCount(t, provider, r.key); after != counts {
		t.Fatalf("the restart and the replays changed the reports, rounds, attempts or launches Dispatch recorded from %+v to %+v", counts, after)
	}
	view := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, view, "work"); slot.Attempt != fixer.start.Run || len(attestationAttempt(t, view, fixer.start.Run).Launches) != 1 ||
		attestationAttempt(t, view, tester.start.Run).Decision != "fail" || attestationAttempt(t, view, original.Run).Current {
		t.Fatalf("after the restart the work slot holds %s, want the one successor %s with one launch beside the failed test", slot.Attempt, fixer.start.Run)
	}
}

type testingSerialDaemonCounts struct {
	Reports, Rounds, Attempts, Launches int
}

func testingSerialDaemonCount(t *testing.T, db *pgx.Conn, issue string) testingSerialDaemonCounts {
	t.Helper()
	var got testingSerialDaemonCounts
	if err := db.QueryRow(t.Context(), `select
		(select count(*) from workflow_run_reports where issue_key = $1),
		(select count(*) from workflow_task_failure_rounds where issue_key = $1),
		(select count(*) from workflow_task_attempts where issue_key = $1),
		(select count(*) from workflow_run_launches where issue_key = $1)`, issue).
		Scan(&got.Reports, &got.Rounds, &got.Attempts, &got.Launches); err != nil {
		t.Fatal(err)
	}
	return got
}

func testingSerialDaemonNotices(t *testing.T, db *pgx.Conn, receipt string) int {
	t.Helper()
	var count int
	if err := db.QueryRow(t.Context(), `select count(*) from delivery_intents where dedupe_id = $1`, "task-tester-wait:"+receipt).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func testingSerialDaemonNoticeMessage(t *testing.T, db *pgx.Conn, receipt, session string) string {
	t.Helper()
	var messages, targets []string
	if err := db.QueryRow(t.Context(), `select coalesce(array_agg(c.id::text), '{}'), coalesce(array_agg(i.target), '{}')
		from delivery_intents i join comments c on c.id = i.post_id
		where i.dedupe_id = $1`, "task-tester-wait:"+receipt).Scan(&messages, &targets); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || !slices.Equal(targets, []string{"session:" + session}) {
		t.Fatalf("Dispatch holds notices %v to %v for receipt %s, want one to the architect's session %s", messages, targets, receipt, session)
	}
	return messages[0]
}

const (
	testingSerialDaemonPrincipal = "system:serviceaccount:dispatch:testing-serial"
	testingSerialDaemonLegion    = "system:serviceaccount:legion:testing-serial"
	testingSerialDaemonAudience  = "testing-serial-listener"
)

func testingSerialDaemonIdentity(t *testing.T) (string, func(string) string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	_ = server.Listener.Close()
	if server.Listener, err = testport.ListenLoopback(); err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": server.URL, "jwks_uri": server.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "use": "sig", "kid": "testing-serial", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	server.Start()
	t.Cleanup(server.Close)
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return server.URL, func(subject string) string {
		now := time.Now()
		unsigned := encode(map[string]string{"alg": "RS256", "kid": "testing-serial", "typ": "JWT"}) + "." +
			encode(map[string]any{"iss": server.URL, "sub": subject, "aud": testingSerialDaemonAudience, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
		digest := sha256.Sum256([]byte(unsigned))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature)
	}
}

func testingSerialDaemonTokenFile(t *testing.T, name, token string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name+"-token")
	if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func testingSerialDaemonEndProcess(t *testing.T, r *tasksRig, task attestationTask) {
	t.Helper()
	r.ended[task.worker.token] = true
	if err := r.rt.Stop(t.Context(), *task.saved.ProcessLocator); err != nil {
		t.Fatalf("end the %s process: %v", task.start.Run, err)
	}
	task.worker.closeConn()
	r.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *task.saved.ProcessLocator})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to observe the implementer's process end", func() bool {
		c, found, err := r.st.ReadClaim(t.Context(), task.worker.token)
		if err != nil {
			t.Fatalf("read the implementer after its process ended: %v", err)
		}
		return found && c.ProcessEnded.Generation == task.saved.ProcessGeneration &&
			c.ProcessEnded.Incarnation == task.saved.ProcessLocator.Incarnation
	})
}

func testingSerialDaemonInbox(t *testing.T, bus *nats.Conn, session, receipt string) []string {
	t.Helper()
	js, err := bus.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	sub, err := js.SubscribeSync("notifications.agent.>", nats.OrderedConsumer(), nats.DeliverAll())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	var copies []string
	for {
		msg, err := sub.NextMsg(500 * time.Millisecond)
		if err != nil {
			return copies
		}
		if msg.Subject == "notifications.agent."+session || strings.HasSuffix(msg.Subject, "."+session) {
			var envelope idleRigEnvelope
			if err := json.Unmarshal(msg.Data, &envelope); err != nil {
				t.Fatalf("decode the architect's inbox copy on %s: %v", msg.Subject, err)
			}
			if strings.Contains(envelope.text(), receipt) {
				copies = append(copies, envelope.text())
			}
		}
		if meta, err := msg.Metadata(); err == nil && meta.NumPending == 0 {
			return copies
		}
	}
}

func testingSerialDaemonReplay(t *testing.T, label string, tester attestationTask, client *dispatch.HTTPClient, facts report.Facts, receipt report.Receipt) {
	t.Helper()
	replayed, err := tester.send(t, client, facts)
	var refused *dispatch.Error
	if errors.As(err, &refused) {
		t.Fatalf("%s: status=%d body=%s %s, want its original receipt %s", label, refused.Status, refused.Code, refused.Message, receipt.ID)
	}
	if err != nil || replayed.ID != receipt.ID || replayed.Run != receipt.Run || !replayed.Facts.SameAs(receipt.Facts) {
		t.Fatalf("a replay of the tester's report answered %+v (%v), want its original receipt %s", replayed, err, receipt.ID)
	}
}

func testingSerialDaemonInTesting(t *testing.T, client *dispatch.HTTPClient, issue, label, attempt, receipt string) {
	t.Helper()
	view := readTypedPlan(t, client, issue)
	a := attestationAttempt(t, view, attempt)
	if !a.Current || a.Decision != "waiting" || a.PassStands || a.Report == nil || a.Report.ID != receipt ||
		typedPlanSlot(t, view, "test").Attempt != attempt || len(view.FailureRounds) != 0 {
		t.Fatalf("after %s the test attempt is %+v with rounds %+v, want the task still in testing", label, a, view.FailureRounds)
	}
}
