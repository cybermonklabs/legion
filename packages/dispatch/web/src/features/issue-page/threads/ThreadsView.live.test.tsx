import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import type {
  AskThreadPage,
  AskThreadRow,
  CommentThreadPage,
  CommentThreadRow,
  MessageThreadPage,
  MessageThreadRow,
} from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";

import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import { prependEventToLog } from "../../../api/event-feed";
import { eventRefreshTargets } from "../../../api/event-refresh";
import { refreshQueries } from "../../../api/query-refresh";
import type { Actor, DispatchEvent, MyRepliesResponse, MyReplyRow } from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ANSWER_LINES, CONTROL_LABELS, EMPTY_STATE_LINES, THREADS_WORDS } from "../page-words";
import ask404Body from "./fixtures/ask-404.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import comment404Body from "./fixtures/comment-404.json";
import commentReplyToBody from "./fixtures/comment-reply-to.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import eventsBody from "./fixtures/events.json";
import message404Body from "./fixtures/message-404.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { type ThreadSource, threadRecords } from "./thread-records";
import {
  answerThreads,
  drawThreads,
  stubWindow,
  threadsAt,
  threadWindow,
} from "./threads-view-fixture";

/**
 * Live Threads (dispatch://INFRA-5704/spec#b-r-live, R14) over the server's answers captured at
 * the stack base (`fixtures/README.md`), with a query client: a write that lands while Threads is
 * open is drawn with no reload, in the list and in the open record, and the rows the reader paged
 * to stay drawn.
 *
 * Each write is the server's captured answer moved as the write moves it on the server. Each
 * event reaches the page as the event feed hands it over (`useEventFeed`): prepended to the
 * issue's log, then its refresh targets read again through the one scheduler
 * (`eventRefreshTargets`, `refreshQueries`), so the reads it reaches are the very queries Threads
 * renders, under whatever keys they stand. Waiting on me's order (R6) is read over the same
 * answers, with the open ask resolved by its agent.
 */

/** The reader the fixtures were read for. */
const READER = "alice";

const ASKS = asksThreadBody as unknown as AskThreadPage;
const COMMENTS = commentsInBody as unknown as CommentThreadPage;
const COMMENTS_NEXT = commentsInBeforeBody as unknown as CommentThreadPage;
const MESSAGES = messagesInBody as unknown as MessageThreadPage;
const AGENTS_PAGE = messagesNoneBody as unknown as MessageThreadPage;
/** The server's answer for a route that holds no thread. */
const NO_THREAD = messagesNoneAuthorBody as unknown as MessageThreadPage;
const EVENTS = eventsBody as unknown as DispatchEvent[];
const REPLIES = repliesUnreadBody as unknown as MyRepliesResponse;

/** The comment thread of All's first comment page whose root's id begins with `prefix`, as the
 *  fixtures' README and `thread-merge.test.ts` name them. */
function commentThread(prefix: string): CommentThreadRow {
  const found = (COMMENTS.threads ?? []).find((row) => row.comment.id.startsWith(prefix));
  if (found === undefined) throw new Error(`No comment page of the fixtures holds ${prefix}.`);
  return found;
}

/** The reader's comment on the spec's text, with the planner's and the reviewer's replies: a row
 *  of All's second page, and a thread of the reader's unread set, whose row counts 2. */
const TEXT = commentThread("c1d04870");
/** The reader's filler comment 25, the first row of All's second page. */
const FILLER = commentThread("678608f6");
/** A comment of agents alone on the spec's words, which the reader did not write in, on All's
 *  second page with no mark. */
const QUIET = commentThread("cc70d974");
/** The comments' second page, which no page of All holds until the reader pages to it: the
 *  reader's filler comment 1, with the reader's deleted reply, and the reader's post with the
 *  planner's reply that quotes it, a thread of the reader's unread set. */
const [OLDEST, POST] = (COMMENTS_NEXT.threads ?? []) as [CommentThreadRow, CommentThreadRow];
/** A person's message to the reviewer's role, in whose shape a new thread is written. */
const ASKED = (MESSAGES.threads ?? []).find((row) => row.message.id.startsWith("882e100d"));
/** The thread between agents, Agents' one row, which no page of All holds. */
const AGENTS_ROW = AGENTS_PAGE.threads?.[0];
const AGENTS = AGENTS_ROW?.message.id ?? "";

/** The writers of the writes the cases land: the reader, the planner's session and a person. */
const READER_ACTOR = TEXT.comment.author;
const PLANNER = TEXT.replies?.[0]?.author as Actor;
const BOB = ASKED?.message.author as Actor;

/** The time each case's write lands, past every time the fixtures hold. */
const LATER = "2026-11-26T12:00:00.000000Z";
/** The ids the server gives the writes the cases land. */
const OWN_REPLY = "5e1f0000-0000-4000-8000-000000000001";
const AGENT_REPLY = "5e1f0000-0000-4000-8000-000000000002";
const NEW_THREAD = "5e1f0000-0000-4000-8000-000000000003";
const PERSON_REPLY = "5e1f0000-0000-4000-8000-000000000004";

/** The event the server appends for a case's write: the issue's next in its log. */
const NEXT_ID = Math.max(...EVENTS.map((event) => event.id)) + 1;
const NEXT_SEQ = Math.max(...EVENTS.map((event) => event.seq)) + 1;

/** The first event of the log of `type`, whose shape a case's event takes, a reply's where
 *  `reply` holds. */
function eventShape(type: DispatchEvent["type"], reply = false): DispatchEvent {
  const found = EVENTS.find((event) => {
    if (event.type !== type) return false;
    const payload: unknown = event.payload;
    return (
      !reply ||
      (typeof payload === "object" &&
        payload !== null &&
        "reply_to" in payload &&
        payload.reply_to != null)
    );
  });
  if (found === undefined) throw new Error(`The events of the fixtures hold no ${type}.`);
  return found;
}

/** The event the server appends for a write of `author`, in the shape of its own event of that
 *  type, with `payload` the write's own fields. */
