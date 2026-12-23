package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func delegationUnchanged(t *testing.T, rig *delegationAPIRig, before, what string) {
	t.Helper()
	if after := delegationEffectSnapshot(t, rig); before != after {
		t.Fatalf("%s changed domain state, events, request keys or listener sends:\nbefore=%s\nafter=%s", what, before, after)
	}
}

func delegationTextControl(t *testing.T, rig *delegationAPIRig, own projectFixture, what string) {
	t.Helper()
	operation := delegationOperation{name: what + " same-project text control", method: http.MethodPost,
		path: "/api/v1/issues/" + own.issue + "/comments", kind: "comment", event: "comment.created",
		body: map[string]any{"body": what + ": text alone remains allowed."}}
	rig.requireRecordedOperation(t, operation, rig.send(t, operation.method, operation.path, operation.body, ""))
}

func TestDelegationForbiddenOperations(t *testing.T) {
	t.Parallel()
	t.Run("closed routes", func(t *testing.T) {
		rig := newDelegationAPIRig(t)
		own := seedProject(t, rig.brokerTokenRig, "ACME", "Closed delegation routes")
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			answerMethod, answerPath := http.MethodPost, prefix+"/asks/"+own.ask+"/answer"
			answerBody := map[string]any{"text": "Not an ask answer.", "expected_edited_at": nil}
			if prefix == "/api/v2" {
				answerMethod, answerPath = http.MethodPut, prefix+"/asks/"+own.ask+"/state"
				answerBody["state"] = "answered"
			}
			for index, request := range []struct {
				name, method, path string
				body               any
			}{
				{"issue edit", http.MethodPatch, prefix + "/issues/" + own.issue, map[string]any{"title": "Forbidden edit"}},
				{"issue document upload", http.MethodPost, prefix + "/issues/" + own.issue + "/artifacts", map[string]any{"name": "forbidden.md", "content": "Not text alone."}},
				{"project document upload", http.MethodPost, prefix + "/projects/ACME/artifacts", map[string]any{"name": "forbidden.md", "content": "Not text alone."}},
				{"send to agent", http.MethodPost, prefix + "/agents/" + rig.subject + "/messages", map[string]any{"body": "Not a permitted send.", "delivery": "btw"}},
				{"status", http.MethodPost, prefix + "/issues/" + own.issue + "/status-writes", map[string]any{
					"status": "done", "expected_sequence": 0, "write_id": "d3206e49-f94a-4d45-8bc2-3f10a122c7e7",
				}},
				{"ask answer", answerMethod, answerPath, answerBody},
				{"document approval", http.MethodPost, prefix + "/artifacts/" + own.document + "/reviews", map[string]any{"state": "approved"}},
				{"credential mint", http.MethodPost, prefix + "/me/agent-tokens", map[string]any{"name": "must-not-exist"}},
			} {
				t.Run(prefix+" "+request.name, func(t *testing.T) {
					settlePendingDocuments(t, rig.database, rig.served)
					before := delegationEffectSnapshot(t, rig)
					response := rig.send(t, request.method, request.path, request.body, fmt.Sprintf("forbidden-route-%s-%d", strings.TrimPrefix(prefix, "/api/"), index))
					requireDelegationRefusal(t, request.name, response)
					delegationUnchanged(t, rig, before, request.name)
					delegationTextControl(t, rig, own, request.name)
				})
			}
			for _, path := range []string{
				prefix + "/issues/" + own.issue + "/artifacts",
				prefix + "/projects/ACME/artifacts",
				prefix + "/agents/" + rig.subject + "/artifacts",
			} {
				t.Run("picture "+path, func(t *testing.T) {
					settlePendingDocuments(t, rig.database, rig.served)
					before := delegationEffectSnapshot(t, rig)
					response := rig.serve(rig.caller.presentingUpload(t, path, rig.token, "picture.png", "image/png", []byte("\x89PNG\r\n\x1a\n")))
					requireDelegationRefusal(t, "picture upload", response)
					delegationUnchanged(t, rig, before, "picture upload")
					delegationTextControl(t, rig, own, "picture upload")
				})
			}
		}
	})

	t.Run("state-writing reads beside a served read", func(t *testing.T) {
		rig := newDelegationAPIRig(t)
		own := seedProject(t, rig.brokerTokenRig, "ACME", "State-writing reads")
		const run = "5f3c2a7e-4b1d-4c8e-9a6f-0d2e8b7c1a90"
		for _, path := range []string{"/api/v1/going/requests/" + run + "/stream", "/api/v2/going-requests/" + run + "/stream", "/api/v2/delivery/timeline"} {
			t.Run(path, func(t *testing.T) {
				before := delegationEffectSnapshot(t, rig)
				requireDelegationRefusal(t, path, rig.send(t, http.MethodGet, path, nil, ""))
				delegationUnchanged(t, rig, before, path)
				read := strings.Split(path, "/")[2]
				requireDelegationStatus(t, "served read beside "+path, rig.send(t, http.MethodGet, "/api/"+read+"/issues/"+own.issue, nil, ""), http.StatusOK)
			})
		}
	})

	t.Run("body refusals precede keyed replay", func(t *testing.T) {
		rig := newDelegationAPIRig(t)
		own := seedProject(t, rig.brokerTokenRig, "ACME", "Delegated body boundary")
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			scene := rig.scene(t, own)
			for _, operation := range delegationOperations(prefix, scene) {
				if operation.name != "issue comment" && operation.name != "document anchored comment" && operation.name != "issue message" &&
					operation.name != "mention delivery reply" && operation.name != "message delivery reply" && operation.name != "resolve thread" {
					continue
				}
				t.Run(prefix+" "+operation.name, func(t *testing.T) {
					key := "body-gate-" + strings.TrimPrefix(prefix, "/api/") + "-" + strings.ReplaceAll(operation.name, " ", "-")
					positive := rig.send(t, operation.method, operation.path, operation.body, key)
					rig.requireRecordedOperation(t, operation, positive)
					settlePendingDocuments(t, rig.database, rig.served)
					beforeMultipart := delegationEffectSnapshot(t, rig)
					multipart := rig.caller.presentingUpload(t, operation.path, rig.token, "picture.png", "image/png", []byte("\x89PNG\r\n\x1a\n"))
					proof := rig.caller.presenting(t, operation.method, operation.path, rig.token, nil)
					multipart.Method = operation.method
					multipart.Header.Set("Authorization", proof.Header.Get("Authorization"))
					multipart.Header.Set("DPoP", proof.Header.Get("DPoP"))
					multipart.Header.Set("Idempotency-Key", key)
					requireDelegationRefusal(t, "multipart on text operation", rig.serve(multipart))
					delegationUnchanged(t, rig, beforeMultipart, "multipart on text operation")
					type bodyCase struct{ name, member string }
					var cases []bodyCase
					switch operation.kind {
					case "resolution":
						if prefix == "/api/v1" {
							cases = []bodyCase{{"suggestion", `"suggestion":{"replace_with":"changed"}`}, {"mixed-case suggestion", `"SuGgEsTiOn":{"replace_with":"changed"}`}}
						} else {
							cases = []bodyCase{
								{"open state", `"state":"open"`}, {"accepted state", `"state":"accepted"`}, {"rejected state", `"state":"rejected"`},
								{"mixed-case state", `"STATE":"open"`}, {"duplicate state forbidden first", `"state":"open","state":"resolved"`},
								{"duplicate state forbidden last", `"state":"resolved","STATE":"open"`},
							}
						}
					default:
						if strings.Contains(operation.name, "delivery") {
							cases = []bodyCase{
								{"error report", `"error":"delivery failed"`}, {"mixed-case error", `"ErRoR":"delivery failed"`},
								{"duplicate error first", `"error":"delivery failed","ERROR":null`},
								{"duplicate error last", `"error":null,"ERROR":"delivery failed"`},
							}
							if operation.name == "message delivery reply" {
								cases = append(cases, bodyCase{"command outcome", `"command_outcome":"ran"`}, bodyCase{"mixed-case command outcome", `"COMMAND_OUTCOME":"ran"`},
									bodyCase{"duplicate command outcome first", `"command_outcome":"ran","COMMAND_OUTCOME":null`},
									bodyCase{"duplicate command outcome last", `"command_outcome":null,"COMMAND_OUTCOME":"ran"`})
							}
						} else {
							cases = []bodyCase{
								{"suggestion", `"suggestion":{"replace_with":"changed"}`}, {"mixed-case suggestion", `"SuGgEsTiOn":{"replace_with":"changed"}`},
								{"duplicate suggestion first", `"suggestion":{"replace_with":"changed"},"SUGGESTION":null`},
								{"duplicate suggestion last", `"suggestion":null,"SUGGESTION":{"replace_with":"changed"}`},
							}
						}
					}
					if operation.name == "issue message" {
						cases = append(cases,
							bodyCase{"session delivery", `"target":"session:independent-recipient","delivery":"btw"`},
							bodyCase{"role delivery", `"target":"role:ACME-reviewer","delivery":"btw"`},
							bodyCase{"target", `"target":"session:independent-recipient"`},
							bodyCase{"mixed-case target", `"TaRgEt":"session:independent-recipient"`},
							bodyCase{"duplicate target first", `"target":"session:independent-recipient","target":null`},
							bodyCase{"duplicate target last", `"target":null,"TARGET":"session:independent-recipient"`},
							bodyCase{"delivery", `"delivery":"btw"`},
							bodyCase{"mixed-case delivery", `"DeLiVeRy":"btw"`},
							bodyCase{"duplicate delivery first", `"delivery":"btw","delivery":null`},
							bodyCase{"duplicate delivery last", `"delivery":null,"DELIVERY":"btw"`},
							bodyCase{"urgency", `"urgency":"now"`},
							bodyCase{"mixed-case urgency", `"UrGeNcY":"now"`},
							bodyCase{"duplicate urgency first", `"urgency":"now","urgency":null`},
							bodyCase{"duplicate urgency last", `"urgency":null,"URGENCY":"now"`},
						)
					}
					if operation.kind == "comment" && !strings.Contains(operation.name, "delivery") {
						cases = append(cases,
							bodyCase{"session mention", `"mentions":[{"target":"session:independent-recipient"}]`},
							bodyCase{"role mention", `"mentions":[{"target":"role:ACME-reviewer"}]`},
							bodyCase{"mixed-case mentions", `"MeNtIoNs":[{"target":"session:independent-recipient"}]`},
							bodyCase{"duplicate mentions first", `"mentions":[{"target":"session:independent-recipient"}],"MENTIONS":null`},
							bodyCase{"duplicate mentions last", `"mentions":null,"MENTIONS":[{"target":"session:independent-recipient"}]`},
							bodyCase{"comment delivery", `"delivery":"btw"`},
							bodyCase{"mixed-case comment delivery", `"DeLiVeRy":"btw"`},
						)
					}
					for _, test := range cases {
						t.Run(test.name, func(t *testing.T) {
							body := maps.Clone(operation.body)
							if strings.Contains(test.name, "error") {
								delete(body, "body")
							}
							if operation.kind == "resolution" {
								delete(body, "state")
							}
							base, err := json.Marshal(body)
							if err != nil {
								t.Fatal(err)
							}
							separator := ","
							if len(body) == 0 {
								separator = ""
							}
							raw := json.RawMessage(string(base[:len(base)-1]) + separator + test.member + "}")
							settlePendingDocuments(t, rig.database, rig.served)
							before := delegationEffectSnapshot(t, rig)
							sendsBefore := rig.sends.Load()
							for _, presentedKey := range []string{key, "not a valid idempotency key"} {
								requireDelegationRefusal(t, test.name, rig.send(t, operation.method, operation.path, raw, presentedKey))
								delegationUnchanged(t, rig, before, test.name)
								if sends := rig.sends.Load(); sends != sendsBefore {
									t.Fatalf("%s sent %d listener messages; want none", test.name, sends-sendsBefore)
								}
							}
							control := rig.send(t, operation.method, operation.path, operation.body, key)
							requireDelegationReplay(t, "same-project text-only keyed control", positive, control)
						})
					}
				})
			}
		}
	})

	t.Run("comment body names no delivered party", func(t *testing.T) {
		rig := newDelegationAPIRig(t)
		own := seedProject(t, rig.brokerTokenRig, "ACME", "Delegated body parties")
		ordinaryToken, ordinaryCaller := delegationOrdinarySubjectToken(t, rig)
		mentionRows := func(t *testing.T, id string) int {
			t.Helper()
			var rows int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from comment_mentions where comment_id = $1`, id).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			issueComments := prefix + "/issues/" + own.issue + "/comments"
			for _, path := range []string{issueComments, prefix + "/artifacts/" + own.document + "/comments"} {
				for _, body := range []string{
					"[recipient](dispatch://agent/independent-recipient) please look.",
					"[reviewers](dispatch://role/acme-reviewer) please look.",
					"[x](dispatch://agent/a.b) please look.",
				} {
					t.Run(path+" refuses "+body, func(t *testing.T) {
						before := delegationEffectSnapshot(t, rig)
						sendsBefore := rig.sends.Load()
						refused := rig.send(t, http.MethodPost, path, map[string]any{"body": body}, "")
						requireDelegationRefusal(t, body, refused)
						if reason := gateRefusalOf(refused).Error; !strings.Contains(reason, "names a session or role outside code") {
							t.Fatalf("refusal of %q = %q; want the body-party narrowing", body, reason)
						}
						delegationUnchanged(t, rig, before, body)
						if sends := rig.sends.Load(); sends != sendsBefore {
							t.Fatalf("%q sent %d listener messages; want none", body, sends-sendsBefore)
						}
					})
				}
			}
			for _, body := range []string{
				"The address is `dispatch://agent/independent-recipient`.",
				"[a](dispatch://person/alice@example.com) should see this.",
			} {
				t.Run(issueComments+" serves "+body, func(t *testing.T) {
					sendsBefore := rig.sends.Load()
					served := rig.send(t, http.MethodPost, issueComments, map[string]any{"body": body}, "")
					requireDelegationStatus(t, body, served, http.StatusCreated)
					id := decodeBody[model.Comment](t, served).ID
					awaitBackgroundWrites(t, rig.served)
					if rows := mentionRows(t, id); rows != 0 {
						t.Fatalf("%q recorded %d mentions; want none", body, rows)
					}
					if sends := rig.sends.Load(); sends != sendsBefore {
						t.Fatalf("%q sent %d listener messages; want none", body, sends-sendsBefore)
					}
				})
			}
			t.Run(issueComments+" ordinary session mention", func(t *testing.T) {
				mentioned := map[string]any{"body": "An ordinary mention.", "mentions": []map[string]any{{"target": "session:independent-recipient"}}}
				ordinary := rig.serve(ordinaryCaller.presenting(t, http.MethodPost, issueComments, ordinaryToken, mentioned))
				requireDelegationStatus(t, "ordinary session mention", ordinary, http.StatusCreated)
				attempts := settledCommentDeliveries(t, rig.database, decodeBody[model.Comment](t, ordinary).ID)
				if len(attempts) != 1 || attempts[0].Target != "session:independent-recipient" || attempts[0].State != "sent" {
					t.Fatalf("ordinary session mention deliveries = %+v; want one sent to session:independent-recipient", attempts)
				}
			})
		}
	})

	t.Run("role holder is bound to delegated subject", func(t *testing.T) {
		listener := newRoleRouteListener(t)
		rig := newDelegationAPIRigWithRoles(t, listener)
		own := seedProject(t, rig.brokerTokenRig, "ACME", "Delegated role reply authorization")
		holder := delegationSecondSubject(t, rig, "acme-other-role-holder", ciphertest.DelegationAccount)
		if holder.person != rig.person {
			t.Fatalf("role holder owner = %q; want the subject's owner %q", holder.person, rig.person)
		}
		const role = "acme-delegation-reviewer"
		listener.claim(role, holder.subject, true)
		// A message with no issue may target only a session, so a role-routed reply always has one.
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			t.Run(prefix, func(t *testing.T) {
				var message model.Message
				rig.deliveredMessage(t, func() string {
					message = createIssueMessage(t, rig.handler, own.issue, map[string]any{
						"body": "Only the role's session may answer.", "target": "role:" + role, "delivery": "btw",
					}, "alice")
					return message.ID
				})
				read := rig.asPerson(t, http.MethodGet, "/api/v1/messages/"+message.ID, nil)
				requireDelegationStatus(t, "read role message after delivery", read, http.StatusOK)
				message = decodeBody[struct {
					Message model.Message `json:"message"`
				}](t, read).Message
				if len(message.Deliveries) != 1 || message.Deliveries[0].SessionID != holder.subject || message.Deliveries[0].State != "sent" {
					t.Fatalf("role message deliveries = %+v; want one sent to %q", message.Deliveries, holder.subject)
				}
				suffix := "/reply"
				if prefix == "/api/v2" {
					suffix = "/replies"
				}
				operation := delegationOperation{name: "authorized role holder reply", method: http.MethodPost,
					path: prefix + "/messages/" + message.ID + suffix, kind: "comment", event: "comment.answered",
					body: map[string]any{"attempt": 1, "body": "The session holding the role answers."}}
				before := delegationEffectSnapshot(t, rig)
				replyRefused(t, "another subject's role delivery", rig.send(t, operation.method, operation.path, operation.body, ""))
				delegationUnchanged(t, rig, before, "another subject's role delivery")
				holder.requireRecordedOperation(t, operation, holder.send(t, operation.method, operation.path, operation.body, ""))
			})
		}
	})

	t.Run("strict primary and secondary project targets", func(t *testing.T) {
		rig := newDelegationAPIRig(t)
		own := seedProject(t, rig.brokerTokenRig, "ACME", "Own project text")
		public := seedProject(t, rig.brokerTokenRig, "OTHER", "Other public project")
		private := seedProject(t, rig.brokerTokenRig, "VAULT", "Other private project")
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, "VAULT", "alice", by); err != nil {
			t.Fatal(err)
		}
		if _, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "VAULT", model.ProjectPrivate, by); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			for _, foreign := range []projectFixture{public, private} {
				t.Run(prefix+" "+foreign.key, func(t *testing.T) {
					ownScene, foreignScene := rig.scene(t, own), rig.scene(t, foreign)
					allowed := delegationOperations(prefix, ownScene)
					for index, operation := range delegationOperations(prefix, foreignScene) {
						t.Run(operation.name, func(t *testing.T) {
							settlePendingDocuments(t, rig.database, rig.served)
							before := delegationEffectSnapshot(t, rig)
							refused := rig.send(t, operation.method, operation.path, operation.body, "foreign-project-key")
							if foreign.key == private.key && operation.name == "message delivery reply" {
								// The subject's person does not read VAULT, and a delivery's reply is the
								// session's own write (scopeSession), which no project check judges
								// first: the sight gate answers the message as one nobody holds, so the
								// token cannot tell a delivery of a project it may not read from an id
								// nobody holds (sightPath).
								const nobodysMessage = "2b7f4e1a-9c3d-4e8f-a1b2-c3d4e5f6a7b8"
								missing := rig.send(t, operation.method, strings.Replace(operation.path, foreignScene.delivered, nobodysMessage, 1),
									operation.body, "foreign-project-key")
								if refusal := gateRefusalOf(refused); refused.Code != http.StatusNotFound || refusal.Code != "MESSAGE_NOT_FOUND" {
									t.Fatalf("foreign %s = %d %s; want the gate's 404 MESSAGE_NOT_FOUND", operation.name, refused.Code, refused.Body.String())
								}
								if differences := answerDifferences(refused, missing, strings.NewReplacer(nobodysMessage, foreignScene.delivered)); len(differences) > 0 {
									t.Fatalf("foreign %s and a reply to a message nobody holds: %s", operation.name, strings.Join(differences, "; "))
								}
							} else {
								requireDelegationRefusal(t, "foreign "+operation.name, refused)
							}
							delegationUnchanged(t, rig, before, "foreign "+operation.name)
							control := allowed[index]
							rig.requireRecordedOperation(t, control, rig.send(t, control.method, control.path, control.body, ""))
						})
					}
					for _, reference := range []struct {
						name, path string
						body       map[string]any
					}{
						{"comment parent", prefix + "/issues/" + own.issue + "/comments", map[string]any{"body": "Cross-owner reply.", "reply_to": foreign.comment}},
						{"ask thread", prefix + "/issues/" + own.issue + "/comments", map[string]any{"body": "Cross-owner ask.", "ask_id": foreign.ask}},
						{"issue anchor", prefix + "/issues/" + own.issue + "/comments", map[string]any{"body": "Cross-owner anchor.", "anchor": map[string]any{"artifact": foreign.document, "quote": "A project document."}}},
						{"document parent", prefix + "/artifacts/" + own.document + "/comments", map[string]any{"body": "Cross-owner document reply.", "reply_to": foreignScene.documentComment}},
						{"document anchor", prefix + "/artifacts/" + own.document + "/comments", map[string]any{"body": "Cross-owner document anchor.", "anchor": map[string]any{"artifact": foreign.document, "quote": "A project document."}}},
						{"message parent", prefix + "/issues/" + own.issue + "/messages", map[string]any{"body": "Cross-owner message.", "in_reply_to": foreign.message}},
					} {
						t.Run("secondary "+reference.name, func(t *testing.T) {
							settlePendingDocuments(t, rig.database, rig.served)
							before := delegationEffectSnapshot(t, rig)
							requireDelegationRefusal(t, "foreign secondary "+reference.name, rig.send(t, http.MethodPost, reference.path, reference.body, "foreign-secondary-key"))
							delegationUnchanged(t, rig, before, "foreign secondary "+reference.name)
							control := maps.Clone(reference.body)
							kind, event := "comment", "comment.created"
							switch reference.name {
							case "comment parent":
								control["reply_to"] = ownScene.comment
							case "ask thread":
								control["ask_id"] = ownScene.ask
							case "issue anchor":
								control["anchor"] = map[string]any{"artifact": "spec", "quote": "A passage."}
							case "document parent":
								control["reply_to"] = ownScene.documentComment
							case "document anchor":
								control["anchor"] = map[string]any{"artifact": own.document, "quote": "A project document."}
							case "message parent":
								control["in_reply_to"] = ownScene.message
								kind, event = "message", "comment.created"
							}
							operation := delegationOperation{name: "same-project secondary " + reference.name, method: http.MethodPost,
								path: reference.path, body: control, kind: kind, event: event}
							rig.requireRecordedOperation(t, operation, rig.send(t, operation.method, operation.path, operation.body, ""))
						})
					}
				})
			}
		}
	})

	// The delegated project is private and the subject's person is not on its list, a token the
	// broker's mint can issue (it checks the subject's project against the daemon's alone). A
	// write to one of its documents by id is refused as a write to a document nobody holds is,
	// byte for byte (withinProjectScope's document check answers projectScopeRefusal), so the
	// token cannot tell the project's documents from ids nobody holds.
	t.Run("own private project document hidden from the subject's person", func(t *testing.T) {
		rig := newDelegationAPIRig(t)
		own := seedProject(t, rig.brokerTokenRig, "ACME", "Own private project")
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, "ACME", "alice", by); err != nil {
			t.Fatal(err)
		}
		if _, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "ACME", model.ProjectPrivate, by); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			t.Run(prefix, func(t *testing.T) {
				body := map[string]any{"body": "A remark on a document the subject's person does not read."}
				settlePendingDocuments(t, rig.database, rig.served)
				before := delegationEffectSnapshot(t, rig)
				hidden := rig.send(t, http.MethodPost, prefix+"/artifacts/"+own.document+"/comments", body, "")
				missing := rig.send(t, http.MethodPost, prefix+"/artifacts/"+missingDocument+"/comments", body, "")
				requireDelegationRefusal(t, "a hidden document of the delegated project", hidden)
				if differences := answerDifferences(hidden, missing, strings.NewReplacer(missingDocument, own.document)); len(differences) > 0 {
					t.Fatalf("a hidden document of the delegated project and a document nobody holds: %s", strings.Join(differences, "; "))
				}
				delegationUnchanged(t, rig, before, "a hidden document of the delegated project")
			})
		}
	})
}
