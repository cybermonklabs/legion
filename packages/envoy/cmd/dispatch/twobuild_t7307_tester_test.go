//go:build twobuild

package main

// The independent tester's own drive of c-two-builds (INFRA-7307, Verification v19, line 17). It is
// not part of the repository: the tester's Job writes it into its checkout of the head. It reuses
// the two-build harness to start the builds (newTwoBuilds, startPrevious, startCurrent,
// startDispatchProcessWith) and the served fence's daemon signer (newServedFence, daemonWrite: the
// broker token of P's daemon, introspected as session legion-daemon:P, scope legion-status, project
// P alone, with a fresh DPoP proof of the key that token is bound to). Every observation and every
// assertion below is the tester's own.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testerProject is P.
const testerProject = servedFenceA

type testerRow struct {
	instance string
	commit   string
	protocol int
}

// testerRows reads every server_processes row with the fence protocol its process registered (0
// where it registered none).
func testerRows(t *testing.T, builds *twoBuilds) []testerRow {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(), `
		select s.instance::text, s.commit, coalesce(f.fence_protocol, 0)
		from server_processes s left join server_process_fence_protocols f on f.instance = s.instance
		order by s.started_at, s.instance`)
	if err != nil {
		t.Fatalf("TESTER: read server_processes: %v", err)
	}
	defer rows.Close()
	var out []testerRow
	for rows.Next() {
		var r testerRow
		if err := rows.Scan(&r.instance, &r.commit, &r.protocol); err != nil {
			t.Fatalf("TESTER: scan server_processes: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("TESTER: read server_processes: %v", err)
	}
	return out
}

// testerLogRows logs the registry and answers its row count and how many rows lack fence protocol 1.
func testerLogRows(t *testing.T, builds *twoBuilds, step string) (total, unfenced int) {
	t.Helper()
	rows := testerRows(t, builds)
	described := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.protocol != 1 {
			unfenced++
		}
		commit := r.commit
		if commit == "" {
			commit = "(empty)"
		}
		described = append(described, fmt.Sprintf("{instance %s commit %s fence_protocol %d}", r.instance, commit, r.protocol))
	}
	t.Logf("OBSERVED %s: server_processes row count %d, rows without fence_protocol 1: %d, rows: %s",
		step, len(rows), unfenced, strings.Join(described, " "))
	return len(rows), unfenced
}

// testerStoredFence is P's epoch in legion_fences, 0 where P has no row.
func testerStoredFence(t *testing.T, builds *twoBuilds) int64 {
	t.Helper()
	var epoch int64
	if err := builds.database.Pool.QueryRow(context.Background(),
		`select coalesce((select epoch from legion_fences where project_key = $1), 0)`, testerProject).Scan(&epoch); err != nil {
		t.Fatalf("TESTER: read legion_fences: %v", err)
	}
	return epoch
}

