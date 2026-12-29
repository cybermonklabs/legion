//go:build testhooks

package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func borrowedOperations(prefix string, scene delegationScene) []delegationOperation {
	operations := delegationOperations(prefix, scene)
	suffix := "/reply"
	if prefix == "/api/v2" {
		suffix = "/replies"
	}
	return append(operations,
		delegationOperation{name: "own conversation reply", method: http.MethodPost, path: prefix + "/messages/" + scene.conversation + suffix,
			kind: "message", event: "message.answered", body: map[string]any{"attempt": 1, "body": "The subject answers its conversation."}},
		delegationOperation{name: "own conversation follow-up", method: http.MethodPost, path: prefix + "/messages/" + scene.conversation + suffix + "?follow_up=true",
			kind: "message", event: "message.answered", body: map[string]any{"attempt": 1, "body": "The subject adds to its conversation."}})
}

func borrowedScene(t *testing.T, rig *delegationAPIRig, project projectFixture, operation string) delegationScene {
	t.Helper()
	scene := rig.scene(t, project)
	if operation == "own conversation follow-up" {
		first := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+scene.conversation+"/reply", map[string]any{
			"actor": model.Actor{Kind: "session", ID: rig.subject}, "attempt": 1, "body": "The subject's first answer.",
		})
		requireDelegationStatus(t, "the first answer before the follow-up", first, http.StatusCreated)
	}
	return scene
}

