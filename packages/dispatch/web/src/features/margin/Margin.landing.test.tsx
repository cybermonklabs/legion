import { beforeAll, expect, spyOn, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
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

import { quietConsoleError } from "../../__tests__/act-warnings";
import { comeBackFromAnotherPage } from "../../__tests__/came-back";
import { commentThreadPage } from "../../__tests__/comment-fixture";
import { nextFrame as oneFrame } from "../../__tests__/frames";
import { sentRequest } from "../../__tests__/stop-late-write";
import { ApiError, api } from "../../api/client";
import { requireEventReload } from "../../api/event-compatibility";
import { issueDocumentAsksQuery, whoAmIQuery } from "../../api/queries";
import type { Artifact, Ask, Comment } from "../../api/types";
import { DISCARD_DRAFT_LABEL } from "../conversation/composer-words";
import { heldSends } from "../conversation/held-sends";
import { useIssuePageChoice } from "../issue-page/choice";
import { DetailsControl } from "../issue-page/DetailsControl";
import { useDrawerPage } from "../issue-page/drawer-page";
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
import { hoverPreviewsOff } from "../refs/ref-preview-card";
import { DeploymentResilience } from "../shell/DeploymentResilience";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { KeymapProvider } from "../shell/KeymapProvider";
import { type KeyBindingDescription, useKeymap } from "../shell/keymap";
import { ShortcutHelp } from "../shell/ShortcutHelp";
import { Margin } from "./Margin";
import { MarginColumn } from "./MarginColumn";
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
import { issueMarginCommentsKey } from "./useMarginItems";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const secondComment: Comment = {
  ...comment,
  anchor: comment.anchor === null ? null : { ...comment.anchor, mark_id: "m-2" },
  body: "and this one?",
  id: "comment-2",
};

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

function stubScrollTo() {
  return spyOn(Element.prototype, "scrollTo").mockImplementation(() => {});
}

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
  queryClient.setQueryData(["issue", issue.key, "full"], issue);
  queryClient.setQueryData(["inbox"], asks);
  queryClient.setQueryData(["asks", issue.key], asks);
  queryClient.setQueryData(issueDocumentAsksQuery(issue.key, specArtifact.id).queryKey, asks);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), comments);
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

async function nextFrame(): Promise<void> {
  await act(async () => {
    await oneFrame();
  });
}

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

const passThrough: MarginFill = (content) => content;

function NewPageRoot({ fills }: { fills: boolean }): null {
  useDrawerPage(issue);
  useFillMarginSlot(fills ? passThrough : undefined);
  return null;
}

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

test("a desktop link to a comment's node marks its card without expanding its thread", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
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

function SecondCardLink(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(markedCommentPath(secondComment.id))} type="button">
      Open the second card
    </button>
  );
}

for (const shell of ["margin", "margin column"] as const) {
  test(`after the reader closes Details, a link to another card beside its document opens Details on it, drawn by the ${shell}`, async () => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
    const scrollTo = stubScrollTo();
    const view = render(
      <MemoryRouter initialEntries={[markedCommentPath(comment.id)]}>
        <QueryClientProvider client={landingClient([comment, secondComment])}>
          <MarginProvider>
            <Details>
              <SecondCardLink />
              <SelectedItemLabel />
              {shell === "margin" ? <Margin /> : <MarginColumn />}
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
        screen.getByTestId("desktop-margin-shell").hasAttribute("hidden"),
        "the first card's address left Details closed"
      ).toBe(false);
      await user.click(screen.getByRole("button", { name: "Close" }));
      await marginSettled();
      expect(
        screen.getByTestId("desktop-margin-shell").hasAttribute("hidden"),
        "Details opened again after its Close"
      ).toBe(true);
      await user.click(screen.getByRole("button", { name: "Open the second card" }));
      await waitFor(() =>
        expect(screen.getByLabelText("Selected margin item").textContent).toBe(secondComment.id)
      );
      await marginSettled();
      expect(
        screen.getByTestId("desktop-margin-shell").hasAttribute("hidden"),
        "the second card's address left Details closed"
      ).toBe(false);
    } finally {
      view.unmount();
      restoreMatchMedia();
      scrollTo.mockRestore();
    }
  });
}

function OpenDetails(): ReactNode {
  const drawer = useMarginDrawer();
  return (
    <button onClick={() => drawer?.setOpen(true, "reader")} type="button">
      Open Details
    </button>
  );
}

