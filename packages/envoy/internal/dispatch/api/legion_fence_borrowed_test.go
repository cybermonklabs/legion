//go:build testhooks

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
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
	operations = append(operations,
		delegationOperation{name: "own conversation reply", method: http.MethodPost, path: prefix + "/messages/" + scene.conversation + suffix,
			kind: "message", event: "message.answered", body: map[string]any{"attempt": 1, "body": "The subject answers its conversation."}},
		delegationOperation{name: "own conversation follow-up", method: http.MethodPost, path: prefix + "/messages/" + scene.conversation + suffix + "?follow_up=true",
			kind: "message", event: "message.answered", body: map[string]any{"attempt": 1, "body": "The subject adds to its conversation."}})
	markdown, file, related := "/markdown/round-trip", "/markdown/file-round-trip", "/related"
	if prefix == "/api/v2" {
		markdown, file, related = "/markdown-round-trips", "/markdown-file-round-trips", "/related-searches"
	}
	result := resultBody("k1", "pass", headCommit, map[string]any{"observed": "The computation answers without recording."})
	delete(result, "role")
	return append(operations,
		delegationOperation{name: "markdown round trip", method: http.MethodPost, path: prefix + markdown,
			kind: "markdown", body: map[string]any{"markdown": "A **text** answer."}},
		delegationOperation{name: "file round trip", method: http.MethodPost, path: prefix + file,
			kind: "file", body: map[string]any{"file": "QSAgdGV4dC4K"}},
		delegationOperation{name: "related search", method: http.MethodPost, path: prefix + "/projects/ACME" + related,
			kind: "related", body: map[string]any{"title": "", "text": "", "keywords_only": true}},
		delegationOperation{name: "project delivery rank", method: http.MethodPost, path: prefix + "/projects/ACME/delivery-rank",
			kind: "rank", body: map[string]any{"returned": []string{}, "starting": []string{scene.issue}}},
		delegationOperation{name: "delivery rank order", method: http.MethodPost, path: prefix + "/delivery-rank",
			kind: "rank-order", body: map[string]any{"issues": []string{scene.issue}}},
		delegationOperation{name: "result dry run", method: http.MethodPost, path: prefix + "/issues/" + scene.issue + "/results/dry-run",
			kind: "dry-run", body: result})
}

func borrowedScene(t *testing.T, rig *delegationAPIRig, project projectFixture, operation string) delegationScene {
	t.Helper()
	scene := rig.scene(t, project)
	if operation == "result dry run" {
		uploadDocument(t, rig.handler, "/api/v1/issues/"+project.issue, "verification.md", twoChecks)
	}
	if operation == "project delivery rank" {
		storeRankOrder(t, rig.database, project.key, "board_rank_alone")
	}
	if operation == "own conversation follow-up" {
		first := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+scene.conversation+"/reply", map[string]any{
			"actor": model.Actor{Kind: "session", ID: rig.subject}, "attempt": 1, "body": "The subject's first answer.",
		})
		requireDelegationStatus(t, "the first answer before the follow-up", first, http.StatusCreated)
	}
	return scene
}

