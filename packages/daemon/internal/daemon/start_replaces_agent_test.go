//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const startReplacesAgentSource = `
import { createInterface } from "node:readline";
const control = process.argv[1];
const args = process.argv.slice(2);
const daemon = process.env.LEGION_DAEMON_URL;
const dsnFile = process.env.OMP_SESSION_SQL_DSN_FILE || "";
const agentDir = process.env.PI_CODING_AGENT_DIR || (process.env.HOME || "") + "/.omp/profiles/legion/agent";
const flag = name => {
  for (let i = 0; i < args.length; i++) {
    if (args[i] === name) return args[i + 1] || "";
    if (args[i].startsWith(name + "=")) return args[i].slice(name.length + 1);
  }
  return "";
};
const now = () => new Date().toISOString();
const send = value => process.stdout.write(JSON.stringify(value) + "\n");
const fetched = (url, body) => fetch(url, {method:"POST", headers:{"content-type":"application/json"},
  body:JSON.stringify(body), signal:AbortSignal.timeout(25000)});
const ask = async (path, body) => {
  while (true) {
    try {
      const response = await fetched(control + path, body);
      if (response.ok) return await response.json();
    } catch {}
    await Bun.sleep(500);
  }
};
const call = async (path, body, tries) => {
  let last = {status:0, body:""};
  for (let i = 0; i < tries; i++) {
    try {
      const response = await fetched(daemon + path, body);
      last = {status:response.status, body:await response.text()};
      if (response.status < 500) return last;
    } catch (error) { last = {status:0, body:String(error)}; }
    await Bun.sleep(1000);
  }
  return last;
};
const resume = flag("--resume");
const named = resume.endsWith(".jsonl");
const session = named ? resume.split("/").pop().slice(0, -".jsonl".length).split("_").slice(1).join("_")
  : resume || flag("--session-id") || Bun.randomUUIDv7();
const sql = dsnFile ? new Bun.SQL((await Bun.file(dsnFile).text()).trim(), {max:1}) : null;
let file = named ? resume : "";
if (resume && !named && sql) {
  const suffix = "_" + session + ".jsonl";
  const rows = await sql` + "`select path from public.omp_session_files where right(path, ${suffix.length}) = ${suffix} order by mtime_ms desc, path limit 1`" + `;
  file = rows.length ? rows[0].path : "";
}
let me = {claim:"", session, generation:Number(process.env.LEGION_GENERATION || 0)};
if (resume && !file) {
  await ask("/failed", {...me, why:"the session store holds no file of the session " + session, args});
  process.exit(3);
}
if (!file) file = agentDir + "/sessions/start-replaces/" + now().replace(/[:.]/g, "-") + "_" + session + ".jsonl";
if (sql) {
  const header = JSON.stringify({type:"session", id:session, timestamp:now(), cwd:process.cwd()}) + "\n";
  const at = String(Date.now()), size = String(header.length);
  await sql` + "`insert into public.omp_session_files (path, content, mtime_ms, byte_len) values (${file}, ${header}, ${at}::bigint, ${size}::bigint) on conflict (path) do update set mtime_ms = excluded.mtime_ms`" + `;
}
let turn = null, pending = [], known;
const identified = new Promise(resolve => { known = resolve; });
let told = identified;
const tell = (path, body) => { told = told.then(() => ask(path, {...me, ...body})); };
const begin = delivery => {
  turn = {delivery, start:now()};
  send({type:"agent_start", ...(delivery ? {deliveryId:delivery} : {})});
  tell("/turn", {event:"start", ...turn});
};
createInterface({input:process.stdin}).on("line", line => {
  let frame; try { frame = JSON.parse(line); } catch { return; }
  if (frame.type === "get_state" || frame.type === "negotiate_protocol") {
    send({type:"response", id:frame.id, command:frame.type, success:true,
      ...(frame.type === "get_state" ? {data:{isStreaming:turn !== null}} : {})});
  } else if (frame.type === "prompt") {
    send({type:"response", id:frame.id, command:"prompt", success:true});
    tell("/prompt", {id:frame.id, delivery:frame.deliveryId || "", text:frame.message || "", at:now()});
    pending.push(frame.id);
    if (!turn) begin(frame.deliveryId || "");
  }
}).on("close", () => process.exit(0));
const hello = await ask("/hello", {...me, issue:process.env.LEGION_ISSUE || "", role:process.env.LEGION_ROLE || ""});
const bootToken = (await Bun.file(process.env.LEGION_BOOT_TOKEN_FILE).text()).trim();
const registered = await call("/legion/v1/claims/register",
  {bootToken, sessionId:session, ompSessionFile:file, agentId:session, pluginContract:hello.contract}, 30);
