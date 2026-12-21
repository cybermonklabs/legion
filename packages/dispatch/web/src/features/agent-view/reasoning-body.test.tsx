import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  MessagePrimitive,
  type ThreadMessageLike,
  ThreadPrimitive,
  useAuiState,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import { act, cleanup, waitFor } from "@testing-library/react";
import { createContext, type ReactNode, useContext, useLayoutEffect, useMemo } from "react";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import type { NearCards } from "../../lib/near-cards";
import * as readersPlace from "../doc/readers-place";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { markdownWorkerThreshold } from "../refs/markdown-worker-threshold";
import { installFakeParseWorker, restoreParseWorker } from "../refs/parse-worker-fixture";
import { heldLines, NearTurns, ReadersLine, ReasoningBody, ReasoningTurn } from "./reasoning-body";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  cleanup();
  restoreParseWorker();
});

/** Reasoning long enough for the parse worker, so its body paints after the commit it mounts in;
 *  each part's its own, since one text is one parse however many parts draw it. */
function long(lead: string): string {
  return `${lead}\n${"- a step of the reasoning\n".repeat(Math.ceil(markdownWorkerThreshold / 26) + 20)}`;
}

/** `held`, far above the newest screenful, and then 24 turns, the newest of which reasons too. */
const MESSAGES: ThreadMessageLike[] = [
  { content: [{ text: long("Held."), type: "reasoning" }], id: "held", role: "assistant" },
  ...Array.from({ length: 23 }, (_, index) => ({
    content: [{ text: `Turn ${index}.`, type: "text" as const }],
    id: `u${index}`,
    role: "user" as const,
  })),
  { content: [{ text: long("Newest."), type: "reasoning" }], id: "newest", role: "assistant" },
];

/** Whether the parts are open: a fold draws no words, as every reasoning element of the thread. */
const Open = createContext(true);

function Part({ text }: { text: string }): ReactNode {
  return useContext(Open) ? <ReasoningBody text={text} /> : null;
}

/** What the held part's block and the near part's body hold in the commit that first draws the
 *  thread. */
const firstDraw: { held: string | null; near: string | null }[] = [];

function FirstDraw(): null {
  useLayoutEffect(() => {
    firstDraw.push({
      held: document.querySelector("[data-markdown-held]")?.textContent ?? null,
      near:
        document.querySelector(".dispatch-markdown:not([data-markdown-held])")?.textContent ?? null,
    });
  }, []);
  return null;
}

/** A turn as the view draws one: its parts read the turn's key, and only `newest` is one of the
 *  newest screenful. */
function Turn(): ReactNode {
  const turn = useAuiState((state) => state.message.id);
  const facts = useMemo(() => ({ newest: turn === "newest", running: false, turn }), [turn]);
  return (
    <ReasoningTurn.Provider value={facts}>
      <MessagePrimitive.Root>
        <MessagePrimitive.Parts components={{ Reasoning: Part }} />
      </MessagePrimitive.Root>
    </ReasoningTurn.Provider>
  );
}

function Thread({
  cards,
  holdLine,
  open = true,
}: {
  cards: NearCards;
  holdLine: () => () => void;
  open?: boolean;
}): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages: MESSAGES,
    onNew: async () => undefined,
  });
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <Open.Provider value={open}>
        <NearTurns.Provider value={cards}>
          <ReadersLine.Provider value={holdLine}>
            <ThreadPrimitive.Messages
              components={{ AssistantMessage: Turn, UserMessage: () => null }}
            />
          </ReadersLine.Provider>
        </NearTurns.Provider>
        <FirstDraw />
      </Open.Provider>
    </AssistantRuntimeProvider>
  );
}

/** The thread's nearness, which a row moves by hand: a turn is near once `comeNear` names it. */
function nearCards(): { cards: NearCards; comeNear: (id: string) => void } {
  const near = new Set<string>();
  const listeners = new Map<string, Set<() => void>>();
  return {
    cards: {
      keep: (id) => near.add(id),
      near: (id) => near.has(id),
      subscribe: (id, listener) => {
        const each = listeners.get(id) ?? new Set();
        each.add(listener);
        listeners.set(id, each);
        return () => each.delete(listener);
      },
      watches: true,
    },
    comeNear: (id) => {
      near.add(id);
      for (const listener of [...(listeners.get(id) ?? [])]) listener();
    },
  };
}

