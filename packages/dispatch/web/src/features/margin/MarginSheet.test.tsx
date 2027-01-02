import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Artifact, Comment } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { closeOpenDocument, openWithSentences } from "../../__tests__/open-sentence";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymapScope } from "../../hooks/keymap";
import { COMPACT_VIEWPORT_QUERY } from "../../hooks/useDialog";
import type { AwayDraft } from "../conversation/unsent-drafts";
import { issueAsk, mockAskReads, selectWords, stateCardBox } from "../inbox/inbox-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { SelectedWordsBar } from "../threads/SelectedWordsBar";
import { MarginKeptDrafts } from "./CommentsTab";
import { MarginSheet, type MarginSheetModel } from "./MarginSheet";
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
          pendingActions: new Map(),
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
            pendingActions: new Map(),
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
              marginRef: { current: null },
              needsYou: [],
              onSelectCard: () => {},
              openAskCount: 0,
              pendingActions: new Map(),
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

function drawPhoneSheet(
  suggestions: readonly Comment[],
  {
    markPlacements = new Map(),
    onAction = () => {},
    onSelectCard = () => {},
  }: Partial<
    Pick<MarginSheetModel["placement"], "markPlacements"> &
      Pick<MarginSheetModel["actions"], "onAction"> &
      Pick<MarginSheetModel["items"], "onSelectCard">
  > = {}
): () => void {
  openWithSentences(...suggestions);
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
              onAction,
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
              marginRef: { current: null },
              needsYou: [],
              onSelectCard,
              openAskCount: 0,
              pendingActions: new Map(),
              pinned: [],
              pinnedLoading: false,
              pinnedConversations: [],
              pinnedIds: [],
              resolvedThreads: [],
              foldedAskCount: 0,
              threads: suggestions.map((root) => ({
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
            placement: { blockPlacements: new Map(), markPlacements },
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
  return () => {
    view.unmount();
    closeOpenDocument();
    window.matchMedia = originalMatchMedia;
  };
}

test("the standalone document phone sheet shows each suggestion's sentence and Accept/Reject without opening the thread", async () => {
  const user = userEvent.setup();
  const first = suggestion("suggestion-1", "red");
  const second = suggestion("suggestion-2", "auburn");
  const actions: Array<[string, string]> = [];
  const selections: string[] = [];
  const done = drawPhoneSheet([first, second], {
    onAction: (id, action) => {
      actions.push([id, action]);
    },
    onSelectCard: (key) => {
      selections.push(key);
    },
  });

  try {
    expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument();
    const firstCard = screen.getByTestId(`margin-comment-${first.id}`);
    const secondCard = screen.getByTestId(`margin-comment-${second.id}`);
    expect(firstCard).toHaveTextContent("It reads removed brown added red in the text.");
    expect(secondCard.querySelector("ins")?.textContent).toBe("auburn");
    await user.click(within(secondCard).getByRole("button", { name: "Accept suggestion" }));
    expect(actions).toEqual([[second.id, "accept"]]);
    expect(selections).toEqual([]);
    expect(within(firstCard).getByRole("button", { name: "Reject suggestion" })).not.toBeNull();
  } finally {
    done();
  }
});

test("in the phone sheet, which grows upwards with its cards, the cards stand one below the other and not beside their text", () => {
  const shown = [suggestion("suggestion-1", "red"), suggestion("suggestion-2", "auburn")];
  const sheetBottom = 800;
  const cardHeight = 196;
  const marks = shown.map(({ anchor }, nth) => {
    const mark = document.createElement("span");
    mark.setAttribute("data-id", anchor?.mark_id ?? "");
    document.body.append(mark);
    return { mark, top: 600 + 20 * nth };
  });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    const top = marks.find(({ mark }) => mark === this)?.top;
    if (top !== undefined) return new DOMRect(0, top, 40, 20);
    if (this.getAttribute("aria-label") === "Anchored comments") {
      const height = Number.parseFloat((this as HTMLElement).style.minHeight) || 0;
      return new DOMRect(0, sheetBottom - height, 358, height);
    }
    return new DOMRect(0, 0, 358, cardHeight);
  });
  const done = drawPhoneSheet(shown, {
    markPlacements: new Map(
      marks.map(({ mark, top }, nth) => [mark.getAttribute("data-id") ?? "", { pos: nth, top }])
    ),
  });
  try {
    expect(
      shown.map(({ id }) => screen.getByTestId(`margin-comment-${id}`).parentElement?.style.top)
    ).toEqual(["0px", `${cardHeight + 8}px`]);
  } finally {
    done();
    rect.mockRestore();
    for (const { mark } of marks) mark.remove();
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
                  marginRef: { current: null },
                  needsYou: [ask],
                  onSelectCard: () => {},
                  openAskCount: 1,
                  pendingActions: new Map(),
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
