//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type composedPlanWrite struct {
	label   string
	request *http.Request
	client  *http.Client
}

type composedPlanResponse struct {
	status int
	body   []byte
	err    error
}

func (f *composedOutside) planRequest(label string, team composedTeam, issue, id string, body map[string]any) composedPlanWrite {
	f.t.Helper()
	team.planWriteFields(body)
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(f.t.Context(), http.MethodPut, f.origin+"/api/v2/issues/"+issue+"/plans/"+id, bytes.NewReader(data))
	if err != nil {
		f.t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-Test-Call", "1")
	request.Header.Set("Content-Type", "application/json")
	return composedPlanWrite{label: label, request: request, client: f.clients[team.rig]}
}

func (w composedPlanWrite) send(out chan<- composedPlanResponse) {
	response, err := w.client.Do(w.request)
	if err != nil {
		out <- composedPlanResponse{err: err}
		return
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	out <- composedPlanResponse{status: response.StatusCode, body: body, err: err}
}

const composedTreeLock = `x'54524545'::int, hashtext($1)`

func (f *composedOutside) dependencyOrder(root string, first, second composedPlanWrite) [2]composedPlanResponse {
	f.t.Helper()
	ctx := f.t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer pool.Close()
	barrier, err := pool.Begin(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	defer barrier.Rollback(ctx)
	if _, err := barrier.Exec(ctx, `select pg_advisory_xact_lock(`+composedTreeLock+`)`, root); err != nil {
		f.t.Fatal(err)
	}
	var answers [2]composedPlanResponse
	var pending [2]chan composedPlanResponse
	for i, wr := range []composedPlanWrite{first, second} {
		pending[i] = make(chan composedPlanResponse, 1)
		go wr.send(pending[i])
		testwait.Eventually(f.t, wr.label+" waiting on an issue tree", func() bool {
			select {
			case early := <-pending[i]:
				f.t.Fatalf("%s bypassed the graph writer barrier: HTTP %d %s (%v)", wr.label, early.status, early.body, early.err)
			default:
			}
			var waiting int
			if err := pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database())
				and classid = x'54524545'::int::oid`).Scan(&waiting); err != nil {
				f.t.Fatal(err)
			}
			return waiting == i+1
		})
	}
	if err := barrier.Commit(ctx); err != nil {
		f.t.Fatal(err)
	}
	for i, wr := range []composedPlanWrite{first, second} {
		answers[i] = testwait.Receive(f.t, wr.label+" to receive its committed answer", pending[i])
		if answers[i].err != nil {
			f.t.Fatal(answers[i].err)
		}
		composedCapture(f.t, f.name+"-"+wr.label+".json", map[string]any{"status": answers[i].status, "body": string(answers[i].body)})
	}
	return answers
}

func (f *composedOutside) dependencyRemoval() {
	f.t.Helper()
	for _, removalFirst := range []bool{false, true} {
		label := "registration-first"
		if removalFirst {
			label = "removal-first"
		}
		producer := f.issue(f.other, "Removal fixture "+label, "backlog", "")
		consumer := f.issue(f.home, "Waiting fixture "+label, "backlog", "")
		pdoc := f.document(producer.Key, "target", "remaining")
		cdoc := f.document(consumer.Key, "dependent", "independent")
		pt, ct := composedTeam{rig: f.other}, composedTeam{rig: f.home}
		prior, selected, removed := uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.selectAs(label+"-producer", pt, producer.Key, uuid.NewString(), composedPlanBody("owner", pdoc, 1,
			composedOutsideTask("target"), composedOutsideTask("remaining")), http.StatusOK)
		f.selectAs(label+"-consumer", ct, consumer.Key, prior, composedPlanBody("owner", cdoc, 1,
			composedOutsideTask("dependent"), composedOutsideTask("independent")), http.StatusOK)
		ref := composedOutsideRef(producer.Key, "target")
		registerBody := composedPlanBody("owner", cdoc, 1, composedOutsideTask("dependent", ref), composedOutsideTask("independent"))
		removeBody := composedPlanBody("owner", pdoc, 1, composedOutsideTask("remaining"))
		registerBody["generation"], removeBody["generation"] = 2, 2
		register := f.planRequest(label+"-register", ct, consumer.Key, selected, registerBody)
		remove := f.planRequest(label+"-remove", pt, producer.Key, removed, removeBody)
		if removalFirst {
			answers := f.dependencyOrder(producer.Key, remove, register)
			if answers[0].status != http.StatusOK || answers[1].status != http.StatusBadRequest || !strings.Contains(string(answers[1].body), ref) {
				f.t.Fatalf("removing the endpoint first did not refuse its subsequent consumer: %+v", answers)
			}
			if view := f.workflow(label+"-selection", consumer.Key); view.Plan == nil || view.Plan.ID != prior {
				f.t.Fatal("the refused dependency registration changed the selected plan")
			}
			continue
		}
		answers := f.dependencyOrder(producer.Key, register, remove)
		if answers[0].status != http.StatusOK || answers[1].status != http.StatusOK {
			f.t.Fatalf("the committed wait did not survive a legal removal: %+v", answers)
		}
		view := f.workflow(label+"-selection", consumer.Key)
		if view.Plan == nil || view.Plan.ID != selected || view.slot(f.t, "dependent").Ready || view.slot(f.t, "dependent").Attempt != "" {
			f.t.Fatalf("removal dropped or released the committed wait: %+v", view)
		}
		events := scratchEventsOf(f.t, f.board.base, consumer.Key)
		var notices []scratchEvent
		architect := "dispatch://role/" + string(f.home.architectToken(consumer.Key))
		for _, event := range events {
			if event.Type == "comment.created" && strings.Contains(string(event.Payload), architect) && strings.Contains(string(event.Payload), ref) {
				notices = append(notices, event)
			}
		}
		if len(notices) != 1 {
			f.t.Fatalf("wanted one removal notice for %s addressed to %s, observed %d", ref, architect, len(notices))
		}
		composedCapture(f.t, f.name+"-removal-notice.json", notices)
	}
}

func (f *composedOutside) racePlanTakes(source scratchIssue, revision int64, first, second composedTeam) (composedTeam, composedGrant) {
	f.t.Helper()
	ctx := f.t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer pool.Close()
	lock, err := pool.Begin(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(x'4F574E52'::int, hashtext($1))`, "issue:"+source.Key); err != nil {
		f.t.Fatal(err)
	}
	teams := []composedTeam{first, second}
	pending := make([]chan composedPlanResponse, len(teams))
	requests := make([]map[string]any, len(teams))
	for i, team := range teams {
		body := map[string]any{
			"team_issue": team.issue, "team_run": team.run, "request_id": uuid.NewString(),
			"architect_session":  team.architectSession,
			"readiness_revision": revision, "capability": map[string]string{"repository": composedSourceRepo, "role": "planner"},
		}
		requests[i] = body
		data, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		path := "/api/v2/issues/" + source.Key + "/tasks/" + url.PathEscape(composedPlanTask) + "/take"
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, f.origin+path, bytes.NewReader(data))
		if err != nil {
			f.t.Fatal(err)
		}
		request.Header.Set("X-Dispatch-Test-Call", "1")
		request.Header.Set("Content-Type", "application/json")
		pending[i] = make(chan composedPlanResponse, 1)
		go (composedPlanWrite{request: request, client: f.clients[team.rig]}).send(pending[i])
		testwait.Eventually(f.t, "the take for "+team.issue+" to wait on the original issue lock", func() bool {
			select {
			case early := <-pending[i]:
				f.t.Fatalf("take bypassed the original issue lock: HTTP %d %s (%v)", early.status, early.body, early.err)
			default:
			}
			var waiting int
			if err := pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database())
				and classid = x'4F574E52'::int::oid and objid = hashtext($1)::oid`, "issue:"+source.Key).Scan(&waiting); err != nil {
				f.t.Fatal(err)
			}
			return waiting == i+1
		})
	}
	if err := lock.Commit(ctx); err != nil {
		f.t.Fatal(err)
	}
	var winner composedTeam
	var grant composedGrant
	var replay map[string]any
	for i, team := range teams {
		answer := testwait.Receive(f.t, "the take for "+team.issue+" to finish", pending[i])
		composedCapture(f.t, f.name+"-race-"+team.issue+".json", map[string]any{"status": answer.status, "body": string(answer.body)})
		if answer.err != nil {
			f.t.Fatal(answer.err)
		}
		switch answer.status {
		case http.StatusConflict:
		case http.StatusOK:
			if grant.Attempt != "" {
				f.t.Fatal("exclusive-ownership: both takers received a grant")
			}
			if err := json.Unmarshal(answer.body, &grant); err != nil || grant.Attempt == "" ||
				grant.Task != composedPlanTask || grant.TeamRun != team.run {
				f.t.Fatalf("take did not bind %s to one current plan grant: %s (%v)", team.issue, answer.body, err)
			}
			winner, replay = team, requests[i]
		default:
			f.t.Fatalf("unexpected take status for %s: HTTP %d %s", team.issue, answer.status, answer.body)
		}
	}
	if grant.Attempt == "" {
		f.t.Fatal("UNKNOWN: neither authorized contender won the original plan task")
	}
	if again := f.submitTake("race-replay", winner, source.Key, composedPlanTask, replay, http.StatusOK); again != grant {
		f.t.Fatalf("take replay changed the original grant from %+v to %+v", grant, again)
	}
	return winner, grant
}