test("a held part holds the reader's line from its turn coming near until after its body's formatted paint, and keeps no place of its own", async () => {
  const worker = installFakeParseWorker();
  const keeper = spyOn(readersPlace, "keepTheReadersPlace");
  const { cards, comeNear } = nearCards();
  const events: string[] = [];
  const holdLine = () => {
    events.push(document.querySelector("[data-markdown-held]") === null ? "hold, swapped" : "hold");
    return () => events.push("release");
  };
  const view = render(<Thread cards={cards} holdLine={holdLine} />);

  try {
    // The newest turn's part is near from its first draw; the other draws its own text, held.
    await act(() => worker.waitForRequests(1));
    expect(view.container.querySelectorAll("[data-markdown-held]")).toHaveLength(1);
    expect(events).toEqual([]);

    act(() => comeNear("held"));
    expect(events).toEqual(["hold"]);
    expect(view.container.querySelector("[data-markdown-held]")).toBeNull();

    // The newest part, which drew with no hold, keeps the reader's place across its own late
    // paint; the worker takes the held part's body next.
    expect(keeper).not.toHaveBeenCalled();
    await act(() => worker.answer(0));
    await waitFor(() => expect(keeper).toHaveBeenCalledTimes(1));
    await act(() => worker.waitForRequests(2));

    // The line is let go only once the follow hook has answered the paint's own mutations, and
    // the body that formats under it keeps no place of its own.
    const painted = new MutationObserver(() => {
      if (!events.includes("painted")) events.push("painted");
    });
    painted.observe(view.container, { childList: true, subtree: true });
    await act(() => worker.answer(1));
    await waitFor(() => expect(events).toContain("release"));
    painted.disconnect();
    expect(events).toEqual(["hold", "painted", "release"]);
    expect(keeper).toHaveBeenCalledTimes(1);
  } finally {
    keeper.mockRestore();
    view.unmount();
  }
});

test("a part folded before its body paints lets go of the line once", async () => {
  const worker = installFakeParseWorker();
  const { cards, comeNear } = nearCards();
  let released = 0;
  const holdLine = () => () => {
    released++;
  };
  const view = render(<Thread cards={cards} holdLine={holdLine} />);

  try {
    await act(() => worker.waitForRequests(1));
    act(() => comeNear("held"));
    expect(released).toBe(0);

    view.rerender(<Thread cards={cards} holdLine={holdLine} open={false} />);
    expect(released).toBe(1);
    await act(() => worker.answer(0));
    expect(released).toBe(1);
  } finally {
    view.unmount();
  }
});

test("a held part draws its words after the commit that mounts it, and a near one at once", async () => {
  const worker = installFakeParseWorker();
  const { cards } = nearCards();
  firstDraw.length = 0;
  const view = render(<Thread cards={cards} holdLine={() => () => {}} />);

  try {
    await act(() => worker.waitForRequests(1));
    // The thread's first commit holds the held part's block with none of its words, so a page of
    // earlier turns paints with no text of theirs to lay out, while the near part shows its own.
    expect(firstDraw).toEqual([{ held: "", near: long("Newest.") }]);
    await waitFor(() =>
      expect(view.container.querySelector("[data-markdown-held]")?.textContent).toBe(long("Held."))
    );
  } finally {
    view.unmount();
  }
});

test("a held block's estimate counts one line for an empty text and each short line, none for a final line break, and each wrap of a long line", () => {
  expect(heldLines("")).toBe(1);
  expect(heldLines("one\ntwo\nthree")).toBe(3);
  expect(heldLines("one\ntwo\nthree\n")).toBe(3);
  // 95 characters a line: a line of 95 fits, one of 96 wraps once, one of 191 twice.
  expect(heldLines("x".repeat(95))).toBe(1);
  expect(heldLines("x".repeat(96))).toBe(2);
  expect(heldLines("x".repeat(191))).toBe(3);
});

test("a held block's layout waits until it nears the screen, at its estimated height, and the formatted body's does not", async () => {
  const worker = installFakeParseWorker();
  const { cards, comeNear } = nearCards();
  const view = render(<Thread cards={cards} holdLine={() => () => {}} />);

  try {
    await act(() => worker.waitForRequests(1));
    const block = view.container.querySelector<HTMLElement>("[data-markdown-held]");
    if (block === null) throw new Error("no held block");
    expect(block.style.getPropertyValue("content-visibility")).toBe("auto");
    expect(block.style.getPropertyValue("contain-intrinsic-block-size")).toBe(
      `auto ${heldLines(long("Held."))}lh`
    );

    // The swap keeps the part's element, which then holds the formatted body.
    act(() => comeNear("held"));
    expect(view.container.querySelector("[data-markdown-held]")).toBeNull();
    expect(block.isConnected).toBe(true);
    expect(block.style.getPropertyValue("content-visibility")).toBe("");
    expect(block.style.getPropertyValue("contain-intrinsic-block-size")).toBe("");
  } finally {
    view.unmount();
  }
});