func borrowedOperationAnswer(t *testing.T, rig *delegationAPIRig, operation delegationOperation, response *httptest.ResponseRecorder) {
	t.Helper()
	if operation.event != "" {
		rig.requireRecordedOperation(t, operation, response)
		return
	}
	requireDelegationStatus(t, operation.name, response, http.StatusOK)
	switch operation.kind {
	case "markdown", "file":
		answer := decodeBody[markdownRoundTripResponse](t, response)
		want := "A **text** answer."
		if operation.kind == "file" {
			want = "A  text."
		}
		if strings.TrimSpace(answer.Markdown) != want {
			t.Fatalf("round trip = %q, want %q", answer.Markdown, want)
		}
	case "related":
		answer := decodeBody[struct {
			Outcome string `json:"outcome"`
		}](t, response)
		if answer.Outcome == "" {
			t.Fatalf("related computation has no outcome: %s", response.Body.String())
		}
	case "rank":
		issue := operation.body["starting"].([]string)[0]
		requireDeliveryRank(t, response, "ACME", []deliveryrank.BandEntries{{Band: "all", Returned: []string{}, Starting: []string{issue}}})
	case "rank-order":
		answer := requireDeliveryRankOrder(t, response)
		issue := operation.body["issues"].([]string)[0]
		if len(answer.Order) != 1 || answer.Order[0].Issue != issue {
			t.Fatalf("rank order = %+v, want only %s", answer.Order, issue)
		}
	case "dry-run":
		want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded with no role of the issue. The computation answers without recording."
		if answer := decodeBody[resultDryRun](t, response); answer.Line != want {
			t.Fatalf("dry run = %q, want %q", answer.Line, want)
		}
	default:
		t.Fatalf("no assertion for %s", operation.name)
	}
}

func borrowedRouteInventory(t *testing.T) {
	t.Helper()
	mounted, covered := map[string]bool{}, map[string]bool{}
	mux := http.NewServeMux()
	for _, route := range readOnlyTable() {
		if route.Method == http.MethodGet || !admitsDelegation(route.policy(), route.Method) {
			continue
		}
		name := route.Method + " " + route.Pattern
		mounted[name] = true
		t.Logf("admitted non-GET route: %s", name)
		mux.HandleFunc(name, func(w http.ResponseWriter, _ *http.Request) {
			covered[name] = true
			w.WriteHeader(http.StatusNoContent)
		})
	}
	id := "00000000-0000-0000-0000-000000000001"
	scene := delegationScene{
		projectFixture:  projectFixture{key: "ACME", issue: "ACME-1", document: id, comment: id},
		documentComment: id, mentioned: id, delivered: id, conversation: id,
	}
	for _, version := range []string{"v1", "v2"} {
		for _, operation := range borrowedOperations("/api/"+version, scene) {
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(operation.method, operation.path, nil))
			if response.Code != http.StatusNoContent {
				t.Errorf("case %s (%s %s) names no admitted route", operation.name, operation.method, operation.path)
			}
		}
	}
	for name := range mounted {
		if !covered[name] {
			t.Errorf("admitted route %s has no borrowed epoch case", name)
		}
	}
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
		t.Errorf("the subject's tie: database=%t memory=%t; want both %t", tied, remembered, want)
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

func borrowedComputationUnchanged(t *testing.T, rig *delegationAPIRig, before map[string]string, operation delegationOperation, key string) {
	t.Helper()
	mux := http.NewServeMux()
	routes := map[string]apiRoute{}
	for _, route := range rig.served.routes() {
		name := route.Method + " " + route.Pattern
		routes[name] = route
		mux.HandleFunc(name, func(http.ResponseWriter, *http.Request) {})
	}
	_, name := mux.Handler(httptest.NewRequest(operation.method, operation.path, nil))
	route, mounted := routes[name]
	if !mounted {
		t.Fatalf("no route serves %s %s", operation.method, operation.path)
	}
	if keyedMethod(route) {
		if count := delegationKeyCount(t, rig.database, key); count != 1 {
			t.Errorf("the admitted computation stored %d request keys for %q, want one", count, key)
		}
		before = maps.Clone(before)
		delete(before, "request_keys")
	}
	borrowedUnchanged(t, rig, before, true)
}

