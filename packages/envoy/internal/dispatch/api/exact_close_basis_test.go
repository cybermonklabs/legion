package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const guardedMarkedStatus = "done_with_exact_basis"

func fileExactCloseBasisIssue(t *testing.T, handler http.Handler, project, title string) model.Issue {
	t.Helper()
	const spec = "# Spec\n\n:::requirement{#release}\nShip together.\n:::\n"
	issue := createdIssue(t, title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "force": true,
	}, "alice"))
	verification := uploadFormDocument(t, handler, issue.Key, "verification.md", "# Verification\n\nRead the release.\n")
	for _, document := range []string{issue.PrimaryArtifactID, verification.ID} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/reviews", map[string]any{"state": "approved"}, "alice")
		requireTaken(t, "approve "+document, response, http.StatusCreated)
	}
	return issue
}

func openExactCloseBasisOffer(t *testing.T, handler http.Handler, issue, question string) exactCloseGuard {
	t.Helper()
	offer := exactEditTestOffer()
	offer["question"] = question
	return createExactCloseBasisOffer(t, handler, issue, offer)
}

func createExactCloseBasisOffer(t *testing.T, handler http.Handler, issue string, offer map[string]any) exactCloseGuard {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", offer)
	requireTaken(t, "open the exact offer", response, http.StatusCreated)
	ask := decodeBody[model.Ask](t, response)
	guard := readOfferCloseBasis(t, handler, ask.ID, "waiting")
	if guard.Issue != issue {
		t.Fatalf("offer %s names issue %q, want %s", ask.ID, guard.Issue, issue)
	}
	return guard
}

func readOfferCloseBasis(t *testing.T, handler http.Handler, askID, state string) exactCloseGuard {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID+"?close_basis=true", nil, "alice")
	requireTaken(t, "read the offer's close basis", response, http.StatusOK)
	read := decodeBody[struct {
		Close exactCloseRead `json:"exact_close"`
	}](t, response).Close
	if askID == "" || read.Guard.AskID != askID || read.Guard.Basis == "" || read.State != state {
		t.Fatalf("ask %s close basis: %s, want a nonempty guard in state %q", askID, response.Body, state)
	}
	return read.Guard
}

func retractExactCloseBasisOffer(t *testing.T, handler http.Handler, guard exactCloseGuard) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+guard.AskID+"/resolve", map[string]any{
		"kind": "retracted", "reason": "The wording choice is no longer needed.",
	}, "alice")
	requireTaken(t, "retract the exact offer", response, http.StatusOK)
}

func exactCloseBasisAnswer(choice string) map[string]any {
	return map[string]any{"selected": []string{choice}, "expected_edited_at": nil, "exact_edit_version": 1}
}

func requireMarkedGuardedLanding(t *testing.T, handler http.Handler, response *httptest.ResponseRecorder, issue string, seq int, writeID string) {
	t.Helper()
	requireTaken(t, "the marked guarded close", response, http.StatusOK)
	closed := decodeBody[model.Issue](t, response)
	if closed.Key != issue || closed.Status != "done" || closed.ClosedAt == nil {
		t.Fatalf("the guarded write did not close %s: %s", issue, response.Body)
	}
	log := readMarkedLog(t, handler, issue)
	var closes int
	for _, event := range log {
		if event.Type == "issue.closed" {
			closes++
		}
	}
	marked := carryingWriteID(t, log)
	if closes != 1 || len(marked) != 1 {
		t.Fatalf("%s has %d issue.closed events and %d events carrying a write_id, want one of each", issue, closes, len(marked))
	}
	event := marked[0]
	got, _ := writeIDOf(t, event.Payload)
	if event.Type != "issue.closed" || got != writeID || event.Seq <= seq || event.Seq != closed.LastSeq {
		t.Fatalf("the marked event is %+v with write_id %q, want issue.closed with %s at last_seq %d, above %d", event, got, writeID, closed.LastSeq, seq)
	}
}

