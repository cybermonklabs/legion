import {
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  jest,
  type Mock,
  mock,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import type {
  Actor,
  Agent,
  Artifact,
  Ask,
  Comment,
  CommentDelivery,
  CommentThreadPage,
  CommentWithTrees,
  DispatchEvent,
  DisplayTree,
  Handoff,
  IssueAskRow,
  IssueAskThreadRow,
  IssueReferenceSummary,
  Message,
  MessageDelivery,
  MessageRead,
  UserIssueState,
  UserState,
} from "@legion/contracts";
import {
  DELETED_POST_DELIVERY_ERROR,
  RECEIPT_TIMEOUT_CAUSE,
} from "@legion/contracts/dispatch-api-constants";
import { NO_LIVE_SESSION } from "@legion/contracts/dispatch-api-limits";
import {
  type MutationKey,
  notifyManager,
  onlineManager,
  QueryClientProvider,
  useQuery,
} from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the two clicks of one same-tick double press, which user-event cannot fire inside a single task
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";
import {
  commentDeliveryFields,
  commentThreadPage,
  movedMessage,
  movedThreads,
} from "../../__tests__/comment-fixture";
import { holdNotifications } from "../../__tests__/commits";
import { displayTree } from "../../__tests__/display-trees";
import {
  type Lists,
  newQueryClient,
  STOPPED_NOTES,
  stubLists,
  tab,
} from "../../__tests__/draft-matrix-fixture";
import { jump, onFakeClock, settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, focusedName, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import {
  dwellOn,
  type IntersectionControl,
  installIntersectionObserver,
  type Placement,
} from "../../__tests__/intersection-observer";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { stubKnownSessions } from "../../__tests__/known-sessions-stub";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRequests } from "../../__tests__/network";
import { ownReplies } from "../../__tests__/own-replies";
import { setPageHidden } from "../../__tests__/page-visibility";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { answerRegistry } from "../../__tests__/registry-states";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { answerIssueStates, answerThreadReads } from "../../__tests__/send-answers";
import {
  heldDraftWords,
  sentRequest,
  stopReplySend,
  stopTheLateWrite,
} from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { wholeText } from "../../__tests__/whole-text";
import type { WriteBounds } from "../../api/client";
import { ApiError, api, commentBodyRequest, NetworkError } from "../../api/client";
import { lostConnectionReads } from "../../api/event-refresh";
import { oneTaskNotifications } from "../../api/notify-scheduler";
import { askThreadQuery, handoffQuery, userStateQuery } from "../../api/queries";
import { forgetUndrawnReads, refreshQueries } from "../../api/query-refresh";
import { backgroundRead, readContext, readingAs } from "../../api/read-purpose";
import { KeymapProvider } from "../../components/KeymapProvider";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { messageDeliveryFields, momentOnPage } from "../agents/delivery-fixture";
import { useDocumentQuoteReply } from "../doc/document-quote";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { answerBoxReads } from "../issue-page/composer-fixture";
import { IssueComposer } from "../issue-page/IssueComposer";
import { NoTooltips } from "../issue-page/NoTooltips";
import { OutlineWriterProvider } from "../issue-page/outline-writer";
import { CONTROL_LABELS } from "../issue-page/page-words";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { DESKTOP_WIDTH, PHONE_WIDTH, specArtifact, stubViewport } from "../margin/margin-fixture";
import { LOST_ACCEPT_WORDS } from "../margin/useCommentActionQueue";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import * as postBody from "../refs/PostBody";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { seedUnread } from "../threads/replies-fixture";
import { SelectedWordsBar } from "../threads/SelectedWordsBar";
import { writesOf } from "../writes/useWrites";
import { ConversationTab } from "./ConversationTab";
import { conversationCommentsQuery } from "./conversation-comments";
import { duplicateText, retryGuidance } from "./delivery";
import { heldSends } from "./held-sends";
import { threadReplySendKey } from "./usePhoneThread";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const alice: Actor = { id: "alice", kind: "user" };

const now = Date.now();
const recentAttemptAt = new Date(now - 60_000).toISOString();

let knownRead: Mock<typeof api.getKnownSessions>;
beforeEach(() => {
  setSystemTime(new Date(now));
  knownRead = stubKnownSessions(() => new Promise(() => undefined));
});

function issueState(dismissed: string[] = [], lastReadSeq = 0): UserIssueState {
  return { dismissed, last_read_seq: lastReadSeq, pinned: false, seq: 0 };
}

function comment(id: string, overrides: Partial<CommentWithTrees> = {}): CommentWithTrees {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: alice,
    body: `Body of ${id}`,
    created_at: "2026-09-20T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...overrides,
  };
}

function message(id: string, overrides: Partial<Message> = {}): Message {
  return {
    author: alice,
    broadcast_id: null,
    reply_block: null,
    body: `Body of ${id}`,
    created_at: "2026-09-09T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: "CORE-1",
    target: null,
    ...overrides,
  };
}

function thread(root: Message, replies: Message[] = []): MessageRead {
  return { message: root, replies };
}

function attempt(overrides: Partial<MessageDelivery> = {}): MessageDelivery {
  return {
    ...messageDeliveryFields(),
    attempt: 1,
    created_at: recentAttemptAt,
    delivery: "btw",
    envelope_id: null,
    error: null,
    message_id: "message-1",
    reply_id: null,
    session_id: "s1",
    state: "sent",
    ...overrides,
  };
}

function mentionAttempt(overrides: Partial<CommentDelivery> = {}): CommentDelivery {
  return {
    duplicate: false,
    attempt: 1,
    comment_id: "comment-1",
    created_at: recentAttemptAt,
    delivery: "steer",
    envelope_id: null,
    error: null,
    reply_id: null,
    resolve_error: null,
    session_id: "worker-session",
    state: "failed",
    target: "session:worker-session",
    ...overrides,
  };
}

const baseAsk: Ask = {
  anchor: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  block_id: null,
  answer: null,
  author: { id: "s1", kind: "session" },
  created_at: "2026-09-10T09:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 4,
  options: [{ label: "Ship" }, { label: "Hold" }],
  question: "Ship it?",
  state: "open",
  urgency: "med",
};

function askRow(overrides: Partial<Ask> = {}, replies: Comment[] = []): IssueAskThreadRow {
  return {
    ...baseAsk,
    ...overrides,
    last_reply: null,
    thread: {
      answers: [],
      claimant: null,
      edits: [],
      followers: [],
      replies,
      route: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
    },
  };
}

function headEvent(seq: number, at = "2026-09-20T00:00:00Z"): DispatchEvent {
  return {
    actor: alice,
    created_at: at,
    id: seq,
    issue_key: "CORE-1",
    notify: false,
    payload: {},
    seq,
    type: "issue.created",
  } as DispatchEvent;
}

function agent(sessionId: string, title: string, capabilities: string[] = []): Agent {
  return {
    capabilities,
    dir: "/w",
    host: "m",
    last_activity: null,
    last_seen: 1,
    machine_id: "m",
    open_asks: 0,
    roles: [],
    state: "live",
    session_id: sessionId,
    title,
  };
}

const primaryDocument: Artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: alice,
  id: "artifact-primary",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

const secondaryDocument: Artifact = {
  ...primaryDocument,
  id: "artifact-secondary",
  name: "supporting-document.md",
  primary: false,
  slug: "supporting-document",
};

const COMPOSER_HEIGHT = 140;
const NEWEST_TURN_DOC_TOP = 300;
const RESTING_SCROLL_Y = NEWEST_TURN_DOC_TOP - COMPOSER_HEIGHT;

function installScrollLayoutMocks(): { restore: () => void } {
  const rectSpy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const isComposer = this.getAttribute("aria-label") === "Comment composer";
    const isTurn = this.hasAttribute("data-turn");
    const docTop = isComposer ? 0 : isTurn ? NEWEST_TURN_DOC_TOP : 0;
    const height = isComposer ? COMPOSER_HEIGHT : isTurn ? 50 : 0;
    const top = docTop - window.scrollY;
    return {
      bottom: top + height,
      height,
      left: 0,
      right: 100,
      toJSON: () => ({}),
      top,
      width: 100,
      x: 0,
      y: top,
    };
  });
  const originalScrollTo = window.scrollTo;
  window.scrollTo = (options?: ScrollToOptions | number, y?: number) => {
    const top = typeof options === "number" ? y : options?.top;
    if (top !== undefined) {
      Object.defineProperty(window, "scrollY", { configurable: true, value: top, writable: true });
    }
  };
  return {
    restore: () => {
      rectSpy.mockRestore();
      window.scrollTo = originalScrollTo;
    },
  };
}

function withScrollY(run: () => Promise<void>): () => Promise<void> {
  return async () => {
    const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
    try {
      await run();
    } finally {
      if (scrollY === undefined) {
        Reflect.deleteProperty(window, "scrollY");
      } else {
        Object.defineProperty(window, "scrollY", scrollY);
      }
    }
  };
}

function stubScrollIntoView() {
  return spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
}

afterEach(() => {
  jest.useRealTimers();
  setSystemTime();
  knownRead.mockRestore();
});

// If this test fails because it is brittle, delete it.
test("the read mark watches the newest conversation alone, and only while the tab is visible", async () => {
  const viewport = installIntersectionObserver();
  const stub = stubLists({
    head: [headEvent(7)],
    comments: movedThreads([
      thread(message("message-1", { created_at: "2026-09-09T00:00:00Z" })),
      thread(message("message-2", { created_at: "2026-09-09T00:05:00Z" })),
    ]),
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, false, queryClient));

  try {
    await screen.findByText("Body of message-2");
    expect(viewport.observed().filter((element) => view.container.contains(element))).toHaveLength(
      0
    );

    view.rerender(tab({ "CORE-1": issueState() }, true, queryClient));
    const newest = view.container.querySelector('[data-turn="comment:message-2"]');
    const older = view.container.querySelector('[data-turn="comment:message-1"]');
    await waitFor(() => expect(viewport.observed()).toContain(newest as Element));
    expect(viewport.observed()).not.toContain(older as Element);
  } finally {
    view.unmount();
    stub.restore();
    viewport.restore();
  }
});

async function expandTurn(container: HTMLElement, id: string): Promise<void> {
  const turn = await waitFor(() => {
    const found = container.querySelector<HTMLElement>(`[data-turn="comment:${id}"]`);
    if (found === null) throw new Error(`the card of ${id} is not drawn`);
    return found;
  });
  await userEvent.setup().click(within(turn).getByRole("button", { name: "Expand thread" }));
}

test.each([
  ["keeps focus on a plain link", true],
  ["keeps 14 selected characters on a plain link", false],
] as const)(
  "a held Conversation card %s and keeps code scroll when near",
  async (_label, focus) => {
    const viewport = installIntersectionObserver();
    const stub = stubLists({
      comments: movedThreads([
        thread(
          message("held-link", {
            body: "[External link text](https://example.test/viewport-focus)\n\n```\nA code block\n```",
            created_at: "2026-09-09T00:00:00Z",
          })
        ),
        ...Array.from({ length: 21 }, (_, index) =>
          thread(message(`new-${index}`, { created_at: "2026-09-09T00:05:00Z" }))
        ),
      ]),
    });
    const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
    try {
      await expandTurn(view.container, "held-link");
      const link = await screen.findByRole("link", { name: "External link text" });
      const card = viewport.observed().find((element) => element.contains(link));
      const pre = card?.querySelector("pre");
      const text = link.firstChild;
      const selection = document.getSelection();
      if (!card || !pre || !text || !selection)
        throw new Error("missing held content or selection");
      if (focus) {
        act(() => link.focus());
        expect(link).toHaveFocus();
      }
      selection.setBaseAndExtent(text, 0, text, 14);
      const selected = selection.toString();
      expect(selected).toHaveLength(14);
      pre.scrollLeft = 35;
      await act(async () => viewport.show(card));
      expect(link.isConnected).toBe(true);
      if (focus) expect(link).toHaveFocus();
      expect(selection.anchorNode === text).toBe(true);
      expect(selection.toString()).toBe(selected);
      expect(card.querySelector("pre") === pre).toBe(true);
      expect(pre.scrollLeft).toBe(35);
    } finally {
      view.unmount();
      stub.restore();
      viewport.restore();
    }
  }
);

test("a held Conversation card waits until near to read its GitHub snippet and pull request, then keeps its pull request read after it leaves the screen", async () => {
  const viewport = installIntersectionObserver();
  const blob = "https://github.com/acme/conversation/blob/main/file.ts#L1-L3";
  const pull = "https://github.com/acme/conversation/pull/42";
  const snippetRead = spyOn(api, "getGitHubSnippet").mockResolvedValue({
    metadata: { deadline: Date.now() + 60_000, repositoryId: "31" },
    snippet: {
      commit: "0123456789abcdef0123456789abcdef01234567",
      lines: ["const fromConversation = true;"],
      path: "file.ts",
    },
  });
  const pullRead = spyOn(api, "githubRest").mockResolvedValue(
    Response.json({ title: "Conversation pull request" })
  );
  const stub = stubLists({
    comments: movedThreads([
      thread(message("snippet", { body: blob, created_at: "2026-09-09T00:00:00Z" })),
      thread(message("pull", { body: pull, created_at: "2026-09-09T00:00:01Z" })),
      ...Array.from({ length: 21 }, (_, index) =>
        thread(message(`new-${index}`, { created_at: "2026-09-09T00:05:00Z" }))
      ),
    ]),
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    await expandTurn(view.container, "snippet");
    await expandTurn(view.container, "pull");
    const [snippet, pullCard] = await waitFor(() => {
      const snippet = view.container.querySelector('[data-turn="comment:snippet"]');
      const pullCard = view.container.querySelector('[data-turn="comment:pull"]');
      if (snippet === null || pullCard === null) throw new Error("Conversation cards are missing");
      expect(snippet.querySelector("a")).not.toBeNull();
      expect(pullCard.querySelector("a")).not.toBeNull();
      expect(viewport.observed()).toContain(snippet);
      expect(viewport.observed()).toContain(pullCard);
      return [snippet, pullCard] as const;
    });
    expect(snippetRead).not.toHaveBeenCalled();
    expect(pullRead).not.toHaveBeenCalled();
    await act(async () => {
      viewport.show(snippet);
      viewport.show(pullCard);
    });
    expect(await screen.findByText("const fromConversation = true;")).toBeTruthy();
    expect(await screen.findByText("Conversation pull request")).toBeTruthy();

    await act(async () => viewport.hide(pullCard));

    expect(screen.getByText("Conversation pull request")).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
    viewport.restore();
    snippetRead.mockRestore();
    pullRead.mockRestore();
  }
});

test("Conversation holds Reply while its composer sends", async () => {
  const user = userEvent.setup();
  const sent = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValueOnce(sent.promise);
  const stub = stubLists({ comments: movedThreads([thread(message("message-1"))]) });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const field = await screen.findByLabelText<HTMLTextAreaElement>("Comment");
    await user.clear(field);
    await user.click(field);
    await user.paste("Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(field.closest("fieldset")?.getAttribute("aria-disabled")).toBe("true")
    );
    const reply = screen.getByRole("button", { name: "Reply" });
    expect(reply).toHaveAttribute("aria-disabled", "true");
    expect(reply.tabIndex).toBe(-1);
    await user.click(reply);
    expect(screen.queryByRole("button", { name: "Cancel reply" })).not.toBeInTheDocument();

    sent.reject(new Error("the server is down"));
    await screen.findByText("Couldn't send — network error");
    expect(reply).not.toHaveAttribute("aria-disabled");
    expect(reply.tabIndex).toBe(0);
    expect(createComment.mock.calls[0]).toEqual([
      "CORE-1",
      { body: "Status please" },
      keyedAttempt,
    ]);
  } finally {
    view.unmount();
    createComment.mockRestore();
    stub.restore();
  }
});

function QuoteFromSpec(): ReactNode {
  const source = useRef<HTMLParagraphElement>(null);
  const quote = useDocumentQuoteReply(specArtifact, true, undefined, () => {});
  return (
    <>
      <p ref={source}>Change the audit order</p>
      <button
        onClick={() => {
          const dom = source.current;
          if (dom === null) throw new Error("The Spec is missing");
          const selection = dom.ownerDocument.createRange();
          selection.selectNodeContents(dom);
          quote({ dom } as unknown as Parameters<typeof quote>[0], selection);
        }}
        type="button"
      >
        Quote from Spec
      </button>
    </>
  );
}

function quoteViewerClient() {
  const client = newQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData<IssueReferenceSummary>(["issue-summary", "CORE-1"], {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Audit order",
  });
  return client;
}

test.each([
  { pending: false, situation: "with an unsent agent reply" },
  { pending: true, situation: "while sending an agent reply" },
])("a document quote posts an issue comment $situation", async ({ pending }) => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: movedThreads([thread(message("message-1", { body: "Agent message" }))]),
  });
  const client = quoteViewerClient();
  client.setQueryData(userStateQuery().queryKey, { "CORE-1": issueState() });
  const oldDraft = "Draft intended for the agent";
  const quote = "> Change the audit order\n>\n> [Source document](dispatch://CORE-1/spec)\n\n";
  const quotedDraft = pending ? quote + quote : quote;
  const oldSend = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockResolvedValue(comment("quoted"));
  if (pending) createComment.mockReturnValueOnce(oldSend.promise);
  const createAsk = spyOn(api, "createAsk");
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <KeymapProvider>
        <QueryClientProvider client={client}>
          <QuoteFromSpec />
          <ConversationTab
            issueArtifacts={NO_ARTIFACTS}
            isClosed={false}
            issueKey="CORE-1"
            state={{ "CORE-1": issueState() }}
            visible
          />
        </QueryClientProvider>
      </KeymapProvider>
    </MemoryRouter>
  );
  try {
    const reply = await screen.findByRole("button", { name: /^Reply$/ });
    const composer = () => within(dockedComposer());
    const field = () => composer().getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(reply);
    expect(composer().getByRole("button", { name: "Cancel reply" })).toBeInTheDocument();
    await user.clear(field());
    await user.paste(oldDraft);
    if (pending) {
      await user.click(composer().getByRole("button", { name: "Send" }));
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    }
    await user.click(screen.getByRole("button", { name: "Quote from Spec" }));
    if (pending) {
      await user.click(screen.getByRole("button", { name: "Quote from Spec" }));
      const whileSending = field().value;
      await act(async () => oldSend.resolve(comment("sent", { reply_to: "message-1" })));
      await waitFor(() => expect(field()).toHaveValue(quotedDraft), { timeout: 1_000 });
      expect(whileSending).toBe(oldDraft);
      expect(createComment.mock.calls).toEqual([
        ["CORE-1", { body: oldDraft, reply_to: "message-1" }, keyedAttempt],
      ]);
    } else {
      await waitFor(() => expect(field()).toHaveValue(quote), { timeout: 1_000 });
      expect(createComment).not.toHaveBeenCalled();
    }
    expect(composer().queryByRole("button", { name: "Cancel reply" })).not.toBeInTheDocument();
    expect(field()).toHaveFocus();
    await user.keyboard("What prompted this?");
    await user.click(composer().getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createComment.mock.calls.slice(pending ? 1 : 0)).toEqual([
        ["CORE-1", { body: `${quotedDraft}What prompted this?` }, keyedAttempt],
      ])
    );
    expect(createAsk).not.toHaveBeenCalled();
    if (!pending) {
      await user.click(reply);
      expect(composer().getByRole("button", { name: "Cancel reply" })).toBeInTheDocument();
      expect(field()).toHaveValue(oldDraft);
    }
  } finally {
    await act(async () => oldSend.resolve(comment("sent")));
    view.unmount();
    createAsk.mockRestore();
    createComment.mockRestore();
    stub.restore();
  }
});

test("a document quote posts an issue comment without replacing an outline question", async () => {
  const user = userEvent.setup();
  const stub = answerBoxReads({ asks: [], comments: [] });
  const createComment = spyOn(api, "createComment").mockResolvedValue(comment("quoted"));
  const createAsk = spyOn(api, "createAsk");
  const client = quoteViewerClient();
  const view = render(
    <MemoryRouter
      future={{ v7_relativeSplatPath: true, v7_startTransition: true }}
      initialEntries={["/issues/CORE-1/spec?issue_page=new"]}
    >
      <KeymapProvider>
        <QueryClientProvider client={client}>
          <NoTooltips>
            <OutlineWriterProvider issueKey="CORE-1" openAsks={[]}>
              <QuoteFromSpec />
              <IssueComposer
                documentOpen={false}
                isClosed={false}
                issueKey="CORE-1"
                tree={undefined}
                viewOn={false}
              />
            </OutlineWriterProvider>
          </NoTooltips>
        </QueryClientProvider>
      </KeymapProvider>
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.composer_question }));
    const question = screen.getByRole("textbox", { name: CONTROL_LABELS.composer_question });
    await user.type(question, "Which order should we use?");
    await user.click(screen.getByRole("button", { name: "Quote from Spec" }));
    const field = await screen.findByRole(
      "textbox",
      { name: CONTROL_LABELS.composer_comment },
      { timeout: 1_000 }
    );
    const quote = "> Change the audit order\n>\n> [Source document](dispatch://CORE-1/spec)\n\n";
    await waitFor(() => expect(field).toHaveValue(quote), { timeout: 1_000 });
    expect(field).toHaveFocus();
    await user.keyboard("What prompted this?");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send }));
    await waitFor(() =>
      expect(createComment.mock.calls).toEqual([
        ["CORE-1", { body: `${quote}What prompted this?` }, keyedAttempt],
      ])
    );
    expect(createAsk).not.toHaveBeenCalled();
    const restored = await screen.findByRole("textbox", { name: CONTROL_LABELS.composer_question });
    expect(restored).toHaveValue("Which order should we use?");
  } finally {
    view.unmount();
    createAsk.mockRestore();
    createComment.mockRestore();
    stub.restore();
  }
});

