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
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/contracts"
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
	if hasTable(t, builds.database, "merge_bot_marks") {
		t.Skipf("the schema of the %s has merge_bot_marks already, so it is not the one before the cutover", builds.previousName())
	}
	_, currentCommit := twoBuildCurrentSource(t)
	ctx := context.Background()
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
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
	execSQL(`insert into merge_bot_outcome_claims(repo,claimed_at) values($1,$2)`, storageCutoverRepo, at)
	execSQL(`insert into merge_bot_staging_claims(repo,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal)
		values($1,$2,$3,'00000000-0000-4000-8000-00000000c010',1)`, storageCutoverRepo, at, at.Add(time.Minute))
	queueRead := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Second)
	execSQL(`insert into merge_window_repositories(repo,default_branch,base_sha,required_checks,read_at)
		values($1,'main','base','{merge-window}',$2)`, storageCutoverRepo, queueRead)
	const queue = `[{"number":7,"head":"head-7","group":"group-7","position":1,"state":"AWAITING_CHECKS"},
		{"number":8,"head":"head-8","position":2,"state":"QUEUED","against_held":true}]`
	execSQL(`insert into merge_window_queues(repo,read_at,entries) values($1,$2,$3::jsonb)`, storageCutoverRepo, queueRead, queue)
	storageCutoverRequireTimeline(t, builds, previous, 9001, first.DeployedAt)
	storageCutoverRequireTailCommand(t, builds, builds.build.executable())

	builds.migrateLane(t, builds.executable)
	storageCutoverRequireStoredMarks(t, builds, at)
	storageCutoverRequireQueue(t, builds, queueRead, queue)
	current := builds.startCurrent(t, nil)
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

	for kind, table := range map[string]string{"outcome": "merge_bot_outcome_claims", "staging": "merge_bot_staging_claims"} {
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
		storageCutoverRequireQueue(t, builds, queueRead, queue)
		storageCutoverRequireTailCommand(t, builds, builds.build.executable())
		storageCutoverRequireTailCommand(t, builds, builds.executable)
	}
	storageCutoverRequireTimeline(t, builds, previous, 9002, first.DeployedAt)
	storageCutoverRequireTimeline(t, builds, current, 9002, first.DeployedAt)
}

// storageCutoverRequireStoredMarks runs before anything writes a mark again: each write of an old table
// fills its row of merge_bot_marks, and so hides that the migration copied none.
func storageCutoverRequireStoredMarks(t *testing.T, builds *twoBuilds, at time.Time) {
	t.Helper()
	var missing []string
	if err := builds.database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(stored.kind order by stored.kind), '{}')
		from (values ('judgement', 11::bigint, null::timestamptz, null::timestamptz, null::uuid, null::bigint),
			('outcome', null, $2::timestamptz, null, null, null),
			('staging', null, $2, $3::timestamptz, '00000000-0000-4000-8000-00000000c010', 1))
			as stored (kind, judgement, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
		where not exists (select from merge_bot_marks m where m.repo = $1 and m.kind = stored.kind
			and (m.judgement, m.claimed_at, m.half_cursor_at, m.half_cursor_id, m.half_cursor_ordinal) is not distinct from
				(stored.judgement, stored.claimed_at, stored.half_cursor_at, stored.half_cursor_id, stored.half_cursor_ordinal))`,
		storageCutoverRepo, at, at.Add(time.Minute)).Scan(&missing); err != nil {
		t.Fatalf("read the marks that the migration copied: %v", err)
	}
	if len(missing) > 0 {
		t.Fatalf("merge_bot_marks lacks what the previous build had stored: %s", strings.Join(missing, ", "))
	}
}

func storageCutoverRequireQueue(t *testing.T, builds *twoBuilds, readAt time.Time, queue string) {
	t.Helper()
	var retained, merged []map[string]any
	var retainedAt, mergedAt time.Time
	err := builds.database.Pool.QueryRow(context.Background(), `select o.read_at,o.entries,n.read_at,n.entries from merge_window_queues o
		cross join lateral (select read_at,entries from merge_bot_queue_reads where repo=o.repo and entries is not null order by read_at desc limit 1) n
		where o.repo=$1`, storageCutoverRepo).Scan(&retainedAt, &retained, &mergedAt, &merged)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("merge_bot_queue_reads lacks the queue that merge_window_queues holds")
	}
	if err != nil {
		t.Fatal(err)
	}
	var want []map[string]any
	if err := json.Unmarshal([]byte(queue), &want); err != nil {
		t.Fatal(err)
	}
	if !retainedAt.Equal(readAt) || !mergedAt.Equal(readAt) || !reflect.DeepEqual(retained, want) || !reflect.DeepEqual(merged, want) {
		t.Fatalf("queue mirror differs: retained=(%v,%v) merged=(%v,%v) want=(%v,%v)", retainedAt, retained, mergedAt, merged, readAt, want)
	}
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
	if err := conn.WriteJSON(live.LiveSubscribe{
		Type: "subscribe", Sub: sub,
		View: live.LiveView{DeliveryLiveView: live.DeliveryLiveView{
			Kind: "timeline", Window: &live.DeliveryLiveWindow{From: &fromText, To: &toText},
		}},
	}); err != nil {
		t.Fatalf("%s subscribe to the /ws/live timeline: %v", builds.buildName(p), err)
	}
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("%s read the /ws/live timeline snapshot: %v\n%s", builds.buildName(p), err, p.Output.String())
		}
		var frame live.DeliveryLiveSnapshot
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
