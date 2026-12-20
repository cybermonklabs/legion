import { afterEach, beforeAll, expect, mock, setSystemTime, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type {
  AgentStreamFrame,
  AgentStreamImage,
  AgentStreamImagePiece,
  AgentStreamPart,
  AgentStreamSubagent,
  AgentStreamToolResult,
  AgentStreamTurnFrame,
} from "@legion/contracts";
import { AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES } from "@legion/contracts/agent-stream-tools";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentProps, ReactNode } from "react";

import { SIZE_CSS, sizeUnder } from "../../__tests__/control-size";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { thePageLeftItThere } from "../doc/readers-place";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread } from "./AgentThread";
import {
  applyFrames,
  callTurns,
  EMPTY_CONVERSATION,
  mergeReplay,
  toThreadMessages,
} from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";
import type { LivePlace } from "./live-views";
import { TOOL_TEXT_NAMES } from "./parts/tool-fallback";
import type { EarlierTurns } from "./useAgentStream";

const SESSION = "session-1";

/** Tailwind's definition of a compact control's 28 px height from `sm` (640 px) up, read after
 *  `SIZE_CSS`, as Tailwind orders it. */
const FROM_SM_CSS = String.raw`.sm\:min-h-7{min-height:1.75rem}`;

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
 * There are two guards: `readRenderableFrame` (`renderable-frame.ts`) drops such a part and keeps
 * the rest of the message, and `toThreadMessages` (`conversation.ts`) emits text and nothing else
 * for a user message, so a part type a future publisher adds cannot reach the library either.
 * This renders through the real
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

type ThreadProps = ComponentProps<typeof AgentThread>;

function Harness({
  messages,
  ...thread
}: { messages: KeyedMessage[] } & Partial<
  Pick<
    ThreadProps,
    | "announceAs"
    | "earlierPages"
    | "earlierTurns"
    | "historyPages"
    | "initialPlace"
    | "onPlace"
    | "plan"
    | "subagents"
    | "turn"
  >
>): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages,
    onNew: async () => undefined,
  });
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AgentThread
        callTurns={callTurns(messages)}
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
        resetKey={SESSION}
        sends={NO_SESSION_SENDS}
        sessionId={SESSION}
        {...thread}
      />
    </AssistantRuntimeProvider>
  );
}

// Each test renders a thread of its own; without this the second one finds both composers.
afterEach(cleanup);

test("a user message's part the library would refuse never reaches it, the message keeps its text, and the composer stays", () => {
  const state = applyFrames(EMPTY_CONVERSATION, poisoned);
  // The reasoning part is dropped and the rest of the message drawn.
  expect(state.messages.map((message) => message.parts)).toEqual([
    [{ text: "hello", type: "text" }],
  ]);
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

type ToolCallPart = Extract<AgentStreamPart, { type: "tool-call" }>;

/** A settled assistant turn `id` of `parts`, at `at`. */
function turnFrame(
  seq: number,
  id: string,
  at: number,
  parts: AgentStreamPart[],
  streaming = false
): AgentStreamFrame {
  return {
    kind: "message",
    message: { at, id, parts, role: "assistant", streaming },
    seq,
    v: 1,
  };
}

function callPart(
  toolCallId: string,
  fields: Partial<Omit<ToolCallPart, "toolCallId" | "type">> = {}
): ToolCallPart {
  return { argsText: "{}", toolCallId, toolName: "tool", type: "tool-call", ...fields };
}

function resultFrame(
  seq: number,
  toolCallId: string,
  output: string,
  fields: Partial<AgentStreamToolResult> = {}
): AgentStreamFrame {
  return {
    kind: "tool-result",
    result: { at: 100, isError: false, output, toolCallId, toolName: "tool", ...fields },
    seq,
    v: 1,
  };
}

/** A person's message `id`, at `at`, which ends the turn before it. */
function personFrame(seq: number, id: string, at: number): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at,
      id,
      parts: [{ text: "Stop there.", type: "text" }],
      role: "user",
      streaming: false,
    },
    seq,
    v: 1,
  };
}

/** The thread the frames build, as `AgentRuntimeThread` hands it over. */
function threadOf(frames: unknown[]): KeyedMessage[] {
  return toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames));
}

/** The element that draws the call `toolCallId`, and its header. */
function callOf(toolCallId: string): HTMLElement {
  const call = document.querySelector<HTMLElement>(`[data-tool-call-id="${toolCallId}"]`);
  if (call === null) throw new Error(`no element draws the call ${toolCallId}`);
  return call;
}

function headerOf(toolCallId: string): HTMLElement {
  return within(callOf(toolCallId)).getByTestId("agent-tool-header");
}

/** A turn that called a tool, which answered: the call's arguments, behind the raw toggle, and
 *  its result each draw in a box of their own once the reader opens the call. */
function withArguments(argsText: string): KeyedMessage[] {
  return threadOf([
    turnFrame(1, "a10", 10, [callPart("call-1", { argsText, toolName: "read" })]),
    resultFrame(2, "call-1", "- the relay"),
  ]);
}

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
    render(<Harness messages={withArguments('{"path":"notes.md"}')} />);
    await user.click(headerOf("call-1"));
    await user.click(screen.getByRole("button", { name: "Show raw arguments" }));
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

