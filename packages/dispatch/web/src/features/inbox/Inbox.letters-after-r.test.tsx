import { beforeAll, expect, spyOn, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { ApiError, api } from "../../api/client";
import type { Comment, CommentRead, MyRepliesResponse } from "../../api/types";
import { composerNameOf } from "../conversation/composer-names";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  PHONE_LAYOUT_WIDTH,
  renderInbox,
  rowIds,
  setInboxViewport,
  shortRow,
  widenToReadingPane,
} from "./inbox-page-fixture";
import { INBOX_REPLY_BOX } from "./ReadingView";
import { threadSendKey } from "./ThreadBody";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const THREAD = "reply:comment-1";
const NEXT = "ask-b";

const LAYOUTS = [
  { layout: "beside the list", phone: false },
  { layout: "on a phone, from the list", phone: true },
];

function slowThread() {
  const next = inboxIssue(NEXT, "CORE-2", "Which format?");
  const root: Comment = {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body: "The retry budget is too small.",
    created_at: "2026-10-12T00:00:00Z",
    edited_at: null,
    id: "comment-1",
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
  const thread = replyRow("comment-1", {
    issue: { key: "CORE-1", title: "Fix the thing" },
    subject: "The retry budget",
    unread: false,
    unread_count: 0,
  });
  const read = Promise.withResolvers<CommentRead>();
  const getComment = spyOn(api, "getComment").mockReturnValue(read.promise);
  const createComment = spyOn(api, "createComment");
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([next]),
    mockAskReads([next]),
    mockIssueReads(),
    spyOn(api, "listMyReplies").mockImplementation(
      async (): Promise<MyRepliesResponse> => ({
        as_of: "2026-10-12T02:00:00Z",
        limit: 0,
        offset: 0,
        rows: [thread],
        total: 1,
      })
    ),
    getComment,
    spyOn(api, "listAgents").mockResolvedValue([]),
    createComment,
  ];
  return {
    answer: async () => {
      await act(async () => {
        read.resolve({ comment: root, replies: [] });
        await read.promise;
        await afterFrameAndTasks();
      });
    },
    createComment,
    fail: async () => {
      getComment.mockResolvedValue({ comment: root, replies: [] });
      await act(async () => {
        read.reject(new ApiError(500, { error: "The read failed." }));
        await read.promise.catch(() => {});
        await afterFrameAndTasks();
      });
    },
    restore: () => {
      for (const mock of mocks) mock.mockRestore();
    },
  };
}

async function drawInbox(phone: boolean) {
  const width = phone ? setInboxViewport({ width: PHONE_LAYOUT_WIDTH }) : widenToReadingPane();
  const reads = slowThread();
  const view = renderInbox();
  await waitFor(() => expect(rowIds()).toEqual([THREAD, NEXT]));
  return {
    ...reads,
    client: view.queryClient,
    restore: () => {
      view.unmount();
      width();
      reads.restore();
    },
    user: userEvent.setup(),
  };
}

async function pressReply(page: { readonly user: UserEvent }, phone: boolean, words = "") {
  if (phone) await page.user.keyboard(`jr${words}`);
  else {
    await page.user.click(shortRow(THREAD));
    await page.user.keyboard(`r${words}`);
  }
}

function replyBox(): HTMLTextAreaElement | null {
  return document.querySelector<HTMLTextAreaElement>(INBOX_REPLY_BOX);
}

function replyBoxDrawn(): Promise<HTMLTextAreaElement> {
  return waitFor(() => {
    const box = replyBox();
    if (box === null) throw new Error("the reply box is not drawn yet");
    return box;
  });
}

function searchText(): string {
  return document.querySelector<HTMLInputElement>('input[type="search"]')?.value ?? "";
}

function heldField(): HTMLElement | null {
  return document.querySelector<HTMLElement>("[data-text-hold]");
}

function draftOf(client: QueryClient): string | undefined {
  return unsentDraftsOf(client).read(composerNameOf(threadSendKey("comment-1")))?.body;
}

test.each(LAYOUTS)(
  "r on a thread whose read is slow, $layout, takes the letters typed at once into its reply box and no key of the page",
  async ({ phone }) => {
    const page = await drawInbox(phone);
    try {
      await pressReply(page, phone, "half a reply");
      expect(replyBox()).toBeNull();
      await page.answer();
      const box = await replyBoxDrawn();
      await waitFor(() => expect(document.activeElement).toBe(box));
      expect(box.value).toBe("half a reply");
      expect(box.selectionStart).toBe("half a reply".length);
      expect(searchText()).toBe("");
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(heldField()).toBeNull();
    } finally {
      page.restore();
    }
  }
);

