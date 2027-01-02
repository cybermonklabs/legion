import {
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  jest,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError } from "../../../api/client";
import { readAppStyles } from "../../../theme/read-app-styles";
import { BLOCK_ID_ATTRIBUTE, DOCUMENT_REF_ATTRIBUTE } from "../../doc/block-id";
import type { RunLevel } from "../../going/run-states";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { KEPT_SEND_RESUME_MS } from "../../writes/write-storage";
import { STOPPING_LABEL } from "../../writes/write-words";
import { CONVERSATION_GONE } from "../history/history-route";
import { openGoingRun } from "../open-ask";
import {
  ASKER,
  answered,
  flush,
  give,
  openShell,
  panel,
  panelBox,
  planned,
  runOf,
  type Shell,
  searchBox,
  startKeys,
  startsSent,
} from "../plan-card/plan-bar-fixture";
import { changePlan, changeRun, commentCall, planRow } from "../plan-card/plan-fixture";
import { APPROVAL_KEPT } from "../plan-card/result-words";
import type { ChangeRun, RunContext } from "../plan-card/run-api";
import { keptRun } from "../plan-card/run-store";
import { PANEL_AT_SIDE, PANEL_COVERS_QUERY, SHELL_BESIDE_PANEL } from "./panel-covers";
import { askInPanel, keepAtSide, panelState } from "./panel-store";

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

function rect(top: number, height: number): DOMRect {
  return {
    bottom: top + height,
    height,
    left: 0,
    right: 400,
    toJSON: () => ({}),
    top,
    width: 400,
    x: 0,
    y: top,
  };
}

async function followUp(shell: ReturnType<typeof openShell>, words: string): Promise<void> {
  await shell.user.click(panelBox());
  await shell.user.paste(words);
  await shell.user.keyboard("{Enter}");
  await flush();
}

function storedTab(): ReadonlyMap<string, string> {
  const stored = new Map<string, string>();
  for (let at = 0; at < window.sessionStorage.length; at += 1) {
    const key = window.sessionStorage.key(at);
    if (key !== null) stored.set(key, window.sessionStorage.getItem(key) ?? "");
  }
  return stored;
}

async function askAtTheSide(words = ASKED, level?: RunLevel): Promise<void> {
  await flush();
  act(() =>
    askInPanel({
      level,
      line: "ask",
      mode: undefined,
      place: { context: CONTEXT, scope: undefined },
      words,
    })
  );
  await flush();
}

function panelApprovals(): string {
  return (
    within(panel()).getByTestId("run-controls").querySelector("[data-run-mode]")?.textContent ?? ""
  );
}

async function firstWordsInPanel(shell: Shell, words: string): Promise<void> {
  await shell.user.click(panelBox());
  await shell.user.paste(words);
  await shell.user.keyboard("{Enter}");
  await flush();
}

test("a first question whose answer is lost is sent again under the same key, once, by its Retry", async () => {
  const shell = openShell();
  const start = shell.answers.get("POST /api/v2/going-runs");
  shell.answers.set("POST /api/v2/going-runs", () => {
    throw new TypeError("the connection was lost");
  });
  try {
    await askAtTheSide();
    if (start !== undefined) shell.answers.set("POST /api/v2/going-runs", start);
    const retry = within(panel()).getByRole("button", { name: /^(Retry|Try again)$/u });
    await shell.user.click(retry);
    await flush();
    const [first, second] = startKeys(shell);
    expect(first).toBeString();
    expect(second).toBe(first);
    expect(startKeys(shell)).toHaveLength(2);
  } finally {
    shell.restore();
  }
});

test("a question given to the panel runs once as an Ask and shows the conversation", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    expect(startsSent(shell)).toEqual([
      { context: CONTEXT, level: "standard", line: "ask", mode: "ask", words: ASKED },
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
    expect(startsSent(shell)).toEqual([
      { context: CONTEXT, level: "standard", line: "ask", mode: "ask", words: ASKED },
      {
        context: CONTEXT,
        level: "standard",
        line: "ask",
        mode: "ask",
        words: "what is open on DEMO-2",
      },
    ]);
    expect(panel().querySelector("h2")?.textContent).toBe("what is open on DEMO-2");
    expect(panel().textContent).not.toContain("Two are open.");
  } finally {
    shell.restore();
  }
});

test("words typed in the panel while its run works wait in a bubble and go when the run ends", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await followUp(shell, "and who owns it?");
    const waiting = panel().querySelector<HTMLElement>("[data-queued-words]");
    expect(waiting?.textContent).toContain("and who owns it?");
    expect(waiting?.textContent).toContain("Sends when this run ends");
    expect(startsSent(shell)).toHaveLength(1);
    await answered(shell, "run-1", "Two are open.");
    await flush();
    expect(startsSent(shell)).toEqual([
      expect.objectContaining({ words: ASKED }),
      expect.objectContaining({ continues: "run-1", words: "and who owns it?" }),
    ]);
    expect(panel().querySelector("[data-queued-words]")).toBeNull();
  } finally {
    shell.restore();
  }
});

async function wordsWaitAtTheSide(shell: Shell): Promise<void> {
  await askAtTheSide();
  await followUp(shell, "and who owns it?");
  expect(panel().querySelector("[data-queued-words]")?.textContent).toContain("and who owns it?");
}

async function firstRunBackAtTheSide(shell: Shell): Promise<void> {
  const kept = keptRun("run-1");
  expect(kept?.draft).toBe("and who owns it?");
  if (kept !== undefined) act(() => keepAtSide(kept));
  await flush();
  expect(panelBox().value).toBe("and who owns it?");
  expect(panel().querySelector("[data-queued-words]")).toBeNull();
  await answered(shell, "run-1", "Two are open.");
  await flush();
  expect(startsSent(shell).filter((one) => Reflect.get(one as object, "continues"))).toEqual([]);
  expect(panelBox().value).toBe("and who owns it?");
}

for (const [way, leave] of [
  ["New", "New conversation"],
  ["Close", "Close the panel"],
] as const) {
  test(`${way} while words wait for the run's end sends nothing and keeps them in that conversation's box`, async () => {
    const shell = openShell();
    try {
      await wordsWaitAtTheSide(shell);
      await shell.user.click(within(panel()).getByRole("button", { name: leave }));
      await flush();
      await firstRunBackAtTheSide(shell);
    } finally {
      shell.restore();
    }
  });
}

test("a new question given to the panel while words wait keeps them in the first conversation's box", async () => {
  const shell = openShell();
  try {
    await wordsWaitAtTheSide(shell);
    await askAtTheSide("what is open on DEMO-2");
    await flush();
    expect(startsSent(shell)).toHaveLength(2);
    expect(panelBox().value).toBe("");
    await firstRunBackAtTheSide(shell);
  } finally {
    shell.restore();
  }
});

test("an answer that ends in the panel while the person types in the bar's box leaves the focus in the bar", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await shell.user.click(searchBox());
    expect(document.activeElement).toBe(searchBox());
    await answered(shell, "run-1", "Two are open. Do you want the older one?");
    expect(document.activeElement).toBe(searchBox());
  } finally {
    shell.restore();
  }
});

test("an answer that ends in the panel while the focus is in the panel puts it in the panel's box", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    const view = within(panel()).getByTestId("plan-run");
    act(() => view.focus());
    await answered(shell, "run-1", "Two are open. Do you want the older one?");
    expect(document.activeElement).toBe(panelBox());
  } finally {
    shell.restore();
  }
});

async function backAtTheSide(shell: Shell, focusBefore: () => void): Promise<void> {
  await flush();
  shell.runs.set("run-1", changeRun({ id: "run-1", line: "ask", state: "done", words: ASKED }));
  act(() => {
    keepAtSide({
      draft: "",
      earlier: [],
      id: "run-1",
      login: ASKER,
      place: { context: CONTEXT, scope: undefined },
      typed: "",
    });
    focusBefore();
  });
  await flush();
}

test("a conversation that comes back at the side while the person types in the bar's box leaves the focus in the bar", async () => {
  const shell = openShell();
  try {
    await backAtTheSide(shell, () => searchBox().focus());
    expect(within(panel()).getByTestId("plan-run").textContent).toContain(ASKED);
    expect(document.activeElement).toBe(searchBox());
  } finally {
    shell.restore();
  }
});

test("a conversation opened at the side from a button puts the focus in the panel's box", async () => {
  const shell = openShell();
  const opener = document.createElement("button");
  document.body.append(opener);
  try {
    await backAtTheSide(shell, () => opener.focus());
    expect(document.activeElement).toBe(panelBox());
  } finally {
    opener.remove();
    shell.restore();
  }
});

