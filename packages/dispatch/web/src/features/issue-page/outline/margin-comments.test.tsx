import { afterEach, beforeAll, describe, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../../__tests__/comment-fixture";
import { newQueryClient, signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import type { Comment } from "../../../api/types";
import { saveCommentEdit } from "../../conversation/send-request";
import type { Thread } from "../../margin/useMarginItems";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { BodyFrame, useBodyFrame } from "../body-frame/BodyFrame";
import {
  ALLOCATED_WIDE_MARGIN_PX,
  bodyFrameLayout,
  CONTENTS_FRAME_CLASS,
  CONTENTS_MAX_WIDTH_PX,
  CONTENTS_MIN_WIDTH_PX,
} from "../body-frame/body-frame";
import {
  type MarginThreadCardProps,
  type MarginThreadEntry,
  MarginThreads,
  ReaderTextCommentLink,
  ThreadQuote,
} from "../body-frame/MarginThreads";
import {
  readTextCommentSelection,
  TextCommentComposer,
  type TextCommentComposerProps,
  type TextCommentSend,
  type TextCommentSendAnswer,
} from "../body-frame/TextCommentComposer";
import {
  admitTextSelection,
  type CommentComposerResult,
  canCommentOnNode,
  commentComposerReducer,
  EMPTY_COMMENT_COMPOSER,
  formatThreadQuote,
  layoutMarginThreads,
  placeTextCommentThreads,
  readerCommentsInTreeOrder,
  resolveTextCommentRoute,
  type TextCommentSelection,
  textCommentPlacement,
} from "../body-frame/text-comments";
import { MemoSurface } from "./MemoSurface";
import { commentTargets } from "./node-kind-tables";
import { type CanonicalTreeRead, type OutlineNode, projectOutline } from "./outline-source";

// Unit geometry controls the allocation, not window breakpoints. The browser BF/MT rows own
// real CSS rectangles, physical overflow and the contract-derived 1280/928 equal-frame pair.
const views: RenderResult[] = [];
const clients: QueryClient[] = [];
const restores: (() => void)[] = [];
const READY = { anchorReady: true, composerAvailable: true } as const;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  for (const view of views.splice(0)) view.unmount();
  for (const client of clients.splice(0)) client.clear();
  for (const restore of restores.splice(0).reverse()) restore();
  document.getSelection()?.removeAllRanges();
});

function frameGeometry(initial: number) {
  let width = initial;
  const originalObserver = globalThis.ResizeObserver;
  const observers = new Set<FrameObserver>();
  class FrameObserver implements ResizeObserver {
    readonly callback: ResizeObserverCallback;
    readonly targets = new Set<Element>();
    constructor(callback: ResizeObserverCallback) {
      this.callback = callback;
      observers.add(this);
    }
    observe(element: Element): void {
      this.targets.add(element);
    }
    unobserve(element: Element): void {
      this.targets.delete(element);
    }
    disconnect(): void {
      this.targets.clear();
      observers.delete(this);
    }
  }
  globalThis.ResizeObserver = FrameObserver;
  const originalRect = HTMLElement.prototype.getBoundingClientRect;
  const rect = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    if (this.hasAttribute("data-body-frame")) return new DOMRect(0, 0, width, 900);
    if (this.firstElementChild?.hasAttribute("data-margin-item")) {
      return new DOMRect(0, 0, 280, 120);
    }
    return originalRect.call(this);
  });
  restores.push(() => {
    rect.mockRestore();
    globalThis.ResizeObserver = originalObserver;
  });
  return {
    resize(next: number) {
      act(() => {
        width = next;
        for (const observer of [...observers]) observer.callback([], observer);
      });
    },
  };
}

function renderPage(children: ReactNode): RenderResult {
  const client = signedInAsReader(newQueryClient());
  clients.push(client);
  const view = render(children, {
    wrapper: ({ children }) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      </MemoryRouter>
    ),
  });
  views.push(view);
  return view;
}

function pressKey(target: EventTarget, key: string, modifiers: KeyboardEventInit = {}): void {
  act(() => {
    target.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...modifiers })
    );
  });
}

function node(id: string, kind = "requirement", overrides: Partial<OutlineNode> = {}): OutlineNode {
  return {
    attributes: {},
    author: [{ id: "alice", kind: "user" }],
    id,
    kind: "block",
    made_at: null,
    parent: { id: "FRAME-1", kind: "issue" },
    rank: null,
    role: "tree",
    state: "live",
    supertag: kind,
    text: "Amber quoted words. Birch second sentence. Cedar third sentence.",
    visibility: "project",
    ...overrides,
  };
}

function page(nodes: readonly OutlineNode[]): CanonicalTreeRead {
  return {
    comments_before: null,
    converted: true,
    cursor: null,
    document_nodes: [],
    documents: {},
    issue: "FRAME-1",
    nodes,
    remaining: 0,
    tuples: [],
  };
}

function thread(id: string, overrides: Partial<Comment> = {}): Thread {
  const root: Comment = {
    ...commentDeliveryFields(),
    anchor: {
      artifact_id: "spec-id",
      block_id: "statement",
      mark_id: id,
      orphaned: false,
      quote: "Amber quoted words.",
      version: 1,
    },
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body: `Whole root ${id}.`,
    created_at: "2026-12-10T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "FRAME-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...overrides,
  };
  return {
    anchor: root.anchor,
    key: root.id,
    lastReplyAt: undefined,
    replies: [],
    resolved: root.resolved,
    root: { comment: root, kind: "comment" },
  };
}

