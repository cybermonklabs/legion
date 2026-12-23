package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func loneCRSessionActor(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

func loneCRWithQuery(path, name, value string) string {
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + url.Values{name: {value}}.Encode()
}

// loneCRSeedAuthor stores session as the author of the row id of table, as a warning build that
// accepted the session's lone CR stored it.
func loneCRSeedAuthor(t *testing.T, rig *loneCRFieldRig, table, id, session string) {
	t.Helper()
	seedExec(t, rig.database, "the author a warning build stored", `update `+table+` set author = jsonb_set(author, '{id}', to_jsonb($2::text)) where id = $1::uuid`, id, session)
}

func loneCREventsChanged(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
	t.Helper()
	assertLoneCRSomeTableChanged(t, "the ordinary write", before, after, "events", "graph_tuples")
}

var (
	loneCRRequireActorVia    = []string{"requireActor", "actorFrom", "recordedActor", "bearerSessionActor"}
	loneCRCorrectionActorVia = []string{"correctionActor", "requireActor", "actorFrom", "recordedActor", "bearerSessionActor"}
	loneCRRequestWriterVia   = []string{"requestWriter", "recordedActor", "bearerSessionActor"}
	loneCRActBodyVia         = []string{"actSessionFromBody", "warnLoneCRActSession"}
)

func loneCRTriples(row, branch string, via ...string) [][3]string {
	triples := make([][3]string, len(via))
	for i, symbol := range via {
		triples[i] = [3]string{row, symbol, branch}
	}
	return triples
}

// The row 1 cases send a body actor.id with the deployment's shared token, which proves no
// session, so each reaches the unbound branch of bearerSessionActor.
var loneCRRow1Cases = []loneCRFieldCase{
	{
		name: "POST /api/v1/issues/{key}/artifacts actor.id json", entryID: "r01-post-api-v1-issues-key-artifacts-actor-id-json",
		row12:      loneCRTriples("1", "json", loneCRRequireActorVia...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "AUP"), "").Key
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{
					"name": "notes-" + loneCRShortID() + ".md", "content": "# Notes\n", "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	},
	loneCRUploadActorCase("multipart-form", "r01-post-api-v1-issues-key-artifacts-form-actor-multipart-form"),
	loneCRUploadActorCase("multipart-query", "r01-post-api-v1-issues-key-artifacts-q-actor-multipart-query"),
	{
		name: "POST /api/v1/issues/{key}/nodes/{id}/state actor.id", entryID: "r01-post-api-v1-issues-key-nodes-id-state-actor-id-no-person-credential",
		row12:      loneCRTriples("1", "no-person-credential", loneCRRequireActorVia...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key, lens := loneCRLens(t, rig)
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPost, statePath(key, lens, "state"), map[string]any{
					"state": graphstore.StateOvertaken, "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	},
	{
		name: "PATCH /api/v2/issues/{key} actor.id plain", entryID: "r01-patch-api-v2-issues-key-actor-id-plain",
		row12:      loneCRTriples("1", "plain", loneCRRequestWriterVia...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "APL"), "").Key
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{
					"title": "Retitled " + uuid.NewString(), "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	},
	{
		name: "PATCH /api/v2/issues/{key} actor.id status-change", entryID: "r01-patch-api-v2-issues-key-actor-id-status-change",
		row12:      loneCRTriples("1", "status-change", loneCRRequestWriterVia...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "ASC"), "").Key
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{
					"status": "todo", "include_children": true, "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	},
	loneCRRewordActorCase(1, "session-writer", "r01-patch-api-v1-asks-id-actor-id-session-writer"),
	loneCRRewordActorCase(2, "reword/session-writer", "r01-patch-api-v2-asks-id-actor-id-reword-session-writer"),
	loneCRAskStateActorCase("resolved", "r01-put-api-v2-asks-id-state-actor-id-state-resolved"),
	loneCRAskStateActorCase("retracted", "r01-put-api-v2-asks-id-state-actor-id-state-retracted"),
	loneCRCommentStateActorCase("accepted", "r01-put-api-v2-comments-id-state-actor-id-state-accepted"),
	loneCRCommentStateActorCase("rejected", "r01-put-api-v2-comments-id-state-actor-id-state-rejected"),
	loneCRCommentStateActorCase("open", "r01-put-api-v2-comments-id-state-actor-id-state-open"),
	{
		name: "PATCH /api/v1/comments/{id} actor.id", entryID: "r01-patch-api-v1-comments-id-actor-id",
		row12:      loneCRTriples("1", "default", loneCRCorrectionActorVia...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "ACM"), "").Key
			id := createdID(t, sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
				"body": "The first words.", "actor": loneCRSessionActor("placeholder-" + loneCRShortID()),
			}))
			if form != loneCRFormOnly {
				loneCRSeedAuthor(t, rig, "comments", id, sent)
			}
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{
					"body": "The second words.", "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	},
	loneCRClaimReleaseCase(1, "issue_claim.go:516", "r01-delete-api-v1-issues-key-claim-actor-id", false),
	loneCRClaimReleaseCase(2, "v2_issues.go:733", "r01-delete-api-v2-issues-key-claim-actor-id", true),
	{
		name: "POST /api/v1/issues/{key}/messages actor.id", entryID: "r01-post-api-v1-issues-key-messages-actor-id",
		row12:      loneCRTriples("1", "default", "messages.go:85", "bearerSessionActor"),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "AMS"), "").Key
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{
					"body": "Status " + uuid.NewString(), "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	},
	{
		name: "POST /api/v1/issues/{key}/handoffs/{phase} actor.id", entryID: "r01-post-api-v1-issues-key-handoffs-phase-actor-id",
		row12:      loneCRTriples("1", "default", "handoffs.go:65", "bearerSessionActor"),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "AHO"), "").Key
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPost, "/api/v1/issues/"+key+"/handoffs/implementer", map[string]any{
					"body": `{"summary":"handed on"}`, "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	},
	{
		// isIssueDaemon admits an unbound body actor only when it is exactly the project's daemon
		// session, so every lone-CR spelling of it is already refused 403 STEP_WRITER: no
		// accepted warning-build form exists for this entry function.
		name:       "PUT /api/v1/issues/{key}/plans/{id} actor.id (the daemon's session)",
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND",
		compat: map[string]loneCRCompatAnswer{
			loneCRFormInterior: {status: http.StatusForbidden, code: contracts.StepWriterCode},
			loneCRFormLeading:  {status: http.StatusForbidden, code: contracts.StepWriterCode},
			loneCRFormTrailing: {status: http.StatusForbidden, code: contracts.StepWriterCode},
			loneCRFormOnly:     {status: http.StatusBadRequest, code: "ACTOR_KIND"},
			loneCRFormLF:       {status: http.StatusForbidden, code: contracts.StepWriterCode},
			loneCRFormCRLF:     {status: http.StatusForbidden, code: contracts.StepWriterCode},
		},
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, _ string) loneCRFieldAttempt {
			project := rig.project(t, "APN")
			key := rig.newIssue(t, project, "").Key
			sent := loneCRSpell(legionDaemonSessionPrefix+project, form)
			return loneCRFieldAttempt{
				sent: sent,
				request: loneCRJSONRequest(t, http.MethodPut, "/api/v1/issues/"+key+"/plans/"+uuid.NewString(),
					defaultPlanBody(loneCRSessionActor(sent), 1), "", "agent-token", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
					assertLoneCRSomeTableChanged(t, "the daemon's plan", before, after, "workflow_nodes")
				},
			}
		},
	},
	{
		// Only a lone CR inside both the path and the body reaches the own-session branch: the
		// path's existing trim makes any other spelling another session, which a credential with
		// no person scope may not act on. The path's own refusal answers first (row 3).
		name: "PUT /api/v1/asks/{id}/followers/{session_id} actor.id own-session", entryID: "r01-put-api-v1-asks-id-followers-session-id-actor-id-own-session",
		row12:      loneCRTriples("1", "own-session", "askFollowerActor", "ask_followers.go:124", "bearerSessionActor"),
		fieldTerms: []string{"session_id"}, code: "FOLLOWER_INPUT", ordinaryStatus: http.StatusNoContent,
		refuses: []string{loneCRFormInterior},
		compat: map[string]loneCRCompatAnswer{
			loneCRFormLeading:  {status: http.StatusForbidden, code: "FOLLOWER_FORBIDDEN"},
			loneCRFormTrailing: {status: http.StatusForbidden, code: "FOLLOWER_FORBIDDEN"},
			loneCRFormOnly:     {status: http.StatusBadRequest, code: "ACTOR_KIND"},
		},
		base: "SIDEAAA-FOLLOWER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "AOS"), "").Key
			ask := openAskAs(t, rig.handler, key, "session-asker", "Ship it "+loneCRShortID()+"?")
			path := sent
			switch form {
			case loneCRFormLeading, loneCRFormTrailing:
				path = strings.TrimSpace(sent)
			case loneCRFormOnly:
				path = "SIDEAAA-FOLLOWER"
			}
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+url.PathEscape(path), map[string]any{
					"actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
					if countRows(t, rig.database, `select count(*) from ask_followers where ask_id = $1::uuid and session_id = $2`, ask, sent) != 1 {
						t.Errorf("the session does not follow the ask under its exact id (digest %s)", loneCRValueDigest(sent))
					}
				},
			}
		},
	},
}

func loneCRUploadActorCase(transport, entry string) loneCRFieldCase {
	field := "form:actor"
	if transport == "multipart-query" {
		field = "?actor"
	}
	return loneCRFieldCase{
		name: "POST /api/v1/issues/{key}/artifacts " + field + " " + transport, entryID: entry,
		row12:      loneCRTriples("1", transport, loneCRRequireActorVia...),
		fieldTerms: []string{"actor"}, code: "ACTOR_KIND", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "AUP"), "").Key
			actor := fmt.Sprintf(`{"kind":"session","id":%q}`, sent)
			path := "/api/v1/issues/" + key + "/artifacts"
			fields := map[string]string{"name": "shot-" + loneCRShortID() + ".bin"}
			if transport == "multipart-query" {
				path += "?" + url.Values{"actor": {actor}}.Encode()
			} else {
				fields["actor"] = actor
			}
			body, bodyType, err := apitest.MultipartUpload(fields, "shot.bin", "application/octet-stream", []byte("payload "+uuid.NewString()))
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, path, body)
			request.Header.Set("Content-Type", bodyType)
			request.Header.Set("Authorization", "Bearer agent-token")
			return loneCRFieldAttempt{request: request, check: loneCREventsChanged}
		},
	}
}