for (const site of ["Details", "phone review sheet"] as const) {
  for (const acted of [false, true]) {
    test(`a late card ${acted ? "after the reader's first act leaves" : "before any reader act opens"} ${site}${acted ? " closed and preserves the focus" : ""}`, async () => {
      const phone = site === "phone review sheet";
      const panel = phone ? "the phone's review sheet" : "Details";
      const user = userEvent.setup();
      const artifact = { ...specArtifact, issue_key: null, primary: false };
      const item = phone ? { ...comment, issue_key: null } : comment;
      const read = Promise.withResolvers<Comment[]>();
      const listComments = spyOn(api, "listCommentThreads").mockImplementation(async () =>
        commentThreadPage(await read.promise)
      );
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
            <MarginProvider>{phone ? content : <Details fills>{content}</Details>}</MarginProvider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      try {
        await waitFor(() => expect(phone ? listArtifactComments : listComments).toHaveBeenCalled());
        const sheet = screen.getByTestId("margin-sheet");
        if (phone) expect(sheet).toHaveAttribute("data-expanded", "true");
        expect(screen.queryByTestId(`margin-comment-${item.id}`)).toBeNull();
        const outside = screen.getByText("Outside the margin");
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

const resolvedComment: Comment = {
  ...comment,
  resolved: true,
  resolved_at: "2026-09-10T00:00:00Z",
  resolved_by: { id: "alice", kind: "user" },
};

const orphanedComment: Comment = {
  ...comment,
  anchor:
    comment.anchor === null ? null : { ...comment.anchor, block_id: "block-1", orphaned: true },
};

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

for (const { linked, site, title } of lateLandings) {
  test(title, async () => {
    const phone = site === "phone";
    const user = userEvent.setup();
    const read = Promise.withResolvers<Comment[]>();
    const listComments = spyOn(api, "listCommentThreads").mockImplementation(async () =>
      commentThreadPage(await read.promise)
    );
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

test.each([
  { by: "a link", linked: comment, lands: ["mark m-1"], what: "a comment" },
  { by: "Back from another page", linked: comment, lands: [], what: "a comment" },
  {
    by: "a link",
    linked: orphanedComment,
    lands: ["block block-1", "mark m-1"],
    what: "a comment whose words are gone",
  },
  {
    by: "Back from another page",
    linked: orphanedComment,
    lands: [],
    what: "a comment whose words are gone",
  },
])(
  "the address of $what, reached by $by, selects its card and brings $lands into the document's view",
  async ({ by, lands, linked }) => {
    const leave = by === "a link" ? undefined : comeBackFromAnotherPage();
    const getIssueDecisions = spyOn(api, "getIssueDecisions").mockResolvedValue({
      decisions: [],
      document: null,
      entries: [],
      open_questions: [],
    });
    const restoreViewport = stubViewport(DESKTOP_WIDTH);
    const asked: string[] = [];
    const report: { current: (() => void) | undefined } = { current: undefined };
    const path = `${buildIssuePath({ key: issue.key, kind: "spec" })}?comment=${linked.id}`;
    const view = render(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={landingClient([linked])}>
          <MarginProvider>
            <RecordingDocument asked={asked} report={report} />
            <SelectedItemLabel />
            <Margin />
          </MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await waitFor(() =>
        expect(screen.getByLabelText("Selected margin item").textContent).toBe(linked.id)
      );
      await act(async () => report.current?.());
      await marginSettled();
      expect([...new Set(asked)]).toEqual([...lands]);
    } finally {
      view.unmount();
      restoreViewport();
      getIssueDecisions.mockRestore();
      leave?.();
    }
  }
);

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

    const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
    try {
      await user.keyboard("?");
      expect(list(), "? drew no list of keys").not.toBeNull();
      expect(document.activeElement, "the list did not take the focus as it opened").toBe(
        screen.getByRole("searchbox", { name: "Filter shortcuts" })
      );
      act(() => close.focus());
      expect(document.activeElement, "the focus is not on Details' Close before the Escape").toBe(
        close
      );
      await user.keyboard("{Escape}");
    } finally {
      frames.mockRestore();
    }
    expect(list(), "Escape with the focus on Details' Close left the list open").toBeNull();
    expect(details.hasAttribute("hidden"), "that Escape closed Details under the list").toBe(false);

    await user.keyboard("?");
    await user.click(screen.getByRole("heading", { name: "Keyboard shortcuts" }));
    expect(document.activeElement, "a press on the list's text took the focus out of it").toBe(
      list()
    );
    await user.keyboard("{Escape}");
    expect(list(), "Escape with the focus on the list itself left it open").toBeNull();
    expect(details.hasAttribute("hidden"), "that Escape closed Details under the list").toBe(false);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("with a dialog of the design package over Details, Escape from the update notice closes the dialog alone", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const closed: string[] = [];
  function Rename(): ReactNode {
    const [open, setOpen] = useState(true);
    return (
      <Dialog
        onOpenChange={(next) => {
          if (!next) closed.push("Rename");
          setOpen(next);
        }}
        open={open}
      >
        <DialogPopup aria-label="Rename">
          <button type="button">Save</button>
        </DialogPopup>
      </Dialog>
    );
  }
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={landingClient([])}>
        <KeymapProvider>
          <MarginProvider>
            <Details open>
              <Margin />
            </Details>
            <Rename />
            <DeploymentResilience />
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const details = await screen.findByTestId("desktop-margin-shell");
    const rename = await screen.findByRole("dialog", { name: "Rename" });
    await waitFor(() => expect(rename.contains(document.activeElement)).toBe(true));
    act(() => requireEventReload());
    const reload = screen.getByRole("button", { name: "Reload" });
    act(() => reload.focus());
    expect(document.activeElement, "the setup did not reach Reload").toBe(reload);
    await user.keyboard("{Escape}");
    expect(closed, "Escape from the notice left the dialog open").toEqual(["Rename"]);
    expect(details.hasAttribute("hidden"), "that Escape closed Details under the dialog").toBe(
      false
    );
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
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(
    commentThreadPage([comment])
  );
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

function MarkRecordingDocument({
  active,
  asked,
}: {
  active: string[][];
  asked: string[];
}): null {
  const { registerDocument } = useMargin();
  useEffect(() => {
    registerDocument(
      stubDocumentBridge(specArtifact.id, {
        focusMark: (markId) => {
          asked.push(`mark ${markId}`);
        },
        setActiveMarks: (markIds) => {
          active.push([...markIds]);
        },
      })
    );
    return () => registerDocument(undefined);
  }, [active, asked, registerDocument]);
  return null;
}

test("a Needs you ask that arrives after the margin drew marks its words under the pointer, and a press on it brings them into the document's view", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  const getAsk = answerAnchoredAsk();
  const active: string[][] = [];
  const asked: string[] = [];
  const client = landingClient([comment]);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "spec" })]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <MarkRecordingDocument active={active} asked={asked} />
          <SelectedItemLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByTestId("margin-comment-comment-1");
    await user.click(screen.getByRole("tab", { name: "Pinned" }));
    await user.click(screen.getByRole("tab", { name: "Comments" }));
    act(() => {
      for (const queryKey of [
        ["inbox"],
        ["asks", issue.key],
        issueDocumentAsksQuery(issue.key, specArtifact.id).queryKey,
      ]) {
        client.setQueryData(queryKey, [anchoredAsk]);
      }
    });
    const ask = await screen.findByTestId(`ask-${anchoredAsk.id}`);
    active.length = 0;
    await user.hover(ask);
    await waitFor(() =>
      expect(active.at(-1), "the pointer over the ask left its words unmarked").toEqual(["m-2"])
    );
    await user.unhover(ask);
    await waitFor(() =>
      expect(active.at(-1), "the ask's words stayed marked after the pointer left").toEqual([])
    );
    await user.click(ask);
    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe(anchoredAsk.id)
    );
    expect(asked, "the press left the ask's words out of the document's view").toContain(
      "mark m-2"
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    scrollTo.mockRestore();
    getAsk.mockRestore();
  }
});

test("following the same comment link again brings the reader back to its card", async () => {
  const user = userEvent.setup();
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
    await marginSettled();
    const beforePlacement = scrollTo.mock.calls.length;
    expect(beforePlacement).toBe(0);

    cardTop = 1826;
    act(() => placement.setAttribute("style", "position: absolute; top: 1826px;"));
    await waitFor(() => expect(scrollTo.mock.calls.length).toBeGreaterThan(beforePlacement));

    cardTop = 120;
    act(() => placement.setAttribute("style", "position: absolute; top: 120px;"));
    await marginSettled();
    const settled = scrollTo.mock.calls.length;
    act(() => placement.setAttribute("style", "position: absolute; top: 140px;"));
    await marginSettled();
    expect(scrollTo.mock.calls.length).toBe(settled);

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
  let cardTop = 900;
  const restoreRects = stubRects(() => cardTop);
  const scrollTo = stubScrollTo();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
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

type CloseSite = "Review panel" | "Thread" | "Details";
interface CloseControls {
  drawer?: MarginDrawer;
  fail?: () => void;
  filter?: (block: string) => void;
  replaceHost?: () => void;
  navigate?: NavigateFunction;
  portalTo?: (host: Element | null) => void;
}

function FailingMarginRead({ failed }: { failed: boolean }): null {
  if (failed) throw new Error("the margin read failed while its dialog was open");
  return null;
}

function CloseMarginControls({ controls }: { controls: CloseControls }): null {
  controls.filter = useMargin().filterToBlock;
  return null;
}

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
        <DetailsControl variant="secondary" />
        {authenticated ? (
          <ErrorBoundary region="the margin">
            {choice === "outline" ? <NewPageRoot fills /> : null}
            <Margin />
            <FailingMarginRead failed={failed} />
          </ErrorBoundary>
        ) : (
          <p>Authenticated host replaced</p>
        )}
        {portal === null
          ? null
          : createPortal(
              <>
                <a href="/issues/CORE-2" onClick={(event) => event.preventDefault()}>
                  Link in the Details portal
                </a>
                <button onClick={() => setPortal(null)} type="button">
                  Goes with its press
                </button>
              </>,
              portal
            )}
      </MarginSlotProvider>
    </MarginProvider>
  );
}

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
        return matcher(query).matches;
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
    pressLeaves = "outside",
  }: {
    inDetails?: boolean;
    filtered?: boolean;
    projectDocument?: boolean;
    automaticOpen?: boolean;
    path?: string;
    pressLeaves?: "outside" | "panel" | "card" | "nothing" | "Details";
  } = {}
) {
  const details = site === "Details" || inDetails;
  const storageKey = "dispatch.issue.page:alice";
  const stored = window.localStorage.getItem(storageKey);
  window.localStorage.setItem(storageKey, details ? "outline" : "tabs");
  const viewport = closeViewport();
  const client = landingClient([comment]);
  if (filtered) {
    const blockComments = [{ ...comment, anchor: { ...comment.anchor, block_id: "block-1" } }];
    client.setQueryData(
      issueMarginCommentsKey(issue.key, issue.primary_artifact_id),
      blockComments
    );
    client.setQueryData(["comments", issue.key], blockComments);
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
  client.setQueryData(["issue", "CORE-2", "full"], { ...issue, key: "CORE-2" });
  client.setQueryData(issueMarginCommentsKey("CORE-2", issue.primary_artifact_id), []);
  client.setQueryData(["comments", "CORE-2"], []);
  client.setQueryData(["asks", "CORE-2"], []);
  client.setQueryData(issueDocumentAsksQuery("CORE-2", specArtifact.id).queryKey, []);
  const controls: CloseControls = {};
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={[projectDocument ? "/projects/CORE/documents/spec" : path]}>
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
    act(() => screen.getByRole("button", { name: /^Open review panel/ }).click());
  }
  if (filtered) act(() => controls.filter?.("block-1"));
  const opener: HTMLElement = persistentOpener;
  if (site === "Thread") {
    const card = await screen.findByTestId(`margin-comment-${comment.id}`);
    const toggle = within(card).getByRole("button", { expanded: false });
    act(() => {
      if (pressLeaves === "panel") {
        screen.getByRole("button", { name: /^Close review panel/ }).focus();
      } else persistentOpener.focus();
      if (pressLeaves === "card") toggle.focus();
      else if (pressLeaves === "nothing") persistentOpener.blur();
      else if (pressLeaves === "Details") screen.getByTestId("desktop-margin-shell").focus();
      toggle.click();
    });
  }
  const dialog = screen.getByRole("dialog", { name: site });
  await nextFrame();
  await nextFrame();
  const field = within(dialog).getByRole(site === "Thread" ? "textbox" : "button", {
    name: site === "Thread" ? "Reply" : site === "Details" ? "Close" : /^Close review panel/,
  });
  const firstFocus = document.activeElement;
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
    firstFocus,
    opener,
    user,
    restore: () => {
      view.unmount();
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
      fixture.restore();
    }
  });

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
      await fixture.user.click(screen.getByText("Reader navigation"));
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
        if (cause === "comments read") {
          fixture.client.setQueryData(
            issueMarginCommentsKey(issue.key, issue.primary_artifact_id),
            []
          );
        } else if (cause === "visible document") {
          fixture.client.setQueryData(issueMarginCommentsKey(issue.key, "replacement-spec"), []);
          fixture.client.setQueryData(
            issueDocumentAsksQuery(issue.key, "replacement-spec").queryKey,
            []
          );
          fixture.client.setQueryData(["issue", issue.key], {
            ...issue,
            artifacts: [{ ...specArtifact, id: "replacement-spec" }],
            primary_artifact_id: "replacement-spec",
          });
        } else {
          fixture.client.setQueryData(
            issueMarginCommentsKey(issue.key, issue.primary_artifact_id),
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

function cardButton(): HTMLElement {
  return within(screen.getByTestId(`margin-comment-${comment.id}`)).getByRole("button", {
    expanded: false,
  });
}

const panelButton = () => screen.getByRole("button", { name: /^Close review panel/ });

for (const [pressLeaves, returnsTo, target] of [
  ["card", "that card", cardButton],
  ["panel", "its card", cardButton],
  ["outside", "the open panel", panelButton],
] as const) {
  for (const close of ["Back", "Escape", "Cancel reply"] as const) {
    test(`${close} in a Thread opened with the focus on the ${pressLeaves} gives the focus to ${returnsTo}`, async () => {
      const fixture = await closeFixture("Thread", { pressLeaves });
      try {
        if (close === "Escape") await fixture.user.keyboard("{Escape}");
        else {
          await fixture.user.click(within(fixture.dialog).getByRole("button", { name: close }));
        }
        expect(
          screen.queryByRole("dialog", { name: "Thread" }),
          `${close} left the Thread open`
        ).toBeNull();
        expect(target(), `${close} lost the return`).toHaveFocus();
      } finally {
        fixture.restore();
      }
    });
  }
}

for (const pressLeaves of ["nothing", "Details"] as const) {
  test(`Back gives the focus to the card where its press left the focus on ${pressLeaves}, as Safari does`, async () => {
    const fixture = await closeFixture("Thread", {
      inDetails: pressLeaves === "Details",
      pressLeaves,
    });
    try {
      await fixture.user.click(within(fixture.dialog).getByRole("button", { name: "Back" }));
      expect(cardButton(), "Back lost the card").toHaveFocus();
    } finally {
      fixture.restore();
    }
  });
}

test("Back in a Thread resolved while it was open gives the focus to the Comments tab, its card folded away", async () => {
  const fixture = await closeFixture("Thread", { pressLeaves: "card" });
  try {
    act(() =>
      fixture.client.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [
        {
          ...comment,
          resolved: true,
          resolved_at: "2026-09-10T00:00:00Z",
          resolved_by: { id: "alice", kind: "user" },
        },
      ])
    );
    await fixture.user.click(within(fixture.dialog).getByRole("button", { name: "Back" }));
    expect(
      screen.queryByTestId(`margin-comment-${comment.id}`),
      "the resolved card stayed in the list"
    ).toBeNull();
    expect(screen.getByRole("tab", { name: "Comments" })).toHaveFocus();
  } finally {
    fixture.restore();
  }
});

test("Back in a Thread opened by a press on its card's text does not go to a card pressed earlier", async () => {
  const fixture = await closeFixture("Thread", { pressLeaves: "card" });
  try {
    await fixture.user.click(within(fixture.dialog).getByRole("button", { name: "Back" }));
    const other = { ...comment, id: "comment-other" };
    act(() =>
      fixture.client.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [
        comment,
        other,
      ])
    );
    await fixture.user.click(await screen.findByTestId(`margin-comment-${other.id}`));
    const thread = screen.getByRole("dialog", { name: "Thread" });
    const cards: (string | undefined)[] = [];
    const listening = new AbortController();
    document.addEventListener(
      "focusin",
      ({ target }) => {
        const card = target instanceof Element ? target.closest<HTMLElement>("article") : null;
        cards.push(card?.dataset.marginItem);
      },
      { signal: listening.signal }
    );
    await fixture.user.click(within(thread).getByRole("button", { name: "Back" }));
    listening.abort();
    expect(
      screen.queryByRole("dialog", { name: "Thread" }),
      "Back left the Thread open"
    ).toBeNull();
    expect(cards, "no card took the focus").toContain(other.id);
    expect(cards, "Back went to the card pressed earlier").not.toContain(comment.id);
  } finally {
    fixture.restore();
  }
});

test("closing the Review panel under a Thread opened from its card gives the focus to the panel's own opener", async () => {
  const fixture = await closeFixture("Thread", { pressLeaves: "card" });
  try {
    await fixture.user.click(
      screen.getByRole("button", { hidden: true, name: /^Close review panel/ })
    );
    expect(screen.queryByRole("dialog"), "the panel or its Thread stayed open").toBeNull();
    expect(document.activeElement).toBe(fixture.opener);
  } finally {
    fixture.restore();
  }
});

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
      await waitFor(() =>
        expect(document.activeElement, `the owner read returned ${site}'s focus`).toBe(
          document.body
        )
      );
    } finally {
      fixture.restore();
    }
  });
}

