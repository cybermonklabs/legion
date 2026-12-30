// bun diff.ts <shard> <shards> <orders> <turns> <seed> <out.jsonl> [n,n,...]: the first random order in which each listed change differs from the step
import { appendFileSync, cpSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { scatteredFrom } from "../test/native/random";
import { Order } from "./gen";
import { mutants, mutated } from "./mutants";
import { against, compare, type Input, json, type Record, record, type Setup, type Step } from "./play";

const PACKAGE = new URL("./old", import.meta.url).pathname;
const [shard = 0, shards = 1, count = 200, turns = 80, first = 1] = process.argv
  .slice(2, 7)
  .map(Number);
const out = process.argv[7] ?? "/dev/stdout";
const only = process.argv[8]?.split(",").map(Number);
const until = Date.now() + Number(process.env.SECONDS ?? 200) * 1000;

export async function load(dir: string): Promise<Step> {
  return (await import(`${PACKAGE}/${dir}/session.ts`)) as Step;
}

function shrink(base: Step, mutant: Step, setup: Setup, all: readonly Input[]): readonly Input[] {
  const differs = (inputs: readonly Input[]) => compare(base, mutant, setup, inputs);
  const isView = differs(all).acts === undefined;
  const still = (inputs: readonly Input[]): number | undefined => {
    const { acts, view } = differs(inputs);
    return isView ? view?.index : acts?.index;
  };
  let inputs = all.slice(0, (still(all) ?? all.length) + 1);
  for (let size = Math.max(1, inputs.length >> 1); ; size = Math.max(1, size >> 1)) {
    let isLess = false;
    for (let at = inputs.length - size; at >= 0; at -= size) {
      const cut = inputs.slice(at, at + size).reduce((sum, { dt }) => sum + dt, 0);
      for (const isTimeKept of [false, true]) {
        const less = inputs.filter((_input, n) => n < at || n >= at + size);
        const next = less[at];
        if (isTimeKept) {
          if (cut === 0 || next === undefined) continue;
          less[at] = { ...next, dt: next.dt + cut };
        }
        const end = still(less);
        if (end === undefined) continue;
        inputs = less.slice(0, end + 1);
        isLess = true;
        break;
      }
    }
    if (size === 1 && !isLess) break;
  }
  for (const [at] of inputs.entries())
    for (const change of [{ jump: undefined }, { hold: undefined }, { dt: 0 }, { dt: 1000 }, { dt: 5000 }]) {
      const old = inputs[at];
      if (old === undefined || (change.dt !== undefined && old.dt <= change.dt)) continue;
      if ("jump" in change && !old.jump) continue;
      if ("hold" in change && !old.hold) continue;
      const next = inputs.map((one, n) => (n === at ? { ...one, ...change } : one));
      if (still(next) === inputs.length - 1) {
        inputs = next;
        break;
      }
    }
  return inputs;
}

const { found } = mutants(PACKAGE);
const base = await load("src/native");
const orders: Record[] = [];
const began = Date.now();
for (let n = 0; n < count; n += 1) {
  const seed = first + n;
  const order = new Order(base, seed, scatteredFrom(seed));
  while (order.inputs.length < turns && order.turn());
  const one = record(base, order.play.setup, order.inputs);
  if (one !== undefined) orders.push(one);
  else console.log(`SPINS ${seed}`);
}
console.log(`made ${orders.length} orders in ${Date.now() - began} ms`);
const done = new Set(
  existsSync(out) && out !== "/dev/stdout"
    ? readFileSync(out, "utf8")
        .split("\n")
        .filter(Boolean)
        .map((line) => (JSON.parse(line) as { n: number; what: string }))
        .filter(({ what }) => what !== "none")
        .map(({ n }) => n)
    : []
);
for (const m of found.filter(({ n }) => n % shards === shard)) {
  if (only !== undefined ? !only.includes(m.n) : done.has(m.n)) continue;
  if (Date.now() > until) {
    console.log("OUT OF TIME at", m.n);
    break;
  }
  const dir = `src/mut${m.n}`;
  if (!existsSync(`${PACKAGE}/${dir}`)) cpSync(`${PACKAGE}/src/native`, `${PACKAGE}/${dir}`, { recursive: true });
  const name = m.file.replace("src/native", dir);
  writeFileSync(`${PACKAGE}/${name}`, mutated(readFileSync(`${PACKAGE}/${m.file}`, "utf8"), m));
  const head = { n: m.n, at: `${m.file.replace("src/native/", "")}:${m.line}`, change: m.what };
  let mutant: Step;
  try {
    mutant = await load(dir);
  } catch (error) {
    appendFileSync(out, `${json({ ...head, what: "does not load", error: String(error) })}\n`);
    continue;
  }
  let hits = 0;
  let views = 0;
  let best: { setup: Setup; inputs: readonly Input[] } | undefined;
  let seen: { setup: Setup; inputs: readonly Input[] } | undefined;
  for (const order of orders) {
    const { acts, view } = against(order, mutant);
    if (acts !== undefined) {
      hits += 1;
      if (best === undefined || acts.index < best.inputs.length)
        best = { setup: order.setup, inputs: order.inputs.slice(0, acts.index + 1) };
      if (hits >= 3) break;
    } else if (view !== undefined) {
      views += 1;
      if (seen === undefined || view.index < seen.inputs.length)
        seen = { setup: order.setup, inputs: order.inputs.slice(0, view.index + 1) };
    }
    if (Date.now() > until) break;
  }
  const one = best ?? seen;
  if (one === undefined) {
    appendFileSync(out, `${json({ ...head, what: "none", played: orders.length })}\n`);
    continue;
  }
  const inputs = shrink(base, mutant, one.setup, one.inputs);
  const { acts, view } = compare(base, mutant, one.setup, inputs);
  appendFileSync(
    out,
    `${json({ ...head, what: (acts ?? view)?.what, hits, views, setup: one.setup, inputs, difference: acts ?? view })}\n`
  );
}
console.log("done");
