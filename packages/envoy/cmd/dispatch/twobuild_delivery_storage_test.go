//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const storageCutoverRepo = "acme/widgets"

type storageCutoverDeploy struct {
	ID         int64     `json:"id"`
	Program    string    `json:"program"`
	Commit     string    `json:"commit"`
	DeployedAt time.Time `json:"deployed_at"`
	Source     string    `json:"source"`
}

func TestDeliveryStorageCutoverServesThePreviousBuild(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	_, currentCommit := twoBuildCurrentSource(t)
	if builds.build.commit == currentCommit {
		t.Fatal("delivery compatibility requires the actual preceding release, not a same-source pair")
	}
	ctx := context.Background()
	dispatchSlots.reserve(t, 2)
	serverEnv := map[string]string{"DISPATCH_ADMINS": "cutover-admin@example.com"}
	previous := builds.startPrevious(t, serverEnv)
	if got := defectsServerCommit(t, previous); got != builds.build.commit {
		t.Fatalf("previous executable serves commit %q; want %s", got, builds.build.commit)
	}
	execSQL := func(statement string, args ...any) {
		t.Helper()
		if _, err := builds.database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	first := storageCutoverRecordDeploy(t, builds, previous, fmt.Sprintf("%040x", 0xd1), at)
	execSQL(`insert into delivery_settings(deploy_repo,deploy_workflow_path,pr_checks_workflow_path,population_authors,production_job_names,updated_by)
		values($1,'.github/workflows/deploy.yml','.github/workflows/checks.yml','{octocat}','{release}','{"kind":"system","id":"test"}')`, storageCutoverRepo)
	execSQL(`insert into delivery_pull_requests(repo,number,title,url,author,merged_at,merge_commit_sha)
		values($1,9001,'before the cutover','https://github.com/acme/widgets/pull/9001','octocat',$2,$3)`, storageCutoverRepo, at, fmt.Sprintf("%040x", 0x9001))
	execSQL(`insert into pull_request_deploys(repo,number,merge_sha,deploy_id,attributed_at)
		values($1,9001,$2,$3,$4)`, storageCutoverRepo, fmt.Sprintf("%040x", 0x9001), first.ID, at)
	execSQL(`insert into merge_bot_judgements(repo,judgement) values($1,11)`, storageCutoverRepo)
	for _, table := range []string{"merge_bot_outcome_claims", "merge_bot_tree_claims"} {
		execSQL(`insert into `+table+`(repo,claimed_at) values($1,$2)`, storageCutoverRepo, at)
	}
	execSQL(`insert into merge_bot_staging_claims(repo,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal)
		values($1,$2,$3,'00000000-0000-4000-8000-00000000c010',1)`, storageCutoverRepo, at, at.Add(time.Minute))
	// A build lists nothing of a queue that it last read longer ago than mergewindow.GitHubReadBound.
	queueRead := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Second)
	execSQL(`insert into merge_window_repositories(repo,default_branch,base_sha,required_checks,read_at)
		values($1,'main','base','{merge-window}',$2)`, storageCutoverRepo, queueRead)
	const queue = `[{"number":7,"head":"head-7","group":"group-7","position":1,"state":"AWAITING_CHECKS"},
		{"number":8,"head":"head-8","position":2,"state":"QUEUED","against_held":true}]`
	execSQL(`insert into merge_window_queues(repo,read_at,entries) values($1,$2,$3::jsonb)`, storageCutoverRepo, queueRead, queue)
	if hasTable(t, builds.database, "merge_bot_marks") {
		t.Fatal("the preceding release schema already has merge_bot_marks; this is not a pre-cutover fixture")
	}
	storageCutoverRequireTimeline(t, builds, previous, 9001, first.DeployedAt)
	storageCutoverRequireTailCommand(t, builds, builds.build.executable())
	hiddenProject := previous.send(t, http.MethodPost, "/api/v1/projects",
		jsonBody(t, map[string]string{"key": "GROUPSECRET", "name": "Earlier private group work"}), asUser(dispatchTestLogin))
	if hiddenProject.status != http.StatusCreated {
		t.Fatalf("create the preceding build's private-state fixture: %s", hiddenProject)
	}
	execSQL(`update projects set visibility = 'private' where key = 'GROUPSECRET'`)

	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, serverEnv)
	if got := defectsServerCommit(t, current); got != currentCommit {
		t.Fatalf("current executable serves commit %q; want %s", got, currentCommit)
	}
	t.Logf("delivery coexistence executables: current=%s previous=%s", currentCommit, builds.build.commit)
	if !hasTable(t, builds.database, "merge_bot_marks") {
		t.Fatal("current executable did not migrate the merged marker table")
	}
	storageCutoverRequireAttribution(t, builds, 9001, first.ID, fmt.Sprintf("%040x", 0x9001), at)
	storageCutoverRequireTimeline(t, builds, current, 9001, first.DeployedAt)
	storageCutoverRequireTimeline(t, builds, previous, 9001, first.DeployedAt)
	storageCutoverRequireSessionGroups(t, builds, previous, current)

	second := storageCutoverRecordDeploy(t, builds, previous, fmt.Sprintf("%040x", 0xd2), at.Add(time.Minute))
	third := storageCutoverRecordDeploy(t, builds, current, fmt.Sprintf("%040x", 0xd3), at.Add(2*time.Minute))
	if first.ID == second.ID || second.ID == third.ID || first.ID == third.ID {
		t.Fatalf("distinct deploy writes reused ids: %d,%d,%d", first.ID, second.ID, third.ID)
	}
	for _, p := range []*dispatchProcess{previous, current} {
		listed := storageCutoverListDeploys(t, builds, p)
		if len(listed) != 1 || listed[0].ID != third.ID || listed[0].Commit != third.Commit || !listed[0].DeployedAt.Equal(third.DeployedAt) {
			t.Fatalf("%s lists %+v; want current executable's deploy %+v", builds.buildName(p), listed, third)
		}
	}
	execSQL(`insert into delivery_pull_requests(repo,number,title,url,author,merged_at,merge_commit_sha)
		values($1,9002,'written while both serve','https://github.com/acme/widgets/pull/9002','octocat',$2,$3)`, storageCutoverRepo, at, fmt.Sprintf("%040x", 0x9002))
	execSQL(`insert into pull_request_deploys(repo,number,merge_sha,deploy_id,attributed_at) values($1,9002,$2,$3,$4)`,
		storageCutoverRepo, fmt.Sprintf("%040x", 0x9002), second.ID, at.Add(time.Minute))
	storageCutoverRequireAttribution(t, builds, 9002, second.ID, fmt.Sprintf("%040x", 0x9002), at.Add(time.Minute))
	storageCutoverRequireTimeline(t, builds, current, 9002, second.DeployedAt)
	execSQL(`update delivery_pull_requests set deploy_id=$2,deploy_merge_sha=$3,deploy_attributed_at=$4 where repo=$1 and number=9002`,
		storageCutoverRepo, first.ID, fmt.Sprintf("%040x", 0x9112), at.Add(2*time.Minute))
	storageCutoverRequireAttribution(t, builds, 9002, first.ID, fmt.Sprintf("%040x", 0x9112), at.Add(2*time.Minute))
	storageCutoverRequireTimeline(t, builds, previous, 9002, first.DeployedAt)

	for kind, table := range map[string]string{
		"outcome": "merge_bot_outcome_claims", "staging": "merge_bot_staging_claims", "tree": "merge_bot_tree_claims",
	} {
		check := func(want time.Time) {
			t.Helper()
			var retained, merged time.Time
			if err := builds.database.Pool.QueryRow(ctx, `select o.claimed_at,m.claimed_at from `+table+` o
				join merge_bot_marks m on m.repo=o.repo and m.kind=$2 where o.repo=$1`, storageCutoverRepo, kind).Scan(&retained, &merged); err != nil {
				t.Fatal(err)
			}
			if !retained.Equal(want) || !merged.Equal(want) {
				t.Fatalf("%s claim retained=%v merged=%v; want %v", kind, retained, merged, want)
			}
		}
		check(at)
		execSQL(`update `+table+` set claimed_at=$2 where repo=$1`, storageCutoverRepo, at.Add(3*time.Minute))
		check(at.Add(3 * time.Minute))
		execSQL(`update merge_bot_marks set claimed_at=$3 where repo=$1 and kind=$2`, storageCutoverRepo, kind, at.Add(4*time.Minute))
		check(at.Add(4 * time.Minute))
	}
	var equal bool
	if err := builds.database.Pool.QueryRow(ctx, `select (m.half_cursor_at,m.half_cursor_id,m.half_cursor_ordinal)
		is not distinct from (o.half_cursor_at,o.half_cursor_id,o.half_cursor_ordinal::bigint)
		and m.half_cursor_at=$2 and m.half_cursor_id='00000000-0000-4000-8000-00000000c010' and m.half_cursor_ordinal=1
		from merge_bot_marks m join merge_bot_staging_claims o on o.repo=m.repo where m.repo=$1 and m.kind='staging'`,
		storageCutoverRepo, at.Add(time.Minute)).Scan(&equal); err != nil || !equal {
		t.Fatalf("staging cursor fields differ: %t,%v", equal, err)
	}
	for _, statement := range []string{
		`update merge_bot_judgements set judgement=12 where repo=$1`,
		`update merge_bot_marks set judgement=13 where repo=$1 and kind='judgement'`,
	} {
		execSQL(statement, storageCutoverRepo)
		if err := builds.database.Pool.QueryRow(ctx, `select o.judgement=m.judgement from merge_bot_judgements o
			join merge_bot_marks m on m.repo=o.repo and m.kind='judgement' where o.repo=$1`, storageCutoverRepo).Scan(&equal); err != nil || !equal {
			t.Fatalf("judgement fields differ: %t,%v", equal, err)
		}
	}
	for _, statement := range []string{
		`insert into merge_window_queues(repo,read_at,entries) values($1,$2,$3::jsonb)
		 on conflict(repo) do update set read_at=excluded.read_at,entries=excluded.entries`,
		`insert into merge_bot_queue_reads(repo,read_at,groups,entries) values($1,$2,public.merge_window_queue_groups($3::jsonb),$3::jsonb)
		 on conflict(repo,read_at) do update set groups=excluded.groups,entries=excluded.entries`,
	} {
		queueRead = queueRead.Add(time.Minute)
		execSQL(statement, storageCutoverRepo, queueRead, queue)
		var retained, merged []map[string]any
		var retainedAt, mergedAt time.Time
		if err := builds.database.Pool.QueryRow(ctx, `select o.read_at,o.entries,n.read_at,n.entries from merge_window_queues o
			cross join lateral (select read_at,entries from merge_bot_queue_reads where repo=o.repo and entries is not null order by read_at desc limit 1) n
			where o.repo=$1`, storageCutoverRepo).Scan(&retainedAt, &retained, &mergedAt, &merged); err != nil {
			t.Fatal(err)
		}
		var want []map[string]any
		if err := json.Unmarshal([]byte(queue), &want); err != nil {
			t.Fatal(err)
		}
		if !retainedAt.Equal(queueRead) || !mergedAt.Equal(queueRead) || !reflect.DeepEqual(retained, want) || !reflect.DeepEqual(merged, want) {
			t.Fatalf("queue mirror differs: retained=(%v,%v) merged=(%v,%v) want=(%v,%v)", retainedAt, retained, mergedAt, merged, queueRead, want)
		}
		storageCutoverRequireTailCommand(t, builds, builds.build.executable())
		storageCutoverRequireTailCommand(t, builds, builds.executable)
	}
	storageCutoverRequireTimeline(t, builds, previous, 9002, first.DeployedAt)
	storageCutoverRequireTimeline(t, builds, current, 9002, first.DeployedAt)
}

