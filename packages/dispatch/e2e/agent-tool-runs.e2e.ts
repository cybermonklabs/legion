/** @stack real a session's finished commands, one reply after another as Oh My Pi sends them,
 *  reach the live view through the relay's replay and its live frames, and only a laid-out page
 *  shows that they fold into one line, that a press opens it in place, and that it stays open
 *  when the next command ends */
import {
  type AgentStreamFrame,
  type AgentStreamMessage,
  type AgentStreamPart,
  type AgentStreamToolStatus,
  DELIVERY_CAPABILITIES,
} from "@legion/contracts";

import { type FakeSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { frontLiveView } from "./live-views";
import { expectClearPresses } from "./press-areas";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const COMMANDS = ["lint", "build", "test", "pack"] as const;

const MODEL = "anthropic/claude-opus-5-6";

function ended(
  at: number,
  id: string,
  seq: number,
  failed = false,
  output = `${id} ${failed ? "failed" : "passed"}`
): AgentStreamFrame {
  return {
    kind: "tool-result",
    result: {
      at,
      endedAt: at,
      isError: failed,
      output,
      status: failed ? "failed" : "completed",
      toolCallId: id,
      toolName: "bash",
      view: { exitCode: failed ? 1 : 0, kind: "execute" },
    },
    seq,
    v: 1,
  };
}

function call(
  at: number,
  id: (typeof COMMANDS)[number],
  index: number,
  status: AgentStreamToolStatus = "in_progress"
): AgentStreamPart {
  return {
    argsText: JSON.stringify({ command: `make ${id}` }),
    kind: "execute",
    startedAt: at - 49_000 + index * 1_000,
    status,
    title: `Run ${id}`,
    toolCallId: id,
    toolName: "bash",
    type: "tool-call",
    view: { command: `make ${id}`, cwd: "/work/importer", kind: "execute" },
  };
}

function reply(at: number, id: string, seq: number, parts: AgentStreamPart[]): AgentStreamFrame {
  return {
    kind: "message",
    message: { at, id, model: MODEL, parts, role: "assistant", streaming: false },
    seq,
    v: 1,
  };
}

function frames(at: number): AgentStreamFrame[] {
  return [
    {
      kind: "message",
      message: {
        at: at - 60_000,
        id: "u1",
        parts: [{ text: "Check the importer before the release.", type: "text" }],
        role: "user",
        streaming: false,
      },
      seq: 1,
      v: 1,
    },
    reply(at - 50_000, "a1", 2, [
      { text: "I run each check in turn.", type: "text" },
      call(at, "lint", 0),
      call(at, "build", 1),
    ]),
    reply(at - 49_500, "a2", 3, [call(at, "test", 2)]),
    reply(at - 49_000, "a3", 4, [call(at, "pack", 3)]),
    ended(at - 48_000, "lint", 5),
    ended(at - 47_000, "build", 6, true),
    ended(at - 46_000, "test", 7),
  ];
}

async function expectOneLine(line: Locator): Promise<void> {
  const reading = await line.evaluate((header) => {
    const lineHeight = Number.parseFloat(getComputedStyle(header).lineHeight);
    const boxes = [...header.children]
      .map((part) => part.getBoundingClientRect())
      .filter((box) => box.width > 0 && box.height > 0);
    const top = Math.min(...boxes.map((box) => box.top));
    const bottom = Math.max(...boxes.map((box) => box.bottom));
    return { lineHeight, parts: boxes.length, span: bottom - top };
  });
  expect(reading.parts, "the folded line lays out its parts").toBeGreaterThan(1);
  expect(reading.span, "the folded line's parts sit on one line").toBeLessThan(
    reading.lineHeight * 2
  );
}

test("finished commands fold into one line across replies, a press opens it in place, a running command stays out, and the opened line stays open as the run grows", async ({
  browser,
}) => {
  const session: FakeSession = {
    capabilities: [...DELIVERY_CAPABILITIES],
    dir: "/workspaces/importer",
    last_seen: Date.now() - 5_000,
    machine_id: "importer-host",
    roles: [],
    session_id: crypto.randomUUID(),
    title: "Importer",
  };
  await setLiveSessions([session]);
  const now = Date.now();
  await publishAgentStreamFrame(
    session.session_id,
    { frames: frames(now), session_id: session.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${session.session_id}/live`);
    const view = frontLiveView(page);
    const turn = (id: string) => view.locator(`[data-message-id="${id}"]`);
    const run = turn("a1").getByTestId("agent-tool-run");
    const line = run.getByTestId("agent-tool-run-header");
    await expect(run).toHaveCount(1);
    await expect(view.getByTestId("agent-tool-run")).toHaveCount(1);
    await expect(run).toHaveAttribute("data-kind", "execute");
    await expect(turn("a2")).toHaveText("");
    await expect(view.getByTestId("agent-message-model")).toHaveCount(2);
    await expect(line).toHaveText("Ran 3 commands1 failed");
    await expect(line).toHaveAttribute("aria-expanded", "false");
    await expectOneLine(line);

    const rows = view.getByTestId("agent-tool-call");
    await expect(rows).toHaveCount(1);
    await expect(turn("a3").getByTestId("agent-tool-call")).toHaveCount(1);
    await expect(rows.first()).toHaveAttribute("data-status", "in_progress");
    await expect(rows.first().getByTestId("agent-tool-header")).toContainText("Run pack");

    await line.click();
    await expect(line).toHaveAttribute("aria-expanded", "true");
    const inside = run.getByTestId("agent-tool-call");
    await expect(inside).toHaveCount(3);
    await expect(inside.nth(1)).toHaveAttribute("data-status", "failed");
    await expect(inside.nth(1).getByTestId("agent-tool-header")).toContainText("Run build");

    await publishAgentStreamFrame(session.session_id, { ...ended(Date.now(), "pack", 8) });
    await expect(line).toHaveText("Ran 4 commands1 failed");
    await expect(line).toHaveAttribute("aria-expanded", "true");
    await expect(inside).toHaveCount(4);
    await expect(rows).toHaveCount(4);
    await expect(inside.nth(3).getByTestId("agent-tool-header")).toContainText("Run pack");
    await expect(turn("a3")).toHaveText("");
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

test("a command a person opened from the keyboard keeps the focus when the next command ends and folds it into a run", async ({
  browser,
}) => {
  const session: FakeSession = {
    capabilities: [...DELIVERY_CAPABILITIES],
    dir: "/workspaces/importer",
    last_seen: Date.now() - 5_000,
    machine_id: "importer-host",
    roles: [],
    session_id: crypto.randomUUID(),
    title: "Importer",
  };
  await setLiveSessions([session]);
  const now = Date.now();
  await publishAgentStreamFrame(
    session.session_id,
    { frames: frames(now).slice(0, 5), session_id: session.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${session.session_id}/live`);
    const view = frontLiveView(page);
    const turn = view.locator('[data-message-id="a1"]');
    const lint = (scope: Locator) =>
      scope
        .getByTestId("agent-tool-call")
        .filter({ hasText: "Run lint" })
        .getByTestId("agent-tool-header");
    await expect(turn.getByTestId("agent-tool-call")).toHaveCount(2);
    await expect(view.getByTestId("agent-tool-run")).toHaveCount(0);
    await lint(turn).focus();
    await page.keyboard.press("Enter");
    await expect(lint(turn)).toHaveAttribute("aria-expanded", "true");
    await expect(lint(turn)).toBeFocused();

    await publishAgentStreamFrame(session.session_id, { ...ended(Date.now(), "build", 6, true) });
    const run = turn.getByTestId("agent-tool-run");
    await expect(run.getByTestId("agent-tool-run-header")).toHaveText("Ran 2 commands1 failed");
    await expect(run.getByTestId("agent-tool-run-header")).toHaveAttribute("aria-expanded", "true");
    await expect(lint(run)).toHaveAttribute("aria-expanded", "true");
    await expect(lint(run)).toBeFocused();
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

test("a folded run holds its calls' names where the browser's find reaches them, and a match opens the run, which stays open as it grows and folds at a press", async ({
  browser,
}) => {
  const session: FakeSession = {
    capabilities: [...DELIVERY_CAPABILITIES],
    dir: "/workspaces/importer",
    last_seen: Date.now() - 5_000,
    machine_id: "importer-host",
    roles: [],
    session_id: crypto.randomUUID(),
    title: "Importer",
  };
  await setLiveSessions([session]);
  const now = Date.now();
  await publishAgentStreamFrame(
    session.session_id,
    { frames: frames(now), session_id: session.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${session.session_id}/live`);
    const view = frontLiveView(page);
    const run = view.locator('[data-message-id="a1"]').getByTestId("agent-tool-run");
    const line = run.getByTestId("agent-tool-run-header");
    await expect(line).toHaveText("Ran 3 commands1 failed");
    const box = run.locator(`[id="${await line.getAttribute("aria-controls")}"]`);
    await expect(box).toHaveAttribute("hidden", "until-found");
    await expect(box).toHaveCSS("content-visibility", "hidden");
    await expect(box).toBeHidden();
    for (const name of ["Run lint", "Run build", "Run test"]) {
      await expect(box).toContainText(name);
    }

    await box.dispatchEvent("beforematch");
    await expect(line).toHaveAttribute("aria-expanded", "true");
    await expect(box).not.toHaveAttribute("hidden");
    const inside = run.getByTestId("agent-tool-call");
    await expect(inside).toHaveCount(3);
    await expect(inside.nth(1).getByTestId("agent-tool-header")).toContainText("Run build");
    await expect(inside.nth(1)).toBeVisible();

    await publishAgentStreamFrame(session.session_id, { ...ended(Date.now(), "pack", 8) });
    await expect(line).toHaveText("Ran 4 commands1 failed");
    await expect(line).toHaveAttribute("aria-expanded", "true");
    await expect(inside).toHaveCount(4);

    await line.click();
    await expect(line).toHaveAttribute("aria-expanded", "false");
    await expect(box).toHaveAttribute("hidden", "until-found");
    await expect(box).toContainText("Run pack");
    await expect(inside).toHaveCount(0);
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

const TARGET_COMMAND = "make alpha-command-separate-token";

function framesWithTitledCommand(at: number): AgentStreamFrame[] {
  const target: AgentStreamPart = {
    argsText: JSON.stringify({ command: TARGET_COMMAND }),
    kind: "execute",
    startedAt: at - 48_000,
    status: "in_progress",
    title: "Inspect asterfindtarget",
    toolCallId: "target",
    toolName: "bash",
    type: "tool-call",
    view: { command: TARGET_COMMAND, cwd: "/work/importer", kind: "execute" },
  };
  const output = Array.from({ length: 40 }, (_, line) => `tree line ${line + 1}`).join("\n");
  return [
    reply(at - 50_000, "a1", 1, [
      { text: "I look at the tree first.", type: "text" },
      call(at, "lint", 0),
      target,
      call(at, "build", 2),
      call(at, "test", 3),
      call(at, "pack", 4),
    ]),
    ended(at - 48_000, "lint", 2),
    ended(at - 47_000, "target", 3, false, output),
    ended(at - 46_000, "build", 4),
    ended(at - 45_000, "test", 5),
    ended(at - 44_000, "pack", 6),
  ];
}

function wordsInScrollport(
  scroller: Locator,
  words: string
): Promise<{ bottom: number; portBottom: number; portTop: number; top: number } | null> {
  return scroller.evaluate(async (port, words) => {
    await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));
    const texts = document.createTreeWalker(port, NodeFilter.SHOW_TEXT);
    for (let node = texts.nextNode(); node !== null; node = texts.nextNode()) {
      const at = node.textContent?.indexOf(words) ?? -1;
      if (at < 0) continue;
      const range = document.createRange();
      range.setStart(node, at);
      range.setEnd(node, at + words.length);
      const shown = range.getBoundingClientRect();
      const portTop = port.getBoundingClientRect().top + port.clientTop;
      const portBottom = portTop + port.clientHeight;
      return { bottom: shown.bottom, portBottom, portTop, top: shown.top };
    }
    return null;
  }, words);
}

for (const width of [1280, 390]) {
  test(`at ${width} px, Chrome's jump to the command of a titled call in a folded run opens the run and that call, puts the command inside the transcript's scrollport and stops following the live end`, async ({
    browser,
  }) => {
    const session: FakeSession = {
      capabilities: [...DELIVERY_CAPABILITIES],
      dir: "/workspaces/importer",
      last_seen: Date.now() - 5_000,
      machine_id: "importer-host",
      roles: [],
      session_id: crypto.randomUUID(),
      title: "Importer",
    };
    await setLiveSessions([session]);
    await publishAgentStreamFrame(
      session.session_id,
      { frames: framesWithTitledCommand(Date.now()), session_id: session.session_id, v: 1 },
      "replay"
    );
    const context = await asUser(browser, "alice");
    const page = await context.newPage();
    await page.setViewportSize({ height: 800, width });
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
    try {
      await page.goto(`/agents/${session.session_id}/live`);
      const run = frontLiveView(page).getByTestId("agent-tool-run");
      const line = run.getByTestId("agent-tool-run-header");
      await expect(line).toHaveText("Ran 5 commandsdone");
      await expect(line).toHaveAttribute("aria-expanded", "false");
      await expect(run.getByTestId("agent-tool-call")).toHaveCount(0);

      const cdp = await context.newCDPSession(page);
      await cdp.send("Page.navigate", {
        transitionType: "typed",
        url: `${page.url()}#:~:text=${TARGET_COMMAND.replaceAll("-", "%2D")}`,
      });
      await expect(line).toHaveAttribute("aria-expanded", "true");
      const target = run
        .getByTestId("agent-tool-call")
        .filter({ hasText: "Inspect asterfindtarget" });
      await expect(target.getByTestId("agent-tool-header")).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(target.getByTestId("agent-terminal")).toContainText(TARGET_COMMAND);
      const thread = frontLiveView(page).getByTestId("agent-thread");
      await expect
        .poll(async () => {
          const at = await wordsInScrollport(thread, TARGET_COMMAND);
          return at !== null && at.top >= at.portTop && at.bottom <= at.portBottom;
        }, "the command stands inside the transcript's scrollport")
        .toBe(true);
      await expect(
        frontLiveView(page).getByRole("button", { name: "Jump to latest" })
      ).toBeVisible();
      await expect(
        run
          .getByTestId("agent-tool-call")
          .filter({ hasText: "Run lint" })
          .getByTestId("agent-tool-header")
      ).toHaveAttribute("aria-expanded", "false");
      expect(errors, "uncaught errors on the page").toEqual([]);
    } finally {
      await context.close();
    }
  });
}

function framesWithEachFold(at: number): AgentStreamFrame[] {
  const event = (
    seq: number,
    id: string,
    words: readonly string[],
    more: Partial<AgentStreamMessage>
  ): AgentStreamFrame => ({
    kind: "message",
    message: {
      at: at - 40_000 + seq * 1_000,
      id,
      parts: words.map((text) => ({ text, type: "text" })),
      role: "user",
      streaming: false,
      ...more,
    },
    seq,
    v: 1,
  });
  return [
    ...frames(at),
    reply(at - 32_000, "a4", 8, [
      { text: "The package needs one more file.", type: "reasoning" },
      { text: "I add the file.", type: "text" },
    ]),
    event(9, "e:omp:first", ["Oh My Pi hook context:", "The hook ran.\nIts second line."], {
      eventKind: "notice",
    }),
    event(10, "e:omp:second", ["Oh My Pi hook context:", "It ran again.\nIts second line."], {
      eventKind: "notice",
    }),
    event(11, "e:omp:cut", ["Oh My Pi compaction:", "What came before.\nThe next step."], {
      eventKind: "compaction",
    }),
    event(
      12,
      "e:omp:long",
      ["Oh My Pi hook:", COMMANDS.flatMap((id) => [id, "done"]).join("\n")],
      {}
    ),
    event(13, "e:omp:job", ["Oh My Pi job result:", "The nightly build passed."], {
      backgroundJobs: [{ durationMs: 8_712, jobId: "bg_1", status: "completed", toolName: "bash" }],
    }),
  ];
}

// SLOW(>=2s): a sign-in on a touch screen, and a live view with eight folds read at two widths.
test("by touch, each fold in a session, of tool calls, a reasoning, notices, a compaction, a long event and a job's result, takes a 44 px press that covers no words and meets no other control, open and folded", async ({
  browser,
}) => {
  const session: FakeSession = {
    capabilities: [...DELIVERY_CAPABILITIES],
    dir: "/workspaces/importer",
    last_seen: Date.now() - 5_000,
    machine_id: "importer-host",
    roles: [],
    session_id: crypto.randomUUID(),
    title: "Importer",
  };
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    session.session_id,
    { frames: framesWithEachFold(Date.now()), session_id: session.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    for (const width of [1280, 390]) {
      await page.setViewportSize({ height: 2400, width });
      await page.goto(`/agents/${session.session_id}/live`);
      const view = frontLiveView(page);
      const folds = view.locator(
        ["tool-run-header", "tool-header", "reasoning-toggle", "event-toggle"]
          .map((name) => `[data-testid="agent-${name}"]`)
          .join(", ")
      );
      await expect(folds).toHaveCount(8);
      const reasoning = view.getByTestId("agent-reasoning-toggle");
      await expect(reasoning).toHaveAttribute("aria-expanded", "true");
      await reasoning.tap();
      for (const open of [false, true]) {
        for (const fold of (await folds.all()).reverse()) {
          if (open) await fold.tap();
          await expect(fold).toHaveAttribute("aria-expanded", `${open}`);
        }
        await expectClearPresses(folds, `at ${width} px, open: ${open}`);
        const besideFold = await folds.evaluateAll((all) =>
          all
            .filter((fold) => fold.hasAttribute("data-design-dense"))
            .map((fold) => (fold.parentElement?.clientWidth ?? 0) - fold.clientWidth)
        );
        const lines = open ? 9 : 6;
        expect(besideFold, "px of each line beside its fold").toEqual(Array(lines).fill(0));
      }
    }
  } finally {
    await context.close();
  }
});

test("a command whose turn ended with no result reads incomplete, a notice between two commands of one reply ends neither, and the plugin's own end reaches the row live", async ({
  browser,
}) => {
  const session: FakeSession = {
    capabilities: [...DELIVERY_CAPABILITIES],
    dir: "/workspaces/importer",
    last_seen: Date.now() - 5_000,
    machine_id: "importer-host",
    roles: [],
    session_id: crypto.randomUUID(),
    title: "Importer",
  };
  await setLiveSessions([session]);
  const now = Date.now();
  const said = (at: number, id: string, seq: number, text: string): AgentStreamFrame => ({
    kind: "message",
    message: { at, id, parts: [{ text, type: "text" }], role: "user", streaming: false },
    seq,
    v: 1,
  });
  await publishAgentStreamFrame(
    session.session_id,
    {
      frames: [
        said(now - 60_000, "u1", 1, "Check the importer before the release."),
        reply(now - 50_000, "a1", 2, [call(now, "lint", 0)]),
        said(now - 40_000, "u2", 3, "Skip lint and build it."),
        reply(now - 30_000, "a2", 4, [call(now, "build", 1)]),
        {
          kind: "message",
          message: {
            at: now - 29_000,
            eventKind: "notice",
            id: "e:notice-build",
            parts: [{ text: "Hook output:", type: "text" }],
            role: "user",
            streaming: false,
          },
          seq: 5,
          v: 1,
        },
        reply(now - 28_000, "a3", 6, [call(now, "test", 2)]),
      ],
      session_id: session.session_id,
      v: 1,
    },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${session.session_id}/live`);
    const view = frontLiveView(page);
    const row = (id: string) =>
      view.locator(`[data-message-id="${id}"]`).getByTestId("agent-tool-call");
    await expect(row("a1")).toHaveAttribute("data-status", "incomplete");
    await expect(row("a2")).toHaveAttribute("data-status", "in_progress");
    await expect(row("a3")).toHaveAttribute("data-status", "in_progress");

    await publishAgentStreamFrame(session.session_id, {
      ...reply(now - 28_000, "a3", 7, [call(now, "test", 2, "incomplete")]),
    });
    await expect(row("a3")).toHaveAttribute("data-status", "incomplete");
    await expect(row("a2")).toHaveAttribute("data-status", "in_progress");
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

test("a command whose plugin says it runs on in the background reads running after a later turn, and its end reaches the row live", async ({
  browser,
}) => {
  const session: FakeSession = {
    capabilities: [...DELIVERY_CAPABILITIES],
    dir: "/workspaces/importer",
    last_seen: Date.now() - 5_000,
    machine_id: "importer-host",
    roles: [],
    session_id: crypto.randomUUID(),
    title: "Importer",
  };
  await setLiveSessions([session]);
  const now = Date.now();
  const said = (at: number, id: string, seq: number, text: string): AgentStreamFrame => ({
    kind: "message",
    message: { at, id, parts: [{ text, type: "text" }], role: "user", streaming: false },
    seq,
    v: 1,
  });
  const background = (seq: number, status: "in_progress" | "completed"): AgentStreamFrame => ({
    kind: "tool-result",
    result: {
      at: now - 49_000,
      endedAt: now - 49_000,
      isError: false,
      output: "Background job bg_1 started.",
      status,
      toolCallId: "lint",
      toolName: "bash",
    },
    seq,
    v: 1,
  });
  await publishAgentStreamFrame(
    session.session_id,
    {
      frames: [
        said(now - 60_000, "u1", 1, "Lint the importer in the background."),
        reply(now - 50_000, "a1", 2, [call(now, "lint", 0)]),
        background(3, "in_progress"),
        said(now - 40_000, "u2", 4, "What else?"),
        reply(now - 30_000, "a2", 5, [{ text: "Lint still runs.", type: "text" }]),
      ],
      session_id: session.session_id,
      v: 1,
    },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${session.session_id}/live`);
    const row = frontLiveView(page)
      .locator('[data-message-id="a1"]')
      .getByTestId("agent-tool-call");
    await expect(row).toHaveAttribute("data-status", "in_progress");

    await publishAgentStreamFrame(session.session_id, { ...background(6, "completed") });
    await expect(row).toHaveAttribute("data-status", "completed");
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});