test("a message reply that names a passage quotes it, and says so once the passage is removed", async () => {
  const user = userEvent.setup();
  const passage = {
    block_id: "b2",
    node: "comment/message-1#b2",
    ref: "dispatch://CORE-1/comment/message-1#b-b2",
    removed: false,
    text: "Beta.",
  };
  const reply = (id: string, overrides: Partial<Message>) =>
    message(id, { created_at: "2026-09-09T00:01:00Z", in_reply_to: "message-1", ...overrides });
  const stub = stubLists({
    comments: movedThreads([
      thread(message("message-1", { body: "Alpha.\n\nBeta." }), [
        reply("message-2", { body: "Agreed.", reply_block: passage }),
        reply("message-3", { body: "Still?", reply_block: { ...passage, removed: true } }),
        reply("message-4", { body: "All of it.", reply_block: null }),
      ]),
    ]),
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    const item = async (words: string) =>
      (await screen.findByText(words)).closest("[data-reply]") as HTMLElement;
    const agreed = await item("Agreed.");
    await waitFor(() =>
      expect(agreed.textContent).toContain("Replying to alice's passage — Beta.")
    );
    const still = await item("Still?");
    expect(still.textContent).toContain("Replying to alice's passage — This passage was removed.");
    expect(still.textContent).not.toContain("Beta.");
    expect((await item("All of it.")).textContent).not.toContain("Replying to");
  } finally {
    view.unmount();
    stub.restore();
  }
});

// If this test fails because it is brittle, delete it.
test("each refused pin is retried on its own, over the state Dispatch holds", async () => {
  const user = userEvent.setup();
  const originalGetMyState = api.getMyState;
  const originalPutIssueState = api.putIssueState;
  const stub = stubLists({
    comments: movedThreads([
      thread(message("message-1", { created_at: "2026-09-09T00:00:00Z" })),
      thread(message("message-2", { created_at: "2026-09-09T00:05:00Z" })),
    ]),
  });
  const queryClient = newQueryClient();
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  let saved: string[] = [];
  let failures = 2;
  let unmount: (() => void) | undefined;

  try {
    api.getMyState = async () => ({ "CORE-1": issueState(saved) });
    api.putIssueState = async (_issueKey, input) => {
      if (failures > 0) {
        failures -= 1;
        throw new ApiError(409, { code: "PIN_REFUSED", error: "refused" });
      }
      saved = input.dismissed ?? [];
      return issueState(saved);
    };

    unmount = render(tab({ "CORE-1": issueState() }, true, queryClient)).unmount;
    await screen.findByText("Body of message-2");
    const pins = screen.getAllByRole("button", { name: "Pin" });
    expect(pins).toHaveLength(2);
    for (const button of pins) {
      await user.click(button);
    }

    const writes = writesOf(queryClient);
    await waitFor(() =>
      expect(writes.rows().map((write) => write.status)).toEqual(["refused", "refused"])
    );
    expect(
      screen
        .getAllByRole("button", { name: /Pin|Unpin/ })
        .every((button) => !button.hasAttribute("disabled"))
    ).toBe(true);
    for (const write of writes.rows()) act(() => writes.retry(write.id));
    await waitFor(() => expect(writes.rows()).toEqual([]));
    expect([...saved].sort()).toEqual([
      "pinned_items:comment:message-1",
      "pinned_items:comment:message-2",
    ]);
  } finally {
    unmount?.();
    api.getMyState = originalGetMyState;
    api.putIssueState = originalPutIssueState;
    stub.restore();
  }
});

function bylineAuthor(turn: Element | null): HTMLElement {
  const found = [...(turn?.querySelectorAll<HTMLElement>("[data-agent-name]") ?? [])].find(
    (name) =>
      name.closest("form") === null && name.closest('[aria-label="Mention deliveries"]') === null
  );
  if (found === undefined) throw new Error("the card's byline names no author");
  return found;
}
test("agent authors render the registry title and fall back to a short id", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    agents: [agent("0123456789abcdef", "Planner")],
    comments: movedThreads([
      thread(
        message("message-1", {
          author: { id: "0123456789abcdef", kind: "session" },
          created_at: "2026-09-09T00:00:00Z",
        })
      ),
      thread(
        message("message-2", {
          author: { id: "fedcba9876543210", kind: "session" },
          created_at: "2026-09-09T00:05:00Z",
        })
      ),
    ]),
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const turns = await screen.findByRole("list", { name: "Conversation turns" });
    for (const expand of await within(turns).findAllByRole("button", { name: "Expand thread" })) {
      await user.click(expand);
    }
    const turn = (id: string) => view.container.querySelector(`[data-turn="comment:${id}"]`);
    await waitFor(() => expect(bylineAuthor(turn("message-1")).textContent).toBe("Planner"));
    expect(within(bylineAuthor(turn("message-1"))).getByRole("link")).toHaveAttribute(
      "href",
      "/agents/0123456789abcdef/live"
    );
    expect(bylineAuthor(turn("message-2")).textContent).toBe("session:fedcba98…");
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a comment from Dispatch's system actor shows its author", async () => {
  const user = userEvent.setup();
  const body =
    "Dispatch moved this issue from `todo` to `done`, because alice's status change of its parent passed `include_children`.";
  const stub = stubLists({
    comments: [
      comment("comment-1", { author: { id: "parent-status-rule", kind: "system" }, body }),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const turns = await screen.findByRole("list", { name: "Conversation turns" });
    const turn = (await within(turns).findByText(/Dispatch moved this issue/)).closest<HTMLElement>(
      "[data-turn]"
    );
    if (turn === null) throw new Error("the comment is drawn in no turn");
    await user.click(within(turn).getByRole("button", { name: "Expand thread" }));
    expect(await within(turn).findByText(/^parent-status-rule ·/)).toBeInTheDocument();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("offers a message's mention Retry and Reply on a closed issue", async () => {
  const stub = stubLists({
    comments: movedThreads([
      thread(
        message("message-1", {
          deliveries: [attempt({ error: `${NO_LIVE_SESSION} s1`, state: "failed" })],
          target: "session:s1",
        })
      ),
    ]),
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient, true));

  try {
    await screen.findByText(new RegExp(`failed · ${NO_LIVE_SESSION} s1`));
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    const turns = screen.getByRole("list", { name: "Conversation turns" });
    expect(within(turns).getByRole("button", { name: "Reply" })).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a message to a role names the role on its card, and one to a session does not", async () => {
  const unsent = attempt({
    error: "not sent",
    session_id: "",
    state: "failed",
    stopped_at: "2026-12-28T10:02:42Z",
  });
  const stub = stubLists({
    comments: movedThreads([
      thread(message("message-1", { deliveries: [unsent], target: "role:reviewer" })),
      thread(message("message-2", { deliveries: [unsent], target: "session:s1" })),
    ]),
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const card = async (id: string) =>
      (await screen.findByText(`Body of ${id}`)).closest("[data-turn]")?.textContent;
    expect(await card("message-1")).toContain("role:reviewer");
    expect(await card("message-2")).not.toContain("role:");
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a message's attempt its session answered with an error offers Retry and a mode change", async () => {
  const stub = stubLists({
    comments: movedThreads([
      thread(
        message("message-1", {
          deliveries: [
            attempt({ envelope_id: "envelope-1", error: "side turn failed", state: "failed" }),
          ],
          target: "session:s1",
        })
      ),
    ]),
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText(
      wholeText(
        `session:s1… · failed · side turn failed. The session answered with an error. ${retryGuidance}`
      )
    );
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Use Send instead" })).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

// If this test fails because it is brittle, delete it.
test("a mention its session answered with an error offers Retry, as one that reached nobody does", async () => {
  const mentioned = (id: string, session: string, deliveries: CommentDelivery[]): Comment =>
    comment(id, {
      body: `@${session} take a look`,
      deliveries,
      mentions: [{ delivery: "btw", session_id: session, target: `session:${session}` }],
    });
  const stub = stubLists({
    comments: [
      mentioned("comment-1", "worker", [
        mentionAttempt({
          comment_id: "comment-1",
          envelope_id: "envelope-1",
          error: "worker failed",
          session_id: "worker",
          target: "session:worker",
        }),
      ]),
      mentioned("comment-2", "reviewer", [
        mentionAttempt({
          comment_id: "comment-2",
          error: "reviewer failed",
          session_id: "reviewer",
          target: "session:reviewer",
        }),
      ]),
      mentioned("comment-3", "writer", [
        mentionAttempt({
          comment_id: "comment-3",
          duplicate: true,
          error: null,
          session_id: "writer",
          state: "sent",
          target: "session:writer",
        }),
      ]),
    ],
  });
  const queryClient = newQueryClient();
  let view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText(
      wholeText(
        `session:worker… · failed · worker failed. The session answered with an error. ${retryGuidance}`
      )
    );
    expect(document.querySelector('[data-agent-name="worker"] a')?.getAttribute("href")).toBe(
      "/agents/worker/live"
    );
    screen.getByText(wholeText(`session:reviewer… · failed · reviewer failed. ${retryGuidance}`));
    screen.getByText(new RegExp(duplicateText));
    expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(2);
    view.unmount();

    view = render(tab({ "CORE-1": issueState() }, true, queryClient, true));
    await screen.findByText(
      wholeText(
        `session:worker… · failed · worker failed. The session answered with an error. ${retryGuidance}`
      )
    );
    screen.getByText(wholeText(`session:reviewer… · failed · reviewer failed. ${retryGuidance}`));
    expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(2);
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a failed mention says why, when Dispatch first tried it and when it stopped", async () => {
  const times = { first_tried_at: "2026-12-27T10:02:30Z", stopped_at: "2026-12-28T10:02:42Z" };
  const failed = (session: string, over: Partial<CommentDelivery>): CommentDelivery =>
    mentionAttempt({
      created_at: recentAttemptAt,
      error: `${session} failed`,
      session_id: session,
      target: `session:${session}`,
      ...over,
    });
  const sessions = ["tried", "untried", "earlier", "retried", "deleted"];
  const stub = stubLists({
    comments: [
      comment("comment-1", {
        body: "@tried and the others, take a look",
        deliveries: [
          failed("tried", times),
          failed("untried", { stopped_at: times.stopped_at }),
          failed("earlier", {}),
          failed("retried", {}),
          failed("retried", { attempt: 2, error: null, state: "sent" }),
          failed("deleted", {
            ...times,
            created_at: "2026-12-20T10:01:00Z",
            error: DELETED_POST_DELIVERY_ERROR,
          }),
        ],
        mentions: sessions.map((session) => ({
          delivery: "steer",
          session_id: session,
          target: `session:${session}`,
        })),
      }),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  const buttons = "RetryUse Aside insteadUse BTW instead";
  try {
    const list = await screen.findByRole("list", { name: "Mention deliveries" });
    expect(
      within(list)
        .getAllByRole("listitem")
        .map((row) => row.textContent)
    ).toEqual([
      `session:tried… · failed · tried failed. First tried at ${momentOnPage(times.first_tried_at)}. Dispatch gave up after 24 hours, at ${momentOnPage(times.stopped_at)}. ${retryGuidance}${buttons}`,
      `session:untried… · failed · untried failed. Dispatch never tried to send it, and gave up at ${momentOnPage(times.stopped_at)}.${buttons}`,
      `session:earlier… · failed · earlier failed. ${retryGuidance}${buttons}`,
      "session:retried… · failed · retried failed",
      "session:retried… · sentSend againSend again as AsideSend again as BTW",
      `session:deleted… · Ended by the post's delete${buttons}`,
    ]);
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a mention's delivery line links its session only once the delivery found it, the agent list holds it or Dispatch has a record of it", async () => {
  const sent = (session: string, over: Partial<CommentDelivery>): CommentDelivery =>
    mentionAttempt({ session_id: null, target: `session:${session}`, ...over });
  const stub = stubLists({
    agents: [agent("listed", "Listed")],
    comments: [
      comment("comment-1", {
        body: "Over to you all",
        deliveries: [
          sent("waiting", { state: "pending" }),
          sent("nobody", { error: "no live session nobody" }),
          sent("recorded", { error: "no live session recorded" }),
          sent("listed", { state: "pending" }),
          sent("found", { session_id: "found", state: "queued" }),
        ],
      }),
    ],
  });
  const known = stubKnownSessions(async (sessions) =>
    sessions
      .filter((session) => session === "recorded")
      .map((session) => ({ session_id: session, title: null }))
  );
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const list = await screen.findByRole("list", { name: "Mention deliveries" });
    const names = () =>
      within(list)
        .getAllByRole("listitem")
        .map((row) => {
          const name = row.querySelector<HTMLElement>("[data-agent-name]");
          const link = name?.querySelector("a")?.getAttribute("href");
          return [name?.textContent, name?.querySelector('[role="img"]') !== null, link];
        });
    await waitFor(() =>
      expect(names()).toEqual([
        ["session:waiting…", true, undefined],
        ["session:nobody…", true, undefined],
        ["session:recorded…", true, "/agents/recorded/live"],
        ["Listed", true, "/agents/listed/live"],
        ["session:found…", true, "/agents/found/live"],
      ])
    );
  } finally {
    view.unmount();
    stub.restore();
    known.mockRestore();
  }
});

test("a delivery line links a session Dispatch has a record of while the agent list cannot be read", async () => {
  const stub = stubLists({
    comments: [
      comment("comment-1", {
        deliveries: ["nobody", "recorded"].map((session) =>
          mentionAttempt({ session_id: null, state: "pending", target: `session:${session}` })
        ),
      }),
    ],
  });
  answerRegistry(new Error("the listener is down"));
  const known = stubKnownSessions(async (sessions) =>
    sessions
      .filter((session) => session === "recorded")
      .map((session) => ({ session_id: session, title: null }))
  );
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const list = await screen.findByRole("list", { name: "Mention deliveries" });
    await waitFor(() =>
      expect(
        within(list)
          .getAllByRole("link")
          .map((link) => link.getAttribute("href"))
      ).toEqual(["/agents/recorded/live"])
    );
  } finally {
    view.unmount();
    stub.restore();
    known.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("an attempt a post's delete ended offers no Retry or mode change, and a standing post's still does", async () => {
  const deletion = { deleted_at: "2026-09-20T00:05:00Z", deleted_by: alice };
  const stub = stubLists({
    comments: [
      comment("comment-1", {
        ...deletion,
        body: "",
        deliveries: [
          mentionAttempt({
            comment_id: "comment-1",
            error: DELETED_POST_DELIVERY_ERROR,
            session_id: "worker",
            target: "session:worker",
          }),
        ],
        mentions: [{ delivery: "btw", session_id: "worker", target: "session:worker" }],
      }),
      comment("comment-2", {
        body: "@reviewer take a look",
        deliveries: [
          mentionAttempt({
            comment_id: "comment-2",
            error: "reviewer failed",
            session_id: "reviewer",
            target: "session:reviewer",
          }),
        ],
        mentions: [{ delivery: "btw", session_id: "reviewer", target: "session:reviewer" }],
      }),
      ...movedThreads([
        thread(
          message("message-1", {
            ...deletion,
            body: "",
            deliveries: [attempt({ error: DELETED_POST_DELIVERY_ERROR, state: "failed" })],
            target: "session:s1",
          })
        ),
      ]),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText(wholeText("session:worker… · Ended by the post's delete"));
    expect(
      screen.queryByText(wholeText(`session:worker… · failed · ${DELETED_POST_DELIVERY_ERROR}`))
    ).toBeNull();
    screen.getByText(wholeText(`session:reviewer… · failed · reviewer failed. ${retryGuidance}`));
    const card = (
      await screen.findByText(wholeText("session:s1… · Ended by the post's delete"))
    ).closest("[data-turn]") as HTMLElement;
    expect(within(card).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(within(card).queryByRole("button", { name: /instead/ })).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a mention a hidden session received reads as sent to the role it was addressed to, with no session link", async () => {
  const stub = stubLists({
    comments: [
      comment("comment-1", {
        body: "@reviewer take a look",
        deliveries: [
          mentionAttempt({
            envelope_id: null,
            error: null,
            session_id: null,
            state: "sent",
            target: "role:reviewer",
          }),
        ],
        mentions: [{ delivery: "steer", session_id: null, target: "role:reviewer" }],
      }),
      comment("comment-2", {
        body: "@reviewer did it fail?",
        deliveries: [
          mentionAttempt({
            comment_id: "comment-2",
            error: "the delivery failed",
            session_id: null,
            target: "role:reviewer",
          }),
        ],
        mentions: [{ delivery: "steer", session_id: null, target: "role:reviewer" }],
      }),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    const lists = await screen.findAllByRole("list", { name: "Mention deliveries" });
    expect(lists).toHaveLength(2);
    expect(screen.getByText(wholeText("role:reviewer · sent"))).toBeInTheDocument();
    expect(
      screen.getByText(wholeText(`role:reviewer · failed · the delivery failed. ${retryGuidance}`))
    ).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
    for (const list of lists) expect(within(list).queryByRole("link")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a targeted message asked by a session names that session as the asker", async () => {
  const user = userEvent.setup();
  const asker = { id: "s2", kind: "session", origin: { session_title: "reviewer" } } as const;
  const stub = stubLists({
    agents: [agent("s1", "planner")],
    comments: movedThreads([
      thread(
        message("message-2", {
          author: asker,
          body: "Is the build green?",
          deliveries: [attempt({ message_id: "message-2" })],
          target: "session:s1",
        })
      ),
    ]),
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    const [recipient] = await screen.findAllByRole("link", { name: "planner" });
    expect(recipient?.getAttribute("href")).toBe("/agents/s1/live");
    expect(recipient?.closest("li")?.textContent?.startsWith("planner · sent")).toBe(true);
    const asked = bylineAuthor(view.container.querySelector('[data-turn="comment:message-2"]'));
    expect(within(asked).getByRole("link", { name: "reviewer" })).toHaveAttribute(
      "href",
      "/agents/s2/live"
    );
    expect(screen.queryByText("alice")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("renders the message composer on an open issue and a closed one alike", async () => {
  const stub = stubLists({ comments: movedThreads([thread(message("message-1"))]) });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByRole("form", { name: "Comment composer" });
    view.rerender(tab({ "CORE-1": issueState() }, true, queryClient, true));
    expect(screen.getByRole("form", { name: "Comment composer" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("renders an anchored comment with the owner controls in Conversation", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: [
      comment("comment-1", {
        anchor: {
          artifact_id: "artifact-secondary",
          block_id: null,
          mark_id: "mark-1",
          orphaned: true,
          quote: "Anchored source",
          version: 1,
        },
        body: "Please revise this.",
      }),
    ],
  });
  const queryClient = newQueryClient();
  queryClient.setQueryData(["whoami"], { login: "alice" });
  const view = render(
    tab(
      { "CORE-1": issueState() },
      true,
      queryClient,
      false,
      new Map([["artifact-secondary", secondaryDocument]])
    )
  );

  try {
    await screen.findByText("Please revise this.");
    const card = screen.getByTestId("margin-comment-comment-1");
    expect(card).toHaveTextContent("Anchored source");
    await user.click(screen.getByRole("button", { name: "Expand thread" }));
    expect(screen.getByRole("button", { name: "Edit" })).toBeTruthy();
    expect(
      screen.getAllByRole("button", {
        name: "Copy reference dispatch://CORE-1/comment/comment-1",
      })
    ).toHaveLength(1);
    expect(screen.getByRole("link", { name: "Open in document" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/artifacts/supporting-document?comment=comment-1"
    );
    expect(screen.getByRole("link", { name: "View original text" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/artifacts/supporting-document?v=1&comment=comment-1"
    );
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("View original text keeps a comment id that holds an ampersand or a number sign whole", async () => {
  const user = userEvent.setup();
  const id = "a&b#c?d e";
  const stub = stubLists({
    comments: [
      comment(id, {
        anchor: {
          artifact_id: "artifact-secondary",
          block_id: null,
          mark_id: "mark-1",
          orphaned: true,
          quote: "Anchored source",
          version: 1,
        },
        body: "Please revise this.",
      }),
    ],
  });
  const view = render(
    tab(
      { "CORE-1": issueState() },
      true,
      newQueryClient(),
      false,
      new Map([["artifact-secondary", secondaryDocument]])
    )
  );

  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    const link = await screen.findByRole<HTMLAnchorElement>("link", { name: "View original text" });
    const { searchParams } = new URL(link.href);
    expect(searchParams.get("v")).toBe("1");
    expect(searchParams.get("comment")).toBe(id);
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a comment on the primary document links to the Spec route, not its artifact route", async () => {
  const stub = stubLists({
    comments: [
      comment("comment-1", {
        anchor: {
          artifact_id: "artifact-primary",
          block_id: null,
          mark_id: "mark-1",
          orphaned: false,
          quote: "Anchored source",
          version: 1,
        },
        body: "Please revise this.",
      }),
    ],
  });
  const queryClient = newQueryClient();
  queryClient.setQueryData(["whoami"], { login: "alice" });
  const view = render(
    tab(
      { "CORE-1": issueState() },
      true,
      queryClient,
      false,
      new Map([["artifact-primary", primaryDocument]])
    )
  );

  try {
    await screen.findByText("Please revise this.");
    expect(screen.getByRole("link", { name: "Open in document" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/spec?comment=comment-1"
    );
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("the filter opens on All, and Open and Closed partition the list", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    asks: [
      askRow({
        answer: { at: "2026-09-10T10:00:00Z", selected: ["Ship"], text: null, user: "bob" },
        state: "answered",
      }),
    ],
    comments: [comment("comment-1", { body: "An open thread" })],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText("An open thread");
    expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
    expect(await screen.findByText("Ship it?")).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "Open" }));
    expect(screen.queryByText("Ship it?")).not.toBeInTheDocument();
    expect(screen.getByText("An open thread")).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "Closed" }));
    expect(screen.getByText("Ship it?")).toBeTruthy();
    expect(screen.queryByText("An open thread")).not.toBeInTheDocument();

    view.unmount();
    const revisit = render(tab({ "CORE-1": issueState() }, true, queryClient));
    try {
      await screen.findByText("An open thread");
      expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
      expect(await screen.findByText("Ship it?")).toBeTruthy();
    } finally {
      revisit.unmount();
    }
  } finally {
    stub.restore();
  }
});

test("a retracted ask is listed, and landing on one resets a filter that hides it", async () => {
  const user = userEvent.setup();
  const retracted = askRow({
    id: "ask-retracted",
    resolution: {
      actor: { id: "s1", kind: "session" },
      at: "2026-09-10T09:10:00Z",
      kind: "retracted",
      reason: "Duplicate of the spec's own decision.",
    },
    state: "resolved",
  });
  const stub = stubLists({
    asks: [retracted],
    comments: [comment("comment-1", { body: "An open thread" })],
  });
  const queryClient = newQueryClient();
  const scrollIntoView = stubScrollIntoView();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText("Ship it?");
    await user.click(screen.getByRole("button", { name: "Open" }));
    expect(screen.queryByText("Ship it?")).not.toBeInTheDocument();

    view.rerender(
      tab({ "CORE-1": issueState() }, true, queryClient, false, new Map(), "ask-retracted")
    );
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true")
    );
    const card = view.container.querySelector('[data-turn="ask:ask-retracted"]');
    expect(card?.getAttribute("aria-current")).toBe("true");
  } finally {
    view.unmount();
    scrollIntoView.mockRestore();
    stub.restore();
  }
});

function handoffRecord(id: string, version: number, body: string, created_at: string): Handoff {
  return {
    author: { id: "fedcba9876543210", kind: "session", origin: { session_title: "Implementer" } },
    body,
    created_at,
    id,
    issue_key: "CORE-1",
    phase: "implement",
    version,
  };
}

test("showing a hidden Conversation again takes out the handoff that its new list lacks, and reads only the nearby ask thread", async () => {
  const viewport = installIntersectionObserver();
  const near = askRow({ id: "near", question: "Nearby question?" });
  const far = askRow({ id: "far", question: "Faraway question?" });
  const handoff = handoffRecord("restricted", 1, "{}", "2026-09-10T09:00:00Z");
  const stub = stubLists({ asks: [near, far], handoffs: [handoff] });
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) => {
    const ask = id === near.id ? near : far;
    return { ask, ...ask.thread };
  });
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": issueState() });
  const client = newQueryClient();
  setPageHidden(true);
  const view = render(tab({ "CORE-1": issueState() }, true, client));
  try {
    const handoffName = "implement handoff, version 1";
    await screen.findByText(handoffName);
    await screen.findByText(far.question);
    expect(getAsk).not.toHaveBeenCalled();

    stub.lists.handoffs = [];
    await act(async () => {
      refreshQueries(client, lostConnectionReads);
      refreshQueries(client);
    });
    expect(screen.getByText(handoffName)).toBeInTheDocument();
    expect(screen.getByText(near.question)).toBeInTheDocument();
    expect(screen.getByText(far.question)).toBeInTheDocument();
    expect(getAsk).not.toHaveBeenCalled();

    setPageHidden(false);
    await waitFor(() => expect(client.getQueryData<Handoff[]>(["handoffs", "CORE-1"])).toEqual([]));
    expect(getAsk).not.toHaveBeenCalled();
    const nearCard = screen.getByText(near.question).closest("article");
    const farCard = screen.getByText(far.question).closest("article");
    if (nearCard === null || farCard === null) throw new Error("expected both question cards");
    act(() => {
      viewport.show(nearCard);
      viewport.hide(farCard);
    });
    await waitFor(() => expect(getAsk).toHaveBeenCalled());
    await afterFrameAndTasks();
    expect(getAsk.mock.calls.map(([id]) => id)).toEqual(["near"]);
    expect(screen.queryByText(handoffName)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    client.clear();
    setPageHidden(false);
    getMyState.mockRestore();
    getAsk.mockRestore();
    stub.restore();
    viewport.restore();
  }
});

test("a reopened Conversation draws its comments while a forgotten handoff list is read", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: [comment("open-thread", { body: "A comment still readable" })],
    handoffs: [handoffRecord("restricted", 1, "{}", "2026-09-10T09:00:00Z")],
  });
  const listHandoffs = api.listHandoffs as Mock<typeof api.listHandoffs>;
  listHandoffs.mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
  const handoffsKey = ["handoffs", "CORE-1"];
  const client = newQueryClient();
  const conversation = tab({ "CORE-1": issueState() }, true, client);
  const view = render(conversation);
  const replacement = Promise.withResolvers<Handoff[]>();
  try {
    await user.click(await screen.findByRole("button", { name: "Retry loading the handoffs" }));
    await screen.findByText("implement handoff, version 1");
    view.unmount();
    act(() => {
      forgetUndrawnReads(client, lostConnectionReads);
      refreshQueries(client, lostConnectionReads);
    });
    expect(client.getQueryData(handoffsKey)).toBeUndefined();
    expect(client.getQueryState(handoffsKey)?.errorUpdateCount).toBe(0);

    listHandoffs.mockReturnValue(replacement.promise);
    const reopened = render(conversation);
    try {
      expect(listHandoffs).toHaveBeenCalledTimes(3);
      expect(screen.queryByText("implement handoff, version 1")).not.toBeInTheDocument();
      expect(screen.queryByText("A comment still readable")).toBeInTheDocument();
    } finally {
      reopened.unmount();
    }
  } finally {
    view.unmount();
    client.clear();
    replacement.resolve([]);
    stub.restore();
  }
});

test("a Conversation with only a handoff keeps it until its new list says that there is none", async () => {
  const stub = stubLists({
    handoffs: [handoffRecord("restricted", 1, "{}", "2026-09-10T09:00:00Z")],
  });
  const client = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, client));
  try {
    const handoffName = "implement handoff, version 1";
    await screen.findByText(handoffName);
    setPageHidden(true);
    act(() => refreshQueries(client, lostConnectionReads));
    await afterFrameAndTasks();
    expect(screen.getByText(handoffName)).toBeInTheDocument();
    expect(screen.queryByText("No conversations yet.")).not.toBeInTheDocument();
    stub.lists.handoffs = [];
    setPageHidden(false);
    expect(await screen.findByText("No conversations yet.")).toBeInTheDocument();
  } finally {
    view.unmount();
    client.clear();
    setPageHidden(false);
    stub.restore();
  }
});

test("each handoff version is a card naming its phase, version and author, and expanding one reads its fields", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    handoffs: [
      handoffRecord(
        "handoff-2",
        2,
        JSON.stringify({
          schemaVersion: 1,
          summary: "Second pass",
          files: ["a.ts"],
          proof: ["bun test passed", { command: "bun run typecheck", exit: 0 }],
        }),
        "2026-09-10T09:05:00Z"
      ),
      handoffRecord("handoff-1", 1, '{"summary":"First pass"}', "2026-09-10T09:00:00Z"),
    ],
  });
  const getHandoff = api.getHandoff as Mock<typeof api.getHandoff>;
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const turns = await screen.findByRole("list", { name: "Conversation turns" });
    await within(turns).findByText("implement handoff, version 2");
    expect(within(turns).getByText("implement handoff, version 1")).toBeTruthy();
    expect(within(turns).getAllByText("Implementer")).toHaveLength(2);
    expect(getHandoff).not.toHaveBeenCalled();

    const card = view.container.querySelector<HTMLElement>('[data-turn="handoff:handoff-2"]');
    if (card === null) throw new Error("expected the version 2 card");
    const toggle = within(card).getByRole("button", { name: "Show fields" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await user.click(toggle);

    await within(card).findByText("Second pass");
    expect(getHandoff.mock.calls).toEqual([["handoff-2"]]);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    const fields = document.getElementById(toggle.getAttribute("aria-controls") ?? "");
    expect(fields?.tagName).toBe("DL");
    const rows = [...card.querySelectorAll("[data-handoff-field]")].map((row) => [
      row.querySelector("dt")?.textContent,
      row.querySelector("dd")?.textContent,
    ]);
    expect(rows).toEqual([
      ["schemaVersion", "1"],
      ["summary", "Second pass"],
      ["files", '[\n  "a.ts"\n]'],
      ["proof 1", "bun test passed"],
      ["proof 2", '{\n  "command": "bun run typecheck",\n  "exit": 0\n}'],
    ]);
    expect(card.querySelectorAll('[data-handoff-field="proof"]')).toHaveLength(2);
    expect(card.querySelector('[data-handoff-field="files"] pre')).not.toBeNull();
    expect(card.querySelector('[data-handoff-field="summary"] pre')).toBeNull();

    await user.click(within(card).getByRole("button", { name: "Hide fields" }));
    expect(within(card).queryByText("Second pass")).not.toBeInTheDocument();
    expect(within(card).getByRole("button", { name: "Show fields" })).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a handoff card opened after an incomplete replay or a change of access shows the fields read again, not the ones read before", async () => {
  const user = userEvent.setup();
  const record = handoffRecord("handoff-1", 1, '{"summary":"Read before"}', "2026-09-10T09:00:00Z");
  const stub = stubLists({ handoffs: [record] });
  const client = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, client));
  try {
    await user.click(await screen.findByRole("button", { name: "Show fields" }));
    await screen.findByText("Read before");

    await user.click(screen.getByRole("button", { name: "Hide fields" }));

    stub.lists.handoffs = [{ ...record, body: '{"summary":"Read again"}' }];
    act(() => {
      forgetUndrawnReads(client, lostConnectionReads);
      refreshQueries(client, lostConnectionReads);
    });
    await user.click(screen.getByRole("button", { name: "Show fields" }));
    expect(screen.queryByText("Read before")).not.toBeInTheDocument();
    expect(await screen.findByText("Read again")).toBeInTheDocument();
    expect(screen.queryByText("Read before")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    client.clear();
    stub.restore();
  }
});

test("a handoff body that is not a JSON object is drawn whole by the renderer", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    handoffs: [handoffRecord("handoff-1", 1, "not { json", "2026-09-10T09:00:00Z")],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await user.click(await screen.findByRole("button", { name: "Show fields" }));
    const raw = await screen.findByText("not { json");
    expect(raw.closest("[data-handoff-raw]")).not.toBeNull();
    expect(view.container.querySelector("[data-handoff-field]")).toBeNull();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a handoff's words are drawn from the trees the server sends, its JSON as JSON", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const record = {
    ...handoffRecord(
      "handoff-1",
      1,
      JSON.stringify({ files: ["a.ts"], proof: ["CI is green"], summary: "Second pass" }),
      "2026-09-10T09:00:00Z"
    ),
    field_trees: {
      "/proof/0": displayTree("CI is *green*") as DisplayTree,
      "/summary": displayTree("**Second** pass") as DisplayTree,
    },
  };
  const stub = stubLists({ handoffs: [record] });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await user.click(await screen.findByRole("button", { name: "Show fields" }));
    const summary = await waitFor(() => {
      const found = view.container.querySelector('[data-handoff-field="summary"] strong');
      if (found === null) throw new Error("the summary is not drawn from its tree yet");
      return found;
    });
    expect(summary.textContent).toBe("Second");
    expect(view.container.querySelector('[data-handoff-field="proof"] em')?.textContent).toBe(
      "green"
    );
    expect(view.container.querySelector('[data-handoff-field="files"] pre')?.textContent).toBe(
      '[\n  "a.ts"\n]'
    );
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a handoff's JSON field is a region named for what it holds while its text runs past its box", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    handoffs: [
      handoffRecord(
        "handoff-1",
        1,
        JSON.stringify({ files: ["a.ts"], summary: "Second pass" }),
        "2026-09-10T09:00:00Z"
      ),
    ],
  });
  const sheet = document.createElement("style");
  sheet.textContent = ".overflow-auto{overflow-x:auto;overflow-y:auto}";
  document.head.append(sheet);
  const restore = overflowing("[data-handoff-field] pre");
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    await user.click(await screen.findByRole("button", { name: "Show fields" }));
    await screen.findByText("Second pass");
    await act(async () => {});
    const field = view.container.querySelector('[data-handoff-field="files"] pre');
    expect(field).not.toBeNull();
    expect(screen.getByRole("region", { name: CONTROL_LABELS.handoff_data_text })).toBe(
      field as HTMLElement
    );
  } finally {
    view.unmount();
    restore();
    sheet.remove();
    stub.restore();
  }
});

test("a handoff field named like a proof entry and the entry draw their own trees", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const record = {
    ...handoffRecord(
      "handoff-1",
      1,
      JSON.stringify({ "proof.0": "x one", proof: ["y two"] }),
      "2026-09-10T09:00:00Z"
    ),
    field_trees: {
      "/proof.0": displayTree("**x** one") as DisplayTree,
      "/proof/0": displayTree("*y* two") as DisplayTree,
    },
  };
  const stub = stubLists({ handoffs: [record] });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await user.click(await screen.findByRole("button", { name: "Show fields" }));
    const field = await waitFor(() => {
      const found = view.container.querySelector('[data-handoff-field="proof.0"] strong');
      if (found === null) throw new Error("the field is not drawn from its tree yet");
      return found;
    });
    expect(field.textContent).toBe("x");
    expect(view.container.querySelector('[data-handoff-field="proof.0"] em')).toBeNull();
    const entry = view.container.querySelector('[data-handoff-field="proof"] em');
    expect(entry?.textContent).toBe("y");
    expect(view.container.querySelector('[data-handoff-field="proof"] strong')).toBeNull();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a handoff field named after an inherited member reads no member as its tree", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const record = {
    ...handoffRecord(
      "handoff-1",
      1,
      JSON.stringify({ constructor: "**bold** words", toString: "" }),
      "2026-09-10T09:00:00Z"
    ),
    field_trees: {},
  };
  const stub = stubLists({ handoffs: [record] });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await user.click(await screen.findByRole("button", { name: "Show fields" }));
    const words = await waitFor(() => {
      const found = view.container.querySelector('[data-handoff-field="constructor"] strong');
      if (found === null) throw new Error("the field is not drawn from its words yet");
      return found;
    });
    expect(words.textContent).toBe("bold");
    expect(view.container.querySelector('[data-handoff-field="toString"] dd')?.textContent).toBe(
      ""
    );
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a handoff is Closed, and landing on one resets a filter that hides it", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: [comment("comment-1", { body: "An open thread" })],
    handoffs: [handoffRecord("handoff-1", 1, "{}", "2026-09-10T09:00:00Z")],
  });
  const queryClient = newQueryClient();
  const scrollIntoView = stubScrollIntoView();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText("implement handoff, version 1");
    await user.click(screen.getByRole("button", { name: "Closed" }));
    expect(screen.getByText("implement handoff, version 1")).toBeTruthy();
    expect(screen.queryByText("An open thread")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Open" }));
    expect(screen.queryByText("implement handoff, version 1")).not.toBeInTheDocument();

    view.rerender(
      tab({ "CORE-1": issueState() }, true, queryClient, false, new Map(), "handoff-1")
    );
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "All" }).getAttribute("aria-pressed")).toBe("true")
    );
    const card = view.container.querySelector('[data-turn="handoff:handoff-1"]');
    expect(card?.getAttribute("aria-current")).toBe("true");
  } finally {
    view.unmount();
    scrollIntoView.mockRestore();
    stub.restore();
  }
});

test("landing on a reply under an ask marks that ask's card and the reply's own row", async () => {
  const replies = [
    comment("reply-1", {
      ask_id: "ask-1",
      body: "The oldest reply",
      created_at: "2026-09-10T09:01:00Z",
    }),
    comment("reply-2", {
      ask_id: "ask-1",
      body: "A later reply",
      created_at: "2026-09-10T09:02:00Z",
    }),
    comment("reply-3", {
      ask_id: "ask-1",
      body: "The newest reply",
      created_at: "2026-09-10T09:03:00Z",
    }),
  ];
  const getAsk = spyOn(api, "getAsk");
  const stub = stubLists({ asks: [askRow({}, replies)], comments: replies });
  const queryClient = newQueryClient();
  const scrollIntoView = stubScrollIntoView();
  const view = render(
    tab({ "CORE-1": issueState() }, true, queryClient, false, new Map(), "reply-1")
  );

  try {
    const marked = await screen.findByText("The oldest reply");
    const row = marked.closest("[data-reply]");
    expect(row?.getAttribute("aria-current")).toBe("true");
    expect(
      view.container.querySelector('[data-turn="ask:ask-1"]')?.getAttribute("aria-current")
    ).toBe("true");
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    scrollIntoView.mockRestore();
    stub.restore();
  }
});

test("under Open, a comment resolved while its thread is open stays until the thread closes", async () => {
  const user = userEvent.setup();
  const root = comment("root-comment", { body: "Root comment" });
  const stub = stubLists({ comments: [root] });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText("Root comment");
    await user.click(screen.getByRole("button", { name: "Open" }));
    await user.click(screen.getByRole("button", { name: "Expand thread" }));
    const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Half a reply");

    stub.lists.comments = [{ ...root, resolved: true }];
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["comments", "CORE-1"] });
    });
    expect(screen.getByText("Root comment")).toBeTruthy();
    expect(screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" })).toBe(field);
    expect(field.value).toBe("Half a reply");

    await user.click(screen.getByRole("button", { name: "Collapse thread" }));
    await waitFor(() => expect(screen.queryByText("Root comment")).not.toBeInTheDocument());
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a refused Resolve keeps the thread and its reply, and the one that lands closes it", async () => {
  const user = userEvent.setup();
  const root = comment("root-comment", { body: "Root comment" });
  const stub = stubLists({ comments: [root] });
  const queryClient = newQueryClient();
  let refuse = true;
  const resolves: string[] = [];
  const resolveComment = spyOn(api, "resolveComment").mockImplementation(async (id) => {
    resolves.push(id);
    if (refuse) throw new ApiError(409, { error: "the server is down" });
    return { ...root, resolved: true };
  });
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText("Root comment");
    await user.click(screen.getByRole("button", { name: "Expand thread" }));
    const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Half a reply");

    await user.click(screen.getByRole("button", { name: "Resolve" }));
    await screen.findByText("the server is down");
    expect(screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" })).toBe(field);
    expect(field.value).toBe("Half a reply");

    refuse = false;
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(screen.queryByRole("textbox", { name: "Reply" })).not.toBeInTheDocument()
    );
    expect(resolves).toEqual(["root-comment", "root-comment"]);
  } finally {
    view.unmount();
    resolveComment.mockRestore();
    stub.restore();
  }
});

for (const action of ["Resolve", "Accept", "Reject"] as const) {
  test(`${action} hands the focus on once its write lands`, async () => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const root = comment("focus-comment", {
      anchor: {
        artifact_id: primaryDocument.id,
        block_id: "root",
        mark_id: "mark-1",
        orphaned: false,
        quote: "Old words",
        version: 1,
      },
      body: "Comment to close",
      suggestion:
        action === "Resolve" ? null : { accepted: null, replace_with: "Replacement words" },
    });
    const closed = {
      ...root,
      resolved: true,
      suggestion:
        root.suggestion === null ? null : { ...root.suggestion, accepted: action === "Accept" },
    };
    const stub = stubLists({ comments: [root] });
    const reread = Promise.withResolvers<Awaited<ReturnType<typeof api.listCommentThreads>>>();
    const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
    const answer = Promise.withResolvers<Comment>();
    const write = spyOn(
      api,
      action === "Resolve"
        ? "resolveComment"
        : action === "Accept"
          ? "acceptComment"
          : "rejectComment"
    ).mockReturnValue(answer.promise);
    const client = newQueryClient();
    const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
    try {
      await screen.findByText(root.body);
      const opener = screen.getByRole("button", { name: "Expand thread" });
      act(() => opener.focus());
      await user.keyboard("{Enter}");
      const control = screen.getByRole("button", {
        name: action === "Resolve" ? action : `${action} suggestion`,
      });
      list.mockReturnValue(reread.promise);
      act(() => control.focus());
      await user.keyboard("{Enter}");
      expect(write).toHaveBeenCalledTimes(1);
      const notices = holdNotifications();
      try {
        await act(async () => answer.resolve(closed));
        expect(list).toHaveBeenCalledTimes(2);
      } finally {
        notices.tell();
      }
      await afterFrameAndTasks();
      if (action !== "Resolve") expect(document.activeElement).toBe(control);
      await act(async () => reread.resolve(commentThreadPage([closed])));
      await waitFor(() => expect(control).not.toBeInTheDocument());
      await afterFrameAndTasks();
      const survivor = view.container.querySelector('[data-turn="comment:focus-comment"]');
      const buttons = within(survivor as HTMLElement).getAllByRole("button");
      expect<(Element | null)[]>(buttons).toContain(document.activeElement);
    } finally {
      answer.resolve(closed);
      reread.resolve(commentThreadPage([closed]));
      view.unmount();
      write.mockRestore();
      stub.restore();
      stopFocusFixup();
    }
  });
}

test("Accept hands the focus on when an earlier read of the comments was paused at its landing", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const root = comment("focus-comment", {
    anchor: {
      artifact_id: primaryDocument.id,
      block_id: "root",
      mark_id: "mark-1",
      orphaned: false,
      quote: "Old words",
      version: 1,
    },
    body: "Comment to close",
    suggestion: { accepted: null, replace_with: "Replacement words" },
  });
  const closed = {
    ...root,
    resolved: true,
    suggestion: root.suggestion === null ? null : { ...root.suggestion, accepted: true },
  };
  const stub = stubLists({ comments: [root] });
  const write = spyOn(api, "acceptComment").mockResolvedValue({ ...closed, lost: false });
  const client = newQueryClient();
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  try {
    await screen.findByText(root.body);
    const opener = screen.getByRole("button", { name: "Expand thread" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const control = screen.getByRole("button", { name: "Accept suggestion" });
    act(() => control.focus());
    const read = client
      .getQueryCache()
      .findAll({ queryKey: ["comments", "CORE-1"], type: "active" })[0];
    if (read === undefined) throw new Error("no comments read is out");
    await pauseRead(client, read.queryKey);
    stub.lists.comments = [closed];
    await user.keyboard("{Enter}");
    expect(write).toHaveBeenCalledTimes(1);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(control).toHaveFocus();

    resumeReads();
    await waitFor(() => expect(control).not.toBeInTheDocument());
    await afterFrameAndTasks();
    const survivor = view.container.querySelector('[data-turn="comment:focus-comment"]');
    const buttons = within(survivor as HTMLElement).getAllByRole("button");
    expect<(Element | null)[]>(buttons).toContain(document.activeElement);
  } finally {
    resumeReads();
    view.unmount();
    client.clear();
    write.mockRestore();
    stub.restore();
    stopFocusFixup();
  }
});

const DECIDED_WORDS = "This suggestion was already decided.";

function suggested(id: string): Comment {
  return {
    ...comment(id, {
      anchor: {
        artifact_id: primaryDocument.id,
        block_id: "root",
        mark_id: `${id}-mark`,
        orphaned: false,
        quote: "Old words",
        version: 1,
      },
      body: `Comment ${id}`,
    }),
    suggestion: { accepted: null, replace_with: "Replacement words" },
  };
}

function rejectedByBob(root: Comment): Comment {
  return {
    ...root,
    resolved: true,
    resolved_at: "2026-09-09T00:01:00Z",
    resolved_by: { id: "bob", kind: "user" },
    suggestion: { accepted: false, replace_with: "Replacement words" },
  };
}

function answerDecisionRead(decided: Comment, until: Promise<void> = Promise.resolve()) {
  const read = mock(async () => {
    await until;
    return Response.json({
      ...decided,
      replies: [],
      suggestion_decision: { actor: decided.resolved_by, at: decided.resolved_at },
    });
  });
  answerRequests(http.get(`/api/v2/comments/${decided.id}`, read));
  return read;
}

test("under Open, a folded suggestion that another person rejected first stays in the list with the refusal of its Accept", async () => {
  const user = userEvent.setup();
  const root = suggested("folded-comment");
  answerDecisionRead(rejectedByBob(root));
  const stub = stubLists({ comments: [root] });
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const write = spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
  );
  const client = newQueryClient();
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  try {
    await screen.findByText(root.body);
    await user.click(screen.getByRole("button", { name: "Open" }));
    stub.lists.comments = [rejectedByBob(root)];
    const reads = list.mock.calls.length;
    await user.click(screen.getByRole("button", { name: "Accept suggestion" }));
    await waitFor(() => expect(list.mock.calls.length).toBeGreaterThan(reads));
    await afterFrameAndTasks();
    expect(screen.getByText(DECIDED_WORDS)).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Expand thread" }));
    expect(await screen.findByText(/^Rejected by/)).toHaveTextContent("Rejected by bob");
    expect(screen.queryByText(/^Resolved by/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Accept suggestion" })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Retry/ })).toBeNull();
    expect(write).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    client.clear();
    write.mockRestore();
    stub.restore();
  }
});

test("under Open, a suggestion whose accepted text another edit removed stays in the list with that notice", async () => {
  const user = userEvent.setup();
  const root = suggested("lost-comment");
  const accepted: Comment = {
    ...rejectedByBob(root),
    suggestion: { accepted: true, replace_with: "Replacement words" },
  };
  const stub = stubLists({ comments: [root] });
  const write = spyOn(api, "acceptComment").mockImplementation(async () => {
    stub.lists.comments = [accepted];
    return { ...accepted, lost: true } as Comment & { lost: boolean };
  });
  const client = newQueryClient();
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  try {
    await screen.findByText(root.body);
    await user.click(screen.getByRole("button", { name: "Open" }));
    await user.click(screen.getByRole("button", { name: "Accept suggestion" }));
    expect(await screen.findByText(LOST_ACCEPT_WORDS)).toBeVisible();
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Accept suggestion" })).toBeNull()
    );
    await afterFrameAndTasks();
    expect(screen.getByText(LOST_ACCEPT_WORDS)).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Closed" }));
    expect(screen.getByText(LOST_ACCEPT_WORDS)).toBeVisible();
  } finally {
    view.unmount();
    client.clear();
    write.mockRestore();
    stub.restore();
  }
});

test("under Closed, an open suggestion whose Accept failed for another reason than a decision is not listed", async () => {
  const user = userEvent.setup();
  const root = suggested("open-comment");
  const stub = stubLists({ comments: [root] });
  const write = spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "CAP_EXCEEDED", error: "the document is full" })
  );
  const client = newQueryClient();
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  try {
    await user.click(await screen.findByRole("button", { name: "Accept suggestion" }));
    await screen.findByText("the document is full");
    await user.click(screen.getByRole("button", { name: "Closed" }));
    expect(screen.queryByText(root.body)).toBeNull();
    await user.click(screen.getByRole("button", { name: "Open" }));
    expect(screen.getByText("the document is full")).toBeVisible();
  } finally {
    view.unmount();
    client.clear();
    write.mockRestore();
    stub.restore();
  }
});

test.each([
  { place: "the page", width: DESKTOP_WIDTH },
  { place: "the open thread of a phone", width: PHONE_WIDTH },
])(
  "a decision read after its refusal takes the reply box away and leaves the focus on its card, in $place",
  async ({ width }) => {
    const user = userEvent.setup();
    const restoreViewport = stubViewport(width);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const root = suggested("late-decision");
    const decider = Promise.withResolvers<void>();
    answerDecisionRead(rejectedByBob(root), decider.promise);
    const stub = stubLists({ comments: [root] });
    const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
    const reread = Promise.withResolvers<CommentThreadPage>();
    const write = spyOn(api, "acceptComment").mockRejectedValue(
      new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
    );
    const client = newQueryClient();
    client.setQueryData(["whoami"], { login: "carol" });
    const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
    try {
      await screen.findByText(root.body);
      await user.click(screen.getByRole("button", { name: "Expand thread" }));
      const place =
        width === PHONE_WIDTH
          ? await screen.findByRole("dialog", { name: "Thread" })
          : screen.getByRole("region", { name: "Conversation" });
      list.mockReturnValue(reread.promise);
      act(() => within(place).getByRole("button", { name: "Accept suggestion" }).focus());
      await user.keyboard("{Enter}");
      await within(place).findByText(DECIDED_WORDS);
      expect(within(place).getByRole("button", { name: "Cancel reply" })).toHaveFocus();

      await act(async () => reread.resolve(commentThreadPage([rejectedByBob(root)])));
      await within(place).findByText("Rejected");
      await afterFrameAndTasks();
      expect(within(place).queryByText(/^Resolved by/)).toBeNull();
      expect(within(place).queryByRole("button", { name: "Cancel reply" })).toBeNull();
      expect(within(place).getByTestId(`margin-comment-${root.id}`)).toHaveFocus();

      await act(async () => decider.resolve());
      expect(await within(place).findByText(/^Rejected by/)).toHaveTextContent("Rejected by bob");
      await afterFrameAndTasks();
      expect(within(place).queryByText(/^Resolved by/)).toBeNull();
      expect(within(place).getByTestId(`margin-comment-${root.id}`)).toHaveFocus();
      expect(write).toHaveBeenCalledTimes(1);
    } finally {
      decider.resolve();
      reread.resolve(commentThreadPage([rejectedByBob(root)]));
      view.unmount();
      client.clear();
      write.mockRestore();
      stub.restore();
      stopFocusFixup();
      restoreViewport();
    }
  }
);

const COMMENTS_FAILED = "Could not refresh the comments. Showing what was last loaded.";

test.each([
  {
    author: alice,
    next: { name: "Cancel reply", role: "button" },
    place: "the page",
    viewer: "carol",
    width: DESKTOP_WIDTH,
  },
  {
    author: alice,
    next: { name: "Edit", role: "button" },
    place: "the page of its author",
    viewer: "alice",
    width: DESKTOP_WIDTH,
  },
  {
    author: {
      id: "0123456789abcdef",
      kind: "session" as const,
      origin: { session_title: "Implementer" },
    },
    next: { name: "Implementer", role: "link" },
    place: "the page when an agent made it",
    viewer: "alice",
    width: DESKTOP_WIDTH,
  },
  {
    author: alice,
    next: { name: "Cancel reply", role: "button" },
    place: "the open thread of a phone",
    viewer: "carol",
    width: PHONE_WIDTH,
  },
])(
  "a decided suggestion whose thread could not be read again says so once, in $place, hands the focus to the next control, and its Retry reads once and keeps the focus there",
  async ({ author, next, viewer, width }) => {
    const user = userEvent.setup();
    const restoreViewport = stubViewport(width);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const root = { ...suggested("unread-comment"), author };
    const decided = rejectedByBob(root);
    const decisionRead = answerDecisionRead(decided);
    const stub = stubLists({ comments: [root] });
    const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
    const reread = Promise.withResolvers<CommentThreadPage>();
    const write = spyOn(api, "acceptComment").mockRejectedValue(
      new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
    );
    const client = newQueryClient();
    client.setDefaultOptions({ queries: { ...client.getDefaultOptions().queries, retryDelay: 0 } });
    client.setQueryData(["whoami"], { login: viewer });
    const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
    try {
      await screen.findByText(root.body);
      await user.click(screen.getByRole("button", { name: "Expand thread" }));
      const place =
        width === PHONE_WIDTH
          ? await screen.findByRole("dialog", { name: "Thread" })
          : screen.getByRole("region", { name: "Conversation" });
      list.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
      await user.click(within(place).getByRole("button", { name: "Accept suggestion" }));
      await within(place).findByText(DECIDED_WORDS);
      await within(place).findByText(COMMENTS_FAILED);
      expect(screen.getAllByText(COMMENTS_FAILED, { exact: false })).toHaveLength(1);
      expect(within(place).queryByRole("button", { name: "Accept suggestion" })).toBeNull();
      expect(within(place).queryByRole("button", { name: "Reject suggestion" })).toBeNull();
      expect(within(place).queryByRole("button", { name: "Resolve" })).toBeNull();
      expect(within(place).queryByText(/^(Accepted|Rejected|Resolved)/)).toBeNull();
      expect(decisionRead).not.toHaveBeenCalled();
      expect(within(place).getAllByRole(next.role, { name: next.name })[0]).toHaveFocus();

      const retry = screen.getByRole("button", { name: "Retry loading the comments" });
      list.mockReturnValue(reread.promise);
      const reads = list.mock.calls.length;
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
      await user.keyboard("{Enter}");
      expect(retry).toHaveFocus();
      expect(list.mock.calls.length).toBe(reads + 1);

      await act(async () => reread.resolve(commentThreadPage([decided])));
      await waitFor(() => expect(screen.queryByText(COMMENTS_FAILED)).toBeNull());
      await afterFrameAndTasks();
      expect(document.activeElement).not.toBe(document.body);
      expect(place).toContainElement(document.activeElement as HTMLElement);
      expect(await within(place).findByText(/^Rejected by/)).toHaveTextContent("Rejected by bob");
      expect(within(place).queryByText(/^Resolved by/)).toBeNull();
      expect(decisionRead).toHaveBeenCalledTimes(1);
      expect(list.mock.calls.length).toBe(reads + 1);
      expect(screen.queryByRole("button", { name: /^Retry/ })).toBeNull();
      expect(write).toHaveBeenCalledTimes(1);
    } finally {
      reread.resolve(commentThreadPage([decided]));
      view.unmount();
      client.clear();
      write.mockRestore();
      stub.restore();
      stopFocusFixup();
      restoreViewport();
    }
  }
);

const failedLoad = (what: string) => `Could not load the ${what}.`;
const failedRefresh = (what: string) =>
  `Could not refresh the ${what}. Showing what was last loaded.`;
const RETRY_COMMENTS = "Retry loading the comments";

test("a handoff's opened text stays when a later read of it gets no answer, and goes when Dispatch refuses it", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    handoffs: [handoffRecord("handoff-1", 1, '{"summary":"First pass"}', "2026-09-10T09:00:00Z")],
  });
  const client = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, client));
  const getHandoff = api.getHandoff as Mock<typeof api.getHandoff>;
  const readAgain = (error: Error) => {
    getHandoff.mockRejectedValue(error);
    return act(() => client.invalidateQueries(handoffQuery("handoff-1")));
  };
  try {
    await user.click(await screen.findByRole("button", { name: "Show fields" }));
    expect(await screen.findByText("First pass")).toBeInTheDocument();
    const reads = getHandoff.mock.calls.length;
    await readAgain(noAnswer());
    expect(getHandoff).toHaveBeenCalledTimes(reads + 1);
    expect(screen.getByText("First pass")).toBeInTheDocument();
    expect(screen.queryByText("Could not load the handoff.")).not.toBeInTheDocument();

    await readAgain(refusal());
    expect(screen.queryByText("First pass")).not.toBeInTheDocument();
    expect(screen.getByText("Could not load the handoff.")).toBeInTheDocument();
  } finally {
    view.unmount();
    client.clear();
    stub.restore();
  }
});