function entry(id: string, overrides: Partial<MarginThreadEntry> = {}): MarginThreadEntry {
  return {
    nodeId: "node-1",
    nodeTop: 0,
    parentId: "FRAME-1",
    quoteTop: 20,
    rootKind: "comment",
    thread: thread(id),
    ...overrides,
  };
}

function cardProps(): MarginThreadCardProps {
  return {
    actionFailure: undefined,
    artifactSlug: "spec",
    editingCommentId: undefined,
    hovered: false,
    isClosed: false,
    onAction: () => {},
    onEdit: saveCommentEdit,
    onEditingChange: () => {},
    onRetryAction: () => {},
    onToggle: () => {},
    owner: { key: "FRAME-1", kind: "issue" },
    pendingAction: false,
    savingCommentEditId: undefined,
    viewerLogin: "alice",
  };
}

function FrameReading(): ReactNode {
  const frame = useBodyFrame();
  return <output data-testid="frame-reading">{JSON.stringify(frame)}</output>;
}

const TARGET = node("node-1");
const SELECTION: TextCommentSelection = {
  end: 18,
  nodeId: TARGET.id,
  occurrence: 0,
  quote: "Amber quoted words",
  start: 0,
  target: { kind: "node", nodeId: TARGET.id },
};
const OPEN = { id: "selection-1", kind: "comment", selection: SELECTION } as const;

function ComposerSurface({
  targetNode = TARGET,
  ...props
}: Partial<TextCommentComposerProps> & { readonly targetNode?: OutlineNode }): ReactNode {
  const wordsRef = useRef<HTMLDivElement>(null);
  return (
    <div data-node-id={targetNode.id} data-node-row="" data-testid={targetNode.id} tabIndex={-1}>
      <div data-node-words="" ref={wordsRef}>
        {targetNode.text}
      </div>
      <TextCommentComposer
        node={targetNode}
        onSend={async () => ({ id: "sent-1", kind: "accepted", quoteKept: true })}
        readiness={READY}
        target={{ kind: "node", nodeId: targetNode.id }}
        wordsRef={wordsRef}
        {...props}
      />
    </div>
  );
}

function MemoComments(): ReactNode {
  const wrapper = useRef<HTMLDivElement>(null);
  const wordsRef = useRef<HTMLElement | null>(null);
  const [surface, setSurface] = useState<HTMLElement>();
  const [focused, setFocused] = useState<string>();
  const [memo] = useState(() => node("memo", "memo", { memo: true, text: "Birch memo sentence." }));
  const [memoThread] = useState(() => entry("memo-thread", { nodeId: memo.id }));
  useLayoutEffect(() => {
    const element = wrapper.current?.querySelector<HTMLElement>("[data-memo-surface]");
    if (element == null) return;
    wordsRef.current = element.querySelector<HTMLElement>("[data-node-words]");
    setSurface(element);
  }, []);
  return (
    <BodyFrame>
      <aside data-testid="issue-contents">
        <div ref={wrapper}>
          <MemoSurface nodeId={memo.id}>
            <ThreadQuote
              focused={focused === memoThread.thread.key}
              threadId={memoThread.thread.key}
            >
              {memo.text}
            </ThreadQuote>
          </MemoSurface>
        </div>
        <MarginThreads
          cardProps={cardProps}
          focusedThreadId={focused}
          mode="side"
          onFocusThread={setFocused}
          threads={[memoThread]}
        />
      </aside>
      <MarginThreads
        cardProps={cardProps}
        focusedThreadId={focused}
        inlineHost={surface}
        mode="inline"
        onFocusThread={setFocused}
        threads={[memoThread]}
      />
      {surface === undefined ? null : (
        <TextCommentComposer
          composerHost={surface}
          node={memo}
          onSend={async () => ({ id: "memo-new", kind: "accepted", quoteKept: true })}
          readiness={READY}
          target={{ kind: "node", nodeId: memo.id }}
          wordsRef={wordsRef}
        />
      )}
    </BodyFrame>
  );
}

function ComposerPage({
  onSend,
  quoteRevision,
}: {
  readonly onSend: (send: TextCommentSend) => Promise<TextCommentSendAnswer>;
  readonly quoteRevision?: number;
}): ReactNode {
  const lastSend = useRef<TextCommentSend | undefined>(undefined);
  const [kept, setKept] = useState<CommentComposerResult>();
  return (
    <BodyFrame>
      <ComposerSurface
        onSend={(send) => {
          lastSend.current = send;
          return onSend(send);
        }}
        onSent={(answer, result) => {
          if (answer.kind === "accepted") setKept(result);
        }}
        openRequest={OPEN}
        quoteRevision={quoteRevision}
      />
      {kept === undefined ? null : (
        <button
          data-margin-item={kept.placement === "thread" ? kept.id : undefined}
          data-node-id={kept.placement === "reply-row" ? kept.id : undefined}
          data-node-row={kept.placement === "reply-row" ? "" : undefined}
          type="button"
        >
          {lastSend.current?.body}
        </button>
      )}
    </BodyFrame>
  );
}

function heldAnswer() {
  const { promise, resolve } = Promise.withResolvers<TextCommentSendAnswer>();
  return { answer: resolve, promise };
}

function selectText(first: HTMLElement, start: number, end: number, last = first): void {
  const startText = document.createTreeWalker(first, NodeFilter.SHOW_TEXT).nextNode();
  const endText = document.createTreeWalker(last, NodeFilter.SHOW_TEXT).nextNode();
  if (startText === null || endText === null) throw new Error("No text in the selection fixture.");
  const range = document.createRange();
  range.setStart(startText, start);
  range.setEnd(endText, end);
  // happy-dom owns no text layout. Only the control's coordinates use these rectangles.
  Object.defineProperty(range, "getClientRects", {
    value: () => ({ item: () => new DOMRect(10, 20, 100, 20), length: 1 }),
  });
  Object.defineProperty(range, "getBoundingClientRect", {
    value: () => new DOMRect(10, 20, 100, 20),
  });
  act(() => {
    const selection = document.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  });
}