func TestAMarkedGuardedCloseLandsOnlyUnderItsOriginalBasis(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.deps.ExactEditOffers = true
	registerExactEditTestProcess(t, database.Pool, served.deps.BuildCommit)
	createReferenceAPIProject(t, handler, markedStatusWriteProject)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			for _, tc := range []struct {
				name, disposition, status, code string
				httpStatus                      int
			}{
				{"retracted", "retract", guardedMarkedStatus, "", http.StatusOK},
				{"open", "open", guardedMarkedStatus, "EXACT_OFFER_OPEN", http.StatusConflict},
				{"split applied", "split", guardedMarkedStatus, "EXACT_CLOSE_STALE", http.StatusConflict},
				{"changed basis", "retract", guardedMarkedStatus, "EXACT_CLOSE_STALE", http.StatusConflict},
				{"stale sequence", "retract", guardedMarkedStatus, "ISSUE_CHANGED", http.StatusConflict},
				{"guard with plain done", "retract", "done", "INVALID_ISSUE", http.StatusBadRequest},
				{"reused write ID", "retract", guardedMarkedStatus, "WRITE_ID_TAKEN", http.StatusConflict},
			} {
				t.Run(tc.name, func(t *testing.T) {
					issue := fileExactCloseBasisIssue(t, handler, markedStatusWriteProject, version+" "+tc.name)
					guard := openExactCloseBasisOffer(t, handler, issue.Key, "How should this release ship?")
					switch tc.disposition {
					case "retract":
						retractExactCloseBasisOffer(t, handler, guard)
						if read := readOfferCloseBasis(t, handler, guard.AskID, "ready"); read != guard {
							t.Fatalf("retraction changed the original guard: got %+v, want %+v", read, guard)
						}
					case "split":
						answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+guard.AskID+"/answer", exactCloseBasisAnswer("Split"), "alice")
						requireTaken(t, "apply Split", answer, http.StatusOK)
						readOfferCloseBasis(t, handler, guard.AskID, "obsolete")
					}

					seq := issueLastSeq(t, database, issue.Key)
					writeID := uuid.NewString()
					switch tc.name {
					case "changed basis":
						guard.Basis += "x"
					case "stale sequence":
						moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": issue.Title + " after the read"}, "alice")
						requireTaken(t, "advance the issue after reading the ready guard", moved, http.StatusOK)
					case "reused write ID":
						other := markedIssue(t, handler, version+" write ID owner")
						otherSeq := issueLastSeq(t, database, other.Key)
						seeded := sendMarkedStatusWrite(t, handler, version, other.Key, markedStatusWriteBody("todo", otherSeq, writeID), "")
						requireTaken(t, "store the write ID on another issue", seeded, http.StatusOK)
						requireOneMarkedEvent(t, handler, other.Key, otherSeq, writeID, "todo")
					}
					before := readMarkedIssueState(t, database, issue.Key)
					if before.events == 0 || (before.lastSeq != seq) != (tc.name == "stale sequence") {
						t.Fatalf("fixture for %s at sequence %d has state %+v", tc.name, seq, before)
					}
					body := map[string]any{"status": tc.status, "expected_sequence": seq, "write_id": writeID, "exact_close": guard}
					response := dispatchRequest(t, handler, http.MethodPost, markedStatusWritePath(version, issue.Key), body, "alice")
					if tc.httpStatus == http.StatusOK {
						requireMarkedGuardedLanding(t, handler, response, issue.Key, seq, writeID)
						return
					}
					if after := readMarkedIssueState(t, database, issue.Key); after != before {
						t.Errorf("the guarded request changed issue or events from %+v to %+v", before, after)
					}
					requireRefused(t, response, tc.httpStatus, tc.code)
					if tc.code == "EXACT_OFFER_OPEN" && decodeBody[exactOfferCloseRefusal](t, response).ExactOffer != guard {
						t.Errorf("waiting refusal did not return the held guard: %s", response.Body)
					}
				})
			}

			t.Run("shared agent token", func(t *testing.T) {
				issue := fileExactCloseBasisIssue(t, handler, markedStatusWriteProject, version+" shared agent close")
				guard := openExactCloseBasisOffer(t, handler, issue.Key, "How should the daemon's release ship?")
				retractExactCloseBasisOffer(t, handler, guard)
				createEditableAsk(t, handler, issue.Key)
				seq := issueLastSeq(t, database, issue.Key)
				writeID := uuid.NewString()
				body := markedStatusWriteBody(guardedMarkedStatus, seq, writeID)
				body["exact_close"] = guard
				response := sendMarkedStatusWrite(t, handler, version, issue.Key, body, markedStatusWriteKey(writeID, seq, 0))
				requireMarkedGuardedLanding(t, handler, response, issue.Key, seq, writeID)
			})
		})
	}

	t.Run("credential scoped to another project", func(t *testing.T) {
		rig := newPrivateProjectRig(t, testServerOptions{})
		rig.served.deps.ExactEditOffers = true
		registerExactEditTestProcess(t, rig.database.Pool, rig.served.deps.BuildCommit)
		issue := fileExactCloseBasisIssue(t, rig.handler, privateTestProject, "A private issue with a disposed offer")
		guard := openExactCloseBasisOffer(t, rig.handler, issue.Key, "How should the private release ship?")
		retractExactCloseBasisOffer(t, rig.handler, guard)
		rig.makePrivate(t)
		for _, version := range []string{"v1", "v2"} {
			t.Run(version, func(t *testing.T) {
				seq := issueLastSeq(t, rig.database, issue.Key)
				before := rig.written(t, issue.Key)
				body := map[string]any{"status": guardedMarkedStatus, "expected_sequence": seq, "exact_close": guard}
				patch := rig.send(t, scopedToken, http.MethodPatch, "/api/"+version+"/issues/"+issue.Key, body)
				requireRefused(t, patch, http.StatusForbidden, "PROJECT_SCOPE")
				body["write_id"] = uuid.NewString()
				marked := rig.send(t, scopedToken, http.MethodPost, markedStatusWritePath(version, issue.Key), body)
				requireRefused(t, marked, patch.Code, responseCode(t, patch))
				if after := rig.written(t, issue.Key); after != before {
					t.Errorf("the refused requests changed %s to %s", before, after)
				}
			})
		}
	})
}

