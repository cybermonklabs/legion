import { expect, test } from "bun:test";

import {
  INITIAL_PAGING,
  type ListQueryStatus,
  type ListSnapshot,
  type PagingEvent,
  type PagingState,
  pagingStepNow,
} from "./paging-decision";

type Offset = number | undefined;

type Action =
  | { kind: "end drawn"; drawn: boolean; notified: boolean }
  | { kind: "show more" }
  | { kind: "retry" }
  | { kind: "reread starts"; notified: boolean }
  | { kind: "reread settles"; next: Offset; notified: boolean }
  | { kind: "page settles"; ok: boolean; next: Offset }
  | { kind: "offline"; notified: boolean }
  | { kind: "online"; notified: boolean }
  | { kind: "live edit"; next: Offset; notified: boolean };

interface Machine<S> {
  readonly initial: S;
  step(
    state: S,
    snapshot: ListSnapshot,
    event: PagingEvent | undefined
  ): { state: S; request: Offset; pressed: Offset };
}

const reducer: Machine<PagingState> = {
  initial: INITIAL_PAGING,
  step(state, snapshot, event) {
    const { state: next, request } = pagingStepNow(state, snapshot, event);
    return { state: next, request, pressed: next.pressed };
  },
};

interface OldState {
  nextOffset: Offset;
  requested: Offset;
  pressedFor: Offset;
}

