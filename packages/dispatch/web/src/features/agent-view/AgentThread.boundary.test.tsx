import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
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
  AgentStreamPlan,
  AgentStreamSubagent,
  AgentStreamToolResult,
  AgentStreamTurnFrame,
} from "@legion/contracts";
import { AGENT_STREAM_LIMITS } from "@legion/contracts/agent-stream";
import { AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES } from "@legion/contracts/agent-stream-tools";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ComponentProps, type ReactNode, StrictMode, useMemo, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { SIZE_CSS, sizeUnder } from "../../__tests__/control-size";
import { nextFrame } from "../../__tests__/frames";
import {
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { answerRegistry } from "../../__tests__/registry-states";
import { plannerAgent } from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import { FIRST_CARDS } from "../../lib/near-cards";
import { textMutedOnCanvas } from "../../theme/classes";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import * as readersPlace from "../doc/readers-place";
import { theReaderIsScrolling } from "../doc/readers-scroll";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import * as heldText from "../refs/held-text";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { markdownWorkerThreshold } from "../refs/markdown-worker-threshold";
import {
  type InstalledParseWorker,
  installFakeParseWorker,
  restoreParseWorker,
} from "../refs/parse-worker-fixture";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { AgentThread } from "./AgentThread";
import {
  type AgentStreamSubagentsFrame,
  applyFrames,
  type CallChild,
  EMPTY_CONVERSATION,
  mergeReplay,
  toThreadMessages,
} from "./conversation";
import { DISPATCH_MESSAGE_PART, type KeyedMessage, turnKey } from "./dispatch-marks";
import { turnsDrawn } from "./full-turns";
import { HELD_BOX } from "./held-layout";
import type { LivePlace } from "./live-views";
import { SHELL_OUTPUT_PART, type ShellOutputData } from "./parts/shell-output";
import { TOOL_TEXT_NAMES } from "./parts/tool-fallback";
import * as liveFollow from "./use-live-follow";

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

/** The session's `subagents` frame of `subagents`. */
function framed(subagents: readonly AgentStreamSubagent[]): AgentStreamSubagentsFrame {
  return { kind: "subagents", seq: 1, subagents, v: 1 };
}

/** The store's converter, one function, as the page's is (`AgentRuntimeThread`'s `keepMessage`):
 *  assistant-ui converts every message again whenever it is handed a different one. */
function keepMessage(message: ThreadMessageLike): ThreadMessageLike {
  return message;
}

function Harness({
  front = true,
  initialPlace = null,
  messages,
  pills = true,
  storedPending = false,
  wide = false,
  ...thread
}: { messages: KeyedMessage[] } & Partial<
  Pick<
    ThreadProps,
    | "announceAs"
    | "earlierTurns"
    | "front"
    | "gapControls"
    | "historyPages"
    | "initialPlace"
    | "onPlace"
    | "pills"
    | "plan"
    | "storedPending"
    | "subagents"
    | "turn"
    | "wide"
  >
>): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: keepMessage,
    isRunning: false,
    messages,
    onNew: async () => undefined,
  });
  // The page above the thread holds the subagents whose own pages are open (`AgentConversationPage`).
  const [opened, setOpened] = useState<readonly CallChild[]>([]);
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AgentThread
        commands={undefined}
        composer={runtime.thread.composer}
        contentIds={messages.map((message) => turnKey(message.metadata?.custom ?? {}, message.id))}
        empty="Nothing yet."
        front={front}
        held={false}
        initialPlace={initialPlace}
        messages={messages}
        modes={["steer"]}
        notice={undefined}
        onOpenSubagents={setOpened}
        onPickMode={() => {}}
        onPlace={() => {}}
        openedSubagents={opened}
        ownSendCount={0}
        pills={pills}
        placeholder="Message the session…"
        replayCount={0}
        resetKey={SESSION}
        sends={NO_SESSION_SENDS}
        sessionId={SESSION}
        sessionName="Planner"
        storedPending={storedPending}
        wide={wide}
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

