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
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import { prependEventToLog } from "../../../api/event-feed";
import { eventRefreshTargets } from "../../../api/event-refresh";
import { refreshQueries } from "../../../api/query-refresh";
import type { Actor, DispatchEvent, MyRepliesResponse, MyReplyRow } from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { issueUnreadRepliesQuery } from "../../threads/waiting-rows";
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
import message404Body from "./fixtures/message-404.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { answerThreads, drawThreads, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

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
}

interface Server {
  asks: AskThreadPage;
  asksHeld: Promise<void> | undefined;
  comments: CommentThreadPage;
  commentsHeld: Promise<void> | undefined;
  commentsNext:
    | CommentThreadPage
    | null
    | ((before: string) => CommentThreadPage | null | Promise<CommentThreadPage | null>);
  messages: MessageThreadPage;
  messagesHeld: Promise<void> | undefined;
  agents: MessageThreadPage;
  events: readonly DispatchEvent[];
  replies: MyRepliesResponse;
  threads: Map<string, ThreadRead>;
  threadReads: Map<string, number>;
}

function answerServer(start: Partial<Server>): Server {
  const server: Server = {
    agents: AGENTS_PAGE,
    asks: ASKS,
    asksHeld: undefined,
    comments: COMMENTS,
    commentsHeld: undefined,
    commentsNext: COMMENTS_NEXT,
    events: EVENTS,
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
      const before = new URL(request.url).searchParams.get("before");
      if (before !== null) {
        const next =
          typeof server.commentsNext === "function"
            ? await server.commentsNext(before)
            : server.commentsNext;
        return next === null ? Response.error() : Response.json(next);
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
    http.get("/api/v1/issues/:key/asks", async () => {
      await server.asksHeld;
      return Response.json(server.asks);
    }),
    http.get("/api/v1/issues/:key/events", () => Response.json(server.events)),
    http.get("/api/v1/me/replies", ({ request }) =>
      new URL(request.url).searchParams.has("limit") ? undefined : Response.json(server.replies)
    ),
    http.get("/api/v1/comments/:id", async ({ params }) => {
      const id = String(params.id);
      const answer = server.threads.get(id);
      if (answer === undefined) return undefined;
      server.threadReads.set(id, (server.threadReads.get(id) ?? 0) + 1);
      await answer.held;
      return Response.json(answer.body);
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
const nextNames = {
  name: new RegExp(`^(${DASHBOARD_WORDS.next_twenty}|${DASHBOARD_WORDS.next_twenty_busy})`),
};
const showNext = () => screen.getByRole("button", nextNames);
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
        http.get("/api/v1/messages/:id", () => Response.json(message404Body, { status: 404 })),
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

  test("a thread between agents whose message lookup failed on the cold load of its address stays open, with no failed-read line, while a person's reply moves it from Agents into All", async () => {
    const client = signedInAsReader(
      new QueryClient({
        defaultOptions: {
          queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
        },
      })
    );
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
    const slips: string[] = [];
    let watch: MutationObserver | undefined;
    try {
      await waitFor(() =>
        expect(main(), "the main column draws no failed read of the lookup").toHaveTextContent(
          ANSWER_LINES.threads_unreadable
        )
      );
      expect(messageReads, "the message lookup was not read past its retries").toBe(3);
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
      expect(messageReads, "the failed lookup was read again while a page held the record").toBe(3);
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

  test("the focused next-page button retries the same cursor", async () => {
    const drawn = drawAt(threadsAt(), signedInAsReader(new QueryClient(NO_RETRIES)));
    const user = userEvent.setup();
    const first = Promise.withResolvers<void>();
    const recovered = Promise.withResolvers<void>();
    try {
      await waitFor(() => expect(rows()).toHaveLength(20));
      const next = showNext();
      const before = rows().length;
      const cursors: string[] = [];
      let retryPressed = false;

      answerRequests(
        http.get("/api/v1/issues/:key/comments", async ({ request }) => {
          const cursor = new URL(request.url).searchParams.get("before");
          if (cursor === null) return undefined;
          cursors.push(cursor);
          if (!retryPressed) {
            await first.promise;
            return Response.json({ error: "Comments unavailable" }, { status: 503 });
          }
          await recovered.promise;
          return Response.json(COMMENTS_NEXT);
        })
      );
      await user.click(next);
      await waitFor(() => expect(next).toHaveAccessibleName(/^Loading the next 20\b/i));
      expect(next).toHaveAttribute("aria-disabled", "true");
      expect(next).toHaveFocus();
      await act(async () => first.resolve());
      await waitFor(() => expect(next).toHaveAccessibleName(/^Show the next 20\b/i));
      expect(next).not.toHaveAttribute("aria-disabled");
      expect(screen.queryByRole("button", { name: /^Retry$/i })).toBeNull();
      expect(next).toHaveFocus();
      expect(rows()).toHaveLength(before);
      const failedReads = cursors.length;
      expect(failedReads).toBeGreaterThan(0);
      expect(new Set(cursors).size).toBe(1);
      retryPressed = true;
      await user.keyboard("{Enter}");
      await waitFor(() => expect(next).toHaveAccessibleName(/^Loading the next 20\b/i));
      expect(next).toHaveFocus();
      expect(next).toHaveAttribute("aria-disabled", "true");
      await user.keyboard("{Enter}");
      await act(async () => recovered.resolve());
      await waitFor(() => expect(rows().length).toBeGreaterThan(before));
      expect(cursors.slice(failedReads)).toEqual([cursors[0]]);
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
    } finally {
      first.resolve();
      recovered.resolve();
      drawn.done();
    }
  });

  test("a refresh that fails on its second page keeps every row drawn and draws the failed-read line, whose Retry reads the pages again", async () => {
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
      drawn.server.commentsNext = null;
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      expect(rowIds(), "the rows drawn moved with the pages' read failed").toEqual(paged);
      expectEachStayed(watch.seen, paged);
      drawn.server.commentsNext = COMMENTS_NEXT;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() =>
        expect(rowIds()[0], "Retry did not read the pages again").toBe(QUIET.comment.id)
      );
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
      expect(new Set(rowIds())).toEqual(new Set(paged));
    } finally {
      watch?.stop();
      drawn.done();
    }
  });

  test("an unavailable read-mark refresh leaves the current rows and their marks in place", async () => {
    const drawn = drawAt(threadsAt(), signedInAsReader(new QueryClient(NO_RETRIES)));
    try {
      await waitFor(() => expect(rows()).toHaveLength(20));
      const before = rows().map((row) => [row.dataset.threadRow, row.textContent]);
      const query = issueUnreadRepliesQuery(KEY);
      let reads = 0;
      answerRequests(
        http.get("/api/v1/me/replies", ({ request }) => {
          const url = new URL(request.url);
          if (url.searchParams.get("state") !== "unread") return undefined;
          reads += 1;
          return Response.json({ error: "Read marks unavailable" }, { status: 503 });
        })
      );
      await act(async () => {
        await drawn.client.refetchQueries({ queryKey: query.queryKey, exact: true });
      });
      await waitFor(() => expect(drawn.client.getQueryState(query.queryKey)?.status).toBe("error"));
      expect(reads).toBeGreaterThan(0);
      expect(rows().map((row) => [row.dataset.threadRow, row.textContent])).toEqual(before);
      expect(screen.queryByRole("button", { name: /^Retry$/i })).toBeNull();
    } finally {
      drawn.done();
    }
  });
});

describe("refills (R14)", () => {
  test("a failed next page keeps the loaded rows until Show the next 20 reads it again", async () => {
    const client = signedInAsReader(
      new QueryClient({
        defaultOptions: {
          queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
        },
      })
    );
    const drawn = drawAt(threadsAt(), client);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      const before = rowIds();
      drawn.server.commentsNext = null;
      const pressed = showNext();
      await user.click(pressed);
      await waitFor(() => expect(pressed).toHaveAccessibleName(/^Show the next 20\b/i));
      expect(showNext()).toBe(pressed);
      expect(pressed).not.toHaveAttribute("aria-disabled");
      expect(pressed).not.toHaveAttribute("aria-busy");
      expect(pressed).toHaveFocus();
      expect(rowIds()).toEqual(before);
      drawn.server.commentsNext = COMMENTS_NEXT;
      await user.click(pressed);
      await waitFor(() => expect(rows().length, "Show the next 20 drew no next rows").toBe(40));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(rowIds().slice(0, before.length)).toEqual(before);
    } finally {
      drawn.done();
    }
  });

  test("while the questions' pages are read again, a new thread above the rows still moves the last drawn row, a question, into the number left", async () => {
    const drawn = drawAt(threadsAt());
    const held = Promise.withResolvers<void>();
    const root = {
      ...(ASKED?.message as MessageThreadRow["message"]),
      body: "A new thread while the questions are read.",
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
      expect(
        (ASKS.threads ?? []).some((row) => row.id === before.at(-1)),
        "the last row drawn is not a question"
      ).toBe(true);
      drawn.server.asksHeld = held.promise;
      act(() => {
        void drawn.client.refetchQueries({ queryKey: ["asks"] });
      });
      drawn.server.messages = messagesWith({ last_activity_at: LATER, message: root, replies: [] });
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() =>
        expect(rowIds()[0], "the new thread did not come first").toBe(NEW_THREAD)
      );
      expect(rowIds(), "a row the pages still hold was kept past the rows shown").toEqual([
        NEW_THREAD,
        ...before.slice(0, 19),
      ]);
      expect(left(), "the last row drawn is not in the number left").toBe(leftBefore + 1);
    } finally {
      held.resolve();
      drawn.done();
    }
  });

  test("rows drawn before a new thread pushes the last of them past the pages read stay drawn while All reads the next page with no press, then the new thread is drawn above them", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    const first = COMMENTS.threads ?? [];
    const next = COMMENTS_NEXT.threads ?? [];
    const root: CommentThreadRow = {
      ...FILLER,
      comment: {
        ...FILLER.comment,
        body: "A new thread pushes the pages down.",
        created_at: LATER,
        id: NEW_THREAD,
      },
      last_activity_at: LATER,
      replies: [],
    };
    const cursor = (row: CommentThreadRow | undefined) =>
      row === undefined ? null : `${row.last_activity_at},${row.comment.id}`;
    const pageOne = commentsFirst(root);
    const pageTwo: CommentThreadPage = {
      ...COMMENTS_NEXT,
      before: cursor(next.at(-2)),
      remaining: 1,
      threads: [...first.slice(-1), ...next.slice(0, -1)],
    };
    const pageThree: CommentThreadPage = {
      ...COMMENTS_NEXT,
      before: null,
      remaining: 0,
      threads: next.slice(-1),
    };
    const third = Promise.withResolvers<void>();
    const asked: string[] = [];
    const event = nextEvent(eventShape("comment.created"), BOB, {
      answers: null,
      body: root.comment.body,
      id: NEW_THREAD,
      reply_to: null,
      thread_logins: [BOB.id],
      thread_root_id: NEW_THREAD,
    });
    let watch: RowWatch | undefined;
    try {
      await pageAll(user);
      await user.click(showNext());
      await waitFor(() =>
        expect(
          screen.queryByRole("button", nextNames),
          "All still offers rows after its last page"
        ).toBeNull()
      );
      const paged = rowIds();
      expect(paged, "All does not draw the last thread of its second page").toContain(
        next.at(-1)?.comment.id ?? ""
      );
      watch = watchRows();
      drawn.server.comments = pageOne;
      drawn.server.commentsNext = async (before) => {
        asked.push(before);
        if (before === pageOne.before) return pageTwo;
        if (before === pageTwo.before) {
          await third.promise;
          return pageThree;
        }
        return COMMENTS_NEXT;
      };
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() =>
        expect(asked, "All read no page past the pages it had read").toContain(pageTwo.before ?? "")
      );
      expect(rowIds(), "the rows drawn moved while the next page was out").toEqual(paged);
      await act(async () => third.resolve());
      await waitFor(() =>
        expect(rowIds(), "the new thread is not drawn above the rows").toEqual([
          NEW_THREAD,
          ...paged,
        ])
      );
      expectEachStayed(watch.seen, paged);
      expect(
        screen.queryByRole("button", nextNames),
        "a row moved into the number left"
      ).toBeNull();
    } finally {
      watch?.stop();
      third.resolve();
      drawn.done();
    }
  });

  test("a list the reader showed to its end, whose rows fill its pages exactly, reads the page a new thread pushes its last row onto with no press, keeps every row and the end of the list through that read's failure, and draws the new thread above them once Retry reads it", async () => {
    const threads = Array.from({ length: 41 }, (_unused, index): CommentThreadRow => {
      const time = new Date(Date.parse("2026-11-20T12:00:00Z") - index * 60_000)
        .toISOString()
        .replace(/\.\d{3}Z$/, ".000000Z");
      return {
        ...FILLER,
        comment: {
          ...FILLER.comment,
          anchor: null,
          body: `Thread ${index}.`,
          created_at: time,
          id: `5e1f0001-0000-4000-8000-${String(index).padStart(12, "0")}`,
          reply_block: null,
        },
        last_activity_at: time,
        replies: [],
      };
    });
    const page = (rows: CommentThreadRow[], remaining: number): CommentThreadPage => {
      const last = rows.at(-1);
      return {
        ...COMMENTS,
        before:
          remaining === 0 || last === undefined
            ? null
            : `${last.last_activity_at},${last.comment.id}`,
        remaining,
        threads: rows,
      };
    };
    const shownOne = page(threads.slice(1, 21), 20);
    const shownTwo = page(threads.slice(21, 41), 0);
    const pushedOne = page(threads.slice(0, 20), 21);
    const pushedTwo = page(threads.slice(20, 40), 1);
    const pushedThree = page(threads.slice(40), 0);
    const third = Promise.withResolvers<void>();
    const asked: string[] = [];
    let thirdFails = true;
    const client = signedInAsReader(
      new QueryClient({
        defaultOptions: {
          queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
        },
      })
    );
    const drawn = drawAt(threadsAt(), client, {
      asks: { ...ASKS, before: null, remaining: 0, threads: [] },
      comments: shownOne,
      commentsNext: async (before) => {
        asked.push(before);
        if (before === pushedOne.before) return pushedTwo;
        if (before === pushedTwo.before) {
          await third.promise;
          return thirdFails ? null : pushedThree;
        }
        return shownTwo;
      },
      messages: { ...MESSAGES, before: null, remaining: 0, threads: [] },
    });
    const user = userEvent.setup();
    const root = threads[0]?.comment;
    if (root === undefined) throw new Error("no thread was made");
    const event = nextEvent(eventShape("comment.created"), BOB, {
      answers: null,
      body: root.body,
      id: root.id,
      reply_to: null,
      thread_logins: [BOB.id],
      thread_root_id: root.id,
    });
    try {
      await pageAll(user);
      expect(
        screen.queryByRole("button", nextNames),
        "All offers rows past its two pages"
      ).toBeNull();
      const paged = rowIds();
      drawn.server.comments = pushedOne;
      drawn.server.events = [event, ...EVENTS];
      deliver(drawn.client, event);
      await waitFor(() =>
        expect(asked, "All read no page past the two it had read").toContain(pushedTwo.before ?? "")
      );
      expect(rowIds(), "the rows drawn moved while the next page was out").toEqual(paged);
      await act(async () => third.resolve());
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      expect(rowIds(), "the failed page took a drawn row away").toEqual(paged);
      expect(
        screen.queryByRole("button", nextNames),
        "the failed page put a row into the number left"
      ).toBeNull();
      thirdFails = false;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() =>
        expect(rowIds(), "the new thread is not drawn above every row").toEqual([root.id, ...paged])
      );
      expect(
        screen.queryByRole("button", nextNames),
        "the last row moved into the number left"
      ).toBeNull();
      expect(
        screen.queryByText(ANSWER_LINES.threads_unreadable),
        "Retry left the failed line"
      ).toBeNull();
    } finally {
      third.resolve();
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
