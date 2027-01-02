import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import type {
  Actor,
  AskThreadPage,
  AskThreadRow,
  CommentThreadPage,
  CommentThreadRow,
  DispatchEvent,
  MessageThreadPage,
  MessageThreadRow,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { movedThreadPage } from "../../../__tests__/comment-fixture";
import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { installIntersectionObserver } from "../../../__tests__/intersection-observer";
import { answerRequests } from "../../../__tests__/network";
import { stubWindowScroll } from "../../../__tests__/window-scroll";
import { api } from "../../../api/client";
import { prependEventToLog } from "../../../api/event-feed";
import { eventRefreshTargets } from "../../../api/event-refresh";
import { refreshQueries } from "../../../api/query-refresh";
import { compareTimestamps } from "../../../lib/timestamps";
import { dashboardRepliesQuery } from "../../dashboard/unread-replies";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { commentQuery } from "../../refs/reference-target";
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
import { askThreadsQuery, commentThreadsQuery } from "./thread-reads";
import {
  answerThreads,
  drawThreads,
  KEY,
  releaseOneFirstPage,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

const READER = "alice";

const ASKS = asksThreadBody as unknown as AskThreadPage;
const COMMENTS = commentsInBody as unknown as CommentThreadPage;
const COMMENTS_NEXT = commentsInBeforeBody as unknown as CommentThreadPage;
const MESSAGES = messagesInBody as unknown as MessageThreadPage;
const AGENTS_PAGE = messagesNoneBody as unknown as MessageThreadPage;
const NO_THREAD = messagesNoneAuthorBody as unknown as MessageThreadPage;
const EVENTS = eventsBody as unknown as DispatchEvent[];
const REPLIES = repliesUnreadBody as unknown as MyRepliesResponse;

function commentThread(prefix: string): CommentThreadRow {
  const found = (COMMENTS.threads ?? []).find((row) => row.comment.id.startsWith(prefix));
  if (found === undefined) throw new Error(`No comment page of the fixtures holds ${prefix}.`);
  return found;
}

const TEXT = commentThread("c1d04870");
const FILLER = commentThread("678608f6");
const QUIET = commentThread("cc70d974");
const [OLDEST, POST] = (COMMENTS_NEXT.threads ?? []) as [CommentThreadRow, CommentThreadRow];
const ASKED = (MESSAGES.threads ?? []).find((row) => row.message.id.startsWith("882e100d"));
const AGENTS_ROW = AGENTS_PAGE.threads?.[0];
const AGENTS = AGENTS_ROW?.message.id ?? "";

const READER_ACTOR = TEXT.comment.author;
const PLANNER = TEXT.replies?.[0]?.author as Actor;
const BOB = ASKED?.message.author as Actor;

const LATER = "2026-11-26T12:00:00.000000Z";
const OWN_REPLY = "5e1f0000-0000-4000-8000-000000000001";
const AGENT_REPLY = "5e1f0000-0000-4000-8000-000000000002";
const NEW_THREAD = "5e1f0000-0000-4000-8000-000000000003";
const PERSON_REPLY = "5e1f0000-0000-4000-8000-000000000004";

const NEXT_ID = Math.max(...EVENTS.map((event) => event.id)) + 1;
const NEXT_SEQ = Math.max(...EVENTS.map((event) => event.seq)) + 1;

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

function messagesWith(thread: MessageThreadRow): MessageThreadPage {
  const others = (MESSAGES.threads ?? []).filter((row) => row.message.id !== thread.message.id);
  return { ...MESSAGES, threads: [thread, ...others] };
}

function commentsFirst(thread: CommentThreadRow): CommentThreadPage {
  const kept = (COMMENTS.threads ?? []).slice(0, -1);
  const last = kept.at(-1);
  return {
    ...COMMENTS,
    before: last === undefined ? null : `${last.last_activity_at},${last.comment.id}`,
    threads: [thread, ...kept],
  };
}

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

interface ThreadRead {
  readonly body: unknown;
  readonly held?: Promise<void>;
  readonly status?: number;
}

interface Server {
  asks: AskThreadPage;
  comments: CommentThreadPage;
  commentsHeld: Promise<void> | undefined;
  commentsNext: CommentThreadPage | null;
  messages: MessageThreadPage;
  messagesHeld: Promise<void> | undefined;
  agents: MessageThreadPage;
  events: readonly DispatchEvent[];
  eventsHeld: Promise<void> | undefined;
  replies: MyRepliesResponse;
  threads: Map<string, ThreadRead>;
  threadReads: Map<string, number>;
}

function answerServer(start: Partial<Server>): Server {
  const server: Server = {
    agents: AGENTS_PAGE,
    asks: ASKS,
    comments: COMMENTS,
    commentsHeld: undefined,
    commentsNext: COMMENTS_NEXT,
    events: EVENTS,
    eventsHeld: undefined,
    messages: MESSAGES,
    messagesHeld: undefined,
    replies: REPLIES,
    threads: new Map([[POST.comment.id, { body: commentReplyToBody }]]),
    threadReads: new Map(),
    ...start,
  };
  answerThreads();
  answerRequests(
    http.get("/api/v1/issues/:key/comments", async ({ request }) => {
      const query = new URL(request.url).searchParams;
      if (query.get("person") === "none") return Response.json(movedThreadPage(server.agents));
      if (query.has("before")) {
        return server.commentsNext === null ? Response.error() : Response.json(server.commentsNext);
      }
      await server.commentsHeld;
      await server.messagesHeld;
      return Response.json(releaseOneFirstPage(server.comments, server.messages));
    }),
    http.get("/api/v1/issues/:key/asks", () => Response.json(server.asks)),
    http.get("/api/v1/issues/:key/events", async () => {
      await server.eventsHeld;
      return Response.json(server.events);
    }),
    http.get("/api/v1/me/replies", ({ request }) =>
      new URL(request.url).searchParams.has("limit") ? undefined : Response.json(server.replies)
    ),
    http.get("/api/v1/comments/:id", async ({ params }) => {
      const id = String(params.id);
      const answer = server.threads.get(id);
      if (answer === undefined) return undefined;
      server.threadReads.set(id, (server.threadReads.get(id) ?? 0) + 1);
      await answer.held;
      return Response.json(answer.body, { status: answer.status ?? 200 });
    })
  );
  return server;
}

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
  screen.getByRole("button", {
    name: new RegExp(`^(${DASHBOARD_WORDS.next_twenty}|${DASHBOARD_WORDS.next_twenty_busy})`),
  });
const left = () => Number(/· (\d+) /.exec(showNext().textContent ?? "")?.[1]);
const foot = () => document.querySelector<HTMLElement>('[data-thread-box="foot"]') ?? document.body;

async function pageAll(user: UserEvent): Promise<string[]> {
  await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
  await user.click(showNext());
  await waitFor(() => expect(rows().length, "the control drew no next rows").toBe(40));
  return rowIds();
}

async function pressRow(user: UserEvent, id: string): Promise<Element | null> {
  const row = rowOf(id);
  if (row === undefined) throw new Error(`The list draws no row of ${id}.`);
  await user.click(within(row).getByRole("link"));
  await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", id));
  return record();
}

interface RowWatch {
  readonly seen: string[][];
  readonly stop: () => void;
}

function watchRows(): RowWatch {
  const seen: string[][] = [];
  const observer = new MutationObserver(() => seen.push(rowIds()));
  observer.observe(document.body, { characterData: true, childList: true, subtree: true });
  return {
    seen,
    stop: () => observer.disconnect(),
  };
}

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
    const create = spyOn(api, "createComment").mockImplementation(async () => {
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
      expect(paged.indexOf(TEXT.comment.id), "the record is no row of All's second page").toBe(25);
      expect(markOf(TEXT.comment.id), "the record's row draws no mark before the write").toBe("2");
      const opened = await pressRow(user, TEXT.comment.id);
      watch = watchRows();
      await user.click(within(foot()).getByRole("textbox"));
      await user.paste("My own reply.");
      await user.click(within(foot()).getByRole("button", { name: CONTROL_LABELS.send }));
      await waitFor(() =>
        expect(rowIds()[0], "the reader's reply did not move its row first").toBe(TEXT.comment.id)
      );
      await waitFor(() => expect(entry(OWN_REPLY), "the open record draws no reply").toBeDefined());
      await waitFor(() =>
        expect(markOf(TEXT.comment.id), "the reader's own write is counted").toBeUndefined()
      );
      expect(create).toHaveBeenCalledTimes(1);
      expect(record(), "the record was drawn anew").toBe(opened);
      expect(drawn.address()).toBe(threadsAt(TEXT.comment.id));
      expect(new Set(rowIds()), "the list draws other rows than it was paged to").toEqual(
        new Set(paged)
      );
      expectEachStayed(watch.seen, paged);
    } finally {
      watch?.stop();
      create.mockRestore();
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
      expect(paged.indexOf(QUIET.comment.id), "the thread is no row of All's second page").toBe(28);
      expect(markOf(QUIET.comment.id), "the thread's row draws a mark before the write").toBe(
        undefined
      );
      watch = watchRows();
      drawn.server.comments = commentsWith(QUIET, reply);
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() =>
        expect(rowIds()[0], "the thread of the new reply did not move first").toBe(QUIET.comment.id)
      );
      await waitFor(() =>
        expect(markOf(QUIET.comment.id), "the moved row draws no mark of its new write").toBe("1")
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
      const leftBefore = left();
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
      expect(left(), "the last row drawn is not in the number left").toBe(leftBefore + 1);
    } finally {
      drawn.done();
    }
  });

  test("a person's reply in a thread between agents takes it out of Agents and into All, and its open record stays open through the move", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    const lookups = [spyOn(api, "getAsk"), spyOn(api, "getComment")];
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

  const NO_RETRIES = {
    defaultOptions: {
      queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
    },
  };

  test.each([
    ["the thread", "the thread's first control"],
    ["the thread, after its first route said that it holds none", "the thread's first control"],
    ["that no thread has the id", "the line that says so"],
  ] as const)(
    "Retry of a thread that could not be read is held while it reads, and hands the focus on once the answer is %s",
    async (answer, landing) => {
      const answered = Promise.withResolvers<void>();
      let down = true;
      let reads = 0;
      answerRequests(
        http.get("/api/v1/asks/:id", () =>
          Response.json(ask404Body, {
            status: down && answer.includes("first route") ? 503 : 404,
          })
        ),
        http.get("/api/v1/comments/:id", async () => {
          reads += 1;
          if (down) return Response.json(comment404Body, { status: 503 });
          await answered.promise;
          return answer.startsWith("the thread")
            ? Response.json(commentReplyToBody)
            : Response.json(comment404Body, { status: 404 });
        })
      );
      const drawn = drawAt(
        threadsAt(POST.comment.id),
        signedInAsReader(new QueryClient(NO_RETRIES)),
        {
          comments: { ...COMMENTS, threads: [] },
          commentsNext: { ...COMMENTS_NEXT, threads: [] },
          threads: new Map(),
        }
      );
      const user = userEvent.setup();
      try {
        await screen.findByText(ANSWER_LINES.threads_unreadable);
        const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
        act(() => retry.focus());
        down = false;
        reads = 0;
        await user.keyboard("{Enter}");
        await waitFor(() => expect(retry).toHaveAccessibleName("Retrying…"));
        for (const _ of [0, 1, 2]) await afterFrameAndTasks();
        await user.keyboard("{Enter}");
        expect(reads).toBe(1);
        expect(document.activeElement).toBe(retry);

        await act(async () => answered.resolve());
        await waitFor(() => expect(retry.isConnected).toBe(false));
        for (const _ of [0, 1, 2]) await afterFrameAndTasks();
        const places = {
          "the line that says so": screen.queryByText(ANSWER_LINES.threads_not_found),
          "the thread's first control": record()?.querySelector("a[href], button") ?? null,
        };
        expect(places[landing]).not.toBeNull();
        expect(document.activeElement).toBe(places[landing]);
      } finally {
        answered.resolve();
        drawn.done();
      }
    }
  );

  test("Retry of a list whose first read failed stays, held, until the list is in, and hands the focus on", async () => {
    const answered = Promise.withResolvers<void>();
    let down = true;
    let reads = 0;
    const drawn = drawAt(threadsAt(), signedInAsReader(new QueryClient(NO_RETRIES)));
    answerRequests(
      http.get("/api/v1/issues/:key/comments", async ({ request }) => {
        if (new URL(request.url).searchParams.has("before")) return undefined;
        reads += 1;
        if (down) return Response.json({ code: "UNAVAILABLE", error: "busy" }, { status: 503 });
        await answered.promise;
        return Response.json(COMMENTS);
      })
    );
    const user = userEvent.setup();
    try {
      await act(async () => void drawn.client.resetQueries());
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
      act(() => retry.focus());
      down = false;
      reads = 0;
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry).toHaveAccessibleName("Retrying…"));
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      expect(document.activeElement).toBe(retry);
      await user.keyboard("{Enter}");
      expect(reads).toBe(1);

      await act(async () => answered.resolve());
      await waitFor(() => expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull());
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      const list = document.querySelector("[data-thread-list]");
      expect(list?.contains(document.activeElement)).toBe(true);
    } finally {
      answered.resolve();
      drawn.done();
    }
  });

  test("a thread between agents whose comment lookup failed on the cold load of its address stays open, with no failed-read line, while a person's reply moves it from Agents into All", async () => {
    const client = signedInAsReader(
      new QueryClient({
        defaultOptions: {
          queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
        },
      })
    );
    let commentReads = 0;
    answerRequests(
      http.get("/api/v1/asks/:id", () => Response.json(ask404Body, { status: 404 })),
      http.get("/api/v1/comments/:id", ({ params }) => {
        if (params.id !== AGENTS) return undefined;
        commentReads += 1;
        return Response.json(comment404Body, { status: 503 });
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
    const slips: string[] = [];
    let watch: MutationObserver | undefined;
    try {
      await waitFor(() =>
        expect(main(), "the main column draws no failed read of the lookup").toHaveTextContent(
          ANSWER_LINES.threads_unreadable
        )
      );
      expect(commentReads, "the comment lookup was not read past its retries").toBe(3);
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
      ).not.toHaveTextContent(ANSWER_LINES.threads_unreadable);
      await act(async () => joined.resolve());
      await waitFor(() => expect(entry(PERSON_REPLY), "the record draws no reply").toBeDefined());
      expect(record(), "the record was drawn anew once All held it").toBe(opened);
      expect(slips, "the main column drew the failed read or no record for a moment").toEqual([]);
      expect(commentReads, "the failed lookup was read again while a page held the record").toBe(3);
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
      expect(paged.indexOf(FILLER.comment.id), "the record is no row of All's second page").toBe(
        20
      );
      const opened = await pressRow(user, FILLER.comment.id);
      watch = watchRows();
      drawn.server.comments = commentsWith(FILLER, reply);
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() => expect(entry(AGENT_REPLY), "the record draws no reply").toBeDefined());
      await waitFor(() =>
        expect(rowIds()[0], "the record's row did not move first").toBe(FILLER.comment.id)
      );
      expect(record(), "the record was drawn anew").toBe(opened);
      expect(drawn.address()).toBe(threadsAt(FILLER.comment.id));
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

  test.each(["its own read, then the unread replies", "the unread replies, then its own read"])(
    "a thread in Waiting on me that Dispatch refuses goes at once and stays away while the read of a new row's thread is out: %s",
    async (order) => {
      const drawn = drawAt(threadsAt());
      const user = userEvent.setup();
      const oldest = Promise.withResolvers<void>();
      const { queryKey } = commentQuery(POST.comment.id);
      try {
        await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
        await user.click(choice(THREADS_WORDS.choices.waiting));
        await waitFor(() => expect(rowIds()).toContain(POST.comment.id));
        const before = rowIds();
        const reply = commentReply(OLDEST, PLANNER, AGENT_REPLY, "A reply past All's first pages.");
        drawn.server.threads.set(OLDEST.comment.id, { body: OLDEST, held: oldest.promise });
        drawn.server.replies = {
          ...REPLIES,
          rows: [unreadRow(OLDEST, reply), ...(REPLIES.rows ?? [])],
          total: REPLIES.total + 1,
        };
        await act(() =>
          drawn.client.refetchQueries({ queryKey: dashboardRepliesQuery(KEY).queryKey })
        );
        await waitFor(() => expect(drawn.server.threadReads.get(OLDEST.comment.id)).toBe(1));
        expect(rowIds(), "other rows are drawn while the new row's thread is read").toEqual(before);

        const theirs = [POST.comment, ...(POST.replies ?? [])].map(({ id }) => id);
        const kept = before.filter((id) => !theirs.includes(id));
        const unread = drawn.server.replies;
        const refuse = async () => {
          drawn.server.threads.set(POST.comment.id, { body: { error: "no" }, status: 403 });
          await act(() => drawn.client.refetchQueries({ exact: true, queryKey }));
          await waitFor(() => expect(drawn.client.getQueryState(queryKey)?.status).toBe("error"));
        };
        const leaveOut = () => {
          drawn.server.replies = {
            ...unread,
            rows: (unread.rows ?? []).filter((row) => row.thread_id !== POST.comment.id),
            total: unread.total - 1,
          };
          return act(() =>
            drawn.client.refetchQueries({ queryKey: dashboardRepliesQuery(KEY).queryKey })
          );
        };
        const steps = order.startsWith("its own") ? [refuse, leaveOut] : [leaveOut, refuse];
        for (const [at, step] of steps.entries()) {
          await step();
          await act(afterFrameAndTasks);
          expect(rowIds(), `after step ${at + 1}`).toEqual(kept);
        }
      } finally {
        oldest.resolve();
        drawn.done();
      }
    }
  );

  test("Show the next 20 works again once the read that it waited for has failed, and says when it reads", async () => {
    const drawn = drawAt(threadsAt(), signedInAsReader(new QueryClient(NO_RETRIES)));
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows()).toHaveLength(20));
      drawn.server.commentsNext = null;
      let next = showNext();
      while (screen.queryByText(ANSWER_LINES.threads_unreadable) === null) {
        await user.click(next);
        for (const _ of [0, 1, 2]) await afterFrameAndTasks();
        next = showNext();
      }
      const before = rows().length;
      expect(next).toHaveAccessibleName(new RegExp(`^${DASHBOARD_WORDS.next_twenty} ·`));
      expect(next).not.toHaveAttribute("aria-disabled");

      const answered = Promise.withResolvers<void>();
      answerRequests(
        http.get("/api/v1/issues/:key/comments", async ({ request }) => {
          if (!new URL(request.url).searchParams.has("before")) return undefined;
          await answered.promise;
          return Response.json(COMMENTS_NEXT);
        })
      );
      act(() => next.focus());
      await user.keyboard("{Enter}");
      await waitFor(() =>
        expect(next).toHaveAccessibleName(new RegExp(`^${DASHBOARD_WORDS.next_twenty_busy} ·`))
      );
      expect(next).toHaveAttribute("aria-disabled", "true");
      await act(async () => answered.resolve());
      await waitFor(() => expect(rows().length).toBeGreaterThan(before));
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
    } finally {
      drawn.done();
    }
  });

  test("Show the next 20 is not drawn before the rows, which wait for the reader's marks", async () => {
    const answer = Promise.withResolvers<void>();
    const client = signedInAsReader(
      new QueryClient({ defaultOptions: { queries: { retry: false } } })
    );
    const drawn = drawAt(threadsAt(), client, { eventsHeld: answer.promise });
    const next = () =>
      screen.queryByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_twenty}`) });
    try {
      await waitFor(() =>
        expect(
          [commentThreadsQuery(KEY, "in").queryKey, askThreadsQuery(KEY).queryKey].map(
            (queryKey) => client.getQueryState(queryKey)?.status
          ),
          "the threads themselves are not read"
        ).toEqual(["success", "success"])
      );
      await afterFrameAndTasks();
      expect(rows(), "a row is drawn before the marks are read").toHaveLength(0);
      expect(next(), "the button is drawn before the rows").toBeNull();
      await act(async () => answer.resolve());
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      expect(next(), "the button is not drawn with the rows").not.toBeNull();
    } finally {
      answer.resolve();
      drawn.done();
    }
  });

  test("Show the next 20 whose last thread cannot be read gives the focus to New thread, not to an old row", async () => {
    const waiting = [...(COMMENTS.threads ?? []), OLDEST].map((thread) =>
      unreadRow(thread, commentReply(thread, PLANNER, AGENT_REPLY, "A reply not yet read."))
    );
    expect(waiting).toHaveLength(21);
    const drawn = drawAt(threadsAt(), undefined, {
      replies: { ...REPLIES, rows: waiting, total: waiting.length },
    });
    answerRequests(
      http.get("/api/v1/comments/:id", ({ params }) =>
        params.id === OLDEST.comment.id ? Response.error() : undefined
      )
    );
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await user.click(choice(THREADS_WORDS.choices.waiting));
      await waitFor(() => expect(left(), "Waiting on me counts no thread left").toBe(1));
      const more = showNext();
      act(() => more.focus());
      await user.keyboard("{Enter}");
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      expect(more.isConnected, "the button stays with no thread left to read").toBe(false);
      expect(choice(THREADS_WORDS.new_thread)).toHaveFocus();
    } finally {
      drawn.done();
    }
  });

  test("Show the next 20 gives the focus to its last thread, and leaves the page of a reader who scrolled while it was read", async () => {
    const waiting = [...(COMMENTS.threads ?? []), POST].map((thread) =>
      unreadRow(thread, commentReply(thread, PLANNER, AGENT_REPLY, "A reply not yet read."))
    );
    const threadRead = Promise.withResolvers<void>();
    const drawn = drawAt(threadsAt(), undefined, {
      replies: { ...REPLIES, rows: waiting, total: waiting.length },
      threads: new Map([[POST.comment.id, { body: commentReplyToBody, held: threadRead.promise }]]),
    });
    const scroll = stubWindowScroll();
    const scrollBy = spyOn(window, "scrollBy");
    const drawnRows = spyOn(HTMLLIElement.prototype, "getBoundingClientRect");
    drawnRows.mockReturnValue(new DOMRect(0, 5000, 600, 60));
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await user.click(choice(THREADS_WORDS.choices.waiting));
      await waitFor(() => expect(left(), "Waiting on me counts no thread left").toBe(1));
      const before = rowIds();
      const more = showNext();
      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(more, "the button does not wait for the thread's read").toHaveAttribute("aria-busy");
      scroll.turnWheel();
      scroll.moveTo(300);
      await act(async () => threadRead.resolve());
      await waitFor(() =>
        expect(rowOf(POST.comment.id), "the last thread is not drawn").toBeDefined()
      );
      await afterFrameAndTasks();
      expect(more.isConnected).toBe(false);
      const firstNew = rows().find((_, at) => !before.includes(rowIds()[at] ?? ""));
      expect(firstNew?.querySelector("a")).toHaveFocus();
      expect(scrollBy).not.toHaveBeenCalled();
    } finally {
      threadRead.resolve();
      drawnRows.mockRestore();
      scrollBy.mockRestore();
      scroll.restore();
      drawn.done();
    }
  });

  test("Show the next 20 gives its focus to New thread, and leaves the page of a reader who scrolled away from it, when the last thread is read elsewhere", async () => {
    const waiting = [...(COMMENTS.threads ?? []), OLDEST].map((thread) =>
      unreadRow(thread, commentReply(thread, PLANNER, AGENT_REPLY, "A reply not yet read."))
    );
    const sight = installIntersectionObserver();
    const scrollBy = spyOn(window, "scrollBy");
    const drawn = drawAt(threadsAt(), undefined, {
      replies: { ...REPLIES, rows: waiting, total: waiting.length },
    });
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await userEvent.setup().click(choice(THREADS_WORDS.choices.waiting));
      await waitFor(() => expect(left(), "Waiting on me counts no thread left").toBe(1));
      const more = showNext();
      act(() => more.focus());
      const stays = choice(THREADS_WORDS.new_thread);
      spyOn(stays, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 5000, 300, 44));
      sight.hide(more);
      drawn.server.replies = { ...REPLIES, rows: waiting.slice(0, 20), total: 20 };
      await act(() =>
        drawn.client.invalidateQueries({ queryKey: dashboardRepliesQuery(KEY).queryKey })
      );
      await waitFor(() => expect(more.isConnected, "the button stays").toBe(false));
      expect(stays).toHaveFocus();
      expect(scrollBy).not.toHaveBeenCalled();
    } finally {
      drawn.done();
      scrollBy.mockRestore();
      sight.restore();
    }
  });

  test("a refresh that fails on its second page keeps every row drawn and draws the page's line, whose Retry reads the pages again", async () => {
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
    const line = "Could not refresh this issue. Showing what was last loaded.";
    let watch: RowWatch | undefined;
    try {
      await pageAll(user);
      await user.click(showNext());
      await waitFor(() =>
        expect(rowIds(), "the comments' second page was not read").toContain(POST.comment.id)
      );
      const paged = rowIds();
      watch = watchRows();
      drawn.server.comments = commentsWith(QUIET, reply);
      drawn.server.commentsNext = null;
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await screen.findByText(line);
      expect(rowIds(), "the rows drawn moved with the pages' read failed").toEqual(paged);
      expectEachStayed(watch.seen, paged);
      drawn.server.commentsNext = COMMENTS_NEXT;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() =>
        expect(rowIds()[0], "Retry did not read the pages again").toBe(QUIET.comment.id)
      );
      expect(screen.queryByText(line)).toBeNull();
      expect(new Set(rowIds())).toEqual(new Set(paged));
    } finally {
      watch?.stop();
      drawn.done();
    }
  });
});

describe("Waiting on me's order (R6)", () => {
  test("an ask its agent resolved after the newest reply in the reader's remark is drawn below the remark, where the route lists it by its own newest reply", async () => {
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
    const unread = [...(REPLIES.rows ?? []), askRow].sort((one, two) =>
      compareTimestamps(two.reply.created_at, one.reply.created_at)
    );
    const drawn = drawAt(threadsAt(), undefined, {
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
