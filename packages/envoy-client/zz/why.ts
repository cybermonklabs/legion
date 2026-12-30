// bun zz/why.ts <other native dir> <seed,...>: the last inputs before a changed step differs
import { scatteredFrom } from "../test/native/random";
import { Order } from "./gen";
import { against, json, record, type Step } from "./play";
const base = (await import("./old/src/native/session.ts")) as Step;
const other = (await import(`${process.argv[2]}/session.ts`)) as Step;
for (const seed of (process.argv[3] ?? "").split(",").map(Number)) {
  const order = new Order(base, seed, scatteredFrom(seed));
  while (order.inputs.length < Number(process.env.TURNS ?? 80) && order.turn());
  const one = record(base, order.play.setup, order.inputs);
  if (one === undefined) continue;
  const { acts, view } = against(one, other);
  const at = (acts ?? view)?.index;
  console.log(seed, acts === undefined ? "no act differs" : "ACTS", at === undefined ? "" : json(acts ?? view).slice(0, 600));
  if (at === undefined) continue;
  for (let n = Math.max(0, at - 3); n <= at; n += 1) console.log("  ", n, json(one.events[n]).slice(0, 500), "=>", one.facts[n]?.slice(0, 500));
}
