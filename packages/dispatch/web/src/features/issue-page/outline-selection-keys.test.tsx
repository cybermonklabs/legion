import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { Artifact, Comment } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useCallback } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { api } from "../../api/client";
import { KEY } from "../decision-card/decision-fixture";
import { issueAsk, mockAskReads, selectWords } from "../inbox/inbox-fixture";
import { MarginSheet, type MarginSheetModel } from "../margin/MarginSheet";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap } from "../shell/keymap";
import { node } from "./decisions-filter/decisions-fixtures";
import { DocumentAdmissionProvider } from "./document-admission";
import { DocumentStages } from "./document-stage";
import { FocusedNodeProvider } from "./focused-node";
import { IssueMarginCards } from "./IssueMargin";
import { IssueTree } from "./IssueTree";
import { DETAILS_ATTRIBUTE, MarginSlotProvider, useFillMarginSlot } from "./margin-slot";
import { publishedTree } from "./projection-fixture";
import { useIssueKeymap } from "./useIssueKeymap";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const originalMatchMedia = window.matchMedia;
afterEach(() => {
  window.matchMedia = originalMatchMedia;
  window.getSelection()?.removeAllRanges();
});

function desktopWidth(): void {
  const width = 1440;
  window.matchMedia = ((query: string) => {
    const max = /max-width:\s*([\d.]+)px/.exec(query)?.[1];
    const min = /min-width:\s*([\d.]+)(px|rem)/.exec(query);
    const minPx = min === null ? undefined : Number(min[1]) * (min[2] === "rem" ? 16 : 1);
    const matched =
      max !== undefined ? width <= Number(max) : minPx !== undefined && width >= minPx;
    return {
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query.startsWith("not all and ") ? !matched : matched,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    } as MediaQueryList;
  }) as typeof window.matchMedia;
}

function PageKeys({ issueKey }: { readonly issueKey: string }): ReactNode {
  useIssueKeymap(issueKey);
  return null;
}

const OUTLINE = node({
  children: [
    node({ id: "comment-1", text: "A comment first.", type: "comment" }),
    node({ id: "question-1", question: true, state: "open", text: "Ship it?", type: "ask" }),
  ],
  held: 2,
  id: KEY,
  type: "issue",
});

const spec: Artifact = {
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: KEY,
  kind: "doc",
  name: "Spec",
  primary: true,
  project: "CORE",
  ref_key: `${KEY}/spec`,
  session_id: null,
  slug: "spec",
  versions: [],
};

const root: Comment = {
  anchor: null,
  ask_id: null,
  author: { id: "bob", kind: "user" },
  body: "Review this paragraph.",
  created_at: "2026-09-10T00:00:00Z",
  edited_at: null,
  id: "comment-details",
  issue_key: KEY,
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
  ...commentDeliveryFields(),
};

const ask = issueAsk({ id: "ask-details", question: "Which release path?" });

