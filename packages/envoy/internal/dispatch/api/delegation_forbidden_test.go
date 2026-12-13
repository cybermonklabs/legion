package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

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
				{"status", http.MethodPatch, prefix + "/issues/" + own.issue, map[string]any{"status": "done"}},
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
							if operation.kind == "message" {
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
							for _, presentedKey := range []string{key, "not a valid idempotency key"} {
								requireDelegationRefusal(t, test.name, rig.send(t, operation.method, operation.path, raw, presentedKey))
								delegationUnchanged(t, rig, before, test.name)
							}
							control := rig.send(t, operation.method, operation.path, operation.body, key)
							requireDelegationStatus(t, "same-project text-only keyed control", control, positive.Code)
							if !replayed(control) || control.Body.String() != positive.Body.String() {
								t.Fatalf("allowed retry did not replay its original actor: %d %s", control.Code, control.Body.String())
							}
						})
					}
				})
			}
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
							requireDelegationRefusal(t, "foreign "+operation.name, rig.send(t, operation.method, operation.path, operation.body, "foreign-project-key"))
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
								kind, event = "message", "message.answered"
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
}
