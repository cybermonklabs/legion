import { afterEach, beforeAll, expect, setSystemTime, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamFrame } from "@legion/contracts";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread, TOOL_TEXT_NAMES } from "./AgentThread";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const poisoned = [
  {
    kind: "message",
    message: {
      at: 10,
      id: "u10",
      parts: [
        { text: "the prompt", type: "reasoning" },
        { text: "hello", type: "text" },
      ],
      role: "user",
      streaming: false,
    },
    seq: 1,
    v: 1,
  },
] as unknown as AgentStreamFrame[];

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
      />
    </AssistantRuntimeProvider>
  );
}

afterEach(cleanup);

test("a user message the library would refuse never reaches it, and the composer stays", () => {
  const state = applyFrames(EMPTY_CONVERSATION, poisoned);
  expect(state.messages).toEqual([]);
  expect(() => render(<Harness messages={toThreadMessages(state)} />)).not.toThrow();
  const composer = screen.getByTestId("agent-composer");
  expect(within(composer).getByRole("textbox", { name: "Message the session…" })).toBeTruthy();
});

test("a user part type this build does not know is dropped rather than handed to the library", () => {
  const message = {
    at: 10,
    id: "u10",
    parts: [
      { text: "the prompt", type: "reasoning" },
      { text: "hello", type: "text" },
    ],
    role: "user",
    streaming: false,
  };
  const state = {
    applied: {},
    messages: [message],
    results: {},
  } as unknown as Parameters<typeof toThreadMessages>[0];
  const converted = toThreadMessages(state);
  expect(converted[0]?.content).toEqual([{ text: "hello", type: "text" }]);
  expect(() => render(<Harness messages={converted} />)).not.toThrow();
  expect(screen.getByTestId("agent-composer")).toBeTruthy();
});

const toolTurn: KeyedMessage = {
  content: [
    {
      argsText: '{"path":"notes.md"}',
      isError: false,
      result: "- the relay",
      toolCallId: "call-1",
      toolName: "read",
      type: "tool-call",
    },
  ],
  createdAt: new Date(10),
  id: "a10",
  role: "assistant",
  status: { reason: "stop", type: "complete" },
};

test("a tool call's arguments and its result are each a region named for what it holds while its text runs past its box", async () => {
  const user = userEvent.setup();
  const sheet = document.createElement("style");
  sheet.textContent = ".overflow-auto{overflow-x:auto;overflow-y:auto}";
  document.head.append(sheet);
  const restore = overflowing('[data-testid="agent-tool-call"] pre');
  try {
    render(<Harness messages={[toolTurn]} />);
    await user.click(within(screen.getByTestId("agent-tool-call")).getByRole("button"));
    await act(async () => {});
    expect(screen.getByRole("region", { name: TOOL_TEXT_NAMES.arguments })).toHaveTextContent(
      '{"path":"notes.md"}'
    );
    expect(screen.getByRole("region", { name: TOOL_TEXT_NAMES.result })).toBe(
      screen.getByTestId("agent-tool-result")
    );
  } finally {
    restore();
    sheet.remove();
  }
});

function withArguments(argsText: string): KeyedMessage {
  return {
    ...toolTurn,
    content: [
      {
        argsText,
        isError: false,
        result: "- the relay",
        toolCallId: "call-1",
        toolName: "read",
        type: "tool-call",
      },
    ],
  };
}

test("a tool call's arguments that grow in place past their box are named once they run past it", async () => {
  const user = userEvent.setup();
  const sheet = document.createElement("style");
  sheet.textContent = ".overflow-auto{overflow-x:auto;overflow-y:auto}";
  document.head.append(sheet);
  let restore = (): void => {};
  try {
    const view = render(<Harness messages={[withArguments('{"path":"notes.md"}')]} />);
    await user.click(within(screen.getByTestId("agent-tool-call")).getByRole("button"));
    await act(async () => {});
    expect(screen.queryByRole("region", { name: TOOL_TEXT_NAMES.arguments })).toBeNull();

    restore = overflowing('[data-testid="agent-tool-call"] pre');
    view.rerender(
      <Harness messages={[withArguments('{"path":"notes.md","lines":"one line past the box"}')]} />
    );
    await act(async () => {});
    expect(screen.getByRole("region", { name: TOOL_TEXT_NAMES.arguments })).toHaveTextContent(
      "one line past the box"
    );
  } finally {
    restore();
    sheet.remove();
  }
});

function eventTurn(id: string, body: string): KeyedMessage {
  return {
    content: [
      { data: { body, code: false, source: "Oh My Pi hook:" }, name: "agent-event", type: "data" },
    ],
    createdAt: new Date(20),
    id,
    role: "user",
  };
}

