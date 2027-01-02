package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var controlPark = rootStep{status: "backlog", session: "ses_controller", role: "controller"}

func TestAPersonsTodoResumesTheCheckOfARootThatTheControllerParked(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]func(*historyRig){
		"by its events": func(h *historyRig) {
			h.deliver(h.store(controlPark))
			h.deliver(h.store(todoRoot))
		},
		"by a listing after each": func(h *historyRig) {
			h.store(controlPark)
			h.list(false)
			h.store(todoRoot)
			h.list(false)
		},
		"by one listing": func(h *historyRig) {
			h.store(controlPark)
			h.store(todoRoot)
			h.list(false)
		},
		"after a restart": func(h *historyRig) {
			h.store(controlPark)
			h.store(todoRoot)
			h.restart()
		},
		"by the todo alone": func(h *historyRig) {
			h.store(controlPark)
			h.deliver(h.store(todoRoot))
		},
		"by the todo and then the park": func(h *historyRig) {
			park := h.store(controlPark)
			h.deliver(h.store(todoRoot), park)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			verifying := recordtest.Seed(t, h.pool, h.issue(), phase.Verifying)
			check := openCheck(verifying, "merge")
			check.Generation, check.OpenedGeneration = verifying.Generation, verifying.Generation
			putProductionCheck(t, h.pool, record.NewStore(), check)
			h.keepARetroAndAResult()
			kept := h.keptAtTheCheck()

			read(h)
			h.admit()
			got := h.issue()
			todo := h.board.revision(xpRoot)
			t.Logf("END %+v\nCHECK %+v\nKEPT %s\nWAS  %s\nOUTBOX %s", h.end(), readProductionCheck(t, h.pool, record.NewStore(), xpRoot), h.keptAtTheCheck(), kept, h.outboxOf())
			if got.Phase != phase.Verifying || got.Status != workflow.PhaseStatus(phase.Verifying) || got.StoppedBy != "" ||
				got.Generation != verifying.Generation || got.ReadmittedSeq != verifying.ReadmittedSeq || got.LastDispatchSeq != todo {
				t.Fatalf("after the todo at %d the root stands at %+v, want its check resumed in run %d", todo, h.end(), verifying.Generation)
			}
			if check := readProductionCheck(t, h.pool, record.NewStore(), xpRoot); !check.Open() || check.MergeSHA != "merge" {
				t.Fatalf("the production check after the todo is %+v, want the one that was open", check)
			}
			if now := h.keptAtTheCheck(); now != kept {
				t.Fatalf("after the todo the retro, its launch and the held result are\n%s\nwant them as they were\n%s", now, kept)
			}

			h.deliver(h.store(provenClose))
			if got := h.end(); got.Phase != string(phase.Done) || !got.ClosedOnChecks || got.Failing != "" {
				t.Fatalf("a close with proof after the resumed check leaves the root at %+v, want it done", got)
			}
		})
	}
}

func TestAPersonsTodoStartsANewRunWhereAnotherParkEndedTheCheck(t *testing.T) {
	t.Parallel()
	for name, parks := range map[string][]rootStep{
		"a person parks the root":                          {parkRoot},
		"a session parks the root":                         {sessionPark},
		"the controller and then a person parks the root":  {controlPark, {status: "icebox"}},
		"the controller and then a session parks the root": {controlPark, {status: "icebox", session: "ses_other"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			verifying := recordtest.Seed(t, h.pool, h.issue(), phase.Verifying)
			check := openCheck(verifying, "merge")
			check.Generation, check.OpenedGeneration = verifying.Generation, verifying.Generation
			putProductionCheck(t, h.pool, record.NewStore(), check)
			for _, park := range parks {
				h.deliver(h.store(park))
			}
			t.Logf("PARKED %+v", h.end())
			h.deliver(h.store(todoRoot))
			h.admit()
			t.Logf("END %+v", h.end())
			if got := h.end(); got.Ends != "runs" || got.Generation != verifying.Generation+1 || got.Failing != "" {
				t.Fatalf("after the todo the root stands at %+v, want it in run %d", got, verifying.Generation+1)
			}
		})
	}
}