describe("BF-01..BF-04 and D6: allocated body frame", () => {
  test("BF-01/MT-08: the 1280/928 windows cannot change equal allocated frames", () => {
    const geometry = frameGeometry(872);
    const descriptor = Object.getOwnPropertyDescriptor(window, "innerWidth");
    restores.push(() => {
      if (descriptor !== undefined) Object.defineProperty(window, "innerWidth", descriptor);
      else Reflect.deleteProperty(window, "innerWidth");
    });
    Object.defineProperty(window, "innerWidth", { configurable: true, value: 1280 });
    renderPage(
      <BodyFrame>
        <FrameReading />
      </BodyFrame>
    );
    const wide = screen.getByTestId("frame-reading").textContent;
    Object.defineProperty(window, "innerWidth", { configurable: true, value: 928 });
    geometry.resize(872);
    expect(screen.getByTestId("frame-reading").textContent).toBe(wide);
    expect(bodyFrameLayout(872).margin).toBe("side");
    expect(bodyFrameLayout(ALLOCATED_WIDE_MARGIN_PX - 1).margin).toBe("inline");
    expect(bodyFrameLayout(ALLOCATED_WIDE_MARGIN_PX).margin).toBe("side");
  });

  test("BF-02: Contents keeps its 240/260 bounds and uses the named container", () => {
    expect(CONTENTS_MIN_WIDTH_PX).toBe(240);
    expect(CONTENTS_MAX_WIDTH_PX).toBe(260);
    expect(bodyFrameLayout(1024).contentsWidth).toBe(240);
    expect(bodyFrameLayout(1241).contentsWidth).toBe(260);
    expect(bodyFrameLayout(390).contents).toBe("sheet");
    expect(CONTENTS_FRAME_CLASS).toContain("@[1241px]/issue-body-frame:");
  });

  test("BF-03/BF-04: resize preserves whole text and DOM identity in the named host", () => {
    const geometry = frameGeometry(1440);
    const whole = "Amber whole text. ".repeat(80);
    const view = renderPage(
      <BodyFrame>
        <p data-node-words="" data-testid="whole-text">
          {whole}
        </p>
      </BodyFrame>
    );
    const text = screen.getByTestId("whole-text");
    const frame = view.container.querySelector<HTMLElement>("[data-body-frame]");
    expect(frame?.style.containerName).toBe("issue-body-frame");
    expect(frame?.style.containerType).toBe("inline-size");
    expect(frame?.className).toContain("@container/issue-body-frame");
    expect(frame?.className).toContain("min-w-0");
    expect(frame?.className).toContain("[overflow-wrap:anywhere]");
    for (const width of [390, 320, 1440]) {
      geometry.resize(width);
      expect(screen.getByTestId("whole-text")).toBe(text);
      expect(text.textContent).toBe(whole);
      expect(text.className).not.toMatch(/truncate|line-clamp|overflow-hidden/);
    }
  });
});

