import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";

import { realClock } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type Bar,
  flush,
  give,
  openBar,
  PAGE,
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

test("a follow-up that the server's first line names Ask runs as Ask, not through the change planner", async () => {
  const bar = openBar();
  try {
    await answered(bar);
    lineIs(bar, "ask");
    await follow(bar, FOLLOW);
    expect(linesAskedFor(bar, FOLLOW), "the line asked for the follow-up's words").toEqual([
      expect.objectContaining({ path: PAGE }),
    ]);
    expect(lastStarted(bar)).toEqual(
      expect.objectContaining({ continues: "run-1", line: "ask", words: FOLLOW })
    );
  } finally {
    bar.restore();
  }
});

test("a follow-up that only names a thing runs as Ask, since no Search line follows a conversation", async () => {
  const bar = openBar();
  try {
    await answered(bar);
    lineIs(bar, "search");
    await follow(bar, "DEMO-7");
    expect(lastStarted(bar)).toEqual(
      expect.objectContaining({ continues: "run-1", line: "ask", words: "DEMO-7" })
    );
  } finally {
    bar.restore();
  }
});

test("a follow-up that the server's first line names Do or File runs as Do", async () => {
  for (const line of ["do", "file"]) {
    const bar = openBar();
    try {
      await answered(bar);
      lineIs(bar, line);
      await follow(bar, "set it to P1");
      expect(lastStarted(bar), `the server's line ${line}`).toEqual(
        expect.objectContaining({ continues: "run-1", line: "do", words: "set it to P1" })
      );
    } finally {
      bar.restore();
      resetKeptRun();
    }
  }
});

test("a follow-up whose line the server cannot read runs as Do, as before", async () => {
  const cases: [string, Bar["lineAnswer"]["current"]][] = [
    ["not decided in time", () => Promise.resolve({ decided: false, line: "ask" })],
    ["refused", () => Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "busy" }))],
  ];
  for (const [name, answer] of cases) {
    const bar = openBar();
    try {
      await answered(bar);
      bar.lineAnswer.current = answer;
      await follow(bar, FOLLOW);
      expect(lastStarted(bar), name).toEqual(
        expect.objectContaining({ continues: "run-1", line: "do", words: FOLLOW })
      );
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

test("words that correct a change still at work stay Do without asking the line", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    lineIs(bar, "search");
    await follow(bar, "and DEMO-16 too");
    expect(linesAskedFor(bar, "and DEMO-16 too")).toEqual([]);
    expect(lastStarted(bar)).toEqual(
      expect.objectContaining({ continues: "run-1", line: "do", words: "and DEMO-16 too" })
    );
  } finally {
    bar.restore();
  }
});

test("a follow-up while an answer is still at work takes the server's line", async () => {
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
    lineIs(bar, "ask");
    await follow(bar, FOLLOW);
    expect(lastStarted(bar)).toEqual(
      expect.objectContaining({ continues: "run-1", line: "ask", words: FOLLOW })
    );
  } finally {
    bar.restore();
  }
});
