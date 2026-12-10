import { beforeAll, expect, spyOn, test } from "bun:test";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentProps } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { installResizeObserver } from "../../__tests__/scroll-box";
import type { Comment } from "../../api/types";
import { editorAttributes } from "../doc/editor-attributes";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { MarginProvider, useMargin } from "./margin-context";
import { ThreadList } from "./ThreadList";
import type { Thread } from "./useMarginItems";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function comment(id: string, body: string, resolved = false): Comment {
  return {
    anchor: {
      artifact_id: "artifact-1",
      block_id: `${id}-block`,
      mark_id: `${id}-mark`,
      orphaned: false,
      quote: "selected text",
      version: 1,
    },
    ask_id: null,
    turn: null,
    author: { id: "alice", kind: "user" },
    body,
    created_at: "2026-09-10T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved,
    resolved_at: resolved ? "2026-09-10T00:02:00Z" : null,
    resolved_by: resolved ? { id: "alice", kind: "user" } : null,
    suggestion: null,
    ...commentDeliveryFields(),
  };
}

function thread(id: string, resolved = false): Thread {
  const root = comment(id, `Comment ${id}`, resolved);
  return {
    anchor: root.anchor,
    key: root.id,
    lastReplyAt: undefined,
    replies: [],
    resolved,
    root: { comment: root, kind: "comment" },
  };
}
function listProps(overrides: Partial<ComponentProps<typeof ThreadList>> = {}) {
  const open = thread("open");
  return {
    editingCommentId: undefined,
    savingCommentEditId: undefined,
    onEditingChange: () => {},
    actionFailure: undefined,
    artifactSlug: "spec",
    expandedThreadKey: open.key,
    hoveredMarkId: "open-mark",
    hoveredItemId: undefined,
    isClosed: false,
    owner: { key: "CORE-1", kind: "issue" },
    blockPlacements: new Map(),
    markPlacements: new Map([["open-mark", { pos: 5, top: 180 }]]),
    onAction: () => {},
    onEdit: async () => undefined,
    onRetryAction: () => {},
    onSelect: () => {},
    onToggle: () => {},
    onToggleResolved: () => {},
    pendingActionIds: new Set<string>(),
    resolvedThreads: [thread("resolved", true)],
    foldedAskCount: 0,
    showResolved: false,
    threads: [open],
    viewerLogin: "alice",
    ...overrides,
  } satisfies ComponentProps<typeof ThreadList>;
}

function list(overrides: Partial<ComponentProps<typeof ThreadList>> = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ThreadList {...listProps(overrides)} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function renderList(
  overrides: Partial<ComponentProps<typeof ThreadList>> = {},
  container?: HTMLElement
) {
  return render(list(overrides), container === undefined ? undefined : { container });
}

test("a placement update moves card boxes without rendering their bodies", () => {
  const cardReads = new Set<string>();
  const threads = Array.from({ length: 100 }, (_, index) => {
    const item = thread(String(index));
    const replies = item.replies;
    return {
      ...item,
      get replies() {
        cardReads.add(item.key);
        return replies;
      },
    };
  });
  const placements = (shift: number) =>
    new Map(
      threads.map(({ key }, index) => [
        `${key}-mark`,
        { pos: 600 * index + shift, top: 2400 * index + shift },
      ])
    );
  const props = listProps({ expandedThreadKey: undefined, threads });
  let margin: ReturnType<typeof useMargin> | undefined;
  function Cards() {
    const current = useMargin();
    margin = current;
    return (
      <ThreadList
        {...props}
        blockPlacements={current.blockPlacements}
        markPlacements={current.markPlacements}
        onEdit={async () => undefined}
        onSelect={() => {}}
        onToggle={() => {}}
      />
    );
  }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <Cards />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(cardReads.size).toBe(100);
    act(() => {
      margin?.setMarkPlacements(placements(0));
    });
    const card = screen.getByTestId("margin-comment-99");
    expect(card.parentElement?.style.top).toBe("237600px");
    cardReads.clear();
    act(() => {
      margin?.setMarkPlacements(placements(1));
    });
    expect(card.parentElement?.style.top).toBe("237601px");
    expect(cardReads.size).toBe(0);
  } finally {
    view.unmount();
  }
});

