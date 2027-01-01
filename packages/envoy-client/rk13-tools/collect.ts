// usage: T=<tree> bun collect.ts <seed> <seconds> : long random orders as in compare.ts; each find is made as short as it gets, and the different short orders of each fault are printed
const D = process.cwd();
const { OrderWorld, EVENTS } = await import(`${D}/test/native/role-orders/world`);
const { RoleActor } = await import(`${D}/src/native/role-actor`);
const { endTimes, hasEnded } = await import(`${D}/src/native/role`);
const { orders } = await import(`${D}/test/native/role-orders/orders.json`);
let s = Number(process.argv[2]); const until = Date.now() + Number(process.argv[3]) * 1000; const LONG = Number(process.env.LONG ?? 12);
const rnd = () => { s = (s * 1664525 + 1013904223) >>> 0; return s / 2 ** 32; };
const pick = <E>(a: readonly E[]): E => a[Math.floor(rnd() * a.length)]!;
const heavy = ["want", "connection", "ask", "time", "claim served", "read served", "hidden session holds", "other takes", "leases are lost", "want", "connection", "claim served", "read served"];
const faultsOf = (o: readonly string[]): readonly string[] => { const w = new OrderWorld({ RoleActor, endTimes, hasEnded }); for (const e of o) { if (!w.play(e)) return ["CANNOT"]; if (w.faults.length > 0 && e !== o.at(-1)) return ["EARLIER"]; } return [...w.faults]; };
const seen = new Map<string, number>(); let plays = 0, finds = 0;
while (Date.now() < until) {
  const from = pick(orders as { events: string[] }[]).events; const start = from.slice(0, Math.floor(rnd() * (from.length + 1)));
  const w = new OrderWorld({ RoleActor, endTimes, hasEnded }); const done: string[] = []; let ok = true;
  for (const e of start) { if (!w.play(e)) { ok = false; break; } done.push(e); }
  if (!ok) continue;
  for (let k = 0; k < LONG && w.faults.length === 0; k += 1) { const e = rnd() < 0.8 ? pick(heavy) : pick(EVENTS as string[]); if (w.play(e)) done.push(e); }
  plays += 1;
  if (w.faults.length === 0) { if (rnd() < 0.05) { w.rest(); if (w.faults.length > 0) { const key = `AT REST ${w.faults[0]} | ${JSON.stringify(done)}`; finds += 1; seen.set(key, (seen.get(key) ?? 0) + 1); } } continue; }
  finds += 1; const fault = w.faults[0]!; let now: string[] = done;
  const good = (o: string[]) => faultsOf(o)[0] === fault;
  for (let again = true; again; ) { again = false; for (let n = 3; n > 0; n -= 1) for (let i = 0; i + n <= now.length; i += 1) { const o = [...now.slice(0, i), ...now.slice(i + n)]; if (good(o)) { now = o; again = true; i -= 1; } } }
  const key = `${fault} | ${JSON.stringify(now)}`; seen.set(key, (seen.get(key) ?? 0) + 1);
}
for (const [k, n] of [...seen].sort()) console.log("FIND", n, k);
console.log("PLAYS", plays, "FINDS", finds);
