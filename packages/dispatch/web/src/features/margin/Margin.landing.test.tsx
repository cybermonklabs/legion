import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  // biome-ignore lint/style/noRestrictedImports: the reader's wheel and the margin's own scroll events, which user-event has no form for
  fireEvent,
  type RenderResult,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useMemo, useState } from "react";
import { createPortal } from "react-dom";
import { MemoryRouter } from "react-router-dom";

import { nextFrame as oneFrame } from "../../__tests__/frames";
import { api } from "../../api/client";
import type { Artifact, Ask, Comment, IssueDetails } from "../../api/types";
import { useDrawerPage } from "../issue-page/drawer-page";
import {
  type MarginDrawer,
  type MarginDrawerPage,
  type MarginFill,
  MarginSlotProvider,
  useFillMarginSlot,
} from "../issue-page/margin-slot";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { type KeyBindingDescription, useKeymap } from "../shell/keymap";
import { ShortcutHelp } from "../shell/ShortcutHelp";
import { Margin } from "./Margin";
import { MarginProvider, useMargin } from "./margin-context";
import {
  anchoredAsk,
  CommentLink,
  comment,
  DESKTOP_WIDTH,
  issue,
  KeptDetailsLinks,
  markedCommentPath,
  PHONE_WIDTH,
  ReportEmptyLayoutButton,
  SameCommentLink,
  SelectedItemLabel,
  specArtifact,
  stubViewport,
} from "./margin-fixture";
import { RELAYOUT_SETTLES_FRAMES } from "./useCardHold";

// The reply composer the landing card opens (`MentionField`) draws again when the lazy Markdown
// engine lands. A row that waits outside `act` - the scroll stream below waits a frame at a time -
// would take that draw outside it whenever the engine lands late, which the cold lane makes every
// time. So each row starts with the engine loaded, whatever ran before it.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const secondComment: Comment = {
  ...comment,
  anchor: comment.anchor === null ? null : { ...comment.anchor, mark_id: "m-2" },
  body: "and this one?",
  id: "comment-2",
};

/** The anchored ask's own thread, which its margin card reads: the ask as the fixture has it,
 *  with nothing answered, edited, replied or followed. */
function answerAnchoredAsk() {
  return spyOn(api, "getAsk").mockResolvedValue({
    answers: [],
    ask: anchoredAsk,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  });
}

function stubRects(cardTop: () => number): () => void {
  const bounds = (top: number, height: number) =>
    ({
      bottom: top + height,
      height,
      left: 0,
      right: 384,
      toJSON: () => ({}),
      top,
      width: 384,
      x: 0,
      y: top,
    }) as DOMRect;
  // Stubbed on Element, the prototype that owns the method: patching HTMLElement would leave an
  // own property behind that shadows every other suite's spy on Element.
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    if (this.getAttribute("data-testid") === "margin-sheet") {
      return bounds(0, 600);
    }
    if (this.hasAttribute("data-margin-item")) {
      return bounds(cardTop(), 80);
    }
    return bounds(0, 0);
  });
  return () => rect.mockRestore();
}

/** Stubs `scrollTo` on every element, the call the margin brings a card into view with. On
 *  Element, which owns the method, for the reason `stubRects` gives. */
function stubScrollTo() {
  return spyOn(Element.prototype, "scrollTo").mockImplementation(() => {});
}

function landingClient(comments: Comment[], asks: Ask[] = []): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["inbox"], asks);
  queryClient.setQueryData(["asks", issue.key], asks);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(["comments", issue.key], comments);
  return queryClient;
}

