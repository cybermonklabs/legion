import {
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  jest,
  type Mock,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import type { CommentThreadPage } from "@legion/contracts";
import { DELETED_POST_DELIVERY_ERROR } from "@legion/contracts/dispatch-api-constants";
import { NO_LIVE_SESSION } from "@legion/contracts/dispatch-api-limits";
import { type MutationKey, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the two clicks of one same-tick double press, which user-event cannot fire inside a single task
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields, commentThreadPage } from "../../__tests__/comment-fixture";
import { holdNotifications } from "../../__tests__/commits";
import { correction, EDITED_AT, expectReadKept } from "../../__tests__/correction-feed";
import { displayTree } from "../../__tests__/display-trees";
import {
  type Lists,
  newQueryClient,
  STOPPED_NOTES,
  stubLists,
  tab,
} from "../../__tests__/draft-matrix-fixture";
import { jump, settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import {
  dwellOn,
  type IntersectionControl,
  installIntersectionObserver,
  type Placement,
} from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { ownReplies } from "../../__tests__/own-replies";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { answerIssueStates, answerThreadReads } from "../../__tests__/send-answers";
import { heldDraftWords, sentRequest, stopReplySend } from "../../__tests__/stop-late-write";
import { wholeText } from "../../__tests__/whole-text";
import type { WriteBounds } from "../../api/client";
import { ApiError, api, commentBodyRequest } from "../../api/client";
import { askThreadQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Actor,
  Agent,
  Artifact,
  Ask,
  Comment,
  CommentDelivery,
  DispatchEvent,
  DisplayTree,
  Handoff,
  IssueAskRow,
  IssueAskThreadRow,
  Message,
  MessageDelivery,
  MessageRead,
  UserIssueState,
  UserState,
} from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { thePageLeftItThere } from "../doc/readers-place";
import * as askCard from "../inbox/AskCard";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { CONTROL_LABELS } from "../issue-page/page-words";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import * as postBody from "../refs/PostBody";
import { KeymapProvider } from "../shell/KeymapProvider";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { seedUnread } from "../threads/replies-fixture";
import { writesOf } from "../writes/write-store";
import { ConversationTab } from "./ConversationTab";
import { conversationCommentsQuery } from "./conversation-comments";
import { answeredWithErrorGuidance, safeRetryGuidance } from "./delivery";
import { heldSends } from "./held-sends";
import * as nearCards from "./near-cards";
import * as tabValues from "./tab-values";
import { threadReplySendKey } from "./usePhoneThread";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const alice: Actor = { id: "alice", kind: "user" };

// Delivery attempts are dated relative to the run: the dashboard only offers a
// same-mode Retry while an attempt is inside the stream's duplicate window, so a
// fixture frozen at an absolute date would age out of every retry assertion.
const now = Date.now();
const recentAttemptAt = new Date(now - 60_000).toISOString();

// That date is taken once, when the module loads, and the Retry offer reads it against the
// clock, so each test runs on a clock held at `now` and a row's age is the one written here
// however long after the module loaded the row runs. A row's own `jest.useFakeTimers()` starts
// from it, and the afterEach below lets the clock run again.
beforeEach(() => {
  setSystemTime(new Date(now));
});

function issueState(dismissed: string[] = [], lastReadSeq = 0): UserIssueState {
  return { dismissed, last_read_seq: lastReadSeq, pinned: false, seq: 0 };
}

function comment(id: string, overrides: Partial<Comment> = {}): Comment {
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

// The sticky composer sits at document top 0 and the newest card below it. `useFollowLatest`
// reads their bounding rectangles only to place the newest card beneath the composer, so these
// tests fake that minimal layout rather than exercising a real browser layout engine.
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

/** Stubs `scrollIntoView` on Element, the prototype that owns the method: patching HTMLElement
 *  would leave an own property behind that shadows every later patch on Element. */
function stubScrollIntoView() {
  return spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
}

afterEach(() => {
  jest.useRealTimers();
  setSystemTime();
});

test("the read mark watches the newest conversation alone, and only while the tab is visible", async () => {
  const viewport = installIntersectionObserver();
  const stub = stubLists({
    head: [headEvent(7)],
    messages: [
      thread(message("message-1", { created_at: "2026-09-09T00:00:00Z" })),
      thread(message("message-2", { created_at: "2026-09-09T00:05:00Z" })),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, false, queryClient));

  try {
    await screen.findByText("Body of message-2");
    expect(viewport.observed().filter((element) => view.container.contains(element))).toHaveLength(
      0
    );

    view.rerender(tab({ "CORE-1": issueState() }, true, queryClient));
    const newest = view.container.querySelector('[data-turn="message:message-2"]');
    const older = view.container.querySelector('[data-turn="message:message-1"]');
    await waitFor(() => expect(viewport.observed()).toContain(newest as Element));
    expect(viewport.observed()).not.toContain(older as Element);
  } finally {
    view.unmount();
    stub.restore();
    viewport.restore();
  }
});

test.each([
  ["keeps focus on a plain link", true],
  ["keeps 14 selected characters on a plain link", false],
] as const)(
  "a held Conversation card %s and keeps code scroll when near",
  async (_label, focus) => {
    const viewport = installIntersectionObserver();
    const stub = stubLists({
      messages: [
        thread(
          message("held-link", {
            body: "[External link text](https://example.test/viewport-focus)\n\n```\nA code block\n```",
            created_at: "2026-09-09T00:00:00Z",
          })
        ),
        ...Array.from({ length: 21 }, (_, index) =>
          thread(message(`new-${index}`, { created_at: "2026-09-09T00:05:00Z" }))
        ),
      ],
    });
    const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
    try {
      const link = await screen.findByRole("link", { name: "External link text" });
      const card = viewport.observed().find((element) => element.contains(link));
      const pre = card?.querySelector("pre");
      const text = link.firstChild;
      const selection = document.getSelection();
      if (!card || !pre || !text || !selection)
        throw new Error("missing held content or selection");
      if (focus) {
        link.focus();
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

test("a held Conversation card waits until near to read its GitHub snippet and pull request", async () => {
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
    messages: [
      thread(message("snippet", { body: blob, created_at: "2026-09-09T00:00:00Z" })),
      thread(message("pull", { body: pull, created_at: "2026-09-09T00:00:01Z" })),
      ...Array.from({ length: 21 }, (_, index) =>
        thread(message(`new-${index}`, { created_at: "2026-09-09T00:05:00Z" }))
      ),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  try {
    const [snippet, pullCard] = await waitFor(() => {
      const snippet = view.container.querySelector('[data-turn="message:snippet"]');
      const pullCard = view.container.querySelector('[data-turn="message:pull"]');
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
  const stub = stubLists({ messages: [thread(message("message-1"))] });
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
    const reply = screen.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
    expect(reply.disabled).toBe(true);
    await user.click(reply);
    expect(screen.queryByRole("button", { name: "Cancel reply" })).not.toBeInTheDocument();

    sent.reject(new Error("the server is down"));
    await screen.findByText("Couldn't send — network error");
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

test("a message reply that names a passage quotes it, and says so once the passage is removed", async () => {
  const passage = {
    block_id: "b2",
    node: "message/message-1#b2",
    ref: "dispatch://CORE-1/message/message-1#b-b2",
    removed: false,
    text: "Beta.",
  };
  const reply = (id: string, overrides: Partial<Message>) =>
    message(id, { created_at: "2026-09-09T00:01:00Z", in_reply_to: "message-1", ...overrides });
  const stub = stubLists({
    messages: [
      thread(message("message-1", { body: "Alpha.\n\nBeta." }), [
        reply("message-2", { body: "Agreed.", reply_block: passage }),
        reply("message-3", { body: "Still?", reply_block: { ...passage, removed: true } }),
        reply("message-4", { body: "All of it.", reply_block: null }),
      ]),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  const turn = (id: string) => view.container.querySelector(`[data-turn="message:${id}"]`);

  try {
    await screen.findByText("Agreed.");
    await waitFor(() =>
      expect(turn("message-2")?.textContent).toContain("Replying to alice's passage — Beta.")
    );
    expect(turn("message-3")?.textContent).toContain(
      "Replying to alice's passage — This passage was removed."
    );
    expect(turn("message-3")?.textContent).not.toContain("Beta.");
    // A reply that names no block quotes the whole parent, as before.
    expect(turn("message-4")?.textContent).toContain("Replying to alice — Alpha.");
  } finally {
    view.unmount();
    stub.restore();
  }
});

// W22. Each pin is a write of the one store, in press order on its issue: the ones Dispatch refuses
// stay refused in the shell's indicator, the Pin buttons stay live, and each Retry re-sends its own
// pin over the state Dispatch holds then, so after both land the issue holds both.
test("each refused pin is retried on its own, over the state Dispatch holds", async () => {
  const user = userEvent.setup();
  const originalGetMyState = api.getMyState;
  const originalPutIssueState = api.putIssueState;
  const stub = stubLists({
    messages: [
      thread(message("message-1", { created_at: "2026-09-09T00:00:00Z" })),
      thread(message("message-2", { created_at: "2026-09-09T00:05:00Z" })),
    ],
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
    expect(pins.map((button) => button.getAttribute("aria-pressed"))).toEqual(["false", "false"]);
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
    // A card built from `/messages` has no event id at all: it pins under its own id.
    expect([...saved].sort()).toEqual([
      "pinned_items:message:message-1",
      "pinned_items:message:message-2",
    ]);
  } finally {
    unmount?.();
    api.getMyState = originalGetMyState;
    api.putIssueState = originalPutIssueState;
    stub.restore();
  }
});

/** How tall each card stands in `readsOfOneScroll`. */
const STACKED_CARD_HEIGHT = 100;

/**
 * The elements whose rects one scroll of the reader's reads, down a Conversation of `cards`
 * message cards, and the card the focus is in. happy-dom lays nothing out, so each card stands
 * `STACKED_CARD_HEIGHT` px tall one under the other down the page, an element inside a card
 * where its card stands, and the window is scrolled to the last ten cards, every card above
 * them out of the view. The focus is on the first card's Pin, far above the view, so the
 * reader's scroll names that card and the anchor keeps the first card in view in its stead
 * (`rowToKeep`).
 */
async function readsOfOneScroll(cards: number): Promise<{ focused: Element; read: unknown[] }> {
  const stub = stubLists({
    messages: Array.from({ length: cards }, (_, index) =>
      thread(
        message(`message-${index}`, {
          created_at: new Date(Date.UTC(2026, 8, 9) + index * 1000).toISOString(),
        })
      )
    ),
  });
  const order = new Map<Element, number>();
  const rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const card = this.closest("[data-turn]");
    const index = card === null ? undefined : order.get(card);
    return index === undefined
      ? new DOMRect()
      : new DOMRect(0, index * STACKED_CARD_HEIGHT - window.scrollY, 100, STACKED_CARD_HEIGHT);
  });
  const setScrollY = (y: number) =>
    Object.defineProperty(window, "scrollY", { configurable: true, value: y, writable: true });
  setScrollY(0);
  const queryClient = newQueryClient();
  queryClient.setQueryData<UserState>(["user-state"], { "CORE-1": issueState() });
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  try {
    // The list is drawn a few cards a step, and the scroll comes once every card is drawn. The
    // wait counts the cards by their attribute: a text query walks every node of the page.
    await waitFor(() => expect(document.querySelectorAll("[data-turn]")).toHaveLength(cards));
    const drawn = [...document.querySelectorAll<HTMLElement>("[data-turn]")];
    for (const [index, card] of drawn.entries()) order.set(card, index);
    const focused = drawn[0];
    const at = (cards - 10) * STACKED_CARD_HEIGHT + STACKED_CARD_HEIGHT / 2;
    setScrollY(at);
    // The browser's scroll event for the page at the last ten cards, which user-event has no
    // form for: the tab reads that the reader has left the newest card.
    fireEvent.scroll(document);
    act(() => {
      within(focused).getByRole("button", { name: "Pin" }).focus({ preventScroll: true });
    });

    // The reader turns the wheel, which makes the scroll that follows theirs; user-event has no
    // wheel.
    fireEvent.wheel(document, { deltaY: STACKED_CARD_HEIGHT });
    setScrollY(at + STACKED_CARD_HEIGHT);
    rects.mockClear();
    // The browser's scroll event for the reader's scroll, which user-event has no form for.
    fireEvent.scroll(document);
    return { focused, read: [...rects.mock.contexts] };
  } finally {
    view.unmount();
    rects.mockRestore();
    stub.restore();
  }
}

test(
  "a reader's scroll with the focus above the view reads rects by the cards in view, not by the cards above it",
  withScrollY(async () => {
    const short = await readsOfOneScroll(25);
    const long = await readsOfOneScroll(100);
    // The scroll read the focus's card, which it names, and so looked for the card to keep in
    // its stead.
    expect(short.read).toContain(short.focused);
    expect(long.read).toContain(long.focused);
    // Four times the cards, 90 above the view against 15, cost a binary search over their tops
    // about two reads more, where a walk down every card above the view would read about 75 more.
    expect(long.read.length).toBeLessThanOrEqual(short.read.length + 4);
  })
);

test("agent authors render the registry title and fall back to a short id", async () => {
  const stub = stubLists({
    agents: [agent("0123456789abcdef", "Planner")],
    messages: [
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
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const turns = await screen.findByRole("list", { name: "Conversation turns" });
    await within(turns).findByText("Planner");
    expect(within(turns).getByText("session:fedcba98…")).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

// Each issue a status change's option moves or unlinks, and each closed issue that a reopen moves
// to in progress, gets a
// comment written as Dispatch's system actor: no person and no session. Its thread names it as
// `AgentName` names every actor that is not a session, by its id, and reads no registry for it.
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
    // A thread names its comments' authors once it is open.
    await user.click(within(turn).getByRole("button", { name: "Expand thread" }));
    expect(await within(turn).findByText(/^parent-status-rule ·/)).toBeInTheDocument();
  } finally {
    view.unmount();
    stub.restore();
  }
});

// A closed issue takes a message's retry and replies, so its card offers them as an open one does.
test("offers targeted-message retries and Reply on a closed issue", async () => {
  const stub = stubLists({
    messages: [
      thread(
        message("message-1", {
          deliveries: [attempt({ error: `${NO_LIVE_SESSION} s1`, state: "failed" })],
          target: "session:s1",
        })
      ),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient, true));

  try {
    await screen.findByText(new RegExp(`Failed: ${NO_LIVE_SESSION} s1`));
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    const turns = screen.getByRole("list", { name: "Conversation turns" });
    expect(within(turns).getByRole("button", { name: "Reply" })).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

// A failed attempt that carries an envelope id was failed by the session's own error reply
// after Dispatch recorded the send (`rowAnsweredWithError`); that attempt gets a mode change,
// not a same-mode Retry whose repeated key the stream has already stored.
test("a targeted message its session answered with an error offers a mode change, not Retry", async () => {
  const stub = stubLists({
    messages: [
      thread(
        message("message-1", {
          deliveries: [
            attempt({ envelope_id: "envelope-1", error: "side turn failed", state: "failed" }),
          ],
          target: "session:s1",
        })
      ),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText(`Failed: side turn failed. ${answeredWithErrorGuidance("card")}`);
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Use Send instead" })).toBeTruthy();
  } finally {
    view.unmount();
    stub.restore();
  }
});

// A mention's row carries the same mark. The mention list has no mode-change action, so the
// attempt gets no Retry and is pointed at a new comment; the failure Dispatch recorded for the
// same attempt keeps its Retry.
test("a mention its session answered with an error is pointed at a new comment, not Retry", async () => {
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
    ],
  });
  const queryClient = newQueryClient();
  let view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    // The recipient is the session the attempt recorded, drawn by `AgentName` (an unlisted
    // session reads by its short id) with its live link.
    await screen.findByText(
      wholeText(`session:worker… · failed · worker failed. ${answeredWithErrorGuidance("mention")}`)
    );
    expect(document.querySelector('[data-agent-name="worker"] a')?.getAttribute("href")).toBe(
      "/agents/worker/live"
    );
    screen.getByText(
      wholeText(
        `session:reviewer… · failed · reviewer failed. ${safeRetryGuidance("mention", "reviewer failed")}`
      )
    );
    expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
    view.unmount();

    // A closed issue takes a retry and a new comment, so it says both sentences, with the Retry,
    // as an open one does.
    view = render(tab({ "CORE-1": issueState() }, true, queryClient, true));
    await screen.findByText(
      wholeText(`session:worker… · failed · worker failed. ${answeredWithErrorGuidance("mention")}`)
    );
    screen.getByText(
      wholeText(
        `session:reviewer… · failed · reviewer failed. ${safeRetryGuidance("mention", "reviewer failed")}`
      )
    );
    expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
  } finally {
    view.unmount();
    stub.restore();
  }
});

// A delete ends each send of its post still pending, with its own words, and Dispatch refuses
// every new delivery of a deleted post (409 POST_DELETED). So the attempt a comment's delete
// ended reads the delete's words alone, never that it failed, with no Retry, while a standing
// comment's failed mention still reads as failed and keeps its Retry; and a deleted targeted
// message's card says the delete ended it and offers neither Retry nor a mode change.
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
    ],
    messages: [
      thread(
        message("message-1", {
          ...deletion,
          body: "",
          deliveries: [attempt({ error: DELETED_POST_DELIVERY_ERROR, state: "failed" })],
          target: "session:s1",
        })
      ),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText(wholeText("session:worker… · Ended by the post's delete"));
    expect(
      screen.queryByText(wholeText(`session:worker… · failed · ${DELETED_POST_DELIVERY_ERROR}`))
    ).toBeNull();
    screen.getByText(
      wholeText(
        `session:reviewer… · failed · reviewer failed. ${safeRetryGuidance("mention", "reviewer failed")}`
      )
    );
    const card = (await screen.findByText("Ended by the post's delete")).closest(
      "[data-turn]"
    ) as HTMLElement;
    expect(within(card).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(within(card).queryByRole("button", { name: /instead/ })).not.toBeInTheDocument();
    // The one Retry on the page is the standing comment's.
    expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a targeted message asked by a session names that session as the asker", async () => {
  const asker = { id: "s2", kind: "session", origin: { session_title: "reviewer" } } as const;
  const stub = stubLists({
    agents: [agent("s1", "planner")],
    messages: [
      thread(
        message("message-2", {
          author: asker,
          body: "Is the build green?",
          deliveries: [attempt({ message_id: "message-2" })],
          target: "session:s1",
        })
      ),
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    // The recipient is the session the attempt reached, by its registry title, and links to it.
    // The headline comes first; the retry row's sentences name the same session.
    const [recipient] = await screen.findAllByRole("link", { name: "planner" });
    expect(recipient?.getAttribute("href")).toBe("/agents/s1/live");
    expect(recipient?.closest("p")?.textContent?.startsWith("Asking planner (BTW) ·")).toBe(true);
    expect(screen.getByRole("link", { name: "reviewer" })).toHaveAttribute(
      "href",
      "/agents/s2/live"
    );
    expect(screen.queryByText("alice")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    stub.restore();
  }
});

// A closed issue takes comments and message replies, so its Conversation keeps the composer.
test("renders the message composer on an open issue and a closed one alike", async () => {
  const stub = stubLists({ messages: [thread(message("message-1"))] });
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
  // The link is built by `documentItemPath`, the one builder that knows a primary document is
  // the issue's Spec tab; the hand-assembled href it replaced always named the artifact route.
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
    expect(screen.getByText("Ship it?")).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "Open" }));
    expect(screen.queryByText("Ship it?")).not.toBeInTheDocument();
    expect(screen.getByText("An open thread")).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "Closed" }));
    expect(screen.getByText("Ship it?")).toBeTruthy();
    expect(screen.queryByText("An open thread")).not.toBeInTheDocument();

    // Not persisted: a reader who filtered on an earlier visit meets the whole conversation.
    view.unmount();
    const revisit = render(tab({ "CORE-1": issueState() }, true, queryClient));
    try {
      await screen.findByText("An open thread");
      expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
      expect(screen.getByText("Ship it?")).toBeTruthy();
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
    // The session's stamped title names it when the registry has no live one.
    expect(within(turns).getAllByText("Implementer")).toHaveLength(2);
    // The body is read only once the reader asks for it.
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
    // Arrays and objects are indented JSON; strings and numbers are text.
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

// The words a handoff's session wrote are drawn by the renderer from the reading the server
// sends for each (`field_trees`, keyed by the text's JSON Pointer into the body - `/summary` for a
// field, `/proof/<n>` for a proof entry - and `` for a body that is no JSON object), so a
// reference in them reads as its target's name and the page parses none of them: the tree here
// reads `**Second** pass` where the field says `Second pass`. A field of JSON stays the JSON it
// is (`conversation-handoff-data`).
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

// A field of JSON is drawn in a box no taller than 16 rem, which scrolls once its text runs past
// it, and Firefox makes a box that scrolls a Tab stop of its own: the box is then a region named
// as the issue page names its own box of a handoff's JSON text. The test's DOM loads no
// stylesheet and lays nothing out, so the case gives the box its scroll and its overflow.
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
  // Each axis by its own property: the test's DOM computes no axis from the `overflow` shorthand.
  sheet.textContent = ".overflow-auto{overflow-x:auto;overflow-y:auto}";
  document.head.append(sheet);
  const restore = overflowing("[data-handoff-field] pre");
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    await user.click(await screen.findByRole("button", { name: "Show fields" }));
    await screen.findByText("Second pass");
    // The box is named in the microtask after the commit that draws it.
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

// A field named `proof.0` and the first entry of `proof` are two texts with two keys
// (`/proof.0`, `/proof/0`), so each draws its own tree: here a word in strong type for the one
// and in emphasis for the other, which their own words write neither of.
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

// A tree is looked up among the answer's own keys alone: a field named after a member every
// object inherits - `constructor`, `toString` - whose tree the answer does not hold (an empty
// string has none) reads no such member as its tree, and is drawn from its own words.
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
    // The oldest reply sits behind the card's fold, which the landing opens.
    const marked = await screen.findByText("The oldest reply");
    const row = marked.closest("[data-reply]");
    expect(row?.getAttribute("aria-current")).toBe("true");
    expect(
      view.container.querySelector('[data-turn="ask:ask-1"]')?.getAttribute("aria-current")
    ).toBe("true");
    // The row's own thread seeds the card, so the page makes no per-ask thread request.
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    scrollIntoView.mockRestore();
    stub.restore();
  }
});

test("refreshing the conversation's asks redraws only the card whose row changed", async () => {
  const unchanged = askRow({ id: "ask-unchanged", question: "Keep this question?" });
  const changed = askRow({ id: "ask-changed", question: "Original question?" });
  const stub = stubLists({ asks: [unchanged, changed] });
  const draw = spyOn(askCard, "AskCard");
  const held = spyOn(nearCards, "HeldUntilNear");
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const queryKey = ["asks", "CORE-1", "thread"];

  try {
    await screen.findByText("Keep this question?");
    await screen.findByText("Original question?");
    const originalStamp = queryClient.getQueryState(queryKey)?.dataUpdatedAt;
    expect(originalStamp).toBeGreaterThan(0);
    draw.mockClear();
    held.mockClear();

    stub.lists.asks = [structuredClone(unchanged), { ...changed, question: "Revised question?" }];
    setSystemTime(new Date(now + 100));
    await act(() => queryClient.invalidateQueries({ queryKey, exact: true }));

    await screen.findByText("Revised question?");
    expect(queryClient.getQueryState(queryKey)?.dataUpdatedAt).toBeGreaterThan(originalStamp ?? 0);
    expect(draw.mock.calls.map(([props]) => props.ask.id)).not.toContain("ask-unchanged");
    expect(held.mock.calls.map(([props]) => props.id)).not.toContain("ask:ask-unchanged");
  } finally {
    view.unmount();
    draw.mockRestore();
    held.mockRestore();
    stub.restore();
  }
});

// A thread the reader has open is in their hand: resolving its comment leaves the card, its open
// thread and the reply they are writing where they are, whatever the filter would do with it,
// until they close the thread.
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

// Resolve inside a thread closes it once the server takes it, never before: a refusal leaves the
// thread open with the reply the reader was writing, and the Retry that lands closes it.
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
    // The Conversation's comments read: the paged route's (`conversationCommentsQuery`).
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
    // The shell renders the tab inside main.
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

// Under Open, the reader's own Resolve in the phone thread closes the thread once the server takes
// it, and the thread view gives the focus back to the card's Expand thread that opened it. The
// read the landing starts then drops the resolved comment, that Expand thread with it, and the
// Resolve's press, which the closing view handed to the opener, is still out through that read
// (`useCommentActionQueue` waits for it), so the focus goes on to the control now at its place.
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

test("changing an ask does not redraw a comment whose Resolve failure is unchanged", async () => {
  const user = userEvent.setup();
  const ask = askRow({ question: "Original question?" });
  const stub = stubLists({
    asks: [ask],
    comments: [comment("root-comment", { body: "Root comment" })],
  });
  const resolve = spyOn(api, "resolveComment").mockRejectedValue(
    new ApiError(409, { error: "Could not resolve the comment." })
  );
  const held = spyOn(nearCards, "HeldUntilNear");
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  try {
    await screen.findByText("Original question?");
    await user.click(await screen.findByRole("button", { name: "Expand thread" }));
    await user.click(await screen.findByRole("button", { name: "Resolve" }));
    await screen.findByText("Could not resolve the comment.");
    held.mockClear();

    stub.lists.asks = [{ ...ask, question: "Revised question?" }];
    await act(() =>
      queryClient.invalidateQueries({ queryKey: ["asks", "CORE-1", "thread"], exact: true })
    );

    await screen.findByText("Revised question?");
    expect(screen.getByText("Could not resolve the comment.")).toBeInTheDocument();
    expect(held.mock.calls.map(([props]) => props.id)).not.toContain("comment:root-comment");
  } finally {
    view.unmount();
    held.mockRestore();
    resolve.mockRestore();
    stub.restore();
  }
});

/** A tab whose one comment the reader resolves: `land` lets the server take the Resolve, after
 *  which the comments read lists the comment resolved, and `refuse` refuses the reply sent. */
function ownResolveOverAReply() {
  const root = comment("root-comment", { body: "Root comment" });
  const stub = stubLists({ comments: [root] });
  const resolution = Promise.withResolvers<void>();
  const reply = Promise.withResolvers<Comment>();
  // The Conversation's comments read: the paged route's (`conversationCommentsQuery`).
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
      // The read after the Resolve lists the comment resolved, so only a hold keeps its thread.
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

// A decision closes its thread once the server takes it, and the thread's reply stays the
// reader's: the refusal it holds, and the comment that reply answers, outlive the reader's own
// Resolve on a phone as they do at a desktop width.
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

// The same, with the reply refused while the Resolve is still out: the decision lands on a thread
// that already shows the refusal.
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

// The thread card's own reply, at a phone width and at a desktop one: the reader's own Resolve
// closes the thread and keeps the reply's refusal for the thread's return.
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

// The thread composer's refusal is its comment's. Left with Back while its send was out, it comes
// back in that comment's thread: another comment's Reply opens it there, rather than readdressing
// the composer, and its draft, to the other comment.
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

// At a desktop width a comment's Reply answers the same docked composer and send name the phone
// thread composer uses on a phone, so the same hazard applies: a refusal the composer holds for
// one comment must redirect, not be silently overwritten, when the reader taps Reply on a
// different one.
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

// A reply Dispatch refused is held in the tab, and the Conversation drawn again - another tab's
// issue page choice draws today's page anew - shows it again, with its draft and its refusal
// (`useHeldReplyTo`). The Reply that put the focus in the field ended long before, so the reply
// drawn again takes none and the focus stays on the body; the reader's next Reply takes it. The
// module doc of `components/focus-place.ts` states the rule.
test("a refused reply the Conversation draws again as it mounts takes no focus, and the reader's next Reply does", async () => {
  const user = userEvent.setup();
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  // A message's Reply uses the docked field at every width. A comment also mounts an inline
  // composer under hidden={hideReplyComposer}; happy-dom would let that hidden field steal focus.
  const stub = stubLists({
    messages: [
      thread(message("message-a", { body: "Message A", created_at: "2026-09-20T00:00:00Z" })),
      thread(message("message-b", { body: "Message B", created_at: "2026-09-20T00:01:00Z" })),
    ],
  });
  const createMessage = spyOn(api, "createMessage").mockRejectedValue(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const queryClient = newQueryClient();
  let view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const turn = (id: string) => {
    const element = view.container.querySelector<HTMLElement>(`[data-turn="message:${id}"]`);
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
    expect(createMessage).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createMessage.mockRestore();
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
  // The prefilled mention's pill asks once about the session the registry does not list.
  const known = spyOn(api, "getKnownSessions").mockResolvedValue({ sessions: [] });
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

// A message's Reply answers the same docked composer at every width, not gated on the phone
// viewport the way a comment's is, so the hazard, and the redirect that closes it, hold here too.
test("another message's Reply redirects onto the one whose refusal the docked composer holds", async () => {
  const user = userEvent.setup();
  const stub = stubLists({
    messages: [
      thread(message("message-1", { body: "Message A", created_at: "2026-09-09T00:00:00Z" })),
      thread(message("message-2", { body: "Message B", created_at: "2026-09-09T00:05:00Z" })),
    ],
  });
  const reply = Promise.withResolvers<Message>();
  const createMessage = spyOn(api, "createMessage").mockImplementation(() => reply.promise);
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const turn = (id: string) => {
    const element = view.container.querySelector<HTMLElement>(`[data-turn="message:${id}"]`);
    if (element === null) throw new Error(`expected ${id}'s turn`);
    return element;
  };

  try {
    await screen.findByText("Message A");
    await user.click(within(turn("message-1")).getByRole("button", { name: "Reply" }));
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Reply meant for A");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createMessage).toHaveBeenCalledTimes(1));
    await act(async () => {
      reply.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }));
      await reply.promise.catch(() => {});
    });
    await within(composer).findByText(refusedText);

    await user.click(within(turn("message-2")).getByRole("button", { name: "Reply" }));
    expect(within(composer).getByText(/Message A/)).toBeTruthy();
    expect(within(composer).queryByText(/Message B/)).not.toBeInTheDocument();
    expect(within(composer).getByText(refusedText)).toBeTruthy();
    expect(field.value).toBe("Reply meant for A");
    expect(createMessage).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createMessage.mockRestore();
    stub.restore();
  }
});

// The docked composer is one box for the issue, whose reply its Reply and Cancel reply move. Cancel
// reply is the reader's own move, so a reply Dispatch refused goes with it: the box shows the draft
// as a new comment, with its Retry at once, and that Retry posts it as one, a new write under a
// key of its own.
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

// The docked composer stays when the reader ends its reply: only the reply's line goes, Cancel
// reply with it. The focus goes to the composer's field, which keeps the draft, and not to the
// page's body.
test("the docked composer's Cancel reply pressed from the keyboard hands the focus to its field", async () => {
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
    await user.keyboard("{Enter}");
    await waitFor(() => expect(cancel.isConnected).toBe(false));
    await afterFrameAndTasks();
    expect({
      onBody: document.activeElement === document.body,
      onField: document.activeElement === field,
    }).toEqual({ onBody: false, onField: true });
  } finally {
    view.unmount();
    stub.restore();
    stopFocusFixup();
  }
});

/** The Conversation at a phone width over one comment, `Comment A`, whose comment writes
 *  `createComment` answers. */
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

/** Opens the thread of `turn`'s comment with its Reply, and writes `body` in the thread
 *  composer. Answers the thread view. */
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

/** Presses the thread composer's own close in `dialog` from the keyboard: Escape in its field when
 *  `button` is null, else Enter on the button of that name. Answers the field. */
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

// On a phone a comment's Reply answers in its thread, by a composer of its own that Cancel reply
// ends. Cancel reply is the reader's own move to the issue's address all the same, so a reply
// Dispatch refused goes with it, as it goes with the docked composer's own Cancel reply: the
// docked composer the reader comes back to shows the text and the refusal, and its Retry posts a
// new comment under a key of its own.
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

// The draft goes with the reader's own move whether or not it was ever sent: a reply typed in the
// thread and cancelled is the docked composer's draft, and nothing goes until Send there.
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

// A docked composer holding a draft of its own is never written over. The thread composer's
// Cancel reply then puts it away as it stands, its refusal with it: Back keeps both, the docked
// draft is as the reader left it, the docked composer says the reply is kept and how to go on with
// it, and the comment's Reply brings the thread's reply back and the line goes.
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
    // The thread covers the docked composer until Back, so this is the line's first time on
    // screen; a status the reader cannot see is no role the query finds.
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

/** What a send the reader stopped says in its composer at its own address, in a comment's words:
 *  Dispatch has not confirmed it, it may have been posted, and its Retry asks again under its own
 *  key. */
const stoppedText = STOPPED_NOTES.comment;

/** The phone thread composer's send name, and the one of `Comment A`'s thread card's own reply. */
const threadComposerKey: MutationKey = ["conversation-composer", "CORE-1", "phone-thread"];
const cardReplyKey = threadReplySendKey(["conversation-composer", "CORE-1"], "comment-a");

/** The reply to `Comment A` a stopped send answers (`stopReplySend`). */
const commentAReply = {
  actor: alice,
  excerpt: "Comment A",
  id: "comment-a",
  parentKind: "comment",
} as const;

// Back is a move of the host's, not one the reader makes with the composer's own controls, so it
// carries the thread composer's draft nowhere: the draft is held for the comment it answers, and
// that comment's Reply brings it back - its text, a refusal's note, and a stopped send's note
// that it may have been delivered. Nothing is sent meanwhile.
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
      // The text and the note in one comparison, so a row that fails says which of them is gone.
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

// The thread composer's own close - Cancel reply, Escape in its field, or Discard draft over a
// stopped send - takes it off the thread view, which stays open on the comment: the focus goes to
// that comment's Reply in the thread view, the control that opened the composer, and not to the
// page's body.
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

// A send of the tab's holds every Reply while it is out, the thread view's too, and leaves Back
// alone. The thread composer the reader left with Back before the docked composer's Send shows
// again with its comment's thread, and its own close, Escape in its field, hands the focus to Back,
// rather than to the page's body.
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
      back: back.disabled,
      reply: within(dialog).getByRole<HTMLButtonElement>("button", { name: "Reply" }).disabled,
    }).toEqual({ back: false, reply: true });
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

// The thread composer's Retry goes as its press sends the refused reply again, and the shared
// hand-off walks the focus back onto Send, held while the reply is out. The reply's landing ends
// the reply and takes the composer away, Send with it: the press that put the focus on Send
// follows it there (`focus-place.ts`'s `follow`), so the focus goes on from its place.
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

// The thread card's own reply holds Back while it is out, and every Reply with it. The thread
// composer's stopped reply, drawn again as the tab mounts, shows with its comment's thread, and its
// own close, Escape in its field, hands the focus to the thread's list, rather than to the page's
// body.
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
    expect({
      back: within(dialog).getByRole<HTMLButtonElement>("button", { name: "Back" }).disabled,
      reply: within(dialog).getByRole<HTMLButtonElement>("button", { name: "Reply" }).disabled,
    }).toEqual({ back: true, reply: true });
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

// The docked composer takes no draft over one of its own, so the thread composer's own close over
// a docked draft puts its reply away: the composer stays in the thread view, hidden, for the
// comment's Reply to bring back. Hidden with the focus inside it, it has left the reader all the
// same, so the focus goes to that comment's Reply in the thread view, not to the page's body.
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

// The thread card's own reply lives in the thread view, which Back takes off the page: Back is the
// host's move all the same, so the card's draft is held for its thread, and opening the thread
// again brings it back, with a refusal's note or a stopped send's.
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
  "shows Jump to latest until the reader returns to the top",
  withScrollY(async () => {
    const layout = installScrollLayoutMocks();
    const stub = stubLists({ messages: [thread(message("message-1", { body: "A message" }))] });
    const queryClient = newQueryClient();
    const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

    try {
      await screen.findByText("A message");
      await waitFor(() => expect(window.scrollY).toBe(RESTING_SCROLL_Y));
      expect(screen.queryByTestId("jump-to-latest")).not.toBeInTheDocument();

      Object.defineProperty(window, "scrollY", {
        configurable: true,
        value: 4_500,
        writable: true,
      });
      act(() => {
        window.dispatchEvent(new Event("scroll"));
      });
      expect(screen.getByTestId("jump-to-latest")).toBeTruthy();

      Object.defineProperty(window, "scrollY", {
        configurable: true,
        value: RESTING_SCROLL_Y,
        writable: true,
      });
      act(() => {
        window.dispatchEvent(new Event("scroll"));
      });
      await waitFor(() => expect(screen.queryByTestId("jump-to-latest")).not.toBeInTheDocument());
    } finally {
      view.unmount();
      layout.restore();
      stub.restore();
    }
  })
);

test(
  "Jump to latest counts the unread conversations and returns to the newest",
  withScrollY(async () => {
    const user = userEvent.setup();
    const layout = installScrollLayoutMocks();
    const stub = stubLists({
      comments: [
        comment("comment-1", { body: "A read comment", created_at: "2026-09-20T00:00:00Z" }),
        comment("comment-2", { body: "An unread comment", created_at: "2026-09-20T00:05:00Z" }),
      ],
      unread: [headEvent(9, "2026-09-20T00:05:00Z")],
    });
    const queryClient = newQueryClient();
    const view = render(tab({ "CORE-1": issueState([], 3) }, true, queryClient));

    try {
      await screen.findByText("An unread comment");
      await waitFor(() => expect(window.scrollY).toBe(RESTING_SCROLL_Y));
      Object.defineProperty(window, "scrollY", {
        configurable: true,
        value: 4_500,
        writable: true,
      });
      act(() => {
        window.dispatchEvent(new Event("scroll"));
      });

      const pill = await screen.findByTestId("jump-to-latest");
      expect(pill.textContent).toBe("Jump to latest · 1 new");
      await user.click(pill);
      await waitFor(() => expect(window.scrollY).toBe(RESTING_SCROLL_Y));
    } finally {
      view.unmount();
      layout.restore();
      stub.restore();
    }
  })
);

// The pill scrolls to the first card on the page and labels itself with a count: both have to
// read the same list. With the filter on Open and the only unread conversation resolved, a count
// taken over the whole set would promise `· 1 new` and land the reader on a card carrying no
// `New` mark, with the conversation it counted not on the page at all.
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
  "a reader pinned to the top stays pinned when a conversation arrives",
  withScrollY(async () => {
    const layout = installScrollLayoutMocks();
    const stub = stubLists({
      messages: [thread(message("message-1", { body: "A message" }))],
    });
    const queryClient = newQueryClient();
    const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

    try {
      Object.defineProperty(window, "scrollY", { configurable: true, value: 0, writable: true });
      await screen.findByText("A message");
      await waitFor(() => expect(window.scrollY).toBe(RESTING_SCROLL_Y));
      expect(screen.queryByTestId("jump-to-latest")).not.toBeInTheDocument();

      stub.lists.messages = [
        thread(message("message-1", { body: "A message" })),
        thread(
          message("message-2", { body: "Incoming message", created_at: "2026-09-09T00:05:00Z" })
        ),
      ];
      await act(async () => {
        await queryClient.invalidateQueries({ queryKey: ["issue-messages", "CORE-1"] });
      });

      await screen.findByText("Incoming message");
      expect(
        Array.from(view.container.querySelectorAll("[data-turn]")).map((turn) =>
          turn.getAttribute("data-turn")
        )
      ).toEqual(["message:message-2", "message:message-1"]);
      expect(screen.queryByTestId("jump-to-latest")).not.toBeInTheDocument();
      expect(window.scrollY).toBe(RESTING_SCROLL_Y);
    } finally {
      view.unmount();
      layout.restore();
      stub.restore();
    }
  })
);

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
    const known = spyOn(api, "getKnownSessions").mockResolvedValue({ sessions: [] });
    const queryClient = newQueryClient();
    const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
    try {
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
  const known = spyOn(api, "getKnownSessions").mockResolvedValue({ sessions: [] });
  const answer = Promise.withResolvers<CommentDelivery>();
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  try {
    const list = await screen.findByRole("list", { name: "Mention deliveries" });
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

// The tab's store starts with the delivery targets' rows as the client holds them
// (`cachedAgentStates`), and the tab's read of them (`TabAgents`) gives those same rows as it
// mounts, in an array of its own. So on a return to a tab whose reads have all answered, each
// part of a card that judges a delivery's capabilities against them (`useTabAgents`) is drawn
// once in the commit that mounts the tab, and already judges by them.
test("on a return to the tab, each part that judges a delivery's capabilities is drawn once", async () => {
  const stub = stubLists({
    agents: [agent("s1", "Planner", ["btw"]), agent("worker-session", "Worker")],
    comments: [
      comment("comment-1", {
        body: "@Worker take a look",
        deliveries: [mentionAttempt({ error: "no live session worker" })],
        mentions: [
          { delivery: "steer", session_id: "worker-session", target: "session:worker-session" },
        ],
      }),
    ],
    messages: [
      thread(message("message-1", { deliveries: [attempt()], target: "session:s1" }), [
        message("reply-1", {
          created_at: "2026-09-09T00:01:00Z",
          deliveries: [attempt({ message_id: "reply-1" })],
          in_reply_to: "message-1",
        }),
      ]),
    ],
  });
  const drawn = spyOn(tabValues, "useTabAgents");
  const queryClient = newQueryClient();
  let view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText(wholeText("Worker no longer supports Send."));
    view.unmount();
    drawn.mockClear();

    view = render(tab({ "CORE-1": issueState() }, true, queryClient));
    expect(screen.getByText(wholeText("Worker no longer supports Send."))).toBeTruthy();
    expect(screen.getAllByText(wholeText("Planner does not support Send — use BTW."))).toHaveLength(
      2
    );
    expect(
      within(screen.getByRole("list", { name: "Replies" })).getAllByRole("listitem")
    ).toHaveLength(1);
    expect(
      drawn,
      "the draws of the targeted message's retry row, its reply's and the comment's mention list"
    ).toHaveBeenCalledTimes(3);
  } finally {
    view.unmount();
    drawn.mockRestore();
    stub.restore();
  }
});

// A targeted message's card holds its text and every reply's, hundreds of components on the
// largest issue, and the tab's roster changes each time a newly drawn card brings a delivery
// target whose row is not read yet: it goes unknown, then comes back. Each part that judges a
// delivery's capabilities reads the roster itself, so a change of it draws those parts and no
// text of the card or of its replies.
test("a change of the delivery targets' rows draws no text of a targeted message or its replies", async () => {
  const stub = stubLists({
    agents: [agent("s1", "Planner", ["btw"])],
    messages: [
      thread(message("message-1", { deliveries: [attempt()], target: "session:s1" }), [
        message("reply-1", {
          created_at: "2026-09-09T00:01:00Z",
          deliveries: [attempt({ message_id: "reply-1" })],
          in_reply_to: "message-1",
        }),
      ]),
    ],
  });
  const bodies = spyOn(postBody, "PostBody");
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const unsupported = wholeText("Planner does not support Send — use BTW.");
    await waitFor(() => expect(screen.getAllByText(unsupported)).toHaveLength(2));
    bodies.mockClear();

    stub.lists.agents = [agent("s1", "Planner", ["btw", "steer"])];
    await act(() => queryClient.invalidateQueries({ queryKey: ["agent-states"] }));
    await waitFor(() => expect(screen.queryAllByText(unsupported)).toHaveLength(0));
    expect(
      screen
        .getAllByRole("button", { name: "Use Send instead" })
        .map((b) => b.hasAttribute("disabled"))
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
    // The role's live holder changed since the failed attempt and does not advertise steer,
    // even though the delivery's own recorded session_id (the old holder) is a stale reference.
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
  } finally {
    await act(async () =>
      answer.resolve(mentionAttempt({ attempt: 2, error: null, state: "sent" }))
    );
    view.unmount();
    retry.mockRestore();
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
    // Both clicks fire in the same task, before any re-render could hold the button - the window
    // a check of the held state (which lags on React state) cannot catch. user-event has no form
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

// A mention's Retry is held while its retry is out, by `aria-disabled`, never `disabled`
// (`pressHeld`): the pressed Retry keeps the focus through the write, and a second press, by key or
// by pointer, sends nothing.
test("a mention's held Retry keeps the focus while its retry is out, and a second press sends nothing", async () => {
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
  const queryClient = newQueryClient();
  // The retry's answer, held until the case gives it inside `act`.
  const answer = Promise.withResolvers<CommentDelivery>();
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await pressHeld(user, await screen.findByRole("button", { name: "Retry" }), {
      name: "Retry",
      sent: () => createCommentDelivery.mock.calls.length,
    });
  } finally {
    await act(async () =>
      answer.resolve(mentionAttempt({ attempt: 2, error: null, state: "sent" }))
    );
    view.unmount();
    createCommentDelivery.mockRestore();
    stub.restore();
  }
});

test("a root targeted-message retry checks the role's current holder after a handoff, not the failed attempt's session", async () => {
  const stub = stubLists({
    // The role has since handed off; the live holder does not advertise steer.
    agents: [{ ...agent("new-reviewer-session", "New reviewer", ["btw"]), roles: ["reviewer"] }],
    messages: [
      thread(
        message("message-1", {
          // The failed attempt was recorded against the role's OLD holder.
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
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    // The new holder dropped steer, so the same-mode Retry of a steer attempt is refused.
    const sendNormally = await screen.findByRole("button", { name: "Retry" });
    expect(sendNormally.hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Use BTW instead" })).not.toHaveAttribute("disabled");
  } finally {
    view.unmount();
    stub.restore();
  }
});

test("a reply's targeted-message retry checks the thread's current role holder after a handoff", async () => {
  const stub = stubLists({
    agents: [{ ...agent("new-reviewer-session", "New reviewer", ["btw"]), roles: ["reviewer"] }],
    messages: [
      thread(
        message("message-1", {
          deliveries: [attempt({ delivery: "steer", session_id: "old-reviewer-session" })],
          target: "role:reviewer",
        }),
        [
          // A session answer marks the root "answered," suppressing its own retry row so only
          // the reply's retry row is under test below.
          message("message-3", {
            author: { id: "old-reviewer-session", kind: "session" },
            body: "Looking into it.",
            created_at: "2026-09-09T00:00:45Z",
            in_reply_to: "message-1",
          }),
          message("message-2", {
            body: "Any update?",
            created_at: "2026-09-09T00:01:00Z",
            // The reply's own failed delivery is recorded against the role's OLD holder too.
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
    ],
  });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    await screen.findByText("Any update?");
    // The new holder dropped steer, so the same-mode Retry of a steer attempt is refused.
    const sendNormally = await screen.findByRole("button", { name: "Retry" });
    expect(sendNormally.hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Use BTW instead" })).not.toHaveAttribute("disabled");
  } finally {
    view.unmount();
    stub.restore();
  }
});

for (const location of ["root", "reply"] as const) {
  for (const control of ["Retry", "Use BTW instead", "Use Send instead"] as const) {
    test(`${control} hands the focus on once its write lands`, async () => {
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
        delivery: control === "Use BTW instead" ? "btw" : "steer",
        message_id: id,
        state: "sent",
      });
      const parent = message("delivery-root", { target: "session:s1" });
      const post = (deliveries: MessageDelivery[]): MessageRead =>
        location === "root"
          ? thread({ ...parent, deliveries })
          : thread(parent, [message(id, { deliveries, in_reply_to: parent.id })]);
      const stub = stubLists({
        agents: [agent("s1", "Planner", ["btw", "steer"])],
        messages: [post([failed])],
      });
      const reread = Promise.withResolvers<MessageRead[]>();
      const list = api.listIssueMessages as Mock<typeof api.listIssueMessages>;
      const sent = Promise.withResolvers<MessageDelivery>();
      const retry = spyOn(api, "createMessageDelivery").mockReturnValue(sent.promise);
      const client = newQueryClient();
      // The shell renders the tab inside main.
      const view = render(<main>{tab({ "CORE-1": issueState() }, true, client)}</main>);
      try {
        const copy = await screen.findByRole("button", {
          name: `Copy reference dispatch://CORE-1/message/${id}`,
        });
        const turn = copy.closest<HTMLElement>("[data-turn]");
        if (turn === null) throw new Error("Expected the delivery's turn");
        const scope = within(turn);
        const button = scope.getByRole("button", { name: control });
        list.mockReturnValue(reread.promise);
        act(() => button.focus());
        await user.keyboard("{Enter}");
        expect(retry).toHaveBeenCalledTimes(1);

        const notices = holdNotifications();
        try {
          await act(async () => sent.resolve(success));
          expect(list).toHaveBeenCalledTimes(2);
        } finally {
          notices.tell();
        }
        await afterFrameAndTasks();
        expect(document.activeElement).toBe(button);
        await act(async () => reread.resolve([post([failed, success])]));
        await waitFor(() => expect(button).not.toBeInTheDocument());
        await afterFrameAndTasks();
        const surviving = [...scope.getAllByRole("button"), ...scope.getAllByRole("link")];
        expect<(Element | null)[]>(surviving).toContain(document.activeElement);
      } finally {
        sent.resolve(success);
        reread.resolve([post([failed, success])]);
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

// The tab's save of an edit reads the comments again once it lands (`readAfterOwnEdit`): the
// viewer's own edit event, arriving while that read is out, writes its mark beside the read and
// neither gives the read up nor asks it again.
test("Conversation keeps an edit's comments read through the viewer's own edit event", async () => {
  const user = userEvent.setup();
  const root = comment("root-comment", { body: "Root comment" });
  const reply = comment("reply-comment", { body: "Reply comment", reply_to: "root-comment" });
  const saved = { ...root, body: "Updated root", edited_at: EDITED_AT };
  const stub = stubLists({ comments: [root, reply] });
  // The Conversation's comments read: the paged route's (`conversationCommentsQuery`).
  const commentsRead = api.listCommentThreads as Mock<typeof api.listCommentThreads>;
  const read = Promise.withResolvers<CommentThreadPage>();
  const editComment = spyOn(api, "saveCommentBody").mockResolvedValue({
    blocks: [],
    body: saved.body,
    id: root.id,
    indexed: false,
  });
  // The client the app runs on (`main.tsx`): the read after the save goes out through its refetch.
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const key = conversationCommentsQuery("CORE-1").queryKey;
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const card = await openRootEdit(user, saved.body);
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    const before = commentsRead.mock.calls.length;
    commentsRead.mockImplementationOnce(() => read.promise);
    stub.lists.comments = [saved, reply];
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(commentsRead).toHaveBeenCalledTimes(before + 1));
    expect(editComment).toHaveBeenCalledWith(
      commentBodyRequest(root.id, { body: saved.body }, '"0"'),
      keyedAttempt
    );

    expectReadKept(queryClient, key, correction("comment", root.id, true), "alice");

    expect(commentsRead).toHaveBeenCalledTimes(before + 1);
    const marked = queryClient
      .getQueryData(key)
      ?.pages[0]?.threads?.find((row) => row.comment.id === root.id)?.comment;
    expect(marked?.edited_at).toBe(EDITED_AT);
    await act(async () => read.resolve(commentThreadPage([saved, reply])));
    await waitFor(() =>
      expect(within(card).getAllByRole("button", { name: "Edit" })).toHaveLength(2)
    );
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await waitFor(() => expect(card).toHaveTextContent(saved.body));
  } finally {
    await act(async () => {
      read.resolve(commentThreadPage([root, reply]));
      view.unmount();
    });
    editComment.mockRestore();
    stub.restore();
    queryClient.clear();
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

/**
 * Renders the Conversation on `lists` with `unread` thread ids unread for alice, the screen in
 * the test's hands, and every write it can make stubbed. `focusItemId` is the item a deep link
 * names.
 */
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

/** The shared dwell with the fake clock it moves: this file's tests leave installing the clock to
 *  the dwell rather than installing it at their head. */
async function dwellOnFakeClock(
  viewport: IntersectionControl,
  element: Element,
  placement?: Placement
) {
  jest.useFakeTimers();
  await dwellOn(viewport, element, placement);
}

/** A session's reply in a message thread. */
function sessionReply(id: string, parent: string, at: string): Message {
  return message(id, {
    author: { id: "s1", kind: "session" },
    body: `Session reply ${id}`,
    created_at: at,
    in_reply_to: parent,
  });
}

// A link to a message (`/issues/K/messages/<root>`) shows its thread's replies, which a message
// thread always renders, and they mark the thread read like any other view of them.
test("landing on a message thread shows its replies and marks the thread read through the newest", async () => {
  const reply = sessionReply("message-2", "message-1", "2026-09-09T00:05:00.25Z");
  const page = renderThreads(
    { messages: [thread(message("message-1", { body: "Status?" }), [reply])] },
    ["message-1"],
    "message-1"
  );
  try {
    await screen.findByText("Session reply message-2");
    const newest = page.turn("message:message-2");
    expect(page.viewport.observed()).toContain(newest);
    await dwellOnFakeClock(page.viewport, newest);
    expect(page.mark.mock.calls).toEqual([
      ["message-1", { read_through: "2026-09-09T00:05:00.25Z" }, keyedAttempt],
    ]);
  } finally {
    page.cleanup();
  }
});

// The root card wraps every reply, so a long exchange can be taller than the screen and never
// three-quarters on it; the mark watches the newest reply instead.
test("a message thread taller than the screen is marked read from its newest reply alone", async () => {
  const first = sessionReply("message-2", "message-1", "2026-09-09T00:05:00Z");
  const second = sessionReply("message-3", "message-1", "2026-09-09T00:06:00Z");
  const page = renderThreads(
    { messages: [thread(message("message-1", { body: "Status?" }), [first, second])] },
    ["message-1"]
  );
  try {
    await screen.findByText("Session reply message-3");
    act(() => page.viewport.show(page.turn("message:message-1"), { height: 3_000, visible: 300 }));
    await dwellOnFakeClock(page.viewport, page.turn("message:message-3"));
    expect(page.mark.mock.calls).toEqual([
      ["message-1", { read_through: "2026-09-09T00:06:00Z" }, keyedAttempt],
    ]);
    // The older reply is not what the mark watches.
    expect(page.viewport.observed()).not.toContain(page.turn("message:message-2"));
  } finally {
    page.cleanup();
  }
});

test("a targeted message's thread is marked read once its newest reply is on screen", async () => {
  const reply = sessionReply("message-2", "message-1", "2026-09-09T00:07:00Z");
  const page = renderThreads(
    {
      messages: [
        thread(message("message-1", { body: "Please rebase", target: "session:s1" }), [reply]),
      ],
    },
    ["message-1"]
  );
  try {
    await screen.findByText("Session reply message-2");
    await dwellOnFakeClock(page.viewport, page.turn("message:message-2"));
    expect(page.mark.mock.calls).toEqual([
      ["message-1", { read_through: "2026-09-09T00:07:00Z" }, keyedAttempt],
    ]);
  } finally {
    page.cleanup();
  }
});

test("a message thread the viewer has read is never watched for the Replies mark", async () => {
  const reply = sessionReply("message-2", "message-1", "2026-09-09T00:05:00Z");
  const page = renderThreads(
    { messages: [thread(message("message-1", { body: "Status?" }), [reply])] },
    []
  );
  try {
    await screen.findByText("Session reply message-2");
    expect(page.viewport.observed()).not.toContain(page.turn("message:message-2"));
  } finally {
    page.cleanup();
  }
});

// Every comment link opens the comment's thread on landing - a Replies row's, and equally the
// Inbox's, search's or a copied reference's - so its replies are on screen to read.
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
    // The reply can draw before the sign-in read enables its dwell watch. A browser reports the
    // element when observation starts; this test drives that report only after the watch exists.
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
  // The reply is read in the commit that mounts the dialog, which only a loaded engine draws
  // (`MarkdownBody`): the first body of a file takes the asynchronous path.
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

// The issue's watermark is the Conversation's to write, and only from the newest conversation:
// a single mark cannot say "I read the third card only". W38: the mark is a quiet write of the one
// write store, so it goes as the person reading (`Dispatch-Login`), under one key on every attempt,
// and a write Dispatch answers 503 is asked again under that key.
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

const NO_ARTIFACTS: ReadonlyMap<string, Artifact> = new Map();

/** CORE-1's Conversation under the viewer's states as the issue page's read of them holds them
 *  (`IssuePage`), so a write into that read reaches the tab as it does on the page. */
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

// A read of the viewer's issue states that was out when the read mark answered was answered from
// the states before the mark. When it lands after the mark's answer, it must not put back the
// issue's old read mark, which would count the conversation the reader just read unread again.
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

    // A read of the states goes out, as an event's refresh asks one, and is still out at the mark.
    act(() => {
      void queryClient.invalidateQueries({ queryKey: userStateQuery().queryKey });
    });
    await waitFor(() => expect(asked).toHaveLength(2));
    await dwellOnFakeClock(viewport, card);
    expect(putIssueState).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(lastReadSeq()).toBe(7));

    // The read asked before the mark answers the states from before it.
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

// The Conversation folds nothing and carries no order control: every thread in it reads the way
// the reader set the Inbox's View menu.
for (const order of ["oldest", "newest"] as const) {
  test(`a thread's replies read ${order} first`, async () => {
    const key = userPreferenceStorageKey("alice", "inbox.thread-order");
    window.localStorage.setItem(key, order);
    const stub = stubLists({
      messages: [
        thread(message("message-1"), [
          message("reply-1", { created_at: "2026-09-09T00:01:00Z", in_reply_to: "message-1" }),
          message("reply-2", { created_at: "2026-09-09T00:02:00Z", in_reply_to: "message-1" }),
        ]),
      ],
    });
    const queryClient = newQueryClient();
    // The browser's order is the signed-in person's, so the card waits on who they are.
    seedUnread(queryClient, { issue: "CORE-1" }, []);
    const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

    try {
      const replies = await screen.findByRole("list", { name: "Replies" });
      await waitFor(() =>
        expect(
          Array.from(replies.querySelectorAll("li"), (item) => item.getAttribute("data-turn"))
        ).toEqual(
          order === "oldest"
            ? ["message:reply-1", "message:reply-2"]
            : ["message:reply-2", "message:reply-1"]
        )
      );
    } finally {
      view.unmount();
      stub.restore();
      window.localStorage.removeItem(key);
    }
  });
}

// A message that is nothing but a reference shows the reference's card under it, as
// the margin's comments do.
test("a message that is nothing but a reference shows its card", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "in_progress",
    title: "The other issue",
  });
  const stub = stubLists({
    messages: [thread(message("message-1", { body: "dispatch://CORE-2" }))],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    const turn = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>('[data-turn="message:message-1"]');
      if (found === null) throw new Error("the turn has not rendered");
      return found;
    });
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

// A turn's text is its message's, so its `#id` resolves against the question map the
// server answers for that message (its issue's spec) - the one map the reference graph stores
// its edges from.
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
  const stub = stubLists({
    messages: [thread(message("message-1", { body: "See #q2 for the rollout." }))],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));

  try {
    const turn = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>('[data-turn="message:message-1"]');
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
    expect(getReferenceQuestions).toHaveBeenCalledWith("message", "message-1");
  } finally {
    view.unmount();
    stub.restore();
    getAsk.mockRestore();
    getReferenceQuestions.mockRestore();
  }
});

/** Where the card a link names is drawn in the page, how tall it is, and how tall the window
 *  is: happy-dom lays nothing out and scrolls nothing, so the rectangle the landing measures
 *  and the page's own scroll are stated here (`features/doc/readers-place.ts`). The page's
 *  placing port is `documentElement.clientHeight` - the window less a horizontal scrollbar,
 *  and there is none here - which happy-dom lays out as 0 and the row states with the window's
 *  height. */
const CARD_TOP = 1_200;
const CARD_HEIGHT = 100;
const WINDOW_HEIGHT = 800;

test("landing on the card a link names is the page's own move, and the reader's scroll is not", async () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const innerHeight = window.innerHeight;
  const scrollBy = window.scrollBy;
  const scrollTo = window.scrollTo;
  let scrolled = 0;
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => scrolled });
  Object.defineProperty(window, "innerHeight", {
    configurable: true,
    value: WINDOW_HEIGHT,
    writable: true,
  });
  const pagePort = Object.getOwnPropertyDescriptor(document.documentElement, "clientHeight");
  Object.defineProperty(document.documentElement, "clientHeight", {
    configurable: true,
    get: () => WINDOW_HEIGHT,
  });
  window.scrollBy = ((_x: number, y: number) => {
    scrolled += y;
  }) as typeof window.scrollBy;
  window.scrollTo = ((options?: ScrollToOptions | number, y?: number) => {
    const top = typeof options === "number" ? y : options?.top;
    if (top !== undefined) scrolled = top;
  }) as typeof window.scrollTo;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const card = this.hasAttribute("data-turn");
    const top = (card ? CARD_TOP : 0) - scrolled;
    const height = card ? CARD_HEIGHT : 0;
    return { bottom: top + height, height, top } as DOMRect;
  });
  const stub = stubLists({
    comments: [comment("comment-1", { body: "An open thread" })],
    handoffs: [handoffRecord("handoff-1", 1, "{}", "2026-09-10T09:00:00Z")],
  });
  const queryClient = newQueryClient();
  const view = render(
    tab({ "CORE-1": issueState() }, true, queryClient, false, new Map(), "handoff-1")
  );

  try {
    await screen.findByText("implement handoff, version 1");

    // The card a comment link names is brought to the middle of the window. That is the page
    // moving what it draws, written through the one call that records it (`placeInView`,
    // `features/doc/readers-place.ts`), which measures what the browser's own
    // `scrollIntoView({ block: "center" })` would do, so a landing correction watching the page
    // goes on watching rather than reading the landing as the reader taking the page over
    // (`refocus-when-settled.ts`).
    await waitFor(() =>
      expect(window.scrollY).toBe(CARD_TOP + CARD_HEIGHT / 2 - WINDOW_HEIGHT / 2)
    );
    expect(thePageLeftItThere(null)).toBe(true);

    // The reader scrolls on, and the correction stops.
    scrolled = 120;
    expect(thePageLeftItThere(null)).toBe(false);
  } finally {
    view.unmount();
    rect.mockRestore();
    stub.restore();
    window.scrollBy = scrollBy;
    window.scrollTo = scrollTo;
    window.innerHeight = innerHeight;
    if (pagePort === undefined) {
      Reflect.deleteProperty(document.documentElement, "clientHeight");
    } else {
      Object.defineProperty(document.documentElement, "clientHeight", pagePort);
    }
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("the Conversation marks an edited message and reads a deleted one as deleted", async () => {
  const root = message("message-1", { edited_at: "2026-09-09T01:00:00Z" });
  // The deleted reply keeps its body, "Body of message-2", beside the marks, so only the
  // Conversation's own reading of the marks keeps it off the page.
  const deletedReply = message("message-2", {
    created_at: "2026-09-09T02:00:00Z",
    deleted_at: "2026-09-09T03:00:00Z",
    deleted_by: { id: "alice", kind: "user" },
    in_reply_to: "message-1",
  });
  const stub = stubLists({ messages: [thread(root, [deletedReply])] });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
    const turn = await screen.findByText("Body of message-1");
    const card = turn.closest("[data-turn]") as HTMLElement;
    expect(card.textContent).toContain("edited");
    await waitFor(() => expect(card.textContent).toContain("Deleted by alice"));
    expect(card.textContent).not.toContain("Body of message-2");
  } finally {
    view.unmount();
    stub.restore();
  }
});

// An author who edits a reply and then deletes it leaves both marks on the record, and the
// reader meets only the deleted line: ` · edited` points at a body no read of the reply gives any more.
test("a deleted reply its author had edited reads as deleted, with no edited mark", async () => {
  const root = message("message-1");
  const deletedReply = message("message-2", {
    body: "",
    created_at: "2026-09-09T02:00:00Z",
    deleted_at: "2026-09-09T04:00:00Z",
    deleted_by: alice,
    edited_at: "2026-09-09T03:00:00Z",
    in_reply_to: "message-1",
  });
  const stub = stubLists({ messages: [thread(root, [deletedReply])] });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));

  try {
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

// The quote under a reply prints its parent, so a parent its author edited carries ` · edited`
// there too, as its own byline does; a parent nobody edited does not.
test("a reply's quote of an edited parent marks the parent as edited, and of a standing one does not", async () => {
  const reply = (id: string, parent: string) =>
    message(id, { body: `Answer ${id}.`, created_at: "2026-09-09T02:00:00Z", in_reply_to: parent });
  const stub = stubLists({
    messages: [
      thread(message("message-1", { body: "Alpha.", edited_at: "2026-09-09T01:00:00Z" }), [
        reply("message-2", "message-1"),
      ]),
      thread(message("message-3", { body: "Gamma." }), [reply("message-4", "message-3")]),
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  const turn = (id: string) => view.container.querySelector(`[data-turn="message:${id}"]`);

  try {
    await waitFor(() =>
      expect(turn("message-2")?.textContent).toContain("Replying to alice · edited — Alpha.")
    );
    await waitFor(() =>
      expect(turn("message-4")?.textContent).toContain("Replying to alice — Gamma.")
    );
  } finally {
    view.unmount();
    stub.restore();
  }
});

// Reply takes the message as it stands when it is pressed, and a draft can be open when its
// author deletes it. The composer's quote reads the message from the Conversation's own read, so
// once the delete lands it says the message is deleted and gives no part of the body the draft
// took; until then it quotes the standing message as ever.
test("the composer's quote of a message deleted while the draft is open reads as deleted, with no part of its body", async () => {
  const user = userEvent.setup();
  const stub = stubLists({ messages: [thread(message("message-1", { body: "Alpha." }))] });
  const queryClient = newQueryClient();
  const view = render(tab({ "CORE-1": issueState() }, true, queryClient));
  const composer = () => screen.getByRole("form", { name: "Comment composer" });

  try {
    const turn = (await screen.findByText("Alpha.")).closest("[data-turn]") as HTMLElement;
    await user.click(within(turn).getByRole("button", { name: "Reply" }));
    await waitFor(() => expect(composer().textContent).toContain("Replying to alice — Alpha."));

    stub.lists.messages = [
      thread(
        message("message-1", { body: "", deleted_at: "2026-09-09T03:00:00Z", deleted_by: alice })
      ),
    ];
    await act(() => queryClient.invalidateQueries({ queryKey: ["issue-messages", "CORE-1"] }));

    await waitFor(() => expect(composer().textContent).toContain("Deleted by alice"));
    expect(composer().textContent).toContain("Replying to alice");
    expect(composer().textContent).not.toContain("Alpha.");
  } finally {
    view.unmount();
    stub.restore();
  }
});

// A post its author deleted takes no reply (409 POST_DELETED), so the Conversation offers no
// Reply on one - a message, a reply to one, a comment - as the margin's card draws no reply
// composer under a deleted root; a standing post beside each keeps its Reply.
test("the Conversation offers no Reply on a deleted message, reply or comment, and a standing one keeps it", async () => {
  const deleted = { deleted_at: "2026-09-21T00:00:00Z", deleted_by: alice };
  const stub = stubLists({
    comments: [
      comment("comment-1", deleted),
      comment("comment-2", { created_at: "2026-09-20T01:00:00Z" }),
    ],
    messages: [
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
    ],
  });
  const view = render(tab({ "CORE-1": issueState() }, true, newQueryClient()));
  const turn = (id: string) => view.container.querySelector(`[data-turn="${id}"]`);

  try {
    await screen.findByText("Body of message-2");
    await screen.findByText("Body of comment-2");
    expect({
      deletedComment: ownReplies(turn("comment:comment-1")),
      deletedMessage: ownReplies(turn("message:message-1")),
      deletedReply: ownReplies(turn("message:message-4")),
      standingComment: ownReplies(turn("comment:comment-2")),
      standingMessage: ownReplies(turn("message:message-3")),
      standingReply: ownReplies(turn("message:message-2")),
    }).toEqual({
      deletedComment: 0,
      deletedMessage: 0,
      deletedReply: 0,
      standingComment: 1,
      standingMessage: 1,
      standingReply: 1,
    });
  } finally {
    view.unmount();
    stub.restore();
  }
});

// A reply open when its message is deleted can no longer go: the message takes no reply (409
// POST_DELETED), so Send says so and sends nothing, and Cancel reply takes the words the reader
// wrote to the issue's own address, where they go as a message that answers none.
test("a reply open when its message is deleted sends nothing, and Cancel reply takes its words to the issue", async () => {
  const user = userEvent.setup();
  const stub = stubLists({ messages: [thread(message("message-1", { body: "Alpha." }))] });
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
    stub.lists.messages = [
      thread(
        message("message-1", { body: "", deleted_at: "2026-09-09T03:00:00Z", deleted_by: alice })
      ),
    ];
    await act(() => queryClient.invalidateQueries({ queryKey: ["issue-messages", "CORE-1"] }));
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
          "The message this reply answers was deleted, so it takes no reply. Press Cancel reply to send it as a message that answers none.",
        text: "Ship it.",
      },
    });
  } finally {
    view.unmount();
    stub.restore();
  }
});

/** How far each reply added to the newest card's own thread read grows that card. */
const REPLY_GROWTH = 300;

/**
 * Two answered asks, the newest card above the one the reader is on, and that card's reply
 * control (`point`): its Write a reply, or the Reply box Write a reply opens. happy-dom lays
 * nothing out, so the cards' boxes are stated here, 300 px down what carries them: the page, or
 * a reading column 800 px tall (`carrier`) that carries them only once they overflow it
 * (`whatScrolls`), since until then they fill it exactly. `addReply` answers the newest card's
 * own thread read with one more reply, which grows that card once it is drawn, and the frame's
 * resize observation follows.
 */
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
      // Only the per-card query answers: no list refetch, new ordering or parent rerender is
      // needed to deliver the reply. The root's resize observation must keep the reading point.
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
          // The browser's scroll event for the page at 400 px, which user-event has no form for;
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

  // The Inbox's reading column carries the Conversation only once its turns overflow it
  // (`whatScrolls`). The cards fill this one exactly, so the reader, at its top, follows the
  // newest card, and the first reply read into that card lands in place and makes the column
  // scroll. From then on the column carries the turns.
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

        // The reader scrolls the column, and the browser says so with the column's own scroll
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