test("an approved plan that waits at the side while changes are off says the approval is kept", async () => {
  const approved = changePlan([{ ...planRow(0), state: "approved" as const }], {
    state: "approved",
  });
  const shell = openShell({
    bar: false,
    canChange: false,
    saved: [changeRun({ id: "run-1", plan: approved, state: "queued", words: ASKED })],
  });
  try {
    act(() => {
      keepAtSide({
        draft: "",
        earlier: [],
        id: "run-1",
        login: ASKER,
        place: { context: CONTEXT, scope: undefined },
        typed: ASKED,
      });
    });
    await flush();
    const view = within(panel()).getByTestId("plan-run");
    expect(view.querySelector("[data-plan-foot]")?.textContent).toBe(APPROVAL_KEPT);
    expect(view.textContent).not.toContain("Making the change");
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
    expect(startsSent(shell).length).toBe(2);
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
    const levels = startsSent(shell).map((one) => (one as { level?: string }).level);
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
  const shell = openShell({ bar: false });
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
    const second = startsSent(shell).at(-1) as { context: { issue: string; path: string } };
    expect(second.context.issue).toBe("DEMO-7");
    expect(second.context.path).toBe("/issues/DEMO-7");
  } finally {
    shell.restore();
  }
});

interface Started {
  readonly context: RunContext;
  readonly words: string;
}

async function toAnotherPage(shell: Shell): Promise<void> {
  await shell.user.click(screen.getByRole("link", { name: "Another page" }));
  await flush();
}

test("words that wait for a run's end go with the page they were typed on, not the page open when they leave", async () => {
  const shell = openShell({ bar: false });
  try {
    await askAtTheSide();
    await followUp(shell, "set this issue to P1");
    await toAnotherPage(shell);
    expect(startsSent(shell)).toHaveLength(1);
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await flush();
    const second = startsSent(shell).at(-1) as Started;
    expect([second.words, second.context.issue, second.context.path]).toEqual([
      "set this issue to P1",
      "DEMO-1",
      "/issues/DEMO-1",
    ]);
  } finally {
    shell.restore();
  }
});

test("waiting words from two pages go as two follow-ups in the order typed, each with its page, the later after the earlier's run", async () => {
  const shell = openShell({ bar: false });
  try {
    await askAtTheSide();
    await followUp(shell, "set this issue to P1");
    await toAnotherPage(shell);
    await followUp(shell, "and close this one");
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await flush();
    const second = startsSent(shell).at(-1) as Started;
    expect(startsSent(shell)).toHaveLength(2);
    expect([second.words, second.context.issue]).toEqual(["set this issue to P1", "DEMO-1"]);
    expect(within(panel()).getByText(/and close this one/u)).toBeTruthy();
    await answered(shell, "run-2", "DEMO-1 is P1 now.");
    await flush();
    const third = startsSent(shell).at(-1) as Started;
    expect(startsSent(shell)).toHaveLength(3);
    expect([third.words, third.context.issue]).toEqual(["and close this one", "DEMO-7"]);
  } finally {
    shell.restore();
  }
});

async function waitOnTwoPages(shell: Shell): Promise<void> {
  await askAtTheSide();
  await followUp(shell, "set this issue to P1");
  await toAnotherPage(shell);
  await followUp(shell, "and close this one");
}

test("when the stop before the waiting words fails, every waiting line comes back to the box", async () => {
  const shell = openShell({ bar: false });
  try {
    await waitOnTwoPages(shell);
    shell.answers.set("PUT /api/v2/going-runs/run-1/state", () => {
      throw new ApiError(500, { code: "INTERNAL", error: "down" });
    });
    await planned(shell, "run-1", changePlan([planRow(0)]));
    await flush();
    expect(startsSent(shell)).toHaveLength(1);
    expect(panelBox().value).toBe("set this issue to P1\nand close this one");
  } finally {
    shell.restore();
  }
});

test("waiting lines of another page outlive a failed start of the line before them and go after its Try again", async () => {
  const shell = openShell({ bar: false });
  try {
    await waitOnTwoPages(shell);
    const makes = shell.answers.get("POST /api/v2/going-runs");
    let posts = 0;
    shell.answers.set("POST /api/v2/going-runs", (body) => {
      posts += 1;
      if (posts === 1) throw new TypeError("Failed to fetch");
      return makes?.(body);
    });
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await flush();
    await shell.user.click(within(panel()).getByRole("button", { name: /^(Retry|Try again)$/u }));
    await flush();
    await answered(shell, "run-2", "DEMO-1 is P1 now.");
    await flush();
    const last = startsSent(shell).at(-1) as Started;
    expect(startsSent(shell)).toHaveLength(4);
    expect([last.words, last.context.issue]).toEqual(["and close this one", "DEMO-7"]);
  } finally {
    shell.restore();
  }
});

test("after a failed start, Try again keeps the page it was sent from, and new words go with the page open when they are typed", async () => {
  const shell = openShell({ bar: false });
  try {
    shell.answers.set("POST /api/v2/going-runs", () => {
      throw new ApiError(500, { code: "INTERNAL", error: "down" });
    });
    await askAtTheSide();
    await toAnotherPage(shell);
    await shell.user.click(within(panel()).getByRole("button", { name: /^(Retry|Try again)$/u }));
    await flush();
    expect((startsSent(shell).at(-1) as Started).context.issue).toBe("DEMO-1");
    await followUp(shell, "what holds this up");
    const last = startsSent(shell).at(-1) as Started;
    expect([last.words, last.context.issue]).toEqual(["what holds this up", "DEMO-7"]);
  } finally {
    shell.restore();
  }
});

test("Continue after a Stop of a waiting line's start that had no run yet keeps the later page's line waiting", async () => {
  const shell = openShell({ bar: false });
  try {
    await waitOnTwoPages(shell);
    const makes = shell.answers.get("POST /api/v2/going-runs");
    const held = Promise.withResolvers<void>();
    let posts = 0;
    shell.answers.set("POST /api/v2/going-runs", (body) => {
      posts += 1;
      return posts === 1 ? held.promise.then(() => makes?.(body)) : makes?.(body);
    });
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await flush();
    await shell.user.click(within(panel()).getByRole("button", { name: "Stop" }));
    await flush();
    await act(async () => held.resolve());
    await flush();
    await shell.user.click(within(panel()).getByRole("button", { name: "Continue" }));
    await flush();
    await answered(shell, "run-3", "DEMO-1 is P1 now.");
    await flush();
    const last = startsSent(shell).at(-1) as Started;
    expect(startsSent(shell)).toHaveLength(4);
    expect([last.words, last.context.issue]).toEqual(["and close this one", "DEMO-7"]);
  } finally {
    shell.restore();
  }
});

test("a follow-up at the side whose chip the person can no longer see says so, and Ask without it drops the chip for this and later follow-ups", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    await flush();
    const makes = shell.answers.get("POST /api/v2/going-runs");
    shell.answers.set("POST /api/v2/going-runs", (body) => {
      if ((body as Started).context.project === "DEMO")
        throw new ApiError(404, { code: "PROJECT_NOT_FOUND", error: "project not found" });
      return makes?.(body);
    });
    await followUp(shell, "and close DEMO-7");
    const notice = within(panel())
      .getAllByText("You can no longer see DEMO, so this request cannot use it.")
      .filter((one) => one.getAttribute("role") !== "status");
    expect(notice).toHaveLength(1);
    expect(within(panel()).getByTestId("search-scope").textContent).toContain("DEMO");
    await shell.user.click(within(panel()).getByRole("button", { name: "Ask without DEMO" }));
    await flush();
    expect(within(panel()).queryByTestId("search-scope")).toBeNull();
    await answered(shell, "run-2", "DEMO-7 is closed.");
    await flush();
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("DEMO-7 is closed.");
    await followUp(shell, "and DEMO-10 too");
    const sent = startsSent(shell) as readonly Started[];
    expect(sent.map((one) => [one.words, one.context.project, one.context.issue])).toEqual([
      [ASKED, "DEMO", "DEMO-1"],
      ["and close DEMO-7", "DEMO", "DEMO-1"],
      ["and close DEMO-7", "", ""],
      ["and DEMO-10 too", "", ""],
    ]);
  } finally {
    shell.restore();
  }
});

