import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  answered,
  box,
  flush,
  give,
  openShell,
  panel,
  panelBox,
  planned,
  runOf,
  type Shell,
  searchBox,
  startsSent,
  typeInBar,
} from "../plan-card/plan-bar-fixture";
import { changePlan, planRow } from "../plan-card/plan-fixture";
import { keptRun } from "../plan-card/run-store";

const QUESTION = "what is open on DEMO-1";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
});

function bar(): HTMLElement | null {
  return screen.queryByRole("dialog", { name: "Search" });
}

async function startInTheBar(shell: Shell, words: string): Promise<void> {
  await typeInBar(shell, words);
  await shell.user.keyboard("{Enter}");
  await flush();
}

test("Enter on Ask closes the bar and runs the question in the panel", async () => {
  const shell = openShell();
  try {
    await typeInBar(shell, QUESTION);
    expect(screen.getByRole("option", { name: /^Ask: /u })).toBeTruthy();
    await shell.user.keyboard("{Enter}");
    await flush();
    expect(shell.onBarClose).toHaveBeenCalled();
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run")).toBeTruthy();
    expect(startsSent(shell)).toEqual([
      {
        context: {
          block: "",
          blocks: [],
          issue: "DEMO-1",
          issues: [],
          path: "/issues/DEMO-1",
          project: "DEMO",
          selection: "",
          session: "",
        },
        level: "standard",
        line: "ask",
        mode: "ask",
        words: QUESTION,
      },
    ]);
  } finally {
    shell.restore();
  }
});

test("the approval mode chosen in the bar goes with the words to the panel, as the run may settle into a plan", async () => {
  const shell = openShell();
  try {
    await typeInBar(shell, QUESTION);
    await shell.user.click(screen.getByRole("button", { name: /Approvals/u }));
    await shell.user.click(screen.getByRole("radio", { name: /^Auto-review/u }));
    await shell.user.click(screen.getByRole("combobox", { name: "Search" }));
    await shell.user.keyboard("{Enter}");
    await flush();
    expect(startsSent(shell)).toEqual([
      expect.objectContaining({ line: "ask", mode: "auto_review", words: QUESTION }),
    ]);
  } finally {
    shell.restore();
  }
});

test("words that find nothing and ask for no change go to the panel on Enter", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "draft a polite reply to the vendor");
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run").textContent).toContain(
      "draft a polite reply to the vendor"
    );
    const asked = startsSent(shell).map((one) => (one as { line: string; words: string }).line);
    expect(asked).toEqual(["ask"]);
  } finally {
    shell.restore();
  }
});

test("Enter on a change still plans in the bar, not in the panel", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    expect(bar()).not.toBeNull();
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
    expect(startsSent(shell).map((one) => Reflect.get(one as object, "line"))).toEqual(["do"]);
  } finally {
    shell.restore();
  }
});

test("a run whose end the bar showed leaves no chip once the bar closes", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await answered(shell, "run-1", "DEMO-15 is P1 already.");
    expect(bar()?.textContent).toContain("DEMO-15 is P1 already.");
    await shell.user.keyboard("{Escape}");
    await flush();
    expect(bar()).toBeNull();
    expect(screen.queryByTestId("going-chip")).toBeNull();
  } finally {
    shell.restore();
  }
});

test("Open in panel on the answer card closes the bar and runs the question at the side", async () => {
  const shell = openShell();
  try {
    await typeInBar(shell, QUESTION);
    await tick(800, 50);
    const open = await screen.findByRole("button", { name: "Open in panel" });
    await shell.user.click(open);
    await flush();
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run")).toBeTruthy();
    expect(startsSent(shell).map((one) => Reflect.get(one as object, "line"))).toEqual(["ask"]);
  } finally {
    shell.restore();
  }
});

function pageField(): HTMLInputElement {
  const found = screen.getByRole("textbox", { name: "A field on the page" });
  if (!(found instanceof HTMLInputElement)) throw new Error("the page's field is not an input");
  return found;
}

async function openBarFromThePageField(shell: Shell): Promise<void> {
  await shell.user.click(pageField());
  act(() => screen.getByRole("button", { name: "Open the bar" }).click());
  await flush();
}

