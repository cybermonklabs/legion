import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type Bar,
  flush,
  give,
  openBar,
  planSeen,
  runOf,
  runView,
  showPlan,
  statusNow,
  threeRows,
  ticks,
  typeWords,
  writes,
} from "./plan-bar-fixture";
import { changePlan, planRow } from "./plan-fixture";
import type { PlanRow } from "./run-api";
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

function filing(row: number, title: string): PlanRow {
  return planRow(row, {
    after: { title },
    before: null,
    class: "create_plain",
    fields: ["issue"],
    issue: undefined,
    item: "DEMO",
    tool: "dispatch_create_issue",
  });
}

function ticked(): readonly (string | null)[] {
  return ticks().map((one) => one.getAttribute("aria-checked"));
}

function titleBox(row: number): HTMLInputElement {
  return within(runView()).getByRole<HTMLInputElement>("textbox", {
    name: `Title of the new issue in row ${row + 1}`,
  });
}

function started(bar: Bar): readonly unknown[] {
  return bar.sent
    .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
    .map((one) => one.body);
}

function reviewed(bar: Bar, run: string): readonly unknown[] {
  return writes(bar, "PUT", `/api/v2/going-runs/${run}/plan-review`);
}

async function say(bar: Bar, words: string): Promise<void> {
  await typeWords(bar, words);
  await bar.user.keyboard("{Enter}");
  await flush();
}

async function untickLast(bar: Bar): Promise<void> {
  const last = ticks().at(-1);
  if (last === undefined) throw new Error("the plan has no tick");
  await bar.user.click(last);
  await flush();
}

test("a correction that leaves out one new issue keeps the untick and the title on their own new issues", async () => {
  const bar = openBar();
  const three = [filing(0, "Parser"), filing(1, "Writer"), filing(2, "Test suite")];
  try {
    await planSeen(bar, changePlan(three));
    const writer = ticks()[1];
    if (writer === undefined) throw new Error("the plan has no Writer row");
    await bar.user.click(writer);
    await bar.user.clear(titleBox(2));
    await bar.user.type(titleBox(2), "Tests for the writer");
    await say(bar, "leave the parser out");
    bar.answers.set("PUT /api/v2/going-runs/run-2/plan-review", () =>
      changePlan([filing(0, "Writer"), filing(1, "Test suite")], {
        run: "run-2",
        state: "approved",
      })
    );
    await showPlan(
      bar,
      changePlan([filing(0, "Writer"), filing(1, "Test suite")], { run: "run-2" }),
      "run-2"
    );
    expect(ticked()).toEqual(["false", "true"]);
    expect(titleBox(1).value).toBe("Tests for the writer");
    expect(runView().querySelector("[data-plan-carried]")).toBeNull();
    await tick(700, 100);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(reviewed(bar, "run-2")).toEqual([
      expect.objectContaining({
        rows: [
          { row: 0, tick: false },
          { row: 1, tick: true, values: { title: "Tests for the writer" } },
        ],
      }),
    ]);
  } finally {
    bar.restore();
  }
});

test("the newest words win over an old untick and an old title, and the bar says and speaks which", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([planRow(0), filing(1, "Parser")]));
    const first = ticks()[0];
    if (first === undefined) throw new Error("the plan has no first row");
    await bar.user.click(first);
    await bar.user.clear(titleBox(1));
    await bar.user.type(titleBox(1), "Parser v2");
    await say(bar, "set it to P2 instead, and call the new one Parser core");
    await showPlan(
      bar,
      changePlan([planRow(0, { after: { priority: 2 } }), filing(1, "Parser core")], {
        run: "run-2",
      }),
      "run-2"
    );
    expect(ticked()).toEqual(["true", "true"]);
    expect(titleBox(1).value).toBe("Parser core");
    const said =
      "Not kept: you had unticked “Set the priority of ‘Export the board as CSV’ DEMO-15”; you had changed the title of the new issue “Parser” to “Parser v2”.";
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toBe(said);
    expect(statusNow().textContent).toContain(said);
  } finally {
    bar.restore();
  }
});

test("an untick lives through the question a correction asks and its answer", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await untickLast(bar);
    await say(bar, "and tell nobody");
    await give(bar, "run-2", "reply", { text: "Tell nobody about which change?" });
    bar.runs.set("run-2", { ...runOf(bar, "run-2"), state: "done" });
    await give(bar, "run-2", "end", { offers: [], state: "done" });
    await say(bar, "the parent change");
    expect(started(bar)[2]).toEqual(expect.objectContaining({ continues: "run-2" }));
    await showPlan(bar, changePlan(threeRows, { run: "run-3" }), "run-3");
    expect(ticked()).toEqual(["true", "true", "false"]);
  } finally {
    bar.restore();
  }
});

test("an untick lives through a second correction typed while the first is planned", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await untickLast(bar);
    await say(bar, "and tell nobody");
    await say(bar, "and keep the old parent");
    expect(started(bar)).toHaveLength(2);
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    expect(started(bar)).toHaveLength(3);
    await showPlan(bar, changePlan(threeRows, { run: "run-3" }), "run-3");
    expect(ticked()).toEqual(["true", "true", "false"]);
  } finally {
    bar.restore();
  }
});

test("an untick lives through Stop and Continue", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await untickLast(bar);
    await say(bar, "and tell nobody");
    await bar.user.click(screen.getByRole("button", { name: "Stop" }));
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Continue" }));
    await flush();
    expect(started(bar)[2]).toEqual(expect.objectContaining({ continues: "run-2" }));
    await showPlan(bar, changePlan(threeRows, { run: "run-3" }), "run-3");
    expect(ticked()).toEqual(["true", "true", "false"]);
  } finally {
    bar.restore();
  }
});

test("an untick lives through closing the bar while a correction is planned, and Open", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    await untickLast(bar);
    await say(bar, "and tell nobody");
    bar.reopen();
    await flush();
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    await flush();
    await showPlan(bar, changePlan(threeRows, { run: "run-2" }), "run-2");
    expect(ticked()).toEqual(["true", "true", "false"]);
  } finally {
    bar.restore();
  }
});

test("a reopened plan shows its untick at once, Enter approves nothing while its read is still out, and then sends the row unticked", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () =>
    changePlan(threeRows, { state: "approved" })
  );
  const slow = Promise.withResolvers<void>();
  try {
    await planSeen(bar);
    await untickLast(bar);
    bar.reopen();
    await flush();
    bar.readHold.current = slow.promise;
    await bar.user.click(screen.getByRole("button", { name: "Open" }));
    expect(ticked()).toEqual(["true", "true", "false"]);
    await tick(700, 100);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(reviewed(bar, "run-1")).toEqual([]);
    bar.readHold.current = undefined;
    await act(async () => slow.resolve());
    await tick(700, 100);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(reviewed(bar, "run-1")).toEqual([
      expect.objectContaining({
        rows: [
          { row: 0, tick: true },
          { row: 1, tick: true },
          { row: 2, tick: false },
        ],
      }),
    ]);
  } finally {
    bar.restore();
  }
});