test("once Dispatch no longer shows the conversation's runs, the panel's title names none of their words", async () => {
  const shell = openShell();
  const title = () => panel().querySelector("h2")?.textContent;
  try {
    await askAtTheSide("What are the priorities?");
    await answered(shell, "run-1", "DEMO-7 first.");
    await followUp(shell, "and which are late?");
    await answered(shell, "run-2", "DEMO-10 is late.");
    expect(title()).toBe("What are the priorities?");
    shell.runs.delete("run-1");
    shell.runs.delete("run-2");
    await shell.readAll();
    expect(panel().textContent).toContain(CONVERSATION_GONE);
    expect(panel().textContent).not.toContain("What are the priorities?");
    expect(panel().textContent).not.toContain("and which are late?");
    expect(title()).toBe("Command bar");
  } finally {
    shell.restore();
  }
});

test("Close leaves the page with no panel and puts the focus on the page, as Esc does", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await shell.user.click(screen.getByRole("button", { name: "Close the panel" }));
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
    expect(document.activeElement).toBe(screen.getByTestId("page"));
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

test("a new conversation takes a first question typed in the panel's box", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(screen.getByRole("button", { name: "New conversation" }));
    expect(panel().textContent).not.toContain("Asking…");
    await shell.user.click(panelBox());
    await shell.user.paste("what waits on DEMO-3");
    expect(panelBox().value).toBe("what waits on DEMO-3");
    await shell.user.keyboard("{Enter}");
    await flush();
    const asked = startsSent(shell).at(-1) as {
      context: { issue: string };
      level: string;
      line: string;
      words: string;
    };
    expect(startsSent(shell).length).toBe(2);
    expect([asked.context.issue, asked.level, asked.line, asked.words]).toEqual([
      "DEMO-1",
      "standard",
      "do",
      "what waits on DEMO-3",
    ]);
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("what waits on DEMO-3");
    expect(panelBox().value).toBe("");
  } finally {
    shell.restore();
  }
});

test("a first question typed in the panel goes in the saved mode that its control shows", async () => {
  const shell = openShell({ savedMode: "auto_review" });
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(screen.getByRole("button", { name: "New conversation" }));
    await flush();
    expect(panelApprovals()).toBe("Approvals: Auto-review");
    await firstWordsInPanel(shell, "what waits on DEMO-3");
    expect(startsSent(shell).at(-1)).toEqual(
      expect.objectContaining({ mode: "auto_review", words: "what waits on DEMO-3" })
    );
    expect(panelApprovals()).toBe("Approvals: Auto-review");
  } finally {
    shell.restore();
  }
});

test("Ask chosen in the panel before its first question goes with it", async () => {
  const shell = openShell({ savedMode: "auto_review" });
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(screen.getByRole("button", { name: "New conversation" }));
    await flush();
    await shell.user.click(within(panel()).getByRole("button", { name: /Approvals/u }));
    await shell.user.click(screen.getByRole("radio", { name: /^Ask/u }));
    await flush();
    expect(panelApprovals()).toBe("Approvals: Ask");
    await firstWordsInPanel(shell, "what waits on DEMO-3");
    expect(startsSent(shell).at(-1)).toEqual(
      expect.objectContaining({ mode: "ask", words: "what waits on DEMO-3" })
    );
    expect(panelApprovals()).toBe("Approvals: Ask");
  } finally {
    shell.restore();
  }
});

test("Shift+Enter in a new conversation's box makes a new line and sends nothing", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await shell.user.click(screen.getByRole("button", { name: "New conversation" }));
    await shell.user.click(panelBox());
    await shell.user.keyboard("first line{Shift>}{Enter}{/Shift}second line");
    await flush();
    expect(panelBox().value).toBe("first line\nsecond line");
    expect(startsSent(shell).length).toBe(1);
  } finally {
    shell.restore();
  }
});

test("a conversation opened from History lands on its end, where its newest state and its next step are", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const restore = resizableView({ above: 120, high: 600, reach: 1800, wide: 400 });
  try {
    await flush();
    const rows = [0, 1, 2, 3, 4, 5, 6, 7].map((at) => planRow(at));
    shell.runs.set(
      "run-1",
      changeRun({
        id: "run-1",
        line: "do",
        plan: changePlan(rows, { state: "approved" }),
        state: "stopped",
        stop_reason: "SESSION_ENDED: the person this run acts for signed out",
        words: "move the eight ferry issues to the winter board",
      })
    );
    act(() =>
      keepAtSide({
        draft: "",
        earlier: [],
        id: "run-1",
        login: ASKER,
        place: { context: CONTEXT, scope: undefined },
        typed: "move the eight ferry issues to the winter board",
      })
    );
    await flush();
    await act(async () => {
      resizes.grow();
    });
    const view = within(panel()).getByTestId("plan-run");
    expect(view.querySelector("[data-plan-end]")).not.toBeNull();
    expect(view.scrollTop).toBe(1800);
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("a question the bar gives the panel stands at the top of the view while its long answer comes in", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const restore = resizableView({ above: 0, high: 600, reach: 1800, wide: 400 });
  try {
    await askAtTheSide();
    await give(shell, "run-1", "text", {
      text: "DEMO-7 is in progress with ben@example.com, and DEMO-10 waits in triage.",
    });
    await act(async () => {
      resizes.grow();
    });
    expect(within(panel()).getByTestId("plan-run").scrollTop).toBe(0);
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("a conversation continued from History shows its earlier turns, and a follow-up continues its newest", async () => {
  const shell = openShell();
  try {
    await flush();
    shell.runs.set(
      "run-1",
      changeRun({ id: "run-1", line: "ask", state: "done", words: "what is open on DEMO-1" })
    );
    shell.runs.set(
      "run-2",
      changeRun({ id: "run-2", line: "ask", state: "done", words: "and which waits longest" })
    );
    act(() =>
      keepAtSide({
        draft: "",
        earlier: ["run-1"],
        id: "run-2",
        login: ASKER,
        place: { context: CONTEXT, scope: undefined },
        typed: "and which waits longest",
      })
    );
    await flush();
    const earlier = panel().querySelector('[data-plan-earlier="run-1"]');
    expect(earlier?.textContent).toContain("what is open on DEMO-1");
    expect(within(panel()).getByTestId("plan-run").textContent).toContain(
      "and which waits longest"
    );
    await shell.user.click(panelBox());
    await shell.user.paste("who holds it");
    await shell.user.keyboard("{Enter}");
    await flush();
    expect((startsSent(shell).at(-1) as { continues?: string }).continues).toBe("run-2");
    await answered(shell, "run-3", "Nobody holds it yet.");
    expect(panel().querySelector("[data-plan-carried]")?.textContent).toBeUndefined();
  } finally {
    shell.restore();
  }
});

test("the panel shows the level beside its box, and a follow-up runs at the level picked there", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(within(panel()).getByRole("button", { name: "Level: Standard" }));
    await shell.user.click(
      within(screen.getByRole("radiogroup", { name: "Level" })).getByRole("radio", {
        name: /^Deep/u,
      })
    );
    expect(within(panel()).getByRole("button", { name: "Level: Deep" })).toBeTruthy();
    await shell.user.click(panelBox());
    await shell.user.paste("and which waits longest");
    await shell.user.keyboard("{Enter}");
    await flush();
    expect((startsSent(shell).at(-1) as { level?: string }).level).toBe("deep");
  } finally {
    shell.restore();
  }
});

test("the panel's box grows with its words where the browser cannot size it to its text", async () => {
  const shell = openShell();
  const css = Object.getOwnPropertyDescriptor(globalThis, "CSS");
  Object.defineProperty(globalThis, "CSS", {
    configurable: true,
    value: { supports: () => false },
    writable: true,
  });
  try {
    await askAtTheSide();
    const box = panelBox();
    Object.defineProperty(box, "scrollHeight", { configurable: true, get: () => 96 });
    await shell.user.click(box);
    await shell.user.keyboard("one{Shift>}{Enter}{/Shift}two{Shift>}{Enter}{/Shift}three");
    expect(box.style.height).toBe("98px");
  } finally {
    if (css === undefined) Reflect.deleteProperty(globalThis, "CSS");
    else Object.defineProperty(globalThis, "CSS", css);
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
  return (startsSent(shell).at(-1) as { context: RunContext }).context;
}

test("a question from the panel carries the text selected on the page and its blocks, and the page opened from the panel replaces them", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open: DEMO-7 and DEMO-10.");
    selectOnThePage(["The ferry leaves at noon.", "It returns at dusk."], 4, 10);
    expect(within(panel()).getByTestId("search-scope").textContent).toMatch(
      /^Acting on the selection “ferry leaves at noon\. ?It returns”$/u
    );
    const selected = await askFromThePanel(shell, "file this");
    expect(selected.blocks).toEqual(["dispatch://DEMO-1/spec#b-r1", "dispatch://DEMO-1/spec#b-r2"]);
    expect(selected.block).toBe("dispatch://DEMO-1/spec#b-r1");
    expect(selected.selection.replace(/\s+/gu, " ")).toMatch(
      /^ferry leaves at noon\. ?It returns$/u
    );
    await answered(shell, "run-2", "Filed DEMO-7.");
    const newest = within(panel())
      .getAllByRole("link", { name: /DEMO-7/u })
      .find((link) => link.closest("[data-plan-earlier]") === null);
    if (newest === undefined) throw new Error("the newest answer has no link to DEMO-7");
    await shell.user.click(newest);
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

test("a follow-up keeps the earlier question and its answer above it, and brings the new question into view", async () => {
  const shell = openShell();
  const place = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled = this.closest<HTMLElement>("[data-testid='plan-run']")?.scrollTop ?? 0;
    if (this.getAttribute("data-testid") === "plan-run") return rect(0, 600);
    if (this.hasAttribute("data-plan-turn")) return rect(800 - scrolled, 40);
    return rect(0, 0);
  });
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    await give(shell, "run-1", "reply", { text: "Two are open." });
    const earlier = panel().querySelector<HTMLElement>('[data-plan-earlier="run-1"]');
    expect(earlier?.querySelector("h2")?.textContent).toBe(ASKED);
    expect(earlier?.querySelector("[data-plan-answer]")?.textContent).toContain("Two are open.");
    expect(panel().querySelector("[data-plan-turn] h2")?.textContent).toBe("which waits longest");
    expect(within(panel()).getByTestId("plan-run").scrollTop).toBe(800);
  } finally {
    place.mockRestore();
    shell.restore();
  }
});

test("a follow-up to the question the bar gave the panel carries that turn and says nothing is left out", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    await answered(shell, "run-2", "DEMO-10 waits longest.");
    expect(startsSent(shell)[1]).toMatchObject({
      continues: "run-1",
      words: "which waits longest",
    });
    expect(panel().querySelector("[data-plan-carried]")?.textContent).toBeUndefined();
    expect(
      panel().querySelector(":scope [data-plan-turn] ~ [data-plan-answer]")?.textContent
    ).toContain("DEMO-10 waits longest.");
  } finally {
    shell.restore();
  }
});