func exactCloseBasisPath(version, issue, session string, since int) string {
	return "/api/" + version + "/issues/" + issue + "/exact-close-basis?" + url.Values{
		"since": {strconv.Itoa(since)}, "session": {session},
	}.Encode()
}

func sharedExactCloseBasisRequest(path string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

func requireExactCloseBasisSnapshot(t *testing.T, response *httptest.ResponseRecorder, issue string, seq int, guard *exactCloseGuard, other bool) {
	t.Helper()
	requireTaken(t, "read the locked exact close basis", response, http.StatusOK)
	read := decodeBody[struct {
		Issue      string          `json:"issue_key"`
		LastSeq    int             `json:"last_seq"`
		State      string          `json:"state"`
		FirstGuard json.RawMessage `json:"first_guard"`
		Other      *bool           `json:"other_exact_activity"`
	}](t, response)
	state := "none"
	if guard != nil {
		state = "offer"
	}
	if read.Issue != issue || read.LastSeq != seq || read.State != state || read.Other == nil || *read.Other != other {
		t.Fatalf("basis read = %s, want %s at %d with state %s and other_exact_activity=%t", response.Body, issue, seq, state, other)
	}
	if guard == nil {
		if string(read.FirstGuard) != "null" {
			t.Fatalf("basis with no blocker must carry first_guard:null: %s", response.Body)
		}
		return
	}
	var first exactCloseGuard
	if err := json.Unmarshal(read.FirstGuard, &first); err != nil || first != *guard {
		t.Fatalf("first_guard = %s (%v), want %+v", read.FirstGuard, err, *guard)
	}
}

func requireExactCloseGuardHidden(t *testing.T, response *httptest.ResponseRecorder, guard exactCloseGuard) {
	t.Helper()
	if strings.Contains(response.Body.String(), guard.AskID) || strings.Contains(response.Body.String(), guard.Basis) {
		t.Errorf("response disclosed exact offer %s: %s", guard.AskID, response.Body)
	}
}

func editOrdinaryAskForCloseBasis(t *testing.T, handler http.Handler, askID string) editableAsk {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
		"question": "Which transport should we use?", "actor": sessionActor(),
	})
	requireTaken(t, "edit an ordinary ask", response, http.StatusOK)
	edited := decodeBody[editableAsk](t, response)
	if edited.ID != askID || edited.EditedAt == nil {
		t.Fatalf("ordinary edit did not record its new revision: %s", response.Body)
	}
	return edited
}

