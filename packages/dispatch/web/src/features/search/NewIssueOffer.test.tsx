import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { screen } from "@testing-library/react";

import { realClock } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import type { SearchResult } from "../../api/types";
import { panelState, resetPanel } from "../going/panel/panel-store";
import {
  type Bar,
  flush,
  give,
  openBar,
  runOf,
  showPlan,
  typeWords,
} from "../going/plan-card/plan-bar-fixture";
import { changePlan, planRow } from "../going/plan-card/plan-fixture";
import { resetKeptRun } from "../going/plan-card/run-store";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
  resetPanel();
});

const words = "the sextant rota is nowhere written down";

const FILE_ROW = `File as a new issue in DEMO: ${words}`;

const filing = changePlan(
  [
    {
      ...planRow(0, {
        after: { title: "Write down the sextant rota" },
        class: "create_plain",
        created: "DEMO-31",
        issue: undefined,
        item: "DEMO",
        state: "done",
      }),
    },
  ],
  { state: "done" }
);

async function pressFile(bar: Bar): Promise<void> {
  await typeWords(bar, words);
  await bar.user.click(await screen.findByRole("option", { name: FILE_ROW }));
  await flush();
}

async function fileIt(bar: Bar, end: Record<string, unknown> = {}): Promise<void> {
  await pressFile(bar);
  bar.runs.set("run-1", {
    ...runOf(bar, "run-1"),
    issues: ["DEMO-31"],
    plan: filing,
    state: "done",
    undoable: true,
  });
  await give(bar, "run-1", "end", { state: "done", ...end });
}

function said(): string {
  return screen.getByTestId("search-new-issue-said").textContent ?? "";
}

test("words that match nothing are offered as a new issue, and pressing the row files it as one run and writes no issue from the page", async () => {
  const bar = openBar();
  const createIssue = spyOn(api, "createIssue");
  const uploadArtifact = spyOn(api, "uploadArtifact");
  const createMessage = spyOn(api, "createMessage");

  try {
    await pressFile(bar);
    const started = bar.sent.filter((one) => one.path === "/api/v2/going-runs");
    expect(started).toHaveLength(1);
    expect(started[0]?.body).toMatchObject({ kind: "new_issue", line: "file", words });
    expect(createIssue).not.toHaveBeenCalled();
    expect(uploadArtifact).not.toHaveBeenCalled();
    expect(createMessage).not.toHaveBeenCalled();
  } finally {
    for (const spy of [createIssue, uploadArtifact, createMessage]) spy.mockRestore();
    bar.restore();
  }
});

test("Ctrl+Enter, Cmd+Enter, a Ctrl+click and a Cmd+click on File as a new issue file nothing and open no tab, and Enter files it", async () => {
  const bar = openBar();
  const open = spyOn(window, "open").mockImplementation(() => null);
  const started = () => bar.sent.filter((one) => one.path === "/api/v2/going-runs");

  try {
    await typeWords(bar, words);
    const row = await screen.findByRole("option", { name: FILE_ROW });
    const box = screen.getByRole("combobox", { name: "Search" });
    await bar.user.keyboard("{ArrowDown}");
    expect(box.getAttribute("aria-activedescendant")).toBe(row.id);
    await bar.user.keyboard("{Control>}{Enter}{/Control}");
    await bar.user.keyboard("{Meta>}{Enter}{/Meta}");
    for (const key of ["Control", "Meta"]) {
      await bar.user.keyboard(`{${key}>}`);
      await bar.user.click(row);
      await bar.user.keyboard(`{/${key}}`);
    }
    await flush();
    expect(started()).toHaveLength(0);
    expect(open).not.toHaveBeenCalled();
    expect(box.getAttribute("aria-activedescendant")).toBe(row.id);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(started()).toHaveLength(1);
  } finally {
    open.mockRestore();
    bar.restore();
  }
});

