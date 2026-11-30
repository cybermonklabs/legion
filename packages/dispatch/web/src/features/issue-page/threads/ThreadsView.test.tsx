import { describe, expect, test } from "bun:test";
import type { CommentThreadPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { dashboardRepliesQuery } from "../../dashboard/useWaitingItems";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DASHBOARD_WORDS,
  EMPTY_STATE_LINES,
  THREADS_WORDS,
} from "../page-words";
import { VIEW_LOADING } from "../view-loading-line";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsBareBody from "./fixtures/comments-bare.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import eventsBody from "./fixtures/events.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import {
  askThreadsQuery,
  commentThreadsQuery,
  messageThreadsQuery,
  threadEventsQuery,
} from "./thread-reads";
import { answerThreads, drawThreads, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

/**
 * The Threads view over the server's answers captured at the stack base (`fixtures/README.md`),
 * with a query client: the widths (R2) and load, failure, an older build and empty.
 */

/** The newest thread of All's first pages, the reader's comment: a record a page holds. */
const FIRST = (commentsInBody as unknown as CommentThreadPage).threads?.[0]?.comment.id ?? "";

/** The widths the cases read: a desktop's, past R2's 1024 px, and a phone's, below it. */
const DESKTOP_WIDTH = 1440;
const PHONE_WIDTH = 390;

const listPath = threadsAt();
const recordPath = threadsAt(FIRST);

const list = () => document.querySelector("[data-thread-list]");
const record = () => document.querySelector("[data-thread-record]");
const rows = () => document.querySelectorAll("[data-thread-row]");
const backToList = () => screen.queryByRole("button", { name: THREADS_WORDS.back_to_list });

describe("the widths (R2)", () => {
  test("at 1440 px the list and the opened record stand side by side", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const drawn = drawThreads(recordPath);
    try {
      await waitFor(() => expect(record(), "no record opened at 1440 px").not.toBeNull());
      expect(record()).toHaveAttribute("data-thread-record", FIRST);
      expect(list(), "the list leaves when a record opens at 1440 px").not.toBeNull();
      expect(rows().length, "the list draws no row beside the record").toBeGreaterThan(0);
      expect(
        document.querySelector("[data-thread-main]")?.contains(record() ?? null),
        "the record is not in the main column"
      ).toBe(true);
      expect(backToList(), "the control back to the list stands at 1440 px").toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("at 390 px with no record the list stands alone", async () => {
    const window = stubWindow(PHONE_WIDTH);
    answerThreads();
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows().length, "the list draws no row at 390 px").toBe(20));
      expect(
        document.querySelector("[data-thread-main]"),
        "the main column stands beside the list at 390 px"
      ).toBeNull();
      expect(
        screen.queryByText(EMPTY_STATE_LINES.threads_none_open),
        "the main column's line stands at 390 px"
      ).toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("at 390 px an opened record stands alone with the control back to the list, which returns to it", async () => {
    const window = stubWindow(PHONE_WIDTH);
    answerThreads();
    const drawn = drawThreads(recordPath);
    try {
      await waitFor(() => expect(record(), "no record opened at 390 px").not.toBeNull());
      expect(list(), "the list and the record both stand at 390 px").toBeNull();
      const back = backToList();
      expect(back, "an opened record draws no control back to the list").not.toBeNull();
      if (back !== null) await userEvent.setup().click(back);
      await waitFor(() => expect(rows().length, "the list did not return").toBe(20));
      expect(drawn.address()).toBe(listPath);
      expect(record(), "the record stays open once the list returns").toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a record open at 1440 px stands alone once the window narrows to 390 px, and beside the list once it widens again", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const drawn = drawThreads(recordPath);
    try {
      await waitFor(() => expect(record(), "no record opened at 1440 px").not.toBeNull());
      expect(list()).not.toBeNull();
      window.resize(PHONE_WIDTH);
      expect(record(), "the record leaves as the window narrows").not.toBeNull();
      expect(list(), "the list stands beside the record at 390 px").toBeNull();
      expect(backToList(), "no control back to the list at 390 px").not.toBeNull();
      window.resize(DESKTOP_WIDTH);
      expect(record(), "the record leaves as the window widens").not.toBeNull();
      expect(list(), "the list does not return beside the record at 1440 px").not.toBeNull();
      expect(rows().length).toBe(20);
      expect(backToList(), "the control back to the list stays at 1440 px").toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });
});

/** Each status line the list draws while its reads are out (`ViewLoadingLine`,
 *  dispatch://INFRA-6626 R3). */
const loadingLines = () => [...(list()?.querySelectorAll<HTMLElement>(VIEW_LOADING) ?? [])];

/** The words of each status line the list draws. */
const loadingWords = () => loadingLines().map((line) => line.textContent);

/** Fails unless the list draws the one status line that says it loads the threads, a status the
 *  screen reader says, in the place of its rows, and no row. */
function expectLoading(message: string): void {
  expect(loadingWords(), message).toEqual(["Loading the threads…"]);
  expect(loadingLines()[0]).toHaveAttribute("role", "status");
  expect(rows().length, "the list drew rows with a read out").toBe(0);
}

/** The keys of the reads Threads draws its rows and their marks from. */
const READS = {
  asks: askThreadsQuery(KEY).queryKey,
  comments: commentThreadsQuery(KEY).queryKey,
  events: threadEventsQuery(KEY).queryKey,
  messages: messageThreadsQuery(KEY, "in").queryKey,
  replies: dashboardRepliesQuery(KEY).queryKey,
  state: ["user-state"],
} as const;

/** Waits until each of `reads` has answered. */
async function answered(client: QueryClient, reads: readonly (keyof typeof READS)[]) {
  await waitFor(() => {
    for (const read of reads) {
      expect(client.getQueryData(READS[read]), `the ${read} read is out`).toBeDefined();
    }
  });
}

/** Holds every answer of the route `path` with `body` until the case lets it go. */
function holdRoute(path: string, body: unknown) {
  const gate = Promise.withResolvers<void>();
  answerRequests(
    http.get(path, async () => {
      await gate.promise;
      return Response.json(body);
    })
  );
  return gate;
}

describe("load, failure, an older build and empty", () => {
  test("while one of All's three first pages is out All draws no row, and its 20 rows once it answers", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const asks = Promise.withResolvers<void>();
    answerThreads();
    answerRequests(
      http.get("/api/v1/issues/:key/asks", async () => {
        await asks.promise;
        return Response.json(asksThreadBody);
      })
    );
    const drawn = drawThreads(listPath);
    try {
      const { client } = drawn;
      await waitFor(() => {
        for (const queryKey of [
          commentThreadsQuery(KEY).queryKey,
          messageThreadsQuery(KEY, "in").queryKey,
          threadEventsQuery(KEY).queryKey,
          dashboardRepliesQuery(KEY).queryKey,
          ["user-state"],
        ]) {
          expect(client.getQueryData(queryKey), `${JSON.stringify(queryKey)} is out`).toBeDefined();
        }
      });
      expect(rows().length, "All drew rows with the asks' page out").toBe(0);
      await act(async () => asks.resolve());
      await waitFor(() => expect(rows().length, "All drew no row once the asks answered").toBe(20));
    } finally {
      asks.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("a route that fails draws the page's failed-read line with Retry, which reads that route again", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    let lost = true;
    let messageReads = 0;
    answerThreads();
    answerRequests(
      http.get("/api/v1/issues/:key/messages", ({ request }) => {
        if (new URL(request.url).searchParams.get("person") === "none") {
          return Response.json(messagesNoneAuthorBody);
        }
        messageReads += 1;
        return lost ? Response.error() : Response.json(messagesInBody);
      })
    );
    const client = signedInAsReader(
      new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    );
    const drawn = drawThreads(listPath, { client });
    try {
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(rows().length, "All drew rows with the messages' page failed").toBe(0);
      expect(
        screen.queryByText(EMPTY_STATE_LINES.threads),
        "All drew its empty line with a read failed"
      ).toBeNull();
      const before = messageReads;
      lost = false;
      await userEvent.setup().click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(rows().length, "Retry drew no row").toBe(20));
      expect(messageReads, "Retry did not read the messages' page once more").toBe(before + 1);
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a build that answers a route's bare list draws the older-build sentence, and that route is read once", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const sent = answerThreads({ comments: () => commentsBareBody });
    const drawn = drawThreads(listPath);
    try {
      await screen.findByText(ANSWER_LINES.threads_older_build);
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(rows().length, "All drew rows with an older build's answer").toBe(0);
      expect(
        screen.queryByRole("button", { name: CONTROL_LABELS.retry }),
        "the older build's answer draws a Retry"
      ).toBeNull();
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
      expect(sent.comments, "the older build's route was read again").toBe(1);
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a choice with no row draws its empty line, and reads its route only once the reader turns it on", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const sent = answerThreads();
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      expect(sent.agents, "Agents read its route before the reader turned it on").toBe(0);
      const agents = screen.getByRole("button", { name: THREADS_WORDS.choices.agents });
      await userEvent.setup().click(agents);
      expect(agents).toHaveAttribute("aria-pressed", "true");
      await screen.findByText(EMPTY_STATE_LINES.threads_agents);
      expect(rows().length, "Agents drew a row of an empty page").toBe(0);
      expect(sent.agents).toBe(1);
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("while a page of All's rows read is out, Threads says it loads the threads, and draws its 20 rows once it answers", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const asks = holdRoute("/api/v1/issues/:key/asks", asksThreadBody);
    const drawn = drawThreads(listPath);
    try {
      await answered(drawn.client, ["comments", "messages", "events", "replies", "state"]);
      expectLoading("Threads says nothing while the asks' page is out");
      await act(async () => asks.resolve());
      await waitFor(() => expect(rows().length, "All drew no row once the asks answered").toBe(20));
      expect(loadingWords(), "the status line stays beside the rows").toEqual([]);
    } finally {
      asks.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("while the marks read is out, Threads says it loads the threads, and draws its rows once it answers", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const events = holdRoute("/api/v1/issues/:key/events", eventsBody);
    const drawn = drawThreads(listPath);
    try {
      await answered(drawn.client, ["comments", "messages", "asks", "replies", "state"]);
      expectLoading("Threads says nothing while the events read is out");
      await act(async () => events.resolve());
      await waitFor(() =>
        expect(rows().length, "All drew no row once the marks answered").toBe(20)
      );
      expect(loadingWords(), "the status line stays beside the rows").toEqual([]);
    } finally {
      events.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("while both reads are out, Threads draws one status line", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const asks = holdRoute("/api/v1/issues/:key/asks", asksThreadBody);
    const events = holdRoute("/api/v1/issues/:key/events", eventsBody);
    const drawn = drawThreads(listPath);
    try {
      await answered(drawn.client, ["comments", "messages", "replies", "state"]);
      expectLoading("Threads draws other than one status line while both reads are out");
    } finally {
      asks.resolve();
      events.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("once both reads answer with a list, the status line gives way to the rows", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const asks = holdRoute("/api/v1/issues/:key/asks", asksThreadBody);
    const events = holdRoute("/api/v1/issues/:key/events", eventsBody);
    const drawn = drawThreads(listPath);
    try {
      await answered(drawn.client, ["comments", "messages", "replies", "state"]);
      expectLoading("Threads draws no status line while both reads are out");
      await act(async () => {
        asks.resolve();
        events.resolve();
      });
      await waitFor(() => expect(rows().length, "All drew no row once both answered").toBe(20));
      expect(loadingWords(), "the status line stays beside the rows").toEqual([]);
    } finally {
      asks.resolve();
      events.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("once both reads answer empty, the status line gives way to the choice's empty line", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const events = holdRoute("/api/v1/issues/:key/events", eventsBody);
    // Agents' one page holds no thread (`messages-none-author.json`), and is held as well.
    const agents = Promise.withResolvers<void>();
    let agentsReads = 0;
    answerRequests(
      http.get("/api/v1/issues/:key/messages", async ({ request }) => {
        if (new URL(request.url).searchParams.get("person") !== "none") {
          return Response.json(messagesInBody);
        }
        agentsReads += 1;
        await agents.promise;
        return Response.json(messagesNoneAuthorBody);
      })
    );
    const drawn = drawThreads(listPath);
    try {
      await answered(drawn.client, ["comments", "messages", "asks", "replies", "state"]);
      await userEvent
        .setup()
        .click(screen.getByRole("button", { name: THREADS_WORDS.choices.agents }));
      await waitFor(() => expect(agentsReads, "Agents read no page").toBe(1));
      expectLoading("Threads says nothing while Agents' page and the marks are out");
      await act(async () => {
        agents.resolve();
        events.resolve();
      });
      await screen.findByText(EMPTY_STATE_LINES.threads_agents);
      expect(loadingWords(), "the status line stands beside the choice's empty line").toEqual([]);
    } finally {
      agents.resolve();
      events.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("a read that failed draws its failed line and Retry and no status line", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    answerRequests(
      http.get("/api/v1/issues/:key/messages", ({ request }) =>
        new URL(request.url).searchParams.get("person") === "none"
          ? Response.json(messagesNoneAuthorBody)
          : Response.error()
      )
    );
    const client = signedInAsReader(
      new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    );
    const drawn = drawThreads(listPath, { client });
    try {
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(loadingWords(), "a status line stands beside the failed line").toEqual([]);
      expect(screen.getByRole("button", { name: CONTROL_LABELS.retry })).toBeTruthy();
      expect(rows().length, "All drew rows with the messages' page failed").toBe(0);
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("rows drawn stay drawn, with no status line, while the reads are read again", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const again = Promise.withResolvers<void>();
    let holding = false;
    let asksReads = 0;
    answerRequests(
      http.get("/api/v1/issues/:key/asks", async () => {
        asksReads += 1;
        if (holding) await again.promise;
        return Response.json(asksThreadBody);
      })
    );
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      holding = true;
      const before = asksReads;
      act(() => {
        for (const queryKey of [READS.comments, READS.messages, READS.asks]) {
          void drawn.client.invalidateQueries({ queryKey });
        }
      });
      await waitFor(() => expect(asksReads, "the asks' page was not read again").toBe(before + 1));
      expect(rows().length, "the rows are gone while the reads are read again").toBe(20);
      expect(loadingWords(), "a status line stands while the reads are read again").toEqual([]);
      await act(async () => again.resolve());
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(rows().length).toBe(20);
    } finally {
      again.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("rows drawn stay drawn, with no status line, while a next page is read", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const next = Promise.withResolvers<void>();
    let nextReads = 0;
    answerRequests(
      http.get("/api/v1/issues/:key/comments", async ({ request }) => {
        if (!new URL(request.url).searchParams.has("before")) return Response.json(commentsInBody);
        nextReads += 1;
        await next.promise;
        return Response.json(commentsInBeforeBody);
      })
    );
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await userEvent
        .setup()
        .click(screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_twenty}`) }));
      await waitFor(() => expect(nextReads, "the next page was not read").toBe(1));
      expect(rows().length, "the rows are gone while the next page is read").toBe(20);
      expect(loadingWords(), "a status line stands while the next page is read").toEqual([]);
      await act(async () => next.resolve());
      await waitFor(() => expect(rows().length, "the next page drew no rows").toBe(40));
    } finally {
      next.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("an older build's answer draws its sentence and no status line", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads({ comments: () => commentsBareBody });
    const drawn = drawThreads(listPath);
    try {
      await screen.findByText(ANSWER_LINES.threads_older_build);
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(loadingWords(), "a status line stands beside the older build's sentence").toEqual([]);
      expect(rows().length, "All drew rows with an older build's answer").toBe(0);
    } finally {
      drawn.done();
      window.restore();
    }
  });
});
