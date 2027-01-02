import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Artifact, Comment } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { AwayDraft } from "../conversation/unsent-drafts";
import { issueAsk, mockAskReads, selectWords, stateCardBox } from "../inbox/inbox-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { SelectedWordsBar } from "../threads/SelectedWordsBar";
import { MarginKeptDrafts } from "./CommentsTab";
import { MarginSheet } from "./MarginSheet";
import { marginReplySendKey } from "./margin-context";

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

test("a kept quote keeps focus when another quote of the same words is discarded", () => {
  const earlier: AwayDraft = {
    anchor: { artifact: specArtifact.id, quote: "ledger", source_snapshot: "earlier" },
    draft: { body: "Earlier reply", replacement: "" },
    owner: { artifactId: specArtifact.id, kind: "artifact", project: "CORE" },
    replyTo: null,
  };
  const later: AwayDraft = {
    ...earlier,
    anchor: { artifact: specArtifact.id, quote: "ledger", source_snapshot: "later" },
    draft: { body: "Later reply", replacement: "" },
  };
  const discard = () => {};
  const view = render(
    <MarginKeptDrafts drafts={[earlier, later]} hidden={false} onDiscard={discard} />
  );
  const [first, second] = screen.getAllByRole("button", { name: "Discard my draft" });
  expect(first).not.toBe(second);
  second?.focus();
  expect(second).toHaveFocus();
  view.rerender(<MarginKeptDrafts drafts={[later]} hidden={false} onDiscard={discard} />);
  expect(screen.getByText("Later reply")).toBeVisible();
  expect(screen.getByRole("button", { name: "Discard my draft" })).toHaveFocus();
});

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
          onRetryComments: async () => {},
          onRetryIssue: async () => {},
          onToggleResolved: () => {},
          onToggleThread: () => {},
          onEditingChange: () => {},
        },
        composer: undefined,
        items: {
          actionFailures: new Map(),
          answeredAsksFailure: undefined,
          answeredAsksPending: false,
          arriving: false,
          commentsPending: false,
          commentsError: undefined,
          commentsFetching: false,
          decisions: [],
          historicalAsks: [],
          keptDrafts: [],
          listenForCards: () => () => {},
          marginRef: { current: null },
          isClosed: false,
          owner: { key: "CORE-1", kind: "issue" },
          issuePending: false,
          openAskCount: 3,
          onSelectCard: () => {},
          needsYou: [],
          issueError: null,
          issueFetching: false,
          pinned: [],
          pinnedLoading: false,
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
          reply: undefined,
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
            onRetryComments: async () => {},
            onRetryIssue: async () => {},
            onToggleResolved: () => {},
            onToggleThread: () => {},
            onEditingChange: () => {},
          },
          composer: {
            anchor: { artifact: specArtifact.id, mark_id: "mark-1", quote: "selected" },
            artifact: specArtifact.id,
            kind: "comment",
            owner: { artifactId: specArtifact.id, kind: "artifact", project: "CORE" },
            seq: 1,
            turnedAway: false,
          },
          items: {
            actionFailures: new Map(),
            answeredAsksFailure: undefined,
            answeredAsksPending: false,
            arriving: false,
            commentsError: undefined,
            commentsFetching: false,
            commentsPending: false,
            decisions: [],
            historicalAsks: [],
            keptDrafts: [],
            isClosed: false,
            issueError: null,
            issueFetching: false,
            issuePending: false,
            listenForCards: () => () => {},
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
            pinnedLoading: false,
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
            reply: undefined,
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
              onRetryComments: async () => {},
              onRetryIssue: async () => {},
              onToggleResolved: () => {},
              onToggleThread: () => {},
              onEditingChange: () => {},
            },
            composer: undefined,
            items: {
              actionFailures: new Map(),
              answeredAsksFailure: undefined,
              answeredAsksPending: false,
              arriving: false,
              commentsError: undefined,
              commentsFetching: false,
              commentsPending: false,
              decisions: [],
              historicalAsks: [],
              keptDrafts: [],
              isClosed: false,
              issueError: null,
              issueFetching: false,
              owner: { key: "CORE-1", kind: "issue" },
              issuePending: false,
              listenForCards: () => () => {},
              marginRef: { current: null },
              needsYou: [],
              onSelectCard: () => {},
              openAskCount: 0,
              pendingActionIds: new Set<string>(),
              pinned: [],
              pinnedLoading: false,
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
              reply: {
                close: () => {},
                focusTaken: () => {},
                isOpen: true,
                mutationKey: marginReplySendKey(root.id),
                open: () => undefined,
                post: root,
              },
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
              onRetryComments: async () => {},
              onRetryIssue: async () => {},
              onToggleResolved: () => {},
              onToggleThread: () => {},
              onEditingChange: () => {},
            },
            composer: undefined,
            items: {
              actionFailures: new Map(),
              answeredAsksFailure: undefined,
              answeredAsksPending: false,
              arriving: false,
              commentsError: undefined,
              commentsFetching: false,
              commentsPending: false,
              decisions: [],
              historicalAsks: [],
              keptDrafts: [],
              isClosed: false,
              issueError: null,
              issueFetching: false,
              owner: {
                artifactId: "artifact-1",
                kind: "document",
                project: "CORE",
                slug: "design-notes",
              },
              issuePending: false,
              listenForCards: () => () => {},
              marginRef: { current: null },
              needsYou: [],
              onSelectCard: (key) => {
                selections.push(key);
              },
              openAskCount: 0,
              pendingActionIds: new Set<string>(),
              pinned: [],
              pinnedLoading: false,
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
              reply: undefined,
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

function IssuePageKeys({ children }: { children: ReactNode }): ReactNode {
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  return children;
}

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
                  onRetryComments: async () => {},
                  onRetryIssue: async () => {},
                  onToggleResolved: () => {},
                  onToggleThread: () => {},
                  onEditingChange: () => {},
                },
                composer: undefined,
                items: {
                  actionFailures: new Map(),
                  answeredAsksFailure: undefined,
                  answeredAsksPending: false,
                  arriving: false,
                  commentsError: undefined,
                  commentsFetching: false,
                  commentsPending: false,
                  decisions: [],
                  historicalAsks: [],
                  keptDrafts: [],
                  isClosed: false,
                  issueError: null,
                  issueFetching: false,
                  owner: { key: "CORE-1", kind: "issue" },
                  issuePending: false,
                  listenForCards: () => () => {},
                  marginRef: { current: null },
                  needsYou: [ask],
                  onSelectCard: () => {},
                  openAskCount: 1,
                  pendingActionIds: new Set<string>(),
                  pinned: [],
                  pinnedLoading: false,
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
                  reply: undefined,
                  replySending: false,
                  thread: undefined,
                  toggle: () => {},
                },
                filter: { blockId: undefined, clear: () => {} },
                tab: { set: () => {}, value: "comments" },
              }}
            />
          </IssuePageKeys>
          <SelectedWordsBar />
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
    const panelToggle = within(panel).getByRole("button", { name: /^Close review panel/ });
    act(() => panelToggle.focus());
    selectWords(card, ".dispatch-markdown");
    await user.keyboard("q");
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
