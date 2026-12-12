//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ruleProjectRegistryLock int64 = 0x4450524F43524547
const ruleProjectEarlierApplication = "test-earlier-rule-project"

func ruleProjectBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	builds := newTwoBuilds(t)
	probe := builds.startPrevious(t, nil)
	var writer int
	if err := builds.database.Pool.QueryRow(t.Context(), `select rule_project_writer from server_processes where commit=$1 order by started_at desc limit 1`, builds.build.commit).Scan(&writer); err != nil {
		t.Fatal(err)
	}
	stop(t, probe)
	if writer == 1 {
		t.Skip("the previous process registers rule_project_writer=1; this is the same-feature pairing, not an earlier writer")
	}
	if writer != 0 {
		t.Fatalf("the previous process registers unknown copied-project writer %d", writer)
	}
	return builds
}

func ruleProjectTwoExec(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func ruleProjectTwoState(t *testing.T, builds *twoBuilds) store.RuleProjectFillState {
	t.Helper()
	state, err := builds.database.RuleProjectFillState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func ruleProjectTwoFill(t *testing.T, builds *twoBuilds) {
	t.Helper()
	if err := storetest.AgeRuleProjectMark(t.Context(), builds.database); err != nil {
		t.Fatal(err)
	}
	if _, err := (store.RuleProjectFill{Commit: "two-build-proof", Batch: 7, Poll: time.Millisecond}).Run(t.Context(), builds.database); err != nil {
		t.Fatal(err)
	}
	if state := ruleProjectTwoState(t, builds); !state.Writing || !state.Reading {
		t.Fatalf("full pass left copies off: %+v", state)
	}
}

func ruleProjectTwoStart(t *testing.T, builds *twoBuilds, previous bool) *dispatchProcess {
	t.Helper()
	options := builds.options(nil)
	options.Binary = builds.binary
	application := "test-current-rule-project"
	if previous {
		options.Binary = builds.build.path("envoy-dispatch")
		options.WebDist = builds.build.path("web")
		application = ruleProjectEarlierApplication
	}
	process := startDispatchProcessWith(t, builds.databaseURL(t)+"&application_name="+application, options)
	if previous {
		builds.a = process
	} else {
		builds.b = process
	}
	return process
}

func TestARevertBootsWithTheCopiesOff(t *testing.T) {
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("graceful/missing_last_deregistration_guard=%t", control), func(t *testing.T) {
			builds := ruleProjectBuilds(t)
			current := ruleProjectStartFilledCurrent(t, builds)
			project := uniqueProjectKey(t, "REV")
			current.createProject(t, project, "Revert compatibility")
			issue, spec := current.createIssueIn(t, project, "A document left for an earlier boot", "# Spec\n\nAn earlier boot reads this document.\n")
			ruleProjectTwoPrivate(t, builds.database, project)
			ruleProjectTwoFill(t, builds)
			counts := ruleProjectCountLookups(t, builds.database)
			if control {
				rows, err := builds.database.Pool.Query(t.Context(), `select tgname::text from pg_trigger where tgrelid='server_processes'::regclass and not tgisinternal and (tgtype & 8)<>0 and pg_get_triggerdef(oid) like '%rule_project%'`)
				if err != nil {
					t.Fatal(err)
				}
				names, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				if len(names) != 1 {
					t.Fatalf("last-deregistration control found %v", names)
				}
				ruleProjectTwoExec(t, builds.database.Pool, "alter table server_processes disable trigger "+pgx.Identifier{names[0]}.Sanitize())
			}
			stop(t, current)
			state := ruleProjectTwoState(t, builds)
			if !control && (state.Writing || state.Reading) {
				t.Fatalf("last graceful deregistration kept copies acting: %+v", state)
			}
			ruleProjectTwoExec(t, builds.database.Pool, `delete from document_search where artifact_id=$1::uuid`, spec)
			ruleProjectTwoExec(t, builds.database.Pool, `update document_search_backfill set artifact_id='00000000-0000-0000-0000-000000000000',done=false`)
			ruleProjectTwoExec(t, builds.database.Pool, `select delivery_change_log_pending('issue_facts',null,$1,$2,null,null)`, project, issue)
			counts.reset(t)
			registry, err := builds.database.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer registry.Release()
			ruleProjectTwoExec(t, registry, `select pg_advisory_lock($1)`, ruleProjectRegistryLock)
			previous := ruleProjectTwoStart(t, builds, true)
			testwait.Until(t, "the earlier boot writes before it registers", func() (string, bool) {
				var searched, pending, registered int
				err := builds.database.Pool.QueryRow(t.Context(), `select (select count(*) from document_search where artifact_id=$1::uuid),(select count(*) from delivery_changes_pending),(select count(*) from server_processes where commit=$2)`, spec, builds.build.commit).Scan(&searched, &pending, &registered)
				if err != nil {
					t.Fatal(err)
				}
				return previous.Output.String(), searched == 1 && pending == 0 && registered == 0
			})
			calls := counts.total(t)
			if control && calls == 0 {
				t.Fatal("dropping the graceful-stop guard did not make an earlier boot call a copy lookup")
			}
			if !control && calls != 0 {
				t.Fatalf("earlier boot called copied-project lookups %d times before registration", calls)
			}
			if !control {
				var markers int
				if err := builds.database.Pool.QueryRow(t.Context(), `select count(*) from rule_project_own_updates`).Scan(&markers); err != nil {
					t.Fatal(err)
				}
				if markers != 0 {
					t.Fatalf("earlier boot wrote %d internal upkeep markers", markers)
				}
			}
			ruleProjectTwoExec(t, registry, `select pg_advisory_unlock($1)`, ruleProjectRegistryLock)
			previous.waitHealthy(t)
			previous.call(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK)
			if state := ruleProjectTwoState(t, builds); state.Writing || state.Reading {
				t.Fatalf("earlier admission kept copies acting: %+v", state)
			}
			stop(t, previous)
			counts.restore(t)
			current = ruleProjectStartFilledCurrent(t, builds)
			current.call(t, http.MethodGet, "/api/v1/artifacts/"+spec+"/text", "", http.StatusOK)
		})
	}
	t.Run("an_ungraceful_stop_leaves_safe_empty_tuple_ends", func(t *testing.T) {
		builds := ruleProjectBuilds(t)
		current := ruleProjectStartFilledCurrent(t, builds)
		project := uniqueProjectKey(t, "CRSH")
		current.createProject(t, project, "An ungraceful revert")
		issue, spec := current.createIssueIn(t, project, "A node an earlier boot fills", "# Spec\n\nThe document survives the process.\n")
		ruleProjectTwoFill(t, builds)
		if err := current.Cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the current process to exit without deregistration", current.Exited)
		const ask = "00000000-0000-4000-8000-000000000793"
		ruleProjectTwoExec(t, builds.database.Pool, `insert into asks(id,issue_key,author,question) values($1::uuid,$2,'{"kind":"user","id":"alice"}','Can an earlier boot fill this node?')`, ask, issue)
		ruleProjectTwoExec(t, builds.database.Pool, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted) values('artifact',$1,'mentions','ask',$2,now(),'{}',0,true)`, issue+"/spec", ask)
		var tuple int64
		if err := builds.database.Pool.QueryRow(t.Context(), `select max(seq) from graph_tuples where to_kind='ask' and to_id=$1`, ask).Scan(&tuple); err != nil {
			t.Fatal(err)
		}
		registry, err := builds.database.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer registry.Release()
		ruleProjectTwoExec(t, registry, `select pg_advisory_lock($1)`, ruleProjectRegistryLock)
		previous := ruleProjectTwoStart(t, builds, true)
		testwait.Until(t, "the earlier boot to fill the ask before registration", func() (string, bool) {
			var filled bool
			if err := builds.database.Pool.QueryRow(t.Context(), `select exists(select from graph_nodes where kind='ask' and id=$1 and project_key=$2)`, ask, project).Scan(&filled); err != nil {
				t.Fatal(err)
			}
			return previous.Output.String(), filled
		})
		var copy *string
		if err := builds.database.Pool.QueryRow(t.Context(), `select to_rule_project from graph_tuples where seq=$1`, tuple).Scan(&copy); err != nil {
			t.Fatal(err)
		}
		if copy != nil {
			t.Fatalf("the earlier node fill repaired a committed tuple before registration: %v", *copy)
		}
		ruleProjectRequireEarlierAnswers(t, builds)
		ruleProjectTwoExec(t, registry, `select pg_advisory_unlock($1)`, ruleProjectRegistryLock)
		previous.waitHealthy(t)
		if state := ruleProjectTwoState(t, builds); state.Writing || state.Reading {
			t.Fatal("earlier registration did not turn copies off")
		}
		stop(t, previous)
		ruleProjectTwoExec(t, builds.database.Pool, `delete from server_processes where rule_project_writer=1`)
		ruleProjectTwoFill(t, builds)
		if err := builds.database.Pool.QueryRow(t.Context(), `select to_rule_project from graph_tuples where seq=$1`, tuple).Scan(&copy); err != nil {
			t.Fatal(err)
		}
		if copy == nil || *copy != project {
			t.Fatalf("the next full pass left tuple copy %v, want %s", copy, project)
		}
		current = builds.startCurrent(t, nil)
		current.call(t, http.MethodGet, "/api/v1/artifacts/"+spec+"/text", "", http.StatusOK)
	})
}

func TestThePreviousBuildsWritesHoldTheirRowsProject(t *testing.T) {
	builds := ruleProjectBuilds(t)
	previous := builds.startPrevious(t, nil)
	project := uniqueProjectKey(t, "OLDW")
	previous.createProject(t, project, "Writes of the earlier build")
	issue, spec := previous.createIssueIn(t, project, "Rows written without copy columns", "# Spec\n\nA paragraph cites dispatch://"+project+"-99.\n")
	previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", `{"body":"A comment cites dispatch://`+project+`-99."}`, http.StatusCreated)
	previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", `{"question":"Does the earlier build keep each row?"}`, http.StatusCreated)
	previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", `{"body":"A message on the issue.","target":"session:earlier-project-reader","delivery":"btw"}`, http.StatusCreated)
	priority := strings.ToLower(project) + "-priority"
	previous.call(t, http.MethodPost, "/api/v1/priorities", jsonBody(t, map[string]string{"id": priority, "title": "The earlier fill's priority"}), http.StatusCreated)
	if _, err := stateAdvances(issue, priority).send(previous); err != nil {
		t.Fatal(err)
	}
	if state := ruleProjectTwoState(t, builds); state.Writing || state.Reading {
		t.Fatalf("earlier process wrote with copies acting: %+v", state)
	}
	ruleProjectRequireEarlierAnswers(t, builds)
	ruleProjectTwoPrivate(t, builds.database, project)
	stop(t, previous)
	ruleProjectTwoFill(t, builds)
	ruleProjectRequireEveryCopy(t, builds.database)
	ruleProjectRequireEarlierAnswers(t, builds)
	current := builds.startCurrent(t, nil)
	current.call(t, http.MethodGet, "/api/v1/artifacts/"+spec+"/text", "", http.StatusOK)
	stop(t, current)
	t.Run("an_earlier_fill_batch_is_upkeep", func(t *testing.T) { ruleProjectEarlierMembershipFill(t, builds, project, issue) })
}

func TestAnEarlierPeerServingThroughAHeartbeatLapse(t *testing.T) {
	builds := ruleProjectBuilds(t)
	previous := ruleProjectTwoStart(t, builds, true)
	previous.waitHealthy(t)
	project := uniqueProjectKey(t, "LAPS")
	previous.createProject(t, project, "A serving peer with failed heartbeats")
	issue, spec := previous.createIssueIn(t, project, "The peer serves while its registry cannot renew", "# Spec\n\nBefore the lapse.\n")
	ruleProjectTwoPrivate(t, builds.database, project)
	registry, err := builds.database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Release()
	ruleProjectTwoExec(t, registry, `select pg_advisory_lock($1)`, ruleProjectRegistryLock)
	ruleProjectTwoExec(t, builds.database.Pool, `update server_processes set heartbeat_at=now()-interval '11 minutes' where rule_project_writer=0`)
	if err := storetest.AgeRuleProjectMark(t.Context(), builds.database); err != nil {
		t.Fatal(err)
	}
	previous.awaitLog(t, "heartbeat", "error=")
	ruleProjectTwoFill(t, builds)
	row, err := builds.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer row.Rollback(context.Background())
	ruleProjectTwoExec(t, row, `select from server_processes where rule_project_writer=0 for update`)
	ruleProjectTwoExec(t, registry, `select pg_advisory_unlock($1)`, ruleProjectRegistryLock)
	previous.call(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK)
	missing := project + "-2"
	ruleProjectTwoExec(t, builds.database.Pool, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted) values('artifact',$1,'mentions','issue',$2,now(),'{}',0,true)`, issue+"/spec", missing)
	created, _ := previous.createIssueIn(t, project, "The issue named before its node", "# Spec\n\nMade after its citation.\n")
	if created != missing {
		t.Fatalf("the earlier create made %s, want the cited next key %s", created, missing)
	}
	var copy *string
	if err := builds.database.Pool.QueryRow(t.Context(), `select to_rule_project from graph_tuples where to_kind='issue' and to_id=$1 order by seq desc limit 1`, missing).Scan(&copy); err != nil {
		t.Fatal(err)
	}
	if copy != nil {
		t.Fatalf("earlier graph writer unexpectedly repaired the tuple: %s", *copy)
	}
	ruleProjectRequireEarlierAnswers(t, builds)
	ruleProjectEarlierDeadlock(t, builds, previous, spec)
	ruleProjectEarlierCycle(t, builds, previous, false)
	ruleProjectEarlierCycle(t, builds, previous, true)
	owed := ruleProjectEarlierBackgroundRefusal(t, builds, previous, project)
	before := ruleProjectTwoState(t, builds).Generation
	if err := row.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the recovered heartbeat to readmit the earlier process", func() (store.RuleProjectFillState, bool) {
		state := ruleProjectTwoState(t, builds)
		return state, state.Generation > before && !state.Writing && !state.Reading
	})
	ruleProjectTwoExec(t, builds.database.Pool, `drop trigger test_rule_project_tick_deadlock on document_blocks;drop function test_rule_project_tick_deadlock()`)
	ruleProjectReconcileBlocks(t, builds.database)
	var completed bool
	if err := builds.database.Pool.QueryRow(t.Context(), `select version is not null from document_block_versions where artifact_id=$1::uuid`, owed).Scan(&completed); err != nil {
		t.Fatal(err)
	}
	if !completed {
		t.Fatal("the post-admission pass did not complete the earlier process's refused background document")
	}
	stop(t, previous)
	ruleProjectTwoFill(t, builds)
	ruleProjectRequireEveryCopy(t, builds.database)
	ruleProjectRequireEarlierAnswers(t, builds)
}