/** The call's fold: the press of its header, the Row's fold mark. */
function foldOf(toolCallId: string): HTMLElement {
  const fold = headerOf(toolCallId).querySelector<HTMLElement>('[data-row-part="mark"] button');
  if (fold === null) throw new Error(`the call ${toolCallId} draws no fold`);
  return fold;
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
    await user.click(foldOf("call-1"));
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

test("a tool call's fold names the content it opens", async () => {
  const user = userEvent.setup();
  render(<Harness messages={withArguments('{"path":"notes.md"}')} />);
  const fold = foldOf("call-1");
  expect(fold).toHaveAttribute("aria-expanded", "false");
  expect(fold).not.toHaveAttribute("aria-controls");
  await user.click(fold);
  expect(fold).toHaveAttribute("aria-expanded", "true");
  const content = document.getElementById(fold.getAttribute("aria-controls") ?? "");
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
    await user.click(foldOf("call-1"));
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
 *  data part `toThreadMessages` reads the event's frame into, a notice unless `kind` says. */
function eventTurn(
  id: string,
  body: string,
  kind: "delivered" | "notice" = "notice",
  subagentIds?: readonly string[]
): KeyedMessage {
  return {
    content: [
      {
        data: {
          body,
          code: false,
          kind,
          source: kind === "notice" ? "Oh My Pi hook:" : "From Planner",
          ...(subagentIds === undefined ? {} : { subagentIds }),
        },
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
  render(<Harness messages={[eventTurn("u20", "The card's words.", "delivered"), typed]} />);
  const row = screen.getByTestId("agent-message-event");
  expect(row).toHaveAttribute("data-message-id", "u20");
  expect(within(row).getByTestId("agent-event-source").textContent).toBe("From Planner");
  expect(within(row).getByTestId("agent-event-body").textContent).toBe("The card's words.");
  expect(within(screen.getByTestId("agent-thread")).queryAllByRole("heading")).toEqual([]);
  expect(screen.getByTestId("agent-message-user")).toHaveAttribute(
    "data-message-id",
    "e:omp:typed"
  );
});

test("a long delivered message folds behind the shared fold control, which names the body it controls", async () => {
  const user = userEvent.setup();
  const body = ["One", "Two", "Three", "Four", "Five", "Six", "Seven"].join("\n");
  render(<Harness messages={[eventTurn("e:omp:long", body, "delivered")]} />);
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

// A runtime notice is one muted line: what sent it and the first line of its words, cut to the
// line, its exact words one press away, whatever their length.
test("a runtime notice is one muted line naming its sender, with its exact words one press away", async () => {
  const user = userEvent.setup();
  const body =
    "<task-notification>\n<task-id>a1</task-id>\nThe child finished.\n</task-notification>";
  render(<Harness messages={[eventTurn("e:omp:notice", body)]} />);
  const row = screen.getByTestId("agent-message-event");
  expect(row).toHaveAttribute("data-event-kind", "notice");
  expect(within(row).getByTestId("agent-event-source").textContent).toBe("Oh My Pi hook:");
  expect(row.textContent).toBe("Oh My Pi hook:<task-notification>Show notice");
  expect(within(row).queryByTestId("agent-event-body")).toBeNull();
  const toggle = within(row).getByRole("button", { name: "Show notice" });
  expect(toggle).toHaveAttribute("data-testid", "agent-event-toggle");
  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(within(row).getByTestId("agent-event-body").textContent).toBe(body);
  expect(toggle).toHaveAttribute("aria-controls", within(row).getByTestId("agent-event-body").id);
});

test("an event frame as the wire still sends it, a version-1 user message of text parts, draws as an event row", async () => {
  const user = userEvent.setup();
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
  await user.click(within(row).getByRole("button", { name: "Show notice" }));
  expect(within(row).getByTestId("agent-event-body").textContent).toBe("Formatted 2 files.");
});

/** A row of the thread as a reader meets it: an event by how it draws, its sender line and its
 *  body; any other row by whose turn it is (`assistant`, `user` or `other`) and its words. */
type RowRead =
  | { readonly kind: string | undefined; readonly source: string; readonly body: string }
  | { readonly turn: string; readonly words: string };

/** Each row `frames` draw, in order, as a live view gets them, then as the replay of a reload
 *  gets them, each notice opened to its words. */
async function liveAndReplayed(frames: readonly unknown[]): Promise<RowRead[][]> {
  const user = userEvent.setup();
  const read: RowRead[][] = [];
  for (const merge of [applyFrames, mergeReplay]) {
    const view = render(<Harness messages={toThreadMessages(merge(EMPTY_CONVERSATION, frames))} />);
    for (const toggle of screen.queryAllByRole("button", { name: "Show notice" })) {
      await user.click(toggle);
    }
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
    read.push(rows);
  }
  return read;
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
  test(`${reply.runtime}'s failed reply keeps its words and calls and draws its error after them under the runtime's name, live and after a reload, and an interrupted reply draws no error`, async () => {
    const [live, replayed] = await liveAndReplayed(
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
function reasoningTurn(
  running: boolean,
  answer?: string,
  words = "Weighing **both** paths."
): KeyedMessage {
  return {
    content: [
      { text: words, type: "reasoning" },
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

test("reasoning that streamed is labelled with how long it thought, from the frame that first drew it streaming to the one that ended it, while the answer still streams", async () => {
  const start = Date.parse("2026-12-16T10:00:00Z");
  setSystemTime(new Date(start));
  try {
    const view = render(<Harness messages={[reasoningTurn(true)]} />);
    const toggle = within(screen.getByTestId("agent-reasoning")).getByTestId(
      "agent-reasoning-toggle"
    );
    expect(toggle.textContent).toBe("Thinking…");

    setSystemTime(new Date(start + 12_000));
    view.rerender(<Harness messages={[reasoningTurn(true, "Take the left")]} />);
    expect(toggle.textContent).toBe("Thought for 12 s");

    setSystemTime(new Date(start + 15_000));
    view.rerender(<Harness messages={[reasoningTurn(false, "Take the left path.")]} />);
    expect(toggle.textContent).toBe("Thought for 12 s");
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    setSystemTime();
  }
});

/** Turns enough after a reasoning turn that it is not among the newest screenful. */
function laterTurns(): KeyedMessage[] {
  return Array.from(
    { length: FIRST_CARDS },
    (_, index): KeyedMessage => ({
      content: [{ text: `Later turn ${index}.`, type: "text" }],
      createdAt: new Date(50 + index),
      id: `u${50 + index}`,
      role: "user",
    })
  );
}

/** The reasoning turn's element, its held form or its full one, once the view watches whether
 *  it is near the reader. */
async function watchedTurn(viewport: IntersectionControl): Promise<Element> {
  const turn = () => {
    const element = screen.getByTestId("agent-thread").querySelector('[data-message-id="a40"]');
    if (element === null) throw new Error("the thread draws no reasoning turn");
    return element;
  };
  await waitFor(() => expect(viewport.observed()).toContain(turn()));
  return turn();
}

/** Brings the reasoning turn `turn` near the reader, and answers the element of its full form
 *  once the view watches it. */
async function broughtNear(viewport: IntersectionControl, turn: Element): Promise<Element> {
  act(() => viewport.show(turn));
  return watchedTurn(viewport);
}

test("reasoning far above the newest screenful keeps its own text until its turn comes near the reader, while the answer beside it formats at once", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(
      <Harness messages={[reasoningTurn(false, "Take the **left** path."), ...laterTurns()]} />
    );
    // The turn comes near and goes far again, so its reasoning part is drawn and held.
    const turn = await broughtNear(viewport, await watchedTurn(viewport));
    act(() => viewport.hide(turn));
    const body = screen
      .getByTestId("agent-reasoning")
      .querySelector<HTMLElement>(".dispatch-markdown");
    if (body === null) throw new Error("the reasoning draws no words");
    expect(body).toHaveAttribute("data-markdown-held", "true");
    expect(body).toHaveAttribute("data-markdown-pending", "true");
    expect(body.textContent).toBe("Weighing both paths.");
    expect(await screen.findByText("left", { selector: "strong" })).toBeInTheDocument();

    act(() => viewport.show(turn));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    const reasoning = screen.getByTestId("agent-reasoning");
    expect(reasoning.querySelector("[data-markdown-held], [data-markdown-pending]")).toBeNull();
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("reasoning whose turn leaves the band around the reader is held again with its whole text, and formats again as its turn comes back", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const turn = await broughtNear(viewport, await watchedTurn(viewport));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    act(() => viewport.hide(turn));
    const held = screen
      .getByTestId("agent-reasoning")
      .querySelector<HTMLElement>("[data-markdown-held]");
    expect(held?.textContent).toBe("Weighing both paths.");

    act(() => viewport.show(turn));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("the follow hook writes its scroll floor on the thread's spacer, whose height reads it", () => {
  const view = render(<Harness messages={[reasoningTurn(false)]} />);
  try {
    const viewport = screen.getByTestId("agent-thread");
    let top = 0;
    Object.defineProperties(viewport, {
      clientHeight: { configurable: true, get: () => 500 },
      scrollHeight: { configurable: true, get: () => 2_000 },
      scrollTop: {
        configurable: true,
        get: () => top,
        set: (value: number) => {
          top = value;
        },
      },
    });
    // A turn that arrives while the reader follows the live end moves them to it, and the floor
    // keeps that range until the hook reconciles the end.
    view.rerender(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const floored = [...viewport.children].filter(
      (child) =>
        child instanceof HTMLElement &&
        child.style.getPropertyValue(liveFollow.LIVE_SCROLL_FLOOR) !== ""
    );
    expect(floored).toHaveLength(1);
    expect(floored[0]?.className).toContain(`var(${liveFollow.LIVE_SCROLL_FLOOR})`);
  } finally {
    view.unmount();
  }
});

test("the thread gives its turns the nearness it watches: a turn far above the newest screenful draws its held form, its reasoning held, until the screen reports it near", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const turn = await watchedTurn(viewport);
    expect(turn).toHaveAttribute("data-turn-held", "");
    expect(reasoningHeld()).toBe(true);

    const full = await broughtNear(viewport, turn);
    expect(full).not.toHaveAttribute("data-turn-held");
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    expect(reasoningHeld()).toBe(false);
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a folded part stays folded as its turn leaves the band around the reader and comes back", async () => {
  const viewport = installIntersectionObserver();
  const user = userEvent.setup();
  try {
    render(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const turn = await broughtNear(viewport, await watchedTurn(viewport));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    const toggle = within(screen.getByTestId("agent-reasoning")).getByTestId(
      "agent-reasoning-toggle"
    );
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");

    act(() => viewport.hide(turn));
    act(() => viewport.show(turn));
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(reasoningWords()).toBeNull();
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a part still being written is formatted from its first draw and stays so as its turn leaves the band around the reader", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(<Harness messages={[reasoningTurn(true), ...laterTurns()]} />);
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    const turn = await watchedTurn(viewport);

    act(() => viewport.hide(turn));
    expect(screen.getByTestId("agent-reasoning").querySelector("[data-markdown-held]")).toBeNull();
    expect(reasoningWords()).toBe("Weighing both paths.");
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a newest part is formatted from its first draw, before the reader is placed, and is held once the reader is placed and its turn leaves the band", async () => {
  const viewport = installIntersectionObserver();
  const drawsHeld = heldBlockDrawn();
  try {
    render(<Harness messages={[reasoningTurn(false)]} />);
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    const turn = await watchedTurn(viewport);
    expect(drawsHeld.seen()).toBe(false);

    act(() => viewport.hide(turn));
    const held = screen
      .getByTestId("agent-reasoning")
      .querySelector<HTMLElement>("[data-markdown-held]");
    expect(held?.textContent).toBe("Weighing both paths.");
  } finally {
    drawsHeld.stop();
    cleanup();
    viewport.restore();
  }
});

test("a newest part the band let go stays held when the reader folds and opens it, until the screen reports its turn near", async () => {
  const viewport = installIntersectionObserver();
  const user = userEvent.setup();
  try {
    render(<Harness messages={[reasoningTurn(false)]} />);
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    const turn = await watchedTurn(viewport);
    act(() => viewport.hide(turn));
    expect(reasoningHeld()).toBe(true);

    const toggle = within(screen.getByTestId("agent-reasoning")).getByTestId(
      "agent-reasoning-toggle"
    );
    await user.click(toggle);
    await user.click(toggle);
    expect(reasoningHeld()).toBe(true);

    act(() => viewport.show(turn));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a view kept behind the one in front counts no turn near the reader, so its far parts stay held until it is in front", async () => {
  const viewport = installIntersectionObserver();
  try {
    const view = render(
      <Harness front={false} messages={[reasoningTurn(false), ...laterTurns()]} />
    );
    const turn = screen.getByTestId("agent-thread").querySelector('[data-message-id="a40"]');
    if (turn === null) throw new Error("the thread draws no reasoning turn");
    expect(reasoningHeld()).toBe(true);
    act(() => viewport.show(turn));
    expect(reasoningHeld()).toBe(true);

    view.rerender(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    await watchedTurn(viewport);
    act(() => viewport.show(turn));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a view sent behind the one in front after the reader was placed counts no turn near the reader until it is in front again", async () => {
  const viewport = installIntersectionObserver();
  try {
    const view = render(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const turn = await watchedTurn(viewport);
    expect(reasoningHeld()).toBe(true);
    view.rerender(<Harness front={false} messages={[reasoningTurn(false), ...laterTurns()]} />);
    act(() => viewport.show(turn));
    expect(reasoningHeld()).toBe(true);

    view.rerender(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    await watchedTurn(viewport);
    act(() => viewport.show(turn));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a view that wakes at a stored place counts no turn near the reader until it has placed the reader there", async () => {
  const viewport = installIntersectionObserver();
  const place: LivePlace = { dispatchTurn: "dispatch:m9", id: "send:k9", top: 0 };
  try {
    const view = render(
      <Harness
        initialPlace={place}
        messages={[reasoningTurn(false), ...laterTurns()]}
        storedPending={true}
      />
    );
    const turn = screen.getByTestId("agent-thread").querySelector('[data-message-id="a40"]');
    if (turn === null) throw new Error("the thread draws no reasoning turn");
    expect(reasoningHeld()).toBe(true);
    act(() => viewport.show(turn));
    expect(reasoningHeld()).toBe(true);

    view.rerender(
      <Harness
        initialPlace={place}
        messages={[reasoningTurn(false), ...laterTurns()]}
        storedPending={false}
      />
    );
    await watchedTurn(viewport);
    act(() => viewport.show(turn));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a held part whose turn comes within two screens of the thread's scroller, still off its screen, formats before the reader scrolls it on screen", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const turn = await watchedTurn(viewport);
    expect(reasoningHeld()).toBe(true);
    act(() => viewport.away(turn, 1.5, screen.getByTestId("agent-thread")));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a part whose turn the reader leaves three screens behind stays formatted, and is held again only once its turn is past the band four screens out", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const held = await watchedTurn(viewport);
    const scroller = screen.getByTestId("agent-thread");
    act(() => viewport.away(held, 1, scroller));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    const turn = await watchedTurn(viewport);

    act(() => viewport.away(turn, 3, scroller));
    expect(reasoningHeld()).toBe(false);
    act(() => viewport.away(turn, 5, scroller));
    expect(reasoningHeld()).toBe(true);
    // Back inside the band but not near, a part the band let go stays held.
    act(() => viewport.away(turn, 3, scroller));
    expect(reasoningHeld()).toBe(true);
    act(() => viewport.away(turn, 1, scroller));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a turn drawn with no reasoning, then given a part among the newest while far from the reader, is held once the band lets it go", async () => {
  const viewport = installIntersectionObserver();
  const answered: KeyedMessage = {
    ...reasoningTurn(false, "Take the left path."),
    content: [{ text: "Take the left path.", type: "text" }],
  };
  try {
    const view = render(<Harness messages={[answered]} />);
    const turn = await screen
      .findByText("Take the left path.")
      .then((text) => text.closest('[data-message-id="a40"]'));
    if (turn === null) throw new Error("the answer is in no turn");
    await waitFor(() => expect(viewport.observed()).toContain(turn));

    // The turn's reasoning arrives after it was drawn, as the newest turn's does.
    view.rerender(<Harness messages={[reasoningTurn(false, "Take the left path.")]} />);
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    act(() => viewport.hide(turn));
    expect(reasoningHeld()).toBe(true);
  } finally {
    cleanup();
    viewport.restore();
  }
});

/** Whether the page draws a held block from now until `stop`: an added element that is one, or
 *  an element that becomes one. */
function heldBlockDrawn(): { seen: () => boolean; stop: () => void } {
  let seen = false;
  const isHeld = (node: Node) =>
    node instanceof Element &&
    (node.hasAttribute("data-markdown-held") ||
      node.querySelector("[data-markdown-held]") !== null);
  const read = (records: MutationRecord[]) => {
    for (const record of records) {
      const nodes = record.type === "attributes" ? [record.target] : [...record.addedNodes];
      if (nodes.some(isHeld)) seen = true;
    }
  };
  const observer = new MutationObserver(read);
  observer.observe(document.body, {
    attributeFilter: ["data-markdown-held"],
    childList: true,
    subtree: true,
  });
  return {
    seen: () => {
      read(observer.takeRecords());
      return seen;
    },
    stop: () => observer.disconnect(),
  };
}

/** Whether the reasoning turn holds its reasoning in a held block: its part's, or its held
 *  form's. */
function reasoningHeld(): boolean {
  return (
    screen
      .getByTestId("agent-thread")
      .querySelector('[data-message-id="a40"] [data-markdown-held]') !== null
  );
}

test("a held part whose turn comes near takes the view's own hold on the reader's line across its body's formatted paint, so the body keeps no place of its own", async () => {
  const viewport = installIntersectionObserver();
  const worker = installFakeParseWorker();
  const keeper = spyOn(readersPlace, "keepTheReadersPlace");
  // Long enough for the parse worker, so the body paints after the commit that swaps it in.
  const words = `Weighing **both** paths.\n${"- a step of the reasoning\n".repeat(Math.ceil(markdownWorkerThreshold / 26) + 20)}`;
  try {
    render(
      <Harness messages={[reasoningTurn(false, "Take the left path.", words), ...laterTurns()]} />
    );
    const turn = await watchedTurn(viewport);
    expect(reasoningHeld()).toBe(true);

    act(() => viewport.show(turn));
    await act(() => worker.waitForRequests(1));
    await act(() => worker.answer(0));
    await waitFor(() =>
      expect(
        screen.getByTestId("agent-reasoning").querySelector("[data-markdown-pending]")
      ).toBeNull()
    );
    expect(keeper).not.toHaveBeenCalled();
  } finally {
    keeper.mockRestore();
    restoreParseWorker();
    cleanup();
    viewport.restore();
  }
});

test("a part whose body holds the keyboard's focus is held again only once the focus leaves it", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(
      <Harness
        messages={[
          reasoningTurn(false, undefined, "Read [the notes](https://example.com/notes) first."),
          ...laterTurns(),
        ]}
      />
    );
    const turn = await broughtNear(viewport, await watchedTurn(viewport));
    const link = await within(screen.getByTestId("agent-reasoning")).findByRole("link", {
      name: "the notes",
    });
    act(() => link.focus());

    act(() => viewport.hide(turn));
    expect(reasoningHeld()).toBe(false);
    expect(link).toHaveFocus();

    act(() => link.blur());
    await waitFor(() => expect(reasoningHeld()).toBe(true));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a part whose body holds one end of a selection that runs on into the answer is not held while it does", async () => {
  const viewport = installIntersectionObserver();
  const selection = document.getSelection();
  if (selection === null) throw new Error("the document has no selection");
  try {
    render(<Harness messages={[reasoningTurn(false, "Take the left path."), ...laterTurns()]} />);
    const turn = await broughtNear(viewport, await watchedTurn(viewport));
    const both = await within(screen.getByTestId("agent-reasoning")).findByText("both", {
      selector: "strong",
    });
    const answer = await screen.findByText("Take the left path.");
    const range = document.createRange();
    range.setStart(both.firstChild ?? both, 0);
    range.setEnd(answer.firstChild ?? answer, 4);
    selection.removeAllRanges();
    selection.addRange(range);

    act(() => viewport.hide(turn));
    expect(reasoningHeld()).toBe(false);
  } finally {
    selection.removeAllRanges();
    cleanup();
    viewport.restore();
  }
});

test("a part whose body holds an end of the document's selection is held again only once the selection leaves it", async () => {
  const viewport = installIntersectionObserver();
  const selection = document.getSelection();
  if (selection === null) throw new Error("the document has no selection");
  try {
    render(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const turn = await broughtNear(viewport, await watchedTurn(viewport));
    const both = await within(screen.getByTestId("agent-reasoning")).findByText("both", {
      selector: "strong",
    });
    const range = document.createRange();
    range.selectNodeContents(both);
    selection.removeAllRanges();
    selection.addRange(range);

    act(() => viewport.hide(turn));
    expect(reasoningHeld()).toBe(false);
    expect(selection.toString()).toBe("both");

    act(() => {
      selection.removeAllRanges();
      document.dispatchEvent(new Event("selectionchange"));
    });
    await waitFor(() => expect(reasoningHeld()).toBe(true));
  } finally {
    selection.removeAllRanges();
    cleanup();
    viewport.restore();
  }
});

/** A reply of every kind of part, as the session wrote it: its model, its reasoning, an answer
 *  in Markdown and a call with its title. */
function richTurn(): KeyedMessage[] {
  return threadOf([
    {
      kind: "message",
      message: {
        at: 40,
        id: "a40",
        model: "anthropic/claude-sonnet-4-6",
        parts: [
          { text: "Weighing **both** paths.", type: "reasoning" },
          {
            text: "## Why notes/ is skipped\n\n- `walk()` reads **each** entry\n- links are [skipped](https://example.com/walk)",
            type: "text",
          },
          callPart("run", { kind: "execute", status: "completed", title: "bun test walk.test.ts" }),
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 1,
      v: 1,
    },
  ]);
}

test("a turn far above the newest screenful draws its held form: every word as plain text in its turn's frame, its reasoning without its Markdown marks muted beside a bar and its call one muted line cut to the line, with no Markdown and no control", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(<Harness messages={[...richTurn(), ...laterTurns()]} />);
    const turn = await watchedTurn(viewport);
    expect(turn).toHaveAttribute("data-turn-held", "");
    expect(turn).toHaveAttribute("data-agent-turn", "assistant");
    expect(turn).toHaveAttribute("data-testid", "agent-message-assistant");
    expect(turn).toHaveClass("mt-4", "text-sm");
    const answer = "Why notes/ is skipped\n\nwalk() reads each entry\nlinks are skipped";
    expect(turn.textContent).toBe(
      `anthropic/claude-sonnet-4-6ReasoningWeighing both paths.${answer}Run · bun test walk.test.ts`
    );
    expect(
      [...turn.querySelectorAll("[data-markdown-pending]")].map((block) => block.textContent)
    ).toEqual(["Weighing both paths.", answer]);
    const reasoning = turn.querySelector("[data-markdown-held]");
    expect(reasoning?.textContent).toBe("Weighing both paths.");
    expect(reasoning).toHaveClass("border-l-2");
    expect(reasoning?.parentElement).toHaveClass(textMutedOnCanvas);
    const call = [...turn.querySelectorAll("p")].find((line) =>
      line.textContent?.startsWith("Run")
    );
    expect(call).toHaveClass("truncate", textMutedOnCanvas);
    expect(turn.querySelector("strong, code, ul, h2, a, button, .dispatch-markdown")).toBeNull();
    expect(within(turn as HTMLElement).queryAllByRole("button")).toEqual([]);
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a held turn is as tall as its words are estimated to take until they are laid out, more for more words, its words laid out only as it nears the screen and none of them cut off", async () => {
  const viewport = installIntersectionObserver();
  const answered = (id: string, lines: number): KeyedMessage => ({
    content: [{ text: Array.from({ length: lines }, () => "A line.").join("\n"), type: "text" }],
    createdAt: new Date(10),
    id,
    role: "assistant",
    status: { reason: "stop", type: "complete" },
  });
  try {
    render(<Harness messages={[answered("a1", 2), answered("a2", 12), ...laterTurns()]} />);
    const thread = screen.getByTestId("agent-thread");
    const held = (id: string) => {
      const turn = thread.querySelector<HTMLElement>(`[data-message-id="${id}"][data-turn-held]`);
      if (turn === null) throw new Error(`the turn ${id} is not held`);
      return turn;
    };
    await waitFor(() => expect(viewport.observed()).toContain(held("a1")));
    for (const id of ["a1", "a2"]) {
      expect(held(id)).toHaveClass("[content-visibility:auto]");
      expect(held(id).style.overflow).toBe("");
      expect(held(id).style.height).toBe("");
    }
    const estimate = (id: string) =>
      Number.parseFloat(held(id).style.containIntrinsicBlockSize.replace(/^auto /, ""));
    expect(estimate("a2")).toBeGreaterThan(estimate("a1"));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a held turn's estimate counts the words it draws, not the Markdown marks around them, for a stored message and a reasoning part", async () => {
  const viewport = installIntersectionObserver();
  const link = `[the docs](https://example.com/${"a".repeat(400)})`;
  const stored = (id: string, body: string): KeyedMessage => ({
    content: [{ data: { body }, name: DISPATCH_MESSAGE_PART, type: "data" }],
    createdAt: new Date(10),
    id,
    role: "user",
  });
  const reasoned = (id: string, text: string): KeyedMessage => ({
    content: [{ text, type: "reasoning" }],
    createdAt: new Date(10),
    id,
    role: "assistant",
    status: { reason: "stop", type: "complete" },
  });
  try {
    render(
      <Harness
        messages={[
          stored("u10", link),
          stored("u11", "the docs"),
          reasoned("a12", link),
          reasoned("a13", "the docs"),
          ...laterTurns(),
        ]}
      />
    );
    const thread = screen.getByTestId("agent-thread");
    const estimate = (id: string) => {
      const turn = thread.querySelector<HTMLElement>(`[data-message-id="${id}"][data-turn-held]`);
      if (turn === null) throw new Error(`the turn ${id} is not held`);
      return turn.style.containIntrinsicBlockSize.replace(/^auto /, "");
    };
    await waitFor(() => expect(estimate("u10")).not.toBe(""));
    expect(estimate("u10")).toBe(estimate("u11"));
    expect(estimate("a12")).toBe(estimate("a13"));
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a person's message and a delivered card far above the newest screenful draw their held forms: the bubble and the card, the sender line and the words the full form shows as plain text", async () => {
  const viewport = installIntersectionObserver();
  const body = ["One", "Two", "Three", "Four", "Five", "Six", "Seven"].join("\n");
  const person: KeyedMessage = {
    content: [{ text: "Count the **files**.", type: "text" }],
    createdAt: new Date(10),
    id: "u10",
    role: "user",
  };
  try {
    render(<Harness messages={[person, eventTurn("e20", body, "delivered"), ...laterTurns()]} />);
    const thread = screen.getByTestId("agent-thread");
    const own = thread.querySelector('[data-message-id="u10"]');
    if (own === null) throw new Error("the thread draws no person's message");
    await waitFor(() => expect(viewport.observed()).toContain(own));
    expect(own).toHaveAttribute("data-turn-held", "");
    expect(own).toHaveAttribute("data-agent-turn", "user");
    expect(own).toHaveAttribute("data-testid", "agent-message-user");
    expect(own.firstElementChild).toHaveClass("max-w-[80%]", "rounded-lg", "px-3", "py-2");
    expect(own.textContent).toBe("Count the files.");

    const card = thread.querySelector('[data-message-id="e20"]');
    expect(card).toHaveAttribute("data-turn-held", "");
    expect(card).toHaveAttribute("data-testid", "agent-message-event");
    expect(card).toHaveAttribute("data-event-kind", "delivered");
    expect(card).toHaveClass("mt-4", "rounded-lg", "border");
    expect(card?.textContent).toBe(`From Planner${body.split("\n").slice(0, 6).join("\n")}…`);
    expect(within(card as HTMLElement).queryAllByRole("button")).toEqual([]);
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a person's `!` commands far above the newest screenful draw their held form: each command's line and exit, what it printed without its colour codes, and its notes", async () => {
  const viewport = installIntersectionObserver();
  const shell = (data: ShellOutputData) => ({
    data,
    name: SHELL_OUTPUT_PART,
    type: "data" as const,
  });
  const commands: KeyedMessage = {
    content: [
      shell({
        command: "ls",
        exitCode: 1,
        notes: ["Its output was cut."],
        output: "\u001b[31mred\u001b[0m line\nsecond",
        report: "",
      }),
      shell({ command: "true", exitCode: 0, notes: [], report: "" }),
    ],
    createdAt: new Date(10),
    id: "u10",
    role: "user",
  };
  try {
    render(<Harness messages={[commands, ...laterTurns()]} />);
    const held = screen.getByTestId("agent-thread").querySelector('[data-message-id="u10"]');
    if (held === null) throw new Error("the thread draws no person's message");
    await waitFor(() => expect(viewport.observed()).toContain(held));
    expect(held).toHaveAttribute("data-turn-held", "");
    expect([...held.querySelectorAll("pre")].map((each) => each.textContent)).toEqual([
      "$ ls exit 1\nred line\nsecond\nIts output was cut.",
      "$ true exit 0",
    ]);
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a turn that comes near the reader is drawn in full, and stays full once the band lets it go and when its turn is drawn again from a new element", async () => {
  const viewport = installIntersectionObserver();
  // A turn that takes a stored message over keeps its key and is drawn from a new element.
  const keyed = (id: string): KeyedMessage => ({
    ...reasoningTurn(false, "Take the **left** path."),
    id,
    metadata: { custom: { turn: "a40" } },
  });
  try {
    const view = render(<Harness messages={[keyed("a40"), ...laterTurns()]} />);
    const turn = await broughtNear(viewport, await watchedTurn(viewport));
    expect(turn).not.toHaveAttribute("data-turn-held");
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));

    // The band lets the turn go: its reasoning part is held again, the turn stays full.
    act(() => viewport.hide(turn));
    expect(reasoningHeld()).toBe(true);
    expect(turn.isConnected).toBe(true);
    expect(turn).not.toHaveAttribute("data-turn-held");
    expect(screen.getByText("left", { selector: "strong" })).toBeInTheDocument();

    view.rerender(<Harness messages={[keyed("a40:streamed"), ...laterTurns()]} />);
    const again = await watchedTurn(viewport);
    expect(again).not.toBe(turn);
    expect(again).not.toHaveAttribute("data-turn-held");
    expect(await screen.findByText("left", { selector: "strong" })).toBeInTheDocument();
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a held turn that comes near swaps to its full form under the view's hold on the reader's line, lets the hold go once its bodies have formatted, and none of its bodies keeps a place of its own", async () => {
  const viewport = installIntersectionObserver();
  const worker = installFakeParseWorker();
  const keeper = spyOn(readersPlace, "keepTheReadersPlace");
  const events: string[] = [];
  const follow = recordHolds(events);
  // Long enough for the parse worker, so the answer paints after the commit that swaps it in.
  const answer = `Take the **left** path.\n${"- a step of the answer\n".repeat(Math.ceil(markdownWorkerThreshold / 23) + 20)}`;
  try {
    render(<Harness messages={[reasoningTurn(false, answer), ...laterTurns()]} />);
    const turn = await watchedTurn(viewport);
    expect(turn).toHaveAttribute("data-turn-held", "");

    act(() => viewport.show(turn));
    expect(events).toEqual(["hold (swap)"]);
    const full = await watchedTurn(viewport);
    await act(() => worker.waitForRequests(1));
    expect(full.querySelector("[data-markdown-pending]")).not.toBeNull();

    const painted = new MutationObserver(() => {
      if (!events.includes("painted")) events.push("painted");
    });
    painted.observe(full, { childList: true, subtree: true });
    await act(() => worker.answer(0));
    await waitFor(() => expect(events).toContain("release"));
    painted.disconnect();
    expect(events).toEqual(["hold (swap)", "painted", "release"]);
    expect(full.querySelector("[data-markdown-pending]")).toBeNull();
    expect(keeper).not.toHaveBeenCalled();
  } finally {
    follow.mockRestore();
    keeper.mockRestore();
    restoreParseWorker();
    cleanup();
    viewport.restore();
  }
});

test("a held turn that comes near while the reader's own scroll may still be moving the page keeps its held form until that scroll ends", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const turn = await watchedTurn(viewport);
    window.dispatchEvent(new Event("wheel"));
    expect(theReaderIsScrolling()).toBe(true);

    act(() => viewport.show(turn));
    expect(turn.isConnected).toBe(true);
    expect(turn).toHaveAttribute("data-turn-held", "");

    await waitFor(() => expect(theReaderIsScrolling()).toBe(false));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    cleanup();
    viewport.restore();
  }
});

/** A turn's form as the checks read it: its root's attributes but the held form's own, the class
 *  of the first element in its frame, its markup, whether it stands in a run's box, its words, and
 *  the words it shows outside its controls. */
interface Drawn {
  readonly attributes: Readonly<Record<string, string>>;
  readonly frame: string;
  readonly html: string;
  readonly runBox: boolean;
  readonly shown: readonly string[];
  readonly words: readonly string[];
}

function drawnOf(turn: Element): Drawn {
  const attributes: Record<string, string> = {};
  for (const { name, value } of turn.attributes) {
    // The held form's box, its class and its style, is the held form's alone.
    if (name === "class") attributes[name] = value.replace(` ${HELD_BOX}`, "");
    else if (name !== "data-turn-held" && name !== "style") attributes[name] = value;
  }
  // Each text node's words apart, since two elements' text runs together in `textContent`.
  const words: string[] = [];
  const shown: string[] = [];
  const walk = document.createTreeWalker(turn, NodeFilter.SHOW_TEXT);
  for (let text = walk.nextNode(); text !== null; text = walk.nextNode()) {
    const each = (text.textContent ?? "").split(/[^\p{L}\p{N}]+/u).filter(Boolean);
    words.push(...each);
    // A call's status is no word the held form holds: the approved held form (spec v22's chosen
    // mockup) draws each call as one muted line with no status and no controls.
    if (text.parentElement?.closest('button, .sr-only, [data-slot="tool-fallback-status"]') == null)
      shown.push(...each);
  }
  return {
    attributes,
    frame: turn.firstElementChild?.getAttribute("class") ?? "",
    html: turn.innerHTML,
    runBox: turn.querySelector('[data-slot="tool-group-content"]') !== null,
    shown,
    words,
  };
}

/** The element of the turn `id`, in whichever form the thread draws it. */
function turnById(id: string): Element {
  const element = screen.getByTestId("agent-thread").querySelector(`[data-message-id="${id}"]`);
  if (element === null) throw new Error(`the thread draws no turn ${id}`);
  return element;
}

/** The turn `id` in its held form, far from the reader, and in its full form once it comes near. */
async function bothForms(
  viewport: IntersectionControl,
  id: string
): Promise<{ full: Drawn; held: Drawn }> {
  await waitFor(() => expect(viewport.observed()).toContain(turnById(id)));
  expect(turnById(id)).toHaveAttribute("data-turn-held", "");
  const held = drawnOf(turnById(id));
  act(() => viewport.show(turnById(id)));
  await waitFor(() => expect(turnById(id)).not.toHaveAttribute("data-turn-held"));
  return { full: drawnOf(turnById(id)), held };
}

/** A person's message `id` of `text`, with the marks `custom`. */
function personTurn(id: string, text: string, custom?: Record<string, unknown>): KeyedMessage {
  return {
    content: [{ text, type: "text" }],
    createdAt: new Date(10),
    id,
    ...(custom === undefined ? {} : { metadata: { custom } }),
    role: "user",
  };
}

const SEVEN_LINES = ["One", "Two", "Three", "Four", "Five", "Six", "Seven"].join("\n");

const TURN_KINDS: readonly {
  readonly kind: string;
  readonly id: string;
  readonly messages: () => KeyedMessage[];
  readonly check?: (forms: { full: Drawn; held: Drawn }) => void;
}[] = [
  {
    id: "u10",
    kind: "a person's own message",
    messages: () => [personTurn("u10", "Count **them**.")],
  },
  {
    id: "u10",
    kind: "another's message",
    messages: () => [
      personTurn("u10", "Look.", { author: { actor: { id: "kim", kind: "user" } } }),
    ],
  },
  {
    id: "u10",
    kind: "a Send not yet saved",
    messages: () => [personTurn("u10", "Ship it.", { heldSendRowKey: "row-1" })],
  },
  {
    id: "d10",
    kind: "the session's reply through Dispatch",
    messages: () => [
      {
        content: [
          {
            data: { body: "Shipped.", sender: { reply: true } },
            name: DISPATCH_MESSAGE_PART,
            type: "data",
          },
        ],
        createdAt: new Date(10),
        id: "d10",
        metadata: { custom: { dispatch: true } },
        role: "assistant",
        status: { reason: "stop", type: "complete" },
      },
    ],
  },
  { id: "a40", kind: "a reply with its model, reasoning, answer and call", messages: richTurn },
  {
    id: "e20",
    kind: "a delivered message longer than its preview",
    messages: () => [eventTurn("e20", SEVEN_LINES, "delivered")],
  },
  {
    id: "e20",
    kind: "a notice of two lines",
    messages: () => [eventTurn("e20", "First line.\nSecond line.")],
  },
  {
    id: "e20",
    kind: "a compaction with its summary",
    messages: () => [
      {
        content: [
          {
            data: {
              body: "The summary kept.",
              code: false,
              kind: "compaction",
              source: "Compacted",
            },
            name: "agent-event",
            type: "data",
          },
        ],
        createdAt: new Date(20),
        id: "e20",
        role: "user",
      },
    ],
  },
  {
    check: ({ full, held }) => {
      expect(full.runBox).toBe(true);
      expect(held.runBox).toBe(true);
    },
    id: "e:omp:n1",
    kind: "a notice in a run of subagent starts",
    messages: () =>
      threadOf([
        ...startedOne(1, "a10", 10, "t1", "HappyGopher"),
        ...startedOne(3, "a20", 20, "t2", "MinimumPuffin"),
        noticeFrame(5, "e:omp:n1", 30, ["MinimumPuffin"]),
      ]),
  },
  {
    check: ({ full, held }) => {
      for (const words of [full.words, held.words]) {
        expect(words).toContain("started");
        expect(words).toContain("5");
        expect(words).toContain("more");
      }
    },
    id: "a10",
    kind: "a call that started subagents and left some out",
    messages: () =>
      threadOf([
        turnFrame(1, "a10", 10, [callPart("s1", { kind: "subagent", title: "Fan out" })]),
        resultFrame(2, "s1", "Spawned", {
          view: {
            children: ["c1", "c2", "c3"],
            kind: "subagent",
            omitted: 2,
            started: [
              { id: "c1", state: "running", title: "First" },
              { id: "c2", state: "running", title: "Second" },
              { id: "c3", state: "running", title: "Third" },
            ],
          },
        }),
      ]),
  },
  {
    check: ({ held }) => expect(held.html).toContain("ml-3 pl-6"),
    id: "a10",
    kind: "a wait call that started no subagent",
    messages: () =>
      threadOf([turnFrame(1, "a10", 10, [callPart("w1", { kind: "subagent", title: "wait" })])]),
  },
];

test.each(TURN_KINDS.map((each) => [each.kind, each] as const))(
  "the held form of %s stands in the frame its full form draws, with its classes, test ids and markers, and every word it holds is one its full form shows",
  async (_kind, { check, id, messages }) => {
    const viewport = installIntersectionObserver();
    try {
      render(<Harness messages={[...messages(), ...laterTurns()]} />);
      const forms = await bothForms(viewport, id);
      expect(forms.held.attributes).toEqual(forms.full.attributes);
      expect(forms.held.frame).toBe(forms.full.frame);
      expect(forms.held.words.filter((word) => !forms.full.words.includes(word))).toEqual([]);
      expect(forms.full.shown.filter((word) => !forms.held.words.includes(word))).toEqual([]);
      check?.(forms);
    } finally {
      cleanup();
      viewport.restore();
    }
  }
);

test("the held form of a turn whose call opens a run draws the run's line as its words, with no control", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(<Harness messages={[...threadOf(READS), ...laterTurns()]} />);
    await waitFor(() => expect(turnById("a10")).toHaveAttribute("data-turn-held", ""));
    const turn = turnById("a10") as HTMLElement;
    expect(within(turn).getByTestId("agent-tool-group").textContent).toBe(
      "Read 3 files 1 in progress · 2 completed"
    );
    expect(within(turn).queryAllByRole("button")).toEqual([]);
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a stored message's sender and the person who deleted one are named in the held form by the title the full form draws", async () => {
  const viewport = installIntersectionObserver();
  const registry = answerRegistry([
    plannerAgent({ session_id: "s-other", title: "Renamed planner" }),
  ]);
  const other = { actor: { id: "s-other", kind: "session" } };
  const stored = (id: string, data: Record<string, unknown>): KeyedMessage => ({
    content: [{ data: { body: "Ship it.", ...data }, name: DISPATCH_MESSAGE_PART, type: "data" }],
    createdAt: new Date(10),
    id,
    metadata: { custom: { author: other } },
    role: "user",
  });
  try {
    render(
      <MemoryRouter>
        <Harness
          messages={[
            stored("u10", { sender: other }),
            stored("u11", {
              deleted: { at: "2026-12-20T10:00:00Z", by: other.actor },
              sender: other,
            }),
            ...laterTurns(),
          ]}
        />
      </MemoryRouter>
    );
    for (const id of ["u10", "u11"]) {
      await waitFor(() => expect(viewport.observed()).toContain(turnById(id)));
      expect(turnById(id)).toHaveAttribute("data-turn-held", "");
      await waitFor(() => expect(turnById(id).textContent).toContain("Renamed planner"));
    }
    expect(turnById("u11").textContent).toContain("Deleted by Renamed planner");
    act(() => viewport.show(turnById("u11")));
    await waitFor(() => expect(turnById("u11")).not.toHaveAttribute("data-turn-held"));
    expect(turnById("u11").textContent).toContain("Deleted by Renamed planner");
  } finally {
    registry.listAgents.mockRestore();
    registry.listAgentStates.mockRestore();
    cleanup();
    viewport.restore();
  }
});

test("a held turn draws each reference the page's query cache names by that name, as its full form does: an issue's address in reasoning, in an answer and in a stored message's body", async () => {
  const viewport = installIntersectionObserver();
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  cache.setQueryData(["issue-summary", "CORE-1"], {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Walk the notes",
  });
  const cited = "See dispatch://CORE-1 today.";
  const named = "See CORE-1 today.";
  const answered: KeyedMessage = {
    content: [
      { text: cited, type: "reasoning" },
      { text: cited, type: "text" },
    ],
    createdAt: new Date(10),
    id: "a10",
    role: "assistant",
    status: { reason: "stop", type: "complete" },
  };
  const stored: KeyedMessage = {
    content: [{ data: { body: cited }, name: DISPATCH_MESSAGE_PART, type: "data" }],
    createdAt: new Date(11),
    id: "u11",
    role: "user",
  };
  try {
    render(
      <MemoryRouter>
        <Harness messages={[answered, stored, ...laterTurns()]} />
      </MemoryRouter>,
      {
        wrapper: ({ children }) => (
          <QueryClientProvider client={cache}>{children}</QueryClientProvider>
        ),
      }
    );
    const drawn: [string, string[]][] = [
      ["a10", [named, named]],
      ["u11", [named]],
    ];
    for (const [id, blocks] of drawn) {
      await waitFor(() => expect(viewport.observed()).toContain(turnById(id)));
      expect(turnById(id)).toHaveAttribute("data-turn-held", "");
      expect(
        [...turnById(id).querySelectorAll("[data-markdown-pending]")].map(
          (block) => block.textContent
        )
      ).toEqual(blocks);
    }
  } finally {
    cleanup();
    viewport.restore();
  }
});

test("a held turn draws a reference by its read's new answer once the read answers anew, while it stays held", async () => {
  const viewport = installIntersectionObserver();
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const handbook = (name: string) => ({
    id: "artifact-1",
    kind: "doc",
    latest_version: 2,
    name,
    slug: "oncall-handbook",
  });
  cache.setQueryData(["doc-summary", "DEMO", "oncall-handbook"], handbook("On-call handbook"));
  const cited = "Read dispatch://DEMO/artifact/oncall-handbook first.";
  const answered: KeyedMessage = {
    content: [{ text: cited, type: "text" }],
    createdAt: new Date(10),
    id: "a10",
    role: "assistant",
    status: { reason: "stop", type: "complete" },
  };
  const stored: KeyedMessage = {
    content: [{ data: { body: cited }, name: DISPATCH_MESSAGE_PART, type: "data" }],
    createdAt: new Date(11),
    id: "u11",
    role: "user",
  };
  const blocks = (id: string) =>
    [...turnById(id).querySelectorAll("[data-markdown-pending]")].map((block) => block.textContent);
  try {
    render(
      <MemoryRouter>
        <Harness messages={[answered, stored, ...laterTurns()]} />
      </MemoryRouter>,
      {
        wrapper: ({ children }) => (
          <QueryClientProvider client={cache}>{children}</QueryClientProvider>
        ),
      }
    );
    for (const id of ["a10", "u11"]) {
      await waitFor(() => expect(viewport.observed()).toContain(turnById(id)));
      expect(blocks(id)).toEqual(["Read On-call handbook first."]);
    }
    act(() => {
      cache.setQueryData(["doc-summary", "DEMO", "oncall-handbook"], handbook("Runbook"));
    });
    for (const id of ["a10", "u11"]) {
      expect(turnById(id)).toHaveAttribute("data-turn-held", "");
      expect(blocks(id)).toEqual(["Read Runbook first."]);
    }
  } finally {
    cleanup();
    viewport.restore();
  }
});

for (const { front, title } of [
  {
    front: true,
    title:
      "a held turn's box is laid out ahead of the reader once the thread's column is measured, and left to the browser's skipping again a frame later",
  },
  { front: false, title: "a view kept behind the one in front lays no held turn's box out ahead" },
]) {
  test(title, async () => {
    const viewport = installIntersectionObserver();
    // The column's width, which happy-dom lays out at none.
    const clientWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
    if (clientWidth === undefined) throw new Error("happy-dom moved clientWidth off the prototype");
    Object.defineProperty(HTMLElement.prototype, "clientWidth", {
      configurable: true,
      get: () => 560,
    });
    // Each change of a turn's layout mark, by the turn's key.
    const marks: string[] = [];
    const watch = new MutationObserver((records) => {
      for (const { target } of records) {
        if (target instanceof Element) marks.push(target.getAttribute("data-message-id") ?? "");
      }
    });
    try {
      render(<Harness front={front} messages={[...richTurn(), ...laterTurns()]} />);
      watch.observe(screen.getByTestId("agent-thread"), {
        attributeFilter: ["data-held-layout"],
        subtree: true,
      });
      expect(turnById("a40")).toHaveAttribute("data-turn-held", "");
      if (front) {
        // Set, and taken away a frame later.
        await waitFor(() => expect(marks).toEqual(["a40", "a40"]));
        expect(turnById("a40")).not.toHaveAttribute("data-held-layout");
      } else {
        for (const _ of [0, 1, 2, 3]) await act(() => nextFrame());
        expect(marks).toEqual([]);
      }
      expect(turnById("a40")).toHaveAttribute("data-turn-held", "");
    } finally {
      watch.disconnect();
      Object.defineProperty(HTMLElement.prototype, "clientWidth", clientWidth);
      cleanup();
      viewport.restore();
    }
  });
}

test("a frame the session writes to its newest turn draws no held turn again", async () => {
  const viewport = installIntersectionObserver();
  const words = spyOn(heldText, "heldWords");
  const newest = (seq: number, text: string): AgentStreamFrame => ({
    kind: "message",
    message: {
      at: 1_029,
      id: "t29",
      parts: [{ text, type: "text" }],
      role: "assistant",
      streaming: true,
    },
    seq,
    v: 1,
  });
  try {
    const before = applyFrames(EMPTY_CONVERSATION, [...turns(29), newest(30, "Turn 29.")]);
    const view = render(<Harness messages={toThreadMessages(before)} />);
    await waitFor(() => expect(viewport.observed()).toContain(turnById("t0")));
    expect(turnById("t0")).toHaveAttribute("data-turn-held", "");
    words.mockClear();
    view.rerender(
      <Harness
        messages={toThreadMessages(applyFrames(before, [newest(31, "Turn 29, and more.")]))}
      />
    );
    await waitFor(() => expect(turnById("t29").textContent).toContain("and more"));
    expect(words).not.toHaveBeenCalled();
  } finally {
    words.mockRestore();
    cleanup();
    viewport.restore();
  }
});

test("a held turn that holds the reader's selection, as a find's match does, keeps its held form as it comes near, and swaps once the selection leaves it", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(<Harness messages={[reasoningTurn(false, "Take the left path."), ...laterTurns()]} />);
    const turn = await watchedTurn(viewport);
    expect(turn).toHaveAttribute("data-turn-held", "");
    const range = document.createRange();
    range.selectNodeContents(turn.lastElementChild ?? turn);
    getSelection()?.removeAllRanges();
    getSelection()?.addRange(range);
    act(() => viewport.show(turn));
    expect(turn.isConnected).toBe(true);
    expect(turn).toHaveAttribute("data-turn-held", "");

    act(() => {
      getSelection()?.removeAllRanges();
      document.dispatchEvent(new Event("selectionchange"));
    });
    await waitFor(() => expect(turnById("a40")).not.toHaveAttribute("data-turn-held"));
  } finally {
    getSelection()?.removeAllRanges();
    cleanup();
    viewport.restore();
  }
});

test("a turn drawn in full as one of the newest screenful stays full once a screenful of newer turns follows it, a part folded in it still folded", async () => {
  const user = userEvent.setup();
  const viewport = installIntersectionObserver();
  try {
    const view = render(<Harness messages={[reasoningTurn(false, "Take the left path.")]} />);
    const turn = await watchedTurn(viewport);
    expect(turn).not.toHaveAttribute("data-turn-held");
    const toggle = within(turn as HTMLElement).getByTestId("agent-reasoning-toggle");
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");

    view.rerender(
      <Harness messages={[reasoningTurn(false, "Take the left path."), ...laterTurns()]} />
    );
    expect(turn.isConnected).toBe(true);
    expect(turnById("a40")).toBe(turn);
    expect(turn).not.toHaveAttribute("data-turn-held");
    expect(toggle).toHaveAttribute("aria-expanded", "false");
  } finally {
    cleanup();
    viewport.restore();
  }
});

/** Answers every body the parse worker has been sent so far. */
async function answerAll(worker: InstalledParseWorker): Promise<void> {
  for (let index = 0; index < worker.requests.length; index += 1) {
    await act(() => worker.answer(index));
  }
}

/** Records the view's holds on the reader's line, each with its kind, and their releases into
 *  `events`, with whether the turn `a40` is still held as each is taken. */
function recordHolds(events: string[]): { mockRestore: () => void } {
  const useFollow = liveFollow.useLiveFollow;
  return spyOn(liveFollow, "useLiveFollow").mockImplementation((input) => {
    const control = useFollow(input);
    const { holdLine } = control;
    const recorded = useMemo(
      () => (kind?: "swap") => {
        const held = document.querySelector('[data-message-id="a40"][data-turn-held]') !== null;
        events.push(`${held ? "hold" : "hold, swapped"}${kind === undefined ? "" : ` (${kind})`}`);
        const release = holdLine(kind);
        return () => {
          events.push("release");
          release();
        };
      },
      [holdLine]
    );
    return { ...control, holdLine: recorded };
  });
}

/** An answer long enough for the parse worker, so it paints after the commit that draws it. */
const WORKER_ANSWER = `Take the **left** path.\n${"- a step of the answer\n".repeat(Math.ceil(markdownWorkerThreshold / 23) + 20)}`;

test("under StrictMode a held turn that comes near keeps the view's hold on the reader's line until its bodies have formatted", async () => {
  const viewport = installIntersectionObserver();
  const worker = installFakeParseWorker();
  const events: string[] = [];
  const follow = recordHolds(events);
  try {
    render(
      <StrictMode>
        <Harness messages={[reasoningTurn(false, WORKER_ANSWER), ...laterTurns()]} />
      </StrictMode>
    );
    const turn = await watchedTurn(viewport);
    act(() => viewport.show(turn));
    const full = await watchedTurn(viewport);
    await act(() => worker.waitForRequests(1));
    expect(events).toEqual(["hold (swap)"]);
    const painted = new MutationObserver(() => {
      if (!events.includes("painted")) events.push("painted");
    });
    painted.observe(full, { childList: true, subtree: true });
    await answerAll(worker);
    await waitFor(() => expect(events).toContain("release"));
    painted.disconnect();
    expect(events).toEqual(["hold (swap)", "painted", "release"]);
  } finally {
    follow.mockRestore();
    restoreParseWorker();
    cleanup();
    viewport.restore();
  }
});

test("a turn that swapped to its full form and goes far again before its bodies format lets the reader's line go", async () => {
  const viewport = installIntersectionObserver();
  const worker = installFakeParseWorker();
  const events: string[] = [];
  const follow = recordHolds(events);
  try {
    render(<Harness messages={[reasoningTurn(false, WORKER_ANSWER), ...laterTurns()]} />);
    const turn = await watchedTurn(viewport);
    act(() => viewport.show(turn));
    const full = await watchedTurn(viewport);
    await act(() => worker.waitForRequests(1));
    expect(full.querySelector("[data-markdown-pending]")).not.toBeNull();
    expect(events).toEqual(["hold (swap)"]);
    act(() => viewport.hide(full));
    await waitFor(() => expect(events).toEqual(["hold (swap)", "release"]));
    await answerAll(worker);
  } finally {
    follow.mockRestore();
    restoreParseWorker();
    cleanup();
    viewport.restore();
  }
});

test("a swap no full form takes lets the reader's line go", async () => {
  const drawn = turnsDrawn();
  let released = 0;
  drawn.swap("a40", () => {
    released += 1;
  });
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  await promise;
  expect(released).toBe(1);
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
  const ids = ["read", "edit", "search", "execute", "fetch", "other"];
  for (const id of [...ids, "question", "older"]) {
    expect(within(headerOf(id)).getByText("completed")).toBeTruthy();
  }
  expect(headerOf("question")).toHaveTextContent("Question from the agent");
  expect(headerOf("older")).toHaveTextContent("lsp");

  // A to-do update and a subagent's start are each one row, never a card: the update says how
  // far the list stood, and the start names the child and how it stands, not the call's own
  // "completed" beside a child that still runs.
  expect(within(callOf("plan")).getByTestId("agent-plan-row").textContent).toBe("To-do · 1/4 done");
  expect(within(callOf("plan")).queryByTestId("agent-todo-list")).toBeNull();
  const child = within(callOf("subagent")).getByTestId("agent-subagent-row");
  expect(child).toHaveTextContent("The task of Child");
  expect(within(child).getByTestId("agent-subagent-state").textContent).toBe("running");
  expect(callOf("subagent")).not.toHaveTextContent("completed");
  for (const id of ["read", "edit", "search", "execute", "fetch", "other", "question", "older"]) {
    await user.click(foldOf(id));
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

/** The header's words: what the call is, the Row's own words, and its one line after that. */
function headerWords(toolCallId: string): [string, string] {
  const header = headerOf(toolCallId);
  const name = header.querySelector('[data-row-part="words"]');
  const title = header.querySelector(":scope > p > .truncate");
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
  expect(headerWords("child")).toEqual(["Subagent", "wait_agent"]);
  expect(headerWords("kindless")).toEqual(["lsp", ""]);
});

/** What a subagent's row in the transcript says, its spaces closed up. */
function rowWords(row: HTMLElement): string {
  return (row.textContent ?? "").replace(/\s+/g, " ").trim();
}

// A call that starts one subagent is that subagent's row alone, drawn from what its result sent
// (`started`): its title, its kind of agent and its state as one mark and one word, with no live
// figure; the call's own result folds under its own `result` control. The `subagents` frame's
// state of the child is newer than the result's and wins.
test("a call that starts one subagent is that subagent's row alone, its result folded under its own result control", async () => {
  const user = userEvent.setup();
  const started = {
    agent: "explore",
    id: "Child",
    state: "running",
    title: "Read the logs",
    transcript: "child:latest",
  } as const;
  const frames = [
    turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent", title: "Starting one" })]),
    resultFrame(2, "task", "Spawned 1 agent", {
      view: { children: ["Child"], kind: "subagent", started: [started] },
    }),
  ];
  const view = render(<Harness messages={threadOf(frames)} />);
  const call = callOf("task");
  expect(within(call).queryByTestId("agent-tool-header")).toBeNull();
  expect(within(call).queryByTestId("agent-subagent-call")).toBeNull();
  const row = within(call).getByTestId("agent-subagent-row");
  expect(rowWords(row)).toBe("Read the logs Subagent explore running result");
  expect(row).toHaveAttribute("data-subagent-id", "Child");
  expect(within(call).queryByTestId("agent-tool-result")).toBeNull();
  await user.click(within(call).getByRole("button", { name: "result" }));
  expect(within(call).getByTestId("agent-tool-result")).toHaveTextContent("Spawned 1 agent");

  view.rerender(
    <Harness
      messages={threadOf([
        ...frames,
        {
          kind: "subagents",
          seq: 3,
          subagents: [
            subagent("Child", "task", { startedAt: 1, state: "completed", toolCount: 4 }),
          ],
          v: 1,
        },
      ])}
    />
  );
  expect(rowWords(within(callOf("task")).getByTestId("agent-subagent-row"))).toBe(
    "The task of Child Subagent explore done result"
  );
});

// A call that starts several children has a row of its own just above theirs, and its result
// folds under that row, so one Oh My Pi `task` call that starts two shows its result once.
test("a call that starts several subagents has a row of its own above its children's rows, with its result folded under it once", async () => {
  const user = userEvent.setup();
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [
          callPart("task", { kind: "subagent", title: "Starting two", toolName: "task" }),
        ]),
        resultFrame(2, "task", "Spawned 2 background agents", {
          view: {
            children: ["ChronicPerch", "DefiniteSparrow"],
            kind: "subagent",
            started: [
              { id: "ChronicPerch", state: "completed", title: "Print the date" },
              { id: "DefiniteSparrow", state: "running", title: "Print the hostname" },
            ],
          },
        }),
      ])}
    />
  );
  const call = callOf("task");
  expect(rowWords(within(call).getByTestId("agent-subagent-call"))).toBe(
    "task · started 2 subagents result"
  );
  expect(within(call).getAllByTestId("agent-subagent-row").map(rowWords)).toEqual([
    "Print the date Subagent done no transcript recorded",
    "Print the hostname Subagent running no transcript recorded",
  ]);
  expect(within(call).getAllByRole("button", { name: "result" })).toHaveLength(1);
  await user.click(within(call).getByRole("button", { name: "result" }));
  expect(
    within(call)
      .getAllByTestId("agent-tool-result")
      .map((box) => box.textContent)
  ).toEqual(["Spawned 2 background agents"]);
  // No card: neither the generic call's box nor its header.
  expect(call).not.toHaveAttribute("data-slot", "tool-fallback-root");
  expect(within(call).queryByTestId("agent-tool-header")).toBeNull();
});

// The publisher drops a child from the `subagents` frame once the turn after the one that took its
// end starts; its row keeps the title and the last state its call's result sent again at its end.
test("a child the subagents frame no longer holds keeps the title and last state its call's result sent", () => {
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent" })]),
        resultFrame(2, "task", "Spawned 1 agent", {
          view: {
            children: ["Gone"],
            kind: "subagent",
            started: [{ id: "Gone", state: "failed", title: "Print the date" }],
          },
        }),
        { kind: "subagents", seq: 3, subagents: [subagent("Other", "elsewhere")], v: 1 },
      ])}
    />
  );
  const row = within(callOf("task")).getByTestId("agent-subagent-row");
  expect(rowWords(row)).toBe("Print the date Subagent failed result no transcript recorded");
  expect(callOf("task")).not.toHaveTextContent("left out");
});

// Until a child of a subagent call is known, what it asked for draws as rows with no state of
// their own: the call's own status says nothing of its children's, and on a server that relays no
// `subagents` frame no child is ever known. A call that failed or ended incomplete starts none of
// its tasks, though a child the frame names for it still draws. Only calls that started a child
// fold into a run, whose line counts the children they started: a call that asks for tasks keeps
// its own header beside the run.
test("a subagent call's requested tasks are rows with no state while no child of it is known, with the tasks left out counted, and none where the call failed or ended incomplete, and a run folds only calls that started a child and counts their children", async () => {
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
          call("failed", "create_thread"),
          call("interrupted", "create_thread"),
          call("unanswered", "create_thread", "incomplete"),
          call("running", "create_thread", "in_progress"),
          call("named", "create_thread", "incomplete"),
          call("started", "create_thread", "in_progress"),
        ]),
        resultFrame(2, "ended", "Spawned 2 agents"),
        resultFrame(3, "failed", "No such model", { isError: true }),
        resultFrame(4, "interrupted", "Interrupted", { status: "incomplete" }),
        {
          kind: "subagents",
          seq: 5,
          subagents: [subagent("Child", "named"), subagent("Other", "started")],
          v: 1,
        },
      ])}
    />
  );
  const run = screen.getByTestId("agent-tool-group-toggle");
  expect(run).toHaveTextContent("Started 2 subagents");
  expect((run.getAttribute("aria-controls") ?? "").split(" ")).toHaveLength(2);
  expect(callOf("named").closest("[hidden]")).not.toBeNull();
  for (const id of ["ended", "running"]) expect(callOf(id).closest("[hidden]")).toBeNull();
  await user.click(run);
  for (const id of ["ended", "running"]) {
    const rows = within(callOf(id)).getAllByTestId("agent-subagent-row");
    expect(rows.map((row) => row.hasAttribute("data-state"))).toEqual([false, false]);
    expect(rows.map(rowWords)).toEqual([
      "Subagent Read the logs explore",
      "Subagent Count the files",
    ]);
    expect(callOf(id)).toHaveTextContent("2 more tasks left out");
    expect(callOf(id)).not.toHaveTextContent("pending");
  }
  for (const [id, words] of Object.entries({
    failed: "failed",
    interrupted: "incomplete",
    unanswered: "incomplete",
  })) {
    expect(callOf(id).closest("[hidden]")).toBeNull();
    expect(within(headerOf(id)).getByText(words)).toBeTruthy();
    await user.click(foldOf(id));
    expect(within(callOf(id)).queryByTestId("agent-subagent-row")).toBeNull();
    expect(callOf(id)).not.toHaveTextContent("left out");
  }
  expect(within(callOf("failed")).getByTestId("agent-tool-result")).toHaveTextContent(
    "No such model"
  );
  for (const [id, child] of Object.entries({ named: "Child", started: "Other" })) {
    expect(
      within(callOf(id))
        .getAllByTestId("agent-subagent-row")
        .map((row) => row.getAttribute("data-subagent-id"))
    ).toEqual([child]);
  }
});

// A session that sends no `subagents` frame, on a plugin that sends no `started`, never says how
// a child stands, so a call that started children draws none of them and counts none left out,
// and draws as the generic call, its header saying its result's status.
test("with no subagents frame and no started children, a call that started children draws no row and no left-out line, and reads as its result says", async () => {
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
  await user.click(foldOf("task"));
  expect(within(callOf("task")).getByTestId("agent-tool-result")).toHaveTextContent(
    "Spawned 2 background agents"
  );
  expect(within(callOf("task")).queryByTestId("agent-subagent-row")).toBeNull();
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
  await user.click(foldOf("question"));
  await user.click(foldOf("shot"));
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
      .getAllByTestId("agent-subagent-row")
      .map((row) => row.getAttribute("data-subagent-id"))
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
  await user.click(foldOf("job"));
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
  await user.click(foldOf("kinded"));
  await user.click(foldOf("older"));
  expect(thread.textContent).not.toContain("only-in-the-arguments.txt");
  expect(thread.textContent).not.toContain("argsonly");

  await user.click(within(callOf("kinded")).getByRole("button", { name: "Show raw arguments" }));
  await act(async () => {});
  expect(within(callOf("kinded")).getByText(/only-in-the-arguments\.txt/)).toBeTruthy();
  expect(within(callOf("older")).queryByText(/only-in-the-arguments\.txt/)).toBeNull();
});

/** The row a to-do update draws, its words as a reader meets them. */
function planRowOf(toolCallId: string): string {
  return within(callOf(toolCallId)).getByTestId("agent-plan-row").textContent ?? "";
}

// A to-do update is one row where it happened, as Paseo's timeline draws one, in the pinned list's
// status words, from the change its publisher worked out against the list before it; an older
// publisher sends no change, and its row says how far the list stood after the update.
test("a to-do update is one row that says what changed, in the pinned list's words, and never a card", () => {
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [
          callPart("created", { kind: "plan" }),
          callPart("moved", { kind: "plan" }),
          callPart("edited", { kind: "plan" }),
          callPart("older", { kind: "plan" }),
          callPart("waiting", { kind: "plan" }),
        ]),
        resultFrame(2, "created", "Created", {
          view: {
            changes: PLAN.entries
              .slice(0, 4)
              .map(({ content }) => ({ content, to: "pending" as const })),
            kind: "plan",
            plan: PLAN,
          },
        }),
        resultFrame(3, "moved", "Updated", {
          view: {
            changes: [
              { content: "Read the notes", from: "in_progress", to: "completed" },
              { content: "Count the files", from: "pending", to: "in_progress" },
            ],
            kind: "plan",
            plan: PLAN,
          },
        }),
        resultFrame(4, "edited", "Updated", {
          view: {
            changes: [
              { content: "Old words", from: "pending" },
              { content: "New words", to: "pending" },
            ],
            changesOmitted: 2,
            kind: "plan",
            plan: PLAN,
          },
        }),
        resultFrame(5, "older", "Updated", { view: { kind: "plan", plan: PLAN } }),
      ])}
    />
  );
  expect(planRowOf("created")).toBe("To-do · Created 4 tasks");
  expect(planRowOf("moved")).toBe('To-do · "Read the notes" done · "Count the files" in progress');
  expect(planRowOf("edited")).toBe(
    'To-do · "Old words" removed · "New words" added · 2 more changes'
  );
  expect(planRowOf("older")).toBe("To-do · 1/4 done");
  expect(planRowOf("waiting")).toBe("To-do · pending");
  expect(screen.queryByTestId("agent-todo-list")).toBeNull();
  // One line with no control of its own: nothing a press opens.
  expect(within(callOf("moved")).queryByRole("button")).toBeNull();
});

test("a to-do update that failed says so, with what the tool answered under its result control", async () => {
  const user = userEvent.setup();
  render(
    <Harness
      messages={threadOf([
        turnFrame(1, "a10", 10, [callPart("plan", { kind: "plan" })]),
        resultFrame(2, "plan", "No such entry: 7", { isError: true }),
      ])}
    />
  );
  expect(planRowOf("plan")).toBe("To-do · failed result");
  await user.click(within(callOf("plan")).getByRole("button", { name: "result" }));
  expect(within(callOf("plan")).getByTestId("agent-tool-result")).toHaveTextContent(
    "No such entry: 7"
  );
});

/** What `AgentRuntimeThread` hands the thread of `frames`: its turns, and the newest to-do list
 *  and subagents the pins draw. */
function viewOf(
  frames: unknown[]
): Pick<ComponentProps<typeof Harness>, "messages" | "plan" | "subagents"> {
  const state = applyFrames(EMPTY_CONVERSATION, frames);
  return {
    messages: toThreadMessages(state),
    plan: state.plan?.plan,
    subagents: state.subagents,
  };
}

// A `/clear` or a branch move ends the chain before it: its turns go, and with them its to-do list
// and its subagents, so the pills draw neither, nor a frame of either sent before the clear that
// arrives after it. A `subagents` frame sent after the clear draws its own children alone.
test("after a clear the pills draw no to-do list and no subagent of before it, and a later subagents frame draws only its own", () => {
  const before = [
    turnFrame(1, "a10", 10, [callPart("task", { kind: "subagent", title: "Starting one" })]),
    { kind: "plan", plan: PLAN, seq: 2, v: 1 },
    { kind: "subagents", seq: 3, subagents: [subagent("Before", "task")], v: 1 },
  ];
  const view = render(<Harness {...viewOf(before)} />);
  expect(screen.getByTestId("agent-todo-pill")).toHaveTextContent("1/4 done");
  expect(screen.getByTestId("agent-subagents-pill")).toHaveTextContent("1 subagent · 1 running");

  const cleared = [
    ...before,
    { kind: "conversation-cleared", seq: 10, v: 1 },
    { kind: "plan", plan: PLAN, seq: 4, v: 1 },
    { kind: "subagents", seq: 5, subagents: [subagent("Before", "task")], v: 1 },
  ];
  view.rerender(<Harness {...viewOf(cleared)} />);
  expect(screen.queryByTestId("agent-activity-pills")).toBeNull();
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
  expect(screen.queryByTestId("agent-todo-pill")).toBeNull();
  expect(screen.getByTestId("agent-subagents-pill")).toHaveTextContent("1 subagent · 1 running");
  expect(screen.getByTestId("agent-thread")).not.toHaveTextContent("The task of Before");
  expect(
    within(callOf("again"))
      .getAllByTestId("agent-subagent-row")
      .map((row) => row.getAttribute("data-subagent-id"))
  ).toEqual(["After"]);
});

const TWO_SUBAGENTS = framed([
  subagent("ChronicPerch", "task", { state: "completed" }),
  subagent("DefiniteSparrow", "task", { activity: "Printing hostname" }),
]);

/** A thread of one settled reply, for the rows that read the pins alone. */
const ONE_REPLY = threadOf([turnFrame(1, "a10", 10, [{ text: "Working.", type: "text" }])]);

// Below 768 px of the view's own width the to-do pill gives the count alone, as a split view's
// narrowest pane cuts the entry's words first; each pill shows only while it has something to show.
test("below 768 px the pills say the to-do list's count alone and how many subagents run, each only while it has something to show", () => {
  const view = render(<Harness messages={ONE_REPLY} plan={PLAN} subagents={TWO_SUBAGENTS} />);
  expect(screen.getByTestId("agent-todo-pill").textContent).toBe("1/4 done");
  expect(screen.getByTestId("agent-subagents-pill").textContent).toBe("2 subagents · 1 running");
  view.rerender(<Harness messages={ONE_REPLY} plan={{ entries: [] }} subagents={TWO_SUBAGENTS} />);
  expect(screen.queryByTestId("agent-todo-pill")).toBeNull();
  view.rerender(<Harness messages={ONE_REPLY} subagents={framed([])} />);
  expect(screen.queryByTestId("agent-activity-pills")).toBeNull();
  // The page that draws the activity pane draws no pills.
  view.rerender(<Harness messages={ONE_REPLY} pills={false} plan={PLAN} />);
  expect(screen.queryByTestId("agent-activity-pills")).toBeNull();
});

// The current entry is the first in progress, else the first pending; a blocked entry waits on
// something else and is never the current one.
test("from 768 px the to-do pill names the current entry: the first in progress, else the first pending, never a blocked one", () => {
  const view = render(<Harness messages={ONE_REPLY} plan={PLAN} wide />);
  expect(screen.getByTestId("agent-todo-pill").textContent).toBe("1/4 done · Count its letters");
  const blockedFirst: AgentStreamPlan = {
    entries: [
      { blocker: "Waiting for the hostname", content: "Add the hostname", status: "blocked" },
      { content: "Write the report", status: "pending" },
    ],
  };
  view.rerender(<Harness messages={ONE_REPLY} plan={blockedFirst} wide />);
  expect(screen.getByTestId("agent-todo-pill").textContent).toBe("0/2 done · Write the report");
  const closed: AgentStreamPlan = {
    entries: [
      { content: "Read a.txt", status: "completed" },
      { blocker: "Waiting for the hostname", content: "Add the hostname", status: "blocked" },
    ],
  };
  view.rerender(<Harness messages={ONE_REPLY} plan={closed} wide />);
  expect(screen.getByTestId("agent-todo-pill").textContent).toBe("1/2 done");
});

// Paseo's popover: over its pill, closed by Escape, a press outside it or a second press of the
// pill, and never by a frame.
test("from 768 px a pill's list opens in a popover over the pill, which closes on Escape, a press outside it and a second press of the pill, never on a frame", async () => {
  const user = userEvent.setup();
  const view = render(<Harness messages={ONE_REPLY} plan={PLAN} wide />);
  const pill = within(screen.getByTestId("agent-todo-pill")).getByRole("button");
  expect(pill).toHaveAttribute("aria-haspopup", "dialog");
  await user.click(pill);
  const list = screen.getByRole("dialog", { name: "To-do" });
  expect(
    within(list)
      .getAllByRole("listitem")
      .map((item) => item.getAttribute("data-status"))
  ).toEqual(["in_progress", "pending", "blocked", "completed", "abandoned"]);
  const moved = {
    entries: PLAN.entries.map((entry) =>
      entry.content === "Count its letters" ? { ...entry, status: "completed" as const } : entry
    ),
  };
  view.rerender(<Harness messages={ONE_REPLY} plan={moved} wide />);
  expect(screen.getByRole("dialog", { name: "To-do" })).toHaveTextContent("2/4 done");
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog")).toBeNull();
  await user.click(pill);
  await user.click(screen.getByTestId("agent-thread"));
  expect(screen.queryByRole("dialog")).toBeNull();
  await user.click(pill);
  expect(pill).toHaveAttribute("aria-expanded", "true");
  await user.click(pill);
  expect(screen.queryByRole("dialog")).toBeNull();
});

// Below 768 px the list opens as Paseo's phone sheet from the bottom of the view: its ×, Escape or
// a press outside it close it.
test("below 768 px a pill's list opens in a sheet from the bottom of the view, which closes on its ×, on Escape and on a press outside it", async () => {
  const user = userEvent.setup();
  render(<Harness messages={ONE_REPLY} subagents={TWO_SUBAGENTS} />);
  const pill = within(screen.getByTestId("agent-subagents-pill")).getByRole("button");
  await user.click(pill);
  const sheet = screen.getByRole("dialog", { name: "Subagents" });
  expect(sheet).toHaveAttribute("data-testid", "agent-activity-sheet");
  expect(pill).toHaveAttribute("aria-controls", sheet.id);
  // Open in the sheet, the running ones first, then those that finished.
  expect(
    within(sheet)
      .getAllByTestId("agent-pinned-subagent")
      .map((row) => row.getAttribute("data-subagent-id"))
  ).toEqual(["DefiniteSparrow", "ChronicPerch"]);
  const close = within(sheet).getByRole("button", { name: "Close Subagents" });
  expect(document.activeElement).toBe(close);
  await user.click(close);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(document.activeElement).toBe(pill);
  await user.click(pill);
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog")).toBeNull();
  await user.click(pill);
  await user.click(screen.getByTestId("agent-thread"));
  expect(screen.queryByRole("dialog")).toBeNull();
});

// The publisher drops a done list from the `plan` frame, and ended children from the `subagents`
// frame, when the next turn starts; a list the person holds open keeps its rows until they close
// it, and only then does its pill leave.
test("an open list keeps its rows when the next turn's frames drop them, until the person closes it, and only then does its pill leave", async () => {
  const user = userEvent.setup();
  const done: AgentStreamPlan = { entries: [{ content: "Read a.txt", status: "completed" }] };
  const ended = framed([subagent("ChronicPerch", "task", { state: "completed" })]);
  const view = render(<Harness messages={ONE_REPLY} plan={done} subagents={ended} wide />);
  await user.click(within(screen.getByTestId("agent-todo-pill")).getByRole("button"));
  view.rerender(
    <Harness messages={ONE_REPLY} plan={{ entries: [] }} subagents={framed([])} wide />
  );
  expect(screen.getByRole("dialog", { name: "To-do" })).toHaveTextContent("Read a.txt");
  expect(screen.getByTestId("agent-todo-pill")).toHaveTextContent("1/1 done");
  expect(screen.queryByTestId("agent-subagents-pill")).toBeNull();
  await user.keyboard("{Escape}");
  expect(screen.queryByTestId("agent-todo-pill")).toBeNull();

  view.rerender(<Harness messages={ONE_REPLY} subagents={ended} wide />);
  await user.click(within(screen.getByTestId("agent-subagents-pill")).getByRole("button"));
  view.rerender(<Harness messages={ONE_REPLY} subagents={framed([])} wide />);
  expect(
    within(screen.getByRole("dialog", { name: "Subagents" })).getByTestId("agent-pinned-subagent")
  ).toHaveAttribute("data-subagent-id", "ChronicPerch");
  await user.keyboard("{Escape}");
  expect(screen.queryByTestId("agent-activity-pills")).toBeNull();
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
  expect(within(callOf("ask")).getAllByRole("button")).toEqual([foldOf("ask")]);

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

/** The ids of the turns the thread holds an element for, in its order. */
function turnIds(): string[] {
  return [...screen.getByTestId("agent-thread").querySelectorAll("[data-message-id]")].map(
    (turn) => turn.getAttribute("data-message-id") ?? ""
  );
}

/** Three turns that each read a file, the third then editing one. */
const READS = [
  turnFrame(1, "a10", 10, [callPart("r1", { kind: "read", title: "Read a.txt" })]),
  resultFrame(2, "r1", "one"),
  turnFrame(3, "a20", 20, [callPart("r2", { kind: "read", status: "in_progress" })]),
  turnFrame(4, "a30", 30, [callPart("r3", { kind: "read" }), callPart("e1", { kind: "edit" })]),
  resultFrame(5, "r3", "three"),
];

// Consecutive calls of one kind fold into one line that says what they did, as Paseo, Cursor and
// OpenCode fold them, across the turns that hold them: each turn keeps its own element and its
// key in its place, folded or open, and a folded call stays in the page.
test("consecutive calls of one kind fold into one line across the turns that hold them, every turn keeping its element and its place", async () => {
  const user = userEvent.setup();
  render(<Harness messages={threadOf(READS)} />);
  const runs = screen.getAllByTestId("agent-tool-group");
  expect(runs).toHaveLength(1);
  const [run] = runs as [HTMLElement];
  const toggle = within(run).getByRole("button", { name: "Read 3 files" });
  expect(run.textContent).toBe("Read 3 files 1 in progress · 2 completed");
  expect(run.closest("[data-message-id]")).toHaveAttribute("data-message-id", "a10");
  const boxes = (toggle.getAttribute("aria-controls") ?? "")
    .split(" ")
    .map((id) => document.getElementById(id));
  expect(boxes.map((box, index) => box?.contains(callOf(`r${index + 1}`)))).toEqual([
    true,
    true,
    true,
  ]);
  expect(boxes.map((box) => box?.hidden)).toEqual([true, true, true]);
  expect(boxes[2]?.contains(callOf("e1"))).toBe(false);
  const folded = turnIds();
  expect(folded).toEqual(["a10", "a20", "a30"]);
  // A turn of later members only draws inside the run, with no gap of its own above it.
  expect(
    screen.getAllByTestId("agent-message-assistant").map((turn) => turn.className.includes("mt-4"))
  ).toEqual([true, false, true]);
  await user.click(toggle);
  expect(boxes.map((box) => box?.hidden)).toEqual([false, false, false]);
  expect(turnIds()).toEqual(folded);
});

// The one control axe and a screen reader meet for a folded run is its line: each member's own
// header is in no accessibility tree until the run opens.
test("a folded run is one control in the accessibility tree, its members out of it until it opens", async () => {
  const user = userEvent.setup();
  render(<Harness messages={threadOf(READS)} />);
  const thread = within(screen.getByTestId("agent-thread"));
  const names = (buttons: HTMLElement[]) =>
    buttons.map((button) => button.getAttribute("aria-label") ?? button.textContent);
  expect(names(thread.getAllByRole("button"))).toEqual([
    "Read 3 files",
    expect.stringMatching(/^Edit/),
  ]);
  await user.click(thread.getByRole("button", { name: "Read 3 files" }));
  expect(names(thread.getAllByRole("button", { name: /^Read/ }))).toEqual([
    "Read 3 files",
    "Read Read a.txt",
    expect.stringMatching(/^Read/),
    expect.stringMatching(/^Read/),
  ]);
});

// A run the person opened stays open as calls join it and as an earlier page adds calls before
// it, its line moving to its new first call: the view never folds it again by itself.
test("a run a person opened stays open as it grows at either end", async () => {
  const user = userEvent.setup();
  const view = render(<Harness messages={threadOf(READS.slice(0, 3))} />);
  await user.click(screen.getByRole("button", { name: "Read 2 files" }));
  view.rerender(<Harness messages={threadOf(READS)} />);
  const grown = screen.getByTestId("agent-tool-group-toggle");
  expect(grown).toHaveTextContent("Read 3 files");
  expect(grown).toHaveAttribute("aria-expanded", "true");
  const earlier = turnFrame(9, "a5", 5, [callPart("r0", { kind: "read" })]);
  view.rerender(<Harness messages={threadOf([earlier, ...READS])} />);
  const moved = screen.getByTestId("agent-tool-group-toggle");
  expect(moved).toHaveTextContent("Read 4 files");
  expect(moved).toHaveAttribute("aria-expanded", "true");
  expect(moved.closest("[data-message-id]")).toHaveAttribute("data-message-id", "a5");
  expect(callOf("r1").closest("[hidden]")).toBeNull();
});

// A call the person opened keeps its element and stays open when the next call of its kind makes
// a run of the two: the box a call draws in has one shape, in a run or not, and opening a call
// opens the run it joins, so the view folds away nothing the person opened.
test("a call the person opened keeps its element and stays open when the next call of its kind makes a run of it", async () => {
  const user = userEvent.setup();
  const view = render(<Harness messages={threadOf(READS.slice(0, 2))} />);
  const opened = callOf("r1");
  await user.click(foldOf("r1"));
  expect(within(opened).getByTestId("agent-tool-result")).toHaveTextContent("one");
  view.rerender(<Harness messages={threadOf(READS.slice(0, 3))} />);
  const run = screen.getByTestId("agent-tool-group-toggle");
  expect(run).toHaveTextContent("Read 2 files");
  expect(run).toHaveAttribute("aria-expanded", "true");
  expect(callOf("r1")).toBe(opened);
  expect(opened.closest("[hidden]")).toBeNull();
  expect(foldOf("r1")).toHaveAttribute("aria-expanded", "true");
  expect(within(opened).getByTestId("agent-tool-result")).toHaveTextContent("one");
});

// A folded member stays in the page, hidden until found, so the browser's find reaches its words
// and a link reaches its element: either fires `beforematch` at the member's box, which opens the
// whole run, as any way that reaches a member does.
test("a folded member is hidden until found, and the beforematch a find or a link fires at it opens its whole run", () => {
  render(<Harness messages={threadOf(READS)} />);
  const box = callOf("r2").closest<HTMLElement>("[hidden]");
  expect(box?.getAttribute("hidden")).toBe("until-found");
  act(() => {
    box?.dispatchEvent(new Event("beforematch", { bubbles: true }));
  });
  expect(screen.getByTestId("agent-tool-group-toggle")).toHaveAttribute("aria-expanded", "true");
  for (const id of ["r1", "r2", "r3"]) expect(callOf(id).closest("[hidden]")).toBeNull();
});

// A view that wakes puts the reader back on the turn they were reading (`useLiveFollow`). Where
// that turn carries on a run, that scroll reaches a member of the run, which opens; a place on the
// turn that draws the run's line reaches none, and the run stays folded.
test("a view that wakes with the reader's place on a turn a run carries on opens that run, and one on the run's line leaves it folded", () => {
  const view = render(<Harness initialPlace={{ id: "a20", top: 0 }} messages={threadOf(READS)} />);
  expect(screen.getByTestId("agent-tool-group-toggle")).toHaveAttribute("aria-expanded", "true");
  expect(callOf("r2").closest("[hidden]")).toBeNull();
  view.unmount();
  render(<Harness initialPlace={{ id: "a10", top: 0 }} messages={threadOf(READS)} />);
  expect(screen.getByTestId("agent-tool-group-toggle")).toHaveAttribute("aria-expanded", "false");
});

// A missing-turns line between two turns is a row of its own, and ends the run before it.
test("a missing-turns line between two turns ends the run of calls before it", () => {
  const gaps = new Map([["a20", { beforeMessageId: "a20", kind: "unavailable" as const }]]);
  render(<Harness gapControls={gaps} messages={threadOf(READS)} />);
  expect(screen.getByTestId("agent-tool-group-toggle")).toHaveTextContent("Read 2 files");
  expect(callOf("r1").closest("[hidden]")).toBeNull();
  expect(callOf("r2").closest("[hidden]")).not.toBeNull();
});

/** A runtime notice of `words` that the publisher ties to the subagents `ids`, as its frame
 *  carries it. */
function noticeFrame(
  seq: number,
  id: string,
  at: number,
  ids?: readonly string[],
  words = "The child finished."
): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at,
      id,
      parts: [
        { text: "Oh My Pi background result:", type: "text" },
        { text: words, type: "text" },
      ],
      role: "user",
      streaming: false,
      ...(ids === undefined ? {} : { subagentIds: ids }),
    },
    seq,
    v: 1,
  };
}

/** A turn whose one call started the subagent `id`, as the call's result names it. */
function startedOne(
  seq: number,
  turn: string,
  at: number,
  call: string,
  id: string
): AgentStreamFrame[] {
  return [
    turnFrame(seq, turn, at, [callPart(call, { kind: "subagent" })]),
    resultFrame(seq + 1, call, "Spawned", {
      view: { children: [id], kind: "subagent", started: [{ id, state: "running", title: id }] },
    }),
  ];
}

// A runtime notice that follows a run of subagent starts at once folds into it, in its order,
// where its publisher ties it to a child of the run by id, and the line names it; one that names
// no child of the run keeps its own place as one muted line.
test("a notice that follows a run of subagent starts at once and names a child of it folds into the run, and the line names it and what sent it", async () => {
  const user = userEvent.setup();
  const starts = [
    ...startedOne(1, "a10", 10, "t1", "HappyGopher"),
    ...startedOne(3, "a20", 20, "t2", "MinimumPuffin"),
  ];
  const view = render(
    <Harness messages={threadOf([...starts, noticeFrame(5, "e:omp:n1", 30, ["MinimumPuffin"])])} />
  );
  const toggle = screen.getByTestId("agent-tool-group-toggle");
  expect(toggle).toHaveTextContent(
    "Started 2 subagents · 1 notice from Oh My Pi background result"
  );
  const notice = screen.getByTestId("agent-message-event");
  expect(notice).toHaveAttribute("data-message-id", "e:omp:n1");
  expect(notice.querySelector("[hidden]")).not.toBeNull();
  expect((toggle.getAttribute("aria-controls") ?? "").split(" ")).toHaveLength(3);
  await user.click(toggle);
  expect(notice.querySelector("[hidden]")).toBeNull();
  expect(turnIds()).toEqual(["a10", "a20", "e:omp:n1"]);

  // A notice that names no child of the run, or none, keeps its own place, even where its words
  // name one: only the publisher's ids tie it to a child.
  view.rerender(
    <Harness messages={threadOf([...starts, noticeFrame(5, "e:omp:n1", 30, ["Elsewhere"])])} />
  );
  expect(screen.getByTestId("agent-tool-group-toggle")).toHaveTextContent("Started 2 subagents");
  expect(screen.getByTestId("agent-tool-group-toggle")).not.toHaveTextContent("notice");
  expect(screen.getByTestId("agent-message-event").querySelector("[hidden]")).toBeNull();
  view.rerender(
    <Harness
      messages={threadOf([
        ...starts,
        noticeFrame(5, "e:omp:n1", 30, undefined, "MinimumPuffin finished."),
      ])}
    />
  );
  expect(screen.getByTestId("agent-tool-group-toggle")).not.toHaveTextContent("notice");
  expect(screen.getByTestId("agent-message-event").querySelector("[hidden]")).toBeNull();
});

// A row in the pins reaches the call that started its subagent: the run that call stands in
// opens, so the way back from the subagent's page finds the call drawn.
test("a press on a subagent's row in the pins opens the run of the call that started it", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [],
    kind: "history",
    session_id: SESSION,
    v: 1,
  } as never);
  try {
    render(
      <Harness
        messages={threadOf([
          ...startedOne(1, "a10", 10, "t1", "HappyGopher"),
          ...startedOne(3, "a20", 20, "t2", "MinimumPuffin"),
        ])}
        subagents={framed([
          subagent("HappyGopher", "t1", { transcript: "c:gopher" }),
          subagent("MinimumPuffin", "t2", { transcript: "c:puffin" }),
        ])}
      />
    );
    const toggle = screen.getByTestId("agent-tool-group-toggle");
    expect(toggle).toHaveTextContent("Started 2 subagents");
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await user.click(within(screen.getByTestId("agent-subagents-pill")).getByRole("button"));
    const sheet = screen.getByRole("dialog", { name: "Subagents" });
    await user.click(within(sheet).getByRole("link", { name: "The task of MinimumPuffin" }));
    const page = screen.getByTestId("agent-subagent-page");
    await user.click(within(page).getByRole("button", { name: "Back to Planner" }));
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(callOf("t2").closest("[hidden]")).toBeNull();
  } finally {
    read.mockRestore();
  }
});

// The call that started a subagent can reach the thread after the subagent's page opened from the
// pins, as an earlier page of turns brings it: its run opens once the thread holds it.
test("a press on a subagent's row in the pins opens the run of the call that started it once the thread holds that call", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [],
    kind: "history",
    session_id: SESSION,
    v: 1,
  } as never);
  const subagents = framed([
    subagent("HappyGopher", "t1", { transcript: "c:gopher" }),
    subagent("MinimumPuffin", "t2", { transcript: "c:puffin" }),
  ]);
  const later = turnFrame(5, "a30", 30, [{ text: "Both of them run.", type: "text" }]);
  try {
    const view = render(<Harness messages={threadOf([later])} subagents={subagents} />);
    await user.click(within(screen.getByTestId("agent-subagents-pill")).getByRole("button"));
    const sheet = screen.getByRole("dialog", { name: "Subagents" });
    await user.click(within(sheet).getByRole("link", { name: "The task of MinimumPuffin" }));
    view.rerender(
      <Harness
        messages={threadOf([
          ...startedOne(1, "a10", 10, "t1", "HappyGopher"),
          ...startedOne(3, "a20", 20, "t2", "MinimumPuffin"),
          later,
        ])}
        subagents={subagents}
      />
    );
    const page = screen.getByTestId("agent-subagent-page");
    await user.click(within(page).getByRole("button", { name: "Back to Planner" }));
    expect(screen.getByTestId("agent-tool-group-toggle")).toHaveAttribute("aria-expanded", "true");
  } finally {
    read.mockRestore();
  }
});