test("a sent reply whose list gets no answer after it leaves the line that the comments could not be refreshed, over the turns already drawn", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: movedThreads([thread(message("message-a", { body: "Message A" }))]),
  });
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const createComment = spyOn(api, "createComment").mockImplementation(async () => {
    list.mockRejectedValue(noAnswer());
    return comment("message-b", { body: "Sent once", reply_to: "message-a" });
  });
  const client = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, client));
  const lines = () => screen.queryAllByRole("alert").map((line) => line.textContent);
  try {
    await screen.findByText("Message A");
    expect(lines()).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Reply" }));
    const composer = within(screen.getByRole("form", { name: "Comment composer" }));
    const field = composer.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.clear(field);
    await user.paste("Sent once");
    await user.click(composer.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(lines()).toEqual([`${failedRefresh("comments")}Retry`]));
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(field.value).toBe("");
    expect(screen.queryByText("Sent once")).not.toBeInTheDocument();
    expect(screen.getByText("Message A")).toBeInTheDocument();
  } finally {
    view.unmount();
    client.clear();
    createComment.mockRestore();
    stub.restore();
  }
});

test("questions, comments and handoffs that get no answer again each say so in a line over the turns that stay", async () => {
  const stub = stubLists({
    comments: movedThreads([thread(message("message-a", { body: "Message A" }))]),
  });
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": issueState() });
  const lists = [api.listHandoffs, api.listIssueAskThreads, api.listCommentThreads] as const;
  const client = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, client));
  try {
    await screen.findByText("Message A");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    for (const list of lists) (list as Mock<() => Promise<never>>).mockRejectedValue(noAnswer());
    await act(() => client.invalidateQueries());
    expect(screen.getAllByRole("alert").map((line) => line.textContent)).toEqual([
      `${failedRefresh("questions")}Retry`,
      `${failedRefresh("comments")}Retry`,
      `${failedRefresh("handoffs")}Retry`,
    ]);
    expect(screen.getByText("Message A")).toBeInTheDocument();
  } finally {
    view.unmount();
    client.clear();
    getMyState.mockRestore();
    stub.restore();
  }
});

test("Retry of the comments, pressed twice without a connection, is held and says so, reads once, and leaves the focus in the Conversation", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const root = comment("read-again");
  const stub = stubLists({ comments: [root] });
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const client = newQueryClient();
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  try {
    await screen.findByText(root.body);
    list.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
    await act(() =>
      client.invalidateQueries({ queryKey: conversationCommentsQuery("CORE-1").queryKey })
    );
    await screen.findByText(COMMENTS_FAILED);
    const retry = screen.getByRole("button", { name: RETRY_COMMENTS });
    list.mockResolvedValue(commentThreadPage([root]));
    const reads = list.mock.calls.length;
    act(() => onlineManager.setOnline(false));
    act(() => retry.focus());
    for (const _press of [1, 2]) {
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(focusedName(retry, RETRY_COMMENTS)).toBe(RETRY_COMMENTS);
      expect(retry).toHaveAttribute("aria-disabled", "true");
      expect(retry).toHaveTextContent("Retrying…");
    }
    expect(list).toHaveBeenCalledTimes(reads);

    await act(async () => onlineManager.setOnline(true));
    await waitFor(() => expect(screen.queryByText(COMMENTS_FAILED)).toBeNull());
    await afterFrameAndTasks();
    expect(list).toHaveBeenCalledTimes(reads + 1);
    expect(screen.getByRole("region", { name: "Conversation" })).toContainElement(
      document.activeElement as HTMLElement
    );
  } finally {
    onlineManager.setOnline(true);
    view.unmount();
    client.clear();
    stub.restore();
    stopFocusFixup();
  }
});