function renderCommentLinkLanding(comments: Comment[] = [comment], asks: Ask[] = []): RenderResult {
  return render(
    <MemoryRouter
      initialEntries={[`${buildIssuePath({ key: issue.key, kind: "spec" })}?comment=comment-1`]}
    >
      <QueryClientProvider client={landingClient(comments, asks)}>
        <MarginProvider>
          <SelectedItemLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** One rendering frame (`__tests__/frames.ts`), inside `act`, so whatever the reply composer
 *  draws in the frame - its field taking focus, a timer of its own landing - draws inside it. A
 *  frame is the unit the hold's relayout window counts. */
async function nextFrame(): Promise<void> {
  await act(async () => {
    await oneFrame();
  });
}

/**
 * Waits until the margin has held its shape for a whole relayout window: `RELAYOUT_SETTLES_FRAMES`
 * rendering frames and one more with no change of the kind the hold counts as a relayout
 * (`useCardHold`'s observer). Frames are the hold's own unit, not milliseconds: a correction it
 * owes a relayout runs in the first frame after it, and its window closes by the last, so a
 * scroll it has not made by then it will not make, and every "nothing more moved" below is read
 * after the frames it could have moved in. Whatever the margin is still rendering restarts the
 * count, so what follows is judged on its own. The wait takes one frame after another, each inside
 * `act` (`nextFrame`), with no real time between them outside it, so a timer of the reply composer
 * landing in the wait draws inside `act`; it is `turnsUntil`'s, which fails naming what it waited
 * for at the row's deadline read in real time, if the margin never stops changing.
 */
async function marginSettled(): Promise<void> {
  let stillFrames = 0;
  const changes = new MutationObserver(() => {
    stillFrames = 0;
  });
  changes.observe(screen.getByTestId("margin-sheet"), {
    attributeFilter: ["class", "style"],
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  try {
    await turnsUntil(
      "the margin to hold its shape for a whole relayout window",
      () => stillFrames > RELAYOUT_SETTLES_FRAMES,
      {
        turn: async () => {
          await nextFrame();
          stillFrames += 1;
        },
      }
    );
  } finally {
    changes.disconnect();
  }
}

test("a phone comment deep link highlights its card without expanding it or opening the Thread dialog", async () => {
  // The link's destination on a phone is the Conversation turn. The margin marks the card so the
  // reader finds it when they open the review panel, but a thread on a phone opens only in the
  // Thread dialog: an inline expansion left behind here would strand a Reply composer whose Cancel
  // opens the fullscreen thread (#1239).
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const view = render(
    <MemoryRouter
      initialEntries={[buildIssuePath({ id: comment.id, key: issue.key, kind: "comment" })]}
    >
      <QueryClientProvider client={landingClient([comment])}>
        <MarginProvider>
          <SelectedItemLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe(comment.id)
    );
    expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument();
    expect(screen.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "false");
    const card = screen.queryByTestId(`margin-comment-${comment.id}`);
    expect(card?.getAttribute("aria-expanded") ?? "false").toBe("false");
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

/** The new page's fill of the margin's slot, at its plainest: the margin's own content. */
const passThrough: MarginFill = (content) => content;

/** What the new issue page's root does for Details while it is mounted: it sets the drawer's
 *  words and its address rule (`drawer-page.ts`), and, where `fills`, fills the margin's slot so
 *  the margin's cards are drawn in Details. */
function NewPageRoot({ fills }: { fills: boolean }): null {
  useDrawerPage(issue);
  useFillMarginSlot(fills ? passThrough : undefined);
  return null;
}

/** The shell's Details drawer as `app.tsx` holds it, closed on the load unless `open`. */
function Details({
  children,
  fills = false,
  open: openAtLoad = false,
}: {
  children: ReactNode;
  fills?: boolean;
  open?: boolean;
}): ReactNode {
  const [open, setOpen] = useState(openAtLoad);
  const [page, setPage] = useState<MarginDrawerPage | undefined>(undefined);
  const drawer = useMemo<MarginDrawer>(() => ({ open, page, setOpen, setPage }), [open, page]);
  return (
    <MarginSlotProvider drawer={drawer} drawsSlot>
      <NewPageRoot fills={fills} />
      {children}
    </MarginSlotProvider>
  );
}

// R20: on the new issue page a comment's own route, and `?comment=` on an
// issue's address, open the outline on the comment's node, focused. The margin in Details marks
// its copy of the comment and expands nothing at a desktop width either: an expanded thread's
// Reply box takes the focus off that node as it mounts.
test("a desktop link to a comment's node marks its card without expanding its thread", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  // The card below the margin's view, as main's deep-link case puts it, so a hold on it would
  // scroll the margin: only the address's rule keeps it still.
  const restoreRects = stubRects(() => 900);
  const scrollTo = stubScrollTo();
  try {
    for (const path of [
      buildIssuePath({ id: comment.id, key: issue.key, kind: "comment" }),
      `${buildIssuePath({ key: issue.key, kind: "spec" })}?comment=${comment.id}`,
    ]) {
      scrollTo.mockClear();
      const view = render(
        <MemoryRouter initialEntries={[path]}>
          <QueryClientProvider client={landingClient([comment])}>
            <MarginProvider>
              <Details fills open>
                <SelectedItemLabel />
                <Margin />
              </Details>
            </MarginProvider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      try {
        await waitFor(() =>
          expect(screen.getByLabelText("Selected margin item").textContent).toBe(comment.id)
        );
        await marginSettled();
        expect(
          screen.getByTestId(`margin-comment-${comment.id}`).getAttribute("aria-expanded"),
          `${path} expands the comment's thread`
        ).toBe("false");
        expect(screen.queryByRole("textbox", { name: "Reply" })).not.toBeInTheDocument();
        expect(scrollTo, `${path} scrolls the margin to the comment's card`).not.toHaveBeenCalled();
      } finally {
        view.unmount();
      }
    }
  } finally {
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});

// R14: Details is closed on every load, but a reader who follows a link to
// a comment beside its document asked to see that comment's card, so the drawer opens for it -
// once, so their Close keeps it closed. A link to a comment's node lands on the outline and
// leaves Details closed.
test("a link to a card beside its document opens Details on it, and a link to a node does not", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  try {
    for (const [path, opens] of [
      [markedCommentPath(comment.id), true],
      [buildIssuePath({ id: comment.id, key: issue.key, kind: "comment" }), false],
      [`${buildIssuePath({ key: issue.key, kind: "spec" })}?comment=${comment.id}`, false],
    ] as const) {
      const view = render(
        <MemoryRouter initialEntries={[path]}>
          <QueryClientProvider client={landingClient([comment])}>
            <MarginProvider>
              <Details>
                <SelectedItemLabel />
                <Margin />
              </Details>
            </MarginProvider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      try {
        await waitFor(() =>
          expect(screen.getByLabelText("Selected margin item").textContent).toBe(comment.id)
        );
        await marginSettled();
        const details = screen.getByTestId("desktop-margin-shell");
        expect(
          details.hasAttribute("hidden"),
          `${path} ${opens ? "left Details closed" : "opened Details"}`
        ).toBe(!opens);
        if (opens) {
          await user.click(screen.getByRole("button", { name: "Close" }));
          await marginSettled();
          expect(details.hasAttribute("hidden"), "Details opened again after its Close").toBe(true);
        }
      } finally {
        view.unmount();
      }
    }
  } finally {
    restoreMatchMedia();
    scrollTo.mockRestore();
  }
});

// R14: on a phone Details is a sheet over the whole page, so a link followed inside
// it closes the sheet. The page draws its panels into the drawer through a portal, outside the
// drawer's React tree, so the drawer must hear the link's click from the DOM.
test("on a phone, a link followed in a panel portaled into Details closes the sheet", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const tree = (target: Element | null) => (
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={landingClient([])}>
        <MarginProvider>
          <Details open>
            <Margin />
          </Details>
          {target === null
            ? null
            : createPortal(
                <a href="/issues/CORE-2" onClick={(event) => event.preventDefault()}>
                  a panel's link
                </a>,
                target
              )}
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(null));
  try {
    const details = await screen.findByTestId("desktop-margin-shell");
    await waitFor(() => expect(details.hasAttribute("hidden")).toBe(false));
    view.rerender(tree(details));
    await user.click(screen.getByRole("link", { name: "a panel's link" }));
    await waitFor(() =>
      expect(
        details.hasAttribute("hidden"),
        "a link followed in a portaled panel left the phone's Details open"
      ).toBe(true)
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

// A link that carries `KEEPS_DETAILS_ATTRIBUTE`, or stands inside an element that does, such as a
// history turn's time link (`KeptDetailsLinks`), is followed with the phone's sheet left open; a
// plain link beside it still closes the sheet.
test("on a phone, a link that keeps Details open leaves the sheet open, and a plain link still closes it", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const tree = (target: Element | null) => (
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={landingClient([])}>
        <MarginProvider>
          <Details open>
            <Margin />
          </Details>
          {target === null
            ? null
            : createPortal(
                <>
                  <KeptDetailsLinks />
                  <a href="/issues/CORE-2" onClick={(event) => event.preventDefault()}>
                    a panel's link
                  </a>
                </>,
                target
              )}
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(null));
  try {
    const details = await screen.findByTestId("desktop-margin-shell");
    await waitFor(() => expect(details.hasAttribute("hidden")).toBe(false));
    view.rerender(tree(details));
    for (const name of ["a turn's time", "a link inside a turn"]) {
      await user.click(screen.getByRole("link", { name }));
      await marginSettled();
      expect(
        details.hasAttribute("hidden"),
        `"${name}", which keeps Details open, closed the phone's Details`
      ).toBe(false);
    }
    await user.click(screen.getByRole("link", { name: "a panel's link" }));
    await waitFor(() =>
      expect(
        details.hasAttribute("hidden"),
        "a plain link beside the kept ones left the phone's Details open"
      ).toBe(true)
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

/** The list of keys over the page, as `app.tsx` binds its `?`. */
function ListOfKeys(): ReactNode {
  const [snapshot, setSnapshot] = useState<readonly KeyBindingDescription[] | null>(null);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "help",
      keys: "?",
      label: "Keyboard shortcuts",
      run: () => setSnapshot([]),
    },
  ]);
  return <ShortcutHelp onClose={() => setSnapshot(null)} snapshot={snapshot} />;
}

// R14: Escape closes the innermost layer. With the list of keys open over Details, Escape closes
// the list alone, wherever the focus is: on the list itself in the frame before its filter takes
// it, or on the page after a press on the list's own text.
test("with the list of keys over Details, Escape closes the list alone, the focus outside it", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={landingClient([])}>
        <KeymapProvider>
          <MarginProvider>
            <Details open>
              <Margin />
            </Details>
            <ListOfKeys />
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const details = await screen.findByTestId("desktop-margin-shell");
    const close = await screen.findByTestId("details-close");
    act(() => close.focus());
    const list = () => screen.queryByRole("dialog", { name: "Keyboard shortcuts" });

    // The list holds the focus itself until its filter takes it a frame after it opens; with that
    // frame held, the Escape lands on the list, not on Details' Close.
    const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
    try {
      await user.keyboard("?");
      expect(list(), "? drew no list of keys").not.toBeNull();
      expect(document.activeElement, "the list left the focus behind it as it opened").toBe(list());
      await user.keyboard("{Escape}");
    } finally {
      frames.mockRestore();
    }
    expect(list(), "Escape before the list took the focus left the list open").toBeNull();
    expect(details.hasAttribute("hidden"), "that Escape closed Details under the list").toBe(false);

    await user.keyboard("?");
    await user.click(screen.getByRole("heading", { name: "Keyboard shortcuts" }));
    expect(document.activeElement, "a press on the list's text kept the focus").toBe(document.body);
    await user.keyboard("{Escape}");
    expect(list(), "Escape with the focus on the page left the list open").toBeNull();
    expect(details.hasAttribute("hidden"), "that Escape closed Details under the list").toBe(false);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("a desktop comment deep link activates Comments and scrolls its card from Pinned", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listComments = spyOn(api, "listComments").mockResolvedValue([comment]);
  const restoreRects = stubRects(() => 900);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);

  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: "CORE-1", kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <CommentLink />
          <SelectedItemLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByTestId("margin-comment-comment-1");
    await user.click(screen.getByRole("tab", { name: "Pinned" }));
    expect(screen.getByRole("tab", { name: "Pinned" })).toHaveAttribute("aria-selected", "true");

    await user.click(screen.getByRole("button", { name: "Open comment" }));

    await waitFor(() => {
      expect(screen.getByRole("tab", { name: "Comments" })).toHaveAttribute(
        "aria-selected",
        "true"
      );
      expect(scrollTo).toHaveBeenCalled();
    });
    const card = screen.getByTestId("margin-comment-comment-1");
    await user.click(card);
    expect(screen.getByLabelText("Selected margin item").textContent).toBe("comment-1");
  } finally {
    view.unmount();
    restoreMatchMedia();
    getIssue.mockRestore();
    getInbox.mockRestore();
    listIssueAsks.mockRestore();
    getMyState.mockRestore();
    listComments.mockRestore();
    restoreRects();
    scrollTo.mockRestore();
  }
});

test("a reader who lands on a comment link can still select another card", async () => {
  const user = userEvent.setup();
  // The URL keeps naming its item for the whole visit, so reading it ahead of the reader's own
  // selection - or re-applying it on every render - would pin the linked card as the selected one
  // and leave every later click with nothing to show for it.
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  const getAsk = answerAnchoredAsk();
  const view = renderCommentLinkLanding([comment, secondComment], [anchoredAsk]);

  try {
    const linked = await screen.findByTestId("margin-comment-comment-1");
    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe("comment-1")
    );
    expect(linked).toHaveAttribute("aria-current", "true");

    await user.click(screen.getByTestId("margin-comment-comment-2"));

    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe("comment-2")
    );
    const second = screen.getByTestId("margin-comment-comment-2");
    expect(second).toHaveAttribute("aria-current", "true");
    expect(second).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByTestId("margin-comment-comment-1").getAttribute("aria-current")).toBeNull();
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
    getAsk.mockRestore();
  }
});

test("a reader who lands on a comment link can select a Needs you ask", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  const getAsk = answerAnchoredAsk();
  const view = renderCommentLinkLanding([comment], [anchoredAsk]);

  try {
    await screen.findByTestId("margin-comment-comment-1");
    await user.click(await screen.findByTestId(`ask-${anchoredAsk.id}`));

    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe(anchoredAsk.id)
    );
    expect(screen.getByTestId("margin-comment-comment-1").getAttribute("aria-current")).toBeNull();
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
    getAsk.mockRestore();
  }
});

test("following the same comment link again brings the reader back to its card", async () => {
  const user = userEvent.setup();
  // Once per link is once per navigation: the URL still names comment-1 after the reader has
  // moved to another card, so a link back to it has to be honoured rather than seen as already
  // applied.
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  const view = render(
    <MemoryRouter
      initialEntries={[`${buildIssuePath({ key: issue.key, kind: "spec" })}?comment=comment-1`]}
    >
      <QueryClientProvider client={landingClient([comment, secondComment])}>
        <MarginProvider>
          <SameCommentLink />
          <SelectedItemLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByTestId("margin-comment-comment-1");
    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe("comment-1")
    );

    await user.click(screen.getByTestId("margin-comment-comment-2"));
    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe("comment-2")
    );

    await user.click(screen.getByRole("button", { name: "Open the same comment" }));

    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe("comment-1")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
  }
});

test("following a second comment link selects the item that link names", async () => {
  const user = userEvent.setup();
  // The route selection is applied once per link, not once ever: a reader who follows another
  // link from the same page has to land on its card.
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  const view = render(
    <MemoryRouter
      initialEntries={[`${buildIssuePath({ key: issue.key, kind: "spec" })}?comment=comment-2`]}
    >
      <QueryClientProvider client={landingClient([comment, secondComment])}>
        <MarginProvider>
          <CommentLink />
          <SelectedItemLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByTestId("margin-comment-comment-2");
    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe("comment-2")
    );

    await user.click(screen.getByRole("button", { name: "Open comment" }));

    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe("comment-1")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
  }
});