func TestTheExactCloseBasisReadNamesTheWritesFirstBlocker(t *testing.T) {
	t.Parallel()

	t.Run("offer history", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		served.deps.ExactEditOffers = true
		registerExactEditTestProcess(t, database.Pool, served.deps.BuildCommit)
		createReferenceAPIProject(t, handler, markedStatusWriteProject)
		issue := fileExactCloseBasisIssue(t, handler, markedStatusWriteProject, "Two exact offers")
		since := issueLastSeq(t, database, issue.Key)
		first := openExactCloseBasisOffer(t, handler, issue.Key, "Which release shape is preferred?")
		second := openExactCloseBasisOffer(t, handler, issue.Key, "Which release shape should we commit to?")
		if first.AskID == second.AskID {
			t.Fatalf("the two offers have the same ask ID %s", first.AskID)
		}
		if second.AskID < first.AskID {
			first, second = second, first
		}
		ordinary := createEditableAsk(t, handler, issue.Key)
		read := func(t *testing.T, since int) *httptest.ResponseRecorder {
			t.Helper()
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, sharedExactCloseBasisRequest(exactCloseBasisPath("v2", issue.Key, legionDaemonSessionOf(issue.Key), since)))
			return response
		}

		t.Run("two open offers", func(t *testing.T) {
			seq := issueLastSeq(t, database, issue.Key)
			if seq <= since {
				t.Fatalf("the offer fixtures did not advance %s past %d", issue.Key, since)
			}
			marked := sendMarkedStatusWrite(t, handler, "v2", issue.Key, markedStatusWriteBody("done", seq, uuid.NewString()), "")
			requireRefused(t, marked, http.StatusConflict, "EXACT_OFFER_OPEN")
			blocker := decodeBody[exactOfferCloseRefusal](t, marked).ExactOffer
			if blocker != first || issueLastSeq(t, database, issue.Key) != seq {
				t.Fatalf("marked refusal at %d: %s, want first blocker %+v and no sequence advance", seq, marked.Body, first)
			}
			response := read(t, since)
			requireExactCloseBasisSnapshot(t, response, issue.Key, seq, &blocker, true)
			if strings.Contains(response.Body.String(), second.AskID) {
				t.Errorf("basis read named a second blocker: %s", response.Body)
			}
		})

		beforeRetraction := issueLastSeq(t, database, issue.Key)
		retractExactCloseBasisOffer(t, handler, first)
		retractedAt := issueLastSeq(t, database, issue.Key)
		edited := editOrdinaryAskForCloseBasis(t, handler, ordinary.ID)
		afterEdit := issueLastSeq(t, database, issue.Key)
		if retractedAt <= beforeRetraction || afterEdit <= retractedAt {
			t.Fatalf("the retraction and ordinary edit did not each advance last_seq: %d, %d, %d", beforeRetraction, retractedAt, afterEdit)
		}

		t.Run("retraction plus ordinary edit", func(t *testing.T) {
			response := read(t, beforeRetraction)
			requireExactCloseBasisSnapshot(t, response, issue.Key, afterEdit, &second, true)
			if strings.Contains(response.Body.String(), first.AskID) {
				t.Errorf("basis read named the retracted blocker: %s", response.Body)
			}
		})

		t.Run("ordinary edit and answer after the retraction sequence", func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ordinary.ID+"/answer", map[string]any{
				"selected": []string{"HTTP"}, "expected_edited_at": edited.EditedAt,
			}, "alice")
			requireTaken(t, "answer the ordinary ask", response, http.StatusOK)
			seq := issueLastSeq(t, database, issue.Key)
			if seq <= afterEdit {
				t.Fatalf("the ordinary answer did not advance %s past %d", issue.Key, afterEdit)
			}
			requireExactCloseBasisSnapshot(t, read(t, retractedAt), issue.Key, seq, &second, false)
		})
	})

	t.Run("marked close accepts the basis guard schema", testExactCloseBasisGuardSchema)
	t.Run("credentials and since", testExactCloseBasisReadAccess)
	t.Run("answer commits first", testExactCloseBasisReadAfterAnswer)
	t.Run("basis read holds the lock first", testExactCloseBasisReadBeforeSplit)
}

func testExactCloseBasisGuardSchema(t *testing.T) {
	_, document := readOpenAPI(t, apiV2)
	type property struct {
		Ref   string     `json:"$ref"`
		AnyOf []property `json:"anyOf"`
	}
	properties := func(name string) map[string]property {
		t.Helper()
		var schema struct {
			Properties map[string]property `json:"properties"`
		}
		if err := json.Unmarshal(document.Components.Schemas[name], &schema); err != nil {
			t.Fatalf("read v2 schema %s: %v", name, err)
		}
		return schema.Properties
	}
	const guardRef = "#/components/schemas/ExactCloseGuard"
	writeGuard := properties("IssueStatusWriteInput")["exact_close"]
	readGuard := properties("ExactCloseBasisResponse")["first_guard"]
	if writeGuard.Ref != guardRef || !slices.ContainsFunc(readGuard.AnyOf, func(p property) bool { return p.Ref == guardRef }) {
		t.Fatalf("v2 exact_close schema = %+v and first_guard schema = %+v, want both to use %s", writeGuard, readGuard, guardRef)
	}
}