func loneCRLens(t *testing.T, rig *loneCRFieldRig) (key, address string) {
	t.Helper()
	key = rig.newIssue(t, rig.project(t, "ALN"), "# Spec\n\nA passage.\n").Key
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/lenses", map[string]any{
		"on": "dispatch://" + key + "/spec", "kind": graphstore.LensKindPreMortem, "findings": []string{"The cache holds stale reads."},
	}, "alice")
	return key, decodeBody[struct {
		Address string `json:"address"`
	}](t, wantStatus(t, "a person's lens", response, http.StatusCreated)).Address
}

func loneCRRewordActorCase(version int, branch, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "PATCH " + prefix + "/asks/{id} actor.id " + branch, entryID: entry,
		row12:      loneCRTriples("1", branch, loneCRRequireActorVia...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-ASKER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "ARW"), "").Key
			ask := openAskAs(t, rig.handler, key, "placeholder-"+loneCRShortID(), "Ship it "+loneCRShortID()+"?")
			if form != loneCRFormOnly {
				loneCRSeedAuthor(t, rig, "asks", ask, sent)
			}
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPatch, prefix+"/asks/"+ask, map[string]any{
					"question": "Ship it tonight " + loneCRShortID() + "?", "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	}
}

func loneCRAskStateActorCase(state, entry string) loneCRFieldCase {
	return loneCRFieldCase{
		name: "PUT /api/v2/asks/{id}/state actor.id state:" + state, entryID: entry,
		row12:      loneCRTriples("1", "state:"+state, loneCRRequireActorVia...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-ASKER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "AST"), "").Key
			ask := openAskAs(t, rig.handler, key, "placeholder-"+loneCRShortID(), "Ship it "+loneCRShortID()+"?")
			if state == "retracted" && form != loneCRFormOnly {
				loneCRSeedAuthor(t, rig, "asks", ask, sent)
			}
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", map[string]any{
					"state": state, "reason": "Settled in the thread.", "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	}
}

func loneCRSuggestion(t *testing.T, rig *loneCRFieldRig) string {
	t.Helper()
	key := rig.newIssue(t, rig.project(t, "ASG"), "# Spec\n\nThe old words stand here.\n").Key
	return createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": "A better phrasing.", "anchor": map[string]any{"artifact": "spec", "quote": "old words"},
		"suggestion": map[string]string{"replace_with": "new words"},
	}, "alice"))
}

func loneCRResolvedComment(t *testing.T, rig *loneCRFieldRig) string {
	t.Helper()
	key := rig.newIssue(t, rig.project(t, "ARC"), "").Key
	id := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day?"}, "alice"))
	wantStatus(t, "resolve the comment", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}, "alice"), http.StatusOK)
	return id
}

func loneCRCommentStateActorCase(state, entry string) loneCRFieldCase {
	return loneCRFieldCase{
		name: "PUT /api/v2/comments/{id}/state actor.id state:" + state, entryID: entry,
		row12:      loneCRTriples("1", "state:"+state, loneCRCorrectionActorVia...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			id := ""
			if state == "open" {
				id = loneCRResolvedComment(t, rig)
			} else {
				id = loneCRSuggestion(t, rig)
			}
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPut, "/api/v2/comments/"+id+"/state", map[string]any{
					"state": state, "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	}
}

// loneCRClaimReleaseCase releases an issue's claim. A lone-CR spelling releases an issue nobody
// claims, which the warning build answers 200; the ordinary twin first claims the issue as its
// session, so its release appends issue.released.
func loneCRClaimReleaseCase(version int, symbol, entry string, keyed bool) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "DELETE " + prefix + "/issues/{key}/claim actor.id", entryID: entry,
		row12:      loneCRTriples("1", "default", symbol, "bearerSessionActor"),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: keyed,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-HOLDER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "ACL"), "").Key
			claimed := false
			if !slices.Contains(loneCRAllFourRefused, form) {
				wantStatus(t, "move the claimable issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "todo"}, "alice"), http.StatusOK)
				rig.live.set(sent)
				wantStatus(t, "claim as the session", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{"actor": loneCRSessionActor(sent)}), http.StatusOK)
				claimed = true
			}
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodDelete, prefix+"/issues/"+key+"/claim", map[string]any{"actor": loneCRSessionActor(sent)}, "", "agent-token", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
					if claimed && issueEventCount(t, rig.database, key, "issue.released") != 1 {
						t.Error("the holder's release appended no issue.released event")
					}
				},
			}
		},
	}
}

// The delivery retries run on a server whose listener holds session s1 live.
var loneCRRow1DeliveryCases = []loneCRFieldCase{
	loneCRMessageRetryCase(1, "message_delivery.go:47", "r01-post-api-v1-messages-id-deliveries-actor-id"),
	loneCRMessageRetryCase(2, "v2_threads.go:622", "r01-post-api-v2-messages-id-deliveries-actor-id"),
	loneCRCommentRetryCase(1, "comment_delivery.go:569", "r01-post-api-v1-comments-id-deliveries-actor-id"),
	loneCRCommentRetryCase(2, "v2_threads.go:365", "r01-post-api-v2-comments-id-deliveries-actor-id"),
}

func loneCRMessageRetryCase(version int, symbol, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "POST " + prefix + "/messages/{id}/deliveries actor.id", entryID: entry,
		row12:      loneCRTriples("1", "default", symbol, "bearerSessionActor"),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-SENDER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "ADM"), "").Key
			created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{
				"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
			}, "alice")
			message := decodeBody[struct {
				ID string `json:"id"`
			}](t, wantStatus(t, "a targeted message", created, http.StatusCreated)).ID
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPost, prefix+"/messages/"+message+"/deliveries", map[string]any{
					"delivery": "steer", "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
					assertLoneCRProbeChanged(t, "the retry", "listener", before, after)
				},
			}
		},
	}
}

func loneCRCommentRetryCase(version int, symbol, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "POST " + prefix + "/comments/{id}/deliveries actor.id", entryID: entry,
		row12:      loneCRTriples("1", "default", symbol, "bearerSessionActor"),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-SENDER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "ADC"), "").Key
			comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, key, map[string]any{
				"body": "Look at this.", "mentions": []map[string]any{{"target": "session:s1"}},
			}))
			settledCommentDeliveries(t, rig.database, comment.ID)
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPost, prefix+"/comments/"+comment.ID+"/deliveries", map[string]any{
					"delivery": "steer", "actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
					assertLoneCRProbeChanged(t, "the retry", "listener", before, after)
				},
			}
		},
	}
}

var loneCRRow1SubscriberCases = []loneCRFieldCase{
	{
		name: "DELETE /api/v1/issues/{key}/subscribers/{session_id} actor.id own-session", entryID: "r01-delete-api-v1-issues-key-subscribers-session-id-actor-id-own-session",
		row12:      loneCRTriples("1", "own-session", "subscriptionRemover", "subscribers.go:301", "bearerSessionActor"),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", ordinaryStatus: http.StatusNoContent,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-SUBSCRIBER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "ASB"), "").Key
			path := sent
			if form == loneCRFormOnly {
				path = "SIDEAAA-SUBSCRIBER"
			}
			rig.subscribe(path, key)
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/"+url.PathEscape(path), map[string]any{
					"actor": loneCRSessionActor(sent),
				}, "", "agent-token", ""),
				check: loneCREventsChanged,
			}
		},
	},
	{
		// A personal token naming the path's own session in its body returns on the same-session
		// branch (sessionOrPersonActor, ask_followers.go:156, from subscribers.go:302) before
		// actingPerson reads ?session=, so a lone CR there changes nothing.
		name: "DELETE /api/v1/issues/{key}/subscribers/{session_id} own-session with an unused ?session",
		base: "SIDEAAA-UNUSED",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "ASU"), "").Key
			session := "SIDE-OWN-" + loneCRShortID()
			rig.subscribe(session, key)
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodDelete, loneCRWithQuery("/api/v1/issues/"+key+"/subscribers/"+session, "session", sent), map[string]any{
					"actor": loneCRSessionActor(session),
				}, "", rig.personal.Token, ""),
				check: loneCREventsChanged,
			}
		},
		ordinaryStatus: http.StatusNoContent,
	},
}