interface ConversationRead {
  readonly what: "comments" | "handoffs" | "questions";
  readonly list: "listCommentThreads" | "listHandoffs" | "listIssueAskThreads";
  readonly queryKey: readonly string[];
  readonly answer: (row: "kept" | "late") => unknown;
  readonly words: { readonly kept: string; readonly late: string };
}

const BODY_WORDS = { kept: "Body of kept", late: "Body of late" };

const CONVERSATION_READS: ConversationRead[] = [
  {
    answer: (row) => commentThreadPage([comment(row)]),
    list: "listCommentThreads",
    queryKey: conversationCommentsQuery("CORE-1").queryKey as readonly string[],
    what: "comments",
    words: BODY_WORDS,
  },
  {
    answer: (row) => [askRow({ id: row, question: row === "kept" ? "Ship it?" : "Hold it?" })],
    list: "listIssueAskThreads",
    queryKey: ["asks", "CORE-1", "thread"],
    what: "questions",
    words: { kept: "Ship it?", late: "Hold it?" },
  },
  {
    answer: (row) => [
      handoffRecord(row, row === "kept" ? 1 : 2, '{"summary":"Passed"}', "2026-09-10T09:00:00Z"),
    ],
    list: "listHandoffs",
    queryKey: ["handoffs", "CORE-1"],
    what: "handoffs",
    words: { kept: "implement handoff, version 1", late: "implement handoff, version 2" },
  },
];

const readCounts = (): Record<string, number> =>
  Object.fromEntries(
    CONVERSATION_READS.map(({ list, what }) => [
      what,
      (api[list] as Mock<() => unknown>).mock.calls.length,
    ])
  );

test.each(CONVERSATION_READS)(
  "a first read of the $what that failed keeps its line and the focus while its Retry reads them alone again",
  async ({ answer, list, what, words }) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const stub = stubLists();
    const read = api[list] as Mock<() => Promise<unknown>>;
    const again = Promise.withResolvers<unknown>();
    read.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
    const client = newQueryClient();
    const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
    try {
      expect((await screen.findByText(failedLoad(what))).closest('[role="alert"]')).not.toBeNull();
      expect(screen.queryByText("No conversations yet.")).toBeNull();
      const retry = screen.getByRole("button", { name: `Retry loading the ${what}` });
      read.mockReturnValue(again.promise);
      const before = readCounts();
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
      await user.keyboard("{Enter}");
      expect(retry).toHaveFocus();
      expect(screen.getByText(failedLoad(what))).toBeVisible();
      expect(readCounts()).toEqual({ ...before, [what]: (before[what] ?? 0) + 1 });
      await act(async () => again.resolve(answer("late")));
      await screen.findByText(words.late);
      await afterFrameAndTasks();
      expect(screen.queryByText(failedLoad(what))).toBeNull();
      expect(screen.queryByRole("button", { name: /^Retry/ })).toBeNull();
      expect(document.activeElement).not.toBe(document.body);
      expect(screen.getByRole("region", { name: "Conversation" })).toContainElement(
        document.activeElement as HTMLElement
      );
    } finally {
      again.resolve(answer("late"));
      view.unmount();
      client.clear();
      stub.restore();
      stopFocusFixup();
    }
  }
);

test.each(CONVERSATION_READS)(
  "a refresh of the $what that failed leaves the rows and says so until a read succeeds, through a write into the list",
  async ({ answer, list, queryKey, what, words }) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const stub = stubLists();
    const read = api[list] as Mock<() => Promise<unknown>>;
    const again = Promise.withResolvers<unknown>();
    read.mockResolvedValue(answer("kept"));
    const client = newQueryClient();
    const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
    try {
      await screen.findByText(words.kept);
      expect(screen.queryByRole("alert")).toBeNull();
      read.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
      await act(async () => client.invalidateQueries({ exact: true, queryKey }));
      expect(await screen.findByText(failedRefresh(what))).toBeVisible();
      expect(screen.getByText(words.kept)).toBeVisible();

      act(() => {
        client.setQueryData(queryKey, (held: unknown) => structuredClone(held));
      });
      await afterFrameAndTasks();
      expect(screen.getAllByText(failedRefresh(what))).toHaveLength(1);

      const retry = screen.getByRole("button", { name: `Retry loading the ${what}` });
      read.mockReturnValue(again.promise);
      const before = readCounts();
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
      await user.keyboard("{Enter}");
      expect(retry).toHaveFocus();
      expect(retry).toHaveAccessibleName(`Retrying… loading the ${what}`);
      expect(readCounts()).toEqual({ ...before, [what]: (before[what] ?? 0) + 1 });
      await act(async () => again.resolve(answer("late")));
      await screen.findByText(words.late);
      await afterFrameAndTasks();
      expect(screen.queryByText(failedRefresh(what))).toBeNull();
      expect(screen.queryByRole("button", { name: /^Retry/ })).toBeNull();
      expect(document.activeElement).not.toBe(document.body);
      expect(screen.getByRole("region", { name: "Conversation" })).toContainElement(
        document.activeElement as HTMLElement
      );
    } finally {
      again.resolve(answer("late"));
      view.unmount();
      client.clear();
      stub.restore();
      stopFocusFixup();
    }
  }
);

test.each(CONVERSATION_READS)(
  "a refused read of the $what draws none of them and says they could not be loaded, also after a later failure, which offers Retry, until a read brings them",
  async ({ answer, list, queryKey, what, words }) => {
    const stub = stubLists();
    const read = api[list] as Mock<() => Promise<unknown>>;
    read.mockResolvedValue(answer("kept"));
    const client = newQueryClient();
    const view = render(tab({ "CORE-1": issueState() }, true, client));
    const readAgain = () => act(() => client.invalidateQueries({ exact: true, queryKey }));
    const lines = () => screen.queryAllByRole("alert").map((line) => line.textContent);
    try {
      await screen.findByText(words.kept);
      expect(lines()).toEqual([]);
      read.mockRejectedValue(refusal());
      await readAgain();
      await waitFor(() => expect(screen.queryByText(words.kept)).toBeNull());
      expect(lines()).toEqual([failedLoad(what)]);
      expect(screen.queryByText("No conversations yet.")).toBeNull();

      read.mockRejectedValue(noAnswer());
      await readAgain();
      expect(screen.queryByText(words.kept)).toBeNull();
      expect(lines()).toEqual([`${failedLoad(what)}Retry`]);

      read.mockResolvedValue(answer("kept"));
      await readAgain();
      expect(await screen.findByText(words.kept)).toBeVisible();
      expect(lines()).toEqual([]);
    } finally {
      view.unmount();
      client.clear();
      stub.restore();
    }
  }
);

test("a page of comments that a background refresh adds is read in the background", async () => {
  const stub = stubLists();
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const reads: [string | undefined, string][] = [];
  let before: string | null = null;
  list.mockImplementation(async (_issue, asked) => {
    reads.push([asked?.before, readContext().purpose]);
    return asked?.before === undefined
      ? { ...commentThreadPage([comment("kept")]), before, remaining: before === null ? 0 : 1 }
      : commentThreadPage([comment("late")]);
  });
  const client = newQueryClient();
  const { queryKey } = conversationCommentsQuery("CORE-1");
  const view = render(tab({ "CORE-1": issueState() }, true, client));
  try {
    await screen.findByText(BODY_WORDS.kept);
    reads.splice(0);
    before = "older";

    act(
      () =>
        void readingAs(backgroundRead(), () => client.invalidateQueries({ exact: true, queryKey }))
    );

    await screen.findByText(BODY_WORDS.late);
    expect(reads).toEqual([
      [undefined, "background"],
      ["older", "background"],
    ]);
  } finally {
    view.unmount();
    client.clear();
    stub.restore();
  }
});

test("a refresh of the comments that failed is still told once a later page of them is read, until all of them are read again", async () => {
  const user = userEvent.setup();
  const stub = stubLists();
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const second = Promise.withResolvers<CommentThreadPage>();
  const third = Promise.withResolvers<CommentThreadPage>();
  const page = (id: string, before: string, remaining: number) => ({
    ...commentThreadPage([comment(id)]),
    before,
    remaining,
  });
  let down = false;
  list.mockImplementation(async (_issue, asked) => {
    if (asked?.before === "older-1") return second.promise;
    if (asked?.before === "older-2") return third.promise;
    if (down) throw new ApiError(503, { code: "UNAVAILABLE", error: "down" });
    return page("kept", "older-1", 2);
  });
  const client = newQueryClient();
  client.setDefaultOptions({ queries: { ...client.getDefaultOptions().queries, retryDelay: 0 } });
  const { queryKey } = conversationCommentsQuery("CORE-1");
  const pagesRead = () => client.getQueryData(queryKey)?.pages.length;
  notifyManager.setScheduler(oneTaskNotifications());
  const view = render(tab({ "CORE-1": issueState() }, true, client));
  try {
    await screen.findByText(BODY_WORDS.kept);
    down = true;
    act(() => void client.invalidateQueries({ exact: true, queryKey }));
    await act(async () => second.resolve(page("second", "older-2", 1)));
    await screen.findByText(COMMENTS_FAILED);
    expect(pagesRead()).toBe(2);

    await act(async () => third.resolve(commentThreadPage([comment("late")])));
    await waitFor(() => expect(pagesRead()).toBe(3));
    await screen.findByText(BODY_WORDS.late);
    await afterFrameAndTasks();
    expect(screen.getAllByText(COMMENTS_FAILED)).toHaveLength(1);

    down = false;
    await user.click(screen.getByRole("button", { name: "Retry loading the comments" }));
    await waitFor(() => expect(screen.queryByText(COMMENTS_FAILED)).toBeNull());
  } finally {
    second.resolve(commentThreadPage([]));
    third.resolve(commentThreadPage([]));
    view.unmount();
    notifyManager.setScheduler((tell) => tell());
    client.clear();
    stub.restore();
  }
});

test("a page of older comments that Dispatch refuses leaves the comments above its error, and a later read adds it", async () => {
  const stub = stubLists();
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  let refuses = true;
  list.mockImplementation(async (_issue, asked) => {
    if (asked?.before === undefined) {
      return { ...commentThreadPage([comment("kept")]), before: "older-1", remaining: 1 };
    }
    if (refuses) throw refusal();
    return commentThreadPage([comment("late")]);
  });
  const client = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, client));
  try {
    await screen.findByText(/^Could not load 1 older comment/u);
    expect(screen.getByText(BODY_WORDS.kept)).toBeVisible();
    expect(screen.queryByText(failedLoad("comments"))).toBeNull();
    expect(screen.queryByText("Loading older comments…")).toBeNull();

    refuses = false;
    const { queryKey } = conversationCommentsQuery("CORE-1");
    await act(() => client.invalidateQueries({ exact: true, queryKey }));
    await screen.findByText(BODY_WORDS.late);
    expect(screen.getByText(BODY_WORDS.kept)).toBeVisible();
    expect(screen.queryByText(/^Could not load/u)).toBeNull();
  } finally {
    view.unmount();
    client.clear();
    stub.restore();
  }
});

test("a decided suggestion whose decision could not be read says Rejected and who resolved the thread, with no failure line of its own, and names the person who rejected it once a later read succeeds", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const root = suggested("unread-decision");
  const failedRead = mock(() =>
    Response.json({ code: "UNAVAILABLE", error: "down" }, { status: 503 })
  );
  answerRequests(http.get(`/api/v2/comments/${root.id}`, failedRead));
  const stub = stubLists({ comments: [root] });
  const write = spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
  );
  const client = newQueryClient();
  client.setDefaultOptions({ queries: { ...client.getDefaultOptions().queries, retryDelay: 0 } });
  client.setQueryData(["whoami"], { login: "carol" });
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  try {
    await screen.findByText(root.body);
    await user.click(screen.getByRole("button", { name: "Expand thread" }));
    stub.lists.comments = [rejectedByBob(root)];
    act(() => screen.getByRole("button", { name: "Accept suggestion" }).focus());
    await user.keyboard("{Enter}");
    expect(await screen.findByText(/^Resolved by/)).toHaveTextContent("Resolved by bob");
    expect(failedRead).toHaveBeenCalled();
    expect(screen.getByText("Rejected")).toBeVisible();
    expect(screen.getAllByText(DECIDED_WORDS)).toHaveLength(1);
    expect(screen.queryByText(COMMENTS_FAILED)).toBeNull();
    expect(screen.queryByRole("button", { name: /^Retry/ })).toBeNull();
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Collapse thread" })).toHaveFocus();

    answerDecisionRead(rejectedByBob(root));
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["comments", "CORE-1"] });
    });
    expect(await screen.findByText(/^Rejected by/)).toHaveTextContent("Rejected by bob");
    expect(screen.queryByText(/^Resolved by/)).toBeNull();
    expect(screen.getByRole("button", { name: "Collapse thread" })).toHaveFocus();
    expect(write).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    client.clear();
    write.mockRestore();
    stub.restore();
    stopFocusFixup();
  }
});

test("each of three failed reads has its own line, and a Retry takes away its line alone", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const stub = stubLists();
  for (const { list } of CONVERSATION_READS) {
    (api[list] as Mock<() => Promise<unknown>>).mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "down" })
    );
  }
  const client = newQueryClient();
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  const said = () =>
    screen.getAllByRole("alert").map((line) => line.querySelector("p")?.textContent);
  try {
    await screen.findByText(failedLoad("comments"));
    expect(said()).toEqual(["comments", "questions", "handoffs"].map(failedLoad));
    const line = screen.getByText(failedLoad("questions")).closest<HTMLElement>('[role="alert"]');
    if (line === null) throw new Error("expected the questions' line");
    (api.listIssueAskThreads as Mock<() => Promise<unknown>>).mockResolvedValue([
      askRow({ id: "late", question: "Hold it?" }),
    ]);
    const before = readCounts();
    act(() => within(line).getByRole("button", { name: "Retry loading the questions" }).focus());
    await user.keyboard("{Enter}");
    await screen.findByText("Hold it?");
    await afterFrameAndTasks();
    expect(said()).toEqual(["comments", "handoffs"].map(failedLoad));
    expect(readCounts()).toEqual({ ...before, questions: (before.questions ?? 0) + 1 });
    expect(document.activeElement).not.toBe(document.body);
    expect(screen.getByRole("region", { name: "Conversation" })).toContainElement(
      document.activeElement as HTMLElement
    );
  } finally {
    view.unmount();
    client.clear();
    stub.restore();
    stopFocusFixup();
  }
});

test("Accept whose answer was lost and then stopped reads the thread again", async () => {
  const root = suggested("stopped-comment");
  const decided = {
    ...root,
    resolved: true,
    resolved_at: "2026-09-09T00:01:00Z",
    resolved_by: { id: "bob", kind: "user" as const },
    suggestion: { accepted: true, replace_with: "Replacement words" },
  };
  answerDecisionRead(decided);
  const stub = stubLists({ comments: [root] });
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const write = spyOn(api, "acceptComment").mockRejectedValue(
    new NetworkError("/api/v1/comments/stopped-comment/accept", new TypeError("Failed to fetch"))
  );
  const client = newQueryClient();
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  try {
    await screen.findByText(root.body);
    let reads = 0;
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await user.click(screen.getByRole("button", { name: "Expand thread" }));
      await user.click(screen.getByRole("button", { name: "Accept suggestion" }));
      expect(write).toHaveBeenCalled();
      stub.lists.comments = [decided];
      reads = list.mock.calls.length;
      await stopTheLateWrite(client);
    });
    expect(list.mock.calls.length).toBeGreaterThan(reads);
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Accept suggestion" })).toBeNull()
    );
    expect(await screen.findByText(/^Accepted by/)).toHaveTextContent("Accepted by bob");
    expect(screen.queryByText(/^Resolved by/)).toBeNull();
    expect(screen.queryByText(/may have been saved/)).toBeNull();
    expect(screen.queryByRole("button", { name: /^Retry/ })).toBeNull();
  } finally {
    view.unmount();
    client.clear();
    write.mockRestore();
    stub.restore();
  }
});

test("a late read that takes a failed action's line away while its Retry has the focus leaves the focus on the card", async () => {
  const stopFocusFixup = emulateChromiumFocusFixup();
  const root = comment("lost-resolve", { body: "Comment to resolve" });
  const stub = stubLists({ comments: [root] });
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const reread = Promise.withResolvers<CommentThreadPage>();
  const write = spyOn(api, "resolveComment").mockRejectedValue(
    new NetworkError("/api/v1/comments/lost-resolve/resolve", new TypeError("Failed to fetch"))
  );
  const client = newQueryClient();
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  try {
    await screen.findByText(root.body);
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await user.click(screen.getByRole("button", { name: "Expand thread" }));
      await user.click(screen.getByRole("button", { name: "Resolve" }));
      expect(write).toHaveBeenCalled();
      list.mockReturnValue(reread.promise);
      await stopTheLateWrite(client);
    });
    const retry = await screen.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await act(async () =>
      reread.resolve(
        commentThreadPage([
          {
            ...root,
            resolved: true,
            resolved_at: "2026-09-09T00:01:00Z",
            resolved_by: { id: "alice", kind: "user" },
          },
        ])
      )
    );
    await waitFor(() => expect(retry.isConnected).toBe(false));
    await afterFrameAndTasks();
    expect(screen.getByTestId(`margin-comment-${root.id}`)).toHaveFocus();
  } finally {
    reread.resolve(commentThreadPage([]));
    view.unmount();
    client.clear();
    write.mockRestore();
    stub.restore();
    stopFocusFixup();
  }
});

test("under Open, a Retry pressed from the keyboard hands the focus on when the read after its landing drops the comment", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const root = comment("retried-comment", { body: "Comment to resolve" });
  const resolved = { ...root, resolved: true };
  const stub = stubLists({ comments: [root] });
  const reread = Promise.withResolvers<CommentThreadPage>();
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const answer = Promise.withResolvers<Comment>();
  const write = spyOn(api, "resolveComment")
    .mockRejectedValueOnce(new ApiError(409, { error: "the server is down" }))
    .mockReturnValue(answer.promise);
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, newQueryClient())}</main>);
  try {
    await screen.findByText(root.body);
    await user.click(screen.getByRole("button", { name: "Open" }));
    await user.click(screen.getByRole("button", { name: "Expand thread" }));
    await user.click(screen.getByRole("button", { name: "Resolve" }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    list.mockReturnValue(reread.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(write).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    await act(async () => answer.resolve(resolved));
    await act(async () => reread.resolve(commentThreadPage([resolved])));
    await waitFor(() => expect(screen.queryByText(root.body)).toBeNull());
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Closed" })).toHaveFocus();
  } finally {
    answer.resolve(resolved);
    reread.resolve(commentThreadPage([resolved]));
    view.unmount();
    write.mockRestore();
    stub.restore();
    stopFocusFixup();
  }
});

test("on a phone under Open, Resolve pressed from the keyboard in the thread hands the focus on when the read after its landing drops the comment", async () => {
  const user = userEvent.setup();
  const restoreViewport = stubViewport(PHONE_WIDTH);
  const stopFocusFixup = emulateChromiumFocusFixup();
  const root = comment("focus-comment", { body: "Comment to resolve" });
  const resolved = { ...root, resolved: true };
  const stub = stubLists({ comments: [root] });
  const reread = Promise.withResolvers<CommentThreadPage>();
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const answer = Promise.withResolvers<Comment>();
  const write = spyOn(api, "resolveComment").mockReturnValue(answer.promise);
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, newQueryClient())}</main>);
  try {
    await screen.findByText(root.body);
    await user.click(screen.getByRole("button", { name: "Open" }));
    const opener = screen.getByRole("button", { name: "Expand thread" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = await screen.findByRole("dialog", { name: "Thread" });
    const resolve = within(dialog).getByRole("button", { name: "Resolve" });
    list.mockReturnValue(reread.promise);
    act(() => resolve.focus());
    await user.keyboard("{Enter}");
    expect(write).toHaveBeenCalledTimes(1);
    await act(async () => answer.resolve(resolved));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument()
    );
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(opener);
    await act(async () => reread.resolve(commentThreadPage([resolved])));
    await waitFor(() => expect(opener).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Closed" }));
  } finally {
    answer.resolve(resolved);
    reread.resolve(commentThreadPage([resolved]));
    view.unmount();
    write.mockRestore();
    stub.restore();
    stopFocusFixup();
    restoreViewport();
  }
});

test("the Retry of a kept reply under a decided suggestion keeps the focus by its own press when it lands and its box goes", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const root = suggested("kept-reply");
  answerDecisionRead(rejectedByBob(root));
  const stub = stubLists({ comments: [root] });
  const answer = Promise.withResolvers<Comment>();
  const send = spyOn(api, "createComment")
    .mockRejectedValueOnce(new ApiError(409, { error: "the server is down" }))
    .mockReturnValue(answer.promise);
  const client = newQueryClient();
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
  const landed = comment("landed-reply", { body: "Kept reply", reply_to: root.id });
  try {
    await screen.findByText(root.body);
    await user.click(screen.getByRole("button", { name: "Open" }));
    await user.click(screen.getByRole("button", { name: "Expand thread" }));
    const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    const form = field.closest("form");
    if (form === null) throw new Error("expected the card's reply form");
    await user.click(field);
    await user.paste("Kept reply");
    await user.click(within(form).getByRole("button", { name: "Send" }));
    await within(form).findByText(refusedText);
    stub.lists.comments = [rejectedByBob(root)];
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["comments", "CORE-1"] });
    });
    await screen.findByText(/^Rejected by/);
    const again = within(form).getByRole("button", { name: "Retry" });
    act(() => again.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
    stub.lists.comments = [rejectedByBob(root), landed];
    await act(async () => answer.resolve(landed));
    await waitFor(() => expect(form.isConnected).toBe(false));
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Collapse thread" })).toHaveFocus();
  } finally {
    answer.resolve(landed);
    view.unmount();
    client.clear();
    send.mockRestore();
    stub.restore();
    stopFocusFixup();
  }
});

function ownResolveOverAReply() {
  const root = comment("root-comment", { body: "Root comment" });
  const stub = stubLists({ comments: [root] });
  const resolution = Promise.withResolvers<void>();
  const reply = Promise.withResolvers<Comment>();
  const commentsRead = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const spies = [
    spyOn(api, "createComment").mockImplementation(() => reply.promise),
    spyOn(api, "resolveComment").mockImplementation(async () => {
      await resolution.promise;
      stub.lists.comments = [{ ...root, resolved: true }];
      return { ...root, resolved: true };
    }),
  ];
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  return {
    land: async () => {
      const reads = commentsRead.mock.calls.length;
      await act(async () => {
        resolution.resolve();
        await resolution.promise;
      });
      await waitFor(() => expect(commentsRead.mock.calls.length).toBeGreaterThan(reads));
    },
    refuse: async () => {
      await act(async () => {
        reply.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }));
        await reply.promise.catch(() => {});
      });
    },
    restore: () => {
      view.unmount();
      for (const spy of spies) spy.mockRestore();
      stub.restore();
    },
    turn: () => view.container.querySelector('[data-turn="comment:root-comment"]'),
  };
}

const refusedText = "Couldn't send — the server is down";

test("on a phone, the reader's own Resolve keeps the thread composer's refused reply and its comment", async () => {
  const user = userEvent.setup();
  const restoreViewport = stubViewport(PHONE_WIDTH);
  const resolve = ownResolveOverAReply();

  try {
    await screen.findByText("Root comment");
    await user.click(screen.getByRole("button", { name: "Reply" }));
    const dialog = await screen.findByRole("dialog", { name: "Thread" });
    const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Refused reply");
    await user.click(within(dialog).getByRole("button", { name: "Send" }));
    await resolve.refuse();
    await within(dialog).findByText(refusedText);

    await user.click(within(dialog).getByRole("button", { name: "Resolve" }));
    await resolve.land();
    expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument();
    const turn = resolve.turn();
    if (turn === null) throw new Error("expected the resolved comment to stay listed");

    await user.click(within(turn as HTMLElement).getByRole("button", { name: "Expand thread" }));
    const reopened = await screen.findByRole("dialog", { name: "Thread" });
    expect(within(reopened).getByText(refusedText)).toBeTruthy();
    expect(
      within(reopened).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value
    ).toBe("Refused reply");
  } finally {
    resolve.restore();
    restoreViewport();
  }
});

test("on a phone, a thread reply refused while the reader's Resolve is out outlives the Resolve", async () => {
  const user = userEvent.setup();
  const restoreViewport = stubViewport(PHONE_WIDTH);
  const resolve = ownResolveOverAReply();

  try {
    await screen.findByText("Root comment");
    await user.click(screen.getByRole("button", { name: "Reply" }));
    const dialog = await screen.findByRole("dialog", { name: "Thread" });
    const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Refused reply");
    await user.click(within(dialog).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(api.createComment).toHaveBeenCalledTimes(1));
    await user.click(within(dialog).getByRole("button", { name: "Resolve" }));
    await waitFor(() => expect(api.resolveComment).toHaveBeenCalledTimes(1));
    await resolve.refuse();
    await within(dialog).findByText(refusedText);

    await resolve.land();
    const turn = resolve.turn();
    if (turn === null) throw new Error("expected the resolved comment to stay listed");
    await user.click(within(turn as HTMLElement).getByRole("button", { name: "Expand thread" }));
    const reopened = await screen.findByRole("dialog", { name: "Thread" });
    expect(within(reopened).getByText(refusedText)).toBeTruthy();
    expect(
      within(reopened).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value
    ).toBe("Refused reply");
  } finally {
    resolve.restore();
    restoreViewport();
  }
});

for (const width of ["phone", "desktop"] as const) {
  test(`at a ${width} width, the reader's own Resolve keeps the card's refused reply and its comment`, async () => {
    const user = userEvent.setup();
    const restoreViewport = width === "phone" ? stubViewport(PHONE_WIDTH) : () => {};
    const resolve = ownResolveOverAReply();

    try {
      await screen.findByText("Root comment");
      await user.click(screen.getByRole("button", { name: "Expand thread" }));
      const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      const form = field.closest("form");
      if (form === null) throw new Error("expected the card's reply form");
      await user.clear(field);
      await user.click(field);
      await user.paste("Refused reply");
      await user.click(within(form).getByRole("button", { name: "Send" }));
      await resolve.refuse();
      await within(form).findByText(refusedText);

      await user.click(screen.getByRole("button", { name: "Resolve" }));
      await resolve.land();
      await waitFor(() =>
        expect(screen.queryByRole("textbox", { name: "Reply" })).not.toBeInTheDocument()
      );
      const turn = resolve.turn();
      if (turn === null) throw new Error("expected the resolved comment to stay listed");

      await user.click(within(turn as HTMLElement).getByRole("button", { name: "Expand thread" }));
      const reopened = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      expect(reopened.value).toBe("Refused reply");
      expect(screen.getByText(refusedText)).toBeTruthy();
    } finally {
      resolve.restore();
      restoreViewport();
    }
  });
}