test("an event row draws from its agent-event data part whatever its id, under a sender line that is no heading", () => {
  const typed: KeyedMessage = {
    content: [{ text: "Typed at the terminal", type: "text" }],
    createdAt: new Date(30),
    id: "e:omp:typed",
    role: "user",
  };
  render(<Harness messages={[eventTurn("u20", "The hook ran."), typed]} />);
  const row = screen.getByTestId("agent-message-event");
  expect(row).toHaveAttribute("data-message-id", "u20");
  expect(within(row).getByTestId("agent-event-source").textContent).toBe("Oh My Pi hook:");
  expect(within(row).getByTestId("agent-event-body").textContent).toBe("The hook ran.");
  expect(within(screen.getByTestId("agent-thread")).queryAllByRole("heading")).toEqual([]);
  expect(screen.getByTestId("agent-message-user")).toHaveAttribute(
    "data-message-id",
    "e:omp:typed"
  );
});

test("a long event folds behind the shared fold control, which names the body it controls", async () => {
  const user = userEvent.setup();
  const body = ["One", "Two", "Three", "Four", "Five", "Six", "Seven"].join("\n");
  render(<Harness messages={[eventTurn("e:omp:long", body)]} />);
  const row = screen.getByTestId("agent-message-event");
  const shown = within(row).getByTestId("agent-event-body");
  const toggle = within(row).getByTestId("agent-event-toggle");
  expect(toggle).toBe(within(row).getByRole("button", { name: "Show full event" }));
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(toggle).toHaveAttribute("aria-controls", shown.id);
  expect(toggle).toHaveClass("min-h-11");
  expect(shown.textContent).toBe("One\nTwo\nThree\nFour\nFive\nSix…");
  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(shown.textContent).toBe(body);
});

test("an event frame as the wire still sends it, a version-1 user message of text parts, draws as an event row", () => {
  const frame = {
    kind: "message",
    message: {
      at: 20,
      id: "e:claude:hook",
      parts: [
        { text: "Claude Code hook:", type: "text" },
        { text: "Formatted 2 files.", type: "text" },
      ],
      role: "user",
      streaming: false,
    },
    seq: 1,
    v: 1,
  } satisfies AgentStreamFrame;
  render(<Harness messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, [frame]))} />);
  const row = screen.getByTestId("agent-message-event");
  expect(row).toHaveAttribute("data-message-id", "e:claude:hook");
  expect(within(row).getByTestId("agent-event-source").textContent).toBe("Claude Code hook:");
  expect(within(row).getByTestId("agent-event-body").textContent).toBe("Formatted 2 files.");
});

function reasoningTurn(running: boolean, answer?: string): KeyedMessage {
  return {
    content: [
      { text: "Weighing **both** paths.", type: "reasoning" },
      ...(answer === undefined ? [] : [{ text: answer, type: "text" as const }]),
    ],
    createdAt: new Date(40),
    id: "a40",
    role: "assistant",
    status: running ? { type: "running" } : { reason: "stop", type: "complete" },
  };
}

function reasoningWords(): string | null {
  return (
    screen.getByTestId("agent-reasoning").querySelector(".dispatch-markdown")?.textContent ?? null
  );
}

test("reasoning is open while it streams, folds to how long it thought once it is done, though the answer still streams, and a press opens it again", async () => {
  const user = userEvent.setup();
  const start = Date.parse("2026-12-16T10:00:00Z");
  setSystemTime(new Date(start));
  try {
    const view = render(<Harness messages={[reasoningTurn(true)]} />);
    const toggle = within(screen.getByTestId("agent-reasoning")).getByTestId(
      "agent-reasoning-toggle"
    );
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(toggle.textContent).toBe("Thinking…");
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    const words = document.getElementById(toggle.getAttribute("aria-controls") ?? "");
    expect(words?.querySelector(".dispatch-markdown")?.textContent).toBe("Weighing both paths.");

    setSystemTime(new Date(start + 12_000));
    view.rerender(<Harness messages={[reasoningTurn(true, "Take the left")]} />);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(toggle.textContent).toBe("Thought for 12 s");
    expect(reasoningWords()).toBeNull();

    setSystemTime(new Date(start + 15_000));
    view.rerender(<Harness messages={[reasoningTurn(false, "Take the left path.")]} />);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(toggle.textContent).toBe("Thought for 12 s");
    expect(reasoningWords()).toBeNull();

    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    setSystemTime();
  }
});

test("reasoning the view never saw streaming, as on a replayed turn, starts folded under its summary", async () => {
  const user = userEvent.setup();
  render(<Harness messages={[reasoningTurn(false, "Take the left path.")]} />);
  const toggle = within(screen.getByTestId("agent-reasoning")).getByTestId(
    "agent-reasoning-toggle"
  );
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(toggle.textContent).toBe("Reasoning");
  expect(reasoningWords()).toBeNull();
  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
});