// The bound branch: a broker token that proves its own session trims and compares the body's
// actor.id, and stores no CR, as it always did.
var loneCRRow1BoundCases = []loneCRFieldCase{
	{
		name: "POST /api/v1/issues/{key}/messages actor.id on a broker token that proves its session",
		compat: map[string]loneCRCompatAnswer{
			loneCRFormInterior: {status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
			loneCRFormOnly:     {status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		},
		forms:          []string{loneCRFormInterior, loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly, loneCRFormOrdinary},
		keyed:          true,
		ordinaryStatus: http.StatusCreated,
		base:           brokerTestSession,
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "ABD"), "").Key
			return loneCRFieldAttempt{
				request: rig.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+key+"/messages", rig.brokerToken, map[string]any{
					"body": "Status " + uuid.NewString(), "actor": loneCRSessionActor(sent),
				}),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
					if got := storedText(t, rig.database, "the message author", `select author->>'id' from messages where issue_key = $1 order by created_at desc limit 1`, key); got != brokerTestSession {
						t.Errorf("the bound branch stored an author other than its proven session (digest %s)", loneCRValueDigest(got))
					}
				},
			}
		},
	},
}

func (rig *loneCRFieldRig) subscribe(session, key string) {
	rig.fakeListener.mu.Lock()
	defer rig.fakeListener.mu.Unlock()
	rig.fakeListener.interests[session] = []string{issueSubscriberBase(key) + ".>"}
}

// A body actor.id with a lone CR, sent with a credential that proves no session, is refused before
// the write, before the access log names the caller and before any row, event, tuple, blob or
// listener send. The bound branch of a broker token keeps its trim and compare, and a route-specific
// writer check that already refuses every lone-CR spelling keeps its answer.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault) to read each request's access-log line.
func TestABodyActorIDWithALoneCRIsRefusedBeforeAnyWrite(t *testing.T) {
	logs := captureLog(t)

	live := &liveRegistry{}
	rig := newLoneCRFieldRig(t, testServerOptions{claimWalkBound: pastTheRun, envoyURL: claimListener(t, live, nil).URL})
	rig.live, rig.logs = live, logs
	runLoneCRFieldCases(t, rig, loneCRRow1Cases)

	sessionsLive := true
	sends := []map[string]any{}
	listener := &loneCRHTTPProbe{}
	listenerServer := httptest.NewServer(listener.wrap(sessionListenerHandler(t, &sessionsLive, &sends)))
	testcleanup.Add(t, listenerServer.Close)
	deliveries := newLoneCRFieldRig(t, testServerOptions{envoyURL: listenerServer.URL, relay: true},
		loneCRFieldProbe{name: "listener", read: func(*testing.T) string { return listener.snapshot() }})
	deliveries.logs = logs
	runLoneCRFieldCases(t, deliveries, loneCRRow1DeliveryCases)

	subscriberURL, subscriberListener := newFakeListener(t, map[string][]string{}, nil)
	subscribers := newLoneCRBrokerFieldRig(t, testServerOptions{envoyURL: subscriberURL},
		loneCRFieldProbe{name: "unsubscribes", read: func(*testing.T) string { return fmt.Sprint(subscriberListener.unsubscribeCalls()) }})
	subscribers.fakeListener, subscribers.logs = subscriberListener, logs
	runLoneCRFieldCases(t, subscribers, loneCRRow1SubscriberCases)

	bound := newLoneCRBrokerFieldRig(t, testServerOptions{})
	bound.logs = logs
	runLoneCRFieldCases(t, bound, loneCRRow1BoundCases)
}

// loneCRActRoute is one route and arm that reads the act session, and how its request is built:
// in ?session= unless actor is set, in which case the route's body actor names it.
type loneCRActRoute struct {
	name, branch        string
	via                 []string
	viaBody, personOnly bool
	// actorFirst: the handler resolves the body actor before the act session (api/asks.go:465, :496).
	actorFirst bool
	// skipsCompare: an equal PUT returns before actSessionFromBody's session compare
	// (v2_asks.go:774, :821), so the warning build takes any body actor.id there, a broker
	// token's interior CR and another session's id included.
	skipsCompare bool
	// approve: the route needs approve, which a confirmed box sign-in's broker token holds.
	approve bool
	// approveOnly: the route's state takes approve but refuses a confirmed box sign-in
	// (CreatesCredentialStates, approve_policy.go:155); the approve-only token reaches it.
	approveOnly    bool
	keyed          bool
	ordinaryStatus int
	personEntry    string
	brokerEntry    string
	otherEntry     string
	// settingsWriter: the route's handler calls settingsWriter, whose own ?session read a token
	// holding settings and not person and the project's controller daemon take; their entries
	// are personEntry's with the credential in place of person-token.
	settingsWriter bool
	prepare        func(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (method, path string, body map[string]any, check func(t *testing.T, before, after loneCRStateSnapshot))
}

func loneCRActCases(routes []loneCRActRoute) []loneCRFieldCase {
	var cases []loneCRFieldCase
	for _, route := range routes {
		field, terms := "?session", []string{"session"}
		if route.viaBody {
			field, terms = "actor.id", []string{"actor.id"}
		}
		credentials := []string{"person-token", "broker-own-session"}
		switch {
		case route.personOnly:
			credentials = credentials[:1]
		case route.skipsCompare:
			credentials = append(credentials, "broker-other-session")
		}
		if route.settingsWriter {
			credentials = append(credentials, "no-person-token", "no-person-own-session")
		}
		for _, credential := range credentials {
			broker := strings.HasPrefix(credential, "broker-")
			entry := route.personEntry
			via := route.via
			row := loneCRFieldCase{
				fieldTerms: terms, code: "ACT_SESSION_INPUT", keyed: route.keyed, ordinaryStatus: route.ordinaryStatus,
				refuses: loneCRAllFourRefused, base: "SIDEAAA-ACTING",
			}
			mismatch := loneCRCompatAnswer{status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"}
			switch {
			case credential == "no-person-token":
				entry, via = strings.TrimSuffix(route.personEntry, "person-token")+credential, []string{"settingsWriter"}
				row.refuses, row.compat = loneCRThreeRefused, loneCROnlyCompat("ACTOR_KIND")
			case credential == "no-person-own-session":
				entry, via = strings.TrimSuffix(route.personEntry, "person-token")+credential, []string{"settingsWriter"}
				row.base = loneCRDaemonSession
				row.forms = []string{loneCRFormInterior, loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly, loneCRFormOrdinary}
				row.refuses = []string{loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly}
				row.compat = map[string]loneCRCompatAnswer{loneCRFormInterior: mismatch}
			case credential == "broker-other-session":
				entry = route.otherEntry
				row.forms = []string{loneCRFormInterior, loneCRFormLeading, loneCRFormTrailing, loneCRFormOrdinary}
				row.refuses = loneCRThreeRefused
			case broker:
				entry = route.brokerEntry
				row.base = brokerTestSession
				row.forms = []string{loneCRFormInterior, loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly, loneCRFormOrdinary}
				row.refuses = []string{loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly}
				row.compat = map[string]loneCRCompatAnswer{loneCRFormInterior: mismatch}
				switch {
				case route.actorFirst && route.viaBody:
					row.refuses = []string{loneCRFormLeading, loneCRFormTrailing}
					row.compat[loneCRFormOnly] = mismatch
				case route.skipsCompare:
					row.refuses, row.compat = loneCRAllFourRefused, nil
				}
			case route.actorFirst && route.viaBody:
				entry, row.code = "", "ACTOR_KIND"
				row.refuses, row.compat = loneCRThreeRefused, loneCROnlyCompat("ACTOR_KIND")
			case route.actorFirst:
				row.forms = []string{loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly, loneCRFormOrdinary, loneCRFormLF, loneCRFormCRLF}
				row.refuses = []string{loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly}
			}
			row.name = route.name + " " + field + " " + route.branch + credential
			row.entryID = entry
			row.row12 = loneCRTriples("2", route.branch+credential, via...)
			row.arrange = func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
				var actor map[string]any
				switch {
				case route.viaBody:
					actor = loneCRSessionActor(sent)
				case route.actorFirst && !broker:
					named := strings.TrimSpace(sent)
					if named == "" {
						named = row.base
					}
					actor = loneCRSessionActor(named)
				}
				method, path, body, check := route.prepare(t, rig, actor)
				if !route.viaBody {
					path = loneCRWithQuery(path, "session", sent)
				}
				var request *http.Request
				switch {
				case credential == "no-person-token":
					request = loneCRJSONRequest(t, method, path, body, "", rig.settingsOnly.Token, "")
				case credential == "no-person-own-session":
					request = rig.caller.presenting(t, method, path, rig.daemonTokenFor(t, loneCRPathProject(t, path)), body)
				case broker:
					token := rig.brokerToken
					switch {
					case route.approve:
						token = rig.approveToken
					case route.approveOnly:
						token = rig.approveOnlyToken
					}
					request = rig.caller.presenting(t, method, path, token, body)
				default:
					request = loneCRJSONRequest(t, method, path, body, "", rig.personal.Token, "")
				}
				return loneCRFieldAttempt{
					request: request,
					check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
						if check != nil {
							check(t, before, after)
						}
					},
				}
			}
			cases = append(cases, row)
		}
	}
	return cases
}