func storageCutoverRecordDeploy(t *testing.T, builds *twoBuilds, p *dispatchProcess, commit string, at time.Time) storageCutoverDeploy {
	t.Helper()
	answer := p.send(t, http.MethodPost, "/api/v1/deploys", jsonBody(t, map[string]any{
		"repo": storageCutoverRepo, "program": "widgets", "commit": commit, "deployed_at": at.Format(time.RFC3339Nano),
	}), asUser(dispatchTestLogin))
	if answer.status != http.StatusCreated {
		t.Fatalf("%s POST /api/v1/deploys: %s; want 201", builds.buildName(p), answer)
	}
	var recorded struct {
		Deploy storageCutoverDeploy `json:"deploy"`
	}
	if err := json.Unmarshal(answer.body, &recorded); err != nil || recorded.Deploy.ID == 0 || recorded.Deploy.Commit != commit || recorded.Deploy.Source != "route" || !recorded.Deploy.DeployedAt.Equal(at) {
		t.Fatalf("%s recorded %+v,%v; want commit %s at %v", builds.buildName(p), recorded, err, commit, at)
	}
	return recorded.Deploy
}

func storageCutoverListDeploys(t *testing.T, builds *twoBuilds, p *dispatchProcess) []storageCutoverDeploy {
	t.Helper()
	answer := p.send(t, http.MethodGet, "/api/v1/deploys?repo="+storageCutoverRepo, "", asUser(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("%s GET /api/v1/deploys: %s; want 200", builds.buildName(p), answer)
	}
	var listed struct {
		Deploys []storageCutoverDeploy `json:"deploys"`
	}
	if err := json.Unmarshal(answer.body, &listed); err != nil {
		t.Fatal(err)
	}
	return listed.Deploys
}

func storageCutoverTimeline(t *testing.T, builds *twoBuilds, p *dispatchProcess) json.RawMessage {
	t.Helper()
	if p == builds.previous() {
		answer := p.send(t, http.MethodGet, "/api/v2/delivery/timeline", "", asUser(dispatchTestLogin))
		switch {
		case answer.status == http.StatusOK:
			return answer.body
		case answer.status == http.StatusNotFound && answer.code() == "NO_ROUTE":
			t.Logf("%s serves no GET /api/v2/delivery/timeline (%s); requiring its /ws/live timeline content", builds.buildName(p), answer)
		default:
			t.Fatalf("%s delivery timeline: %s; want 200 or a retired route with a supported /ws/live timeline", builds.buildName(p), answer)
		}
	}
	return storageCutoverLiveTimeline(t, builds, p)
}

func storageCutoverRequireTimeline(t *testing.T, builds *twoBuilds, p *dispatchProcess, number int, deployedAt time.Time) {
	t.Helper()
	body := storageCutoverTimeline(t, builds, p)
	var timeline struct {
		PRs []struct {
			Number     int        `json:"number"`
			DeployedAt *time.Time `json:"deployed_at"`
		} `json:"prs"`
	}
	if err := json.Unmarshal(body, &timeline); err != nil {
		t.Fatalf("%s decode delivery timeline: %v: %s", builds.buildName(p), err, body)
	}
	for _, pr := range timeline.PRs {
		if pr.Number == number {
			if pr.DeployedAt == nil || !pr.DeployedAt.Equal(deployedAt) {
				t.Fatalf("%s PR %d deployed at %v; want %v", builds.buildName(p), number, pr.DeployedAt, deployedAt)
			}
			return
		}
	}
	t.Fatalf("%s timeline lacks PR %d: %s", builds.buildName(p), number, body)
}

func storageCutoverLiveTimeline(t *testing.T, builds *twoBuilds, p *dispatchProcess) json.RawMessage {
	t.Helper()
	target := "ws" + strings.TrimPrefix(p.url("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), "http")
	ctx := testwait.Context(t)
	conn, response, err := gws.DefaultDialer.DialContext(ctx, target, asUser(dispatchTestLogin))
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("%s /ws/live timeline upgrade: %v (%s)\n%s", builds.buildName(p), err, status, p.Output.String())
	}
	defer func() { _ = conn.Close() }()
	if deadline, bounded := ctx.Deadline(); bounded {
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatalf("%s set the /ws/live timeline read deadline: %v", builds.buildName(p), err)
		}
	}
	to := time.Now().UTC()
	fromText, toText := to.Add(-7*24*time.Hour).Format(time.RFC3339Nano), to.Format(time.RFC3339Nano)
	const sub = "storage-cutover-timeline"
	if err := conn.WriteJSON(api.LiveSubscribe{
		Type: "subscribe", Sub: sub,
		View: api.LiveView{DeliveryLiveView: api.DeliveryLiveView{
			Kind: "timeline", Window: &api.DeliveryLiveWindow{From: &fromText, To: &toText},
		}},
	}); err != nil {
		t.Fatalf("%s subscribe to the /ws/live timeline: %v", builds.buildName(p), err)
	}
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("%s read the /ws/live timeline snapshot: %v\n%s", builds.buildName(p), err, p.Output.String())
		}
		var frame api.DeliveryLiveSnapshot
		if kind != gws.TextMessage || json.Unmarshal(data, &frame) != nil {
			t.Fatalf("%s /ws/live timeline answered a frame other than JSON text: kind=%d data=%s", builds.buildName(p), kind, data)
		}
		if frame.Type == "heartbeat" || frame.Type == "freshness" {
			continue
		}
		if frame.Type != "snapshot" || frame.Sub != sub {
			t.Fatalf("%s /ws/live timeline answered %s; want the snapshot of %s", builds.buildName(p), data, sub)
		}
		return frame.Body
	}
}