test("on a phone, another comment's Reply opens the thread whose reply was refused after Back", async () => {
  const user = userEvent.setup();
  const restoreViewport = stubViewport(PHONE_WIDTH);
  const stub = stubLists({
    comments: [
      comment("comment-a", { body: "Comment A", created_at: "2026-09-20T00:00:00Z" }),
      comment("comment-b", { body: "Comment B", created_at: "2026-09-20T00:01:00Z" }),
    ],
  });
  const reply = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockImplementation(() => reply.promise);
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const turn = (id: string) => {
    const element = view.container.querySelector<HTMLElement>(`[data-turn="comment:${id}"]`);
    if (element === null) throw new Error(`expected ${id}'s turn`);
    return element;
  };

  try {
    await screen.findByText("Comment A");
    await user.click(within(turn("comment-a")).getByRole("button", { name: "Reply" }));
    let dialog = await screen.findByRole("dialog", { name: "Thread" });
    const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Reply meant for A");
    await user.click(within(dialog).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await user.click(within(dialog).getByRole("button", { name: "Back" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument()
    );
    await act(async () => {
      reply.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }));
      await reply.promise.catch(() => {});
    });

    await user.click(within(turn("comment-b")).getByRole("button", { name: "Reply" }));
    dialog = await screen.findByRole("dialog", { name: "Thread" });
    expect(dialog.querySelector('[data-turn="comment:comment-a"]')).not.toBeNull();
    expect(within(dialog).queryByText("Comment B")).not.toBeInTheDocument();
    expect(within(dialog).getByText(refusedText)).toBeTruthy();
    expect(
      within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value
    ).toBe("Reply meant for A");
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createComment.mockRestore();
    stub.restore();
    restoreViewport();
  }
});

test("at a desktop width, another comment's Reply redirects onto the one whose refusal it holds", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: [
      comment("comment-a", { body: "Comment A", created_at: "2026-09-20T00:00:00Z" }),
      comment("comment-b", { body: "Comment B", created_at: "2026-09-20T00:01:00Z" }),
    ],
  });
  const reply = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockImplementation(() => reply.promise);
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const turn = (id: string) => {
    const element = view.container.querySelector<HTMLElement>(`[data-turn="comment:${id}"]`);
    if (element === null) throw new Error(`expected ${id}'s turn`);
    return element;
  };

  try {
    await screen.findByText("Comment A");
    await user.click(within(turn("comment-a")).getByRole("button", { name: "Reply" }));
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Reply meant for A");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await act(async () => {
      reply.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }));
      await reply.promise.catch(() => {});
    });
    await within(composer).findByText(refusedText);

    await user.click(within(turn("comment-b")).getByRole("button", { name: "Reply" }));
    expect(within(composer).getByText(/Comment A/)).toBeTruthy();
    expect(within(composer).queryByText(/Comment B/)).not.toBeInTheDocument();
    expect(within(composer).getByText(refusedText)).toBeTruthy();
    expect(field.value).toBe("Reply meant for A");
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createComment.mockRestore();
    stub.restore();
  }
});

test("a refused reply the Conversation draws again as it mounts takes no focus, and the reader's next Reply does", async () => {
  const user = userEvent.setup();
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const stub = stubLists({
    comments: movedThreads([
      thread(message("message-a", { body: "Message A", created_at: "2026-09-20T00:00:00Z" })),
      thread(message("message-b", { body: "Message B", created_at: "2026-09-20T00:01:00Z" })),
    ]),
  });
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const queryClient = newQueryClient();
  let view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const turn = (id: string) => {
    const element = view.container.querySelector<HTMLElement>(`[data-turn="comment:${id}"]`);
    if (element === null) throw new Error(`expected ${id}'s turn`);
    return element;
  };
  const composer = () => screen.getByRole("form", { name: "Comment composer" });
  const field = () =>
    within(composer()).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });

  try {
    await screen.findByText("Message A");
    await user.click(within(turn("message-a")).getByRole("button", { name: "Reply" }));
    expect(field(), "the reader's Reply put no focus in the field").toHaveFocus();
    await user.clear(field());
    await user.click(field());
    await user.paste("Reply meant for A");
    await user.click(within(composer()).getByRole("button", { name: "Send" }));
    await within(composer()).findByText(refusedText);

    view.unmount();
    view = render(tab({ "CORE-1": issueState() }, true, queryClient));
    const kept = await screen.findByRole("form", { name: "Comment composer" });
    await within(kept).findByText(refusedText);
    expect({
      quoted: within(kept).queryByText(/Message A/) !== null,
      text: field().value,
    }).toEqual({ quoted: true, text: "Reply meant for A" });
    expect(document.activeElement, "the refused reply drawn again took the focus").toBe(
      document.body
    );

    await user.click(within(composer()).getByRole("button", { name: "Cancel reply" }));
    await user.click(within(turn("message-b")).getByRole("button", { name: "Reply" }));
    expect(field(), "the reader's next Reply put no focus in the field").toHaveFocus();
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createComment.mockRestore();
    stub.restore();
    restoreViewport();
  }
});

test("a comment's Reply names its session author's mention as the picker does", async () => {
  const user = userEvent.setup();
  const untitled = "01234567-89ab-7def-8000-000000000001";
  const stub = stubLists({
    agents: [agent("planner-session", "Planner")],
    comments: [
      comment("comment-a", {
        author: { id: untitled, kind: "session" },
        body: "Comment A",
        created_at: "2026-09-20T00:00:00Z",
      }),
      comment("comment-b", {
        author: {
          id: "planner-session",
          kind: "session",
          origin: { session_title: "Old title" },
        },
        body: "Comment B",
        created_at: "2026-09-20T00:01:00Z",
      }),
    ],
  });
  const known = stubKnownSessions();
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const turn = (id: string) => {
    const element = view.container.querySelector<HTMLElement>(`[data-turn="comment:${id}"]`);
    if (element === null) throw new Error(`expected ${id}'s turn`);
    return element;
  };

  try {
    await screen.findByText("Comment B");
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(within(turn("comment-a")).getByRole("button", { name: "Reply" }));
    await waitFor(() =>
      expect(field.value).toBe(`[@session:01234567…](dispatch://agent/${untitled}) `)
    );
    await user.click(within(composer).getByRole("button", { name: "Cancel reply" }));
    await user.click(within(turn("comment-b")).getByRole("button", { name: "Expand thread" }));
    await waitFor(() =>
      expect(
        turn("comment-b").querySelector('[data-agent-name="planner-session"]')?.textContent
      ).toBe("Planner")
    );
    await user.click(within(turn("comment-b")).getByRole("button", { name: "Reply" }));
    await waitFor(() => expect(field.value).toBe("[@Planner](dispatch://agent/planner-session) "));
  } finally {
    view.unmount();
    stub.restore();
    known.mockRestore();
  }
});

test("a reply the docked composer holds refused is posted as a new comment after Cancel reply", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: [comment("comment-a", { body: "Comment A", created_at: "2026-09-20T00:00:00Z" })],
  });
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }))
    .mockResolvedValue(comment("comment-b"));
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const turn = () => {
    const element = view.container.querySelector<HTMLElement>('[data-turn="comment:comment-a"]');
    if (element === null) throw new Error("expected comment-a's turn");
    return element;
  };

  try {
    await screen.findByText("Comment A");
    await user.click(within(turn()).getByRole("button", { name: "Reply" }));
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Reply meant for A");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await within(composer).findByText(refusedText);

    await user.click(within(composer).getByRole("button", { name: "Cancel reply" }));
    expect(within(composer).queryByText(/Comment A/)).not.toBeInTheDocument();
    expect(field.value).toBe("Reply meant for A");
    expect(within(composer).queryByText(/This message was written/)).not.toBeInTheDocument();
    await user.click(within(composer).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment.mock.calls.map(([, input]) => input)).toEqual([
      { body: "Reply meant for A", reply_to: "comment-a" },
      { body: "Reply meant for A" },
    ]);
    const [first, retried] = createComment.mock.calls.map(([, , bounds]) => bounds.key);
    expect(retried).not.toBe(first);
  } finally {
    view.unmount();
    createComment.mockRestore();
    stub.restore();
  }
});

test.each([
  ["the one mention", ["planner"]],
  ["every mention", ["planner", "later"]],
])("a Reply to an ordinary comment fills in %s it has now", async (_name, sessions) => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: [
      comment("comment-a", {
        body: `${sessions.map((id) => `[@${id}](dispatch://agent/${id})`).join(" ")} Run the checks.`,
        created_at: "2026-09-20T00:00:00Z",
        mentions: sessions.map((id) => ({
          ...(id === "later" ? { added_at: "2026-10-12T00:30:00Z" } : {}),
          delivery: "steer",
          session_id: id,
          target: `session:${id}`,
        })),
      }),
    ],
  });
  const known = spyOn(api, "getKnownSessions").mockResolvedValue([]);
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    await screen.findByText(/Run the checks\./);
    const turn = view.container.querySelector<HTMLElement>('[data-turn="comment:comment-a"]');
    if (turn === null) throw new Error("expected comment-a's turn");
    await user.click(within(turn).getByRole("button", { name: "Reply" }));
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect([...field.value.matchAll(/dispatch:\/\/agent\/(\w+)/g)].map(([, id]) => id)).toEqual(
      sessions
    );
  } finally {
    view.unmount();
    known.mockRestore();
    stub.restore();
  }
});

function QuoteSelectionControls(): ReactNode {
  useSelectionBarKeys("global");
  return <SelectedWordsBar />;
}

test.each([
  ["Reply", DESKTOP_WIDTH, false],
  ["Quote reply", DESKTOP_WIDTH, false],
  ["q", DESKTOP_WIDTH, false],
  ["q to root", DESKTOP_WIDTH, false],
  ["Quote reply", PHONE_WIDTH, false],
  ["q", PHONE_WIDTH, false],
  ["Quote reply", DESKTOP_WIDTH, true],
  ["q", DESKTOP_WIDTH, true],
  ["Quote reply", PHONE_WIDTH, true],
  ["q", PHONE_WIDTH, true],
] as const)(
  "%s to the second reply in an agent's thread at width %s with deleted root %s names that reply and goes to the thread's agent in the newest mode",
  async (action, width, deletedRoot) => {
    const user = userEvent.setup();
    const restoreViewport = stubViewport(width);
    const target = "session:planner-session";
    const delivered = (delivery: string, created_at: string) => [
      {
        attempt: 1,
        created_at,
        delivery,
        session_id: "planner-session",
        state: "sent",
        target,
      } as never,
    ];
    const stub = stubLists({
      comments: [
        comment("comment-a", {
          body: "Run the checks.",
          created_at: "2026-09-20T00:00:00Z",
          deliveries: delivered("steer", "2026-09-20T00:00:00Z"),
          addressed_to: target,
          ...(deletedRoot ? { deleted_at: "2026-09-20T03:00:00Z", deleted_by: alice } : {}),
          mentions: [{ delivery: "steer", session_id: "planner-session", target }],
        }),
        comment("comment-b", {
          body: "The slow ones too.",
          created_at: "2026-09-20T01:00:00Z",
          deliveries: delivered("btw", "2026-09-20T01:00:00Z"),
          reply_to: "comment-a",
        }),
        comment("comment-c", {
          author: { id: "planner-session", kind: "session" },
          body: "All of them?",
          created_at: "2026-09-20T02:00:00Z",
          reply_to: "comment-a",
        }),
      ],
    });
    const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
    const view = render(
      <>
        {tab({ "CORE-1": issueState() }, true, newQueryClient())}
        <QuoteSelectionControls />
      </>
    );
    try {
      const turn = await screen.findByTestId("margin-comment-comment-a");
      await user.click(
        within(turn.closest("[data-turn]") as HTMLElement).getByRole("button", {
          name: "Expand thread",
        })
      );
      const scope =
        width === PHONE_WIDTH ? await screen.findByRole("dialog", { name: "Thread" }) : turn;
      let words = await within(scope).findByText("All of them?");
      const reply = words.closest<HTMLElement>("[data-reply]");
      if (reply === null) throw new Error("expected the agent's reply in the card");
      act(() => within(reply).getByRole("button", { name: "Reply" }).focus());
      if (action === "Reply") {
        await user.click(within(reply).getByRole("button", { name: "Reply" }));
      } else if (action === "q to root") {
        await user.click(within(reply).getByRole("button", { name: "Reply" }));
        words = within(scope).getByText("Run the checks.");
        act(() => within(reply).getByRole("button", { name: "Reply" }).focus());
      }
      if (action !== "Reply") {
        const range = document.createRange();
        range.selectNodeContents(words);
        act(() => {
          const selection = window.getSelection();
          selection?.removeAllRanges();
          selection?.addRange(range);
          document.dispatchEvent(new Event("selectionchange"));
        });
        if (action !== "Quote reply") await user.keyboard("q");
        else
          await user.click(
            await screen.findByRole("button", { name: /^Quote reply/ }, { timeout: 2000 })
          );
      }
      const composer =
        width === PHONE_WIDTH
          ? within(scope).getByRole("form", { name: "Comment composer" })
          : dockedComposer();
      const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      await waitFor(
        () =>
          expect(field.value).toBe(
            action === "Reply"
              ? ""
              : action === "q to root"
                ? "> Run the checks.\n\n"
                : "> All of them?\n\n"
          ),
        { timeout: 2000 }
      );
      await user.click(field);
      await user.paste("Yes.");
      await user.click(within(composer).getByRole("button", { name: "Send" }));
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      expect(createComment.mock.calls[0]?.[1]).toEqual({
        body:
          action === "Reply"
            ? "Yes."
            : action === "q to root"
              ? "> Run the checks.\n\nYes."
              : "> All of them?\n\nYes.",
        delivery: "btw",
        mentions: [{ target }],
        reply_to: action === "q to root" ? "comment-a" : "comment-c",
      });
    } finally {
      view.unmount();
      createComment.mockRestore();
      stub.restore();
      restoreViewport();
      window.getSelection()?.removeAllRanges();
    }
  }
);

test("a Reply on a later post of a thread puts its card's own reply box away", async () => {
  const user = userEvent.setup();
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const stub = stubLists({
    comments: [
      comment("comment-a", {
        body: "Run the checks.",
        created_at: "2026-09-20T00:00:00Z",
        moved: true,
      }),
      comment("comment-b", {
        body: "All of them?",
        created_at: "2026-09-20T01:00:00Z",
        reply_to: "comment-a",
      }),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const card = await screen.findByTestId("margin-comment-comment-a");
    const turn = card.closest<HTMLElement>("[data-turn]");
    if (turn === null) throw new Error("expected comment-a's turn");
    await user.click(within(turn).getByRole("button", { name: "Expand thread" }));
    const ownBox = () => within(turn).queryByRole("form", { name: "Comment composer" });
    await waitFor(() => expect(ownBox()).not.toBeNull());
    const words = await within(card).findByText("All of them?");
    const reply = words.closest<HTMLElement>("[data-reply]");
    if (reply === null) throw new Error("expected comment-b in the card");
    await user.click(within(reply).getByRole("button", { name: "Reply" }));
    await waitFor(() => expect(dockedComposer().textContent).toContain("All of them?"));
    expect(ownBox()).toBeNull();
  } finally {
    view.unmount();
    stub.restore();
    restoreViewport();
  }
});

test("a Reply in the thread of an old message whose mention only an edit gave names nobody", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: [
      comment("comment-a", {
        body: "Run the checks.",
        created_at: "2026-09-20T00:00:00Z",
        moved: true,
        mentions: [
          {
            added_at: "2026-10-12T00:30:00Z",
            delivery: "steer",
            session_id: "later",
            target: "session:later",
          },
        ],
      }),
    ],
  });
  const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    await screen.findByText("Run the checks.");
    const turn = view.container.querySelector<HTMLElement>('[data-turn="comment:comment-a"]');
    if (turn === null) throw new Error("expected comment-a's turn");
    await user.click(within(turn).getByRole("button", { name: "Reply" }));
    const composer = screen.getByRole("form", { name: "Comment composer" });
    await user.click(within(composer).getByRole("textbox", { name: "Comment" }));
    await user.paste("Ship it.");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.slice(0, 2)).toEqual([
      "CORE-1",
      { body: "Ship it.", reply_to: "comment-a" },
    ]);
  } finally {
    view.unmount();
    createComment.mockRestore();
    stub.restore();
  }
});

test("a reply into an agent thread that begins with /btw goes as BTW to the mention the root was written with", async () => {
  const user = userEvent.setup();
  const target = "session:planner-session";
  const stub = stubLists({
    comments: [
      comment("comment-a", {
        body: "Run the checks.",
        created_at: "2026-09-20T00:00:00Z",
        addressed_to: target,
        moved: true,
        mentions: [
          { delivery: "steer", session_id: "planner-session", target },
          {
            added_at: "2026-10-12T00:30:00Z",
            delivery: "steer",
            session_id: "later",
            target: "session:later",
          },
        ],
      }),
    ],
  });
  const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    await screen.findByText("Run the checks.");
    const turn = view.container.querySelector<HTMLElement>('[data-turn="comment:comment-a"]');
    if (turn === null) throw new Error("expected comment-a's turn");
    await user.click(within(turn).getByRole("button", { name: "Reply" }));
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(field.value, "the box wrote the root's mention in front of the words").toBe("");
    await user.click(field);
    await user.paste("/btw Ship it.");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.slice(0, 2)).toEqual([
      "CORE-1",
      { body: "Ship it.", delivery: "btw", mentions: [{ target }], reply_to: "comment-a" },
    ]);
  } finally {
    view.unmount();
    createComment.mockRestore();
    stub.restore();
  }
});

// If this test fails because it is brittle, delete it.
test("a plain reply into an agent thread goes in the mode of the newest delivery between the two", async () => {
  const user = userEvent.setup();
  const target = "session:planner-session";
  const delivered = (delivery: string, created_at: string) => [
    {
      attempt: 1,
      created_at,
      delivery,
      session_id: "planner-session",
      state: "sent",
      target,
    } as never,
  ];
  const stub = stubLists({
    comments: [
      comment("comment-a", {
        body: "Run the checks.",
        created_at: "2026-09-20T00:00:00Z",
        deliveries: delivered("steer", "2026-09-20T00:00:00Z"),
        addressed_to: target,
        mentions: [{ delivery: "steer", session_id: "planner-session", target }],
      }),
      comment("comment-b", {
        body: "The slow ones too.",
        created_at: "2026-09-20T01:00:00Z",
        deliveries: delivered("btw", "2026-09-20T01:00:00Z"),
        reply_to: "comment-a",
      }),
    ],
  });
  const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    await screen.findByText("Run the checks.");
    const turn = view.container.querySelector<HTMLElement>('[data-turn="comment:comment-a"]');
    if (turn === null) throw new Error("expected comment-a's turn");
    await user.click(within(turn).getAllByRole("button", { name: "Reply" })[0] as HTMLElement);
    const composer = screen.getByRole("form", { name: "Comment composer" });
    await user.click(within(composer).getByRole("textbox", { name: "Comment" }));
    await user.paste("Ship it.");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.[1]).toEqual({
      body: "Ship it.",
      delivery: "btw",
      mentions: [{ target }],
      reply_to: "comment-a",
    });
  } finally {
    view.unmount();
    createComment.mockRestore();
    stub.restore();
  }
});

test("the docked composer's Cancel reply pressed from the keyboard hands the focus to its field, and the key still held writes nothing there", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const stub = stubLists({
    comments: [comment("comment-a", { body: "Comment A", created_at: "2026-09-20T00:00:00Z" })],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    await screen.findByText("Comment A");
    const turn = view.container.querySelector<HTMLElement>('[data-turn="comment:comment-a"]');
    if (turn === null) throw new Error("expected comment-a's turn");
    const reply = within(turn).getByRole("button", { name: "Reply" });
    act(() => reply.focus());
    await user.keyboard("{Enter}");
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const cancel = within(composer).getByRole("button", { name: "Cancel reply" });
    act(() => cancel.focus());
    await user.keyboard("{Enter>}");
    await waitFor(() => expect(cancel.isConnected).toBe(false));
    await afterFrameAndTasks();
    expect({
      onBody: document.activeElement === document.body,
      onField: document.activeElement === field,
    }).toEqual({ onBody: false, onField: true });
    const writes = (repeat: boolean) =>
      field.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", repeat })
      );
    expect(writes(true)).toBe(false);
    await user.keyboard("{/Enter}");
    expect(writes(false)).toBe(true);
  } finally {
    view.unmount();
    stub.restore();
    stopFocusFixup();
  }
});

function phoneOverCommentA(
  createComment: Mock<typeof api.createComment>,
  queryClient = newQueryClient()
) {
  const restoreViewport = stubViewport(PHONE_WIDTH);
  const stub = stubLists({
    comments: [comment("comment-a", { body: "Comment A", created_at: "2026-09-20T00:00:00Z" })],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  return {
    restore: () => {
      view.unmount();
      createComment.mockRestore();
      stub.restore();
      restoreViewport();
    },
    turn: () => {
      const element = view.container.querySelector<HTMLElement>('[data-turn="comment:comment-a"]');
      if (element === null) throw new Error("expected comment-a's turn");
      return element;
    },
  };
}

async function writeInThread(
  user: UserEvent,
  turn: HTMLElement,
  body: string
): Promise<HTMLElement> {
  await user.click(within(turn).getByRole("button", { name: "Reply" }));
  const dialog = await screen.findByRole("dialog", { name: "Thread" });
  const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
  await user.clear(field);
  await user.click(field);
  await user.paste(body);
  return dialog;
}

async function closeThreadComposer(
  user: UserEvent,
  dialog: HTMLElement,
  button: string | null
): Promise<HTMLTextAreaElement> {
  const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
  const control = button === null ? field : within(dialog).getByRole("button", { name: button });
  act(() => control.focus());
  await user.keyboard(button === null ? "{Escape}" : "{Enter}");
  return field;
}

test("Comment hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const sent = Promise.withResolvers<Comment>();
  const answer = comment("reply-a", { reply_to: "comment-a" });
  const create = spyOn(api, "createComment").mockReturnValue(sent.promise);
  const phone = phoneOverCommentA(create);
  try {
    await screen.findByText("Comment A");
    const dialog = await writeInThread(user, phone.turn(), "A reply");
    const field = within(dialog).getByRole("textbox", { name: "Comment" });
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect(create).toHaveBeenCalledTimes(1);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(field);
    await act(async () => sent.resolve(answer));
    await waitFor(() => expect(field).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect<(Element | null)[]>(within(dialog).getAllByRole("button")).toContain(
      document.activeElement
    );
  } finally {
    sent.resolve(answer);
    phone.restore();
    stopFocusFixup();
  }
});

test("on a phone, a thread reply refused is posted as a new comment from the docked composer after Cancel reply", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }))
    .mockResolvedValue(comment("comment-b"));
  const phone = phoneOverCommentA(createComment);

  try {
    await screen.findByText("Comment A");
    const dialog = await writeInThread(user, phone.turn(), "Reply meant for A");
    await user.click(within(dialog).getByRole("button", { name: "Send" }));
    await within(dialog).findByText(refusedText);

    await user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
    expect(within(dialog).queryByRole("textbox", { name: "Comment" })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Back" }));
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(field.value).toBe("Reply meant for A");
    expect(within(composer).getByText(refusedText)).toBeTruthy();
    expect(within(composer).queryByText(/Comment A/)).not.toBeInTheDocument();
    expect(within(composer).queryByText(/This message was written/)).not.toBeInTheDocument();
    expect(createComment).toHaveBeenCalledTimes(1);

    await user.click(within(composer).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment.mock.calls.map(([, input]) => input)).toEqual([
      { body: "Reply meant for A", reply_to: "comment-a" },
      { body: "Reply meant for A" },
    ]);
    const [first, retried] = createComment.mock.calls.map(([, , bounds]) => bounds.key);
    expect(retried).not.toBe(first);
  } finally {
    phone.restore();
  }
});

test("on a phone, a thread reply never sent is the docked composer's draft after Cancel reply", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(comment("comment-b"));
  const phone = phoneOverCommentA(createComment);

  try {
    await screen.findByText("Comment A");
    const dialog = await writeInThread(user, phone.turn(), "Reply never sent");

    await user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
    expect(within(dialog).queryByRole("textbox", { name: "Comment" })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Back" }));
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(field.value).toBe("Reply never sent");
    expect(within(composer).queryByText(/Comment A/)).not.toBeInTheDocument();
    expect(createComment).not.toHaveBeenCalled();

    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls.map(([, input]) => input)).toEqual([
      { body: "Reply never sent" },
    ]);
  } finally {
    phone.restore();
  }
});

test("on a phone, Cancel reply over a docked draft of its own keeps both, and the comment's Reply brings the thread reply back", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockRejectedValueOnce(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const phone = phoneOverCommentA(createComment);

  try {
    await screen.findByText("Comment A");
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const docked = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(docked);
    await user.paste("Docked draft");
    let dialog = await writeInThread(user, phone.turn(), "Reply meant for A");
    await user.click(within(dialog).getByRole("button", { name: "Send" }));
    await within(dialog).findByText(refusedText);

    await user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
    expect(within(dialog).queryByRole("textbox", { name: "Comment" })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Back" }));
    expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument();
    expect(docked.value).toBe("Docked draft");
    expect(within(composer).queryByText(refusedText)).not.toBeInTheDocument();
    expect(within(composer).getByRole("status").textContent).toBe(
      "Your reply to the comment by alice is kept. Press Reply on that comment to go on with it."
    );

    await user.click(within(phone.turn()).getByRole("button", { name: "Reply" }));
    dialog = await screen.findByRole("dialog", { name: "Thread" });
    expect(
      within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value
    ).toBe("Reply meant for A");
    expect(within(dialog).getByText(refusedText)).toBeTruthy();
    expect(docked.value).toBe("Docked draft");
    expect(within(composer).queryByText(/is kept/)).not.toBeInTheDocument();
    expect(createComment).toHaveBeenCalledTimes(1);
  } finally {
    phone.restore();
  }
});

const stoppedText = STOPPED_NOTES.comment;

const threadComposerKey: MutationKey = ["conversation-composer", "CORE-1", "phone-thread"];
const cardReplyKey = threadReplySendKey(["conversation-composer", "CORE-1"], "comment-a");

const commentAReply = {
  actor: alice,
  excerpt: "Comment A",
  id: "comment-a",
  parentKind: "comment",
} as const;

for (const held of ["typed", "refused", "stopped"] as const) {
  test(`on a phone, a thread reply ${heldDraftWords[held]} comes back with the comment's Reply after Back`, async () => {
    const user = userEvent.setup();
    const createComment = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
    );
    const queryClient = newQueryClient();
    const body = `Reply ${heldDraftWords[held]}, then Back`;
    if (held === "stopped") {
      await stopReplySend(queryClient, createComment, threadComposerKey, body, commentAReply);
    }
    const phone = phoneOverCommentA(createComment, queryClient);
    const reply = async () => {
      await user.click(within(phone.turn()).getByRole("button", { name: "Reply" }));
      return screen.findByRole("dialog", { name: "Thread" });
    };

    try {
      await screen.findByText("Comment A");
      let dialog: HTMLElement;
      if (held === "stopped") {
        dialog = await reply();
        expect(within(dialog).getByText(stoppedText)).toBeTruthy();
      } else {
        dialog = await writeInThread(user, phone.turn(), body);
        if (held === "refused") {
          await user.click(within(dialog).getByRole("button", { name: "Send" }));
          await within(dialog).findByText(refusedText);
        }
      }
      const sent = createComment.mock.calls.length;
      await user.click(within(dialog).getByRole("button", { name: "Back" }));
      expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument();

      dialog = await reply();
      expect({
        refusal: within(dialog).queryByText(refusedText) !== null,
        stopped: within(dialog).queryByText(stoppedText) !== null,
        text: within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value,
      }).toEqual({ refusal: held === "refused", stopped: held === "stopped", text: body });
      expect(createComment).toHaveBeenCalledTimes(sent);
    } finally {
      phone.restore();
    }
  });
}

