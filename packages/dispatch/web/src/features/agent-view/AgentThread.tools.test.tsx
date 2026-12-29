import { afterEach, beforeAll, expect, jest, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamFrame, AgentStreamPart, AgentStreamToolResult } from "@legion/contracts";
import { cleanup, type RenderResult, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { textMutedOnCanvas } from "../../theme/classes";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread } from "./AgentThread";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

function Harness({ messages }: { messages: KeyedMessage[] }): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages,
    onNew: async () => undefined,
  });
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AgentThread
        commands={undefined}
        composer={runtime.thread.composer}
        contentIds={messages.map((message) => turnKey(message.metadata?.custom ?? {}, message.id))}
        empty="Nothing yet."
        front
        held={false}
        initialPlace={null}
        modes={["steer"]}
        notice={undefined}
        onPickMode={() => {}}
        onPlace={() => {}}
        ownSendCount={0}
        placeholder="Message the session…"
        replayCount={0}
        resetKey="session-1"
        sends={NO_SESSION_SENDS}
        sessionId="session-1"
        storedPending={false}
      />
    </AssistantRuntimeProvider>
  );
}

type CallPart = Extract<AgentStreamPart, { type: "tool-call" }>;

function callFrame(seq: number, parts: CallPart[]): AgentStreamFrame {
  return {
    kind: "message",
    message: { at: 10, id: "a10", parts, role: "assistant", streaming: false },
    seq,
    v: 1,
  };
}

function resultFrame(
  seq: number,
  result: Omit<AgentStreamToolResult, "at" | "toolName">
): AgentStreamFrame {
  return { kind: "tool-result", result: { at: 20, toolName: "bash", ...result }, seq, v: 1 };
}

function draw(frames: AgentStreamFrame[]): RenderResult {
  return render(<Harness messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames))} />);
}

function redraw(view: RenderResult, frames: AgentStreamFrame[]): void {
  view.rerender(<Harness messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames))} />);
}

function header(row: HTMLElement): string[] {
  const button = within(row).getByTestId("agent-tool-header");
  return [...button.children].map((part) => part.textContent ?? "").filter((text) => text !== "");
}

const RAW_ONLY = "--raw-only-flag";

const BASH: CallPart = {
  argsText: JSON.stringify({ command: `bun test ${RAW_ONLY}` }),
  kind: "execute",
  startedAt: 1_000,
  status: "in_progress",
  title: "Run the parser tests",
  toolCallId: "bash-1",
  toolName: "bash",
  type: "tool-call",
  view: { command: "bun test src/parser.test.ts", cwd: "/work/importer", kind: "execute" },
};

test("a command's row says what it runs, that it runs and for how long, and opens to its command and output, never its raw arguments", async () => {
  jest.useFakeTimers();
  try {
    jest.setSystemTime(6_000);
    const user = userEvent.setup({ advanceTimers: jest.advanceTimersByTime });
    const view = draw([callFrame(1, [BASH])]);
    const row = screen.getByTestId("agent-tool-call");
    expect(header(row)).toEqual(["Run the parser tests", "running", "5s"]);
    await tick(2_000);
    expect(header(row)).toEqual(["Run the parser tests", "running", "7s"]);

    redraw(view, [
      callFrame(1, [BASH]),
      resultFrame(2, {
        endedAt: 9_000,
        isError: true,
        output: "src/parser.test.ts:\n1 fail\nexpected 2, got 3",
        status: "failed",
        toolCallId: "bash-1",
        view: { exitCode: 2, kind: "execute" },
      }),
    ]);
    expect(header(row)).toEqual(["Run the parser tests", "failed", "exit 2", "8s"]);
    expect(jest.getTimerCount()).toBe(0);

    await user.click(within(row).getByTestId("agent-tool-header"));
    const terminal = within(row).getByTestId("agent-terminal");
    expect(terminal.firstElementChild?.textContent).toBe(
      "/work/importer $ bun test src/parser.test.ts"
    );
    expect(within(terminal).getByTestId("agent-terminal-output").textContent).toBe(
      "src/parser.test.ts:\n1 fail\nexpected 2, got 3"
    );
    expect(row.textContent).not.toContain(RAW_ONLY);
    await user.click(within(row).getByRole("button", { name: "raw" }));
    expect(row.textContent).toContain(RAW_ONLY);
  } finally {
    realClock();
  }
});

test("a command that ended with exit code 0, or with none, names no exit code", () => {
  draw([
    callFrame(1, [
      { ...BASH, toolCallId: "zero" },
      { ...BASH, toolCallId: "none" },
    ]),
    resultFrame(2, {
      endedAt: 3_000,
      isError: false,
      output: "ok",
      toolCallId: "zero",
      view: { exitCode: 0, kind: "execute" },
    }),
    resultFrame(3, { endedAt: 4_000, isError: false, output: "ok", toolCallId: "none" }),
  ]);
  expect(screen.getAllByTestId("agent-tool-call").map(header)).toEqual([
    ["Run the parser tests", "done", "2s"],
    ["Run the parser tests", "done", "3s"],
  ]);
});

const EDIT: CallPart = {
  argsText: JSON.stringify({ input: `*** Update File: src/parser.ts ${RAW_ONLY}` }),
  kind: "edit",
  startedAt: 1_000,
  status: "in_progress",
  toolCallId: "edit-1",
  toolName: "edit",
  type: "tool-call",
  view: { kind: "edit", path: "src/parser.ts" },
};