func storageCutoverRequireAttribution(t *testing.T, builds *twoBuilds, number int, deployID int64, sha string, at time.Time) {
	t.Helper()
	var equal bool
	if err := builds.database.Pool.QueryRow(context.Background(), `select (pr.deploy_id,pr.deploy_merge_sha,pr.deploy_attributed_at)
		is not distinct from ($3::bigint,$4::text,$5::timestamptz) and (a.deploy_id,a.merge_sha,a.attributed_at)
		is not distinct from ($3::bigint,$4::text,$5::timestamptz)
		from delivery_pull_requests pr join pull_request_deploys a on a.repo=lower(pr.repo) and a.number=pr.number
		where pr.repo=$1 and pr.number=$2`, storageCutoverRepo, number, deployID, sha, at).Scan(&equal); err != nil || !equal {
		t.Fatalf("PR %d attribution differs from (%d,%s,%v): %t,%v", number, deployID, sha, at, equal, err)
	}
}

func storageCutoverRequireTailCommand(t *testing.T, builds *twoBuilds, binary twoBuildExecutable) {
	t.Helper()
	command := exec.CommandContext(t.Context(), binary.path, "merge-window-tail", storageCutoverRepo)
	command.Dir = t.TempDir()
	command.Env = []string{
		"DATABASE_URL=" + builds.databaseURL(t),
		"DISPATCH_MERGE_WINDOW_REPOS=" + storageCutoverRepo,
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS=" + storageCutoverRepo + "=2",
	}
	file := openTwoBuildCommand(t, binary, command)
	output, err := command.CombinedOutput()
	recordTwoBuildCommand(t, binary, file, command)
	if err != nil {
		t.Fatalf("%s merge-window-tail: %v: %s", binary.path, err, output)
	}
	for _, want := range []string{
		"the queue holds 2 entries and its cap is 2",
		"place 1: #7 at head-7 (AWAITING_CHECKS), merge group group-7",
		"place 2: #8 at head-8 (QUEUED), put in against a held verdict",
	} {
		if !strings.Contains(string(output), want) {
			t.Fatalf("%s merge-window-tail lacks %q: %s", binary.path, want, output)
		}
	}
}