function nextEvent(
  shape: DispatchEvent,
  author: Actor,
  payload: Readonly<Record<string, unknown>>
): DispatchEvent {
  return {
    ...shape,
    actor: author,
    created_at: LATER,
    id: NEXT_ID,
    payload: { ...shape.payload, author, created_at: LATER, ...payload },
    seq: NEXT_SEQ,
  } as DispatchEvent;
}

type Comment = CommentThreadRow["comment"];

/** A reply of `author` to the head of `thread`, as the server stores it. */
function commentReply(thread: CommentThreadRow, author: Actor, id: string, body: string): Comment {
  return {
    ...thread.comment,
    anchor: null,
    answers: thread.comment.id,
    author,
    body,
    created_at: LATER,
    deliveries: [],
    id,
    mentions: [],
    reply_block: null,
    reply_to: thread.comment.id,
  };
}

/** The event of `reply`, with `logins` the people of its thread, as the server names them. */
function commentEvent(reply: Comment, logins: readonly string[]): DispatchEvent {
  return nextEvent(eventShape("comment.created", true), reply.author, {
    answers: reply.answers,
    body: reply.body,
    id: reply.id,
    reply_to: reply.reply_to,
    thread_logins: logins,
    thread_root_id: reply.reply_to,
  });
}

/** All's first comment page once `reply` landed in `thread`: that thread first, with the reply
 *  and its new last activity. Each case's thread stands on this page before the write and after
 *  it, so the page's `before` is the same. */
function commentsWith(thread: CommentThreadRow, reply: Comment): CommentThreadPage {
  const others = (COMMENTS.threads ?? []).filter((row) => row.comment.id !== thread.comment.id);
  return {
    ...COMMENTS,
    threads: [
      { ...thread, last_activity_at: LATER, replies: [...(thread.replies ?? []), reply] },
      ...others,
    ],
  };
}

/** All's message page with `thread` first, as the server answers it once `thread` is the
 *  newest. */
function messagesWith(thread: MessageThreadRow): MessageThreadPage {
  const others = (MESSAGES.threads ?? []).filter((row) => row.message.id !== thread.message.id);
  return { ...MESSAGES, threads: [thread, ...others] };
}

/** All's first comment page once `thread`, which stood on the second page, is the newest: that
 *  thread first, then the first page's threads but its last, which moves to the second page. Its
 *  `before` is the last thread's last activity and id, as the server writes a page's cursor
 *  (`comments-in.json`). */
function commentsFirst(thread: CommentThreadRow): CommentThreadPage {
  const kept = (COMMENTS.threads ?? []).slice(0, -1);
  const last = kept.at(-1);
  return {
    ...COMMENTS,
    before: last === undefined ? null : `${last.last_activity_at},${last.comment.id}`,
    threads: [thread, ...kept],
  };
}

/** The reader's unread row of `thread` once `reply` landed in it, read through the reader's own
 *  last write there, in the shape of the server's row of the reader's post
 *  (`replies-unread.json`). */
function unreadRow(thread: CommentThreadRow, reply: Comment): MyReplyRow {
  const shape = (REPLIES.rows ?? []).find((row) => row.thread_id === POST.comment.id);
  if (shape === undefined) throw new Error("The reader's unread threads hold no row of the post.");
  return {
    ...shape,
    read_through: thread.last_activity_at,
    ref: shape.ref.replace(POST.comment.id, thread.comment.id),
    reply: {
      ...shape.reply,
      author: reply.author,
      created_at: reply.created_at,
      first_line: reply.body,
      id: reply.id,
    },
    subject: thread.comment.body,
    thread_id: thread.comment.id,
    unread: true,
    unread_count: 1,
  };
}

/** A comment thread's own read (`GET /api/v1/comments/{id}`), as the server answers it, and what
 *  its answer waits for, where a case holds it. */
interface ThreadRead {
  readonly body: unknown;
  readonly held?: Promise<void>;
}

/** What the server answers Threads' reads with, which a case moves as a write lands. */
interface Server {
  /** All's ask page. */
  asks: AskThreadPage;
  comments: CommentThreadPage;
  /** What the answer of All's first comment page waits for, where a case holds it. */
  commentsHeld: Promise<void> | undefined;
  /** The comments' second page, or a lost connection where it is null. */
  commentsNext: CommentThreadPage | null;
  messages: MessageThreadPage;
  /** What the answer of All's message page waits for, where a case holds it. */
  messagesHeld: Promise<void> | undefined;
  agents: MessageThreadPage;
  events: readonly DispatchEvent[];
  repliesHeld: Promise<void> | undefined;
  repliesFailed: boolean;
  replies: MyRepliesResponse;
  /** Each comment thread's own read by its head's id, which Waiting on me sends for a row whose
   *  thread no page holds. */
  threads: Map<string, ThreadRead>;
  /** How many times each of those reads was sent, by the head's id. */
  threadReads: Map<string, number>;
}

/** Answers every read Threads sends from `Server`, which starts as the captured answers moved by
 *  `start`, and every other read as Threads' own (`answerThreads`). */
function answerServer(start: Partial<Server>): Server {
  const server: Server = {
    agents: AGENTS_PAGE,
    asks: ASKS,
    comments: COMMENTS,
    commentsHeld: undefined,
    commentsNext: COMMENTS_NEXT,
    events: EVENTS,
    messages: MESSAGES,
    messagesHeld: undefined,
    replies: REPLIES,
    repliesHeld: undefined,
    repliesFailed: false,
    threads: new Map([[POST.comment.id, { body: commentReplyToBody }]]),
    threadReads: new Map(),
    ...start,
  };
  answerThreads();
  // Answered last, so each runs before Threads' own.
  answerRequests(
    http.get("/api/v1/issues/:key/comments", async ({ request }) => {
      if (new URL(request.url).searchParams.has("before")) {
        return server.commentsNext === null ? Response.error() : Response.json(server.commentsNext);
      }
      await server.commentsHeld;
      return Response.json(server.comments);
    }),
    http.get("/api/v1/issues/:key/messages", async ({ request }) => {
      if (new URL(request.url).searchParams.get("person") === "none") {
        return Response.json(server.agents);
      }
      await server.messagesHeld;
      return Response.json(server.messages);
    }),
    http.get("/api/v1/issues/:key/asks", () => Response.json(server.asks)),
    http.get("/api/v1/issues/:key/events", () => Response.json(server.events)),
    // The read mark's read, with `limit`, stays Threads' own.
    http.get("/api/v1/me/replies", async ({ request }) => {
      if (new URL(request.url).searchParams.has("limit")) return undefined;
      await server.repliesHeld;
      return server.repliesFailed
        ? new Response(null, { status: 503 })
        : Response.json(server.replies);
    }),
    http.get("/api/v1/comments/:id", async ({ params, request }) => {
      const id = String(params.id);
      const answer = server.threads.get(id);
      if (answer === undefined) return undefined;
      server.threadReads.set(id, (server.threadReads.get(id) ?? 0) + 1);
      await answer.held;
      return Response.json(threadWindow(answer.body as ThreadSource, request));
    })
  );
  return server;
}

