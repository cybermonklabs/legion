//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const schedulingProject = "SCHED"

var schedulingRepository = ghrepo.MustParse("octocat/Hello-World")

const schedulingRepositoryHead = "7fd1a60b01f91b314f59955a4e4d4e80d8edf11d"

var schedulingRoles = struct{ A, B, C claim.Role }{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester}

const schedulingResources = `    resources:
      issue: {cpu: 1, cpu_request: 100m, memory: 2Gi, memory_request: 512Mi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
    repository_cache:
      resources: {cpu: 1, cpu_request: 100m, memory: 1Gi, memory_request: 512Mi, ephemeral_storage: 2Gi, ephemeral_storage_request: 1Gi}
`

func schedulingAgent(control string, contract int) []string {
	return []string{"bun", "-e", schedulingAgentSource, control, strconv.Itoa(contract)}
}

const schedulingAgentSource = `
import { createInterface } from "node:readline";
const control = process.argv[1], contract = Number(process.argv[2]);
const daemon = process.env.LEGION_DAEMON_URL;
const bootToken = (await Bun.file(process.env.LEGION_BOOT_TOKEN_FILE).text()).trim();
const sessionId = "ses-proof-" + crypto.randomUUID();
const send = value => process.stdout.write(JSON.stringify(value) + "\n");
const post = async (url, body, allowRefusal = false) => {
  const response = await fetch(url, {method:"POST", headers:{"content-type":"application/json"},
    body:JSON.stringify(body), signal:AbortSignal.timeout(25000)});
  if (allowRefusal) return {accepted:response.ok,status:response.status,body:await response.text()};
  if (!response.ok) throw new Error(url + ": " + response.status + " " + await response.text());
  return response.status === 204 ? {} : await response.json();
};
let streaming = false, pending = [], plan = {}, answered = "";
const input = createInterface({input:process.stdin});
input.on("line", line => {
  let frame; try { frame = JSON.parse(line); } catch { return; }
  if (frame.type === "get_state" || frame.type === "negotiate_protocol") {
    send({type:"response", id:frame.id, command:frame.type, success:true,
      ...(frame.type === "get_state" ? {data:{isStreaming:streaming}} : {})});
  } else if (frame.type === "prompt") {
    send({type:"response",id:frame.id,command:"prompt",success:true});
    pending.push(frame.id);
    if (!streaming) { streaming = true; send({type:"agent_start",deliveryId:frame.deliveryId}); }
  }
});
const registration = await post(daemon + "/legion/v1/claims/register", {
  bootToken, sessionId, ompSessionFile:"/sessions/" + sessionId + ".jsonl",
  agentId:sessionId, pluginContract:contract
});
const identity = {claimToken:registration.claimToken, sessionId, secret:registration.secret};
await post(control + "/ready", {claim:identity.claimToken,session:sessionId,
  issue:registration.issue,role:registration.role});
await post(daemon + "/legion/v1/claims/ready", {...identity,generation:registration.generation});
const report = () => post(daemon + "/legion/v1/claims/activity", {...identity,
  activity:{at:new Date().toISOString(),backgroundWork:{running:false,kinds:[]}}});
while (true) {
  const response = await fetch(control + "/plan?claim=" + identity.claimToken +
    "&session=" + encodeURIComponent(sessionId) + "&generation=" + registration.generation,
    {signal:AbortSignal.timeout(25000)});
  if (!response.ok) throw new Error("control plan: " + response.status);
  plan = await response.json();
  if (plan.offline) {
    await post(control + "/quiet", {session:sessionId});
    await Bun.sleep(1000);
    continue;
  }
  if (plan.turn === "open" && !streaming) { streaming = true; send({type:"agent_start"}); }
  if (plan.answer && plan.answer !== answered) {
    const outcome = await post(daemon + "/legion/v1/claims/ready-for-update", {...identity,
      generation:registration.generation,round:plan.answer}, true);
    if (outcome.accepted) answered = plan.answer;
    await post(control + "/answer", {claim:identity.claimToken,session:sessionId,round:plan.answer,...outcome});
  }
  if (plan.turn !== "open" && streaming) {
    await report(); streaming = false; send({type:"agent_end"});
    for (const id of pending.splice(0)) send({type:"prompt_result",id,agentInvoked:true});
  } else if (plan.report) await report();
  await Bun.sleep(1000);
}
`

