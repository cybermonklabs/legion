import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";

import { realClock } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type Bar,
  flush,
  give,
  openBar,
  planSeen,
  runOf,
  startRun,
  writes,
} from "./plan-bar-fixture";
import type { ChangeRun } from "./run-api";
import { resetKeptRun } from "./run-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
});

const FOLLOW = "Give me two examples of it.";

function lineIs(bar: Bar, line: string, decided = true): void {
  bar.lineAnswer.current = () => Promise.resolve({ decided, line });
}

// A first run that the server ran as Ask and that ended with its answer.
async function answered(bar: Bar): Promise<void> {
  await startRun(bar);
  await give(bar, "run-1", "reply", {
    text: "CRDT stands for conflict-free replicated data type.",
  });
  bar.runs.set("run-1", { ...runOf(bar, "run-1"), line: "ask", state: "done" });
  await give(bar, "run-1", "end", { offers: [], state: "done" });
}

async function follow(bar: Bar, words: string): Promise<void> {
  await bar.user.paste(words);
  await bar.user.keyboard("{Enter}");
  await flush();
}

function lastStarted(bar: Bar): unknown {
  return writes(bar, "POST", "/api/v2/going-runs").at(-1);
}

function linesAskedFor(bar: Bar, words: string): readonly unknown[] {
  return bar.linesAsked.filter((asked) => asked.words === words).map((asked) => asked.context);
}

async function workEnds(bar: Bar): Promise<void> {
  bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
  await give(bar, "run-1", "end", { offers: [], state: "done" });
  await flush();
}

function lineNeverComes(bar: Bar): void {
  bar.lineAnswer.current = () => new Promise(() => undefined);
}

test("a follow-up starts its run on Enter, with no line and no request before it, so that the run settles Ask or Do", async () => {
  for (const words of [FOLLOW, "DEMO-7", "set it to P1"]) {
    const bar = openBar();
    try {
      await answered(bar);
      lineNeverComes(bar);
      const before = bar.sent.length;
      await bar.user.paste(words);
      await bar.user.keyboard("{Enter}");
      const sent = bar.sent.slice(before).map((one) => `${one.method} ${one.path}`);
      expect(sent, `what went out on Enter for ${words}`).toEqual(["POST /api/v2/going-runs"]);
      expect(linesAskedFor(bar, words), `the line asked for ${words}`).toEqual([]);
      const started = lastStarted(bar);
      expect(started).toEqual(expect.objectContaining({ continues: "run-1", words }));
      expect(started, `the run of ${words} names a line`).not.toHaveProperty("line");
    } finally {
      bar.restore();
      resetKeptRun();
    }
  }
});

test("a follow-up on a waiting plan stays Do without asking the line", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    lineIs(bar, "ask");
    await follow(bar, "make it P2");
    expect(linesAskedFor(bar, "make it P2")).toEqual([]);
    expect(lastStarted(bar)).toEqual(
      expect.objectContaining({ continues: "run-1", line: "do", words: "make it P2" })
    );
  } finally {
    bar.restore();
  }
});

test("the answer to the planner's own question stays Do without asking the line", async () => {
  const bar = openBar();
  try {
    await startRun(bar, "close this");
    await give(bar, "run-1", "reply", { text: "Which issue do you mean? Give its key." });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), line: "do", state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    lineIs(bar, "search");
    await follow(bar, "DEMO-24");
    expect(linesAskedFor(bar, "DEMO-24")).toEqual([]);
    expect(lastStarted(bar)).toEqual(
      expect.objectContaining({ continues: "run-1", line: "do", words: "DEMO-24" })
    );
  } finally {
    bar.restore();
  }
});

test("words that correct a change still at work wait for its end, then stay Do without asking the line", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    lineIs(bar, "search");
    await follow(bar, "and DEMO-16 too");
    expect(writes(bar, "POST", "/api/v2/going-runs")).toHaveLength(1);
    await workEnds(bar);
    expect(linesAskedFor(bar, "and DEMO-16 too")).toEqual([]);
    expect(lastStarted(bar)).toEqual(
      expect.objectContaining({ continues: "run-1", line: "do", words: "and DEMO-16 too" })
    );
  } finally {
    bar.restore();
  }
});

test("a follow-up while an answer is still at work starts with no line once the answer ends", async () => {
  const bar = openBar();
  const starts = bar.answers.get("POST /api/v2/going-runs");
  if (starts === undefined) throw new Error("nothing starts a run in the fixture");
  bar.answers.set("POST /api/v2/going-runs", (body: unknown) => {
    const made = { ...(starts(body) as ChangeRun), line: "ask" as const };
    bar.runs.set(made.id, made);
    return made;
  });
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: "CRDT stands for" });
    lineIs(bar, "do");
    await follow(bar, FOLLOW);
    expect(writes(bar, "POST", "/api/v2/going-runs")).toHaveLength(1);
    await workEnds(bar);
    expect(linesAskedFor(bar, FOLLOW)).toEqual([]);
    const started = lastStarted(bar);
    expect(started).toEqual(expect.objectContaining({ continues: "run-1", words: FOLLOW }));
    expect(started).not.toHaveProperty("line");
  } finally {
    bar.restore();
  }
});