func storageCutoverRequireSessionGroups(t *testing.T, builds *twoBuilds, previous, current *dispatchProcess) {
	t.Helper()
	const project = "GROUPROLL"
	created := current.send(t, http.MethodPost, "/api/v1/projects",
		jsonBody(t, map[string]string{"key": project, "name": "Group compatibility"}), asUser(dispatchTestLogin))
	if created.status != http.StatusCreated {
		t.Fatalf("create the group compatibility project: %s", created)
	}
	for _, process := range []*dispatchProcess{previous, current} {
		signedIn := process.send(t, http.MethodGet, "/auth/whoami", "", asUser("cutover-admin@example.com"))
		if signedIn.status != http.StatusOK {
			t.Fatalf("%s administrator sign-in: %s", builds.buildName(process), signedIn)
		}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, person := range []string{dispatchTestLogin, "cutover-admin@example.com"} {
				var before, after string
				const state = `select jsonb_build_array(to_jsonb(p),
					(select coalesce(jsonb_agg(to_jsonb(a) order by a.principal_kind, a.principal), '[]'::jsonb) from project_access a where a.project_key=p.key),
					(select count(*) from events where project_key=p.key))::text from projects p where key=$1`
				if err := builds.database.Pool.QueryRow(t.Context(), state, project).Scan(&before); err != nil {
					t.Fatal(err)
				}
				refused := process.send(t, http.MethodPut, version+"/projects/"+project+"/access",
					`{"visibility":"private"}`, asUser(person))
				if refused.status != http.StatusConflict || refused.code() != "PRIVATE_SWITCH_UNAVAILABLE" {
					t.Fatalf("%s %s private switch as %s: %s; want the retained transition refusal",
						builds.buildName(process), version, person, refused)
				}
				if err := builds.database.Pool.QueryRow(t.Context(), state, project).Scan(&after); err != nil || after != before {
					t.Fatalf("%s %s refused switch changed project/access/event state: before=%s after=%s error=%v",
						builds.buildName(process), version, before, after, err)
				}
			}
		}
	}
	t.Logf("both exact executables refuse these owner and administrator private switches without changing project/access/events; this does not prove that a pre-existing hidden project, session or copied state is impossible")
	ownerWrite := func(statement string, args ...any) {
		t.Helper()
		if _, err := builds.database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	stored := func(id string) delivery.SessionGroup {
		t.Helper()
		var group delivery.SessionGroup
		if err := builds.database.Pool.QueryRow(t.Context(), `select g.id::text, g.name,
			array(select m.session_id from delivery_session_group_members m where m.group_id = g.id order by m.session_id),
			g.created_by, g.created_at, g.updated_by, g.updated_at
			from delivery_session_groups g where g.id = $1::uuid`, id).
			Scan(&group.ID, &group.Name, &group.Sessions, &group.CreatedBy, &group.CreatedAt, &group.UpdatedBy, &group.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		return group
	}
	read := func(process *dispatchProcess, group delivery.SessionGroup, present bool) {
		t.Helper()
		var body struct {
			Groups []delivery.SessionGroup `json:"session_groups"`
		}
		raw := storageCutoverTimeline(t, builds, process)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("%s group timeline: %v: %s", builds.buildName(process), err, raw)
		}
		for _, held := range body.Groups {
			if held.ID != group.ID {
				continue
			}
			if !present || held.Name != group.Name || !slices.Equal(held.Sessions, group.Sessions) ||
				held.CreatedBy.ID != group.CreatedBy.ID || held.UpdatedBy.ID != group.UpdatedBy.ID ||
				!held.CreatedAt.Equal(group.CreatedAt) || !held.UpdatedAt.Equal(group.UpdatedAt) {
				t.Fatalf("%s reads group %+v, want %+v present=%t", builds.buildName(process), held, group, present)
			}
			return
		}
		if present {
			t.Fatalf("%s lost group %+v: %s", builds.buildName(process), group, raw)
		}
	}
	for _, version := range []string{"/api/v1/delivery/session-groups", "/api/v2/session-groups"} {
		name := "Earlier " + version
		sessions := []string{"earlier-a-" + version, "earlier-b-" + version}
		create := previous.send(t, http.MethodPost, version,
			jsonBody(t, map[string]any{"name": name, "sessions": sessions}), asUser(dispatchTestLogin))
		if create.status != http.StatusCreated {
			t.Fatalf("%s supported group create on new storage: %s", version, create)
		}
		var group delivery.SessionGroup
		if err := json.Unmarshal(create.body, &group); err != nil || group.ID == "" || group.Name != name ||
			!slices.Equal(group.Sessions, sessions) || group.CreatedBy.ID != dispatchTestLogin {
			t.Fatalf("%s created group %+v: %v: %s", version, group, err, create)
		}
		read(current, group, true)
		ownerWrite(`with removed as (
				delete from delivery_session_group_members where group_id = $1::uuid and session_id = $4
			), added as (
				insert into delivery_session_group_members (session_id, group_id) values ($5, $1::uuid)
			)
			update delivery_session_groups set name = $2, updated_by = jsonb_build_object('kind', 'user', 'id', $3::text),
				updated_at = clock_timestamp() where id = $1::uuid`,
			group.ID, "Newer rename "+version, dispatchTestLogin, sessions[0], "newer-member-"+version)
		group = stored(group.ID)
		read(previous, group, true)
		oldName := "Earlier rename " + version
		edit := previous.send(t, http.MethodPatch, version+"/"+group.ID,
			jsonBody(t, map[string]any{"name": oldName, "add": []string{sessions[0]}, "remove": []string{sessions[1]}}),
			asUser(dispatchTestLogin))
		if edit.status != http.StatusOK {
			t.Fatalf("%s supported group rename/member change on new storage: %s", version, edit)
		}
		if err := json.Unmarshal(edit.body, &group); err != nil || group.Name != oldName ||
			!slices.Equal(group.Sessions, []string{sessions[0], "newer-member-" + version}) {
			t.Fatalf("%s edited group %+v: %v: %s", version, group, err, edit)
		}
		read(current, group, true)
		if gone := previous.send(t, http.MethodDelete, version+"/"+group.ID, "", asUser(dispatchTestLogin)); gone.status != http.StatusNoContent {
			t.Fatalf("%s supported group delete on new storage: %s", version, gone)
		}
		read(current, group, false)
		var newerID string
		if err := builds.database.Pool.QueryRow(t.Context(), `with created as (
				insert into delivery_session_groups (name, created_by, updated_by)
				values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), jsonb_build_object('kind', 'user', 'id', $2::text)) returning id
			), members as (
				insert into delivery_session_group_members (session_id, group_id)
				select named.session_id, created.id from created cross join unnest($3::text[]) named(session_id)
			)
			select id::text from created`, "Newer create "+version, dispatchTestLogin, sessions).Scan(&newerID); err != nil {
			t.Fatal(err)
		}
		newer := stored(newerID)
		read(previous, newer, true)
		ownerWrite(`delete from delivery_session_groups where id = $1::uuid`, newer.ID)
		read(previous, newer, false)
		for _, placementFirst := range []bool{false, true} {
			readded := storageCutoverReaddMemberBesidePlacement(t, builds, previous, version, project, placementFirst)
			read(previous, readded, true)
			read(current, readded, true)
		}
	}
	storageCutoverRequirePreviousGroupPrivacy(t, builds, previous)
}

