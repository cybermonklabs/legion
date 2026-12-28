package main

// The INFRA-7307 tester's split of one served Dispatch into its roles. Scratch: never committed.
// With TESTER_ROLES=split every drive of this kit serves its requests from a process that runs as
// api alone, with a rooms process and a worker process of the same database beside it.

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var tCompanions sync.Map

var tRoleNames = []string{"api", "rooms", "worker"}

// tServe starts the served process: one that runs every role, or the split.
func tServe(t *testing.T, served *servedFence, options dispatchOptions) {
	t.Helper()
	url := served.database.Pool.Config().ConnString()
	if os.Getenv("TESTER_ROLES") != "split" {
		served.process = startDispatchProcessWith(t, url, options)
		served.process.waitHealthy(t)
		return
	}
	dispatchSlots.reserve(t, len(tRoleNames))
	options.SigningKey = "the-tester-split-signing-key"
	started := map[string]*dispatchProcess{}
	for _, role := range tRoleNames {
		own := options
		own.Env = maps.Clone(options.Env)
		own.Env["DISPATCH_ROLES"] = role
		p := startDispatchProcessWith(t, url, own)
		started[role] = p
		t.Cleanup(func() {
			if t.Failed() && role != "api" {
				out := p.Output.String()
				t.Logf("Dispatch's output as %s (tail):\n%s", role, out[max(0, len(out)-12000):])
			}
		})
	}
	for _, role := range tRoleNames {
		started[role].waitHealthy(t)
		t.Logf("OBS a process as %s: %s", role, tLine(started[role], `msg="dispatch: roles"`))
	}
	served.process = started["api"]
	tCompanions.Store(served, started)
}

func tLine(p *dispatchProcess, holding string) string {
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if strings.Contains(line, holding) {
			return tShort(line)
		}
	}
	return "no line holds " + holding
}

// tRole is the process that runs role beside served, or the served process where one runs all.
func tRole(served *servedFence, role string) *dispatchProcess {
	if started, split := tCompanions.Load(served); split {
		return started.(map[string]*dispatchProcess)[role]
	}
	return served.process
}

