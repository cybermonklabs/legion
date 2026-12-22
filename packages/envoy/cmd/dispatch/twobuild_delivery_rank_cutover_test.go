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
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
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

// The cutover waits for the roll, and the rollback script puts every project on board_rank_alone
// and narrows the check. The row creates a project with a Legion setting and two issues through
// the previous build and starts this tree's stamped build beside it. While both serve, the
// previous build's project reads and its POST /api/v2/projects/{key}/delivery-rank answer. Where
// the previous build reads the setting (readsSetting), the row also runs
// proveDeliveryRankMigrationLocks (twobuild_delivery_rank_migrations_test.go), which reads both
// pending delivery-rank forward files for a lock of projects and then applies them with another
// session holding projects EXCLUSIVE. Once the previous build's process goes, the cutover is made:
// one_board_order is the default of project_rank_orders.rank_order and every project's row holds
// it. A process of the previous build started after that still answers its project reads. Then the
// rollback: this tree's process stops, the previous build serving alone announces its build, as
// every release's server announces the fleet's build, the migration's down script runs, every
// project has a row holding board_rank_alone, and the previous build answers rank_order
// board_rank_alone. A process of this tree started again, whose boot applies nothing since the
// script keeps the migration's version row, widens the check again and makes the cutover again,
// which appends the project's project.updated, once the previous build's process goes: the fleet's
// latest agreement is on the previous build, so the rollback is over.
//
// What the previous build does around the cutover is the build's own, and the row reads which it is
// from its project list before the cutover:
//
//   - A build that ranks each project by its stored setting, as the release that stores the
//     setting in a table does from project_rank_orders, lists rank_order. Nothing of it makes the
//     cutover, and the lane's database holds none: no cutover is made while both
//     builds serve, the first one appends the project's project.updated, and after it the build's
//     rank route answers no decision, since the build refuses a value it does not know.
//   - A build that reads no setting, as this tree built as the previous build is (CI's same-build
//     job), lists none. It makes the cutover itself, stamped, and may have made it when it booted
//     alone on the lane's database, before the row created the project, whose row then takes the
//     default and which gets no event of the first cutover. Its rank route answers
//     board_rank_alone throughout, and after the rollback it tries the cutover again and is refused
//     by the narrowed check until another build's agreement has been announced.
//
// The previous build must serve the per-project rank route and read the setting from
// project_rank_orders, as the release that stores the setting in a table does: a build before the
// route fails the row at its first rank read, naming the route, and one that reads
// projects.rank_order, as the reader release does, fails it once the cutover is made, since the
// cutover writes no row of projects and that build's rank route still answers a decision.
func TestTheDeliveryRankCutoverWaitsForTheRollAndARollbackRanksByBoardRankAlone(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	stamped := cmdtest.BuildStamped(t, "envoy-dispatch-rank-cutover", rankCutoverStamp, serverTag)
	// After the lane's template and the stamped build, so no slot is held while either waits. The
	// row runs both builds' processes at once, and beside a previous build that reads the setting,
	// proveDeliveryRankMigrationLocks boots that build a third time to migrate its own template.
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
	// The previous build, serving alone, announces its build first, so the script runs with the
	// fleet's latest agreement on it: a build of this tree's release serving as the previous build
	// (CI's same-build job) holds the rollback then, rather than ending it at its next pass.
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