func ruleProjectCreatedID(t *testing.T, body []byte) string {
	t.Helper()
	var object struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &object); err != nil || object.ID == "" {
		t.Fatalf("create supplied no id: %v: %s", err, body)
	}
	return object.ID
}

type ruleProjectLookupCounts struct {
	database               *store.Store
	sequences, definitions []string
}

func ruleProjectCountLookups(t *testing.T, database *store.Store) *ruleProjectLookupCounts {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select p.proname::text,pg_get_functiondef(p.oid),pg_get_function_arguments(p.oid),pg_get_function_result(p.oid),p.pronargs from pg_proc p where p.pronamespace='public'::regnamespace and p.proname like 'dispatch_rule_project_of_%' order by p.proname`)
	if err != nil {
		t.Fatal(err)
	}
	type definition struct {
		name, sql, args, result string
		count                   int
	}
	definitions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[definition])
	if err != nil {
		t.Fatal(err)
	}
	if len(definitions) == 0 {
		t.Fatal("no copied-project lookup can be counted")
	}
	counts := &ruleProjectLookupCounts{database: database}
	for index, d := range definitions {
		seq := fmt.Sprintf("test_rule_project_count_%d", index)
		original := fmt.Sprintf("test_rule_project_lookup_%d", index)
		counts.sequences = append(counts.sequences, seq)
		counts.definitions = append(counts.definitions, d.sql)
		ruleProjectTwoExec(t, database.Pool, "create sequence public."+seq)
		ruleProjectTwoExec(t, database.Pool, strings.Replace(d.sql, "FUNCTION public."+d.name+"(", "FUNCTION public."+original+"(", 1))
		var args []string
		for n := 1; n <= d.count; n++ {
			args = append(args, fmt.Sprintf("$%d", n))
		}
		ruleProjectTwoExec(t, database.Pool, fmt.Sprintf(`create or replace function public.%s(%s) returns %s language plpgsql volatile security invoker set search_path=pg_catalog,public as $$begin perform nextval('public.%s');return public.%s(%s);end$$`, d.name, d.args, d.result, seq, original, strings.Join(args, ",")))
	}
	return counts
}
func (c *ruleProjectLookupCounts) reset(t *testing.T) {
	t.Helper()
	for _, seq := range c.sequences {
		ruleProjectTwoExec(t, c.database.Pool, "alter sequence public."+seq+" restart")
	}
}
func (c *ruleProjectLookupCounts) total(t *testing.T) int64 {
	t.Helper()
	var total int64
	for _, seq := range c.sequences {
		var n int64
		if err := c.database.Pool.QueryRow(t.Context(), "select case when is_called then last_value else 0 end from public."+seq).Scan(&n); err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}
func (c *ruleProjectLookupCounts) restore(t *testing.T) {
	t.Helper()
	for _, definition := range c.definitions {
		ruleProjectTwoExec(t, c.database.Pool, definition)
	}
}

func ruleProjectRequireEveryCopy(t *testing.T, database *store.Store) {
	t.Helper()
	plan, err := database.RuleProjectFillPlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range plan {
		rows, err := database.Pool.Query(t.Context(), `select copy_name,expression from dispatch_rule_project_copy_plan($1)`, table.Table)
		if err != nil {
			t.Fatal(err)
		}
		type expression struct{ column, sql string }
		expressions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[expression])
		if err != nil {
			t.Fatal(err)
		}
		for _, copy := range expressions {
			var wrong int
			if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+pgx.Identifier{table.Table}.Sanitize()+" l where l."+pgx.Identifier{copy.column}.Sanitize()+" is distinct from ("+copy.sql+")").Scan(&wrong); err != nil {
				t.Fatal(err)
			}
			if wrong != 0 {
				t.Errorf("%s.%s has %d values different from its source", table.Table, copy.column, wrong)
			}
		}
	}
}

func ruleProjectReconcileBlocks(t *testing.T, database *store.Store) {
	t.Helper()
	service := docs.New(docs.Deps{Store: database})
	defer service.Shutdown(context.Background())
	var cursors docs.BlockIndexCursors
	for {
		tick, err := service.ReconcileBlockIndex(t.Context(), cursors, nil)
		if err != nil {
			t.Fatal(err)
		}
		cursors = tick.Cursor
		if tick.OwedDocuments+tick.OwedItems+tick.OwedItemBlocks+tick.OwedTexts == 0 {
			return
		}
	}
}

func ruleProjectEarlierDeadlock(t *testing.T, builds *twoBuilds, previous *dispatchProcess, spec string) {
	t.Helper()
	const refusal = `create function test_rule_project_deadlock() returns trigger language plpgsql as $$begin
	 if current_setting('application_name')='test-earlier-rule-project' and new.artifact_id::text=tg_argv[0] then raise exception 'test version deadlock' using errcode='40P01';end if;return new;end$$`
	ruleProjectTwoExec(t, builds.database.Pool, refusal)
	ruleProjectTwoExec(t, builds.database.Pool, "create trigger test_rule_project_deadlock before insert on artifact_versions for each row execute function test_rule_project_deadlock('"+spec+"')")
	var before int
	if err := builds.database.Pool.QueryRow(t.Context(), `select max(number) from artifact_versions where artifact_id=$1::uuid`, spec).Scan(&before); err != nil {
		t.Fatal(err)
	}
	var issue string
	if err := builds.database.Pool.QueryRow(t.Context(), `select issue_key from artifacts where id=$1::uuid`, spec).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/issues/" + issue + "/artifacts"
	answer := previous.send(t, http.MethodPost, path, jsonBody(t, map[string]any{"name": "spec.md", "content": "# Spec\n\nAfter the lapse.\n", "precondition": previous.uploadBase(t, path, "spec.md")}), asUser(dispatchTestLogin))
	if answer.status != 500 {
		t.Fatalf("an earlier request whose version write met 40P01 answered %d: %s", answer.status, answer.body)
	}
	var after int
	if err := builds.database.Pool.QueryRow(t.Context(), `select max(number) from artifact_versions where artifact_id=$1::uuid`, spec).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("refused version advanced from %d to %d", before, after)
	}
	ruleProjectTwoExec(t, builds.database.Pool, `drop trigger test_rule_project_deadlock on artifact_versions;drop function test_rule_project_deadlock()`)
}

func ruleProjectEarlierMembershipFill(t *testing.T, builds *twoBuilds, project, issue string) {
	t.Helper()
	ruleProjectTwoExec(t, builds.database.Pool, `delete from priority_members;delete from priority_member_projects_owed;update priority_members_fill set cursor='',done=false,completed_at=null,migration_xid=pg_current_xact_id()`)
	previous := builds.startPrevious(t, nil)
	testwait.Until(t, "the earlier membership fill to finish", func() (bool, bool) {
		done, err := builds.database.PriorityMembersFillDone(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return done, done
	})
	var rows, empty int
	if err := builds.database.Pool.QueryRow(t.Context(), `select count(*),count(*) filter(where rule_projects is null) from priority_members`).Scan(&rows, &empty); err != nil {
		t.Fatal(err)
	}
	if rows == 0 || empty != 0 {
		t.Fatalf("earlier membership fill inserted %d rows, %d with empty chain copies", rows, empty)
	}
	var owed int
	if err := builds.database.Pool.QueryRow(t.Context(), `select count(*) from priority_member_projects_owed where issue_key=$1`, issue).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if owed == 0 {
		t.Fatal("the earlier fill's recompute owed no root key")
	}
	report, err := graphcensus.CensusPriorityMembers(t.Context(), builds.database)
	if err != nil {
		t.Fatal(err)
	}
	if report.Differences() != 0 {
		t.Fatalf("earlier membership fill differs from the walk: %+v", report)
	}
	if rewritten, err := builds.database.DrainPriorityMemberProjects(t.Context()); err != nil || rewritten != 0 {
		t.Fatalf("draining the earlier fill rewrote %d: %v", rewritten, err)
	}
	previous.call(t, http.MethodGet, "/api/v1/priorities?project="+project, "", http.StatusOK)
	stop(t, previous)
}

var ruleProjectBaseCall = regexp.MustCompile(`\b(?:public\.)?(dispatch_[a-z0-9_]+)\s*\(`)

func ruleProjectRequireEarlierAnswers(t *testing.T, builds *twoBuilds) {
	t.Helper()
	base := storetest.OpenRuleProjectBase(t)
	rows, err := base.Pool.Query(t.Context(), `select tablename::text,qual from pg_policies where schemaname='public' and policyname='viewer' order by tablename`)
	if err != nil {
		t.Fatal(err)
	}
	type policy struct{ table, using string }
	policies, err := pgx.CollectRows(rows, pgx.RowToStructByPos[policy])
	if err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, builds.database)
	owner := storetest.RequestAsOwner(t, builds.database)
	ruleProjectInstallBaseRules(t, base, builds.database)
	var privateProjects []string
	if err := builds.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(key order by key),'{}') from projects where visibility='private'`).Scan(&privateProjects); err != nil {
		t.Fatal(err)
	}
	viewers := []model.Viewer{
		{Open: true, AnyPrivate: len(privateProjects) > 0, Person: dispatchTestLogin, Sees: privateProjects},
		{Open: true, AnyPrivate: len(privateProjects) > 0, Person: "outsider@example.com"},
		{Open: false, AnyPrivate: len(privateProjects) > 0, Person: "grouped@example.com", Sees: privateProjects},
		{Open: false, AnyPrivate: len(privateProjects) > 0, Person: "listed@example.com", Sees: privateProjects},
		{Open: false, AnyPrivate: len(privateProjects) > 0, Person: "unlisted@example.com"},
		{Open: true, AnyPrivate: len(privateProjects) > 0, Person: "broker@example.com", Session: "earlier-project-reader", Sees: privateProjects},
		{Open: true, AnyPrivate: len(privateProjects) > 0, Person: "broker@example.com", Session: "earlier-project-reader"},
		{Open: true, AnyPrivate: len(privateProjects) > 0},
	}
	for _, viewer := range viewers {
		for _, policy := range policies {
			var columns []string
			columnRows, err := base.Pool.Query(t.Context(), `select attname::text from pg_attribute where attrelid=$1::regclass and attnum>0 and not attisdropped order by attnum`, "public."+policy.table)
			if err != nil {
				t.Fatal(err)
			}
			columns, err = pgx.CollectRows(columnRows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			var named []string
			for _, column := range columns {
				named = append(named, pgx.Identifier{column}.Sanitize())
			}
			selectRows := "select row_to_json(answer)::text from (select " + strings.Join(named, ",") + " from public." + pgx.Identifier{policy.table}.Sanitize()
			viewed := store.WithViewer(t.Context(), viewer)
			read := func(pool *store.Pool, baseline bool) []string {
				sql := selectRows
				if baseline {
					sql += " where " + ruleProjectBaseCall.ReplaceAllString(policy.using, "test_rule_project_base.$1(")
				}
				sql += ") answer order by row_to_json(answer)::text"
				got, err := pool.Query(viewed, sql)
				if err != nil {
					t.Fatalf("read %s as %+v: %v", policy.table, viewer, err)
				}
				values, err := pgx.CollectRows(got, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return values
			}
			var earlier, current []string
			testwait.Until(t, "stable earlier-rule reads around "+policy.table, func() ([]string, bool) {
				earlier = read(owner.Pool, true)
				current = read(request.Pool, false)
				after := read(owner.Pool, true)
				return after, slices.Equal(earlier, after)
			})
			if !slices.Equal(earlier, current) {
				t.Errorf("%s as %+v differs from the earlier row rule\nbase=%v\nhead=%v", policy.table, viewer, earlier, current)
			}
		}
	}
}

func ruleProjectInstallBaseRules(t *testing.T, base, head *store.Store) {
	t.Helper()
	ruleProjectTwoExec(t, head.Pool, `create schema if not exists test_rule_project_base`)
	rows, err := base.Pool.Query(t.Context(), `select pg_get_functiondef(p.oid) from pg_proc p where p.pronamespace='public'::regnamespace and p.proname like 'dispatch_%' order by p.oid`)
	if err != nil {
		t.Fatal(err)
	}
	definitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for len(definitions) > 0 {
		var pending []string
		for _, definition := range definitions {
			sql := ruleProjectBaseCall.ReplaceAllString(definition, "test_rule_project_base.$1(")
			sql = strings.ReplaceAll(sql, "current_setting('role', true) is distinct from 'dispatch_app'", "false")
			if _, err := head.Pool.Exec(t.Context(), sql); err != nil {
				var pgerr *pgconn.PgError
				if errors.As(err, &pgerr) && pgerr.Code == "42883" {
					pending = append(pending, definition)
					continue
				}
				t.Fatal(err)
			}
		}
		if len(pending) == len(definitions) {
			t.Fatalf("the base visibility functions have unresolved dependencies: %v", pending)
		}
		definitions = pending
	}
	ruleProjectTwoExec(t, head.Pool, `create or replace function test_rule_project_base.dispatch_request_role() returns boolean language sql stable return true`)
	ruleProjectTwoExec(t, head.Pool, `create or replace function test_rule_project_base.dispatch_caller_reads_every_row() returns boolean language sql stable return (test_rule_project_base.dispatch_viewer_open() and not test_rule_project_base.dispatch_viewer_private())`)
}

func ruleProjectEarlierCycle(t *testing.T, builds *twoBuilds, previous *dispatchProcess, background bool) {
	t.Helper()
	project := uniqueProjectKey(t, "CYCL")
	previous.createProject(t, project, "A cascade beside an earlier writer")
	issue, spec := previous.createIssueIn(t, project, "A version and a copy cascade", "# Spec\n\nThe indexed passage.\n")
	otherProject := uniqueProjectKey(t, "DEST")
	previous.createProject(t, otherProject, "The cascade's other project")
	other, _ := previous.createIssueIn(t, otherProject, "The comment's new owner", "# Spec\n\nAnother owner.\n")
	const block = "obsolete-copy-cycle"
	ruleProjectTwoExec(t, builds.database.Pool, `insert into document_blocks(artifact_id,block_id,node_id,type,text_sha256,excerpt,changed_version,changed_at)
		values($1::uuid,$2,$3,'paragraph','stale','An obsolete indexed passage',1,now())`, spec, block, issue+"/spec#"+block)
	comment := ruleProjectCreatedID(t, previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]any{"body": "A citation dispatch://" + issue + "/spec#" + block + "."}), http.StatusCreated))
	path := "/api/v1/issues/" + issue + "/artifacts"
	body := jsonBody(t, map[string]any{"name": "spec.md", "content": "# Spec\n\nThe replacement passage.\n", "precondition": previous.uploadBase(t, path, "spec.md")})
	if background {
		ruleProjectTwoExec(t, builds.database.Pool, `update document_block_versions set version=null where artifact_id=$1::uuid`, spec)
	}
	cascade, err := builds.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cascade.Rollback(context.Background())
	ruleProjectTwoExec(t, cascade, `update comments set issue_key=$1 where id=$2::uuid`, other, comment)
	var locked int
	if err := cascade.QueryRow(t.Context(), `select count(*) from refs where from_kind='comment' and from_id=$1 and to_kind='block' and to_id=$2`, comment, issue+"/spec#"+block).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	if locked != 1 {
		t.Fatalf("the real comment producer made %d refs, need the one the source cascade holds", locked)
	}
	var answered <-chan httpAnswer
	if !background {
		answered = (crossBuildWrite{process: previous, method: http.MethodPost, path: path, body: body}).send()
	}
	queuedBackend(t, builds.database, cascade, []string{ruleProjectEarlierApplication}, regexp.MustCompile(`(?s).+`), answerBound)
	_, cycleError := cascade.Exec(t.Context(), `select from document_blocks where artifact_id=$1::uuid and block_id=$2 for update`, spec, block)
	if cycleError != nil {
		var refusal *pgconn.PgError
		if !errors.As(cycleError, &refusal) || refusal.Code != "40P01" {
			t.Fatalf("the cascade answered %v, want the cycle's 40P01", cycleError)
		}
		_ = cascade.Rollback(t.Context())
	} else if err := cascade.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if background {
		if cycleError == nil {
			previous.awaitLog(t, `msg="dispatch: block index skipped a document it could not index"`, "artifact="+spec, "40P01")
		} else {
			testwait.Until(t, "the earlier background pass to finish once the cascade loses the cycle", func() (bool, bool) {
				var done bool
				if err := builds.database.Pool.QueryRow(t.Context(), `select version is not null from document_block_versions where artifact_id=$1::uuid`, spec).Scan(&done); err != nil {
					t.Fatal(err)
				}
				return done, done
			})
		}
		return
	}
	answer := testwait.Receive(t, "the earlier version's answer after the real cycle", answered)
	if cycleError == nil && answer.status != 500 {
		t.Fatalf("the earlier backend lost a deadlock but answered %d: %s", answer.status, answer.body)
	}
	if cycleError != nil && answer.status != http.StatusCreated {
		t.Fatalf("the surviving earlier backend answered %d: %s", answer.status, answer.body)
	}
}

