import { expect, test } from "bun:test";

import {
  type PagingEvent,
  type PagingQuery,
  type PagingState,
  pagingStart,
  pagingStep,
} from "./row-paging";

interface Rules<State> {
  readonly name: string;
  readonly start: (cursor: string | undefined, of?: string) => State;
  readonly step: (
    state: State,
    event: PagingEvent
  ) => { readonly state: State; readonly request: string | undefined };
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
    refusedAfterRender: false,
  }),
  step: (state, event) => {
    let next = state;
    let request: string | undefined;
    let latch = false;
    switch (event.type) {
      case "observed":
        next = { ...next, cursor: event.cursor, drawn: event.drawn };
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
        latch = event.outcome === "failed";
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

type Shown = "more" | "loading" | "failed" | "end";

class Spec {
  of: string | undefined;
  cursor: string | undefined;
  drawn = false;
  query: PagingQuery = "idle";
  refused = false;
  attempt = 0;
  inFlight: string | undefined;
  inFlightByPress = false;
  pressed: string | undefined;
  waiting = false;
  readonly asked = new Set<string>();

  shown(): Shown {
    if (this.inFlight !== undefined) return "loading";
    if (this.refused) return "failed";
    return this.cursor === undefined ? "end" : "more";
  }

  offers(event: PagingEvent): boolean {
    switch (event.type) {
      case "observed":
        return true;
      case "show-more":
        return this.shown() === "more";
      case "retry":
        return this.shown() === "failed";
      case "settled":
        return this.inFlight !== undefined && event.cursor === this.inFlight;
    }
  }

  apply(event: PagingEvent): void {
    switch (event.type) {
      case "observed":
        if (event.of !== this.of) {
          this.of = event.of;
          this.asked.clear();
          this.pressed = undefined;
          this.refused = false;
          this.inFlight = undefined;
          this.inFlightByPress = false;
        } else if (event.cursor !== this.cursor) {
          this.pressed = undefined;
        }
        this.cursor = event.cursor;
        this.drawn = event.drawn;
        this.query = event.query;
        this.waiting = false;
        break;
      case "show-more":
        this.pressed = this.cursor;
        break;
      case "retry":
        this.refused = false;
        this.attempt += 1;
        this.pressed = this.cursor;
        break;
      case "settled":
        this.inFlight = undefined;
        if (event.outcome === "skipped") {
          this.asked.delete(`${this.attempt}:${event.cursor}`);
          this.pressed = this.inFlightByPress ? event.cursor : undefined;
          this.waiting = true;
        } else {
          this.pressed = undefined;
          this.refused = event.outcome === "failed";
        }
        this.inFlightByPress = false;
        break;
    }
  }

  wants(): boolean {
    return (
      this.cursor !== undefined &&
      (this.drawn || this.pressed === this.cursor) &&
      this.query === "idle" &&
      !this.refused &&
      !this.waiting &&
      this.inFlight === undefined &&
      !this.asked.has(`${this.attempt}:${this.cursor}`)
    );
  }
}

type Invariant = "I1" | "I2" | "I3" | "I4" | "I5";

interface Violation {
  readonly invariant: Invariant;
  readonly at: number;
  readonly words: string;
}

type Verdict = Violation | "invalid" | undefined;

function judge<State>(rules: Rules<State>, events: readonly PagingEvent[]): Verdict {
  let state = rules.start(undefined);
  const spec = new Spec();
  for (const [at, event] of events.entries()) {
    if (!spec.offers(event)) return "invalid";
    spec.apply(event);
    const stepped = rules.step(state, event);
    state = stepped.state;
    const { request } = stepped;
    if (request !== undefined) {
      if (spec.refused) {
        return {
          at,
          invariant: "I2",
          words: `asked for ${request} after a refusal, with no Retry`,
        };
      }
      if (
        spec.query !== "idle" ||
        spec.inFlight !== undefined ||
        spec.waiting ||
        (!spec.drawn && spec.pressed !== request)
      ) {
        return {
          at,
          invariant: "I3",
          words: `asked for ${request} with the query ${spec.query}, ${spec.inFlight ?? "nothing"} in flight, the end ${spec.drawn ? "drawn" : "not drawn"} and the press on ${spec.pressed ?? "nothing"}`,
        };
      }
      if (request !== spec.cursor || spec.asked.has(`${spec.attempt}:${request}`)) {
        return {
          at,
          invariant: "I1",
          words: `asked for ${request} again in attempt ${spec.attempt} (cursor ${spec.cursor ?? "none"})`,
        };
      }
      spec.asked.add(`${spec.attempt}:${request}`);
      spec.inFlight = request;
      spec.inFlightByPress = spec.pressed === request;
      spec.pressed = undefined;
    } else if (spec.wants()) {
      return {
        at,
        invariant: "I5",
        words: `the end is drawn and idle, and ${spec.cursor} was not asked for`,
      };
    }
    if (rules.pressed !== undefined && rules.pressed(state) !== spec.pressed) {
      return {
        at,
        invariant: "I4",
        words: `the press is on ${rules.pressed(state) ?? "nothing"}, where the next request, a settle or a cursor change left it on ${spec.pressed ?? "nothing"}`,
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
const LISTS = [undefined, "A", "B"] as const;
const QUERIES: readonly PagingQuery[] = ["idle", "idle", "fetching", "paused"];

function sequence<State>(rules: Rules<State>, seed: number, length: number): PagingEvent[] {
  const random = seeded(seed);
  const pick = <Item>(items: readonly Item[]): Item =>
    items[Math.floor(random() * items.length)] as Item;
  const events: PagingEvent[] = [];
  let state = rules.start(undefined);
  const spec = new Spec();
  while (events.length < length) {
    const offered: PagingEvent[] = [
      {
        cursor: random() < 0.6 ? spec.cursor : pick(CURSORS),
        drawn: random() < 0.6,
        of: random() < 0.85 ? spec.of : pick(LISTS),
        query: pick(QUERIES),
        type: "observed",
      },
    ];
    if (spec.shown() === "more") offered.push({ type: "show-more" });
    if (spec.shown() === "failed") offered.push({ type: "retry" });
    if (spec.inFlight !== undefined) {
      offered.push({
        cursor: spec.inFlight,
        outcome: pick(["landed", "failed", "skipped"] as const),
        type: "settled",
      });
    }
    const event = pick(offered);
    events.push(event);
    spec.apply(event);
    const stepped = rules.step(state, event);
    state = stepped.state;
    if (stepped.request !== undefined) {
      spec.asked.add(`${spec.attempt}:${stepped.request}`);
      spec.inFlight = stepped.request;
      spec.inFlightByPress = spec.pressed === stepped.request;
      spec.pressed = undefined;
    }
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
      const verdict = judge(rules, without);
      if (typeof verdict === "object" && verdict.invariant === invariant) {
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
    const events = sequence(rules, seed, length);
    const verdict = judge(rules, events);
    if (typeof verdict !== "object") continue;
    if (only !== undefined && verdict.invariant !== only) continue;
    const short = shortest(rules, events, verdict.invariant);
    const again = judge(rules, short);
    if (typeof again === "object") return { events: short, seed, violation: again };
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

test("the model offers only the controls the list draws: no press while loading or at the end, and settles only the request in flight", () => {
  let events = 0;
  for (let seed = 1; seed <= 300; seed += 1) {
    const generated = sequence(reducer, seed, 120);
    events += generated.length;
    expect(
      judge(reducer, generated),
      `seed ${seed} offered an event the list cannot draw`
    ).not.toBe("invalid");
  }
  expect(events).toBe(36_000);
  expect(judge(reducer, [{ type: "retry" }])).toBe("invalid");
  expect(
    judge(reducer, [
      { cursor: "1", drawn: false, of: "A", query: "idle", type: "observed" },
      { type: "retry" },
    ])
  ).toBe("invalid");
});

test("the model finds cc842b86's paging asking again after a refused page (I2), and prints the shortest case", () => {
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
    { cursor: "1", drawn: true, of: "A", query: "idle", type: "observed" },
    { cursor: "1", outcome: "failed", type: "settled" },
    { cursor: "3", drawn: true, of: "A", query: "idle", type: "observed" },
    { type: "retry" },
    { cursor: "3", outcome: "failed", type: "settled" },
    { cursor: "3", drawn: true, of: "A", query: "idle", type: "observed" },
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
  const legacy = judge(keptAtCc842b86, events);
  expect(typeof legacy === "object" ? legacy.invariant : legacy).toBe("I2");
});

test("a load the live check skipped leaves its cursor askable at the next observation, where cc842b86 counted it as landed", () => {
  const events: PagingEvent[] = [
    { cursor: "1", drawn: true, of: "A", query: "idle", type: "observed" },
    { cursor: "1", outcome: "skipped", type: "settled" },
    { cursor: "3", drawn: false, of: "A", query: "idle", type: "observed" },
    { cursor: "1", drawn: true, of: "A", query: "idle", type: "observed" },
  ];
  let state = pagingStart(undefined);
  const requests: string[] = [];
  for (const event of events) {
    const stepped = pagingStep(state, event);
    state = stepped.state;
    if (stepped.request !== undefined) requests.push(stepped.request);
  }
  expect(requests).toEqual(["1", "1"]);
  expect(judge(reducer, events)).toBeUndefined();
  const legacy = judge(keptAtCc842b86, events);
  expect(typeof legacy === "object" ? legacy.invariant : legacy).toBe("I5");
});

function requestsOf(events: readonly PagingEvent[]): string[] {
  let state = pagingStart(undefined, "A");
  const requests: string[] = [];
  for (const event of events) {
    const stepped = pagingStep(state, event);
    state = stepped.state;
    if (stepped.request !== undefined) requests.push(stepped.request);
  }
  return requests;
}

test("the review's case: a changed filter leaves the same window, and its next page is read for the new list", () => {
  const events: PagingEvent[] = [
    { cursor: "50", drawn: true, of: "A", query: "idle", type: "observed" },
    { cursor: "50", outcome: "landed", type: "settled" },
    { cursor: "100", drawn: false, of: "A", query: "idle", type: "observed" },
    { cursor: "50", drawn: true, of: "B", query: "idle", type: "observed" },
  ];
  expect(requestsOf(events)).toEqual(["50", "50"]);
  expect(judge(reducer, events)).toBeUndefined();
});

test("the review's case: Load more on a changed filter is not taken for the old list's request", () => {
  const events: PagingEvent[] = [
    { cursor: "50", drawn: true, of: "A", query: "idle", type: "observed" },
    { cursor: "50", outcome: "landed", type: "settled" },
    { cursor: "50", drawn: false, of: "B", query: "idle", type: "observed" },
    { type: "show-more" },
  ];
  expect(requestsOf(events)).toEqual(["50", "50"]);
});

test("a page that lands for the list the window has left is not taken for the new list", () => {
  const events: PagingEvent[] = [
    { cursor: "50", drawn: true, of: "A", query: "idle", type: "observed" },
    { cursor: "50", drawn: true, of: "B", query: "idle", type: "observed" },
    { cursor: "50", outcome: "landed", type: "settled" },
    { cursor: "50", drawn: true, of: "B", query: "idle", type: "observed" },
  ];
  expect(requestsOf(events)).toEqual(["50", "50"]);
});