test("a follow-up's answer that grows past the view's end keeps the new question at the top of the view", async () => {
  const shell = openShell();
  const shape: Resizable = { above: 800, high: 600, reach: 300, wide: 400 };
  const restore = resizableView(shape);
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    expect(view.scrollTop).toBe(300);
    shape.above = 900;
    shape.reach = 400;
    view.scrollTop = 400;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    shape.reach = 2000;
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest: it has waited since May." });
    expect(view.scrollTop).toBe(900);
  } finally {
    restore();
    shell.restore();
  }
});

function holdResizes(): { readonly grow: () => void; readonly restore: () => void } {
  const watched: { readonly call: ResizeObserverCallback; readonly nodes: Set<Element> }[] = [];
  const before = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    readonly #entry: { readonly call: ResizeObserverCallback; readonly nodes: Set<Element> };
    constructor(call: ResizeObserverCallback) {
      this.#entry = { call, nodes: new Set() };
      watched.push(this.#entry);
    }
    observe(node: Element): void {
      this.#entry.nodes.add(node);
    }
    unobserve(node: Element): void {
      this.#entry.nodes.delete(node);
    }
    disconnect(): void {
      this.#entry.nodes.clear();
    }
  } as unknown as typeof ResizeObserver;
  return {
    grow: () => {
      for (const entry of watched) {
        if (entry.nodes.size > 0) entry.call([], {} as ResizeObserver);
      }
    },
    restore: () => {
      globalThis.ResizeObserver = before;
    },
  };
}

test("an answer that grows with no new words, as its chips fill in, is still followed to its end", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const shape: Resizable = { above: 800, high: 600, reach: 300, wide: 400 };
  const restore = resizableView(shape);
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest: it has waited since May." });
    const view = within(panel()).getByTestId("plan-run");
    expect(view.scrollTop).toBe(300);
    shape.reach = 2000;
    await act(async () => {
      resizes.grow();
    });
    expect(view.scrollTop).toBe(800);
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

const FOOT_HIGH = 60;

interface Resizable {
  above: number;
  high: number;
  reach: number;
  wide: number;
}

function resizableView(shape: Resizable): () => void {
  const scrolled = new WeakMap<Element, number>();
  Object.defineProperty(HTMLDivElement.prototype, "scrollTop", {
    configurable: true,
    get(this: HTMLDivElement) {
      return scrolled.get(this) ?? 0;
    },
    set(this: HTMLDivElement, value: number) {
      scrolled.set(this, Math.max(0, Math.min(value, shape.reach)));
    },
  });
  Object.defineProperty(HTMLDivElement.prototype, "scrollHeight", {
    configurable: true,
    get: () => shape.reach + shape.high,
  });
  Object.defineProperty(HTMLDivElement.prototype, "clientHeight", {
    configurable: true,
    get: () => shape.high,
  });
  const place = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const view = this.closest<HTMLElement>("[data-testid='plan-run']");
    if (this.getAttribute("data-testid") === "plan-run") {
      return { ...rect(0, shape.high), right: shape.wide, width: shape.wide };
    }
    if (this.hasAttribute("data-plan-turn")) return rect(shape.above - (view?.scrollTop ?? 0), 40);
    if (this.hasAttribute("data-plan-foot")) return rect(shape.high - FOOT_HIGH, FOOT_HIGH);
    return rect(0, 0);
  });
  return () => {
    place.mockRestore();
    Reflect.deleteProperty(HTMLDivElement.prototype, "scrollTop");
    Reflect.deleteProperty(HTMLDivElement.prototype, "scrollHeight");
    Reflect.deleteProperty(HTMLDivElement.prototype, "clientHeight");
  };
}

async function resize(view: HTMLElement, shape: Resizable, resizes: { grow: () => void }) {
  shape.wide = 700;
  shape.high = 900;
  shape.above = 700;
  shape.reach = 650;
  view.scrollTop = Math.min(view.scrollTop, shape.reach);
  await act(async () => {
    view.dispatchEvent(new Event("scroll"));
  });
  await act(async () => {
    resizes.grow();
  });
}

