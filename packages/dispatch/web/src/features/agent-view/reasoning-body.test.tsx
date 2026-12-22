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
import { installResizeObserver } from "../../__tests__/scroll-box";
import type { NearCards } from "../../lib/near-cards";
import * as readersPlace from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { markdownWorkerThreshold } from "../refs/markdown-worker-threshold";
import { installFakeParseWorker, restoreParseWorker } from "../refs/parse-worker-fixture";
import {
  heldLines,
  NearTurns,
  ReadersLine,
  ReasoningBody,
  ReasoningColumn,
  ReasoningTurn,
} from "./reasoning-body";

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

/** The held part's words, whose first line fits a desktop pane's column and wraps in a phone's. */
const HELD = long("Held. Its first line runs to seventy characters, so a phone wraps it.");

/** The column a 390 px phone's live view draws its turns in, and a desktop pane's. */
const PHONE_COLUMN = 362;
const DESKTOP_COLUMN = 560;

/** `held`, far above the newest screenful, and then 24 turns, the newest of which reasons too. */
const MESSAGES: ThreadMessageLike[] = [
  { content: [{ text: HELD, type: "reasoning" }], id: "held", role: "assistant" },
  ...Array.from({ length: 23 }, (_, index) => ({
    content: [{ text: `Turn ${index}.`, type: "text" as const }],
    id: `u${index}`,
    role: "user" as const,
  })),
  { content: [{ text: long("Newest."), type: "reasoning" }], id: "newest", role: "assistant" },
];

/** Whether the parts are open: a fold draws no words, as every reasoning element of the thread. */
const Open = createContext(true);

/** Whether the session still writes the newest turn. */
const NewestRunning = createContext(false);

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
  const runningNewest = useContext(NewestRunning);
  const facts = useMemo(
    () => ({ newest: turn === "newest", running: runningNewest && turn === "newest", turn }),
    [runningNewest, turn]
  );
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
  column = null,
  holdLine,
  open = true,
  running = false,
}: {
  cards: NearCards;
  column?: HTMLElement | null;
  holdLine: () => () => void;
  open?: boolean;
  running?: boolean;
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
        <NewestRunning.Provider value={running}>
          <NearTurns.Provider value={cards}>
            <ReadersLine.Provider value={holdLine}>
              <ReasoningColumn element={column}>
                <ThreadPrimitive.Messages
                  components={{ AssistantMessage: Turn, UserMessage: () => null }}
                />
              </ReasoningColumn>
            </ReadersLine.Provider>
          </NearTurns.Provider>
        </NewestRunning.Provider>
        <FirstDraw />
      </Open.Provider>
    </AssistantRuntimeProvider>
  );
}

/** The thread's nearness, which a row moves by hand: a turn is near once `comeNear` names it,
 *  and far again, let go as a band lets a card go, once `goFar` does. */