// The paging rule of 8db55e2a, written out as a step function so the same generator can run it.
const rule8db55e2a: Machine<OldState> = {
  initial: { nextOffset: undefined, requested: undefined, pressedFor: undefined },
  step(state, snapshot, event) {
    const s = { ...state, nextOffset: snapshot.nextOffset };
    let request: Offset;
    const idle = snapshot.status === "idle";
    const send = () => {
      s.requested = s.nextOffset;
      s.pressedFor = undefined;
      request = s.nextOffset;
    };
    if (event?.type === "show more" || event?.type === "retry") {
      if (!idle) s.pressedFor = s.nextOffset;
      else if (s.nextOffset !== undefined) send();
    }
    if (request === undefined && s.nextOffset !== undefined && idle) {
      if (s.pressedFor === s.nextOffset) send();
      else if (snapshot.endDrawn && s.requested !== s.nextOffset) send();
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
  ["show more", 3],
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
  const notified = () => next(4) !== 0;
  return Array.from({ length }, (): Action => {
    const roll = next(TOTAL_WEIGHT);
    let reach = 0;
    const kind =
      WEIGHTS.find(([, weight]) => {
        reach += weight;
        return roll < reach;
      })?.[0] ?? "end drawn";
    switch (kind) {
      case "end drawn":
        return { kind, drawn: next(3) !== 0, notified: notified() };
      case "reread settles":
      case "live edit":
        return { kind, next: offset(), notified: notified() };
      case "page settles":
        return { kind, ok: next(3) !== 0, next: offset() };
      case "show more":
      case "retry":
        return { kind };
      default:
        return { kind, notified: notified() };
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

type Wiring = "cache" | "render";

function run<S>(
  machine: Machine<S>,
  actions: readonly Action[],
  checkPress = true,
  wiring: Wiring = "cache"
): Run {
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
  let observedNext: Offset;
  let pressed: Offset;
  let view = { nextOffset: undefined as Offset, loadingMore: false };
  let violation: Violation | undefined;
  let step = 0;
  let requests = 0;
  const applied = new Map<string, number>();
  const took = (kind: string) => applied.set(kind, (applied.get(kind) ?? 0) + 1);
  const fail = (invariant: string, detail: string) => {
    violation ??= { step, invariant, detail };
  };
  const dispatch = (event?: PagingEvent) => {
    const before = status();
    const snapshot: ListSnapshot = {
      endDrawn: env.endDrawn,
      nextOffset: env.nextOffset,
      status: before,
    };
    if (snapshot.nextOffset !== observedNext) {
      observedNext = snapshot.nextOffset;
      requestedSinceChange.clear();
      pressed = undefined;
    }
    if (event?.type === "settled") pressed = undefined;
    if (
      event?.type === "show more" &&
      env.nextOffset !== undefined &&
      !failed.has(env.nextOffset)
    ) {
      pressed = env.nextOffset;
    }
    if (event?.type === "retry") {
      const offset = env.nextOffset;
      if (offset !== undefined && failed.has(offset)) {
        requestedSinceChange.delete(offset);
        pressed = offset;
      }
      failed.clear();
    }
    const result = machine.step(state, snapshot, event);
    state = result.state;
    const offset = result.request;
    if (offset !== undefined) {
      if (offset !== env.nextOffset)
        fail("I6", `request ${offset} while the list would fetch ${String(env.nextOffset)}`);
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
      env.inFlight = env.nextOffset;
      pressed = undefined;
    }
    if (checkPress && result.pressed !== pressed) {
      fail(
        "I4",
        `the machine holds a press for ${String(result.pressed)}, the model ${String(pressed)}`
      );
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
    view = { nextOffset: env.nextOffset, loadingMore: env.inFlight !== undefined && env.online };
  };
  const listChanged = (notified: boolean) => {
    if (wiring === "cache" || notified) dispatch();
  };
  const retryShown = () => view.nextOffset !== undefined && failed.has(view.nextOffset);
  const changeNext = (next: Offset) => {
    env.nextOffset = next;
  };
  for (const action of actions) {
    switch (action.kind) {
      case "end drawn":
        took(action.notified ? action.kind : "end drawn, render late");
        env.endDrawn = action.drawn;
        if (action.notified) dispatch();
        break;
      case "show more":
        if (view.nextOffset === undefined || retryShown() || view.loadingMore) break;
        took(env.inFlight !== undefined && !env.online ? "show more, page paused" : action.kind);
        dispatch({ type: "show more" });
        break;
      case "retry":
        if (!retryShown() || view.loadingMore) break;
        took(action.kind);
        dispatch({ type: "retry" });
        break;
      case "reread starts":
        if (env.reread) break;
        took(wiring === "cache" || action.notified ? action.kind : "reread starts, render late");
        env.reread = true;
        listChanged(action.notified);
        break;
      case "reread settles":
        if (!env.reread || !env.online) break;
        took(wiring === "cache" || action.notified ? action.kind : "reread settles, render late");
        env.reread = false;
        changeNext(action.next);
        listChanged(action.notified);
        break;
      case "page settles": {
        const offset = env.inFlight;
        if (offset === undefined || !env.online) break;
        took(action.ok ? "page lands" : "page fails");
        env.inFlight = undefined;
        if (action.ok) changeNext(action.next === offset ? undefined : action.next);
        else failed.add(offset);
        dispatch({ type: "settled", offset, ok: action.ok });
        break;
      }
      case "offline":
      case "online": {
        const before = status();
        took(wiring === "cache" || action.notified ? action.kind : `${action.kind}, render late`);
        env.online = action.kind === "online";
        if (wiring === "cache" ? status() !== before : action.notified) dispatch();
        break;
      }
      case "live edit":
        if (action.next === env.nextOffset) break;
        took(wiring === "cache" || action.notified ? action.kind : "live edit, render late");
        changeNext(action.next);
        listChanged(action.notified);
        break;
    }
    if (
      status() === "idle" &&
      pressed !== undefined &&
      pressed === env.nextOffset &&
      !failed.has(pressed)
    ) {
      fail("I7", `the list is idle and the press for ${pressed} was never served`);
    }
    if (violation !== undefined) return { violation, applied, requests };
    step++;
  }
  return { violation, applied, requests };
}

function shrink<S>(
  machine: Machine<S>,
  actions: Action[],
  checkPress = true,
  wiring: Wiring = "cache"
): Action[] {
  const failing = run(machine, actions, checkPress, wiring).violation;
  if (failing === undefined) return actions;
  let current = actions.slice(0, failing.step + 1);
  let changed = true;
  while (changed) {
    changed = false;
    for (let index = 0; index < current.length; index++) {
      const candidate = [...current.slice(0, index), ...current.slice(index + 1)];
      if (run(machine, candidate, checkPress, wiring).violation !== undefined) {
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

test("the paging reducer keeps I1 to I7 over seeded random event sequences", () => {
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

test("with list changes decided only when a render follows, the same generator finds a press never served (I7)", () => {
  const found = SEEDS.map((seed) => generate(seed, STEPS)).find(
    (actions) => run(reducer, actions, true, "render").violation?.invariant === "I7"
  );
  expect(found).toBeDefined();
  if (found === undefined) return;
  const shortest = shrink(reducer, found, true, "render");
  const violation = run(reducer, shortest, true, "render").violation;
  console.log(
    `render-only wiring breaks ${violation?.invariant} (${violation?.detail}) after: ${JSON.stringify(shortest)}`
  );
  expect(violation?.invariant).toBe("I7");
});