func testExactCloseBasisReadAccess(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.served.deps.ExactEditOffers = true
	registerExactEditTestProcess(t, rig.database.Pool, rig.served.deps.BuildCommit)
	public := fileExactCloseBasisIssue(t, rig.handler, brokerTestProject, "A visible issue with an exact offer")
	guard := openExactCloseBasisOffer(t, rig.handler, public.Key, "How should the visible release ship?")
	seq := issueLastSeq(t, rig.database, public.Key)
	daemon := legionDaemonSessionOf(public.Key)
	path := exactCloseBasisPath("v2", public.Key, daemon, seq)
	const provenToken = "proven-daemon-close-basis-token"
	rig.broker.Says(provenToken, liveDaemonTokenOf(rig.caller.jkt, brokerTestProject))

	t.Run("proven daemon", func(t *testing.T) {
		response := rig.send(t, provenToken, http.MethodGet, path, nil)
		requireExactCloseBasisSnapshot(t, response, public.Key, seq, &guard, false)
	})
	t.Run("legacy own-issue daemon", func(t *testing.T) {
		response := rig.serve(sharedExactCloseBasisRequest(path))
		requireExactCloseBasisSnapshot(t, response, public.Key, seq, &guard, false)
	})
	t.Run("missing session refusal is declared", func(t *testing.T) {
		request := sharedExactCloseBasisRequest(path)
		query := request.URL.Query()
		query.Del("session")
		request.URL.RawQuery = query.Encode()
		response := rig.serve(request)
		code := responseCode(t, response)
		if response.Code != http.StatusBadRequest || code != "ACTOR_KIND" {
			t.Fatalf("shared bearer without a session: got %d %s, want 400 ACTOR_KIND", response.Code, response.Body)
		}
		requireExactCloseGuardHidden(t, response, guard)
		_, document := readOpenAPI(t, apiV2)
		const route = "/api/v2/issues/{key}/exact-close-basis"
		if listed := document.Paths[route]["get"].RefusalCodes[code]; listed != float64(response.Code) {
			t.Fatalf("GET %s answered %d %s but v2 x-refusal-codes lists it at %v", route, response.Code, code, listed)
		}
	})
	t.Run("unproven session", func(t *testing.T) {
		response := rig.serve(sharedExactCloseBasisRequest(exactCloseBasisPath("v2", public.Key, "an-unproven-worker-session", seq)))
		requireRefused(t, response, http.StatusForbidden, "EXACT_CLOSE_BASIS_FORBIDDEN")
		requireExactCloseGuardHidden(t, response, guard)
	})
	t.Run("authorization precedes owner lock", func(t *testing.T) {
		testExactCloseBasisAuthorizationBeforeLock(t, rig.deps, guard, seq)
	})
	t.Run("proven token naming another session", func(t *testing.T) {
		response := rig.send(t, provenToken, http.MethodGet, exactCloseBasisPath("v2", public.Key, legionDaemonSessionPrefix+privateTestProject, seq), nil)
		requireRefused(t, response, http.StatusForbidden, "ACTOR_SESSION_MISMATCH")
		requireExactCloseGuardHidden(t, response, guard)
	})
	t.Run("personal reader", func(t *testing.T) {
		personal := mintPersonalToken(t, rig.handler, "alice", "personal close basis reader", []string{model.ScopePerson}).Token
		visible := tokenRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+public.Key, nil, personal, "")
		requireTaken(t, "the personal reader can see the issue", visible, http.StatusOK)
		response := tokenRequest(t, rig.handler, http.MethodGet, path, nil, personal, "")
		requireRefused(t, response, http.StatusForbidden, "EXACT_CLOSE_BASIS_FORBIDDEN")
		requireExactCloseGuardHidden(t, response, guard)
	})
	t.Run("v2 only", func(t *testing.T) {
		response := rig.serve(sharedExactCloseBasisRequest(exactCloseBasisPath("v1", public.Key, daemon, seq)))
		requireTaken(t, "the v1 route is absent", response, http.StatusNotFound)
		requireExactCloseGuardHidden(t, response, guard)
	})
	base := "/api/v2/issues/" + public.Key + "/exact-close-basis?session=" + url.QueryEscape(daemon)
	for _, tc := range []struct{ name, path, code string }{
		{"missing since", base, "INVALID_QUERY"},
		{"non-integer since", base + "&since=not-an-integer", "INVALID_QUERY"},
		{"negative since", exactCloseBasisPath("v2", public.Key, daemon, -1), "INVALID_QUERY"},
		{"since beyond last_seq", exactCloseBasisPath("v2", public.Key, daemon, seq+1), "POSITION_INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := rig.serve(sharedExactCloseBasisRequest(tc.path))
			requireRefused(t, response, http.StatusBadRequest, tc.code)
			requireExactCloseGuardHidden(t, response, guard)
		})
	}

	private := fileExactCloseBasisIssue(t, rig.handler, privateTestProject, "A private issue with an exact offer")
	privateGuard := openExactCloseBasisOffer(t, rig.handler, private.Key, "How should the private release ship?")
	privateSeq := issueLastSeq(t, rig.database, private.Key)
	privateDaemon := legionDaemonSessionOf(private.Key)
	const deniedToken = "private-daemon-close-basis-token"
	denied := liveDaemonTokenOf(rig.caller.jkt, privateTestProject)
	denied.Person = unlistedPerson
	rig.broker.Says(deniedToken, denied)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	for _, token := range []string{provenToken, deniedToken} {
		visible := rig.send(t, token, http.MethodGet, "/api/v2/issues/"+private.Key, nil)
		requireTaken(t, "the daemon can see the issue before it becomes private", visible, http.StatusOK)
	}
	t.Run("wrong-project daemon on a visible issue", func(t *testing.T) {
		response := rig.send(t, provenToken, http.MethodGet, exactCloseBasisPath("v2", private.Key, daemon, privateSeq), nil)
		requireRefused(t, response, http.StatusForbidden, "EXACT_CLOSE_BASIS_FORBIDDEN")
		requireExactCloseGuardHidden(t, response, privateGuard)
	})
	rig.makePrivate(t)

	t.Run("wrong-project credential", func(t *testing.T) {
		ordinary := rig.send(t, provenToken, http.MethodGet, "/api/v2/issues/"+private.Key, nil)
		requireRefused(t, ordinary, http.StatusNotFound, "ISSUE_NOT_FOUND")
		response := rig.send(t, provenToken, http.MethodGet, exactCloseBasisPath("v2", private.Key, daemon, privateSeq), nil)
		requireRefused(t, response, ordinary.Code, responseCode(t, ordinary))
		requireExactCloseGuardHidden(t, response, privateGuard)
	})
	t.Run("daemon denied issue sight", func(t *testing.T) {
		ordinary := rig.send(t, deniedToken, http.MethodGet, "/api/v2/issues/"+private.Key, nil)
		requireRefused(t, ordinary, http.StatusNotFound, "ISSUE_NOT_FOUND")
		missing := privateTestProject + "-999999"
		handler, waiter := oneConnectionHandler(t, rig.deps)
		hold := beginGateHold(t, rig.database, "the hidden and absent issue owner locks")
		ctx := testwait.Context(t)
		if err := store.LockOwners(ctx, hold.tx, store.IssueOwner(private.Key), store.IssueOwner(missing)); err != nil {
			t.Fatalf("hold the owner locks for %s and %s: %v", private.Key, missing, err)
		}
		holder := hold.tx.Conn().PgConn().PID()
		readWhileLocked := func(key string) *httptest.ResponseRecorder {
			t.Helper()
			path := exactCloseBasisPath("v2", key, privateDaemon, privateSeq)
			request := rig.caller.presenting(t, http.MethodGet, path, deniedToken, nil).WithContext(ctx)
			answered := startResultRequest(handler, request)
			response := observeExactCloseOwnerWait(t, "basis read denied issue sight", hold.tx, key, holder, waiter, answered)
			if response == nil {
				t.Fatalf("basis read denied sight of %s queued backend %d behind issue-owner backend %d", key, waiter, holder)
			}
			return response
		}
		hidden, absent := readWhileLocked(private.Key), readWhileLocked(missing)
		requireRefused(t, hidden, ordinary.Code, responseCode(t, ordinary))
		if absent.Code != hidden.Code || strings.ReplaceAll(absent.Body.String(), missing, private.Key) != hidden.Body.String() {
			t.Errorf("hidden issue answered %d %s and absent issue answered %d %s, want indistinguishable refusals", hidden.Code, hidden.Body, absent.Code, absent.Body)
		}
		requireExactCloseGuardHidden(t, hidden, privateGuard)
	})
}

