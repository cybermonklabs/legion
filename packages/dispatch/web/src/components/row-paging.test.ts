import { expect, test } from "bun:test";

import { type PagingEvent, type PagingState, pagingStart, pagingStep } from "./row-paging";

interface Rules<State> {
  readonly name: string;
  readonly start: (cursor: string | undefined) => State;
  readonly step: (
    state: State,
    event: PagingEvent
  ) => {
    readonly state: State;
    readonly request: string | undefined;
  };
  readonly pressed?: (state: State) => string | undefined;
}

const reducer: Rules<PagingState> = {
  name: "useRowWindow's paging reducer",
  pressed: (state) => state.pressed,
  start: pagingStart,
  step: pagingStep,
};

interface Kept {
  readonly cursor: string | undefined;
  readonly drawn: boolean;
  readonly query: "idle" | "fetching" | "paused";
  readonly lastAutomatic: string | undefined;
  readonly refusedAfterRender: boolean;
  readonly inFlight: string | undefined;
}

const keptAtCc842b86: Rules<Kept> = {
  name: "cc842b86's window cursor and Activity's refusal latched after render",
  start: (cursor) => ({
    cursor,
    drawn: false,
    inFlight: undefined,
    lastAutomatic: undefined,
    query: "idle",
    refusedAfterRender: false,
  }),
  step: (state, event) => {
    let next = state;
    let request: string | undefined;
    let latch = false;
    switch (event.type) {
      case "drawn":
        next = { ...next, drawn: event.drawn };
        break;
      case "query":
        next = { ...next, query: event.query };
        break;
      case "cursor":
      case "live":
        next = { ...next, cursor: event.cursor };
        break;
      case "show-more":
      case "retry":
        next = { ...next, refusedAfterRender: false };
        if (next.cursor !== undefined && next.inFlight === undefined) {
          request = next.cursor;
          next = { ...next, inFlight: next.cursor };
        }
        break;
      case "settled":
        if (next.inFlight === undefined) break;
        next = { ...next, inFlight: undefined };
        latch = !event.ok;
        break;
    }
    if (
      request === undefined &&
      next.drawn &&
      next.cursor !== undefined &&
      next.inFlight === undefined &&
      !next.refusedAfterRender &&
      next.lastAutomatic !== next.cursor
    ) {
      request = next.cursor;
      next = { ...next, inFlight: next.cursor, lastAutomatic: next.cursor };
    }
    if (latch) next = { ...next, refusedAfterRender: true };
    return { request, state: next };
  },
};

type Invariant = "I1" | "I2" | "I3" | "I4" | "I5";

interface Violation {
  readonly invariant: Invariant;
  readonly at: number;
  readonly words: string;
}

function judge<State>(rules: Rules<State>, events: readonly PagingEvent[]): Violation | undefined {
  let state = rules.start(undefined);
  let cursor: string | undefined;
  let drawn = false;
  let query: "idle" | "fetching" | "paused" = "idle";
  let refused = false;
  let attempt = 0;
  let inFlight: string | undefined;
  let pressed: string | undefined;
  const asked = new Set<string>();
  const press = () => {
    if (refused) {
      refused = false;
      attempt += 1;
      pressed = cursor;
    } else if (cursor !== undefined) {
      pressed = cursor;
    }
  };
  for (const [at, event] of events.entries()) {
    switch (event.type) {
      case "drawn":
        drawn = event.drawn;
        break;
      case "query":
        query = event.query;
        break;
      case "cursor":
      case "live":
        if (event.cursor !== cursor) pressed = undefined;
        cursor = event.cursor;
        break;
      case "show-more":
      case "retry":
        press();
        break;
      case "settled":
        if (inFlight !== undefined) {
          inFlight = undefined;
          pressed = undefined;
          refused = !event.ok;
        }
        break;
    }
    const stepped = rules.step(state, event);
    state = stepped.state;
    const { request } = stepped;
    if (request !== undefined) {
      if (refused) {
        return {
          at,
          invariant: "I2",
          words: `asked for ${request} after a refusal, with no Retry`,
        };
      }
      if (query !== "idle" || inFlight !== undefined || (!drawn && pressed !== request)) {
        return {
          at,
          invariant: "I3",
          words: `asked for ${request} with the query ${query}, ${inFlight === undefined ? "nothing" : inFlight} in flight, the end ${drawn ? "drawn" : "not drawn"} and the press on ${pressed ?? "nothing"}`,
        };
      }
      if (request !== cursor || asked.has(`${attempt}:${request}`)) {
        return {
          at,
          invariant: "I1",
          words: `asked for ${request} again in attempt ${attempt} (cursor ${cursor ?? "none"})`,
        };
      }
      asked.add(`${attempt}:${request}`);
      inFlight = request;
      pressed = undefined;
    } else if (
      cursor !== undefined &&
      drawn &&
      query === "idle" &&
      !refused &&
      inFlight === undefined &&
      !asked.has(`${attempt}:${cursor}`)
    ) {
      return {
        at,
        invariant: "I5",
        words: `the end is drawn and idle, and ${cursor} was not asked for`,
      };
    }
    if (rules.pressed !== undefined && rules.pressed(state) !== pressed) {
      return {
        at,
        invariant: "I4",
        words: `the press is on ${rules.pressed(state) ?? "nothing"}, and the next request, a settle or a cursor change left it on ${pressed ?? "nothing"}`,
      };
    }
  }
  return undefined;
}