test("the margin holds a linked card in view while the margin is still filling in", async () => {
  // The margin arrives in pieces. On the frame it first has the card, the open document has
  // published no mark offsets, so every anchored card is stacked at the top of the margin and
  // the linked one is trivially in view; its real placement lands hundreds of milliseconds
  // later, and the asks that need the reader render above it later still. A margin that scrolls
  // once, or stops the first time the card is in view, leaves it below the fold.
  let cardTop = 0;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);

  const view = renderCommentLinkLanding();

  try {
    const card = await screen.findByTestId("margin-comment-comment-1");
    const placement = card.parentElement;
    if (placement === null) {
      throw new Error("Expected the anchored card to be positioned by its placement wrapper");
    }
    // Unplaced at the top of the margin, the card needs no scroll - and is not settled.
    await marginSettled();
    const beforePlacement = scrollTo.mock.calls.length;
    expect(beforePlacement).toBe(0);

    // The document's marks land and the card takes its real place, far below the scrollport.
    cardTop = 1826;
    act(() => placement.setAttribute("style", "position: absolute; top: 1826px;"));
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(beforePlacement));

    // Inside the scrollport, the margin leaves the card - and the reader's scrolling - alone.
    cardTop = 120;
    act(() => placement.setAttribute("style", "position: absolute; top: 120px;"));
    await marginSettled();
    const settled = scrollTo.mock.calls.length;
    act(() => placement.setAttribute("style", "position: absolute; top: 140px;"));
    await marginSettled();
    expect(scrollTo.mock.calls.length).toBe(settled);

    // Cards rendered above push it back out of the scrollport: the margin brings it back.
    cardTop = 900;
    act(() => placement.setAttribute("style", "position: absolute; top: 900px;"));
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(settled));
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});