func testExactCloseBasisAuthorizationBeforeLock(t *testing.T, deps Deps, guard exactCloseGuard, seq int) {
	t.Helper()
	ctx := testwait.Context(t)
	authorizedHandler, authorizedPID := oneConnectionHandler(t, deps)
	deniedHandler, deniedPID := oneConnectionHandler(t, deps)
	hold := beginGateHold(t, deps.Store, guard.Issue+"'s owner lock")
	holder := hold.tx
	if err := store.LockOwner(ctx, holder, store.IssueOwner(guard.Issue)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", guard.Issue, err)
	}
	holderPID := holder.Conn().PgConn().PID()

	startRead := func(handler http.Handler, session string) <-chan *httptest.ResponseRecorder {
		path := exactCloseBasisPath("v2", guard.Issue, session, seq)
		return startResultRequest(handler, sharedExactCloseBasisRequest(path).WithContext(ctx))
	}
	authorized := startRead(authorizedHandler, legionDaemonSessionOf(guard.Issue))
	if response := observeExactCloseOwnerWait(t, "authorized basis read", holder, guard.Issue, holderPID, authorizedPID, authorized); response != nil {
		t.Fatalf("authorized basis read answered %d %s while backend %d held %s's owner lock",
			response.Code, response.Body, holderPID, guard.Issue)
	}
	t.Logf("authorized basis backend %d waited for %s's owner lock held by backend %d", authorizedPID, guard.Issue, holderPID)

	denied := startRead(deniedHandler, "an-unproven-worker-session")
	refusal := observeExactCloseOwnerWait(t, "denied basis read", holder, guard.Issue, holderPID, deniedPID, denied)
	if refusal == nil {
		t.Errorf("denied basis backend %d waited for %s's owner lock held by backend %d", deniedPID, guard.Issue, holderPID)
	}
	hold.release()
	requireExactCloseBasisSnapshot(t, awaitResponse(t, authorized), guard.Issue, seq, &guard, false)
	if refusal == nil {
		refusal = awaitResponse(t, denied)
	}
	requireRefused(t, refusal, http.StatusForbidden, "EXACT_CLOSE_BASIS_FORBIDDEN")
	requireExactCloseGuardHidden(t, refusal, guard)
}

