import { afterEach, beforeEach, expect, jest, test } from "bun:test";

import type { Form } from "./referenced-by-list-fixture";
import {
  type ListGroup,
  NAMED_CASES,
  type NamedCase,
  SETUPS,
  type Setup,
  setupNamed,
  setupsOf,
} from "./referenced-by-model-catalogue-fixture";
import {
  type DriverMaker,
  eventName,
  fail,
  Model,
  type ModelEvent,
  ModelFailure,
  readName,
} from "./referenced-by-model-fixture";

const ROWS = 20;

const RUN = {
  depth: Number(process.env.MODEL_DEPTH ?? 3),
  report: process.env.MODEL_REPORT === "1",
  seed: process.env.MODEL_SEED,
  walks: process.env.MODEL_WALKS,
};

const WEIGHTS: Readonly<Partial<Record<ModelEvent["kind"], number>>> = {
  access: 0.4,
  "add-first": 1.5,
  "add-last": 0.7,
  answer: 5,
  close: 2,
  "count-refresh": 0.7,
  edit: 1,
  evict: 0.15,
  fail: 3,
  mount: 2,
  "move-last": 0.7,
  open: 4,
  press: 4,
  "remove-first": 1.5,
  retry: 5,
  "sign-out": 0.15,
  unmount: 0.4,
};

function selected(setups: readonly Setup[]): readonly Setup[] {
  const filter = process.env.MODEL_SETUPS;
  const shard = process.env.MODEL_SHARD?.split("/").map(Number);
  const named = new Set(NAMED_CASES.map((each) => each.setup));
  return setups.filter((setup) => {
    if (filter === "named" && !named.has(setup)) return false;
    if (filter !== undefined && filter !== "named" && !new RegExp(filter, "u").test(setup.name)) {
      return false;
    }
    if (shard !== undefined && SETUPS.indexOf(setup) % (shard[1] ?? 1) !== shard[0]) return false;
    return true;
  });
}

export interface Failure {
  readonly setup: string;
  readonly events: readonly string[];
  readonly check: string;
  readonly message: string;
}

interface Report {
  readonly setup: string;
  readonly transitions: number;
  readonly states: number;
  readonly failures: readonly Failure[];
  readonly firsts: readonly Failure[];
  readonly failed: number;
}

async function answerEvery(model: Model, counts: boolean): Promise<void> {
  for (
    let read = model.driver.reads.held()[0];
    read !== undefined;
    read = model.driver.reads.held()[0]
  ) {
    const kind = read.kind === "count" && !counts ? "fail" : "answer";
    await model.apply({ kind, read: readName(read), seq: read.seq });
  }
}

export async function built(maker: DriverMaker, setup: Setup): Promise<Model> {
  const rows = Math.max(setup.rows, setup.window - ROWS + 1);
  const model = new Model(await maker.start(setup.form), setup, rows);
  const counts = setup.counted !== undefined;
  try {
    model.server.skew = (rows === setup.rows ? (setup.counted ?? rows) : rows) - rows;
    await answerEvery(model, counts);
    for (let window = model.window; window < setup.window; ) {
      await model.apply({ kind: "press" });
      await answerEvery(model, counts);
      if (model.window <= window) {
        throw new Error(
          `${setup.name}: a press at window ${window} did not move the window while building`
        );
      }
      window = model.window;
    }
    if (rows !== setup.rows) {
      model.server.skew = 0;
      model.server.list = model.server.list.slice(0, setup.rows);
      await model.apply({ kind: "refresh" });
      await answerEvery(model, counts);
    }
    model.server.skew = setup.skew;
    if (setup.evicted) {
      await model.apply({ kind: "close" });
      await model.apply({ kind: "evict" });
    }
  } catch (error) {
    await model.driver.dispose();
    throw error;
  }
  model.checking = true;
  return model;
}

async function replayed(maker: DriverMaker, setup: Setup, path: readonly ModelEvent[]) {
  const model = await built(maker, setup);
  try {
    for (const event of path) await model.apply(event);
  } catch (error) {
    await model.driver.dispose();
    throw error;
  }
  return model;
}

function failureOf(setup: Setup, events: readonly ModelEvent[], error: unknown): Failure {
  if (!(error instanceof ModelFailure)) throw error;
  return {
    check: error.check,
    events: events.map(eventName),
    message: error.message,
    setup: setup.name,
  };
}

