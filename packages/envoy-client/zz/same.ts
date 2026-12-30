// bun same.ts <other native dir> <orders> <turns> <seed>: random orders in which the changed step differs from the old one
import { scatteredFrom } from "../test/native/random";
import { Order } from "./gen";
import { against, compare, json, record, type Step } from "./play";

const [dir = "", count = "200", turns = "80", first = "1"] = process.argv.slice(2);
const until = Date.now() + Number(process.env.SECONDS ?? 200) * 1000;
const base = (await import(`${process.env.OLD ?? "./old/src/native"}/session.ts`)) as Step;
const other = (await import(`${dir}/session.ts`)) as Step;
let played = 0;
let acts = 0;
let views = 0;
for (let n = 0; n < Number(count) && Date.now() < until; n += 1) {
  const seed = Number(first) + n;
  const order = new Order(base, seed, scatteredFrom(seed));
  while (order.inputs.length < Number(turns) && order.turn());
  const one = record(base, order.play.setup, order.inputs);
  if (one === undefined) continue;
  played += 1;
  const found = against(one, other);
  if (found.acts !== undefined) {
    acts += 1;
    if (acts <= 6) console.log(`ACTS seed ${seed}`, json(found.acts).slice(0, 900));
  } else if (found.view !== undefined) {
    views += 1;
    if (views <= 6) console.log(`VIEW seed ${seed}`, json(found.view).slice(0, 900));
  }
}
console.log(`played ${played}, acts differ in ${acts}, views differ in ${views}`);
void compare;
