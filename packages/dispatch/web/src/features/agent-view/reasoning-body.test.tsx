import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  MessagePrimitive,
  type ThreadMessageLike,
  ThreadPrimitive,
  useAuiState,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, waitFor } from "@testing-library/react";
import { createContext, type ReactNode, useContext, useLayoutEffect, useMemo } from "react";

import { type PageTasks, stepPageTasks } from "../../__tests__/page-tasks";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { type NearCards, nearCardsStore } from "../../lib/near-cards";
import * as rum from "../../lib/rum";
import * as readersPlace from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { heldWords } from "../refs/held-text";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { markdownWorkerThreshold } from "../refs/markdown-worker-threshold";
import {
  flushTasks,
  installFakeParseWorker,
  restoreParseWorker,
} from "../refs/parse-worker-fixture";
import { ReasoningBody, ReasoningThread, ReasoningTurn, useColumnWidth } from "./reasoning-body";
import { heldLines } from "./turn-frames";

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

/** The held part's words, whose first line fits a desktop pane's column and wraps in a phone's,
 *  and the words its held block draws of them. */
const HELD = long("Held. Its first line runs to seventy characters, so a phone wraps it.");
const HELD_WORDS = heldWords(HELD);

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
  messages = MESSAGES,
  open = true,
  running = false,
}: {
  cards: NearCards;
  column?: HTMLElement | null;
  holdLine: () => () => void;
  messages?: ThreadMessageLike[];
  open?: boolean;
  running?: boolean;
}): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages,
    onNew: async () => undefined,
  });
  const width = useColumnWidth(column);
  const thread = useMemo(() => ({ holdLine, turns: cards, width }), [cards, holdLine, width]);
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <Open.Provider value={open}>
        <NewestRunning.Provider value={running}>
          <ReasoningThread.Provider value={thread}>
            <ThreadPrimitive.Messages
              components={{ AssistantMessage: Turn, UserMessage: () => null }}
            />
          </ReasoningThread.Provider>
        </NewestRunning.Provider>
        <FirstDraw />
      </Open.Provider>
    </AssistantRuntimeProvider>
  );
}