/** Threads at 1440 px at `path`, every read answered from the server's state, which starts as
 *  `start` moves the captured answers. */
function drawAt(path: string, client?: QueryClient, start: Partial<Server> = {}) {
  const window = stubWindow(1440);
  const server = answerServer(start);
  const drawn = drawThreads(path, client === undefined ? {} : { client });
  return {
    ...drawn,
    server,
    done(): void {
      drawn.done();
      window.restore();
    },
  };
}

/** Hands `event` to the page as the event feed does (`useEventFeed`). */
function deliver(client: QueryClient, event: DispatchEvent): void {
  act(() => {
    prependEventToLog(client, event);
    refreshQueries(client, eventRefreshTargets(event, READER));
  });
}

const rows = () => [...document.querySelectorAll<HTMLElement>("[data-thread-row]")];
const rowIds = () => rows().map((row) => row.getAttribute("data-thread-row") ?? "");
const rowOf = (id: string) => rows().find((row) => row.getAttribute("data-thread-row") === id);
const markOf = (id: string) =>
  rowOf(id)?.querySelector("[data-thread-mark]")?.textContent ?? undefined;
const record = () => document.querySelector("[data-thread-record]");
const entry = (id: string) => document.querySelector(`[data-thread-entry="${id}"]`) ?? undefined;
/** A part of the switch, named by its word, and Waiting on me by its word and its count. */
const choice = (name: string) =>
  screen.getByRole("button", { name: new RegExp(`^${name}( \\d+)?$`) });
const nextPage = () => screen.getByRole("button", { name: THREADS_WORDS.pager.next });
const previousPage = () => screen.getByRole("button", { name: THREADS_WORDS.pager.previous });
/** Every row the choice holds, as the `Pager`'s count line says it: "Threads 1–20 of N". */
const counted = () =>
  Number(/ of (\d+)$/.exec(screen.getByText(/^Threads \d+–\d+ of \d+$/).textContent ?? "")?.[1]);
const foot = () => document.querySelector<HTMLElement>('[data-thread-box="foot"]') ?? document.body;

/** Shows All's second page by the `Pager`'s Next (content PG-2, PG-5), and answers its rows. */
async function pageAll(user: UserEvent): Promise<string[]> {
  await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
  const first = rowIds();
  await user.click(nextPage());
  await waitFor(() => expect(rowIds()[0], "the Pager showed no second page").not.toBe(first[0]));
  return rowIds();
}

/** Presses the link of the row of `id`, and answers the record it opens. */
async function pressRow(user: UserEvent, id: string): Promise<Element | null> {
  const row = rowOf(id);
  if (row === undefined) throw new Error(`The list draws no row of ${id}.`);
  await user.click(within(row).getByRole("link"));
  await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", id));
  return record();
}

/** The recording `watchRows` keeps until `stop` disconnects its observer. */
interface RowWatch {
  readonly seen: string[][];
  readonly stop: () => void;
}

/** Each list of rows the list draws from now on, read at each change of the page, so a case
 *  reads what the reader saw at every moment and not only where the page came to rest. */
function watchRows(): RowWatch {
  const seen: string[][] = [];
  const observer = new MutationObserver(() => seen.push(rowIds()));
  observer.observe(document.body, { characterData: true, childList: true, subtree: true });
  return {
    seen,
    stop: () => observer.disconnect(),
  };
}

