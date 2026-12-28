//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const rankCutoverStamp = "6648664866486648664866486648664866486648"

var rankCutoverDownMigration = filepath.Join("..", "..", "internal", "dispatch", "store", "migrations",
	"20261207062052_project_rank_orders_one_board_order.down.sql")

func TestTheDeliveryRankCutoverWaitsForTheRollAndARollbackRanksByBoardRankAlone(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	stamped := cmdtest.BuildStamped(t, "envoy-dispatch-rank-cutover", rankCutoverStamp, serverTag)
	dispatchSlots.reserve(t, 3)
	startCurrent := func() *dispatchProcess {
		options := builds.options(nil)
		options.Binary = stamped
		builds.b = startDispatchProcessWith(t, builds.databaseURL(t), options)
		builds.b.waitHealthy(t)
		return builds.b
	}
	ctx := context.Background()

	previous := builds.startPrevious(t, nil)
	current := startCurrent()
	project := uniqueProjectKey(t, "RANK")
	previous.createProject(t, project, "Delivery rank cutover")
	lower, _ := previous.createIssueIn(t, project, "Lower on the board", "Ranked below.")
	higher, _ := previous.createIssueIn(t, project, "Higher on the board", "Ranked above.")
	if _, err := builds.database.Pool.Exec(ctx,
		`update issues set rank = case key when $1 then 'b' else 'a' end where key in ($1, $2)`, lower, higher); err != nil {
		t.Fatalf("place the two issues on the board: %v", err)
	}
	if _, err := builds.database.Pool.Exec(ctx, `
		insert into legion_settings (project, state_url, created_by) values ($1, 'http://127.0.0.1:9', '{"kind":"user","id":"alice"}')`,
		project); err != nil {
		t.Fatalf("give %s a Legion setting: %v", project, err)
	}

	listed := rankProjectListed(t, builds, previous, project)
	_, readsSetting := listed["rank_order"]
	t.Logf("the %s ranks each project by its stored setting, which its project list shows as rank_order: %t", builds.previousName(), readsSetting)
	if decision := rankDecision(t, builds, previous, project, lower, higher); decision.status != http.StatusOK || decision.setting == nil {
		t.Fatalf("before the cutover the %s's rank route answered %s, want a decision naming its rank_order", builds.previousName(), decision.answer)
	}
	if made := rankCutoverDefault(t, builds); readsSetting && made != "" {
		t.Fatalf("while both builds serve, project_rank_orders.rank_order has the default %s, want none: no cutover while two builds serve", made)
	}

	if readsSetting {
		proveDeliveryRankMigrationLocks(t, builds.build)
	}

	stop(t, previous)
	first := 0
	if readsSetting {
		first = 1
	}
	if first = awaitRankCutover(t, builds, project, first); readsSetting && first != 1 {
		t.Fatalf("the first cutover left %d cutover events of %s, want 1", first, project)
	}

	previous = builds.startPrevious(t, nil)
	rankProjectListed(t, builds, previous, project)
	if answer := previous.send(t, http.MethodGet, "/api/v2/projects?limit=200", "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("after the cutover the %s's GET /api/v2/projects answered %s, want 200", builds.previousName(), answer)
	}
	decision := rankDecision(t, builds, previous, project, lower, higher)
	switch {
	case readsSetting && (decision.status == http.StatusOK || decision.status == http.StatusNotFound):
		t.Fatalf("after the cutover the %s, which ranks by the stored setting, answered %s, want no decision from the route it serves", builds.previousName(), decision.answer)
	case !readsSetting && (decision.status != http.StatusOK || decision.setting == nil || *decision.setting != string(deliveryrank.BoardRankAlone)):
		t.Fatalf("after the cutover the %s, which reads no setting, answered %s, want a decision naming board_rank_alone", builds.previousName(), decision.answer)
	}
	t.Logf("after the cutover the %s's rank route answered %s", builds.previousName(), decision.answer)

	stop(t, current)
	awaitAnnounced(t, builds, builds.build.commit)
	down, err := os.ReadFile(rankCutoverDownMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := builds.database.Pool.Exec(ctx, string(down)); err != nil {
		t.Fatalf("run the down migration: %v", err)
	}
	var rows string
	if err := builds.database.Pool.QueryRow(ctx, `
		select coalesce(string_agg(p.key || '=' || coalesce(r.rank_order, case when r.project_key is null then 'none' else 'null' end), ',' order by p.key), '')
		from projects p left join project_rank_orders r on r.project_key = p.key
		where r.rank_order is distinct from 'board_rank_alone'`).Scan(&rows); err != nil {
		t.Fatalf("read the projects' rows of project_rank_orders: %v", err)
	}
	if rows != "" {
		t.Fatalf("after the down migration these projects have no row holding board_rank_alone: %s", rows)
	}
	if decision := rankDecision(t, builds, previous, project, lower, higher); decision.status != http.StatusOK || decision.setting == nil || *decision.setting != string(deliveryrank.BoardRankAlone) {
		t.Fatalf("after the rollback the %s, serving alone, answered %s, want a decision naming board_rank_alone", builds.previousName(), decision.answer)
	}

	startCurrent()
	stop(t, previous)
	if again := awaitRankCutover(t, builds, project, first+1); readsSetting && again != 2 {
		t.Fatalf("the cutover after the rollback left %d cutover events of %s, want 2: one of each cutover", again, project)
	}
}

func rankProjectListed(t *testing.T, builds *twoBuilds, p *dispatchProcess, project string) map[string]json.RawMessage {
	t.Helper()
	answer := p.send(t, http.MethodGet, "/api/v1/projects", "", asUser(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("the %s's GET /api/v1/projects answered %s, want 200", builds.buildName(p), answer)
	}
	var projects []map[string]json.RawMessage
	if err := json.Unmarshal(answer.body, &projects); err != nil {
		t.Fatalf("decode the %s's GET /api/v1/projects: %v: %s", builds.buildName(p), err, answer.body)
	}
	for _, listed := range projects {
		if string(listed["key"]) == `"`+project+`"` {
			return listed
		}
	}
	t.Fatalf("the %s's GET /api/v1/projects does not list %s: %s", builds.buildName(p), project, answer.body)
	return nil
}

type rankAnswer struct {
	status  int
	setting *string
	answer  httpAnswer
}

func rankDecision(t *testing.T, builds *twoBuilds, p *dispatchProcess, project, lower, higher string) rankAnswer {
	t.Helper()
	answer := p.send(t, http.MethodPost, "/api/v2/projects/"+project+"/delivery-rank",
		jsonBody(t, map[string]any{"returned": []string{}, "starting": []string{lower, higher}}), asUser(dispatchTestLogin))
	if answer.status == http.StatusNotFound && answer.code() == "NOT_FOUND" {
		t.Fatalf("the %s serves no POST /api/v2/projects/{key}/delivery-rank (%s): this row needs a previous build of the reader release or later", builds.buildName(p), answer)
	}
	var decision struct {
		Setting *string `json:"rank_order"`
	}
	if answer.status == http.StatusOK {
		if err := json.Unmarshal(answer.body, &decision); err != nil {
			t.Fatalf("decode the %s's rank answer: %v: %s", builds.buildName(p), err, answer.body)
		}
	}
	return rankAnswer{status: answer.status, setting: decision.Setting, answer: answer}
}

func rankCutoverDefault(t *testing.T, builds *twoBuilds) string {
	t.Helper()
	var value string
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select coalesce(pg_get_expr(d.adbin, d.adrelid), '')
		from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where a.attrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'`).Scan(&value); err != nil {
		t.Fatalf("read the default of project_rank_orders.rank_order: %v", err)
	}
	return value
}

func awaitAnnounced(t *testing.T, builds *twoBuilds, commit string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the announcement of %s, serving alone", commit), func() (string, bool) {
		var latest *string
		if err := builds.database.Pool.QueryRow(context.Background(),
			`select (select commit from server_build_announcements order by seq desc limit 1)`).Scan(&latest); err != nil {
			t.Fatalf("read the latest announcement: %v", err)
		}
		return fmt.Sprint(latest), latest != nil && *latest == commit
	})
}

func awaitRankCutover(t *testing.T, builds *twoBuilds, project string, events int) int {
	t.Helper()
	type reading struct {
		made             string
		others, appended int
	}
	read := testwait.Until(t, fmt.Sprintf("the cutover, with at least %d cutover events of %s, once only this tree's build serves", events, project), func() (reading, bool) {
		var now reading
		if err := builds.database.Pool.QueryRow(context.Background(), `
			select (select count(*) from projects p left join project_rank_orders r on r.project_key = p.key
			        where r.rank_order is distinct from 'one_board_order'),
			       (select count(*) from events where type = 'project.updated' and project_key = $1 and actor->>'kind' = $2 and actor->>'id' = $3)`,
			project, model.DeliveryRankCutoverActor.Kind, model.DeliveryRankCutoverActor.ID).Scan(&now.others, &now.appended); err != nil {
			t.Fatalf("read the cutover: %v", err)
		}
		now.made = rankCutoverDefault(t, builds)
		return now, now.made == "'one_board_order'::text" && now.others == 0 && now.appended >= events
	})
	t.Logf("the cutover is made: default %s, %d cutover events of %s", read.made, read.appended, project)
	return read.appended
}