func ruleProjectEarlierBackgroundRefusal(t *testing.T, builds *twoBuilds, previous *dispatchProcess, project string) string {
	t.Helper()
	issue, spec := previous.createIssueIn(t, project, "A background document refused once", "# Spec\n\nThe next pass must keep this document.\n")
	ruleProjectTwoExec(t, builds.database.Pool, `insert into document_blocks(artifact_id,block_id,node_id,type,text_sha256,excerpt,changed_version,changed_at)
		values($1::uuid,'obsolete-tick-refusal',$2,'paragraph','stale','An obsolete passage',1,now())`, spec, issue+"/spec#obsolete-tick-refusal")
	ruleProjectTwoExec(t, builds.database.Pool, `create function test_rule_project_tick_deadlock() returns trigger language plpgsql as $$begin
		if current_setting('application_name')='test-earlier-rule-project' and old.artifact_id::text=tg_argv[0] then
			raise exception 'test block tick deadlock' using errcode='40P01';
		end if;return old;end$$`)
	ruleProjectTwoExec(t, builds.database.Pool, "create trigger test_rule_project_tick_deadlock before delete on document_blocks for each row execute function test_rule_project_tick_deadlock('"+spec+"')")
	ruleProjectTwoExec(t, builds.database.Pool, `update document_block_versions set version=null where artifact_id=$1::uuid`, spec)
	previous.awaitLog(t, `msg="dispatch: block index skipped a document it could not index"`, "artifact="+spec, "40P01")
	var owed bool
	if err := builds.database.Pool.QueryRow(t.Context(), `select version is null from document_block_versions where artifact_id=$1::uuid`, spec).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if !owed {
		t.Fatal("the earlier background pass cleared the document whose index write failed")
	}
	return spec
}

func ruleProjectStartFilledCurrent(t *testing.T, builds *twoBuilds) *dispatchProcess {
	t.Helper()
	if err := storetest.AgeRuleProjectMark(t.Context(), builds.database); err != nil {
		t.Fatal(err)
	}
	current := builds.startCurrent(t, nil)
	current.awaitLog(t, `msg="dispatch: the rule project fill finished"`, "reading=true", "full=true")
	if status, health := current.health(t); status != 200 || !health.OK {
		t.Fatalf("a full-fill boot is not ready: %d %+v", status, health)
	}
	return current
}

func ruleProjectTwoPrivate(t *testing.T, database *store.Store, project string) {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: dispatchTestLogin}
	if err := access.WriteWithBucket(t.Context(), database.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		if _, _, err := access.SetOwner(t.Context(), tx, bucket, events.NewBroker(), project, dispatchTestLogin, actor); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, bucket, events.NewBroker(), project, model.ProjectPrivate, actor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