test("a held part holds the reader's line from its turn coming near until after its body's formatted paint, and keeps no place of its own", async () => {
  const worker = installFakeParseWorker();
  const keeper = spyOn(readersPlace, "keepTheReadersPlace");
  const cards = nearCardsStore();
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

    act(() => cards.cameNear("held"));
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

test("a held part whose formatted paint fails lets go of the reader's line", async () => {
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  const events: string[] = [];
  const holdLine = () => {
    events.push("hold");
    return () => events.push("release");
  };
  const view = render(<Thread cards={cards} holdLine={holdLine} />);
  const failure = new Error("The formatted paint failed");
  // The page's tasks are held only for the failing paint. The render has set the fake worker's
  // ready task on the real clock, and a clock installed before the first body would step
  // waitForRequests's flush ticks ahead of that task, so the first body's wait would end empty.
  let clock: PageTasks | undefined;
  try {
    await act(() => worker.waitForRequests(1));
    act(() => cards.cameNear("held"));
    expect(events).toEqual(["hold"]);
    await act(() => worker.answer(0));
    await act(() => worker.waitForRequests(2));
    clock = stepPageTasks();

    const body = view.container.querySelector<HTMLElement>("[data-markdown-source]");
    if (body === null) throw new Error("the held part shows no text of its own");
    const insert = spyOn(body, "insertBefore").mockImplementationOnce(() => {
      throw failure;
    });
    try {
      await expect(clock.land("answer 1", worker.answer(1))).rejects.toBe(failure);
    } finally {
      insert.mockRestore();
    }
    await act(async () => {});
    expect(events).toEqual(["hold", "release"]);
  } finally {
    clock?.restore();
    view.unmount();
  }
});

test("a held part whose sliced first paint fails while a newer answer waits keeps the reader's line until that answer's paint lands", async () => {
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  const events: string[] = [];
  const holdLine = () => {
    events.push("hold");
    return () => events.push("release");
  };
  // A list longer than one batch of nodes, which paints across tasks, and a shorter text. Two
  // other parts have the worker parse both first, so the held part's own frames of them are
  // answered from the parse cache in their commits, and no worker answer lands, nor steps the
  // page's tasks, between the sliced paint's start and its failure.
  const sliced = `Sliced.\n${"- a step of the reasoning\n".repeat(400)}`;
  const queued = long("Queued.");
  // The held part's first text is one no other part of this thread parses, so it shows that text
  // until its next frame is answered.
  const unparsed = long("Held, and parsed by no other part.");
  const heldAs = (text: string): ThreadMessageLike[] => [
    { content: [{ text, type: "reasoning" }], id: "held", role: "assistant" },
    ...MESSAGES.slice(1, -1),
    { content: [{ text: queued, type: "reasoning" }], id: "queued", role: "assistant" },
    { content: [{ text: sliced, type: "reasoning" }], id: "newest", role: "assistant" },
  ];
  const view = render(<Thread cards={cards} holdLine={holdLine} messages={heldAs(unparsed)} />);
  /** Whether `body` begins with `lead` and is drawn formatted, with nothing owed. */
  const formattedAs = (body: Element, lead: string) =>
    body.textContent?.startsWith(lead) === true &&
    !body.matches("[data-markdown-pending], [data-markdown-held], [data-markdown-source]");
  /** Whether some body that begins with `lead` is drawn formatted. */
  const formatted = (lead: string) =>
    [...view.container.querySelectorAll(".dispatch-markdown")].some((body) =>
      formattedAs(body, lead)
    );
  const failure = new Error("The sliced paint failed");
  // The page's tasks are held only from the held part's coming near on, so the worker's start and
  // the two answers that prime the cache run on the real clock.
  let clock: PageTasks | undefined;
  try {
    await act(() => worker.waitForRequests(1));
    await act(() => worker.answer(0));
    await waitFor(() => expect(formatted("Sliced.")).toBe(true));
    act(() => cards.cameNear("queued"));
    await act(() => worker.waitForRequests(2));
    await act(() => worker.answer(1));
    await waitFor(() => expect(formatted("Queued.")).toBe(true));
    await act(async () => {});
    expect(events).toEqual(["hold", "release"]);
    events.length = 0;
    clock = stepPageTasks();

    act(() => cards.cameNear("held"));
    expect(events).toEqual(["hold"]);
    const body = view.container.querySelector<HTMLElement>("[data-markdown-source]");
    if (body === null) throw new Error("the held part shows no text of its own");

    // The sliced paint stops at its first batch at the latest, so it is still running when the
    // queued text's frame is answered behind it.
    view.rerender(<Thread cards={cards} holdLine={holdLine} messages={heldAs(sliced)} />);
    expect(body).toHaveAttribute("data-markdown-pending", "true");
    view.rerender(<Thread cards={cards} holdLine={holdLine} messages={heldAs(queued)} />);
    expect(body.textContent?.startsWith("Queued.")).toBe(false);
    // The paint's next insert anywhere in the body throws, wherever its first step stopped: the
    // body's own children, or the list's items.
    const insertBefore = Node.prototype.insertBefore;
    let thrown = false;
    const insert = spyOn(Node.prototype, "insertBefore").mockImplementation(function <
      T extends Node,
    >(this: Node, node: T, child: Node | null): T {
      if (!thrown && body.contains(this)) {
        thrown = true;
        throw failure;
      }
      return insertBefore.call(this, node, child) as T;
    });
    try {
      expect(clock.stepUntilError()).toBe(failure);
    } finally {
      insert.mockRestore();
    }
    expect(body.textContent?.startsWith("Queued.")).toBe(false);
    await act(async () => {});
    expect(events).toEqual(["hold"]);

    clock.stepUntil(() => formattedAs(body, "Queued."));
    await act(async () => {});
    expect(events).toEqual(["hold", "release"]);
  } finally {
    clock?.restore();
    view.unmount();
  }
});

test("a held part whose turn comes near while the reader's own scroll may still be moving the page keeps its held block until that scroll ends", async () => {
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  // The follow hook's own watch, which the live view always holds.
  const stopWatching = watchTheReadersScroll(() => {});
  const view = render(<Thread cards={cards} holdLine={() => () => {}} />);

  try {
    await act(() => worker.waitForRequests(1));
    window.dispatchEvent(new Event("wheel"));
    expect(theReaderIsScrolling()).toBe(true);

    act(() => cards.cameNear("held"));
    expect(view.container.querySelector("[data-markdown-held]")?.textContent).toBe(HELD_WORDS);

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
  const cards = nearCardsStore();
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

    act(() => cards.wentFar("newest"));
    expect(held()).toBe(2);
    expect(events).toEqual([]);

    act(() => cards.cameNear("newest"));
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
  const cards = nearCardsStore();
  const events: string[] = [];
  const holdLine = () => {
    events.push("hold");
    return () => events.push("release");
  };
  const view = render(<Thread cards={cards} holdLine={holdLine} running />);

  try {
    act(() => cards.wentFar("newest"));
    expect(view.container.querySelectorAll("[data-markdown-held]")).toHaveLength(1);
    act(() => cards.cameNear("newest"));
    expect(events).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a part folded before its body paints lets go of the line once", async () => {
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  let released = 0;
  const holdLine = () => () => {
    released++;
  };
  const view = render(<Thread cards={cards} holdLine={holdLine} />);

  try {
    await act(() => worker.waitForRequests(1));
    act(() => cards.cameNear("held"));
    expect(released).toBe(0);

    view.rerender(<Thread cards={cards} holdLine={holdLine} open={false} />);
    expect(released).toBe(1);
    await act(() => worker.answer(0));
    expect(released).toBe(1);
  } finally {
    view.unmount();
  }
});

test("a part whose turn goes far again before its body's formatted paint lets go of the line as it is held again, and once", async () => {
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  let out = 0;
  const holdLine = () => {
    out++;
    return () => {
      out--;
    };
  };
  const view = render(<Thread cards={cards} holdLine={holdLine} />);

  await act(() => worker.waitForRequests(1));
  act(() => cards.cameNear("held"));
  expect(out).toBe(1);

  act(() => cards.wentFar("held"));
  expect(view.container.querySelectorAll("[data-markdown-held]")).toHaveLength(1);
  // The release waits a microtask, past the paint's own mutations.
  await act(async () => {});
  expect(out).toBe(0);
  await act(() => worker.answer(0));
  expect(out).toBe(0);
  // A held part paints no body, so a second release could come only as it unmounts.
  view.unmount();
  expect(out).toBe(0);
});

test("a part the reader is in, its turn gone far and brought back near, leaves no hold on the line out", async () => {
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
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
    act(() => cards.cameNear("held"));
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
    act(() => cards.wentFar("held"));
    expect(view.container.querySelectorAll("[data-markdown-held]")).toHaveLength(0);

    act(() => cards.cameNear("held"));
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
  const cards = nearCardsStore();
  firstDraw.length = 0;
  const view = render(<Thread cards={cards} holdLine={() => () => {}} />);

  try {
    await act(() => worker.waitForRequests(1));
    // No frame shows a held part's toggle over an empty block.
    expect(firstDraw).toEqual([{ held: HELD_WORDS, near: long("Newest.") }]);
  } finally {
    view.unmount();
  }
});

test("a held part's block draws its words without their Markdown marks, as a far turn's held form draws them", () => {
  const cards = nearCardsStore();
  const text = "Weighing **both** paths: `cache` first.";
  const view = render(
    <Thread
      cards={cards}
      holdLine={() => () => {}}
      messages={[
        { content: [{ text, type: "reasoning" }], id: "held", role: "assistant" },
        ...MESSAGES.slice(1, -1),
      ]}
    />
  );
  try {
    expect(view.container.querySelector("[data-markdown-held]")?.textContent).toBe(
      "Weighing both paths: cache first."
    );
  } finally {
    view.unmount();
  }
});

test("a part drawn outside a turn is never held, under a nearness that counts nothing near", () => {
  const cards = nearCardsStore();
  const view = render(
    <ReasoningThread.Provider value={{ holdLine: () => () => {}, turns: cards, width: null }}>
      <ReasoningBody text={"- one step\n- another step"} />
    </ReasoningThread.Provider>
  );

  try {
    expect(view.container.querySelector("[data-markdown-held]")).toBeNull();
    expect(view.container.querySelectorAll("li")).toHaveLength(2);
  } finally {
    view.unmount();
  }
});

test("a part whose turn comes near and goes far again while the worker parses another part's body never sends its own body to the worker", async () => {
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  const view = render(<Thread cards={cards} holdLine={() => () => {}} />);

  try {
    await act(() => worker.waitForRequests(1));
    act(() => cards.cameNear("held"));
    act(() => cards.wentFar("held"));
    expect(view.container.querySelector("[data-markdown-held]")?.textContent).toBe(HELD_WORDS);

    // The worker takes the next body only once it has answered the one it holds.
    await act(() => worker.answer(0));
    await act(() => flushTasks());
    expect(worker.requests.map(({ markdown }) => markdown.split("\n")[0])).toEqual(["Newest."]);
  } finally {
    view.unmount();
  }
});

test("a held part draws each reference the page's query cache names by that name, as its formatted body does", async () => {
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  cache.setQueryData(["issue-summary", "CORE-1"], {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Walk the notes",
  });
  const view = render(
    <Thread
      cards={cards}
      holdLine={() => () => {}}
      messages={[
        {
          content: [{ text: "See dispatch://CORE-1 today.", type: "reasoning" }],
          id: "held",
          role: "assistant",
        },
        ...MESSAGES.slice(1),
      ]}
    />,
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={cache}>{children}</QueryClientProvider>
      ),
    }
  );

  try {
    await act(() => worker.waitForRequests(1));
    expect(view.container.querySelector("[data-markdown-held]")?.textContent).toBe(
      "See CORE-1 today."
    );
  } finally {
    view.unmount();
  }
});

test("a held part draws a reference by its read's new answer once the read answers anew, while it stays held", async () => {
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const handbook = (name: string) => ({
    id: "artifact-1",
    kind: "doc",
    latest_version: 2,
    name,
    slug: "oncall-handbook",
  });
  cache.setQueryData(["doc-summary", "DEMO", "oncall-handbook"], handbook("On-call handbook"));
  const view = render(
    <Thread
      cards={cards}
      holdLine={() => () => {}}
      messages={[
        {
          content: [
            { text: "Read dispatch://DEMO/artifact/oncall-handbook first.", type: "reasoning" },
          ],
          id: "held",
          role: "assistant",
        },
        ...MESSAGES.slice(1),
      ]}
    />,
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={cache}>{children}</QueryClientProvider>
      ),
    }
  );

  try {
    await act(() => worker.waitForRequests(1));
    const held = () => view.container.querySelector("[data-markdown-held]")?.textContent;
    expect(held()).toBe("Read On-call handbook first.");
    act(() => {
      cache.setQueryData(["doc-summary", "DEMO", "oncall-handbook"], handbook("Runbook"));
    });
    expect(held()).toBe("Read Runbook first.");
  } finally {
    view.unmount();
  }
});