test("the margin stops correcting a linked card once the reader scrolls the margin", async () => {
  let cardTop = 900;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);

  const view = renderCommentLinkLanding();

  try {
    const card = await screen.findByTestId("margin-comment-comment-1");
    const placement = card.parentElement;
    if (placement === null) {
      throw new Error("Expected the anchored card to be positioned by its placement wrapper");
    }
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(0));

    // user-event has no form for a wheel: `hover` sends a fixed mouse sequence and no wheel.
    fireEvent.wheel(screen.getByTestId("margin-sheet"));
    await marginSettled();
    const afterReader = scrollTo.mock.calls.length;

    cardTop = 1200;
    act(() => placement.setAttribute("style", "position: absolute; top: 1200px;"));
    await marginSettled();
    expect(scrollTo.mock.calls.length).toBe(afterReader);
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});

/** The comment link's landing beside a document that registers and reports an empty layout on
 *  the "Report layout" press: by default the spec the margin shows cards for. */
function renderLandingWithReport(artifactId?: string): RenderResult {
  return render(
    <MemoryRouter
      initialEntries={[`${buildIssuePath({ key: issue.key, kind: "spec" })}?comment=comment-1`]}
    >
      <QueryClientProvider client={landingClient([comment])}>
        <MarginProvider>
          <ReportEmptyLayoutButton artifactId={artifactId} />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("a press in the document takes over once the document has reported an empty layout", async () => {
  const user = userEvent.setup();
  // The signal is the document saying it reported, not the size of what it reported: an orphaned
  // comment on a document with no live mark and no typed ask block publishes empty maps, and a
  // gate that read their size would hold that landing against the reader for ever.
  let cardTop = 900;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  // The spec's margin reads the issue's decisions, which this issue has none of.
  const getIssueDecisions = spyOn(api, "getIssueDecisions").mockResolvedValue({
    decisions: [],
    document: null,
    entries: [],
    open_questions: [],
  });
  const view = renderLandingWithReport();

  try {
    const card = await screen.findByTestId("margin-comment-comment-1");
    const placement = card.parentElement;
    if (placement === null) {
      throw new Error("Expected the anchored card to be positioned by its placement wrapper");
    }
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(0));

    await user.click(screen.getByRole("button", { name: "Report layout" }));
    await marginSettled();
    act(() => {
      document.body.dispatchEvent(new window.PointerEvent("pointerdown", { bubbles: true }));
    });
    await marginSettled();
    const afterReader = scrollTo.mock.calls.length;

    cardTop = 1200;
    act(() => placement.setAttribute("style", "position: absolute; top: 1200px;"));
    await marginSettled();
    expect(scrollTo.mock.calls.length).toBe(afterReader);
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
    getIssueDecisions.mockRestore();
  }
});

test("a press in the document leaves the hold armed while the layout reported is another document's", async () => {
  const user = userEvent.setup();
  // A document the route has left can stay registered - hidden behind the next page's loading
  // view until that page's code arrives - with its layout reported. Its report says nothing
  // about where this margin's cards belong, so a press then is the reader arriving, not leaving.
  let cardTop = 900;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = renderLandingWithReport("artifact-handbook");

  try {
    const card = await screen.findByTestId("margin-comment-comment-1");
    const placement = card.parentElement;
    if (placement === null) {
      throw new Error("Expected the anchored card to be positioned by its placement wrapper");
    }
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(0));

    await user.click(screen.getByRole("button", { name: "Report layout" }));
    await marginSettled();
    act(() => {
      document.body.dispatchEvent(new window.PointerEvent("pointerdown", { bubbles: true }));
    });
    await marginSettled();
    const afterPress = scrollTo.mock.calls.length;

    cardTop = 1200;
    act(() => placement.setAttribute("style", "position: absolute; top: 1200px;"));
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(afterPress));
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});