func TestABorrowedTokensWriteIsTheDaemons(t *testing.T) {
	t.Parallel()
	borrowedRouteInventory(t)
	t.Log("The spent DPoP proof (dpop_proofs) is the only difference excluded from refused-request snapshots.")
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			for index, template := range borrowedOperations("/api/"+version, delegationScene{}) {
				t.Run(template.name, func(t *testing.T) {
					t.Parallel()
					t.Run("matching epoch", func(t *testing.T) {
						rig := newDelegationAPIRig(t)
						project := seedProject(t, rig.brokerTokenRig, "ACME", "Borrowed route admission")
						scene := borrowedScene(t, rig, project, template.name)
						operation := borrowedOperations("/api/"+version, scene)[index]
						borrowedRaise(t, rig, version, 2)
						borrowedTie(t, rig, false)
						before := borrowedSnapshot(t, rig)
						response := rig.serve(borrowedRequest(t, rig, operation, "ACME/2", "borrowed-matching"))
						borrowedOperationAnswer(t, rig, operation, response)
						borrowedTie(t, rig, true)
						if operation.event == "" {
							borrowedComputationUnchanged(t, rig, before, operation, "borrowed-matching")
						}
					})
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
							borrowedUnchanged(t, rig, before, false)
							borrowedTie(t, rig, false)
							requireFenceRefusal(t, operation.name, response, http.StatusConflict, row.code, "")
						})
					}
					t.Run("at the fence after refusal", func(t *testing.T) {
						response := rig.serve(borrowedRequest(t, rig, operation, "ACME/2", "borrowed-refused-below"))
						borrowedOperationAnswer(t, rig, operation, response)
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
						before := borrowedSnapshot(t, rig)
						response := rig.serve(request)
						if operation.event == "" {
							borrowedOperationAnswer(t, rig, operation, response)
							borrowedComputationUnchanged(t, rig, before, operation, "ordinary-session")
						} else {
							status := http.StatusCreated
							if operation.kind == "resolution" {
								status = http.StatusOK
							}
							requireDelegationStatus(t, operation.name, response, status)
							var actor, act string
							if err := rig.database.Pool.QueryRow(t.Context(), `select actor->>'id', coalesce(actor->'act'->>'session', '') from events where type = $1 order by id desc limit 1`, operation.event).Scan(&actor, &act); err != nil {
								t.Fatal(err)
							}
							if actor != rig.subject || act == "legion-daemon:ACME" {
								t.Fatalf("ordinary stored actor=%q act=%q; want the subject without delegated act", actor, act)
							}
						}
						borrowedTie(t, rig, true)
					})
					t.Run("fence zero without a header", func(t *testing.T) {
						seedExec(t, rig.database, "restore the fence to zero", `delete from legion_fences where project_key = 'ACME'`)
						fresh := delegationSecondSubject(t, rig, "fresh-zero-subject", ciphertest.DelegationAccount)
						scene := borrowedScene(t, fresh, project, template.name)
						operation := borrowedOperations("/api/"+version, scene)[index]
						borrowedTie(t, fresh, false)
						before := borrowedSnapshot(t, fresh)
						borrowedOperationAnswer(t, fresh, operation, fresh.serve(borrowedRequest(t, fresh, operation, "", "unfenced-borrowed")))
						if operation.event == "" {
							borrowedComputationUnchanged(t, fresh, before, operation, "unfenced-borrowed")
						}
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
		for _, gate := range []string{"the raise gate", "an outer permission layer"} {
			t.Run(version+"/"+gate, func(t *testing.T) {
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
				path := "/api/" + version + "/projects/ACME/legion/fence"
				request := borrowedRequest(t, rig, delegationOperation{method: http.MethodPut, path: path, body: map[string]any{"epoch": 3}}, "", "borrowed-raise")
				response := httptest.NewRecorder()
				if gate == "an outer permission layer" {
					rig.handler.ServeHTTP(response, request)
					requireDelegationRefusal(t, "a borrowed token's raise", response)
				} else {
					found := false
					for _, route := range rig.served.routes() {
						if route.Method != http.MethodPut || route.Pattern != "/api/"+version+"/projects/{key}/legion/fence" {
							continue
						}
						found = true
						route.DelegationRead = true
						mux := http.NewServeMux()
						mux.HandleFunc(route.Method+" "+route.Pattern, rig.served.routeHandler(route))
						mux.ServeHTTP(response, request)
						break
					}
					if !found {
						t.Fatal("the server mounts no raise route")
					}
					requireFenceRefusal(t, "a borrowed token admitted by the outer delegation layer", response, http.StatusForbidden, "FENCE_WRITER", "")
				}
				after, err := legion.ReadFence(t.Context(), rig.database.Pool, "ACME")
				if err != nil || !reflect.DeepEqual(before, after) {
					t.Fatalf("borrowed raise changed the fence: before=%+v after=%+v error=%v", before, after, err)
				}
				borrowedUnchanged(t, rig, state, false)
				borrowedTie(t, rig, false)
			})
		}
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
				if point == "before the tie commits" {
					retry := rig.serve(borrowedRequest(t, rig, operation, "ACME/3", "borrowed-race"))
					borrowedOperationAnswer(t, rig, operation, retry)
					borrowedTie(t, rig, true)
				}
			})
		}
	}
}

