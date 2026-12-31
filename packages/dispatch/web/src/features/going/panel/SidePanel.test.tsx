import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { BLOCK_ID_ATTRIBUTE, DOCUMENT_REF_ATTRIBUTE } from "../../doc/block-id";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { changePlan, planRow } from "../plan-card/plan-fixture";
import type { RunContext } from "../plan-card/run-api";
import type { RunLevel } from "../RunControls";
import {
  answered,
  flush,
  openShell,
  panel,
  panelBox,
  planned,
  runsStarted,
  type Shell,
} from "./panel-fixture";
import { askInPanel, panelState } from "./panel-store";

const CONTEXT = {
  block: "",
  blocks: [],
  issue: "DEMO-1",
  issues: [],
  path: "/issues/DEMO-1",
  project: "DEMO",
  selection: "",
  session: "",
};

const ASKED = "what is open on DEMO-1";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
});

async function askAtTheSide(words = ASKED, level?: RunLevel): Promise<void> {
  await flush();
  act(() =>
    askInPanel({ level, line: "ask", place: { context: CONTEXT, scope: undefined }, words })
  );
  await flush();
}

test("a question given to the panel runs once as an Ask and shows the conversation", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    expect(runsStarted(shell)).toEqual([
      { context: CONTEXT, level: "standard", line: "ask", words: ASKED },
    ]);
    expect(within(panel()).getByTestId("plan-run")).toBeTruthy();
    expect(panel().textContent).toContain(ASKED);
  } finally {
    shell.restore();
  }
});

test("a second question given to the panel while it shows the first opens the second's run", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await askAtTheSide("what is open on DEMO-2");
    expect(runsStarted(shell)).toEqual([
      { context: CONTEXT, level: "standard", line: "ask", words: ASKED },
      { context: CONTEXT, level: "standard", line: "ask", words: "what is open on DEMO-2" },
    ]);
    expect(panel().querySelector("h2")?.textContent).toBe("what is open on DEMO-2");
    expect(panel().textContent).not.toContain("Two are open.");
  } finally {
    shell.restore();
  }
});

test("the panel shows the answer with a link to the item it used", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    const link = within(panel()).getByRole("link", { name: /DEMO-7/u });
    expect(link.getAttribute("href")).toContain("DEMO-7");
  } finally {
    shell.restore();
  }
});

test("the panel shows a table between two paragraphs of the answer", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(
      shell,
      "run-1",
      "Three are open in Core, and two of them wait for a reviewer.\n\n| Issue | State | Priority |\n| --- | --- | --- |\n| DEMO-7 | In review | P1 |\n\nDEMO-7 is the oldest of the three."
    );
    expect(within(panel()).getAllByRole("table").length).toBe(1);
    expect(within(panel()).getAllByRole("row").length).toBe(2);
  } finally {
    shell.restore();
  }
});

test("the panel shows a table in the answer as a table", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "| Issue | Open |\n| --- | --- |\n| DEMO-7 | yes |");
    expect(within(panel()).getAllByRole("table").length).toBe(1);
  } finally {
    shell.restore();
  }
});

test("the panel shows the plan of a follow-up that asks for a change", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(panelBox());
    await shell.user.paste("set DEMO-15 to P1");
    await shell.user.keyboard("{Enter}");
    await flush();
    await planned(shell, "run-2", changePlan([planRow(0)], { run: "run-2" }));
    expect(within(panel()).getByRole("region", { name: "Plan" })).toBeTruthy();
    expect(runsStarted(shell).length).toBe(2);
  } finally {
    shell.restore();
  }
});

test("a question the bar hands over at Deep runs at Deep, and so does its follow-up", async () => {
  const shell = openShell();
  try {
    await askAtTheSide(ASKED, "deep");
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(panelBox());
    await shell.user.paste("and which waits longest");
    await shell.user.keyboard("{Enter}");
    await flush();
    const levels = runsStarted(shell).map((one) => (one as { level?: string }).level);
    expect(levels).toEqual(["deep", "deep"]);
  } finally {
    shell.restore();
  }
});

test("a control widens the panel to the whole content area and another docks it back", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    expect(panel().getAttribute("data-width")).toBe("side");
    await shell.user.click(screen.getByRole("button", { name: "Widen to the whole page" }));
    expect(panel().getAttribute("data-width")).toBe("wide");
    expect(panelState().width).toBe("wide");
    await shell.user.click(screen.getByRole("button", { name: "Dock at the side" }));
    expect(panel().getAttribute("data-width")).toBe("side");
  } finally {
    shell.restore();
  }
});