function detailsModel(): MarginSheetModel {
  return {
    readerNavigated: () => false,
    actions: {
      closeComposer: () => {},
      discardKeptDraft: () => {},
      onAction: () => {},
      onComposerKindChange: () => undefined,
      onEdit: async () => undefined,
      onEditingChange: () => {},
      onRetryAction: () => {},
      onRetryComments: async () => {},
      onRetryIssue: async () => {},
      onToggleResolved: () => {},
      onToggleThread: () => {},
      onUnpin: () => {},
      onUnpinConversation: () => {},
    },
    composer: undefined,
    filter: { blockId: undefined, clear: () => {} },
    items: {
      actionFailures: new Map(),
      answeredAsksFailure: undefined,
      answeredAsksPending: false,
      arriving: false,
      commentsError: undefined,
      commentsFetching: false,
      commentsPending: false,
      decisions: [],
      foldedAskCount: 0,
      historicalAsks: [],
      isClosed: false,
      issueError: null,
      issueFetching: false,
      issuePending: false,
      keptDrafts: [],
      marginRef: { current: null },
      needsYou: [ask],
      onSelectCard: () => {},
      openAskCount: 1,
      owner: { key: KEY, kind: "issue" },
      pendingActionIds: new Set<string>(),
      pinned: [],
      pinnedLoading: false,
      pinnedConversations: [],
      pinnedIds: [],
      resolvedThreads: [],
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
      visibleArtifact: spec,
    },
    placement: { blockPlacements: new Map(), markPlacements: new Map() },
    selection: {
      editingCommentId: undefined,
      expandedThreadKey: root.id,
      hoveredItemId: undefined,
      hoveredMarkId: undefined,
      landedCard: undefined,
      routeMarkedItemId: undefined,
      savingCommentEditId: undefined,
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
    tab: { set: () => {}, value: "comments" },
  };
}

const HOLDS_NO_PANEL = () => {};

function DetailsFill(): null {
  const fill = useCallback(
    (conversation: ReactNode) => (
      <IssueMarginCards panelHost={HOLDS_NO_PANEL}>{conversation}</IssueMarginCards>
    ),
    []
  );
  useFillMarginSlot(fill);
  return null;
}

function renderOutline() {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  return render(
    <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginSlotProvider>
            <MarginProvider>
              <FocusedNodeProvider>
                <DocumentAdmissionProvider>
                  <DocumentStages>
                    <PageKeys issueKey={KEY} />
                    <IssueTree
                      artifacts={new Map()}
                      context={new Set()}
                      filtering={false}
                      focusReveal={false}
                      holdsEscape={false}
                      isClosed={false}
                      onEditing={() => {}}
                      published={publishedTree(OUTLINE)}
                      readsHeld
                      readsSettled
                      reveal={undefined}
                      root={OUTLINE}
                      rootRow
                    />
                  </DocumentStages>
                </DocumentAdmissionProvider>
              </FocusedNodeProvider>
              <aside aria-label="Details" {...{ [DETAILS_ATTRIBUTE]: "" }}>
                <DetailsFill />
                <MarginSheet drawer model={detailsModel()} />
              </aside>
            </MarginProvider>
          </MarginSlotProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

async function threadCard(): Promise<HTMLElement> {
  const card = await screen.findByTestId(`margin-comment-${root.id}`);
  await waitFor(() => {
    if (card.querySelector(".dispatch-markdown")?.textContent !== root.body) {
      throw new Error("the comment's words have not rendered");
    }
  });
  return card;
}

function focusedRowId(): string | undefined {
  return (
    document.activeElement?.closest("[data-node-row]")?.getAttribute("data-node-id") ?? undefined
  );
}

test("with words selected in a Details thread beside the outline, q quotes them and the outline's q stands down", async () => {
  desktopWidth();
  const user = userEvent.setup();
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getAsk = mockAskReads([ask]);
  const view = renderOutline();
  try {
    const card = await threadCard();
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    selectWords(card, ".dispatch-markdown");
    expect(appKeymap.conflicts()).toEqual([]);
    await user.keyboard("q");
    const reply = within(card).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await waitFor(() => expect(reply.value).toBe(`> ${root.body}\n\n`));
    expect(focusedRowId(), "q moved to the next open question").not.toBe("question-1");
  } finally {
    view.unmount();
    getAsk.mockRestore();
    whoAmI.mockRestore();
  }
});

test("with no words selected, q moves to the next open question and d defines nothing", async () => {
  desktopWidth();
  const user = userEvent.setup();
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getAsk = mockAskReads([ask]);
  const defineWords = spyOn(api, "defineWords").mockImplementation(() => new Promise(() => {}));
  const view = renderOutline();
  try {
    await threadCard();
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    expect(document.activeElement).toBe(document.body);
    expect(appKeymap.conflicts()).toEqual([]);
    await user.keyboard("d");
    expect(defineWords).not.toHaveBeenCalled();
    await user.keyboard("q");
    await waitFor(() => expect(focusedRowId()).toBe("question-1"));
  } finally {
    view.unmount();
    defineWords.mockRestore();
    getAsk.mockRestore();
    whoAmI.mockRestore();
  }
});