test("a tool call's header names the content it opens", async () => {
  const user = userEvent.setup();
  render(<Harness messages={withArguments('{"path":"notes.md"}')} />);
  const header = headerOf("call-1");
  expect(header).toHaveAttribute("aria-expanded", "false");
  expect(header).not.toHaveAttribute("aria-controls");
  await user.click(header);
  expect(header).toHaveAttribute("aria-expanded", "true");
  const content = document.getElementById(header.getAttribute("aria-controls") ?? "");
  expect(content).toContainElement(screen.getByTestId("agent-tool-result"));
});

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
    const view = render(<Harness messages={withArguments('{"path":"notes.md"}')} />);
    await user.click(headerOf("call-1"));
    await user.click(screen.getByRole("button", { name: "Show raw arguments" }));
    await act(async () => {});
    // It fits its box, so it is no stop and takes no name.
    expect(screen.queryByRole("region", { name: TOOL_TEXT_NAMES.arguments })).toBeNull();

    // The next frame's longer text runs past the box, and the box keeps its size.
    restore = overflowing('[data-testid="agent-tool-call"] pre');
    view.rerender(
      <Harness messages={withArguments('{"path":"notes.md","lines":"one line past the box"}')} />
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

/** A runtime event as the thread holds it: a user message whose one part is the `agent-event`
 *  data part `toThreadMessages` reads the event's frame into. */
function eventTurn(id: string, body: string): KeyedMessage {
  return {
    content: [
      {
        data: { body, code: false, kind: "notice", source: "Oh My Pi hook:" },
        name: "agent-event",
        type: "data",
      },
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
  // `DisclosureToggle`'s 44 px touch target, which a row's own fold button went without.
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

/** A row of the thread as a reader meets it: an event by how it draws, its sender line and its
 *  body; any other row by whose turn it is (`assistant`, `user` or `other`) and its words. */
type RowRead =
  | { readonly kind: string | undefined; readonly source: string; readonly body: string }
  | { readonly turn: string; readonly words: string };

/** Each row `frames` draw, in order, as a live view gets them, then as the replay of a reload
 *  gets them. */
function liveAndReplayed(frames: readonly unknown[]): RowRead[][] {
  return [applyFrames, mergeReplay].map((merge) => {
    const view = render(<Harness messages={toThreadMessages(merge(EMPTY_CONVERSATION, frames))} />);
    const rows = screen
      .getAllByTestId(/^agent-message-(?:assistant|event|user|other)$/)
      .map((row): RowRead => {
        const turn = row.dataset.testid?.slice("agent-message-".length) ?? "";
        return turn === "event"
          ? {
              body: within(row).queryByTestId("agent-event-body")?.textContent ?? "",
              kind: row.dataset.eventKind,
              source: within(row).getByTestId("agent-event-source").textContent ?? "",
            }
          : { turn, words: row.textContent ?? "" };
      });
    view.unmount();
    return rows;
  });
}

// What each case expects is written here, never read off the frames: the words a reply wrote
// before it failed, as its row reads them, the error event its publisher sends after the reply's
// words and calls, and the words of a reply a person interrupted, which no error follows.
const FAILED_REPLIES = [
  {
    runtime: "Oh My Pi",
    frames: "pi-envoy/test/fixtures/failed-reply.frames.json",
    words: "Reading the failing test.",
    error: {
      body: "Error: Provider stream ended: socket hang up",
      kind: "notice",
      source: "Oh My Pi:",
    },
    interrupted: "Reading the",
  },
  {
    runtime: "Codex",
    frames: "claude-envoy/tests/fixtures/codex/failed-turn.frames.json",
    words: "Still waiting for sleep 300 to finish.",
    error: {
      body: "Selected model is at capacity. Please try a different model.",
      kind: "notice",
      source: "Codex:",
    },
    interrupted: "Still waiting for the command to finish.",
  },
] as const;

for (const reply of FAILED_REPLIES) {
  test(`${reply.runtime}'s failed reply keeps its words and calls and draws its error after them under the runtime's name, live and after a reload, and an interrupted reply draws no error`, () => {
    const [live, replayed] = liveAndReplayed(
      JSON.parse(readFileSync(join(import.meta.dir, "../../../../..", reply.frames), "utf8"))
    );
    expect(replayed).toEqual(live);
    const isError = (row: RowRead): boolean => "source" in row && row.source === reply.error.source;
    expect(live.filter(isError)).toEqual([reply.error]);
    const error = live.findIndex(isError);
    const failed = live.findIndex((row) => "words" in row && row.words.includes(reply.words));
    expect(failed).toBeGreaterThan(-1);
    expect(failed).toBeLessThan(error);
    // Only the reply's own rows, its later calls, stand between its words and its error.
    expect(
      live.slice(failed + 1, error).filter((row) => !("turn" in row && row.turn === "assistant"))
    ).toEqual([]);
    // The interrupted reply stands after the error, and no error of its own follows it.
    expect(
      live.slice(error + 1).some((row) => "words" in row && row.words.includes(reply.interrupted))
    ).toBe(true);
  });
}

// A publisher settles a reply that failed or stopped before it wrote anything with no part and no
// model, and the runtime's own terminal draws no row for it. An older publisher's such reply names
// its model, which its row still shows.
test("a settled reply with nothing to draw is no row, though it says it is writing while it streams, and one that names its model keeps its row", () => {
  const writing = turnFrame(1, "a10", 10, [], true);
  const view = render(<Harness messages={threadOf([writing])} />);
  expect(screen.getByTestId("agent-message-running")).toBeTruthy();
  view.rerender(<Harness messages={threadOf([writing, turnFrame(2, "a10", 10, [])])} />);
  expect(screen.queryByTestId("agent-message-assistant")).toBeNull();
  const named = {
    kind: "message",
    message: {
      at: 10,
      id: "a10",
      model: "openai/gpt-5.5",
      parts: [],
      role: "assistant",
      streaming: false,
    },
    seq: 3,
    v: 1,
  } satisfies AgentStreamFrame;
  view.rerender(<Harness messages={threadOf([named])} />);
  expect(screen.getByTestId("agent-message-model")).toHaveTextContent("openai/gpt-5.5");
});

/** A turn that reasoned before it answered, as the thread holds it while the session writes it
 *  and once it stops. */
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

/** The reasoning's words as drawn, or null while they are folded away. */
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

    // The session moves on to its answer: the reasoning is done, so it folds while the answer
    // streams below it.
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

const REPORT_DIFF = {
  files: [
    {
      hunks: [
        {
          lines: [
            { kind: "context", text: "# Report" },
            { kind: "removed", text: "Letters: ?" },
            { kind: "added", text: "Letters: 10" },
          ],
          newStart: 1,
          oldStart: 1,
        },
      ],
      path: "report.md",
    },
  ],
} as const;

const PLAN = {
  entries: [
    { content: "Read a.txt", status: "completed" },
    { content: "Count its letters", status: "in_progress" },
    { content: "Write the report", status: "pending" },
    { blocker: "Waiting for the hostname", content: "Add the hostname", status: "blocked" },
    { content: "Print the date by hand", status: "abandoned" },
  ],
} as const;

function subagent(
  id: string,
  toolCallId: string,
  fields: Partial<AgentStreamSubagent> = {}
): AgentStreamSubagent {
  return { id, state: "running", title: `The task of ${id}`, toolCallId, ...fields };
}

// One turn holds a completed call of each kind and one from an older publisher, which sends no
// kind: each draws its own element, under a header that says its status in words.
test("a call of each kind draws its element, under a header that says its status in words", async () => {
  const user = userEvent.setup();
  const call = (id: string, fields: Partial<Omit<ToolCallPart, "toolCallId" | "type">>) =>
    callPart(id, { title: `The ${id} call`, ...fields });
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [
          call("read", { kind: "read", view: { kind: "read", path: "a.txt" } }),
          call("edit", { kind: "edit", view: { kind: "edit", path: "report.md" } }),
          call("search", { kind: "search", view: { kind: "search", query: "TODO" } }),
          call("execute", {
            kind: "execute",
            view: { command: "hostname", cwd: "/workspaces/parts", kind: "execute" },
          }),
          call("fetch", { kind: "fetch", view: { kind: "fetch", url: "https://example.test" } }),
          call("other", { kind: "other" }),
          call("plan", { kind: "plan", view: { kind: "plan" } }),
          call("subagent", { kind: "subagent" }),
          call("question", {
            kind: "question",
            view: {
              kind: "question",
              question: { choices: ["Markdown", "Plain text"], question: "Which format?" },
            },
          }),
          call("older", { toolName: "lsp" }),
        ]),
        resultFrame(2, "read", "hello world"),
        resultFrame(3, "edit", "Applied 1 hunk", { view: { diff: REPORT_DIFF, kind: "edit" } }),
        resultFrame(4, "search", "src/report.ts:3: TODO"),
        resultFrame(5, "execute", "parts-host\n", { view: { exitCode: 0, kind: "execute" } }),
        resultFrame(6, "fetch", "# Agent Plan"),
        resultFrame(7, "other", "countLetters (function)"),
        resultFrame(8, "plan", "Updated 5 tasks", { view: { kind: "plan", plan: PLAN } }),
        resultFrame(9, "subagent", "Spawned 1 agent", {
          view: { children: ["Child"], kind: "subagent" },
        }),
        resultFrame(10, "question", "User selected: Markdown"),
        resultFrame(11, "older", "symbols"),
        { kind: "subagents", seq: 12, subagents: [subagent("Child", "subagent")], v: 1 },
      ])}
    />
  );
  const ids = ["read", "edit", "search", "execute", "fetch", "other", "plan"];
  for (const id of [...ids, "question", "older"]) {
    expect(within(headerOf(id)).getByText("completed")).toBeTruthy();
  }
  // The subagent call handed its work on: its header says how its child stands, never the call's
  // own "completed" beside a child that still runs.
  expect(within(headerOf("subagent")).getByText("running")).toBeTruthy();
  expect(headerOf("subagent")).not.toHaveTextContent("completed");
  expect(headerOf("question")).toHaveTextContent("Question from the agent");
  expect(headerOf("older")).toHaveTextContent("lsp");

  // The to-do card and the subagents' cards stand in their turn, the rest one press away.
  expect(within(callOf("plan")).getByTestId("agent-todo-list")).toBeTruthy();
  expect(within(callOf("subagent")).getByTestId("agent-task-card")).toHaveTextContent(
    "The task of Child"
  );
  for (const id of ["read", "edit", "search", "execute", "fetch", "other", "question", "older"]) {
    await user.click(headerOf(id));
  }
  expect(within(callOf("read")).getByTestId("agent-tool-result")).toHaveTextContent("hello world");
  expect(within(callOf("search")).getByTestId("agent-tool-result")).toHaveTextContent("TODO");
  expect(within(callOf("fetch")).getByTestId("agent-tool-result")).toHaveTextContent("Agent Plan");
  expect(within(callOf("other")).getByTestId("agent-tool-result")).toHaveTextContent(
    "countLetters"
  );
  expect(within(callOf("older")).getByTestId("agent-tool-result")).toHaveTextContent("symbols");
  const terminal = within(callOf("execute")).getByTestId("agent-terminal");
  expect(terminal).toHaveTextContent("/workspaces/parts $ hostname");
  expect(within(terminal).getByText("parts-host").closest("pre")).not.toBeNull();
  expect(terminal).toHaveTextContent("exit 0");
  const diff = within(callOf("edit")).getByTestId("agent-diff");
  expect(diff).toHaveTextContent("report.md");
  // The line's changed word is a run of its own (`CodeDiff`'s word marks), so the line is read
  // whole.
  expect(diff.querySelector('[data-kind="added"]')?.textContent).toBe("+added: Letters: 10");
  expect(within(callOf("question")).getByText("Which format?")).toBeTruthy();
  expect(
    within(callOf("question"))
      .getAllByRole("listitem")
      .map((item) => item.textContent)
  ).toEqual(["Markdown", "Plain text"]);
});

/** The header's two leading spans: what the call is, and its one line after that. */
function headerWords(toolCallId: string): [string, string] {
  const [name, title] = [...headerOf(toolCallId).querySelectorAll(":scope > span")];
  return [name?.textContent ?? "", title?.textContent ?? ""];
}

