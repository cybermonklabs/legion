import { afterEach, beforeAll, expect, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamFrame } from "@legion/contracts";
import { act, cleanup, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread, TOOL_TEXT_NAMES } from "./AgentThread";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/**
 * assistant-ui throws "Unsupported user message part type: reasoning" when a user message carries
 * anything but text, and that throw happens where the runtime is built — above the thread — so it
 * takes the composer with it whatever boundary the thread has. The session's ring re-serves the
 * same frame on every visit, so it would leave the viewer permanently unable to talk to the
 * session.
 *
 * There are two guards: `isRenderableFrame` (`renderable-frame.ts`) drops such a frame, and
 * `toThreadMessages` (`conversation.ts`) emits text and nothing else for a user message, so a part
 * type a future publisher adds cannot reach the library either. This renders through the real
 * runtime and the real components rather than asserting the shapes, because it is the library's
 * own conversion that has to accept them.
 */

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

// Each test renders a thread of its own; without this the second one finds both composers.
afterEach(cleanup);

test("a user message the library would refuse never reaches it, and the composer stays", () => {
  const state = applyFrames(EMPTY_CONVERSATION, poisoned);
  // The frame is refused outright, so nothing of it is rendered at all.
  expect(state.messages).toEqual([]);
  expect(() => render(<Harness messages={toThreadMessages(state)} />)).not.toThrow();
  const composer = screen.getByTestId("agent-composer");
  expect(within(composer).getByRole("textbox", { name: "Message the session…" })).toBeTruthy();
});

test("a user part type this build does not know is dropped rather than handed to the library", () => {
  // The second guard, for a frame a later publisher sends that this build's validator has no
  // rule for: the conversion emits text and nothing else for a user message.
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

/** A turn that called a tool, which answered: the call's arguments and its result each draw in a
 *  box of their own once the reader opens the call. */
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

// Each box is no taller than 16 rem and scrolls once its text runs past it, holding no control,
// and Firefox makes a box that scrolls a Tab stop of its own: the box is then a region named for
// what it holds. The test's DOM loads no stylesheet and lays nothing out, so the case gives the
// boxes their scroll and their overflow.
test("a tool call's arguments and its result are each a region named for what it holds while its text runs past its box", async () => {
  const user = userEvent.setup();
  const sheet = document.createElement("style");
  // Each axis by its own property: the test's DOM computes no axis from the `overflow` shorthand.
  sheet.textContent = ".overflow-auto{overflow-x:auto;overflow-y:auto}";
  document.head.append(sheet);
  const restore = overflowing('[data-testid="agent-tool-call"] pre');
  try {
    render(<Harness messages={[toolTurn]} />);
    await user.click(within(screen.getByTestId("agent-tool-call")).getByRole("button"));
    // The boxes are named in the microtask after the commit that draws them.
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

/** The tool call of `toolTurn` with its arguments as `argsText`: the turn as a live session
 *  sends it again and again while the call's arguments stream in. */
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

// A live session's tool call streams its arguments in, and each longer text
// is written into the same box's one text node. The box stops growing at its 16 rem, so from the
// frame after the one that filled it the text runs past it while nothing the box holds was added
// or removed and its size did not change. Firefox makes it a Tab stop from then on, and it must be
// named from then on (measured in Firefox: 15 lines of `text-xs` fill the 16 rem exactly, and at
// 16 lines the box ran past it with no role and no name, a Tab stop of the page).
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
    // It fits its box, so it is no stop and takes no name.
    expect(screen.queryByRole("region", { name: TOOL_TEXT_NAMES.arguments })).toBeNull();

    // The next frame's longer text runs past the box, and the box keeps its size.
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