test("a resize of the view while an answer streams is no scroll of the person's, so the view goes on following the new turn", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const shape: Resizable = { above: 800, high: 600, reach: 2000, wide: 400 };
  const restore = resizableView(shape);
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    expect(view.scrollTop).toBe(800);
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest" });
    await resize(view, shape, resizes);
    shape.reach = 2000;
    await give(shell, "run-2", "text", { text: ": it has waited since May." });
    await act(async () => {
      resizes.grow();
    });
    expect(view.scrollTop).toBe(700);
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("growth while the view shows the end of the conversation draws no New reply over it, since nothing new is below", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const shape: Resizable = { above: 800, high: 600, reach: 2000, wide: 400 };
  const restore = resizableView(shape);
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    view.scrollTop = 2000;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest." });
    await act(async () => {
      resizes.grow();
    });
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest: it has waited since May." });
    await act(async () => {
      resizes.grow();
    });
    expect(screen.getByRole("button", { name: "New reply" })).toBeTruthy();
    view.scrollTop = 2000;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("a person who scrolls back to the end of the conversation loses New reply, and the view follows the new output again", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const shape: Resizable = { above: 800, high: 600, reach: 2000, wide: 400 };
  const restore = resizableView(shape);
  const scrollTo = async (view: HTMLElement, top: number) => {
    view.scrollTop = top;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
  };
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    await scrollTo(view, 200);
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest." });
    await act(async () => {
      resizes.grow();
    });
    expect(screen.getByRole("button", { name: "New reply" })).toBeTruthy();
    await scrollTo(view, 2000);
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
    shape.reach = 2600;
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest." });
    await act(async () => {
      resizes.grow();
    });
    expect(view.scrollTop).toBe(2600);
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
    await scrollTo(view, 200);
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest: it has waited since May." });
    await act(async () => {
      resizes.grow();
    });
    await shell.user.click(screen.getByRole("button", { name: "New reply" }));
    expect(view.scrollTop).toBe(800);
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("while the panel follows a reply, the browser's scroll anchoring cannot move the view; it is back once the person reads higher up", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const shape: Resizable = { above: 800, high: 600, reach: 2000, wide: 400 };
  const restore = resizableView(shape);
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    expect(view.style.overflowAnchor).toBe("none");
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest." });
    await act(async () => {
      resizes.grow();
    });
    expect(view.style.overflowAnchor).toBe("");
    await shell.user.click(screen.getByRole("button", { name: "New reply" }));
    expect(view.style.overflowAnchor).toBe("none");
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("a person who scrolls back to the end after the view changed size while they read higher up loses New reply too", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const shape: Resizable = { above: 800, high: 600, reach: 2000, wide: 400 };
  const restore = resizableView(shape);
  const scrollTo = async (view: HTMLElement, top: number) => {
    view.scrollTop = top;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
  };
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    await scrollTo(view, 200);
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest." });
    await act(async () => {
      resizes.grow();
    });
    expect(screen.getByRole("button", { name: "New reply" })).toBeTruthy();
    shape.wide = 700;
    shape.high = 900;
    shape.reach = 1700;
    await act(async () => {
      resizes.grow();
    });
    expect(screen.getByRole("button", { name: "New reply" })).toBeTruthy();
    await scrollTo(view, 1700);
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("New reply over a waiting plan stands above the plan's foot, so it covers none of its words", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const shape: Resizable = { above: 800, high: 600, reach: 2000, wide: 400 };
  const restore = resizableView(shape);
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "set DEMO-15 to P1");
    const view = within(panel()).getByTestId("plan-run");
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await planned(shell, "run-2", changePlan([planRow(0), planRow(1)], { run: "run-2" }));
    await act(async () => {
      resizes.grow();
    });
    const pill = panel().querySelector<HTMLElement>("[data-new-reply]")?.parentElement;
    expect(pill?.style.bottom).toBe(`${FOOT_HIGH + 8}px`);
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("a resize after the person scrolled up does not start the follow again", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const shape: Resizable = { above: 800, high: 600, reach: 2000, wide: 400 };
  const restore = resizableView(shape);
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await resize(view, shape, resizes);
    shape.reach = 2000;
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest." });
    await act(async () => {
      resizes.grow();
    });
    expect(view.scrollTop).toBe(200);
    expect(screen.getByRole("button", { name: "New reply" })).toBeTruthy();
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("a turn above that settles by a pixel or two as the follow-up starts does not stop the view following", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  let reach = 300;
  let above = 800;
  const scrolled = new WeakMap<Element, number>();
  Object.defineProperty(HTMLDivElement.prototype, "scrollTop", {
    configurable: true,
    get(this: HTMLDivElement) {
      return scrolled.get(this) ?? 0;
    },
    set(this: HTMLDivElement, value: number) {
      scrolled.set(this, Math.max(0, Math.min(value, reach)));
    },
  });
  const place = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const view = this.closest<HTMLElement>("[data-testid='plan-run']");
    if (this.getAttribute("data-testid") === "plan-run") return rect(0, 600);
    if (this.hasAttribute("data-plan-turn")) return rect(above - (view?.scrollTop ?? 0), 40);
    return rect(0, 0);
  });
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    expect(view.scrollTop).toBe(300);
    above = 802;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    reach = 2000;
    await act(async () => {
      resizes.grow();
    });
    expect(view.scrollTop).toBe(802);
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
  } finally {
    place.mockRestore();
    resizes.restore();
    Reflect.deleteProperty(HTMLDivElement.prototype, "scrollTop");
    shell.restore();
  }
});

test("new output while the person reads higher up shows New reply, which brings the newest turn back", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const restore = resizableView({ above: 800, high: 600, reach: 2000, wide: 400 });
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest." });
    await act(async () => {
      resizes.grow();
    });
    expect(view.scrollTop).toBe(200);
    await shell.user.click(screen.getByRole("button", { name: "New reply" }));
    expect(view.scrollTop).toBe(800);
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("growth while the person reads higher up in a conversation whose runs have all ended draws no New reply", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const restore = resizableView({ above: 800, high: 600, reach: 2000, wide: 400 });
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    await answered(shell, "run-2", "DEMO-10 waits longest.");
    const view = within(panel()).getByTestId("plan-run");
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await act(async () => {
      resizes.grow();
    });
    expect(view.scrollTop).toBe(200);
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("growth without new output while the person reads higher up and a run still works draws no New reply", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const restore = resizableView({ above: 800, high: 600, reach: 2000, wide: 400 });
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await act(async () => {
      resizes.grow();
    });
    expect(view.scrollTop).toBe(200);
    expect(screen.queryByRole("button", { name: "New reply" })).toBeNull();
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("the last words and the run's end in one update while the person reads higher up show New reply", async () => {
  const shell = openShell();
  const resizes = holdResizes();
  const restore = resizableView({ above: 800, high: 600, reach: 2000, wide: 400 });
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await answered(shell, "run-2", "DEMO-10 waits longest.");
    await act(async () => {
      resizes.grow();
    });
    expect(view.scrollTop).toBe(200);
    expect(screen.getByRole("button", { name: "New reply" })).toBeTruthy();
  } finally {
    restore();
    resizes.restore();
    shell.restore();
  }
});

test("a person who scrolls up while the answer grows keeps the place they scrolled to", async () => {
  const shell = openShell();
  const place = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const view = this.closest<HTMLElement>("[data-testid='plan-run']");
    if (this.getAttribute("data-testid") === "plan-run") return rect(0, 600);
    if (this.hasAttribute("data-plan-turn")) return rect(800 - (view?.scrollTop ?? 0), 40);
    return rect(0, 0);
  });
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    const view = within(panel()).getByTestId("plan-run");
    expect(view.scrollTop).toBe(800);
    view.scrollTop = 200;
    await act(async () => {
      view.dispatchEvent(new Event("scroll"));
    });
    await give(shell, "run-2", "text", { text: "DEMO-10 waits longest: it has waited since May." });
    expect(view.scrollTop).toBe(200);
  } finally {
    place.mockRestore();
    shell.restore();
  }
});

test("after a reload the panel opens again with every turn of its conversation", async () => {
  const first = openShell();
  let stored: ReadonlyMap<string, string> = new Map();
  try {
    await askAtTheSide();
    await answered(first, "run-1", "Two are open.");
    await followUp(first, "which waits longest");
    await answered(first, "run-2", "DEMO-7 waits longest.");
    stored = storedTab();
  } finally {
    first.restore();
  }
  const shell = openShell({
    bar: false,
    saved: [
      changeRun({ id: "run-1", line: "ask", state: "done", words: ASKED }),
      changeRun({ id: "run-2", line: "do", state: "done", words: "which waits longest" }),
    ],
    tab: stored,
  });
  try {
    await flush();
    expect(panel().querySelector('[data-plan-earlier="run-1"] h2')?.textContent).toBe(ASKED);
    expect(panel().querySelector("[data-plan-turn] h2")?.textContent).toBe("which waits longest");
    await followUp(shell, "who holds it");
    expect((startsSent(shell).at(-1) as { continues?: string }).continues).toBe("run-2");
  } finally {
    shell.restore();
  }
});

test("after a reload while the panel's first question waits for its run to be named, the panel still holds the question", async () => {
  const first = openShell();
  let stored: ReadonlyMap<string, string> = new Map();
  try {
    first.answers.set("POST /api/v2/going-runs", () => Promise.withResolvers<never>().promise);
    await askAtTheSide();
    expect(panel().textContent ?? "", "before the reload").toContain(ASKED);
    stored = storedTab();
  } finally {
    first.restore();
  }
  const shell = openShell({ tab: stored });
  try {
    await flush();
    const words = panel().querySelector("textarea")?.value;
    const held = (panel().textContent ?? "").includes(ASKED) || words === ASKED;
    expect(held, "the question after the reload").toBe(true);
  } finally {
    shell.restore();
  }
});

test("a question asked again after a reload carries the key of its first send, so Dispatch makes one run for it", async () => {
  const first = openShell();
  const made = new Map<string | undefined, ChangeRun>();
  let keys: readonly (string | undefined)[] = [];
  let stored: ReadonlyMap<string, string> = new Map();
  try {
    first.answers.set("POST /api/v2/going-runs", () => {
      made.set(first.sent.at(-1)?.key, changeRun({ id: "run-1", line: "ask", words: ASKED }));
      return Promise.withResolvers<never>().promise;
    });
    await askAtTheSide();
    keys = startKeys(first);
    stored = storedTab();
  } finally {
    first.restore();
  }
  const shell = openShell({ signedIn: false, tab: stored });
  try {
    shell.answers.set("POST /api/v2/going-runs", () => {
      const key = shell.sent.at(-1)?.key;
      const run =
        made.get(key) ?? changeRun({ id: `run-${made.size + 1}`, line: "ask", words: ASKED });
      made.set(key, run);
      shell.runs.set(run.id, run);
      return run;
    });
    shell.signIn();
    await flush();
    expect(keys).toHaveLength(1);
    expect(startKeys(shell)).toEqual(keys);
    expect(made.size).toBe(1);
    await answered(shell, "run-1", "Two are open.");
    expect(panel().textContent).toContain("Two are open.");
    expect(window.sessionStorage.getItem("dispatch.going-panel")).not.toContain(ASKED);
  } finally {
    shell.restore();
  }
});

async function heldAtTheSide(): Promise<{
  readonly keys: readonly (string | undefined)[];
  readonly stored: ReadonlyMap<string, string>;
}> {
  const first = openShell();
  try {
    first.answers.set("POST /api/v2/going-runs", () => Promise.withResolvers<never>().promise);
    await askAtTheSide();
    return { keys: startKeys(first), stored: storedTab() };
  } finally {
    first.restore();
  }
}

const STEP_STOP =
  "CALL_BUDGET: this run made the 24 model calls a standard run may; Continue starts a follow-up";

async function continuedAtTheSide(): Promise<{
  readonly keys: readonly (string | undefined)[];
  readonly run: ChangeRun;
  readonly stored: ReadonlyMap<string, string>;
}> {
  const first = openShell();
  try {
    await askAtTheSide();
    const run: ChangeRun = { ...runOf(first, "run-1"), state: "stopped", stop_reason: STEP_STOP };
    first.runs.set("run-1", run);
    await give(first, "run-1", "end", { offers: ["continue"], state: "stopped" });
    first.answers.set("POST /api/v2/going-runs", () => Promise.withResolvers<never>().promise);
    await first.user.click(within(panel()).getByRole("button", { name: "Continue" }));
    await flush();
    return { keys: startKeys(first), run, stored: storedTab() };
  } finally {
    first.restore();
  }
}

test("a Continue whose answer a reload cut off is sent again under its first key, on the run it continued", async () => {
  const { keys, stored } = await continuedAtTheSide();
  const shell = openShell({ signedIn: false, tab: stored });
  try {
    shell.signIn();
    await flush();
    expect(keys).toHaveLength(2);
    expect(startKeys(shell)).toEqual([keys[1]]);
    expect(shell.sent.at(-1)?.body).toEqual(expect.objectContaining({ continues: "run-1" }));
  } finally {
    shell.restore();
  }
});

test("a Continue pressed longer ago than a kept write resumes on its own is not sent after a reload", async () => {
  const { run, stored } = await continuedAtTheSide();
  setSystemTime(Date.now() + KEPT_SEND_RESUME_MS + 1000);
  const shell = openShell({ signedIn: false, tab: stored });
  try {
    shell.runs.set("run-1", run);
    shell.signIn();
    await flush();
    expect(startKeys(shell)).toEqual([]);
    expect(within(panel()).getByRole("button", { name: "Continue" })).toBeTruthy();
  } finally {
    setSystemTime();
    shell.restore();
  }
});

test("a question pressed just inside the time a kept write resumes on its own is asked again after a reload, once, under its key", async () => {
  const { keys, stored } = await heldAtTheSide();
  setSystemTime(Date.now() + KEPT_SEND_RESUME_MS - 1_000);
  const shell = openShell({ tab: stored });
  try {
    await flush();
    expect(keys).toHaveLength(1);
    expect(startKeys(shell)).toEqual(keys);
  } finally {
    setSystemTime();
    shell.restore();
  }
});

test("a question pressed longer ago than a kept write resumes on its own comes back after a reload as a draft in the panel's box and is not sent", async () => {
  const { stored } = await heldAtTheSide();
  setSystemTime(Date.now() + KEPT_SEND_RESUME_MS + 1_000);
  const shell = openShell({ tab: stored });
  try {
    await flush();
    expect(startsSent(shell)).toEqual([]);
    expect(panel().querySelector("textarea")?.value).toBe(ASKED);
  } finally {
    setSystemTime();
    shell.restore();
  }
});

test("a question that came back as a draft after a reload is there again after a second reload", async () => {
  const { stored } = await heldAtTheSide();
  setSystemTime(Date.now() + KEPT_SEND_RESUME_MS + 1_000);
  let again: ReadonlyMap<string, string> = new Map();
  const first = openShell({ tab: stored });
  try {
    await flush();
    again = storedTab();
  } finally {
    first.restore();
  }
  const shell = openShell({ tab: again });
  try {
    await flush();
    expect(startsSent(shell)).toEqual([]);
    expect(panel().querySelector("textarea")?.value).toBe(ASKED);
  } finally {
    setSystemTime();
    shell.restore();
  }
});

async function typedAtTheSide(): Promise<{
  readonly run: ChangeRun;
  readonly stored: ReadonlyMap<string, string>;
}> {
  const first = openShell();
  try {
    await askAtTheSide();
    await answered(first, "run-1", "Two are open.");
    await first.user.click(panelBox());
    await first.user.paste("who owns them");
    await flush();
    return { run: runOf(first, "run-1"), stored: storedTab() };
  } finally {
    first.restore();
  }
}

test("words typed in the panel's box are there again after a reload, under the run they follow", async () => {
  const { run, stored } = await typedAtTheSide();
  const shell = openShell({ signedIn: false, tab: stored });
  try {
    shell.runs.set("run-1", run);
    shell.signIn();
    await flush();
    expect(panelBox().value).toBe("who owns them");
  } finally {
    shell.restore();
  }
});

test("words another person typed in the panel's box are not shown after a reload", async () => {
  const { run, stored } = await typedAtTheSide();
  const tab = new Map(
    [...stored].map(([key, value]) => [
      key,
      key.startsWith("dispatch.draft:") ? value.replaceAll(ASKER, "bo@example.com") : value,
    ])
  );
  const shell = openShell({ signedIn: false, tab });
  try {
    shell.runs.set("run-1", run);
    shell.signIn();
    await flush();
    expect(panelBox().value).toBe("");
  } finally {
    shell.restore();
  }
});

async function editedAtTheSide(): Promise<{
  readonly run: ChangeRun;
  readonly stored: ReadonlyMap<string, string>;
}> {
  const first = openShell();
  try {
    await askAtTheSide();
    const run: ChangeRun = {
      ...runOf(first, "run-1"),
      plan: changePlan([commentCall]),
      state: "waiting",
    };
    first.runs.set("run-1", run);
    await give(first, "run-1", "plan", { plan: 1, state: "waiting" });
    const body = within(panel()).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await first.user.clear(body);
    await first.user.type(body, "The ferry is an hour late.");
    await tick(600, 100);
    return { run, stored: storedTab() };
  } finally {
    first.restore();
  }
}

test("a message body edited in the panel's plan is there again after a reload of the same plan", async () => {
  const { run, stored } = await editedAtTheSide();
  const shell = openShell({ signedIn: false, tab: stored });
  try {
    shell.runs.set("run-1", run);
    shell.signIn();
    await flush();
    const body = within(panel()).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(body.value).toBe("The ferry is an hour late.");
  } finally {
    shell.restore();
  }
});

test("a message body edited in the panel's plan is not laid over a new version of the plan after a reload", async () => {
  const { run, stored } = await editedAtTheSide();
  const shell = openShell({ signedIn: false, tab: stored });
  try {
    shell.runs.set("run-1", { ...run, plan: changePlan([commentCall], { version: "v2" }) });
    shell.signIn();
    await flush();
    const body = within(panel()).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(body.value).toBe("The ferry is late.");
  } finally {
    shell.restore();
  }
});

test("a question an older page kept without the time of its press comes back after a reload as a draft and is not sent", async () => {
  const { stored } = await heldAtTheSide();
  const earlier = stored.get("dispatch.going-panel") ?? "";
  const shell = openShell({
    tab: new Map([["dispatch.going-panel", earlier.replace(/"at":\d+,/u, "")]]),
  });
  try {
    await flush();
    expect(startsSent(shell)).toEqual([]);
    expect(panel().querySelector("textarea")?.value).toBe(ASKED);
  } finally {
    shell.restore();
  }
});

test("a question Dispatch refuses to start is not asked again after a reload", async () => {
  const first = openShell();
  let stored: ReadonlyMap<string, string> = new Map();
  try {
    first.answers.set("POST /api/v2/going-runs", () => {
      throw new ApiError(422, { code: "GOING_RUN_REFUSED", error: "Dispatch will not start it." });
    });
    await askAtTheSide();
    stored = storedTab();
  } finally {
    first.restore();
  }
  expect(stored.get("dispatch.going-panel") ?? "").not.toContain(ASKED);
  const shell = openShell({ tab: stored });
  try {
    await flush();
    expect(startsSent(shell)).toEqual([]);
  } finally {
    shell.restore();
  }
});

async function stoppedAtTheSide(): Promise<{
  readonly keys: readonly (string | undefined)[];
  readonly stored: ReadonlyMap<string, string>;
}> {
  const first = openShell();
  try {
    first.answers.set("POST /api/v2/going-runs", () => Promise.withResolvers<never>().promise);
    await askAtTheSide();
    await first.user.click(within(panel()).getByRole("button", { name: "Stop" }));
    await flush();
    return { keys: startKeys(first), stored: storedTab() };
  } finally {
    first.restore();
  }
}

test("a question stopped before its run is named is started again under its key after a reload, and its run is stopped at once", async () => {
  const { keys, stored } = await stoppedAtTheSide();
  const shell = openShell({ tab: stored });
  const stop = Promise.withResolvers<void>();
  const stops = shell.answers.get("PUT /api/v2/going-runs/run-1/state");
  shell.answers.set("PUT /api/v2/going-runs/run-1/state", async (body: unknown) => {
    await stop.promise;
    return stops?.(body);
  });
  try {
    await flush();
    await tick(300, 50);
    expect(startKeys(shell)).toEqual(keys);
    expect(shell.sent.filter((one) => one.method === "PUT").map((one) => one.path)).toEqual([
      "/api/v2/going-runs/run-1/state",
    ]);
    expect(panel().textContent).toContain(STOPPING_LABEL);
    await act(async () => stop.resolve());
    await flush();
    expect(panel().textContent).not.toContain(STOPPING_LABEL);
  } finally {
    shell.restore();
  }
});

test("a question stopped longer ago than a kept write resumes on its own is not started after a reload", async () => {
  const { stored } = await stoppedAtTheSide();
  setSystemTime(Date.now() + KEPT_SEND_RESUME_MS + 1_000);
  const shell = openShell({ tab: stored });
  try {
    await flush();
    expect(startsSent(shell)).toEqual([]);
  } finally {
    setSystemTime();
    shell.restore();
  }
});

test("after a reload as another person the question the panel waited on is neither shown nor asked", async () => {
  const first = openShell();
  let stored: ReadonlyMap<string, string> = new Map();
  try {
    first.answers.set("POST /api/v2/going-runs", () => Promise.withResolvers<never>().promise);
    await askAtTheSide();
    stored = storedTab();
  } finally {
    first.restore();
  }
  const earlier = stored.get("dispatch.going-panel") ?? "";
  expect(earlier).toContain(ASKER);
  const shell = openShell({
    tab: new Map([["dispatch.going-panel", earlier.replaceAll(ASKER, "bo@example.com")]]),
  });
  try {
    await flush();
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
    expect(startsSent(shell)).toEqual([]);
    expect(window.sessionStorage.getItem("dispatch.going-panel")).toBeNull();
  } finally {
    shell.restore();
  }
});

test("a first question whose start is lost after New in the panel leaves the panel open and waits in the bar's box", async () => {
  const shell = openShell({ bar: false });
  try {
    const held = Promise.withResolvers<void>();
    shell.answers.set("POST /api/v2/going-runs", async () => {
      await held.promise;
      throw new TypeError("Failed to fetch");
    });
    await askAtTheSide();
    await shell.user.click(within(panel()).getByRole("button", { name: /^New/u }));
    await flush();
    await act(async () => held.resolve());
    await flush();
    await shell.user.click(panelBox());
    await shell.user.paste("who owns it");
    await flush();
    expect(screen.queryByTestId("going-side-panel")).not.toBeNull();
    await shell.user.click(screen.getByRole("button", { name: "Open the bar" }));
    await flush();
    expect(searchBox().value).toBe(ASKED);
  } finally {
    shell.restore();
  }
});

test("after a reload the panel's level is the level its conversation's last turn ran at", async () => {
  const first = openShell();
  let stored: ReadonlyMap<string, string> = new Map();
  try {
    await askAtTheSide();
    await answered(first, "run-1", "Two are open.");
    await followUp(first, "which waits longest");
    await answered(first, "run-2", "DEMO-7 waits longest.");
    stored = storedTab();
  } finally {
    first.restore();
  }
  const shell = openShell({
    bar: false,
    saved: [
      changeRun({ id: "run-1", level: "standard", line: "ask", state: "done", words: ASKED }),
      changeRun({
        id: "run-2",
        level: "fast",
        line: "ask",
        state: "done",
        words: "which waits longest",
      }),
    ],
    tab: stored,
  });
  try {
    await flush();
    expect(within(panel()).getByRole("button", { name: "Level: Fast" })).toBeTruthy();
    await followUp(shell, "who holds it");
    expect(startsSent(shell).at(-1)).toEqual(
      expect.objectContaining({ continues: "run-2", level: "fast" })
    );
  } finally {
    shell.restore();
  }
});

test("after a reload the panel's conversation opens in the panel, not in a bar opened before sign-in is known", async () => {
  const first = openShell();
  let stored: ReadonlyMap<string, string> = new Map();
  try {
    await askAtTheSide();
    await answered(first, "run-1", "Two are open.");
    await followUp(first, "which waits longest");
    await answered(first, "run-2", "DEMO-7 waits longest.");
    stored = storedTab();
  } finally {
    first.restore();
  }
  const shell = openShell({
    bar: false,
    saved: [
      changeRun({ id: "run-1", line: "ask", state: "done", words: ASKED }),
      changeRun({ id: "run-2", line: "do", state: "done", words: "which waits longest" }),
    ],
    signedIn: false,
    tab: stored,
  });
  try {
    await flush();
    await shell.user.click(screen.getByRole("button", { name: "Open the bar" }));
    await flush();
    shell.signIn();
    await flush();
    expect(within(panel()).getByTestId("plan-run")).toBeTruthy();
    const bar = screen.getByRole("dialog", { name: "Search" });
    expect(within(bar).queryByTestId("plan-run")).toBeNull();
    expect(searchBox().value).toBe("");
  } finally {
    shell.restore();
  }
});

test("after a reload as another person the panel stays closed and forgets the earlier person's conversation", async () => {
  const first = openShell();
  let stored: ReadonlyMap<string, string> = new Map();
  try {
    await askAtTheSide();
    await answered(first, "run-1", "Two are open.");
    stored = storedTab();
  } finally {
    first.restore();
  }
  const earlier = stored.get("dispatch.going-panel") ?? "";
  expect(earlier).toContain(ASKER);
  const shell = openShell({
    saved: [changeRun({ id: "run-1", line: "ask", state: "done", words: ASKED })],
    tab: new Map([["dispatch.going-panel", earlier.replaceAll(ASKER, "bo@example.com")]]),
  });
  try {
    await flush();
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
    expect(window.sessionStorage.getItem("dispatch.going-panel")).toBeNull();
  } finally {
    shell.restore();
  }
});

test("Continue after a Stop goes on with the question as a question, not as a change", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await shell.user.click(within(panel()).getByRole("button", { name: "Stop" }));
    await flush();
    await give(shell, "run-1", "end", { offers: ["continue"], state: "stopped" });
    await shell.user.click(within(panel()).getByRole("button", { name: "Continue" }));
    await flush();
    expect(startsSent(shell)).toEqual([
      { context: CONTEXT, level: "standard", line: "ask", mode: "ask", words: ASKED },
      {
        context: CONTEXT,
        continues: "run-1",
        level: "standard",
        line: "ask",
        mode: "ask",
        words: ASKED,
      },
    ]);
  } finally {
    shell.restore();
  }
});