// Every call is named in its header: a newer publisher sends a title for each, and an older one's
// frame of a kind it sent no title for still shows its tool's name after the kind's word.
test("a call's header names its kind, then its title, or its tool's name where its frame carries no title", () => {
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [
          callPart("titled", { kind: "other", title: "Searching tools", toolName: "ToolSearch" }),
          callPart("untitled", { kind: "other", toolName: "mcp__legion__envoy_subscribe" }),
          callPart("child", { kind: "subagent", toolName: "wait_agent" }),
          callPart("kindless", { toolName: "lsp" }),
        ]),
      ])}
    />
  );
  expect(headerWords("titled")).toEqual(["Tool", "Searching tools"]);
  expect(headerWords("untitled")).toEqual(["Tool", "mcp__legion__envoy_subscribe"]);
  expect(headerWords("child")).toEqual(["Subagents", "wait_agent"]);
  expect(headerWords("kindless")).toEqual(["lsp", ""]);
});

test("a subagent call's header counts its children by state, and marks one that failed", () => {
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent", title: "Two children" })]),
        resultFrame(2, "task", "Started 3"),
        {
          kind: "subagents",
          seq: 3,
          subagents: [
            subagent("A", "task"),
            subagent("B", "task", { state: "completed" }),
            subagent("C", "task", { state: "failed" }),
          ],
          v: 1,
        },
      ])}
    />
  );
  const header = headerOf("task");
  expect(header).toHaveTextContent("1 running · 1 failed · 1 completed");
  expect(callOf("task")).toHaveAttribute("data-status", "completed");
});

// Until a child of a subagent call is known, what it asked for draws as task cards with no state
// of their own: the call's own status says nothing of its children's, on a server that relays no
// `subagents` frame no child is ever known, and a call that starts none (a message to a child)
// never gets one. A call that failed or ended incomplete starts none of its tasks, though a child
// the slot names for it still draws.
test("a subagent call's requested tasks are task cards with no state while no child of it is known, with the tasks left out counted, and none where the call failed or ended incomplete", async () => {
  const user = userEvent.setup();
  const view = {
    kind: "subagent",
    omitted: 2,
    tasks: [{ agent: "explore", title: "Read the logs" }, { title: "Count the files" }],
  } as const;
  const call = (id: string, toolName: string, status?: "in_progress" | "incomplete") =>
    callPart(id, { kind: "subagent", toolName, view, ...(status === undefined ? {} : { status }) });
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [
          call("ended", "create_thread"),
          call("sent", "send_message_to_thread"),
          call("failed", "create_thread"),
          call("interrupted", "create_thread"),
          call("unanswered", "create_thread", "incomplete"),
          call("running", "create_thread", "in_progress"),
          call("named", "create_thread", "incomplete"),
        ]),
        resultFrame(2, "ended", "Spawned 2 agents"),
        resultFrame(3, "sent", "Delivered"),
        resultFrame(4, "failed", "No such model", { isError: true }),
        resultFrame(5, "interrupted", "Interrupted", { status: "incomplete" }),
        { kind: "subagents", seq: 6, subagents: [subagent("Child", "named")], v: 1 },
      ])}
    />
  );
  const drawn = { ended: "completed", running: "in progress", sent: "completed" };
  const dropped = { failed: "failed", interrupted: "incomplete", unanswered: "incomplete" };
  for (const [id, words] of Object.entries(drawn)) {
    expect(within(headerOf(id)).getByText(words)).toBeTruthy();
    await user.click(headerOf(id));
    const cards = within(callOf(id)).getAllByTestId("agent-task-card");
    expect(cards.map((card) => card.getAttribute("data-state"))).toEqual([null, null]);
    expect(cards.map((card) => card.hasAttribute("data-subagent-id"))).toEqual([false, false]);
    expect(cards.map((card) => card.textContent?.replace(/\s+/g, " ").trim())).toEqual([
      "Read the logs explore",
      "Count the files",
    ]);
    expect(callOf(id)).toHaveTextContent("2 more tasks left out");
  }
  for (const [id, words] of Object.entries(dropped)) {
    expect(within(headerOf(id)).getByText(words)).toBeTruthy();
    await user.click(headerOf(id));
    expect(within(callOf(id)).queryByTestId("agent-task-card")).toBeNull();
    expect(callOf(id)).not.toHaveTextContent("left out");
  }
  expect(within(callOf("failed")).getByTestId("agent-tool-result")).toHaveTextContent(
    "No such model"
  );
  expect(
    within(callOf("named"))
      .getAllByTestId("agent-task-card")
      .map((card) => card.getAttribute("data-subagent-id"))
  ).toEqual(["Child"]);
  for (const id of ["ended", "sent", ...Object.keys(dropped)]) {
    expect(callOf(id)).not.toHaveTextContent("pending");
  }
});

// A session that sends no `subagents` slot never says how a child stands, so a call that started
// children draws none of them and counts none left out, and its header says its result's status.
test("with no subagents slot, a call that started children draws no task card and no left-out line, and reads as its result says", async () => {
  const user = userEvent.setup();
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent", title: "Starting two" })]),
        resultFrame(2, "task", "Spawned 2 background agents", {
          status: "in_progress",
          view: { children: ["ChronicPerch", "DefiniteSparrow"], kind: "subagent", omitted: 1 },
        }),
      ])}
    />
  );
  expect(within(headerOf("task")).getByText("in progress")).toBeTruthy();
  expect(callOf("task")).toHaveAttribute("data-status", "in_progress");
  await user.click(headerOf("task"));
  expect(within(callOf("task")).getByTestId("agent-tool-result")).toHaveTextContent(
    "Spawned 2 background agents"
  );
  expect(within(callOf("task")).queryByTestId("agent-task-card")).toBeNull();
  expect(callOf("task")).not.toHaveTextContent("left out");
});

test("a capped list says how many it left out: a form's questions and choices, a call's children and a result's images", async () => {
  const user = userEvent.setup();
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [
          callPart("question", {
            kind: "question",
            view: {
              kind: "question",
              more: [{ choices: ["Yes", "No"], question: "Keep the old proofs?" }],
              omitted: 1,
              question: { choices: ["Markdown"], omitted: 49, question: "Which format?" },
            },
          }),
          callPart("task", { kind: "subagent" }),
          callPart("shot", { kind: "other" }),
        ]),
        resultFrame(2, "question", "Answered"),
        resultFrame(3, "task", "Started", {
          view: { children: ["Child", "Gone"], kind: "subagent", omitted: 1 },
        }),
        resultFrame(4, "shot", "Saved", {
          // Of no image type, so it is drawn as its type and size and never read.
          images: [{ bytes: 10, cursor: "img-1", mimeType: "text/plain" }],
          imagesOmitted: 4,
        }),
        { kind: "subagents", seq: 5, subagents: [subagent("Child", "task")], v: 1 },
      ])}
    />
  );
  expect(callOf("task")).toHaveTextContent("2 more subagents left out");
  await user.click(headerOf("question"));
  await user.click(headerOf("shot"));
  const question = callOf("question");
  expect(question).toHaveTextContent("Which format?");
  expect(question).toHaveTextContent("49 more choices left out");
  expect(question).toHaveTextContent("Keep the old proofs?");
  expect(question).toHaveTextContent("1 more question left out");
  expect(callOf("shot")).toHaveTextContent("4 more images left out");
});

// A call's count of children left out says what the frames hold, not whether a child runs: the ids
// its result lists that the `subagents` slot does not hold.
test("a call whose result lists three children, one of which the subagents slot holds, says two more were left out", () => {
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent", title: "Starting three" })]),
        resultFrame(2, "task", "Spawned 3 background agents", {
          view: { children: ["Held", "Dropped", "Finished"], kind: "subagent" },
        }),
        { kind: "subagents", seq: 3, subagents: [subagent("Held", "task")], v: 1 },
      ])}
    />
  );
  expect(
    within(callOf("task"))
      .getAllByTestId("agent-task-card")
      .map((card) => card.getAttribute("data-subagent-id"))
  ).toEqual(["Held"]);
  expect(callOf("task")).toHaveTextContent("2 more subagents left out");
});

test.each([
  ["pending", { status: "pending" }, [], "pending"],
  ["in progress", { status: "in_progress" }, [], "in progress"],
  ["failed", {}, [resultFrame(2, "c1", "ENOENT", { isError: true })], "failed"],
  ["completed", { status: "in_progress" }, [resultFrame(2, "c1", "hello")], "completed"],
] as const)("a call that is %s says so in its header", (_, fields, results, words) => {
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [callPart("c1", { kind: "read", ...fields })]),
        ...results,
      ])}
    />
  );
  const header = headerOf("c1");
  expect(within(header).getByText(words)).toBeTruthy();
  const live = "[aria-live], [role='status'], [role='alert'], [role='log']";
  expect(header.matches(live) || header.querySelector(live) !== null).toBe(false);
});

