package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARootWithNoSpecDocumentWaitsQuietlyForItsApprovalAndThenStarts(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	key := proof.cfg.Project + "-141"
	proof.board.show(key, "in_progress")
	proof.board.trackStatusWrites(key, 1)
	docs := newNoSpecRootDocuments(proof, key)
	proof.cfg.DispatchURL = docs.URL
	r := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{
		liveProof: proof, walkIssue: walkIssue{key: key, title: key}, github: newStepRecordsGitHub(t),
		claims: make(map[claim.Token]*stepClaimant), tune: func(o *overrides) { o.outboxSweep = 250 * time.Millisecond },
	}}
	r.seedAdmitted("U", 1)
	r.boot()
	architect := r.worker(claim.RoleArchitect)
	ownerTopic := notify.RoleTopicPrefix + string(architect.token)
	const poll = 100 * time.Millisecond

	// The design report starts the plan already in force, or the project's default steps.
	if status, body := r.registerPlan(noSpecPlan, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s without a spec = %d %s, want 200", key, status, body)
	}
	r.d.completeIssueDesign(key, architect.grant())
	pool, ctx := r.st.Pool(), t.Context()
	type queuedStart struct {
		id       int64
		attempts int
		nextAt   time.Time
		reason   string
	}
	start := func() queuedStart {
		t.Helper()
		var row queuedStart
		if err := pool.QueryRow(ctx, `select coalesce(max(id), 0), coalesce(max(attempts), 0), coalesce(max(next_at), now()), coalesce(max(last_error), '')
			from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'role' = 'implementer' and payload->>'planTask' = 'a'`, key).
			Scan(&row.id, &row.attempts, &row.nextAt, &row.reason); err != nil {
			t.Fatal(err)
		}
		return row
	}
	assertQuiet := func() {
		t.Helper()
		logs := r.logs.String()
		errors := 0
		for _, entry := range loggedLines(t, logs, `"level":"ERROR"`) {
			if entry["row"] != nil || strings.Contains(fmt.Sprint(entry["msg"]), "outbox") {
				errors++
			}
		}
		if errors != 0 || strings.Contains(logs, "ARTIFACT_NOT_FOUND") {
			t.Fatalf("outbox error log count = %d, want zero and no ARTIFACT_NOT_FOUND:\n%s", errors, logs)
		}
		for _, notice := range r.notices.acceptedOn(ownerTopic) {
			switch notice.Message {
			case "catch-up on " + key, "phase-finished on " + key:
				text := strings.ToLower(notice.Payload)
				if strings.Contains(text, "approval") || strings.Contains(text, "missing spec") {
					t.Fatalf("a routine owner notice named the approval wait: %+v", notice)
				}
			default:
				t.Fatalf("the owner received an unexpected notice: %+v", notice)
			}
		}
		for _, write := range r.board.writes() {
			if write.Issue == key && write.Body != "" {
				t.Fatalf("the daemon posted a message on %s: %+v", key, write)
			}
		}
	}
	implementer := r.token(claim.RoleImplementer)
	assertNotLaunched := func() {
		t.Helper()
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == implementer {
				t.Fatal("the implementer launched without approval of both documents")
			}
		}
	}
	awaitWait := func(document string) queuedStart {
		t.Helper()
		var row queuedStart
		if !testwait.Holds(10*time.Second, poll, func() bool {
			assertNotLaunched()
			assertQuiet()
			row = start()
			return strings.Contains(row.reason, document+" approval")
		}) {
			t.Fatalf("implementation did not record a wait for %s approval: %+v\n%s", document, row, r.logs.String())
		}
		return row
	}
	waiting := awaitWait("spec")
	if until := time.Until(waiting.nextAt); waiting.attempts != 1 || until < 9*time.Minute || until > 11*time.Minute {
		t.Fatalf("missing spec: attempts=%d, retry in %s; want one attempt and its ten-minute safety retry", waiting.attempts, until)
	}
	for deadline := time.Now().Add(liveSettle); ; time.Sleep(poll) {
		var approvalRows, attempts int
		var rows []string
		if err := pool.QueryRow(ctx, `select
			count(*) filter (where kind in ('gate_seed', 'pending_basis_seed') or
				(kind = 'supervise' and payload->>'role' in ('implementer', 'merger'))),
			coalesce(sum(attempts), 0), array_agg(format('%s#%s attempts=%s', kind, id, attempts) order by id)
			from outbox where issue = $1`, key).Scan(&approvalRows, &attempts, &rows); err != nil {
			t.Fatal(err)
		}
		assertNotLaunched()
		assertQuiet()
		if current := start(); approvalRows != 1 || attempts != 1 || current != waiting {
			t.Fatalf("while the root had no spec: approval rows=%d, attempts=%d across %v, start=%+v; want only the unchanged approval start %+v", approvalRows, attempts, rows, current, waiting)
		}
		if !time.Now().Before(deadline) {
			t.Logf("no spec: one approval row and one attempt across %v; no outbox errors or approval-wait notices over %s; %s", rows, liveSettle, waiting.reason)
			break
		}
	}

	docs.writeDesign()
	docs.approve(noSpecSpec, 2)
	if row := awaitWait("Verification"); row.id != waiting.id {
		t.Fatalf("spec approval woke row %d, want the original start %d", row.id, waiting.id)
	}
	docs.approve(noSpecVerification, 3)
	if prompt := r.worker(claim.RoleImplementer).receive(); !strings.Contains(prompt.Message, "Make the change the issue asks for.") {
		t.Fatalf("the implementer did not receive the registered plan's task: %q", prompt.Message)
	}
	testwait.WithinPolling(t, 10*time.Second, poll, "the approved start to finish its outbox row", func() bool { return start().id == 0 })
	assertQuiet()

	const other = "OTHER-141"
	if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
		values ('gate_seed', $1, '{}', 0, now(), '', 'old-daemon', now() + interval '1 hour'),
		       ('gate_seed', $2, '{}', 0, now(), '', 'old-daemon', now() - interval '1 second')`, key, other); err != nil {
		t.Fatal(err)
	}
	expired, err := pool.Exec(ctx, `update outbox set lease_until = now() - interval '1 second'
		where issue = $1 and kind = 'gate_seed' and lease_token = 'old-daemon'`, key)
	if err != nil || expired.RowsAffected() != 1 {
		t.Fatalf("expire the old daemon's lease: changed %d rows, error %v; want one live row", expired.RowsAffected(), err)
	}
	testwait.WithinPolling(t, 10*time.Second, poll, "this project's sweep to retire the old gate_seed row", func() bool {
		var own, foreign int
		if err := pool.QueryRow(ctx, `select count(*) filter (where issue = $1), count(*) filter (where issue = $2)
			from outbox where kind = 'gate_seed'`, key, other).Scan(&own, &foreign); err != nil {
			t.Fatal(err)
		}
		if foreign != 1 {
			t.Fatalf("the sweep left %d rows of the other project, want one", foreign)
		}
		return own == 0
	})
	assertQuiet()
}

const (
	noSpecPlan         = "00000000-0000-4000-8000-000000000141"
	noSpecSpec         = "00000000-0000-4000-8000-000000000142"
	noSpecVerification = "00000000-0000-4000-8000-000000000143"
)

type noSpecRootDocuments struct {
	proof liveProof
	key   string
	URL   string
}

func newNoSpecRootDocuments(proof liveProof, key string) noSpecRootDocuments {
	const steps = "implementer tester"
	markdown := planOf("implementer", "tester")
	content := map[string]string{
		noSpecPlan:         markdown,
		noSpecSpec:         "# Spec\n\nMake the widget cache preserve the last successful read.\n",
		noSpecVerification: "# Verification\n\nCheck that a failed read leaves the last successful value in the cache.\n",
	}
	proof.board.approvals.showBody(noSpecPlan, fmt.Sprintf(`{"issue_key":%q,"slug":"plan-md","approval":{"state":"draft","latest_version":1}}`, key))
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		if artifact, ok := strings.CutPrefix(path, "/api/v1/artifacts/"); req.Method == http.MethodGet && ok {
			id, version, versionRead := strings.Cut(artifact, "/versions/")
			id, _, _ = strings.Cut(id, "/")
			text, known := content[id]
			if known && proof.board.approvals.body(id) == "" {
				answerRefusal(w, http.StatusNotFound, dispatch.ArtifactNotFound, "artifact not found")
				return
			}
			if known && versionRead && version == "1" {
				blocks := []any{}
				if id == noSpecPlan {
					blocks = []any{map[string]any{
						"id": "a", "type": "plan_task", "from": 0, "to": len(strings.TrimSuffix(text, "\n")),
						"attributes": []map[string]string{{"name": "steps", "value": steps}},
					}}
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{"number": 1, "markdown": text, "blocks": blocks}); err != nil && !clientGone(req, err) {
					proof.t.Errorf("write document %s: %v", id, err)
				}
				return
			}
		}
		proof.board.ServeHTTP(w, req)
	})))
	proof.t.Cleanup(server.Close)
	return noSpecRootDocuments{proof: proof, key: key, URL: server.URL}
}

func (d noSpecRootDocuments) writeDesign() {
	board := d.proof.board
	for id, slug := range map[string]string{noSpecSpec: "spec", noSpecVerification: "verification-md"} {
		board.approvals.showBody(id, fmt.Sprintf(`{"issue_key":%q,"slug":%q,"approval":{"state":"draft","latest_version":1}}`, d.key, slug))
		board.showReviews(id, `[]`)
	}
	board.mu.Lock()
	issue := board.issues[d.key]
	issue.primary, issue.verification = noSpecSpec, noSpecVerification
	board.issues[d.key] = issue
	board.mu.Unlock()
}

func (d noSpecRootDocuments) approve(artifact string, seq int64) {
	board := d.proof.board
	actor := map[string]any{"id": liveApprover, "kind": "user", "proven": true}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	board.approve(artifact, 1, 1)
	board.showReviews(artifact, fmt.Sprintf(`[{"state":"approved","version":1,"kind":"person","carries_version":null,"actor":{"kind":"user","id":%q,"proven":true},"created_at":%q}]`, liveApprover, at))
	board.sequence(d.key, "U", seq)
	d.proof.publishDispatch("notifications.dispatch.issue."+d.key+".artifact.approved", map[string]any{
		"issue_key": d.key, "project": d.proof.cfg.Project, "seq": seq, "type": "artifact.approved", "actor": actor,
		"created_at": at, "notify": true, "payload": map[string]any{"artifact_id": artifact, "version": 1,
			"actor": actor, "kind": "person", "carries_version": nil},
	})
}