func TestSchedulingAgentEndsItsTurnAfterAnUpdateAnswer(t *testing.T) {
	for _, scenario := range []string{"accepted", "refused-then-accepted"} {
		t.Run(scenario, func(t *testing.T) {
			type answerOutcome struct {
				Accepted bool
				Status   int
			}
			answers := make(chan answerOutcome, 16)
			accept := make(chan struct{})
			if scenario == "accepted" {
				close(accept)
			}
			type activityReport struct {
				Activity struct {
					At             time.Time
					BackgroundWork struct {
						Running bool
					}
				}
			}
			reports := make(chan activityReport, 16)
			plans := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("content-type", "application/json")
				switch req.URL.Path {
				case "/legion/v1/claims/register":
					_, _ = w.Write([]byte(`{"claimToken":"synthetic-claim","secret":"synthetic-secret","generation":1}`))
				case "/legion/v1/claims/ready-for-update":
					select {
					case <-accept:
						w.WriteHeader(http.StatusNoContent)
					default:
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write([]byte(`{"code":"FOREIGN_UPDATE_ROUND"}`))
					}
				case "/answer":
					var answer answerOutcome
					if err := json.NewDecoder(req.Body).Decode(&answer); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					answers <- answer
					_, _ = w.Write([]byte(`{}`))
				case "/legion/v1/claims/activity":
					var report activityReport
					if err := json.NewDecoder(req.Body).Decode(&report); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					reports <- report
					_, _ = w.Write([]byte(`{}`))
				case "/plan":
					if plans == 0 {
						_, _ = w.Write([]byte(`{"turn":"open"}`))
					} else {
						_, _ = w.Write([]byte(`{"answer":"synthetic-round","report":true}`))
					}
					plans++
				default:
					_, _ = w.Write([]byte(`{}`))
				}
			}))
			defer server.Close()
			token := filepath.Join(t.TempDir(), "boot-token")
			if err := os.WriteFile(token, []byte("synthetic-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "bun", "-e", schedulingAgentSource, server.URL, "1")
			cmd.Env = append(os.Environ(), "LEGION_DAEMON_URL="+server.URL, "LEGION_BOOT_TOKEN_FILE="+token)
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			output, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr syncBuffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				cancel()
				_ = cmd.Wait()
			}()
			started, ended := false, false
			decoder := json.NewDecoder(output)
			for !ended {
				var frame struct {
					Type string
				}
				if err := decoder.Decode(&frame); err != nil {
					t.Fatalf("agent must end its explicitly opened turn after %s answer: %v; stderr=%s", scenario, err, stderr.String())
				}
				started = started || frame.Type == "agent_start"
				ended = frame.Type == "agent_end"
			}
			endedAt := time.Now().UTC()
			if !started {
				t.Fatal("agent ended a turn it never opened")
			}
			select {
			case answer := <-answers:
				accepted := scenario == "accepted"
				status := http.StatusConflict
				if accepted {
					status = http.StatusNoContent
				}
				if answer.Accepted != accepted || answer.Status != status {
					t.Fatalf("answer observation=%+v, want accepted=%t status=%d", answer, accepted, status)
				}
			default:
				t.Fatal("agent ended without recording its answer outcome")
			}
			settled := false
			for !settled {
				select {
				case report := <-reports:
					if report.Activity.At.Before(endedAt) {
						continue
					}
					if report.Activity.BackgroundWork.Running {
						t.Fatal("agent reported running background work after its turn ended")
					}
					settled = true
				case <-ctx.Done():
					t.Fatal("agent did not report settled background work after its observed turn end")
				}
			}
			if scenario == "accepted" {
				select {
				case answer := <-answers:
					t.Fatalf("agent repeated its accepted answer: %+v", answer)
				default:
					return
				}
			}
			close(accept)
			for {
				select {
				case answer := <-answers:
					if answer.Accepted {
						if answer.Status != http.StatusNoContent {
							t.Fatalf("accepted answer status=%d, want 204", answer.Status)
						}
						return
					}
					if answer.Status != http.StatusConflict {
						t.Fatalf("refused answer status=%d, want 409", answer.Status)
					}
				case <-ctx.Done():
					t.Fatalf("agent spent its answer on a refusal and never submitted an accepted answer after its turn and report settled; stderr=%s", stderr.String())
				}
			}
		})
	}
}