test("Ctrl-K, as the shell runs it, brings the panel's conversation back over the page, with its earlier turn and its draft", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await followUp(shell, "which waits longest");
    await answered(shell, "run-2", "DEMO-10 waits longest.");
    await shell.user.click(panelBox());
    await shell.user.paste("and who owns it");
    act(() => openGoingRun());
    await flush();
    expect(panelState().open).toBe(false);
    const bar = screen.getByRole("dialog", { name: "Search" });
    const view = within(bar).getByTestId("plan-run");
    expect(view.textContent).toContain(ASKED);
    expect(view.textContent).toContain("which waits longest");
    expect(within(bar).getByRole<HTMLTextAreaElement>("combobox").value).toBe("and who owns it");
  } finally {
    shell.restore();
  }
});

test("no chip shows for the run the open panel shows, nor once the panel that showed its end closes", async () => {
  const shell = openShell();
  try {
    await shell.user.click(searchBox());
    await shell.user.keyboard("{Escape}");
    await flush();
    expect(shell.onBarClose).toHaveBeenCalled();
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    expect(screen.queryByTestId("going-chip")).toBeNull();
    await shell.user.click(screen.getByRole("button", { name: "Close the panel" }));
    await flush();
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
    expect(screen.queryByTestId("going-chip")).toBeNull();
  } finally {
    shell.restore();
  }
});

