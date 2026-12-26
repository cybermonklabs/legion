package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

const statusRaceDaemon = "a-token-of-BETA's-daemon"

type statusRaceAnswer struct {
	Code    string          `json:"code"`
	Issues  []statusRaceKey `json:"issues"`
	Changed []statusRaceKey `json:"changed"`
}

type statusRaceKey struct {
	Key string `json:"key"`
}

type statusRaceState struct {
	status  string
	lastSeq int
}

type statusRaceSend func(t *testing.T, rig scopedRig, key string) (<-chan *httptest.ResponseRecorder, uint32)

// A status write by a credential that names one project, on each route that writes an issue's
// status: the request's viewer, read at its admission, sees ALPHA while it is public; each route
// takes the issue's owner lock before the parent-status rule reads under it the visibility of the
// projects of the ancestors it reopens (readIssueWriteRows in planReopenAbove) and of the open
// issues below a close (readRuleSubtrees in parentStatusConflictOf), and judges those issues by
// whether the credential covers their projects (access.CredentialCovers, through
// reopenedIssues.appendEntries and seenConflictIssues). So once ALPHA turned private while the
// write waited, the status change's answer leaves out the ancestor in ALPHA that the rule still
// reopened, and each route's 409 PARENT_STATUS_CONFLICT names no open child in ALPHA. The answers
// of a PATCH, a status write and an outage's end name no reopened ancestor, so they meet the
// conflict alone.
func TestAStatusWriteAnswersAsItsLockedReadOfAnAncestorsProjectDecides(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name            string
		reopens, outage bool
		send            statusRaceSend
	}{
		{name: "status change reopening its ancestor", reopens: true, send: statusRaceChange("in_progress")},
		{name: "status change closing over its child", send: statusRaceChange("done")},
		{name: "PATCH", send: func(t *testing.T, rig scopedRig, key string) (<-chan *httptest.ResponseRecorder, uint32) {
			return rig.asBeta(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"})
		}},
		{name: "status write", send: func(t *testing.T, rig scopedRig, key string) (<-chan *httptest.ResponseRecorder, uint32) {
			return rig.asBeta(t, http.MethodPost, "/api/v2/issues/"+key+"/status-writes", map[string]any{
				"status": "done", "expected_sequence": issueLastSeq(t, rig.database, key), "write_id": uuid.NewString(),
			})
		}},
		{name: "outage end", outage: true, send: func(t *testing.T, rig scopedRig, _ string) (<-chan *httptest.ResponseRecorder, uint32) {
			return sendAlone(t, rig.deps, statusRaceOutageRequest(t, rig, "status-race-end", map[string]any{"action": "end", "item": 1, "effect": 2}))
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := newScopedRigOn(t, testServerOptions{parentStatusRuleProjects: []string{"ALPHA", "BETA"}})
			rig.broker.Says(statusRaceDaemon, liveDaemonTokenOf(rig.caller.jkt, "BETA"))
			var named, foreign string
			switch {
			case route.reopens:
				foreign = statusRaceIssue(t, rig, "ALPHA", "The closed ancestor in ALPHA", "")
				named = statusRaceIssue(t, rig, "BETA", "The closed child in BETA", foreign)
				setIssueStatus(t, rig.handler, named, "done")
				setIssueStatus(t, rig.handler, foreign, "done")
				requireTaken(t, "bind BETA's controller to the token's session", rig.serve(rig.caller.presenting(t, http.MethodPut, controllerAPIPath("BETA"),
					statusRaceDaemon, map[string]any{"session": brokerTestSession, "revision": 1})), http.StatusOK)
			case route.outage:
				joined := rig.serve(statusRaceOutageRequest(t, rig, "status-race-join", outageJoin(1, 1, "BETA/obligation", "launch refused")))
				named = decodeBody[legionOutageRecord](t, wantStatus(t, "the join of BETA's outage", joined, http.StatusOK)).Issue
				foreign = statusRaceIssue(t, rig, "ALPHA", "The open child in ALPHA", named)
			default:
				named = statusRaceIssue(t, rig, "BETA", "The issue in BETA that closes", "")
				setIssueStatus(t, rig.handler, named, "in_progress")
				foreign = statusRaceIssue(t, rig, "ALPHA", "The open child in ALPHA", named)
			}
			before, foreignBefore := statusRaceRow(t, rig, named), statusRaceRow(t, rig, foreign)

			hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: named + "'s owner lock"}, store.IssueOwner(named))
			what := "the " + route.name + " of " + named
			answered, backend := route.send(t, rig, named)
			requireQueuedBehind(t, hold, backend, answered, what)
			makePrivate(t, hold.Tx, "ALPHA")
			answer := awaitAnswer(t, answered, what)
			got := decodeBody[statusRaceAnswer](t, answer)

			if route.reopens {
				changed := make([]string, 0, len(got.Changed))
				for _, entry := range got.Changed {
					changed = append(changed, entry.Key)
				}
				if answer.Code != http.StatusOK || !slices.Equal(changed, []string{named}) {
					t.Fatalf("%s, whose ancestor %s's project turned private under its lock: status=%d changed=%v body=%s, want 200 that changes %s alone",
						what, foreign, answer.Code, changed, answer.Body.String(), named)
				}
				if after := statusRaceRow(t, rig, foreign); after.status != "in_progress" {
					t.Fatalf("%s left its ancestor %s %s, want the rule to reopen it to in_progress", what, foreign, after.status)
				}
				return
			}
			if answer.Code != http.StatusConflict || got.Code != "PARENT_STATUS_CONFLICT" || len(got.Issues) != 0 || strings.Contains(answer.Body.String(), foreign) {
				t.Fatalf("%s, whose open child %s's project turned private under its lock: status=%d body=%s, want 409 PARENT_STATUS_CONFLICT that names no issue",
					what, foreign, answer.Code, answer.Body.String())
			}
			if after := statusRaceRow(t, rig, named); after != before {
				t.Fatalf("the refused %s left %s at %+v, want %+v", what, named, after, before)
			}
			if after := statusRaceRow(t, rig, foreign); after != foreignBefore {
				t.Fatalf("the refused %s left its child %s at %+v, want %+v", what, foreign, after, foreignBefore)
			}
			if route.outage {
				if ended := countRows(t, rig.database, `select count(*) from core_outage_items where dispatch_issue = $1 and ended`, named); ended != 0 {
					t.Fatalf("the refused %s ended %d outage items, want none", what, ended)
				}
			}
		})
	}
}

func statusRaceChange(status string) statusRaceSend {
	return func(t *testing.T, rig scopedRig, key string) (<-chan *httptest.ResponseRecorder, uint32) {
		return rig.asBeta(t, http.MethodPost, "/api/v1/issues/"+key+"/status-change", map[string]any{"status": status})
	}
}

func statusRaceOutageRequest(t *testing.T, rig scopedRig, key string, body map[string]any) *http.Request {
	t.Helper()
	request := rig.caller.presenting(t, http.MethodPost, "/api/v2/projects/BETA/legion-outages", statusRaceDaemon, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return request
}

func statusRaceIssue(t *testing.T, rig scopedRig, project, title, parent string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	return createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
}

func statusRaceRow(t *testing.T, rig scopedRig, key string) statusRaceState {
	t.Helper()
	var state statusRaceState
	if err := rig.database.Pool.QueryRow(context.Background(), `select status, last_seq from issues where key = $1`, key).Scan(&state.status, &state.lastSeq); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return state
}
