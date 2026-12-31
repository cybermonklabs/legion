import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { jetstreamManager } from "@nats-io/jetstream";
import { connect } from "@nats-io/transport-node";
import { NatsCluster as New } from "./nats-cluster";
import { NatsCluster as Old } from "./zz-old-cluster";
const n = Number(process.argv[2]);
for (const [name, Kind] of [["old", Old], ["new", New]] as const) {
  const errors: Record<string, number> = {}; const ms: number[] = [];
  for (let i = 0; i < n; i++) {
    const d = mkdtempSync(`${tmpdir()}/trial-`);
    const c = new Kind(d, "", { hasStore: true });
    const t = Date.now();
    try {
      await c.start(); ms.push(Date.now() - t);
      const nc = await connect({ servers: c.url(1) });
      try { const m = await jetstreamManager(nc, { timeout: 5000 }); await m.streams.add({ name: "T", subjects: ["t"], num_replicas: 3 }); errors.ok = (errors.ok ?? 0) + 1; }
      finally { await nc.close(); }
    } catch (e) { const k = String((e as Error).message).slice(0, 90); errors[k] = (errors[k] ?? 0) + 1; }
    console.log(name, i, Date.now() - t, JSON.stringify(errors)); await c.stop(); rmSync(d, { recursive: true, force: true });
  }
  ms.sort((a, b) => a - b);
  console.log(name, JSON.stringify(errors), "start ms: least", ms[0], "middle", ms[ms.length >> 1], "most", ms.at(-1));
}
