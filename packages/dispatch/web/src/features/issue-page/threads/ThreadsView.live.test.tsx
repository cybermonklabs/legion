import { beforeAll, describe, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import {
  failTransport,
  received,
  serve,
  serveError,
  serveRouterRefusal,
} from "../../../__tests__/fake-server";
import { prependEventToLog } from "../../../api/event-feed";
import { eventRefreshTargets } from "../../../api/event-refresh";
import type { Result } from "../../../api/paths";
import { refreshQueries } from "../../../api/query-refresh";
import type {
  Actor,
  AskThreadPage,
  AskThreadWithThread,
  CommentThreadPage,
  CommentThreadV2,
  DispatchEvent,
  EventsPage,
  MessageThreadItemV2,
  MessageThreadPage,
  MyReplyRow,
  MyThreadsV2,
} from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DASHBOARD_WORDS,
  EMPTY_STATE_LINES,
  THREADS_WORDS,
} from "../page-words";
import ask404Body from "./fixtures/ask-404.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import comment404Body from "./fixtures/comment-404.json";
import commentReplyToBody from "./fixtures/comment-reply-to.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import eventsBody from "./fixtures/events.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { KEY } from "./thread-fixtures";
import {
  agentsRead,
  answerThreads,
  drawThreads,
  lookupsSent,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

/**
 * Live Threads (dispatch://INFRA-5704/spec#b-r-live, R14) over the server's answers captured
 * (`fixtures/README.md`), with a query client: a write that lands while Threads is open is drawn
 * with no reload, in the list and in the open record, and the rows the reader paged to stay
 * drawn.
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
/** The issue's events as `GET /api/v2/issues/{key}/events` answers them, a page, newest first. */
const EVENTS_PAGE = eventsBody as unknown as EventsPage;
const EVENTS = EVENTS_PAGE.items ?? [];
const REPLIES = repliesUnreadBody as unknown as MyThreadsV2;

/** The comment thread of All's first comment page whose root's id begins with `prefix`, as the
 *  fixtures' README and `thread-merge.test.ts` name them. */
function commentThread(prefix: string): CommentThreadV2 {
  const found = (COMMENTS.items ?? []).find((row) => row.id.startsWith(prefix));
  if (found === undefined) throw new Error(`No comment page of the fixtures holds ${prefix}.`);
  return found;
}

/** The reader's comment on the spec's text, with the planner's and the reviewer's replies: a row
 *  of All's second page, and a thread of the reader's unread set, whose row counts 2. */
const TEXT = commentThread("5d7c54dd");
/** The reader's filler comment 25, the first row of All's second page. */
const FILLER = commentThread("6afcd73a");
/** A comment of agents alone on the spec's words, which the reader did not write in, on All's
 *  second page with no mark. */
const QUIET = commentThread("3e0f8e76");
/** The comments' second page, which no page of All holds until the reader pages to it: the
 *  reader's filler comment 1, with the reader's deleted reply, and the reader's post with the
 *  planner's reply that quotes it, a thread of the reader's unread set. */
const [OLDEST, POST] = (COMMENTS_NEXT.items ?? []) as [CommentThreadV2, CommentThreadV2];
/** A person's message to the reviewer's role, in whose shape a new thread is written. */
const ASKED = (MESSAGES.items ?? []).find((row) => row.id.startsWith("4c352d51"));
/** The thread between agents, Agents' one row, which no page of All holds. */
const AGENTS_ROW = AGENTS_PAGE.items?.[0];
const AGENTS = AGENTS_ROW?.id ?? "";

/** The writers of the writes the cases land: the reader, the planner's session and a person. */
const READER_ACTOR = TEXT.author;
const PLANNER = TEXT.replies?.[0]?.author as Actor;
const BOB = ASKED?.author as Actor;

/** The time each case's write lands, past every time the fixtures hold. */
const LATER = "2026-12-01T03:00:00.000000Z";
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

type Comment = NonNullable<CommentThreadV2["replies"]>[number];
/** A reply of a message thread, as a page of the message-threads route holds it. */
type MessageReply = NonNullable<MessageThreadItemV2["replies"]>[number];

/** A reply of `author` to the head of `thread`, as the server stores it. */
function commentReply(thread: CommentThreadV2, author: Actor, id: string, body: string): Comment {
  const { last_activity_at: _activity, replies: _replies, with_person: _person, ...head } = thread;
  return {
    ...head,
    anchor: null,
    answers: thread.id,
    author,
    body,
    created_at: LATER,
    deliveries: [],
    id,
    mentions: [],
    reply_block: null,
    reply_to: thread.id,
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
 *  and its new last activity. Each case's thread stands on this page ahead of the write and after
 *  it, so the `before` that reads the page below it is the same. */
function commentsWith(thread: CommentThreadV2, reply: Comment): CommentThreadPage {
  const others = (COMMENTS.items ?? []).filter((row) => row.id !== thread.id);
  return {
    ...COMMENTS,
    items: [
      { ...thread, last_activity_at: LATER, replies: [...(thread.replies ?? []), reply] },
      ...others,
    ],
  };
}

/** All's message page with `thread` first, as the server answers it once `thread` is the
 *  newest. */
function messagesWith(thread: MessageThreadItemV2): MessageThreadPage {
  const others = (MESSAGES.items ?? []).filter((row) => row.id !== thread.id);
  return { ...MESSAGES, items: [thread, ...others] };
}

/** All's first comment page once `thread`, which stood on the second page, is the newest: that
 *  thread first, then the first page's threads but its last, which moves to the second page. Its
 *  `total` stays, and the view reads the next page from the position of the page's last thread
 *  (`positionBelow`). */
function commentsFirst(thread: CommentThreadV2): CommentThreadPage {
  const kept = (COMMENTS.items ?? []).slice(0, -1);
  return {
    ...COMMENTS,
    items: [thread, ...kept],
  };
}

/** The reader's unread row of `thread` once `reply` landed in it, read through the reader's own
 *  last write there, in the shape of the server's row of the reader's post
 *  (`replies-unread.json`). */
function unreadRow(thread: CommentThreadV2, reply: Comment): MyReplyRow {
  const shape = (REPLIES.items ?? []).find((row) => row.thread_id === POST.id);
  if (shape === undefined) throw new Error("The reader's unread threads hold no row of the post.");
  return {
    ...shape,
    read_through: thread.last_activity_at,
    ref: shape.ref.replace(POST.id, thread.id),
    reply: {
      ...shape.reply,
      author: reply.author,
      created_at: reply.created_at,
      first_line: reply.body,
      id: reply.id,
    },
    subject: thread.body,
    thread_id: thread.id,
    unread: true,
    unread_count: 1,
  };
}

/** A comment thread's own read (`GET /api/v2/comments/{id}`), as the server answers it, and what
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
  messages: MessageThreadPage;
  /** What the answer of All's message page waits for, where a case holds it. */
  messagesHeld: Promise<void> | undefined;
  agents: MessageThreadPage;
  events: readonly DispatchEvent[];
  replies: MyThreadsV2;
  /** Each comment thread's own read by its head's id, which Waiting on me sends for a row whose
   *  thread no page holds. */
  threads: Map<string, ThreadRead>;
}

/** Answers every read Threads sends from `Server`, which starts as the captured answers moved by
 *  `start`, and every other read as Threads' own (`answerThreads`): the comments' second page,
 *  the read mark's read of the unread threads (with `limit`), and every comment no thread of
 *  `threads` heads. */
function answerServer(start: Partial<Server>): Server {
  const server: Server = {
    agents: AGENTS_PAGE,
    asks: ASKS,
    comments: COMMENTS,
    commentsHeld: undefined,
    events: EVENTS,
    messages: MESSAGES,
    messagesHeld: undefined,
    replies: REPLIES,
    threads: new Map([[POST.id, { body: commentReplyToBody }]]),
    ...start,
  };
  answerThreads();
  // Served last, so each answers the requests it takes in place of Threads' own.
  serve(
    "get",
    "/api/v2/issues/{key}/comment-threads",
    async () => {
      await server.commentsHeld;
      return server.comments;
    },
    { when: ({ query }) => query.before === undefined }
  );
  serve("get", "/api/v2/issues/{key}/message-threads", async (request) => {
    if (agentsRead(request)) return server.agents;
    await server.messagesHeld;
    return server.messages;
  });
  serve("get", "/api/v2/issues/{key}/ask-threads", () => server.asks);
  serve(
    "get",
    "/api/v2/issues/{key}/events",
    () =>
      ({ ...EVENTS_PAGE, items: server.events }) as unknown as Result<
        "/api/v2/issues/{key}/events",
        "get"
      >
  );
  serve("get", "/api/v2/me/threads", () => server.replies, {
    when: ({ query }) => query.limit === undefined,
  });
  serve(
    "get",
    "/api/v2/comments/{id}",
    async ({ params }) => {
      const answer = server.threads.get(params.id);
      await answer?.held;
      return answer?.body as Result<"/api/v2/comments/{id}", "get">;
    },
    { when: ({ params }) => server.threads.has(params.id) }
  );
  return server;
}

/** The reads of `id`'s own comment thread (`GET /api/v2/comments/{id}`) the fake server
 *  received. */
function threadReads(id: string): number {
  return received({ method: "get", route: "/api/v2/comments/{id}" }).filter(
    ({ params }) => params.id === id
  ).length;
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
const choice = (name: string) => screen.getByRole("button", { name });
const showNext = () =>
  screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_twenty}`) });
/** The number the control under the rows says is left. */
const left = () => Number(/· (\d+) /.exec(showNext().textContent ?? "")?.[1]);
const foot = () => document.querySelector<HTMLElement>('[data-thread-box="foot"]') ?? document.body;

/** Draws All's first 40 rows, its second page shown with the control under the rows, and answers
 *  them. */
async function pageAll(user: UserEvent): Promise<string[]> {
  await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
  await user.click(showNext());
  await waitFor(() => expect(rows().length, "the control drew no next rows").toBe(40));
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
  test("the reader's own reply from a record of All's second page moves its row first with no mark, keeps the second page's rows, and is drawn in the open record", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    const own = commentReply(TEXT, READER_ACTOR, OWN_REPLY, "My own reply.");
    serve("post", "/api/v2/issues/{key}/comments", () => {
      // The server stores the reply. Its thread is the newest now, and the reader's own write
      // moves the reader's read mark of it past the reply, so it leaves the reader's unread
      // threads (migration `0095_user_threads`), and their total counts one thread fewer.
      drawn.server.comments = commentsWith(TEXT, own);
      const unread = (REPLIES.items ?? []).filter((row) => row.thread_id !== TEXT.id);
      drawn.server.replies = {
        ...REPLIES,
        items: unread,
        total: (REPLIES.total ?? 0) - ((REPLIES.items ?? []).length - unread.length),
      };
      return own as Result<"/api/v2/issues/{key}/comments", "post">;
    });
    let watch: RowWatch | undefined;
    try {
      const paged = await pageAll(user);
      expect(paged.indexOf(TEXT.id), "the record is no row of All's second page").toBe(25);
      expect(markOf(TEXT.id), "the record's row draws no mark before the write").toBe("2");
      const opened = await pressRow(user, TEXT.id);
      watch = watchRows();
      await user.click(within(foot()).getByRole("textbox"));
      await user.paste("My own reply.");
      await user.click(within(foot()).getByRole("button", { name: CONTROL_LABELS.send }));
      await waitFor(() =>
        expect(rowIds()[0], "the reader's reply did not move its row first").toBe(TEXT.id)
      );
      await waitFor(() => expect(entry(OWN_REPLY), "the open record draws no reply").toBeDefined());
      await waitFor(() =>
        expect(markOf(TEXT.id), "the reader's own write is counted").toBeUndefined()
      );
      expect(
        received({ method: "post", route: "/api/v2/issues/{key}/comments" }).map(
          ({ body, params }) => ({ body, key: params.key })
        ),
        "the reply was not sent once, to its thread, with the reader's words"
      ).toEqual([
        {
          body: expect.objectContaining({ body: "My own reply.", reply_to: TEXT.id }),
          key: KEY,
        },
      ]);
      expect(record(), "the record was drawn anew").toBe(opened);
      expect(drawn.address()).toBe(threadsAt(TEXT.id));
      expect(new Set(rowIds()), "the list draws other rows than it was paged to").toEqual(
        new Set(paged)
      );
      expectEachStayed(watch.seen, paged);
    } finally {
      watch?.stop();
      drawn.done();
    }
  });

  test("an agent's reply in a thread of All's second page moves its row first with its new mark, and the second page's rows stay drawn", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    const reply = commentReply(QUIET, PLANNER, AGENT_REPLY, "A reply while the list is open.");
    const event = commentEvent(reply, []);
    let watch: RowWatch | undefined;
    try {
      const paged = await pageAll(user);
      expect(paged.indexOf(QUIET.id), "the thread is no row of All's second page").toBe(28);
      expect(markOf(QUIET.id), "the thread's row draws a mark before the write").toBe(undefined);
      watch = watchRows();
      drawn.server.comments = commentsWith(QUIET, reply);
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() =>
        expect(rowIds()[0], "the thread of the new reply did not move first").toBe(QUIET.id)
      );
      await waitFor(() =>
        expect(markOf(QUIET.id), "the moved row draws no mark of its new write").toBe("1")
      );
      expect(new Set(rowIds()), "the list draws other rows than it was paged to").toEqual(
        new Set(paged)
      );
      expectEachStayed(watch.seen, paged);
    } finally {
      watch?.stop();
      drawn.done();
    }
  });

  test("a new thread that the reader has not read comes first with its mark, and the last row drawn moves into the number left", async () => {
    const drawn = drawAt(threadsAt());
    const root = {
      ...(ASKED as MessageThreadItemV2),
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
      const leftBefore = left();
      drawn.server.messages = messagesWith({ ...root, last_activity_at: LATER, replies: [] });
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
      expect(left(), "the last row drawn is not in the number left").toBe(leftBefore + 1);
    } finally {
      drawn.done();
    }
  });

  test("a person's reply in a thread between agents takes it out of Agents and into All, and its open record stays open through the move", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    const joined = Promise.withResolvers<void>();
    const reply: MessageReply = {
      ...(AGENTS_ROW?.replies?.[0] as MessageReply),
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
      thread_target: AGENTS_ROW?.target,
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
        ...(AGENTS_ROW as MessageThreadItemV2),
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
      await user.click(choice(THREADS_WORDS.choices.all));
      await waitFor(() =>
        expect(rowIds()[0], "All draws the thread elsewhere than first").toBe(AGENTS)
      );
      expect(record(), "the record went as All was turned on").toBe(opened);
      expect(drawn.address()).toBe(threadsAt(AGENTS));
      expect(lookupsSent(), "the record was looked up while a page that holds it was out").toEqual(
        []
      );
    } finally {
      joined.resolve();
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
    // message route fails each time it is read, with the 503 the router answers while its
    // database is out of reach.
    serveError("get", "/api/v2/asks/{id}", 404, ask404Body);
    serveError("get", "/api/v2/comments/{id}", 404, comment404Body, {
      when: ({ params }) => params.id === AGENTS,
    });
    serveRouterRefusal("get", `/api/v2/messages/${AGENTS}`, "DATABASE_UNAVAILABLE");
    const messageReads = () => received({ method: "get", route: "/api/v2/messages/{id}" }).length;
    const drawn = drawAt(threadsAt(AGENTS), client);
    const user = userEvent.setup();
    const main = () => document.querySelector<HTMLElement>("[data-thread-main]");
    const joined = Promise.withResolvers<void>();
    const reply: MessageReply = {
      ...(AGENTS_ROW?.replies?.[0] as MessageReply),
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
      thread_target: AGENTS_ROW?.target,
    });
    // The text of the main column at each moment of the move it drew the failed-read line, or
    // another record than the one open.
    const slips: string[] = [];
    let watch: MutationObserver | undefined;
    try {
      await waitFor(() =>
        expect(main(), "the main column draws no failed read of the lookup").toHaveTextContent(
          ANSWER_LINES.threads_unreadable
        )
      );
      expect(messageReads(), "the message lookup was not read past its retries").toBe(3);
      await user.click(choice(THREADS_WORDS.choices.agents));
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", AGENTS));
      const opened = record();
      watch = new MutationObserver(() => {
        const text = main()?.textContent ?? "";
        if (record() !== opened || text.includes(ANSWER_LINES.threads_unreadable)) {
          slips.push(text);
        }
      });
      watch.observe(document.body, { characterData: true, childList: true, subtree: true });
      // The route the thread leaves answers first, and the one it joins is held.
      drawn.server.messagesHeld = joined.promise;
      drawn.server.agents = NO_THREAD;
      drawn.server.messages = messagesWith({
        ...(AGENTS_ROW as MessageThreadItemV2),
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
      ).not.toHaveTextContent(ANSWER_LINES.threads_unreadable);
      await act(async () => joined.resolve());
      await waitFor(() => expect(entry(PERSON_REPLY), "the record draws no reply").toBeDefined());
      expect(record(), "the record was drawn anew once All held it").toBe(opened);
      expect(slips, "the main column drew the failed read or no record for a moment").toEqual([]);
      expect(messageReads(), "the failed lookup was read again while a page held the record").toBe(
        3
      );
    } finally {
      watch?.disconnect();
      joined.resolve();
      drawn.done();
    }
  });

  test("an agent's reply in the open record is drawn in it, and the record stays open while its row moves first", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    const reply = commentReply(FILLER, PLANNER, AGENT_REPLY, "A reply in the open record.");
    const event = commentEvent(reply, [READER]);
    let watch: RowWatch | undefined;
    try {
      const paged = await pageAll(user);
      expect(paged.indexOf(FILLER.id), "the record is no row of All's second page").toBe(20);
      const opened = await pressRow(user, FILLER.id);
      watch = watchRows();
      drawn.server.comments = commentsWith(FILLER, reply);
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() => expect(entry(AGENT_REPLY), "the record draws no reply").toBeDefined());
      await waitFor(() =>
        expect(rowIds()[0], "the record's row did not move first").toBe(FILLER.id)
      );
      expect(record(), "the record was drawn anew").toBe(opened);
      expect(drawn.address()).toBe(threadsAt(FILLER.id));
      expectEachStayed(watch.seen, paged);
    } finally {
      watch?.stop();
      drawn.done();
    }
  });

  test("a write in a thread no page holds keeps Waiting on me's rows drawn until that thread's own read answers, then draws the page whole with it", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    const reply = commentReply(OLDEST, PLANNER, AGENT_REPLY, "A reply past All's first pages.");
    const event = commentEvent(reply, [READER]);
    const joined = {
      ...OLDEST,
      last_activity_at: LATER,
      replies: [...(OLDEST.replies ?? []), reply],
    };
    // The thread's own read (`GET /api/v2/comments/{id}`) is the thread without the two members
    // only a page's row carries, as `thread-records.test.ts` strips them.
    const { last_activity_at: _activity, with_person: _person, ...read } = joined;
    const threadRead = Promise.withResolvers<void>();
    const commentsRead = Promise.withResolvers<void>();
    let watch: RowWatch | undefined;
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await user.click(choice(THREADS_WORDS.choices.waiting));
      await waitFor(() =>
        expect(rowIds(), "Waiting on me draws no row of the post no page holds").toContain(POST.id)
      );
      const before = rowIds();
      expect(before, "Waiting on me draws the thread before its write").not.toContain(OLDEST.id);
      watch = watchRows();
      // The server stores the reply: the thread is the newest of the reader's unread threads and
      // of All's first comment page. That page's answer and the thread's own read are held, so
      // no page holds the thread while its read is out.
      drawn.server.commentsHeld = commentsRead.promise;
      drawn.server.comments = commentsFirst(joined);
      drawn.server.threads.set(OLDEST.id, {
        body: read,
        held: threadRead.promise,
      });
      drawn.server.replies = {
        ...REPLIES,
        items: [unreadRow(OLDEST, reply), ...(REPLIES.items ?? [])],
        total: (REPLIES.total ?? 0) + 1,
      };
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() =>
        expect(
          threadReads(OLDEST.id),
          "Waiting on me sent no read of the thread its new row names"
        ).toBe(1)
      );
      expect(rowIds(), "Waiting on me drew other rows while the thread's read was out").toEqual(
        before
      );
      await act(async () => threadRead.resolve());
      await waitFor(() =>
        expect(rowIds()[0], "the thread's row is not first once its read answered").toBe(OLDEST.id)
      );
      expect(rowIds(), "the page was not drawn whole with the new row").toEqual([
        OLDEST.id,
        ...before,
      ]);
      expectEachStayed(watch.seen, before);
      await act(async () => commentsRead.resolve());
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(rowIds(), "the rows moved once All's page held the thread").toEqual([
        OLDEST.id,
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
    const drawn = drawAt(threadsAt(), client);
    const user = userEvent.setup();
    const reply = commentReply(QUIET, PLANNER, AGENT_REPLY, "A reply while the list is open.");
    const event = commentEvent(reply, []);
    let watch: RowWatch | undefined;
    try {
      const paged = await pageAll(user);
      watch = watchRows();
      drawn.server.comments = commentsWith(QUIET, reply);
      // The comments' second page meets a lost connection until the case brings it back.
      failTransport("get", "/api/v2/issues/{key}/comment-threads", "failed fetch", {
        when: ({ query }) => query.before !== undefined,
      });
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      expect(rowIds(), "the rows drawn moved with the pages' read failed").toEqual(paged);
      expectEachStayed(watch.seen, paged);
      serve("get", "/api/v2/issues/{key}/comment-threads", COMMENTS_NEXT, {
        when: ({ query }) => query.before !== undefined,
      });
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(rowIds()[0], "Retry did not read the pages again").toBe(QUIET.id));
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
      expect(new Set(rowIds())).toEqual(new Set(paged));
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
    const remark = commentThread("641167d9");
    const open = (ASKS.items ?? []).find((row) => row.id.startsWith("6e895e6e"));
    const [readerReply, plannerReply] = open?.thread?.replies ?? [];
    const shape = (REPLIES.items ?? []).find((row) => row.thread_id === remark.id);
    if (
      open === undefined ||
      readerReply === undefined ||
      plannerReply === undefined ||
      shape === undefined
    ) {
      throw new Error("The fixtures hold no open ask with two replies, or no row of the remark.");
    }
    const resolved: AskThreadWithThread = {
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
      ref: shape.ref.replace(`comments/${remark.id}`, `asks/${open.id}`),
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
    // `me/threads` lists the newest reply first (`myRepliesPageCut`).
    const unread = [...(REPLIES.items ?? []), askRow].sort((one, two) =>
      compareTimestamps(two.reply.created_at, one.reply.created_at)
    );
    const drawn = drawAt(threadsAt(), undefined, {
      asks: { ...ASKS, items: [resolved, ...(ASKS.items ?? []).filter((ask) => ask !== open)] },
      replies: { ...REPLIES, items: unread, total: (REPLIES.total ?? 0) + 1 },
    });
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await user.click(choice(THREADS_WORDS.choices.waiting));
      await waitFor(() =>
        expect(rowIds(), "Waiting on me draws no row of the resolved ask").toContain(open.id)
      );
      expect(
        rowIds().filter((id) => id === remark.id || id === open.id),
        "Waiting on me draws the resolved ask above the reader's remark"
      ).toEqual([remark.id, open.id]);
    } finally {
      drawn.done();
    }
  });
});
