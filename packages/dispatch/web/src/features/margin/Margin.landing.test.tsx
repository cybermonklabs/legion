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
import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import {
  Link,
  MemoryRouter,
  type NavigateFunction,
  useLocation,
  useNavigate,
} from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { nextFrame as oneFrame } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import { ApiError, api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Artifact, Ask, Comment, IssueDetails } from "../../api/types";
import { DISCARD_DRAFT_LABEL } from "../conversation/composer-words";
import { heldSends } from "../conversation/held-sends";
import { createEditor, type EditorHandle } from "../doc/editor";
import { ProofDocument } from "../doc/ProofDocument";
import { DocumentRuntime, type DocumentRuntimeValue } from "../doc/runtime";
import { useIssuePageChoice } from "../issue-page/choice";
import { useDrawerPage } from "../issue-page/drawer-page";
import { IssueIdentityRow } from "../issue-page/IssueIdentityRow";
import { IssueMarginCards } from "../issue-page/IssueMargin";
import {
  type MarginDrawer,
  type MarginDrawerPage,
  type MarginFill,
  MarginSlotProvider,
  useFillMarginSlot,
  useMarginDrawer,
  useMarginDrawerState,
} from "../issue-page/margin-slot";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { KeymapProvider } from "../shell/KeymapProvider";
import { type KeyBindingDescription, useKeymap } from "../shell/keymap";
import { ShortcutHelp } from "../shell/ShortcutHelp";
import { Margin } from "./Margin";
import { MarginProvider, marginReplySendKey, useMargin } from "./margin-context";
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
  stubDocumentBridge,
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

// The rows that draw the spec's live document beside the margin (`closeFixture`'s
// `markDocument`) have its text read answered as the ProofDocument suites answer it.
answerTextReadsWithTheSeededText();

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