// A run of subagent calls says how many subagents they started, so a call about them that starts
// none, as a wait for them or a close does, joins no run and keeps its own header.
test("a call about subagents that starts none, such as a wait for them, joins no run of subagent starts", () => {
  render(
    <Harness
      messages={threadOf([
        ...startedOne(1, "a10", 10, "t1", "HappyGopher"),
        turnFrame(3, "a20", 20, [callPart("w1", { kind: "subagent", title: "wait_agent" })]),
        turnFrame(4, "a30", 30, [callPart("c1", { kind: "subagent", title: "close_agent" })]),
      ])}
    />
  );
  expect(screen.queryByTestId("agent-tool-group-toggle")).toBeNull();
  expect(headerWords("w1")).toEqual(["Subagent", "wait_agent"]);
  expect(headerWords("c1")).toEqual(["Subagent", "close_agent"]);
});

// The same rule on a recorded Codex session's frames (`conversation-kinds.frames.json`), whose
// turns start one subagent with spawn_agent, then wait for it and close it: its turns from the
// spawn to the close, with every frame that is no turn, so those turns are the newest the thread
// draws in full.
test("a recorded Codex session's wait_agent and close_agent calls, after its spawn_agent call, each keep their own header and join no run", () => {
  const frames: { kind: string; message?: { parts?: { toolCallId?: string }[] } }[] = JSON.parse(
    readFileSync(
      join(
        import.meta.dir,
        "../../../../..",
        "claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json"
      ),
      "utf8"
    )
  );
  const turnOf = (toolCallId: string) =>
    frames.findIndex(({ message }) =>
      message?.parts?.some((part) => part.toolCallId === toolCallId)
    );
  const spawn = turnOf("call_Fsi0vkvz0zBfMdMpaR9MIKK0");
  const close = turnOf("call_wOOUdPCjcrHhG19jX5dhrGCA");
  render(
    <Harness
      messages={threadOf(
        frames.filter(({ kind }, index) => kind !== "message" || (index >= spawn && index <= close))
      )}
    />
  );
  // The spawn starts one subagent and is the only call of its kind that starts any, so no run of
  // subagent starts forms unless the wait or the close joins it.
  expect(screen.queryByTestId("agent-tool-group-toggle")).toBeNull();
  // Each header as the recording titles the call: the wait by its tool, the close by its target.
  expect(headerWords("call_kQHISmugl0v6Uvu2ZjvgX2CJ")).toEqual(["Subagent", "wait_agent"]);
  expect(headerWords("call_wOOUdPCjcrHhG19jX5dhrGCA")).toEqual([
    "Subagent",
    "01a28853-bd72-7e81-abef-00f93d2243c0",
  ]);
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
    await user.click(foldOf("shot"));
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
    await user.click(foldOf("shot"));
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

/** The session's turn `turn` whose one call started `child`, as the call's result names it. */
function startedChild(child: AgentStreamSubagent, turn = "a10", at = 10, seq = 1): KeyedMessage[] {
  return threadOf([
    turnFrame(seq, turn, at, [callPart("task", { kind: "subagent" })]),
    resultFrame(seq + 1, "task", "Spawned 1 agent", {
      view: {
        children: [child.id],
        kind: "subagent",
        started: [
          {
            id: child.id,
            state: child.state,
            title: child.title,
            ...(child.transcript === undefined ? {} : { transcript: child.transcript }),
          },
        ],
      },
    }),
  ]);
}

/** The subagent's page in front: each page under it stays drawn, hidden. */
function pageInFront(): HTMLElement {
  const page = screen.getAllByTestId("agent-subagent-page").find((each) => !each.hidden);
  if (page === undefined) throw new Error("no subagent's page is in front");
  return page;
}

/** Opens the subagent `id`'s own page from its row. */
async function openPage(user: UserEvent, id: string): Promise<HTMLElement> {
  const row = [
    ...document.querySelectorAll<HTMLElement>('[data-testid="agent-subagent-row"]'),
  ].find((each) => each.dataset.subagentId === id);
  if (row === undefined) throw new Error(`no row draws the subagent ${id}`);
  await user.click(within(row).getByRole("link"));
  return pageInFront();
}

// A subagent's row opens its own transcript in the view's main column, read-only, as Paseo opens a
// child; the session's transcript stays under it as it was, out of reach until the page closes.
test("a subagent's row opens its own transcript in the main column, read-only, a page at a time, with a way back to the session", async () => {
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
      <Harness messages={startedChild(subagent("Child", "task", { transcript: "child:latest" }))} />
    );
    const thread = screen.getByTestId("agent-thread");
    const page = await openPage(user, "Child");
    expect(page).toHaveAccessibleName("Subagent The task of Child");
    expect(within(page).getByTestId("agent-subagent-crumbs")).toHaveTextContent(
      "Back Planner › The task of Child running"
    );
    expect(thread).toHaveAttribute("inert");
    // No message box while the child's page is open: words typed there would go to a session
    // the reader is not looking at. A read-only line stands in its place.
    expect(screen.queryByRole("textbox", { name: "Message the session…" })).toBeNull();
    expect(screen.getByTestId("agent-subagent-read-only").textContent?.trim()).toBe(
      "Read-only: The task of Child's own session"
    );
    const rows = within(page).getByTestId("agent-subagent-transcript");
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
    expect(read.mock.calls.map(([session, before]) => [session, before])).toEqual([
      [SESSION, "child:latest"],
      [SESSION, "child:older"],
    ]);

    await user.click(within(page).getByRole("button", { name: "Back to Planner" }));
    expect(screen.queryByTestId("agent-subagent-page")).toBeNull();
    expect(thread).not.toHaveAttribute("inert");
    expect(screen.queryByTestId("agent-subagent-read-only")).toBeNull();
    expect(screen.getByRole("textbox", { name: "Message the session…" })).toBeTruthy();
  } finally {
    read.mockRestore();
  }
});