test("the panel's title is the conversation's first question, also after a follow-up and a reload", async () => {
  const first = openShell();
  let stored: ReadonlyMap<string, string> = new Map();
  const title = () => within(panel()).getAllByRole("heading", { level: 2 })[0];
  try {
    await askAtTheSide();
    await answered(first, "run-1", "Two are open.");
    expect(title()?.textContent).toBe(ASKED);
    await followUp(first, "which waits longest");
    expect(title()?.textContent).toBe(ASKED);
    expect(title()?.getAttribute("title")).toBe(ASKED);
    stored = storedTab();
  } finally {
    first.restore();
  }
  const shell = openShell({
    saved: [
      changeRun({ id: "run-1", line: "ask", state: "done", words: ASKED }),
      changeRun({ id: "run-2", line: "do", state: "done", words: "which waits longest" }),
    ],
    tab: stored,
  });
  try {
    await flush();
    expect(title()?.textContent).toBe(ASKED);
  } finally {
    shell.restore();
  }
});

test("the panel's title stands on one line, cut at its end, and shows the whole question on hover", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    const title = within(panel()).getAllByRole("heading", { level: 2 })[0];
    expect(title?.className.split(" ")).toContain("truncate");
    expect(title?.className).not.toContain("line-clamp");
    expect(title?.getAttribute("title")).toBe(ASKED);
  } finally {
    shell.restore();
  }
});

