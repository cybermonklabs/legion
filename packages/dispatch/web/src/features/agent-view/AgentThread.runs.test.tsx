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

import { realClock } from "../../__tests__/fake-clock";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread } from "./AgentThread";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  cleanup();
  realClock();
});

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

function callFrame(parts: CallPart[]): AgentStreamFrame {
  return {
    kind: "message",
    message: { at: 10, id: "a10", parts, role: "assistant", streaming: false },
    seq: 1,
    v: 1,
  };
}

function command(id: string): CallPart {
  return {
    argsText: "{}",
    kind: "execute",
    startedAt: 1_000,
    status: "in_progress",
    title: `Run ${id}`,
    toolCallId: id,
    toolName: "bash",
    type: "tool-call",
    view: { command: `make ${id}`, kind: "execute" },
  };
}

function edit(id: string): CallPart {
  return {
    argsText: "{}",
    kind: "edit",
    startedAt: 1_000,
    status: "in_progress",
    toolCallId: id,
    toolName: "edit",
    type: "tool-call",
    view: { kind: "edit", path: `src/${id}.ts` },
  };
}

function ended(
  toolCallId: string,
  status: "completed" | "failed" = "completed"
): Omit<AgentStreamToolResult, "at"> {
  return {
    endedAt: 2_000,
    isError: status === "failed",
    output: `${toolCallId} ended`,
    status,
    toolCallId,
    toolName: "bash",
  };
}

function frames(parts: CallPart[], results: Omit<AgentStreamToolResult, "at">[]) {
  return [
    callFrame(parts),
    ...results.map(
      (result, index): AgentStreamFrame => ({
        kind: "tool-result",
        result: { at: 20, ...result },
        seq: index + 2,
        v: 1,
      })
    ),
  ];
}

function draw(parts: CallPart[], results: Omit<AgentStreamToolResult, "at">[]): RenderResult {
  jest.useFakeTimers();
  jest.setSystemTime(6_000);
  return render(
    <Harness messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames(parts, results)))} />
  );
}

function redraw(
  view: RenderResult,
  parts: CallPart[],
  results: Omit<AgentStreamToolResult, "at">[]
): void {
  view.rerender(
    <Harness messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames(parts, results)))} />
  );
}

function words(button: HTMLElement): string[] {
  return [...button.children].map((part) => part.textContent ?? "").filter((text) => text !== "");
}

function runLine(run: HTMLElement): string[] {
  return words(within(run).getByTestId("agent-tool-run-header"));
}

function rowTitle(row: HTMLElement): string | undefined {
  return words(within(row).getByTestId("agent-tool-header"))[0];
}

function rowTitles(run: HTMLElement): (string | undefined)[] {
  return within(run).queryAllByTestId("agent-tool-call").map(rowTitle);
}

const user = () => userEvent.setup({ advanceTimers: jest.advanceTimersByTime });

test("finished calls of one kind in a row fold into one line that names their count and kind, and opens in place", async () => {
  const view = draw(
    [command("lint"), command("build"), command("test"), edit("parser"), edit("reader")],
    [ended("lint"), ended("build", "failed"), ended("test"), ended("parser"), ended("reader")]
  );
  const runs = screen.getAllByTestId("agent-tool-run");
  expect(runs.map((run) => run.dataset.kind)).toEqual(["execute", "edit"]);
  expect(runs.map(runLine)).toEqual([
    ["Ran 3 commands", "1 failed"],
    ["Made 2 edits", "done"],
  ]);
  expect(screen.queryAllByTestId("agent-tool-call")).toEqual([]);

  const [commands] = runs as [HTMLElement, HTMLElement];
  const line = within(commands).getByTestId("agent-tool-run-header");
  expect(line.getAttribute("aria-expanded")).toBe("false");
  await user().click(line);
  expect(line.getAttribute("aria-expanded")).toBe("true");
  expect(rowTitles(commands)).toEqual(["Run lint", "Run build", "Run test"]);
  expect(screen.getAllByTestId("agent-tool-call")).toHaveLength(3);
  await user().click(line);
  expect(rowTitles(commands)).toEqual([]);
  view.unmount();
});

test("a run that a person opened stays open as it grows, at its end or when an earlier call ends", async () => {
  const calls = [command("lint"), command("build"), command("test"), command("pack")];
  const view = draw(calls, [ended("build"), ended("test")]);
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Ran 2 commands", "done"]);
  await user().click(within(run).getByTestId("agent-tool-run-header"));
  expect(rowTitles(run)).toEqual(["Run build", "Run test"]);

  redraw(view, calls, [ended("build"), ended("test"), ended("pack")]);
  const grown = screen.getByTestId("agent-tool-run");
  expect(runLine(grown)).toEqual(["Ran 3 commands", "done"]);
  expect(rowTitles(grown)).toEqual(["Run build", "Run test", "Run pack"]);

  redraw(view, calls, [ended("build"), ended("test"), ended("pack"), ended("lint")]);
  const whole = screen.getByTestId("agent-tool-run");
  expect(runLine(whole)).toEqual(["Ran 4 commands", "done"]);
  expect(within(whole).getByTestId("agent-tool-run-header").getAttribute("aria-expanded")).toBe(
    "true"
  );
  expect(rowTitles(whole)).toEqual(["Run lint", "Run build", "Run test", "Run pack"]);
});

test("a call that still runs, or waits, stays out of the folded line as its own row", () => {
  const pending = { ...command("pack"), status: "pending" as const };
  draw(
    [command("lint"), command("build"), command("test"), pending],
    [ended("lint"), ended("build")]
  );
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Ran 2 commands", "done"]);
  const rows = screen.getAllByTestId("agent-tool-call");
  expect(rows.map((row) => [row.dataset.status, rowTitle(row)])).toEqual([
    ["in_progress", "Run test"],
    ["pending", "Run pack"],
  ]);
  expect(rows.some((row) => run.contains(row))).toBe(false);
});

test("a run of one call is that call's own row, with no folded line", () => {
  draw(
    [command("lint"), edit("parser"), command("test"), edit("reader"), edit("writer")],
    [ended("lint"), ended("parser"), ended("test"), ended("reader"), ended("writer")]
  );
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Made 2 edits", "done"]);
  expect(screen.getAllByTestId("agent-tool-call").map(rowTitle)).toEqual([
    "Run lint",
    "src/parser.ts",
    "Run test",
  ]);
});

test("calls with no kind never fold, even when their tool names match", () => {
  const older = (id: string): CallPart => ({
    argsText: "{}",
    toolCallId: id,
    toolName: "bash",
    type: "tool-call",
  });
  draw(
    [older("one"), older("two"), older("three"), command("lint"), command("test")],
    [ended("one"), ended("two"), ended("three"), ended("lint"), ended("test")]
  );
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Ran 2 commands", "done"]);
  const rows = screen.getAllByTestId("agent-tool-call");
  expect(rows).toHaveLength(3);
  expect(rows.map((row) => row.dataset.kind)).toEqual([undefined, undefined, undefined]);
});
