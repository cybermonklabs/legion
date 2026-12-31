import { afterEach, beforeAll, describe, expect, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamFrame, AgentStreamPart, AgentStreamToolResult } from "@legion/contracts";
import { cleanup, type RenderResult, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread } from "./AgentThread";
import { planChangeWords } from "./activity-rows";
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

type Result = Omit<AgentStreamToolResult, "at" | "toolName">;

function frames(parts: AgentStreamPart[], results: Result[]): AgentStreamFrame[] {
  return [
    {
      kind: "message",
      message: { at: 10, id: "a1", parts, role: "assistant", streaming: false },
      seq: 1,
      v: 1,
    },
    ...results.map(
      (result, index): AgentStreamFrame => ({
        kind: "tool-result",
        result: { at: 20 + index, toolName: "todo", ...result },
        seq: 2 + index,
        v: 1,
      })
    ),
  ];
}

function draw(parts: AgentStreamPart[], results: Result[]): RenderResult {
  return render(
    <Harness messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames(parts, results)))} />
  );
}

function planCall(toolCallId: string): CallPart {
  return {
    argsText: JSON.stringify({ op: "update" }),
    kind: "plan",
    status: "in_progress",
    toolCallId,
    toolName: "todo",
    type: "tool-call",
    view: { kind: "plan" },
  };
}

const PLAN = {
  entries: [
    { content: "Read the notes", status: "completed" as const },
    { content: "Count the files", status: "in_progress" as const },
  ],
};

describe("a to-do update's line", () => {
  test("says each change in the pinned list's status words", () => {
    expect(
      [
        ["in_progress", "pending"],
        ["pending", "in_progress"],
        ["pending", "blocked"],
        ["in_progress", "completed"],
        ["pending", "abandoned"],
      ].map(([from, to]) =>
        planChangeWords([
          { content: "Read the notes", from: from as "pending", to: to as "pending" },
        ])
      )
    ).toEqual([
      '"Read the notes" pending',
      '"Read the notes" in progress',
      '"Read the notes" blocked',
      '"Read the notes" done',
      '"Read the notes" dropped',
    ]);
  });

  test("says an added and a removed to-do, a new list by its count, and the changes left out", () => {
    expect(
      planChangeWords([
        { content: "Read the notes", from: "pending", to: "completed" },
        { content: "Count the files", to: "pending" },
        { content: "Ship it", to: "in_progress" },
        { content: "Drop this one", from: "pending" },
      ])
    ).toBe(
      '"Read the notes" done · "Count the files" added · "Ship it" added, in progress · "Drop this one" removed'
    );
    expect(
      planChangeWords([
        { content: "Read the notes", to: "pending" },
        { content: "Count the files", to: "pending" },
      ])
    ).toBe("2 to-dos added");
    const added = ["Read the notes", "Count the files", "Ship it"].map((content) => ({
      content,
      to: "pending" as const,
    }));
    expect(planChangeWords(added, 2)).toBe("3 to-dos added · 2 more changes");
    expect(planChangeWords(added.slice(0, 1), 2)).toBe('"Read the notes" added · 2 more changes');
    expect(
      planChangeWords([{ content: "Read the notes", from: "in_progress", to: "completed" }], 1)
    ).toBe('"Read the notes" done · 1 more change');
    expect(planChangeWords([])).toBe("no change");
  });

  test("an update whose changes were all left out counts them, and never says it made no change", () => {
    expect(planChangeWords([], 1)).toBe("1 change");
    draw(
      [planCall("plan-1")],
      [
        {
          isError: false,
          output: "Updated the list",
          status: "completed",
          toolCallId: "plan-1",
          view: { changes: [], changesOmitted: 100, kind: "plan", plan: PLAN },
        },
      ]
    );
    expect(screen.getByTestId("agent-tool-call").textContent).toBe("To-do · 100 changes");
  });

  test("draws an update with several changes as one plain line where it happened, with no tool box", () => {
    draw(
      [
        { text: "I note what is done.", type: "text" },
        planCall("plan-1"),
        { text: "Then I count.", type: "text" },
      ],
      [
        {
          isError: false,
          output: "Updated the list",
          status: "completed",
          toolCallId: "plan-1",
          view: {
            changes: [
              { content: "Read the notes", from: "in_progress", to: "completed" },
              { content: "Count the files", from: "pending", to: "in_progress" },
            ],
            kind: "plan",
            plan: PLAN,
          },
        },
      ]
    );
    const row = screen.getByTestId("agent-tool-call");
    expect(row.textContent).toBe('To-do · "Read the notes" done · "Count the files" in progress');
    expect(row.dataset.kind).toBe("plan");
    expect(within(row).queryByTestId("agent-tool-header")).toBeNull();
    expect(within(row).queryByRole("button")).toBeNull();
    expect(row.textContent).not.toContain("Updated the list");
  });

  test("a plan call with no change list, as an older plugin sends it, keeps its tool row", () => {
    draw(
      [planCall("plan-1")],
      [
        {
          isError: false,
          output: "Updated the list",
          status: "completed",
          toolCallId: "plan-1",
          view: { kind: "plan", plan: PLAN },
        },
      ]
    );
    const row = screen.getByTestId("agent-tool-call");
    expect(within(row).getByTestId("agent-tool-header").textContent).toContain("todo");
    expect(screen.queryByTestId("agent-plan-line")).toBeNull();
  });

  test("updates folded into a run open to their own lines", async () => {
    const ended = (toolCallId: string, content: string): Result => ({
      isError: false,
      output: "Updated the list",
      status: "completed",
      toolCallId,
      view: {
        changes: [{ content, from: "pending", to: "in_progress" }],
        kind: "plan",
        plan: PLAN,
      },
    });
    draw(
      [planCall("plan-1"), planCall("plan-2")],
      [ended("plan-1", "Read the notes"), ended("plan-2", "Count the files")]
    );
    const run = screen.getByTestId("agent-tool-run");
    expect(within(run).getByTestId("agent-tool-run-header").textContent).toContain(
      "Updated the to-do list 2 times"
    );
    await userEvent.setup().click(within(run).getByTestId("agent-tool-run-header"));
    expect(
      within(run)
        .getAllByTestId("agent-tool-call")
        .map((row) => row.textContent)
    ).toEqual(['To-do · "Read the notes" in progress', 'To-do · "Count the files" in progress']);
  });
});