/** That at every moment `seen` holds, every row of `paged` was drawn. */
function expectEachStayed(seen: readonly (readonly string[])[], paged: readonly string[]): void {
  expect(seen.length, "the page drew nothing as the write landed").toBeGreaterThan(0);
  for (const drawn of seen) {
    expect(
      paged.filter((id) => !drawn.includes(id)),
      "a row the reader paged to left the list while the pages were read again"
    ).toEqual([]);
  }
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

describe("live updates (R14)", () => {
  // The page shown stays as it is while a write lands, and the write moves its thread first on
  // the first page (plan v21's state table, "All on page 2"; content LS-1, PG-5).
  test("the reader's own reply from a record of All's second page keeps that page as it is, its row in its place with no mark, moves the row first on the first page, and is drawn in the open record", async () => {
    const drawn = drawAt(`${threadsAt()}?choice=all`);
    const user = userEvent.setup();
    const own = commentReply(TEXT, READER_ACTOR, OWN_REPLY, "My own reply.");
    const create = spyOn(api, "createComment").mockImplementation(async () => {
      // The server stores the reply. Its thread is the newest now, and the reader's own write
      // moves the reader's read mark of it past the reply, so it leaves the reader's unread
      // threads (migration `0095_user_threads`).
      drawn.server.comments = commentsWith(TEXT, own);
      drawn.server.replies = {
        ...REPLIES,
        rows: (REPLIES.rows ?? []).filter((row) => row.thread_id !== TEXT.comment.id),
      };
      return own as never;
    });
    let watch: RowWatch | undefined;
    try {
      const paged = await pageAll(user);
      expect(paged.indexOf(TEXT.comment.id), "the record is no row of All's second page").toBe(5);
      expect(markOf(TEXT.comment.id), "the record's row draws no mark before the write").toBe("2");
      const opened = await pressRow(user, TEXT.comment.id);
      watch = watchRows();
      await user.click(within(foot()).getByRole("textbox"));
      await user.paste("My own reply.");
      await user.click(within(foot()).getByRole("button", { name: CONTROL_LABELS.reply }));
      await waitFor(() => expect(entry(OWN_REPLY), "the open record draws no reply").toBeDefined());
      await waitFor(() =>
        expect(markOf(TEXT.comment.id), "the reader's own write is counted").toBeUndefined()
      );
      expect(create).toHaveBeenCalledTimes(1);
      expect(record(), "the record was drawn anew").toBe(opened);
      expect(drawn.address()).toBe(threadsAt(TEXT.comment.id));
      expect(rowIds(), "the second page moved as the write landed").toEqual(paged);
      expectEachStayed(watch.seen, paged);
      await user.click(previousPage());
      await waitFor(() =>
        expect(rowIds()[0], "the reader's reply did not move its row first").toBe(TEXT.comment.id)
      );
    } finally {
      watch?.stop();
      create.mockRestore();
      drawn.done();
    }
  });

  test("an agent's reply in a thread of All's second page draws its new mark in its place there, the second page stays as it is, and the row stands first on the first page", async () => {
    const drawn = drawAt(`${threadsAt()}?choice=all`);
    const user = userEvent.setup();
    const reply = commentReply(QUIET, PLANNER, AGENT_REPLY, "A reply while the list is open.");
    const event = commentEvent(reply, []);
    let watch: RowWatch | undefined;
    try {
      const paged = await pageAll(user);
      expect(paged.indexOf(QUIET.comment.id), "the thread is no row of All's second page").toBe(8);
      expect(markOf(QUIET.comment.id), "the thread's row draws a mark before the write").toBe(
        undefined
      );
      watch = watchRows();
      drawn.server.comments = commentsWith(QUIET, reply);
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() =>
        expect(markOf(QUIET.comment.id), "the row draws no mark of its new write").toBe("1")
      );
      expect(rowIds(), "the second page moved as the write landed").toEqual(paged);
      expectEachStayed(watch.seen, paged);
      await user.click(previousPage());
      await waitFor(() =>
        expect(rowIds()[0], "the thread of the new reply did not move first").toBe(QUIET.comment.id)
      );
    } finally {
      watch?.stop();
      drawn.done();
    }
  });

  test("a new thread that the reader has not read comes first with its mark, the last row drawn goes on to the next page, and the count holds one more", async () => {
    const drawn = drawAt(`${threadsAt()}?choice=all`);
    const root = {
      ...(ASKED?.message as MessageThreadRow["message"]),
      body: "A new thread from a person.",
      created_at: LATER,
      deliveries: [],
      id: NEW_THREAD,
    };
    const event = nextEvent(eventShape("message.created"), BOB, {
      body: root.body,
      id: root.id,
      target: root.target,
      thread_logins: [BOB.id],
    });
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      const before = rowIds();
      const countBefore = counted();
      drawn.server.messages = messagesWith({ last_activity_at: LATER, message: root, replies: [] });
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() =>
        expect(rowIds()[0], "the new thread did not come first").toBe(NEW_THREAD)
      );
      await waitFor(() => expect(markOf(NEW_THREAD), "the new thread draws no mark").toBe("1"));
      expect(rowIds(), "the rows below the new thread moved").toEqual([
        NEW_THREAD,
        ...before.slice(0, 19),
      ]);
      expect(counted(), "the count does not hold the new thread").toBe(countBefore + 1);
    } finally {
      drawn.done();
    }
  });

  test("a person's reply in a thread between agents takes it out of Agents and into All, and its open record stays open through the move, under All", async () => {
    const drawn = drawAt(`${threadsAt()}?choice=all`);
    const user = userEvent.setup();
    const lookups = [
      spyOn(api, "getAsk"),
      spyOn(api, "getComment"),
      spyOn(api, "getMessageThread"),
    ];
    const joined = Promise.withResolvers<void>();
    const reply: MessageThreadRow["message"] = {
      ...(AGENTS_ROW?.replies?.[0] as MessageThreadRow["message"]),
      author: BOB,
      body: "A person's word in the agents' thread.",
      created_at: LATER,
      id: PERSON_REPLY,
      in_reply_to: AGENTS,
    };
    const event = nextEvent(eventShape("message.answered"), BOB, {
      body: reply.body,
      id: reply.id,
      in_reply_to: AGENTS,
      reply_block: null,
      thread_logins: [BOB.id],
      thread_target: AGENTS_ROW?.message.target,
    });
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await user.click(choice(THREADS_WORDS.choices.agents));
      await waitFor(() => expect(rowIds(), "Agents draws no row of its thread").toEqual([AGENTS]));
      const opened = await pressRow(user, AGENTS);
      // The route the thread leaves answers first, and the one it joins is held.
      drawn.server.messagesHeld = joined.promise;
      drawn.server.agents = NO_THREAD;
      drawn.server.messages = messagesWith({
        ...(AGENTS_ROW as MessageThreadRow),
        last_activity_at: LATER,
        replies: [...(AGENTS_ROW?.replies ?? []), reply],
      });
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await screen.findByText(EMPTY_STATE_LINES.threads_agents);
      expect(record(), "the record went while the route it joins was read").toBe(opened);
      await act(async () => joined.resolve());
      await waitFor(() => expect(entry(PERSON_REPLY), "the record draws no reply").toBeDefined());
      expect(record(), "the record was drawn anew once All held it").toBe(opened);
      // The record stays open under All, which the address names (plan v21's state table,
      // "Agents, a thread open | a person replies"), and the switch marks All.
      await waitFor(() => expect(drawn.query(), "the address kept Agents").toBe("?choice=all"));
      expect(choice(THREADS_WORDS.choices.all)).toHaveAttribute("aria-pressed", "true");
      expect(record(), "the record went as the choice moved to All").toBe(opened);
      await user.click(choice(THREADS_WORDS.choices.all));
      await waitFor(() =>
        expect(rowIds()[0], "All draws the thread elsewhere than first").toBe(AGENTS)
      );
      expect(record(), "the record went as All was turned on").toBe(opened);
      expect(drawn.address()).toBe(threadsAt(AGENTS));
      for (const lookup of lookups) {
        expect(
          lookup,
          "the record was looked up while a page that holds it was out"
        ).not.toHaveBeenCalled();
      }
    } finally {
      joined.resolve();
      for (const lookup of lookups) lookup.mockRestore();
      drawn.done();
    }
  });

  test("a thread between agents whose message lookup failed on the cold load of its address stays open, with no failed-read line, while a person's reply moves it from Agents into All", async () => {
    // A failed read is asked again at once, so the message lookup stands failed past its retries
    // with no wait.
    const client = signedInAsReader(
      new QueryClient({
        defaultOptions: {
          queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
        },
      })
    );
    // R12's lookups of the address: the ask and the comment route answer their 404, and the
    // message route fails with its 404's body under the status 503 each time it is read.
    let messageReads = 0;
    answerRequests(
      http.get("/api/v1/asks/:id", () => Response.json(ask404Body, { status: 404 })),
      http.get("/api/v1/comments/:id", ({ params }) =>
        params.id === AGENTS ? Response.json(comment404Body, { status: 404 }) : undefined
      ),
      http.get("/api/v1/messages/:id", () => {
        messageReads += 1;
        return Response.json(message404Body, { status: 503 });
      })
    );
    const drawn = drawAt(threadsAt(AGENTS), client);
    const user = userEvent.setup();
    const main = () => document.querySelector<HTMLElement>("[data-thread-main]");
    const joined = Promise.withResolvers<void>();
    const reply: MessageThreadRow["message"] = {
      ...(AGENTS_ROW?.replies?.[0] as MessageThreadRow["message"]),
      author: BOB,
      body: "A person's word in the agents' thread.",
      created_at: LATER,
      id: PERSON_REPLY,
      in_reply_to: AGENTS,
    };
    const event = nextEvent(eventShape("message.answered"), BOB, {
      body: reply.body,
      id: reply.id,
      in_reply_to: AGENTS,
      reply_block: null,
      thread_logins: [BOB.id],
      thread_target: AGENTS_ROW?.message.target,
    });
    // The text of the main column at each moment of the move it drew the failed-read line, or
    // another record than the one open.
    const slips: string[] = [];
    let watch: MutationObserver | undefined;
    try {
      await waitFor(() =>
        expect(main(), "the main column draws no failed read of the lookup").toHaveTextContent(
          ANSWER_LINES.threads_record_unreadable
        )
      );
      expect(messageReads, "the message lookup was not read past its retries").toBe(3);
      await user.click(choice(THREADS_WORDS.choices.agents));
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", AGENTS));
      const opened = record();
      watch = new MutationObserver(() => {
        const text = main()?.textContent ?? "";
        if (record() !== opened || text.includes(ANSWER_LINES.threads_record_unreadable)) {
          slips.push(text);
        }
      });
      watch.observe(document.body, { characterData: true, childList: true, subtree: true });
      // The route the thread leaves answers first, and the one it joins is held.
      drawn.server.messagesHeld = joined.promise;
      drawn.server.agents = NO_THREAD;
      drawn.server.messages = messagesWith({
        ...(AGENTS_ROW as MessageThreadRow),
        last_activity_at: LATER,
        replies: [...(AGENTS_ROW?.replies ?? []), reply],
      });
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await screen.findByText(EMPTY_STATE_LINES.threads_agents);
      expect(record(), "the record went while the route it joins was read").toBe(opened);
      expect(
        main(),
        "the failed read was drawn while the route it joins was read"
      ).not.toHaveTextContent(ANSWER_LINES.threads_record_unreadable);
      await act(async () => joined.resolve());
      await waitFor(() => expect(entry(PERSON_REPLY), "the record draws no reply").toBeDefined());
      expect(record(), "the record was drawn anew once All held it").toBe(opened);
      expect(slips, "the main column drew the failed read or no record for a moment").toEqual([]);
      expect(messageReads, "the failed lookup was read again while a page held the record").toBe(3);
    } finally {
      watch?.disconnect();
      joined.resolve();
      drawn.done();
    }
  });

  test("an agent's reply in the open record is drawn in it, the record stays open, and its row stands first", async () => {
    const drawn = drawAt(`${threadsAt()}?choice=all`);
    const user = userEvent.setup();
    const reply = commentReply(FILLER, PLANNER, AGENT_REPLY, "A reply in the open record.");
    const event = commentEvent(reply, [READER]);
    let watch: RowWatch | undefined;
    try {
      const paged = await pageAll(user);
      expect(paged.indexOf(FILLER.comment.id), "the record is no row of All's second page").toBe(0);
      const opened = await pressRow(user, FILLER.comment.id);
      watch = watchRows();
      drawn.server.comments = commentsWith(FILLER, reply);
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() => expect(entry(AGENT_REPLY), "the record draws no reply").toBeDefined());
      expect(record(), "the record was drawn anew").toBe(opened);
      expect(drawn.address()).toBe(threadsAt(FILLER.comment.id));
      expectEachStayed(watch.seen, paged);
      await user.click(previousPage());
      await waitFor(() =>
        expect(rowIds()[0], "the record's row did not move first").toBe(FILLER.comment.id)
      );
      expect(record(), "the record went as the first page was shown").toBe(opened);
    } finally {
      watch?.stop();
      drawn.done();
    }
  });

  test("a write in a thread no page holds keeps Waiting on me's rows drawn until that thread's own read answers, then draws the page whole with it", async () => {
    const drawn = drawAt(`${threadsAt()}?choice=all`);
    const user = userEvent.setup();
    const reply = commentReply(OLDEST, PLANNER, AGENT_REPLY, "A reply past All's first pages.");
    const event = commentEvent(reply, [READER]);
    const joined = {
      ...OLDEST,
      last_activity_at: LATER,
      replies: [...(OLDEST.replies ?? []), reply],
    };
    const threadRead = Promise.withResolvers<void>();
    const commentsRead = Promise.withResolvers<void>();
    let watch: RowWatch | undefined;
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await user.click(choice(THREADS_WORDS.choices.waiting));
      await waitFor(() =>
        expect(rowIds(), "Waiting on me draws no row of the post no page holds").toContain(
          POST.comment.id
        )
      );
      const before = rowIds();
      expect(before, "Waiting on me draws the thread before its write").not.toContain(
        OLDEST.comment.id
      );
      watch = watchRows();
      // The server stores the reply: the thread is the newest of the reader's unread threads and
      // of All's first comment page. That page's answer and the thread's own read are held, so
      // no page holds the thread while its read is out.
      drawn.server.commentsHeld = commentsRead.promise;
      drawn.server.comments = commentsFirst(joined);
      drawn.server.threads.set(OLDEST.comment.id, {
        body: { comment: joined.comment, replies: joined.replies },
        held: threadRead.promise,
      });
      drawn.server.replies = {
        ...REPLIES,
        rows: [unreadRow(OLDEST, reply), ...(REPLIES.rows ?? [])],
        total: REPLIES.total + 1,
      };
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() =>
        expect(
          drawn.server.threadReads.get(OLDEST.comment.id),
          "Waiting on me sent no read of the thread its new row names"
        ).toBe(1)
      );
      expect(rowIds(), "Waiting on me drew other rows while the thread's read was out").toEqual(
        before
      );
      await act(async () => threadRead.resolve());
      await waitFor(() =>
        expect(rowIds()[0], "the thread's row is not first once its read answered").toBe(
          OLDEST.comment.id
        )
      );
      expect(rowIds(), "the page was not drawn whole with the new row").toEqual([
        OLDEST.comment.id,
        ...before,
      ]);
      expectEachStayed(watch.seen, before);
      await act(async () => commentsRead.resolve());
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(rowIds(), "the rows moved once All's page held the thread").toEqual([
        OLDEST.comment.id,
        ...before,
      ]);
    } finally {
      watch?.stop();
      threadRead.resolve();
      commentsRead.resolve();
      drawn.done();
    }
  });

  test("a refresh that fails on its second page keeps every row drawn and draws the failed-read line, whose Retry reads the pages again", async () => {
    // A failed read is asked again at once, so the line is drawn with no wait.
    const client = signedInAsReader(
      new QueryClient({
        defaultOptions: {
          queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
        },
      })
    );
    const drawn = drawAt(`${threadsAt()}?choice=all`, client);
    const user = userEvent.setup();
    const reply = commentReply(QUIET, PLANNER, AGENT_REPLY, "A reply while the list is open.");
    const event = commentEvent(reply, []);
    let watch: RowWatch | undefined;
    try {
      const paged = await pageAll(user);
      watch = watchRows();
      drawn.server.comments = commentsWith(QUIET, reply);
      drawn.server.commentsNext = null;
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      expect(rowIds(), "the rows drawn moved with the pages' read failed").toEqual(paged);
      expectEachStayed(watch.seen, paged);
      drawn.server.commentsNext = COMMENTS_NEXT;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull());
      expect(rowIds(), "the second page moved once the pages were read again").toEqual(paged);
      await user.click(previousPage());
      await waitFor(() =>
        expect(rowIds()[0], "Retry did not read the pages again").toBe(QUIET.comment.id)
      );
    } finally {
      watch?.stop();
      drawn.done();
    }
  });
});