// An older publisher's call carries no status, so the view reads one from where its turn stands:
// with no result, it is incomplete once the session's `turn` frame says no turn runs, or once the
// person's later message ends the turn before it, and pending while its turn runs.
test("an older publisher's call with no status and no result reads incomplete once its turn ended, and pending while its turn runs", () => {
  const frames = [
    turnFrame(1, "a10", 10, [callPart("before", { toolName: "read" })]),
    personFrame(2, "u20", 20),
    turnFrame(3, "a30", 30, [callPart("running", { toolName: "bash" })], true),
  ];
  const view = render(<Harness messages={threadOf(frames)} />);
  expect(within(headerOf("before")).getByText("incomplete")).toBeTruthy();
  expect(within(headerOf("running")).getByText("pending")).toBeTruthy();

  view.rerender(<Harness messages={threadOf([...frames, { ...ENDED, seq: 4 }])} />);
  expect(within(headerOf("running")).getByText("incomplete")).toBeTruthy();
});

// The view never overrides a status the publisher sent: a call whose part says it is in progress
// reads so after the person's later message and once no turn runs, until its result says more.
test("a call whose part says it is in progress reads in progress after the person's later message and once no turn runs", () => {
  const frames = [
    turnFrame(1, "a10", 10, [callPart("job", { kind: "execute", status: "in_progress" })]),
    personFrame(2, "u20", 20),
  ];
  const view = render(<Harness messages={threadOf(frames)} />);
  expect(within(headerOf("job")).getByText("in progress")).toBeTruthy();

  view.rerender(<Harness messages={threadOf([...frames, { ...ENDED, seq: 3 }])} />);
  expect(within(headerOf("job")).getByText("in progress")).toBeTruthy();
  expect(headerOf("job")).not.toHaveTextContent("incomplete");
});

// A call that put its job in the background returns while the job runs, and its publisher shows
// the same result again under a new seq once the job ends (`redrawResult`).
test("a call whose result came back while its job runs reads in progress after its turn ended, and completed once its result is shown again with an end", async () => {
  const user = userEvent.setup();
  const backgrounded = (seq: number, fields: Partial<AgentStreamToolResult>) =>
    resultFrame(seq, "job", "Backgrounded as job bg_1", { toolName: "bash", ...fields });
  const frames = [
    turnFrame(1, "a10", 10, [
      callPart("job", {
        kind: "execute",
        startedAt: 1_000,
        status: "in_progress",
        title: "Sleeping for 2400 seconds",
        toolName: "bash",
        view: { command: "sleep 2400", kind: "execute" },
      }),
    ]),
    backgrounded(2, { status: "in_progress" }),
    { kind: "turn", reason: "No turn is running.", running: false, seq: 3, stoppable: false, v: 1 },
  ];
  const view = render(<Harness messages={threadOf(frames)} />);
  await user.click(headerOf("job"));
  const header = headerOf("job");
  expect(within(header).getByText("in progress")).toBeTruthy();
  expect(within(header).queryByText("completed")).toBeNull();
  expect(within(header).queryByText("incomplete")).toBeNull();
  expect(within(callOf("job")).getByTestId("agent-terminal")).toHaveAttribute(
    "data-state",
    "running"
  );

  const ended = backgrounded(4, { endedAt: 2_401_000, status: "completed" });
  view.rerender(<Harness messages={threadOf([...frames, ended])} />);
  expect(within(headerOf("job")).getByText("completed")).toBeTruthy();
  expect(headerOf("job")).toHaveTextContent("40m 00s");
  expect(within(callOf("job")).getByTestId("agent-terminal")).toHaveAttribute("data-state", "done");
});

// The library gets every call with empty arguments, so nothing reads a field out of `argsText`:
// a call draws what its kind's structured fields say, and its raw text behind the raw toggle.
test("a call whose argsText is JSON draws no field of it until the raw toggle is pressed", async () => {
  const user = userEvent.setup();
  const argsText = JSON.stringify(
    { path: "only-in-the-arguments.txt", query: "argsonly" },
    null,
    2
  );
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [
          callPart("kinded", { argsText, kind: "read", title: "Reading the notes" }),
          callPart("older", { argsText, toolName: "grep" }),
        ]),
        resultFrame(2, "kinded", "fine"),
        resultFrame(3, "older", "fine"),
      ])}
    />
  );
  const thread = screen.getByTestId("agent-thread");
  await user.click(headerOf("kinded"));
  await user.click(headerOf("older"));
  expect(thread.textContent).not.toContain("only-in-the-arguments.txt");
  expect(thread.textContent).not.toContain("argsonly");

  await user.click(within(callOf("kinded")).getByRole("button", { name: "Show raw arguments" }));
  await act(async () => {});
  expect(within(callOf("kinded")).getByText(/only-in-the-arguments\.txt/)).toBeTruthy();
  expect(within(callOf("older")).queryByText(/only-in-the-arguments\.txt/)).toBeNull();
});

test("a plan call's result draws the to-do card in its turn, each entry with its status in words", () => {
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [callPart("plan", { kind: "plan", title: "Updating the list" })]),
        resultFrame(2, "plan", "Updated 5 tasks", { view: { kind: "plan", plan: PLAN } }),
      ])}
    />
  );
  const card = within(callOf("plan")).getByTestId("agent-todo-list");
  const items = within(card).getAllByRole("listitem");
  expect(items.map((item) => item.getAttribute("data-status"))).toEqual(
    PLAN.entries.map((entry) => entry.status)
  );
  const words = ["completed", "in progress", "pending", "blocked", "abandoned"];
  for (const [index, entry] of PLAN.entries.entries()) {
    expect(items[index]).toHaveTextContent(entry.content);
    expect(within(items[index] as HTMLElement).getByText(words[index] as string)).toBeTruthy();
  }
  expect(items[3]).toHaveTextContent("Waiting for the hostname");
  expect(card).toHaveTextContent("1 of 4 done");
});

// One Oh My Pi `task` call starts two children, another call a third: each card stands under the
// call that started it, read from the `subagents` slot, the call's own result one press away.
test("a subagent call draws one task card per child the subagents slot names for it", async () => {
  const user = userEvent.setup();
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent", title: "Starting two" })]),
        resultFrame(2, "task", "Spawned 2 background agents", {
          view: { children: ["ChronicPerch", "DefiniteSparrow"], kind: "subagent" },
        }),
        turnFrame(3, "a20", 20, [callPart("other-task", { kind: "subagent" })]),
        {
          kind: "subagents",
          seq: 4,
          subagents: [
            subagent("ChronicPerch", "task", {
              endedAt: 61_000,
              outcome: "Thu Dec 18 08:47:01 UTC 2026",
              recentCalls: [
                { kind: "execute", status: "failed", title: "date --bogus", toolName: "bash" },
              ],
              startedAt: 1_000,
              state: "completed",
            }),
            subagent("DefiniteSparrow", "task", { activity: "Printing hostname" }),
            subagent("Elsewhere", "other-task"),
          ],
          v: 1,
        },
      ])}
    />
  );
  const cards = within(callOf("task")).getAllByTestId("agent-task-card");
  expect(cards.map((card) => card.getAttribute("data-subagent-id"))).toEqual([
    "ChronicPerch",
    "DefiniteSparrow",
  ]);
  const [done, running] = cards as [HTMLElement, HTMLElement];
  expect(done).toHaveTextContent("The task of ChronicPerch");
  expect(within(done).getByText("completed")).toBeTruthy();
  expect(within(done).getByText("date --bogus")).toBeTruthy();
  expect(within(done).getByText("failed")).toBeTruthy();
  expect(within(running).getByText("running")).toBeTruthy();
  expect(running).toHaveTextContent("Printing hostname");
  expect(
    within(callOf("other-task"))
      .getAllByTestId("agent-task-card")
      .map((card) => card.getAttribute("data-subagent-id"))
  ).toEqual(["Elsewhere"]);

  expect(within(done).queryByText("Thu Dec 18 08:47:01 UTC 2026")).toBeNull();
  await user.click(within(done).getByRole("button", { name: "Show its final words" }));
  expect(within(done).getByText("Thu Dec 18 08:47:01 UTC 2026")).toBeTruthy();
  expect(within(callOf("task")).queryByTestId("agent-tool-result")).toBeNull();
  await user.click(headerOf("task"));
  expect(within(callOf("task")).getByTestId("agent-tool-result")).toHaveTextContent(
    "Spawned 2 background agents"
  );
});

/** What `AgentRuntimeThread` hands the thread of `frames`: its turns, and the newest to-do list
 *  and subagents the pinned bar draws. */
function viewOf(
  frames: unknown[]
): Pick<ComponentProps<typeof Harness>, "messages" | "plan" | "subagents"> {
  const state = applyFrames(EMPTY_CONVERSATION, frames);
  return {
    messages: toThreadMessages(state),
    plan: state.plan?.plan,
    subagents: state.subagents?.subagents,
  };
}