// testerTriggers names each user trigger on server_processes.
func testerTriggers(t *testing.T, builds *twoBuilds) []string {
	t.Helper()
	var names []string
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(tgname::text order by tgname), '{}')
		from pg_trigger where tgrelid = 'public.server_processes'::regclass and not tgisinternal`).Scan(&names); err != nil {
		t.Fatalf("TESTER: read the triggers on server_processes: %v", err)
	}
	return names
}

type testerAnswer struct {
	status int
	code   string
	epoch  *int64
	body   string
}

// testerRaise asks for P's fence at 1 as P's daemon and logs the answer.
func testerRaise(t *testing.T, fence *servedFence, step string) testerAnswer {
	t.Helper()
	path := "/api/v1/projects/" + testerProject + "/legion/fence"
	answer := fence.daemonWrite(t, testerProject, http.MethodPut, path, "", nil, `{"epoch":1}`)
	var decoded struct {
		Epoch *int64 `json:"epoch"`
	}
	_ = json.Unmarshal(answer.body, &decoded)
	a := testerAnswer{status: answer.status, code: answer.code(), epoch: decoded.Epoch, body: strings.TrimSpace(string(answer.body))}
	t.Logf("OBSERVED %s: PUT %s {\"epoch\":1} as P's daemon (%s%s, DPoP) answered status %d, body code %q, body %s",
		step, path, ciphertoken.LegionDaemonSessionPrefix, testerProject, a.status, a.code, a.body)
	return a
}

// testerFences logs and answers P's fence as the head's process serves it and as legion_fences holds it.
func testerFences(t *testing.T, builds *twoBuilds, current *dispatchProcess, step string) (served, stored int64) {
	t.Helper()
	served, stored = fenceOf(t, current, testerProject), testerStoredFence(t, builds)
	t.Logf("OBSERVED %s: P's fence epoch: GET /api/v1/projects/%s/legion/fence on the head reads %d, legion_fences holds %d",
		step, testerProject, served, stored)
	return served, stored
}

func TestT7307TesterEarlierBuildBesideTheFence(t *testing.T) {
	builds := newTwoBuilds(t)
	head := defectsCheckoutCommit(t)
	t.Logf("OBSERVED setup: the earlier build is commit %s (DISPATCH_PREVIOUS_BUILD=%s); the head checkout is commit %s",
		builds.build.commit, builds.build.dir, head)
	if builds.build.commit == head {
		t.Fatalf("CHECK FAIL setup: the earlier build is the head's own commit")
	}
	testerBinding(t, builds)
	t.Logf("OBSERVED setup: triggers on server_processes: %v", testerTriggers(t, builds))

	previous := builds.startPrevious(t, nil)
	t.Logf("OBSERVED step 0: the earlier build serves; its /healthz names commit %q", defectsServerCommit(t, previous))
	testerLogRows(t, builds, "step 0 (earlier build alone)")

	fence := newServedFence(t, builds.database)
	current := builds.startCurrent(t, fence.settings(t))
	fence.process = current
	t.Logf("OBSERVED step 1: the head's build serves beside it; its /healthz names commit %q", defectsServerCommit(t, current))
	current.createProject(t, testerProject, "Tester c-two-builds")
	total, unfenced := testerLogRows(t, builds, "step 1 (both builds serve)")
	if total != 2 || unfenced != 1 {
		t.Fatalf("CHECK FAIL step 1: want 2 server_processes rows, exactly 1 (the earlier build's) without fence_protocol 1; read %d and %d", total, unfenced)
	}
	if served, stored := testerFences(t, builds, current, "step 1 (before any raise)"); served != 0 || stored != 0 {
		t.Fatalf("CHECK FAIL step 1: P's fence is not 0 before the raise (served %d, stored %d)", served, stored)
	}

	// Step 2: the raise beside the earlier build's registered process.
	answer := testerRaise(t, fence, "step 2 (earlier build registered)")
	if answer.status != http.StatusServiceUnavailable || answer.code != "FENCE_NOT_CHECKED" {
		t.Fatalf("CHECK FAIL step 2: the raise to 1 beside the earlier build answered %d %q, want 503 FENCE_NOT_CHECKED", answer.status, answer.code)
	}
	if served, stored := testerFences(t, builds, current, "step 2 (after the refused raise)"); served != 0 || stored != 0 {
		t.Fatalf("CHECK FAIL step 2: P's fence moved off 0 after the refused raise (served %d, stored %d)", served, stored)
	}
	t.Logf("PASS step 2: beside the earlier build the raise answered 503 FENCE_NOT_CHECKED and P's fence stayed 0")

	// Step 3: stop the earlier build, wait for its row to go, raise again.
	stop(t, previous)
	t.Logf("OBSERVED step 3: the earlier build stopped on SIGTERM and exited %d", previous.Cmd.ProcessState.ExitCode())
	testwait.Until(t, "the earlier build's server_processes row to go", func() (string, bool) {
		rows := testerRows(t, builds)
		earlier := 0
		for _, r := range rows {
			if r.protocol != 1 || r.commit == builds.build.commit {
				earlier++
			}
		}
		return fmt.Sprintf("%d rows, %d of the earlier build", len(rows), earlier), earlier == 0
	})
	if total, unfenced := testerLogRows(t, builds, "step 3 (earlier build's row gone)"); total != 1 || unfenced != 0 {
		t.Fatalf("CHECK FAIL step 3: want 1 server_processes row, the head's, with fence_protocol 1; read %d rows, %d without", total, unfenced)
	}
	answer = testerRaise(t, fence, "step 3 (earlier build's row gone)")
	if answer.status != http.StatusOK || answer.epoch == nil || *answer.epoch != 1 {
		t.Fatalf("CHECK FAIL step 3: the raise to 1 once the earlier build's row is gone answered %d %s, want 200 with epoch 1", answer.status, answer.body)
	}
	if served, stored := testerFences(t, builds, current, "step 3 (after the raise)"); served != 1 || stored != 1 {
		t.Fatalf("CHECK FAIL step 3: P's fence is not 1 after the 200 raise (served %d, stored %d)", served, stored)
	}
	t.Logf("PASS step 3: once the earlier build's row was gone the raise to 1 answered 200 and P's fence reads 1")

	// Step 4: the earlier build starts again beside P's fence at 1.
	// TESTER-CONTROL-POINT: the negative control's patch drops the trigger here.
	t.Logf("OBSERVED step 4: triggers on server_processes before the earlier build's second start: %v", testerTriggers(t, builds))
	options := builds.options(nil)
	options.Binary, options.WebDist = builds.build.path("envoy-dispatch"), builds.build.path("web")
	again := startDispatchProcessWith(t, builds.databaseURL(t), options)
	ended := testwait.Until(t, "the earlier build's second boot to exit or to serve", func() (string, bool) {
		select {
		case <-again.Exited:
			return "exited", true
		default:
		}
		return "serving", strings.Contains(again.Output.String(), again.listeningLine())
	})
	output := again.Output.String()
	registration := []string{}
	for line := range strings.Lines(output) {
		if strings.Contains(line, "register this server process") || strings.Contains(line, "LF002") {
			registration = append(registration, strings.TrimSpace(line))
		}
	}
	if ended == "serving" {
		health := again.send(t, http.MethodGet, "/healthz", "", nil)
		t.Logf("OBSERVED step 4: the earlier build's second boot SERVES: it wrote %q and answers /healthz %s", again.listeningLine(), health)
		testerLogRows(t, builds, "step 4 (earlier build's second boot serving)")
		testerFences(t, builds, current, "step 4 (earlier build's second boot serving)")
		t.Errorf("CHECK FAIL step 4: the earlier build (%s) started again beside P's fence at 1 and serves; want its boot to fail at the registration of its process",
			builds.build.commit)
		stop(t, again)
		return
	}
	code := again.Cmd.ProcessState.ExitCode()
	t.Logf("OBSERVED step 4: the earlier build's second boot exited with code %d without serving", code)
	for _, line := range registration {
		t.Logf("OBSERVED step 4: the earlier build's boot error: %s", line)
	}
	refusedAtRegistration := false
	for _, line := range registration {
		if strings.Contains(line, `msg="dispatch: register this server process"`) && strings.Contains(line, "SQLSTATE LF002") {
			refusedAtRegistration = true
		}
	}
	if code == 0 || !refusedAtRegistration {
		t.Errorf("CHECK FAIL step 4: the earlier build's second boot exited %d, want a failure at the registration of its process (SQLSTATE LF002); its output:\n%s", code, output)
	}
	if total, unfenced := testerLogRows(t, builds, "step 4 (after the refused boot)"); total != 1 || unfenced != 0 {
		t.Errorf("CHECK FAIL step 4: after the refused boot want 1 server_processes row with fence_protocol 1; read %d rows, %d without", total, unfenced)
	}

	// The head keeps serving with P's fence at 1, read three times over ten seconds.
	for i := range 3 {
		if i > 0 {
			time.Sleep(5 * time.Second)
		}
		select {
		case <-current.Exited:
			t.Fatalf("CHECK FAIL step 4: the head's process exited after the earlier build's refused boot:\n%s", current.Output.String())
		default:
		}
		health := current.send(t, http.MethodGet, "/healthz", "", nil)
		served, stored := testerFences(t, builds, current, fmt.Sprintf("step 4 (head after the refused boot, read %d)", i+1))
		t.Logf("OBSERVED step 4: the head answers /healthz %d (read %d)", health.status, i+1)
		if health.status != http.StatusOK || served != 1 || stored != 1 {
			t.Errorf("CHECK FAIL step 4: after the refused boot the head answered /healthz %d with P's fence served %d, stored %d; want 200 and 1", health.status, served, stored)
		}
	}
	if !t.Failed() {
		t.Logf("PASS step 4: the earlier build's second boot failed at the registration of its process and the head keeps serving with P's fence at 1")
	}
}
