/** @stack real a session's tool calls reach the live view through the relay's replay, and only a
 *  laid-out page shows whether each tool call's row reads as one line until a press opens it, and
 *  whether an open question shows its words without a press */
import { type AgentStreamFrame, DELIVERY_CAPABILITIES } from "@legion/contracts";
import type { AgentStreamToolChild } from "@legion/contracts/agent-stream-tools";

import { type FakeSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { frontLiveView } from "./live-views";
import { faultsBesideOwnCorners, readPresses, TOUCH_PRESS } from "./press-areas";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const RAW_ONLY = "--raw-only-flag";

function frames(at: number): AgentStreamFrame[] {
  return [
    {
      kind: "message",
      message: {
        at: at - 60_000,
        id: "u1",
        parts: [{ text: "Move the importer to the new parser.", type: "text" }],
        role: "user",
        streaming: false,
      },
      seq: 1,
      v: 1,
    },
    {
      kind: "message",
      message: {
        at: at - 50_000,
        id: "a1",
        parts: [
          { text: "I run the parser tests, then fix the header row.", type: "text" },
          {
            argsText: JSON.stringify({ command: `bun test ${RAW_ONLY}` }),
            kind: "execute",
            startedAt: at - 49_000,
            status: "in_progress",
            title: "Run the parser tests",
            toolCallId: "bash-1",
            toolName: "bash",
            type: "tool-call",
            view: {
              command: "bun test src/parser.test.ts",
              cwd: "/work/importer",
              kind: "execute",
            },
          },
          {
            argsText: JSON.stringify({ input: `*** Update File: src/parser.ts ${RAW_ONLY}` }),
            kind: "edit",
            startedAt: at - 40_000,
            status: "in_progress",
            toolCallId: "edit-1",
            toolName: "edit",
            type: "tool-call",
            view: { kind: "edit", path: "src/parser.ts" },
          },
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 2,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at - 41_000,
        endedAt: at - 41_000,
        isError: true,
        output: "src/parser.test.ts:\n1 fail\nexpected 2, got 3",
        status: "failed",
        toolCallId: "bash-1",
        toolName: "bash",
        view: { exitCode: 2, kind: "execute" },
      },
      seq: 3,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at - 39_000,
        endedAt: at - 39_000,
        isError: false,
        output: "Edited src/parser.ts",
        status: "completed",
        toolCallId: "edit-1",
        toolName: "edit",
        view: {
          diff: {
            files: [
              {
                hunks: [
                  {
                    lines: [
                      { kind: "context", text: "const header = rows[0];" },
                      { kind: "removed", text: "const order = FIXED;" },
                      { kind: "added", text: "const order = readOrder(header);" },
                    ],
                    newStart: 40,
                    oldStart: 40,
                  },
                ],
                path: "src/parser.ts",
              },
            ],
            omitted: 12,
          },
          kind: "edit",
        },
      },
      seq: 4,
      v: 1,
    },
  ];
}

async function expectOneLine(row: Locator): Promise<void> {
  const reading = await row.getByTestId("agent-tool-header").evaluate((header) => {
    const lineHeight = Number.parseFloat(getComputedStyle(header).lineHeight);
    const boxes = [...header.children]
      .map((part) => part.getBoundingClientRect())
      .filter((box) => box.width > 0 && box.height > 0);
    const top = Math.min(...boxes.map((box) => box.top));
    const bottom = Math.max(...boxes.map((box) => box.bottom));
    return { lineHeight, parts: boxes.length, span: bottom - top };
  });
  expect(reading.parts, "the row's header lays out its parts").toBeGreaterThan(2);
  expect(reading.span, "the row's header parts sit on one line").toBeLessThan(
    reading.lineHeight * 2
  );
}

async function seedImporter(framesAt = frames): Promise<FakeSession> {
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
    { frames: framesAt(Date.now()), session_id: session.session_id, v: 1 },
    "replay"
  );
  return session;
}

