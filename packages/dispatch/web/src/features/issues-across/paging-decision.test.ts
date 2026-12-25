import { expect, test } from "bun:test";

import {
  INITIAL_PAGING,
  type ListQueryStatus,
  type PagingEvent,
  type PagingState,
  pagingStep,
} from "./paging-decision";

type Offset = number | undefined;

type Action =
  | { kind: "end drawn"; drawn: boolean }
  | { kind: "show more" }
  | { kind: "retry" }
  | { kind: "reread starts" }
  | { kind: "reread settles"; next: Offset }
  | { kind: "page settles"; ok: boolean; next: Offset }
  | { kind: "offline" }
  | { kind: "online" }
  | { kind: "live edit"; next: Offset };

interface Machine<S> {
  readonly initial: S;
  step(state: S, event: PagingEvent): { state: S; request: Offset; pressed: Offset };
}

const reducer: Machine<PagingState> = {
  initial: INITIAL_PAGING,
  step(state, event) {
    const { state: next, request } = pagingStep(state, event);
    return { state: next, request, pressed: next.pressed };
  },
};

interface OldState {
  nextOffset: Offset;
  endDrawn: boolean;
  query: ListQueryStatus;
  requested: Offset;
  pressedFor: Offset;
}

// The paging rule of 8db55e2a, written out as a step function so the same generator can run it.
const rule8db55e2a: Machine<OldState> = {
  initial: {
    nextOffset: undefined,
    endDrawn: false,
    query: "idle",
    requested: undefined,
    pressedFor: undefined,
  },
  step(state, event) {
    const s = { ...state };
    let request: Offset;
    const send = () => {
      s.requested = s.nextOffset;
      s.pressedFor = undefined;
      request = s.nextOffset;
      s.query = "fetching";
    };
    if (event.type === "show more" || event.type === "retry") {
      if (s.query !== "idle") s.pressedFor = s.nextOffset;
      else if (s.nextOffset !== undefined) send();
    } else if (event.type === "end drawn") s.endDrawn = event.drawn;
    else if (event.type === "query") s.query = event.status;
    else if (event.type === "next offset") s.nextOffset = event.offset;
    if (request === undefined && s.nextOffset !== undefined && s.query === "idle") {
      if (s.pressedFor === s.nextOffset) send();
      else if (s.endDrawn && s.requested !== s.nextOffset) send();
    }
    return { state: s, request, pressed: s.pressedFor };
  },
};

const OFFSETS: readonly Offset[] = [undefined, 100, 200, 300];

function random(seed: number) {
  let state = seed;
  return (span: number) => {
    state = (state * 1103515245 + 12345) % 2147483648;
    return Math.floor((state / 2147483648) * span);
  };
}

const WEIGHTS: readonly [Action["kind"], number][] = [
  ["end drawn", 4],
  ["show more", 2],
  ["retry", 2],
  ["reread starts", 1],
  ["reread settles", 2],
  ["page settles", 4],
  ["offline", 1],
  ["online", 2],
  ["live edit", 2],
];
const TOTAL_WEIGHT = WEIGHTS.reduce((sum, [, weight]) => sum + weight, 0);

function generate(seed: number, length: number): Action[] {
  const next = random(seed);
  const offset = () => OFFSETS[next(OFFSETS.length)];
  return Array.from({ length }, (): Action => {
    let roll = next(TOTAL_WEIGHT);
    const kind = WEIGHTS.find(([, weight]) => (roll -= weight) < 0)?.[0] ?? "end drawn";
    switch (kind) {
      case "end drawn":
        return { kind, drawn: next(3) !== 0 };
      case "reread settles":
      case "live edit":
        return { kind, next: offset() };
      case "page settles":
        return { kind, ok: next(3) !== 0, next: offset() };
      default:
        return { kind };
    }
  });
}

interface Violation {
  readonly step: number;
  readonly invariant: string;
  readonly detail: string;
}

interface Run {
  readonly violation: Violation | undefined;
  readonly applied: Map<string, number>;
  readonly requests: number;
}