test("an anchored thread aligns to its mark and marks the hovered card", () => {
  const view = renderList();
  try {
    const card = screen.getByTestId("margin-comment-open");
    expect(card.parentElement?.style.top).toBe("180px");
    expect(card).toHaveAttribute("data-hovered", "true");
  } finally {
    view.unmount();
  }
});

test("a thread whose mark a fold hides stands at the hidden block without reading the mark's box", () => {
  const hidden = document.createElement("div");
  hidden.setAttribute(OUTLINE_HIDDEN_ATTR, "");
  hidden.setAttribute("hidden", "until-found");
  const mark = hidden.appendChild(document.createElement("span"));
  mark.setAttribute("data-id", "open-mark");
  document.body.append(hidden);
  const hiddenBox = spyOn(hidden, "getBoundingClientRect").mockReturnValue({ top: 260 } as DOMRect);
  const markBox = spyOn(mark, "getBoundingClientRect").mockReturnValue({ top: 710 } as DOMRect);
  const view = renderList();
  try {
    expect(screen.getByTestId("margin-comment-open").parentElement?.style.top).toBe("260px");
    expect(hiddenBox).toHaveBeenCalled();
    expect(markBox).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    markBox.mockRestore();
    hiddenBox.mockRestore();
    hidden.remove();
  }
});

