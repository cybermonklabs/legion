//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func init() {
	registerEngineContractCase("evidence-wait-order", func(t *testing.T) { testPublishedEvidenceWaits(t, false) })
	registerEngineContractCase("evidence-wait-order-test-first", func(t *testing.T) { testPublishedEvidenceWaits(t, true) })
}

func testPublishedEvidenceWaits(t *testing.T, testFirst bool) {
	r := startEngineContract(t)
	d := r.startDispatch()
	const project = "LEGION"
	const repo = "example/project"
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	code, body := dispatchAnswerWith(t, d.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": "Evidence wait proof"}, signedInAsThePerson)
	if code != http.StatusCreated {
		t.Fatalf("create proof project: HTTP %d: %s", code, body)
	}
	architect := r.token("architect", project)
	session := r.caller(architect).Session
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	db, err := pgx.Connect(ctx, d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	pool := isolatedOutboxPool(t)
	stream, err := r.nats.js.Stream(ctx, engineFeedStream)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		kind   string
		number int64
	}{
		{"review.ready_changed", 31},
		{"evidence.standing_changed", 32},
		{"session.fact_recorded", 33},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			code, body := dispatchAnswerWith(t, d.base, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": tc.kind, "labels": []string{"legion"}}, signedInAsThePerson)
			var issue struct{ Key string }
			if code != http.StatusCreated || json.Unmarshal(body, &issue) != nil || issue.Key == "" {
				t.Fatalf("create evidence issue: HTTP %d: %s", code, body)
			}
			key := issue.Key
			path := "/api/v2/issues/" + key
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.Exec(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`with live as (update issues set mode='a2',status='in_progress' where key=$1),
				work as (insert into work_records(issue_key) values ($1)),
				task as (insert into work_tasks(issue_key,task_id) values ($1,'build'))
				insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue) values ($2,$3,$1,'build',$1)`, key, repo, tc.number)
			exec(`insert into pull_request_heads(repo,number,head_sha,head_ref,base_ref,state,issue_key,checked_at,event_at)
				values ($1,$2,$3,'work','main','open',$4,clock_timestamp(),clock_timestamp())`, repo, tc.number, head, key)
			send := func(method, route string, body any) []byte {
				t.Helper()
				code, wire := dispatchAnswerWith(t, d.base, method, path+route, body, architect)
				if code != http.StatusOK {
					t.Fatalf("%s %s returned HTTP %d: %s", method, route, code, wire)
				}
				return wire
			}
			send(http.MethodPut, "/claim", map[string]any{
				"actor": map[string]string{"kind": "session", "id": session, "title": "Architect"},
			})
			var revision, runEpoch, modeEpoch int64
			if err := db.QueryRow(ctx, `select last_seq,run_epoch,mode_epoch from issues where key=$1`, key).
				Scan(&revision, &runEpoch, &modeEpoch); err != nil {
				t.Fatal(err)
			}
			subject := "notifications.dispatch.engine." + project + "." + key + "." + tc.kind
			consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
				FilterSubject: subject, AckPolicy: jetstream.AckExplicitPolicy,
			})
			if err != nil {
				t.Fatal(err)
			}
			receive := func(id, state string) {
				t.Helper()
				msg, err := consumer.Next(jetstream.FetchMaxWait(45 * time.Second))
				if err != nil {
					t.Fatalf("receive Dispatch's %s on %s: %v", state, subject, err)
				}
				event, err := applyEngineFeedEvent(ctx, pool, project, msg.Data())
				if err != nil {
					t.Fatal(err)
				}
				var gotID, gotState string
				switch fact := event.Value.(type) {
				case *engineevent.ReviewReadyChangedEngine:
					gotID, gotState = fact.Payload.RoundID, fact.Payload.State
				case *engineevent.EvidenceStandingChangedEngine:
					gotID, gotState = fact.Payload.EvidenceID, fact.Payload.Standing
				case *engineevent.SessionFactRecordedEngine:
					if fact.Payload.RequestID != nil {
						gotID, gotState = *fact.Payload.RequestID, fact.Payload.State
					}
				}
				if event.Type != tc.kind || event.IssueKey != key || gotID != id || gotState != state {
					t.Fatalf("Dispatch published %s for %s: %q is %q; want %s for %s: %q is %q", event.Type, event.IssueKey, gotID, gotState, tc.kind, key, id, state)
				}
				if err := msg.Ack(); err != nil {
					t.Fatal(err)
				}
				t.Logf("Dispatch published %s for %s: %s is %s", tc.kind, key, id, state)
			}

			var id, state string
			var produce func()
			requestSession := func(role string) string {
				t.Helper()
				action, err := json.Marshal(engineevent.EngineSessionRequestAction{ActionID: uuid.NewString(), Kind: "session_request",
					TaskID: "build", Role: role, Brief: "Check the bound head", Checkout: engineevent.EngineCheckout{Repo: repo, Ref: "work", Commit: new(head)}, Inputs: []string{}})
				if err != nil {
					t.Fatal(err)
				}
				wire := send(http.MethodPost, "/work-record/decisions", engineevent.EngineWorkDecisionRequest{
					RequestID: uuid.NewString(), RunEpoch: runEpoch, ModeEpoch: modeEpoch, ExpectedRevision: revision,
					AuthorityEpoch: new(int64(1)), ObligationIDs: []string{}, Defer: []engineevent.EngineObligationDeferral{},
					Actions: []json.RawMessage{action},
				})
				var answer engineevent.EngineHTTPAnswer
				if err := json.Unmarshal(wire, &answer); err != nil || answer.Answer != "committed" {
					t.Fatalf("request the %s session: %s (%v)", role, wire, err)
				}
				var result engineevent.EngineRequestWorkDecisionResult
				if err := json.Unmarshal(answer.Result, &result); err != nil ||
					len(result.Actions) != 1 || result.Actions[0].RequestID == nil {
					t.Fatalf("read the %s request ID: %s (%v)", role, answer.Result, err)
				}
				revision = answer.CurrentRevision
				return *result.Actions[0].RequestID
			}
			predicate := record.WaitPredicate{Type: tc.kind}
			switch tc.kind {
			case "review.ready_changed":
				id, state = uuid.NewString(), "ready"
				heads := []engineevent.EnginePullRequestHead{{Repo: repo, Number: tc.number, Head: head}}
				exec(`insert into work_review_rounds(round_id,issue_key,task_id,run_epoch,mode_epoch,pull_requests,state)
					values ($1,$2,'build',$3,$4,$5,'pending')`, id, key, runEpoch, modeEpoch, heads)
				produce = func() { requestSession("reviewer") }
			case "evidence.standing_changed":
				wire := send(http.MethodPost, "/acceptances", engineevent.EngineAcceptanceRequest{RequestID: uuid.NewString(),
					RunEpoch: runEpoch, ModeEpoch: modeEpoch, ExpectedRevision: revision, AuthorityEpoch: new(int64(1)),
					TaskID: "build", WorkRound: 1, AcceptedCommit: head})
				var answer engineevent.EngineHTTPAnswer
				var receipt engineevent.EngineRequestAcceptanceResult
				if err := json.Unmarshal(wire, &answer); err != nil || answer.Answer != "committed" {
					t.Fatalf("record acceptance: %s (%v)", wire, err)
				}
				if err := json.Unmarshal(answer.Result, &receipt); err != nil ||
					receipt.EvidenceID == nil || *receipt.EvidenceID == "" || receipt.Standing != "holds" {
					t.Fatalf("read acceptance receipt: %s (%v)", answer.Result, err)
				}
				id, state = *receipt.EvidenceID, "unread"
				receive(id, "holds")
				produce = func() {
					exec(`update pull_request_heads set state='closed',event_at=clock_timestamp() where repo=$1 and number=$2`, repo, tc.number)
				}
			case "session.fact_recorded":
				id, state = requestSession("merger"), "running"
				merger := r.caller(r.token("worker", project)).Session
				daemon := r.token("daemon", project)
				attempt := uuid.NewString()
				publish := func(state string) {
					t.Helper()
					fact := engineevent.EngineSessionFactRequest{RequestID: uuid.NewString(), RunEpoch: runEpoch,
						ModeEpoch: modeEpoch, ExpectedRevision: revision, AuthorityEpoch: json.RawMessage("null"),
						SessionAttempt: attempt, RequestIDOfSession: &id, Role: "merger",
						State: state, Cause: state, SessionID: &merger}
					if state == "running" {
						fact.AgentKey = new("fresh:" + attempt)
					}
					code, wire := dispatchAnswerWith(t, d.base, http.MethodPost, path+"/session-facts", fact, daemon)
					var answer engineevent.EngineHTTPAnswer
					if code != http.StatusOK || json.Unmarshal(wire, &answer) != nil || answer.Answer != "committed" {
						t.Fatalf("record merger's %s fact: HTTP %d: %s", state, code, wire)
					}
					if state == "running" {
						var bound bool
						err := db.QueryRow(ctx, `select proves_running from issue_session_facts
							where issue_key = $1 and fact_id = $2`, key, fact.RequestID).Scan(&bound)
						if err != nil || !bound {
							t.Fatalf("Dispatch did not bind the running receipt to the work request: %v, %v", bound, err)
						}
					}
					revision = answer.CurrentRevision
				}
				publish("starting")
				receive(id, "starting")
				produce = func() { publish(state) }
			}
			if tc.kind == "session.fact_recorded" {
				predicate.RequestID, predicate.State = id, state
			} else {
				predicate.ID = id
			}

			at := time.Now().UTC()
			attempt := record.SessionAttempt{ID: uuid.NewString(), Issue: key, Revision: revision, Role: "architect",
				Claim: "fixture-" + key, RunEpoch: runEpoch, ModeEpoch: modeEpoch, IntentAt: at}
			wanted := record.EngineWaitKey{AttemptID: attempt.ID, WaitID: "evidence-wait"}
			wait := record.EngineWait{ID: wanted.WaitID, Issue: key, SessionID: session, WaitingOn: tc.kind, DeclaredAt: at,
				Deadline: at.Add(time.Hour), EndsOn: []record.WaitPredicate{predicate}}
			transact := func(fn func(pgx.Tx) error) {
				t.Helper()
				if err := store.Transact(ctx, pool, func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
					t.Fatal(err)
				}
			}
			transact(func(tx pgx.Tx) error {
				if _, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: key, Project: project, Revision: revision,
					Status: "in_progress", Mode: "a2", RunEpoch: runEpoch, ModeEpoch: modeEpoch}); err != nil {
					return err
				}
				if _, _, err := record.WantSessionAttempt(ctx, tx, attempt); err != nil {
					return err
				}
				if _, _, err := record.StartSessionAttempt(ctx, tx, attempt.ID, 1, session); err != nil {
					return err
				}
				_, _, err := record.RunSessionAttempt(ctx, tx, attempt.ID, 1, session, at)
				return err
			})
			declare := func() {
				transact(func(tx pgx.Tx) error {
					stored, accepted, err := record.DeclareEngineWait(ctx, tx, attempt.Claim, wait)
					if err != nil || !accepted || stored.State != "open" {
						t.Fatalf("declare wait: %+v, accepted %t, error %v", stored, accepted, err)
					}
					return record.MarkEngineWaitFact(ctx, tx, wanted, at)
				})
			}
			check := func() (ready []record.EngineWaitKey) {
				transact(func(tx pgx.Tx) error {
					var err error
					ready, err = record.ReadyEngineWaits(ctx, tx, at)
					return err
				})
				return ready
			}
			if !testFirst {
				declare()
			}
			ready := check()
			if len(ready) != 0 {
				t.Fatalf("wait was ready before the new Dispatch event: %v", ready)
			}
			produce()
			receive(id, state)
			if testFirst {
				declare()
			}
			ready = check()
			if len(ready) != 1 || ready[0] != wanted {
				t.Fatalf("published %s did not wake the registered wait: got %v, want %v", tc.kind, ready, wanted)
			}
			transact(func(tx pgx.Tx) error {
				woken, err := record.ResolveEngineWait(ctx, tx, attempt.ID, wanted.WaitID, at)
				if err != nil || !woken {
					t.Fatalf("resolve matching wait: woken %t, error %v", woken, err)
				}
				saved, found, err := record.ReadSessionAttempt(ctx, tx, attempt.ID)
				if err != nil || !found || saved.State != record.SessionWanted || saved.SessionID != session {
					t.Fatalf("the registered attempt is not wanted in its own session after waking: %+v, found %t, error %v", saved, found, err)
				}
				return nil
			})
		})
	}
}
