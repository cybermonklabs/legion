// Usage: bun commits.ts <react-commits.json> [fromMs] [toMs] [detail]
// Per side: each commit inside the window (ms from the release) with its time, component count,
// unmounted fibers and the most frequent component types (minified name and its props shape from
// the start of its source), and with `detail` the keys and id props of each rendered component.
import { readFileSync } from "node:fs";

const [path, fromArg, toArg, detail] = process.argv.slice(2);
type Commit = { at: number; unmounted: number; total: number; rendered: [number, string | null, Record<string, unknown>, number][] };
const record = JSON.parse(readFileSync(path, "utf8")) as {
  releasedAt: number;
  sides: { types: { name: string; source: string }[]; commits: Commit[] }[] | { error: string };
};
if (!Array.isArray(record.sides)) throw new Error(JSON.stringify(record.sides));
const from = Number(fromArg ?? "-100000");
const to = Number(toArg ?? "100000");
const shape = (source: string) => {
  const match = /^function\s*[\w$]*\s*\(([^)]*)\)/.exec(source) ?? /^\(?([^)=]*)\)?\s*=>/.exec(source);
  return (match?.[1] ?? source.slice(0, 50)).replace(/\s+/g, "").slice(0, 70);
};
for (const [index, side] of record.sides.entries()) {
  console.log(`-- ${index === 0 ? "candidate" : "base"}: ${side.commits.length} commits, ${side.types.length} types`);
  for (const commit of side.commits) {
    const at = commit.at - record.releasedAt;
    if (at < from || at > to) continue;
    const counts = new Map<number, number>();
    for (const [type] of commit.rendered) counts.set(type, (counts.get(type) ?? 0) + 1);
    const tops = [...counts.entries()]
      .sort((a, b) => b[1] - a[1])
      .slice(0, 12)
      .map(([type, count]) => `${side.types[type].name}(${shape(side.types[type].source)})x${count}`)
      .join(" ");
    console.log(`  @${at} rendered ${commit.total} unmounted ${commit.unmounted}: ${tops}`);
    if (detail !== undefined)
      for (const [type, key, props, mounted] of commit.rendered)
        if (key !== null || Object.keys(props).length > 0)
          console.log(`      ${side.types[type].name}(${shape(side.types[type].source)}) key=${key} ${JSON.stringify(props)}${mounted ? " mounted" : ""}`);
  }
}