describe("Waiting on me's order (R6)", () => {
  test("an ask its agent resolved after the newest reply in the reader's remark is drawn below the remark, where the route lists it by its own newest reply", async () => {
    // The open ask that waits on the reader, once its planner resolved it after the newest reply
    // in the reader's remark: its resolution is the newest write of either thread, while its own
    // newest reply, the planner's, is older than the remark's, so the route lists it below.
    const remark = commentThread("73914aae");
    const open = (ASKS.threads ?? []).find((row) => row.id.startsWith("4b7efdcf"));
    const [readerReply, plannerReply] = open?.thread?.replies ?? [];
    const shape = (REPLIES.rows ?? []).find((row) => row.thread_id === remark.comment.id);
    if (
      open === undefined ||
      readerReply === undefined ||
      plannerReply === undefined ||
      shape === undefined
    ) {
      throw new Error("The fixtures hold no open ask with two replies, or no row of the remark.");
    }
    const resolved: AskThreadRow = {
      ...open,
      last_activity_at: LATER,
      resolution: { actor: PLANNER, at: LATER, kind: "resolved", reason: "Settled in the remark." },
      state: "resolved",
    };
    // The ask's row in the shape of the remark's: read through the reader's reply, with the
    // planner's reply after it.
    const askRow: MyReplyRow = {
      ...shape,
      kind: "ask",
      read_through: readerReply.created_at,
      ref: shape.ref.replace(`comments/${remark.comment.id}`, `asks/${open.id}`),
      reply: {
        ...shape.reply,
        author: plannerReply.author,
        created_at: plannerReply.created_at,
        first_line: plannerReply.body,
        id: plannerReply.id,
      },
      root_author: open.author,
      subject: open.question,
      thread_id: open.id,
      unread_count: 1,
    };
    // `me/replies` lists the newest reply first (`myRepliesPageCut`).
    const unread = [...(REPLIES.rows ?? []), askRow].sort((one, two) =>
      compareTimestamps(two.reply.created_at, one.reply.created_at)
    );
    const drawn = drawAt(`${threadsAt()}?choice=all`, undefined, {
      asks: { ...ASKS, threads: [resolved, ...(ASKS.threads ?? []).filter((ask) => ask !== open)] },
      replies: { ...REPLIES, rows: unread, total: REPLIES.total + 1 },
    });
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await user.click(choice(THREADS_WORDS.choices.waiting));
      await waitFor(() =>
        expect(rowIds(), "Waiting on me draws no row of the resolved ask").toContain(open.id)
      );
      expect(
        rowIds().filter((id) => id === remark.comment.id || id === open.id),
        "Waiting on me draws the resolved ask above the reader's remark"
      ).toEqual([remark.comment.id, open.id]);
    } finally {
      drawn.done();
    }
  });
});