// A `/clear` or a branch move ends the chain before it: its turns go, and with them its to-do list
// and its subagents, so the pinned bar draws neither, nor a frame of either sent before the clear
// that arrives after it. A `subagents` frame sent after the clear draws its own children alone.
test("after a clear the pinned bar draws no to-do list and no subagent of before it, and a later subagents frame draws only its own", () => {
  const before = [
    turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent", title: "Starting one" })]),
    { kind: "plan", plan: PLAN, seq: 2, v: 1 },
    { kind: "subagents", seq: 3, subagents: [subagent("Before", "task")], v: 1 },
  ];
  const view = render(<Harness {...viewOf(before)} />);
  const bar = screen.getByTestId("agent-pinned-bar");
  expect(within(bar).getByTestId("agent-pinned-plan")).toBeTruthy();
  expect(within(bar).getByTestId("agent-pinned-subagents")).toHaveTextContent("The task of Before");

  const cleared = [
    ...before,
    { kind: "conversation-cleared", seq: 10, v: 1 },
    { kind: "plan", plan: PLAN, seq: 4, v: 1 },
    { kind: "subagents", seq: 5, subagents: [subagent("Before", "task")], v: 1 },
  ];
  view.rerender(<Harness {...viewOf(cleared)} />);
  expect(within(bar).queryByTestId("agent-pinned-plan")).toBeNull();
  expect(within(bar).queryByTestId("agent-pinned-subagents")).toBeNull();
  expect(document.querySelector('[data-tool-call-id="task"]')).toBeNull();

  view.rerender(
    <Harness
      {...viewOf([
        ...cleared,
        turnFrame(11, "a20", 20, [callPart("again", { kind: "subagent", title: "Starting one" })]),
        { kind: "subagents", seq: 12, subagents: [subagent("After", "again")], v: 1 },
      ])}
    />
  );
  expect(within(bar).queryByTestId("agent-pinned-plan")).toBeNull();
  expect(within(bar).getByTestId("agent-pinned-subagents")).toHaveTextContent("The task of After");
  expect(screen.getByTestId("agent-thread")).not.toHaveTextContent("The task of Before");
  expect(
    within(callOf("again"))
      .getAllByTestId("agent-task-card")
      .map((card) => card.getAttribute("data-subagent-id"))
  ).toEqual(["After"]);
});

// An older Oh My Pi plugin's `ask` sends no kind: while it waits, its question is read from its
// arguments as the terminal draws its form, and once answered it is a call like any other.
test("an older plugin's waiting ask call shows its question, and once answered draws as the generic call", () => {
  const html =
    '<form><p>Two orders remain.</p><fieldset><legend>Which order?</legend><label><input type="radio" name="o" value="a">Size first</label></fieldset></form>';
  const ask = turnFrame(1, "a10", 10, [
    callPart("ask", { argsText: JSON.stringify({ html }, null, 2), toolName: "ask" }),
  ]);
  const view = render(<Harness messages={threadOf([ask])} />);
  const notice = within(callOf("ask")).getByTestId("agent-native-question");
  expect(within(notice).getByText(/Which order\?/)).toHaveTextContent(
    "Two orders remain. Which order? Size first"
  );
  expect(within(callOf("ask")).getAllByRole("button")).toEqual([headerOf("ask")]);

  view.rerender(<Harness messages={threadOf([ask, resultFrame(2, "ask", "User selected: a")])} />);
  expect(within(callOf("ask")).queryByTestId("agent-native-question")).toBeNull();
  expect(within(headerOf("ask")).getByText("completed")).toBeTruthy();
});

test("a compaction draws as a divider naming its sender that opens to its summary, and one with no summary as the divider alone", async () => {
  const user = userEvent.setup();
  const compaction = (seq: number, id: string, ...texts: string[]) => ({
    kind: "message",
    message: {
      at: seq * 10,
      eventKind: "compaction",
      id,
      parts: texts.map((text) => ({ text, type: "text" })),
      role: "user",
      streaming: false,
    },
    seq,
    v: 1,
  });
  render(
    <Harness
      messages={threadOf([
        compaction(1, "e:compaction-1", "Oh My Pi compaction summary:", "a.txt holds 10 letters."),
        compaction(2, "e:compaction-2", "Codex compaction:"),
      ])}
    />
  );
  const rows = screen.getAllByTestId("agent-message-event") as [HTMLElement, HTMLElement];
  expect(rows.map((row) => row.getAttribute("data-event-kind"))).toEqual([
    "compaction",
    "compaction",
  ]);
  expect(within(rows[0]).getByRole("separator")).toHaveAccessibleName(
    "Oh My Pi compaction summary:"
  );
  expect(within(rows[1]).getByRole("separator")).toHaveAccessibleName("Codex compaction:");
  expect(within(rows[1]).queryByRole("button")).toBeNull();
  const first = within(rows[0]);
  expect(first.queryByText("a.txt holds 10 letters.")).toBeNull();
  await user.click(first.getByRole("button", { name: "Show summary" }));
  expect(first.getByTestId("agent-event-body")).toHaveTextContent("a.txt holds 10 letters.");
});

// Consecutive calls of one kind fold into one run, which keeps them in the page while folded; a
// to-do update stays in view on its own.
test("consecutive calls of one kind fold into one run named by its kind and count", async () => {
  const user = userEvent.setup();
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [
          callPart("r1", { kind: "read" }),
          callPart("r2", { kind: "read", status: "in_progress" }),
          callPart("e1", { kind: "edit" }),
          callPart("p1", { kind: "plan" }),
          callPart("p2", { kind: "plan" }),
        ]),
        resultFrame(2, "r1", "one"),
      ])}
    />
  );
  const runs = screen.getAllByTestId("agent-tool-group");
  expect(runs).toHaveLength(1);
  const [run] = runs as [HTMLElement];
  const toggle = within(run).getByRole("button", { name: "Read ×2" });
  expect(run).toHaveTextContent("1 in progress · 1 completed");
  expect([callOf("r1"), callOf("r2")].every((call) => run.contains(call))).toBe(true);
  expect(run.contains(callOf("e1"))).toBe(false);
  const content = document.getElementById(toggle.getAttribute("aria-controls") ?? "");
  expect(content?.hidden).toBe(true);
  await user.click(toggle);
  expect(content?.hidden).toBe(false);
});

/** A person's turn that holds `images`, with the placeholder its text carries for each, as the
 *  wire sends it. */
function pictureTurn(images: AgentStreamImage[]): KeyedMessage[] {
  return threadOf([
    {
      kind: "message",
      message: {
        at: 10,
        id: "u10",
        images,
        parts: [
          { text: "Here is how the report looks now.", type: "text" },
          { text: "[image]", type: "text" },
        ],
        role: "user",
        streaming: false,
      },
      seq: 1,
      v: 1,
    },
  ]);
}

function imagePiece(bytes: Uint8Array, next?: string): AgentStreamImagePiece {
  return {
    frames: [],
    image: {
      data: btoa(String.fromCharCode(...bytes)),
      ...(next === undefined ? {} : { next }),
    },
    kind: "history",
    session_id: SESSION,
    v: 1,
  };
}

test("a message's image is joined from the two pieces its cursor's history requests answer, and drawn", async () => {
  const bytes = Uint8Array.from([137, 80, 78, 71, 13, 10, 26, 10, 0, 7]);
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(
    async (_session, before) =>
      (before === "image:u10:0"
        ? imagePiece(bytes.subarray(0, 6), "image:u10:1")
        : imagePiece(bytes.subarray(6))) as never
  );
  const made = spyOn(URL, "createObjectURL").mockReturnValue("blob:joined");
  const revoked = spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  try {
    render(
      <Harness
        messages={pictureTurn([{ bytes: 10, cursor: "image:u10:0", mimeType: "image/png" }])}
      />
    );
    const row = screen.getByTestId("agent-message-user");
    const image = await within(row).findByRole("img");
    expect(image).toHaveAttribute("src", "blob:joined");
    expect(row).toHaveTextContent("Here is how the report looks now.");
    expect(read.mock.calls.map(([session, before]) => [session, before])).toEqual([
      [SESSION, "image:u10:0"],
      [SESSION, "image:u10:1"],
    ]);
    const [[blob]] = made.mock.calls as unknown as [[Blob]];
    expect(blob.type).toBe("image/png");
    expect([...new Uint8Array(await blob.arrayBuffer())]).toEqual([...bytes]);
  } finally {
    cleanup();
    read.mockRestore();
    made.mockRestore();
    revoked.mockRestore();
  }
});