test("widening keeps the conversation and the words not yet sent", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(panelBox());
    await shell.user.paste("a follow-up not sent");
    await shell.user.click(screen.getByRole("button", { name: "Widen to the whole page" }));
    expect(panelBox().value).toBe("a follow-up not sent");
    expect(panel().textContent).toContain("Two are open.");
  } finally {
    shell.restore();
  }
});

test("the panel is no modal dialog, so the page beside it stays usable", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    expect(panel().getAttribute("aria-modal")).toBeNull();
    const field = screen.getByRole("textbox", { name: "A field on the page" });
    await shell.user.click(field);
    expect(document.activeElement).toBe(field);
  } finally {
    shell.restore();
  }
});

test("a link in the answer opens its item in the page and the panel keeps the conversation", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await shell.user.click(within(panel()).getByRole("link", { name: /DEMO-7/u }));
    await flush();
    expect(screen.getByTestId("page").textContent).toContain("DEMO-7");
    expect(panel().textContent).toContain("Two are open");
  } finally {
    shell.restore();
  }
});

test("the next question from the panel uses the page the person opened from it", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await shell.user.click(within(panel()).getByRole("link", { name: /DEMO-7/u }));
    await flush();
    await shell.user.click(panelBox());
    await shell.user.paste("what holds this up");
    await shell.user.keyboard("{Enter}");
    await flush();
    const second = runsStarted(shell).at(-1) as { context: { issue: string; path: string } };
    expect(second.context.issue).toBe("DEMO-7");
    expect(second.context.path).toBe("/issues/DEMO-7");
  } finally {
    shell.restore();
  }
});

test("Close leaves the page with no panel", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await shell.user.click(screen.getByRole("button", { name: "Close the panel" }));
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
  } finally {
    shell.restore();
  }
});

test("New leaves the conversation and asks for the next question", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(screen.getByRole("button", { name: "New conversation" }));
    expect(panel().textContent).not.toContain("Two are open.");
    expect(screen.queryByTestId("going-side-panel")).not.toBeNull();
  } finally {
    shell.restore();
  }
});

test("the panel's head links to History", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    const link = within(panel()).getByRole("link", { name: "History" });
    expect(link.getAttribute("href")).toBe("/command-bar");
  } finally {
    shell.restore();
  }
});

function selectOnThePage(words: readonly string[], from: number, to: number): void {
  const article = document.createElement("article");
  article.setAttribute(DOCUMENT_REF_ATTRIBUTE, "dispatch://DEMO-1/spec");
  screen.getByTestId("page").append(article);
  const blocks = words.map((text, at) => {
    const paragraph = document.createElement("p");
    paragraph.setAttribute(BLOCK_ID_ATTRIBUTE, `r${at + 1}`);
    paragraph.textContent = text;
    return paragraph;
  });
  article.append(...blocks);
  const first = blocks[0]?.firstChild;
  const last = blocks.at(-1)?.firstChild;
  if (first == null || last == null) throw new Error("the page holds no selected text");
  const range = document.createRange();
  range.setStart(first, from);
  range.setEnd(last, to);
  act(() => {
    window.getSelection()?.removeAllRanges();
    window.getSelection()?.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  });
}

async function askFromThePanel(shell: Shell, words: string): Promise<RunContext> {
  await shell.user.click(panelBox());
  await shell.user.paste(words);
  await shell.user.keyboard("{Enter}");
  await flush();
  return (runsStarted(shell).at(-1) as { context: RunContext }).context;
}

test("a question from the panel carries the text selected on the page and its blocks, and the page opened from the panel replaces them", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    selectOnThePage(["The ferry leaves at noon.", "It returns at dusk."], 4, 10);
    expect(within(panel()).getByTestId("going-panel-chip").textContent).toMatch(
      /^the selection “ferry leaves at noon\. ?It returns”$/u
    );
    const selected = await askFromThePanel(shell, "file this");
    expect(selected.blocks).toEqual(["dispatch://DEMO-1/spec#b-r1", "dispatch://DEMO-1/spec#b-r2"]);
    expect(selected.block).toBe("dispatch://DEMO-1/spec#b-r1");
    expect(selected.selection.replace(/\s+/gu, " ")).toMatch(
      /^ferry leaves at noon\. ?It returns$/u
    );
    await answered(shell, "run-2", "Filed DEMO-7.");
    await shell.user.click(within(panel()).getByRole("link", { name: /DEMO-7/u }));
    await flush();
    const moved = await askFromThePanel(shell, "what holds this up");
    expect(moved.path).toBe("/issues/DEMO-7");
    expect(moved.blocks).toEqual([]);
    expect(moved.block).toBe("");
    expect(moved.selection).toBe("");
  } finally {
    window.getSelection()?.removeAllRanges();
    shell.restore();
  }
});