for (const site of ["Review panel", "Thread", "Details"] as const) {
  test(`a real viewport crossing keeps ${site}'s return`, async () => {
    const fixture = await closeFixture(site, { pressLeaves: "panel" });
    try {
      act(() => {
        fixture.field.blur();
        fixture.viewport.resize(site === "Review panel" ? DESKTOP_WIDTH : 900);
      });
      await waitFor(() =>
        expect(
          screen.queryByRole("dialog", { name: site }),
          "the breakpoint left modal behavior active"
        ).toBeNull()
      );
      expect(document.activeElement, `the viewport crossing lost ${site}'s return`).toBe(
        site === "Thread" ? cardButton() : fixture.opener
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

test("a reader link in a phone Thread over Details closes both and keeps Details' return", async () => {
  const fixture = await closeFixture("Thread", { inDetails: true });
  try {
    const card = fixture.dialog.querySelector(`[data-margin-item="${comment.id}"]`);
    if (card === null) throw new Error("the Thread drew no card");
    act(() => fixture.controls.portalTo?.(card));
    await fixture.user.click(screen.getByRole("link", { name: "Link in the Details portal" }));
    expect(
      screen.queryByRole("dialog", { name: "Thread" }),
      "the link in the Thread left the Thread open"
    ).toBeNull();
    expect(
      screen.getByTestId("desktop-margin-shell").hidden,
      "the link in the Thread left Details open over the page it leads to"
    ).toBe(true);
    await waitFor(() => expect(document.activeElement).toBe(fixture.opener));
  } finally {
    fixture.restore();
  }
});

test("a phone Thread over Details keeps the focus when the pressed control goes", async () => {
  const fixture = await closeFixture("Thread", { inDetails: true });
  const everywhere = new DOMRect(0, 0, 300, 24);
  const bounds = spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(everywhere);
  const rects = spyOn(Element.prototype, "getClientRects").mockReturnValue([
    everywhere,
  ] as unknown as DOMRectList);
  try {
    const card = fixture.dialog.querySelector(`[data-margin-item="${comment.id}"]`);
    act(() => fixture.controls.portalTo?.(card));
    const action = screen.getByRole("button", { name: "Goes with its press" });
    await fixture.user.click(action);
    expect(action.isConnected).toBe(false);
    await waitFor(() => expect(document.activeElement).not.toBe(document.body));
    expect(fixture.dialog.contains(document.activeElement)).toBe(true);
  } finally {
    rects.mockRestore();
    bounds.mockRestore();
    fixture.restore();
  }
});

for (const inDetails of [true, false]) {
  test(`a phone Thread over ${inDetails ? "Details" : "the Review panel"} opens with the focus in its reply box`, async () => {
    const fixture = await closeFixture("Thread", { inDetails });
    try {
      expect(fixture.firstFocus).toBe(fixture.field);
    } finally {
      fixture.restore();
    }
  });
}

for (const inDetails of [true, false]) {
  test(`a phone Thread ${inDetails ? "over Details shows no" : "over the Review panel shows the"} preview of a reference under the mouse`, async () => {
    const fixture = await closeFixture("Thread", { inDetails });
    try {
      expect(hoverPreviewsOff(fixture.field)).toBe(inDetails);
    } finally {
      fixture.restore();
    }
  });
}

test("the reader's Discard draft closes the phone Thread and keeps its return", async () => {
  const fixture = await closeFixture("Thread", { pressLeaves: "panel" });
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
      cardButton()
    );
  } finally {
    fixture.restore();
    send.mockRestore();
  }
});

test("the reader's Review panel collapse closes its Thread and keeps its return", async () => {
  const fixture = await closeFixture("Thread");
  try {
    await fixture.user.click(
      screen.getByRole("button", { hidden: true, name: /^Close review panel/ })
    );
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
      fixture.restore();
      send.mockRestore();
    }
  });
}

const specPath = buildIssuePath({ key: issue.key, kind: "artifact", slug: "spec" });
const requirementPath = `${specPath}#b-r3`;
const refusedReplyWords = "Keep this refused reply";

async function specWithRefusedReply(path: string, read: Promise<Comment[]> | undefined) {
  const storageKey = "dispatch.issue.page:alice";
  const stored = window.localStorage.getItem(storageKey);
  window.localStorage.setItem(storageKey, "outline");
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const listComments = spyOn(api, "listComments").mockImplementation(async () =>
    read === undefined ? [comment] : read
  );
  const client = landingClient([comment]);
  if (read !== undefined) client.removeQueries({ queryKey: ["comments", issue.key] });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const replyKey = marginReplySendKey(comment.id);
  act(() => {
    heldSends(client).send(
      replyKey,
      sentRequest(refusedReplyWords, {
        actor: comment.author,
        excerpt: "",
        id: comment.id,
        parentKind: "comment",
      })
    );
  });
  await waitFor(() => expect(heldSends(client).get(replyKey)?.status).toBe("refused"));
  const controls: CloseControls = {};
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <CloseHosts controls={controls} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const details = screen.getByTestId("desktop-margin-shell");
  return {
    details,
    goTo: (to: string) => act(async () => controls.navigate?.(to)),
    openDetails: () => act(() => controls.drawer?.setOpen(true, "reader")),
    reply: () =>
      within(details).findByRole<HTMLTextAreaElement>("textbox", {
        name: "Reply",
      }),
    restore: () => {
      view.unmount();
      restoreViewport();
      scrollTo.mockRestore();
      createComment.mockRestore();
      listComments.mockRestore();
      if (stored === null) window.localStorage.removeItem(storageKey);
      else window.localStorage.setItem(storageKey, stored);
    },
  };
}

test("a refused reply opens Details when its document is shown", async () => {
  const spec = await specWithRefusedReply(specPath, undefined);
  try {
    await waitFor(() => expect(spec.details).not.toHaveAttribute("hidden"));
    expect((await spec.reply()).value).toBe(refusedReplyWords);
  } finally {
    spec.restore();
  }
});

test("Details that a comment's address opened stays closed at another requirement while a refused reply waits", async () => {
  const user = userEvent.setup();
  const spec = await specWithRefusedReply(markedCommentPath(comment.id), undefined);
  try {
    await waitFor(() => expect(spec.details).not.toHaveAttribute("hidden"));
    await marginSettled();
    await user.click(screen.getByTestId("details-close"));
    expect(spec.details).toHaveAttribute("hidden");
    await spec.goTo(requirementPath);
    await marginSettled();
    expect(spec.details, "Details opened again at another requirement").toHaveAttribute("hidden");
  } finally {
    spec.restore();
  }
});

test("Details closed before its comments arrive stays closed at another requirement, with the refused reply in it", async () => {
  const user = userEvent.setup();
  const read = Promise.withResolvers<Comment[]>();
  const spec = await specWithRefusedReply(specPath, read.promise);
  try {
    spec.openDetails();
    await user.click(screen.getByTestId("details-close"));
    expect(spec.details).toHaveAttribute("hidden");
    await spec.goTo(requirementPath);
    await act(async () => read.resolve([comment]));
    await within(spec.details).findByTestId(`margin-comment-${comment.id}`);
    await marginSettled();
    expect(spec.details, "the comments' arrival opened Details again").toHaveAttribute("hidden");
    spec.openDetails();
    expect((await spec.reply()).value).toBe(refusedReplyWords);
  } finally {
    spec.restore();
  }
});

function roleDocument(slug: string, name: string): Artifact {
  return { ...specArtifact, id: `artifact-${slug}`, name, primary: false, ref_key: slug, slug };
}
const planDocument = roleDocument("plan-md", "plan.md");
const verificationDocument = roleDocument("verification-md", "verification.md");
const notesDocument = roleDocument("notes-md", "notes.md");
const issueWithDocuments = {
  ...issue,
  artifacts: [specArtifact, planDocument, verificationDocument, notesDocument],
  plan_artifact_id: planDocument.id,
  verification_artifact_id: verificationDocument.id,
};
const wordsOf = (artifact: Artifact) => `words of ${artifact.name}`;

function CommentOnWords({ artifact }: { artifact: Artifact }): ReactNode {
  const { composeForMark } = useMargin();
  const [outcome, setOutcome] = useState("idle");
  return (
    <>
      <button
        onClick={() => {
          void composeForMark({
            anchor: {
              artifact: artifact.id,
              mark_id: `mark-${artifact.slug}`,
              quote: wordsOf(artifact),
            },
            kind: "comment",
          }).then(
            () => setOutcome("saved"),
            (error: unknown) => setOutcome(error instanceof Error ? error.message : String(error))
          );
        }}
        type="button"
      >
        Comment on {artifact.name}
      </button>
      <output aria-label={`${artifact.name} outcome`}>{outcome}</output>
    </>
  );
}

function AddressOf({ controls }: { controls: { navigate?: NavigateFunction } }): ReactNode {
  controls.navigate = useNavigate();
  const { pathname, search } = useLocation();
  return <output aria-label="Address">{`${pathname}${search}`}</output>;
}

function commentOnDocument(path: string, commentsRead?: Promise<Comment[]>) {
  const storageKey = "dispatch.issue.page:alice";
  const stored = window.localStorage.getItem(storageKey);
  window.localStorage.setItem(storageKey, "outline");
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const scrollTo = stubScrollTo();
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithDocuments);
  const listComments = spyOn(api, "listComments").mockImplementation(
    async () => commentsRead ?? [comment]
  );
  const client = landingClient([comment]);
  client.setQueryData(["issue", issue.key], issueWithDocuments);
  client.setQueryData(["issue", issue.key, "full"], issueWithDocuments);
  if (commentsRead !== undefined) client.removeQueries({ queryKey: ["comments", issue.key] });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const controls: { navigate?: NavigateFunction } = {};
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <Details fills>
            <AddressOf controls={controls} />
            {[planDocument, verificationDocument].map((artifact) => (
              <CommentOnWords artifact={artifact} key={artifact.id} />
            ))}
            <SelectedItemLabel />
            <Margin />
          </Details>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const details = () => screen.getByTestId("desktop-margin-shell");
  return {
    box: () => within(details()).findByRole("form", { name: "Comment composer" }),
    createComment,
    details,
    goTo: (to: string) =>
      act(async () => {
        await controls.navigate?.(to);
      }),
    restore: () => {
      view.unmount();
      restoreViewport();
      scrollTo.mockRestore();
      createComment.mockRestore();
      getIssue.mockRestore();
      listComments.mockRestore();
      if (stored === null) window.localStorage.removeItem(storageKey);
      else window.localStorage.setItem(storageKey, stored);
    },
  };
}

for (const artifact of [planDocument, verificationDocument]) {
  test(`a comment on words of ${artifact.name} opens its box in Details, focused, and sends there`, async () => {
    const user = userEvent.setup();
    const page = commentOnDocument(buildIssuePath({ key: issue.key, kind: "issue" }));
    try {
      await user.click(screen.getByRole("button", { name: `Comment on ${artifact.name}` }));
      const box = await page.box();
      expect(page.details()).not.toHaveAttribute("hidden");
      expect(within(box).getByText(wordsOf(artifact))).toBeTruthy();
      await waitFor(() => expect(within(box).getByLabelText("Comment")).toHaveFocus());
      await user.paste("why?");
      await user.click(within(box).getByRole("button", { name: "Send" }));
      await waitFor(() =>
        expect(screen.getByLabelText(`${artifact.name} outcome`).textContent).toBe("saved")
      );
      expect(page.createComment.mock.calls[0]?.[1]).toMatchObject({
        anchor: { artifact: artifact.id, mark_id: `mark-${artifact.slug}` },
        body: "why?",
      });
    } finally {
      page.restore();
    }
  });
}

for (const way of ["Close", "Escape"] as const) {
  test(`${way} on the box of a plan comment gives its words back unmarked`, async () => {
    const user = userEvent.setup();
    const page = commentOnDocument(buildIssuePath({ key: issue.key, kind: "issue" }));
    try {
      await user.click(screen.getByRole("button", { name: "Comment on plan.md" }));
      const box = await page.box();
      await user.click(within(box).getByLabelText("Comment"));
      if (way === "Escape") await user.keyboard("{Escape}");
      else await user.click(within(box).getByRole("button", { name: way }));
      await waitFor(() => {
        expect(screen.getByLabelText("plan.md outcome").textContent).toBe("composer closed");
        expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull();
      });
      expect(page.createComment).not.toHaveBeenCalled();
    } finally {
      page.restore();
    }
  });
}

test("a plan comment's box keeps its document and words at another document while comments load", async () => {
  const user = userEvent.setup();
  const read = Promise.withResolvers<Comment[]>();
  const page = commentOnDocument(buildIssuePath({ key: issue.key, kind: "issue" }), read.promise);
  try {
    await user.click(screen.getByRole("button", { name: "Comment on plan.md" }));
    await user.paste("Keep these words");
    await page.goTo(buildIssuePath({ key: issue.key, kind: "artifact", slug: notesDocument.slug }));
    await act(async () => read.resolve([comment]));
    await marginSettled();
    const box = await page.box();
    expect(within(box).getByText(wordsOf(planDocument))).toBeTruthy();
    expect(within(box).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe(
      "Keep these words"
    );
    await user.click(within(box).getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(page.createComment.mock.calls[0]?.[1]).toMatchObject({
        anchor: { artifact: planDocument.id },
        body: "Keep these words",
      })
    );
  } finally {
    page.restore();
  }
});

test("an address that names a comment keeps its card while a plan comment's box is open", async () => {
  const user = userEvent.setup();
  const path = buildIssuePath({ id: comment.id, key: issue.key, kind: "comment" });
  const page = commentOnDocument(path);
  try {
    await waitFor(() =>
      expect(screen.getByLabelText("Selected margin item").textContent).toBe(comment.id)
    );
    await user.click(screen.getByRole("button", { name: "Comment on plan.md" }));
    await user.paste("Beside the comment");
    await marginSettled();
    const box = await page.box();
    expect(within(box).getByText(wordsOf(planDocument))).toBeTruthy();
    expect(within(box).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe(
      "Beside the comment"
    );
    expect(screen.getByLabelText("Selected margin item").textContent).toBe(comment.id);
    expect(screen.getByLabelText("Address").textContent).toBe(path);
  } finally {
    page.restore();
  }
});
