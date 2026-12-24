package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func e7Snapshot(t *testing.T, rig *controllerAPIRig) engineevent.EngineSnapshot {
	t.Helper()
	project := brokerTestProject
	response := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/snapshot?project="+project, nil)
	requireWorkEngineStatus(t, response, http.StatusOK)
	return decodeBody[engineevent.EngineSnapshot](t, response)
}

func e7Issue(t *testing.T, snapshot engineevent.EngineSnapshot, key string) engineevent.EngineSnapshotIssue {
	t.Helper()
	for _, issue := range snapshot.Issues {
		if issue.IssueKey == key {
			return issue
		}
	}
	t.Fatalf("snapshot omitted %s: %+v", key, snapshot.Issues)
	return engineevent.EngineSnapshotIssue{}
}

func TestE7BlockerOnlyWritesPublishCurrentEligibility(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	blocker := rig.issue(t, project, "Outstanding delivery", nil)
	child := rig.issue(t, project, "Dependent", map[string]any{"labels": []string{"legion"}})
	path := "/api/v2/issues/" + child.Key
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"status": "todo"}), http.StatusOK)
	prior := e7Snapshot(t, rig)
	start := e7Issue(t, prior, child.Key)
	if !start.Eligible {
		t.Fatalf("no-blocker issue is not eligible: %+v", start)
	}
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"blocked_by": []string{blocker.Key}}), http.StatusOK)
	blocked := e7Issue(t, e7Snapshot(t, rig), child.Key)
	if blocked.Eligible || blocked.EligibilityRevision <= start.EligibilityRevision || blocked.Status != start.Status {
		t.Fatalf("adding only a blocker: %+v -> %+v", start, blocked)
	}
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"blocked_by": []string{}}), http.StatusOK)
	settled := e7Issue(t, e7Snapshot(t, rig), child.Key)
	if !settled.Eligible || settled.EligibilityRevision <= blocked.EligibilityRevision {
		t.Fatalf("removing only a blocker: %+v -> %+v", blocked, settled)
	}
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where engine_issue_key=$1 and type='issue.eligibility_changed' and event_seq>$2`, child.Key, prior.Watermark).Scan(&count); err != nil || count != 2 {
		t.Fatalf("blocker-only writes published %d eligibility facts, want 2: %v", count, err)
	}
}

func TestE7CommittedRelativeRankMatchesSnapshot(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	first := rig.issue(t, project, "First in creation order", map[string]any{"labels": []string{"legion"}})
	last := rig.issue(t, project, "Last in creation order", map[string]any{"labels": []string{"legion"}})
	for _, key := range []string{first.Key, last.Key} {
		requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "todo"}), http.StatusOK)
	}
	previous := e7Snapshot(t, rig)
	path := "/api/v2/issues/" + last.Key
	rank := map[string]string{"before": first.Key}
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"rank": rank}), http.StatusOK)
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"rank": rank, "title": "Same position"}), http.StatusOK)
	after := e7Snapshot(t, rig)
	want := []string{last.Key, first.Key}
	if !slices.Equal(after.Rank.OrderedKeys, want) || after.Rank.RankRevision <= previous.Rank.RankRevision {
		t.Fatalf("rank {%+v} -> {%+v}; want %v", previous.Rank, after.Rank, want)
	}
	var count int
	var projectScope bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*), coalesce(bool_and(
			engine_payload->'issue_key' = 'null'::jsonb and engine_payload->'revision' = 'null'::jsonb
			and payload->'issue_key' = 'null'::jsonb and payload->'revision' = 'null'::jsonb), false)
		from events where engine_project=$1 and type='rank.committed' and event_seq>$2`,
		project, previous.Watermark).Scan(&count, &projectScope); err != nil || count != 1 || !projectScope {
		t.Fatalf("want one project rank event with null issue key and revision in both envelopes; got count %d, project scope %t: %v", count, projectScope, err)
	}
}