func TestSchedulingAgentDoesNotInheritItsPredecessorsUpdateAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	token := claim.Token("synthetic-claim")
	rig := &schedulingRig{
		t: t, ctx: ctx, plans: map[claim.Token]schedulingPlan{},
		candidates: map[claim.Token]supervise.Claim{},
	}
	var mu sync.Mutex
	generation := uint64(0)
	sessions := map[string]uint64{}
	polls := map[string]int{}
	ready := make(chan string, 2)
	answered := make(chan struct{}, 16)
	reported := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch req.URL.Path {
		case "/legion/v1/claims/register":
			var registration struct{ SessionID string }
			if json.NewDecoder(req.Body).Decode(&registration) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			generation++
			sessions[registration.SessionID] = generation
			current := generation
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"claimToken": token, "secret": "synthetic-secret", "generation": current,
			})
		case "/ready":
			var identity struct{ Session string }
			if json.NewDecoder(req.Body).Decode(&identity) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			current := sessions[identity.Session]
			mu.Unlock()
			rig.mu.Lock()
			rig.candidates[token] = supervise.Claim{Session: identity.Session, Generation: current}
			rig.mu.Unlock()
			ready <- identity.Session
			_, _ = w.Write([]byte(`{}`))
		case "/legion/v1/claims/ready-for-update":
			var answer struct {
				SessionID string
				Round     string
			}
			if json.NewDecoder(req.Body).Decode(&answer) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			first := sessions[answer.SessionID] == 1
			mu.Unlock()
			if first && answer.Round == "synthetic-round" {
				w.WriteHeader(http.StatusNoContent)
			} else {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"code":"FOREIGN_UPDATE_ROUND"}`))
			}
		case "/answer":
			rig.serveControl(w, req)
			answered <- struct{}{}
		case "/plan":
			rig.serveControl(w, req)
			mu.Lock()
			polls[req.URL.Query().Get("session")]++
			mu.Unlock()
		case "/legion/v1/claims/activity":
			var activity struct{ SessionID string }
			if json.NewDecoder(req.Body).Decode(&activity) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			count := polls[activity.SessionID]
			if count == 0 {
				count = polls[""]
			}
			mu.Unlock()
			if count >= 2 {
				reported <- activity.SessionID
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()
	boot := filepath.Join(t.TempDir(), "boot-token")
	if err := os.WriteFile(boot, []byte("synthetic-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := func() (string, func()) {
		t.Helper()
		lifetime, stop := context.WithCancel(ctx)
		cmd := exec.CommandContext(lifetime, "bun", "-e", schedulingAgentSource, server.URL, "1")
		cmd.Env = append(os.Environ(), "LEGION_DAEMON_URL="+server.URL, "LEGION_BOOT_TOKEN_FILE="+boot)
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		var stderr syncBuffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		finish := sync.OnceFunc(func() {
			stop()
			_ = input.Close()
			_ = cmd.Wait()
		})
		t.Cleanup(finish)
		select {
		case session := <-ready:
			return session, finish
		case <-ctx.Done():
			t.Fatalf("agent did not register its ready session: %s", stderr.String())
			return "", finish
		}
	}
	previous, stopPrevious := start()
	rig.tell(token, schedulingPlan{Answer: "synthetic-round", Report: true})
	select {
	case <-answered:
	case <-ctx.Done():
		t.Fatal("intended session did not submit its update answer")
	}
	stopPrevious()
	successor, _ := start()
	if successor == previous {
		t.Fatal("successor reused the predecessor's session")
	}
	for {
		select {
		case session := <-reported:
			if session != successor {
				continue
			}
			rig.mu.Lock()
			outcomes, failures := len(rig.answerOutcomes), append([]string(nil), rig.failures...)
			rig.mu.Unlock()
			if outcomes != 1 || len(failures) != 0 {
				t.Fatalf("successor inherited its predecessor's answer: outcomes=%d failures=%v", outcomes, failures)
			}
			return
		case <-ctx.Done():
			t.Fatal("successor did not keep reporting independently of the predecessor's answer")
		}
	}
}