function stepName(event: ModelEvent): string {
  return eventName(event).replace(/#\d+$/u, "");
}

function stepEvents(model: Model, step: string): ModelEvent[] {
  if (step === "answer all") {
    const read = model.driver.reads.held()[0];
    return read === undefined ? [] : [{ kind: "answer", read: readName(read), seq: read.seq }];
  }
  const event = model.enabled().find((each) => stepName(each) === step);
  if (event === undefined) {
    fail(
      "prefix",
      `the step "${step}" is not enabled (enabled: ${model.enabled().map(eventName).join(", ")})`
    );
  }
  return [event];
}

type Half = 0 | 1;

async function explore(
  maker: DriverMaker,
  setup: Setup,
  depth: number,
  prefix: readonly string[] = [],
  half?: Half
): Promise<Report> {
  const kept = 20;
  const failures: Failure[] = [];
  const firsts = new Map<string, Failure>();
  let failed = 0;
  let transitions = 0;
  const record = (steps: readonly ModelEvent[], error: unknown) => {
    failed += 1;
    const failure = failureOf(setup, steps, error);
    if (failures.length < kept) failures.push(failure);
    if (!firsts.has(failure.check)) firsts.set(failure.check, failure);
  };
  const root = await built(maker, setup);
  const start: ModelEvent[] = [];
  try {
    for (const step of prefix) {
      for (let events = stepEvents(root, step); events.length > 0; ) {
        const [event] = events as [ModelEvent];
        start.push(event);
        await root.apply(event);
        events = step === "answer all" ? stepEvents(root, step) : [];
      }
    }
  } catch (error) {
    await root.driver.dispose();
    record(start, error);
    return {
      failed,
      failures,
      firsts: [...firsts.values()],
      setup: setup.name,
      states: 1,
      transitions: start.length,
    };
  }
  const seen = new Set([root.key()]);
  await root.driver.dispose();
  let frontier: (readonly ModelEvent[])[] = [start];
  for (let level = 0; level < depth && frontier.length > 0; level += 1) {
    const next: (readonly ModelEvent[])[] = [];
    for (const path of frontier) {
      let model: Model | undefined;
      try {
        model = await replayed(maker, setup, path);
      } catch (error) {
        record(path, error);
        continue;
      }
      for (const [index, event] of model.enabled().entries()) {
        if (level === 0 && half !== undefined && index % 2 !== half) continue;
        const steps = [...path, event];
        transitions += 1;
        try {
          model ??= await replayed(maker, setup, path);
        } catch (error) {
          record(path, error);
          continue;
        }
        try {
          await model.apply(event);
          const key = model.key();
          if (!seen.has(key)) {
            seen.add(key);
            next.push(steps);
          }
        } catch (error) {
          await model.driver.dispose();
          model = undefined;
          record(steps, error);
          continue;
        }
        await model.driver.dispose();
        model = undefined;
      }
    }
    frontier = next;
  }
  return {
    failed,
    failures,
    firsts: [...firsts.values()],
    setup: setup.name,
    states: seen.size,
    transitions,
  };
}

function random(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), 1 | state);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

interface Walked {
  readonly events: readonly ModelEvent[];
  readonly failure: Failure | undefined;
}

async function walked(
  maker: DriverMaker,
  setup: Setup,
  next: (enabled: readonly ModelEvent[], taken: number) => ModelEvent | undefined
): Promise<Walked> {
  const model = await built(maker, setup);
  const events: ModelEvent[] = [];
  try {
    for (
      let event = next(model.enabled(), 0);
      event !== undefined;
      event = next(model.enabled(), events.length)
    ) {
      events.push(event);
      await model.apply(event);
    }
    return { events, failure: undefined };
  } catch (error) {
    return { events, failure: failureOf(setup, events, error) };
  } finally {
    await model.driver.dispose();
  }
}

function weighted(pick: () => number, enabled: readonly ModelEvent[]): ModelEvent | undefined {
  const weights = enabled.map((event) => WEIGHTS[event.kind] ?? 1);
  let left = pick() * weights.reduce((sum, weight) => sum + weight, 0);
  return enabled.find((_, index) => {
    left -= weights[index] ?? 0;
    return left <= 0;
  });
}

function sort(failure: Failure): string {
  return `${failure.check} ${failure.message.replace(/\[[^\]]*\]|\d+/gu, "")}`;
}