test("a finished open part marks its words for the display record, in its held block and in its formatted body", async () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  const view = render(<Thread cards={cards} holdLine={() => () => {}} />);

  try {
    await act(() => worker.waitForRequests(1));
    const block = view.container.querySelector("[data-markdown-held]");
    expect(block?.textContent).toBe(HELD_WORDS);
    expect(block).toHaveAttribute("elementtiming", "agent-live-content");

    act(() => cards.cameNear("held"));
    await act(() => worker.answer(0));
    await act(() => worker.waitForRequests(2));
    await act(() => worker.answer(1));
    const words = await waitFor(() => {
      const first = [...view.container.querySelectorAll("p")].find((each) =>
        each.textContent?.startsWith("Held. Its first line")
      );
      if (first === undefined) throw new Error("the held part's body is not formatted");
      return first;
    });
    expect(words).toHaveAttribute("elementtiming", "agent-live-content");
  } finally {
    view.unmount();
    tracking.mockRestore();
  }
});

test("a held block's estimate counts one line for an empty text and each line, a blank one too, and none for a final line break", () => {
  expect(heldLines("", DESKTOP_COLUMN)).toBe(1);
  expect(heldLines("one\ntwo\nthree", DESKTOP_COLUMN)).toBe(3);
  expect(heldLines("one\n\nthree", DESKTOP_COLUMN)).toBe(3);
  expect(heldLines("one\ntwo\nthree\n", DESKTOP_COLUMN)).toBe(3);
  expect(heldLines("one\n\n", DESKTOP_COLUMN)).toBe(2);
});

