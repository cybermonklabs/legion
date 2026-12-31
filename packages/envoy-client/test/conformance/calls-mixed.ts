const [seedText = "1", countText = "120", out = "scenarios.json"] = process.argv.slice(2);
let state = Number(seedText) >>> 0;
const rnd = (n: number) => {
  state = (state + 0x6d2b79f5) >>> 0;
  let t = state;
  t = Math.imul(t ^ (t >>> 15), t | 1);
  t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
  return ((t ^ (t >>> 14)) >>> 0) % n;
};
const pick = <T,>(xs: readonly T[]): T => xs[rnd(xs.length)]!;
const some = <T,>(xs: readonly T[], max: number): T[] => {
  const n = 1 + rnd(max);
  return [...new Set(Array.from({ length: n }, () => pick(xs)))];
};
const scenarios = [];
for (let n = 1; n <= Number(countText); n += 1) {
  const k = `${seedText}x${n}`;
  const A = `ses_a${k}`, B = `ses_b${k}`;
  const plain = [
    `notifications.team.t${k}`, `notifications.team.t${k}.>`,
    `notifications.github.o${k}.r`, `notifications.github.o${k}.r.>`, `notifications.github.o${k}.r.pr.1`,
    `notifications.dispatch.issue.INFRA.INFRA-${n}.>`, `notifications.dispatch.issue.INFRA-${n}.>`,
    `notifications.dispatch.issue.INFRA.INFRA-${n}`,
  ];
  const roles = [`r${k}`, `_.r${k}`, `INFRA.r${k}`, `legion-infra-i${k}-implementer`, `INFRA.legion-infra-i${k}-implementer`];
  const lanes = roles.map((r) => `notifications.role.${r}`);
  const agents = [`notifications.agent.${A}`, `notifications.agent.${B}`];
  const withRoles = n % 2 === 0;
  const topics = withRoles ? [...plain.slice(0, 2), ...lanes, ...agents] : [...plain, ...agents, `github.o${k}.r`];
  const steps: { method: string; path: string; body?: unknown }[] = [];
  const instance = () => pick([{}, { client_instance_id: "x" }, { client_instance_id: "x" }, { client_instance_id: "y" }]);
  const follow = (session: string, named: string[]) => steps.push({ method: "POST", path: "/v1/interests/subscribe", body: { session_id: session, dir: `/work/${session}`, topics: named, port: 0, title: "t", driving: true, self_subscribed: true, delivery: { consumer: true, epoch: "epoch-1" } } });
  if (rnd(5) > 0) follow(A, some(topics, 3));
  if (withRoles && rnd(5) > 0) follow(B, some(topics, 2));
  const length = 10 + rnd(5);
  for (let i = 0; i < length; i += 1) {
    const session = withRoles ? pick([A, A, B]) : pick([A, A, A, B]);
    const roll = rnd(10);
    if (roll < 3) follow(session, some(topics, 3));
    else if (roll < 6) steps.push({ method: "POST", path: "/v1/interests/unsubscribe", body: { session_id: session, topics: rnd(9) === 0 ? [] : some(topics, 3), ...instance() } });
    else if (roll < 9 && withRoles) steps.push({ method: "POST", path: "/v1/roles/set", body: { session_id: session, role: pick(roles), ...(rnd(2) === 0 ? { soft: true } : {}), ...(rnd(3) === 0 ? { previous_session_id: pick([A, B]) } : {}), ...instance() } });
    else if (roll === 9 && withRoles) steps.push({ method: "GET", path: `/v1/roles/${pick(roles)}` });
    else steps.push({ method: "GET", path: `/v1/interests/${session}` });
  }
  scenarios.push({ name: `${k}`, sessions: [A, B], steps });
}
await Bun.write(out, JSON.stringify(scenarios));
console.log(scenarios.length, scenarios.reduce((a, s) => a + s.steps.length, 0));
