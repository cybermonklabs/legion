import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { clockWords } from "../../../lib/clock-words";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { CONVERSATION_GONE } from "../history/history-route";
import { ASKED, flush, give, openBar, runOf, runView, startRun } from "./plan-bar-fixture";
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

const FIRST = "CRDT stands for ";
const SECOND = "conflict-free replicated data type.";
const WHOLE = `${FIRST}${SECOND}`;
const HIDDEN = "You can no longer read something this answer was made from.";

function answers(): readonly string[] {
  return [...runView().querySelectorAll("[data-plan-answer]")].map((one) => one.textContent ?? "");
}

test("an answer's words show as they come, and the whole answer takes their place once", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: FIRST });
    expect(answers()).toEqual([FIRST.trim()]);
    await give(bar, "run-1", "text", { text: SECOND });
    expect(answers()).toEqual([WHOLE]);
    await give(bar, "run-1", "reply", { items: [], text: WHOLE });
    expect(answers()).toEqual([WHOLE]);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: WHOLE, state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(answers()).toEqual([WHOLE]);
  } finally {
    bar.restore();
  }
});

test("words that Dispatch takes back leave the view, and the next draft starts empty", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: "DEMO has 12 closed issues." });
    await give(bar, "run-1", "replace", {});
    expect(answers()).toEqual([]);
    await give(bar, "run-1", "text", { text: "DEMO has 11 closed issues." });
    expect(answers()).toEqual(["DEMO has 11 closed issues."]);
  } finally {
    bar.restore();
  }
});

test("a person who loses a source of the answer sees none of its words any more", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "reply", JSON.parse(`{"text":"VAULT-1 blocks it.","then":"plan"}`));
    await give(bar, "run-1", "text", { text: "VAULT-1 is open." });
    await give(bar, "run-1", "replace", { blocks: true });
    await give(bar, "run-1", "reply", { text: HIDDEN });
    await give(bar, "run-1", "text", { text: " A later piece." });
    expect(answers()).toEqual([HIDDEN]);
  } finally {
    bar.restore();
  }
});

const VAULT = "VLT-1 holds the vault key; Rotate the vault key is its title.";
const VAULT_TABLE = {
  kind: "table",
  rows: [{ issues: 1, project: "Vault keys" }],
  spec: { columns: ["project", "issues"], params: {}, source: "run", table: "the vault issues" },
  title: "Vault issues",
};

function runStreams(bar: ReturnType<typeof openBar>, run = "run-1") {
  return bar.streams.filter((one) => one.path === `/api/v2/going-runs/${run}/events`);
}

async function vaultAnswered(bar: ReturnType<typeof openBar>): Promise<void> {
  await startRun(bar);
  await give(bar, "run-1", "call", { call: 1, label: "Read VLT-1", state: "done", step: 1 });
  await give(bar, "run-1", "text", { text: VAULT });
  await give(bar, "run-1", "block", VAULT_TABLE);
  await give(bar, "run-1", "reply", { items: [], text: VAULT });
  bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: VAULT, state: "done" });
  await give(bar, "run-1", "end", { offers: [], state: "done" });
}

test("a person who loses a source of a finished answer sees none of it once the page reads again", async () => {
  const bar = openBar();
  try {
    await vaultAnswered(bar);
    expect(answers()).toEqual([VAULT]);
    expect(runView().textContent).toContain("Vault issues");
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: HIDDEN });
    await bar.readAll();
    expect(answers()).toEqual([HIDDEN]);
    expect(runView().textContent).not.toContain("VLT-1");
    expect(runView().textContent).not.toContain("Vault issues");
    const streams = runStreams(bar);
    expect(streams).toHaveLength(2);
    expect(streams.at(-1)?.after).toBeUndefined();
    await give(bar, "run-1", "replace", { blocks: true });
    await give(bar, "run-1", "reply", { text: HIDDEN });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(answers()).toEqual([HIDDEN]);
    expect(runView().textContent).not.toContain("VLT-1");
    await bar.readAll();
    expect(runStreams(bar)).toHaveLength(2);
  } finally {
    bar.restore();
  }
});