/** Pushes the live view's key scope, as the shell does for the view in front. */
function LiveKeys({ children }: { children: ReactNode }): ReactNode {
  useKeymapScope("agent-live");
  return children;
}

// Escape goes back from a subagent's page as its way back does: to the session's transcript as
// the reader left it, with the focus on the row that opened the page.
test("Escape on a subagent's page goes back to the session at the same place, with the focus on the row that opened it", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [],
    kind: "history",
    session_id: SESSION,
    v: 1,
  } as never);
  try {
    render(
      <KeymapProvider>
        <LiveKeys>
          <Harness
            messages={startedChild(subagent("Child", "task", { transcript: "child:latest" }))}
          />
        </LiveKeys>
      </KeymapProvider>
    );
    const row = within(callOf("task")).getByRole("link", { name: "The task of Child" });
    await user.click(row);
    const page = screen.getByTestId("agent-subagent-page");
    expect(document.activeElement).toBe(within(page).getByTestId("agent-subagent-back"));
    await user.keyboard("{Escape}");
    expect(screen.queryByTestId("agent-subagent-page")).toBeNull();
    expect(screen.getByTestId("agent-thread")).not.toHaveAttribute("inert");
    expect(document.activeElement).toBe(row);
  } finally {
    read.mockRestore();
  }
});