if (registered.status !== 200) {
  await ask("/failed", {...me, why:"register: " + registered.status + " " + registered.body, args});
  process.exit(4);
}
const registration = JSON.parse(registered.body);
me = {claim:registration.claimToken, session, generation:registration.generation};
const identity = {claimToken:me.claim, sessionId:session, secret:registration.secret};
await ask("/ready", {...me, issue:registration.issue, tree:registration.tree, role:registration.role, file, resumed:resume !== "",
  secret:registration.secret, contract:hello.contract, args, at:now()});
known();
const ready = await call("/legion/v1/claims/ready", {...identity, generation:registration.generation}, 30);
if (ready.status >= 300 || ready.status === 0) {
  await ask("/failed", {...me, why:"ready: " + ready.status + " " + ready.body, args});
  process.exit(5);
}
const report = async () => {
  const taken = await call("/legion/v1/claims/activity", {...identity, activity:{at:now(), backgroundWork:{running:false, kinds:[]}}}, 3);
  if (taken.status >= 300 || taken.status === 0) tell("/failed", {why:"activity: " + taken.status + " " + taken.body, args});
};
await report();
const end = async () => {
  tell("/turn", {event:"end", ...turn, end:now()});
  turn = null;
  send({type:"agent_end"});
  for (const id of pending.splice(0)) send({type:"prompt_result", id, agentInvoked:true});
  await report();
};
let answered = "";
while (true) {
  const plan = await ask("/plan", me);
  if (plan.answer && plan.answer !== answered) {
    const answer = await call("/legion/v1/claims/ready-for-update", {...identity, generation:registration.generation, round:plan.answer}, 1);
    if (answer.status === 204) answered = plan.answer;
    tell("/answer", {round:plan.answer, status:answer.status, body:answer.body, at:now()});
  }
  if (turn && Date.now() - Date.parse(turn.start) >= 1000) await end();
  await Bun.sleep(500);
}
`

func startReplacesAgent(control string) []string {
	return []string{"bun", "-e", startReplacesAgentSource, control}
}

type startReplacesPlan struct {
	answer     string
	generation uint64
}

type startReplacesLaunch struct {
	Claim      claim.Token `json:"claim"`
	Issue      string      `json:"issue"`
	Tree       string      `json:"tree"`
	Role       claim.Role  `json:"role"`
	Session    string      `json:"session"`
	File       string      `json:"file"`
	Secret     string      `json:"secret"`
	Generation uint64      `json:"generation"`
	Contract   int         `json:"contract"`
	Resumed    bool        `json:"resumed"`
	Args       []string    `json:"args"`
	At         time.Time   `json:"at"`
}

type startReplacesTurn struct {
	Claim      claim.Token `json:"claim"`
	Session    string      `json:"session"`
	Generation uint64      `json:"generation"`
	Delivery   string      `json:"delivery"`
	Start      time.Time   `json:"start"`
	End        *time.Time  `json:"end"`
}

type startReplacesPrompt struct {
	Claim      claim.Token `json:"claim"`
	Session    string      `json:"session"`
	Generation uint64      `json:"generation"`
	ID         string      `json:"id"`
	Delivery   string      `json:"delivery"`
	Text       string      `json:"text"`
	At         time.Time   `json:"at"`
}

type startReplacesAnswer struct {
	Claim      claim.Token `json:"claim"`
	Session    string      `json:"session"`
	Generation uint64      `json:"generation"`
	Round      string      `json:"round"`
	Status     int         `json:"status"`
	Body       string      `json:"body"`
	At         time.Time   `json:"at"`
}

type startReplacesFailure struct {
	Claim      claim.Token `json:"claim"`
	Session    string      `json:"session"`
	Generation uint64      `json:"generation"`
	Why        string      `json:"why"`
	Args       []string    `json:"args"`
	At         time.Time   `json:"at"`
}

type startReplacesControl struct {
	contract func(issue string) int
	ready    func(token claim.Token, session string)

	mu       sync.Mutex
	plans    map[claim.Token]startReplacesPlan
	launches []startReplacesLaunch
	turns    []startReplacesTurn
	prompts  []startReplacesPrompt
	answers  []startReplacesAnswer
	failures []startReplacesFailure
}

func newStartReplacesControl(contract func(string) int, ready func(claim.Token, string)) *startReplacesControl {
	return &startReplacesControl{contract: contract, ready: ready, plans: map[claim.Token]startReplacesPlan{}}
}

func (c *startReplacesControl) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	answer, ok := c.take(req)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func (c *startReplacesControl) take(req *http.Request) (any, bool) {
	decode := func(into any) bool { return json.NewDecoder(req.Body).Decode(into) == nil }
	switch req.URL.Path {
	case "/hello":
		var hello struct{ Issue string }
		if !decode(&hello) {
			return nil, false
		}
		return map[string]any{"contract": c.contract(hello.Issue)}, true
	case "/ready":
		var launch startReplacesLaunch
		if !decode(&launch) || launch.Claim == "" || launch.Session == "" {
			return nil, false
		}
		c.took(launch)
		if c.ready != nil {
			c.ready(launch.Claim, launch.Session)
		}
	case "/plan":
		var asker startReplacesLaunch
		if !decode(&asker) {
			return nil, false
		}
		return c.planFor(asker), true
	case "/prompt":
		var prompt startReplacesPrompt
		if !decode(&prompt) {
			return nil, false
		}
		c.mu.Lock()
		c.prompts = append(c.prompts, prompt)
		c.mu.Unlock()
	case "/turn":
		var turn struct {
			Event string `json:"event"`
			startReplacesTurn
		}
		if !decode(&turn) {
			return nil, false
		}
		c.turned(turn.Event, turn.startReplacesTurn)
	case "/answer":
		var answer startReplacesAnswer
		if !decode(&answer) {
			return nil, false
		}
		c.mu.Lock()
		c.answers = append(c.answers, answer)
		c.mu.Unlock()
	case "/failed":
		var failure startReplacesFailure
		if !decode(&failure) {
			return nil, false
		}
		failure.At = time.Now().UTC()
		c.mu.Lock()
		c.failures = append(c.failures, failure)
		c.mu.Unlock()
	default:
		return nil, false
	}
	return map[string]any{}, true
}

func (c *startReplacesControl) took(launch startReplacesLaunch) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.launches = append(c.launches, launch)
}

func (c *startReplacesControl) planFor(asker startReplacesLaunch) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	plan := c.plans[asker.Claim]
	if plan.generation != asker.Generation {
		plan = startReplacesPlan{}
	}
	return map[string]any{"answer": plan.answer}
}

func (c *startReplacesControl) turned(event string, turn startReplacesTurn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := slices.IndexFunc(c.turns, func(held startReplacesTurn) bool {
		return held.Claim == turn.Claim && held.Generation == turn.Generation && held.Start.Equal(turn.Start)
	})
	switch {
	case at < 0:
		if event == "start" {
			turn.End = nil
		}
		c.turns = append(c.turns, turn)
	case event == "end":
		c.turns[at].End = turn.End
	}
}

func (c *startReplacesControl) answer(agent startReplacesLaunch, round string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.plans[agent.Claim] = startReplacesPlan{answer: round, generation: agent.Generation}
}

func (c *startReplacesControl) launchesOf(token claim.Token) []startReplacesLaunch {
	c.mu.Lock()
	defer c.mu.Unlock()
	return startReplacesWhere(c.launches, func(launch startReplacesLaunch) bool { return launch.Claim == token })
}

func (c *startReplacesControl) agent(token claim.Token) (startReplacesLaunch, bool) {
	launches := c.launchesOf(token)
	if len(launches) == 0 {
		return startReplacesLaunch{}, false
	}
	return slices.MaxFunc(launches, func(a, b startReplacesLaunch) int { return int(a.Generation) - int(b.Generation) }), true
}

func (c *startReplacesControl) promptsOf(token claim.Token, generation uint64, holding string) []startReplacesPrompt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return startReplacesWhere(c.prompts, func(prompt startReplacesPrompt) bool {
		return prompt.Claim == token && (generation == 0 || prompt.Generation == generation) && strings.Contains(prompt.Text, holding)
	})
}

func (c *startReplacesControl) turnsOf(token claim.Token, generation uint64) []startReplacesTurn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return startReplacesWhere(c.turns, func(turn startReplacesTurn) bool {
		return turn.Claim == token && (generation == 0 || turn.Generation == generation)
	})
}

func (c *startReplacesControl) openTurn(token claim.Token) (startReplacesTurn, bool) {
	agent, ok := c.agent(token)
	if !ok {
		return startReplacesTurn{}, false
	}
	for _, turn := range slices.Backward(c.turnsOf(token, agent.Generation)) {
		if turn.End == nil {
			return turn, true
		}
	}
	return startReplacesTurn{}, false
}

func (c *startReplacesControl) answersOf(token claim.Token, round string) []startReplacesAnswer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return startReplacesWhere(c.answers, func(answer startReplacesAnswer) bool { return answer.Claim == token && answer.Round == round })
}

func startReplacesWhere[T any](all []T, keep func(T) bool) []T {
	var kept []T
	for _, one := range all {
		if keep(one) {
			kept = append(kept, one)
		}
	}
	return kept
}

func (c *startReplacesControl) observed() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	launches := slices.Clone(c.launches)
	for i := range launches {
		launches[i].Secret = ""
	}
	return map[string]any{"launches": launches, "turns": slices.Clone(c.turns), "prompts": slices.Clone(c.prompts),
		"answers": slices.Clone(c.answers), "agentFailures": slices.Clone(c.failures)}
}