/** The issue's Verification document. The new page stages it where a row of it is edited
 *  (`StagedDocument`): on the Conversation, at the address the row is on, which opens no
 *  document. */
const verificationArtifact: Artifact = {
  ...specArtifact,
  id: "artifact-verification",
  name: "verification.md",
  primary: false,
  ref_key: "CORE-1/verification",
  slug: "verification",
};

/** The fixture issue, with its Verification document beside its spec. */
const verifiedIssue: IssueDetails = {
  ...issue,
  artifacts: [specArtifact, verificationArtifact],
  verification_artifact_id: verificationArtifact.id,
};

const verificationMark = "m-verification";

/** A thread on a mark of the Verification document, beside the spec's `comment`. */
const verificationComment: Comment = {
  ...comment,
  anchor: {
    artifact_id: verificationArtifact.id,
    block_id: null,
    mark_id: verificationMark,
    orphaned: false,
    quote: "met",
    version: 1,
  },
  body: "Is this check met?",
  id: "comment-verification",
};

/** A document of another issue that stays registered, and reports its layout, behind the route
 *  the reader has moved on from (`useMarginSheet.ts`'s `placementsPublished`). */
const otherIssueDocumentId = "artifact-core-2-verification";

/** The spec thread's mark (`comment`): while the Verification document is staged, a mark of a
 *  document whose threads the margin does not show. */
const specMark = "m-1";

/** A mark no thread of the issue is on. */
const unthreadedMark = "m-unthreaded";

/** The reader's press on a mark of a document, as its editor reports a press on a mark
 *  (`ProofDocument`'s `onMarkClick`). */
function PressMark({ label, mark }: { label: string; mark: string }): ReactNode {
  const { focusItemForMark } = useMargin();
  return (
    <button onClick={() => focusItemForMark(mark)} type="button">
      {label}
    </button>
  );
}

/** The document on screen hidden with its editor still registered, which takes back the layout
 *  it reported (`ProofDocument`'s `withdrawPlacements`). */
function HideDocumentButton(): ReactNode {
  const { withdrawPlacements } = useMargin();
  return (
    <button onClick={() => withdrawPlacements()} type="button">
      Hide the document
    </button>
  );
}

/** The new page's Conversation, whose address opens no document, with Details closed and filled,
 *  over an issue that holds the spec's thread and the Verification document's. On "Report
 *  layout" a document registers and reports its layout: by default the staged Verification
 *  document. "Press the mark" presses the Verification document's mark; the two other presses
 *  name the spec's mark and a mark no thread is on. */
function renderStagedDocument(artifactId = verificationArtifact.id): RenderResult {
  const client = landingClient([comment, verificationComment]);
  client.setQueryData(["issue", issue.key], verifiedIssue);
  return render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "conversation" })]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <Details fills>
            <ReportEmptyLayoutButton artifactId={artifactId} />
            <HideDocumentButton />
            <PressMark label="Press the mark" mark={verificationMark} />
            <PressMark label="Press the spec's mark" mark={specMark} />
            <PressMark label="Press a mark of no thread" mark={unthreadedMark} />
            <Margin />
          </Details>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** The margin's card of the thread `root` begins, looked up afresh, since opening a thread draws
 *  its card again; null while the margin lists no such thread. */
function threadCard(root: Comment): HTMLElement | null {
  return screen.queryByTestId(`margin-comment-${root.id}`);
}

// Enter on a row of the Verification document stages that document on the Conversation, whose
// address opens none, so it is the document on screen. A press on one of its marks selects that
// mark's thread and opens Details on it, expanded, with its Reply. Until that document has
// reported its layout the margin shows the spec's threads.
test("a press on a mark of the staged Verification document opens Details on its thread, with its Reply", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  const view = renderStagedDocument();
  try {
    await waitFor(() =>
      expect(threadCard(comment), "the margin left out the spec's thread").not.toBeNull()
    );
    expect(threadCard(verificationComment)).toBeNull();

    await user.click(screen.getByRole("button", { name: "Report layout" }));
    await waitFor(() =>
      expect(
        threadCard(verificationComment),
        "the margin left out the thread of the Verification document on screen"
      ).not.toBeNull()
    );
    expect(
      threadCard(comment),
      "the spec's thread stayed beside the Verification document"
    ).toBeNull();
    const details = screen.getByTestId("desktop-margin-shell");
    expect(details.hasAttribute("hidden"), "Details opened before the press").toBe(true);

    await user.click(screen.getByRole("button", { name: "Press the mark" }));
    await waitFor(() => {
      const card = screen.getByTestId(`margin-comment-${verificationComment.id}`);
      expect(card, "the press left the mark's thread closed").toHaveAttribute(
        "aria-expanded",
        "true"
      );
      expect(within(card).getByRole("textbox", { name: "Reply" })).toBeInTheDocument();
    });
    expect(details.hasAttribute("hidden"), "the press left Details closed").toBe(false);
    expect(screen.getByTestId(`margin-comment-${verificationComment.id}`)).toHaveAttribute(
      "aria-current",
      "true"
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
  }
});