test("a subagent's page whose transcript cursor is answered by an image's piece says it could not load the transcript", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue(
    imagePiece(Uint8Array.from([137, 80, 78, 71])) as never
  );
  try {
    render(
      <Harness messages={startedChild(subagent("Child", "task", { transcript: "child:latest" }))} />
    );
    const page = await openPage(user, "Child");
    expect(await within(page).findByText("Could not load its transcript.")).toBeTruthy();
    expect(read.mock.calls.map(([, before]) => before)).toEqual(["child:latest"]);
  } finally {
    read.mockRestore();
  }
});

// While the child runs its page reads its newest rows again each time its entry in the
// `subagents` frame changes, and not at a frame that leaves its entry as it was: the newest page
// alone, never the earlier pages the reader loaded, which stay drawn. Its header names its state
// and no time: its live time shows in its pinned row alone.
test("a subagent's page reads its newest page again each time its entry in the subagents frame changes, and only that page", async () => {
  const user = userEvent.setup();
  let newest = 0;
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(async (_session, before) => {
    const page = (frames: AgentStreamFrame[], earlier?: string) =>
      ({
        frames,
        kind: "history",
        session_id: SESSION,
        v: 1,
        ...(earlier === undefined ? {} : { earlier }),
      }) as never;
    if (before === "child:older") return page([childRow("c1", 1, "user", "Row 1.")]);
    newest += 1;
    const rows = [childRow("c2", 2, "assistant", "Row 2.")];
    if (newest > 1) rows.push(childRow("c3", 3, "assistant", "Row 3."));
    return page(rows, "child:older");
  });
  const child = subagent("Child", "task", {
    activity: "Reading",
    startedAt: Date.now() - 65_000,
    transcript: "child:latest",
  });
  const messages = startedChild(child);
  try {
    const view = render(<Harness messages={messages} subagents={framed([child])} />);
    const page = await openPage(user, "Child");
    expect(rowWords(within(page).getByTestId("agent-subagent-crumbs"))).toBe(
      "Back Planner › The task of Child running"
    );
    expect(await within(page).findByText("Row 2.")).toBeTruthy();
    await user.click(within(page).getByRole("button", { name: "Load earlier rows" }));
    expect(await within(page).findByText("Row 1.")).toBeTruthy();
    view.rerender(<Harness messages={messages} subagents={framed([{ ...child }])} />);
    view.rerender(
      <Harness messages={messages} subagents={framed([{ ...child, activity: "Writing" }])} />
    );
    expect(await within(page).findByText("Row 3.")).toBeTruthy();
    expect(
      [...page.querySelectorAll('[data-slot="task-transcript-message"]')].map(
        (row) => row.textContent
      )
    ).toEqual(["instructionRow 1.", "agentRow 2.", "agentRow 3."]);
    expect(read.mock.calls.map(([, before]) => before)).toEqual([
      "child:latest",
      "child:older",
      "child:latest",
    ]);
  } finally {
    read.mockRestore();
  }
});