// loneCRDaemonSession is the session the field rig's Legion daemon token proves (liveDaemonToken).
const loneCRDaemonSession = legionDaemonSessionPrefix + brokerTestProject

// loneCRPathProject is the project key a /api/v{1,2}/projects/{key} path names.
func loneCRPathProject(t *testing.T, path string) string {
	t.Helper()
	route, _, _ := strings.Cut(path, "?")
	parts := strings.Split(route, "/")
	if len(parts) < 5 || parts[3] != "projects" {
		t.Fatalf("%s names no project", path)
	}
	return parts[4]
}

func loneCRWithActor(body map[string]any, actor map[string]any) map[string]any {
	if actor != nil {
		body["actor"] = actor
	}
	return body
}

func loneCRChanged(tables ...string) func(t *testing.T, before, after loneCRStateSnapshot) {
	return func(t *testing.T, before, after loneCRStateSnapshot) {
		t.Helper()
		assertLoneCRSomeTableChanged(t, "the ordinary act", before, after, tables...)
	}
}

func loneCRAnsweredAsk(t *testing.T, rig *loneCRFieldRig, declined bool) string {
	t.Helper()
	key := rig.newIssue(t, rig.project(t, "BAN"), "").Key
	ask := openAskAs(t, rig.handler, key, "session-asking", "Which option "+loneCRShortID()+"?")
	if declined {
		wantStatus(t, "the person's decline", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask+"/decline", map[string]any{"note": "No view."}, brokerTestPerson), http.StatusOK)
	} else {
		wantStatus(t, "the person's answer", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"selected": []string{"Yes"}}, brokerTestPerson), http.StatusOK)
	}
	return ask
}

