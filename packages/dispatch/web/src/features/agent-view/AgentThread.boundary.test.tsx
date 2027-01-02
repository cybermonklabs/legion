import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamFrame } from "@legion/contracts";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import {
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { FIRST_CARDS } from "../../lib/near-cards";
import * as readersPlace from "../../lib/readers-place";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { markdownWorkerThreshold } from "../refs/markdown-worker-threshold";
import { installFakeParseWorker, restoreParseWorker } from "../refs/parse-worker-fixture";
import { AgentThread } from "./AgentThread";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";
import type { LivePlace } from "./live-views";
import { RAW_ARGUMENTS_NAME, TOOL_RESULT_NAME } from "./tool-parts";
import { LIVE_SCROLL_FLOOR } from "./use-live-follow";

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

function Harness({
  front = true,
  initialPlace = null,
  messages,
  storedPending = false,
}: {
  front?: boolean;
  initialPlace?: LivePlace | null;
  messages: KeyedMessage[];
  storedPending?: boolean;
}): ReactNode {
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
        front={front}
        held={false}
        initialPlace={initialPlace}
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
        storedPending={storedPending}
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

test("a tool call's raw arguments and its result are each a region named for what it holds while its text runs past its box", async () => {
  const user = userEvent.setup();
  const sheet = document.createElement("style");
  sheet.textContent = ".overflow-auto{overflow-x:auto;overflow-y:auto}";
  document.head.append(sheet);
  const restore = overflowing('[data-testid="agent-tool-call"] pre');
  try {
    render(<Harness messages={[toolTurn]} />);
    const row = within(screen.getByTestId("agent-tool-call"));
    await user.click(row.getByTestId("agent-tool-header"));
    await user.click(row.getByRole("button", { name: "raw" }));
    await act(async () => {});
    expect(screen.getByRole("region", { name: RAW_ARGUMENTS_NAME })).toHaveTextContent(
      '{"path":"notes.md"}'
    );
    expect(screen.getByRole("region", { name: TOOL_RESULT_NAME })).toBe(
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

test("a tool call's raw arguments that grow in place past their box are named once they run past it", async () => {
  const user = userEvent.setup();
  const sheet = document.createElement("style");
  sheet.textContent = ".overflow-auto{overflow-x:auto;overflow-y:auto}";
  document.head.append(sheet);
  let restore = (): void => {};
  try {
    const view = render(<Harness messages={[withArguments('{"path":"notes.md"}')]} />);
    const row = within(screen.getByTestId("agent-tool-call"));
    await user.click(row.getByTestId("agent-tool-header"));
    await user.click(row.getByRole("button", { name: "raw" }));
    await act(async () => {});
    expect(screen.queryByRole("region", { name: RAW_ARGUMENTS_NAME })).toBeNull();

    restore = overflowing('[data-testid="agent-tool-call"] pre');
    view.rerender(
      <Harness messages={[withArguments('{"path":"notes.md","lines":"one line past the box"}')]} />
    );
    await act(async () => {});
    expect(screen.getByRole("region", { name: RAW_ARGUMENTS_NAME })).toHaveTextContent(
      "one line past the box"
    );
  } finally {
    restore();
    sheet.remove();
  }
});

const RUN_TESTS = "Run the unit tests";

function toolCallPart(toolCallId: string, title?: string) {
  return {
    argsText: '{"command":"bun test"}',
    toolCallId,
    toolName: "bash",
    type: "tool-call" as const,
    ...(title === undefined ? {} : { title }),
  };
}

function toolResult(seq: number, toolCallId: string, isError: boolean): AgentStreamFrame {
  return {
    kind: "tool-result",
    result: { at: 10 + seq, isError, output: "1 pass", toolCallId, toolName: "bash" },
    seq,
    v: 1,
  };
}

function toolRows(): HTMLElement[] {
  const frames: AgentStreamFrame[] = [
    {
      kind: "message",
      message: {
        at: 10,
        id: "a10",
        parts: [
          toolCallPart("done", RUN_TESTS),
          toolCallPart("failed", RUN_TESTS),
          toolCallPart("running", RUN_TESTS),
          toolCallPart("untitled"),
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 1,
      v: 1,
    },
    toolResult(2, "done", false),
    toolResult(3, "failed", true),
    toolResult(4, "untitled", false),
  ];
  render(<Harness messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames))} />);
  return screen
    .getAllByTestId("agent-tool-call")
    .map((card) => within(card).getByTestId("agent-tool-header"));
}

test("a tool call's row reads the publisher's title for it, else its tool's name, then how it ended", () => {
  const drawn = (part: Element) => part.getAttribute("data-kind-mark") ?? part.textContent;
  expect(toolRows().map((row) => [...row.children].map(drawn))).toEqual([
    ["", "other", RUN_TESTS, "done"],
    ["", "other", RUN_TESTS, "failed"],
    ["", "other", RUN_TESTS, "running"],
    ["", "other", "bash", "done"],
  ]);
});

test("a tool call's title cuts with an ellipsis and keeps its whole text", () => {
  const [row] = toolRows();
  const title = row?.children[2];
  expect(title).toHaveAttribute("title", RUN_TESTS);
  expect(title).toHaveClass("truncate", "min-w-0", "font-semibold");
  expect(title).not.toHaveClass("font-mono");
});

test("a tool call's state word never shrinks, whether it says done, failed or running", () => {
  const states = toolRows().map((row) => row.lastElementChild);
  expect(states.map((state) => state?.textContent)).toEqual(["done", "failed", "running", "done"]);
  for (const state of states) expect(state).toHaveClass("shrink-0");
});

test("a tool call with no title shows its name in the title's place and cuts it with an ellipsis", () => {
  const name = toolRows().at(-1)?.children[2];
  expect(name).toHaveAttribute("title", "bash");
  expect(name).toHaveClass("truncate", "min-w-0", "font-semibold");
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

// If this test fails because it is brittle, delete it.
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

function kindedEvent(seq: number, id: string, eventKind: unknown, ...texts: string[]) {
  return {
    kind: "message",
    message: {
      at: seq * 10,
      eventKind,
      id,
      parts: texts.map((text) => ({ text, type: "text" })),
      role: "user",
      streaming: false,
    },
    seq,
    v: 1,
  } as unknown as AgentStreamFrame;
}

function drawnEvents(...frames: AgentStreamFrame[]): HTMLElement[] {
  render(<Harness messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames))} />);
  return screen.getAllByTestId("agent-message-event");
}

test("a notice is one muted line that names its sender and the start of its words, and a press opens its whole text", async () => {
  const user = userEvent.setup();
  const body = ["The hook ran.", "Second line.", "Third line."].join("\n");
  const [row] = drawnEvents(kindedEvent(1, "e:omp:hook", "notice", "Oh My Pi hook context:", body));
  if (row === undefined) throw new Error("no notice row");
  expect(row).toHaveAttribute("data-event-kind", "notice");
  expect(row).toHaveClass("text-ink-muted");
  expect(row).not.toHaveClass("border");
  const toggle = within(row).getByTestId("agent-event-toggle");
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(toggle).toHaveAccessibleName("Oh My Pi hook context: The hook ran.");
  expect(within(row).getByTestId("agent-event-source").textContent).toBe("Oh My Pi hook context:");
  expect(within(row).getByTestId("agent-event-body")).not.toBeVisible();
  expect(within(row).getAllByRole("button")).toEqual([toggle]);

  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  const shown = within(row).getByTestId("agent-event-body");
  expect(shown.textContent).toBe(body);
  expect(shown.closest(`[id="${toggle.getAttribute("aria-controls")}"]`)).not.toBeNull();
});

test("a notice with no words is its sender alone, with nothing to open", () => {
  const [row] = drawnEvents(
    kindedEvent(1, "e:omp:quiet", "notice", "Claude Code session context:")
  );
  if (row === undefined) throw new Error("no notice row");
  expect(row).toHaveAttribute("data-event-kind", "notice");
  expect(within(row).getByTestId("agent-event-source").textContent).toBe(
    "Claude Code session context:"
  );
  expect(within(row).queryByRole("button")).toBeNull();
  expect(within(row).queryByTestId("agent-event-body")).toBeNull();
});

test("a failed reply draws its words, then the same muted notice line naming the failure, whose press opens the runtime's whole words", async () => {
  const user = userEvent.setup();
  const words = ["429 Too Many Requests", "Retry after 30 seconds."].join("\n");
  const failed = (seq: number, parts: unknown[], failure: unknown) =>
    ({
      kind: "message",
      message: { at: seq * 10, failure, id: `a${seq}`, parts, role: "assistant", streaming: false },
      seq,
      v: 1,
    }) as unknown as AgentStreamFrame;
  render(
    <Harness
      messages={toThreadMessages(
        applyFrames(EMPTY_CONVERSATION, [
          failed(1, [{ text: "Reading the relay.", type: "text" }], {
            title: "Oh My Pi reply failed",
            words,
          }),
          failed(2, [], { title: "Oh My Pi reply failed" }),
        ])
      )}
    />
  );
  const [reply, bare] = screen.getAllByTestId("agent-message-assistant");
  if (reply === undefined || bare === undefined) throw new Error("no failed replies");
  expect(reply.textContent?.indexOf("Reading the relay.")).toBeLessThan(
    reply.textContent?.indexOf("Oh My Pi reply failed:") ?? -1
  );
  const notice = within(reply).getByTestId("agent-reply-failure");
  expect(notice).toHaveAttribute("data-event-kind", "notice");
  expect(notice).toHaveClass("text-ink-muted");
  const toggle = within(notice).getByTestId("agent-event-toggle");
  expect(toggle).toHaveAccessibleName("Oh My Pi reply failed: 429 Too Many Requests");
  expect(within(notice).getByTestId("agent-event-body")).not.toBeVisible();
  await user.click(toggle);
  expect(within(notice).getByTestId("agent-event-body").textContent).toBe(words);
  const quiet = within(bare).getByTestId("agent-reply-failure");
  expect(within(quiet).getByTestId("agent-event-source").textContent).toBe(
    "Oh My Pi reply failed:"
  );
  expect(within(quiet).queryByRole("button")).toBeNull();
});

test("a compaction is a divider that names it, and its summary is one press away", async () => {
  const user = userEvent.setup();
  const summary = "What came before.\nThe next step.";
  const [row] = drawnEvents(
    kindedEvent(1, "e:cut", "compaction", "Claude Code compaction:", summary)
  );
  if (row === undefined) throw new Error("no compaction row");
  expect(row).toHaveAttribute("data-event-kind", "compaction");
  expect(row).not.toHaveClass("border");
  const toggle = within(row).getByTestId("agent-event-toggle");
  expect(toggle).toHaveAccessibleName("Claude Code compaction");
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(within(row).getByTestId("agent-event-body")).not.toBeVisible();

  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(within(row).getByTestId("agent-event-body").textContent).toBe(summary);
});

test("a folded notice and a folded compaction summary keep every word in the page for the browser's find, and a match opens each", async () => {
  const rows = drawnEvents(
    kindedEvent(1, "e:omp:hook", "notice", "Oh My Pi hook context:", "First line.\nA second line."),
    kindedEvent(2, "e:cut", "compaction", "Claude Code compaction:", "Before.\nThe next step.")
  );
  for (const [row, words] of [
    [rows[0], "A second line."],
    [rows[1], "The next step."],
  ] as const) {
    if (row === undefined) throw new Error("no folded row");
    const toggle = within(row).getByTestId("agent-event-toggle");
    const folded = row.querySelector(`[id="${toggle.getAttribute("aria-controls")}"]`);
    expect(folded).toHaveAttribute("hidden", "until-found");
    expect(folded?.textContent).toContain(words);
    act(() => {
      folded?.dispatchEvent(new Event("beforematch"));
    });
    await waitFor(() => expect(toggle).toHaveAttribute("aria-expanded", "true"));
    expect(folded).not.toHaveAttribute("hidden");
  }
});

test("a notice's sender that does not fit is whole in its title, and whole on the line once the notice is open or when it has no words", async () => {
  const user = userEvent.setup();
  const sender = `Envoy message from ${"a-very-long-session-name-".repeat(6)}end:`;
  const [row, bare] = drawnEvents(
    kindedEvent(1, "e:omp:long", "notice", sender, "The words."),
    kindedEvent(2, "e:omp:bare", "notice", sender)
  );
  if (row === undefined || bare === undefined) throw new Error("no notice rows");
  const source = within(row).getByTestId("agent-event-source");
  expect(within(source).getByTitle(sender)).toHaveClass("truncate");
  await user.click(within(row).getByTestId("agent-event-toggle"));
  for (const opened of [row, bare]) {
    const whole = within(opened).getByTestId("agent-event-source");
    expect(whole.querySelector(".truncate")).toBeNull();
    expect(whole).not.toHaveClass("truncate");
    expect(whole.textContent).toBe(sender);
  }
});

test("a compaction with no recorded summary is a divider alone", () => {
  const [row] = drawnEvents(kindedEvent(1, "e:codex-line-65", "compaction", "Codex compaction:"));
  if (row === undefined) throw new Error("no compaction row");
  const divider = within(row).getByRole("separator");
  expect(divider).toHaveAccessibleName("Codex compaction");
  expect(within(row).getByTestId("agent-event-source").textContent).toBe("Codex compaction");
  expect(within(row).queryByRole("button")).toBeNull();
  expect(within(row).queryByTestId("agent-event-body")).toBeNull();
});

test("an event with no kind, or a kind this page does not know, draws as the card it always was", () => {
  const rows = drawnEvents(
    kindedEvent(1, "e:omp:old", undefined, "Oh My Pi hook context:", "The hook ran."),
    kindedEvent(2, "e:omp:new", "teammate", "A newer runtime:", "Its words.")
  );
  expect(rows).toHaveLength(2);
  for (const [row, source, body] of [
    [rows[0], "Oh My Pi hook context:", "The hook ran."],
    [rows[1], "A newer runtime:", "Its words."],
  ] as const) {
    if (row === undefined) throw new Error("no event row");
    expect(row).not.toHaveAttribute("data-event-kind");
    expect(row).toHaveClass("rounded-lg", "border");
    expect(within(row).getByTestId("agent-event-source").textContent).toBe(source);
    expect(within(row).getByTestId("agent-event-body").textContent).toBe(body);
    expect(within(row).queryByRole("button")).toBeNull();
  }
});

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

async function watchedTurn(viewport: IntersectionControl): Promise<Element> {
  const turn = screen.getByTestId("agent-reasoning").closest('[data-message-id="a40"]');
  if (turn === null) throw new Error("the reasoning is in no turn");
  await waitFor(() => expect(viewport.observed()).toContain(turn));
  return turn;
}

test("reasoning far above the newest screenful keeps its own text until its turn comes near the reader, while the answer beside it formats at once", async () => {
  const viewport = installIntersectionObserver();
  try {
    render(
      <Harness messages={[reasoningTurn(false, "Take the **left** path."), ...laterTurns()]} />
    );
    const body = screen
      .getByTestId("agent-reasoning")
      .querySelector<HTMLElement>(".dispatch-markdown");
    if (body === null) throw new Error("the reasoning draws no words");
    const turn = body.closest('[data-message-id="a40"]');
    if (turn === null) throw new Error("the reasoning is in no turn");
    await waitFor(() => expect(viewport.observed()).toContain(turn));
    expect(body).toHaveAttribute("data-markdown-held", "true");
    expect(body).toHaveAttribute("data-markdown-pending", "true");
    expect(body.textContent).toBe("Weighing **both** paths.");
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
    const turn = await watchedTurn(viewport);
    act(() => viewport.show(turn));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    act(() => viewport.hide(turn));
    const held = screen
      .getByTestId("agent-reasoning")
      .querySelector<HTMLElement>("[data-markdown-held]");
    expect(held?.textContent).toBe("Weighing **both** paths.");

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
    view.rerender(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const floored = [...viewport.children].filter(
      (child) =>
        child instanceof HTMLElement && child.style.getPropertyValue(LIVE_SCROLL_FLOOR) !== ""
    );
    expect(floored).toHaveLength(1);
    expect(floored[0]?.className).toContain(`var(${LIVE_SCROLL_FLOOR})`);
  } finally {
    view.unmount();
  }
});

test("a folded part stays folded as its turn leaves the band around the reader and comes back", async () => {
  const viewport = installIntersectionObserver();
  const user = userEvent.setup();
  try {
    render(<Harness messages={[reasoningTurn(false), ...laterTurns()]} />);
    const turn = await watchedTurn(viewport);
    act(() => viewport.show(turn));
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
    expect(held?.textContent).toBe("Weighing **both** paths.");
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
    const turn = screen.getByTestId("agent-reasoning").closest('[data-message-id="a40"]');
    if (turn === null) throw new Error("the reasoning is in no turn");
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
    const turn = screen.getByTestId("agent-reasoning").closest('[data-message-id="a40"]');
    if (turn === null) throw new Error("the reasoning is in no turn");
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
    const turn = await watchedTurn(viewport);
    const scroller = screen.getByTestId("agent-thread");
    act(() => viewport.away(turn, 1, scroller));
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));

    act(() => viewport.away(turn, 3, scroller));
    expect(reasoningHeld()).toBe(false);
    act(() => viewport.away(turn, 5, scroller));
    expect(reasoningHeld()).toBe(true);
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

    view.rerender(<Harness messages={[reasoningTurn(false, "Take the left path.")]} />);
    await waitFor(() => expect(reasoningWords()).toBe("Weighing both paths."));
    act(() => viewport.hide(turn));
    expect(reasoningHeld()).toBe(true);
  } finally {
    cleanup();
    viewport.restore();
  }
});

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

function reasoningHeld(): boolean {
  return screen.getByTestId("agent-reasoning").querySelector("[data-markdown-held]") !== null;
}

test("a held part whose turn comes near takes the view's own hold on the reader's line across its body's formatted paint, so the body keeps no place of its own", async () => {
  const viewport = installIntersectionObserver();
  const worker = installFakeParseWorker();
  const keeper = spyOn(readersPlace, "keepTheReadersPlace");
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
    const turn = await watchedTurn(viewport);
    act(() => viewport.show(turn));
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
    const turn = await watchedTurn(viewport);
    act(() => viewport.show(turn));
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
    const turn = await watchedTurn(viewport);
    act(() => viewport.show(turn));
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
