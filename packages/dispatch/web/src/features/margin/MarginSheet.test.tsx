import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: Safari-style handle clicks must move no focus to test the handle's own focus; Comment's opening action runs with its focus already set.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { Artifact, Comment } from "../../api/types";
import { issueAsk, mockAskReads, selectWords, stateCardBox } from "../inbox/inbox-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { COMPACT_VIEWPORT_QUERY, PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { MarginSheet, type MarginSheetModel } from "./MarginSheet";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const specArtifact: Artifact = {
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  project: "CORE",
  kind: "doc",
  name: "Spec",
  primary: true,
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

test("an issue margin offers Comments and Pinned, Comments first", () => {
  const view = renderWithQueries(
    <MarginSheet
      model={{
        readerNavigated: () => false,
        actions: {
          closeComposer: () => {},
          discardKeptDraft: () => {},
          onAction: () => {},
          onComposerKindChange: () => undefined,
          onEdit: async () => undefined,
          onRetryAction: () => {},
          onUnpin: () => {},
          onUnpinConversation: () => {},
          onRetryAnsweredAsk: undefined,
          onRetryComments: () => {},
          onRetryIssue: () => {},
          onToggleResolved: () => {},
          onToggleThread: () => {},
          onEditingChange: () => {},
        },
        composer: undefined,
        items: {
          actionFailure: undefined,
          answeredAsksPending: false,
          arriving: false,
          commentsPending: false,
          commentsError: false,
          decisions: [],
          historicalAsks: [],
          keptDrafts: [],
          marginRef: { current: null },
          isClosed: false,
          owner: { key: "CORE-1", kind: "issue" },
          issuePending: false,
          openAskCount: 3,
          onSelectCard: () => {},
          needsYou: [],
          issueError: false,
          pinned: [],
          pinnedConversations: [],
          pendingActionIds: new Set<string>(),
          pinnedIds: [],
          resolvedThreads: [],
          foldedAskCount: 0,
          threads: [],
          viewerLogin: "alice",
          visibleArtifact: specArtifact,
        },
        placement: {
          blockPlacements: new Map(),
          markPlacements: new Map(),
        },
        selection: {
          expandedThreadKey: undefined,
          editingCommentId: undefined,
          savingCommentEditId: undefined,
          hoveredItemId: undefined,
          hoveredMarkId: undefined,
          landedCard: undefined,
          routeMarkedItemId: undefined,
          selectedItemId: undefined,
          showResolved: false,
        },
        sheet: {
          closedByReader: () => false,
          closeThread: () => {},
          expanded: false,
          replySending: false,
          thread: undefined,
          toggle: () => {},
        },
        filter: { blockId: undefined, clear: () => {} },
        tab: {
          set: () => {},
          value: "comments",
        },
      }}
    />
  );

  try {
    expect(screen.getByRole("button", { name: "Open review panel (3 open asks)" })).not.toBeNull();
    expect(screen.getByRole("tab", { name: "Comments" })).toHaveAttribute("aria-selected", "true");
    expect(
      within(view.container)
        .getAllByRole("tab")
        .map((tab) => tab.textContent)
    ).toEqual(["Comments", "Pinned"]);
    expect(
      within(view.container).queryByRole("tab", { name: "Artifacts" })
    ).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});
test("a document owner shows the Comments tab and comment composer only", () => {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MarginSheet
        model={{
          readerNavigated: () => false,
          actions: {
            closeComposer: () => {},
            discardKeptDraft: () => {},
            onAction: () => {},
            onComposerKindChange: () => undefined,
            onEdit: async () => undefined,
            onRetryAction: () => {},
            onUnpin: () => {},
            onUnpinConversation: () => {},
            onRetryAnsweredAsk: undefined,
            onRetryComments: () => {},
            onRetryIssue: () => {},
            onToggleResolved: () => {},
            onToggleThread: () => {},
            onEditingChange: () => {},
          },
          composer: {
            anchor: { artifact: specArtifact.id, mark_id: "mark-1", quote: "selected" },
            kind: "comment",
            owner: { artifactId: specArtifact.id, kind: "artifact", project: "CORE" },
            seq: 1,
            turnedAway: false,
          },
          items: {
            actionFailure: undefined,
            answeredAsksPending: false,
            arriving: false,
            commentsError: false,
            commentsPending: false,
            decisions: [],
            historicalAsks: [],
            keptDrafts: [],
            isClosed: false,
            issueError: false,
            issuePending: false,
            marginRef: { current: null },
            needsYou: [],
            onSelectCard: () => {},
            openAskCount: 0,
            owner: {
              artifactId: "artifact-1",
              kind: "document",
              project: "CORE",
              slug: "design-notes",
            },
            pendingActionIds: new Set<string>(),
            pinned: [],
            pinnedConversations: [],
            pinnedIds: [],
            resolvedThreads: [],
            foldedAskCount: 0,
            threads: [],
            viewerLogin: "alice",
            visibleArtifact: {
              ...specArtifact,
              issue_key: null,
              primary: false,
              slug: "design-notes",
            },
          },
          placement: { blockPlacements: new Map(), markPlacements: new Map() },
          selection: {
            expandedThreadKey: undefined,
            editingCommentId: undefined,
            savingCommentEditId: undefined,
            hoveredItemId: undefined,
            hoveredMarkId: undefined,
            landedCard: undefined,
            routeMarkedItemId: undefined,
            selectedItemId: undefined,
            showResolved: false,
          },
          sheet: {
            closedByReader: () => false,
            closeThread: () => {},
            expanded: true,
            replySending: false,
            thread: undefined,
            toggle: () => {},
          },
          filter: { blockId: undefined, clear: () => {} },
          tab: { set: () => {}, value: "comments" },
        }}
      />
    </QueryClientProvider>
  );

  try {
    expect(
      within(view.container)
        .getAllByRole("tab")
        .map((tab) => tab.textContent)
    ).toEqual(["Comments"]);
    expect(screen.getByRole("form", { name: "Comment composer" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("MarginSheet shows the selected phone thread in a full-height view with a Back button", async () => {
  const user = userEvent.setup();
  const root: Comment = {
    anchor: {
      artifact_id: specArtifact.id,
      block_id: null,
      mark_id: "mark-1",
      orphaned: false,
      quote: "selected text",
      version: 1,
    },
    ask_id: null,
    turn: null,
    author: { id: "alice", kind: "user" },
    body: "Review this paragraph.",
    created_at: "2026-09-10T00:00:00Z",
    edited_at: null,
    id: "comment-1",
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    ...commentDeliveryFields(),
  };
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: true,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  let closed = false;
  let sheetClosed = false;
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <KeymapProvider>
        <MarginSheet
          model={{
            readerNavigated: () => false,
            actions: {
              closeComposer: () => {},
              discardKeptDraft: () => {},
              onAction: () => {},
              onComposerKindChange: () => undefined,
              onEdit: async () => undefined,
              onRetryAction: () => {},
              onUnpin: () => {},
              onUnpinConversation: () => {},
              onRetryAnsweredAsk: undefined,
              onRetryComments: () => {},
              onRetryIssue: () => {},
              onToggleResolved: () => {},
              onToggleThread: () => {},
              onEditingChange: () => {},
            },
            composer: undefined,
            items: {
              actionFailure: undefined,
              answeredAsksPending: false,
              arriving: false,
              commentsError: false,
              commentsPending: false,
              decisions: [],
              historicalAsks: [],
              keptDrafts: [],
              isClosed: false,
              issueError: false,
              owner: { key: "CORE-1", kind: "issue" },
              issuePending: false,
              marginRef: { current: null },
              needsYou: [],
              onSelectCard: () => {},
              openAskCount: 0,
              pendingActionIds: new Set<string>(),
              pinned: [],
              pinnedConversations: [],
              pinnedIds: [],
              resolvedThreads: [],
              foldedAskCount: 0,
              threads: [
                {
                  anchor: root.anchor,
                  key: root.id,
                  lastReplyAt: undefined,
                  replies: [],
                  resolved: false,
                  root: { comment: root, kind: "comment" },
                },
              ],
              viewerLogin: "alice",
              visibleArtifact: specArtifact,
            },
            placement: { blockPlacements: new Map(), markPlacements: new Map() },
            selection: {
              expandedThreadKey: root.id,
              editingCommentId: undefined,
              savingCommentEditId: undefined,
              hoveredItemId: undefined,
              hoveredMarkId: undefined,
              landedCard: undefined,
              routeMarkedItemId: undefined,
              selectedItemId: root.id,
              showResolved: false,
            },
            sheet: {
              closedByReader: () => false,
              closeThread: () => {
                closed = true;
              },
              expanded: true,
              replySending: false,
              thread: {
                anchor: root.anchor,
                key: root.id,
                lastReplyAt: undefined,
                replies: [],
                resolved: false,
                root: { comment: root, kind: "comment" },
              },
              toggle: (expanded) => {
                sheetClosed = expanded === false;
              },
            },
            filter: { blockId: undefined, clear: () => {} },
            tab: { set: () => {}, value: "comments" },
          }}
        />
      </KeymapProvider>
    </QueryClientProvider>
  );

  try {
    const thread = screen.getByRole("dialog", { name: "Thread" });
    expect(thread.className).toContain("inset-0");
    expect(within(thread).getByTestId(`margin-comment-${root.id}`)).not.toBeNull();
    await user.keyboard("{Escape}");
    expect(closed).toBe(true);
    expect(sheetClosed).toBe(false);
  } finally {
    view.unmount();
    window.matchMedia = originalMatchMedia;
  }
});

test("the standalone document phone sheet shows each suggestion's diff and Accept/Reject without opening the thread", async () => {
  const user = userEvent.setup();
  const suggestion = (id: string, replaceWith: string): Comment => ({
    anchor: {
      artifact_id: specArtifact.id,
      block_id: "block-1",
      mark_id: `${id}-mark`,
      orphaned: false,
      quote: "brown",
      version: 1,
    },
    ask_id: null,
    turn: null,
    author: { id: "bob", kind: "user" },
    body: "Suggested replacement.",
    created_at: "2026-09-10T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: { accepted: null, replace_with: replaceWith },
    ...commentDeliveryFields(),
  });
  const first = suggestion("suggestion-1", "red");
  const second = suggestion("suggestion-2", "auburn");
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: true,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const actions: Array<[string, string]> = [];
  const selections: string[] = [];
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <KeymapProvider>
        <MarginSheet
          model={{
            readerNavigated: () => false,
            actions: {
              closeComposer: () => {},
              discardKeptDraft: () => {},
              onAction: (id, action) => {
                actions.push([id, action]);
              },
              onComposerKindChange: () => undefined,
              onEdit: async () => undefined,
              onRetryAction: () => {},
              onUnpin: () => {},
              onUnpinConversation: () => {},
              onRetryAnsweredAsk: undefined,
              onRetryComments: () => {},
              onRetryIssue: () => {},
              onToggleResolved: () => {},
              onToggleThread: () => {},
              onEditingChange: () => {},
            },
            composer: undefined,
            items: {
              actionFailure: undefined,
              answeredAsksPending: false,
              arriving: false,
              commentsError: false,
              commentsPending: false,
              decisions: [],
              historicalAsks: [],
              keptDrafts: [],
              isClosed: false,
              issueError: false,
              owner: {
                artifactId: "artifact-1",
                kind: "document",
                project: "CORE",
                slug: "design-notes",
              },
              issuePending: false,
              marginRef: { current: null },
              needsYou: [],
              onSelectCard: (key) => {
                selections.push(key);
              },
              openAskCount: 0,
              pendingActionIds: new Set<string>(),
              pinned: [],
              pinnedConversations: [],
              pinnedIds: [],
              resolvedThreads: [],
              foldedAskCount: 0,
              threads: [first, second].map((root) => ({
                anchor: root.anchor,
                key: root.id,
                lastReplyAt: undefined,
                replies: [],
                resolved: false,
                root: { comment: root, kind: "comment" },
              })),
              viewerLogin: "alice",
              visibleArtifact: {
                ...specArtifact,
                issue_key: null,
                primary: false,
                slug: "design-notes",
              },
            },
            placement: { blockPlacements: new Map(), markPlacements: new Map() },
            selection: {
              expandedThreadKey: undefined,
              editingCommentId: undefined,
              savingCommentEditId: undefined,
              hoveredItemId: undefined,
              hoveredMarkId: undefined,
              landedCard: undefined,
              routeMarkedItemId: undefined,
              selectedItemId: undefined,
              showResolved: false,
            },
            sheet: {
              closedByReader: () => false,
              closeThread: () => {},
              expanded: true,
              replySending: false,
              thread: undefined,
              toggle: () => {},
            },
            filter: { blockId: "block-1", clear: () => {} },
            tab: { set: () => {}, value: "comments" },
          }}
        />
      </KeymapProvider>
    </QueryClientProvider>
  );

  try {
    expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument();
    const firstCard = screen.getByTestId(`margin-comment-${first.id}`);
    const secondCard = screen.getByTestId(`margin-comment-${second.id}`);
    expect(firstCard.querySelector("ins")?.textContent).toBe("red");
    expect(secondCard.querySelector("ins")?.textContent).toBe("auburn");
    await user.click(within(secondCard).getByRole("button", { name: "Accept suggestion" }));
    expect(actions).toEqual([[second.id, "accept"]]);
    expect(selections).toEqual([]);
    expect(within(firstCard).getByRole("button", { name: "Reject suggestion" })).not.toBeNull();
  } finally {
    view.unmount();
    window.matchMedia = originalMatchMedia;
  }
});

function compactMatchMedia() {
  const original = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query === COMPACT_VIEWPORT_QUERY || query === PHONE_VIEWPORT_QUERY,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  return () => {
    window.matchMedia = original;
  };
}

/** Stateful compact `MarginSheet` harness for D5 focus tests. */
function CompactSheetHarness({
  onReady,
  outside,
}: {
  onReady?: (controls: { open: () => void; openComment: () => void }) => void;
  outside?: (controls: { open: () => void; openComment: () => void }) => ReactNode;
}): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const [composer, setComposer] = useState<MarginSheetModel["composer"]>(undefined);
  // Whether the reader's own toggle closed the review panel, kept as `useMarginSheet` keeps it
  // (`closedByReader`): only such a close gives the focus back (`useMarginDialogReturn`).
  const reviewClosed = useRef(false);
  const open = () => {
    reviewClosed.current = false;
    setExpanded(true);
  };
  const controls = {
    open,
    openComment: () => {
      setComposer({
        anchor: { artifact: specArtifact.id, mark_id: "mark-1", quote: "selected" },
        kind: "comment",
        owner: { artifactId: specArtifact.id, kind: "artifact", project: "CORE" },
        seq: 1,
        turnedAway: false,
      });
      open();
    },
  };
  onReady?.(controls);
  return (
    <>
      {outside?.(controls)}
      <MarginSheet
        model={{
          readerNavigated: () => false,
          actions: {
            closeComposer: () => setComposer(undefined),
            discardKeptDraft: () => {},
            onAction: () => {},
            onComposerKindChange: () => undefined,
            onEdit: async () => undefined,
            onEditingChange: () => {},
            onRetryAction: () => {},
            onRetryAnsweredAsk: undefined,
            onRetryComments: () => {},
            onRetryIssue: () => {},
            onToggleResolved: () => {},
            onToggleThread: () => {},
            onUnpin: () => {},
            onUnpinConversation: () => {},
          },
          composer,
          filter: { blockId: undefined, clear: () => {} },
          items: {
            actionFailure: undefined,
            answeredAsksPending: false,
            arriving: false,
            commentsError: false,
            commentsPending: false,
            decisions: [],
            foldedAskCount: 0,
            historicalAsks: [],
            isClosed: false,
            issueError: false,
            issuePending: false,
            keptDrafts: [],
            marginRef: { current: null },
            needsYou: [],
            onSelectCard: () => {},
            openAskCount: 1,
            owner: { key: "CORE-1", kind: "issue" },
            pendingActionIds: new Set<string>(),
            pinned: [],
            pinnedConversations: [],
            pinnedIds: [],
            resolvedThreads: [],
            threads: [],
            viewerLogin: "alice",
            visibleArtifact: specArtifact,
          },
          placement: { blockPlacements: new Map(), markPlacements: new Map() },
          selection: {
            editingCommentId: undefined,
            expandedThreadKey: undefined,
            hoveredItemId: undefined,
            hoveredMarkId: undefined,
            landedCard: undefined,
            routeMarkedItemId: undefined,
            savingCommentEditId: undefined,
            selectedItemId: undefined,
            showResolved: false,
          },
          sheet: {
            closedByReader: (dialog) => dialog === "review" && reviewClosed.current,
            closeThread: () => {},
            expanded,
            replySending: false,
            thread: undefined,
            toggle: (next?: boolean) => {
              const nextExpanded = next ?? !expanded;
              reviewClosed.current = !nextExpanded;
              setExpanded(nextExpanded);
            },
          },
          tab: { set: () => {}, value: "comments" },
        }}
      />
    </>
  );
}

// D5 (a): handle opens and closes the sheet by pointer clicks (`detail: 1`) that move no focus of
// their own; after the dialog's cleanup the focus stands on the handle named `Open review panel (...)`.
test("D5 (a): fireEvent.click on the handle opens and closes the sheet, leaving focus on the handle named Open review panel", () => {
  const restoreMatchMedia = compactMatchMedia();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <KeymapProvider>
        <CompactSheetHarness outside={() => <button type="button">Outside</button>} />
      </KeymapProvider>
    </QueryClientProvider>
  );
  try {
    const outside = screen.getByRole("button", { name: "Outside" });
    outside.focus();
    expect(document.activeElement).toBe(outside);

    const openHandle = screen.getByRole("button", { name: "Open review panel (1 open ask)" });
    // This Safari-style pointer click moves no focus, so the handle must focus itself while opening the sheet.
    fireEvent.click(openHandle, { detail: 1 });
    expect(screen.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "true");
    const closeHandle = screen.getByRole("button", { name: "Close review panel (1 open ask)" });
    expect(document.activeElement).toBe(closeHandle);

    // This Safari-style pointer click moves no focus, so the handle must keep focus through the sheet's cleanup.
    fireEvent.click(closeHandle, { detail: 1 });
    expect(screen.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "false");
    expect(document.activeElement).toBe(
      screen.getByRole("button", { name: "Open review panel (1 open ask)" })
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

// D5 (b): Comment opens the sheet, then a pointer click on the handle closes it, and the focus goes
// back to Comment, as Escape gives it back to the control that opened the sheet.
test("D5 (b): when Comment opens the sheet, a pointer click on the handle closes it and gives the focus back to Comment", () => {
  const restoreMatchMedia = compactMatchMedia();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <KeymapProvider>
        <CompactSheetHarness
          outside={({ openComment }) => (
            <button onClick={openComment} type="button">
              Comment
            </button>
          )}
        />
      </KeymapProvider>
    </QueryClientProvider>
  );
  try {
    const comment = screen.getByRole("button", { name: "Comment" });
    comment.focus();
    // Comment is already focused; dispatch only its opening action so the sheet records it as the focus return target.
    fireEvent.click(comment);
    expect(screen.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "true");

    const closeHandle = screen.getByRole("button", { name: "Close review panel (1 open ask)" });
    // A Safari-style pointer click moves no focus, so the handle focuses itself before closing.
    fireEvent.click(closeHandle, { detail: 1 });
    expect(screen.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "false");
    expect(document.activeElement).toBe(comment);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

// D5 (c): opening through the margin's own open call while focus stands on button E outside the
// sheet, then closing by Escape from a sheet control outside the composer, gives focus back to E.
test("D5 (c): closing an externally opened sheet with Escape from a sheet control returns focus to E", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = compactMatchMedia();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  let openSheet: (() => void) | undefined;
  const view = render(
    <QueryClientProvider client={queryClient}>
      <KeymapProvider>
        <CompactSheetHarness
          onReady={({ open }) => {
            openSheet = open;
          }}
          outside={() => <button type="button">E</button>}
        />
      </KeymapProvider>
    </QueryClientProvider>
  );
  try {
    const external = screen.getByRole("button", { name: "E" });
    external.focus();
    expect(document.activeElement).toBe(external);

    act(() => openSheet?.());
    expect(screen.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "true");

    // Send Escape from a sheet control outside the composer (the Comments tab).
    const commentsTab = screen.getByRole("tab", { name: "Comments" });
    act(() => commentsTab.focus());
    expect(document.activeElement).toBe(commentsTab);
    await user.keyboard("{Escape}");

    expect(screen.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "false");
    expect(document.activeElement).toBe(external);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

/** The issue page around the margin, as far as its keys go: its scope, and the selection bar's
 *  `q` and `d` in it (`IssuePage`). */
function IssuePageKeys({ children }: { children: ReactNode }): ReactNode {
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  return children;
}

// Below `xl` the open review panel is a dialog, and a dialog masks the page's keys (`useDialog`,
// `keymap.ts`'s `resolve`): the selection bar over words in the panel shows Quote reply `q` and,
// over an ask's words, Define `d`, so each key does there what the bar's button does.
test("in the review panel below xl, q and d act on the words selected in it, as the selection bar shows them", async () => {
  const user = userEvent.setup();
  const root: Comment = {
    anchor: null,
    ask_id: null,
    turn: null,
    author: { id: "bob", kind: "user" },
    body: "Review this paragraph.",
    created_at: "2026-09-10T00:00:00Z",
    edited_at: null,
    id: "comment-sheet",
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    ...commentDeliveryFields(),
  };
  const ask = issueAsk({ id: "ask-sheet", question: "Which release path?" });
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query === COMPACT_VIEWPORT_QUERY,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getAsk = mockAskReads([ask]);
  const defineWords = spyOn(api, "defineWords").mockImplementation(() => new Promise(() => {}));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssuePageKeys>
            <MarginSheet
              model={{
                readerNavigated: () => false,
                actions: {
                  closeComposer: () => {},
                  discardKeptDraft: () => {},
                  onAction: () => {},
                  onComposerKindChange: () => undefined,
                  onEdit: async () => undefined,
                  onRetryAction: () => {},
                  onUnpin: () => {},
                  onUnpinConversation: () => {},
                  onRetryAnsweredAsk: undefined,
                  onRetryComments: () => {},
                  onRetryIssue: () => {},
                  onToggleResolved: () => {},
                  onToggleThread: () => {},
                  onEditingChange: () => {},
                },
                composer: undefined,
                items: {
                  actionFailure: undefined,
                  answeredAsksPending: false,
                  arriving: false,
                  commentsError: false,
                  commentsPending: false,
                  decisions: [],
                  historicalAsks: [],
                  keptDrafts: [],
                  isClosed: false,
                  issueError: false,
                  owner: { key: "CORE-1", kind: "issue" },
                  issuePending: false,
                  marginRef: { current: null },
                  needsYou: [ask],
                  onSelectCard: () => {},
                  openAskCount: 1,
                  pendingActionIds: new Set<string>(),
                  pinned: [],
                  pinnedConversations: [],
                  pinnedIds: [],
                  resolvedThreads: [],
                  foldedAskCount: 0,
                  threads: [
                    {
                      anchor: root.anchor,
                      key: root.id,
                      lastReplyAt: undefined,
                      replies: [],
                      resolved: false,
                      root: { comment: root, kind: "comment" },
                    },
                  ],
                  viewerLogin: "alice",
                  visibleArtifact: specArtifact,
                },
                placement: { blockPlacements: new Map(), markPlacements: new Map() },
                selection: {
                  expandedThreadKey: root.id,
                  editingCommentId: undefined,
                  savingCommentEditId: undefined,
                  hoveredItemId: undefined,
                  hoveredMarkId: undefined,
                  landedCard: undefined,
                  routeMarkedItemId: undefined,
                  selectedItemId: undefined,
                  showResolved: false,
                },
                sheet: {
                  closedByReader: () => false,
                  closeThread: () => {},
                  expanded: true,
                  replySending: false,
                  thread: undefined,
                  toggle: () => {},
                },
                filter: { blockId: undefined, clear: () => {} },
                tab: { set: () => {}, value: "comments" },
              }}
            />
          </IssuePageKeys>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const panel = await screen.findByRole("dialog", { name: "Review panel" });
    const card = within(panel).getByTestId(`margin-comment-${root.id}`);
    await waitFor(() => {
      if (card.querySelector(".dispatch-markdown")?.textContent !== root.body) {
        throw new Error("the comment's words have not rendered");
      }
    });
    // The press that selects the words takes the focus out of the reply box the open thread
    // focused: here, to the panel's own control.
    const panelToggle = within(panel).getByRole("button", { name: /^Close review panel/ });
    act(() => panelToggle.focus());
    selectWords(card, ".dispatch-markdown");
    await user.keyboard("q");
    // The open thread's reply box takes the quote (`ThreadCard`).
    const reply = within(panel).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await waitFor(() => expect(reply.value).toBe(`> ${root.body}\n\n`));

    const askCard = panel.querySelector<HTMLElement>(`[data-ask-card="${ask.id}"]`);
    if (askCard === null) throw new Error("the panel draws no card for the ask");
    await waitFor(() => {
      const question = askCard.querySelector("[data-ask-question] .dispatch-markdown");
      if (question?.textContent !== ask.question) {
        throw new Error("the question's words have not rendered");
      }
    });
    // Define places its answer from the ask body's own box (`AskBody`'s `selectedWordsIn`).
    const askBody = askCard.querySelector<HTMLElement>("[data-ask-answering]");
    if (askBody === null) throw new Error("the ask's card draws no ask body");
    stateCardBox(askBody);
    act(() => panelToggle.focus());
    selectWords(askCard, "[data-ask-question] .dispatch-markdown");
    await user.keyboard("d");
    await waitFor(() =>
      expect(defineWords).toHaveBeenCalledWith(
        { ask_id: ask.id, words: [ask.question] },
        expect.anything()
      )
    );
  } finally {
    window.getSelection()?.removeAllRanges();
    view.unmount();
    window.matchMedia = originalMatchMedia;
    defineWords.mockRestore();
    getAsk.mockRestore();
    whoAmI.mockRestore();
  }
});