test("Waiting on me hydrates only its current unheld rows with bounded reads and complete authors", async () => {
  const ask = ASKS.threads?.[0];
  const message = ASKED?.message;
  if (ask === undefined || message === undefined) throw new Error("Missing thread fixtures.");
  const comments = Array.from({ length: 21 }, (_, at) => ({
    ...TEXT.comment,
    author: PLANNER,
    id: `69350000-0000-4000-8000-${String(at).padStart(12, "0")}`,
  }));
  const identities = [
    { id: TEXT.comment.id, kind: "comment" },
    { id: ask.id, kind: "ask" },
    { id: message.id, kind: "message" },
    ...comments.map((comment) => ({ id: comment.id, kind: "comment" as const })),
  ] as const;
  const unread = identities.map(({ id, kind }) => ({
    ...unreadRow(TEXT, commentReply(TEXT, PLANNER, AGENT_REPLY, "Unread")),
    kind,
    read_through: "2026-11-26T11:59:59.000000Z",
    root_author: PLANNER,
    thread_id: id,
  }));
  const firstPages = Promise.withResolvers<void>();
  const secondPage = Promise.withResolvers<void>();
  const calls: { id: string; limit: string | null; before: string | null }[] = [];
  let failed = true;
  let incomplete: "authors" | "thread_writers" | undefined;
  const bodies = new Map<string, unknown>();
  for (const { id, kind } of identities.slice(1)) {
    const replies = Array.from({ length: 217 }, (_, at) => ({
      ...(kind === "message" ? message : TEXT.comment),
      ...commentReply(
        TEXT,
        at === 0 ? READER_ACTOR : at === 1 ? BOB : PLANNER,
        `69351000-0000-4000-${id.slice(0, 4)}-${String(at).padStart(12, "0")}`,
        `Reply ${at}`
      ),
      ask_id: kind === "ask" ? id : null,
      in_reply_to: id,
      reply_to: id,
    }));
    bodies.set(id, {
      ...(kind === "ask"
        ? { ask: { ...ask, author: PLANNER }, replies }
        : kind === "message"
          ? { message: { ...message, author: PLANNER }, replies }
          : { comment: comments.find((comment) => comment.id === id), replies }),
      authors: [PLANNER, READER_ACTOR, BOB],
      thread_writers: [READER_ACTOR, BOB],
      replies_before: `${LATER},${replies.at(-5)?.id}`,
      replies_remaining: 212,
    });
  }
  const client = signedInAsReader(
    new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  );
  const drawn = drawAt(`${threadsAt()}?choice=waiting`, client, {
    asks: { ...ASKS, before: null, remaining: 0, threads: [] },
    comments: { ...COMMENTS, before: null, remaining: 0, threads: [TEXT] },
    commentsHeld: firstPages.promise,
    messages: { ...MESSAGES, before: null, remaining: 0, threads: [] },
    replies: { ...REPLIES, rows: unread, total: unread.length },
  });
  const answer = async (request: Request, id: string) => {
    if (!bodies.has(id)) return undefined;
    const query = new URL(request.url).searchParams;
    calls.push({ before: query.get("replies_before"), id, limit: query.get("replies_limit") });
    if (identities.slice(20).some((row) => row.id === id)) {
      await secondPage.promise;
      if (failed && id === identities[20]?.id) return new Response(null, { status: 503 });
    }
    const body = bodies.get(id) as Record<string, unknown>;
    const replies = body.replies as readonly unknown[];
    const limit = Number(query.get("replies_limit") ?? replies.length);
    return Response.json({
      ...body,
      ...(incomplete === undefined ? {} : { [incomplete]: undefined }),
      replies: replies.slice(-limit),
      replies_remaining: Math.max(0, replies.length - limit),
    });
  };
  answerRequests(
    // The failing control restores Dashboard's unwindowed message transport. Answer it too,
    // so that control fails the five-reply bound rather than an unhandled-request guard.
    http.get("/api/v1/issues/:key/messages/:id", ({ request, params }) =>
      answer(request, String(params.id))
    ),
    http.get("/api/v1/asks/:id", ({ request, params }) => answer(request, String(params.id))),
    http.get("/api/v1/comments/:id", ({ request, params }) => answer(request, String(params.id))),
    http.get("/api/v1/messages/:id", ({ request, params }) => answer(request, String(params.id)))
  );
  const user = userEvent.setup();
  try {
    await waitFor(() => expect(choice(THREADS_WORDS.choices.waiting)).toHaveTextContent("24"));
    expect(calls).toEqual([]);
    await act(async () => firstPages.resolve());
    await waitFor(() => expect(rowIds()).toEqual(identities.slice(0, 20).map((row) => row.id)));
    expect(choice(THREADS_WORDS.choices.waiting)).toHaveAttribute("aria-pressed", "true");
    expect(calls).toHaveLength(19);
    expect(new Set(calls.map((call) => call.id)).size).toBe(19);
    expect(calls.every((call) => call.limit === "5" && call.before === null)).toBe(true);
    expect(calls.some((call) => call.id === TEXT.comment.id)).toBe(false);
    const bounded = drawn.client.getQueryData([
      "issue-message",
      "PDFD720CB-1",
      "thread",
      message.id,
      "replies",
      5,
    ]);
    const projected = threadRecords(bounded as ThreadSource)[0];
    expect(projected?.authors.map((author) => author.id)).toEqual([
      PLANNER.id,
      READER_ACTOR.id,
      BOB.id,
    ]);
    expect(
      (bounded as { readonly thread_writers?: readonly Actor[] } | undefined)?.thread_writers?.map(
        (author) => author.id
      )
    ).toEqual([READER_ACTOR.id, BOB.id]);
    // The reader appears only in omitted replies. Personal read-through marks still apply.
    expect(markOf(message.id)).toBe("5+");
    await user.click(screen.getByRole("button", { name: /^Filter/ }));
    await user.click(
      screen.getByRole("button", { name: new RegExp(`^${THREADS_WORDS.fields.with}$`) })
    );
    await screen.findByRole("option", { name: BOB.id });
    await user.keyboard("{Escape}");
    await user.keyboard("{Escape}");
    // The existing event prefixes refresh each selected identity once, without changing keys.
    const comment = comments[0];
    if (comment === undefined) throw new Error("Missing unheld comment.");
    const refreshes = [
      { event: nextEvent(eventShape("ask.answered"), PLANNER, { id: ask.id }), id: ask.id },
      {
        event: commentEvent(
          { ...commentReply(TEXT, PLANNER, AGENT_REPLY, "Refreshed"), reply_to: comment.id },
          [READER]
        ),
        id: comment.id,
      },
      {
        event: nextEvent(eventShape("message.answered"), PLANNER, {
          id: AGENT_REPLY,
          in_reply_to: message.id,
          thread_logins: [READER],
        }),
        id: message.id,
      },
    ];
    for (const { event, id } of refreshes) {
      const before = calls.length;
      deliver(drawn.client, event);
      await waitFor(() => expect(calls.length).toBe(before + 1));
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      expect(calls.slice(before).map((call) => call.id)).toEqual([id]);
    }
    const firstReadCount = calls.length;
    const first = rowIds();
    await user.click(nextPage());
    await waitFor(() => expect(calls).toHaveLength(firstReadCount + 4));
    expect(rowIds()).toEqual(first);
    await act(async () => secondPage.resolve());
    await screen.findByText(ANSWER_LINES.threads_record_unreadable);
    expect(rowIds()).toEqual(first);
    failed = false;
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
    await waitFor(() => expect(rowIds()).toEqual(identities.slice(20).map((row) => row.id)));
    expect(calls.filter((call) => call.id === identities[20]?.id)).toHaveLength(2);
    // A refresh failure must be visible even when the bounded answer remains cached.
    failed = true;
    const changed = commentReply(TEXT, PLANNER, AGENT_REPLY, "Refresh the selected identity.");
    deliver(
      drawn.client,
      commentEvent({ ...changed, reply_to: identities[20]?.id ?? "" }, [READER])
    );
    await screen.findByText(ANSWER_LINES.threads_record_unreadable);
    expect(calls.filter((call) => call.id === identities[20]?.id)).toHaveLength(3);
    expect(rowIds()).toEqual(identities.slice(20).map((row) => row.id));
    failed = false;
    for (const member of ["authors", "thread_writers"] as const) {
      incomplete = member;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await screen.findByText(ANSWER_LINES.threads_older_build);
      expect(rowIds()).toEqual(identities.slice(20).map((row) => row.id));
      incomplete = undefined;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(screen.queryByText(ANSWER_LINES.threads_older_build)).toBeNull());
      if (member === "authors") {
        failed = true;
        deliver(
          drawn.client,
          commentEvent({ ...changed, reply_to: identities[20]?.id ?? "" }, [READER])
        );
        await screen.findByText(ANSWER_LINES.threads_record_unreadable);
        failed = false;
      }
    }
    expect(calls.every((call) => call.limit === "5" && call.before === null)).toBe(true);
  } finally {
    firstPages.resolve();
    secondPage.resolve();
    drawn.done();
  }
});