// The child can change while its page's first read is out. The read the change starts then takes
// the first read's place, whichever answers first, so the page draws the rows after the change.
test("a subagent's page whose entry changes while its first read is out draws the later read's rows, though the first read answers after it", async () => {
  const user = userEvent.setup();
  const page = (frames: AgentStreamFrame[]) =>
    ({ frames, kind: "history", session_id: SESSION, v: 1 }) as never;
  const first = Promise.withResolvers<never>();
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(async () =>
    read.mock.calls.length === 1
      ? first.promise
      : page([childRow("c2", 2, "assistant", "Row 2."), childRow("c3", 3, "assistant", "Done.")])
  );
  const child = subagent("Child", "task", { activity: "Reading", transcript: "child:latest" });
  const messages = startedChild(child);
  try {
    const view = render(<Harness messages={messages} subagents={framed([child])} />);
    const opened = await openPage(user, "Child");
    await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
    view.rerender(
      <Harness messages={messages} subagents={framed([{ ...child, state: "completed" }])} />
    );
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2));
    await act(async () => {
      await read.mock.results[1]?.value;
    });
    await act(async () => first.resolve(page([childRow("c2", 2, "assistant", "Row 2.")])));
    expect(await within(opened).findByText("Row 2.")).toBeTruthy();
    expect(
      [...opened.querySelectorAll('[data-slot="task-transcript-message"]')].map(
        (row) => row.textContent
      )
    ).toEqual(["agentRow 2.", "agentDone."]);
  } finally {
    read.mockRestore();
  }
});