async function shrunk(
  maker: DriverMaker,
  setup: Setup,
  found: Failure,
  events: readonly ModelEvent[]
): Promise<Failure> {
  let failure = found;
  let steps = events.map(stepName);
  for (let at = 0; at < steps.length; ) {
    const fewer = steps.filter((_, index) => index !== at);
    const tried = await walked(maker, setup, (enabled, taken) =>
      enabled.find((event) => stepName(event) === fewer[taken])
    );
    if (tried.failure !== undefined && sort(tried.failure) === sort(found)) {
      failure = tried.failure;
      steps = tried.events.map(stepName);
      at = 0;
    } else at += 1;
  }
  return failure;
}

async function randomWalks(
  maker: DriverMaker,
  seed: number,
  walks: number,
  length: number
): Promise<{ readonly events: number; readonly failures: readonly Failure[] }> {
  const pick = random(seed);
  const setups = selected(SETUPS);
  const failures = new Map<string, Failure>();
  let events = 0;
  for (let walk = 0; walk < walks; walk += 1) {
    const setup = setups[Math.floor(pick() * setups.length)] as Setup;
    const { events: taken, failure } = await walked(maker, setup, (enabled, count) =>
      count < length ? weighted(pick, enabled) : undefined
    );
    events += taken.length;
    if (failure === undefined || failures.has(sort(failure))) continue;
    failures.set(sort(failure), await shrunk(maker, setup, failure, taken));
  }
  return { events, failures: [...failures.values()] };
}

function described(failures: readonly Failure[]): string {
  return failures
    .map((failure) => `${failure.setup}: ${failure.events.join(", ")}\n  ${failure.message}`)
    .join("\n");
}

function withFakeTime(): void {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });
}

function verdict(maker: DriverMaker, report: Report): string {
  if (RUN.report) {
    console.info(
      `${maker.name}: ${report.setup}: ${report.transitions} sequences, ${report.states} states, ${report.failed} failed`
    );
  }
  if (report.failed === 0) return "";
  return `${report.failed} failing sequences; the shortest of each check:\n${described(report.firsts)}`;
}

export function testEverySequence(
  maker: DriverMaker,
  surface: Form["surface"],
  group: ListGroup
): void {
  withFakeTime();
  for (const setup of selected(setupsOf(surface, group))) {
    test(`every sequence of up to ${RUN.depth} events from ${setup.name} holds the model's invariants (${maker.name})`, async () => {
      expect(verdict(maker, await explore(maker, setup, RUN.depth))).toBe("");
    });
  }
}

export function testNamedCases(maker: DriverMaker, group: NamedCase["group"], half?: Half): void {
  withFakeTime();
  const part = half === undefined ? "" : `, half ${half + 1} of 2 by their first event,`;
  for (const named of NAMED_CASES.filter((each) => each.group === group)) {
    test(`${named.name} (${named.setup.name}, then ${named.prefix.join(", ")}): every sequence of up to ${RUN.depth} more events${part} holds the model's invariants (${maker.name})`, async () => {
      const report = await explore(maker, named.setup, RUN.depth, named.prefix, half);
      expect(verdict(maker, report)).toBe("");
    });
  }
}

export function testSteps(maker: DriverMaker, setup: string, steps: readonly string[]): void {
  withFakeTime();
  test(`${setup}: ${steps.join(", ")} holds the model's invariants after each event (${maker.name})`, async () => {
    expect(verdict(maker, await explore(maker, setupNamed(setup), 0, steps))).toBe("");
  });
}

export function testRandomWalks(
  maker: DriverMaker,
  walks: number,
  length: number,
  perTest: number
): void {
  withFakeTime();
  const seed = Number(RUN.seed ?? 7284);
  const total = Number(RUN.walks ?? walks);
  for (let start = 0; start < total; start += perTest) {
    const count = Math.min(perTest, total - start);
    test(`${count} random walks of ${length} events through ${maker.name} (seed ${seed + start}) hold the model's invariants after each event`, async () => {
      const { events, failures } = await randomWalks(maker, seed + start, count, length);
      if (RUN.report) {
        console.info(`${maker.name}: seed ${seed + start}: ${count} walks, ${events} events`);
      }
      expect(described(failures)).toBe("");
      expect(events).toBe(count * length);
    });
  }
}
