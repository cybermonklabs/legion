//go:build twobuild

// The delivery-rank cutover across a roll and a rollback, on the database both builds share
// (twobuild_harness_test.go holds the harness both builds start with). The cutover is made by
// a process of this tree when the startup announcer finds every live server process serving its own
// stamped commit (api.DeliveryRankCutover, startup.Deps.Agreed), so the row runs this tree as a
// stamped build of its own: the harness's unstamped build, which every other row runs, never agrees
// with anything and never makes it.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rankCutoverStamp is the commit this tree's build of the row is stamped with: one the previous
// build is not, so the registry shows two commits while both serve.
const rankCutoverStamp = "6648664866486648664866486648664866486648"

// rankCutoverDownMigration is the rollback script of the migration that admits the cutover's value,
// as an operator runs it by hand.
var rankCutoverDownMigration = filepath.Join("..", "..", "internal", "dispatch", "store", "migrations",
	"20261207062052_project_rank_orders_one_board_order.down.sql")

// rankProjectListed is the members p's GET /api/v1/projects lists project with, failing t unless
// it answers 200 and lists it.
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

// rankAnswer is an answer of the per-project rank route: its status, the rank_order a decision
// names (nil for an answer that names none) and the whole answer for a failure to print.
type rankAnswer struct {
	status  int
	setting *string
	answer  httpAnswer
}

// rankDecision asks p's POST /api/v2/projects/{key}/delivery-rank for the line of the two issues
// starting. A 404 that names no route fails t: the previous build predates the route.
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

// rankCutoverDefault is the default of project_rank_orders.rank_order as the catalog prints it, ""
// for none.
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

// awaitAnnounced waits until the latest announcement of the fleet's build names commit: the
// previous build, serving alone, has announced its agreement.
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

// awaitRankCutover waits until the cutover is made: one_board_order is the default of
// project_rank_orders.rank_order and every project's row holds it, and project, which has a Legion
// setting, has at least events project.updated events of the cutover's actor. It answers how many
// it has then.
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
