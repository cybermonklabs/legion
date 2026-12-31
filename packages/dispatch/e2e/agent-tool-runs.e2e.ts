/** @stack real a session's finished commands, one reply after another as Oh My Pi sends them,
 *  reach the live view through the relay's replay and its live frames, and only a laid-out page
 *  shows that they fold into one line, that a press opens it in place, and that it stays open
 *  when the next command ends */
import {
  type AgentStreamFrame,
  type AgentStreamPart,
  DELIVERY_CAPABILITIES,
} from "@legion/contracts";

import { type FakeSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { frontLiveView } from "./live-views";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const COMMANDS = ["lint", "build", "test", "pack"] as const;

const MODEL = "anthropic/claude-opus-5-6";

function ended(at: number, id: string, seq: number, failed = false): AgentStreamFrame {
  return {
    kind: "tool-result",
    result: {
      at,
      endedAt: at,
      isError: failed,
      output: `${id} ${failed ? "failed" : "passed"}`,
      status: failed ? "failed" : "completed",
      toolCallId: id,
      toolName: "bash",
      view: { exitCode: failed ? 1 : 0, kind: "execute" },
    },
    seq,
    v: 1,
  };
}

function call(at: number, id: (typeof COMMANDS)[number], index: number): AgentStreamPart {
  return {
    argsText: JSON.stringify({ command: `make ${id}` }),
    kind: "execute",
    startedAt: at - 49_000 + index * 1_000,
    status: "in_progress",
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
