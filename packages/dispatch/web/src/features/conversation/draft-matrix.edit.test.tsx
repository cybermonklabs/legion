import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { type MutationKey, type QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import {
  type BodyRead,
  commentA,
  endAsAReload,
  everyTurnMounted,
  HELD,
  type Held,
  listTurn,
  marginCard,
  marginClient,
  marginPage,
  NOTHING_READ,
  newQueryClient,
  noteIn,
  openMarginThread,
  REFUSAL,
  REFUSED_NOTE,
  RegisterDocument,
  STOPPED_NOTES,
  signedInAsReader,
  stubLists,
  tab,
  threadA,
  threadB,
} from "../../__tests__/draft-matrix-fixture";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { ApiError, api, commentBodyRequest, type WriteRequest } from "../../api/client";
import type { Comment } from "../../api/types";
import { DESKTOP_WIDTH, issue, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { issueMarginCommentsKey } from "../margin/useMarginItems";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { conversationCommentsQuery } from "./conversation-comments";
import { saveCommentEdit } from "./send-request";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const editKey = (id: string): MutationKey => ["comment-edit", id];

const BODY = "Edit the reader wrote";
const NEWER = "The comment as another writer changed it";

const REPLY_BODY = "A reply the reader wrote";

type Base = "unchanged" | "changed";
const BASES: readonly Base[] = ["unchanged", "changed"];

const unindexedAt = (revision: number | undefined): BodyRead => ({ indexed: false, revision });

interface Page {
  readonly answerRead: (answer: BodyRead) => void;
  readonly changeBody: (body: string) => void;
  readonly changeUnseen: (body: string) => void;
  readonly editComment: Mock<typeof api.saveCommentBody>;
  readonly client: () => QueryClient;
  readonly reload: (meanwhile?: () => void) => Promise<void>;
  readonly restore: () => void;
  readonly user: UserEvent;
}

async function stopTheEditSave(
  queryClient: QueryClient,
  editComment: Mock<typeof api.saveCommentBody>,
  edited: Comment,
  revision: number | undefined
): Promise<void> {
  const edit = {
    base: edited.body,
    blocks: undefined,
    id: edited.id,
    ifMatch: `"${revision ?? 0}"`,
    save: saveCommentEdit,
  };
  await stopSend(queryClient, editKey(edited.id), sentRequest(BODY, null, { edit }), [editComment]);
  editComment.mockRejectedValue(REFUSAL);
}

const KEPT_NAME = "dispatch.write:stopped-send";

const conversationComment: Comment = commentA;

const conversationReply: Comment = {
  ...conversationComment,
  body: REPLY_BODY,
  created_at: "2026-09-20T00:05:00Z",
  id: "comment-a-reply",
  reply_to: conversationComment.id,
};

async function openConversation(
  phone: boolean,
  stopped: boolean,
  withReply = false,
  revision?: number
): Promise<Page> {
  const user = userEvent.setup();
  let queryClient = signedInAsReader(newQueryClient());
  const reads = stubLists({
    bodyRead: unindexedAt(revision),
    comments: withReply ? [conversationComment, conversationReply] : [conversationComment],
  });
  const editComment = spyOn(api, "saveCommentBody").mockRejectedValue(REFUSAL);
  if (stopped) await stopTheEditSave(queryClient, editComment, conversationComment, revision);
  const restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
  let view = render(tab(NOTHING_READ, true, queryClient));
  const listed = async () => {
    await waitFor(() =>
      expect(document.querySelector('[data-turn="comment:comment-a"]')).not.toBe(null)
    );
    await everyTurnMounted();
  };
  await listed();
  return {
    answerRead: (answer) => {
      reads.lists.bodyRead = answer;
    },
    changeBody: (body) => {
      const changed = [{ ...conversationComment, body, edited_at: "2026-09-21T00:00:00Z" }];
      reads.lists.comments = changed;
      act(() => {
        queryClient.setQueryData(conversationCommentsQuery("CORE-1").queryKey, {
          pageParams: [null],
          pages: [commentThreadPage(changed)],
        });
      });
    },
    changeUnseen: (body) => {
      reads.lists.comments = [{ ...conversationComment, body, edited_at: "2026-09-21T00:00:00Z" }];
      reads.lists.bodyRead = unindexedAt((reads.lists.bodyRead?.revision ?? 0) + 1);
    },
    client: () => queryClient,
    editComment,
    reload: async (meanwhile) => {
      endAsAReload(() => view.unmount());
      meanwhile?.();
      queryClient = signedInAsReader(newQueryClient());
      view = render(tab(NOTHING_READ, true, queryClient));
      await listed();
    },
    restore: () => {
      view.unmount();
      restoreViewport();
      editComment.mockRestore();
      reads.restore();
    },
    user,
  };
}

const turn = () => listTurn(commentA.id);

const marginReply: Comment = {
  ...threadA,
  anchor: null,
  body: REPLY_BODY,
  created_at: "2026-09-09T00:05:00Z",
  id: "comment-1-reply",
  reply_to: threadA.id,
};

async function openMargin(
  phone: boolean,
  stopped: boolean,
  withReply = false,
  revision?: number
): Promise<Page> {
  const user = userEvent.setup();
  let comments: readonly Comment[] = withReply
    ? [threadA, marginReply, threadB]
    : [threadA, threadB];
  let read = unindexedAt(revision);
  let queryClient = signedInAsReader(marginClient(comments));
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listComments").mockImplementation(async () => [...comments]),
    spyOn(api, "listCommentThreads").mockImplementation(async () =>
      commentThreadPage([...comments])
    ),
    spyOn(api, "getCommentBody").mockImplementation(async (id) => {
      const comment = comments.find((row) => row.id === id);
      if (comment === undefined) {
        throw new ApiError(404, { code: "COMMENT_NOT_FOUND", error: `no comment ${id}` });
      }
      return {
        answer: {
          blocks: [...(read.blocks ?? [])],
          body: comment.body,
          id,
          indexed: read.indexed ?? false,
        },
        etag: `"${read.revision ?? 0}"`,
      };
    }),
    spyOn(api, "getComment").mockImplementation(async (id) => {
      const comment = comments.find((row) => row.id === id);
      if (comment === undefined) {
        throw new ApiError(404, { code: "COMMENT_NOT_FOUND", error: `no comment ${id}` });
      }
      return { comment, replies: [] } as never;
    }),
  ];
  const editComment = spyOn(api, "saveCommentBody").mockRejectedValue(REFUSAL);
  if (stopped) await stopTheEditSave(queryClient, editComment, threadA, revision);
  const restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
  let view = render(marginPage(queryClient, <RegisterDocument />));
  await waitFor(() => expect(marginCard(threadA.id)).toBeInTheDocument());
  return {
    answerRead: (answer) => {
      read = answer;
    },
    changeBody: (body) => {
      comments = [{ ...threadA, body, edited_at: "2026-09-21T00:00:00Z" }, threadB];
      act(() => {
        queryClient.setQueryData(
          issueMarginCommentsKey(issue.key, issue.primary_artifact_id),
          comments
        );
      });
    },
    changeUnseen: (body) => {
      comments = [{ ...threadA, body, edited_at: "2026-09-21T00:00:00Z" }, threadB];
      read = unindexedAt((read.revision ?? 0) + 1);
    },
    client: () => queryClient,
    editComment,
    reload: async (meanwhile) => {
      endAsAReload(() => view.unmount());
      meanwhile?.();
      queryClient = signedInAsReader(marginClient(comments));
      view = render(marginPage(queryClient, <RegisterDocument />));
      await waitFor(() => expect(marginCard(threadA.id)).toBeInTheDocument());
    },
    restore: () => {
      view.unmount();
      restoreViewport();
      editComment.mockRestore();
      for (const read of reads) read.mockRestore();
    },
    user,
  };
}

const threadView = () => screen.findByRole("dialog", { name: "Thread" });

async function leaveThreadView(user: UserEvent): Promise<void> {
  await user.click(within(await threadView()).getByRole("button", { name: "Back" }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Thread" })).toBe(null));
}

interface Host {
  readonly away: (page: Page) => Promise<void>;
  readonly edited: Comment;
  readonly here: () => HTMLElement;
  readonly move: string;
  readonly name: string;
  readonly open: (stopped: boolean, withReply?: boolean, revision?: number) => Promise<Page>;
  readonly show: (page: Page) => Promise<HTMLElement>;
}

const HOSTS: readonly Host[] = [
  {
    away: async ({ user }) => {
      await user.click(within(turn()).getByRole("button", { name: "Collapse thread" }));
    },
    edited: conversationComment,
    here: turn,
    move: "Collapse thread, then Expand thread",
    name: "Conversation card",
    open: (stopped, withReply, revision) => openConversation(false, stopped, withReply, revision),
    show: async ({ user }) => {
      await user.click(within(turn()).getByRole("button", { name: "Expand thread" }));
      return turn();
    },
  },
  {
    away: ({ user }) => leaveThreadView(user),
    edited: conversationComment,
    here: () => screen.getByRole("dialog", { name: "Thread" }),
    move: "Back, then back",
    name: "Conversation phone thread",
    open: (stopped, withReply, revision) => openConversation(true, stopped, withReply, revision),
    show: async ({ user }) => {
      await user.click(within(turn()).getByRole("button", { name: "Expand thread" }));
      return threadView();
    },
  },
  {
    away: ({ user }) => openMarginThread(user, threadB.id),
    edited: threadA,
    here: () => marginCard(threadA.id),
    move: "another thread opened, then back",
    name: "margin card",
    open: (stopped, withReply, revision) => openMargin(false, stopped, withReply, revision),
    show: async ({ user }) => {
      await openMarginThread(user, threadA.id);
      return marginCard(threadA.id);
    },
  },
  {
    away: ({ user }) => leaveThreadView(user),
    edited: threadA,
    here: () => screen.getByRole("dialog", { name: "Thread" }),
    move: "Back, then back",
    name: "margin phone thread",
    open: (stopped, withReply, revision) => openMargin(true, stopped, withReply, revision),
    show: async ({ user }) => {
      if (marginCard(threadA.id).getAttribute("aria-expanded") === "true") {
        return marginCard(threadA.id);
      }
      await openMarginThread(user, threadA.id);
      return threadView();
    },
  },
];

const editField = (place: HTMLElement) =>
  within(place).queryByRole<HTMLTextAreaElement>("textbox", { name: "Edit comment" });

async function writeEdit(page: Page, place: HTMLElement, held: Held): Promise<void> {
  if (held === "stopped") {
    await within(place).findByText(STOPPED_NOTES.edit);
    return;
  }
  const [own] = within(place).getAllByRole("button", { name: "Edit" });
  if (own === undefined) throw new Error("expected the comment's Edit");
  await page.user.click(own);
  const field = editField(place);
  if (field === null) throw new Error("expected the editor");
  await page.user.click(field);
  await page.user.keyboard("{Control>}a{/Control}");
  await page.user.paste(BODY);
  if (held === "refused") {
    const form = field.closest("form");
    if (form === null) throw new Error("expected the editor's form");
    await page.user.click(within(form).getByRole("button", { name: "Save" }));
    await within(place).findByText(REFUSED_NOTE);
  }
}

function offered(place: HTMLElement): boolean {
  return within(place)
    .queryAllByRole("status")
    .some((line) => {
      const text = line.textContent ?? "";
      return /\bchanged since\b/.test(text) && text.includes(BODY);
    });
}

function inEditor(
  page: Page,
  place: HTMLElement
): { offered: boolean; saves: number; text: string } {
  return {
    offered: offered(place),
    saves: page.editComment.mock.calls.length,
    text: editField(place)?.value ?? "(no editor on screen)",
  };
}

for (const host of HOSTS) {
  for (const held of HELD) {
    for (const base of BASES) {
      test(`${host.name} edit · ${host.move} · ${held} · base ${base}`, async () => {
        const page = await host.open(held === "stopped");
        try {
          await writeEdit(page, await host.show(page), held);
          const saves = page.editComment.mock.calls.length;
          await host.away(page);
          if (base === "changed") page.changeBody(NEWER);
          const place = await host.show(page);
          const shown = inEditor(page, place);
          if (base === "unchanged") {
            expect({ ...shown, note: noteIn(place) }).toEqual({
              note: held === "typed" ? "none" : held,
              offered: false,
              saves,
              text: BODY,
            });
          } else {
            expect(shown).toEqual({ offered: true, saves, text: NEWER });
          }
        } finally {
          page.restore();
        }
      });
    }
  }
}

type Change = "newer text" | "the edit's own text";
const CHANGES: readonly Change[] = ["newer text", "the edit's own text"];

for (const host of HOSTS) {
  for (const held of HELD) {
    for (const change of CHANGES) {
      test(`${host.name} edit · comment changed on screen to ${change}, then ${host.move} · ${held}`, async () => {
        const page = await host.open(held === "stopped");
        try {
          await writeEdit(page, await host.show(page), held);
          const saves = page.editComment.mock.calls.length;
          const body = change === "newer text" ? NEWER : BODY;
          page.changeBody(body);
          const onScreen = inEditor(page, host.here());
          await host.away(page);
          const back = inEditor(page, await host.show(page));
          const expected = { offered: change === "newer text", saves, text: body };
          expect({ back, onScreen }).toEqual({ back: expected, onScreen: expected });
        } finally {
          page.restore();
        }
      });
    }
  }
}

function editorsIn(place: HTMLElement): string {
  return within(place)
    .queryAllByRole<HTMLTextAreaElement>("textbox", { name: "Edit comment" })
    .map((field) => field.value)
    .join(" | ");
}

for (const host of HOSTS) {
  for (const held of HELD) {
    test(`${host.name} edit · Edit on the reader's reply in the thread, then on the comment again · ${held}`, async () => {
      const page = await host.open(held === "stopped", true);
      try {
        await writeEdit(page, await host.show(page), held);
        const saves = page.editComment.mock.calls.length;
        const replies = within(host.here()).getByRole("list", { name: "Replies" });
        await page.user.click(within(replies).getByRole("button", { name: "Edit" }));
        const away = editorsIn(host.here());
        const [own] = within(host.here()).getAllByRole("button", { name: "Edit" });
        if (own === undefined) throw new Error("expected the comment's Edit");
        await page.user.click(own);
        expect({
          away,
          back: editorsIn(host.here()),
          note: noteIn(host.here()),
          saves: page.editComment.mock.calls.length,
        }).toEqual({
          away: held === "typed" ? REPLY_BODY : `${BODY} | ${REPLY_BODY}`,
          back: BODY,
          note: held === "typed" ? "none" : held,
          saves,
        });
      } finally {
        page.restore();
      }
    });
  }
}

for (const host of HOSTS) {
  for (const held of HELD) {
    test(`${host.name} edit · the page reloaded, then back · ${held}`, async () => {
      const page = await host.open(held === "stopped");
      try {
        await writeEdit(page, await host.show(page), held);
        const saves = page.editComment.mock.calls.length;
        await page.reload();
        const place = await host.show(page);
        if (editField(place) === null) {
          const [own] = within(place).getAllByRole("button", { name: "Edit" });
          if (own === undefined) throw new Error("expected the comment's Edit");
          await page.user.click(own);
        }
        expect({ ...inEditor(page, host.here()), note: noteIn(host.here()) }).toEqual({
          note: held === "typed" ? "none" : held,
          offered: false,
          saves,
          text: BODY,
        });
      } finally {
        page.restore();
      }
    });
  }
}

const READ_REVISION = 4;

const etagAt = (revision: number) => `"${revision}"`;

const CHANGED_SINCE_READ = new ApiError(409, {
  code: "PRECONDITION_FAILED",
  error:
    'If-Match names no ETag of this comment\'s body: another save changed it after it was read, and its ETag is "5" now; read GET /api/v2/comments/comment-a/body again and edit what it says',
});

function sent(page: Page): unknown[] {
  return page.editComment.mock.calls.map(([request]) => request);
}

function save(
  host: Host,
  body: string,
  revision: number,
  blocks?: { from: number; id: string }[]
): WriteRequest {
  return commentBodyRequest(
    host.edited.id,
    blocks === undefined ? { body } : { blocks, body },
    etagAt(revision)
  );
}

async function pressSave(page: Page, place: HTMLElement): Promise<void> {
  const form = editField(place)?.closest("form");
  if (form === null || form === undefined) throw new Error("expected the editor's form");
  await page.user.click(within(form).getByRole("button", { name: "Save" }));
}

async function saveOverNewerBody(host: Host, indexed = false): Promise<Page> {
  const page = await host.open(false, false, READ_REVISION);
  try {
    await writeEdit(page, await host.show(page), "typed");
    page.changeUnseen(NEWER);
    if (indexed) {
      page.answerRead({
        blocks: [{ from: 0, id: "b7", text: NEWER, to: NEWER.length }],
        indexed: true,
        revision: READ_REVISION + 1,
      });
    }
    page.editComment.mockRejectedValueOnce(CHANGED_SINCE_READ);
    await pressSave(page, host.here());
    await waitFor(() => expect(editField(host.here())?.value).toBe(NEWER));
    return page;
  } catch (error) {
    page.restore();
    throw error;
  }
}

for (const host of HOSTS) {
  test(`${host.name} edit · never saved over a newer body · each save is held to the ETag its editor read, with block ids or none`, async () => {
    const page = await host.open(false, false, READ_REVISION);
    const { body } = host.edited;
    try {
      await writeEdit(page, await host.show(page), "refused");
      const refused = editField(host.here());
      if (refused === null) throw new Error("expected the editor");
      await page.user.click(refused);
      await page.user.keyboard("{Escape}");
      await page.user.click(within(host.here()).getByRole("button", { name: "Discard" }));
      await waitFor(() => expect(editField(host.here())).toBe(null));
      page.answerRead({
        blocks: [{ from: 0, id: "b1", text: body, to: body.length }],
        indexed: true,
        revision: READ_REVISION + 1,
      });
      const [own] = within(host.here()).getAllByRole("button", { name: "Edit" });
      if (own === undefined) throw new Error("expected the comment's Edit");
      await page.user.click(own);
      const field = editField(host.here());
      if (field === null) throw new Error("expected the editor");
      act(() => {
        field.focus();
        field.setSelectionRange(body.length, body.length);
      });
      await page.user.paste(" and more");
      await pressSave(page, host.here());
      await waitFor(() => expect(page.editComment).toHaveBeenCalledTimes(2));
      expect(sent(page)).toEqual([
        save(host, BODY, READ_REVISION),
        save(host, `${body} and more`, READ_REVISION + 1, [{ from: 0, id: "b1" }]),
      ]);
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · never saved over a newer body · a stopped save's Retry after a reload sends the If-Match it was read at`, async () => {
    const page = await host.open(true, false, READ_REVISION);
    try {
      await page.reload();
      page.answerRead(unindexedAt(READ_REVISION + 1));
      await within(await host.show(page)).findByText(STOPPED_NOTES.edit);
      const kept = JSON.parse(sessionStorage.getItem(KEPT_NAME) ?? "null") as {
        readonly request: unknown;
      } | null;
      const saves = page.editComment.mock.calls.length;
      await page.user.click(within(host.here()).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(page.editComment).toHaveBeenCalledTimes(saves + 1));
      expect({ kept: kept?.request, retried: sent(page).at(-1) }).toEqual({
        kept: save(host, BODY, READ_REVISION),
        retried: save(host, BODY, READ_REVISION),
      });
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · never saved over a newer body · an editor whose read finds a newer body than its host shows takes it before the reader writes, and its save is held to that read`, async () => {
    const page = await host.open(false);
    try {
      page.changeUnseen(NEWER);
      const place = await host.show(page);
      const [own] = within(place).getAllByRole("button", { name: "Edit" });
      if (own === undefined) throw new Error("expected the comment's Edit");
      await page.user.click(own);
      await waitFor(() => expect(editField(host.here())?.value).toBe(NEWER));
      const field = editField(host.here());
      if (field === null) throw new Error("expected the editor");
      await page.user.click(field);
      await page.user.keyboard("{Control>}a{/Control}");
      await page.user.paste(BODY);
      await pressSave(page, host.here());
      await waitFor(() => expect(page.editComment).toHaveBeenCalledTimes(1));
      expect(sent(page)).toEqual([save(host, BODY, 1)]);
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · a save Dispatch refuses over a newer body · the field shows the newer body read only, the edit beside it, and Save sends nothing`, async () => {
    const page = await saveOverNewerBody(host);
    try {
      const place = host.here();
      const field = editField(place);
      const shown = {
        failed:
          within(place).queryAllByText(/Couldn't send/).length > 0 ||
          within(place).queryByRole("button", { name: "Retry" }) !== null,
        offered: offered(place),
        readOnly: field?.readOnly,
        text: field?.value,
      };
      await pressSave(page, host.here());
      await act(async () => {});
      expect({ ...shown, sent: sent(page) }).toEqual({
        failed: false,
        offered: true,
        readOnly: true,
        sent: [save(host, BODY, READ_REVISION)],
        text: NEWER,
      });
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · a save Dispatch refuses over a newer body · Use my edit, then Save, sends the edit held to the newer body's ETag`, async () => {
    const page = await saveOverNewerBody(host);
    try {
      await page.user.click(within(host.here()).getByRole("button", { name: "Use my edit" }));
      const taken = editField(host.here())?.value;
      await pressSave(page, host.here());
      await waitFor(() => expect(page.editComment).toHaveBeenCalledTimes(2));
      expect({ sent: sent(page), taken }).toEqual({
        sent: [save(host, BODY, READ_REVISION), save(host, BODY, READ_REVISION + 1)],
        taken: BODY,
      });
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · a save Dispatch refuses over a newer body · Use my edit, then Save, carries the block ids of the newer body's read`, async () => {
    const page = await saveOverNewerBody(host, true);
    try {
      await page.user.click(within(host.here()).getByRole("button", { name: "Use my edit" }));
      await pressSave(page, host.here());
      await waitFor(() => expect(page.editComment).toHaveBeenCalledTimes(2));
      expect(sent(page)).toEqual([
        save(host, BODY, READ_REVISION),
        save(host, BODY, READ_REVISION + 1, [{ from: 0, id: "b7" }]),
      ]);
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · a save Dispatch refuses over a newer body · Discard my edit leaves the newer body and sends nothing`, async () => {
    const page = await saveOverNewerBody(host);
    try {
      await page.user.click(within(host.here()).getByRole("button", { name: "Discard my edit" }));
      await act(async () => {});
      expect({
        editor: editField(host.here())?.value ?? "(no editor on screen)",
        newer: within(host.here()).queryAllByText(NEWER).length,
        offered: offered(host.here()),
        sent: sent(page),
      }).toEqual({
        editor: "(no editor on screen)",
        newer: 1,
        offered: false,
        sent: [save(host, BODY, READ_REVISION)],
      });
    } finally {
      page.restore();
    }
  });
}
