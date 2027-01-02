import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_REUSED } from "@legion/contracts/dispatch-api-limits";
import { act, screen } from "@testing-library/react";

import { realClock } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import { keptFiling, resetFiling } from "../going/page/filing-store";
import { panelState, resetPanel } from "../going/panel/panel-store";
import {
  ASKER,
  type Bar,
  flush,
  give,
  openBar,
  openShell,
  runOf,
  type Shell,
  showPlan,
  startKeys,
  typeInBar,
  typeWords,
} from "../going/plan-card/plan-bar-fixture";
import { changePlan, planRow } from "../going/plan-card/plan-fixture";
import { resetKeptRun } from "../going/plan-card/run-store";
import { issue as issueFixture } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";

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
  resetFiling();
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
  const createComment = spyOn(api, "createComment");

  try {
    await pressFile(bar);
    const started = bar.sent.filter((one) => one.path === "/api/v2/going-runs");
    expect(started).toHaveLength(1);
    expect(started[0]?.body).toMatchObject({ kind: "new_issue", line: "file", words });
    expect(createIssue).not.toHaveBeenCalled();
    expect(uploadArtifact).not.toHaveBeenCalled();
    expect(createComment).not.toHaveBeenCalled();
  } finally {
    for (const spy of [createIssue, uploadArtifact, createComment]) spy.mockRestore();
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

test("once the issue is filed, the bar closes and hands the filing to the page's notice, and the page stays where it was", async () => {
  const bar = openBar();

  try {
    await fileIt(bar);
    expect(bar.onClose).toHaveBeenCalled();
    expect(keptFiling()).toMatchObject({ project: "DEMO", run: "run-1", words });
    expect(screen.queryByTestId("search-new-issue-said")).toBeNull();
    expect(screen.queryByRole("option", { name: "Open DEMO-31" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("while it files, the File row turns into Filing in its project with a spinner, Enter does nothing, and nothing else changes", async () => {
  const bar = openBar();

  try {
    await typeWords(bar, words);
    const before = screen.getAllByRole("option").map((one) => one.id);
    await bar.user.click(await screen.findByRole("option", { name: FILE_ROW }));
    await flush();
    const row = screen.getByRole("option", { name: "Filing in DEMO…" });
    expect(row.id).toBe("search-option-new-issue");
    expect(row.querySelector("[aria-busy='true']")).not.toBeNull();
    expect(screen.getAllByRole("option").map((one) => one.id)).toEqual(before);
    expect(screen.queryByRole("status")).toBeNull();
    expect(screen.queryByTestId("search-new-issue-said")).toBeNull();
    const box = screen.getByRole("combobox", { name: "Search" });
    for (let step = 0; step < 6 && box.getAttribute("aria-activedescendant") !== row.id; step++) {
      await bar.user.keyboard("{ArrowDown}");
    }
    expect(screen.getByTestId("search-keyboard-hints").textContent?.startsWith("↵")).toBe(false);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(bar.sent.filter((one) => one.path === "/api/v2/going-runs")).toHaveLength(1);
    expect(bar.onClose).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("while the run still writes the issue's other values, the row says it is filing and the bar stays open", async () => {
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
    expect(screen.getByRole("option", { name: "Filing in DEMO…" })).toBeTruthy();
    expect(bar.onClose).not.toHaveBeenCalled();
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done", undoable: true });
    await give(bar, "run-1", "end", { state: "done" });
    expect(bar.onClose).toHaveBeenCalled();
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
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
    expect(bar.onClose).not.toHaveBeenCalled();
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
  const start = bar.answers.get("POST /api/v2/going-runs");
  bar.answers.set("POST /api/v2/going-runs", () => {
    throw new ApiError(429, { code: "GOING_RUNS_BUSY", error: "too many runs at once" });
  });

  try {
    await pressFile(bar);
    expect(said()).toContain("Could not make the issue. Too many runs at once.");
    expect(screen.getByRole("option", { name: FILE_ROW })).toBeTruthy();
    if (start !== undefined) bar.answers.set("POST /api/v2/going-runs", start);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    expect(screen.getByRole("option", { name: "Filing in DEMO…" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a start whose answer is lost says the issue may have been made, and Try again sends the same key", async () => {
  const bar = openBar();
  const start = bar.answers.get("POST /api/v2/going-runs");
  bar.answers.set("POST /api/v2/going-runs", () => {
    throw new TypeError("the connection was lost");
  });
  try {
    await pressFile(bar);
    expect(said()).toContain("The issue may have been made");
    if (start !== undefined) bar.answers.set("POST /api/v2/going-runs", start);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const [first, second] = startKeys(bar);
    expect(first).toBeString();
    expect(second).toBe(first);
    expect(screen.getByRole("option", { name: "Filing in DEMO…" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a start whose answer is lost still sends the same key on Try again after the person widens the scope to the whole project", async () => {
  const getIssue = spyOn(api, "getIssue").mockImplementation(async (key: string) => ({
    ...issueFixture,
    key,
    number: Number(key.split("-")[1]),
    project: "DEMO",
  }));
  const bar = openBar();
  const start = bar.answers.get("POST /api/v2/going-runs");
  bar.answers.set("POST /api/v2/going-runs", () => {
    throw new TypeError("the connection was lost");
  });
  try {
    bar.reopen({ path: "/issues/DEMO-7" });
    await flush();
    expect(screen.getByTestId("search-scope").textContent).toContain("DEMO-7");
    await pressFile(bar);
    expect(said()).toContain("files no second one");
    if (start !== undefined) bar.answers.set("POST /api/v2/going-runs", start);
    await bar.user.click(screen.getByRole("button", { name: /^Act on the whole project/ }));
    await flush();
    expect(said(), "the promise still shown after the widening").toContain("files no second one");
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const [first, second] = startKeys(bar);
    expect(first).toBeString();
    expect(second, "Try again after the promise that it files no second one").toBe(first);
  } finally {
    bar.restore();
    getIssue.mockRestore();
  }
});

function startsSent(bar: Bar): readonly { readonly key: unknown; readonly mode: unknown }[] {
  return bar.sent
    .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
    .map((one) => ({ key: one.key, mode: Reflect.get(one.body as object, "mode") }));
}

async function chooseMode(bar: Bar, mode: "Ask" | "Auto-review"): Promise<void> {
  await bar.user.click(screen.getByRole("button", { name: /Approvals/u }));
  await bar.user.click(screen.getByRole("radio", { name: new RegExp(`^${mode}`, "u") }));
  await flush();
}

async function lostWith(
  saved: "ask" | "auto_review",
  then: (bar: Bar, start: ((body: unknown) => unknown) | undefined) => void
): Promise<Bar> {
  const bar = openBar({ approvalMode: () => Promise.resolve({ mode: saved }) });
  const start = bar.answers.get("POST /api/v2/going-runs");
  bar.answers.set("POST /api/v2/going-runs", () => {
    throw new TypeError("the connection was lost");
  });
  await flush();
  await pressFile(bar);
  expect(said()).toContain("files no second one");
  then(bar, start);
  return bar;
}

test("a filing whose answer was lost under Auto-review goes again with Ask under its key once the bar shows Ask", async () => {
  const bar = await lostWith("auto_review", (bar, start) => {
    if (start !== undefined) bar.answers.set("POST /api/v2/going-runs", start);
  });
  try {
    await chooseMode(bar, "Ask");
    expect(said(), "no other mode is named").not.toContain("first sent with");
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const [first, second] = startsSent(bar);
    expect(second?.key, "the key sent again").toBe(first?.key);
    expect([first?.mode, second?.mode], "the modes sent").toEqual(["auto_review", "ask"]);
    expect(startsSent(bar), "only the Ask filing after the lost one").toHaveLength(2);
    expect(keptFiling(), "the filing handed on").toMatchObject({ mode: "ask", run: "run-1" });
  } finally {
    bar.restore();
  }
});

test("a filing whose answer was lost under Ask goes again with Ask when the bar shows Auto-review, and says so beside Try again", async () => {
  const bar = await lostWith("ask", (bar, start) => {
    if (start !== undefined) bar.answers.set("POST /api/v2/going-runs", start);
  });
  try {
    await chooseMode(bar, "Auto-review");
    expect(said()).toContain("Try again sends it with Ask, the mode it was first sent with.");
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const [first, second] = startsSent(bar);
    expect(second?.key, "the key sent again").toBe(first?.key);
    expect([first?.mode, second?.mode], "the modes sent").toEqual(["ask", "ask"]);
  } finally {
    bar.restore();
  }
});

function keyReused(): never {
  throw new ApiError(422, {
    code: IDEMPOTENCY_KEY_REUSED,
    error: "Idempotency-Key was already used for a different request",
  });
}

test("a first filing that landed under Auto-review with its answer lost gives back its issue on Try again under Ask, and no second filing is made", async () => {
  const bar = await lostWith("auto_review", (bar, start) => {
    bar.answers.set("POST /api/v2/going-runs", (body) => {
      if (Reflect.get(body as object, "mode") === "ask") keyReused();
      return start?.(body);
    });
  });
  try {
    await chooseMode(bar, "Ask");
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const sent = startsSent(bar);
    expect(new Set(sent.map((one) => one.key)).size, "the keys sent").toBe(1);
    expect(
      sent.map((one) => one.mode),
      "the modes sent"
    ).toEqual(["auto_review", "ask", "auto_review"]);
    expect(keptFiling(), "the filing handed on").toMatchObject({
      mode: "auto_review",
      run: "run-1",
      words,
    });
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      issues: ["DEMO-31"],
      plan: filing,
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { state: "done" });
    expect(bar.onClose, "the bar hands the filed issue to the page's notice").toHaveBeenCalled();
    expect(startsSent(bar), "no filing after the answer").toHaveLength(3);
  } finally {
    bar.restore();
  }
});

test("a first filing that reached Dispatch under Auto-review, whose saved answer cannot be read either, says so and sends no new key", async () => {
  const bar = await lostWith("auto_review", (bar) => {
    bar.answers.set("POST /api/v2/going-runs", (body) => {
      if (Reflect.get(body as object, "mode") === "ask") keyReused();
      throw new TypeError("the connection was lost");
    });
  });
  try {
    await chooseMode(bar, "Ask");
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    expect(said()).toContain(
      "Dispatch already has this filing, sent with Auto-review, and ran nothing new."
    );
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const keys = startsSent(bar).map((one) => one.key);
    expect(keys).toHaveLength(5);
    expect(new Set(keys).size, "the keys sent").toBe(1);
  } finally {
    bar.restore();
  }
});

function holdsTheAsk(
  bar: Bar,
  start: ((body: unknown) => unknown) | undefined,
  readable: boolean
): void {
  let held: { readonly answer: unknown } | undefined;
  bar.answers.set("POST /api/v2/going-runs", (body) => {
    const ask = Reflect.get(body as object, "mode") === "ask";
    if (held === undefined && ask) {
      held = { answer: start?.(body) };
      throw new TypeError("the connection was lost");
    }
    if (held === undefined) throw new TypeError("the connection was lost");
    if (!ask) keyReused();
    if (!readable) throw new TypeError("the connection was lost");
    return held.answer;
  });
}

async function askThenAutoReview(bar: Bar): Promise<void> {
  await chooseMode(bar, "Ask");
  await bar.user.click(screen.getByRole("button", { name: "Try again" }));
  await flush();
  expect(said()).toContain("files no second one");
  await chooseMode(bar, "Auto-review");
  await bar.user.click(screen.getByRole("button", { name: "Try again" }));
  await flush();
}

test("a filing whose Auto-review never arrived and whose Ask arrived with its answer lost gives back the Ask filing on Try again under Auto-review", async () => {
  const bar = await lostWith("auto_review", (bar, start) => holdsTheAsk(bar, start, true));
  try {
    await askThenAutoReview(bar);
    const sent = startsSent(bar);
    expect(new Set(sent.map((one) => one.key)).size, "the keys sent").toBe(1);
    expect(
      sent.map((one) => one.mode),
      "the modes sent"
    ).toEqual(["auto_review", "ask", "auto_review", "ask"]);
    expect(keptFiling(), "the filing handed on").toMatchObject({
      mode: "ask",
      run: "run-1",
      words,
    });
  } finally {
    bar.restore();
  }
});

test("a filing whose Auto-review and Ask both never arrived goes once with Auto-review when the bar shows it again", async () => {
  const bar = await lostWith("auto_review", (bar, start) => {
    bar.answers.set("POST /api/v2/going-runs", (body) => {
      if (Reflect.get(body as object, "mode") === "ask") {
        throw new TypeError("the connection was lost");
      }
      return start?.(body);
    });
  });
  try {
    await askThenAutoReview(bar);
    const sent = startsSent(bar);
    expect(new Set(sent.map((one) => one.key)).size, "the keys sent").toBe(1);
    expect(
      sent.map((one) => one.mode),
      "the modes sent"
    ).toEqual(["auto_review", "ask", "auto_review"]);
    expect(keptFiling(), "the filing handed on").toMatchObject({
      mode: "auto_review",
      run: "run-1",
      words,
    });
  } finally {
    bar.restore();
  }
});

test("a filing held with Ask whose saved answer cannot be read names Ask, the mode Dispatch has, after a Try again under Auto-review", async () => {
  const bar = await lostWith("auto_review", (bar, start) => holdsTheAsk(bar, start, false));
  try {
    await askThenAutoReview(bar);
    expect(said()).toContain(
      "Dispatch already has this filing, sent with Ask, and ran nothing new."
    );
    expect(startsSent(bar).map((one) => one.mode)).toEqual([
      "auto_review",
      "ask",
      "auto_review",
      "ask",
    ]);
  } finally {
    bar.restore();
  }
});

function storedTab(): Map<string, string> {
  const stored = new Map<string, string>();
  for (let at = 0; at < window.sessionStorage.length; at += 1) {
    const key = window.sessionStorage.key(at);
    if (key !== null) stored.set(key, window.sessionStorage.getItem(key) ?? "");
  }
  return stored;
}

async function fileInShell(shell: Shell): Promise<void> {
  await typeInBar(shell, words);
  await shell.user.click(await screen.findByRole("option", { name: FILE_ROW }));
  await flush();
}

function notice(): string {
  return screen.getByTestId("going-filing").textContent ?? "";
}

async function reloadedWhileOut(
  pressedAgo: number,
  by = ASKER
): Promise<{
  readonly key: string | undefined;
  readonly shell: Shell;
}> {
  const first = openShell();
  first.answers.set("POST /api/v2/going-runs", () => new Promise(() => undefined));
  let stored = new Map<string, string>();
  let key: string | undefined;
  try {
    await fileInShell(first);
    [key] = startKeys(first);
    stored = storedTab();
  } finally {
    first.restore();
    act(() => resetFiling());
  }
  for (const [name, value] of stored) {
    const at = Reflect.get(JSON.parse(value) as object, "at");
    if (typeof at === "number") {
      const moved = JSON.stringify({ ...JSON.parse(value), at: at - pressedAgo });
      stored.set(name, moved.replaceAll(ASKER, by));
    }
  }
  const shell = openShell({ bar: false, tab: stored });
  await flush();
  return { key, shell };
}

test("a filing whose answer is lost after the bar closed comes back in the page's notice, and its Try again sends the same key", async () => {
  const shell = openShell();
  const start = shell.answers.get("POST /api/v2/going-runs");
  let fail: (error: unknown) => void = () => undefined;
  shell.answers.set(
    "POST /api/v2/going-runs",
    () =>
      new Promise((_resolve, reject) => {
        fail = reject;
      })
  );
  try {
    await fileInShell(shell);
    await shell.user.keyboard("{Escape}");
    await flush();
    expect(notice(), "the filing while it is out").toContain("Filing in DEMO");
    if (start !== undefined) shell.answers.set("POST /api/v2/going-runs", start);
    await act(async () => fail(new TypeError("the connection was lost")));
    await flush();
    expect(notice(), "the filing once its answer is lost").toContain(
      "The issue may have been made"
    );
    await shell.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const [first, second, more] = startKeys(shell);
    expect(second, "the key of the Try again").toBe(first);
    expect(more).toBeUndefined();
    expect(keptFiling(), "the filing handed on").toMatchObject({ run: "run-1", words });
  } finally {
    shell.restore();
  }
});

test("a filing out at a reload goes again under its key on its own after the reload, and the page's notice shows it", async () => {
  const { key, shell } = await reloadedWhileOut(0);
  try {
    expect(key).toBeString();
    expect(startKeys(shell), "the keys sent after the reload").toEqual([key]);
    const sent = shell.sent.find((one) => one.path === "/api/v2/going-runs");
    expect(Reflect.get((sent?.body ?? {}) as object, "words")).toBe(words);
    expect(keptFiling(), "the filing handed on").toMatchObject({ run: "run-1", words });
  } finally {
    shell.restore();
  }
});

test("a filing pressed longer ago than a kept write resumes on its own sends nothing after the reload, and its notice's Try again sends its key", async () => {
  const { key, shell } = await reloadedWhileOut(KEPT_SEND_RESUME_MS + 1_000);
  try {
    expect(startKeys(shell), "the keys sent without a press").toEqual([]);
    expect(notice()).toContain("The issue may have been made");
    await shell.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    expect(startKeys(shell), "the keys sent by the press").toEqual([key]);
    expect(keptFiling(), "the filing handed on").toMatchObject({ run: "run-1", words });
  } finally {
    shell.restore();
  }
});

test("a filing another person left out at a reload sends nothing and shows nothing after the reload", async () => {
  const { shell } = await reloadedWhileOut(0, "bo@example.com");
  try {
    expect(startKeys(shell), "the keys sent").toEqual([]);
    expect(screen.queryByTestId("going-filing")).toBeNull();
    expect(window.sessionStorage.getItem("dispatch.filing-out")).toBeNull();
  } finally {
    shell.restore();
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