var loneCRRow2Routes = []loneCRActRoute{
	{
		name: "PUT /api/v1/me/issues/{key}/state", via: []string{"actingPerson"},
		personEntry: "r02-put-api-v1-me-issues-key-state-q-session-person-token", brokerEntry: "r02-put-api-v1-me-issues-key-state-q-session-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			key := rig.newIssue(t, rig.project(t, "BST"), "").Key
			return http.MethodPut, "/api/v1/me/issues/" + key + "/state", loneCRWithActor(map[string]any{"pinned": true}, actor), loneCRChanged("events")
		},
	},
	{
		name: "PUT /api/v1/me/issues/{key}/state", via: loneCRActBodyVia, viaBody: true,
		personEntry: "r02-put-api-v1-me-issues-key-state-actor-id-person-token", brokerEntry: "r02-put-api-v1-me-issues-key-state-actor-id-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			key := rig.newIssue(t, rig.project(t, "BST"), "").Key
			return http.MethodPut, "/api/v1/me/issues/" + key + "/state", loneCRWithActor(map[string]any{"pinned": true}, actor), loneCRChanged("events")
		},
	},
	{
		name: "PATCH /api/v2/asks/{id}", branch: "asked_of/", via: []string{"actingPerson"}, keyed: true,
		personEntry: "r02-patch-api-v2-asks-id-q-session-asked-of-person-token", brokerEntry: "r02-patch-api-v2-asks-id-q-session-asked-of-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			key := rig.newIssue(t, rig.project(t, "BAO"), "").Key
			ask := openAskAs(t, rig.handler, key, "session-asking", "Who decides "+loneCRShortID()+"?")
			return http.MethodPatch, "/api/v2/asks/" + ask, map[string]any{"asked_of": "bob"}, loneCRChanged("events")
		},
	},
	// A personal token's body actor must name the trimmed ?session, so an interior CR meets row 1's actor.id refusal first.
	{
		name: "PATCH /api/v2/asks/{id}", branch: "reword/", via: []string{"actingPerson"}, keyed: true, actorFirst: true,
		personEntry: "r02-patch-api-v2-asks-id-q-session-reword-person-token", brokerEntry: "r02-patch-api-v2-asks-id-q-session-reword-broker-own-session",
		prepare: loneCRPersonRewordPrepare,
	},
	// Row 1 answers a personal token's lone-CR actor.id first; a broker's bound branch already answers "\r" 403.
	{
		name: "PATCH /api/v2/asks/{id}", branch: "reword/", via: loneCRActBodyVia, viaBody: true, keyed: true, actorFirst: true,
		personEntry: "r02-patch-api-v2-asks-id-actor-id-reword-person-token", brokerEntry: "r02-patch-api-v2-asks-id-actor-id-reword-broker-own-session",
		prepare: loneCRPersonRewordPrepare,
	},
	{
		name: "PATCH /api/v2/projects/{key}", branch: "default_assignee/", via: []string{"actingPerson"}, keyed: true, settingsWriter: true,
		personEntry: "r02-patch-api-v2-projects-key-q-session-default-assignee-person-token", brokerEntry: "r02-patch-api-v2-projects-key-q-session-default-assignee-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			project := rig.nextProject(t, "BDA")
			rig.seedBrokerController(t, project)
			return http.MethodPatch, "/api/v2/projects/" + project, map[string]any{"default_assignee": "bob"}, loneCRChanged("events")
		},
	},
	{
		name: "PATCH /api/v2/projects/{key}", branch: "proven_sessions/", via: []string{"actingPerson"}, keyed: true, settingsWriter: true,
		personEntry: "r02-patch-api-v2-projects-key-q-session-proven-sessions-person-token", brokerEntry: "r02-patch-api-v2-projects-key-q-session-proven-sessions-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			project := rig.nextProject(t, "BPS")
			rig.seedBrokerController(t, project)
			wantStatus(t, "prove the project's sessions", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": true}, brokerTestPerson), http.StatusOK)
			return http.MethodPatch, "/api/v2/projects/" + project, map[string]any{"proven_sessions": false}, loneCRChanged("events")
		},
	},
	{
		name: "PUT /api/v1/projects/{key}/default-assignee", via: []string{"actingPerson"}, settingsWriter: true,
		personEntry: "r02-put-api-v1-projects-key-default-assignee-q-session-person-token", brokerEntry: "r02-put-api-v1-projects-key-default-assignee-q-session-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			project := rig.nextProject(t, "BDV")
			rig.seedBrokerController(t, project)
			return http.MethodPut, "/api/v1/projects/" + project + "/default-assignee", map[string]any{"assignee": "bob"}, loneCRChanged("events")
		},
	},
	{
		name: "DELETE /api/v1/projects/{key}/proven-sessions", via: []string{"actingPerson"}, settingsWriter: true,
		personEntry: "r02-delete-api-v1-projects-key-proven-sessions-q-session-person-token", brokerEntry: "r02-delete-api-v1-projects-key-proven-sessions-q-session-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			project := rig.nextProject(t, "BDP")
			rig.seedBrokerController(t, project)
			// A project's proven_sessions is false as created, and turning it off again writes
			// nothing, so the ordinary act needs it on to show its write.
			seedExec(t, rig.database, "turn proven sessions on for "+project, `update projects set proven_sessions = true where key = $1`, project)
			return http.MethodDelete, "/api/v1/projects/" + project + "/proven-sessions", nil, loneCRChanged("events")
		},
	},
	{
		name: "DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}", via: []string{"actingPerson"}, settingsWriter: true, ordinaryStatus: http.StatusNoContent,
		personEntry: "r02-delete-api-v1-projects-key-spec-sources-owner-repo-q-session-person-token", brokerEntry: "r02-delete-api-v1-projects-key-spec-sources-owner-repo-q-session-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			project := rig.nextProject(t, "BDS")
			rig.seedBrokerController(t, project)
			seedExec(t, rig.database, "seed the spec source "+project+" deletes", `insert into spec_sources (project_key, repo, branch, created_by)
				values ($1, 'acme/spec', 'main', '{"kind":"system","id":"test"}')`, project)
			return http.MethodDelete, "/api/v1/projects/" + project + "/spec-sources/acme/spec", nil, loneCRChanged("events", "spec_sources")
		},
	},
	{
		name: "PATCH /api/v2/me/marks", branch: "filter/", via: []string{"actingPerson"}, keyed: true,
		personEntry: "r02-patch-api-v2-me-marks-q-session-filter-person-token", brokerEntry: "r02-patch-api-v2-me-marks-q-session-filter-broker-own-session",
		prepare: func(*testing.T, *loneCRFieldRig, map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			return http.MethodPatch, "/api/v2/me/marks", map[string]any{"set": map[string]any{"dismissed": false}}, nil
		},
	},
	{
		name: "PATCH /api/v2/me/marks", branch: "items/", via: []string{"actingPerson"}, keyed: true,
		personEntry: "r02-patch-api-v2-me-marks-q-session-items-person-token", brokerEntry: "r02-patch-api-v2-me-marks-q-session-items-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			key := rig.newIssue(t, rig.project(t, "BMI"), "").Key
			return http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{{"kind": "issue", "id": key, "pinned": true}}}, loneCRChanged("events")
		},
	},
	{
		name: "PATCH /api/v2/me/marks items[]", branch: "items:issue/", via: loneCRActBodyVia, viaBody: true, keyed: true,
		personEntry: "r02-patch-api-v2-me-marks-items-actor-id-items-issue-person-token", brokerEntry: "r02-patch-api-v2-me-marks-items-actor-id-items-issue-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			key := rig.newIssue(t, rig.project(t, "BMI"), "").Key
			item := loneCRWithActor(map[string]any{"kind": "issue", "id": key, "pinned": true}, actor)
			return http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{item}}, loneCRChanged("events")
		},
	},
	loneCRMarkRoute("issue", false, func(t *testing.T, rig *loneCRFieldRig) (string, map[string]any) {
		return rig.newIssue(t, rig.project(t, "BMK"), "").Key, map[string]any{"pinned": true}
	}),
	loneCRMarkRoute("issue", true, func(t *testing.T, rig *loneCRFieldRig) (string, map[string]any) {
		return rig.newIssue(t, rig.project(t, "BMK"), "").Key, map[string]any{"pinned": true}
	}),
	// A broker token may mark only its own session's agent conversation (403 SESSION_SCOPE otherwise).
	loneCRMarkRoute("agent", false, func(*testing.T, *loneCRFieldRig) (string, map[string]any) {
		return brokerTestSession, map[string]any{"pinned": true}
	}),
	loneCRMarkRoute("ask", false, func(t *testing.T, rig *loneCRFieldRig) (string, map[string]any) {
		key := rig.newIssue(t, rig.project(t, "BMK"), "").Key
		return openAskAs(t, rig.handler, key, "session-asking", "Snooze me "+loneCRShortID()+"?"),
			map[string]any{"snoozed_until": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}
	}),
	loneCRMarkRoute("document", false, func(t *testing.T, rig *loneCRFieldRig) (string, map[string]any) {
		key := rig.newIssue(t, rig.project(t, "BMK"), "").Key
		return uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "read-"+loneCRShortID()+".md", "# Read\n").Artifact.ID, map[string]any{"read_version": 1}
	}),
	loneCRMarkRoute("message", false, func(t *testing.T, rig *loneCRFieldRig) (string, map[string]any) {
		key := rig.newIssue(t, rig.project(t, "BMK"), "").Key
		return createIssueMessage(t, rig.handler, key, map[string]any{"body": "A message " + loneCRShortID()}, brokerTestPerson).ID, map[string]any{"dismissed": false}
	}),
	loneCRMarkRoute("thread", false, func(t *testing.T, rig *loneCRFieldRig) (string, map[string]any) {
		key := rig.newIssue(t, rig.project(t, "BMK"), "").Key
		comment := createThreadComment(t, rig.handler, key, map[string]any{"body": "A thread " + loneCRShortID()}, brokerTestPerson)
		return comment.ID, map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339)}
	}),
	{
		name: "PUT /api/v1/asks/{id}/followers/{session_id}", branch: "other-session/", via: []string{"askFollowerActor", "actingPerson"}, ordinaryStatus: http.StatusNoContent,
		personEntry: "r02-put-api-v1-asks-id-followers-session-id-q-session-other-session-person-token", brokerEntry: "r02-put-api-v1-asks-id-followers-session-id-q-session-other-session-broker-own-session",
		prepare: loneCRFollowOtherPrepare,
	},
	{
		name: "PUT /api/v1/asks/{id}/followers/{session_id}", branch: "other-session/", via: []string{"askFollowerActor", "actSessionFromBody", "warnLoneCRActSession"}, viaBody: true, ordinaryStatus: http.StatusNoContent,
		personEntry: "r02-put-api-v1-asks-id-followers-session-id-actor-id-other-session-person-token", brokerEntry: "r02-put-api-v1-asks-id-followers-session-id-actor-id-other-session-broker-own-session",
		prepare: loneCRFollowOtherPrepare,
	},
	{
		name: "POST /api/v1/issues/{key}/nodes/{id}/state", branch: "person-credential/", via: []string{"actingPerson"}, keyed: true,
		personEntry: "r02-post-api-v1-issues-key-nodes-id-state-q-session-person-credential-person-token", brokerEntry: "r02-post-api-v1-issues-key-nodes-id-state-q-session-person-credential-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			key, lens := loneCRLens(t, rig)
			return http.MethodPost, statePath(key, lens, "state"), map[string]any{"state": graphstore.StateOvertaken}, loneCRChanged("graph_tuples", "events")
		},
	},
	loneCRCommentStateRoute("open"),
	loneCRCommentStateRoute("accepted"),
	loneCRCommentStateRoute("rejected"),
	loneCRAskStateRoute("answered", false),
	loneCRAskStateRoute("answered", true),
	loneCRAskStateRoute("declined", false),
	loneCRAskStateRoute("declined", true),
	loneCRAskCloseRoute("/api/v1", "resolved", false),
	loneCRAskCloseRoute("/api/v1", "resolved", true),
	loneCRAskCloseRoute("/api/v2", "resolved", false),
	loneCRAskCloseRoute("/api/v2", "resolved", true),
	loneCRAskCloseRoute("/api/v2", "retracted", false),
	loneCRAskCloseRoute("/api/v2", "retracted", true),
	{
		name: "PUT /api/v2/asks/{id}/state an equal answer (no-op compare)", branch: "state:answered/unchanged/", via: []string{"warnLoneCRActSession"}, viaBody: true, keyed: true, skipsCompare: true,
		personEntry: "r02-put-api-v2-asks-id-state-actor-id-state-answered-unchanged-person-token",
		brokerEntry: "r02-put-api-v2-asks-id-state-actor-id-state-answered-unchanged-broker-own-session",
		otherEntry:  "r02-put-api-v2-asks-id-state-actor-id-state-answered-unchanged-broker-other-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			ask := loneCRAnsweredAsk(t, rig, false)
			return http.MethodPut, "/api/v2/asks/" + ask + "/state", loneCRWithActor(map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, actor), loneCRUnchangedApartFromKeys
		},
	},
	{
		name: "PUT /api/v2/asks/{id}/state an equal decline (no-op compare)", branch: "state:declined/unchanged/", via: []string{"warnLoneCRActSession"}, viaBody: true, keyed: true, skipsCompare: true,
		personEntry: "r02-put-api-v2-asks-id-state-actor-id-state-declined-unchanged-person-token",
		brokerEntry: "r02-put-api-v2-asks-id-state-actor-id-state-declined-unchanged-broker-own-session",
		otherEntry:  "r02-put-api-v2-asks-id-state-actor-id-state-declined-unchanged-broker-other-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			ask := loneCRAnsweredAsk(t, rig, true)
			return http.MethodPut, "/api/v2/asks/" + ask + "/state", loneCRWithActor(map[string]any{"state": "declined", "reason": "No view."}, actor), loneCRUnchangedApartFromKeys
		},
	},
	loneCRCredentialStateRoute("approved", true),
	loneCRCredentialStateRoute("denied", true),
	loneCRCredentialStateRoute("dismissed", false),
	{
		name: "PUT /api/v2/issues/{key}/decisions/{block_id}/state", branch: "state:kept/", via: []string{"actingPerson"}, keyed: true, approve: true,
		personEntry: "r02-put-api-v2-issues-key-decisions-block-id-state-q-session-state-kept-person-token", brokerEntry: "r02-put-api-v2-issues-key-decisions-block-id-state-q-session-state-kept-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			key := rig.newIssue(t, rig.project(t, "BKP"), "A spec.\n").Key
			block := "keep-" + loneCRShortID()
			uploaded := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{
				"name": "choices-" + loneCRShortID() + ".md", "actor": sessionActor(),
				"content": ":::decision{#" + block + "}\nKeep this decision for its reason.\n:::\n",
			})
			wantStatus(t, "the agent's decision", uploaded, http.StatusCreated)
			decision := decisionAtBlock(t, readIssueDecisions(t, rig.handler, key), block)
			return http.MethodPut, "/api/v2/issues/" + key + "/decisions/" + decision.BlockID + "/state",
				map[string]any{"state": "kept", "text_sha256": decision.TextSHA256}, loneCRChanged("events", "graph_tuples")
		},
	},
}

func loneCRUnchangedApartFromKeys(t *testing.T, before, after loneCRStateSnapshot) {
	t.Helper()
	assertLoneCRSnapshotUnchanged(t, "an equal PUT", before, after, loneCRKeyTables...)
}

func loneCRPersonRewordPrepare(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
	t.Helper()
	key := rig.newIssue(t, rig.project(t, "BRW"), "").Key
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": "Ship it " + loneCRShortID() + "?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, brokerTestPerson)
	ask := createdID(t, created)
	return http.MethodPatch, "/api/v2/asks/" + ask, loneCRWithActor(map[string]any{"question": "Ship it tonight " + loneCRShortID() + "?"}, actor), loneCRChanged("events")
}

func loneCRFollowOtherPrepare(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
	t.Helper()
	key := rig.newIssue(t, rig.project(t, "BFO"), "").Key
	ask := openAskAs(t, rig.handler, key, "session-asking", "Follow me "+loneCRShortID()+"?")
	var body map[string]any
	if actor != nil {
		body = map[string]any{"actor": actor}
	}
	return http.MethodPut, "/api/v1/asks/" + ask + "/followers/session-other-" + loneCRShortID(), body, loneCRChanged("ask_followers")
}