test("an image whose cursor is answered by no image piece draws its failed state, and its turn stays", async () => {
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(
    async (_session, before) =>
      (before === "image:u10:0"
        ? { data: "iVBORw0KGgo=", kind: "image", session_id: SESSION, v: 1 }
        : {
            frames: [childRow("c1", 10, "user", "Print the hostname using bash.")],
            image: { data: "iVBORw0KGgo=" },
            kind: "history",
            session_id: SESSION,
            v: 1,
          }) as never
  );
  const made = spyOn(URL, "createObjectURL").mockReturnValue("blob:joined");
  const revoked = spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  try {
    render(
      <Harness
        messages={pictureTurn([
          { bytes: 8, cursor: "image:u10:0", mimeType: "image/png" },
          { bytes: 8, cursor: "image:u10:1", mimeType: "image/png" },
        ])}
      />
    );
    const row = screen.getByTestId("agent-message-user");
    await waitFor(() =>
      expect(within(row).getAllByText("Could not load the image.")).toHaveLength(2)
    );
    expect(within(row).queryByRole("img")).toBeNull();
    expect(row).toHaveTextContent("Here is how the report looks now.");
    expect(made).not.toHaveBeenCalled();
  } finally {
    cleanup();
    read.mockRestore();
    made.mockRestore();
    revoked.mockRestore();
  }
});

test("an image past the most the view shows is drawn as its type and size, on a message and on a call's result, and its bytes are never read", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory");
  const large = {
    bytes: AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES + 1,
    cursor: "image:u10:0",
    mimeType: "image/png",
  };
  try {
    render(
      <Harness
        messages={[
          ...pictureTurn([large]),
          ...threadOf([
            turnFrame(2, "a20", 20, [
              callPart("shot", { kind: "read", title: "Reading shot.png" }),
            ]),
            resultFrame(3, "shot", "Read image", {
              images: [{ ...large, cursor: "image:shot:0" }],
            }),
          ]),
        ]}
      />
    );
    const onMessage = within(screen.getByTestId("agent-message-user")).getByTestId("agent-image");
    expect(onMessage).toHaveTextContent("image/png · 3.6 MB");
    expect(within(onMessage).queryByRole("img")).toBeNull();
    await user.click(headerOf("shot"));
    expect(within(callOf("shot")).getByTestId("agent-image")).toHaveTextContent(
      "image/png · 3.6 MB"
    );
    expect(read).not.toHaveBeenCalled();
  } finally {
    read.mockRestore();
  }
});

test("a result's SVG picture is drawn as its type and size and never read, and its PNG picture still draws", async () => {
  const user = userEvent.setup();
  const pixel =
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(
    async () => imagePiece(Uint8Array.from(atob(pixel), (char) => char.charCodeAt(0))) as never
  );
  // happy-dom loads no picture from a blob URL, so the preview would turn to its failed state as
  // soon as it mounts; the view is handed a URL that happy-dom decodes instead.
  const shown = `data:image/png;base64,${pixel}`;
  const made = spyOn(URL, "createObjectURL").mockReturnValue(shown);
  const revoked = spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  try {
    render(
      <Harness
        messages={threadOf([
          turnFrame(1, "a10", 10, [callPart("shot", { kind: "read", title: "Reading shots" })]),
          resultFrame(2, "shot", "Read 2 images", {
            images: [
              { bytes: 2048, cursor: "image:shot:0", mimeType: "image/svg+xml" },
              { bytes: 8, cursor: "image:shot:1", mimeType: "image/png" },
            ],
          }),
        ])}
      />
    );
    await user.click(headerOf("shot"));
    const [svg, drawn] = within(callOf("shot")).getAllByTestId("agent-image");
    if (svg === undefined || drawn === undefined) throw new Error("the result drew no two images");
    expect(svg).toHaveTextContent("image/svg+xml · 2.0 KB");
    expect(within(svg).queryByRole("img")).toBeNull();
    expect(await within(drawn).findByRole("img")).toHaveAttribute("src", shown);
    expect(read.mock.calls.map(([, cursor]) => cursor)).toEqual(["image:shot:1"]);
    expect((made.mock.calls as unknown as [Blob][]).map(([blob]) => blob.type)).toEqual([
      "image/png",
    ]);
  } finally {
    cleanup();
    read.mockRestore();
    made.mockRestore();
    revoked.mockRestore();
  }
});

/** A row of a subagent's own transcript, as a page of it carries it. */
function childRow(id: string, at: number, role: "user" | "assistant", text: string) {
  return {
    kind: "message",
    message: { at, id, parts: [{ text, type: "text" }], role, streaming: false },
    seq: 1,
    v: 1,
  } satisfies AgentStreamFrame;
}

test("a task card opens its subagent's own rows through its transcript cursor, a page at a time, oldest first, drawn read-only in the card, behind a Load earlier rows 44 px tall on a phone and 28 px from sm", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(
    async (_session, before) =>
      (before === "child:latest"
        ? {
            earlier: "child:older",
            frames: [childRow("c2", 20, "assistant", "Printing the hostname now.")],
            kind: "history",
            session_id: SESSION,
            v: 1,
          }
        : {
            frames: [childRow("c1", 10, "user", "Print the hostname using bash.")],
            kind: "history",
            session_id: SESSION,
            v: 1,
          }) as never
  );
  try {
    render(
      <Harness
        messages={threadOf([
          turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent" })]),
          {
            kind: "subagents",
            seq: 2,
            subagents: [subagent("Child", "task", { transcript: "child:latest" })],
            v: 1,
          },
        ])}
      />
    );
    const card = within(callOf("task")).getByTestId("agent-task-card");
    expect(within(card).queryByTestId("agent-subagent-transcript")).toBeNull();
    await user.click(within(card).getByRole("button", { name: "Show its transcript" }));
    const rows = within(card).getByTestId("agent-subagent-transcript");
    expect(await within(rows).findByText("Printing the hostname now.")).toBeTruthy();
    // The child's rows are none of the thread's turns, which the follow hook finds by this key.
    expect(rows.querySelector("[data-message-id]")).toBeNull();

    const earlier = within(rows).getByRole("button", { name: "Load earlier rows" });
    expect(sizeUnder(earlier, SIZE_CSS).minHeight).toBe("44px");
    expect(sizeUnder(earlier, `${SIZE_CSS}${FROM_SM_CSS}`).minHeight).toBe("28px");
    await user.click(earlier);
    expect(await within(rows).findByText("Print the hostname using bash.")).toBeTruthy();
    const drawn = [...rows.querySelectorAll('[data-slot="task-transcript-message"]')];
    expect(drawn.map((row) => row.getAttribute("data-role"))).toEqual(["user", "assistant"]);
    expect(within(rows).queryByRole("button", { name: "Load earlier rows" })).toBeNull();
    expect(read.mock.calls.map(([session, before]) => [session, before])).toEqual([
      [SESSION, "child:latest"],
      [SESSION, "child:older"],
    ]);
  } finally {
    read.mockRestore();
  }
});

test("a task card whose transcript cursor is answered by an image's piece says it could not load the transcript", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue(
    imagePiece(Uint8Array.from([137, 80, 78, 71])) as never
  );
  try {
    render(
      <Harness
        messages={threadOf([
          turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent" })]),
          {
            kind: "subagents",
            seq: 2,
            subagents: [subagent("Child", "task", { transcript: "child:latest" })],
            v: 1,
          },
        ])}
      />
    );
    const card = within(callOf("task")).getByTestId("agent-task-card");
    await user.click(within(card).getByRole("button", { name: "Show its transcript" }));
    const rows = within(card).getByTestId("agent-subagent-transcript");
    expect(await within(rows).findByText("Could not load its transcript.")).toBeTruthy();
    expect(read.mock.calls.map(([, before]) => before)).toEqual(["child:latest"]);
  } finally {
    read.mockRestore();
  }
});

// A subagent's own subagent is listed in the session's list under the subagent's call that started
// it, which only that subagent's own page holds, so its page draws the card under that call.
test("a subagent's page draws its own subagent's card under its call, with the state and the transcript the session's list gives it", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(
    async (_session, before) =>
      (before === "child:latest"
        ? {
            frames: [
              turnFrame(1, "c10", 10, [
                callPart("child-agent", {
                  kind: "subagent",
                  title: "Starting a helper",
                  view: { kind: "subagent", tasks: [{ title: "Read the logs" }] },
                }),
              ]),
            ],
            kind: "history",
            session_id: SESSION,
            v: 1,
          }
        : {
            frames: [childRow("g1", 20, "assistant", "The logs are clean.")],
            kind: "history",
            session_id: SESSION,
            v: 1,
          }) as never
  );
  const child = subagent("Child", "task", { transcript: "child:latest" });
  const grandchild = subagent("Grandchild", "child-agent", {
    state: "completed",
    title: "Read the logs",
    transcript: "grandchild:latest",
  });
  try {
    render(
      <Harness
        {...viewOf([
          turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent" })]),
          { kind: "subagents", seq: 2, subagents: [child, grandchild], v: 1 },
        ])}
      />
    );
    const card = within(callOf("task")).getByTestId("agent-task-card");
    await user.click(within(card).getByRole("button", { name: "Show its transcript" }));
    const rows = within(card).getByTestId("agent-subagent-transcript");
    const call = await waitFor(() => {
      const drawn = rows.querySelector<HTMLElement>('[data-tool-call-id="child-agent"]');
      if (drawn === null) throw new Error("the child's page draws no call of its own");
      return drawn;
    });
    const helper = within(call).getByTestId("agent-task-card");
    expect(helper).toHaveAttribute("data-subagent-id", "Grandchild");
    expect(helper).toHaveAttribute("data-state", "completed");
    await user.click(within(helper).getByRole("button", { name: "Show its transcript" }));
    expect(await within(helper).findByText("The logs are clean.")).toBeTruthy();
    expect(read.mock.calls.map(([, before]) => before)).toEqual([
      "child:latest",
      "grandchild:latest",
    ]);
  } finally {
    read.mockRestore();
  }
});