// On a phone Details is a sheet over the page, and a thread opens in a Thread view of its own
// inside it: the press on the staged Verification document's mark opens both, on that mark's
// thread, with its Reply.
test("on a phone, a press on a mark of the staged Verification document opens its thread, with its Reply, in Details", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const scrollTo = stubScrollTo();
  const view = renderStagedDocument();
  try {
    await user.click(await screen.findByRole("button", { name: "Report layout" }));
    await waitFor(() =>
      expect(
        threadCard(verificationComment),
        "the margin left out the thread of the Verification document on screen"
      ).not.toBeNull()
    );

    await user.click(screen.getByRole("button", { name: "Press the mark" }));
    const thread = await screen.findByRole("dialog", { name: "Thread" });
    expect(
      within(thread).getByTestId(`margin-comment-${verificationComment.id}`),
      "the Thread view holds another thread than the mark's"
    ).toHaveAttribute("aria-expanded", "true");
    expect(within(thread).getByRole("textbox", { name: "Reply" })).toBeInTheDocument();
    expect(
      screen.getByTestId("desktop-margin-shell").hasAttribute("hidden"),
      "the press left the phone's Details closed"
    ).toBe(false);
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
  }
});

/** A window above Details' sheet (`DETAILS_SHEET_QUERY`, 761 px and below), where Details stands
 *  beside the page, and still under the phone's 767 px (`PHONE_VIEWPORT_QUERY`). */
const DETAILS_BESIDE_PAGE_PHONE_WIDTH = 764;

// From 762 to 767 px the shell's phone query holds, but Details stands beside the page rather than
// covering it as a sheet, and draws no Thread view: a tap on a thread's card in Details opens the
// thread in its card, with its Reply, as it does at a desktop width.
test("beside the page at a phone's width, a tap on a thread's card in Details opens its thread", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DETAILS_BESIDE_PAGE_PHONE_WIDTH);
  const scrollTo = stubScrollTo();
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={landingClient([comment])}>
        <MarginProvider>
          <Details fills open>
            <Margin />
          </Details>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const card = await screen.findByTestId(`margin-comment-${comment.id}`);
    await user.click(within(card).getByRole("button", { expanded: false }));
    await waitFor(() => {
      const opened = screen.getByTestId(`margin-comment-${comment.id}`);
      expect(opened, "the tap left the thread closed").toHaveAttribute("aria-expanded", "true");
      expect(within(opened).getByRole("textbox", { name: "Reply" })).toBeInTheDocument();
    });
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
  }
});

/** Details on a desktop, a drawer beside the page, as the reader finds it; null while it is
 *  closed. */
function desktopDetails(): HTMLElement | null {
  return screen.queryByRole("complementary", { name: "Details" });
}

/** Details on a phone, a modal sheet over the page, as the reader finds it; null while it is
 *  closed. */
function phoneDetails(): HTMLElement | null {
  return screen.queryByRole("dialog", { name: "Details" });
}

/** The phone reader leaving the thread a press opened: Back out of its Thread view, then Close
 *  on the Details under it. */
async function leavePhoneThread(user: UserEvent): Promise<void> {
  const thread = screen.getByRole("dialog", { name: "Thread" });
  await user.click(within(thread).getByRole("button", { name: "Back" }));
  await waitFor(() =>
    expect(screen.queryByRole("dialog", { name: "Thread" }), "Back left the thread open").toBeNull()
  );
  const details = phoneDetails();
  if (details === null) throw new Error("Back closed the phone's Details with its thread");
  await user.click(within(details).getByRole("button", { name: "Close" }));
  await waitFor(() => expect(phoneDetails(), "Close left the phone's Details open").toBeNull());
}

// Each press on a mark asks for its thread. After the reader closed Details on the staged
// Verification document's thread, a press on the same mark opens Details on that thread again,
// with the reply the reader left unsent in it, though the margin's selection never changed. What
// the reader did not press leaves a closed Details closed: the document reporting its layout
// again, the document hidden and shown again with the press Details last answered, and a press
// on a mark the margin holds no card for, of a document it does not show or of no thread.
test("after Close, a press on the same mark of the staged Verification document opens Details on its thread again, with its Reply draft", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  const view = renderStagedDocument();
  const draft = "An unsent reply, kept across Close";
  try {
    await user.click(await screen.findByRole("button", { name: "Report layout" }));
    await waitFor(() =>
      expect(
        threadCard(verificationComment),
        "the margin left out the thread of the Verification document on screen"
      ).not.toBeNull()
    );
    await user.click(screen.getByRole("button", { name: "Press the mark" }));
    const opened = await screen.findByRole("complementary", { name: "Details" });
    await user.click(await within(opened).findByRole("textbox", { name: "Reply" }));
    await user.paste(draft);
    await user.click(within(opened).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(desktopDetails(), "Close left Details open").toBeNull());

    await user.click(screen.getByRole("button", { name: "Press the mark" }));
    const reopened = await screen.findByRole("complementary", { name: "Details" });
    await waitFor(() => {
      const card = within(reopened).getByTestId(`margin-comment-${verificationComment.id}`);
      expect(card, "Details opened again with the mark's thread closed").toHaveAttribute(
        "aria-expanded",
        "true"
      );
      expect(card).toHaveAttribute("aria-current", "true");
      expect(
        within(card).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value,
        "the thread's Reply lost the reader's draft"
      ).toBe(draft);
    });
    await user.click(within(reopened).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(desktopDetails(), "Close left Details open").toBeNull());

    await user.click(screen.getByRole("button", { name: "Report layout" }));
    await marginSettled();
    expect(desktopDetails(), "the document's layout report opened Details").toBeNull();
    await user.click(screen.getByRole("button", { name: "Hide the document" }));
    await waitFor(() => expect(threadCard(verificationComment)).toBeNull());
    await user.click(screen.getByRole("button", { name: "Report layout" }));
    await waitFor(() => expect(threadCard(verificationComment)).not.toBeNull());
    await marginSettled();
    expect(
      desktopDetails(),
      "the press Details had answered opened it again as its thread came back"
    ).toBeNull();
    for (const name of ["Press the spec's mark", "Press a mark of no thread"]) {
      await user.click(screen.getByRole("button", { name }));
      await marginSettled();
      expect(desktopDetails(), `"${name}" opened Details on the thread it last showed`).toBeNull();
    }

    await user.click(screen.getByRole("button", { name: "Press the mark" }));
    await waitFor(() =>
      expect(desktopDetails(), "a press on the mark after those left Details closed").not.toBeNull()
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
  }
});