func storageCutoverReaddMemberBesidePlacement(t *testing.T, builds *twoBuilds, previous *dispatchProcess, version, project string, placementFirst bool) delivery.SessionGroup {
	t.Helper()
	ctx, pool := t.Context(), builds.database.Pool
	order := "edit first"
	if placementFirst {
		order = "placement first"
	}
	suffix := " " + version + " " + order
	paused, kept, moving := "a-paused"+suffix, "b-kept"+suffix, "c-moving"+suffix
	if _, err := store.RecordSessionUse(ctx, pool, store.SessionUse{Session: moving, Person: dispatchTestLogin}); err != nil {
		t.Fatal(err)
	}
	created := previous.send(t, http.MethodPost, version,
		jsonBody(t, map[string]any{"name": "Racing crew" + suffix, "sessions": []string{kept, moving}}), asUser(dispatchTestLogin))
	var group delivery.SessionGroup
	if err := json.Unmarshal(created.body, &group); created.status != http.StatusCreated || err != nil || group.ID == "" {
		t.Fatalf("%s create the racing group: %s: %v", version, created, err)
	}

	added, want := []string{moving}, []string{kept, moving}
	if !placementFirst {
		added, want = []string{paused, moving}, []string{paused, kept, moving}
	}
	body := jsonBody(t, map[string]any{"remove": []string{moving}, "add": added})
	type result struct {
		answer httpAnswer
		err    error
	}
	edited := make(chan result, 1)
	edit := func() {
		go func() {
			answer, err := previous.trySend(http.MethodPatch, version+"/"+group.ID, body, asUser(dispatchTestLogin))
			edited <- result{answer, err}
		}()
	}
	placement, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer placement.Rollback(context.Background())
	place := func() error {
		settled, err := store.RecordSessionUse(ctx, placement, store.SessionUse{Session: moving, Project: project, Broker: true})
		if err != nil {
			return err
		}
		if !settled {
			return errors.New("the session's placement did not settle")
		}
		return placement.Commit(ctx)
	}

	var placed error
	if placementFirst {
		if _, err := placement.Exec(ctx, `select id from agent_sessions where id = $1 for update`, moving); err != nil {
			t.Fatal(err)
		}
		edit()
		testwait.Until(t, "the earlier build's edit to answer, or to queue behind the session's placement", func() (int, bool) {
			waiting, err := storetest.LockWaiters(ctx, placement)
			if err != nil {
				t.Fatal(err)
			}
			return waiting, waiting > 0 || len(edited) > 0
		})
		placed = place()
	} else {
		gate, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer gate.Rollback(context.Background())
		if _, err := gate.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		if _, err := gate.Exec(ctx, `insert into delivery_session_group_members (session_id, group_id) values ($1, $2::uuid)`, paused, group.ID); err != nil {
			t.Fatal(err)
		}
		edit()
		storetest.WaitForLockWaiters(t, gate, 1)
		placementPID := placement.Conn().PgConn().PID()
		placing := make(chan error, 1)
		go func() { placing <- place() }()
		var early bool
		placed, early = storetest.WaitForQueuedBehind(t, gate, placementPID, placing)
		if err := gate.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if !early {
			placed = testwait.Receive(t, "the session's placement to finish", placing)
		}
	}
	got := testwait.Receive(t, "the earlier build's edit to finish", edited)
	if placed != nil {
		t.Errorf("%s, %s: the session's placement was aborted: %v", version, order, placed)
	}
	if got.err != nil || got.answer.status != http.StatusOK {
		t.Fatalf("%s, %s: the earlier build's remove-and-add edit was aborted: %s (%v)", version, order, got.answer, got.err)
	}
	if err := json.Unmarshal(got.answer.body, &group); err != nil || !slices.Equal(group.Sessions, want) {
		t.Fatalf("%s, %s: the edited group is %+v, want the sessions %v: %v", version, order, group, want, err)
	}
	var placedProject string
	if err := pool.QueryRow(ctx, `select coalesce(project_key, '') from agent_sessions where id = $1`, moving).Scan(&placedProject); err != nil || placedProject != project {
		t.Fatalf("%s, %s: the session is placed in %q, want %s: %v", version, order, placedProject, project, err)
	}
	return group
}