func TestABorrowedTokenRevokedWhileTheSessionsRecordWaits(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		for _, change := range []string{"revoked", "authority narrowed", "unchanged"} {
			t.Run(version+"/"+change, func(t *testing.T) {
				t.Parallel()
				rig := newDelegationAPIRig(t)
				project := seedProject(t, rig.brokerTokenRig, "ACME", "Borrowed token rechecked")
				scene := rig.scene(t, project)
				operation := delegationOperations("/api/"+version, scene)[0]
				borrowedRaise(t, rig, version, 2)
				const narrowerPerson = "borrowed-narrowed@example.com"
				seedExec(t, rig.database, "a person with no project access", `insert into people (email, member_kind) values ($1, 'restricted')`, narrowerPerson)
				fake := clocktest.New(time.Now())
				fixture := rig.brokerFixture.Broker
				var narrow atomic.Bool
				var introspections atomic.Int64
				proxy := standInProxy(t, fixture.URL)
				proxy.ModifyResponse = func(response *http.Response) error {
					if response.Request.URL.Path != ciphertoken.IntrospectPath {
						return nil
					}
					introspections.Add(1)
					if !narrow.Load() {
						return nil
					}
					var answer map[string]any
					err := json.NewDecoder(response.Body).Decode(&answer)
					_ = response.Body.Close()
					if err != nil {
						return err
					}
					answer["person"] = narrowerPerson
					body, err := json.Marshal(answer)
					if err != nil {
						return err
					}
					response.Body = io.NopCloser(bytes.NewReader(body))
					response.ContentLength = -1
					response.Header.Del("Content-Length")
					return nil
				}
				broker := httptest.NewServer(proxy)
				testcleanup.Add(t, broker.Close)
				verifier, err := ciphertoken.New(ciphertoken.Options{
					BrokerURL: broker.URL,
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
				answered := sentThrough(rig.handler, borrowedRequest(t, rig, operation, "ACME/2", "borrowed-rechecked"))
				borrowedWaitForLock(t, rig, hold, holder, answered)
				switch change {
				case "revoked":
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
				case "authority narrowed":
					narrow.Store(true)
				}
				fake.Set(fake.Now().Add(9 * time.Second))
				if err := hold.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				response := testwait.Receive(t, "the rechecked borrowed write", answered)
				if count := introspections.Load(); count != 2 {
					t.Errorf("the ownership wait cost %d introspections, want the initial answer and its refresh", count)
				}
				if change != "unchanged" {
					borrowedUnchanged(t, rig, before, true)
				}
				borrowedTie(t, rig, true)
				t.Log("The separate association transaction committed before the refreshed broker answer; its SQL row and process record remain.")
				switch change {
				case "revoked":
					requireFenceRefusal(t, "the token revoked during its tie", response, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "")
				case "authority narrowed":
					requireFenceRefusal(t, "authority narrowed during its tie", response, http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION", "")
				case "unchanged":
					borrowedOperationAnswer(t, rig, operation, response)
				}
			})
		}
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