test.each(["Cancel reply", "Escape in the field", "Discard draft after a stopped Send"] as const)(
  "on a phone, the thread composer's %s pressed from the keyboard hands the focus to the thread view's Reply",
  async (close) => {
    const user = userEvent.setup();
    const createComment = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
    );
    const queryClient = newQueryClient();
    const body = "A reply the reader closes";
    const stopped = close === "Discard draft after a stopped Send";
    if (stopped) {
      await stopReplySend(queryClient, createComment, threadComposerKey, body, commentAReply);
    }
    const phone = phoneOverCommentA(createComment, queryClient);
    try {
      await screen.findByText("Comment A");
      let dialog: HTMLElement;
      if (stopped) {
        await user.click(within(phone.turn()).getByRole("button", { name: "Reply" }));
        dialog = await screen.findByRole("dialog", { name: "Thread" });
        await within(dialog).findByText(stoppedText);
      } else {
        dialog = await writeInThread(user, phone.turn(), body);
      }
      const field = await closeThreadComposer(
        user,
        dialog,
        close === "Escape in the field" ? null : stopped ? "Discard draft" : close
      );
      await waitFor(() => expect(field.isConnected).toBe(false));
      await afterFrameAndTasks();
      expect({
        composer: field.isConnected,
        onBody: document.activeElement === document.body,
        onReply: document.activeElement === within(dialog).getByRole("button", { name: "Reply" }),
      }).toEqual({ composer: false, onBody: false, onReply: true });
    } finally {
      phone.restore();
    }
  }
);

test.each([
  ["comment-c", false, false],
  ["comment-a", false, false],
  ["comment-c", true, false],
  ["comment-c", true, true],
] as const)(
  "on a phone, closing a composer opened from %s returns focus to that post's Reply with a kept draft %s and a refused quote of the first post %s",
  async (postId, kept, quoted) => {
    const user = userEvent.setup();
    const queryClient = newQueryClient();
    const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
    if (kept) {
      await stopReplySend(
        queryClient,
        createComment,
        threadComposerKey,
        "A reply kept for the first reply",
        {
          actor: alice,
          excerpt: "The slow ones too.",
          id: "comment-b",
          parentKind: "comment",
          root: "comment-a",
          thread: { delivery: "steer", target: "session:planner-session" },
        }
      );
    }
    const restoreViewport = stubViewport(PHONE_WIDTH);
    const stub = stubLists({
      comments: [
        comment("comment-a", {
          addressed_to: "session:planner-session",
          body: "Run the checks.",
        }),
        comment("comment-b", {
          body: "The slow ones too.",
          created_at: "2026-09-20T01:00:00Z",
          reply_to: "comment-a",
        }),
        comment("comment-c", {
          author: { id: "planner-session", kind: "session" },
          body: "All of them?",
          created_at: "2026-09-20T02:00:00Z",
          reply_to: "comment-a",
        }),
      ],
    });
    const view = render(
      <>
        {tab({ "CORE-1": issueState() }, true, queryClient)}
        <QuoteSelectionControls />
      </>
    );
    try {
      await screen.findByText("Run the checks.");
      await user.click(screen.getByRole("button", { name: "Expand thread" }));
      const dialog = await screen.findByRole("dialog", { name: "Thread" });
      await within(dialog).findByText("All of them?");
      const opener = dialog.querySelector<HTMLButtonElement>(`[data-comment-reply="${postId}"]`);
      if (opener === null) throw new Error(`expected ${postId}'s Reply button`);
      await user.click(opener);
      if (quoted) {
        act(() => opener.focus());
        const range = document.createRange();
        range.selectNodeContents(within(dialog).getByText("Run the checks."));
        act(() => {
          const selection = window.getSelection();
          selection?.removeAllRanges();
          selection?.addRange(range);
          document.dispatchEvent(new Event("selectionchange"));
        });
        await user.keyboard("q");
        expect(
          within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value
        ).toBe("A reply kept for the first reply");
      }
      const field = await closeThreadComposer(user, dialog, kept ? "Discard draft" : null);
      await waitFor(() => expect(field.isConnected).toBe(false));
      await afterFrameAndTasks();
      expect(opener).toHaveFocus();
    } finally {
      view.unmount();
      stub.restore();
      createComment.mockRestore();
      restoreViewport();
      window.getSelection()?.removeAllRanges();
    }
  }
);

test("on a phone, the thread composer's Escape pressed from the keyboard while a send of the tab's holds the thread view's Reply hands the focus to Back", async () => {
  const user = userEvent.setup();
  const docked = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockImplementation(() => docked.promise);
  const phone = phoneOverCommentA(createComment);
  try {
    await screen.findByText("Comment A");
    await user.click(within(phone.turn()).getByRole("button", { name: "Reply" }));
    let dialog = await screen.findByRole("dialog", { name: "Thread" });
    await user.click(within(dialog).getByRole("button", { name: "Back" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument()
    );
    const composer = screen.getByRole("form", { name: "Comment composer" });
    await user.click(within(composer).getByRole("textbox", { name: "Comment" }));
    await user.paste("A message of the tab's");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));

    await user.click(within(phone.turn()).getByRole("button", { name: "Expand thread" }));
    dialog = await screen.findByRole("dialog", { name: "Thread" });
    const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const back = within(dialog).getByRole<HTMLButtonElement>("button", { name: "Back" });
    expect({
      back: heldNotDisabled(back, "Back"),
      reply: within(dialog).getByRole("button", { name: "Reply" }).getAttribute("aria-disabled"),
    }).toEqual({ back: false, reply: "true" });
    act(() => field.focus());

    await user.keyboard("{Escape}");
    await waitFor(() => expect(field.isConnected).toBe(false));
    await afterFrameAndTasks();
    expect({
      onBack: document.activeElement === back,
      onBody: document.activeElement === document.body,
    }).toEqual({ onBack: true, onBody: false });
  } finally {
    await act(async () => {
      docked.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }));
      await docked.promise.catch(() => {});
    });
    phone.restore();
  }
});

test("on a phone, the thread composer's Retry pressed from the keyboard hands the focus on when the reply's landing takes the composer away", async () => {
  const user = userEvent.setup();
  const landing = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }))
    .mockImplementation(() => landing.promise);
  const phone = phoneOverCommentA(createComment);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    await screen.findByText("Comment A");
    const dialog = await writeInThread(user, phone.turn(), "A reply sent again");
    await user.click(within(dialog).getByRole("button", { name: "Send" }));
    const retry = await within(dialog).findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    const send = within(dialog).getByRole("button", { name: "Sending…" });
    await afterFrameAndTasks();
    expect(send).toHaveFocus();
    await act(async () =>
      landing.resolve(comment("reply-1", { body: "A reply sent again", reply_to: "comment-a" }))
    );
    await waitFor(() => expect(send).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(within(dialog).getByRole("button", { name: "Pin" }));
  } finally {
    landing.resolve(comment("reply-1", { body: "A reply sent again", reply_to: "comment-a" }));
    phone.restore();
    stopFocusFixup();
  }
});

test("on a phone, the thread composer's Escape pressed from the keyboard while the thread card's own reply holds Reply and Back hands the focus to the thread's list", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment");
  const queryClient = newQueryClient();
  await stopReplySend(
    queryClient,
    createComment,
    threadComposerKey,
    "A reply the reader closes",
    commentAReply
  );
  const cardReply = Promise.withResolvers<Comment>();
  createComment.mockImplementation(() => cardReply.promise);
  act(() => {
    heldSends(queryClient).send(cardReplyKey, sentRequest("The card's own reply", commentAReply));
  });
  const phone = phoneOverCommentA(createComment, queryClient);
  try {
    await screen.findByText("Comment A");
    await user.click(within(phone.turn()).getByRole("button", { name: "Expand thread" }));
    const dialog = await screen.findByRole("dialog", { name: "Thread" });
    await within(dialog).findByText(stoppedText);
    const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const back = within(dialog).getByRole<HTMLButtonElement>("button", { name: "Back" });
    expect({
      back: heldNotDisabled(back, "Back"),
      reply: within(dialog).getByRole("button", { name: "Reply" }).getAttribute("aria-disabled"),
    }).toEqual({ back: true, reply: "true" });
    expect(back).toHaveAttribute("aria-busy", "true");
    await user.click(back);
    expect(screen.getByRole("dialog", { name: "Thread" })).toBe(dialog);
    act(() => field.focus());

    await user.keyboard("{Escape}");
    await waitFor(() => expect(field.isConnected).toBe(false));
    await afterFrameAndTasks();
    expect({
      onBody: document.activeElement === document.body,
      onList: document.activeElement === dialog.querySelector(":scope > ol"),
    }).toEqual({ onBody: false, onList: true });
  } finally {
    await act(async () => {
      cardReply.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }));
      await cardReply.promise.catch(() => {});
    });
    phone.restore();
  }
});

test.each(["Escape in the field", "Cancel reply"] as const)(
  "on a phone, the thread composer's %s pressed from the keyboard over a docked draft of its own puts the reply away and hands the focus to the thread view's Reply",
  async (close) => {
    const user = userEvent.setup();
    const createComment = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
    );
    const phone = phoneOverCommentA(createComment);
    try {
      await screen.findByText("Comment A");
      const composer = screen.getByRole("form", { name: "Comment composer" });
      const docked = within(composer).getByRole<HTMLTextAreaElement>("textbox", {
        name: "Comment",
      });
      await user.click(docked);
      await user.paste("Docked draft");
      const dialog = await writeInThread(user, phone.turn(), "Reply meant for A");
      const field = await closeThreadComposer(
        user,
        dialog,
        close === "Escape in the field" ? null : close
      );
      await waitFor(() => expect(field.closest("[hidden]")).not.toBeNull());
      await afterFrameAndTasks();
      expect({
        docked: docked.value,
        kept: field.isConnected,
        onBody: document.activeElement === document.body,
        onReply: document.activeElement === within(dialog).getByRole("button", { name: "Reply" }),
      }).toEqual({ docked: "Docked draft", kept: true, onBody: false, onReply: true });
    } finally {
      phone.restore();
    }
  }
);

for (const held of ["typed", "refused", "stopped"] as const) {
  test(`on a phone, the thread card's own reply ${heldDraftWords[held]} comes back in its thread after Back`, async () => {
    const user = userEvent.setup();
    const createComment = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
    );
    const queryClient = newQueryClient();
    const body = `Card reply ${heldDraftWords[held]}, then Back`;
    if (held === "stopped") {
      await stopReplySend(queryClient, createComment, cardReplyKey, body, commentAReply);
    }
    const phone = phoneOverCommentA(createComment, queryClient);
    const openThread = async () => {
      await user.click(within(phone.turn()).getByRole("button", { name: "Expand thread" }));
      return screen.findByRole("dialog", { name: "Thread" });
    };

    try {
      await screen.findByText("Comment A");
      let dialog = await openThread();
      const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      if (held === "stopped") {
        expect(within(dialog).getByText(stoppedText)).toBeTruthy();
      } else {
        await user.click(field);
        await user.paste(body);
        if (held === "refused") {
          const form = field.closest("form");
          if (form === null) throw new Error("expected the card's reply form");
          await user.click(within(form).getByRole("button", { name: "Send" }));
          await within(dialog).findByText(refusedText);
        }
      }
      const sent = createComment.mock.calls.length;
      await user.click(within(dialog).getByRole("button", { name: "Back" }));
      expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument();

      dialog = await openThread();
      expect({
        refusal: within(dialog).queryByText(refusedText) !== null,
        stopped: within(dialog).queryByText(stoppedText) !== null,
        text: within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value,
      }).toEqual({ refusal: held === "refused", stopped: held === "stopped", text: body });
      expect(createComment).toHaveBeenCalledTimes(sent);
    } finally {
      phone.restore();
    }
  });
}

test(
  "Jump to latest counts the unread conversations the filter leaves on the page",
  withScrollY(async () => {
    const user = userEvent.setup();
    const layout = installScrollLayoutMocks();
    const stub = stubLists({
      comments: [
        comment("comment-1", { body: "An open comment", created_at: "2026-09-20T00:00:00Z" }),
        comment("comment-2", {
          body: "A resolved comment",
          created_at: "2026-09-20T00:05:00Z",
          resolved: true,
          resolved_at: "2026-09-20T00:06:00Z",
          resolved_by: alice,
        }),
      ],
      unread: [headEvent(9, "2026-09-20T00:05:00Z")],
    });
    const queryClient = newQueryClient();
    const view = render(tab({ "CORE-1": issueState([], 3) }, true, queryClient));

    try {
      await screen.findByText("A resolved comment");
      await waitFor(() => expect(window.scrollY).toBe(RESTING_SCROLL_Y));
      Object.defineProperty(window, "scrollY", {
        configurable: true,
        value: 4_500,
        writable: true,
      });
      act(() => {
        window.dispatchEvent(new Event("scroll"));
      });
      expect((await screen.findByTestId("jump-to-latest")).textContent).toBe(
        "Jump to latest · 1 new"
      );

      const filters = screen.getByRole("group", { name: "Conversations" });
      await user.click(within(filters).getByRole("button", { name: "Open" }));
      await waitFor(() => expect(screen.queryByText("A resolved comment")).not.toBeInTheDocument());

      expect(screen.getByTestId("jump-to-latest").textContent).toBe("Jump to latest");
    } finally {
      view.unmount();
      layout.restore();
      stub.restore();
    }
  })
);

test(
  "Jump to latest pressed with Enter leaves the focus on the newest turn it scrolls to",
  withScrollY(async () => {
    const user = userEvent.setup();
    const layout = installScrollLayoutMocks();
    const before = comment("comment-1", {
      body: "The comment before",
      created_at: "2026-09-20T00:00:00Z",
    });
    const stub = stubLists({ comments: [before], unread: [] });
    const queryClient = newQueryClient();
    const view = render(tab({ "CORE-1": issueState([], 3) }, true, queryClient));

    try {
      await screen.findByText("The comment before");
      await waitFor(() => expect(window.scrollY).toBe(RESTING_SCROLL_Y));
      Object.defineProperty(window, "scrollY", {
        configurable: true,
        value: 4_500,
        writable: true,
      });
      act(() => {
        window.dispatchEvent(new Event("scroll"));
      });
      const jump = await screen.findByTestId("jump-to-latest");
      act(() => jump.focus());
      stub.lists.comments = [
        comment("comment-2", { body: "The newest comment", created_at: "2026-09-20T00:05:00Z" }),
        before,
      ];
      await act(() => queryClient.invalidateQueries({ queryKey: ["comments", "CORE-1"] }));
      await screen.findByText("The newest comment");
      expect(document.activeElement).toBe(jump);

      await user.keyboard("{Enter}");
      expect(window.scrollY).toBe(RESTING_SCROLL_Y);
      act(() => {
        window.dispatchEvent(new Event("scroll"));
      });
      await waitFor(() => expect(jump.isConnected).toBe(false));

      expect(document.activeElement?.getAttribute("data-turn")).toBe("comment:comment-2");
      expect(window.scrollY).toBe(RESTING_SCROLL_Y);
    } finally {
      view.unmount();
      layout.restore();
      stub.restore();
    }
  })
);

async function theLookupAnswers(known: Mock<typeof api.getKnownSessions>): Promise<void> {
  await waitFor(() => expect(known).toHaveBeenCalled());
  await act(async () => {
    await known.mock.results[0]?.value;
  });
}

test.each([
  ["[@Planner](dispatch://agent/worker-session)", "Planner"],
  ["[**@Plan &amp; Ship**](dispatch://agent/worker-session)", "Plan & Ship"],
])(
  "a queued mention keeps its stored label when no session is listed: %s",
  async (mention, title) => {
    const body = `\`[@Wrong](dispatch://agent/worker-session)\` then ${mention} please look.`;
    const stored = {
      ...comment("comment-1", {
        body,
        deliveries: [mentionAttempt({ error: null, state: "queued" })],
      }),
      body_tree: displayTree(body),
    };
    const stub = stubLists({ agents: [], comments: [stored] });
    const known = stubKnownSessions();
    const queryClient = newQueryClient();
    const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
    try {
      await theLookupAnswers(known);
      await waitFor(() =>
        expect(screen.getByRole("list", { name: "Mention deliveries" })).toHaveTextContent(
          `${title} · Queued: ${title} is stopped; it gets the message if it runs again within 72 hours`
        )
      );
    } finally {
      view.unmount();
      stub.restore();
      known.mockRestore();
    }
  }
);

// If this test fails because it is brittle, delete it.
test("a mention's Retry write keeps the stored recipient title when no session is listed", async () => {
  const user = userEvent.setup();
  const body = "[**@Plan &amp; Ship**](dispatch://agent/worker-session) please look.";
  const stored = {
    ...comment("comment-1", {
      body,
      deliveries: [mentionAttempt({ error: "no live session worker" })],
    }),
    body_tree: displayTree(body),
  };
  const stub = stubLists({ agents: [], comments: [stored] });
  const known = stubKnownSessions();
  const answer = Promise.withResolvers<CommentDelivery>();
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  try {
    const list = await screen.findByRole("list", { name: "Mention deliveries" });
    await theLookupAnswers(known);
    await waitFor(() => expect(list).toHaveTextContent("Plan & Ship · failed"));
    await user.click(within(list).getByRole("button", { name: "Retry" }));
    expect(
      writesOf(queryClient)
        .rows()
        .map((write) => write.label)
    ).toEqual([expect.stringContaining("Plan & Ship")]);
    expect(createCommentDelivery).toHaveBeenCalledWith(
      "comment-1",
      "session:worker-session",
      "steer",
      keyedAttempt
    );
  } finally {
    await act(async () =>
      answer.resolve(mentionAttempt({ attempt: 2, error: null, state: "sent" }))
    );
    view.unmount();
    createCommentDelivery.mockRestore();
    stub.restore();
    known.mockRestore();
  }
});