test("a command's row and an edit's row each read as one line, and open to the command's output and the edit's changed lines", async ({
  browser,
}) => {
  const session = await seedImporter();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${session.session_id}/live`);
    const rows = frontLiveView(page).getByTestId("agent-tool-call");
    await expect(rows).toHaveCount(2);
    const [command, edit] = [rows.nth(0), rows.nth(1)];

    await expect(command.getByTestId("agent-tool-header")).toHaveText(
      "Run the parser testsfailedexit 28s"
    );
    await expectOneLine(command);
    await command.getByTestId("agent-tool-header").click();
    await expect(command.getByTestId("agent-terminal")).toContainText(
      "/work/importer $ bun test src/parser.test.ts"
    );
    await expect(command.getByTestId("agent-terminal-output")).toHaveText(
      "src/parser.test.ts:\n1 fail\nexpected 2, got 3"
    );
    await expect(command).not.toContainText(RAW_ONLY);

    await expect(edit.getByTestId("agent-tool-header")).toHaveText("src/parser.tsdone1s");
    await expectOneLine(edit);
    await edit.getByTestId("agent-tool-header").click();
    await expect(edit.getByTestId("agent-diff-file")).toContainText("src/parser.ts+1 −1");
    await expect(edit.getByTestId("agent-diff-line")).toHaveText([
      "40 const header = rows[0];",
      "removed: 41−const order = FIXED;",
      "added: 41+const order = readOrder(header);",
    ]);
    await expect(edit).toContainText("12 more lines not shown");
    await expect(edit).not.toContainText(RAW_ONLY);
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

function fallbackFrames(at: number): AgentStreamFrame[] {
  return [
    {
      kind: "message",
      message: {
        at: at - 60_000,
        id: "a2",
        parts: [
          {
            argsText: JSON.stringify({ path: `src/parser.ts ${RAW_ONLY}` }),
            kind: "read",
            startedAt: at - 50_000,
            status: "in_progress",
            title: "Read the parser's header code",
            toolCallId: "read-1",
            toolName: "read",
            type: "tool-call",
            view: { kind: "read", limit: 20, line: 40, path: "src/parser.ts" },
          },
          {
            argsText: JSON.stringify({ pattern: `readOrder ${RAW_ONLY}` }),
            kind: "search",
            startedAt: at - 48_000,
            status: "in_progress",
            title: "Find readOrder",
            toolCallId: "search-1",
            toolName: "grep",
            type: "tool-call",
            view: { kind: "search", path: "src", query: "readOrder" },
          },
          {
            argsText: JSON.stringify({ url: `https://example.com/csv-notes ${RAW_ONLY}` }),
            kind: "fetch",
            startedAt: at - 45_000,
            status: "in_progress",
            title: "Fetch the CSV notes",
            toolCallId: "fetch-1",
            toolName: "fetch",
            type: "tool-call",
            view: { kind: "fetch", query: "header rows", url: "https://example.com/csv-notes" },
          },
          {
            argsText: JSON.stringify({ symbol: `readOrder ${RAW_ONLY}` }),
            kind: "other",
            startedAt: at - 44_000,
            status: "in_progress",
            title: "Find the callers of readOrder",
            toolCallId: "other-1",
            toolName: "lsp",
            type: "tool-call",
          },
          {
            argsText: JSON.stringify({ pattern: `FIXED ${RAW_ONLY}` }),
            toolCallId: "legacy-1",
            toolName: "grep_legacy",
            type: "tool-call",
          },
          {
            argsText: JSON.stringify({ question: `Which order wins? ${RAW_ONLY}` }),
            kind: "question",
            status: "pending",
            toolCallId: "question-1",
            toolName: "ask",
            type: "tool-call",
            view: {
              kind: "question",
              more: [{ choices: ["Yes", "No"], question: "Keep the old flag?" }],
              omitted: 2,
              question: {
                choices: ["File order", "Header order"],
                omitted: 1,
                question: "Which order wins?",
              },
            },
          },
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 1,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at - 49_000,
        endedAt: at - 49_000,
        isError: false,
        output: "40 const header = rows[0];",
        status: "completed",
        toolCallId: "read-1",
        toolName: "read",
      },
      seq: 2,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at - 46_000,
        endedAt: at - 46_000,
        isError: false,
        output: "src/parser.ts:41",
        status: "completed",
        toolCallId: "search-1",
        toolName: "grep",
      },
      seq: 3,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at - 44_000,
        endedAt: at - 44_000,
        isError: true,
        output: "404 Not Found",
        status: "failed",
        toolCallId: "fetch-1",
        toolName: "fetch",
      },
      seq: 4,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at - 43_000,
        endedAt: at - 43_000,
        isError: false,
        output: "2 callers",
        status: "completed",
        toolCallId: "other-1",
        toolName: "lsp",
      },
      seq: 5,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at - 42_000,
        isError: false,
        output: "3 matches",
        toolCallId: "legacy-1",
        toolName: "grep_legacy",
      },
      seq: 6,
      v: 1,
    },
  ];
}