test("a person who sees the sources again sees the whole answer again once the page reads again", async () => {
  const bar = openBar();
  try {
    await vaultAnswered(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: HIDDEN });
    await bar.readAll();
    await give(bar, "run-1", "replace", { blocks: true });
    await give(bar, "run-1", "reply", { text: HIDDEN });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: VAULT });
    await bar.readAll();
    expect(runStreams(bar)).toHaveLength(3);
    await give(bar, "run-1", "call", { call: 1, label: "Read VLT-1", state: "done", step: 1 });
    await give(bar, "run-1", "text", { text: VAULT });
    await give(bar, "run-1", "block", VAULT_TABLE);
    await give(bar, "run-1", "reply", { items: [], text: VAULT });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(answers()).toEqual([VAULT]);
    expect(runView().textContent).toContain("Vault issues");
    expect(runView().textContent).not.toContain(HIDDEN);
  } finally {
    bar.restore();
  }
});

test("a run the person may no longer read leaves only the line that says so: no words, no table cell and no step", async () => {
  const bar = openBar();
  try {
    await vaultAnswered(bar);
    expect(runView().querySelectorAll("td").length).toBeGreaterThan(0);
    bar.readFault.current = new ApiError(404, { code: "RUN_NOT_FOUND", error: "no such run" });
    await bar.readAll();
    expect(runView().textContent).toContain(CONVERSATION_GONE);
    expect(runView().querySelectorAll("td")).toHaveLength(0);
    expect(answers()).toEqual([]);
    expect(runView().textContent).not.toContain("VLT-1");
    expect(runView().textContent).not.toContain("Read VLT-1");
  } finally {
    bar.restore();
  }
});

test("a read that agrees with the finished answer opens no second stream", async () => {
  const bar = openBar();
  try {
    await vaultAnswered(bar);
    await bar.readAll();
    expect(runStreams(bar)).toHaveLength(1);
    expect(answers()).toEqual([VAULT]);
    expect(runView().textContent).toContain("Vault issues");
  } finally {
    bar.restore();
  }
});

test("an answer's table in the bar says when its run ended, and Show all opens the whole table over the bar", async () => {
  const bar = openBar();
  const ended = "2026-12-31T16:42:00Z";
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: VAULT });
    await give(bar, "run-1", "block", {
      ...VAULT_TABLE,
      rows: Array.from({ length: 12 }, (_, at) => ({ issues: at, project: `Vault ${at}` })),
    });
    await give(bar, "run-1", "reply", { items: [], text: VAULT });
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      finished_at: ended,
      reply: VAULT,
      state: "done",
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await flush();
    const caption = within(runView()).getByTestId("going-block-caption");
    expect(caption.textContent).toBe(`Vault issues · as of ${clockWords(Date.parse(ended))}`);
    await bar.user.click(within(runView()).getByTestId("going-block-show-all"));
    const whole = screen.getByRole("dialog", { name: caption.textContent ?? "" });
    expect(within(whole).getAllByRole("row")).toHaveLength(13);
  } finally {
    bar.restore();
  }
});

test("a stopped answer keeps the words that were written", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: FIRST });
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      state: "stopped",
      stop_reason: "STOPPED: the person stopped the run",
    });
    await give(bar, "run-1", "end", { offers: [], state: "stopped" });
    expect(answers()).toEqual([FIRST.trim()]);
    expect(runView().querySelector("[data-plan-end='stopped']")).not.toBeNull();
  } finally {
    bar.restore();
  }
});

test("a run that answers and then plans nothing shows its answer once", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: WHOLE });
    await give(
      bar,
      "run-1",
      "reply",
      JSON.parse(`{"text":${JSON.stringify(WHOLE)},"then":"plan"}`)
    );
    expect(answers()).toEqual([WHOLE]);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: WHOLE, state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await flush();
    expect(answers()).toEqual([WHOLE]);
  } finally {
    bar.restore();
  }
});

test("the steps fold to one line once the answer's words start, and a click opens them", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "call", { call: 1, label: "Read DEMO-15", state: "done", step: 1 });
    await give(bar, "run-1", "call", { call: 1, label: "Read DEMO-7", state: "done", step: 2 });
    const steps = () => runView().querySelector<HTMLElement>("[data-plan-steps]");
    expect(steps()?.querySelector("ul")?.textContent).toContain("Read DEMO-15");
    await give(bar, "run-1", "text", { text: FIRST });
    const shown = steps();
    if (shown === null) throw new Error("the card shows no steps");
    const fold = within(shown).getByRole("button", { name: "read 2 items" });
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    expect(shown.querySelector("ul")).toBeNull();
    expect(runView().querySelector("[data-plan-working]")).toBeNull();
    await bar.user.click(fold);
    expect(shown.querySelector("ul")?.textContent).toContain("Read DEMO-7");
  } finally {
    bar.restore();
  }
});

