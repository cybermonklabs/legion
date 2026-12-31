import { readFileSync as r, writeFileSync as w } from "fs";
const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
for (const b of JSON.parse(r("extra/own.json", "utf8"))) {
  const was = {};
  for (const [p, a, z] of b.edits) { const s = r(p, "utf8"); was[p] ??= s; w(p, s.replace(a, () => z)); }
  const q = Bun.spawnSync(["bun", "test", "./src/__tests__/" + b.file, "--timeout", "120000", "-t", esc(b.test)], { env: { ...process.env, NO_COLOR: "1" } });
  for (const p in was) w(p, was[p]);
  const o = q.stdout.toString() + q.stderr.toString(), n = (k) => +(o.match(new RegExp("^ *(\\d+) " + k + "$", "m"))?.[1] ?? -1);
  console.log("OWN", JSON.stringify({ from: b.from, file: b.file, test: b.test.slice(0, 120), now: [n("pass"), n("fail")], error: (o.match(/(\w*[eE]rror): .*/)?.[0] ?? "").slice(0, 160) }));
}