test("read, search, fetch, other and a call with no kind each read as one line and open to what the call carries, and an open question shows its words and choices", async ({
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
    { frames: fallbackFrames(Date.now()), session_id: session.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${session.session_id}/live`);
    const rows = frontLiveView(page).getByTestId("agent-tool-call");
    await expect(rows).toHaveCount(6);
    const [read, search, fetch, other, legacy, question] = [0, 1, 2, 3, 4, 5].map((index) =>
      rows.nth(index)
    );
    const opened = [
      { body: ["src/parser.ts", "lines 40 to 59", "40 const header = rows[0];"], row: read },
      { body: ["readOrder", "src", "src/parser.ts:41"], row: search },
      { body: ["https://example.com/csv-notes", "header rows", "404 Not Found"], row: fetch },
      { body: ["2 callers"], row: other },
      { body: ["3 matches"], row: legacy },
    ];
    await expect(read.getByTestId("agent-tool-header")).toHaveText(
      "Read the parser's header codedone1s"
    );
    await expect(search.getByTestId("agent-tool-header")).toHaveText("Find readOrderdone2s");
    await expect(fetch.getByTestId("agent-tool-header")).toHaveText("Fetch the CSV notesfailed1s");
    await expect(other.getByTestId("agent-tool-header")).toHaveText(
      "Find the callers of readOrderdone1s"
    );
    await expect(legacy.getByTestId("agent-tool-header")).toHaveText("grep_legacydone");
    for (const { body, row } of opened) {
      await expectOneLine(row);
      await row.getByTestId("agent-tool-header").click();
      for (const words of body)
        await expect(row.getByTestId("agent-tool-body")).toContainText(words);
      await expect(row).not.toContainText(RAW_ONLY);
    }

    await expect(question.getByTestId("agent-tool-header")).toHaveText(
      "Question from the agentpending"
    );
    await expect(question.getByTestId("agent-question")).toHaveText([
      "Which order wins?File orderHeader order1 more choice not shown",
      "Keep the old flag?YesNo",
    ]);
    await expect(question).toContainText("2 more questions not shown");
    await expect(question).not.toContainText(RAW_ONLY);
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

function planFrames(at: number): AgentStreamFrame[] {
  const entries = [
    { content: "Read the notes", status: "completed" as const },
    { content: "Count the files", status: "in_progress" as const },
  ];
  const call = (toolCallId: string, startedAt: number) => ({
    argsText: JSON.stringify({ todos: entries }),
    kind: "plan" as const,
    startedAt,
    status: "in_progress" as const,
    toolCallId,
    toolName: "todo_write",
    type: "tool-call" as const,
    view: { kind: "plan" as const },
  });
  return [
    {
      kind: "message",
      message: {
        at: at - 30_000,
        id: "a3",
        parts: [
          call("todo-1", at - 30_000),
          { text: "The notes are read; I count the files next.", type: "text" },
          call("todo-2", at - 20_000),
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 1,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at - 29_000,
        endedAt: at - 29_000,
        isError: false,
        output: "To-do list updated",
        status: "completed",
        toolCallId: "todo-1",
        toolName: "todo_write",
        view: {
          changes: [
            { content: "Read the notes", from: "in_progress", to: "completed" },
            { content: "Count the files", from: "pending", to: "in_progress" },
          ],
          kind: "plan",
          plan: { entries },
        },
      },
      seq: 2,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at - 19_000,
        endedAt: at - 19_000,
        isError: false,
        output: "To-do list updated",
        status: "completed",
        toolCallId: "todo-2",
        toolName: "todo_write",
        view: { kind: "plan", plan: { entries } },
      },
      seq: 3,
      v: 1,
    },
  ];
}

test("a to-do update with its change list reads as one plain line in the list's status words, and one without keeps its tool row", async ({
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
    { frames: planFrames(Date.now()), session_id: session.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${session.session_id}/live`);
    const rows = frontLiveView(page).getByTestId("agent-tool-call");
    await expect(rows).toHaveCount(2);
    const [line, row] = [rows.nth(0), rows.nth(1)];
    await expect(line).toHaveText('To-do · "Read the notes" done · "Count the files" in progress');
    await expect(line.getByTestId("agent-tool-header")).toHaveCount(0);
    await expect(line.getByRole("button")).toHaveCount(0);
    const lines = await line.evaluate((element) => {
      const height = element.getBoundingClientRect().height;
      return height / Number.parseFloat(getComputedStyle(element).lineHeight);
    });
    expect(lines, "the to-do line sits on one line").toBeLessThan(2.5);
    await expect(row.getByTestId("agent-tool-header")).toBeVisible();
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

const LONG_TITLE = `Read ${"every note in the importer's folder ".repeat(6).trim()}`;

function subagentFrames(at: number, others = 0): AgentStreamFrame[] {
  const call = (toolCallId: string, toolName: string) => ({
    argsText: JSON.stringify({ prompt: "Read the notes" }),
    kind: "subagent" as const,
    startedAt: at - 30_000,
    status: "in_progress" as const,
    toolCallId,
    toolName,
    type: "tool-call" as const,
    view: { kind: "subagent" as const, tasks: [{ title: "Read the notes" }] },
  });
  const ended = (
    toolCallId: string,
    toolName: string,
    seq: number,
    children: AgentStreamToolChild[]
  ) =>
    ({
      kind: "tool-result",
      result: {
        at: at - 10_000,
        endedAt: at - 10_000,
        isError: false,
        output: "The children finished.",
        status: "completed",
        toolCallId,
        toolName,
        view: { children, kind: "subagent" },
      },
      seq,
      v: 1,
    }) as AgentStreamFrame;
  return [
    {
      kind: "message",
      message: {
        at: at - 30_000,
        id: "a4",
        parts: [
          call("agent-1", "Agent"),
          { text: "One child reads; two more check the parser.", type: "text" },
          call("task-1", "task"),
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 1,
      v: 1,
    },
    ended("agent-1", "Agent", 2, [
      {
        agent: "general-purpose",
        id: "reader",
        seq: 2,
        state: "failed",
        title: LONG_TITLE,
        transcriptCursor: "cursor-reader",
      },
    ]),
    ended("task-1", "task", 3, [
      { agent: "explorer", id: "parser", seq: 3, state: "completed", title: "Check the parser" },
      { id: "tests", seq: 3, state: "incomplete", title: "Run the tests" },
      ...Array.from({ length: others }, (_, index) => ({
        id: `part-${index + 3}`,
        seq: 3,
        state: "completed" as const,
        title: `Check part ${index + 3}`,
      })),
    ]),
  ];
}

test("in a 390 px view a subagent's line keeps its state word inside the row, and a call that starts several has its own line above theirs", async ({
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
    { frames: subagentFrames(Date.now()), session_id: session.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/agents/${session.session_id}/live`);
    const rows = frontLiveView(page).getByTestId("agent-tool-call");
    await expect(rows).toHaveCount(2);
    const [one, several] = [rows.nth(0), rows.nth(1)];

    const line = one.getByTestId("agent-subagent-line");
    await expect(line).toHaveText(`${LONG_TITLE} · general-purpose · failed`);
    await expect(one.getByTestId("agent-tool-header")).toHaveCount(0);
    const fit = await one.evaluate((call) => {
      const row = call.getBoundingClientRect();
      const line = call.querySelector<HTMLElement>('[data-testid="agent-subagent-line"]');
      const title = line?.querySelector<HTMLElement>(".truncate") ?? null;
      const word = [...(line?.querySelectorAll("span") ?? [])].find(
        (span) => span.textContent === "failed"
      );
      const toggle = call.querySelector('[data-testid="agent-tool-result-toggle"]');
      const middle = (box: DOMRect | undefined) =>
        box === undefined ? Number.NaN : (box.top + box.bottom) / 2;
      const titleMiddle = middle(title?.getBoundingClientRect());
      return {
        rowRight: row.right,
        rowWidth: row.width,
        titleCut: title !== null && title.scrollWidth > title.clientWidth,
        toggleRight: toggle?.getBoundingClientRect().right ?? Number.POSITIVE_INFINITY,
        toggleRow: Math.abs(titleMiddle - middle(toggle?.getBoundingClientRect())),
        wordLeftOfToggle:
          (word?.getBoundingClientRect().right ?? Number.POSITIVE_INFINITY) <=
          (toggle?.getBoundingClientRect().left ?? Number.NEGATIVE_INFINITY),
        wordRow: Math.abs(titleMiddle - middle(word?.getBoundingClientRect())),
      };
    });
    expect(fit.rowWidth, "the line is laid out in a narrow view").toBeLessThanOrEqual(390);
    expect(fit.titleCut, "the long title is cut short, not wrapped").toBe(true);
    expect(fit.wordRow, "the title and the state word sit on one line").toBeLessThan(4);
    expect(fit.toggleRow, "the result control sits on the same line").toBeLessThan(4);
    expect(fit.wordLeftOfToggle, "the state word stays clear of the result control").toBe(true);
    expect(fit.toggleRight, "the result control stays inside the row").toBeLessThanOrEqual(
      fit.rowRight
    );
    await expect(line.getByRole("button", { name: new RegExp(LONG_TITLE) })).toBeVisible();
    await one.getByTestId("agent-tool-result-toggle").click();
    await expect(one.getByTestId("agent-tool-result")).toHaveText("The children finished.");

    await expect(several.getByTestId("agent-subagents-started")).toHaveText(
      "task · started 2 subagents"
    );
    await expect(several.getByTestId("agent-subagent-line")).toHaveText([
      "Check the parser · explorer · done",
      "Run the tests · incomplete",
    ]);
    await expect(several.getByTestId("agent-subagent-line").getByRole("button")).toHaveCount(0);
    await several.getByTestId("agent-tool-result-toggle").click();
    await expect(several.getByTestId("agent-tool-result")).toHaveText("The children finished.");
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

const STILL_RUNS = "Count the rows of the sheet";
const LONG_CHILDREN = Array.from(
  { length: 12 },
  (_, index): AgentStreamToolChild => ({
    id: `part-${index}`,
    seq: 7,
    state: "completed",
    title: `${LONG_TITLE} ${index}`,
    transcriptCursor: `cursor-${index}`,
  })
);

function framesWithEachFold(at: number): AgentStreamFrame[] {
  return [
    ...frames(at),
    ...subagentFrames(at).map((frame, index): AgentStreamFrame => {
      const seq = 5 + index;
      if (frame.kind !== "tool-result" || frame.result.toolCallId !== "task-1") {
        return { ...frame, seq };
      }
      const view = { children: LONG_CHILDREN, kind: "subagent" as const };
      return { ...frame, result: { ...frame.result, view }, seq };
    }),
    {
      kind: "message",
      message: {
        at: at - 5_000,
        id: "a5",
        parts: [
          { text: "Then I count the rows.", type: "text" },
          {
            argsText: JSON.stringify({ sheet: "rows" }),
            kind: "other",
            startedAt: at - 4_000,
            status: "in_progress",
            title: STILL_RUNS,
            toolCallId: "count-1",
            toolName: "count",
            type: "tool-call",
          },
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 8,
      v: 1,
    },
  ];
}

// SLOW(>=2s): a sign-in on a touch screen, and a live view with five tool calls drawn at two widths.
test('by touch, the "raw", the "result", the "more subagents" and the line of each subagent of a tool call each take a 44 px press that covers no words and meets no other control, open and folded', async ({
  browser,
}) => {
  const session = await seedImporter(framesWithEachFold);
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    for (const width of [1280, 390]) {
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/agents/${session.session_id}/live`);
      const calls = frontLiveView(page).getByTestId("agent-tool-call");
      const failed = calls.filter({ hasText: "Run the parser tests" });
      const running = calls.filter({ hasText: STILL_RUNS });
      for (const call of [failed, running]) await call.getByTestId("agent-tool-header").tap();
      await expect(running.getByTestId("agent-tool-body")).toHaveText("raw");
      const one = calls.filter({ hasText: "general-purpose" });
      const several = calls.filter({ hasText: "started 12 subagents" });
      const folds = [
        failed.getByTestId("agent-tool-raw"),
        running.getByTestId("agent-tool-raw"),
        one.getByTestId("agent-tool-result-toggle"),
        several.getByTestId("agent-tool-result-toggle"),
        several.getByRole("button", { name: "4 more subagents" }),
      ];
      for (const open of [false, true]) {
        for (const fold of folds) {
          if (open) await fold.tap();
          await expect(fold).toHaveAttribute("aria-expanded", `${open}`);
        }
        const lines = calls.getByTestId("agent-subagent-line").getByRole("button");
        await expect(lines).toHaveCount(open ? 13 : 9);
        for (const read of await readPresses(lines, { least: TOUCH_PRESS })) {
          const where = `the line "${read.name}" at ${width} px, open: ${open}`;
          expect
            .soft(Math.min(read.press.height, read.press.width), `the press of ${where}`)
            .toBeGreaterThanOrEqual(44);
          expect
            .soft(Math.min(read.free.height, read.free.width), `the free press of ${where}`)
            .toBeGreaterThanOrEqual(43);
          expect
            .soft(faultsBesideOwnCorners(read), `what the press of ${where} lies over`)
            .toEqual([]);
        }
        for (const fold of folds) {
          const [read] = await readPresses(fold);
          if (read === undefined) throw new Error("no press was read");
          const where = `"${read.name}" at ${width} px, open: ${open}`;
          expect
            .soft(Math.min(read.press.height, read.press.width), `the press of ${where}`)
            .toBeGreaterThanOrEqual(44);
          expect.soft(read.faults, `what the press of ${where} lies over`).toEqual([]);
        }
      }
      await expect(failed).toContainText(RAW_ONLY);
    }
  } finally {
    await context.close();
  }
});

test("a call that starts 64 subagents shows eight lines, and a press on the line below opens the other 56 in place", async ({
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
    { frames: subagentFrames(Date.now(), 62), session_id: session.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${session.session_id}/live`);
    const call = frontLiveView(page).getByTestId("agent-tool-call").nth(1);
    const lines = call.getByTestId("agent-subagent-line");
    await expect(call.getByTestId("agent-subagents-started")).toHaveText(
      "task · started 64 subagents"
    );
    await expect(lines).toHaveCount(8);
    await expect(lines.nth(7)).toHaveText("Check part 8 · done");
    const more = call.getByRole("button", { name: "56 more subagents" });
    await expect(more).toHaveAttribute("aria-expanded", "false");
    await more.focus();
    await page.keyboard.press("Enter");
    await expect(lines).toHaveCount(64);
    await expect(lines.nth(63)).toHaveText("Check part 64 · done");
    await expect(more).toBeFocused();
    expect(
      await more.evaluate((button) => {
        const { bottom } = button.getBoundingClientRect();
        const rows = [
          ...(button
            .closest('[data-testid="agent-tool-call"]')
            ?.querySelectorAll('[data-testid="agent-subagent-line"]') ?? []),
        ];
        return rows.filter((row) => row.getBoundingClientRect().top >= bottom - 1).length;
      }),
      "the opened lines stand below the pressed line"
    ).toBe(56);
    await page.keyboard.press("Enter");
    await expect(lines).toHaveCount(8);
  } finally {
    await context.close();
  }
});