test("a withdrawn mention attempt reads withdrawn", async () => {
  const stub = stubLists({
    agents: [agent("worker-session", "Worker")],
    comments: [
      comment("comment-1", {
        body: "@Worker take a look",
        deliveries: [
          mentionAttempt({ error: null, state: "sent", withdrawn_at: "2026-09-09T00:01:00Z" }),
        ],
        mentions: [
          { delivery: "steer", session_id: "worker-session", target: "session:worker-session" },
        ],
      }),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const list = await screen.findByRole("list", { name: "Mention deliveries" });
    await waitFor(() =>
      expect(list).toHaveTextContent("Worker · A stop withdrew this message before it ran.")
    );
    expect(list).not.toHaveTextContent("sent");
  } finally {
    view.unmount();
    stub.restore();
  }
});

function mentionRows(list: HTMLElement): { buttons: string[]; text: string }[] {
  return within(list)
    .getAllByRole("listitem")
    .map((row) => ({
      buttons: within(row)
        .queryAllByRole("button")
        .map((button) => button.textContent ?? ""),
      text: row.textContent ?? "",
    }));
}

const missed = mentionAttempt({ error: RECEIPT_TIMEOUT_CAUSE });
const reached = mentionAttempt({
  delivery: "btw",
  envelope_id: "envelope-2",
  session_id: "reviewer-session",
  state: "sent",
  target: "session:reviewer-session",
});

test.each([
  ["a comment", {}],
  ["a post that was a message", { moved: true }],
] as const)(
  "the card of %s says what each mention's Retry is and offers its other modes",
  async (_name, kind) => {
    const stub = stubLists({
      agents: [
        agent("worker-session", "Worker", ["aside", "btw", "steer"]),
        agent("reviewer-session", "Reviewer", ["aside", "btw", "steer"]),
      ],
      comments: [comment("comment-1", { ...kind, deliveries: [missed, reached] })],
    });
    const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
    try {
      const list = await screen.findByRole("list", { name: "Mention deliveries" });
      await waitFor(() => expect(list).toHaveTextContent("Worker · failed"));
      const [worker, reviewer] = mentionRows(list);
      expect(worker?.text).toContain(`${RECEIPT_TIMEOUT_CAUSE} ${retryGuidance}`);
      expect(worker?.buttons).toEqual(["Retry", "Use Aside instead", "Use BTW instead"]);
      expect(reviewer?.buttons).toEqual([
        "Send again",
        "Send again as Aside",
        "Send again as Send",
      ]);
    } finally {
      view.unmount();
      stub.restore();
    }
  }
);

test("a mention offers its other modes whatever its latest attempt's state, until its agent has the post", async () => {
  const roles = ["pending", "queued", "withdrawn", "answered", "replied", "taken"] as const;
  const to = (role: (typeof roles)[number], overrides: Partial<CommentDelivery>) =>
    mentionAttempt({
      session_id: `${role}-session`,
      state: "sent",
      target: `role:${role}`,
      ...overrides,
    });
  const stub = stubLists({
    comments: [
      comment("comment-1", {
        deliveries: [
          to("pending", { attempt: 1, error: "no live session", state: "failed" }),
          to("pending", { attempt: 2, session_id: null, state: "pending" }),
          to("queued", { session_id: null, state: "queued" }),
          to("withdrawn", { withdrawn_at: "2026-09-20T00:01:00Z" }),
          to("answered", { reply_id: "comment-9" }),
          to("replied", {}),
          to("taken", { accepted_as: "user_turn" }),
        ],
      }),
      comment("comment-2", {
        author: { id: "replied-session", kind: "session" },
        reply_to: "comment-1",
      }),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const list = await screen.findByRole("list", { name: "Mention deliveries" });
    expect(mentionRows(list).map(({ buttons }) => buttons)).toEqual([
      [],
      ["Use Aside instead", "Use BTW instead"],
      ["Use Aside instead", "Use BTW instead"],
      ["Retry", "Use Aside instead", "Use BTW instead"],
      [],
      [],
      [],
    ]);
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a mention that was sent in a mode its agent no longer takes says so once", async () => {
  const stub = stubLists({
    agents: [agent("reviewer-session", "Reviewer", ["aside", "steer"])],
    comments: [comment("comment-1", { deliveries: [reached] })],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const list = await screen.findByRole("list", { name: "Mention deliveries" });
    await within(list).findByText(wholeText("Reviewer does not support BTW."));
    expect(within(list).getByRole("button", { name: "Send again" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(list).not.toHaveTextContent("no longer supports");
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a mention's other mode its agent does not take is held, and says why, beside one it takes", async () => {
  const stub = stubLists({
    agents: [agent("worker-session", "Worker", ["aside", "steer"])],
    comments: [comment("comment-1", { deliveries: [missed] })],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const list = await screen.findByRole("list", { name: "Mention deliveries" });
    await within(list).findByText(wholeText("Worker does not support BTW."));
    expect(within(list).getByRole("button", { name: "Use BTW instead" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(within(list).getByRole("button", { name: "Use Aside instead" })).not.toHaveAttribute(
      "aria-disabled"
    );
    expect(within(list).getByRole("button", { name: "Retry" })).toBeEnabled();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test.each([
  ["Use Aside instead", "aside"],
  ["Use BTW instead", "btw"],
] as const)(
  "a mention row's %s sends its post again to the attempt's target",
  async (name, mode) => {
    const user = userEvent.setup();
    const stub = stubLists({
      agents: [agent("worker-session", "Worker", ["aside", "btw", "steer"])],
      comments: [
        comment("comment-1", {
          body: "@Worker take a look",
          deliveries: [mentionAttempt({ error: "no live session worker" })],
          mentions: [
            { delivery: "steer", session_id: "worker-session", target: "session:worker-session" },
          ],
        }),
      ],
    });
    const answer = Promise.withResolvers<CommentDelivery>();
    const createCommentDelivery = spyOn(api, "createCommentDelivery").mockReturnValue(
      answer.promise
    );
    const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
    try {
      const list = await screen.findByRole("list", { name: "Mention deliveries" });
      await user.click(await within(list).findByRole("button", { name }));
      expect(createCommentDelivery).toHaveBeenCalledWith(
        "comment-1",
        "session:worker-session",
        mode,
        keyedAttempt
      );
      expect(within(list).queryByRole("button", { name: "Use Send instead" })).toBeNull();
    } finally {
      await act(async () =>
        answer.resolve(mentionAttempt({ attempt: 2, delivery: mode, error: null, state: "sent" }))
      );
      view.unmount();
      createCommentDelivery.mockRestore();
      stub.restore();
    }
  }
);

test("a comment-delivery retry disables when the target no longer advertises the failed mode", async () => {
  const stub = stubLists({
    agents: [agent("worker-session", "Worker")],
    comments: [
      comment("comment-1", {
        body: "@Worker take a look",
        deliveries: [mentionAttempt({ error: `${NO_LIVE_SESSION} worker` })],
        mentions: [
          { delivery: "steer", session_id: "worker-session", target: "session:worker-session" },
        ],
      }),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText(new RegExp(`${NO_LIVE_SESSION} worker`));
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(screen.getByText(wholeText("Worker no longer supports Send."))).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a comment-delivery retry stays offered when the target is known by its record alone and lists no capabilities", async () => {
  const stub = stubLists({
    agents: [{ ...agent("worker-session", "Worker"), from_record: true, state: "unresponsive" }],
    comments: [
      comment("comment-1", {
        body: "@Worker take a look",
        deliveries: [mentionAttempt({ error: `${NO_LIVE_SESSION} worker` })],
        mentions: [
          { delivery: "steer", session_id: "worker-session", target: "session:worker-session" },
        ],
      }),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText(new RegExp(`${NO_LIVE_SESSION} worker`));
    await waitFor(() =>
      expect(
        queryClient.getQueriesData({ queryKey: ["agent-states"] }).map(([, rows]) => rows)
      ).toContainEqual([
        expect.objectContaining({ from_record: true, session_id: "worker-session" }),
      ])
    );
    await act(async () => {});
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.queryByText(/no longer supports Send/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a change of the delivery targets' rows draws no text of a comment or its replies", async () => {
  const user = userEvent.setup();
  const refused = { delivery: "steer", error: "planner refused", state: "failed" } as const;
  const stub = stubLists({
    agents: [agent("s1", "Planner", ["btw"])],
    comments: movedThreads([
      thread(message("message-1", { deliveries: [attempt(refused)], target: "session:s1" }), [
        message("reply-1", {
          created_at: "2026-09-09T00:01:00Z",
          deliveries: [attempt({ ...refused, message_id: "reply-1" })],
          in_reply_to: "message-1",
        }),
      ]),
    ]),
  });
  const bodies = spyOn(postBody, "PostBody");
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    const unsupported = wholeText("Planner no longer supports Send.");
    await waitFor(() => expect(screen.getAllByText(unsupported)).toHaveLength(2));
    await screen.findByText("Body of reply-1");
    bodies.mockClear();

    stub.lists.agents = [agent("s1", "Planner", ["btw", "steer"])];
    await act(() => queryClient.invalidateQueries({ queryKey: ["agent-states"] }));
    await waitFor(() => expect(screen.queryAllByText(unsupported)).toHaveLength(0));
    expect(
      screen.getAllByRole("button", { name: "Retry" }).map((b) => b.hasAttribute("aria-disabled"))
    ).toEqual([false, false]);
    expect(bodies, "the message's text and its reply's are not drawn again").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    bodies.mockRestore();
    stub.restore();
  }
});

test("a comment-delivery retry to a role target checks the role's current live holder, not the old one", async () => {
  const holder = agent("new-reviewer-session", "New reviewer");
  const stub = stubLists({
    agents: [{ ...holder, roles: ["reviewer"] }],
    comments: [
      comment("comment-1", {
        body: "@reviewer take a look",
        deliveries: [
          mentionAttempt({
            error: `${NO_LIVE_SESSION} reviewer`,
            session_id: "old-reviewer-session",
            target: "role:reviewer",
          }),
        ],
        mentions: [{ delivery: "steer", session_id: null, target: "role:reviewer" }],
      }),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText(new RegExp(`${NO_LIVE_SESSION} reviewer`));
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(screen.getByText(/role:reviewer no longer supports Send\./)).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("Retry of a delivery keeps the focus while the retry runs", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    agents: [agent("worker-session", "Worker", ["steer"])],
    comments: [
      comment("comment-1", {
        body: "@Worker take a look",
        deliveries: [mentionAttempt({ error: "no live session worker" })],
      }),
    ],
  });
  const answer = Promise.withResolvers<CommentDelivery>();
  const retry = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const button = await screen.findByRole("button", { name: "Retry" });
    await pressHeld(user, button, { name: "Retry", sent: () => retry.mock.calls.length });
    expect(button).toHaveTextContent("Retrying…");
    expect(button).toHaveAttribute("aria-busy", "true");
  } finally {
    await act(async () =>
      answer.resolve(mentionAttempt({ attempt: 2, error: null, state: "sent" }))
    );
    view.unmount();
    retry.mockRestore();
    stub.restore();
  }
});

test("Collapse thread keeps the focus and the thread open while the thread's reply is out", async () => {
  const user = userEvent.setup();
  const queryClient = newQueryClient();
  const stub = stubLists({ comments: [comment("comment-a")] });
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValue(answer.promise);
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    const collapse = screen.getByRole<HTMLButtonElement>("button", { name: "Collapse thread" });
    expect(heldNotDisabled(collapse, "Collapse thread")).toBe(false);
    act(() => collapse.focus());
    act(() => {
      heldSends(queryClient).send(cardReplyKey, sentRequest("A reply", commentAReply));
    });
    expect(heldNotDisabled(collapse, "Collapse thread")).toBe(true);
    expect(collapse).toHaveAttribute("aria-busy", "true");
    await afterFrameAndTasks();
    expect(collapse).toHaveFocus();
    await user.keyboard("{Enter}");
    await user.click(collapse);
    expect(collapse).toHaveAttribute("aria-expanded", "true");
    expect(collapse).toHaveTextContent("Collapse thread");

    await act(async () => answer.resolve(comment("reply-1", { reply_to: "comment-a" })));
    await waitFor(() => expect(heldNotDisabled(collapse, "Collapse thread")).toBe(false));
    await user.click(collapse);
    expect(collapse).toHaveAttribute("aria-expanded", "false");
  } finally {
    answer.resolve(comment("reply-1", { reply_to: "comment-a" }));
    view.unmount();
    stopFocusFixup();
    createComment.mockRestore();
    stub.restore();
  }
});

test("a comment-delivery retry guards a same-tick double click to exactly one attempt", async () => {
  const stub = stubLists({
    agents: [agent("worker-session", "Worker", ["steer"])],
    comments: [
      comment("comment-1", {
        body: "@Worker take a look",
        deliveries: [mentionAttempt({ error: `${NO_LIVE_SESSION} worker` })],
      }),
    ],
  });
  const queryClient = newQueryClient();
  let sends = 0;
  const { promise, resolve } = Promise.withResolvers<void>();
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockImplementation(
    async (id, target, delivery) => {
      sends += 1;
      await promise;
      return mentionAttempt({
        attempt: 2,
        comment_id: id,
        delivery,
        error: null,
        state: "sent",
        target: target ?? "session:worker-session",
      });
    }
  );
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const retry = await screen.findByRole("button", { name: "Retry" });
    // for this: each `await user.click` lets React re-render between the two presses.
    fireEvent.click(retry);
    fireEvent.click(retry);
    resolve();
    await waitFor(() => expect(sends).toBe(1));
  } finally {
    view.unmount();
    createCommentDelivery.mockRestore();
    stub.restore();
  }
});

test("a mention's held Retry keeps the focus while its retry is out, a second press sends nothing, and the focus stays in the thread once the attempt is taken", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const failed = mentionAttempt({ error: "no live session worker" });
  const taken = mentionAttempt({ attempt: 2, error: null, state: "sent" });
  const root = comment("comment-1", { body: "@Worker take a look", deliveries: [failed] });
  const stub = stubLists({
    agents: [agent("worker-session", "Worker", ["steer"])],
    comments: [root],
  });
  const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const answer = Promise.withResolvers<CommentDelivery>();
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
  const view = render(<main>{tab({ "CORE-1": issueState() }, true, newQueryClient())}</main>);

  try {
    const retry = await screen.findByRole("button", { name: "Retry" });
    await pressHeld(user, retry, {
      name: "Retry",
      sent: () => createCommentDelivery.mock.calls.length,
    });
    list.mockResolvedValue(commentThreadPage([{ ...root, deliveries: [failed, taken] }]));
    await act(async () => answer.resolve(taken));
    await waitFor(() => expect(retry).not.toBeInTheDocument());
    await afterFrameAndTasks();
    const thread = screen.getByText(/take a look/).closest("[data-turn]");
    expect(thread?.contains(document.activeElement), focusedName(retry, "Retry")).toBe(true);
  } finally {
    answer.resolve(taken);
    view.unmount();
    createCommentDelivery.mockRestore();
    stub.restore();
    stopFocusFixup();
  }
});

test("a root targeted-message retry checks the role's current holder after a handoff, not the failed attempt's session", async () => {
  const stub = stubLists({
    agents: [{ ...agent("new-reviewer-session", "New reviewer", ["btw"]), roles: ["reviewer"] }],
    comments: movedThreads([
      thread(
        message("message-1", {
          deliveries: [
            attempt({
              delivery: "steer",
              error: `${NO_LIVE_SESSION} old-reviewer-session`,
              session_id: "old-reviewer-session",
              state: "failed",
            }),
          ],
          target: "role:reviewer",
        })
      ),
    ]),
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const useAside = await screen.findByRole<HTMLButtonElement>("button", {
      name: "Use Aside instead",
    });
    expect(heldNotDisabled(useAside, "Use Aside instead")).toBe(true);
    expect(useAside).toHaveAccessibleDescription(/ does not support Aside\.$/);
    expect(screen.getByRole("button", { name: "Use BTW instead" })).not.toHaveAttribute(
      "aria-disabled"
    );
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a reply's targeted-message retry checks the thread's current role holder after a handoff", async () => {
  const stub = stubLists({
    agents: [{ ...agent("new-reviewer-session", "New reviewer", ["btw"]), roles: ["reviewer"] }],
    comments: movedThreads([
      thread(
        message("message-1", {
          deliveries: [attempt({ delivery: "steer", session_id: "old-reviewer-session" })],
          target: "role:reviewer",
        }),
        [
          message("message-3", {
            author: { id: "old-reviewer-session", kind: "session" },
            body: "Looking into it.",
            created_at: "2026-09-09T00:00:45Z",
            in_reply_to: "message-1",
          }),
          message("message-2", {
            body: "Any update?",
            created_at: "2026-09-09T00:01:00Z",
            deliveries: [
              attempt({
                delivery: "steer",
                error: `${NO_LIVE_SESSION} old-reviewer-session`,
                message_id: "message-2",
                session_id: "old-reviewer-session",
                state: "failed",
              }),
            ],
            in_reply_to: "message-1",
          }),
        ]
      ),
    ]),
  });
  const queryClient = newQueryClient();
  const user = userEvent.setup();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    const reply = (await screen.findByText("Any update?")).closest("[data-reply]") as HTMLElement;
    await within(reply).findByText(/role:reviewer no longer supports Send\./);
    expect(within(reply).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(within(reply).getByRole("button", { name: "Use BTW instead" })).not.toHaveAttribute(
      "aria-disabled"
    );
  } finally {
    view.unmount();
    stub.restore();
  }
});

test.each([
  {
    beside: ["Use BTW instead", "Use Send instead"],
    busy: "Retrying…",
    name: "Retry",
    state: "failed",
  },
  {
    beside: ["Retry", "Use Send instead"],
    busy: "Sending as BTW…",
    name: "Use BTW instead",
    state: "failed",
  },
  {
    beside: ["Retry", "Use BTW instead"],
    busy: "Sending as Send…",
    name: "Use Send instead",
    state: "failed",
  },
  {
    beside: ["Send again as BTW", "Send again as Send"],
    busy: "Sending again…",
    name: "Send again",
    state: "sent",
  },
  {
    beside: ["Send again", "Send again as Send"],
    busy: "Sending again as BTW…",
    name: "Send again as BTW",
    state: "sent",
  },
] as const)(
  "$name of a comment's delivery alone says $busy while its send is out, and has its own words again once Dispatch refuses it",
  async ({ beside, busy, name, state }) => {
    const user = userEvent.setup();
    const stub = stubLists({
      agents: [agent("s1", "Planner", ["aside", "btw", "steer"])],
      comments: [
        comment("delivery-comment", {
          deliveries: [
            mentionAttempt({
              comment_id: "delivery-comment",
              delivery: "aside",
              error: state === "failed" ? `${NO_LIVE_SESSION} s1` : null,
              session_id: "s1",
              state,
              target: "session:s1",
            }),
          ],
        }),
      ],
    });
    const refused = Promise.withResolvers<CommentDelivery>();
    const send = spyOn(api, "createCommentDelivery").mockReturnValue(refused.promise);
    const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
    try {
      const pressed = await screen.findByRole("button", { name });
      await pressHeld(user, pressed, {
        busy: { words: busy },
        name,
        sent: () => send.mock.calls.length,
      });
      for (const words of beside) {
        const held = screen.getByRole("button", { name: words });
        expect(held).toHaveAttribute("aria-disabled", "true");
        expectWords(held, { words });
      }

      await act(async () => refused.reject(new ApiError(409, { error: "Planner is gone." })));
      await waitFor(() => expect(pressed).not.toHaveAttribute("aria-disabled"));
      expectWords(pressed, { words: name });
    } finally {
      view.unmount();
      send.mockRestore();
      stub.restore();
    }
  }
);

test("a comment keeps each target's attempts but offers Retry only on its latest failed one", async () => {
  const failed = (session: string, attempt: number) =>
    mentionAttempt({
      attempt,
      comment_id: "delivery-comment",
      error: `no live session ${session}`,
      session_id: session,
      target: `session:${session}`,
    });
  const stub = stubLists({
    agents: ["s1", "s2", "s3"].map((session) => agent(session, session, ["steer"])),
    comments: [
      comment("delivery-comment", {
        deliveries: [
          failed("s1", 2),
          failed("s2", 1),
          { ...failed("s3", 2), error: null, state: "sent" },
          failed("s3", 1),
          failed("s1", 1),
        ],
      }),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const deliveries = await screen.findByRole("list", { name: "Mention deliveries" });
    const attempts = within(deliveries).getAllByRole("listitem");
    expect(attempts).toHaveLength(5);
    expect(
      attempts.map((attempt) => within(attempt).queryByRole("button", { name: "Retry" }) !== null)
    ).toEqual([true, true, false, false, false]);
  } finally {
    view.unmount();
    stub.restore();
  }
});

for (const location of ["root", "reply"] as const) {
  for (const [control, mode] of [
    ["Retry", "steer"],
    ["Use Aside instead", "aside"],
    ["Use BTW instead", "btw"],
    ["Use Send instead", "steer"],
  ] as const) {
    test(`${control} on the ${location} hands the focus on once its write lands`, async () => {
      const user = userEvent.setup();
      const stopFocusFixup = emulateChromiumFocusFixup();
      const id = location === "root" ? "delivery-root" : "delivery-reply";
      const failed = attempt({
        delivery: control === "Use Send instead" ? "btw" : "steer",
        error: "no live session s1",
        message_id: id,
        state: "failed",
      });
      const success = attempt({
        attempt: 2,
        delivery: mode,
        message_id: id,
        state: "sent",
      });
      const parent = message("delivery-root", { target: "session:s1" });
      const post = (deliveries: MessageDelivery[]): MessageRead =>
        location === "root"
          ? thread({ ...parent, deliveries })
          : thread(parent, [message(id, { deliveries, in_reply_to: parent.id })]);
      const stub = stubLists({
        agents: [agent("s1", "Planner", ["aside", "btw", "steer"])],
        comments: movedThreads([post([failed])]),
      });
      const reread = Promise.withResolvers<CommentThreadPage>();
      const list = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
      const delivered = movedThreads([post([failed, success])]);
      const landed = delivered.find((row) => row.id === id)?.deliveries?.at(-1);
      if (landed === undefined) throw new Error("Expected the successful comment delivery");
      const sent = Promise.withResolvers<CommentDelivery>();
      const retry = spyOn(api, "createCommentDelivery").mockReturnValue(sent.promise);
      const client = newQueryClient();
      const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
      try {
        const rootCopy = await screen.findByRole("button", {
          name: "Copy reference dispatch://CORE-1/comment/delivery-root",
        });
        const turn = rootCopy.closest<HTMLElement>("[data-turn]");
        if (turn === null) throw new Error("Expected the delivery's turn");
        if (location === "reply") {
          await user.click(within(turn).getByRole("button", { name: "Expand thread" }));
        }
        const scope = within(turn);
        const button = scope.getByRole("button", { name: control });
        list.mockReturnValue(reread.promise);
        act(() => button.focus());
        await user.keyboard("{Enter}");
        expect(retry).toHaveBeenCalledTimes(1);

        const notices = holdNotifications();
        try {
          await act(async () => sent.resolve(landed));
          expect(list).toHaveBeenCalledTimes(2);
        } finally {
          notices.tell();
        }
        await afterFrameAndTasks();
        expect(document.activeElement).toBe(button);
        await act(async () => reread.resolve(commentThreadPage(delivered)));
        await waitFor(() => expect(button).not.toBeInTheDocument());
        const attempts = within(
          scope.getByRole("list", { name: "Mention deliveries" })
        ).getAllByRole("listitem");
        expect(attempts).toHaveLength(2);
        expect(attempts[0]).toHaveTextContent("failed · no live session s1");
        expect(attempts[1]).toHaveTextContent("sent");
        await afterFrameAndTasks();
        const surviving = [...scope.getAllByRole("button"), ...scope.getAllByRole("link")];
        expect<(Element | null)[]>(surviving).toContain(document.activeElement);
      } finally {
        sent.resolve(landed);
        reread.resolve(commentThreadPage(delivered));
        view.unmount();
        retry.mockRestore();
        stub.restore();
        stopFocusFixup();
      }
    });
  }
}

async function openRootEdit(user: UserEvent, text: string): Promise<HTMLElement> {
  const card = await screen.findByTestId("margin-comment-root-comment");
  await user.click(screen.getByRole("button", { name: "Expand thread" }));
  await waitFor(() =>
    expect(within(card).getAllByRole("button", { name: "Edit" })).toHaveLength(2)
  );
  await user.click(within(card).getAllByRole("button", { name: "Edit" })[0] as HTMLElement);
  const editField = screen.getByLabelText("Edit comment");
  await user.clear(editField);
  await user.click(editField);
  await user.paste(text);
  return card;
}

test("Conversation hides reply editing while its owner saves a comment", async () => {
  const user = userEvent.setup();
  const root = comment("root-comment", { body: "Root comment" });
  const reply = comment("reply-comment", { body: "Reply comment", reply_to: "root-comment" });
  const stub = stubLists({ comments: [root, reply] });
  const save = Promise.withResolvers<Comment>();
  const editComment = spyOn(api, "saveCommentBody").mockImplementation(() => save.promise);
  const queryClient = newQueryClient();
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const card = await openRootEdit(user, "Updated root");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(editComment).toHaveBeenCalledWith(
        commentBodyRequest("root-comment", { body: "Updated root" }, '"0"'),
        keyedAttempt
      )
    );
    expect(within(card).queryAllByRole("button", { name: "Edit" })).toHaveLength(0);
    expect((screen.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement).disabled).toBe(
      false
    );

    await act(async () => {
      save.resolve(root);
      await save.promise;
    });
    await waitFor(() =>
      expect(within(card).getAllByRole("button", { name: "Edit" })).toHaveLength(2)
    );
  } finally {
    save.resolve(root);
    view.unmount();
    editComment.mockRestore();
    stub.restore();
  }
});

test("Conversation restores edit controls and the draft when its owner save rejects", async () => {
  const user = userEvent.setup();
  const root = comment("root-comment", { body: "Root comment" });
  const reply = comment("reply-comment", { body: "Reply comment", reply_to: "root-comment" });
  const stub = stubLists({ comments: [root, reply] });
  const save = Promise.withResolvers<Comment>();
  const editComment = spyOn(api, "saveCommentBody").mockImplementation(() => save.promise);
  const queryClient = newQueryClient();
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const card = await openRootEdit(user, "Draft survives");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(editComment).toHaveBeenCalledWith(
        commentBodyRequest("root-comment", { body: "Draft survives" }, '"0"'),
        keyedAttempt
      )
    );
    expect(within(card).queryAllByRole("button", { name: "Edit" })).toHaveLength(0);

    await act(async () => {
      save.reject(new Error("offline"));
      await Promise.resolve();
    });
    await screen.findByRole("alert");
    await waitFor(() =>
      expect(within(card).getAllByRole("button", { name: "Edit" })).toHaveLength(2)
    );
    expect((screen.getByLabelText("Edit comment") as HTMLTextAreaElement).value).toBe(
      "Draft survives"
    );
  } finally {
    view.unmount();
    editComment.mockRestore();
    stub.restore();
  }
});

interface ThreadsPage {
  readonly cleanup: () => void;
  readonly mark: Mock<
    (id: string, body: { read_through: string }, bounds: WriteBounds) => Promise<unknown>
  >;
  readonly turn: (id: string) => HTMLElement;
  readonly viewport: IntersectionControl;
}

function renderThreads(lists: Lists, unread: readonly string[], focusItemId?: string): ThreadsPage {
  const viewport = installIntersectionObserver();
  const stub = stubLists(lists);
  const putIssueState = answerIssueStates().mockImplementation(async () => issueState());
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const scrollIntoView = stubScrollIntoView();
  const queryClient = newQueryClient();
  seedUnread(queryClient, { issue: "CORE-1" }, unread);
  const view = render(
    tab({ "CORE-1": issueState() }, true, queryClient, false, new Map(), focusItemId)
  );
  return {
    cleanup: () => {
      view.unmount();
      putIssueState.mockRestore();
      mark.mockRestore();
      stub.restore();
      scrollIntoView.mockRestore();
      viewport.restore();
    },
    mark,
    turn: (id) => {
      const element = view.container.querySelector<HTMLElement>(`[data-turn="${id}"]`);
      if (element === null) throw new Error(`expected the ${id} turn`);
      return element;
    },
    viewport,
  };
}

async function dwellOnFakeClock(
  viewport: IntersectionControl,
  element: Element,
  placement?: Placement
) {
  jest.useFakeTimers();
  await dwellOn(viewport, element, placement);
}

function sessionReply(id: string, parent: string, at: string): Message {
  return message(id, {
    author: { id: "s1", kind: "session" },
    body: `Session reply ${id}`,
    created_at: at,
    in_reply_to: parent,
  });
}

function replyItem(words: string): HTMLElement {
  const item = screen.getByText(words).closest<HTMLElement>("[data-reply]");
  if (item === null) throw new Error(`expected the reply item of ${words}`);
  return item;
}

test("landing on a message thread shows its replies and marks the thread read through the newest", async () => {
  const reply = sessionReply("message-2", "message-1", "2026-09-09T00:05:00.25Z");
  const page = renderThreads(
    { comments: movedThreads([thread(message("message-1", { body: "Status?" }), [reply])]) },
    ["message-1"],
    "message-1"
  );
  try {
    await screen.findByText("Session reply message-2");
    const newest = replyItem("Session reply message-2");
    await waitFor(() => expect(page.viewport.observed()).toContain(newest));
    await dwellOnFakeClock(page.viewport, newest);
    expect(page.mark.mock.calls).toEqual([
      ["message-1", { read_through: "2026-09-09T00:05:00.25Z" }, keyedAttempt],
    ]);
  } finally {
    page.cleanup();
  }
});

test("each reply to an issue message carries its own reference to copy", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: movedThreads([
      thread(message("message-1", { body: "Status?" }), [
        sessionReply("message-2", "message-1", "2026-09-09T00:05:00Z"),
        sessionReply("message-3", "message-1", "2026-09-09T00:06:00Z"),
      ]),
    ]),
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    await screen.findByRole("button", {
      name: "Copy reference dispatch://CORE-1/comment/message-2",
    });
    await user.click(
      screen.getByRole("button", { name: "Copy reference dispatch://CORE-1/comment/message-3" })
    );
    expect(await navigator.clipboard.readText()).toBe("dispatch://CORE-1/comment/message-3");
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a message thread taller than the screen is marked read from its newest reply alone", async () => {
  const first = sessionReply("message-2", "message-1", "2026-09-09T00:05:00Z");
  const second = sessionReply("message-3", "message-1", "2026-09-09T00:06:00Z");
  const page = renderThreads(
    {
      comments: movedThreads([thread(message("message-1", { body: "Status?" }), [first, second])]),
    },
    ["message-1"],
    "message-1"
  );
  try {
    await screen.findByText("Session reply message-3");
    const newest = replyItem("Session reply message-3");
    act(() => page.viewport.show(page.turn("comment:message-1"), { height: 3_000, visible: 300 }));
    await waitFor(() => expect(page.viewport.observed()).toContain(newest));
    await dwellOnFakeClock(page.viewport, newest);
    expect(page.mark.mock.calls).toEqual([
      ["message-1", { read_through: "2026-09-09T00:06:00Z" }, keyedAttempt],
    ]);
    expect(page.viewport.observed()).not.toContain(replyItem("Session reply message-2"));
  } finally {
    page.cleanup();
  }
});

test("a targeted message's thread is marked read once its newest reply is on screen", async () => {
  const reply = sessionReply("message-2", "message-1", "2026-09-09T00:07:00Z");
  const page = renderThreads(
    {
      comments: movedThreads([
        thread(message("message-1", { body: "Please rebase", target: "session:s1" }), [reply]),
      ]),
    },
    ["message-1"],
    "message-1"
  );
  try {
    await screen.findByText("Session reply message-2");
    const newest = replyItem("Session reply message-2");
    await waitFor(() => expect(page.viewport.observed()).toContain(newest));
    await dwellOnFakeClock(page.viewport, newest);
    expect(page.mark.mock.calls).toEqual([
      ["message-1", { read_through: "2026-09-09T00:07:00Z" }, keyedAttempt],
    ]);
  } finally {
    page.cleanup();
  }
});

// If this test fails because it is brittle, delete it.
test("a message thread the viewer has read is never watched for the Replies mark", async () => {
  const reply = sessionReply("message-2", "message-1", "2026-09-09T00:05:00Z");
  const page = renderThreads(
    { comments: movedThreads([thread(message("message-1", { body: "Status?" }), [reply])]) },
    [],
    "message-1"
  );
  try {
    await screen.findByText("Session reply message-2");
    expect(page.viewport.observed()).not.toContain(replyItem("Session reply message-2"));
  } finally {
    page.cleanup();
  }
});

test("at a desktop width, landing on a comment opens its thread inline and reading it marks it", async () => {
  const root = comment("root-comment", { body: "Root comment" });
  const reply = comment("reply-comment", {
    body: "Reply comment",
    created_at: "2026-09-20T00:01:00Z",
    reply_to: "root-comment",
  });
  const page = renderThreads({ comments: [root, reply] }, ["root-comment"], "root-comment");
  try {
    const replyItem = (await screen.findByText("Reply comment")).closest("li");
    if (replyItem === null) throw new Error("expected the reply's item");
    expect(
      page.turn("comment:root-comment").querySelector("article")?.getAttribute("aria-expanded")
    ).toBe("true");
    await waitFor(() => expect(page.viewport.observed()).toContain(replyItem));
    await dwellOnFakeClock(page.viewport, replyItem);
    expect(page.mark.mock.calls).toEqual([
      ["root-comment", { read_through: reply.created_at }, keyedAttempt],
    ]);
  } finally {
    page.cleanup();
  }
});

test("landing on a comment's reply opens the thread it belongs to and marks that reply", async () => {
  const root = comment("root-comment", { body: "Root comment" });
  const reply = comment("reply-comment", {
    body: "Reply comment",
    created_at: "2026-09-20T00:01:00Z",
    reply_to: "root-comment",
  });
  const page = renderThreads({ comments: [root, reply] }, [], "reply-comment");
  try {
    const marked = await screen.findByText("Reply comment");
    expect(marked.closest("[data-reply]")?.getAttribute("aria-current")).toBe("true");
    expect(page.turn("comment:root-comment")).toHaveAttribute("aria-current", "true");
  } finally {
    page.cleanup();
  }
});

test("on a phone, landing on a comment opens its thread dialog and reading it marks it", async () => {
  await warmMarkdownRenderer();
  const restoreViewport = stubViewport(PHONE_WIDTH);
  const root = comment("root-comment", { body: "Root comment" });
  const reply = comment("reply-comment", {
    body: "Reply comment",
    created_at: "2026-09-20T00:01:00Z",
    reply_to: "root-comment",
  });
  const page = renderThreads({ comments: [root, reply] }, ["root-comment"], "root-comment");
  try {
    const dialog = await screen.findByRole("dialog", { name: "Thread" });
    const replyItem = within(dialog).getByText("Reply comment").closest("li");
    if (replyItem === null) throw new Error("expected the reply's item");
    await dwellOnFakeClock(page.viewport, replyItem);
    expect(page.mark.mock.calls).toEqual([
      ["root-comment", { read_through: reply.created_at }, keyedAttempt],
    ]);
  } finally {
    page.cleanup();
    restoreViewport();
  }
});

test("without a link, a comment's thread stays collapsed", async () => {
  const root = comment("root-comment", { body: "Root comment" });
  const reply = comment("reply-comment", { body: "Reply comment", reply_to: "root-comment" });
  const page = renderThreads({ comments: [root, reply] }, ["root-comment"]);
  try {
    await screen.findByText("Root comment");
    expect(screen.queryByText("Reply comment")).not.toBeInTheDocument();
  } finally {
    page.cleanup();
  }
});

test("the read mark writes the issue's head seq as the reader, and retries an unanswered write", async () => {
  const viewport = installIntersectionObserver();
  const stub = stubLists({
    comments: [comment("comment-1", { body: "Newest" })],
    head: [headEvent(7)],
  });
  const getMyState = spyOn(api, "getMyState").mockImplementation(async () => ({
    "CORE-1": issueState([], 1),
  }));
  let writes = 0;
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) => {
    writes += 1;
    if (writes === 1) throw new ApiError(503, { code: "UNAVAILABLE", error: "down" });
    return issueState([], input.last_read_seq ?? 0);
  });
  const queryClient = newQueryClient();
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(tab({ "CORE-1": issueState([], 1) }, true, queryClient));

  try {
    await screen.findByText("Newest");
    const card = view.container.querySelector('[data-turn="comment:comment-1"]');
    if (card === null) throw new Error("expected the newest card");
    await dwellOnFakeClock(viewport, card);
    expect(putIssueState.mock.calls).toEqual([["CORE-1", { last_read_seq: 7 }, keyedAttempt]]);
    expect(putIssueState.mock.calls[0]?.[2]?.login).toBe("alice");
    await jump(1_000);
    expect(putIssueState.mock.calls.map(([key, input]) => [key, input])).toEqual([
      ["CORE-1", { last_read_seq: 7 }],
      ["CORE-1", { last_read_seq: 7 }],
    ]);
    const [first, second] = putIssueState.mock.calls;
    expect(second?.[2]?.key).toBe(first?.[2]?.key);
    await waitFor(() =>
      expect(queryClient.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq).toBe(7)
    );
  } finally {
    view.unmount();
    getMyState.mockRestore();
    putIssueState.mockRestore();
    stub.restore();
    viewport.restore();
  }
});

test("while the handoffs are read again, and after that read failed, the newest one drawn, on screen, writes no read mark for the issue", async () => {
  const viewport = installIntersectionObserver();
  const handoff = handoffRecord("handoff-1", 1, '{"summary":"First pass"}', "2026-09-21T09:00:00Z");
  const stub = stubLists({
    comments: [comment("comment-1")],
    handoffs: [handoff],
    head: [headEvent(7)],
  });
  const listHandoffs = api.listHandoffs as Mock<typeof api.listHandoffs>;
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState([], input.last_read_seq ?? 0)
  );
  const client = newQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(tab({ "CORE-1": issueState([], 1) }, true, client));
  const card = (id: string) => {
    const drawn = view.container.querySelector(`[data-turn="${id}"]`);
    if (drawn === null) throw new Error(`expected the card ${id}`);
    return drawn;
  };
  try {
    await screen.findByText("implement handoff, version 1");
    const again = Promise.withResolvers<Handoff[]>();
    const before = listHandoffs.mock.calls.length;
    listHandoffs.mockImplementation(() => again.promise);
    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(listHandoffs.mock.calls.length).toBe(before + 1), {
      timeout: 3_000,
    });
    expect(screen.getByText("implement handoff, version 1")).toBeInTheDocument();
    await dwellOnFakeClock(viewport, card("handoff:handoff-1"));
    expect(putIssueState).not.toHaveBeenCalled();

    await act(async () => again.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" })));
    await screen.findByText(failedRefresh("handoffs"));
    await dwellOn(viewport, card("handoff:handoff-1"));
    expect(putIssueState).not.toHaveBeenCalled();

    listHandoffs.mockResolvedValue([handoff]);
    act(() => screen.getByRole("button", { name: "Retry loading the handoffs" }).click());
    await waitFor(() => expect(screen.queryByText(failedRefresh("handoffs"))).toBeNull());
    await dwellOn(viewport, card("handoff:handoff-1"));
    expect(putIssueState.mock.calls.map(([key, input]) => [key, input])).toEqual([
      ["CORE-1", { last_read_seq: 7 }],
    ]);
  } finally {
    view.unmount();
    putIssueState.mockRestore();
    stub.restore();
    viewport.restore();
  }
});

const NO_ARTIFACTS: ReadonlyMap<string, Artifact> = new Map();

function ConversationUnderReadStates(): ReactNode {
  const state = useQuery(userStateQuery()).data;
  return (
    <ConversationTab
      issueArtifacts={NO_ARTIFACTS}
      isClosed={false}
      issueKey="CORE-1"
      state={state}
      visible
    />
  );
}

test("a read asked before the read mark answered does not put back the mark it replaced", async () => {
  const viewport = installIntersectionObserver();
  const stub = stubLists({
    comments: [comment("comment-1", { body: "Newest" })],
    head: [headEvent(7)],
  });
  const asked: ReturnType<typeof Promise.withResolvers<UserState>>[] = [];
  const getMyState = spyOn(api, "getMyState").mockImplementation(() => {
    const read = Promise.withResolvers<UserState>();
    asked.push(read);
    return read.promise;
  });
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState([], input.last_read_seq ?? 0)
  );
  const queryClient = newQueryClient();
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const lastReadSeq = () =>
    queryClient.getQueryData<UserState>(userStateQuery().queryKey)?.["CORE-1"]?.last_read_seq;
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <KeymapProvider>
        <QueryClientProvider client={queryClient}>
          <ConversationUnderReadStates />
        </QueryClientProvider>
      </KeymapProvider>
    </MemoryRouter>
  );

  try {
    await waitFor(() => expect(asked).toHaveLength(1));
    await act(async () => asked[0]?.resolve({ "CORE-1": issueState([], 1) }));
    await screen.findByText("Newest");
    const card = view.container.querySelector('[data-turn="comment:comment-1"]');
    if (card === null) throw new Error("expected the newest card");

    act(() => {
      void queryClient.invalidateQueries({ queryKey: userStateQuery().queryKey });
    });
    await waitFor(() => expect(asked).toHaveLength(2));
    await dwellOnFakeClock(viewport, card);
    expect(putIssueState).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(lastReadSeq()).toBe(7));

    await act(async () => {
      asked[1]?.resolve({ "CORE-1": issueState([], 1) });
      await settle();
    });
    expect(lastReadSeq()).toBe(7);
  } finally {
    view.unmount();
    getMyState.mockRestore();
    putIssueState.mockRestore();
    stub.restore();
    viewport.restore();
  }
});

for (const order of ["oldest", "newest"] as const) {
  test(`a thread's replies read ${order} first`, async () => {
    const user = userEvent.setup();
    const key = userPreferenceStorageKey("alice", "inbox.thread-order");
    window.localStorage.setItem(key, order);
    const stub = stubLists({
      comments: movedThreads([
        thread(message("message-1"), [
          message("reply-1", { created_at: "2026-09-09T00:01:00Z", in_reply_to: "message-1" }),
          message("reply-2", { created_at: "2026-09-09T00:02:00Z", in_reply_to: "message-1" }),
        ]),
      ]),
    });
    const queryClient = newQueryClient();
    seedUnread(queryClient, { issue: "CORE-1" }, []);
    const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

    try {
      await user.click(await screen.findByRole("button", { name: "Expand thread" }));
      const replies = await screen.findByRole("list", { name: "Replies" });
      await waitFor(() =>
        expect(
          Array.from(replies.querySelectorAll("[data-reply]"), (item) =>
            item.getAttribute("data-issue-comment-result")
          )
        ).toEqual(order === "oldest" ? ["reply-1", "reply-2"] : ["reply-2", "reply-1"])
      );
    } finally {
      view.unmount();
      stub.restore();
      window.localStorage.removeItem(key);
    }
  });
}

test("a message that is nothing but a reference shows its card", async () => {
  const user = userEvent.setup();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "in_progress",
    title: "The other issue",
  });
  const stub = stubLists({
    comments: movedThreads([thread(message("message-1", { body: "dispatch://CORE-2" }))]),
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    const turn = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>('[data-turn="comment:message-1"]');
      if (found === null) throw new Error("the turn has not rendered");
      return found;
    });
    await user.click(within(turn).getByRole("button", { name: "Expand thread" }));
    const cards = await within(turn).findByRole("region", { name: "References" });
    expect(
      within(cards)
        .getByRole("link", { name: /The other issue/ })
        .getAttribute("href")
    ).toBe("/issues/CORE-2");
  } finally {
    view.unmount();
    stub.restore();
    getIssueSummary.mockRestore();
  }
});

test("a Conversation turn links the `#q2` the question map of its message names", async () => {
  const question: IssueAskRow = {
    ...baseAsk,
    block_artifact: { id: "spec-1", primary: true, slug: "spec" },
    block_id: "q2",
    id: "ask-2",
    last_reply: null,
    options: [],
    question: "Which region?",
  };
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue({
    document: "spec-1",
    questions: [{ ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" }],
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    answers: [],
    ask: question,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  });
  const root = {
    ...movedMessage(message("message-1", { body: "See #q2 for the rollout." })),
    question_document: "spec-1",
  };
  const stub = stubLists({ comments: [root] });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    const turn = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>('[data-turn="comment:message-1"]');
      if (found === null) throw new Error("the turn has not rendered");
      return found;
    });
    const link = await waitFor(() => {
      const found = turn.querySelector<HTMLElement>("a[data-dispatch-ref]");
      if (found === null) throw new Error("the `#q2` is still plain text");
      return found;
    });
    expect(link.getAttribute("data-dispatch-ref")).toBe("dispatch://CORE-1/ask/ask-2");
    expect(link.getAttribute("href")).toBe("/issues/CORE-1/asks/ask-2");
    expect(getReferenceQuestions.mock.calls).toEqual([["artifact", "spec-1"]]);
  } finally {
    view.unmount();
    stub.restore();
    getAsk.mockRestore();
    getReferenceQuestions.mockRestore();
  }
});

test("the Conversation marks an edited message and reads a deleted one as deleted", async () => {
  const user = userEvent.setup();
  const root = message("message-1", { edited_at: "2026-09-09T01:00:00Z" });
  const deletedReply = message("message-2", {
    created_at: "2026-09-09T02:00:00Z",
    deleted_at: "2026-09-09T03:00:00Z",
    deleted_by: { id: "alice", kind: "user" },
    in_reply_to: "message-1",
  });
  const stub = stubLists({ comments: movedThreads([thread(root, [deletedReply])]) });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const turn = await screen.findByText("Body of message-1");
    const card = turn.closest("[data-turn]") as HTMLElement;
    expect(card.textContent).toContain("edited");
    await user.click(within(card).getByRole("button", { name: "Expand thread" }));
    await waitFor(() => expect(card.textContent).toContain("Deleted by alice"));
    expect(card.textContent).not.toContain("Body of message-2");
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a deleted reply its author had edited reads as deleted, with no edited mark", async () => {
  const user = userEvent.setup();
  const root = message("message-1");
  const deletedReply = message("message-2", {
    body: "",
    created_at: "2026-09-09T02:00:00Z",
    deleted_at: "2026-09-09T04:00:00Z",
    deleted_by: alice,
    edited_at: "2026-09-09T03:00:00Z",
    in_reply_to: "message-1",
  });
  const stub = stubLists({ comments: movedThreads([thread(root, [deletedReply])]) });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    const deletedLine = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>("[data-post-deleted]");
      if (found === null) throw new Error("the deleted reply is not on the page yet");
      return found;
    });
    const reply = deletedLine.closest("[data-reply]") as HTMLElement;
    expect(reply.textContent).toContain("Deleted by alice");
    expect(reply.textContent).not.toContain("edited");
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("the composer's quote of an edited message marks it as edited, and of a standing one does not", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: movedThreads([
      thread(message("message-1", { body: "Alpha.", edited_at: "2026-09-09T01:00:00Z" })),
      thread(message("message-3", { body: "Gamma." })),
    ]),
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    for (const [body, quote] of [
      ["Alpha.", "Replying to alice · edited — Alpha."],
      ["Gamma.", "Replying to alice — Gamma."],
    ] as const) {
      const turn = (await screen.findByText(body)).closest("[data-turn]") as HTMLElement;
      await user.click(within(turn).getByRole("button", { name: "Reply" }));
      await waitFor(() => expect(dockedComposer().textContent).toContain(quote));
    }
  } finally {
    view.unmount();
    stub.restore();
  }
});

function dockedComposer(): HTMLElement {
  const docked = screen
    .getAllByRole("form", { name: "Comment composer" })
    .filter((form) => form.closest("[data-turn]") === null);
  if (docked.length !== 1) throw new Error(`expected one docked composer, found ${docked.length}`);
  return docked[0] as HTMLElement;
}
test("the composer's quote of a message deleted while the draft is open reads as deleted, with no part of its body", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: movedThreads([thread(message("message-1", { body: "Alpha." }))]),
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const composer = () => screen.getByRole("form", { name: "Comment composer" });

  try {
    const turn = (await screen.findByText("Alpha.")).closest("[data-turn]") as HTMLElement;
    await user.click(within(turn).getByRole("button", { name: "Reply" }));
    await waitFor(() => expect(composer().textContent).toContain("Replying to alice — Alpha."));

    stub.lists.comments = movedThreads([
      thread(
        message("message-1", { body: "", deleted_at: "2026-09-09T03:00:00Z", deleted_by: alice })
      ),
    ]);
    await act(() => queryClient.invalidateQueries({ queryKey: ["comments", "CORE-1"] }));

    await waitFor(() => expect(composer().textContent).toContain("Deleted by alice"));
    expect(composer().textContent).toContain("Replying to alice");
    expect(composer().textContent).not.toContain("Alpha.");
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("the Conversation offers no Reply on a deleted message, reply or comment, and a standing one keeps it", async () => {
  const user = userEvent.setup();
  const deleted = { deleted_at: "2026-09-21T00:00:00Z", deleted_by: alice };
  const stub = stubLists({
    comments: [
      comment("comment-1", deleted),
      comment("comment-2", { created_at: "2026-09-20T01:00:00Z" }),
      ...movedThreads([
        thread(message("message-1", deleted), [
          message("message-2", { created_at: "2026-09-09T01:00:00Z", in_reply_to: "message-1" }),
        ]),
        thread(message("message-3", { created_at: "2026-09-09T02:00:00Z" }), [
          message("message-4", {
            ...deleted,
            created_at: "2026-09-09T03:00:00Z",
            in_reply_to: "message-3",
          }),
        ]),
      ]),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  const turn = (id: string) => view.container.querySelector(`[data-turn="comment:${id}"]`);

  try {
    await screen.findByText("Body of comment-2");
    for (const expand of await screen.findAllByRole("button", { name: "Expand thread" })) {
      await user.click(expand);
    }
    await screen.findByText("Body of message-2");
    const standingReply = turn("message-1")?.querySelector("[data-reply]");
    const deletedReply = turn("message-3")?.querySelector("[data-reply]");
    expect(standingReply).toHaveTextContent("Body of message-2");
    expect(deletedReply).toHaveTextContent("Deleted by alice");
    expect(deletedReply).not.toHaveTextContent("Body of message-4");
    const rowReplies = (row: Element | null | undefined) =>
      within(row as HTMLElement).queryAllByRole("button", { name: "Reply" }).length;
    expect({
      deletedComment: ownReplies(turn("comment-1")),
      deletedMessage: (ownReplies(turn("message-1")) ?? 0) - rowReplies(standingReply),
      deletedReply: rowReplies(deletedReply),
      standingComment: ownReplies(turn("comment-2")),
      standingMessage: ownReplies(turn("message-3")),
      standingReply: rowReplies(standingReply),
    }).toEqual({
      deletedComment: 0,
      deletedMessage: 0,
      deletedReply: 0,
      standingComment: 1,
      standingMessage: 1,
      standingReply: 1,
    });
    expect(within(turn("message-1") as HTMLElement).queryByRole("form")).toBeNull();
    expect(within(turn("message-3") as HTMLElement).getByRole("form")).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a reply open when its message is deleted sends nothing, and Cancel reply takes its words to the issue", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    comments: movedThreads([thread(message("message-1", { body: "Alpha." }))]),
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const composer = () => screen.getByRole("form", { name: "Comment composer" });
  const send = () => within(composer()).getByRole("button", { name: "Send" });
  const field = () =>
    within(composer()).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });

  try {
    const turn = (await screen.findByText("Alpha.")).closest("[data-turn]") as HTMLElement;
    await user.click(within(turn).getByRole("button", { name: "Reply" }));
    await user.click(field());
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Ship it.");
    stub.lists.comments = movedThreads([
      thread(
        message("message-1", { body: "", deleted_at: "2026-09-09T03:00:00Z", deleted_by: alice })
      ),
    ]);
    await act(() => queryClient.invalidateQueries({ queryKey: ["comments", "CORE-1"] }));
    await waitFor(() => expect(composer().textContent).toContain("Deleted by alice"));
    const deleted = { refusal: send().getAttribute("title"), text: field().value };
    await user.click(within(composer()).getByRole("button", { name: "Cancel reply" }));
    expect({
      cancelled: {
        quoted: composer().textContent?.includes("Replying to") ?? false,
        refusal: send().getAttribute("title"),
        text: field().value,
      },
      deleted,
    }).toEqual({
      cancelled: { quoted: false, refusal: null, text: "Ship it." },
      deleted: {
        refusal:
          "The comment this reply answers was deleted, so it takes no reply. Press Cancel reply to send it as a message that answers none.",
        text: "Ship it.",
      },
    });
  } finally {
    view.unmount();
    stub.restore();
  }
});

for (const { cause, replaced } of [
  { cause: "a page's read starts and answers", replaced: false },
  { cause: "a read of all its pages replaces a page's read and answers", replaced: true },
]) {
  test(`the Conversation reads on to its last page when ${cause} within one of TanStack's notifications`, async () => {
    const viewport = installIntersectionObserver();
    const written = (id: string, minute: number) =>
      comment(id, { created_at: `2026-09-20T00:0${minute}:00Z` });
    const firstPage = [written("newest", 6), written("newer", 5)];
    const secondPage = [written("older", 4), written("old", 3)];
    const thirdPage = [written("earlier", 2), written("oldest", 1)];
    const pages = {
      first: { ...commentThreadPage(firstPage), before: "older-1", remaining: 4 },
      "older-1": { ...commentThreadPage(secondPage), before: "older-2", remaining: 2 },
      "older-2": commentThreadPage(thirdPage),
    };
    const walk: string[] = [];
    const replacedRead = Promise.withResolvers<void>();
    answerRequests(
      http.get("/api/v1/issues/:key/comments", async ({ request }) => {
        const page = new URL(request.url).searchParams.get("before") ?? "first";
        walk.push(page);
        if (replaced && walk.length === 1) await replacedRead.promise;
        return Response.json(pages[page as keyof typeof pages]);
      })
    );
    const stub = stubLists();
    (api.listCommentThreads as Mock<typeof api.listCommentThreads>).mockRestore();
    const queryClient = newQueryClient();
    const pagesKey = conversationCommentsQuery("CORE-1").queryKey;
    queryClient.setQueryData(pagesKey, { pageParams: [null], pages: [pages.first] });
    const notifications = holdNotifications();

    try {
      render(tab({ "CORE-1": issueState() }, true, queryClient));
      await waitFor(() => expect(walk).toEqual(["older-1"]));
      if (replaced) {
        void queryClient.cancelQueries({ queryKey: pagesKey });
        void queryClient.invalidateQueries({ queryKey: pagesKey });
      }
      await waitFor(() => {
        const state = queryClient.getQueryState(pagesKey);
        expect({
          held: notifications.held() > 0,
          pages: state?.data?.pages.length,
          read: state?.fetchStatus,
        }).toEqual({ held: true, pages: replaced ? 1 : 2, read: "idle" });
      });

      notifications.tell();
      await waitFor(() =>
        expect({
          drawn: [...firstPage, ...secondPage, ...thirdPage]
            .filter((row) => screen.queryAllByText(row.body).length > 0)
            .map((row) => row.id),
          line: screen.queryByText("Loading older comments…") !== null,
          walk,
        }).toEqual({
          drawn: ["newest", "newer", "older", "old", "earlier", "oldest"],
          line: false,
          walk: [...(replaced ? ["older-1", "first"] : []), "older-1", "older-2"],
        })
      );
    } finally {
      replacedRead.resolve();
      notifications.tell();
      await act(async () => {
        cleanup();
        queryClient.clear();
      });
      stub.restore();
      viewport.restore();
    }
  });
}

const REPLY_GROWTH = 300;

async function drawAskCards(point: "button" | "textbox", carrier: "column" | "page") {
  const user = userEvent.setup();
  const layout = installScrollLayoutMocks();
  const sizes = installResizeObserver();
  const newest = askRow({
    id: "newest-ask",
    created_at: "2026-09-10T10:00:00Z",
    question: "The newest question?",
    answer: { at: "2026-09-10T10:05:00Z", selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  });
  const reading = askRow({
    id: "reading-ask",
    question: "The question being read?",
    answer: { at: "2026-09-10T09:05:00Z", selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  });
  const stub = stubLists({ asks: [newest, reading] });
  const queryClient = newQueryClient();
  const innerHeight = window.innerHeight;
  const scrollBy = window.scrollBy;
  Object.defineProperty(window, "innerHeight", {
    configurable: true,
    value: 800,
    writable: true,
  });
  window.scrollBy = ((x: number | ScrollToOptions, y?: number) => {
    const top = typeof x === "number" ? y : x.top;
    if (top !== undefined) {
      Object.defineProperty(window, "scrollY", {
        configurable: true,
        value: window.scrollY + top,
        writable: true,
      });
    }
  }) as typeof window.scrollBy;
  const column = document.createElement("div");
  const container = document.createElement("div");
  column.append(container);
  document.body.append(column);
  let grown = 0;
  let scrolled = 0;
  if (carrier === "column") {
    column.style.overflowY = "auto";
    Object.defineProperty(column, "clientHeight", { configurable: true, value: 800 });
    Object.defineProperty(column, "scrollHeight", { configurable: true, get: () => 800 + grown });
    Object.defineProperty(column, "scrollTop", {
      configurable: true,
      get: () => scrolled,
      set: (next: number) => {
        scrolled = Math.max(0, Math.min(next, column.scrollHeight - column.clientHeight));
      },
    });
    column.getBoundingClientRect = () => new DOMRect(0, 0, 100, 800);
  }
  const offset = () => (carrier === "column" ? column.scrollTop : window.scrollY);
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient), { container });
  const restore = () => {
    view.unmount();
    column.remove();
    window.scrollBy = scrollBy;
    window.innerHeight = innerHeight;
    sizes.restore();
    layout.restore();
    stub.restore();
  };
  try {
    await screen.findByText(reading.question);
    const above = view.container.querySelector<HTMLElement>('[data-turn="ask:newest-ask"]');
    const row = view.container.querySelector<HTMLElement>('[data-turn="ask:reading-ask"]');
    const root = screen.getByRole("region", { name: "Conversation" });
    if (above === null || row === null) throw new Error("the ask cards are missing");
    above.getBoundingClientRect = () =>
      new DOMRect(0, NEWEST_TURN_DOC_TOP - offset(), 100, 200 + grown);
    row.getBoundingClientRect = () =>
      new DOMRect(0, NEWEST_TURN_DOC_TOP + 220 + grown - offset(), 100, 200);
    root.getBoundingClientRect = () =>
      new DOMRect(0, NEWEST_TURN_DOC_TOP - offset(), 100, 420 + grown);
    const reply = within(row).getByRole("button", { name: "Write a reply" });
    if (point === "textbox") await user.click(reply);
    const control =
      point === "textbox" ? await within(row).findByRole("textbox", { name: "Reply" }) : reply;
    control.getBoundingClientRect = () =>
      new DOMRect(0, row.getBoundingClientRect().top + 156, 100, 44);
    const replies: Comment[] = [];
    return {
      addReply: async (body: string) => {
        replies.push(comment(`reply-${replies.length + 1}`, { ask_id: newest.id, body }));
        await act(async () => {
          queryClient.setQueryData(askThreadQuery(newest.id).queryKey, {
            ask: newest,
            ...newest.thread,
            replies: [...replies],
          });
        });
        await within(above).findByText(body);
        grown += REPLY_GROWTH;
        sizes.resize(root);
      },
      column,
      control,
      restore,
    };
  } catch (error) {
    restore();
    throw error;
  }
}

for (const point of ["button", "textbox"] as const) {
  // If this test fails because it is brittle, delete it.
  test(
    `a focused ask reply ${point} stays in place when the newest card's own thread read grows it`,
    withScrollY(async () => {
      const cards = await drawAskCards(point, "page");
      try {
        Object.defineProperty(window, "scrollY", {
          configurable: true,
          value: 400,
          writable: true,
        });
        act(() => {
          // then the focus moves to the control.
          fireEvent.scroll(document);
          cards.control.focus({ preventScroll: true });
        });
        const top = cards.control.getBoundingClientRect().top;
        expect(top).toBe(276);
        expect(document.documentElement.style.overflowAnchor).toBe("none");

        await cards.addReply("A reply read asynchronously in the newest card");
        expect(cards.control.getBoundingClientRect().top).toBe(top);
        expect(cards.control).toHaveFocus();
        expect(window.scrollY).toBe(700);
      } finally {
        cards.restore();
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    `a focused ask reply ${point} in a reading column the cards first fit stays in place once a card's own read makes the column scroll, and the window does not move`,
    withScrollY(async () => {
      const cards = await drawAskCards(point, "column");
      try {
        const windowAt = window.scrollY;
        expect(cards.control.getBoundingClientRect().top).toBe(676);
        await cards.addReply("A first reply, which makes the column scroll");
        expect(cards.column.scrollTop).toBe(0);
        expect(cards.control.getBoundingClientRect().top).toBe(976);

        // event, which user-event has no form for; then the focus moves to the control.
        act(() => {
          cards.column.scrollTop = 250;
          fireEvent.scroll(cards.column);
          cards.control.focus({ preventScroll: true });
        });
        const top = cards.control.getBoundingClientRect().top;
        expect(top).toBe(726);
        expect(cards.column.style.overflowAnchor).toBe("none");
        expect(document.documentElement.style.overflowAnchor).toBe("");

        await cards.addReply("A second reply, read while the column carries the cards");
        expect(cards.control.getBoundingClientRect().top).toBe(top);
        expect(cards.control).toHaveFocus();
        expect(cards.column.scrollTop).toBe(550);
        expect(window.scrollY).toBe(windowAt);
      } finally {
        cards.restore();
      }
    })
  );
}