// A subagent's own subagent is listed in the session's list under the subagent's call that started
// it, which only that subagent's own page holds, so its page draws its row under that call, and
// the row opens the grandchild's page over it. The grandchild's way back goes to that page, as the
// reader left it, with the focus on the row that opened the grandchild's page.
test("a subagent's page draws its own subagent's row under its call, with the state and the transcript the session's list gives it, and the way back from that subagent's page goes to it", async () => {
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
    render(<Harness messages={startedChild(child)} subagents={framed([child, grandchild])} />);
    const page = await openPage(user, "Child");
    const call = await waitFor(() => {
      const drawn = page.querySelector<HTMLElement>('[data-tool-call-id="child-agent"]');
      if (drawn === null) throw new Error("the child's page draws no call of its own");
      return drawn;
    });
    const helper = within(call).getByTestId("agent-subagent-row");
    expect(helper).toHaveAttribute("data-subagent-id", "Grandchild");
    expect(helper).toHaveAttribute("data-state", "completed");
    const next = await openPage(user, "Grandchild");
    expect(next).toHaveAccessibleName("Subagent Read the logs");
    expect(await within(next).findByText("The logs are clean.")).toBeTruthy();
    expect(read.mock.calls.map(([, before]) => before)).toEqual([
      "child:latest",
      "grandchild:latest",
    ]);
    await user.click(within(next).getByRole("button", { name: "Back to The task of Child" }));
    expect(pageInFront()).toBe(page);
    expect(document.activeElement).toBe(within(helper).getByRole("link"));
    expect(read.mock.calls).toHaveLength(2);
    await user.click(within(page).getByRole("button", { name: "Back to Planner" }));
    expect(screen.queryByTestId("agent-subagent-page")).toBeNull();
  } finally {
    read.mockRestore();
  }
});