// On a phone the same press opens Details, a modal sheet, and the Thread view in it again, after
// the reader went Back from the thread and closed Details: the Thread view holds the mark's
// thread, and its Reply the draft the reader left there. A layout report, and a press on a mark
// the margin holds no card for, open neither.
test("on a phone, after Back and Close, a press on the same mark opens Details and its thread again, with its Reply draft", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const scrollTo = stubScrollTo();
  const view = renderStagedDocument();
  const draft = "An unsent reply, kept across Back and Close";
  try {
    await user.click(await screen.findByRole("button", { name: "Report layout" }));
    await waitFor(() =>
      expect(
        threadCard(verificationComment),
        "the margin left out the thread of the Verification document on screen"
      ).not.toBeNull()
    );
    await user.click(screen.getByRole("button", { name: "Press the mark" }));
    const thread = await screen.findByRole("dialog", { name: "Thread" });
    await user.click(within(thread).getByRole("textbox", { name: "Reply" }));
    await user.paste(draft);
    await leavePhoneThread(user);

    await user.click(screen.getByRole("button", { name: "Press the mark" }));
    const details = await screen.findByRole("dialog", { name: "Details" });
    expect(details, "the phone's Details opened as no modal sheet").toHaveAttribute(
      "aria-modal",
      "true"
    );
    const reopened = await within(details).findByRole("dialog", { name: "Thread" });
    expect(
      within(reopened).getByTestId(`margin-comment-${verificationComment.id}`),
      "the Thread view holds another thread than the mark's"
    ).toHaveAttribute("aria-expanded", "true");
    await waitFor(() =>
      expect(
        within(reopened).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value,
        "the thread's Reply lost the reader's draft"
      ).toBe(draft)
    );
    await leavePhoneThread(user);

    for (const name of ["Report layout", "Press the spec's mark", "Press a mark of no thread"]) {
      await user.click(screen.getByRole("button", { name }));
      await marginSettled();
      expect(
        {
          details: phoneDetails() !== null,
          thread: screen.queryByRole("dialog", { hidden: true, name: "Thread" }) !== null,
        },
        `"${name}" opened Details or a thread in it`
      ).toEqual({ details: false, thread: false });
    }

    await user.click(screen.getByRole("button", { name: "Press the mark" }));
    const again = await screen.findByRole("dialog", { name: "Details" });
    await within(again).findByRole("dialog", { name: "Thread" });
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
  }
});

// Only the document on screen chooses the margin's threads. A staged document that is hidden
// takes its layout back with its editor still registered, and another issue's document, left
// registered behind the route, is none of this issue's: beside either the margin shows the
// spec's threads.
test("a hidden staged document, and another issue's document, leave the margin on the spec's threads", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  try {
    const staged = renderStagedDocument();
    try {
      await user.click(await screen.findByRole("button", { name: "Report layout" }));
      await waitFor(() =>
        expect(
          threadCard(verificationComment),
          "the margin left out the thread of the Verification document on screen"
        ).not.toBeNull()
      );
      await user.click(screen.getByRole("button", { name: "Hide the document" }));
      await waitFor(() =>
        expect(
          threadCard(comment),
          "the spec's thread did not come back once the Verification document was hidden"
        ).not.toBeNull()
      );
      expect(
        threadCard(verificationComment),
        "the hidden Verification document's thread stayed in the margin"
      ).toBeNull();
    } finally {
      staged.unmount();
    }

    const foreign = renderStagedDocument(otherIssueDocumentId);
    try {
      await waitFor(() => expect(threadCard(comment)).not.toBeNull());
      await user.click(screen.getByRole("button", { name: "Report layout" }));
      await marginSettled();
      expect(
        threadCard(comment),
        "another issue's document took the spec's thread out of the margin"
      ).not.toBeNull();
      expect(threadCard(verificationComment)).toBeNull();
    } finally {
      foreign.unmount();
    }
  } finally {
    restoreMatchMedia();
    scrollTo.mockRestore();
  }
});

test("a text update in the margin keeps its anchoring scroll from taking over", async () => {
  let cardTop = 900;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = renderCommentLinkLanding();

  try {
    const card = await screen.findByTestId("margin-comment-comment-1");
    const placement = card.parentElement;
    if (placement === null) {
      throw new Error("Expected the anchored card to be positioned by its placement wrapper");
    }
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(0));
    await marginSettled();

    const text = document.createTreeWalker(card, NodeFilter.SHOW_TEXT).nextNode();
    if (!(text instanceof Text)) {
      throw new Error("Expected the margin card to contain text");
    }
    const sheet = screen.getByTestId("margin-sheet");
    act(() => {
      text.data = `${text.data} after the reference title resolves`;
      sheet.scrollTop = 240;
      // The margin's own scroll event, which user-event has no form for.
      fireEvent.scroll(sheet);
    });
    await marginSettled();
    const afterReference = scrollTo.mock.calls.length;

    cardTop = 1400;
    act(() => placement.setAttribute("style", "position: absolute; top: 1400px;"));
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(afterReference));
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});