test("the words a person types right after Enter on Ask go to the panel's box, not to the page's field the bar opened from", async () => {
  const shell = openShell({ bar: false });
  try {
    await openBarFromThePageField(shell);
    await typeInBar(shell, QUESTION);
    await shell.user.keyboard("{Enter}");
    await flush();
    await shell.user.keyboard("and who holds it");
    expect(panelBox().value).toBe("and who holds it");
    expect(pageField().value).toBe("");
  } finally {
    shell.restore();
  }
});

test("the words a person types right after Open in panel go to the panel's box, not to the page's field the bar opened from", async () => {
  const shell = openShell({ bar: false });
  try {
    await openBarFromThePageField(shell);
    await typeInBar(shell, QUESTION);
    await tick(800, 50);
    await shell.user.click(await screen.findByRole("button", { name: "Open in panel" }));
    await flush();
    await shell.user.keyboard("and who holds it");
    expect(panelBox().value).toBe("and who holds it");
    expect(pageField().value).toBe("");
  } finally {
    shell.restore();
  }
});

test("after each hand-off to the panel, the next bar that closes gives the focus back to the page's field it opened from", async () => {
  const shell = openShell({ bar: false });
  try {
    for (const round of [1, 2]) {
      await openBarFromThePageField(shell);
      await typeInBar(shell, QUESTION);
      await shell.user.keyboard("{Enter}");
      await flush();
      await shell.user.keyboard(`and who holds it ${round}`);
      expect(panelBox().value, `the panel's box after hand-off ${round}`).toEndWith(
        `and who holds it ${round}`
      );
      expect(pageField().value).toBe("");
      await openBarFromThePageField(shell);
      await shell.user.keyboard("{Escape}");
      await flush();
      expect(document.activeElement, `the focus after the bar that follows hand-off ${round}`).toBe(
        pageField()
      );
    }
  } finally {
    shell.restore();
  }
});

test("Keep at the side moves the bar's open conversation to the panel and stops no run", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await give(shell, "run-1", "call", { label: "Reading DEMO-15" });
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("set DEMO-15 to P1");
    expect(shell.sent.filter((one) => one.method === "PUT")).toEqual([]);
  } finally {
    shell.restore();
  }
});

test("Enter on Keep at the side moves the bar's open conversation to the panel, and the focus goes with it", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await give(shell, "run-1", "call", { label: "Reading DEMO-15" });
    act(() => screen.getByRole("button", { name: "Keep at the side" }).focus());
    await shell.user.keyboard("{Enter}");
    await flush();
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("set DEMO-15 to P1");
    expect(panel().contains(document.activeElement)).toBe(true);
  } finally {
    shell.restore();
  }
});

test("Keep at the side brings every turn of the bar's conversation to the panel", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await answered(shell, "run-1", "DEMO-15 is P1 already.");
    await shell.user.click(screen.getByRole("combobox", { name: "Ask a follow-up" }));
    await shell.user.paste("and DEMO-16");
    await shell.user.keyboard("{Enter}");
    await flush();
    expect(startsSent(shell)).toHaveLength(2);
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    expect(bar()).toBeNull();
    expect(panel().querySelector('[data-plan-earlier="run-1"] h2')?.textContent).toBe(
      "set DEMO-15 to P1"
    );
    expect(panel().querySelector("[data-plan-turn] h2")?.textContent).toBe("and DEMO-16");
  } finally {
    shell.restore();
  }
});

async function closeBarOpenedFromButton(shell: Shell): Promise<HTMLElement> {
  const opener = screen.getByRole("button", { name: "Open the bar" });
  await shell.user.click(opener);
  await flush();
  expect(bar(), "the bar opened again").not.toBeNull();
  await shell.user.keyboard("{Escape}");
  await flush();
  expect(bar(), "Escape closed the bar").toBeNull();
  return opener;
}

test("control: a bar opened from a button and closed with Escape gives the focus back to the button", async () => {
  const shell = openShell({ bar: false });
  try {
    const opener = await closeBarOpenedFromButton(shell);
    expect(document.activeElement).toBe(opener);
  } finally {
    shell.restore();
  }
});

test("after one Keep at the side, a later bar opened from a button and closed with Escape still gives the focus back to the button", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await give(shell, "run-1", "call", { label: "Reading DEMO-15" });
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    expect(bar()).toBeNull();
    await shell.user.click(screen.getByRole("button", { name: "Close the panel" }));
    await flush();
    expect(screen.queryByTestId("going-side-panel"), "the panel closed").toBeNull();
    const opener = await closeBarOpenedFromButton(shell);
    expect(document.activeElement).toBe(opener);
  } finally {
    shell.restore();
  }
});