// TestZZTesterRolesFence is the case of a server whose roles run apart. Each role's process
// registers the fence protocol, and a raise answers 200 beside all three. A deposed daemon's write
// is refused at the api process and stores nothing, also after the worker has had time to act; the
// rooms and worker processes serve no such write. A process of any one role with no protocol row
// stops the raise. The fence holds with the api process alone too.
func TestZZTesterRolesFence(t *testing.T) {
	t.Setenv("TESTER_ROLES", "split")
	s := tStart(t, nil)
	api := s.process
	ctx := context.Background()
	const P, Q = servedFenceA, servedFenceB
	for _, project := range []string{P, Q} {
		api.createProject(t, project, "Tester's project "+project)
	}
	registered := func() (rows []string) {
		r, err := s.database.Pool.Query(ctx, `select coalesce(f.fence_protocol::text, 'none') from server_processes p left join server_process_fence_protocols f using (instance) order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for r.Next() {
			var row string
			if err := r.Scan(&row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if got := registered(); !slices.Equal(got, []string{"1", "1", "1"}) {
		t.Errorf("FAIL the registry holds fence protocols %v, want 1 for each of the three roles", got)
	} else {
		t.Logf("OBS server_processes holds three rows, each at fence protocol 1")
	}
	issue, _ := api.createIssueIn(t, P, "Tester: written by P's daemon", "Body.\n")
	other, _ := api.createIssueIn(t, Q, "Tester: Q's issue", "Q.\n")
	fencePath := func(v string) string { return "/api/" + v + "/projects/" + P + "/legion/fence" }
	raise := func(v string, epoch int) httpAnswer {
		h := http.Header{}
		if v == "v2" {
			h.Set("Idempotency-Key", fmt.Sprintf("tester-roles-raise-%d", epoch))
		}
		return s.daemonWrite(t, P, http.MethodPut, fencePath(v), "", h, fmt.Sprintf(`{"epoch":%d}`, epoch))
	}
	for i, v := range []string{"v1", "v2"} {
		a := raise(v, i+1)
		t.Logf("OBS raise to %d at %s beside a process of each role -> %d %s", i+1, v, a.status, tShort(string(a.body)))
		if a.status != http.StatusOK {
			t.Errorf("FAIL the raise beside a process of each role: %s", a)
		}
	}

	actor := servedDaemonActor(P)
	type write struct {
		name, method, path, body string
		key                      string
	}
	writes := []write{
		{name: "role-holder set", method: http.MethodPut, path: "/api/v1/issues/" + issue + "/role-holders",
			body: tJSON(t, map[string]any{"holders": []map[string]string{{"role": "tester", "session": "ses-tester-roles"}}, "actor": actor})},
		{name: "role-holder set of Q's issue", method: http.MethodPut, path: "/api/v1/issues/" + other + "/role-holders",
			body: tJSON(t, map[string]any{"holders": []map[string]string{{"role": "tester", "session": "ses-tester-roles"}}, "actor": actor})},
		{name: "status PATCH", method: http.MethodPatch, path: "/api/v1/issues/" + issue,
			body: tJSON(t, map[string]any{"status": "in_progress", "actor": actor})},
		{name: "keyed message", method: http.MethodPost, path: "/api/v2/issues/" + issue + "/messages", key: "tester-roles-message",
			body: tJSON(t, map[string]any{"body": "A keyed notice from the tester's daemon."})},
		{name: "comment", method: http.MethodPost, path: "/api/v1/issues/" + issue + "/comments",
			body: tJSON(t, map[string]any{"body": "A comment from the tester's daemon.", "actor": actor})},
	}
	sendTo := func(p *dispatchProcess, w write, epoch string) httpAnswer {
		signed := s.daemon.Signed(t, w.method, servedFenceOrigin+w.path, servedDaemonToken(P))
		h := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}, "Content-Type": {"application/json"}}
		if epoch != "" {
			h.Set(tEpochHeader, epoch)
		}
		if w.key != "" {
			h.Set("Idempotency-Key", w.key)
		}
		return p.send(t, w.method, w.path, w.body, h)
	}
	refuse := func(when string) {
		t.Helper()
		before := tSettled(t, s.database)
		for _, w := range writes {
			for _, epoch := range []string{P + "/1", ""} {
				m := tMetrics(t, s)
				a := sendTo(api, w, epoch)
				d := tDelta(m, tMetrics(t, s))
				t.Logf("OBS %s: %s at %q -> %d %s counter %v", when, w.name, epoch, a.status, a.code(), d)
				if a.status != http.StatusConflict || a.code() != "STALE_EPOCH" || !tSameDelta(d, map[string]int64{"request/stale_epoch": 1}) {
					t.Errorf("FAIL %s: %s at %q answered %s, counter %v; want 409 STALE_EPOCH counted once", when, w.name, epoch, a, d)
				}
			}
		}
		judged, background, detail := tDiff(before, tSettled(t, s.database))
		t.Logf("OBS %s: after the refusals judged tables changed %v, background %v", when, judged, background)
		if len(judged) != 0 {
			t.Errorf("FAIL %s: the refused writes changed %v:\n%s", when, judged, detail)
		}
	}
	refuse("beside rooms and worker")

	before := tSettled(t, s.database)
	for _, role := range []string{"rooms", "worker"} {
		for _, w := range append([]write{{name: "raise", method: http.MethodPut, path: fencePath("v1"), body: `{"epoch":9}`}}, writes...) {
			a := sendTo(tRole(s, role), w, P+"/2")
			t.Logf("OBS %s sent to the %s process at the fence's own epoch -> %d %s", w.name, role, a.status, a.code())
			if a.status < 400 {
				t.Errorf("FAIL the %s process took %s: %s", role, w.name, a)
			}
		}
	}
	if judged, _, detail := tDiff(before, tSettled(t, s.database)); len(judged) != 0 {
		t.Errorf("FAIL a write sent to a process that is not api changed %v:\n%s", judged, detail)
	}

	for _, w := range writes {
		a := sendTo(api, w, P+"/2")
		t.Logf("OBS %s at the fence's own epoch -> %d %s", w.name, a.status, a.code())
		if a.status != http.StatusOK && a.status != http.StatusCreated {
			t.Errorf("FAIL %s at the fence's own epoch: %s", w.name, a)
		}
	}

	epoch := 2
	rows, err := s.database.Pool.Query(ctx, `select instance::text from server_processes order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	var instances []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		instances = append(instances, id)
	}
	rows.Close()
	for _, role := range tRoleNames {
		line := tLine(tRole(s, role), `msg="dispatch: registered this server process"`)
		i := slices.IndexFunc(instances, func(id string) bool { return strings.Contains(line, id) })
		if i < 0 {
			t.Fatalf("FAIL the %s process names no registered instance of %v: %s", role, instances, line)
		}
		if tag, err := s.database.Pool.Exec(ctx, `delete from server_process_fence_protocols where instance::text = $1`, instances[i]); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("take the %s process's protocol row: %v %v", role, tag, err)
		}
		a := raise("v1", epoch+1)
		t.Logf("OBS raise to %d while the %s process has no protocol row -> %d %s", epoch+1, role, a.status, a.code())
		if a.status != http.StatusServiceUnavailable || a.code() != "FENCE_NOT_CHECKED" {
			t.Errorf("FAIL the raise beside a %s process with no protocol row: %s, want 503 FENCE_NOT_CHECKED", role, a)
		}
		if _, err := s.database.Pool.Exec(ctx, `insert into server_process_fence_protocols (instance, fence_protocol) values ($1::uuid, 1)`, instances[i]); err != nil {
			t.Fatalf("give the %s process its protocol row back: %v", role, err)
		}
		epoch++
		if a := raise("v1", epoch); a.status != http.StatusOK {
			t.Errorf("FAIL the raise to %d once the %s process has its row again: %s", epoch, role, a)
		}
	}

	for _, role := range []string{"worker", "rooms"} {
		p := tRole(s, role)
		if err := p.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case <-p.Exited:
		case <-time.After(time.Minute):
			t.Fatalf("the %s process did not stop within a minute", role)
		}
	}
	if got := registered(); !slices.Equal(got, []string{"1"}) {
		t.Errorf("FAIL with api alone the registry holds %v, want its one row at 1", got)
	}
	epoch++
	a := raise("v1", epoch)
	t.Logf("OBS raise to %d with the api process alone -> %d", epoch, a.status)
	if a.status != http.StatusOK {
		t.Errorf("FAIL the raise with the api process alone: %s", a)
	}
	refuse("api alone")
}