func loneCRMarkRoute(kind string, viaBody bool, target func(t *testing.T, rig *loneCRFieldRig) (string, map[string]any)) loneCRActRoute {
	route := loneCRActRoute{
		name: "PATCH /api/v2/me/marks/{kind}/{id}", branch: "kind:" + kind + "/", via: []string{"actingPerson"}, viaBody: viaBody, keyed: true,
		personEntry: "r02-patch-api-v2-me-marks-kind-id-q-session-kind-" + kind + "-person-token",
		brokerEntry: "r02-patch-api-v2-me-marks-kind-id-q-session-kind-" + kind + "-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			id, body := target(t, rig)
			return http.MethodPatch, "/api/v2/me/marks/" + kind + "/" + id, loneCRWithActor(body, actor), nil
		},
	}
	if viaBody {
		route.via = loneCRActBodyVia
		route.personEntry = "r02-patch-api-v2-me-marks-kind-id-actor-id-kind-" + kind + "-person-token"
		route.brokerEntry = "r02-patch-api-v2-me-marks-kind-id-actor-id-kind-" + kind + "-broker-own-session"
	}
	return route
}

func loneCRCommentStateRoute(state string) loneCRActRoute {
	return loneCRActRoute{
		name: "PUT /api/v2/comments/{id}/state", branch: "state:" + state + "/", via: []string{"correctionActor", "actingPerson"}, keyed: true, personOnly: true,
		personEntry: "r02-put-api-v2-comments-id-state-q-session-state-" + state + "-person-token",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			id := ""
			if state == "open" {
				id = loneCRResolvedComment(t, rig)
			} else {
				id = loneCRSuggestion(t, rig)
			}
			return http.MethodPut, "/api/v2/comments/" + id + "/state", map[string]any{"state": state}, loneCRChanged("events")
		},
	}
}

func loneCRAskStateRoute(state string, viaBody bool) loneCRActRoute {
	route := loneCRActRoute{
		name: "PUT /api/v2/asks/{id}/state", branch: "state:" + state + "/", via: []string{"actingPerson"}, viaBody: viaBody, keyed: true,
		personEntry: "r02-put-api-v2-asks-id-state-q-session-state-" + state + "-person-token",
		brokerEntry: "r02-put-api-v2-asks-id-state-q-session-state-" + state + "-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			key := rig.newIssue(t, rig.project(t, "BAS"), "").Key
			ask := openAskAs(t, rig.handler, key, "session-asking", "Which option "+loneCRShortID()+"?")
			body := map[string]any{"state": state, "selected": []string{"Yes"}, "expected_edited_at": nil}
			if state == "declined" {
				body = map[string]any{"state": state, "reason": "No view."}
			}
			return http.MethodPut, "/api/v2/asks/" + ask + "/state", loneCRWithActor(body, actor), loneCRChanged("events")
		},
	}
	if viaBody {
		route.via = loneCRActBodyVia
		route.personEntry = "r02-put-api-v2-asks-id-state-actor-id-state-" + state + "-person-token"
		route.brokerEntry = "r02-put-api-v2-asks-id-state-actor-id-state-" + state + "-broker-own-session"
	}
	return route
}

// loneCRAskCloseRoute is a person-scope credential's close of an ask another session asked, which
// askCloser records as the person through actingPerson and actSessionFromBody, after requireActor
// has read the body actor (actorFirst): POST /api/v1/asks/{id}/resolve, or the resolved or
// retracted arm of PUT /api/v2/asks/{id}/state.
func loneCRAskCloseRoute(prefix, state string, viaBody bool) loneCRActRoute {
	route := loneCRActRoute{
		name: "POST /api/v1/asks/{id}/resolve", branch: "other-session-ask/", via: []string{"actingPerson"}, viaBody: viaBody, keyed: true, actorFirst: true,
		personEntry: "r02-post-api-v1-asks-id-resolve-q-session-other-session-ask-person-token",
		brokerEntry: "r02-post-api-v1-asks-id-resolve-q-session-other-session-ask-broker-own-session",
	}
	if prefix == "/api/v2" {
		route.name, route.branch = "PUT /api/v2/asks/{id}/state", "state:"+state+"/other-session-ask/"
		route.personEntry = "r02-put-api-v2-asks-id-state-q-session-state-" + state + "-other-session-ask-person-token"
		route.brokerEntry = "r02-put-api-v2-asks-id-state-q-session-state-" + state + "-other-session-ask-broker-own-session"
	}
	if viaBody {
		route.via = loneCRActBodyVia
		route.personEntry = strings.Replace(route.personEntry, "-q-session-", "-actor-id-", 1)
		route.brokerEntry = strings.Replace(route.brokerEntry, "-q-session-", "-actor-id-", 1)
	}
	route.prepare = func(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
		key := rig.newIssue(t, rig.project(t, "BAC"), "").Key
		ask := openAskAs(t, rig.handler, key, "session-asking", "Which option "+loneCRShortID()+"?")
		if prefix == "/api/v1" {
			return http.MethodPost, "/api/v1/asks/" + ask + "/resolve", loneCRWithActor(map[string]any{"kind": state, "reason": "Settled elsewhere."}, actor), loneCRChanged("events")
		}
		return http.MethodPut, "/api/v2/asks/" + ask + "/state", loneCRWithActor(map[string]any{"state": state, "reason": "Settled elsewhere."}, actor), loneCRChanged("events")
	}
	return route
}

func loneCRCredentialStateRoute(state string, approveOnly bool) loneCRActRoute {
	return loneCRActRoute{
		name: "PUT /api/v2/credential-requests/{id}/state", branch: "state:" + state + "/", via: []string{"actingPerson", "noteActingAgent"}, keyed: true, approveOnly: approveOnly,
		personEntry: "r02-put-api-v2-credential-requests-id-state-q-session-state-" + state + "-person-token",
		brokerEntry: "r02-put-api-v2-credential-requests-id-state-q-session-state-" + state + "-broker-own-session",
		prepare: func(*testing.T, *loneCRFieldRig, map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			return http.MethodPut, "/api/v2/credential-requests/rec-" + loneCRShortID() + "/state", map[string]any{"state": state},
				func(t *testing.T, before, after loneCRStateSnapshot) {
					assertLoneCRProbeChanged(t, "the decision's relay", "broker relays", before, after)
				}
		},
	}
}

// loneCRReaderRoutes read ?session first through the shared reader, ahead of the check of who may
// write, which refuses every token on the members route 403 ADMIN_REQUIRED. A broker token holds no
// run grant (going_grant.go:69-74), so the run's create takes a personal token alone, and its
// broker branches are TestABrokerTokensLoneCRRunIsLeftToTheRunGrant's.
var loneCRReaderRoutes = []loneCRActRoute{
	{
		name: "POST /api/v2/going-runs", via: []string{"actingPerson"}, keyed: true, personOnly: true, ordinaryStatus: http.StatusCreated,
		personEntry: "r02-post-api-v2-going-runs-q-session-person-token",
		prepare: func(*testing.T, *loneCRFieldRig, map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			return http.MethodPost, "/api/v2/going-runs", map[string]any{"words": "Which way does run " + loneCRShortID() + " go?"}, loneCRChanged("going_runs")
		},
	},
	{
		name: "PUT /api/v2/going-runs/{id}/state", via: []string{"actingPersonWithCredential"}, keyed: true,
		personEntry: "r02-put-api-v2-going-runs-id-state-q-session-person-token", brokerEntry: "r02-put-api-v2-going-runs-id-state-q-session-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			return http.MethodPut, "/api/v2/going-runs/" + loneCRGoingRun(t, rig) + "/state", map[string]any{"state": "stopped"}, loneCRChanged("going_runs")
		},
	},
	{
		name: "PUT /api/v2/members/{email}", via: []string{"actingPerson"}, keyed: true, approve: true, ordinaryStatus: http.StatusForbidden,
		personEntry: "r02-put-api-v2-members-email-q-session-person-token", brokerEntry: "r02-put-api-v2-members-email-q-session-broker-own-session",
		prepare: func(*testing.T, *loneCRFieldRig, map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			return http.MethodPut, "/api/v2/members/member-" + loneCRShortID() + "@example.com", map[string]any{"member_kind": "full"}, nil
		},
	},
	{
		name: "PUT /api/v2/projects/{key}/access", via: []string{"actingPerson"}, keyed: true, approve: true,
		personEntry: "r02-put-api-v2-projects-key-access-q-session-person-token", brokerEntry: "r02-put-api-v2-projects-key-access-q-session-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			return http.MethodPut, "/api/v2/projects/" + loneCROwnedProject(t, rig) + "/access", map[string]any{"visibility": model.ProjectPublic}, loneCRChanged("events")
		},
	},
	{
		name: "PUT /api/v2/projects/{key}/access/persons/{email}", via: []string{"actingPerson"}, keyed: true, approve: true,
		personEntry: "r02-put-api-v2-projects-key-access-persons-email-q-session-person-token", brokerEntry: "r02-put-api-v2-projects-key-access-persons-email-q-session-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			return http.MethodPut, "/api/v2/projects/" + loneCROwnedProject(t, rig) + "/access/persons/listed-" + loneCRShortID() + "@example.com", nil, loneCRChanged("project_access")
		},
	},
	{
		name: "DELETE /api/v2/projects/{key}/access/persons/{email}", via: []string{"actingPerson"}, keyed: true, approve: true,
		personEntry: "r02-delete-api-v2-projects-key-access-persons-email-q-session-person-token", brokerEntry: "r02-delete-api-v2-projects-key-access-persons-email-q-session-broker-own-session",
		prepare: func(t *testing.T, rig *loneCRFieldRig, _ map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
			path := "/api/v2/projects/" + loneCROwnedProject(t, rig) + "/access/persons/listed-" + loneCRShortID() + "@example.com"
			wantStatus(t, "list the person the removal takes off", dispatchRequest(t, rig.handler, http.MethodPut, path, nil, brokerTestPerson), http.StatusOK)
			return http.MethodDelete, path, nil, loneCRChanged("project_access")
		},
	},
}