func TestE7RankReadsTheDeliveryRankStores(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	legion := map[string]any{"labels": []string{"legion"}}
	first := rig.issue(t, project, "Ranked first", legion).Key
	second := rig.issue(t, project, "Ranked second", legion).Key
	third := rig.issue(t, project, "Ranked third", legion).Key
	closed := rig.issue(t, project, "Closed before any rank event", legion).Key
	plain := rig.issue(t, project, "Outside Legion", nil).Key
	for _, key := range []string{first, second, third} {
		requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]string{"status": "todo"}), http.StatusOK)
	}
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+closed, map[string]string{"status": "done"}), http.StatusOK)
	seedExec(t, rig.database, "order the board",
		`update issues set rank=case key when $1 then '0' when $2 then '1' when $3 then '5' when $4 then 't' else 'w' end
		where key in ($1,$2,$3,$4,$5)`, plain, closed, first, second, third)
	seedExec(t, rig.database, "set the project's rank revision",
		`insert into delivery_rank_project_revisions(project_key,revision) values($1,41)
		on conflict(project_key) do update set revision=excluded.revision`, project)
	snapshot := func(what string, want []string, revision int64) engineevent.EngineSnapshot {
		t.Helper()
		got := e7Snapshot(t, rig)
		if !slices.Equal(got.Rank.OrderedKeys, want) || got.Rank.RankRevision != revision {
			t.Fatalf("%s: snapshot rank %+v, want %v at revision %d", what, got.Rank, want, revision)
		}
		return got
	}
	published := func(what string, after int64, want []string, revision int64) {
		t.Helper()
		var count int
		var got int64
		var keys []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) over (),
			(engine_payload->'payload'->>'rank_revision')::bigint,
			array(select jsonb_array_elements_text(engine_payload->'payload'->'ordered_keys'))
			from events where engine_project=$1 and type='rank.committed' and event_seq>$2 order by event_seq desc`,
			project, after).Scan(&count, &got, &keys); err != nil || count != 1 || got != revision || !slices.Equal(keys, want) {
			t.Fatalf("%s: rank events %d, the last at revision %d with %v; want one at %d with %v: %v", what, count, got, keys, revision, want, err)
		}
		var stored int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select revision from delivery_rank_project_revisions where project_key=$1`, project).
			Scan(&stored); err != nil || stored != revision {
			t.Fatalf("%s: the project's delivery rank revision is %d, want the published %d: %v", what, stored, revision, err)
		}
	}
	start := snapshot("the board", []string{first, second, third}, 41)
	seedExec(t, rig.database, "change the project's rank setting",
		`insert into project_rank_orders(project_key,rank_order) values($1,'board_rank_alone')
		on conflict(project_key) do update set rank_order=excluded.rank_order`, project)
	snapshot("the rank setting", []string{first, second, third}, 42)
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+first, map[string]string{"status": "done"}), http.StatusOK)
	closing := snapshot("closing a ranked issue", []string{second, third}, 43)
	published("closing a ranked issue", start.Watermark, []string{second, third}, 43)
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+third,
		map[string]any{"rank": map[string]string{"before": second}}), http.StatusOK)
	snapshot("a reorder", []string{third, second}, 44)
	published("a reorder", closing.Watermark, []string{third, second}, 44)
}

func TestE7GrantRequiresProvenProjectAndReplaysOnce(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	key := rig.issue(t, project, "Admit once", map[string]any{"labels": []string{"legion"}}).Key
	path := "/api/v2/issues/" + key
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"status": "todo"}), http.StatusOK)
	view := e7Issue(t, e7Snapshot(t, rig), key)
	body := map[string]any{"request_id": uuid.NewString(), "run_epoch": view.RunEpoch, "mode_epoch": view.ModeEpoch,
		"expected_revision": view.Revision, "eligibility_revision": view.EligibilityRevision, "authority_epoch": nil,
		"slot_reservation_id": uuid.NewString(), "experiment": map[string]any{"experiment_id": "practices", "group": 2}}
	post := func(token string) *http.Response {
		t.Helper()
		return rig.send(t, token, http.MethodPost, path+"/admission-grants", body).Result()
	}
	foreign := post("daemon-" + otherControllerProject)
	foreign.Body.Close()
	if foreign.StatusCode != http.StatusForbidden && foreign.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign daemon got HTTP %d", foreign.StatusCode)
	}
	var attempts int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from engine_requests where request_id=$1`, body["request_id"]).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("foreign daemon wrote %d responses: %v", attempts, err)
	}
	first := rig.send(t, "daemon-"+project, http.MethodPost, path+"/admission-grants", body)
	requireWorkEngineStatus(t, first, http.StatusOK)
	requireSameWorkAnswer(t, first, rig.send(t, "daemon-"+project, http.MethodPost, path+"/admission-grants", body))
	after := e7Issue(t, e7Snapshot(t, rig), key)
	if after.Status != "in_progress" || after.Revision <= view.Revision {
		t.Fatalf("grant did not commit the status: %+v", after)
	}
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where engine_issue_key=$1 and type='issue.status_changed' and engine_payload->'payload'->>'reason'='admission_grant'`, key).Scan(&count); err != nil || count != 1 {
		t.Fatalf("grant and replay published %d status facts, want 1: %v", count, err)
	}
}