test("Keep at the side while a correction waits for its plan's stop brings the correction to the panel's box and starts nothing", async () => {
  const shell = openShell();
  const stopping = Promise.withResolvers<void>();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await planned(shell, "run-1", changePlan([planRow(0, { issue: "DEMO-15" })]));
    await tick(700, 100);
    shell.answers.set("PUT /api/v2/going-runs/run-1/state", async () => {
      await stopping.promise;
      const ended = {
        ...runOf(shell, "run-1"),
        state: "stopped" as const,
        stop_reason: "SUPERSEDED: its person's next message replaced it",
      };
      shell.runs.set("run-1", ended);
      return ended;
    });
    await shell.user.click(screen.getByRole("combobox", { name: "Say what to change" }));
    await shell.user.paste("set it to P2 instead");
    await shell.user.keyboard("{Enter}");
    await flush();
    expect(shell.sent.filter((one) => one.method === "PUT")).toHaveLength(1);
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    await act(async () => stopping.resolve());
    await flush();
    expect(bar()).toBeNull();
    expect(startsSent(shell)).toHaveLength(1);
    expect(panelBox().value).toBe("set it to P2 instead");
  } finally {
    stopping.resolve();
    shell.restore();
  }
});

test("Keep at the side while words wait brings them in order to the panel's box and sends nothing", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    for (const words of ["and DEMO-16 too", "and DEMO-17"]) {
      await shell.user.click(box());
      await shell.user.paste(words);
      await shell.user.keyboard("{Enter}");
      await flush();
    }
    expect(startsSent(shell)).toHaveLength(1);
    expect(document.querySelector("[data-queued-words]")?.textContent).toContain(
      "and DEMO-16 too\nand DEMO-17"
    );
    await shell.user.click(screen.getByRole("button", { name: "Keep at the side" }));
    await flush();
    expect(bar()).toBeNull();
    expect(panelBox().value).toBe("and DEMO-16 too\nand DEMO-17");
    shell.runs.set("run-1", { ...runOf(shell, "run-1"), reply: "Done.", state: "done" });
    await give(shell, "run-1", "end", { offers: [], state: "done" });
    await tick(2000, 100);
    expect(startsSent(shell)).toHaveLength(1);
    expect(panelBox().value).toBe("and DEMO-16 too\nand DEMO-17");
  } finally {
    shell.restore();
  }
});

test("the bar's backdrop while words wait sends nothing and keeps them in the conversation's box", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await shell.user.click(box());
    await shell.user.paste("and DEMO-16 too");
    await shell.user.keyboard("{Enter}");
    await flush();
    expect(document.querySelector("[data-queued-words]")?.textContent).toContain("and DEMO-16 too");
    const backdrop = document.querySelector<HTMLElement>('div[aria-hidden="true"].fixed.inset-0');
    if (backdrop !== null) await shell.user.click(backdrop);
    await flush();
    expect(bar()).toBeNull();
    expect(keptRun("run-1")?.draft).toBe("and DEMO-16 too");
    await shell.user.click(screen.getByRole("button", { name: "Open the bar" }));
    await flush();
    await shell.user.click(
      within(screen.getByTestId("kept-run")).getByRole("button", { name: "Open" })
    );
    await flush();
    expect(box().value).toBe("and DEMO-16 too");
    expect(document.querySelector("[data-queued-words]")).toBeNull();
    expect(startsSent(shell)).toHaveLength(1);
  } finally {
    shell.restore();
  }
});

test("Ctrl-Shift-K keeps the bar's open conversation at the side", async () => {
  const shell = openShell();
  try {
    await startInTheBar(shell, "set DEMO-15 to P1");
    await shell.user.keyboard("{Control>}{Shift>}k{/Shift}{/Control}");
    await flush();
    expect(bar()).toBeNull();
    expect(within(panel()).getByTestId("plan-run").textContent).toContain("set DEMO-15 to P1");
  } finally {
    shell.restore();
  }
});

test("Ctrl-Shift-K with no conversation open leaves the bar as it is", async () => {
  const shell = openShell();
  try {
    await typeInBar(shell, QUESTION);
    await shell.user.keyboard("{Control>}{Shift>}k{/Shift}{/Control}");
    await flush();
    expect(bar()).not.toBeNull();
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
    expect(searchBox().value).toBe(QUESTION);
  } finally {
    shell.restore();
  }
});
