package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func TestEngineAcceptancesFollowTheBoundPullRequestHead(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	path := "/api/v2/issues/" + key
	const repo = "example/project"
	first := strings.Repeat("a", 40)
	second := strings.Repeat("b", 40)
	push := func(number int, commit string, read *time.Time) {
		t.Helper()
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: commit, HeadRef: "work", BaseRef: "main", State: "open",
			IssueKey: &key, AttributionSource: "title", AttributionComplete: true, CheckedAt: read,
		}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	push(11, first, &now)
	push(12, second, &now)
	set := engineevent.EngineDeliverySetRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: 1, VerificationVersion: 1,
		Delivers: "Two tasks", PullRequests: []engineevent.EngineDeliveryPullRequest{
			{Repo: repo, Number: 11, TaskID: "backend", CarrierIssue: key},
			{Repo: repo, Number: 12, TaskID: "frontend", CarrierIssue: key},
		},
	}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut, path+"/work-record/delivery-set", "architect", set)), http.StatusOK)
	request := engineevent.EngineAcceptanceRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		AuthorityEpoch: new(int64(1)), TaskID: "backend", WorkRound: 1, AcceptedCommit: first}
	post := func(actor string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, path+"/acceptances", actor, request))
	}
	accepted := post("architect")
	requireWorkEngineStatus(t, accepted, http.StatusOK)
	requireSameWorkAnswer(t, accepted, post("architect"))
	requireWorkWriterRefused(t, post("worker"))
	request.RequestID, request.TaskID, request.AcceptedCommit = uuid.NewString(), "frontend", second
	requireWorkEngineStatus(t, post("architect"), http.StatusOK)
	get := func(wantBackend, wantFrontend string) {
		t.Helper()
		resp := rig.serve(caller.presenting(t, http.MethodGet, path+"/acceptance-standing", "architect", nil))
		requireWorkEngineStatus(t, resp, http.StatusOK)
		list := decodeBody[[]engineevent.EngineAcceptanceStanding](t, resp)
		if len(list) != 2 || list[0].TaskID != "backend" || list[0].Standing != wantBackend ||
			list[1].TaskID != "frontend" || list[1].Standing != wantFrontend {
			t.Fatalf("standing should be backend %s, frontend %s: %s", wantBackend, wantFrontend, resp.Body)
		}
	}
	get("holds", "holds")
	gate := NewGateReader(Deps{Store: rig.database}, nil)
	if ok, err := gate.acceptanceAt(t.Context(), key, first, repo, "main", 11, "work"); err != nil || !ok {
		t.Fatalf("the merge gate ignored the exact current acceptance: %t (%v)", ok, err)
	}
	// A fresh head is unread for carry until the repository answers the forward-merge check.
	third := strings.Repeat("c", 40)
	push(11, third, nil)
	get("unread", "holds")
	if ok, err := gate.acceptanceAt(t.Context(), key, third, repo, "main", 11, "work"); err == nil || ok {
		t.Fatalf("the merge gate passed a moved head without a carry read: %t (%v)", ok, err)
	}
	if ok, err := gate.acceptanceAt(t.Context(), key, second, repo, "main", 12, "work"); err != nil || !ok {
		t.Fatalf("the unchanged pull request lost its acceptance: %t (%v)", ok, err)
	}
	settler := newCheckStatesSettler(Deps{Store: rig.database, Events: events.NewBroker()}, nil, checkStatesSchedule{}, checkStatesHooks{})
	var computed checkStatesComputed
	if err := settler.prepareEngineCheckStateHooks(t.Context(), key, &computed); err != nil {
		t.Fatal(err)
	}
	published, err := settler.publish(t.Context(), key, nil, 0, computed)
	if err != nil || len(published) != 1 || published[0].Type != "evidence.standing_changed" {
		t.Fatalf("the moved head should publish one standing change: %+v (%v)", published, err)
	}
}

func TestAcceptanceCarryDistinguishesBaseMergesOwnChangesAndUnread(t *testing.T) {
	t.Parallel()
	const repo = "example/project"
	accepted, target, base := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	for _, row := range []struct {
		name, standing           string
		baseOnly, legacy, unread bool
	}{{"base merges", "holds", true, false, false}, {"legacy worker", "holds", false, true, false},
		{"own changes", "stale", false, false, false}, {"worker unavailable", "unread", false, false, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if row.unread {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				var in conflicts.ForwardMergeRequest
				pair := conflicts.ForwardMergePair{From: accepted, To: target}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Repo != repo || in.Base != base ||
					len(in.Pairs) != 1 || in.Pairs[0] != pair {
					t.Errorf("unexpected carry request: %+v, %v", in, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
					Pair: pair, BaseMergesOnly: row.baseOnly, ForwardMergeOnly: row.legacy, ConflictMerges: []string{},
				}}})
			}))
			t.Cleanup(handler.Close)
			gate := NewGateReader(Deps{}, conflicts.NewClient(handler.URL, nil))
			gate.contents = map[string]gateContentsToken{repo: {value: "test-only-fixture", expires: time.Now().Add(time.Hour)}}
			if got := gate.acceptanceStandingOf(t.Context(), "WORK-1", repo, &target, &base, &accepted); got != row.standing {
				t.Fatalf("standing=%s, want %s", got, row.standing)
			}
		})
	}
}