// loneCRGoingRun is a run the person queued with their own sign-in, which their tokens may stop.
func loneCRGoingRun(t *testing.T, rig *loneCRFieldRig) string {
	t.Helper()
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/going-runs", map[string]any{"words": "Which way does run " + loneCRShortID() + " go?"}, brokerTestPerson)
	wantStatus(t, "queue the person's run", created, http.StatusCreated)
	var run struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &run); err != nil || run.ID == "" {
		t.Fatalf("read the queued run: %v (%s)", err, created.Body.String())
	}
	return run.ID
}

// loneCROwnedProject is a fresh project the person owns, so their tokens may change its access.
func loneCROwnedProject(t *testing.T, rig *loneCRFieldRig) string {
	t.Helper()
	key := rig.nextProject(t, "BPA")
	seedExec(t, rig.database, "the project's owner", `update projects set owner = $2 where key = $1`, key, brokerTestPerson)
	return key
}

var loneCRRow2Cases = loneCRActCases(slices.Concat(loneCRRow2Routes, loneCRReaderRoutes))

// loneCRRow1SettingsCases send a body actor.id on the writes that hold their writer to the settings
// scope, under a personal token of the person's that proves no session and holds settings: each
// reaches bearerSessionActor's unbound branch, which the shared token, holding no scope, no longer
// reaches there.
var loneCRRow1SettingsCases = []loneCRFieldCase{
	loneCRSettingsActorCase(1, http.MethodPut, "/settings/new-issue", http.StatusOK),
	loneCRSettingsActorCase(2, http.MethodPut, "/settings/new-issue", http.StatusOK),
	loneCRSettingsActorCase(1, http.MethodDelete, "/settings/new-issue", http.StatusNoContent),
	loneCRSettingsActorCase(2, http.MethodDelete, "/settings/new-issue", http.StatusNoContent),
	loneCRSettingsActorCase(1, http.MethodDelete, "/projects/{key}/legion/daemon", http.StatusNoContent),
	loneCRSettingsActorCase(2, http.MethodDelete, "/projects/{key}/legion/daemon", http.StatusNoContent),
	loneCRPatchNoPersonActorCase("default_assignee"),
	loneCRPatchNoPersonActorCase("proven_sessions"),
}

// loneCRPatchNoPersonActorCase is the body actor.id row of PATCH /api/v2/projects/{key}'s settings
// arm under the person's token holding settings and not person, whose body actor settingsWriter
// hands requireActor (v2_projects.go:166-167).
func loneCRPatchNoPersonActorCase(arm string) loneCRFieldCase {
	branch := arm + "/no-person-token"
	return loneCRFieldCase{
		name: "PATCH /api/v2/projects/{key} actor.id " + branch, entryID: "r01-patch-api-v2-projects-key-actor-id-" + strings.ReplaceAll(arm, "_", "-") + "-no-person-token",
		row12:      loneCRTriples("1", branch, append([]string{"settingsWriter"}, loneCRRequireActorVia...)...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			project := rig.nextProject(t, "BNP")
			body := map[string]any{"default_assignee": "bob"}
			if arm == "proven_sessions" {
				wantStatus(t, "prove the project's sessions", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": true}, brokerTestPerson), http.StatusOK)
				body = map[string]any{"proven_sessions": false}
			}
			body["actor"] = loneCRSessionActor(sent)
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPatch, "/api/v2/projects/"+project, body, "", rig.settingsOnly.Token, ""),
				check:   loneCREventsChanged,
			}
		},
	}
}

// loneCRSettingsActorCase is the body actor.id row of a settings write: the new-issue writes, keyed
// at /api/v2, and the legion daemon's removal, an OfINFRA979 row keyed at neither version, which
// records its actor through recordedActor and needs a daemon to remove.
func loneCRSettingsActorCase(version int, method, pattern string, ordinary int) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	legion := strings.HasSuffix(pattern, "/legion/daemon")
	via, table := loneCRRequireActorVia, "new_issue_settings"
	if legion {
		via, table = []string{"recordedActor", "bearerSessionActor"}, "legion_settings"
	}
	slug := strings.NewReplacer("/", "-", "{", "", "}", "").Replace(strings.TrimPrefix(pattern, "/"))
	return loneCRFieldCase{
		name: method + " " + prefix + pattern + " actor.id", entryID: fmt.Sprintf("r01-%s-api-v%d-%s-actor-id", strings.ToLower(method), version, slug),
		row12:      loneCRTriples("1", "default", via...),
		fieldTerms: []string{"actor.id"}, code: "ACTOR_KIND", keyed: version == 2 && !legion, ordinaryStatus: ordinary,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("ACTOR_KIND"), base: "SIDEAAA-WRITER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			path := prefix + pattern
			body := map[string]any{"actor": loneCRSessionActor(sent)}
			switch {
			case legion:
				project := rig.nextProject(t, "BLD")
				nameLegionDaemon(t, rig.handler, project, "http://legion-"+strings.ToLower(project)+".internal:13370")
				path = strings.Replace(path, "{key}", project, 1)
			case method == http.MethodPut:
				body["label"], body["session"] = "Keyed new-issue label", ""
			default:
				wantStatus(t, "store the new-issue settings the removal takes", dispatchRequest(t, rig.handler, http.MethodPut, prefix+pattern,
					map[string]any{"label": "Removed new-issue label", "session": ""}, brokerTestPerson), http.StatusOK)
			}
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, method, path, body, "", rig.personal.Token, ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
					assertLoneCRSomeTableChanged(t, "the ordinary write", before, after, table)
				},
			}
		},
	}
}

var loneCRRow2SubscriberCases = loneCRActCases([]loneCRActRoute{
	{
		name: "DELETE /api/v1/issues/{key}/subscribers/{session_id}", branch: "other-session/", via: []string{"subscriptionRemover", "actingPerson"}, ordinaryStatus: http.StatusNoContent,
		personEntry: "r02-delete-api-v1-issues-key-subscribers-session-id-q-session-other-session-person-token",
		brokerEntry: "r02-delete-api-v1-issues-key-subscribers-session-id-q-session-other-session-broker-own-session",
		prepare:     loneCRUnsubscribeOtherPrepare,
	},
	{
		// The body actor names a session other than the path's, so the session resolution
		// answers another writer, or for a lone CR alone an error, and the person scope falls
		// back to the person's act.
		name: "DELETE /api/v1/issues/{key}/subscribers/{session_id}", branch: "other-session/", via: []string{"subscriptionRemover", "actSessionFromBody", "warnLoneCRActSession"}, viaBody: true, ordinaryStatus: http.StatusNoContent,
		personEntry: "r02-delete-api-v1-issues-key-subscribers-session-id-actor-id-other-session-person-token",
		brokerEntry: "r02-delete-api-v1-issues-key-subscribers-session-id-actor-id-other-session-broker-own-session",
		prepare:     loneCRUnsubscribeOtherPrepare,
	},
})

func loneCRUnsubscribeOtherPrepare(t *testing.T, rig *loneCRFieldRig, actor map[string]any) (string, string, map[string]any, func(*testing.T, loneCRStateSnapshot, loneCRStateSnapshot)) {
	t.Helper()
	key := rig.newIssue(t, rig.project(t, "BSB"), "").Key
	other := "session-other-" + loneCRShortID()
	rig.subscribe(other, key)
	var body map[string]any
	if actor != nil {
		body = map[string]any{"actor": actor}
	}
	return http.MethodDelete, "/api/v1/issues/" + key + "/subscribers/" + other, body, loneCRChanged("events")
}

// The act-session reads keep their exact answer: a lone CR in ?session= is answered on a GET or
// HEAD as the warning build answers it.
var loneCRRow2ReadCases = []loneCRFieldCase{
	loneCRActReadCase(http.MethodGet, false),
	loneCRActReadCase(http.MethodHead, false),
	loneCRActReadCase(http.MethodGet, true),
	loneCRActReadCase(http.MethodHead, true),
}