func storageCutoverRequirePreviousGroupPrivacy(t *testing.T, builds *twoBuilds, previous *dispatchProcess) {
	t.Helper()
	const reader = "cutover-reader@example.com"
	if signedIn := previous.send(t, http.MethodGet, "/auth/whoami", "", asUser(reader)); signedIn.status != http.StatusOK {
		t.Fatalf("sign in the preceding build's full reader: %s", signedIn)
	}
	for _, key := range []string{"GROUPSECRET", "NOEXIST"} {
		answer := previous.send(t, http.MethodGet, "/api/v2/projects/"+key+"/access", "", asUser(reader))
		if answer.status != http.StatusNotFound {
			t.Fatalf("preceding full reader sees project %s: %s, want the missing-project answer", key, answer)
		}
	}
	for _, version := range []string{"/api/v1/delivery/session-groups", "/api/v2/session-groups"} {
		for _, operation := range []string{"rename", "add", "remove", "noop", "delete", "create-name", "create-held-session", "rename-name"} {
			t.Run(version+"/pre-existing-private/"+operation, func(t *testing.T) {
				session := "private-roll-" + version + "-" + operation
				shown := "visible-roll-" + version + "-" + operation
				if _, err := builds.database.Pool.Exec(t.Context(), `insert into agent_sessions (id, project_key, placed_by_broker, person)
					values ($1, 'GROUPSECRET', true, $2)`, session, dispatchTestLogin); err != nil {
					t.Fatal(err)
				}
				create := func(name string, sessions []string) delivery.SessionGroup {
					t.Helper()
					answer := previous.send(t, http.MethodPost, version,
						jsonBody(t, map[string]any{"name": name, "sessions": sessions}), asUser(dispatchTestLogin))
					if answer.status != http.StatusCreated {
						t.Fatalf("preceding build's owner creates the private fixture: %s", answer)
					}
					var group delivery.SessionGroup
					if err := json.Unmarshal(answer.body, &group); err != nil || group.ID == "" {
						t.Fatalf("decode preceding group: %v: %s", err, answer)
					}
					return group
				}
				hidden := create("Private crew "+version+" "+operation, []string{session, shown})
				const absent = "00000000-0000-4000-8000-000000000986"
				method, hiddenPath, missingPath := http.MethodPatch, version+"/"+hidden.ID, version+"/"+absent
				hiddenBody, missingBody := map[string]any{}, map[string]any{}
				switch operation {
				case "rename":
					hiddenBody["name"], missingBody["name"] = "Renamed "+hidden.ID, "Renamed "+hidden.ID
				case "add":
					hiddenBody["add"], missingBody["add"] = []string{"added-" + shown}, []string{"added-" + shown}
				case "remove":
					hiddenBody["remove"], missingBody["remove"] = []string{shown}, []string{shown}
				case "delete":
					method = http.MethodDelete
				case "create-name", "create-held-session":
					method, hiddenPath, missingPath = http.MethodPost, version, version
					hiddenBody = map[string]any{"name": hidden.Name, "sessions": []string{"free-" + shown}}
					missingBody = map[string]any{"name": "Absent crew " + hidden.ID, "sessions": []string{"other-" + shown}}
					if operation == "create-held-session" {
						hiddenBody["name"], hiddenBody["sessions"] = "Held crew "+hidden.ID, []string{shown}
						missingBody["name"], missingBody["sessions"] = "Missing held crew "+hidden.ID, []string{"unheld-" + shown}
					}
				case "rename-name":
					visible := create("Visible crew "+hidden.ID, []string{"rename-" + shown})
					hiddenPath, missingPath = version+"/"+visible.ID, version+"/"+visible.ID
					hiddenBody["name"], missingBody["name"] = hidden.Name, "Absent crew "+hidden.ID
				}
				snapshot := func() string {
					t.Helper()
					var body string
					if err := builds.database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
						(select to_jsonb(g) from delivery_session_groups g where id = $1::uuid),
						(select coalesce(jsonb_agg(to_jsonb(m) order by m.session_id), '[]'::jsonb)
							from delivery_session_group_members m where group_id = $1::uuid))::text`, hidden.ID).Scan(&body); err != nil {
						t.Fatal(err)
					}
					return body
				}
				before := snapshot()
				answer := previous.send(t, method, hiddenPath, jsonBody(t, hiddenBody), asUser(reader))
				after := snapshot()
				missing := previous.send(t, method, missingPath, jsonBody(t, missingBody), asUser(reader))
				normalized := strings.ReplaceAll(string(answer.body), hidden.ID, absent)
				if answer.status != missing.status || answer.code() != missing.code() ||
					answer.status >= http.StatusBadRequest && normalized != string(missing.body) {
					t.Errorf("applicable preceding-build hidden/missing comparison differs: hidden=%s missing=%s", answer, missing)
				}
				if before != after {
					t.Errorf("preceding full reader changed the private group: before=%s after=%s", before, after)
				}
			})
		}
	}
}