test("a held block's estimate wraps each line at as many characters of Inter's average width at 12 px as its column's width holds: 97 in a desktop pane's, 63 in a phone's", () => {
  expect(heldLines("x".repeat(97), DESKTOP_COLUMN)).toBe(1);
  expect(heldLines("x".repeat(98), DESKTOP_COLUMN)).toBe(2);
  expect(heldLines("x".repeat(63), PHONE_COLUMN)).toBe(1);
  expect(heldLines("x".repeat(64), PHONE_COLUMN)).toBe(2);
  const line = "x".repeat(70);
  expect(heldLines(line, DESKTOP_COLUMN)).toBe(1);
  expect(heldLines(line, PHONE_COLUMN)).toBe(2);
  expect(heldLines(`${line}\n${line}`, PHONE_COLUMN)).toBe(4);
  expect(heldLines("x".repeat(200), PHONE_COLUMN)).toBe(4);
  expect(heldLines("x".repeat(200), DESKTOP_COLUMN)).toBe(3);
});

test("a held block's estimate wraps at the width of the column the thread measures, from the first draw and after the column widens", async () => {
  const sizes = installResizeObserver();
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  const column = document.createElement("div");
  let width = PHONE_COLUMN;
  Object.defineProperty(column, "clientWidth", { get: () => width });
  const view = render(<Thread cards={cards} column={column} holdLine={() => () => {}} />);
  const height = () =>
    view.container
      .querySelector<HTMLElement>("[data-markdown-held]")
      ?.style.getPropertyValue("--held-height");

  try {
    await act(() => worker.waitForRequests(1));
    // The first line wraps in a phone's column.
    const desktop = heldLines(HELD, DESKTOP_COLUMN);
    expect(height()).toBe(`${desktop + 1}lh`);

    width = DESKTOP_COLUMN;
    sizes.resize(column);
    expect(height()).toBe(`${desktop}lh`);
  } finally {
    view.unmount();
    sizes.restore();
  }
});