func TestE7WorkerCannotUseThePersonsStatusOnlyRoute(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	key := rig.issue(t, project, "Human direct admission status", map[string]any{"labels": []string{"legion"}}).Key
	path := "/api/v2/issues/" + key
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"status": "todo"}), http.StatusOK)
	view := e7Issue(t, e7Snapshot(t, rig), key)
	rig.saySession("worker", project, "worker-e7-status")
	body := map[string]any{"status": "in_progress", "write_id": uuid.NewString(), "expected_sequence": view.Revision}
	requireWorkEngineStatus(t, rig.send(t, "worker", http.MethodPost, path+"/status-writes", body), http.StatusForbidden)
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPost, path+"/status-writes", body), http.StatusOK)
	var reason string
	if err := rig.database.Pool.QueryRow(t.Context(), `select engine_payload->'payload'->>'reason' from events where engine_issue_key=$1 and type='issue.status_changed' order by event_seq desc limit 1`, key).Scan(&reason); err != nil || reason != "direct" {
		t.Fatalf("person wrote status reason %q, want direct: %v", reason, err)
	}
}

func TestE7OverdueChildRetryHasOneCurrentParentObligation(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	parent := rig.issue(t, project, "Owner of overdue child", map[string]any{"labels": []string{"legion"}})
	child := rig.issue(t, project, "Waiting for a slot", map[string]any{"parent": parent.Key, "labels": []string{"legion"}})
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+parent.Key, map[string]any{"status": "in_progress"}), http.StatusOK)
	path := "/api/v2/issues/" + child.Key
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"status": "todo"}), http.StatusOK)
	view := e7Issue(t, e7Snapshot(t, rig), child.Key)
	now := time.Now().UTC()
	body := map[string]any{"request_id": uuid.NewString(), "run_epoch": view.RunEpoch, "mode_epoch": view.ModeEpoch,
		"expected_revision": view.Revision, "authority_epoch": nil, "kind": "overdue_child", "subject_issue": nil,
		"source_id":  fmt.Sprintf("%s:%d:%d", child.Key, view.RunEpoch, view.EligibilityRevision),
		"owed_since": now.Add(-time.Hour).Format(time.RFC3339Nano), "deadline": now.Format(time.RFC3339Nano)}
	wrong := rig.send(t, "daemon-"+otherControllerProject, http.MethodPost, path+"/obligations", body)
	if wrong.Code != http.StatusForbidden && wrong.Code != http.StatusNotFound {
		t.Fatalf("foreign daemon posted an overdue child: %d %s", wrong.Code, wrong.Body)
	}
	first := rig.send(t, "daemon-"+project, http.MethodPost, path+"/obligations", body)
	requireWorkEngineStatus(t, first, http.StatusOK)
	requireSameWorkAnswer(t, first, rig.send(t, "daemon-"+project, http.MethodPost, path+"/obligations", body))
	var addressed []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(addressed_issue order by addressed_issue),'{}') from work_obligations where subject_issue=$1 and kind='overdue_child'`, child.Key).Scan(&addressed); err != nil || !slices.Equal(addressed, []string{parent.Key}) {
		t.Fatalf("overdue post and retry addressed %v, want only %s: %v", addressed, parent.Key, err)
	}
}