test("Resolved (N) reveals resolved threads only when the toggle is on", async () => {
  const user = userEvent.setup();
  let showResolved = false;
  const view = renderList({
    onToggleResolved: () => {
      showResolved = true;
    },
  });
  try {
    expect(screen.queryByRole("region", { name: "Resolved" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Resolved (1)" }));
    expect(showResolved).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a toggled resolved section contains resolved comment threads", () => {
  const view = renderList({ showResolved: true });
  try {
    expect(screen.getByRole("region", { name: "Resolved" })).not.toBeNull();
    expect(screen.getByTestId("margin-comment-resolved")).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("an anchored card keeps its identity when its mark placement arrives after the first render", () => {
  // Placements are measured after the document renders. A card that changed section - and so
  // React parent - once its placement landed would be remounted, and an editor open on it would
  // lose its draft. Membership comes from the anchor; placement only positions the card.
  const view = renderList({ markPlacements: new Map() });
  try {
    const before = screen.getByTestId("margin-comment-open");
    expect(screen.getByRole("region", { name: "Anchored comments" }).contains(before)).toBe(true);
    view.rerender(
      <MemoryRouter>
        <QueryClientProvider
          client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
        >
          <ThreadList
            editingCommentId={undefined}
            savingCommentEditId={undefined}
            onEditingChange={() => {}}
            actionFailure={undefined}
            artifactSlug="spec"
            expandedThreadKey="open"
            hoveredMarkId={undefined}
            hoveredItemId={undefined}
            isClosed={false}
            owner={{ key: "CORE-1", kind: "issue" }}
            blockPlacements={new Map()}
            markPlacements={new Map([["open-mark", { pos: 5, top: 180 }]])}
            onAction={() => {}}
            onEdit={async () => undefined}
            onRetryAction={() => {}}
            onSelect={() => {}}
            onToggle={() => {}}
            onToggleResolved={() => {}}
            pendingActionIds={new Set()}
            resolvedThreads={[]}
            foldedAskCount={0}
            showResolved={false}
            threads={[thread("open")]}
            viewerLogin="alice"
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const after = screen.getByTestId("margin-comment-open");
    expect(after).toBe(before);
    expect(after.parentElement?.style.top).toBe("180px");
  } finally {
    view.unmount();
  }
});

test("an orphaned block anchor stays aligned to its block", () => {
  const orphan = thread("orphan");
  if (orphan.anchor === null) throw new Error("fixture thread has an anchor");
  const root = {
    ...orphan.root.comment,
    anchor: { ...orphan.anchor, block_id: "block-1", orphaned: true },
  };
  const view = renderList({
    blockPlacements: new Map([["block-1", { pos: 5, top: 240 }]]),
    markPlacements: new Map(),
    threads: [{ ...orphan, anchor: root.anchor, root: { comment: root, kind: "comment" } }],
  });
  try {
    const card = screen.getByTestId("margin-comment-orphan");
    expect(screen.getByRole("region", { name: "Anchored comments" }).contains(card)).toBe(true);
    expect(card.parentElement?.style.top).toBe("240px");
  } finally {
    view.unmount();
  }
});
test("a legacy orphan without a block anchor flows in Discussion", () => {
  const orphan = thread("orphan");
  if (orphan.anchor === null) throw new Error("fixture thread has an anchor");
  const root = {
    ...orphan.root.comment,
    anchor: { ...orphan.anchor, block_id: null, orphaned: true },
  };
  const view = renderList({
    markPlacements: new Map(),
    threads: [{ ...orphan, anchor: root.anchor, root: { comment: root, kind: "comment" } }],
    expandedThreadKey: "orphan",
  });
  try {
    expect(
      screen
        .getByRole("region", { name: "Discussion" })
        .contains(screen.getByTestId("margin-comment-orphan"))
    ).toBe(true);
    expect(screen.queryByRole("region", { name: "Anchored comments" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a saving card is busy but every card's actions stay clickable", async () => {
  const user = userEvent.setup();
  const suggestion = (id: string, replaceWith: string): Thread => {
    const base = thread(id);
    const root = {
      ...base.root.comment,
      suggestion: { accepted: null, replace_with: replaceWith },
    };
    return { ...base, root: { comment: root, kind: "comment" } };
  };
  const first = suggestion("first", "swift");
  const second = suggestion("second", "red");
  const actions: [string, string][] = [];
  const view = renderList({
    expandedThreadKey: first.key,
    markPlacements: new Map([
      ["first-mark", { pos: 5, top: 100 }],
      ["second-mark", { pos: 12, top: 180 }],
    ]),
    onAction: (id, action) => {
      actions.push([id, action]);
    },
    pendingActionIds: new Set([first.key]),
    threads: [first, second],
  });
  try {
    const firstCard = screen.getByTestId("margin-comment-first");
    const secondCard = screen.getByTestId("margin-comment-second");
    expect(firstCard).toHaveAttribute("aria-busy", "true");
    expect(secondCard.getAttribute("aria-busy")).toBeNull();
    expect(within(firstCard).queryByRole("status")).not.toBeNull();
    // A disabled button would drop the focus it holds and swallow the click; the margin queues
    // the click instead, so the buttons stay live while a save is in flight.
    for (const card of [firstCard, secondCard]) {
      for (const name of ["Accept suggestion", "Reject suggestion"]) {
        expect((within(card).getByRole("button", { name }) as HTMLButtonElement).disabled).toBe(
          false
        );
      }
    }
    await user.click(within(secondCard).getByRole("button", { name: "Accept suggestion" }));
    expect(actions).toEqual([["second", "accept"]]);
  } finally {
    view.unmount();
  }
});

test("an anchored card's placement ignores the margin's own scroll", () => {
  // A card's `top` is an offset inside the anchored region, and the region rides the margin's
  // scroll. Measuring the mark against the region where it currently sits folds that scroll in:
  // the margin scrolls a linked card into view, the next relayout places the card that much
  // lower, the column grows, and the next correction scrolls further still - 5,721 px to 12,351
  // over eight arriving asks with the document motionless (LEGION-215).
  const regionOrigin = 100;
  const editorTop = 220;
  const editor = document.createElement("article");
  const decoy = document.createElement("span");
  decoy.dataset.id = "open-mark";
  document.body.append(decoy, editor);
  let editorReads = 0;
  const placements = (top: number) =>
    Object.assign(new Map([["open-mark", { pos: 5, top }]]), { root: editor });
  const scrollport = document.createElement("div");
  document.body.append(scrollport);
  const mark = document.createElement("span");
  mark.setAttribute("data-id", "open-mark");
  editor.lastElementChild?.append(mark);
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    if (this === editor) editorReads++;
    if (this === mark || this === decoy)
      throw new Error("the card read an individual mark rectangle");
    const top =
      this === editor
        ? editorTop
        : this.getAttribute("aria-label") === "Anchored comments"
          ? regionOrigin - scrollport.scrollTop
          : 0;
    return { bottom: top, height: 0, left: 0, right: 0, top, width: 0, x: 0, y: top } as DOMRect;
  });

  const view = renderList({ markPlacements: placements(180) }, scrollport);
  try {
    expect(screen.getByTestId("margin-comment-open").parentElement?.style.top).toBe("300px");

    scrollport.scrollTop = 800;
    const before = editorReads;
    view.rerender(list({ markPlacements: placements(180) }));

    expect(screen.getByTestId("margin-comment-open").parentElement?.style.top).toBe("300px");
    expect(editorReads - before).toBe(1);
    view.rerender(list({ markPlacements: placements(220) }));
    expect(screen.getByTestId("margin-comment-open").parentElement?.style.top).toBe("340px");
  } finally {
    view.unmount();
    rect.mockRestore();
    decoy.remove();
    editor.remove();
    scrollport.remove();
  }
});

test("equal placement reports follow editor and region moves, and replaced or missing marks", () => {
  const editor = document.createElement("div");
  for (const [name, value] of Object.entries(editorAttributes)) {
    editor.setAttribute(name, value);
  }
  let mark = document.createElement("span");
  mark.setAttribute("data-id", "open-mark");
  editor.append(mark);
  document.body.append(editor);
  let editorTop = 40;
  let regionTop = 100;
  let offset = 180;
  let reportedTop = 180;
  let pos = 5;
  // The mark's viewport top is its offset inside the editor plus the editor's top.
  const viewportTop = (element: Element): number => {
    if (element === mark) return editorTop + offset;
    if (element === editor) return editorTop;
    if (element.getAttribute("aria-label") === "Anchored comments") return regionTop;
    return 0;
  };
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    return new DOMRect(0, viewportTop(this), 200, 0);
  });
  const report = () =>
    list({ markPlacements: new Map([["open-mark", { pos, top: reportedTop }]]) });
  const view = render(report());
  try {
    const card = screen.getByTestId("margin-comment-open");
    expect(card.parentElement?.style.top).toBe("120px");

    // Reports are editor-relative. Equal reports must still move a card with its editor, or
    // against a region moved by content above it, without remounting the card.
    editorTop = 100;
    view.rerender(report());
    expect(card.parentElement?.style.top).toBe("180px");
    regionTop = 140;
    view.rerender(report());
    expect(card.parentElement?.style.top).toBe("140px");

    offset = 230;
    reportedTop = 230;
    pos += 1;
    view.rerender(report());
    expect(card.parentElement?.style.top).toBe("190px");

    // A replacement must use the new live element even before its new report arrives.
    mark.remove();
    mark = document.createElement("span");
    mark.setAttribute("data-id", "open-mark");
    editor.append(mark);
    offset = 350;
    view.rerender(report());
    expect(card.parentElement?.style.top).toBe("310px");
    expect(screen.getByTestId("margin-comment-open")).toBe(card);

    // With no drawn mark the card falls back to the report's own top, not an editor offset.
    mark.remove();
    view.rerender(report());
    expect(card.parentElement?.style.top).toBe("230px");

    editor.append(mark);
    offset = 410;
    view.rerender(report());
    expect(card.parentElement?.style.top).toBe("370px");
  } finally {
    view.unmount();
    rect.mockRestore();
    editor.remove();
  }
});

// The anchored region stands as tall as its lowest card, and follows a card's height the moment
// the card changes, not at the next render. A reply composer's picker opens inside a card and
// closes again with no render of the list: a region that read the cards' heights at render kept
// the open height until an unrelated render - the hover a pointer makes on its way to Send - read
// it again, and the margin's scroll clamped under the press, so the click missed the button.
test("the anchored region follows its card's height when the card resizes, with no render", () => {
  const resize = installResizeObserver();
  let height = 300;
  const view = renderList();
  try {
    const wrapper = screen.getByTestId("margin-comment-open").parentElement;
    if (wrapper === null) throw new Error("the card has no wrapper");
    wrapper.getBoundingClientRect = () => new DOMRect(0, 0, 200, height);
    resize.resize(wrapper);
    const region = screen.getByRole("region", { name: "Anchored comments" });
    expect(region.style.minHeight).toBe(`${180 + 300 + 8}px`);
    height = 250;
    resize.resize(wrapper);
    expect(region.style.minHeight).toBe(`${180 + 250 + 8}px`);
  } finally {
    view.unmount();
    resize.restore();
  }
});
