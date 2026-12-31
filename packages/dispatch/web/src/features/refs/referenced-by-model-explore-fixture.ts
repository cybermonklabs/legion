import { afterEach, beforeEach, expect, jest, test } from "bun:test";

import type { Form } from "./referenced-by-list-fixture";
import {
  type ListGroup,
  NAMED_CASES,
  type NamedCase,
  SETUPS,
  type Setup,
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

function stepEvents(model: Model, step: string): ModelEvent[] {
  if (step === "answer all") {
    const read = model.driver.reads.held()[0];
    return read === undefined ? [] : [{ kind: "answer", read: readName(read), seq: read.seq }];
  }
  const event = model.enabled().find((each) => eventName(each).replace(/#\d+$/u, "") === step);
  if (event === undefined) {
    fail(
      "prefix",
      `the step "${step}" is not enabled (enabled: ${model.enabled().map(eventName).join(", ")})`
    );
  }
  return [event];
}

async function explore(
  maker: DriverMaker,
  setup: Setup,
  depth: number,
  prefix: readonly string[] = []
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
      for (const event of model.enabled()) {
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
  readonly steps: number;
  readonly failures: readonly Failure[];
}

async function walk(
  maker: DriverMaker,
  setups: readonly Setup[],
  seed: number,
  length: number
): Promise<Walked> {
  const pick = random(seed);
  const failures: Failure[] = [];
  let steps = 0;
  for (const setup of setups) {
    const model = await built(maker, setup);
    const path: ModelEvent[] = [];
    try {
      for (let step = 0; step < length; step += 1) {
        const events = model.enabled();
        const event = events[Math.floor(pick() * events.length)] as ModelEvent;
        path.push(event);
        steps += 1;
        await model.apply(event);
      }
    } catch (error) {
      failures.push(failureOf(setup, path, error));
    } finally {
      await model.driver.dispose();
    }
  }
  return { failures, steps };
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

export function testNamedCases(maker: DriverMaker, group: NamedCase["group"]): void {
  withFakeTime();
  for (const named of NAMED_CASES.filter((each) => each.group === group)) {
    test(`${named.name} (${named.setup.name}, then ${named.prefix.join(", ")}): every sequence of up to ${RUN.depth} more events holds the model's invariants (${maker.name})`, async () => {
      const report = await explore(maker, named.setup, RUN.depth, named.prefix);
      expect(verdict(maker, report)).toBe("");
    });
  }
}

export function testSeededWalks(
  maker: DriverMaker,
  seed: number,
  length: number,
  perTest: number
): void {
  withFakeTime();
  for (let start = 0; start < SETUPS.length; start += perTest) {
    const setups = SETUPS.slice(start, start + perTest);
    test(`a seeded walk through ${maker.name} (seed ${seed + start}, one walk of ${length} events from each setup from ${setups[0]?.name} to ${setups.at(-1)?.name}) holds the model's invariants after each event`, async () => {
      const walked = await walk(maker, setups, seed + start, length);
      expect(described(walked.failures)).toBe("");
      expect(walked.steps).toBe(setups.length * length);
    });
  }
}