/** Stubs `scrollTo` as `stubScrollTo` does, and keeps each element it was called on. */
function recordScrolls(): { readonly restore: () => void; readonly scrolled: Element[] } {
  const scrolled: Element[] = [];
  const spy = spyOn(Element.prototype, "scrollTo").mockImplementation(function (this: Element) {
    scrolled.push(this);
  });
  return { restore: () => spy.mockRestore(), scrolled };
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
function NewPageRoot({
  fills,
  documentCards = false,
}: {
  fills: boolean;
  documentCards?: boolean;
}): null {
  useDrawerPage(issue);
  const documentUp = useMargin().documentBridge !== undefined || !documentCards;
  const fill = useCallback(
    (conversation: ReactNode) =>
      documentCards ? (
        <IssueMarginCards conversation={documentUp ? conversation : undefined} />
      ) : (
        passThrough(conversation)
      ),
    [documentCards, documentUp]
  );
  useFillMarginSlot(fills ? fill : undefined);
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
  const readerClosed = useRef(false);
  const drawer = useMemo<MarginDrawer>(
    () => ({
      closedByReader: () => readerClosed.current,
      open,
      page,
      setOpen: (next, cause) => {
        if (cause === "reader") readerClosed.current = !next;
        setOpen(next);
      },
      setPage,
    }),
    [open, page]
  );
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
                <RecordingDocument asked={[]} report={{ current: undefined }} />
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

/** The reader's own control that opens Details, as the new page's Details control does. */
function OpenDetails(): ReactNode {
  const drawer = useMarginDrawer();
  return (
    <button onClick={() => drawer?.setOpen(true, "reader")} type="button">
      Open Details
    </button>
  );
}

// Holds each address's comments until after the optional reader act, then reads the resulting
// disclosure and focus; see the module doc of `components/focus-place.ts`. The card's hold moves
// no focus, so the reader's act elsewhere leaves it running: Details the reader opens holds the
// card in view. Their Close of the phone's review panel is a press in the margin, which ends the
// hold there as every press of theirs in it does (`useCardHold`).
for (const site of ["Details", "phone review sheet"] as const) {
  for (const acted of [false, true]) {
    test(`a late card ${acted ? "after the reader's first act leaves" : "before any reader act opens"} ${site}${acted ? " closed and preserves the focus" : ""}`, async () => {
      const phone = site === "phone review sheet";
      const panel = phone ? "the phone's review sheet" : "Details";
      const user = userEvent.setup();
      const artifact = { ...specArtifact, issue_key: null, primary: false };
      const item = phone ? { ...comment, issue_key: null } : comment;
      const read = Promise.withResolvers<Comment[]>();
      const listComments = spyOn(api, "listComments").mockImplementation(() => read.promise);
      const listArtifactComments = spyOn(api, "listArtifactComments").mockImplementation(
        () => read.promise
      );
      const client = landingClient([]);
      client.removeQueries({ queryKey: ["comments", issue.key] });
      client.setQueryData(["artifact-ref", `${artifact.project}/${artifact.slug}`], artifact);
      client.setQueryData(["artifact", artifact.id, "asks"], []);
      const restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
      const scrolls = recordScrolls();
      const restoreRects = stubRects(() => 900);
      const path = phone
        ? `/projects/${artifact.project}/documents/${artifact.slug}?comment=${item.id}`
        : markedCommentPath(item.id);
      const content = (
        <>
          <button type="button">Outside the margin</button>
          {phone ? null : <OpenDetails />}
          {phone ? null : <RecordingDocument asked={[]} report={{ current: undefined }} />}
          <SelectedItemLabel />
          <Margin />
        </>
      );
      const view = render(
        <MemoryRouter initialEntries={[path]}>
          <QueryClientProvider client={client}>
            <MarginProvider>{phone ? content : <Details fills>{content}</Details>}</MarginProvider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      try {
        await waitFor(() => expect(phone ? listArtifactComments : listComments).toHaveBeenCalled());
        const sheet = screen.getByTestId("margin-sheet");
        if (phone) expect(sheet).toHaveAttribute("data-expanded", "true");
        expect(screen.queryByTestId(`margin-comment-${item.id}`)).toBeNull();
        const outside = screen.getByRole("button", { name: "Outside the margin" });
        if (acted) {
          if (phone) {
            await user.click(screen.getByRole("button", { name: /^Close review panel/ }));
            expect(sheet).toHaveAttribute("data-expanded", "false");
          }
          await user.click(outside);
          expect(document.activeElement).toBe(outside);
        }
        scrolls.scrolled.length = 0;
        await act(async () => read.resolve([item]));
        await screen.findByTestId(`margin-comment-${item.id}`);
        await waitFor(() =>
          expect(screen.getByLabelText("Selected margin item").textContent).toBe(item.id)
        );
        await marginSettled();
        if (acted) {
          expect(document.activeElement, "the late card took the reader's focus").toBe(outside);
        }
        const opened = phone
          ? sheet.getAttribute("data-expanded") === "true"
          : !screen.getByTestId("desktop-margin-shell").hasAttribute("hidden");
        expect(
          opened,
          acted
            ? `the late card opened ${panel} after the reader's first act`
            : `the card's landing left ${panel} closed`
        ).toBe(!acted);
        if (acted && phone) {
          expect(scrolls.scrolled.length, "the margin scrolled after the reader's Close").toBe(0);
        } else if (acted) {
          scrolls.scrolled.length = 0;
          await user.click(screen.getByRole("button", { name: "Open Details" }));
          await marginSettled();
          expect(
            scrolls.scrolled.includes(screen.getByTestId("margin-sheet")),
            "the card's hold ended at the reader's first act"
          ).toBe(true);
        }
      } finally {
        read.resolve([item]);
        view.unmount();
        restoreRects();
        restoreViewport();
        scrolls.restore();
        listComments.mockRestore();
        listArtifactComments.mockRestore();
      }
    });
  }
}

/** The comment the address names, resolved: the margin folds it away with the resolved threads
 *  until something shows them. */
const resolvedComment: Comment = {
  ...comment,
  resolved: true,
  resolved_at: "2026-09-10T00:00:00Z",
  resolved_by: { id: "alice", kind: "user" },
};

/** The comment the address names, whose mark is gone: the margin brings the block its words stood
 *  in into the document's view in place of the mark (`marginItemBlockId`). */
const orphanedComment: Comment = {
  ...comment,
  anchor:
    comment.anchor === null ? null : { ...comment.anchor, block_id: "block-1", orphaned: true },
};

/** The open spec's editor as the rows below read it: registered with the margin, it keeps each
 *  mark and block the margin asks it to bring into view (`asked`), and reports its layout when the
 *  row calls `report`, as the editor does once it has drawn. */
function RecordingDocument({
  asked,
  report,
}: {
  asked: string[];
  report: { current: (() => void) | undefined };
}): null {
  const { registerDocument, setBlockPlacements, setMarkPlacements } = useMargin();
  useEffect(() => {
    registerDocument(
      stubDocumentBridge(specArtifact.id, {
        focusBlock: (blockId) => {
          asked.push(`block ${blockId}`);
        },
        focusMark: (markId) => {
          asked.push(`mark ${markId}`);
        },
      })
    );
    report.current = () => {
      setMarkPlacements(new Map([["m-1", { pos: 1, top: 900 }]]));
      setBlockPlacements(new Map([["block-1", { pos: 1, top: 900 }]]));
    };
    return () => registerDocument(undefined);
  }, [asked, registerDocument, report, setBlockPlacements, setMarkPlacements]);
  return null;
}

const lateLandings = [
  {
    linked: comment,
    site: "column",
    title:
      "a late card after the reader's first act is still held in the column's view, and its quote in the document's",
  },
  {
    linked: orphanedComment,
    site: "column",
    title:
      "a late orphaned card after the reader's first act still brings its block into the document's view",
  },
  {
    linked: resolvedComment,
    site: "column",
    title: "a late resolved card after the reader's first act is still shown and held in view",
  },
  {
    linked: comment,
    site: "phone",
    title: "a late card after the reader's first act is held in the review panel the reader opens",
  },
] as const;

// The address's scroll of its card into the margin's view (`useCardHold`), and of its quote, or
// of the block a quote whose mark is gone stood in, into the document's (`focusMark`,
// `focusBlock`), moves no focus, so the reader's first act ends none of them: each still lands for
// a card whose comments come in after that act, and on a phone the reader's own opening of the
// review panel holds the card. What the act ends is what of the landing would take the focus,
// here the thread's expansion, whose reply takes it; see the module doc of
// `components/focus-place.ts`.
for (const { linked, site, title } of lateLandings) {
  test(title, async () => {
    const phone = site === "phone";
    const user = userEvent.setup();
    const read = Promise.withResolvers<Comment[]>();
    const listComments = spyOn(api, "listComments").mockImplementation(() => read.promise);
    // The spec's margin reads the issue's decisions once its document reports, and this issue has
    // none.
    const getIssueDecisions = spyOn(api, "getIssueDecisions").mockResolvedValue({
      decisions: [],
      document: null,
      entries: [],
      open_questions: [],
    });
    const client = landingClient([]);
    client.removeQueries({ queryKey: ["comments", issue.key] });
    const restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
    const scrolls = recordScrolls();
    const restoreRects = stubRects(() => 900);
    const asked: string[] = [];
    const report: { current: (() => void) | undefined } = { current: undefined };
    const path = `${buildIssuePath({ key: issue.key, kind: "spec" })}?comment=${linked.id}`;
    const view = render(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={client}>
          <MarginProvider>
            <button type="button">Outside the margin</button>
            <RecordingDocument asked={asked} report={report} />
            <SelectedItemLabel />
            <Margin />
          </MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await waitFor(() => expect(listComments).toHaveBeenCalled());
      const outside = screen.getByRole("button", { name: "Outside the margin" });
      await user.click(outside);
      expect(document.activeElement).toBe(outside);
      scrolls.scrolled.length = 0;
      await act(async () => read.resolve([linked]));
      await waitFor(() =>
        expect(screen.getByLabelText("Selected margin item").textContent).toBe(linked.id)
      );
      await marginSettled();
      expect(document.activeElement, "the late card took the reader's focus").toBe(outside);
      const card = screen.queryByTestId(`margin-comment-${linked.id}`);
      expect(card !== null, "the late card was left folded away").toBe(true);
      expect(card?.getAttribute("aria-expanded"), "the late card expanded its thread").toBe(
        "false"
      );
      await act(async () => report.current?.());
      await marginSettled();
      const target = linked === orphanedComment ? "block" : "mark";
      expect(
        asked.includes(target === "block" ? "block block-1" : "mark m-1"),
        `the late card left its ${target} out of the document's view`
      ).toBe(true);
      if (phone) {
        await user.click(screen.getByRole("button", { name: /^Open review panel/ }));
        await marginSettled();
      }
      expect(
        scrolls.scrolled.includes(screen.getByTestId("margin-sheet")),
        "the card's hold ended at the reader's first act"
      ).toBe(true);
    } finally {
      read.resolve([linked]);
      view.unmount();
      restoreRects();
      restoreViewport();
      scrolls.restore();
      listComments.mockRestore();
      getIssueDecisions.mockRestore();
    }
  });
}

// A project document's address opens the phone's review panel once the margin knows the
// document, whose read can answer late, and that panel is a dialog that takes the focus: a read
// that answers after the reader's first act opens nothing (`useMarginSheet`'s `documentItemId`).
test("a project document read that answers after the reader's first act leaves the phone's review panel closed", async () => {
  const user = userEvent.setup();
  const artifact = { ...specArtifact, issue_key: null, primary: false };
  const documentRead = Promise.withResolvers<Artifact>();
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockImplementation(
    () => documentRead.promise
  );
  const listArtifactComments = spyOn(api, "listArtifactComments").mockResolvedValue([]);
  const client = landingClient([]);
  client.setQueryData(["artifact", artifact.id, "asks"], []);
  const restoreViewport = stubViewport(PHONE_WIDTH);
  const path = `/projects/${artifact.project}/documents/${artifact.slug}?comment=${comment.id}`;
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <button type="button">Outside the margin</button>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(getProjectArtifact).toHaveBeenCalled());
    const sheet = screen.getByTestId("margin-sheet");
    expect(sheet.getAttribute("data-expanded")).toBe("false");
    const outside = screen.getByRole("button", { name: "Outside the margin" });
    await user.click(outside);
    expect(document.activeElement).toBe(outside);
    await act(async () => documentRead.resolve(artifact));
    await waitFor(() => expect(listArtifactComments).toHaveBeenCalled());
    await marginSettled();
    expect(document.activeElement, "the late document read took the reader's focus").toBe(outside);
    expect(
      sheet.getAttribute("data-expanded"),
      "the late document read opened the phone's review panel"
    ).toBe("false");
  } finally {
    documentRead.resolve(artifact);
    view.unmount();
    restoreViewport();
    getProjectArtifact.mockRestore();
    listArtifactComments.mockRestore();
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

type CloseSite = "Review panel" | "Thread" | "Details";
interface CloseControls {
  drawer?: MarginDrawer;
  bindDocument?: () => void;
  fail?: () => void;
  filter?: (block: string) => void;
  replaceHost?: () => void;
  navigate?: NavigateFunction;
  portalTo?: (host: Element) => void;
  /** Each opening of Details asked of the shell's drawer, by its cause, in order. */
  openings?: string[];
  /** Presses a mark of the spec, where the fixture draws the document (`markDocument`). */
  pressMark?: (markId: string) => void;
  /** Mounts the margin again inside the same provider, which keeps what the reader pressed. */
  remountMargin?: () => void;
}

/** A read failure inside the shell's real margin boundary, separate from the margin's own data. */
function FailingMarginRead({ failed }: { failed: boolean }): null {
  if (failed) throw new Error("the margin read failed while its dialog was open");
  return null;
}

function CloseMarginControls({ controls }: { controls: CloseControls }): null {
  controls.filter = useMargin().filterToBlock;
  return null;
}

/** The shell's host choice and drawer state, with controls for the asynchronous replacements
 *  that take that host away. The opener deliberately outlives the host: cleanup must veto a
 *  connected saved target too, rather than rely on both elements happening to be removed. */
function CloseHosts({
  controls,
  document: runtime,
  holdDocument = false,
  landing = false,
}: {
  controls: CloseControls;
  holdDocument?: boolean;
  landing?: boolean;
  /** The spec's live document, drawn beside the margin when given. */
  document?: DocumentRuntimeValue;
}): ReactNode {
  const [choice] = useIssuePageChoice();
  const location = useLocation();
  const shell = useMarginDrawerState(location.pathname.split("/")[2]);
  // The shell's own drawer, which also notes each opening asked of it.
  const drawer = useMemo<MarginDrawer>(
    () => ({
      ...shell,
      setOpen: (next, cause) => {
        if (next) controls.openings?.push(cause);
        shell.setOpen(next, cause);
      },
    }),
    [controls, shell]
  );
  const [failed, setFailed] = useState(false);
  const [authenticated, setAuthenticated] = useState(true);
  const [portal, setPortal] = useState<Element | null>(null);
  const [marginMount, setMarginMount] = useState(0);
  const [documentBound, setDocumentBound] = useState(!holdDocument);
  controls.bindDocument = () => setDocumentBound(true);
  controls.drawer = drawer;
  controls.navigate = useNavigate();
  controls.fail = () => setFailed(true);
  controls.replaceHost = () => setAuthenticated(false);
  controls.portalTo = setPortal;
  controls.remountMargin = () => setMarginMount((mount) => mount + 1);
  return (
    <MarginProvider>
      <CloseMarginControls controls={controls} />
      <MarginSlotProvider drawer={choice === "outline" ? drawer : undefined} drawsSlot>
        <button type="button">Persistent opener</button>
        {landing ? (
          <>
            <OpenDetails />
            <SelectedItemLabel />
            <output aria-label="Margin address">
              {location.pathname}
              {location.search}
              {location.hash}
            </output>
          </>
        ) : null}
        <Link to="/issues/CORE-2/spec">Reader navigation</Link>
        <IssueIdentityRow
          actions={[]}
          controls={null}
          issueKey={issue.key}
          parent={null}
          project={issue.project}
        />
        {runtime === undefined || !documentBound ? null : (
          <DocumentRuntime.Provider value={runtime}>
            <ProofDocument
              artifact={specArtifact}
              highlight={undefined}
              isClosed={false}
              onVersionChange={() => {}}
              owner={{ key: issue.key, kind: "issue" }}
              showDiff={false}
              user={{ event_head: "0", kind: "user", login: "alice" }}
            />
          </DocumentRuntime.Provider>
        )}
        {authenticated ? (
          <ErrorBoundary region="the margin">
            {choice === "outline" ? <NewPageRoot documentCards={landing} fills /> : null}
            <Margin key={marginMount} />
            <FailingMarginRead failed={failed} />
          </ErrorBoundary>
        ) : (
          <p>Authenticated host replaced</p>
        )}
        {portal === null
          ? null
          : createPortal(
              <a href="/issues/CORE-2" onClick={(event) => event.preventDefault()}>
                Link in the Details portal
              </a>,
              portal
            )}
      </MarginSlotProvider>
    </MarginProvider>
  );
}

/** Dispatches exactly what the browser delivers from another tab, including the stored value. */
function storeHostChoice(choice: "tabs" | "outline"): void {
  const key = "dispatch.issue.page:alice";
  const oldValue = window.localStorage.getItem(key);
  window.localStorage.setItem(key, choice);
  window.dispatchEvent(
    new StorageEvent("storage", {
      key,
      newValue: choice,
      oldValue,
      storageArea: window.localStorage,
    })
  );
}

/** A query of the pointer alone: the real editor asks whether the pointer is coarse. */
const POINTER_QUERY = /^\((?:any-)?pointer:\s*(coarse|fine|none)\)$/;

/** The shared viewport fixture's query rules with real change notifications and window size.
 *  A query of the pointer alone, which the width rules cannot read, is answered as
 *  `IssueTree.test.tsx`'s `setViewport` answers a query that names no width: a fine pointer. */
function closeViewport() {
  const original = window.matchMedia;
  const width = Object.getOwnPropertyDescriptor(window, "innerWidth");
  const lists = new Map<string, MediaQueryList>();
  const matcherAt = (pixels: number) => {
    const restore = stubViewport(pixels);
    const matcher = window.matchMedia;
    restore();
    return matcher;
  };
  let matcher = matcherAt(PHONE_WIDTH);
  Object.defineProperty(window, "innerWidth", { configurable: true, value: PHONE_WIDTH });
  window.matchMedia = (query) => {
    let list = lists.get(query);
    if (list !== undefined) return list;
    const events = new EventTarget();
    list = {
      addEventListener: events.addEventListener.bind(events),
      addListener: () => {},
      dispatchEvent: events.dispatchEvent.bind(events),
      get matches() {
        const pointer = POINTER_QUERY.exec(query)?.[1];
        return pointer === undefined ? matcher(query).matches : pointer === "fine";
      },
      media: query,
      onchange: null,
      removeEventListener: events.removeEventListener.bind(events),
      removeListener: () => {},
    } as MediaQueryList;
    lists.set(query, list);
    return list;
  };
  return {
    resize: (pixels: number) => {
      const before = new Map([...lists].map(([query, list]) => [query, list.matches]));
      matcher = matcherAt(pixels);
      Object.defineProperty(window, "innerWidth", { configurable: true, value: pixels });
      for (const [query, list] of lists) {
        if (before.get(query) !== list.matches) list.dispatchEvent(new Event("change"));
      }
      window.dispatchEvent(new Event("resize"));
    },
    restore: () => {
      window.matchMedia = original;
      if (width === undefined) Reflect.deleteProperty(window, "innerWidth");
      else Object.defineProperty(window, "innerWidth", width);
    },
  };
}

async function closeFixture(
  site: CloseSite,
  {
    inDetails = false,
    filtered = false,
    projectDocument = false,
    automaticOpen = false,
    path = "/issues/CORE-1/spec",
    markDocument = false,
    holdDocument = false,
    landing = false,
    comments = [comment],
    commentsPending = false,
  } = {}
) {
  const details = site === "Details" || inDetails;
  const storageKey = "dispatch.issue.page:alice";
  const stored = window.localStorage.getItem(storageKey);
  window.localStorage.setItem(storageKey, details ? "outline" : "tabs");
  const viewport = closeViewport();
  const client = landingClient(comments);
  if (commentsPending) client.removeQueries({ queryKey: ["comments", issue.key] });
  if (filtered) {
    client.setQueryData(
      ["comments", issue.key],
      [{ ...comment, anchor: { ...comment.anchor, block_id: "block-1" } }]
    );
  }
  if (projectDocument) {
    client.setQueryData(["artifact-ref", "CORE/spec"], { ...specArtifact, issue_key: null });
    client.setQueryData(
      ["artifact", specArtifact.id, "comments"],
      [{ ...comment, issue_key: null }]
    );
    client.setQueryData(["artifact", specArtifact.id, "asks"], []);
  }
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["issue", "CORE-2"], { ...issue, key: "CORE-2" });
  client.setQueryData(["comments", "CORE-2"], []);
  client.setQueryData(["asks", "CORE-2"], []);
  const controls: CloseControls = { openings: [] };
  // The spec's live document, "brown fox jumps", with three comment marks: `m-1` over "brown"
  // (`comment`'s), `m-2` over "fox" (`secondComment`'s) and `m-9` over "jumps", which no comment
  // of the margin names. The real editor builds it on the fake connection, and its reads are
  // answered as the ProofDocument suites answer them. happy-dom places no click, so the fixture
  // hands a click on a mark to the editor's own click handlers, as ProseMirror does for a press
  // it places on the mark.
  let documentRuntime: DocumentRuntimeValue | undefined;
  let fake: FakeDocumentRuntime | undefined;
  const built: { editor?: EditorHandle; stop?: () => void } = {};
  const marks = [
    { from: 1, id: "m-1", to: 6 },
    { from: 7, id: "m-2", to: 10 },
    { from: 11, id: "m-9", to: 16 },
  ];
  if (markDocument) {
    answerRequests(...documentSurfaceHandlers());
    fake = fakeDocumentRuntime({ text: "brown fox jumps" });
    documentRuntime = {
      ...fake.runtime,
      createEditor: async (root, options) => {
        const handle = await createEditor(root, options);
        const mark = handle.view.state.schema.marks.proofComment;
        if (mark === undefined) throw new Error("the editor has no comment mark type");
        const marked = handle.view.state.tr;
        for (const { from, id, to } of marks) {
          marked.addMark(from, to, mark.create({ by: "user:alice", id }));
        }
        handle.view.dispatch(marked);
        const click = (event: MouseEvent) => {
          if (
            event.target instanceof Element &&
            event.target.closest("span[data-proof][data-id]") !== null
          ) {
            handle.view.someProp("handleClick", (press) => press(handle.view, 1, event));
          }
        };
        root.addEventListener("click", click);
        built.stop = () => root.removeEventListener("click", click);
        built.editor = handle;
        return handle;
      },
    };
  }
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={[projectDocument ? "/projects/CORE/documents/spec" : path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <CloseHosts
            controls={controls}
            document={documentRuntime}
            holdDocument={holdDocument}
            landing={landing}
          />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const connectDocument = async () => {
    if (fake === undefined) throw new Error("the fixture has no document runtime");
    const connected = fake;
    await waitFor(() => expect(connected.connections).toHaveLength(1));
    act(() => {
      const kept = connected.connections[0]?.doc.getMap("marks");
      for (const { id } of marks) {
        kept?.set(id, {
          by: "user:alice",
          kind: "comment",
          replies: [],
          resolved: false,
          text: `the words under ${id}`,
        });
      }
      connected.sync();
    });
    await waitFor(() => expect(built.editor).toBeDefined());
    controls.pressMark = (markId) => {
      const dom = built.editor?.view.dom;
      const mark = dom?.querySelector<HTMLElement>(`span[data-proof][data-id="${markId}"]`);
      if (dom === undefined || mark == null) throw new Error(`the document drew no mark ${markId}`);
      dom.focus();
      mark.click();
    };
  };
  if (fake !== undefined && !holdDocument) await connectDocument();
  const persistentOpener = screen.getByRole("button", { name: "Persistent opener" });
  if (!landing) {
    act(() => persistentOpener.focus());
    if (details) {
      act(() => controls.drawer?.setOpen(true, automaticOpen ? "automatic" : "reader"));
    } else {
      // A key elsewhere can open the sheet without moving focus off its connected opener.
      act(() => screen.getByRole("button", { name: /^Open review panel/ }).click());
    }
  }
  if (filtered) act(() => controls.filter?.("block-1"));
  const opener: HTMLElement = persistentOpener;
  if (site === "Thread") {
    const card = await screen.findByTestId(`margin-comment-${comment.id}`);
    const toggle = within(card).getByRole("button", { expanded: false });
    act(() => {
      persistentOpener.focus();
      toggle.click();
    });
  }
  const dialog =
    landing && site === "Details"
      ? screen.getByTestId("desktop-margin-shell")
      : screen.getByRole("dialog", { name: site });
  await nextFrame();
  await nextFrame();
  const field =
    landing && site === "Details"
      ? within(dialog).getByTestId("details-close")
      : within(dialog).getByRole(site === "Thread" ? "textbox" : "button", {
          name: site === "Thread" ? "Reply" : site === "Details" ? "Close" : /^Close review panel/,
        });
  if (!landing) {
    act(() => field.focus());
    expect(
      dialog.contains(document.activeElement),
      `${site} did not hold the focus before its close`
    ).toBe(true);
  }
  return {
    bindDocument: async () => {
      act(() => controls.bindDocument?.());
      await connectDocument();
    },
    client,
    controls,
    viewport,
    dialog,
    field,
    opener,
    user,
    restore: () => {
      built.stop?.();
      view.unmount();
      viewport.restore();
      if (stored === null) window.localStorage.removeItem(storageKey);
      else window.localStorage.setItem(storageKey, stored);
    },
  };
}

test("a data-held card with no document leaves phone Details shut and keeps its address and selection", async () => {
  const path = markedCommentPath(comment.id);
  const fixture = await closeFixture("Details", { landing: true, path });
  try {
    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe(comment.id)
    );
    await marginSettled();
    expect(screen.queryByRole("dialog", { name: "Details" })).toBeNull();
    expect(fixture.dialog).toHaveAttribute("hidden");
    expect(screen.queryByTestId(`margin-comment-${comment.id}`)).toBeNull();
    expect(screen.getByLabelText("Margin address").textContent).toBe(path);
    expect(fixture.controls.openings).toEqual([]);
  } finally {
    fixture.restore();
  }
});

test("a document already holding the addressed card opens phone Details with that card", async () => {
  const path = markedCommentPath(comment.id);
  const fixture = await closeFixture("Details", { landing: true, markDocument: true, path });
  try {
    const dialog = await screen.findByRole("dialog", { name: "Details" });
    expect(within(dialog).getByTestId(`margin-comment-${comment.id}`)).toHaveTextContent(
      comment.body
    );
    expect(screen.getByLabelText("Selected margin item").textContent).toBe(comment.id);
    expect(screen.getByLabelText("Margin address").textContent).toBe(path);
    expect(fixture.controls.openings).toEqual(["automatic"]);
  } finally {
    fixture.restore();
  }
});

test("a held item read answered without a document keeps phone Details shut until its document binds", async () => {
  const read = Promise.withResolvers<Comment[]>();
  const listComments = spyOn(api, "listComments").mockImplementation(() => read.promise);
  const path = markedCommentPath(comment.id);
  const fixture = await closeFixture("Details", {
    commentsPending: true,
    holdDocument: true,
    landing: true,
    markDocument: true,
    path,
  });
  try {
    await waitFor(() => expect(listComments).toHaveBeenCalled());
    expect(screen.queryByRole("dialog", { name: "Details" })).toBeNull();
    await act(async () => read.resolve([comment]));
    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe(comment.id)
    );
    await marginSettled();
    expect(screen.queryByRole("dialog", { name: "Details" })).toBeNull();
    expect(screen.queryByTestId(`margin-comment-${comment.id}`)).toBeNull();
    expect(screen.getByLabelText("Margin address").textContent).toBe(path);
    await fixture.bindDocument();
    const dialog = await screen.findByRole("dialog", { name: "Details" });
    expect(within(dialog).getByTestId(`margin-comment-${comment.id}`)).toHaveTextContent(
      comment.body
    );
    expect(fixture.controls.openings).toEqual(["automatic"]);
  } finally {
    read.resolve([comment]);
    fixture.restore();
    listComments.mockRestore();
  }
});

for (const permission of ["live", "reader act", "reader Close"] as const) {
  test(`a held document arriving with ${permission} permission ${permission === "live" ? "opens phone Details with its addressed card" : "leaves phone Details shut without moving focus or scrolling"}`, async () => {
    const linked = {
      ...comment,
      anchor: comment.anchor === null ? null : { ...comment.anchor, mark_id: "m-unplaced" },
    };
    const path = markedCommentPath(linked.id);
    const scrolls = recordScrolls();
    const fixture = await closeFixture("Details", {
      comments: [linked],
      holdDocument: true,
      landing: true,
      markDocument: true,
      path,
    });
    try {
      await waitFor(() =>
        expect(screen.getByLabelText("Selected margin item").textContent).toBe(linked.id)
      );
      await marginSettled();
      expect(screen.queryByRole("dialog", { name: "Details" })).toBeNull();
      expect(screen.queryByTestId(`margin-comment-${linked.id}`)).toBeNull();
      expect(fixture.controls.openings).toEqual([]);
      if (permission === "reader act") await fixture.user.click(fixture.opener);
      else if (permission === "reader Close") {
        await fixture.user.click(screen.getByRole("button", { name: "Open Details" }));
        await fixture.user.click(fixture.field);
        expect(fixture.controls.drawer?.closedByReader()).toBe(true);
      }
      const focus = document.activeElement;
      const boxes = [document.documentElement, document.body, fixture.dialog];
      const offsets = boxes.map((box) => [box.scrollTop, box.scrollLeft]);
      scrolls.scrolled.length = 0;
      await fixture.bindDocument();
      await screen.findByTestId(`margin-comment-${linked.id}`);
      await marginSettled();
      expect(screen.getByLabelText("Selected margin item").textContent).toBe(linked.id);
      expect(screen.getByLabelText("Margin address").textContent).toBe(path);
      if (permission === "live") {
        const dialog = screen.getByRole("dialog", { name: "Details" });
        expect(within(dialog).getByTestId(`margin-comment-${linked.id}`)).toHaveTextContent(
          linked.body
        );
        expect(fixture.controls.openings).toEqual(["automatic"]);
      } else {
        expect(screen.queryByRole("dialog", { name: "Details" })).toBeNull();
        expect(fixture.dialog).toHaveAttribute("hidden");
        expect(document.activeElement).toBe(focus);
        expect(boxes.map((box) => [box.scrollTop, box.scrollLeft])).toEqual(offsets);
        expect(scrolls.scrolled).toEqual([]);
        await fixture.user.click(screen.getByRole("button", { name: "Open Details" }));
        const dialog = screen.getByRole("dialog", { name: "Details" });
        expect(within(dialog).getByTestId(`margin-comment-${linked.id}`)).toHaveTextContent(
          linked.body
        );
      }
    } finally {
      fixture.restore();
      scrolls.restore();
    }
  });
}

for (const site of ["Review panel", "Thread", "Details"] as const) {
  test(`another tab's issue.page host swap closes ${site} without returning focus`, async () => {
    const fixture = await closeFixture(site);
    try {
      act(() => storeHostChoice(site === "Details" ? "tabs" : "outline"));
      expect(fixture.dialog.isConnected, "the stored choice did not replace the margin host").toBe(
        false
      );
      expect(document.activeElement, `the stored host swap returned ${site}'s focus`).toBe(
        document.body
      );
      if (site === "Thread") {
        expect(
          document.querySelector('[role="dialog"][aria-label="Thread"]'),
          "the closed Details drawer mounted a Thread dialog"
        ).toBeNull();
      }
    } finally {
      fixture.restore();
    }
  });

  // Both AuthGate outcomes remove this subtree; this row proves that shared cleanup boundary,
  // not the sign-in channel or the HTTP response that chooses the outcome.
  for (const cause of ["render failure", "authenticated host replacement"] as const) {
    test(`${cause} removes ${site} without returning focus`, async () => {
      const fixture = await closeFixture(site);
      const errors = cause === "render failure" ? quietConsoleError() : undefined;
      try {
        act(() => {
          if (cause === "render failure") fixture.controls.fail?.();
          else fixture.controls.replaceHost?.();
        });
        expect(fixture.dialog.isConnected, `${cause} did not replace the host`).toBe(false);
        expect(document.activeElement, `${cause} returned ${site}'s focus`).toBe(document.body);
      } finally {
        fixture.restore();
        errors?.mockRestore();
      }
    });
  }

  test(`an asynchronous item redirect closes ${site} without returning focus`, async () => {
    const fixture = await closeFixture(site);
    const answer = Promise.withResolvers<void>();
    const redirected = answer.promise.then(() =>
      fixture.controls.navigate?.("/issues/CORE-2/spec", { replace: true })
    );
    try {
      // happy-dom does not drop the focus of a CSS-hidden or [hidden] control. Supply the
      // browser's loss before the close's cleanup; no reader event grants it a return.
      await act(async () => {
        fixture.field.blur();
        answer.resolve();
        await redirected;
      });
      expect(
        screen.queryByRole("dialog", { name: site }),
        "the redirect left the dialog open"
      ).toBeNull();
      expect(document.activeElement, `the automatic redirect returned ${site}'s focus`).toBe(
        document.body
      );
    } finally {
      answer.resolve();
      fixture.restore();
    }
  });

  test(`reader navigation closing ${site} keeps its return`, async () => {
    const fixture = await closeFixture(site);
    try {
      await fixture.user.click(screen.getByRole("link", { name: "Reader navigation" }));
      expect(
        screen.queryByRole("dialog", { name: site }),
        "reader navigation left the dialog open"
      ).toBeNull();
      expect(document.activeElement, `reader navigation lost ${site}'s return`).toBe(
        fixture.opener
      );
    } finally {
      fixture.restore();
    }
  });
}

test("another tab's issue.page host swap at a new-page-only address closes a Thread inside Details without returning focus", async () => {
  const fixture = await closeFixture("Thread", {
    inDetails: true,
    path: "/issues/CORE-1/threads",
  });
  try {
    act(() => storeHostChoice("tabs"));
    expect(fixture.dialog.isConnected, "the stored choice left the Details Thread mounted").toBe(
      false
    );
    expect(document.activeElement, "the stored Details host swap returned its Thread's focus").toBe(
      document.body
    );
    expect(
      document.querySelector('[role="dialog"][aria-label="Thread"]'),
      "the ownerless replacement host mounted another Thread"
    ).toBeNull();
  } finally {
    fixture.restore();
  }
});

for (const cause of ["comments read", "visible document", "block filter"] as const) {
  test(`a ${cause} update removes the selected Thread without returning focus`, async () => {
    const fixture = await closeFixture("Thread", { filtered: cause === "block filter" });
    try {
      act(() => {
        if (cause === "comments read") fixture.client.setQueryData(["comments", issue.key], []);
        else if (cause === "visible document") {
          fixture.client.setQueryData(["issue", issue.key], {
            ...issue,
            artifacts: [{ ...specArtifact, id: "replacement-spec" }],
            primary_artifact_id: "replacement-spec",
          });
        } else {
          fixture.client.setQueryData(
            ["comments", issue.key],
            [{ ...comment, anchor: { ...comment.anchor, block_id: "other-block" } }]
          );
        }
      });
      await waitFor(() =>
        expect(
          screen.queryByRole("dialog", { name: "Thread" }),
          "the update left the Thread open"
        ).toBeNull()
      );
      expect(document.activeElement, `the ${cause} update returned the Thread's focus`).toBe(
        document.body
      );
    } finally {
      fixture.restore();
    }
  });
}

for (const remount of [false, true]) {
  test(`a restored Thread needs a new mark press to reopen Details (${remount ? "remounted" : "same"} margin)`, async () => {
    const fixture = await closeFixture("Thread", { inDetails: true, markDocument: true });
    try {
      pressMarkOf(fixture, "m-1");
      await marginSettled();
      expect(
        fixture.dialog.querySelector("[data-margin-item]")?.getAttribute("data-margin-item"),
        "the first mark press selected another Thread"
      ).toBe(comment.id);
      await fixture.user.click(screen.getByTestId("details-shade"));
      expect(screen.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
      fixture.controls.openings?.splice(0);

      act(() => {
        fixture.client.setQueryData(["comments", issue.key], []);
      });
      await waitFor(() => expect(screen.queryByTestId(`margin-comment-${comment.id}`)).toBeNull());
      expect(screen.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
      expect(fixture.controls.openings, "removing the selected Thread opened Details").toEqual([]);
      if (remount) {
        act(() => fixture.controls.remountMargin?.());
        await nextFrame();
        await nextFrame();
        expect(screen.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
        expect(fixture.controls.openings, "the remount opened Details without a card").toEqual([]);
      }

      act(() => {
        fixture.client.setQueryData(["comments", issue.key], [comment]);
      });
      await screen.findByTestId(`margin-comment-${comment.id}`);
      await marginSettled();
      expect(screen.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
      expect(fixture.controls.openings, "restoring the Thread replayed the old mark press").toEqual(
        []
      );

      pressMarkOf(fixture, "m-1");
      const thread = await screen.findByRole("dialog", { name: "Thread" });
      expect(
        thread.querySelector("[data-margin-item]")?.getAttribute("data-margin-item"),
        "the new mark press reopened another Thread"
      ).toBe(comment.id);
      await marginSettled();
      expect(screen.getByTestId("desktop-margin-shell")).not.toHaveAttribute("hidden");
      expect(fixture.controls.openings, "one new press did not open Details exactly once").toEqual([
        "reader",
      ]);
    } finally {
      fixture.restore();
    }
  });
}

for (const close of ["Close", "shade", "Escape", "Shift+M"] as const) {
  test(`the reader's phone Details ${close} keeps its return`, async () => {
    const fixture = await closeFixture("Details");
    try {
      if (close === "Close") await fixture.user.click(fixture.field);
      else if (close === "shade") await fixture.user.click(screen.getByTestId("details-shade"));
      else {
        await fixture.user.keyboard(close === "Escape" ? "{Escape}" : "{Shift>}M{/Shift}");
      }
      expect(fixture.dialog.hidden, `${close} left Details open`).toBe(true);
      expect(document.activeElement, `the reader's ${close} lost Details' return`).toBe(
        fixture.opener
      );
    } finally {
      fixture.restore();
    }
  });
}

for (const close of ["Close", "backdrop", "drag", "Escape"] as const) {
  test(`the reader's Review panel ${close} keeps its return`, async () => {
    const fixture = await closeFixture("Review panel");
    try {
      if (close === "Close") await fixture.user.click(fixture.field);
      else if (close === "backdrop") {
        const backdrop = fixture.dialog.previousElementSibling;
        if (!(backdrop instanceof HTMLElement)) throw new Error("the sheet draws no backdrop");
        await fixture.user.click(backdrop);
      } else if (close === "drag") {
        // A downward drag of the sheet's handle, as a touch makes it: the handle reads clientY at
        // pointerdown and pointerup alone. user-event's pointer would focus the handle as its
        // pointer goes down and add a click after the release, which a touch drag does not.
        act(() => {
          fireEvent.pointerDown(fixture.field, { clientY: 100, pointerId: 1 });
          fireEvent.pointerUp(fixture.field, { clientY: 160, pointerId: 1 });
        });
      } else await fixture.user.keyboard("{Escape}");
      expect(
        screen.queryByRole("dialog", { name: "Review panel" }),
        `${close} left the review dialog open`
      ).toBeNull();
      expect(document.activeElement, `the reader's ${close} lost the review return`).toBe(
        fixture.opener
      );
    } finally {
      fixture.restore();
    }
  });
}

for (const close of ["Back", "Escape", "Cancel reply"] as const) {
  test(`the reader's Thread ${close} keeps its return`, async () => {
    const fixture = await closeFixture("Thread");
    try {
      if (close === "Escape") await fixture.user.keyboard("{Escape}");
      else {
        await fixture.user.click(within(fixture.dialog).getByRole("button", { name: close }));
      }
      expect(
        screen.queryByRole("dialog", { name: "Thread" }),
        `${close} left the Thread open`
      ).toBeNull();
      expect(document.activeElement, `the reader's ${close} lost the Thread return`).toBe(
        fixture.opener
      );
    } finally {
      fixture.restore();
    }
  });
}

for (const site of ["Review panel", "Thread"] as const) {
  test(`a project document owner read closes ${site} without returning focus`, async () => {
    const fixture = await closeFixture(site, { projectDocument: true });
    try {
      act(() => {
        fixture.field.blur();
        fixture.client.setQueryData(["artifact-ref", "CORE/spec"], {
          ...specArtifact,
          id: "replacement-document",
          issue_key: null,
        });
        fixture.client.setQueryData(["artifact", "replacement-document", "comments"], []);
        fixture.client.setQueryData(["artifact", "replacement-document", "asks"], []);
      });
      await waitFor(() =>
        expect(
          screen.queryByRole("dialog", { name: site }),
          "the owner read left the dialog open"
        ).toBeNull()
      );
      expect(document.activeElement, `the owner read returned ${site}'s focus`).toBe(document.body);
    } finally {
      fixture.restore();
    }
  });
}

for (const site of ["Review panel", "Thread", "Details"] as const) {
  test(`a real viewport crossing keeps ${site}'s return`, async () => {
    const fixture = await closeFixture(site);
    try {
      act(() => {
        fixture.field.blur();
        fixture.viewport.resize(site === "Review panel" ? DESKTOP_WIDTH : 900);
      });
      expect(
        screen.queryByRole("dialog", { name: site }),
        "the breakpoint left modal behavior active"
      ).toBeNull();
      expect(document.activeElement, `the viewport crossing lost ${site}'s return`).toBe(
        fixture.opener
      );
    } finally {
      fixture.restore();
    }
  });
}

test("a fresh reader Close after an automatic phone Details opening keeps its return", async () => {
  const fixture = await closeFixture("Details", { automaticOpen: true });
  try {
    await fixture.user.click(fixture.field);
    expect(fixture.dialog.hidden, "Close left the automatically opened Details visible").toBe(true);
    expect(
      document.activeElement,
      "a reader Close lost the automatically opened Details' return"
    ).toBe(fixture.opener);
  } finally {
    fixture.restore();
  }
});

test("a reader link in Details' portal closes the phone dialog and keeps its return", async () => {
  const fixture = await closeFixture("Details");
  try {
    act(() => fixture.controls.portalTo?.(fixture.dialog));
    await fixture.user.click(screen.getByRole("link", { name: "Link in the Details portal" }));
    expect(fixture.dialog.hidden, "the reader's portal link left Details open").toBe(true);
    expect(document.activeElement, "the reader's portal link lost Details' return").toBe(
      fixture.opener
    );
  } finally {
    fixture.restore();
  }
});

test("the reader's Discard draft closes the phone Thread and keeps its return", async () => {
  const fixture = await closeFixture("Thread");
  const send = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  try {
    await fixture.user.type(fixture.field, "A reply to discard");
    await fixture.user.click(within(fixture.dialog).getByRole("button", { name: "Send" }));
    await within(fixture.dialog).findByText("Couldn't send — the server is down");
    await fixture.user.click(
      within(fixture.dialog).getByRole("button", { name: DISCARD_DRAFT_LABEL })
    );
    expect(
      screen.queryByRole("dialog", { name: "Thread" }),
      "Discard left the Thread open"
    ).toBeNull();
    expect(document.activeElement, "the reader's Discard draft lost the Thread return").toBe(
      fixture.opener
    );
  } finally {
    fixture.restore();
    send.mockRestore();
  }
});

test("the reader's Review panel collapse closes its Thread and keeps its return", async () => {
  const fixture = await closeFixture("Thread");
  try {
    await fixture.user.click(screen.getByRole("button", { name: /^Close review panel/ }));
    expect(
      screen.queryByRole("dialog", { name: "Thread" }),
      "the review collapse left its Thread open"
    ).toBeNull();
    expect(
      screen.queryByRole("dialog", { name: "Review panel" }),
      "the review collapse left the panel open"
    ).toBeNull();
    expect(document.activeElement, "the reader's parent collapse lost its return").toBe(
      fixture.opener
    );
  } finally {
    fixture.restore();
  }
});

test("a same-owner navigation does not lend its return to a later stored host swap", async () => {
  const fixture = await closeFixture("Review panel");
  try {
    act(() => fixture.controls.navigate?.("/issues/CORE-1/spec?tab=comments"));
    expect(fixture.dialog.isConnected, "the same-owner move replaced the review host").toBe(true);
    expect(fixture.dialog.getAttribute("role"), "the same-owner move closed the review panel").toBe(
      "dialog"
    );
    act(() => storeHostChoice("outline"));
    expect(
      document.activeElement,
      "an earlier navigation granted the later stored close a return"
    ).toBe(document.body);
  } finally {
    fixture.restore();
  }
});

for (const { title, transition } of [
  {
    title: "closing phone Details keeps its selected Thread's draft, refusal and send key",
    transition: "reader close",
  },
  {
    title:
      "a stored host swap to closed Details keeps the Thread's reply until the reader reopens it",
    transition: "stored closed",
  },
  {
    title:
      "a stored host swap with the same visible Thread keeps focus in that item without inheriting the removed opener",
    transition: "stored visible",
  },
] as const) {
  test(title, async () => {
    const fixture = await closeFixture("Thread", {
      inDetails: transition !== "stored closed",
      markDocument: transition !== "stored visible",
    });
    const send = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
    );
    const body = "A reply kept through its host's close";
    const replyKey = marginReplySendKey(comment.id);
    try {
      await fixture.user.type(fixture.field, body);
      await fixture.user.click(within(fixture.dialog).getByRole("button", { name: "Send" }));
      await within(fixture.dialog).findByText("Couldn't send — the server is down");
      const held = heldSends(fixture.client).get(replyKey);
      if (held?.status !== "refused") throw new Error("the Thread holds no refused reply");
      if (transition === "reader close") {
        // The phone's shade, a close of Details the reader still has on the new issue page.
        await fixture.user.click(screen.getByTestId("details-shade"));
      } else {
        act(() => storeHostChoice(transition === "stored closed" ? "outline" : "tabs"));
      }

      let current: HTMLElement;
      if (transition === "stored visible") {
        current = screen.getByRole("dialog", { name: "Thread" });
        expect(
          current === fixture.dialog,
          "the stored choice did not replace the Thread host"
        ).toBe(false);
        expect(
          current.querySelector("[data-margin-item]")?.getAttribute("data-margin-item"),
          "the replacement Thread names a different item"
        ).toBe(comment.id);
        // This is the same selected item's visible modal, not a return to the removed opener.
        // See the module doc of components/focus-place.ts.
        expect(
          current.contains(document.activeElement),
          "the replacement took the focus out of the same Thread"
        ).toBe(true);
      } else {
        expect(
          document.activeElement,
          "closing the Thread's host moved the focus away from its permitted stop"
        ).toBe(transition === "reader close" ? fixture.opener : document.body);
        expect(
          document.querySelector('[role="dialog"][aria-label="Thread"]'),
          "closed Details kept its Thread modal mounted"
        ).toBeNull();
        // The reader asks for the Thread again by its comment's mark in the document (`m-1`), the
        // press that opens Details on the card it names on the new issue page.
        pressMarkOf(fixture, "m-1");
        current = await screen.findByRole("dialog", { name: "Thread" });
        expect(
          current.querySelector("[data-margin-item]")?.getAttribute("data-margin-item"),
          "the mark reopened a Thread of another item"
        ).toBe(comment.id);
      }

      const after = heldSends(fixture.client).get(replyKey);
      expect(
        {
          body: after?.draft.draft.body,
          id: after?.id,
          name: after?.mutationKey,
          refusal: after?.status === "refused" ? after.refusal.message : undefined,
          replyTo: after?.request.replyTo?.id,
          sendKey: after?.request.sendKey,
          status: after?.status,
        },
        "the host transition changed the selected Thread's held reply"
      ).toEqual({
        body,
        id: held.id,
        name: held.mutationKey,
        refusal: held.refusal.message,
        replyTo: comment.id,
        sendKey: held.request.sendKey,
        status: "refused",
      });
      expect(
        within(current).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value,
        "the selected Thread's draft did not return with its host"
      ).toBe(body);
      expect(
        within(current).queryByText("Couldn't send — the server is down") !== null,
        "the selected Thread's refusal did not return with its host"
      ).toBe(true);
      expect(send.mock.calls.length, "the host transition sent the reply again").toBe(1);
      if (transition === "stored visible") {
        await nextFrame();
        await fixture.user.click(within(current).getByRole("button", { name: "Back" }));
        await fixture.user.click(screen.getByRole("button", { name: /^Close review panel/ }));
        expect(
          document.activeElement,
          "the replacement review inherited the removed Details' opener"
        ).toBe(document.body);
      }
    } finally {
      fixture.restore();
      send.mockRestore();
    }
  });
}

/** Presses `markId` in the fixture's document, as the reader presses a mark. */
function pressMarkOf(fixture: { controls: CloseControls }, markId: string): void {
  const pressMark = fixture.controls.pressMark;
  if (pressMark === undefined) throw new Error("the fixture drew no document to press");
  act(() => pressMark(markId));
}

// A press on a mark with no card here names nothing the reader asked to see: Details closed by
// the reader stays closed, whatever card stays selected.
test("a press on a mark no card of the margin names leaves reader-closed Details closed", async () => {
  const fixture = await closeFixture("Thread", { inDetails: true, markDocument: true });
  try {
    await fixture.user.click(screen.getByTestId("details-shade"));
    const details = screen.getByTestId("desktop-margin-shell");
    expect(details).toHaveAttribute("hidden");
    fixture.controls.openings?.splice(0);
    pressMarkOf(fixture, "m-9");
    await nextFrame();
    await nextFrame();
    expect(fixture.controls.openings, "a mark with no card opened Details").toEqual([]);
    expect(details).toHaveAttribute("hidden");
    expect(document.querySelector('[role="dialog"][aria-label="Thread"]')).toBeNull();
  } finally {
    fixture.restore();
  }
});

// A margin mounted again in the same page keeps the reader's last press, which it had already
// answered: that press is no new pick, and Details the reader closed stays closed.
test("a margin mounted again with a press it already answered leaves reader-closed Details closed", async () => {
  const fixture = await closeFixture("Thread", { inDetails: true, markDocument: true });
  try {
    pressMarkOf(fixture, "m-1");
    await nextFrame();
    await fixture.user.click(screen.getByTestId("details-shade"));
    const details = screen.getByTestId("desktop-margin-shell");
    expect(details).toHaveAttribute("hidden");
    fixture.controls.openings?.splice(0);
    act(() => fixture.controls.remountMargin?.());
    await nextFrame();
    await nextFrame();
    expect(fixture.controls.openings, "the remounted margin answered an old press").toEqual([]);
    expect(screen.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
  } finally {
    fixture.restore();
  }
});

// A press on the mark of another card selects that card, and that change of selection opens
// Details: the press itself asks the drawer for no second opening.
test("a press on another card's mark opens reader-closed Details on that card once", async () => {
  const fixture = await closeFixture("Thread", {
    comments: [comment, secondComment],
    inDetails: true,
    markDocument: true,
  });
  try {
    await fixture.user.click(screen.getByTestId("details-shade"));
    expect(screen.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
    fixture.controls.openings?.splice(0);
    pressMarkOf(fixture, "m-2");
    const thread = await screen.findByRole("dialog", { name: "Thread" });
    expect(
      thread.querySelector("[data-margin-item]")?.getAttribute("data-margin-item"),
      "the press opened another card's Thread"
    ).toBe(secondComment.id);
    await nextFrame();
    await nextFrame();
    expect(fixture.controls.openings, "one press asked for more than one opening").toEqual([
      "reader",
    ]);
    expect(screen.getByTestId("desktop-margin-shell")).not.toHaveAttribute("hidden");
  } finally {
    fixture.restore();
  }
});