// The follow hook keeps the reader's place in the thread, so the page's own scroll there is
// recorded as the page's (`placeInView`, `features/doc/readers-place.ts`), not as the reader's.
test("selecting a subagent in the bar whose starting call a loaded turn holds brings its task card to the middle of the thread, as the page's own move", async () => {
  const user = userEvent.setup();
  const geometry = layOutThread();
  // The live view fills the window, so the page itself has nothing to scroll.
  const pagePort = Object.getOwnPropertyDescriptor(document.documentElement, "clientHeight");
  Object.defineProperty(document.documentElement, "clientHeight", {
    configurable: true,
    get: () => VIEW_PX,
  });
  const CARD_PX = 40;
  const child = subagent("Child", "task", { activity: "Printing hostname" });
  try {
    render(
      <Harness
        messages={threadOf([
          ...turns(5),
          turnFrame(6, "a5", 1_005, [callPart("task", { kind: "subagent" })]),
          ...turns(5, 6),
          { kind: "subagents", seq: 12, subagents: [child], v: 1 },
        ])}
        subagents={[child]}
      />
    );
    const thread = screen.getByTestId("agent-thread");
    const card = within(callOf("task")).getByTestId("agent-task-card");
    const turn = card.closest<HTMLElement>("[data-message-id]");
    if (turn === null) throw new Error("no turn holds the task card");
    // The card is the top of its turn, so centring the turn would leave the card off centre.
    card.getBoundingClientRect = () =>
      new DOMRect(0, turn.getBoundingClientRect().top, 800, CARD_PX);
    await waitFor(() => expect(card.getBoundingClientRect().bottom).toBeLessThanOrEqual(0));

    await user.click(within(screen.getByTestId("agent-pinned-subagents")).getByRole("button"));

    const shown = card.getBoundingClientRect();
    expect((shown.top + shown.bottom) / 2).toBe(VIEW_PX / 2);
    expect(thePageLeftItThere(thread)).toBe(true);
  } finally {
    cleanup();
    geometry.restore();
    if (pagePort === undefined) {
      Reflect.deleteProperty(document.documentElement, "clientHeight");
    } else {
      Object.defineProperty(document.documentElement, "clientHeight", pagePort);
    }
  }
});

test("selecting a subagent whose starting call no loaded turn holds loads earlier turns one page at a time, and opens its own rows once the history ends without the call, beside a Close 44 px tall on a phone and 28 px from sm", async () => {
  const user = userEvent.setup();
  const load = mock(async (_keepPlace: () => void) => {});
  const page: EarlierTurns = { disabled: false, error: false, kind: "page", load };
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [childRow("c1", 10, "assistant", "Reading report.md first.")],
    kind: "history",
    session_id: SESSION,
    v: 1,
  } as never);
  const messages = threadOf([turnFrame(1, "a10", 10, [{ text: "Working on it.", type: "text" }])]);
  const child = subagent("Elsewhere", "task-in-an-earlier-turn", { transcript: "child:latest" });
  try {
    const view = render(<Harness earlierTurns={page} messages={messages} subagents={[child]} />);
    const entry = within(screen.getByTestId("agent-pinned-subagents")).getByRole("button");
    await user.click(entry);
    expect(load).toHaveBeenCalledTimes(1);
    expect(typeof load.mock.calls[0]?.[0]).toBe("function");
    expect(entry).toHaveTextContent("Loading earlier turns…");

    // The page held no such call, and the control offers the next.
    view.rerender(<Harness earlierTurns={{ ...page }} messages={messages} subagents={[child]} />);
    await waitFor(() => expect(load).toHaveBeenCalledTimes(2));

    // The history ends without it.
    view.rerender(<Harness earlierTurns={undefined} messages={messages} subagents={[child]} />);
    const bar = screen.getByTestId("agent-pinned-bar");
    const rows = await within(bar).findByTestId("agent-subagent-transcript");
    expect(await within(rows).findByText("Reading report.md first.")).toBeTruthy();
    const close = within(bar).getByRole("button", { name: "Close" });
    expect(sizeUnder(close, SIZE_CSS).minHeight).toBe("44px");
    expect(sizeUnder(close, `${SIZE_CSS}${FROM_SM_CSS}`).minHeight).toBe("28px");
    expect(entry).not.toHaveTextContent("Loading earlier turns…");
    expect(read.mock.calls.map(([, before]) => before)).toEqual(["child:latest"]);
    expect(load).toHaveBeenCalledTimes(2);
  } finally {
    read.mockRestore();
  }
});

const RUNNING: AgentStreamTurnFrame = {
  kind: "turn",
  running: true,
  seq: 1,
  stoppable: true,
  turnId: "turn-1",
  v: 1,
};

const ENDED: AgentStreamTurnFrame = {
  kind: "turn",
  reason: "No turn is running.",
  running: false,
  seq: 2,
  stoppable: false,
  v: 1,
};

test("the live region says the pinned plan's new current entry, a subagent that stopped, a turn that ended, and once a question that waits, and nothing of a call's status", () => {
  const reading = turnFrame(1, "a10", 10, [
    callPart("c1", { kind: "read", status: "in_progress" }),
  ]);
  const asking = turnFrame(3, "a30", 30, [
    callPart("q1", {
      kind: "question",
      status: "pending",
      view: { kind: "question", question: { choices: ["Yes", "No"], question: "Ship it?" } },
    }),
  ]);
  const child = subagent("Child", "task");
  const view = render(
    <Harness messages={threadOf([reading])} plan={PLAN} subagents={[child]} turn={RUNNING} />
  );
  const region = screen.getByTestId("agent-live-announcer");
  expect(region).toHaveAttribute("aria-live", "polite");
  expect(region.textContent).toBe("");

  const read = threadOf([reading, resultFrame(2, "c1", "hello")]);
  view.rerender(<Harness messages={read} plan={PLAN} subagents={[child]} turn={RUNNING} />);
  expect(region.textContent).toBe("");

  const moved = {
    entries: PLAN.entries.map((entry) =>
      entry.content === "Count its letters"
        ? { ...entry, status: "completed" as const }
        : entry.content === "Write the report"
          ? { ...entry, status: "in_progress" as const }
          : entry
    ),
  };
  view.rerender(<Harness messages={read} plan={moved} subagents={[child]} turn={RUNNING} />);
  expect(region.textContent).toBe("Current to-do: Write the report.");

  const finished = [subagent("Child", "task", { state: "completed" })];
  view.rerender(<Harness messages={read} plan={moved} subagents={finished} turn={RUNNING} />);
  expect(region.textContent).toBe("Subagent The task of Child finished.");

  view.rerender(<Harness messages={read} plan={moved} subagents={finished} turn={ENDED} />);
  expect(region.textContent).toBe("The agent's turn ended.");

  const waiting = threadOf([reading, resultFrame(2, "c1", "hello"), asking]);
  view.rerender(<Harness messages={waiting} plan={moved} subagents={finished} turn={ENDED} />);
  expect(region.textContent).toBe("The agent is waiting for your answer");

  // The question still waits at the next change, which the region says alone.
  const failed = [subagent("Child", "task", { state: "running" })];
  view.rerender(<Harness messages={waiting} plan={moved} subagents={failed} turn={ENDED} />);
  const stopped = [subagent("Child", "task", { state: "failed" })];
  view.rerender(<Harness messages={waiting} plan={moved} subagents={stopped} turn={ENDED} />);
  expect(region.textContent).toBe("Subagent The task of Child failed.");
});

test("with another live view beside it, each announcement begins with the session's name", () => {
  const messages = threadOf([turnFrame(1, "a10", 10, [{ text: "Done.", type: "text" }])]);
  const view = render(<Harness announceAs="Planner" messages={messages} turn={RUNNING} />);
  view.rerender(<Harness announceAs="Planner" messages={messages} turn={ENDED} />);
  expect(screen.getByTestId("agent-live-announcer").textContent).toBe(
    "Planner: The agent's turn ended."
  );
});