test("an edit's row opens to each file's changed lines, their counts and numbers, and what was left out", async () => {
  const user = userEvent.setup();
  draw([
    callFrame(1, [EDIT]),
    resultFrame(2, {
      endedAt: 2_000,
      isError: false,
      output: "Edited src/parser.ts",
      status: "completed",
      toolCallId: "edit-1",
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
                    { kind: "added", text: "check(order);" },
                  ],
                  newStart: 44,
                  oldStart: 40,
                },
              ],
              path: "src/parser.ts",
            },
            {
              hunks: [
                {
                  lines: [{ kind: "removed", text: "## Fixed order" }],
                  newStart: 7,
                  oldStart: 7,
                },
              ],
              path: "docs/importer.md",
            },
          ],
          omitted: 12,
        },
        kind: "edit",
      },
    }),
  ]);
  const row = screen.getByTestId("agent-tool-call");
  expect(header(row)).toEqual(["src/parser.ts", "done", "1s"]);
  await user.click(within(row).getByTestId("agent-tool-header"));
  const files = within(row).getAllByTestId("agent-diff-file");
  expect(files.map((file) => file.firstElementChild?.textContent)).toEqual([
    "src/parser.ts+2 −1",
    "docs/importer.md+0 −1",
  ]);
  expect(
    within(files[0] as HTMLElement)
      .getAllByTestId("agent-diff-line")
      .map((line) => [line.dataset.kind, line.textContent])
  ).toEqual([
    ["context", "44 const header = rows[0];"],
    ["removed", "41−const order = FIXED;"],
    ["added", "45+const order = readOrder(header);"],
    ["added", "46+check(order);"],
  ]);
  expect(within(row).getByText("12 more lines not shown")).toBeTruthy();
  expect(row.textContent).not.toContain("Edited src/parser.ts");
  expect(row.textContent).not.toContain(RAW_ONLY);
});

test("a changed line's number takes its line's own colour, since the muted colour is not made for the diff's backgrounds", async () => {
  const user = userEvent.setup();
  draw([
    callFrame(1, [EDIT]),
    resultFrame(2, {
      isError: false,
      output: "Edited src/parser.ts",
      status: "completed",
      toolCallId: "edit-1",
      view: {
        diff: {
          files: [
            {
              hunks: [
                {
                  lines: [
                    { kind: "context", text: "a" },
                    { kind: "removed", text: "b" },
                    { kind: "added", text: "c" },
                  ],
                  newStart: 1,
                  oldStart: 1,
                },
              ],
              path: "src/parser.ts",
            },
          ],
        },
        kind: "edit",
      },
    }),
  ]);
  const row = screen.getByTestId("agent-tool-call");
  await user.click(within(row).getByTestId("agent-tool-header"));
  expect(
    within(row)
      .getAllByTestId("agent-diff-line")
      .map((line) => [
        line.dataset.kind,
        line.firstElementChild?.classList.contains(textMutedOnCanvas),
      ])
  ).toEqual([
    ["context", true],
    ["removed", false],
    ["added", false],
  ]);
});

test("an edit that failed on one file keeps the tool's own words beside the lines it changed", async () => {
  const user = userEvent.setup();
  draw([
    callFrame(1, [EDIT]),
    resultFrame(2, {
      isError: true,
      output: "a.txt changed; b.txt failed: permission denied",
      status: "failed",
      toolCallId: "edit-1",
      view: {
        diff: {
          files: [
            {
              hunks: [{ lines: [{ kind: "added", text: "one" }], newStart: 1, oldStart: 1 }],
              path: "a.txt",
            },
          ],
        },
        kind: "edit",
      },
    }),
  ]);
  const row = screen.getByTestId("agent-tool-call");
  await user.click(within(row).getByTestId("agent-tool-header"));
  expect(within(row).getAllByTestId("agent-diff-file")).toHaveLength(1);
  expect(within(row).getByTestId("agent-tool-result").textContent).toBe(
    "a.txt changed; b.txt failed: permission denied"
  );
});

test("an edit with no changed lines opens to the tool's own words", async () => {
  const user = userEvent.setup();
  draw([
    callFrame(1, [EDIT]),
    resultFrame(2, {
      isError: true,
      output: "The text to replace is not in src/parser.ts",
      toolCallId: "edit-1",
    }),
  ]);
  const row = screen.getByTestId("agent-tool-call");
  expect(header(row)).toEqual(["src/parser.ts", "failed"]);
  await user.click(within(row).getByTestId("agent-tool-header"));
  expect(within(row).getByTestId("agent-tool-result").textContent).toBe(
    "The text to replace is not in src/parser.ts"
  );
});

test("a call with no kind, or a kind this view has no part for, keeps today's row", () => {
  draw([
    callFrame(1, [
      { ...BASH, kind: undefined, toolCallId: "older", view: undefined },
      {
        argsText: "{}",
        kind: "read",
        title: "notes.md",
        toolCallId: "read-1",
        toolName: "read",
        type: "tool-call",
      },
    ]),
  ]);
  expect(
    screen
      .getAllByTestId("agent-tool-call")
      .map((row) => [...within(row).getByRole("button").children].map((part) => part.textContent))
  ).toEqual([
    ["bash", "Run the parser tests", "running…", ""],
    ["read", "notes.md", "running…", ""],
  ]);
});