func observeExactCloseOwnerWait(t *testing.T, request string, q queryer, issue string, holder, waiter uint32, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, request+" to wait on the issue-owner lock or answer", func() (*httptest.ResponseRecorder, bool) {
		select {
		case response := <-answered:
			return response, true
		default:
		}
		var waiting bool
		err := q.QueryRow(ctx, `select exists (select 1 from pg_locks l
			where not l.granted and `+issueOwnerLockKey+`
			and $3::int = any(pg_blocking_pids(l.pid)) and l.pid = $4::int)`,
			store.IssueOwner(issue).LockKey(), int64(store.OwnerLockNamespace), int32(holder), int32(waiter)).Scan(&waiting)
		if err != nil {
			t.Fatalf("read whether backend %d waits for %s's owner lock held by backend %d: %v", waiter, issue, holder, err)
		}
		return nil, waiting
	})
}

func testExactCloseBasisReadAfterAnswer(t *testing.T) {
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	served.deps.ExactEditOffers = true
	registerExactEditTestProcess(t, database.Pool, served.deps.BuildCommit)
	createReferenceAPIProject(t, handler, markedStatusWriteProject)
	issue := fileExactCloseBasisIssue(t, handler, markedStatusWriteProject, "An answer racing the basis read")
	guard := openExactCloseBasisOffer(t, handler, issue.Key, "How should this release ship?")
	since := issueLastSeq(t, database, issue.Key)
	reader, readerPID := oneConnectionHandler(t, deps)

	type heldAnswer struct {
		pid uint32
		seq int
	}
	commit := make(chan heldAnswer, 1)
	release := make(chan struct{})
	allowCommit := sync.OnceFunc(func() { close(release) })
	defer allowCommit()
	var reportCommit sync.Once
	ctx := store.WithBeforeCommit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var seq int
		var state string
		err := tx.QueryRow(ctx, `select a.state, i.last_seq from asks a join issues i on i.key = a.issue_key where a.id = $1`, guard.AskID).Scan(&state, &seq)
		if err != nil || state != "answered" || seq <= since {
			return err
		}
		reportCommit.Do(func() { commit <- heldAnswer{tx.Conn().PgConn().PID(), seq} })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	answer := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+guard.AskID+"/answer", exactCloseBasisAnswer("No change"), "alice").WithContext(ctx)
	answered := startResultRequest(handler, answer)

	var held heldAnswer
	testwait.Until(t, "the answer's transaction to reach commit with the new issue sequence", func() (heldAnswer, bool) {
		select {
		case held = <-commit:
			return held, true
		case response := <-answered:
			t.Fatalf("the answer returned %d %s before holding its commit", response.Code, response.Body)
		default:
		}
		return held, false
	})
	read := sharedExactCloseBasisRequest(exactCloseBasisPath("v2", issue.Key, legionDaemonSessionOf(issue.Key), since)).WithContext(t.Context())
	readBack := startResultRequest(reader, read)
	if response := observeExactCloseOwnerWait(t, "basis read", database.Pool, issue.Key, held.pid, readerPID, readBack); response != nil {
		t.Fatalf("basis read answered %d %s while the answer was uncommitted", response.Code, response.Body)
	}
	allowCommit()
	requireTaken(t, "commit the no-change answer", awaitResponse(t, answered), http.StatusOK)
	seq := issueLastSeq(t, database, issue.Key)
	if seq != held.seq {
		t.Fatalf("committed last_seq = %d, want the answering transaction's %d", seq, held.seq)
	}
	requireExactCloseBasisSnapshot(t, awaitResponse(t, readBack), issue.Key, seq, nil, true)
}