describe("D7/MT-15/MT-17/MT-20: selection admission", () => {
  test("the shared kind table, author visibility and served anchors govern every control", () => {
    for (const [kind, expected] of Object.entries(commentTargets)) {
      const candidate = node("target", kind, { kind, supertag: "" });
      expect(canCommentOnNode(candidate, READY), kind).toBe(expected);
      expect(canCommentOnNode({ ...candidate, visibility: "author" }, READY)).toBe(false);
      expect(canCommentOnNode(candidate, { ...READY, anchorReady: false })).toBe(false);
    }
    expect(canCommentOnNode(node("memo", "memo", { memo: true }), READY)).toBe(true);
    expect(canCommentOnNode(node("child", "requirement", { kind: "issue" }), READY)).toBe(false);
    expect(canCommentOnNode({ ...TARGET, text: " " }, READY)).toBe(false);
    expect(canCommentOnNode(TARGET, { ...READY, composerAvailable: false })).toBe(false);
  });

  test("cross-node, missing-anchor and wrong-node selections are not admitted", () => {
    const extent = {
      end: 5,
      endNodeId: TARGET.id,
      start: 0,
      startNodeId: TARGET.id,
      text: TARGET.text,
    };
    expect(admitTextSelection(TARGET, extent, undefined, READY)).toBeUndefined();
    expect(
      admitTextSelection(TARGET, { ...extent, endNodeId: "another-node" }, SELECTION.target, READY)
    ).toBeUndefined();
    expect(
      admitTextSelection(TARGET, extent, { kind: "node", nodeId: "another-node" }, READY)
    ).toBeUndefined();
    expect(
      admitTextSelection(
        TARGET,
        extent,
        { artifactId: "spec", blockId: "", kind: "document" },
        READY
      )
    ).toBeUndefined();
  });

  test("occurrence is counted in the selected node, including multi-paragraph text", () => {
    const text = "Birch repeat.\n\nMiddle paragraph.\n\nBirch repeat.";
    const repeated = { ...TARGET, text };
    const start = text.lastIndexOf("Birch repeat.");
    const selection = admitTextSelection(
      repeated,
      { end: text.length, endNodeId: TARGET.id, start, startNodeId: TARGET.id, text },
      { artifactId: "spec", blockId: "served-block", kind: "document" },
      READY
    );
    expect(selection?.occurrence).toBe(1);
    expect(selection?.target).toEqual({
      artifactId: "spec",
      blockId: "served-block",
      kind: "document",
    });
  });

  test("one-node selection opens one composer; cross-row selection opens none", async () => {
    frameGeometry(900);
    renderPage(
      <BodyFrame>
        <ComposerSurface />
        <ComposerSurface targetNode={node("node-2")} />
      </BodyFrame>
    );
    const first = screen.getByTestId(TARGET.id).querySelector<HTMLElement>("[data-node-words]");
    const second = screen.getByTestId("node-2").querySelector<HTMLElement>("[data-node-words]");
    if (first === null || second === null) throw new Error("Missing selection words.");
    selectText(first, 0, 5);
    expect(screen.getByRole("button", { name: /^Comment$/ })).toBeInTheDocument();
    pressKey(document, "m", { altKey: true, ctrlKey: true });
    expect(screen.getAllByRole("form", { name: "Comment composer" })).toHaveLength(1);
    await userEvent.setup().click(screen.getByRole("button", { name: /^Cancel$/ }));
    selectText(first, 0, 5, second);
    expect(screen.queryByRole("button", { name: /^Comment$/ })).toBeNull();
    pressKey(document, "m", { altKey: true, metaKey: true });
    expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull();
  });

  test("two drawings of one node share one draft and transfer the box on unmount", async () => {
    frameGeometry(900);
    const view = renderPage(
      <BodyFrame>
        <ComposerSurface key="first" openRequest={OPEN} />
        <ComposerSurface key="second" />
      </BodyFrame>
    );
    expect(screen.getAllByRole("form", { name: "Comment composer" })).toHaveLength(1);
    await userEvent.setup().type(screen.getByRole("textbox"), "One canonical draft.");
    view.rerender(
      <BodyFrame>
        <ComposerSurface key="second" />
      </BodyFrame>
    );
    expect(screen.getAllByRole("form", { name: "Comment composer" })).toHaveLength(1);
    expect(screen.getByRole("textbox")).toHaveValue("One canonical draft.");
  });

  test.each(["comment", "suggestion", "ask"] as const)(
    "the editor bar's %s action uses the shared box and keeps its kind",
    async (kind) => {
      frameGeometry(900);
      const sent: TextCommentSend[] = [];
      renderPage(
        <BodyFrame>
          <ComposerSurface
            onSend={async (send) => {
              sent.push(send);
              return { kind: "refused", reason: "Controlled write refusal." };
            }}
            openRequest={{ ...OPEN, id: kind, kind }}
          />
        </BodyFrame>
      );
      const form = screen.getByRole("form", { name: "Comment composer" });
      const user = userEvent.setup();
      await user.type(within(form).getByRole("textbox"), "Editor words.");
      await user.click(within(form).getByRole("button", { name: /^Send$/ }));
      await waitFor(() => expect(sent).toHaveLength(1));
      expect(sent[0]?.kind).toBe(kind);
      expect(sent[0]?.selection.target).toEqual(SELECTION.target);
    }
  );

  test("author-only and child-issue words have neither Comment nor a shortcut composer", () => {
    frameGeometry(900);
    renderPage(
      <BodyFrame>
        <ComposerSurface targetNode={node("private", "requirement", { visibility: "author" })} />
        <ComposerSurface targetNode={node("child", "", { kind: "issue" })} />
      </BodyFrame>
    );
    for (const id of ["private", "child"]) {
      const words = screen.getByTestId(id).querySelector<HTMLElement>("[data-node-words]");
      if (words === null) throw new Error("Missing excluded words.");
      selectText(words, 0, 5);
      expect(screen.queryByRole("button", { name: /^Comment$/ })).toBeNull();
      pressKey(document, "m", { altKey: true, ctrlKey: true });
      expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull();
      expect(
        readTextCommentSelection(words, node(id, "", { kind: "issue" }), undefined, READY)
      ).toBeUndefined();
    }
  });

  test("MT-18: the read-only caret moves and selects but never makes the words editable", () => {
    frameGeometry(600);
    renderPage(
      <BodyFrame>
        <ComposerSurface readOnly />
      </BodyFrame>
    );
    const row = screen.getByTestId(TARGET.id);
    pressKey(row, "Enter");
    pressKey(row, "ArrowRight");
    pressKey(row, "ArrowRight", { shiftKey: true });
    expect(document.getSelection()?.toString().length).toBeGreaterThan(0);
    pressKey(row, "x");
    expect(row.querySelector("[data-node-words]")?.textContent).toBe(TARGET.text);
    expect(row.querySelector('[contenteditable="true"]')).toBeNull();
    const words = row.querySelector<HTMLElement>("[data-node-words]");
    if (words === null) throw new Error("Missing read-only words.");
    selectText(words, 0, 5);
    pressKey(document, "m", { altKey: true, ctrlKey: true });
    expect(screen.getByRole("form", { name: "Comment composer" })).toBeInTheDocument();
  });
});