test("the run that files the issue names it with its title, and the row then opens it", async () => {
  const bar = openBar();

  try {
    await fileIt(bar);
    expect(said()).toContain("Filed “Write down the sextant rota” DEMO-31.");
    await bar.user.click(screen.getByRole("option", { name: "Open DEMO-31" }));
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("once the issue is filed, the keys under the list say that Enter opens it, not that Enter files it", async () => {
  const bar = openBar();

  try {
    await fileIt(bar);
    const open = screen.getByRole("option", { name: "Open DEMO-31" });
    const box = screen.getByRole("combobox", { name: "Search" });
    for (let step = 0; step < 6 && box.getAttribute("aria-activedescendant") !== open.id; step++) {
      await bar.user.keyboard("{ArrowDown}");
    }
    expect(box.getAttribute("aria-activedescendant")).toBe(open.id);
    const hints = screen.getByTestId("search-keyboard-hints").textContent ?? "";
    expect(hints).toContain("Enterto open");
    expect(hints).not.toContain("to file it");
  } finally {
    bar.restore();
  }
});

test("while the run still writes the issue's other values, the notice says it is filing, not that it filed", async () => {
  const bar = openBar();

  try {
    await pressFile(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      issues: ["DEMO-31"],
      plan: filing,
      state: "working",
    });
    await give(bar, "run-1", "row", {});
    expect(screen.getByRole("status").textContent).toContain(
      "Filing “Write down the sextant rota” DEMO-31…"
    );
    expect(screen.queryByTestId("search-new-issue-said")).toBeNull();
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done", undoable: true });
    await give(bar, "run-1", "end", { state: "done" });
    expect(said()).toContain("Filed “Write down the sextant rota” DEMO-31.");
  } finally {
    bar.restore();
  }
});

test("the notice of a filed issue offers Undo, and says so once the run closes it", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/reversal", () => ({
    fields: [{ field: "issue", message: "closed", ok: true }],
    state: "undone",
  }));

  try {
    await fileIt(bar);
    await bar.user.click(screen.getByRole("button", { name: "Undo" }));
    await flush();
    expect(said()).toContain("Filed DEMO-31 and closed it again.");
    expect(screen.queryByRole("option", { name: "Open DEMO-31" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("the notice of a filed issue keeps the same Undo button once the search finds the issue it filed", async () => {
  const bar = openBar();
  const filed: SearchResult = {
    href: "/issues/DEMO-31",
    id: "DEMO-31",
    kind: "issue",
    owner: {
      key: "DEMO-31",
      kind: "issue",
      status: "triage",
      title: "Write down the sextant rota",
    },
    rank: 1,
    snippet: "Write down the sextant rota",
  };

  try {
    await fileIt(bar);
    const undo = screen.getByRole("button", { name: "Undo" });
    await bar.searchAgain([filed]);
    expect(screen.queryByRole("option", { name: FILE_ROW })).toBeNull();
    expect(screen.getAllByRole("option").map((one) => one.textContent ?? "")).toContain(
      "DEMO-31Write down the sextant rotaTriageissueWrite down the sextant rota"
    );
    expect(undo.isConnected).toBe(true);
    expect(screen.getByRole("button", { name: "Undo" })).toBe(undo);
    expect(said()).toContain("Filed “Write down the sextant rota” DEMO-31.");
  } finally {
    bar.restore();
  }
});

test("a create that copies an issue says why it filed nothing, links the copied issue, and offers no Undo", async () => {
  const bar = openBar();
  const copied = "possible duplicate of DEMO-7: Write down the sextant rota";

  try {
    await pressFile(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        [
          {
            ...planRow(0, {
              after: { title: "Write down the sextant rota" },
              class: "create_plain",
              issue: undefined,
              item: "DEMO",
              reason: copied,
              state: "failed",
            }),
          },
        ],
        { state: "done" }
      ),
      state: "failed",
      stop_reason: "CALL_REFUSED: Dispatch refused a call this run made",
    });
    await give(bar, "run-1", "end", {
      reason: "CALL_REFUSED: Dispatch refused a call this run made",
      state: "failed",
    });
    expect(said()).toBe(`Dispatch filed no issue: ${copied}`);
    expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
    expect(screen.queryByRole("option", { name: /^Open / })).toBeNull();
    const link = screen.getByRole("link", { name: "DEMO-7" });
    expect(link.getAttribute("href")).toBe("/issues/DEMO-7");
    await bar.user.click(link);
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("a run that plans no issue says why from its end, and offers no Undo", async () => {
  const bar = openBar();
  const refused = "CALL_REFUSED: Dispatch refused a call this run made";

  try {
    await pressFile(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "failed", stop_reason: refused });
    await give(bar, "run-1", "end", { reason: refused, state: "failed" });
    expect(said()).toBe(`Dispatch filed no issue: ${refused}`);
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("what the run left out of the filed issue is part of its notice", async () => {
  const bar = openBar();

  try {
    await pressFile(bar);
    await give(bar, "run-1", "call", { label: "Left out: the spec of DEMO-31" });
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      issues: ["DEMO-31"],
      plan: filing,
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { state: "done" });
    expect(said()).toContain("Left out: the spec of DEMO-31");
  } finally {
    bar.restore();
  }
});

test("a filing whose run waits with a plan says that nothing is filed yet, and opens the plan at the side", async () => {
  const bar = openBar();
  const keyboard = [0, 1, 2].map((row) =>
    planRow(row, {
      after: { title: `Keyboard: move a card, part ${row + 1}` },
      class: "create_plain",
      issue: undefined,
      item: "DEMO",
      state: "waiting",
    })
  );

  try {
    await pressFile(bar);
    await showPlan(bar, changePlan(keyboard, { state: "waiting" }));
    expect(said()).toBe("Nothing is filed yet: a plan of 3 changes waits for your approval.");
    expect(screen.queryByText("Making the issue…")).toBeNull();
    await bar.user.click(screen.getByRole("button", { name: "Open the plan" }));
    await flush();
    expect(panelState().taking).toMatchObject({ kind: "run", run: { id: "run-1" } });
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("a refused start says the issue could not be made and leaves the row to press again", async () => {
  const bar = openBar();
  bar.answers.set("POST /api/v2/going-runs", () => {
    throw new ApiError(429, { code: "GOING_RUNS_BUSY", error: "too many runs at once" });
  });

  try {
    await pressFile(bar);
    expect(said()).toContain("Could not make the issue: too many runs at once");
    expect(screen.getByRole("option", { name: FILE_ROW })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a Dispatch that cannot plan changes offers no new issue", async () => {
  const bar = openBar({ canChange: false });

  try {
    await typeWords(bar, words);
    expect(screen.queryByRole("option", { name: FILE_ROW })).toBeNull();
  } finally {
    bar.restore();
  }
});