// The runs a person opened are held above the subagent's page, so coming back finds them open.
test("a run a person opened is still open after a subagent's page opened over the thread closes again", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [childRow("c1", 10, "assistant", "Done.")],
    kind: "history",
    session_id: SESSION,
    v: 1,
  } as never);
  try {
    render(
      <Harness
        messages={[
          ...threadOf(READS),
          ...startedChild(subagent("Child", "task", { transcript: "child:latest" }), "a40", 40, 6),
        ]}
      />
    );
    await user.click(screen.getByRole("button", { name: "Read 3 files" }));
    const page = await openPage(user, "Child");
    await user.click(within(page).getByRole("button", { name: "Back to Planner" }));
    expect(screen.getByTestId("agent-tool-group-toggle")).toHaveAttribute("aria-expanded", "true");
    expect(callOf("r2").closest("[hidden]")).toBeNull();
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

test("the live region says the to-do list's new current entry, a subagent that stopped, a turn that ended, and once a question that waits, and nothing of a call's status", () => {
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
  const child = framed([subagent("Child", "task")]);
  const view = render(
    <Harness messages={threadOf([reading])} plan={PLAN} subagents={child} turn={RUNNING} />
  );
  const region = screen.getByTestId("agent-live-announcer");
  expect(region).toHaveAttribute("aria-live", "polite");
  expect(region.textContent).toBe("");

  const read = threadOf([reading, resultFrame(2, "c1", "hello")]);
  view.rerender(<Harness messages={read} plan={PLAN} subagents={child} turn={RUNNING} />);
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
  view.rerender(<Harness messages={read} plan={moved} subagents={child} turn={RUNNING} />);
  expect(region.textContent).toBe("Current to-do: Write the report.");
  // A blocked entry waits on something else: it never becomes the current one.
  const blockedLeft = {
    entries: moved.entries.map((entry) =>
      entry.content === "Write the report" ? { ...entry, status: "completed" as const } : entry
    ),
  };
  view.rerender(<Harness messages={read} plan={blockedLeft} subagents={child} turn={RUNNING} />);
  expect(region.textContent).toBe("Current to-do: Write the report.");

  const finished = framed([subagent("Child", "task", { state: "completed" })]);
  view.rerender(<Harness messages={read} plan={moved} subagents={finished} turn={RUNNING} />);
  expect(region.textContent).toBe("Subagent The task of Child finished.");

  view.rerender(<Harness messages={read} plan={moved} subagents={finished} turn={ENDED} />);
  expect(region.textContent).toBe("The agent's turn ended.");

  const waiting = threadOf([reading, resultFrame(2, "c1", "hello"), asking]);
  view.rerender(<Harness messages={waiting} plan={moved} subagents={finished} turn={ENDED} />);
  expect(region.textContent).toBe("The agent is waiting for your answer");

  // The question still waits at the next change, which the region says alone.
  const failed = framed([subagent("Child", "task", { state: "running" })]);
  view.rerender(<Harness messages={waiting} plan={moved} subagents={failed} turn={ENDED} />);
  const stopped = framed([subagent("Child", "task", { state: "failed" })]);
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

/** Every element that stands for a turn, by key, in the thread's order. */
function turnKeys(): string[] {
  return [...screen.getByTestId("agent-thread").querySelectorAll("[data-message-id]")].map(
    (element) => element.getAttribute("data-message-id") ?? ""
  );
}

test("a page of earlier turns lands with every turn of it in the page, each holding its words, and keeps the reader's turn where the reader had it", async () => {
  const geometry = layOutThread();
  const places: (LivePlace | null)[] = [];
  const onPlace = (place: LivePlace | null) => {
    places.push(place);
  };
  const place: LivePlace = { id: "t150", top: 0 };
  try {
    const view = render(
      <Harness
        historyPages={1}
        initialPlace={place}
        messages={threadOf(turns(250, 50))}
        onPlace={onPlace}
      />
    );
    await waitFor(() => expect(turnKeys()).toHaveLength(250));

    const all = threadOf(turns(300));
    view.rerender(
      <Harness historyPages={2} initialPlace={place} messages={all} onPlace={onPlace} />
    );
    await waitFor(() => expect(turnKeys()).toEqual(all.map((message) => message.id)));
    const thread = screen.getByTestId("agent-thread");
    for (const key of turnKeys()) {
      expect(thread.querySelector(`[data-message-id="${key}"]`)?.textContent).toContain(
        `Turn ${key.slice(1)}.`
      );
    }
    await waitFor(() => expect(geometry.turnTop("t150")).toBe(place.top));
    expect(places).not.toContain(null);
  } finally {
    cleanup();
    geometry.restore();
  }
});

test("past a replay of turns after a page of earlier turns, a far reasoning part is held at first and formats once its turn comes near", async () => {
  const geometry = layOutThread();
  const viewport = installIntersectionObserver();
  try {
    render(
      <Harness
        historyPages={1}
        initialPlace={{ id: "a40", top: 0 }}
        messages={[
          reasoningTurn(false),
          ...threadOf(turns(AGENT_STREAM_LIMITS.historyMessages + 1, 50)),
        ]}
      />
    );
    const turn = await watchedTurn(viewport);
    expect(reasoningHeld()).toBe(true);

    act(() => viewport.show(turn));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
  } finally {
    cleanup();
    viewport.restore();
    geometry.restore();
  }
});
