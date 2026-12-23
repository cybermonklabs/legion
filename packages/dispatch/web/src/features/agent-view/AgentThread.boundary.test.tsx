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
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import * as readersPlace from "../doc/readers-place";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { markdownWorkerThreshold } from "../refs/markdown-worker-threshold";
import { installFakeParseWorker, restoreParseWorker } from "../refs/parse-worker-fixture";
import { AgentThread, TOOL_TEXT_NAMES } from "./AgentThread";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";
import type { LivePlace } from "./live-views";
import { LIVE_SCROLL_FLOOR } from "./use-live-follow";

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

/** A runtime event as the thread holds it: a user message whose one part is the `agent-event`
 *  data part `toThreadMessages` reads the event's frame into. */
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

/** The reasoning turn's element, once the view watches whether it is near the reader. */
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
    // A turn that arrives while the reader follows the live end moves them to it, and the floor
    // keeps that range until the hook reconciles the end.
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

/** Whether the reasoning draws its held block in place of its body. */
function reasoningHeld(): boolean {
  return screen.getByTestId("agent-reasoning").querySelector("[data-markdown-held]") !== null;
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
