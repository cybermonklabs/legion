//go:build e2e

package daemon

import (
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

const schedulingProject = "SCHED"

var schedulingRepository = ghrepo.MustParse("octocat/Hello-World")

// schedulingRepositoryHead is the commit the stand-in GitHub names for the repository's default
// branch, its master head on GitHub; only the launch's read of the role file uses it.
const schedulingRepositoryHead = "7fd1a60b01f91b314f59955a4e4d4e80d8edf11d"

var schedulingRoles = struct{ A, B, C claim.Role }{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester}

// Two issue pods and the cache fit beside kind's control plane on a hosted runner. The stub
// agents do not call models; git and jj provisioning are the substantial work in these pods.
const schedulingResources = `    resources:
      issue: {cpu: 1, cpu_request: 100m, memory: 2Gi, memory_request: 512Mi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
    repository_cache:
      resources: {cpu: 1, cpu_request: 100m, memory: 1Gi, memory_request: 512Mi, ephemeral_storage: 2Gi, ephemeral_storage_request: 1Gi}
`

// The real worker-shim wraps this agent stand-in inside the real gVisor pod. Registration,
// readiness, answers and settled reports use the daemon's HTTP routes. Turn boundaries and
// probes use the same stdio protocol as Oh My Pi. The control server never drives reconciliation.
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
const post = async (url, body) => {
  const response = await fetch(url, {method:"POST", headers:{"content-type":"application/json"},
    body:JSON.stringify(body), signal:AbortSignal.timeout(25000)});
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
  const response = await fetch(control + "/plan?claim=" + identity.claimToken,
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
    await post(daemon + "/legion/v1/claims/ready-for-update", {...identity,
      generation:registration.generation,round:plan.answer});
    answered = plan.answer;
  }
  if (plan.turn !== "open" && streaming) {
    await report(); streaming = false; send({type:"agent_end"});
    for (const id of pending.splice(0)) send({type:"prompt_result",id,agentInvoked:true});
  } else if (plan.report) await report();
  await Bun.sleep(1000);
}
`