test.each(LAYOUTS)(
  "the letters typed after r on a slow thread go after the words of its stored draft, $layout",
  async ({ phone }) => {
    const page = await drawInbox(phone);
    try {
      unsentDraftsOf(page.client).write(composerNameOf(threadSendKey("comment-1")), {
        body: "Earlier words",
        replacement: "",
      });
      await pressReply(page, phone, " and more");
      await page.answer();
      const box = await replyBoxDrawn();
      await waitFor(() => expect(document.activeElement).toBe(box));
      expect(box.value).toBe("Earlier words and more");
      expect(box.selectionStart).toBe(box.value.length);
    } finally {
      page.restore();
    }
  }
);

test.each(LAYOUTS)(
  "a long text typed and a text pasted after r on a slow thread arrive whole, and Ctrl+Enter among them sends nothing, $layout",
  async ({ phone }) => {
    const page = await drawInbox(phone);
    const typed = "a long reply that goes on and on ".repeat(10);
    const pasted = "\nA pasted line with j k f l in it.";
    try {
      await pressReply(page, phone, typed);
      await page.user.keyboard("{Control>}{Enter}{/Control}");
      await page.user.paste(pasted);
      await page.answer();
      const box = await replyBoxDrawn();
      await waitFor(() => expect(document.activeElement).toBe(box));
      expect(box.value).toBe(typed + pasted);
      expect(page.createComment).not.toHaveBeenCalled();
      expect(searchText()).toBe("");
    } finally {
      page.restore();
    }
  }
);

test("letters held for a slow thread stay out of the search box the reader clicks into, and out of the thread", async () => {
  const page = await drawInbox(false);
  try {
    await pressReply(page, false, "ha");
    await page.user.click(screen.getByRole("searchbox", { name: "Search asks" }));
    expect(heldField()).toBeNull();
    await page.answer();
    const box = await replyBoxDrawn();
    await afterFrameAndTasks();
    expect(screen.getByRole("searchbox", { name: "Search asks" })).toHaveFocus();
    expect(searchText()).toBe("");
    expect(box.value).toBe("");
    expect(draftOf(page.client)).toBeUndefined();
  } finally {
    page.restore();
  }
});

test("Escape drops the letters held in the first second, and r on the thread once its box is drawn starts empty", async () => {
  const page = await drawInbox(false);
  try {
    await pressReply(page, false, "ha{Escape}");
    expect(heldField()).toBeNull();
    await page.answer();
    const box = await replyBoxDrawn();
    await afterFrameAndTasks();
    expect(document.activeElement).not.toBe(box);
    expect(box.value).toBe("");
    await page.user.keyboard("r");
    expect(document.activeElement).toBe(box);
    expect(box.value).toBe("");
    expect(draftOf(page.client)).toBeUndefined();
  } finally {
    page.restore();
  }
});

test.each(LAYOUTS)(
  "letters held for a thread whose read fails go into its draft, the keys work again, and Retry shows them in its reply box, $layout",
  async ({ phone }) => {
    const page = await drawInbox(phone);
    try {
      unsentDraftsOf(page.client).write(composerNameOf(threadSendKey("comment-1")), {
        body: "First",
        replacement: "",
      });
      await pressReply(page, phone, "half");
      await page.fail();
      await screen.findByText("Could not load this thread.");
      await waitFor(() => expect(draftOf(page.client)).toBe("First half"));
      expect(heldField()).toBeNull();
      expect(document.activeElement?.tagName).not.toBe("TEXTAREA");
      await page.user.click(screen.getByRole("button", { name: "Retry" }));
      const box = await replyBoxDrawn();
      expect(box.value).toBe("First half");
    } finally {
      page.restore();
    }
  }
);

// SLOW(>=1s): it waits for the held letters to show.
test("letters held past a second show, and a click elsewhere keeps them in the thread's draft", async () => {
  const page = await drawInbox(false);
  try {
    await pressReply(page, false, "half");
    await waitFor(() => expect(heldField()?.getAttribute("data-text-hold")).toBe("shown"), {
      timeout: 2_000,
    });
    expect(heldField()).toHaveValue("half");
    await page.user.click(screen.getByRole("searchbox", { name: "Search asks" }));
    expect(heldField()).toBeNull();
    expect(draftOf(page.client)).toBe("half");
    await page.answer();
    const box = await replyBoxDrawn();
    expect(box.value).toBe("half");
    expect(screen.getByRole("searchbox", { name: "Search asks" })).toHaveFocus();
  } finally {
    page.restore();
  }
});
