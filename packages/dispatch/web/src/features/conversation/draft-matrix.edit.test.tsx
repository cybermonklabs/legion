/**
 * The draft matrix, comment edit row (INFRA-1503).
 *
 * Every composer host is held to one rule (`.dispatch/architecture/dispatch-web.md`, "A composer's
 * draft - typed, refused or stopped - goes where the person takes it, and stays where the host
 * moved away from"): a move of the host's carries nothing: the text stays with the address it
 * was written for, and is there when the reader comes back to it. An edit's address
 * is the comment it edits, and what the reader wrote there was written over one body of that
 * comment. A kept edit comes back in the field only while the comment still holds that body. If
 * another writer changed the comment meanwhile, the field shows the newer body, the kept edit is
 * offered beside it with words saying the comment changed since the edit was written, and nothing
 * is saved over the newer body until the reader presses. Nor is a save made over a body the
 * editor did not read: it carries the comment's revision the editor read, and one Dispatch
 * refuses because another writer changed the comment since waits beside the newer body the same
 * way (the fifth part below). Each cell writes an edit in one state - typed and never saved,
 * refused by Dispatch, or stopped by the reader - takes it off the screen with the host's move,
 * leaves the comment's body as it was or has another writer change it, comes back, and asserts
 * what the editor holds and that no save went out meanwhile.
 *
 * Hosts: a comment's thread card draws the editor (`ThreadCard`'s Edit, `MentionComposer`'s
 * `edit`) in the Conversation's list, in the Conversation's phone thread view, in the margin's
 * list, and in the margin's phone thread view.
 *
 * | Host · move (off)                    | base      | typed | refused | stopped |
 * | ------------------------------------ | --------- | ----- | ------- | ------- |
 * | Conversation card · Collapse, Expand | unchanged | cell  | cell    | cell    |
 * | Conversation card · Collapse, Expand | changed   | cell  | cell    | cell    |
 * | Conversation phone · Back, then back | unchanged | cell  | cell    | cell    |
 * | Conversation phone · Back, then back | changed   | cell  | cell    | cell    |
 * | margin card · other thread, back     | unchanged | cell  | cell    | cell    |
 * | margin card · other thread, back     | changed   | cell  | cell    | cell    |
 * | margin phone · Back, then back       | unchanged | cell  | cell    | cell    |
 * | margin phone · Back, then back       | changed   | cell  | cell    | cell    |
 *
 * The base is the comment's body the edit was written over: "unchanged" where nobody changed it
 * while the edit was away, "changed" where another writer did. (off) marks a host move that
 * takes the editor off the screen: Collapse thread and another thread's opening close the card
 * the editor is in, and Back takes the thread view off the page. Every move of this row is one,
 * so each cell is checked on return alone. A stopped save is held for its comment as a refused
 * one is (`HeldSends`): the editor opens on it when its thread does, with the stopped note in
 * place of the refusal's.
 *
 * The second half keeps the editor on screen while another writer changes the comment under it.
 * Changed to newer text, the field shows the comment as it reads now and the edit waits beside it
 * with the same words as on return, since that is what the away cells show for the same change.
 * Changed to the very text the reader wrote, there is nothing to offer: the field shows that text
 * and no line says the comment changed. Each cell then takes the editor off the screen with the
 * host's move and back, and asserts the same both times, with no save in between.
 *
 * | Host · changed on screen, then move  | typed | typed | refused | refused | stopped | stopped |
 * |                                      | newer | own   | newer   | own     | newer   | own     |
 * | ------------------------------------ | ----- | ----- | ------- | ------- | ------- | ------- |
 * | Conversation card · Collapse, Expand | cell  | cell  | cell    | cell    | cell    | cell    |
 * | Conversation phone · Back, then back | cell  | cell  | cell    | cell    | cell    | cell    |
 * | margin card · other thread, back     | cell  | cell  | cell    | cell    | cell    | cell    |
 * | margin phone · Back, then back       | cell  | cell  | cell    | cell    | cell    | cell    |
 *
 * "newer" is newer text another writer gave the comment, "own" the text the reader wrote.
 *
 * The third part moves a thread's one editor (`editingCommentId`, one per thread) to the reader's
 * own reply in the same thread with the reply's Edit, the card's control and so the host's move,
 * and back with the comment's own Edit. The comment's edit is kept and comes back over the body it
 * was written over; a refused or stopped save holds its editor open throughout; and the reply's
 * editor opens on the reply's own body, never on the comment's edit.
 *
 * | Host · the reply's Edit, then the comment's Edit | typed  | refused | stopped |
 * | ------------------------------------------------ | ------ | ------- | ------- |
 * | Conversation card                                | cell   | cell    | cell    |
 * | Conversation phone thread                        | cell   | cell    | cell    |
 * | margin card                                      | cell   | cell    | cell    |
 * | margin phone thread                              | cell   | cell    | cell    |
 *
 * The fourth part ends the whole page, as any reload does (`endAsAReload`), and loads it again
 * over the same tab: a new query client and write store over the tab's `sessionStorage`, with the
 * reader signed in as before. It is the editor's lifetime the census finds (`lifetime.ts`). The
 * comment's thread, opened again, holds the edit over the body it was written over, in the editor
 * a held save opens on its own, else in the one the comment's Edit opens.
 *
 * | Host · the page reloaded, then back | typed | refused | stopped |
 * | ----------------------------------- | ----- | ------- | ------- |
 * | Conversation card                   | cell  | cell    | cell    |
 * | Conversation phone thread           | cell  | cell    | cell    |
 * | margin card                         | cell  | cell    | cell    |
 * | margin phone thread                 | cell  | cell    | cell    |
 *
 * The fifth part is the save itself. Every save of an edit carries the comment's revision the
 * editor read (`base_revision`, as the blocks read answered it when the editor opened), with the
 * block ids the editor carried through the edit or with none, and a save the reader stopped keeps
 * that revision across a reload, which its Retry under its key sends. Another writer then changes
 * the comment where the page does not see it, and Dispatch refuses the save (409
 * `COMMENT_CHANGED`): that is no refusal the editor shows with a Retry, which would be refused
 * the same way. The editor reads the comment again, the field shows the newer body read only, the
 * edit waits beside it, and Save sends nothing until the reader presses Use my edit, after which
 * Save sends the edit at the newer body's revision, or Discard my edit, which closes the editor
 * over the newer body as the composer's Discard does.
 * If the blocks read failed or gave no revision, Save first reads the comment and its revision
 * together. Only the body the edit started from permits a PATCH at that revision. A different body
 * shows the same newer-body offer, with no PATCH sent.
 * A save a page of the build before every save carried a revision kept, which went out with none,
 * is never sent again, under its key or with a revision added: the page loaded next reads the
 * comment as it takes the save up, whether that page left it out, stopped, or pressed longer ago
 * than a reload makes a write again on its own. Where the comment holds the edit, the save
 * landed, and ends as made with no request. Where it does not, even unchanged, the field shows it
 * read only with the edit beside it, in words that say the comment does not hold the edit, since
 * that request does not say which body the reader read; Use my edit, once the editor has read the
 * comment, then Save, is a new save at the revision read, under a key of its own. Where the read
 * fails, the edit waits beside the comment with Discard my edit alone, and Check again reads the
 * comment again: no Retry offers to send it.
 *
 * | Host                      | no ids | ids  | stopped, reload, Retry | refused | Use my edit | Discard my edit |
 * | ------------------------- | ------ | ---- | ---------------------- | ------- | ----------- | --------------- |
 * | Conversation card         | cell   | cell | cell                   | cell    | cell        | cell            |
 * | Conversation phone thread | cell   | cell | cell                   | cell    | cell        | cell            |
 * | margin card               | cell   | cell | cell                   | cell    | cell        | cell            |
 * | margin phone thread       | cell   | cell | cell                   | cell    | cell        | cell            |
 *
 * | Host · an older page's save | held | not held | stopped, or pressed long ago | read fails |
 * | --------------------------- | ---- | -------- | ---------------------------- | ---------- |
 * | Conversation card           | cell | cell     | cell                         | cell       |
 * | Conversation phone thread   | cell | cell     | cell                         | cell       |
 * | margin card                 | cell | cell     | cell                         | cell       |
 * | margin phone thread         | cell | cell     | cell                         | cell       |
 *
 * The hosts that cannot make the move: the docked composer, the phone thread composer, an Agents
 * row and an Inbox thread box are never given an `edit`, so they draw no editor to move.
 *
 * The numbered reasons - the moves and forms the composer census found that these rows do not
 * make - are `REASONS` in `draft-matrix.edit.coverage.ts`, which holds each census item this file
 * answers for to a test above or to one of them.
 */