function seeded(seed: number): () => number {
  let value = seed >>> 0;
  return () => {
    value = (value + 0x6d2b79f5) >>> 0;
    let mixed = value;
    mixed = Math.imul(mixed ^ (mixed >>> 15), mixed | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

const CURSORS = [undefined, "1", "2", "3", "4", "5"] as const;

function sequence(seed: number, length: number): PagingEvent[] {
  const random = seeded(seed);
  const pick = <Item>(items: readonly Item[]): Item =>
    items[Math.floor(random() * items.length)] as Item;
  const events: PagingEvent[] = [];
  for (let index = 0; index < length; index += 1) {
    const roll = random();
    if (roll < 0.15) events.push({ drawn: random() < 0.7, type: "drawn" });
    else if (roll < 0.25) events.push({ type: "show-more" });
    else if (roll < 0.35) events.push({ type: "retry" });
    else if (roll < 0.55) events.push({ ok: random() < 0.5, type: "settled" });
    else if (roll < 0.7)
      events.push({ query: pick(["idle", "idle", "fetching", "paused"]), type: "query" });
    else if (roll < 0.85) events.push({ cursor: pick(CURSORS), type: "cursor" });
    else events.push({ cursor: pick(CURSORS), type: "live" });
  }
  return events;
}

function shortest<State>(
  rules: Rules<State>,
  events: readonly PagingEvent[],
  invariant: Invariant
): PagingEvent[] {
  let kept = [...events];
  for (let changed = true; changed; ) {
    changed = false;
    for (let index = kept.length - 1; index >= 0; index -= 1) {
      const without = [...kept.slice(0, index), ...kept.slice(index + 1)];
      if (judge(rules, without)?.invariant === invariant) {
        kept = without;
        changed = true;
      }
    }
  }
  return kept;
}

function shown(events: readonly PagingEvent[]): string {
  return events
    .map((event, at) => {
      const { type, ...rest } = event;
      const fields = Object.entries(rest).map(([name, value]) => `${name}=${String(value)}`);
      return `${at + 1}. ${type}${fields.length === 0 ? "" : ` ${fields.join(" ")}`}`;
    })
    .join("\n");
}

function firstCounterexample<State>(
  rules: Rules<State>,
  runs: number,
  length: number,
  only?: Invariant
):
  | { readonly events: PagingEvent[]; readonly violation: Violation; readonly seed: number }
  | undefined {
  for (let seed = 1; seed <= runs; seed += 1) {
    const events = sequence(seed, length);
    const violation = judge(rules, events);
    if (violation === undefined || (only !== undefined && violation.invariant !== only)) continue;
    const short = shortest(rules, events, violation.invariant);
    const again = judge(rules, short);
    if (again !== undefined) return { events: short, seed, violation: again };
  }
  return undefined;
}

test("useRowWindow's paging reducer keeps I1 to I5 after every step of 3,000 seeded sequences of 120 events", () => {
  const found = firstCounterexample(reducer, 3_000, 120);
  if (found !== undefined) {
    throw new Error(
      `${found.violation.invariant} broken at step ${found.violation.at + 1} (seed ${found.seed}): ${found.violation.words}\n${shown(found.events)}`
    );
  }
});

test("the model finds cc842b86's paging asking again after a failed Retry (I2), and prints the shortest case", () => {
  const found = firstCounterexample(keptAtCc842b86, 3_000, 120, "I2");
  expect(
    found,
    "the model found no I2 case in cc842b86's rules: the harness cannot fail"
  ).toBeDefined();
  if (found === undefined) return;
  console.log(
    `cc842b86, ${found.violation.invariant} at step ${found.violation.at + 1}: ${found.violation.words}\n${shown(found.events)}`
  );
  expect(found.violation.invariant).toBe("I2");
  expect(found.events.length).toBeLessThanOrEqual(8);
});

test("the review's case: after a failed Retry the reducer asks for nothing until the next Retry", () => {
  const events: PagingEvent[] = [
    { cursor: "1", type: "cursor" },
    { drawn: true, type: "drawn" },
    { ok: false, type: "settled" },
    { cursor: "3", type: "live" },
    { type: "retry" },
    { ok: false, type: "settled" },
    { drawn: true, type: "drawn" },
    { query: "idle", type: "query" },
  ];
  let state = pagingStart(undefined);
  const requests: string[] = [];
  for (const event of events) {
    const stepped = pagingStep(state, event);
    state = stepped.state;
    if (stepped.request !== undefined) requests.push(stepped.request);
  }
  expect(requests).toEqual(["1", "3"]);
  expect(judge(reducer, events)).toBeUndefined();
  expect(judge(keptAtCc842b86, events)?.invariant).toBe("I2");
});
