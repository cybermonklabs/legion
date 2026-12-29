/** @stack real a session's tool calls reach the live view through the relay's replay, and only a
 *  laid-out page shows whether a command's row and an edit's changed lines read as one line each
 *  until a press opens them */
import { type AgentStreamFrame, DELIVERY_CAPABILITIES } from "@legion/contracts";

import { type FakeSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { frontLiveView } from "./live-views";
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

test("a command's row and an edit's row each read as one line, and open to the command's output and the edit's changed lines", async ({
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
    { frames: frames(Date.now()), session_id: session.session_id, v: 1 },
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
      "41−const order = FIXED;",
      "41+const order = readOrder(header);",
    ]);
    await expect(edit).toContainText("12 more lines not shown");
    await expect(edit).not.toContainText(RAW_ONLY);
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});