test("a scroll the margin did not perform, with nothing having changed, ends the hold", async () => {
  // The other half of the relayout window: a scroll that no layout change and no correction of
  // ours explains is the reader's, even without a gesture to recognise them by.
  let cardTop = 900;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);

  const view = renderCommentLinkLanding();

  try {
    const card = await screen.findByTestId("margin-comment-comment-1");
    const placement = card.parentElement;
    if (placement === null) {
      throw new Error("Expected the anchored card to be positioned by its placement wrapper");
    }
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(0));

    // Long enough for the margin's own relayout to have settled, so the scroll below is the
    // reader's and nothing else's.
    await marginSettled();
    const sheet = screen.getByTestId("margin-sheet");
    sheet.scrollTop = 404;
    // The reader's scroll with no gesture behind it, which user-event has no form for.
    fireEvent.scroll(sheet);
    await marginSettled();
    const afterReader = scrollTo.mock.calls.length;

    cardTop = 1200;
    act(() => placement.setAttribute("style", "position: absolute; top: 1200px;"));
    await marginSettled();
    expect(scrollTo.mock.calls.length).toBe(afterReader);
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});

test("a relayout that scrolls the margin twice leaves the hold alone", async () => {
  // One relayout moves the scroll more than once: anchoring while the content changes, then
  // clamping as it settles. A rule the first of those consumed read the second as the reader.
  let cardTop = 900;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);

  const view = renderCommentLinkLanding();

  try {
    const card = await screen.findByTestId("margin-comment-comment-1");
    const placement = card.parentElement;
    if (placement === null) {
      throw new Error("Expected the anchored card to be positioned by its placement wrapper");
    }
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(0));
    await marginSettled();

    const sheet = screen.getByTestId("margin-sheet");
    act(() => placement.setAttribute("style", "position: absolute; top: 950px;"));
    sheet.scrollTop = 120;
    // One relayout's two scrolls, which user-event has no form for.
    fireEvent.scroll(sheet);
    sheet.scrollTop = 240;
    fireEvent.scroll(sheet);
    await marginSettled();
    const beforeTheNextRelayout = scrollTo.mock.calls.length;

    cardTop = 1400;
    act(() => placement.setAttribute("style", "position: absolute; top: 1400px;"));
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(beforeTheNextRelayout));
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});

test("a stream of scrolls after one relayout does not slide the window along", async () => {
  // The window is re-opened by a layout change, never by a scroll landing inside it: otherwise a
  // reader's gesture-less scrolling - find-in-page, assistive tech - would hold it open forever.
  let cardTop = 900;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);

  const view = renderCommentLinkLanding();

  try {
    const card = await screen.findByTestId("margin-comment-comment-1");
    const placement = card.parentElement;
    if (placement === null) {
      throw new Error("Expected the anchored card to be positioned by its placement wrapper");
    }
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(0));
    await marginSettled();

    // One relayout, then a stream of scrolls one frame apart, so each lands inside the window the
    // one before it would have extended - a reader dragging a scrollbar the page sees no pointer
    // event for, or paging through find-in-page hits. Twelve frames is four windows' worth.
    const sheet = screen.getByTestId("margin-sheet");
    act(() => placement.setAttribute("style", "position: absolute; top: 950px;"));
    for (const step of [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12]) {
      sheet.scrollTop = 100 * step;
      // A gesture-less scroll of the reader's, which user-event has no form for.
      fireEvent.scroll(sheet);
      await nextFrame();
    }
    const afterReader = scrollTo.mock.calls.length;

    cardTop = 1400;
    act(() => placement.setAttribute("style", "position: absolute; top: 1400px;"));
    await marginSettled();
    expect(scrollTo.mock.calls.length).toBe(afterReader);
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});

test("a relayout's own scroll that lands after a long task leaves the hold alone", async () => {
  // The browser delivers a relayout's scroll at a rendering update, and a page busy mounting its
  // editor can go hundreds of milliseconds without one: CI's WebKit let the margin clamp to a
  // shorter content height, then delivered that clamp's scroll after a long task, and a window
  // timed on the wall clock read it as the reader. No frame has run here, so it is the layout's.
  let cardTop = 900;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);

  const view = renderCommentLinkLanding();

  try {
    const card = await screen.findByTestId("margin-comment-comment-1");
    const placement = card.parentElement;
    if (placement === null) {
      throw new Error("Expected the anchored card to be positioned by its placement wrapper");
    }
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(0));
    await marginSettled();

    const sheet = screen.getByTestId("margin-sheet");
    // The relayout, the long task after it and the clamp's scroll all happen on Bun's fake
    // clock, so whatever clock the page reads at the relayout and at the scroll is that one
    // clock (its fake `performance.now()` does not carry on from the real one). The long task:
    // half a second passes on every clock the page reads, and no rendering update runs in it.
    // The fake clock moves `Date.now()` and `performance.now()` 500 ms in one synchronous call
    // and runs no frame while it does: happy-dom runs a frame on the `setImmediate` it bound
    // when it loaded, which the fake clock does not hold, and which only a turn of the event
    // loop reaches. `useCardHold` counts rendering frames rather than milliseconds, so the
    // scroll still lands inside its window; a window a later implementation measured in time
    // reads half a second gone, and the reader.
    jest.useFakeTimers();
    try {
      placement.setAttribute("style", "position: absolute; top: 700px;");
      // The observer's callback is a microtask: it has seen the relayout before the long task.
      await Promise.resolve();
      jest.advanceTimersByTime(500);
      sheet.scrollTop = 300;
      // The clamp's own scroll, delivered at the end of that half second, before the real clock
      // comes back: user-event has no form for it.
      fireEvent.scroll(sheet);
    } finally {
      jest.useRealTimers();
    }
    await marginSettled();
    const afterClamp = scrollTo.mock.calls.length;

    cardTop = 1400;
    act(() => placement.setAttribute("style", "position: absolute; top: 1400px;"));
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(afterClamp));
  } finally {
    view.unmount();
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});