func loneCRActReadCase(method string, broker bool) loneCRFieldCase {
	row := loneCRFieldCase{
		name: method + " /api/v1/me/state ?session (an act-session read)",
		base: "SIDEAAA-READER",
	}
	if broker {
		row.name += " on a broker token that proves its session"
		row.base = brokerTestSession
		row.forms = []string{loneCRFormInterior, loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly, loneCRFormOrdinary}
		row.compat = map[string]loneCRCompatAnswer{loneCRFormInterior: {status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"}}
		row.compatNoKeyEcho = true
	}
	row.arrange = func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
		path := loneCRWithQuery("/api/v1/me/state", "session", sent)
		request := loneCRJSONRequest(t, method, path, nil, "", rig.personal.Token, "")
		if broker {
			request = rig.caller.presenting(t, method, path, rig.brokerToken, nil)
		}
		return loneCRFieldAttempt{
			request: request,
			check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
				assertLoneCRSnapshotUnchanged(t, "an act-session read", before, after)
			},
		}
	}
	return row
}

// A lone CR in the act session, in ?session= or in a body actor.id an agent names for its person,
// is refused on every write that reads it, for a personal token and for a broker token naming its
// own session with a CR around it; a broker token naming another session keeps its 403. The reads
// answer as they did. The equal-answer no-op compare, which skips the write, still refuses it.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault) to read each request's access-log line, where noteActingAgent would name the act's session.
func TestAnActSessionWithALoneCRIsRefusedOnWritesAndReadOnReads(t *testing.T) {
	logs := captureLog(t)
	broker := newFakeBrokerRig(t)
	rig := newLoneCRBrokerFieldRig(t, testServerOptions{agentSecretsURL: broker.server.URL},
		loneCRFieldProbe{name: "broker relays", read: func(*testing.T) string {
			broker.mu.Lock()
			defer broker.mu.Unlock()
			return fmt.Sprint(len(broker.relays))
		}})
	rig.logs = logs
	runLoneCRFieldCases(t, rig, loneCRRow2Cases)
	runLoneCRFieldCases(t, rig, loneCRRow1SettingsCases)
	runLoneCRFieldCases(t, rig, loneCRRow2ReadCases)

	subscriberURL, subscriberListener := newFakeListener(t, map[string][]string{}, nil)
	subscribers := newLoneCRBrokerFieldRig(t, testServerOptions{envoyURL: subscriberURL},
		loneCRFieldProbe{name: "unsubscribes", read: func(*testing.T) string { return fmt.Sprint(subscriberListener.unsubscribeCalls()) }})
	subscribers.fakeListener, subscribers.logs = subscriberListener, logs
	runLoneCRFieldCases(t, subscribers, loneCRRow2SubscriberCases)
}

func loneCRFollowerPathCase(method, pattern, entry string, keyed bool, ordinary int) loneCRFieldCase {
	row := loneCRFieldCase{
		name: method + " " + pattern + " path:session_id", entryID: entry,
		fieldTerms: []string{"session_id"}, code: "FOLLOWER_INPUT", keyed: keyed, ordinaryStatus: ordinary,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("FOLLOWER_INPUT"), base: "SIDEAAA-FOLLOWER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.fixtures["follower issue"]
			if key == "" {
				key = rig.newIssue(t, rig.project(t, "FLW"), "").Key
				rig.fixtures["follower issue"] = key
			}
			stored := strings.TrimSpace(sent)
			var target, check string
			if strings.Contains(pattern, "/comments/") {
				target = createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day " + loneCRShortID() + "?"}, "alice"))
				check = `select count(*) from comment_thread_follows where comment_id = $1::uuid and session_id = $2 and follows = ` + fmt.Sprint(method == http.MethodPut)
			} else {
				target = openAskAs(t, rig.handler, key, "session-asker", "Ship it "+loneCRShortID()+"?")
				check = `select count(*) from ask_followers where ask_id = $1::uuid and session_id = $2`
				if method == http.MethodDelete && stored != "" {
					seedExec(t, rig.database, "the follower an unfollow names", `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`, target, stored)
				}
			}
			path := strings.ReplaceAll(strings.ReplaceAll(pattern, "{id}", target), "{session_id}", url.PathEscape(sent))
			want := int64(1)
			if method == http.MethodDelete && !strings.Contains(pattern, "/comments/") {
				want = 0
			}
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, method, path, nil, "alice", "", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
					if got := countRows(t, rig.database, check, target, stored); got != want {
						t.Errorf("rows under the existing trim of the path's session = %d, want %d (digest %s)", got, want, loneCRValueDigest(sent))
					}
				},
			}
		},
	}
	if keyed {
		// A keyed path that is only a lone CR is refused before its key is claimed, by an entry of
		// its own (loneCRFollowerBlankPathCase).
		row.forms = slices.DeleteFunc(slices.Clone(loneCRStandardForms), func(form string) bool { return form == loneCRFormOnly })
		row.compat = nil
	}
	return row
}

// loneCRFollowerBlankPathCase sends a keyed follower route a path session_id that is only a lone
// CR, and requires its refusal before the key is claimed, with no key row, follower row or event:
// the route's blank-id refusal answers it only after the claim, and the key's row would hold the
// path as sent.
func loneCRFollowerBlankPathCase(method, pattern, entry string, ordinary int) loneCRFieldCase {
	row := loneCRFollowerPathCase(method, pattern, entry, true, ordinary)
	row.name += " blank but for a lone CR"
	row.forms, row.refuses = []string{loneCRFormOnly}, []string{loneCRFormOnly}
	return row
}

var loneCRRow3Cases = []loneCRFieldCase{
	loneCRFollowerPathCase(http.MethodPut, "/api/v1/asks/{id}/followers/{session_id}", "r03-put-api-v1-asks-id-followers-session-id-path-session-id", false, http.StatusNoContent),
	loneCRFollowerPathCase(http.MethodDelete, "/api/v1/asks/{id}/followers/{session_id}", "r03-delete-api-v1-asks-id-followers-session-id-path-session-id", false, http.StatusNoContent),
	loneCRFollowerPathCase(http.MethodPut, "/api/v2/asks/{id}/followers/{session_id}", "r03-put-api-v2-asks-id-followers-session-id-path-session-id", true, http.StatusOK),
	loneCRFollowerBlankPathCase(http.MethodPut, "/api/v2/asks/{id}/followers/{session_id}", "r03-put-api-v2-asks-id-followers-session-id-path-session-id-blank", http.StatusOK),
	loneCRFollowerPathCase(http.MethodDelete, "/api/v2/asks/{id}/followers/{session_id}", "r03-delete-api-v2-asks-id-followers-session-id-path-session-id", true, http.StatusNoContent),
	loneCRFollowerBlankPathCase(http.MethodDelete, "/api/v2/asks/{id}/followers/{session_id}", "r03-delete-api-v2-asks-id-followers-session-id-path-session-id-blank", http.StatusNoContent),
	loneCRFollowerPathCase(http.MethodPut, "/api/v1/comments/{id}/followers/{session_id}", "r03-put-api-v1-comments-id-followers-session-id-path-session-id", false, http.StatusNoContent),
	loneCRFollowerPathCase(http.MethodDelete, "/api/v1/comments/{id}/followers/{session_id}", "r03-delete-api-v1-comments-id-followers-session-id-path-session-id", false, http.StatusNoContent),
}

// A follower path's session_id with a lone CR is refused before any follower row, thread choice,
// event or key, an unfollow of a legacy follower stored with an interior CR included, which stays.
// The follower reads still list a legacy follower exactly.
func TestAFollowerPathSessionWithALoneCRIsRefused(t *testing.T) {
	t.Parallel()
	rig := newLoneCRFieldRig(t, testServerOptions{})
	runLoneCRFieldCases(t, rig, loneCRRow3Cases)

	legacy := "SIDEAAA\rFOLLOWER-" + loneCRShortID()
	key := rig.newIssue(t, rig.project(t, "FLR"), "").Key
	t.Run("GET /api/v1/asks/{id}/followers lists a legacy follower exactly", func(t *testing.T) {
		ask := openAskAs(t, rig.handler, key, "session-asker", "Who follows "+loneCRShortID()+"?")
		seedExec(t, rig.database, "a legacy follower", `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`, ask, legacy)
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+ask+"/followers", nil, "alice")
		read := decodeBody[askFollowersRead](t, wantStatus(t, "the follower list", response, http.StatusOK))
		found := false
		for _, follower := range read.Followers {
			found = found || follower.SessionID == legacy
		}
		if !found {
			t.Error("the follower list does not hold the legacy follower under its exact id")
		}
	})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+" "+version+"/comments/{id}/followers lists a legacy follower exactly", func(t *testing.T) {
				comment := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "A thread " + loneCRShortID()}, "alice"))
				seedExec(t, rig.database, "a legacy follower", `insert into comment_thread_follows (comment_id, session_id, follows) values ($1::uuid, $2, true)`, comment, legacy)
				response := dispatchRequest(t, rig.handler, method, version+"/comments/"+comment+"/followers", nil, "alice")
				wantStatus(t, "the thread's followers", response, http.StatusOK)
				if method == http.MethodHead {
					return
				}
				found := false
				for _, follower := range decodeBody[commentThreadFollowers](t, response).Followers {
					found = found || follower.SessionID == legacy
				}
				if !found {
					t.Error("the thread's followers do not hold the legacy follower under its exact id")
				}
			})
		}
	}
}