import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { type MutationKey, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import {
  commentA,
  endAsAReload,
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
import { graphNode } from "../../__tests__/graph-fixture";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { ApiError, api } from "../../api/client";
import type { Comment, ItemBlocks } from "../../api/types";
import { DESKTOP_WIDTH, issue, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { saveCommentEdit } from "./send-request";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The send name of a comment's editor (`ThreadCard`'s `COMMENT_EDIT_SEND_KEY`). */
const editKey = (id: string): MutationKey => ["comment-edit", id];

/** What the reader writes in the editor, and the body another writer gives the comment. */
const BODY = "Edit the reader wrote";
const NEWER = "The comment as another writer changed it";

/** The body of the reader's own reply in the edited comment's thread. */
const REPLY_BODY = "A reply the reader wrote";

type Base = "unchanged" | "changed";
const BASES: readonly Base[] = ["unchanged", "changed"];

/** What the blocks read an opened editor makes answers (`api.commentBlocks`): the comment's
 *  revision, and its blocks where it is indexed. */
type BlocksAnswer = Pick<ItemBlocks, "blocks" | "indexed" | "revision">;

/** The blocks read's answer for a comment at `revision` that is not indexed: no block ids. */
const unindexedAt = (revision: number | undefined): BlocksAnswer => ({
  blocks: [],
  indexed: false,
  revision,
});

interface Page {
  /** Makes the blocks read an opened editor makes answer `answer` from now on. */
  readonly answerBlocks: (answer: BlocksAnswer) => void;
  /** Has another writer change the edited comment to `body`, as a refetch would bring it. */
  readonly changeBody: (body: string) => void;
  /** Has another writer change the edited comment to `body` where the page does not see it: the
   *  next read of the comments answers it, and the blocks read the revision after the one it
   *  answered. */
  readonly changeUnseen: (body: string) => void;
  /** Every save of an edit the page made: the request log a cell reads. */
  readonly editComment: Mock<typeof api.editComment>;
  /** The page's query client as it is now, with the write store a reload took the tab's writes up
   *  into. */
  readonly client: () => QueryClient;
  /** Ends the page as a reload does and loads it again over the same tab, signed in as the same
   *  reader, with a new query client (`endAsAReload`, `signedInAsReader`). `meanwhile` runs
   *  between the two loads, over what the tab keeps. */
  readonly reload: (meanwhile?: () => void) => Promise<void>;
  readonly restore: () => void;
  readonly user: UserEvent;
}

/** Saves `BODY` over `edited`'s body through the held-send store under its editor's name, to a
 *  server that is down, and stops the save once it is late, as the reader's Stop trying does:
 *  the store holds it stopped for the comment, and the editor opens on it when its thread does.
 *  With `revision`, the save carries it as the revision its editor read. Every save after it is
 *  refused. */
async function stopTheEditSave(
  queryClient: QueryClient,
  editComment: Mock<typeof api.editComment>,
  edited: Comment,
  revision: number | undefined
): Promise<void> {
  const carried = revision === undefined ? undefined : { base_revision: revision };
  const edit = { base: edited.body, carried, id: edited.id, save: saveCommentEdit };
  await stopSend(queryClient, editKey(edited.id), sentRequest(BODY, null, { edit }), [editComment]);
  editComment.mockRejectedValue(REFUSAL);
}

/** How a page of the build before every save carried a revision left the edit's save it sent:
 *  still out, stopped by the reader, or out but pressed longer ago than a reload makes a write
 *  again on its own (`KEPT_SEND_RESUME_MS`). */
type LeftByOlderPage = "out" | "stopped" | "pressed long ago";

/** Rewrites the save `stopTheEditSave` kept in the tab as a page of the build before every save
 *  carried a revision kept one: its edit with no revision (`carried`, `revision`), and its request
 *  sent under its key with none, standing as `left` says when that page went. */
function keptByOlderPage(edited: Comment, left: LeftByOlderPage = "out"): void {
  const name = "dispatch.write:stopped-send";
  const kept = JSON.parse(sessionStorage.getItem(name) ?? "null") as {
    readonly detail: { readonly request: { readonly edit: Record<string, unknown> } };
  } | null;
  if (kept === null) throw new Error("expected the stopped save kept in the tab");
  const { carried: _carried, revision: _revision, ...edit } = kept.detail.request.edit;
  sessionStorage.setItem(
    name,
    JSON.stringify({
      ...kept,
      carried: "PATCH",
      detail: { ...kept.detail, request: { ...kept.detail.request, edit } },
      pressedAt: left === "pressed long ago" ? Date.now() - KEPT_SEND_RESUME_MS - 1 : Date.now(),
      request: { body: { body: BODY }, method: "PATCH", path: `/api/v1/comments/${edited.id}` },
      sent: true,
      state:
        left === "stopped"
          ? { refusal: { kind: "stopped" }, status: "refused" }
          : { status: "sending" },
    })
  );
}

/** The reader's Comment A, which the Conversation's cells edit. */
const conversationComment: Comment = commentA;

/** The reader's own reply under Comment A, whose Edit the reply-row cells press. */
const conversationReply: Comment = {
  ...conversationComment,
  body: REPLY_BODY,
  created_at: "2026-09-20T00:05:00Z",
  id: "comment-a-reply",
  reply_to: conversationComment.id,
};

/** The Conversation of CORE-1 over the reader's Comment A, at a phone width or above it; with
 *  `stopped`, an edit of Comment A whose save the reader stopped is held before it is drawn, and
 *  with `withReply`, Comment A's thread holds the reader's reply under it. Every save is
 *  refused, and the comment's blocks answer it not indexed, so a save carries no block ids: at
 *  `revision` where one is given, which a stopped save carries too, and else at none. The
 *  reader is signed in, since a card draws Edit for the reader's own comments alone. */
async function openConversation(
  phone: boolean,
  stopped: boolean,
  withReply = false,
  revision?: number
): Promise<Page> {
  const user = userEvent.setup();
  let queryClient = signedInAsReader(newQueryClient());
  const reads = stubLists({
    commentBlocks: unindexedAt(revision),
    comments: withReply ? [conversationComment, conversationReply] : [conversationComment],
  });
  const editComment = spyOn(api, "editComment").mockRejectedValue(REFUSAL);
  if (stopped) await stopTheEditSave(queryClient, editComment, conversationComment, revision);
  const restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
  let view = render(tab(NOTHING_READ, true, queryClient));
  const listed = () =>
    waitFor(() => expect(document.querySelector('[data-turn="comment:comment-a"]')).not.toBe(null));
  await listed();
  return {
    answerBlocks: (answer) => {
      reads.lists.commentBlocks = answer;
    },
    changeBody: (body) => {
      const changed = [{ ...conversationComment, body, edited_at: "2026-09-21T00:00:00Z" }];
      reads.lists.comments = changed;
      act(() => {
        queryClient.setQueryData(["comments", "CORE-1"], changed);
      });
    },
    changeUnseen: (body) => {
      reads.lists.comments = [{ ...conversationComment, body, edited_at: "2026-09-21T00:00:00Z" }];
      reads.lists.commentBlocks = unindexedAt((reads.lists.commentBlocks?.revision ?? 0) + 1);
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

/** Comment A's turn in the Conversation's list, outside any thread view. */
const turn = () => listTurn(commentA.id);

/** The reader's own reply in thread A, whose Edit the reply-row cells press. */
const marginReply: Comment = {
  ...threadA,
  anchor: null,
  body: REPLY_BODY,
  created_at: "2026-09-09T00:05:00Z",
  id: "comment-1-reply",
  reply_to: threadA.id,
};

/** The margin of CORE-1's spec over threads A and B, at a phone width or above it; with
 *  `stopped`, an edit of thread A's comment whose save the reader stopped is held before it is
 *  drawn, and with `withReply`, thread A holds the reader's reply under its comment. Every save
 *  is refused, and the comment's blocks answer it not indexed, so a save carries no block ids:
 *  at `revision` where one is given, which a stopped save carries too, and else at none. The
 *  reader is signed in, since a card draws Edit for the reader's own comments alone. A save that
 *  lands refreshes the reader's inbox too (`refreshAfter`), which answers empty. */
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
  let blocks = unindexedAt(revision);
  let queryClient = signedInAsReader(marginClient(comments));
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listComments").mockImplementation(async () => [...comments]),
    spyOn(api, "commentBlocks").mockImplementation(async (id) => ({
      ...blocks,
      item: graphNode({ id, issue_key: "CORE-1", kind: "comment" }),
    })),
    spyOn(api, "commentRevision").mockImplementation(async (id) => {
      const comment = comments.find((row) => row.id === id);
      if (comment === undefined) {
        throw new ApiError(404, { code: "COMMENT_NOT_FOUND", error: `no comment ${id}` });
      }
      return { body: comment.body, revision: blocks.revision ?? 0 };
    }),
    spyOn(api, "getComment").mockImplementation(async (id) => {
      const comment = comments.find((row) => row.id === id);
      if (comment === undefined) {
        throw new ApiError(404, { code: "COMMENT_NOT_FOUND", error: `no comment ${id}` });
      }
      return { comment, replies: [] } as never;
    }),
  ];
  const editComment = spyOn(api, "editComment").mockRejectedValue(REFUSAL);
  if (stopped) await stopTheEditSave(queryClient, editComment, threadA, revision);
  const restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
  let view = render(marginPage(queryClient, <RegisterDocument />));
  await waitFor(() => expect(marginCard(threadA.id)).toBeInTheDocument());
  return {
    answerBlocks: (answer) => {
      blocks = answer;
    },
    changeBody: (body) => {
      comments = [{ ...threadA, body, edited_at: "2026-09-21T00:00:00Z" }, threadB];
      act(() => {
        queryClient.setQueryData(["comments", issue.key], comments);
      });
    },
    changeUnseen: (body) => {
      comments = [{ ...threadA, body, edited_at: "2026-09-21T00:00:00Z" }, threadB];
      blocks = unindexedAt((blocks.revision ?? 0) + 1);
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

/** Where the thread view a phone opens shows, once it does. */
const threadView = () => screen.findByRole("dialog", { name: "Thread" });

async function leaveThreadView(user: UserEvent): Promise<void> {
  await user.click(within(await threadView()).getByRole("button", { name: "Back" }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Thread" })).toBe(null));
}

/** A host of the editor: how its page opens, where the edited comment's thread shows, and the
 *  host's own move that takes the editor off the screen. */
interface Host {
  readonly away: (page: Page) => Promise<void>;
  /** The reader's comment the host's cells edit. */
  readonly edited: Comment;
  /** Where the edited comment's thread shows while it is on screen, looked up afresh. */
  readonly here: () => HTMLElement;
  readonly move: string;
  readonly name: string;
  /** Opens the host's page; with `stopped`, over an edit of the comment whose save the reader
   *  stopped, with `withReply`, with the reader's own reply in the comment's thread, and with
   *  `revision`, with the comment at that revision (`openConversation`, `openMargin`). */
  readonly open: (stopped: boolean, withReply?: boolean, revision?: number) => Promise<Page>;
  /** Opens the edited comment's thread and answers where it shows. */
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
      // The thread view a tap on the card opens, or the card itself where the list shows it open
      // already once the reader is back from the thread view.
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

/** Opens the editor on the comment `place` shows and writes `BODY` over its body, in the state
 *  `held` names. A stopped edit is the one the page was opened over, whose editor is open on its
 *  comment already. */
async function writeEdit(page: Page, place: HTMLElement, held: Held): Promise<void> {
  if (held === "stopped") {
    await within(place).findByText(STOPPED_NOTES.comment);
    return;
  }
  // The comment's own Edit comes first, above any reply's.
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

/** Whether a line in `place` says the comment changed since the edit was written, and offers the
 *  edit itself beside the newer body. A status inside something hidden is no role the query
 *  finds. */
function offered(place: HTMLElement): boolean {
  return within(place)
    .queryAllByRole("status")
    .some((line) => {
      const text = line.textContent ?? "";
      return /\bchanged since\b/.test(text) && text.includes(BODY);
    });
}

/** The words each line in `place` that offers the edit beside the comment says it in: `changed`
 *  where the comment changed since the edit was written, `kept` where an earlier version of the
 *  page kept the edit and the comment does not hold it, and `unchecked` where the page could not
 *  yet check whether that edit was saved. */
function offersIn(place: HTMLElement): string[] {
  const words = within(place)
    .queryAllByRole("status")
    .flatMap((line) => {
      const text = line.textContent ?? "";
      if (!text.includes(BODY)) return [];
      if (/\bchanged since\b/.test(text)) return ["changed"];
      if (/\bdoes not hold it\b/.test(text)) return ["kept"];
      if (/\bcould not yet check\b/.test(text)) return ["unchecked"];
      return [];
    });
  return [...new Set(words)];
}

/** What the editor in `place` shows - the field's text, and whether the edit is offered beside
 *  it - and how many saves of an edit the page has made so far. */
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
          // Counted here, so a refused cell's own Save, and a stopped one's attempts, are not
          // saves made while away.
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

/** What another writer changes the comment to while the editor is on screen: newer text, or the
 *  very text the reader wrote, which leaves nothing to offer. */
type Change = "newer text" | "the edit's own text";
const CHANGES: readonly Change[] = ["newer text", "the edit's own text"];

for (const host of HOSTS) {
  for (const held of HELD) {
    for (const change of CHANGES) {
      test(`${host.name} edit · comment changed on screen to ${change}, then ${host.move} · ${held}`, async () => {
        const page = await host.open(held === "stopped");
        try {
          await writeEdit(page, await host.show(page), held);
          // Counted here, so a refused cell's own Save is not a save made since.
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

/** The text of each editor open in `place`, in the order the thread draws them: the comment's
 *  own above its reply's. */
function editorsIn(place: HTMLElement): string {
  return within(place)
    .queryAllByRole<HTMLTextAreaElement>("textbox", { name: "Edit comment" })
    .map((field) => field.value)
    .join(" | ");
}

// A thread keeps one editor open (`editingCommentId`, one per thread's root), so the Edit of the
// reader's reply in the same thread closes the comment's editor: the host's move, since Edit is
// the card's control, not the editor's. The edit is held for the comment, and the comment's own
// Edit brings it back over the body it was written over; a refused or stopped save holds its
// editor open (`useHeldSendsUnder`), so it never leaves. The reply's editor opens on the reply's
// own body, and closes again when the comment's Edit moves the thread's one editor back.
for (const host of HOSTS) {
  for (const held of HELD) {
    test(`${host.name} edit · Edit on the reader's reply in the thread, then on the comment again · ${held}`, async () => {
      const page = await host.open(held === "stopped", true);
      try {
        await writeEdit(page, await host.show(page), held);
        // Counted here, so a refused cell's own Save, and a stopped one's attempts, are not
        // saves made since.
        const saves = page.editComment.mock.calls.length;
        const replies = within(host.here()).getByRole("list", { name: "Replies" });
        await page.user.click(within(replies).getByRole("button", { name: "Edit" }));
        const away = editorsIn(host.here());
        // The comment's own Edit comes first, above the reply's.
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

// A reload ends the whole page and loads it again over the same tab (`endAsAReload`), with the
// reader signed in as before. The comment's thread, opened again, holds the edit the reader wrote
// over its unchanged body, with its note and no save made meanwhile: in the editor a refused or
// stopped save opens on its own, else in the one the comment's Edit opens, since the comment is
// the editor's address.
for (const host of HOSTS) {
  for (const held of HELD) {
    test(`${host.name} edit · the page reloaded, then back · ${held}`, async () => {
      const page = await host.open(held === "stopped");
      try {
        await writeEdit(page, await host.show(page), held);
        // Counted here, so a refused cell's own Save, and a stopped one's attempts, are not saves
        // made since.
        const saves = page.editComment.mock.calls.length;
        await page.reload();
        const place = await host.show(page);
        if (editField(place) === null) {
          // The comment's own Edit comes first, above any reply's.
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

/** The revision of the edited comment the blocks read answers as its editor opens. */
const READ_REVISION = 4;

/** Dispatch refusing a save whose `base_revision` is not the comment's revision any more: another
 *  writer saved the comment after the editor read it (409 `COMMENT_CHANGED`). */
const CHANGED_SINCE_READ = new ApiError(409, {
  code: "COMMENT_CHANGED",
  error:
    "base_revision 4 is not this comment's revision: another save changed the comment after it was read, and the comment is at revision 5 now; read it again and edit what it says",
});

/** What each save of an edit the page made sent beside the comment's id: its body, and the
 *  revision and the block ids it carried. */
function sent(page: Page): unknown[] {
  return page.editComment.mock.calls.map(([, input]) => input);
}

/** Presses Save under the editor in `place`. */
async function pressSave(page: Page, place: HTMLElement): Promise<void> {
  const form = editField(place)?.closest("form");
  if (form === null || form === undefined) throw new Error("expected the editor's form");
  await page.user.click(within(form).getByRole("button", { name: "Save" }));
}

/** Opens the host's page over its comment at `READ_REVISION`, writes `BODY` over the comment in
 *  its editor, has another writer change the comment to `NEWER` where the page does not see it,
 *  and presses Save, which Dispatch refuses (`CHANGED_SINCE_READ`). Answers once the editor has
 *  read the comment again and its field shows the newer body. */
async function saveOverNewerBody(host: Host): Promise<Page> {
  const page = await host.open(false, false, READ_REVISION);
  try {
    await writeEdit(page, await host.show(page), "typed");
    page.changeUnseen(NEWER);
    page.editComment.mockRejectedValueOnce(CHANGED_SINCE_READ);
    await pressSave(page, host.here());
    await waitFor(() => expect(editField(host.here())?.value).toBe(NEWER));
    return page;
  } catch (error) {
    page.restore();
    throw error;
  }
}

// The fifth part: the save itself. Each save carries the revision its editor read: the first
// editor reads the comment not indexed, so its save carries no block ids, and once the reader has
// discarded that edit, the next editor reads the comment indexed, so its save carries the ids
// too. A save the reader stopped keeps its revision across a reload, which its Retry under its key
// sends whatever the page read since. A save Dispatch refuses because another writer changed the
// comment since the editor read it waits beside the newer body until the reader presses.
for (const host of HOSTS) {
  test(`${host.name} edit · never saved over a newer body · each save carries the revision its editor read, with block ids or none`, async () => {
    const page = await host.open(false, false, READ_REVISION);
    const { body } = host.edited;
    try {
      // The first save is refused, and the reader discards the edit, which closes its editor.
      await writeEdit(page, await host.show(page), "refused");
      const refused = editField(host.here());
      if (refused === null) throw new Error("expected the editor");
      await page.user.click(refused);
      await page.user.keyboard("{Escape}");
      await page.user.click(within(host.here()).getByRole("button", { name: "Discard" }));
      await waitFor(() => expect(editField(host.here())).toBe(null));
      page.answerBlocks({
        blocks: [
          {
            embedding: "embedded",
            from: 0,
            id: "b1",
            text: body,
            to: body.length,
            type: "paragraph",
          },
        ],
        indexed: true,
        revision: READ_REVISION + 1,
      });
      // The comment's own Edit comes first, above any reply's.
      const [own] = within(host.here()).getAllByRole("button", { name: "Edit" });
      if (own === undefined) throw new Error("expected the comment's Edit");
      await page.user.click(own);
      const field = editField(host.here());
      if (field === null) throw new Error("expected the editor");
      // The reader's words go after the comment's, so its one block keeps its place.
      act(() => {
        field.focus();
        field.setSelectionRange(body.length, body.length);
      });
      await page.user.paste(" and more");
      await pressSave(page, host.here());
      await waitFor(() => expect(page.editComment).toHaveBeenCalledTimes(2));
      expect(sent(page)).toEqual([
        { base_revision: READ_REVISION, body: BODY },
        {
          base_revision: READ_REVISION + 1,
          blocks: [{ from: 0, id: "b1" }],
          body: `${body} and more`,
        },
      ]);
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · never saved over a newer body · a stopped save's Retry after a reload carries the revision it was read at`, async () => {
    const page = await host.open(true, false, READ_REVISION);
    try {
      await page.reload();
      // The page loaded again reads the comment at a later revision, which is not what the
      // stopped save went out at.
      page.answerBlocks(unindexedAt(READ_REVISION + 1));
      await within(await host.show(page)).findByText(STOPPED_NOTES.comment);
      const saves = page.editComment.mock.calls.length;
      await page.user.click(within(host.here()).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(page.editComment).toHaveBeenCalledTimes(saves + 1));
      expect(sent(page).at(-1)).toEqual({ base_revision: READ_REVISION, body: BODY });
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · never saved over a newer body · a save whose editor read no revision reads the comment first, and over a newer body sends nothing`, async () => {
    // Another writer has changed the comment before the editor opens, where the page does not see
    // it: the editor's read of the whole body finds another body than the field opens on, so it
    // trusts no revision, and the save reads the comment itself before it sends anything.
    const page = await host.open(false);
    try {
      page.changeUnseen(NEWER);
      await writeEdit(page, await host.show(page), "typed");
      await pressSave(page, host.here());
      await waitFor(() => expect(editField(host.here())?.value).toBe(NEWER));
      const field = editField(host.here());
      expect({
        offered: offered(host.here()),
        readOnly: field?.readOnly,
        sent: sent(page),
      }).toEqual({ offered: true, readOnly: true, sent: [] });
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · never saved over a newer body · an edit an older page kept with no revision, which the comment holds, ends as made with no request`, async () => {
    // A page of the build before every save carried a revision saved the edit with none, and was
    // reloaded while the save was out. The save landed: the comment holds the edit. The page
    // loaded next reads the comment, and ends the save as made.
    const page = await host.open(true, false, READ_REVISION);
    try {
      page.changeUnseen(BODY);
      const saves = page.editComment.mock.calls.length;
      await page.reload(() => keptByOlderPage(host.edited));
      const place = await host.show(page);
      await waitFor(() => expect(api.getComment).toHaveBeenCalledWith(host.edited.id));
      await act(async () => {});
      expect({
        editor: editField(place)?.value ?? "(no editor on screen)",
        note: noteIn(place),
        saves: page.editComment.mock.calls.length - saves,
        shown: within(place).queryAllByText(BODY).length,
      }).toEqual({ editor: "(no editor on screen)", note: "none", saves: 0, shown: 1 });
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · never saved over a newer body · an edit an older page kept with no revision, which the comment does not hold, waits beside it with no request under its key, and Use my edit saves it under a new key`, async () => {
    // As above, but the save did not land: the comment still holds the body the edit was written
    // over. Nobody changed it, but that request does not say which body the reader read, so
    // nothing is sent: the field shows the comment read only with the edit beside it, in words
    // that say the comment does not hold it, never that it changed. Use my edit, once the editor
    // has read the comment, then Save, is a new save at the revision read, under a key of its own.
    const page = await host.open(true, false, READ_REVISION);
    try {
      const saves = page.editComment.mock.calls.length;
      await page.reload(() => keptByOlderPage(host.edited));
      await host.show(page);
      await waitFor(() => expect(offersIn(host.here())).toEqual(["kept"]));
      const take = await within(host.here()).findByRole("button", { name: "Use my edit" });
      const field = editField(host.here());
      const shown = {
        readOnly: field?.readOnly,
        saves: page.editComment.mock.calls.length - saves,
        text: field?.value,
      };
      await page.user.click(take);
      await pressSave(page, host.here());
      await waitFor(() => expect(page.editComment).toHaveBeenCalledTimes(saves + 1));
      const [, input, bounds] = page.editComment.mock.calls.at(-1) ?? [];
      expect({
        ...shown,
        key: bounds?.key === "stopped-send" ? "the older page's key" : "a key of its own",
        sent: input,
      }).toEqual({
        key: "a key of its own",
        readOnly: true,
        saves: 0,
        sent: { base_revision: READ_REVISION, body: BODY },
        text: host.edited.body,
      });
    } finally {
      page.restore();
    }
  });

  for (const left of ["stopped", "pressed long ago"] as const) {
    test(`${host.name} edit · never saved over a newer body · an edit an older page kept with no revision, ${left}, is read on the reload all the same, with no request and no Retry`, async () => {
      // These saves are reconciled on take-up even though generic writes in the same states wait
      // for Retry. A composer's own edit remains on its composer, not in Pending changes.
      const page = await host.open(true, false, READ_REVISION);
      try {
        const saves = page.editComment.mock.calls.length;
        await page.reload(() => keptByOlderPage(host.edited, left));
        await host.show(page);
        await waitFor(() => expect(offersIn(host.here())).toEqual(["kept"]));
        const pending = render(
          <QueryClientProvider client={page.client()}>
            <PendingWritesIndicator />
          </QueryClientProvider>
        );
        try {
          expect({
            note: noteIn(host.here()),
            pending: pending.container.textContent,
            retry: within(host.here()).queryByRole("button", { name: "Retry" }) !== null,
            saves: page.editComment.mock.calls.length - saves,
          }).toEqual({ note: "none", pending: "", retry: false, saves: 0 });
        } finally {
          pending.unmount();
        }
      } finally {
        page.restore();
      }
    });
  }

  test(`${host.name} edit · never saved over a newer body · an edit an older page kept with no revision, whose read fails, waits with Check again, which reads the comment and sends nothing`, async () => {
    // The read as the page takes the edit up fails, so the page cannot tell whether that save
    // landed. The field shows the comment read only, the edit waits beside it with Discard my
    // edit alone, and the line says the check failed, with Check again: no Retry, which would say
    // it sends the edit. Check again reads the comment, which does not hold the edit, so the edit
    // waits beside it as any such edit does.
    const page = await host.open(true, false, READ_REVISION);
    try {
      const saves = page.editComment.mock.calls.length;
      const read = api.getComment as unknown as Mock<typeof api.getComment>;
      read.mockRejectedValueOnce(
        new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
      );
      await page.reload(() => keptByOlderPage(host.edited));
      await host.show(page);
      const check = await within(host.here()).findByRole("button", { name: "Check again" });
      const failed = {
        offers: offersIn(host.here()),
        readOnly: editField(host.here())?.readOnly,
        retry: within(host.here()).queryByRole("button", { name: "Retry" }) !== null,
        take: within(host.here()).queryByRole("button", { name: "Use my edit" }) !== null,
      };
      await page.user.click(check);
      await waitFor(() => expect(offersIn(host.here())).toEqual(["kept"]));
      await within(host.here()).findByRole("button", { name: "Use my edit" });
      expect({
        failed,
        reads: read.mock.calls.length,
        saves: page.editComment.mock.calls.length - saves,
      }).toEqual({
        failed: { offers: ["unchecked"], readOnly: true, retry: false, take: false },
        reads: 2,
        saves: 0,
      });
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
        // No refusal of the save's own, which a Retry would only send to the same refusal.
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
        sent: [{ base_revision: READ_REVISION, body: BODY }],
        text: NEWER,
      });
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · a save Dispatch refuses over a newer body · Use my edit, then Save, sends the edit at the newer body's revision`, async () => {
    const page = await saveOverNewerBody(host);
    try {
      await page.user.click(within(host.here()).getByRole("button", { name: "Use my edit" }));
      const taken = editField(host.here())?.value;
      await pressSave(page, host.here());
      await waitFor(() => expect(page.editComment).toHaveBeenCalledTimes(2));
      expect({ sent: sent(page), taken }).toEqual({
        sent: [
          { base_revision: READ_REVISION, body: BODY },
          { base_revision: READ_REVISION + 1, body: BODY },
        ],
        taken: BODY,
      });
    } finally {
      page.restore();
    }
  });

  test(`${host.name} edit · a save Dispatch refuses over a newer body · Discard my edit leaves the newer body and sends nothing`, async () => {
    const page = await saveOverNewerBody(host);
    try {
      await page.user.click(within(host.here()).getByRole("button", { name: "Discard my edit" }));
      await act(async () => {});
      // The composer's Discard drops the edit and closes the editor, over the comment as it
      // reads now.
      expect({
        editor: editField(host.here())?.value ?? "(no editor on screen)",
        newer: within(host.here()).queryAllByText(NEWER).length,
        offered: offered(host.here()),
        sent: sent(page),
      }).toEqual({
        editor: "(no editor on screen)",
        newer: 1,
        offered: false,
        sent: [{ base_revision: READ_REVISION, body: BODY }],
      });
    } finally {
      page.restore();
    }
  });
}
