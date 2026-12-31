import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { NatsCluster } from "./nats-cluster";
const { AUTHORIZATION, SessionHub } = await import(process.argv[3] === "old" ? "./zz-old-bench" : "./session-hub-bench");
const seen: Record<string, number> = {};
for (let i = 0; i < Number(process.argv[2]); i++) {
  const d = mkdtempSync(`${tmpdir()}/trial-`);
  const c = new NatsCluster(d, AUTHORIZATION, { hasStore: true });
  const t = Date.now(); let w = "ok";
  let hub: any;
  try {
    for (const s of [0, 1, 2] as const) await c.startServer(s);
    hub = new SessionHub(c);
    const nc = await hub.dial(1, "operator");
    for (;;) if (await nc.request("$JS.API.INFO", "", { timeout: 100 }).then((m: any) => m.string().includes('"error"') ? false : true, () => false)) break;
    await hub.start();
  } catch (e) { w = String((e as Error).message).slice(0, 160); }
  console.log(i, Date.now() - t, w); seen[w] = (seen[w] ?? 0) + 1;
  await hub?.close?.().catch?.(() => {}); await c.stop(); rmSync(d, { recursive: true, force: true });
}
console.log(process.argv[3], JSON.stringify(seen)); process.exit(0);