func testExactCloseBasisReadBeforeSplit(t *testing.T) {
	gate := storetest.NewStatementGate()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{tracer: gate})
	served.deps.ExactEditOffers = true
	registerExactEditTestProcess(t, database.Pool, served.deps.BuildCommit)
	createReferenceAPIProject(t, handler, markedStatusWriteProject)
	issue := fileExactCloseBasisIssue(t, handler, markedStatusWriteProject, "A basis read racing Split")
	approved := readApproval(t, handler, issue.PrimaryArtifactID).Approval
	if approved == nil || approved.State != "approved" || approved.Version == nil {
		t.Fatalf("fixture spec has no approved version: %+v", approved)
	}
	guard := openExactCloseBasisOffer(t, handler, issue.Key, "How should this release ship?")
	since := issueLastSeq(t, database, issue.Key)
	answerHandler, answerPID := oneConnectionHandler(t, deps)
	readAt := func(since int) *http.Request {
		path := exactCloseBasisPath("v2", issue.Key, legionDaemonSessionOf(issue.Key), since)
		return sharedExactCloseBasisRequest(path).WithContext(t.Context())
	}

	parked := make(chan uint32, 1)
	release := make(chan struct{})
	allowRead := sync.OnceFunc(func() { close(release) })
	defer allowRead()
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return len(query.Args) == 1 && query.Args[0] == issue.Key &&
			strings.HasPrefix(query.SQL, "select a.id::text, a.options from asks a")
	}, func(ctx context.Context, conn *pgx.Conn) {
		parked <- conn.PgConn().PID()
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	readBack := startResultRequest(handler, readAt(since))
	reader := testwait.Until(t, "the basis read to reach its first-blocker query", func() (uint32, bool) {
		select {
		case pid := <-parked:
			return pid, true
		case response := <-readBack:
			t.Fatalf("basis read answered %d %s before its first-blocker query", response.Code, response.Body)
		default:
		}
		return 0, false
	})
	answer := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+guard.AskID+"/answer", exactCloseBasisAnswer("Split"), "alice").WithContext(t.Context())
	answered := startResultRequest(answerHandler, answer)
	if response := observeExactCloseOwnerWait(t, "Split answer", database.Pool, issue.Key, reader, answerPID, answered); response != nil {
		t.Fatalf("Split answered %d %s while the basis reader's backend %d was parked", response.Code, response.Body, reader)
	}
	t.Logf("Split backend %d waited for %s's owner lock held by the basis reader's backend %d", answerPID, issue.Key, reader)
	allowRead()
	requireExactCloseBasisSnapshot(t, awaitResponse(t, readBack), issue.Key, since, &guard, false)
	requireTaken(t, "apply Split", awaitResponse(t, answered), http.StatusOK)
	splitSeq := issueLastSeq(t, database, issue.Key)
	if splitSeq <= since {
		t.Fatalf("Split left %s at last_seq %d, want an advance from %d", issue.Key, splitSeq, since)
	}
	now := readApproval(t, handler, issue.PrimaryArtifactID)
	if current := now.Approval; current == nil || current.State != "approved" ||
		current.Version == nil || *current.Version != *approved.Version+1 || deref(current.AskID) != guard.AskID {
		t.Fatalf("after Split, spec approval = %s, want version %d approved through ask %s", describeApproval(now), *approved.Version+1, guard.AskID)
	}
	if old := readOfferCloseBasis(t, handler, guard.AskID, "obsolete"); old != guard {
		t.Fatalf("the obsolete offer's guard changed from %+v to %+v", guard, old)
	}
	requireExactCloseBasisSnapshot(t, awaitResponse(t, startResultRequest(handler, readAt(since))), issue.Key, splitSeq, nil, true)

	later := createExactCloseBasisOffer(t, handler, issue.Key, map[string]any{
		"question": "Should the separate releases ship in phases?",
		"kind":     "exact_edit",
		"actor":    sessionActor(),
		"options": []model.AskOption{
			{Label: "Phase", ExactEdit: &model.AskExactEdit{Replacements: []model.AskExactReplacement{
				{BlockID: "release", Before: "Ship separately.", After: "Ship in phases."},
			}}},
			{Label: "No change"},
		},
	})
	laterSeq := issueLastSeq(t, database, issue.Key)
	if laterSeq <= splitSeq || later.AskID == guard.AskID || later.Basis == guard.Basis {
		t.Fatalf("later offer = %+v at %d, want a new guard and sequence after %+v at %d", later, laterSeq, guard, splitSeq)
	}
	requireExactCloseBasisSnapshot(t, awaitResponse(t, startResultRequest(handler, readAt(since))), issue.Key, laterSeq, &later, true)
	requireExactCloseBasisSnapshot(t, awaitResponse(t, startResultRequest(handler, readAt(splitSeq))), issue.Key, laterSeq, &later, false)
}