test("a finished answer ends with Done alone, with no level and no count of model calls", async () => {
  const bar = openBar();
  const foot = () => runView().querySelector<HTMLElement>("[data-run-foot]");
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: WHOLE });
    expect(foot()).toBeNull();
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      reply: WHOLE,
      state: "done",
      used: { calls: 5, tokens: 12_000, working_ms: 14_000 },
    });
    await give(bar, "run-1", "reply", { items: [], text: WHOLE });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(foot()?.textContent).toBe("Done");
    const answer = runView().querySelector("[data-plan-answer]");
    expect(answer?.compareDocumentPosition(foot() as Node)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  } finally {
    bar.restore();
  }
});

test("an answer that asks the person a question ends with Waits for your answer", async () => {
  const bar = openBar();
  const foot = () => runView().querySelector<HTMLElement>("[data-run-foot]");
  const asked = "Two issues match. Which one do you mean, DEMO-3 or DEMO-4?";
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: asked });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), reply: asked, state: "done" });
    await give(bar, "run-1", "reply", { items: [], text: asked });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    expect(foot()?.textContent).toBe("Waits for your answer");
  } finally {
    bar.restore();
  }
});

test("the question is a bubble of the person's own words, its You for a screen reader", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    const turn = runView().querySelector<HTMLElement>("[data-plan-turn]");
    expect(turn?.querySelector("h2")?.textContent).toBe(ASKED);
    expect(turn?.querySelector(".sr-only")?.textContent).toBe("You");
    expect(turn?.className).toContain("w-fit");
  } finally {
    bar.restore();
  }
});

test("a table in an answer's words lets each cell wrap down to 6em, so three columns fit the docked panel", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    const table =
      "| CRDT | What it stores | One use |\n| --- | --- | --- |\n| G-Counter (grow-only counter) | A map of replica ID to count | Page views |";
    await give(bar, "run-1", "text", { text: table });
    await give(bar, "run-1", "reply", { items: [], text: table });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    const words = runView().querySelector("[data-plan-answer] table")?.closest("[data-plan-words]");
    expect(words?.className.split(/\s+/u)).toContain(
      "[&_:is(th,td)>p]:min-w-[max(1em,min(var(--proof-cell-line,0px),6em))]!"
    );
  } finally {
    bar.restore();
  }
});

test("on a phone the bar's run head gives its title the whole first line, and its buttons the line under it", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    const head = document.querySelector<HTMLElement>("[data-plan-head]");
    expect(head?.className.split(/\s+/u)).toContain("flex-wrap");
    expect(head?.querySelector("h2")?.className.split(/\s+/u)).toContain("max-md:basis-full");
  } finally {
    bar.restore();
  }
});

test("a code block wider than the answer marks each side it can still scroll to", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "reply", {
      text: 'A counter:\n\n```ts\nconst counts = new Map<string, number>([["a", 1]]);\n```',
    });
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done" });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    await flush();
    const pre = runView().querySelector<HTMLElement>("[data-plan-words] pre");
    if (pre === null) throw new Error("the answer draws no code block");
    const scrolledTo = (left: number) => {
      Object.defineProperties(pre, {
        clientWidth: { configurable: true, value: 345 },
        scrollLeft: { configurable: true, value: left },
        scrollWidth: { configurable: true, value: 560 },
      });
      pre.dispatchEvent(new Event("scroll"));
      return pre.dataset.more;
    };
    expect(scrolledTo(0)).toBe("right");
    expect(scrolledTo(100)).toBe("left right");
    expect(scrolledTo(215)).toBe("left");
  } finally {
    bar.restore();
  }
});

test("an answer that streams in many pieces watches the size of its words with one observer", async () => {
  const before = globalThis.ResizeObserver;
  let made = 0;
  const watching = new Set<object>();
  globalThis.ResizeObserver = class {
    disconnect() {
      watching.delete(this);
    }
    observe(target: Element) {
      if (!target.hasAttribute("data-plan-words")) return;
      made += 1;
      watching.add(this);
    }
    unobserve() {}
  } as unknown as typeof ResizeObserver;
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "text", { text: "Two " });
    await flush();
    const first = made;
    for (const piece of ["are ", "open ", "now."]) {
      await give(bar, "run-1", "text", { text: piece });
    }
    await flush();
    expect(runView().querySelector("[data-plan-words]")?.textContent).toBe("Two are open now.");
    expect(made).toBe(first);
    expect(watching.size).toBe(1);
  } finally {
    bar.restore();
    globalThis.ResizeObserver = before;
  }
});