describe("MT-02..MT-14/MT-23/MT-26: canonical expanded threads", () => {
  test("MT-01/MT-12: posts and quote-free or deleted-item replies are rows, not threads", () => {
    const post = entry("post", { thread: thread("post", { anchor: null }) });
    expect(textCommentPlacement(post)).toBe("post-row");
    const reply = entry("reply", {
      rootKind: "reply",
      thread: thread("reply", { anchor: null, reply_to: "post" }),
    });
    expect(textCommentPlacement(reply)).toBe("reply-row");
    const block = {
      block_id: "served-block",
      node: "comment/post#served-block",
      quote: "Amber",
      ref: "dispatch://FRAME-1/comment/post#b-served-block",
      removed: false,
      text: "Amber quoted words.",
    };
    const quoted = entry("quoted", {
      rootKind: "reply",
      thread: thread("quoted", { anchor: null, reply_block: block, reply_to: "post" }),
    });
    expect(textCommentPlacement(quoted)).toBe("thread");
    expect(textCommentPlacement({ ...quoted, quotedItemDeleted: true })).toBe("reply-row");
    const orphan = entry("orphan", { orphaned: true });
    expect(textCommentPlacement(orphan)).toBe("thread");
  });

  test("a quote's first line cuts at a word before 80 characters with one ellipsis", () => {
    const quote =
      "Amber birch cedar dune elm fern grove hazel iris juniper oak pine willow ".repeat(3);
    const formatted = formatThreadQuote(quote);
    expect(formatted.length).toBeLessThan(80);
    expect(formatted.endsWith("…")).toBe(true);
    expect(formatted.match(/…/g)).toHaveLength(1);
    expect(quote.startsWith(formatted.slice(0, -1))).toBe(true);
    expect(quote.charAt(formatted.length - 1)).toBe(" ");
    expect(formatThreadQuote("First line.\nSecond line.")).toBe("First line.");
    expect(formatThreadQuote("x".repeat(100))).toBe("…");
  });

  test("the stack is in quote order without overlaps, and pins the focused thread exactly", () => {
    const first = { height: 100, key: "first", nodeTop: 0, quoteTop: 10 };
    const second = { height: 70, key: "second", nodeTop: 0, quoteTop: 15 };
    const third = { height: 40, key: "third", nodeTop: 0, quoteTop: 30 };
    for (const focus of [undefined, "second", "third"]) {
      const layout = layoutMarginThreads([third, first, second, first], focus);
      expect(layout.map(({ item }) => item.key)).toEqual(["first", "second", "third"]);
      expect(layout[0]?.item).toBe(first);
      for (let index = 1; index < layout.length; index += 1) {
        const previous = layout[index - 1];
        const current = layout[index];
        if (previous === undefined || current === undefined) throw new Error("Missing stack item.");
        expect(current.top).toBeGreaterThanOrEqual(previous.top + previous.item.height);
      }
      if (focus !== undefined) {
        const focused = layout.find(({ item }) => item.key === focus);
        expect(focused?.top).toBe(focused?.item.quoteTop);
      }
    }
    const orphan = { ...second, nodeTop: 2, orphaned: true };
    expect(layoutMarginThreads([orphan])[0]?.top).toBe(2);
  });

  test("hidden targets use the nearest drawn parent, never the issue or a copied record", () => {
    const root = node("FRAME-1", "", { kind: "issue", parent: null });
    const parent = node("parent");
    const child = node("child", "criterion", { parent: { id: parent.id, kind: "block" } });
    const source = projectOutline([page([root, parent, child])]);
    const held = entry("canonical", { nodeId: child.id });
    const placement = {
      node: parent,
      nodeId: parent.id,
      parentId: root.id,
      placementKey: parent.id,
    };
    const placed = placeTextCommentThreads(source, [held, held], [placement]);
    expect(placed).toHaveLength(1);
    expect(placed[0]?.thread).toBe(held.thread);
    expect(placed[0]?.placement).toBe(placement);
    expect(placeTextCommentThreads(source, [held], [])).toEqual([]);
  });

  test("multiple drawings use the stored parent; a restating decision uses its ask", () => {
    const target = node("multi", "check", { parent: { id: "stored", kind: "block" } });
    const ask = node("ask-1", "", { kind: "ask" });
    const source = projectOutline([page([target, ask])]);
    const canonical = { node: target, nodeId: target.id, parentId: "stored", placementKey: "a" };
    const other = { ...canonical, parentId: "served", placementKey: "b" };
    const askPlacement = { node: ask, nodeId: ask.id, parentId: null, placementKey: "ask" };
    const held = entry("multi-thread", { nodeId: target.id });
    expect(placeTextCommentThreads(source, [held], [other, canonical])[0]?.placement).toBe(
      canonical
    );
    const restated = { ...source, restated: new Map([["decision-1", ask.id]]) };
    const besideAsk = placeTextCommentThreads(
      restated,
      [entry("change", { nodeId: "decision-1" })],
      [askPlacement]
    );
    expect(besideAsk[0]?.placement).toBe(askPlacement);
  });

  test("resolved and orphaned shared cards keep controls and whole replies", async () => {
    frameGeometry(900);
    const resolved = entry("resolved", {
      thread: thread("resolved", {
        resolved: true,
        resolved_at: "2026-12-10T01:00:00Z",
        resolved_by: { id: "alice", kind: "user" },
      }),
    });
    const original = thread("orphan");
    const anchor = original.anchor;
    if (anchor === null) throw new Error("Missing fixture anchor.");
    const orphan = entry("orphan", {
      nodeTop: 160,
      orphaned: true,
      quoteTop: 400,
      thread: thread("orphan", { anchor: { ...anchor, orphaned: true } }),
    });
    const reply = thread("reply", {
      anchor: null,
      author: { id: "bob", kind: "user" },
      reply_to: "resolved",
    }).root.comment;
    resolved.thread.replies.push(reply);
    renderPage(
      <BodyFrame>
        <MarginThreads cardProps={cardProps} mode="side" threads={[resolved, orphan]} />
      </BodyFrame>
    );
    const card = await screen.findByTestId("margin-comment-resolved");
    expect(card).toHaveAttribute("aria-expanded", "true");
    expect(card).toHaveAttribute("data-anchor-node-id", "node-1");
    expect(card).toHaveAttribute("data-anchor-parent-id", "FRAME-1");
    expect(within(card).getByRole("button", { name: /^Reopen$/ })).toBeInTheDocument();
    expect(within(card).getByRole("button", { name: /^Edit$/ })).toBeInTheDocument();
    for (const id of ["resolved", "reply"]) {
      expect(
        within(card).getByRole("button", {
          name: `Copy reference dispatch://FRAME-1/comment/${id}`,
        })
      ).toBeInTheDocument();
    }
    expect(within(card).getAllByRole("button", { name: /^Copy reference / })).toHaveLength(2);
    expect(card).toHaveTextContent("Resolved by");
    const rootEntry = card.querySelector('[data-thread-entry="resolved"]');
    expect(rootEntry?.querySelectorAll("time").length).toBe(1);
    expect(rootEntry?.querySelector("[data-comment-author]")).not.toBeNull();
    expect(card.querySelector('[data-thread-entry="reply"]')).toHaveTextContent(
      "Whole root reply."
    );
    const orphanCard = screen.getByTestId("margin-comment-orphan");
    expect(orphanCard).toHaveTextContent(/no longer present/);
    expect(orphanCard).toHaveTextContent("Whole root orphan.");
    expect(orphanCard.parentElement?.style.top).toBe("160px");
  });

  test("message-rooted and reply-rooted threads keep Reply but no Resolve or Reopen", async () => {
    frameGeometry(600);
    renderPage(
      <BodyFrame>
        <MarginThreads
          cardProps={cardProps}
          mode="inline"
          threads={[
            entry("message", { rootKind: "message" }),
            entry("quoted-reply", { rootKind: "reply" }),
          ]}
        />
      </BodyFrame>
    );
    for (const id of ["message", "quoted-reply"]) {
      const card = screen.getByTestId(`margin-comment-${id}`);
      expect(within(card).queryByRole("button", { name: /^(Resolve|Reopen)$/ })).toBeNull();
      expect(card.querySelector("form")).toBeNull();
      const reply = within(card).getByRole("button", { name: /^Reply$/ });
      expect(reply).toBeInTheDocument();
      await userEvent.setup().click(reply);
      expect(within(card).getByRole("textbox", { name: /^Reply$/ })).toHaveFocus();
    }
  });

  test("idle shared replies leave one selected-text form, and reopen on Reply", async () => {
    frameGeometry(600);
    renderPage(
      <BodyFrame>
        <ComposerSurface openRequest={OPEN} />
        <MarginThreads cardProps={cardProps} mode="inline" threads={[entry("reply-control")]} />
      </BodyFrame>
    );
    expect(screen.getAllByRole("form", { name: "Comment composer" })).toHaveLength(1);
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: /^Cancel$/ }));
    expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull();
    const card = screen.getByTestId("margin-comment-reply-control");
    await user.click(within(card).getByRole("button", { name: /^Reply$/ }));
    expect(within(card).getByRole("textbox")).toBeVisible();
    expect(screen.getAllByRole("form", { name: "Comment composer" })).toHaveLength(1);
  });

  test("suggestions reuse the shared Accept and Reject controls", async () => {
    frameGeometry(600);
    const actions: Parameters<MarginThreadCardProps["onAction"]>[] = [];
    renderPage(
      <BodyFrame>
        <MarginThreads
          cardProps={() => ({
            ...cardProps(),
            onAction: (id, action) => actions.push([id, action]),
          })}
          mode="inline"
          threads={[
            entry("suggestion", {
              thread: thread("suggestion", {
                suggestion: { accepted: null, replace_with: "Replacement words." },
              }),
            }),
          ]}
        />
      </BodyFrame>
    );
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: /^Accept suggestion$/ }));
    await user.click(screen.getByRole("button", { name: /^Reject suggestion$/ }));
    expect(actions).toEqual([
      ["suggestion", "accept"],
      ["suggestion", "reject"],
    ]);
  });

  test("agent threads use the same card and delivery slot but offer no other author's Edit", () => {
    frameGeometry(600);
    const agent = entry("agent", {
      thread: thread("agent", { author: { id: "agent-1", kind: "agent" } }),
    });
    renderPage(
      <BodyFrame>
        <MarginThreads
          cardProps={() => ({
            ...cardProps(),
            renderDeliveries: () => <span data-deliveries="">Delivery recorded</span>,
          })}
          mode="inline"
          threads={[agent, agent]}
        />
      </BodyFrame>
    );
    const card = screen.getByTestId("margin-comment-agent");
    expect(within(card).queryByRole("button", { name: /^Edit$/ })).toBeNull();
    expect(card.querySelectorAll("[data-deliveries]")).toHaveLength(1);
    expect(screen.getAllByTestId("margin-comment-agent")).toHaveLength(1);
  });

  test("MT-23: main-column stops precede the margin's first canonical root", async () => {
    frameGeometry(900);
    const user = userEvent.setup();
    renderPage(
      <BodyFrame>
        <div data-main-column="">
          <button type="button">Main first</button>
          <button type="button">Main later</button>
        </div>
        <MarginThreads cardProps={cardProps} mode="side" threads={[entry("tab-root")]} />
      </BodyFrame>
    );
    act(() => screen.getByRole("button", { name: "Main first" }).focus());
    await user.tab();
    expect(screen.getByRole("button", { name: "Main later" })).toHaveFocus();
    await user.tab();
    expect(screen.getByTestId("margin-comment-tab-root")).toHaveFocus();
  });

  test("MT-26: memo threads switch between side and inline without disappearing", () => {
    const geometry = frameGeometry(900);
    const view = renderPage(<MemoComments />);
    let card = screen.getByTestId("margin-comment-memo-thread");
    expect(card.closest("[data-memo-surface]")).toBeNull();
    expect(view.container.querySelectorAll("[data-margin-item]")).toHaveLength(1);
    geometry.resize(390);
    card = screen.getByTestId("margin-comment-memo-thread");
    expect(card.closest("[data-memo-surface]")).toHaveAttribute("data-memo-node-id", "memo");
    expect(view.container.querySelector("[data-margin-column]")).toBeNull();
    expect(view.container.querySelectorAll("[data-margin-item]")).toHaveLength(1);
    const mark = view.container.querySelector<HTMLElement>("[data-quote-thread]");
    expect(mark?.style.textDecorationLine).toBe("underline");
    if (mark === null) throw new Error("No memo quote mark.");
    act(() => card.focus());
    expect(mark.style.textDecorationStyle).toBe("double");
    selectText(mark, 0, 5);
    expect(screen.getByRole("button", { name: /^Comment$/ })).toBeInTheDocument();
    pressKey(document, "m", { altKey: true, ctrlKey: true });
    expect(screen.getByRole("form", { name: "Comment composer" })).toContainElement(
      screen.getByRole("textbox")
    );
  });
});