func borrowedRequest(t *testing.T, rig *delegationAPIRig, operation delegationOperation, epoch, key string) *http.Request {
	t.Helper()
	request := rig.caller.presenting(t, operation.method, operation.path, rig.token, operation.body)
	if epoch != "" {
		request.Header.Set(contracts.LegionEpochHeader, epoch)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

func borrowedRaise(t *testing.T, rig *delegationAPIRig, version string, epoch int64) {
	t.Helper()
	request := rig.caller.presenting(t, http.MethodPut, "/api/"+version+"/projects/ACME/legion/fence",
		rig.brokerFixture.Daemon.AccessToken, map[string]any{"epoch": epoch})
	requireFenceAnswer(t, "the daemon's raise", rig.serve(request), "ACME", epoch)
}

func borrowedTie(t *testing.T, rig *delegationAPIRig, want bool) {
	t.Helper()
	var tied bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from session_owners where session_id = $1 and login = $2)`, rig.subject, rig.person).Scan(&tied); err != nil {
		t.Fatal(err)
	}
	rig.served.sessionRecords.mu.Lock()
	element := rig.served.sessionRecords.items[rig.subject]
	remembered := element != nil && element.Value.(*sessionRecord).person == rig.person
	rig.served.sessionRecords.mu.Unlock()
	if tied != want || remembered != want {
		t.Fatalf("the subject's tie: database=%t memory=%t; want both %t", tied, remembered, want)
	}
}

func borrowedSnapshot(t *testing.T, rig *delegationAPIRig) map[string]string {
	t.Helper()
	settlePendingDocuments(t, rig.database, rig.served)
	awaitBackgroundWrites(t, rig.served)
	state := databaseFingerprint(t, rig.database)
	delete(state, "dpop_proofs")
	return state
}

func borrowedUnchanged(t *testing.T, rig *delegationAPIRig, before map[string]string, tieMayStay bool) {
	t.Helper()
	after := borrowedSnapshot(t, rig)
	if tieMayStay {
		before = maps.Clone(before)
		delete(before, "session_owners")
		delete(after, "session_owners")
	}
	for table, prior := range before {
		if after[table] != prior {
			t.Errorf("the refused write changed %s: before=%s after=%s", table, prior, after[table])
		}
	}
}

func TestABorrowedTokensWriteIsTheDaemons(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			for index, template := range borrowedOperations("/api/"+version, delegationScene{}) {
				t.Run(template.name, func(t *testing.T) {
					rig := newDelegationAPIRig(t)
					project := seedProject(t, rig.brokerTokenRig, "ACME", "Borrowed token fence")
					scene := borrowedScene(t, rig, project, template.name)
					operation := borrowedOperations("/api/"+version, scene)[index]
					t.Logf("operation: %s", operation.name)
					borrowedTie(t, rig, false)
					borrowedRaise(t, rig, version, 2)
					for _, row := range []struct{ name, epoch, code string }{
						{"below", "ACME/1", contracts.StaleEpochCode},
						{"missing", "", contracts.StaleEpochCode},
						{"above", "ACME/3", contracts.EpochNotRaisedCode},
					} {
						t.Run(row.name, func(t *testing.T) {
							borrowedTie(t, rig, false)
							before := borrowedSnapshot(t, rig)
							response := rig.serve(borrowedRequest(t, rig, operation, row.epoch, "borrowed-refused-"+row.name))
							requireFenceRefusal(t, operation.name, response, http.StatusConflict, row.code, "")
							borrowedUnchanged(t, rig, before, false)
							borrowedTie(t, rig, false)
						})
					}
					t.Run("at the fence after refusal", func(t *testing.T) {
						response := rig.serve(borrowedRequest(t, rig, operation, "ACME/2", "borrowed-refused-below"))
						rig.requireRecordedOperation(t, operation, response)
						borrowedTie(t, rig, true)
					})
					t.Run("the session's own token", func(t *testing.T) {
						rig := newDelegationAPIRig(t)
						project := seedProject(t, rig.brokerTokenRig, "ACME", "Ordinary session under a fence")
						borrowedRaise(t, rig, version, 2)
						ordinary, caller := delegationOrdinarySubjectToken(t, rig)
						scene := borrowedScene(t, rig, project, template.name)
						borrowedTie(t, rig, false)
						operation := borrowedOperations("/api/"+version, scene)[index]
						request := caller.presenting(t, operation.method, operation.path, ordinary, operation.body)
						request.Header.Set(contracts.IdempotencyKeyHeader, "ordinary-session")
						response := rig.serve(request)
						status := http.StatusCreated
						if operation.kind == "resolution" {
							status = http.StatusOK
						}
						requireDelegationStatus(t, operation.name, response, status)
						var actor string
						var act string
						if err := rig.database.Pool.QueryRow(t.Context(), `select actor->>'id', coalesce(actor->'act'->>'session', '') from events where type = $1 order by id desc limit 1`, operation.event).Scan(&actor, &act); err != nil {
							t.Fatal(err)
						}
						if actor != rig.subject || act == "legion-daemon:ACME" {
							t.Fatalf("ordinary stored actor=%q act=%q; want the subject without delegated act", actor, act)
						}
						borrowedTie(t, rig, true)
					})
					t.Run("fence zero without a header", func(t *testing.T) {
						seedExec(t, rig.database, "restore the fence to zero", `delete from legion_fences where project_key = 'ACME'`)
						fresh := delegationSecondSubject(t, rig, "fresh-zero-subject", ciphertest.DelegationAccount)
						scene := borrowedScene(t, fresh, project, template.name)
						operation := borrowedOperations("/api/"+version, scene)[index]
						borrowedTie(t, fresh, false)
						fresh.requireRecordedOperation(t, operation, fresh.serve(borrowedRequest(t, fresh, operation, "", "unfenced-borrowed")))
						borrowedTie(t, fresh, true)
					})
				})
			}
		})
	}
}

func TestABorrowedTokenRaisesNoFence(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newDelegationAPIRig(t)
			seedProject(t, rig.brokerTokenRig, "ACME", "Borrowed raise refused")
			borrowedRaise(t, rig, version, 2)
			before, err := legion.ReadFence(t.Context(), rig.database.Pool, "ACME")
			if err != nil {
				t.Fatal(err)
			}
			borrowedTie(t, rig, false)
			state := borrowedSnapshot(t, rig)
			response := rig.send(t, http.MethodPut, "/api/"+version+"/projects/ACME/legion/fence", map[string]any{"epoch": 3}, "borrowed-raise")
			requireDelegationRefusal(t, "a borrowed token's raise", response)
			after, err := legion.ReadFence(t.Context(), rig.database.Pool, "ACME")
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("borrowed raise changed the fence: before=%+v after=%+v error=%v", before, after, err)
			}
			borrowedUnchanged(t, rig, state, false)
			borrowedTie(t, rig, false)
		})
	}
}

func TestABorrowedWriteRefusedOutsideTheFenceLeavesNoTie(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		for _, gate := range []string{"scope", "project"} {
			t.Run(version+"/"+gate, func(t *testing.T) {
				t.Parallel()
				rig := newDelegationAPIRig(t)
				seedProject(t, rig.brokerTokenRig, "ACME", "Borrowed outer refusal")
				other := seedProject(t, rig.brokerTokenRig, "OTHER", "Outside the borrowed project")
				borrowedRaise(t, rig, version, 2)
				operation := delegationOperation{method: http.MethodPost, path: "/api/" + version + "/issues",
					body: map[string]any{"project": "ACME", "title": "A borrowed token cannot create an issue"}}
				if gate == "project" {
					operation.path = "/api/" + version + "/issues/" + other.issue + "/comments"
					operation.body = map[string]any{"body": "Outside the delegated project."}
				}
				borrowedTie(t, rig, false)
				before := borrowedSnapshot(t, rig)
				response := rig.serve(borrowedRequest(t, rig, operation, "ACME/2", "borrowed-outer"))
				requireDelegationRefusal(t, gate+" refusal", response)
				borrowedUnchanged(t, rig, before, false)
				borrowedTie(t, rig, false)
			})
		}
	}
}

func TestAStaleBorrowedWriteNamesItsCaller(t *testing.T) {
	// Not parallel: captureLog changes the process's log outputs.
	rig := newDelegationAPIRig(t)
	project := seedProject(t, rig.brokerTokenRig, "ACME", "Borrowed refusal access log")
	borrowedRaise(t, rig, "v1", 2)
	operation := delegationOperations("/api/v1", delegationScene{projectFixture: project})[0]
	logged := captureLog(t)
	response := rig.serve(borrowedRequest(t, rig, operation, "ACME/1", "borrowed-logged"))
	requireFenceRefusal(t, "the stale borrowed write", response, http.StatusConflict, contracts.StaleEpochCode, "")
	lines := accessLines(t, logged)
	if len(lines) != 1 {
		t.Fatalf("one stale write logged %d access lines: %s", len(lines), logged.String())
	}
	carries(t, lines[0], "caller_kind=session", "caller="+rig.subject, "credential=broker-token:"+rig.person, "status=409")
}

func TestARaiseOvertakesABorrowedTokensWrite(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		for _, point := range []string{"before the tie commits", "after the tie commits"} {
			t.Run(version+"/"+point, func(t *testing.T) {
				t.Parallel()
				rig := newDelegationAPIRig(t)
				project := seedProject(t, rig.brokerTokenRig, "ACME", "Borrowed commit race")
				scene := rig.scene(t, project)
				operation := delegationOperations("/api/"+version, scene)[0]
				borrowedRaise(t, rig, version, 2)
				borrowedTie(t, rig, false)
				before := borrowedSnapshot(t, rig)
				delete(before, "legion_fences")
				check, gate := &fenceBarrier{}, &fenceBarrier{}
				rig.served.afterFenceCheck = check.pass
				hold, err := rig.database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
				var holder uint32
				if err := hold.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
					t.Fatal(err)
				}
				if err := rig.deps.Events.LockOwners(t.Context(), hold, model.Event{IssueKey: &project.issue}); err != nil {
					t.Fatal(err)
				}
				var tieReached <-chan struct{}
				var releaseTie func()
				if point == "after the tie commits" {
					tieReached, releaseTie = gate.arm(t)
					rig.served.afterFenceGate = gate.pass
				}
				reached, release := check.arm(t)
				answered := sentThrough(rig.handler, borrowedRequest(t, rig, operation, "ACME/2", "borrowed-race"))
				testwait.Receive(t, "the borrowed write's first fence check", reached)
				if point == "before the tie commits" {
					borrowedRaise(t, rig, version, 3)
					release()
				} else {
					release()
					testwait.Receive(t, "the tie's fenced transaction", tieReached)
					releaseTie()
					borrowedWaitForLock(t, rig, hold, holder, answered)
					borrowedTie(t, rig, true)
					borrowedRaise(t, rig, version, 3)
				}
				if err := hold.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				response := testwait.Receive(t, "the borrowed write", answered)
				requireFenceRefusal(t, point, response, http.StatusConflict, contracts.StaleEpochCode, "")
				borrowedUnchanged(t, rig, before, point == "after the tie commits")
				borrowedTie(t, rig, point == "after the tie commits")
			})
		}
	}
}

func TestABorrowedTokenRevokedWhileTheSessionsRecordWaits(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newDelegationAPIRig(t)
			project := seedProject(t, rig.brokerTokenRig, "ACME", "Borrowed token revoked")
			scene := rig.scene(t, project)
			operation := delegationOperations("/api/"+version, scene)[0]
			borrowedRaise(t, rig, version, 2)
			fake := clocktest.New(time.Now())
			fixture := rig.brokerFixture.Broker
			verifier, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: fixture.URL,
				Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, fixture.UIToken)),
				Origins:   []string{testServerURL}, Replay: dpopreplay.NewDPoPProofs(rig.database.Pool), Address: auth.ForwardedAddress,
				ServesDelegation: true, Now: fake.Now,
			})
			if err != nil {
				t.Fatal(err)
			}
			rig.served.deps.BrokerTokens = verifier
			borrowedTie(t, rig, false)
			before := borrowedSnapshot(t, rig)
			hold, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
			var holder uint32
			if err := hold.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
				t.Fatal(err)
			}
			if _, err := hold.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext($1), hashtext($2::text))`,
				accessrule.SessionOwnerLock, rig.person); err != nil {
				t.Fatal(err)
			}
			answered := sentThrough(rig.handler, borrowedRequest(t, rig, operation, "ACME/2", "borrowed-revoked"))
			borrowedWaitForLock(t, rig, hold, holder, answered)
			form := url.Values{"token": {rig.token}, "client_id": {ciphertoken.ExchangeClientID}}
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fixture.URL+"/v1/oauth/revoke", strings.NewReader(form.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+fixture.UIToken)
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			revoked, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			_ = revoked.Body.Close()
			if revoked.StatusCode != http.StatusOK {
				t.Fatalf("revoke the borrowed token: status=%d; want 200", revoked.StatusCode)
			}
			if fixture.Introspect(t, rig.token).Active {
				t.Fatal("the revoked token remains active at the broker")
			}
			fake.Set(fake.Now().Add(9 * time.Second))
			if err := hold.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "the revoked borrowed write", answered)
			requireFenceRefusal(t, "the token revoked during its tie", response, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "")
			borrowedUnchanged(t, rig, before, true)
		})
	}
}

func borrowedWaitForLock(t *testing.T, rig *delegationAPIRig, hold pgx.Tx, holder uint32, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the borrowed request to wait on the held lock", "the borrowed write", answered, func() (bool, bool) {
		var waits bool
		err := hold.QueryRow(t.Context(), `select exists (
			select from pg_locks where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))
		)`, holder).Scan(&waits)
		return waits, err == nil && waits
	})
}