function run<S>(machine: Machine<S>, actions: readonly Action[], checkPress = true): Run {
  let state = machine.initial;
  const env = {
    nextOffset: undefined as Offset,
    endDrawn: false,
    online: true,
    reread: false,
    inFlight: undefined as Offset,
  };
  const status = (): ListQueryStatus =>
    env.reread || env.inFlight !== undefined ? (env.online ? "fetching" : "paused") : "idle";
  const requestedSinceChange = new Set<number>();
  const failed = new Set<number>();
  let pressed: Offset;
  let violation: Violation | undefined;
  let step = 0;
  let requests = 0;
  const applied = new Map<string, number>();
  const took = (kind: string) => applied.set(kind, (applied.get(kind) ?? 0) + 1);
  const fail = (invariant: string, detail: string) => {
    violation ??= { step, invariant, detail };
  };
  const feed = (event: PagingEvent) => {
    const before = status();
    const result = machine.step(state, event);
    state = result.state;
    if (event.type === "settled" || event.type === "next offset") pressed = undefined;
    const offset = result.request;
    if (offset !== undefined) {
      if (env.inFlight !== undefined)
        fail("I1", `request ${offset} while ${env.inFlight} is in flight`);
      if (requestedSinceChange.has(offset))
        fail("I1", `second request for ${offset} in one attempt`);
      if (failed.has(offset)) fail("I2", `request for failed ${offset} before Retry`);
      if (before !== "idle") fail("I3", `request ${offset} while the list query is ${before}`);
      if (!env.endDrawn && pressed !== offset)
        fail("I3", `request ${offset} with the end not drawn and no press for it`);
      requests++;
      requestedSinceChange.add(offset);
      env.inFlight = offset;
      pressed = undefined;
      const now = status();
      if (now !== "fetching") state = machine.step(state, { type: "query", status: now }).state;
    }
    if (checkPress && result.pressed !== pressed) {
      fail(
        "I4",
        `the machine holds a press for ${String(result.pressed)}, the model ${String(pressed)}`
      );
    }
  };
  for (const action of actions) {
    switch (action.kind) {
      case "end drawn":
        took(action.kind);
        env.endDrawn = action.drawn;
        feed({ type: "end drawn", drawn: action.drawn });
        break;
      case "show more":
        if (env.nextOffset === undefined || failed.has(env.nextOffset)) break;
        took(action.kind);
        pressed = env.nextOffset;
        feed({ type: "show more" });
        break;
      case "retry": {
        const offset = env.nextOffset;
        if (offset === undefined || !failed.has(offset)) break;
        took(action.kind);
        requestedSinceChange.delete(offset);
        pressed = offset;
        failed.clear();
        feed({ type: "retry" });
        break;
      }
      case "reread starts":
        took(action.kind);
        env.reread = true;
        feed({ type: "query", status: status() });
        break;
      case "reread settles":
        if (!env.reread || !env.online) break;
        took(action.kind);
        env.reread = false;
        if (action.next !== env.nextOffset) {
          env.nextOffset = action.next;
          requestedSinceChange.clear();
          feed({ type: "next offset", offset: action.next });
        }
        feed({ type: "query", status: status() });
        break;
      case "page settles": {
        const offset = env.inFlight;
        if (offset === undefined || !env.online) break;
        took(action.ok ? "page lands" : "page fails");
        env.inFlight = undefined;
        if (!action.ok) failed.add(offset);
        feed({ type: "settled", offset, ok: action.ok });
        const landed = action.next === offset ? undefined : action.next;
        if (action.ok && landed !== env.nextOffset) {
          env.nextOffset = landed;
          requestedSinceChange.clear();
          feed({ type: "next offset", offset: landed });
        }
        feed({ type: "query", status: status() });
        break;
      }
      case "offline":
      case "online":
        took(action.kind);
        env.online = action.kind === "online";
        feed({ type: "query", status: status() });
        break;
      case "live edit":
        if (action.next !== env.nextOffset) {
          took(action.kind);
          env.nextOffset = action.next;
          requestedSinceChange.clear();
          feed({ type: "next offset", offset: action.next });
        }
        break;
    }
    if (
      status() === "idle" &&
      env.nextOffset !== undefined &&
      env.endDrawn &&
      !failed.has(env.nextOffset) &&
      !requestedSinceChange.has(env.nextOffset)
    ) {
      fail("I5", `idle with the end drawn and offset ${env.nextOffset} never requested`);
    }
    if (violation !== undefined) return { violation, applied, requests };
    step++;
  }
  return { violation, applied, requests };
}

function shrink<S>(machine: Machine<S>, actions: Action[], checkPress = true): Action[] {
  const failing = run(machine, actions, checkPress).violation;
  if (failing === undefined) return actions;
  let current = actions.slice(0, failing.step + 1);
  let changed = true;
  while (changed) {
    changed = false;
    for (let index = 0; index < current.length; index++) {
      const candidate = [...current.slice(0, index), ...current.slice(index + 1)];
      if (run(machine, candidate, checkPress).violation !== undefined) {
        current = candidate;
        changed = true;
        break;
      }
    }
  }
  return current;
}

const SEEDS = Array.from({ length: 12 }, (_, index) => index * 7919 + 13);
const STEPS = 400;

test("the paging reducer keeps I1 to I5 over seeded random event sequences", () => {
  const applied = new Map<string, number>();
  let requests = 0;
  for (const seed of SEEDS) {
    const actions = generate(seed, STEPS);
    const result = run(reducer, actions);
    requests += result.requests;
    for (const [kind, count] of result.applied) applied.set(kind, (applied.get(kind) ?? 0) + count);
    if (result.violation !== undefined) {
      const shortest = shrink(reducer, actions);
      throw new Error(
        `seed ${seed} breaks ${result.violation.invariant} (${result.violation.detail}); shortest: ${JSON.stringify(shortest)}`
      );
    }
  }
  console.log(
    `paging model: ${SEEDS.length * STEPS} generated steps over ${SEEDS.length} seeds, ${requests} page requests; steps taken: ${JSON.stringify(Object.fromEntries(applied))}`
  );
  expect(requests).toBeGreaterThan(0);
});

test.each([true, false])(
  "the same generator finds what is wrong with 8db55e2a's rule (press invariant checked: %p)",
  (checkPress) => {
    const found = SEEDS.map((seed) => generate(seed, STEPS)).find(
      (actions) => run(rule8db55e2a, actions, checkPress).violation !== undefined
    );
    expect(found).toBeDefined();
    if (found === undefined) return;
    const shortest = shrink(rule8db55e2a, found, checkPress);
    const violation = run(rule8db55e2a, shortest, checkPress).violation;
    console.log(
      `8db55e2a's rule breaks ${violation?.invariant} (${violation?.detail}) after: ${JSON.stringify(shortest)}`
    );
    expect(violation).toBeDefined();
  }
);