func (h *historyRig) outboxOf() (rows string) {
	if err := h.pool.QueryRow(h.t.Context(), `select coalesce(string_agg(kind || ' ' || payload::text, chr(10)), '') from outbox where issue = $1`, xpRoot).Scan(&rows); err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func (h *historyRig) keepARetroAndAResult() {
	h.t.Helper()
	const task, attempt, session = "history/retro/1/default/build", "6f1f6a52-0d43-4a39-9b0c-2f5b8c1d0a02", "ses-retro"
	retro := string(mustClaimToken(h.t, xpRoot, claim.RoleRetro))
	entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	wait, err := json.Marshal(record.StoredWait{Entered: entered, EnteredGeneration: h.issue().Generation,
		Checks: []record.WaitCheck{{ID: "c-held", When: "merge", Answer: "no result", Since: entered}}})
	if err != nil {
		h.t.Fatal(err)
	}
	h.exec(`update issues set close_wait_since = $2, close_wait = $3 where key = $1`, xpRoot, entered, wait)
	h.exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, locator)
		values ($1, 'legion', $2, $2, $3, 1, $4, '/sessions/retro.jsonl', 'idle', 0, 0, 0, 0, $5::jsonb)`, retro, xpRoot, string(claim.RoleRetro), session,
		fmt.Sprintf(`{"runtime":"tmux","claim":%q,"incarnation":"1:2"}`, retro))
	h.exec(`insert into task_issue_custody (issue) values ($1) on conflict do nothing`, xpRoot)
	h.exec(`insert into task_agent_launches (issue, task_key, team_run, attempt, launch, claim_token, session, process_generation, process_locator)
		select $1, $2, t.team_run, $3::uuid, 1, c.token, c.session, c.generation, c.locator from task_issue_custody t, claims c where t.issue = $1 and c.token = $4`,
		xpRoot, task, attempt, retro)
	var team, binding string
	if err := h.pool.QueryRow(h.t.Context(), `select team_run::text, binding_id::text from task_agent_launches where claim_token = $1`, retro).Scan(&team, &binding); err != nil {
		h.t.Fatal(err)
	}
	h.board.mu.Lock()
	defer h.board.mu.Unlock()
	h.board.tasks = []dispatch.WorkflowTaskSlot{{ID: task, Key: task, Role: string(claim.RoleRetro), Attempt: attempt, TeamRun: team, LaunchReady: true, ReadinessRevision: 1}}
	h.board.attempts = []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: task, BlockID: task, Role: string(claim.RoleRetro), Repository: gcRepo},
		Launches:   []dispatch.WorkflowLaunch{{Number: 1, BindingID: binding, Session: session}}}}
}

func (h *historyRig) keptAtTheCheck() (kept string) {
	h.t.Helper()
	if err := h.pool.QueryRow(h.t.Context(), `select jsonb_build_object(
		'result', (select close_wait from issues where key = $1),
		'retro', (select jsonb_build_array(session, generation, state) from claims where issue = $1 and role = 'retro'),
		'launches', (select jsonb_agg(to_jsonb(l)) from task_agent_launches l where l.issue = $1))::text`, xpRoot).Scan(&kept); err != nil {
		h.t.Fatal(err)
	}
	return kept
}

type evidenceLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (e *evidenceLog) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.b.Write(p)
}

func TestEvidenceOfTheParkedCheck(t *testing.T) {
	for _, kept := range []string{"plain", "result", "retro", "launch"} {
		for _, order := range []string{"events", "listing", "restart"} {
			t.Run(kept+"/"+order, func(t *testing.T) {
				h := newHistoryRig(t, renameOfAFreeRoot)
				out := &evidenceLog{}
				h.w.log = slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug}))
				t.Cleanup(func() {
					out.mu.Lock()
					defer out.mu.Unlock()
					for _, line := range strings.Split(out.b.String(), "\n") {
						fmt.Fprintf(os.Stdout, "EVLOG %s %s\n", t.Name(), line)
					}
				})
				verifying := recordtest.Seed(t, h.pool, h.issue(), phase.Verifying)
				check := openCheck(verifying, "merge")
				check.Generation, check.OpenedGeneration = verifying.Generation, verifying.Generation
				putProductionCheck(t, h.pool, record.NewStore(), check)
				if kept != "plain" {
					h.keepARetroAndAResult()
				}
				if kept == "result" || kept == "retro" {
					h.board.mu.Lock()
					h.board.tasks, h.board.attempts = nil, nil
					h.board.mu.Unlock()
					h.exec(`delete from task_agent_launches where issue = $1`, xpRoot)
				}
				if kept == "result" {
					h.exec(`delete from claims where issue = $1 and role = 'retro'`, xpRoot)
					h.exec(`delete from task_issue_custody where issue = $1`, xpRoot)
				}
				stuck := time.AfterFunc(15*time.Second, func() {
					all := make([]byte, 4<<20)
					all = all[:runtime.Stack(all, true)]
					for _, one := range strings.Split(string(all), "\n\n") {
						if strings.Contains(one, "internal/daemon") || strings.Contains(one, "internal/workflow") {
							fmt.Fprintf(os.Stdout, "EVSTUCK %s\n%s\n", t.Name(), one)
						}
					}
				})
				t.Cleanup(func() { stuck.Stop() })
				switch order {
				case "events":
					h.deliver(h.store(controlPark))
					fmt.Fprintf(os.Stdout, "EVPARK %s %+v\n", t.Name(), h.end())
					h.deliver(h.store(todoRoot))
				case "listing":
					h.store(controlPark)
					h.store(todoRoot)
					h.list(false)
				case "restart":
					h.store(controlPark)
					h.store(todoRoot)
					h.restart()
				}
				h.admit()
				fmt.Fprintf(os.Stdout, "EVEND %s %+v\n", t.Name(), h.end())
			})
		}
	}
}
