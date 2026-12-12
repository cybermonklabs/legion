import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { type KeyBindingDescription, useKeymap } from "@legion/design/shell/keymap";
import { quietConsoleError } from "@legion/design/testing/act-rule";
import { afterFrameAndTasks, nextFrame as oneFrame } from "@legion/design/testing/frames";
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
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import {
  Link,
  MemoryRouter,
  type NavigateFunction,
  useLocation,
  useNavigate,
} from "react-router-dom";
import { ApiError, api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Artifact, Ask, Comment } from "../../api/types";
import { DISCARD_DRAFT_LABEL } from "../conversation/composer-words";
import { heldSends } from "../conversation/held-sends";
import { useIssuePageChoice } from "../issue-page/choice";
import { DETAILS_REGISTRATION } from "../issue-page/details-drawer-fixture";
import { useDrawerPage } from "../issue-page/drawer-page";
import { IssueIdentityRow } from "../issue-page/IssueIdentityRow";
import {
  type MarginDrawer,
  type MarginDrawerPage,
  MarginSlotProvider,
  useMarginDrawer,
  useMarginDrawerState,
  useRegisterMarginSlot,
} from "../issue-page/margin-slot";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { ShortcutHelp } from "../shell/ShortcutHelp";
import { Margin } from "./Margin";
import { MarginSheet } from "./MarginSheet";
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
  resizableViewport,
  SameCommentLink,
  SelectedItemLabel,
  specArtifact,
  stubDocumentBridge,
  stubViewport,
} from "./margin-fixture";
import { RELAYOUT_SETTLES_FRAMES } from "./useCardHold";
import { useMarginSheet } from "./useMarginSheet";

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

/** One rendering frame (`@legion/design/testing/frames`), inside `act`, so whatever the reply composer
 *  draws in the frame - its field taking focus, a timer of its own landing - draws inside it. A
 *  frame is the unit the hold's relayout window counts. */
async function nextFrame(): Promise<void> {
  await act(async () => {
    await oneFrame();
  });
}

/** Finish the unmounted margin's Base UI scroll-lock release before another row can open one.
 *  happy-dom's frames are immediates, so a frame alone does not drain that zero-delay task. */
async function unmountMargin(view: RenderResult): Promise<void> {
  view.unmount();
  await afterFrameAndTasks();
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
    await unmountMargin(view);
    restoreMatchMedia();
  }
});

/** The page registers drawer chrome and, only where requested, the document's typed data.
 *  Cases without registration keep the drawer genuinely empty. */
function NewPageRoot({ registered }: { registered: boolean }): null {
  useDrawerPage(issue);
  useRegisterMarginSlot(registered ? DETAILS_REGISTRATION : undefined);
  return null;
}