test("Waiting on me is chosen once after the unread count settles, unless the address names a choice", async () => {
  const user = userEvent.setup();
  for (const [at, explicit] of (
    [undefined, undefined, "all", "mine", "agents", "waiting"] as const
  ).entries()) {
    const unread = Promise.withResolvers<void>();
    const client = signedInAsReader(
      new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    );
    const drawn = drawAt(
      `${threadsAt()}${explicit === undefined ? "" : `?choice=${explicit}`}`,
      client,
      { repliesFailed: at === 1, repliesHeld: unread.promise }
    );
    try {
      await waitFor(() => expect(client.isFetching()).toBeGreaterThan(0));
      expect(choice(THREADS_WORDS.choices[explicit ?? "all"])).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      await act(async () => unread.resolve());
      if (drawn.server.repliesFailed) {
        await screen.findByText(ANSWER_LINES.threads_replies_unreadable);
        expect(choice(THREADS_WORDS.choices.all)).toHaveAttribute("aria-pressed", "true");
        drawn.server.repliesFailed = false;
        await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      }
      await waitFor(() =>
        expect(choice(THREADS_WORDS.choices[explicit ?? "waiting"])).toHaveAttribute(
          "aria-pressed",
          "true"
        )
      );
      drawn.server.replies = { ...REPLIES, rows: [], total: 0 };
      deliver(
        drawn.client,
        commentEvent(commentReply(TEXT, PLANNER, AGENT_REPLY, "Depleted"), [READER])
      );
      await waitFor(() =>
        expect(choice(THREADS_WORDS.choices.waiting)).toHaveTextContent(/^Waiting on me$/)
      );
      expect(choice(THREADS_WORDS.choices[explicit ?? "waiting"])).toHaveAttribute(
        "aria-pressed",
        "true"
      );
    } finally {
      unread.resolve();
      drawn.done();
    }
  }
  // An empty answer, including one holding daemon roots alone, chooses All.
  for (const daemonOnly of [false, true]) {
    const drawn = drawAt(threadsAt(), undefined, {
      replies: {
        ...REPLIES,
        rows: daemonOnly
          ? [
              {
                ...(REPLIES.rows?.[0] as MyReplyRow),
                root_author: { kind: "session", id: "legion-daemon:PDFD720CB" },
              },
            ]
          : [],
        total: daemonOnly ? 1 : 0,
      },
    });
    try {
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      expect(choice(THREADS_WORDS.choices.all)).toHaveAttribute("aria-pressed", "true");
    } finally {
      drawn.done();
    }
  }
  const unread = Promise.withResolvers<void>();
  const drawn = drawAt(threadsAt(), undefined, { repliesHeld: unread.promise });
  try {
    await user.click(choice(THREADS_WORDS.choices.agents));
    await act(async () => unread.resolve());
    await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
    expect(choice(THREADS_WORDS.choices.agents)).toHaveAttribute("aria-pressed", "true");
  } finally {
    unread.resolve();
    drawn.done();
  }
});
