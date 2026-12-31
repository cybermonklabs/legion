import { AHEAD_CONTROLS } from "./mailbox-order-ahead";
import { CONTROLS } from "./mailbox-order-broken";
import { END_CONTROLS } from "./mailbox-order-ends";
import { type Event, ONWARD } from "./mailbox-order-events";
import { KNOWN_FAULTS, type KnownFault } from "./mailbox-order-faults";
import { HIDDEN_PLACE_CONTROLS } from "./mailbox-order-hidden";
import { JOINED_CONTROLS, JOINED_RUNS } from "./mailbox-order-joined";
import { KNOWN_ORDERS } from "./mailbox-order-known";
import { LATE_CONTROLS } from "./mailbox-order-late";
import { LEFT_CONTROLS } from "./mailbox-order-left";
import { DECIDED_ORDERS, RUNS } from "./mailbox-order-runs";
import { type Draw, findMailbox, played, reduced, statementOf } from "./mailbox-order-search";
import { STATEMENTS, type Statement } from "./mailbox-order-statements";

const SHORTENED_MAX = 40;

interface Group {
  readonly seed: number;
  readonly fault: string;
  readonly order: readonly Event[];
  count: number;
}

function isStatement(name: string): name is Statement {
  return Object.hasOwn(STATEMENTS, name);
}

function isOf({ statements, marks, without }: KnownFault, { fault, order }: Group): boolean {
  const has = (event: Event): boolean => order.includes(event);
  return (
    statements.some((one) => statementOf(STATEMENTS[one]) === statementOf(fault)) &&
    marks.every((group) => group.some(has)) &&
    !without.some(has)
  );
}

function shows(name: string, expected: string, faults: readonly string[] | undefined): void {
  const isRight =
    faults !== undefined &&
    (expected === "" ? faults.length === 0 : faults.map(statementOf).includes(expected));
  const verdict = isRight ? "as expected" : "OTHERWISE";
  console.log(`${verdict} | ${name} | expected: ${expected || "no fault"}`);
  for (const fault of faults ?? ["the order cannot happen"]) console.log(`    ${fault}`);
}

function plays(): void {
  for (const { name, statement, order } of [...KNOWN_ORDERS, ...DECIDED_ORDERS])
    shows(`red before the repair | ${name}`, statementOf(STATEMENTS[statement]), played(order));
  for (const { name, order } of [...RUNS, ...JOINED_RUNS])
    shows(`run | ${name}`, "", played(order));
  for (const [name, { order, ...trial }] of Object.entries(CONTROLS)) {
    const code = isStatement(name) ? statementOf(STATEMENTS[name]) : name;
    shows(`broken client | ${name}`, code, played(order, trial));
    shows(`the library in the same order | ${name}`, "", played(order) ?? []);
  }
  for (const { name, statement, order, ...trial } of [
    ...HIDDEN_PLACE_CONTROLS,
    ...LATE_CONTROLS,
    ...LEFT_CONTROLS,
    ...AHEAD_CONTROLS,
    ...END_CONTROLS,
    ...JOINED_CONTROLS,
  ]) {
    shows(`broken client | ${name}`, statementOf(STATEMENTS[statement]), played(order, trial));
    shows(`the library in the same order | ${name}`, "", played(order) ?? []);
  }
}

function searches(draw: Draw, skips: ReadonlySet<Statement>): void {
  const found = new Map<string, number>();
  const groups = new Map<string, Group>();
  for (const { seed, fault, order } of findMailbox(draw, { skips })) {
    const code = statementOf(fault);
    const count = (found.get(code) ?? 0) + 1;
    found.set(code, count);
    if (count > SHORTENED_MAX) continue;
    const short = reduced(order, fault, { skips });
    const trouble = [...new Set(short.filter((event) => !ONWARD.includes(event)))].sort();
    const key = [code, ...trouble].join(" | ");
    const group = groups.get(key);
    if (group === undefined) groups.set(key, { seed, fault, order: short, count: 1 });
    else group.count += 1;
  }
  console.log(`seeds ${draw.seed} to ${draw.seed + draw.count - 1}, ${draw.steps} events each`);
  for (const [code, count] of found) console.log(`${code}: ${count} orders`);
  for (const [key, { seed, fault, order, count }] of groups) {
    console.log(`\n${key}\n    ${count} times, first at seed ${seed}: ${fault}`);
    for (const event of order) console.log(`        ${event}`);
  }
  for (const known of KNOWN_FAULTS) {
    const first = [...groups.values()].find((group) => isOf(known, group));
    console.log(`${known.name}: ${first === undefined ? "not found" : `seed ${first.seed}`}`);
  }
}

const [seed, count, steps, ...skipped] = process.argv.slice(2);
if (seed === undefined) plays();
else {
  const draw = { seed: Number(seed), count: Number(count), steps: Number(steps) };
  const unknown = skipped.filter((name) => !isStatement(name));
  if (!Object.values(draw).every(Number.isInteger) || unknown.length > 0)
    throw new Error(`usage: [<seed> <count> <steps> [${Object.keys(STATEMENTS).join(" | ")}]...]`);
  searches(draw, new Set(skipped.filter(isStatement)));
}