/** The shell's Details drawer as `app.tsx` holds it, closed on the load unless `open`. */
function Details({
  children,
  registered = false,
  open: openAtLoad = false,
}: {
  children: ReactNode;
  registered?: boolean;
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
      <NewPageRoot registered={registered} />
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
              <Details open registered>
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
        await unmountMargin(view);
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
        await unmountMargin(view);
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
// disclosure and focus; see the module doc of `packages/design/src/components/focus-place.ts`. The
// card's hold moves no focus, so the reader's act elsewhere leaves it running: Details the reader
// opens holds the card in view. Their Close of the phone's review panel is a press in the margin,
// which ends the hold there as every press of theirs in it does (`useCardHold`).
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
          <SelectedItemLabel />
          <Margin />
        </>
      );
      const view = render(
        <MemoryRouter initialEntries={[path]}>
          <QueryClientProvider client={client}>
            <MarginProvider>
              {phone ? content : <Details registered>{content}</Details>}
            </MarginProvider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      try {
        await waitFor(() => expect(phone ? listArtifactComments : listComments).toHaveBeenCalled());
        const sheet = screen.getByTestId("margin-sheet");
        if (phone) expect(sheet).toHaveAttribute("data-expanded", "true");
        expect(screen.queryByTestId(`margin-comment-${item.id}`)).toBeNull();
        if (acted) {
          if (phone) {
            await user.click(screen.getByRole("button", { name: /^Close review panel/ }));
            expect(sheet).toHaveAttribute("data-expanded", "false");
          }
        }
        const outside = acted
          ? screen.getByRole("button", { name: "Outside the margin" })
          : undefined;
        if (acted) {
          if (outside === undefined) throw new Error("the reader's outside control is missing");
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
          if (outside === undefined) throw new Error("the reader's outside control is missing");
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
        await unmountMargin(view);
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
// `packages/design/src/components/focus-place.ts`.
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
      await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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

// R14: Help contains an opening activation key even while animation frames are held. Its
// heading click keeps focus inside Help, and Escape closes Help alone before and after that
// click, without closing Details underneath it.
test("with the list of keys over Details, Escape closes the list alone before and after a heading click", async () => {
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

    // A native activation key must reach Help, not Details' Close behind it. Hold the opening
    // frame so a later default focus placement cannot conceal an unsafe opening.
    const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
    const activationTargets: (EventTarget | null)[] = [];
    let closeActivations = 0;
    const observeActivationKey = (event: KeyboardEvent) => {
      if (event.key === "Enter") activationTargets.push(event.target);
    };
    const observeCloseActivation = () => {
      closeActivations += 1;
    };
    document.addEventListener("keydown", observeActivationKey, true);
    close.addEventListener("click", observeCloseActivation, true);
    try {
      await user.keyboard("?");
      expect(list(), "? drew no list of keys").not.toBeNull();
      const help = list();
      if (help === null) throw new Error("? drew no list of keys");
      const openingFocus = document.activeElement;
      await user.keyboard("{Enter}");
      expect(help.contains(openingFocus), "the list left the focus behind it as it opened").toBe(
        true
      );
      expect(activationTargets, "the opening activation key was not observed").toHaveLength(1);
      const activationTarget = activationTargets[0];
      expect(
        activationTarget instanceof Node && help.contains(activationTarget),
        "the opening activation key reached a control outside Help"
      ).toBe(true);
      expect(closeActivations, "the opening activation key activated Details' Close").toBe(0);
      await user.keyboard("{Escape}");
    } finally {
      document.removeEventListener("keydown", observeActivationKey, true);
      close.removeEventListener("click", observeCloseActivation, true);
      frames.mockRestore();
    }
    expect(list(), "Escape after the opening activation key left the list open").toBeNull();
    expect(details.hasAttribute("hidden"), "that Escape closed Details under the list").toBe(false);

    await user.keyboard("?");
    await user.click(screen.getByRole("heading", { name: "Keyboard shortcuts" }));
    const helpAfterHeading = screen.getByRole("dialog", { name: "Keyboard shortcuts" });
    expect(
      helpAfterHeading.contains(document.activeElement),
      "a press on the list's text left the focus outside Help"
    ).toBe(true);
    await user.keyboard("{Escape}");
    expect(list(), "Escape after the heading click left the list open").toBeNull();
    expect(details.hasAttribute("hidden"), "that Escape closed Details under the list").toBe(false);
  } finally {
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
    restoreMatchMedia();
    restoreRects();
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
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
    await unmountMargin(view);
    restoreMatchMedia();
    restoreRects();
    scrollTo.mockRestore();
  }
});

type CloseSite = "Review panel" | "Thread" | "Details";
interface CloseControls {
  drawer?: MarginDrawer;
  fail?: () => void;
  filter?: (block: string) => void;
  replaceHost?: () => void;
  navigate?: NavigateFunction;
  portalTo?: (host: Element) => void;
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
function CloseHosts({ controls }: { controls: CloseControls }): ReactNode {
  const [choice] = useIssuePageChoice();
  const location = useLocation();
  const drawer = useMarginDrawerState(location.pathname.split("/")[2]);
  const [failed, setFailed] = useState(false);
  const [authenticated, setAuthenticated] = useState(true);
  const [portal, setPortal] = useState<Element | null>(null);
  controls.drawer = drawer;
  controls.navigate = useNavigate();
  controls.fail = () => setFailed(true);
  controls.replaceHost = () => setAuthenticated(false);
  controls.portalTo = setPortal;
  return (
    <MarginProvider>
      <CloseMarginControls controls={controls} />
      <MarginSlotProvider drawer={choice === "outline" ? drawer : undefined} drawsSlot>
        <button type="button">Persistent opener</button>
        <Link to="/issues/CORE-2/spec">Reader navigation</Link>
        <IssueIdentityRow actions={[]} issueKey={issue.key} parent={null} project={issue.project} />
        {authenticated ? (
          <ErrorBoundary region="the margin">
            {choice === "outline" ? <NewPageRoot registered /> : null}
            <Margin />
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

async function closeFixture(
  site: CloseSite,
  {
    inDetails = false,
    filtered = false,
    projectDocument = false,
    automaticOpen = false,
    path = "/issues/CORE-1/spec",
    previousPath,
  }: {
    inDetails?: boolean;
    filtered?: boolean;
    projectDocument?: boolean;
    automaticOpen?: boolean;
    path?: string;
    previousPath?: string;
  } = {}
) {
  const details = site === "Details" || inDetails;
  const storageKey = "dispatch.issue.page:alice";
  const stored = window.localStorage.getItem(storageKey);
  window.localStorage.setItem(storageKey, details ? "outline" : "tabs");
  const viewport = resizableViewport(PHONE_WIDTH);
  const client = landingClient([comment]);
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
  const controls: CloseControls = {};
  const user = userEvent.setup();
  const entry = projectDocument ? "/projects/CORE/documents/spec" : path;
  let pathname = entry;
  function ReadLocation(): null {
    pathname = useLocation().pathname;
    return null;
  }
  const view = render(
    <MemoryRouter
      initialEntries={previousPath === undefined ? [entry] : [previousPath, entry]}
      initialIndex={previousPath === undefined ? 0 : 1}
    >
      <ReadLocation />
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <CloseHosts controls={controls} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const persistentOpener = screen.getByRole("button", { name: "Persistent opener" });
  act(() => persistentOpener.focus());
  if (details) {
    act(() => controls.drawer?.setOpen(true, automaticOpen ? "automatic" : "reader"));
  } else {
    // A click dispatched without moving the focus opens the real sheet, as a key acting from
    // another part of the document does, and leaves a connected return target outside its host.
    act(() => screen.getByRole("button", { name: /^Open review panel/ }).click());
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
  const dialog = screen.getByRole("dialog", { name: site });
  await nextFrame();
  await nextFrame();
  const field = within(dialog).getByRole(site === "Thread" ? "textbox" : "button", {
    name: site === "Thread" ? "Reply" : site === "Details" ? "Close" : /^Close review panel/,
  });
  act(() => field.focus());
  expect(
    dialog.contains(document.activeElement),
    `${site} did not hold the focus before its close`
  ).toBe(true);
  return {
    client,
    controls,
    viewport,
    dialog,
    field,
    opener,
    user,
    get pathname() {
      return pathname;
    },
    restore: async () => {
      await unmountMargin(view);
      viewport.restore();
      if (stored === null) window.localStorage.removeItem(storageKey);
      else window.localStorage.setItem(storageKey, stored);
    },
  };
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
      await fixture.restore();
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
        await fixture.restore();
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
      await fixture.restore();
    }
  });

  test(`reader navigation closing ${site} keeps its return`, async () => {
    const fixture = await closeFixture(site, { previousPath: "/issues/CORE-2/spec" });
    try {
      await act(async () => fixture.controls.navigate?.(-1));
      expect(fixture.pathname).toBe("/issues/CORE-2/spec");
      expect(
        screen.queryByRole("dialog", { name: site }),
        "reader navigation left the dialog open"
      ).toBeNull();
      expect(document.activeElement, `reader navigation lost ${site}'s return`).toBe(
        fixture.opener
      );
    } finally {
      await fixture.restore();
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
    await fixture.restore();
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
      await fixture.restore();
    }
  });
}

for (const close of ["Close", "shade", "Escape", "Shift+M", "header toggle"] as const) {
  test(`the reader's phone Details ${close} keeps its return`, async () => {
    const fixture = await closeFixture("Details");
    try {
      if (close === "Close") await fixture.user.click(fixture.field);
      else if (close === "shade") await fixture.user.click(screen.getByTestId("details-shade"));
      else if (close === "header toggle") {
        await fixture.user.click(screen.getByTestId("issue-details-control"));
      } else {
        await fixture.user.keyboard(close === "Escape" ? "{Escape}" : "{Shift>}M{/Shift}");
      }
      expect(
        screen.queryByRole("dialog", { name: "Details" }),
        `${close} left Details open`
      ).toBeNull();
      expect(screen.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
      expect(document.activeElement, `the reader's ${close} lost Details' return`).toBe(
        fixture.opener
      );
    } finally {
      await fixture.restore();
    }
  });
}

for (const close of ["Close", "backdrop", "drag", "Escape"] as const) {
  test(`the reader's Review panel ${close} keeps its return`, async () => {
    const fixture = await closeFixture("Review panel");
    try {
      if (close === "Close") await fixture.user.click(fixture.field);
      else if (close === "backdrop") {
        const backdrop = screen.getByTestId("review-panel-backdrop");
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
      if (close === "drag") {
        await act(async () => {
          await Promise.resolve();
        });
      }
      expect(document.activeElement, `the reader's ${close} lost the review return`).toBe(
        fixture.opener
      );
    } finally {
      await fixture.restore();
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
      await fixture.restore();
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
      await fixture.restore();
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
      await act(async () => {
        await Promise.resolve();
      });
      expect(document.activeElement, `the viewport crossing lost ${site}'s return`).toBe(
        fixture.opener
      );
    } finally {
      await fixture.restore();
    }
  });
}

test("a fresh reader Close after an automatic phone Details opening keeps its return", async () => {
  const fixture = await closeFixture("Details", { automaticOpen: true });
  try {
    await fixture.user.click(fixture.field);
    expect(
      screen.queryByRole("dialog", { name: "Details" }),
      "Close left the automatically opened Details visible"
    ).toBeNull();
    expect(screen.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
    expect(
      document.activeElement,
      "a reader Close lost the automatically opened Details' return"
    ).toBe(fixture.opener);
  } finally {
    await fixture.restore();
  }
});

test("a reader link in Details' portal closes the phone dialog and keeps its return", async () => {
  const fixture = await closeFixture("Details");
  try {
    act(() => fixture.controls.portalTo?.(fixture.dialog));
    await fixture.user.click(screen.getByRole("link", { name: "Link in the Details portal" }));
    expect(
      screen.queryByRole("dialog", { name: "Details" }),
      "the reader's portal link left Details open"
    ).toBeNull();
    expect(screen.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
    expect(document.activeElement, "the reader's portal link lost Details' return").toBe(
      fixture.opener
    );
  } finally {
    await fixture.restore();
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
    await fixture.restore();
    send.mockRestore();
  }
});

// On a phone the Thread covers Review's Close, so the reader collapses Review the way the read of
// main shows they can: widen past the phone layout, which takes the Thread off the screen and
// leaves its thread selected, press Review's Close there, and narrow again. The collapse closes
// the Thread for good, so narrowing draws it no more.
test("the reader's Review panel collapse closes its Thread and keeps its return", async () => {
  const fixture = await closeFixture("Thread");
  try {
    act(() => fixture.viewport.resize(900));
    await fixture.user.click(screen.getByRole("button", { name: /^Close review panel/ }));
    act(() => fixture.viewport.resize(PHONE_WIDTH));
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
    await fixture.restore();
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
    await fixture.restore();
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
    const fixture = await closeFixture("Thread", { inDetails: transition !== "stored closed" });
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
        await fixture.user.click(screen.getByTestId("issue-details-control"));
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
        // See the module doc of packages/design/src/components/focus-place.ts.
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
        await fixture.user.click(screen.getByTestId("issue-details-control"));
        current = await screen.findByRole("dialog", { name: "Thread" });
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
      await fixture.restore();
      send.mockRestore();
    }
  });
}

test("a sending phone Thread survives Review close and reopen across phone and 900px widths", async () => {
  const answer = Promise.withResolvers<Comment>();
  const send = spyOn(api, "createComment").mockImplementation(() => answer.promise);
  const fixture = await closeFixture("Thread");
  const replyKey = marginReplySendKey(comment.id);
  const body = "Keep this reply across the phone hosts";
  try {
    await fixture.user.type(fixture.field, body);
    await fixture.user.click(within(fixture.dialog).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    const held = heldSends(fixture.client).get(replyKey);
    if (held === undefined) throw new Error("The Thread has no pending reply");

    const assertReply = (dialog: HTMLElement) => {
      const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      expect(field.value).toBe(body);
      expect(within(dialog).getByRole("button", { name: "Back" })).toBeDisabled();
      const current = heldSends(fixture.client).get(replyKey);
      expect({
        body: current?.draft.draft.body,
        id: current?.id,
        mutationKey: current?.mutationKey,
        replyTo: current?.request.replyTo?.id,
        sendKey: current?.request.sendKey,
      }).toEqual({
        body,
        id: held.id,
        mutationKey: held.mutationKey,
        replyTo: comment.id,
        sendKey: held.request.sendKey,
      });
      expect(send).toHaveBeenCalledTimes(1);
      return field;
    };

    // Direction 1 (nested -> standalone): widen past phone so the Thread unmounts, close Review
    // via its exposed control, then narrow back to phone.
    act(() => fixture.viewport.resize(900));
    expect(screen.queryByRole("dialog", { name: "Thread" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Review panel" })).toBeInTheDocument();
    await fixture.user.click(screen.getByRole("button", { name: /^Close review panel/ }));
    expect(screen.queryByRole("dialog", { name: "Review panel" })).toBeNull();
    act(() => fixture.viewport.resize(PHONE_WIDTH));
    const standalone = screen.getByRole("dialog", { name: "Thread" });
    await nextFrame();
    await nextFrame();
    expect(standalone.closest('[aria-hidden="true"], [data-base-ui-inert]') === null).toBe(true);
    expect(standalone.contains(document.activeElement)).toBe(true);
    expect(screen.queryByRole("dialog", { name: "Review panel" })).toBeNull();
    expect(assertReply(standalone)).toHaveFocus();

    // Direction 2 (standalone -> nested): widen to 900px so the Thread unmounts, reopen Review
    // via its exposed control, then narrow back to phone.
    act(() => fixture.viewport.resize(900));
    expect(screen.queryByRole("dialog", { name: "Thread" })).toBeNull();
    expect(screen.queryByRole("dialog", { name: "Review panel" })).toBeNull();
    await fixture.user.click(screen.getByRole("button", { name: /^Open review panel/ }));
    expect(screen.getByRole("dialog", { name: "Review panel" })).toBeInTheDocument();
    act(() => fixture.viewport.resize(PHONE_WIDTH));
    const nested = screen.getByRole("dialog", { name: "Thread" });
    await nextFrame();
    await nextFrame();
    expect(nested.closest('[aria-hidden="true"], [data-base-ui-inert]') === null).toBe(true);
    expect(nested.contains(document.activeElement)).toBe(true);
    expect(screen.queryByRole("dialog", { name: "Review panel" })).toBeNull();
    expect(assertReply(nested)).toHaveFocus();

    // Once the send settles, closing the nested Thread reveals the open Review host beneath it.
    await act(async () => {
      answer.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }));
    });
    const back = within(nested).getByRole("button", { name: "Back" });
    await waitFor(() => expect(back).not.toBeDisabled());
    await fixture.user.click(back);
    expect(screen.queryByRole("dialog", { name: "Thread" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Review panel" })).toBeInTheDocument();
    expect(send).toHaveBeenCalledTimes(1);
  } finally {
    await fixture.restore();
    answer.resolve({ ...comment, anchor: null, body, id: "reply-handoff", reply_to: comment.id });
    await afterFrameAndTasks();
    send.mockRestore();
  }
});

interface ThreadOwnershipDriver {
  openThread?: () => void;
  collapseHost?: () => void;
  reopenHost?: () => void;
}

/** Drives reachable model states, not a reader pressing a control hidden by a modal. */
function ThreadOwnershipMargin({ driver }: { driver: ThreadOwnershipDriver }): ReactNode {
  const addressActs = useRef<AbortController | undefined>(undefined);
  const model = useMarginSheet(addressActs);
  driver.openThread = () => model.actions.onToggleThread(comment.id);
  driver.collapseHost = () => model.sheet.toggle(false);
  driver.reopenHost = () => model.sheet.toggle(true);
  return <MarginSheet model={model} />;
}

function threadOwnershipFixture() {
  const viewport = resizableViewport(PHONE_WIDTH);
  const client = landingClient([comment]);
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const driver: ThreadOwnershipDriver = {};
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "spec" })]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <button type="button">Document action</button>
            <ThreadOwnershipMargin driver={driver} />
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    client,
    user,
    openThread: async () => {
      await screen.findByTestId(`margin-comment-${comment.id}`);
      if (driver.openThread === undefined) throw new Error("The ownership fixture has no model");
      // useMarginSheet.onToggleThread opens the host and Thread in the same state transition.
      act(driver.openThread);
      const thread = screen.getByRole("dialog", { name: "Thread" });
      await nextFrame();
      await nextFrame();
      return thread;
    },
    collapseHost: () => {
      if (driver.collapseHost === undefined) throw new Error("The ownership fixture has no model");
      act(driver.collapseHost);
    },
    reopenHost: () => {
      if (driver.reopenHost === undefined) throw new Error("The ownership fixture has no model");
      act(driver.reopenHost);
    },
    restore: async () => {
      view.unmount();
      viewport.restore();
      client.clear();
      // Base UI releases its last scroll lock on a zero-delay timer after unmount; a frame alone
      // runs as an immediate in happy-dom, before that timer.
      await afterFrameAndTasks();
    },
  };
}

test("component ownership: onToggleThread exposes the active child in its host portal", async () => {
  const fixture = threadOwnershipFixture();
  try {
    const thread = await fixture.openThread();
    expect(screen.getByRole("dialog", { name: "Thread" }) === thread).toBe(true);
    expect(thread.closest('[aria-hidden="true"], [data-base-ui-inert]') === null).toBe(true);
    expect(screen.queryByRole("dialog", { name: "Review panel" })).toBeNull();
    expect(screen.queryByRole("tab", { name: "Comments" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Document action" })).toBeNull();
  } finally {
    await fixture.restore();
  }
});

test("component ownership: child input and Escape closeThread without closing its host", async () => {
  const fixture = threadOwnershipFixture();
  try {
    const thread = await fixture.openThread();
    const reply = within(thread).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await fixture.user.click(reply);
    await fixture.user.type(reply, "Only the child receives this input");
    expect(reply.value).toBe("Only the child receives this input");
    const back = within(thread).getByRole("button", { name: "Back" });
    const steps =
      thread.querySelectorAll("button, a[href], textarea, input, select, [tabindex]").length + 1;
    let reachedBack = false;
    for (let step = 0; step < steps; step += 1) {
      await fixture.user.tab();
      expect(thread.contains(document.activeElement)).toBe(true);
      if (document.activeElement === back) {
        reachedBack = true;
        break;
      }
    }
    expect(reachedBack).toBe(true);
    await fixture.user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Thread" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Review panel" })).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Comments" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Document action" })).toBeNull();
  } finally {
    await fixture.restore();
  }
});

test("component ownership: closeThread and pending toggleSheet preserve the remaining modal lock", async () => {
  const originalOverflow = document.body.style.overflowY;
  const fixture = threadOwnershipFixture();
  const answer = Promise.withResolvers<Comment>();
  const send = spyOn(api, "createComment").mockImplementation(() => answer.promise);
  try {
    // closeThread removes only the child; the still-open host owns the lock and inactive page.
    let thread = await fixture.openThread();
    expect(document.body.style.overflowY).toBe("hidden");
    await fixture.user.click(within(thread).getByRole("button", { name: "Back" }));
    expect(screen.queryByRole("dialog", { name: "Thread" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Review panel" })).toBeInTheDocument();
    expect(document.body.style.overflowY).toBe("hidden");
    expect(screen.queryByRole("button", { name: "Document action" })).toBeNull();
    await fixture.user.click(screen.getByRole("button", { name: /^Close review panel/ }));
    expect(document.body.style.overflowY).toBe(originalOverflow);
    expect(screen.getByRole("button", { name: "Document action" })).toBeInTheDocument();

    thread = await fixture.openThread();
    const reply = within(thread).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await fixture.user.type(reply, "A reply keeps its modal owner");
    await fixture.user.click(within(thread).getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(within(thread).getByRole("button", { name: "Back" })).toBeDisabled()
    );
    const key = marginReplySendKey(comment.id);
    const held = heldSends(fixture.client).get(key);
    if (held === undefined) throw new Error("The ownership fixture has no pending reply");

    // Drives useMarginSheet.toggleSheet(false)'s pending-send transition, not a hidden Close.
    fixture.collapseHost();
    const standalone = screen.getByRole("dialog", { name: "Thread" });
    expect(standalone.closest('[aria-hidden="true"], [data-base-ui-inert]') === null).toBe(true);
    expect(screen.queryByRole("dialog", { name: "Review panel" })).toBeNull();
    expect(document.body.style.overflowY).toBe("hidden");
    expect(screen.queryByRole("button", { name: "Document action" })).toBeNull();
    expect(
      within(standalone).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value
    ).toBe("A reply keeps its modal owner");
    expect(heldSends(fixture.client).get(key)?.id).toBe(held.id);
    expect(send).toHaveBeenCalledTimes(1);

    // toggleSheet(true) restores the host while the selected pending Thread remains its child.
    fixture.reopenHost();
    const nested = screen.getByRole("dialog", { name: "Thread" });
    expect(nested.closest('[aria-hidden="true"], [data-base-ui-inert]') === null).toBe(true);
    expect(document.body.style.overflowY).toBe("hidden");
    expect(screen.queryByRole("button", { name: "Document action" })).toBeNull();
    expect(within(nested).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value).toBe(
      "A reply keeps its modal owner"
    );
    expect(heldSends(fixture.client).get(key)?.id).toBe(held.id);
    expect(send).toHaveBeenCalledTimes(1);
  } finally {
    const restoring = fixture.restore();
    answer.resolve({ ...comment, id: "ownership-reply", reply_to: comment.id, anchor: null });
    await restoring;
    send.mockRestore();
  }
});
