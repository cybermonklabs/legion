import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import type { MutationKey } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { correction } from "../../__tests__/correction-feed";
import {
  alice,
  BODY,
  commentA,
  commentB,
  conversationComment,
  endAsAReload,
  everyTurnMounted,
  goneIn,
  HELD,
  type Held,
  inTheTab,
  keptLineNaming,
  listTurn,
  movedNote,
  NOTHING_READ,
  newQueryClient,
  noteIn,
  REFUSAL,
  REFUSED_NOTE,
  signedInAsReader,
  stubLists,
  tab,
} from "../../__tests__/draft-matrix-fixture";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { api } from "../../api/client";
import { markCorrectedPost } from "../../api/corrected-post";
import type { Comment } from "../../api/types";
import { PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { ReplyTarget } from "./composer-model";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const HOST = "phone thread";

const THREAD_KEY: MutationKey = ["conversation-composer", "CORE-1", "phone-thread"];

const MOVED_NOTE = movedNote("comment", "as a reply");

const replyToA: ReplyTarget = {
  actor: alice,
  excerpt: "Comment A",
  id: commentA.id,
  parentKind: "comment",
};

interface Page {
  readonly carryCommentAAgain: () => Promise<void>;
  readonly commentReads: () => number;
  readonly deleteCommentAByEvent: () => Promise<void>;
  readonly loadOnePage: () => Promise<void>;
  readonly reopenTheTab: () => Promise<void>;
  readonly unconfirmedParents: () => readonly string[];
  readonly loadTheLastPage: () => Promise<void>;
  readonly serveCommentADeleted: () => void;
  readonly serveWithoutCommentA: () => void;
  readonly createComment: Mock<typeof api.createComment>;
  readonly omitCommentA: () => Promise<void>;
  readonly deleteCommentA: () => Promise<void>;
  readonly reload: () => Promise<void>;
  readonly restore: () => void;
  readonly user: UserEvent;
}

async function listed(): Promise<void> {
  await waitFor(() =>
    expect(document.querySelector('[data-turn="comment:comment-b"]')).not.toBe(null)
  );
  await everyTurnMounted();
}

async function openPhone(
  stopped: boolean,
  signedIn = false,
  older: readonly Comment[] = [],
  messagesFail = false
): Promise<Page> {
  const user = userEvent.setup();
  let queryClient = signedIn ? signedInAsReader(newQueryClient()) : newQueryClient();
  const reads = stubLists({ comments: [commentA, commentB, ...older], messagesFail });
  const createComment = spyOn(api, "createComment");
  if (stopped) {
    await stopSend(queryClient, THREAD_KEY, sentRequest(BODY, replyToA), [createComment]);
  }
  createComment.mockRejectedValue(REFUSAL);
  const restoreViewport = stubViewport(PHONE_WIDTH);
  let view = render(tab(NOTHING_READ, true, queryClient));
  await listed();
  return {
    carryCommentAAgain: async () => {
      reads.lists.comments = [commentA, commentB, ...older, NEW_THREAD];
      await act(() => queryClient.invalidateQueries({ queryKey: ["comments", "CORE-1"] }));
      await waitFor(() => expect(listTurn(NEW_THREAD.id).textContent).toContain("A new thread"));
    },
    createComment,
    serveCommentADeleted: () => {
      reads.lists.comments = [
        { ...commentA, body: "", deleted_at: "2026-09-20T00:05:00Z", deleted_by: alice },
        commentB,
        ...older,
        NEW_THREAD,
      ];
    },
    serveWithoutCommentA: () => {
      reads.lists.comments = [commentB, ...older, NEW_THREAD];
    },
    commentReads: () =>
      (api.listCommentThreads as Mock<typeof api.listCommentThreads>).mock.calls.length,
    deleteCommentAByEvent: async () => {
      await act(async () => {
        markCorrectedPost(queryClient, correction("comment", commentA.id, false));
        await Promise.resolve();
      });
    },
    unconfirmedParents: () =>
      queryClient.getQueryData<readonly string[]>(["conversation-unconfirmed-parents", "CORE-1"]) ??
      [],
    reopenTheTab: async () => {
      view.unmount();
      view = render(tab(NOTHING_READ, true, queryClient));
      await everyTurnMounted();
    },
    loadOnePage: async () => {
      const drawn = document.querySelectorAll("[data-turn]").length;
      await user.click(screen.getByRole("button", { name: "Load older conversations" }));
      await waitFor(() =>
        expect(document.querySelectorAll("[data-turn]").length).toBeGreaterThan(drawn)
      );
    },
    loadTheLastPage: async () => {
      await user.click(screen.getByRole("button", { name: "Load older conversations" }));
      await waitFor(() =>
        expect(screen.queryByRole("button", { name: "Load older conversations" })).toBe(null)
      );
    },
    omitCommentA: async () => {
      reads.lists.comments = [commentB];
      await act(() => queryClient.invalidateQueries({ queryKey: ["comments", "CORE-1"] }));
      await waitFor(() =>
        expect(document.querySelector('[data-turn="comment:comment-a"]')).not.toBe(null)
      );
    },
    deleteCommentA: async () => {
      reads.lists.comments = [
        {
          ...commentA,
          body: "",
          deleted_at: "2026-09-20T00:05:00Z",
          deleted_by: alice,
        },
        commentB,
        ...older,
      ];
      await act(() => queryClient.invalidateQueries({ queryKey: ["comments", "CORE-1"] }));
      await waitFor(() => expect(listTurn(commentA.id).textContent).toContain("Deleted by alice"));
    },
    reload: async () => {
      endAsAReload(() => view.unmount());
      queryClient = signedInAsReader(newQueryClient());
      view = render(tab(NOTHING_READ, true, queryClient));
      await listed();
    },
    restore: () => {
      view.unmount();
      restoreViewport();
      createComment.mockRestore();
      reads.restore();
    },
    user,
  };
}

async function reply(user: UserEvent, id: string): Promise<HTMLElement> {
  await user.click(within(listTurn(id)).getByRole("button", { name: "Reply" }));
  return screen.findByRole("dialog", { name: "Thread" });
}

async function back(user: UserEvent, dialog: HTMLElement): Promise<void> {
  await user.click(within(dialog).getByRole("button", { name: "Back" }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Thread" })).toBe(null));
}

const threadField = (dialog: HTMLElement) =>
  within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });

function threadOf(dialog: HTMLElement): string {
  return dialog.querySelector("[data-turn]")?.getAttribute("data-turn") ?? "none";
}

function note(place: HTMLElement): Held | "moved" | "none" {
  const held = noteIn(place);
  if (held !== "none") return held;
  return within(place).queryByText(MOVED_NOTE) === null ? "none" : "moved";
}

function inAField(text: string): boolean {
  return [...document.querySelectorAll("textarea")].some((box) => box.value.includes(text));
}

async function holdInThreadA(page: Page, held: Held): Promise<HTMLElement> {
  const dialog = await reply(page.user, commentA.id);
  if (held === "stopped") {
    expect(note(dialog)).toBe("stopped");
    return dialog;
  }
  const field = threadField(dialog);
  await page.user.click(field);
  await page.user.keyboard("{Control>}a{/Control}");
  await page.user.paste(BODY);
  if (held === "refused") {
    await page.user.click(within(dialog).getByRole("button", { name: "Send" }));
    await within(dialog).findByText(REFUSED_NOTE);
  }
  return dialog;
}

for (const held of HELD) {
  test(`${HOST} · Back, then back · ${held}`, async () => {
    const page = await openPhone(held === "stopped");
    try {
      await back(page.user, await holdInThreadA(page, held));
      const dialog = await reply(page.user, commentA.id);
      expect({ note: note(dialog), text: threadField(dialog).value }).toEqual({
        note: held === "typed" ? "none" : held,
        text: BODY,
      });
    } finally {
      page.restore();
    }
  });
}

test(`${HOST} · Reply on another comment, then back · typed`, async () => {
  const page = await openPhone(false);
  try {
    await back(page.user, await holdInThreadA(page, "typed"));
    const other = await reply(page.user, commentB.id);
    const away = { kept: keptLineNaming("alice", commentA.body), thread: threadOf(other) };
    await back(page.user, other);
    const dialog = await reply(page.user, commentA.id);
    expect({ away, back: { text: threadField(dialog).value, thread: threadOf(dialog) } }).toEqual({
      away: { kept: true, thread: "comment:comment-b" },
      back: { text: BODY, thread: "comment:comment-a" },
    });
  } finally {
    page.restore();
  }
});

for (const held of ["refused", "stopped"] as const) {
  test(`${HOST} · Reply on another comment, then back · ${held}`, async () => {
    const page = await openPhone(held === "stopped");
    try {
      const dialogA = await holdInThreadA(page, held);
      const sent = page.createComment.mock.calls.length;
      await back(page.user, dialogA);
      const dialog = await reply(page.user, commentB.id);
      expect({
        note: note(dialog),
        sent: page.createComment.mock.calls.length,
        text: threadField(dialog).value,
        thread: threadOf(dialog),
      }).toEqual({ note: held, sent, text: BODY, thread: "comment:comment-a" });
    } finally {
      page.restore();
    }
  });
}

const ownMoveToDocked: Record<Held, { note: Held | "moved" | "none"; retry: boolean }> = {
  refused: { note: "refused", retry: true },
  stopped: { note: "moved", retry: true },
  typed: { note: "none", retry: false },
};

function docked(): { note: Held | "moved" | "none"; retry: boolean; text: string } {
  const form = screen.getByRole("form", { name: "Comment composer" });
  return {
    note: note(form),
    retry: within(form).queryByRole("button", { name: "Retry" }) !== null,
    text: within(form).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value,
  };
}

for (const held of HELD) {
  test(`${HOST} · Cancel reply · ${held}`, async () => {
    const page = await openPhone(held === "stopped");
    try {
      const dialog = await holdInThreadA(page, held);
      await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
      const ended = within(dialog).queryAllByRole("textbox", { name: "Comment" }).length;
      await back(page.user, dialog);
      expect({ ...docked(), ended }).toEqual({ ...ownMoveToDocked[held], ended: 0, text: BODY });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Escape in the field · ${held}`, async () => {
    const page = await openPhone(held === "stopped");
    try {
      const dialog = await holdInThreadA(page, held);
      await page.user.click(threadField(dialog));
      await page.user.keyboard("{Escape}");
      const open = screen.queryByRole("dialog", { name: "Thread" });
      if (open !== null) await back(page.user, open);
      expect(docked()).toEqual({ ...ownMoveToDocked[held], text: BODY });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back · ${held}`, async () => {
    const page = await openPhone(held === "stopped", true);
    try {
      await holdInThreadA(page, held);
      await page.reload();
      const dialog = await reply(page.user, commentA.id);
      expect({ note: note(dialog), text: threadField(dialog).value }).toEqual({
        note: held === "typed" ? "none" : held,
        text: BODY,
      });
    } finally {
      page.restore();
    }
  });
}

test(`${HOST} · the comment replied to is omitted by a refetch · typed`, async () => {
  const page = await openPhone(false, true);
  try {
    await back(page.user, await holdInThreadA(page, "typed"));
    const dialog = await reply(page.user, commentB.id);
    await page.omitCommentA();
    expect({
      ...goneIn(dialog),
      kept: inTheTab(BODY),
      keptLine: keptLineNaming("alice", commentA.body),
      thread: threadOf(dialog),
    }).toEqual({
      discard: false,
      kept: true,
      keptLine: true,
      line: undefined,
      pressReply: true,
      thread: "comment:comment-b",
      use: false,
    });
    await back(page.user, dialog);
    const returned = await reply(page.user, commentA.id);
    expect({
      note: note(returned),
      text: threadField(returned).value,
      thread: threadOf(returned),
    }).toEqual({ note: "none", text: BODY, thread: "comment:comment-a" });
    expect(page.createComment).not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

const DOCKED_DRAFT = "Docked draft of the reader's own";

for (const held of HELD) {
  test(`${HOST} · put away, then its comment is omitted by a refetch · ${held}`, async () => {
    const page = await openPhone(held === "stopped", true);
    try {
      const form = screen.getByRole("form", { name: "Comment composer" });
      const dockedField = within(form).getByRole<HTMLTextAreaElement>("textbox", {
        name: "Comment",
      });
      await page.user.click(dockedField);
      await page.user.paste(DOCKED_DRAFT);
      const dialog = await holdInThreadA(page, held);
      const sent = page.createComment.mock.calls.length;
      await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
      await back(page.user, dialog);
      const keptBefore = inTheTab(BODY);
      await page.omitCommentA();
      expect({
        ...goneIn(form),
        docked: dockedField.value,
        kept: inTheTab(BODY),
        keptLine: keptLineNaming("alice", commentA.body),
      }).toEqual({
        discard: false,
        docked: DOCKED_DRAFT,
        kept: keptBefore,
        keptLine: true,
        line: undefined,
        pressReply: true,
        use: false,
      });
      const returned = await reply(page.user, commentA.id);
      expect({
        note: note(returned),
        sent: page.createComment.mock.calls.length,
        text: threadField(returned).value,
        thread: threadOf(returned),
      }).toEqual({
        note: held === "typed" ? "none" : held,
        sent,
        text: BODY,
        thread: "comment:comment-a",
      });
      await back(page.user, returned);
      expect(dockedField.value).toBe(DOCKED_DRAFT);
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · put away, then its comment is deleted · ${held}`, async () => {
    const page = await openPhone(held === "stopped", true);
    try {
      const form = screen.getByRole("form", { name: "Comment composer" });
      const dockedField = within(form).getByRole<HTMLTextAreaElement>("textbox", {
        name: "Comment",
      });
      await page.user.click(dockedField);
      await page.user.paste(DOCKED_DRAFT);
      const dialog = await holdInThreadA(page, held);
      await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
      await back(page.user, dialog);
      await page.deleteCommentA();
      const deleted = { ...goneIn(form), docked: dockedField.value };
      const discard = within(form).queryByRole("button", { name: "Discard my draft" });
      if (discard !== null) await page.user.click(discard);
      expect({
        deleted,
        discarded: {
          ...goneIn(form),
          docked: dockedField.value,
          kept: inTheTab(BODY),
          typed: inAField(BODY),
        },
      }).toEqual({
        deleted: {
          discard: true,
          docked: DOCKED_DRAFT,
          line: `The comment by alice that your reply answered was deleted, so it takes no reply. Your reply is kept here:${BODY}`,
          pressReply: false,
          use: false,
        },
        discarded: {
          discard: false,
          docked: DOCKED_DRAFT,
          kept: false,
          line: undefined,
          pressReply: false,
          typed: false,
          use: false,
        },
      });
    } finally {
      page.restore();
    }
  });
}

const OLDER_THREADS = Array.from({ length: 24 }, (_, index) =>
  conversationComment(
    `older-${index}`,
    `Older thread ${index}`,
    `2026-09-19T00:${String(index).padStart(2, "0")}:00Z`,
    alice
  )
);

for (const held of HELD) {
  test(`${HOST} · put away, then its comment is deleted while an older comment page is not loaded · ${held}`, async () => {
    const page = await openPhone(held === "stopped", true, OLDER_THREADS);
    try {
      expect(screen.getByRole("button", { name: "Load older conversations" })).toBeTruthy();
      const form = screen.getByRole("form", { name: "Comment composer" });
      const dockedField = within(form).getByRole<HTMLTextAreaElement>("textbox", {
        name: "Comment",
      });
      await page.user.click(dockedField);
      await page.user.paste(DOCKED_DRAFT);
      const dialog = await holdInThreadA(page, held);
      await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
      await back(page.user, dialog);
      await page.deleteCommentA();
      const deleted = { ...goneIn(form), docked: dockedField.value };
      const discard = within(form).queryByRole("button", { name: "Discard my draft" });
      if (discard !== null) await page.user.click(discard);
      expect({
        deleted,
        discarded: {
          ...goneIn(form),
          docked: dockedField.value,
          kept: inTheTab(BODY),
          typed: inAField(BODY),
        },
      }).toEqual({
        deleted: {
          discard: true,
          docked: DOCKED_DRAFT,
          line: `The comment by alice that your reply answered was deleted, so it takes no reply. Your reply is kept here:${BODY}`,
          pressReply: false,
          use: false,
        },
        discarded: {
          discard: false,
          docked: DOCKED_DRAFT,
          kept: false,
          line: undefined,
          pressReply: false,
          typed: false,
          use: false,
        },
      });
    } finally {
      page.restore();
    }
  });
}

const NEWER_THREADS = Array.from({ length: 23 }, (_, index) =>
  conversationComment(
    `newer-${index}`,
    `Newer thread ${index}`,
    `2026-09-22T00:${String(index).padStart(2, "0")}:00Z`,
    alice
  )
);

const EVEN_OLDER_THREADS = Array.from({ length: 10 }, (_, index) =>
  conversationComment(
    `evenolder-${index}`,
    `Even older thread ${index}`,
    `2026-09-18T00:${String(index).padStart(2, "0")}:00Z`,
    alice
  )
);

const NEW_THREAD = conversationComment(
  "newest-thread",
  "A new thread",
  "2026-09-23T00:00:00Z",
  alice
);

test(`${HOST} · a parked parent pushed to page two by a new thread, its deletion missed · typed`, async () => {
  const page = await openPhone(false, true, NEWER_THREADS);
  try {
    const form = screen.getByRole("form", { name: "Comment composer" });
    const dockedField = within(form).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await page.user.click(dockedField);
    await page.user.paste(DOCKED_DRAFT);
    const dialog = await holdInThreadA(page, "typed");
    await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
    await back(page.user, dialog);
    await page.carryCommentAAgain();
    expect({
      ...goneIn(form),
      card: document.querySelector(`[data-turn="comment:${commentA.id}"]`) !== null,
      stored: inTheTab(BODY),
    }).toEqual({
      card: true,
      discard: true,
      line: `The comment by alice that your reply answered has answered no read since, so this reply waits for it. Your reply is kept here:${BODY}`,
      pressReply: false,
      stored: false,
      use: false,
    });
  } finally {
    page.restore();
  }
});

test(`${HOST} · a loaded tombstone is not read as standing when the messages read fails · typed`, async () => {
  const page = await openPhone(false, true, [], true);
  try {
    await screen.findByText("Could not load the messages.");
    const form = screen.getByRole("form", { name: "Comment composer" });
    const dockedField = within(form).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await page.user.click(dockedField);
    await page.user.paste(DOCKED_DRAFT);
    const dialog = await holdInThreadA(page, "typed");
    await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
    await back(page.user, dialog);
    await page.deleteCommentA();
    expect({ ...goneIn(form), stored: inTheTab(BODY) }).toEqual({
      discard: true,
      line: `The comment by alice that your reply answered was deleted, so it takes no reply. Your reply is kept here:${BODY}`,
      pressReply: false,
      stored: false,
      use: false,
    });
  } finally {
    page.restore();
  }
});

test(`${HOST} · a deletion that arrives while the parent is off page one reads deleted · typed`, async () => {
  const page = await openPhone(false, true, [
    ...NEWER_THREADS,
    ...OLDER_THREADS,
    ...EVEN_OLDER_THREADS,
  ]);
  try {
    const form = screen.getByRole("form", { name: "Comment composer" });
    const dockedField = within(form).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await page.user.click(dockedField);
    await page.user.paste(DOCKED_DRAFT);
    const dialog = await holdInThreadA(page, "typed");
    await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
    await back(page.user, dialog);
    await page.carryCommentAAgain();
    page.serveCommentADeleted();
    await page.loadOnePage();
    await waitFor(() =>
      expect(goneIn(form).line).toBe(
        `The comment by alice that your reply answered was deleted, so it takes no reply. Your reply is kept here:${BODY}`
      )
    );
    expect({ ...goneIn(form), stored: inTheTab(BODY) }).toEqual({
      discard: true,
      line: `The comment by alice that your reply answered was deleted, so it takes no reply. Your reply is kept here:${BODY}`,
      pressReply: false,
      stored: false,
      use: false,
    });
  } finally {
    page.restore();
  }
});

test(`${HOST} · loading the last page does not turn an unknown parent into a standing one · typed`, async () => {
  const page = await openPhone(false, true, NEWER_THREADS);
  try {
    const form = screen.getByRole("form", { name: "Comment composer" });
    const dockedField = within(form).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await page.user.click(dockedField);
    await page.user.paste(DOCKED_DRAFT);
    const dialog = await holdInThreadA(page, "typed");
    await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
    await back(page.user, dialog);
    await page.carryCommentAAgain();
    page.serveWithoutCommentA();
    await page.loadTheLastPage();
    expect({ ...goneIn(form), stored: inTheTab(BODY) }).toEqual({
      discard: true,
      line: `The comment by alice that your reply answered has answered no read since, so this reply waits for it. Your reply is kept here:${BODY}`,
      pressReply: false,
      stored: false,
      use: false,
    });
  } finally {
    page.restore();
  }
});

test(`${HOST} · a live deletion of a parent the pages still carry reads deleted · typed`, async () => {
  const page = await openPhone(false, true, NEWER_THREADS);
  try {
    const form = screen.getByRole("form", { name: "Comment composer" });
    const dockedField = within(form).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await page.user.click(dockedField);
    await page.user.paste(DOCKED_DRAFT);
    const dialog = await holdInThreadA(page, "typed");
    await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
    await back(page.user, dialog);
    await page.carryCommentAAgain();
    await page.deleteCommentAByEvent();
    expect({
      ...goneIn(form),
      card: listTurn(commentA.id).textContent?.includes("Deleted by alice") === true,
      stored: inTheTab(BODY),
    }).toEqual({
      card: true,
      discard: true,
      line: `The comment by alice that your reply answered was deleted, so it takes no reply. Your reply is kept here:${BODY}`,
      pressReply: false,
      stored: false,
      use: false,
    });
  } finally {
    page.restore();
  }
});

test(`${HOST} · reopening the tab keeps an unconfirmed parent unconfirmed · typed`, async () => {
  const page = await openPhone(false, true, NEWER_THREADS);
  try {
    const form = screen.getByRole("form", { name: "Comment composer" });
    const dockedField = within(form).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await page.user.click(dockedField);
    await page.user.paste(DOCKED_DRAFT);
    const dialog = await holdInThreadA(page, "typed");
    await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
    await back(page.user, dialog);
    await page.carryCommentAAgain();
    page.serveWithoutCommentA();
    await page.loadTheLastPage();
    const reads = page.commentReads();
    expect(page.unconfirmedParents()).toEqual([commentA.id]);
    await page.reopenTheTab();
    expect({
      reads: page.commentReads() - reads,
      unconfirmed: page.unconfirmedParents(),
    }).toEqual({ reads: 0, unconfirmed: [commentA.id] });
  } finally {
    page.restore();
  }
});