test("a part whose words changed after its body drew is held again at the estimate of its words, not the height it drew", async () => {
  const sizes = installResizeObserver();
  const worker = installFakeParseWorker();
  const cards = nearCardsStore();
  const column = document.createElement("div");
  Object.defineProperty(column, "clientWidth", { get: () => DESKTOP_COLUMN });
  const view = render(<Thread cards={cards} column={column} holdLine={() => () => {}} />);
  const height = () =>
    view.container
      .querySelector<HTMLElement>("[data-markdown-held]")
      ?.style.getPropertyValue("--held-height");
  const grown = `${HELD}\n\nThen a second paragraph the session wrote after the body drew.`;
  try {
    await act(() => worker.waitForRequests(1));
    const block = view.container.querySelector("[data-markdown-held]");
    if (block === null) throw new Error("the far part is not held");
    act(() => cards.cameNear("held"));
    // The body drew 240 px tall in the desktop column.
    block.getBoundingClientRect = () => new DOMRect(0, 0, DESKTOP_COLUMN, 240);
    act(() => cards.wentFar("held"));
    expect(height()).toBe("240px");

    view.rerender(
      <Thread
        cards={cards}
        column={column}
        holdLine={() => () => {}}
        messages={[
          { content: [{ text: grown, type: "reasoning" }], id: "held", role: "assistant" },
          ...MESSAGES.slice(1),
        ]}
      />
    );
    expect(height()).toBe(`${heldLines(grown, DESKTOP_COLUMN)}lh`);
  } finally {
    view.unmount();
    sizes.restore();
  }
});