describe("MT-21/MT-22: addresses and the reader's Contents index", () => {
  test("addresses prefer Conversation, otherwise Graph, with quote focus and paging", () => {
    const address = { itemId: "reply", nodeId: "statement", threadId: "root" };
    const conversation = new Set(["statement"]);
    const graph = new Set(["statement", "graph-only"]);
    expect(resolveTextCommentRoute(address, conversation, graph)).toEqual({
      align: "quote",
      itemId: "reply",
      kind: "drawn",
      nodeId: "statement",
      pageUntilHeld: true,
      threadId: "root",
      unfold: true,
      view: "conversation",
    });
    expect(
      resolveTextCommentRoute({ ...address, nodeId: "graph-only" }, conversation, graph)
    ).toMatchObject({ view: "graph" });
    expect(
      resolveTextCommentRoute({ ...address, nodeId: "undrawn" }, conversation, graph).kind
    ).toBe("not-drawn");
    expect(resolveTextCommentRoute({ ...address, orphaned: true }, conversation, graph).kind).toBe(
      "not-drawn"
    );
  });

  test("Contents is reader-only tree order without result or plan-task targets", () => {
    const parent = node("parent");
    const sibling = node("sibling");
    const child = node("child", "criterion", { parent: { id: parent.id, kind: "block" } });
    const result = node("result", "result");
    const task = node("task", "plan_task");
    const comments = [
      { authorId: "alice", id: "on-sibling", nodeId: sibling.id, onText: true },
      { authorId: "alice", id: "on-child", nodeId: child.id, onText: true },
      { authorId: "alice", id: "on-result", nodeId: result.id, onText: true },
      { authorId: "alice", id: "on-task", nodeId: task.id, onText: true },
      { authorId: "bob", id: "by-bob", nodeId: parent.id, onText: true },
      { authorId: "alice", id: "post", nodeId: parent.id, onText: false },
    ];
    const indexed = readerCommentsInTreeOrder(
      [parent, sibling, child, result, task],
      comments,
      "alice"
    );
    expect(indexed.map(({ id }) => id)).toEqual(["on-child", "on-sibling"]);
    const view = renderPage(
      <nav aria-label="Contents">
        {indexed.map((item) => (
          <ReaderTextCommentLink entry={item} href={`/comments/${item.id}`} key={item.id}>
            {item.id}
          </ReaderTextCommentLink>
        ))}
      </nav>
    );
    const links = [...view.container.querySelectorAll("[data-comment-entry]")];
    expect(links.map((link) => link.getAttribute("data-to"))).toEqual(["on-child", "on-sibling"]);
    const excluded = '[data-comment-target-kind="result"], [data-comment-target-kind="plan_task"]';
    expect(view.container.querySelector(excluded)).toBeNull();
  });
});