function nearCards(): {
  cards: NearCards;
  comeNear: (id: string) => void;
  goFar: (id: string) => void;
} {
  const near = new Set<string>();
  const released = new Set<string>();
  const listeners = new Map<string, Set<() => void>>();
  const tell = (id: string) => {
    for (const listener of [...(listeners.get(id) ?? [])]) listener();
  };
  return {
    cards: {
      keep: (id) => {
        if (!released.has(id)) near.add(id);
      },
      near: (id) => near.has(id),
      released: (id) => released.has(id),
      subscribe: (id, listener) => {
        const each = listeners.get(id) ?? new Set();
        each.add(listener);
        listeners.set(id, each);
        return () => each.delete(listener);
      },
      watches: true,
    },
    comeNear: (id) => {
      released.delete(id);
      near.add(id);
      tell(id);
    },
    goFar: (id) => {
      near.delete(id);
      released.add(id);
      tell(id);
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

test("a held part whose turn comes near while the reader's own scroll may still be moving the page keeps its held block until that scroll ends", async () => {
  const worker = installFakeParseWorker();
  const { cards, comeNear } = nearCards();
  // The follow hook's own watch, which the live view always holds.
  const stopWatching = watchTheReadersScroll(() => {});
  const view = render(<Thread cards={cards} holdLine={() => () => {}} />);

  try {
    await act(() => worker.waitForRequests(1));
    window.dispatchEvent(new Event("wheel"));
    expect(theReaderIsScrolling()).toBe(true);

    act(() => comeNear("held"));
    expect(view.container.querySelector("[data-markdown-held]")?.textContent).toBe(HELD);

    // Two frames with no scroll end the reader's scroll, and the body swaps in then.
    await waitFor(() => expect(theReaderIsScrolling()).toBe(false));
    await waitFor(() => expect(view.container.querySelector("[data-markdown-held]")).toBeNull());
  } finally {
    view.unmount();
    stopWatching();
  }
});

test("a newest part the band let go holds the reader's line as its turn comes back near, until after its body's formatted paint", async () => {
  const worker = installFakeParseWorker();
  const { cards, comeNear, goFar } = nearCards();
  const events: string[] = [];
  const holdLine = () => {
    events.push("hold");
    return () => events.push("release");
  };
  const view = render(<Thread cards={cards} holdLine={holdLine} />);
  const held = () => view.container.querySelectorAll("[data-markdown-held]").length;

  try {
    await act(() => worker.waitForRequests(1));
    await act(() => worker.answer(0));
    expect(held()).toBe(1);

    act(() => goFar("newest"));
    expect(held()).toBe(2);
    expect(events).toEqual([]);

    act(() => comeNear("newest"));
    expect(events).toEqual(["hold"]);
    expect(held()).toBe(1);
    // The body draws the parse it was answered before, and lets go after that paint.
    await waitFor(() => expect(events).toEqual(["hold", "release"]));
  } finally {
    view.unmount();
  }
});

test("a part still being written takes no hold on the reader's line as its turn comes back near, since its body never left", async () => {
  installFakeParseWorker();
  const { cards, comeNear, goFar } = nearCards();
  const events: string[] = [];
  const holdLine = () => {
    events.push("hold");
    return () => events.push("release");
  };
  const view = render(<Thread cards={cards} holdLine={holdLine} running />);

  try {
    act(() => goFar("newest"));
    expect(view.container.querySelectorAll("[data-markdown-held]")).toHaveLength(1);
    act(() => comeNear("newest"));
    expect(events).toEqual([]);
  } finally {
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

test("a part the reader is in, its turn gone far and brought back near, leaves no hold on the line out", async () => {
  const worker = installFakeParseWorker();
  const { cards, comeNear, goFar } = nearCards();
  let out = 0;
  const holdLine = () => {
    out++;
    let held = true;
    return () => {
      if (!held) return;
      held = false;
      out--;
    };
  };
  const selection = document.getSelection();
  if (selection === null) throw new Error("the document has no selection");
  const view = render(<Thread cards={cards} holdLine={holdLine} />);

  try {
    await act(() => worker.waitForRequests(1));
    act(() => comeNear("held"));
    await act(() => worker.answer(0));
    await act(() => worker.waitForRequests(2));
    await act(() => worker.answer(1));
    await waitFor(() => expect(out).toBe(0));

    // The reader selects words of the held part's formatted body, so its turn going far keeps
    // the body drawn, and coming near again swaps nothing.
    const words = [...view.container.querySelectorAll("p")].find((each) =>
      each.textContent?.startsWith("Held. Its first line")
    );
    if (words === undefined) throw new Error("the held part's body is not formatted");
    const range = document.createRange();
    range.selectNodeContents(words);
    selection.removeAllRanges();
    selection.addRange(range);
    act(() => goFar("held"));
    expect(view.container.querySelectorAll("[data-markdown-held]")).toHaveLength(0);

    act(() => comeNear("held"));
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    expect(out).toBe(0);
  } finally {
    selection.removeAllRanges();
    view.unmount();
  }
});

test("a held part shows its words in the commit that mounts it, as a near one does", async () => {
  const worker = installFakeParseWorker();
  const { cards } = nearCards();
  firstDraw.length = 0;
  const view = render(<Thread cards={cards} holdLine={() => () => {}} />);

  try {
    await act(() => worker.waitForRequests(1));
    // No frame shows a held part's toggle over an empty block.
    expect(firstDraw).toEqual([{ held: HELD, near: long("Newest.") }]);
  } finally {
    view.unmount();
  }
});

test("a held block's estimate counts one line for an empty text and each line, a blank one too, and none for a final line break", () => {
  expect(heldLines("", DESKTOP_COLUMN)).toBe(1);
  expect(heldLines("one\ntwo\nthree", DESKTOP_COLUMN)).toBe(3);
  expect(heldLines("one\n\nthree", DESKTOP_COLUMN)).toBe(3);
  expect(heldLines("one\ntwo\nthree\n", DESKTOP_COLUMN)).toBe(3);
  expect(heldLines("one\n\n", DESKTOP_COLUMN)).toBe(2);
});

test("a held block's estimate wraps each line at as many characters as its column's width holds", () => {
  const line = "x".repeat(70);
  expect(heldLines(line, DESKTOP_COLUMN)).toBe(1);
  expect(heldLines(line, PHONE_COLUMN)).toBe(2);
  expect(heldLines(`${line}\n${line}`, PHONE_COLUMN)).toBe(4);
  expect(heldLines("x".repeat(200), PHONE_COLUMN)).toBe(4);
  expect(heldLines("x".repeat(200), DESKTOP_COLUMN)).toBe(3);
});

/** Each element of `root` whose layout waits until it nears the screen, with the height its box
 *  holds whatever its words draw to (`--held-height`): none where its words are not clipped to
 *  that height. */
function skippedLayouts(root: HTMLElement): { text: string; size: string }[] {
  return Array.from(root.querySelectorAll<HTMLElement>("*"))
    .filter((element) => element.style.getPropertyValue("content-visibility") === "auto")
    .map((element) => ({
      size:
        element.classList.contains("h-(--held-height)") &&
        element.classList.contains("overflow-hidden")
          ? element.style.getPropertyValue("--held-height")
          : "none",
      text: element.textContent ?? "",
    }));
}

test("only a held block's layout waits until it nears the screen, its box the estimate's height with its words clipped to it, so laying them out moves nothing", async () => {
  const worker = installFakeParseWorker();
  const { cards, comeNear } = nearCards();
  const view = render(<Thread cards={cards} holdLine={() => () => {}} />);

  try {
    await act(() => worker.waitForRequests(1));
    expect(skippedLayouts(view.container)).toEqual([
      { size: `${heldLines(HELD, null)}lh`, text: HELD },
    ]);

    act(() => comeNear("held"));
    expect(view.container.querySelector("[data-markdown-held]")).toBeNull();
    expect(skippedLayouts(view.container)).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a held block's estimate wraps at the width of the column the thread measures, from the first draw and after the column widens", async () => {
  const sizes = installResizeObserver();
  const worker = installFakeParseWorker();
  const { cards } = nearCards();
  const column = document.createElement("div");
  let width = PHONE_COLUMN;
  Object.defineProperty(column, "clientWidth", { get: () => width });
  const view = render(<Thread cards={cards} column={column} holdLine={() => () => {}} />);
  const size = () => skippedLayouts(view.container).map((layout) => layout.size);

  try {
    await act(() => worker.waitForRequests(1));
    // The first line wraps in a phone's column.
    const desktop = heldLines(HELD, DESKTOP_COLUMN);
    expect(size()).toEqual([`${desktop + 1}lh`]);

    width = DESKTOP_COLUMN;
    sizes.resize(column);
    expect(size()).toEqual([`${desktop}lh`]);
  } finally {
    view.unmount();
    sizes.restore();
  }
});

test("a part held again takes the height its body drew while the column keeps the width it drew at, and the estimate at any other width", async () => {
  const sizes = installResizeObserver();
  const worker = installFakeParseWorker();
  const { cards, comeNear, goFar } = nearCards();
  const column = document.createElement("div");
  let width = DESKTOP_COLUMN;
  Object.defineProperty(column, "clientWidth", { get: () => width });
  const view = render(<Thread cards={cards} column={column} holdLine={() => () => {}} />);
  const size = () => skippedLayouts(view.container).map((layout) => layout.size);

  try {
    await act(() => worker.waitForRequests(1));
    const block = view.container.querySelector("[data-markdown-held]");
    if (block === null) throw new Error("the far part is not held");
    act(() => comeNear("held"));
    expect(size()).toEqual([]);
    // The body drew 240 px tall in the desktop column.
    block.getBoundingClientRect = () => new DOMRect(0, 0, DESKTOP_COLUMN, 240);

    act(() => goFar("held"));
    expect(size()).toEqual(["240px"]);

    width = PHONE_COLUMN;
    sizes.resize(column);
    expect(size()).toEqual([`${heldLines(HELD, PHONE_COLUMN)}lh`]);

    width = DESKTOP_COLUMN;
    sizes.resize(column);
    expect(size()).toEqual(["240px"]);
  } finally {
    view.unmount();
    sizes.restore();
  }
});
