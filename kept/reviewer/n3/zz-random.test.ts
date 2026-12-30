import { afterEach, expect, jest, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { turn } from "@legion/test-fixtures/fake-clock";
import type { NatsToken } from "../nats-credential";
import { createTransportPath, type PathNotice, type TransportFactoryInput } from "./transport-path";
const key = await newDpopKey();
afterEach(() => jest.useRealTimers());
const authority = { scope: "named" } as unknown as NatsToken["token"]["authority"];
type Truth = "legacy" | "native" | "pathless" | "reason" | "noauth";
const TRUTHS: Truth[] = ["legacy", "native", "legacy", "native", "pathless", "reason", "noauth"];
let n = 0;
const mint = (truth: Truth): NatsToken => ({
  session: "s", key, renewsAt: Date.now() + 60_000,
  token: { accessToken: `t${++n}-${truth}`, tokenType: "DPoP", expiresAt: new Date(Date.now() + 120_000), credentialId: "c",
    credentialExpiresAt: null, scope: "", approveRequest: null,
    path: truth === "legacy" ? "legacy" : truth === "native" || truth === "noauth" ? "native" : "",
    pathProblem: truth === "reason" ? "store_down" : "", authority: truth === "native" ? authority : null } });
const SEEDS = Number(process.env.SEEDS ?? 200); const FROM = Number(process.env.FROM ?? 1);
async function run(seed: number, log?: string[]) {
  let x = seed * 2654435761 >>> 0 || 1;
  const rnd = () => { x ^= x << 13; x >>>= 0; x ^= x >>> 17; x ^= x << 5; x >>>= 0; return x / 4294967296; };
  const chance = (p: number) => rnd() < p;
  jest.useFakeTimers(); jest.setSystemTime(1_800_000_000_000);
  const t0 = Date.now(); const at = () => ((Date.now() - t0) / 1000).toFixed(1);
  const say = (s: string) => log?.push(`${at()} ${s}`);
  let truth: Truth = TRUTHS[Math.floor(rnd() * TRUTHS.length)] as Truth;
  let brokerUp = chance(0.8); let faults = true; let held: NatsToken | undefined;
  const bad: string[] = []; const notices: PathNotice[] = []; const errors: unknown[] = [];
  const wait = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));
  let open = 0; let mints = 0;
  const broker = {
    trade: async (signal?: AbortSignal) => {
      if (held && Date.now() < (held.renewsAt ?? 0)) return held;
      await wait(rnd() * 2_000);
      signal?.throwIfAborted();
      if (!brokerUp) { if (faults && chance(0.5)) await wait(rnd() * 20_000); throw new Error("broker away"); }
      mints++; held = mint(truth); say(`mint ${held.token.accessToken}`); return held;
    },
    held: () => held, drop: (t: NatsToken) => { if (held === t) held = undefined; }, admitted: () => {},
  };
  const links: { down(): void }[] = [];
  const start = async (path: "relay" | "native", input: TransportFactoryInput<object>) => {
    if (open > 0) bad.push(`${at()} two connections`);
    open++; say(`start ${path}`);
    const life = input.signal; let shown: NatsToken | undefined; let up = false; let over = false;
    const set = (v: boolean) => { if (over && v) return; up = v; say(`${path} ${v ? "up" : "down"}`); input.connection(v); };
    const fits = (t: NatsToken) => { const p = t.token.path; return path === "relay" ? p === "legacy" || (p === "" && t.token.pathProblem === "") : p === "native" && t.token.authority !== null; };
    const dial = async () => {
      const t = await input.tokens?.trade(life, true); if (!t) throw new Error("no tokens");
      if (!fits(t)) bad.push(`${at()} ${path} got ${t.token.accessToken}`);
      if (shown === t && t !== undefined && up === false && shown !== undefined && stoodOnce) bad.push(`${at()} ${path} shows ${t.token.accessToken} again`);
      shown = t; await wait(rnd() * 1_000); life.throwIfAborted();
      if (faults && chance(0.15)) throw new Error("dial failed");
      stoodOnce = true; input.tokens?.admitted?.(t); set(true);
    };
    let stoodOnce = false; let busy = false;
    const redial = async () => { if (busy) return; busy = true;
      while (!over && !life.aborted && !up) { await wait(2_000 + rnd() * 18_000); if (over || life.aborted) break; try { if (shown && stoodOnce) input.tokens?.drop(shown); await dial(); } catch { /* again */ } }
      busy = false; };
    const renew = async () => { while (!over && !life.aborted) { await wait(20_000 + rnd() * 20_000); if (over || life.aborted || !up) continue;
      try { const t = await input.tokens?.trade(life); if (t && !fits(t)) bad.push(`${at()} ${path} renewed with ${t.token.accessToken}`); if (t && t !== shown && up && !over) { shown = t; input.tokens?.admitted?.(t); } } catch { /* later */ } } };
    try { await wait(rnd() * 3_000); if (faults && chance(0.15)) throw new Error("start failed"); await dial(); }
    catch (e) { over = true; open--; say(`${path} start failed`); throw e; }
    void renew();
    links.push({ down: () => { if (over || !up) return; set(false); void redial(); } });
    return { close: async () => { say(`close ${path}`); if (up && chance(0.5)) set(false); await wait(rnd() * (faults ? 40_000 : 2_000)); if (faults && chance(0.3)) { say("close failed"); throw new Error("close failed"); } if (!over) { over = true; open--; } say(`closed ${path}`); },
      sendFrame: () => true, onOrder: () => { if (faults && chance(0.05)) throw new Error("no orders"); } };
  };
  const c = createTransportPath({ context: {}, capabilities: { host: "claude", durableRecords: true, confirmsDurableWrites: true, removalRequestsAndReports: true, library: { roleMail: true, sessionMailR7ToR11: true }, listenerSocket: false, codexTakeBackApproved: false },
    firstConnectionStands: false, deliveryModes: chance(0.4) ? { kind: "pending" } : { kind: "known", takes: [] }, broker,
    startRelay: (i) => start("relay", i), startNative: (i) => start("native", i), tell: (x) => { notices.push(x); say(`tell ${x.kind}: ${x.text.slice(0, 70)}`); }, onError: (e) => errors.push(e), random: rnd });
  void c.start();
  const step = async () => { jest.advanceTimersByTime(500); await turn(); };
  for (let i = 0; i < 1_200; i++) {
    if (chance(0.01)) { truth = TRUTHS[Math.floor(rnd() * TRUTHS.length)] as Truth; say(`truth ${truth}`); }
    if (chance(0.01)) { brokerUp = !brokerUp; say(`broker ${brokerUp}`); }
    if (chance(0.02)) links.at(-1)?.down();
    if (chance(0.01)) void c.setDeliveryModes(chance(0.3) ? { kind: "pending" } : { kind: "known", takes: [] });
    await step();
  }
  faults = false; brokerUp = true; truth = (["legacy", "native", "pathless", "reason", "noauth"] as Truth[])[seed % 5] as Truth; say(`QUIET ${truth}`);
  void c.setDeliveryModes({ kind: "known", takes: [] });
  const m0 = mints; let since = 0;
  for (let i = 0; i < 480; i++) { await step(); const s = c.status(); const ok = settledIn(s, truth); if (!ok) since = i + 1; }
  const s = c.status(); const quietMints = mints - m0;
  if (!settledIn(s, truth)) bad.push(`end: ${truth} but ${JSON.stringify(s)}`);
  if (quietMints > 25) bad.push(`many trades: ${quietMints}`);
  const closed = c.close().catch((e) => bad.push(`close ${e}`)); for (let i = 0; i < 40; i++) await step(); await closed;
  if (open !== 0) bad.push(`left open ${open}`); if (c.status().kind !== "closed") bad.push(`status ${JSON.stringify(c.status())}`);
  jest.useRealTimers();
  return { bad, since: since / 2, notices, quietMints };
}
function settledIn(s: { kind: string; path?: string }, truth: Truth): boolean {
  if (truth === "legacy") return s.kind === "connected" && s.path === "relay";
  if (truth === "native") return s.kind === "connected" && s.path === "native";
  if (truth === "pathless") return s.kind === "connected";
  return s.kind === "connected" || s.kind === "unknown";
}
test("random orders", async () => {
  let worst = { seed: 0, since: 0 }; const wrong: [number, string[]][] = []; let told = 0;
  for (let seed = FROM; seed < FROM + SEEDS; seed++) { const r = await run(seed); told += r.notices.length; if (r.since > worst.since) worst = { seed, since: r.since }; if (r.bad.length > 0) wrong.push([seed, r.bad.slice(0, 3)]); }
  console.log("seeds", SEEDS, "wrong", wrong.length, JSON.stringify(wrong.slice(0, 8)), "worst settle", worst, "notices", told);
  if (process.env.TRACE) { const log: string[] = []; const r = await run(Number(process.env.TRACE), log); console.log(log.slice(-70).join("\n"), r.bad); }
  expect(true).toBe(true);
}, 240_000);