const TURN_PX = 100;
const VIEW_PX = 300;

/**
 * Lays the thread out as a browser would, which happy-dom does not: its viewport is `VIEW_PX`
 * tall, every element that stands for a turn (`data-message-id`) is `TURN_PX` tall, one under
 * another, the viewport scrolls them, stopping at both ends, and a point in it hits the turn
 * under it, which is where the follow hook reads the reader's place.
 */
function layOutThread(): { restore: () => void; turnTop: (key: string) => number } {
  let top = 0;
  const isThread = (element: Element) => element.getAttribute("data-testid") === "agent-thread";
  const turnsOf = (viewport: Element) => [...viewport.querySelectorAll("[data-message-id]")];
  const range = (viewport: Element) => Math.max(0, turnsOf(viewport).length * TURN_PX - VIEW_PX);
  const scrollTop = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
  const scrollHeight = Object.getOwnPropertyDescriptor(Element.prototype, "scrollHeight");
  const clientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  if (scrollTop === undefined || scrollHeight === undefined || clientHeight === undefined) {
    throw new Error("happy-dom moved the scroll metrics off the prototypes this row lays out");
  }
  Object.defineProperties(Element.prototype, {
    scrollHeight: {
      configurable: true,
      get(this: Element) {
        return isThread(this) ? range(this) + VIEW_PX : scrollHeight.get?.call(this);
      },
    },
    scrollTop: {
      configurable: true,
      get(this: Element) {
        return isThread(this) ? top : scrollTop.get?.call(this);
      },
      set(this: Element, value: number) {
        if (isThread(this)) top = Math.min(Math.max(value, 0), range(this));
        else scrollTop.set?.call(this, value);
      },
    },
  });
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return isThread(this) ? VIEW_PX : clientHeight.get?.call(this);
    },
  });
  const rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const viewport = this.closest('[data-testid="agent-thread"]');
    if (viewport === null) return new DOMRect(0, 0, 0, 0);
    if (viewport === this) return new DOMRect(0, 0, 800, VIEW_PX);
    if (viewport.firstElementChild === this) {
      return new DOMRect(0, -top, 800, turnsOf(viewport).length * TURN_PX);
    }
    const turn = this.matches("[data-message-id]")
      ? this
      : this.querySelector(":scope > [data-message-id]");
    const index = turn === null ? -1 : turnsOf(viewport).indexOf(turn);
    return index === -1
      ? new DOMRect(0, 0, 0, 0)
      : new DOMRect(0, index * TURN_PX - top, 800, TURN_PX);
  });
  const hits = spyOn(document, "elementFromPoint").mockImplementation((_x: number, y: number) => {
    const viewport = document.querySelector('[data-testid="agent-thread"]');
    if (viewport === null || y < 0 || y > VIEW_PX) return null;
    return turnsOf(viewport)[Math.floor((y + top) / TURN_PX)] ?? null;
  });
  return {
    restore: () => {
      rects.mockRestore();
      hits.mockRestore();
      Object.defineProperties(Element.prototype, { scrollHeight, scrollTop });
      Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
    },
    turnTop: (key) => {
      const viewport = screen.getByTestId("agent-thread");
      const turn = turnsOf(viewport).find(
        (element) => element.getAttribute("data-message-id") === key
      );
      if (turn === undefined) throw new Error(`no element stands for the turn ${key}`);
      return turn.getBoundingClientRect().top;
    },
  };
}

/** `count` settled turns from `from` on, a person's and the session's in turn, keyed `t<n>`. */
function turns(count: number, from = 0): AgentStreamFrame[] {
  return Array.from({ length: count }, (_, offset) => {
    const index = from + offset;
    return {
      kind: "message",
      message: {
        at: 1_000 + index,
        id: `t${index}`,
        parts: [{ text: `Turn ${index}.`, type: "text" }],
        role: index % 2 === 0 ? "user" : "assistant",
        streaming: false,
      },
      seq: index + 1,
      v: 1,
    } satisfies AgentStreamFrame;
  });
}

/** The turns the thread draws whole, by key, and every element that stands for a turn. */
function drawnTurns(): { drawn: string[]; all: string[] } {
  const thread = screen.getByTestId("agent-thread");
  const keyOf = (element: Element) => element.getAttribute("data-message-id") ?? "";
  return {
    all: [...thread.querySelectorAll("[data-message-id]")].map(keyOf),
    drawn: [
      ...thread.querySelectorAll(
        '[data-testid="agent-message-user"], [data-testid="agent-message-assistant"]'
      ),
    ].map(keyOf),
  };
}

test("a thread is drawn whole as it opens and at one replay of turns after a page of history, and past that draws the turns around the reader, every turn keeping its element", async () => {
  const geometry = layOutThread();
  try {
    const opening = threadOf(turns(201));
    const view = render(<Harness messages={opening} />);
    await waitFor(() => expect(drawnTurns().drawn).toHaveLength(201));

    view.rerender(<Harness earlierPages={1} historyPages={1} messages={threadOf(turns(200))} />);
    await waitFor(() => expect(drawnTurns().all).toHaveLength(200));
    expect(drawnTurns().drawn).toHaveLength(200);

    // A line's own reads add pages but no press of "Load earlier turns": the thread stays whole.
    view.rerender(<Harness earlierPages={0} historyPages={3} messages={opening} />);
    await waitFor(() => expect(drawnTurns().all).toHaveLength(201));
    expect(drawnTurns().drawn).toHaveLength(201);

    view.rerender(<Harness earlierPages={1} historyPages={4} messages={opening} />);
    await waitFor(() => expect(drawnTurns().drawn.length).toBeLessThan(201));
    const { all, drawn } = drawnTurns();
    expect(all).toEqual(opening.map((message) => message.id));
    expect(drawn).toContain("t200");
    expect(drawn).not.toContain("t150");
  } finally {
    cleanup();
    geometry.restore();
  }
});

test("a windowed thread keeps the reader's turn drawn and where the reader had it as a page of earlier turns comes in", async () => {
  const geometry = layOutThread();
  const places: (LivePlace | null)[] = [];
  const onPlace = (place: LivePlace | null) => {
    places.push(place);
  };
  const place: LivePlace = { id: "t150", top: 0 };
  try {
    const view = render(
      <Harness
        earlierPages={1}
        historyPages={1}
        initialPlace={place}
        messages={threadOf(turns(250, 50))}
        onPlace={onPlace}
      />
    );
    await waitFor(() => expect(drawnTurns().all).toHaveLength(250));
    expect(drawnTurns().drawn).toContain("t150");
    expect(drawnTurns().drawn).not.toContain("t250");

    view.rerender(
      <Harness
        earlierPages={2}
        historyPages={2}
        initialPlace={place}
        messages={threadOf(turns(300))}
        onPlace={onPlace}
      />
    );
    await waitFor(() => expect(drawnTurns().all).toHaveLength(300));
    await waitFor(() => expect(geometry.turnTop("t150")).toBe(place.top));
    expect(drawnTurns().drawn).toContain("t150");
    expect(places).not.toContain(null);
  } finally {
    cleanup();
    geometry.restore();
  }
});

// The virtualizer reads its box only once it has mounted: a first render that drew no turn would
// hold the reader's turn as an empty element for a commit, which the follow hook can settle on.
test("the first render of a windowed thread draws the turn the reader is on, never an empty element in its place", async () => {
  const geometry = layOutThread();
  // Every turn ever held as an empty element. The virtualizer's first read of its box renders
  // again before the observer runs, so an element that second commit replaced is only among the
  // removed nodes.
  const held: string[] = [];
  const note = (records: MutationRecord[]) => {
    for (const record of records) {
      for (const node of [...record.addedNodes, ...record.removedNodes]) {
        if (!(node instanceof Element)) continue;
        for (const turn of [node, ...node.querySelectorAll("[data-message-id]")]) {
          if (turn.matches("[data-message-id]") && turn.childElementCount === 0) {
            held.push(turn.getAttribute("data-message-id") ?? "");
          }
        }
      }
    }
  };
  const watch = new MutationObserver(note);
  watch.observe(document.body, { childList: true, subtree: true });
  try {
    render(
      <Harness
        earlierPages={1}
        historyPages={1}
        initialPlace={{ id: "t150", top: 0 }}
        messages={threadOf(turns(250, 50))}
      />
    );
    await waitFor(() => expect(drawnTurns().all).toHaveLength(250));
    note(watch.takeRecords());
    expect(drawnTurns().drawn).toContain("t150");
    expect(held).toContain("t250");
    expect(held).not.toContain("t150");
  } finally {
    watch.disconnect();
    cleanup();
    geometry.restore();
  }
});