describe("MT-19: every composer timed state", () => {
  test("the reducer keeps pending and refused drafts, and accepts only a send's answer", () => {
    let state = commentComposerReducer(EMPTY_COMMENT_COMPOSER, {
      selection: SELECTION,
      type: "open",
    });
    state = commentComposerReducer(state, { draft: "Whole draft.", type: "draft" });
    state = commentComposerReducer(state, { type: "send" });
    expect(state.phase).toBe("composer/send-pending");
    expect(state.draft).toBe("Whole draft.");
    expect(state.selection).toBe(SELECTION);
    expect(state.result).toBeUndefined();
    expect(commentComposerReducer(state, { type: "cancel" })).toBe(state);
    state = commentComposerReducer(state, { reason: "The parent was deleted.", type: "refused" });
    expect(state.phase).toBe("composer/send-refused");
    expect(state.draft).toBe("Whole draft.");
    expect(state.selection).toBe(SELECTION);
    expect(state.announcement).toContain("parent was deleted");
    state = commentComposerReducer(state, { type: "quote-changed" });
    expect(state.phase).toBe("composer/quote-changed");
    expect(state.announcement).toMatch(/quoted words changed/);
    state = commentComposerReducer(state, { type: "send" });
    const success = commentComposerReducer(state, {
      id: "new-root",
      quoteKept: true,
      type: "accepted",
    });
    expect(success.phase).toBe("composer/send-success");
    expect(success.selection).toBeUndefined();
    expect(success.result).toEqual({ id: "new-root", nodeId: TARGET.id, placement: "thread" });
    const noQuote = commentComposerReducer(state, {
      id: "new-reply",
      quoteKept: false,
      type: "accepted",
    });
    expect(noQuote.phase).toBe("composer/kept-no-quote");
    expect(noQuote.selection).toBeUndefined();
    expect(noQuote.result?.placement).toBe("reply-row");
    expect(noQuote.announcement).toMatch(/without a quote/);
  });

  test("composer/send-pending: draft and quote stay; no optimistic thread appears", async () => {
    frameGeometry(900);
    const held = heldAnswer();
    renderPage(<ComposerPage onSend={() => held.promise} />);
    const form = screen.getByRole("form", { name: "Comment composer" });
    const user = userEvent.setup();
    await user.type(within(form).getByRole("textbox"), "Whole pending draft.");
    await user.click(within(form).getByRole("button", { name: /^Send$/ }));
    expect(within(form).getByRole("button", { name: "Sending…" })).toBeDisabled();
    expect(within(form).getByRole("textbox")).toHaveValue("Whole pending draft.");
    expect(form.querySelector("blockquote")).toHaveTextContent(SELECTION.quote);
    expect(form).toHaveAttribute("data-composer-state", "composer/send-pending");
    expect(screen.getByRole("status")).toHaveTextContent("Sending…");
    expect(document.querySelector("[data-margin-item]")).toBeNull();
    await act(async () => held.answer({ id: "new-root", kind: "accepted", quoteKept: true }));
  });

  test("composer/send-success: closes the composer and focuses the accepted root", async () => {
    frameGeometry(900);
    const held = heldAnswer();
    renderPage(<ComposerPage onSend={() => held.promise} />);
    const form = screen.getByRole("form", { name: "Comment composer" });
    const user = userEvent.setup();
    await user.type(within(form).getByRole("textbox"), "Accepted draft.");
    await user.click(within(form).getByRole("button", { name: /^Send$/ }));
    await act(async () => held.answer({ id: "new-root", kind: "accepted", quoteKept: true }));
    expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull();
    expect(screen.getByRole("button", { name: "Accepted draft." })).toHaveFocus();
    expect(screen.getByRole("status")).toHaveTextContent("Comment sent.");
  });

  test("composer/send-refused: reason, quote and draft remain together", async () => {
    frameGeometry(600);
    const held = heldAnswer();
    renderPage(<ComposerPage onSend={() => held.promise} />);
    const form = screen.getByRole("form", { name: "Comment composer" });
    const user = userEvent.setup();
    await user.type(within(form).getByRole("textbox"), "Refused draft.");
    await user.click(within(form).getByRole("button", { name: /^Send$/ }));
    await act(async () => held.answer({ kind: "refused", reason: "The parent was deleted." }));
    expect(within(form).getByRole("textbox")).toHaveValue("Refused draft.");
    expect(form.querySelector("blockquote")).toHaveTextContent(SELECTION.quote);
    expect(within(form).getByRole("status")).toHaveTextContent("The parent was deleted.");
    expect(form).toHaveAttribute("data-composer-state", "composer/send-refused");
    expect(document.querySelector("[data-margin-item]")).toBeNull();
  });

  test("composer/quote-changed: a changed shared-read revision is announced before Send", () => {
    frameGeometry(900);
    const held = heldAnswer();
    const view = renderPage(<ComposerPage onSend={() => held.promise} quoteRevision={1} />);
    view.rerender(<ComposerPage onSend={() => held.promise} quoteRevision={2} />);
    expect(screen.getByRole("status")).toHaveTextContent(/quoted words changed/);
    expect(screen.getByRole("form", { name: "Comment composer" })).toHaveAttribute(
      "data-composer-state",
      "composer/quote-changed"
    );
    expect(screen.getByRole("textbox")).toBeEnabled();
  });

  test("composer/kept-no-quote: tells the reader and draws a reply row, not a quote", async () => {
    frameGeometry(600);
    const held = heldAnswer();
    renderPage(<ComposerPage onSend={() => held.promise} />);
    const form = screen.getByRole("form", { name: "Comment composer" });
    const user = userEvent.setup();
    await user.type(within(form).getByRole("textbox"), "Unquoted reply.");
    await user.click(within(form).getByRole("button", { name: /^Send$/ }));
    await act(async () => held.answer({ id: "unquoted", kind: "accepted", quoteKept: false }));
    expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull();
    expect(screen.getByRole("status")).toHaveTextContent(/without a quote/);
    const reply = screen.getByRole("button", { name: "Unquoted reply." });
    expect(reply).toHaveAttribute("data-node-row");
    expect(reply).toHaveFocus();
    expect(reply).not.toHaveAttribute("data-margin-item");
    expect(document.querySelector("blockquote")).toBeNull();
  });

  test("a refusal and changed-words answer arriving together are both announced", async () => {
    frameGeometry(600);
    renderPage(
      <ComposerPage
        onSend={async () => ({
          kind: "refused",
          quoteChanged: true,
          reason: "Not accepted.",
        })}
      />
    );
    const form = screen.getByRole("form", { name: "Comment composer" });
    const user = userEvent.setup();
    await user.type(within(form).getByRole("textbox"), "Kept draft.");
    await user.click(within(form).getByRole("button", { name: /^Send$/ }));
    await waitFor(() =>
      expect(screen.getByRole("status")).toHaveTextContent(/quoted words changed/)
    );
    expect(screen.getByRole("status")).toHaveTextContent("Not accepted.");
  });
});