test("a question given to the panel before Dispatch has said who is signed in runs once that is known", async () => {
  const shell = openShell({ signedIn: false });
  try {
    await askAtTheSide();
    expect(startsSent(shell)).toEqual([]);
    shell.signIn();
    await flush();
    expect(startsSent(shell)).toEqual([
      { context: CONTEXT, level: "standard", line: "ask", words: ASKED },
    ]);
  } finally {
    shell.restore();
  }
});

const LAYERS = new Map(
  [...readAppStyles().matchAll(/--layer-([\w-]+):\s*(\d+);/gu)].map(
    (found) => [found[1], Number(found[2])] as const
  )
);

function stackOf(node: Element): number {
  for (const token of node.className.toString().split(/\s+/u)) {
    const literal = /^z-\[?(\d+)\]?$/u.exec(token)?.[1];
    if (literal !== undefined) return Number(literal);
    const layer = /^z-\(--layer-([\w-]+)\)$/u.exec(token)?.[1];
    if (layer !== undefined) return LAYERS.get(layer) ?? 0;
  }
  return 0;
}

test("the bar opened over the panel dims the panel too: the panel lies under the bar's backdrop", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    expect(screen.getByRole("dialog", { name: "Search" })).toBeTruthy();
    const backdrop = document.querySelector('div[aria-hidden="true"].fixed.inset-0');
    expect(backdrop).not.toBeNull();
    expect(stackOf(panel())).toBeGreaterThan(0);
    expect(stackOf(panel())).toBeLessThan(stackOf(backdrop ?? panel()));
  } finally {
    shell.restore();
  }
});

test("the widened panel reads in one column of at most 48rem, its box under it, as mockup A6", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await shell.user.click(
      within(panel()).getByRole("button", { name: "Widen to the whole page" })
    );
    await flush();
    const column = within(panel()).getByTestId("plan-run").parentElement?.parentElement;
    expect(column?.className.split(/\s+/u)).toEqual(
      expect.arrayContaining(["mx-auto", "max-w-3xl"])
    );
    expect(column?.contains(panelBox())).toBe(true);
  } finally {
    shell.restore();
  }
});

test("the panel's head draws History with the same border as New", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    const history = within(panel()).getByRole("link", { name: "History" }).className.split(/\s+/u);
    const fresh = within(panel())
      .getByRole("button", { name: "New conversation" })
      .className.split(/\s+/u);
    for (const look of ["border", "rounded-lg", "min-h-11", "sm:min-h-7"]) {
      expect(fresh).toContain(look);
      expect(history).toContain(look);
    }
  } finally {
    shell.restore();
  }
});

test("the panel covers the page below the same width its classes set it beside the page from", () => {
  const limit = /^\(width < ([\d.]+rem)\)$/u.exec(PANEL_COVERS_QUERY)?.[1];
  expect(limit).toBe("56rem");
  for (const classes of [PANEL_AT_SIDE, SHELL_BESIDE_PANEL]) {
    const variants = classes.split(" ").filter((one) => one.includes(":"));
    expect(variants.some((one) => one.startsWith(`min-[${limit}]:`))).toBe(true);
    for (const one of variants) {
      expect(one.startsWith(`min-[${limit}]:`) || one.startsWith("xl:")).toBe(true);
    }
  }
});

function onScreenOf(width: number): () => void {
  const view = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const before = view.innerWidth;
  view.happyDOM.setViewport({ width });
  return () => view.happyDOM.setViewport({ width: before });
}

async function chipBesideAnEmptyPanel(width: number): Promise<HTMLElement | null> {
  const screenAt = onScreenOf(width);
  const shell = openShell();
  try {
    await shell.user.click(searchBox());
    await shell.user.keyboard("{Escape}");
    await flush();
    await askAtTheSide();
    await shell.user.click(within(panel()).getByRole("button", { name: "New conversation" }));
    await flush();
    expect(panel()).toBeTruthy();
    return screen.queryByTestId("going-chip");
  } finally {
    shell.restore();
    screenAt();
  }
}

test("beside the docked panel the page keeps the chip of a run the panel does not show", async () => {
  expect(await chipBesideAnEmptyPanel(1440)).not.toBeNull();
});

test("at 1024 px the panel stands beside the page, which keeps the chip of a run the panel does not show", async () => {
  expect(await chipBesideAnEmptyPanel(1024)).not.toBeNull();
});

test("on a screen the panel covers, no chip of another run floats over the panel's box", async () => {
  expect(await chipBesideAnEmptyPanel(800)).toBeNull();
});

async function historyFromThePanel(width: number): Promise<{ panel: boolean; page: string }> {
  const screenAt = onScreenOf(width);
  const shell = openShell();
  try {
    await shell.user.click(searchBox());
    await shell.user.keyboard("{Escape}");
    await flush();
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(within(panel()).getByRole("link", { name: "History" }));
    await flush();
    return {
      page: screen.getByRole("heading", { level: 1 }).textContent ?? "",
      panel: screen.queryByTestId("going-side-panel") !== null,
    };
  } finally {
    shell.restore();
    screenAt();
  }
}

test("History opened from a panel that covers the page closes the panel, so History shows", async () => {
  expect(await historyFromThePanel(800)).toEqual({ page: "/command-bar", panel: false });
});

test("History opened from the docked panel keeps the panel beside it, at 1024 px too", async () => {
  expect(await historyFromThePanel(1440)).toEqual({ page: "/command-bar", panel: true });
  expect(await historyFromThePanel(1024)).toEqual({ page: "/command-bar", panel: true });
});

test("Esc in the panel's box after the answer moves the focus to the page, and the panel stays", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await answered(shell, "run-1", "Two are open.");
    await shell.user.click(panelBox());
    await shell.user.keyboard("{Escape}");
    await flush();
    expect(document.activeElement, "the page").toBe(document.getElementById("main-content"));
    expect(panel(), "the panel stays").toBeTruthy();
  } finally {
    shell.restore();
  }
});

test("Esc while the panel's run works and its box holds words not sent moves the focus to the page, and keeps the words and the run", async () => {
  const shell = openShell();
  try {
    await askAtTheSide();
    await shell.user.click(panelBox());
    await shell.user.paste("and who owns it?");
    await shell.user.keyboard("{Escape}");
    await flush();
    expect(document.activeElement, "the page").toBe(document.getElementById("main-content"));
    expect(panelBox().value, "the words not sent").toBe("and who owns it?");
    expect(
      shell.sent.filter((write) => write.path.endsWith("/state")),
      "no stop"
    ).toEqual([]);
  } finally {
    shell.restore();
  }
});
