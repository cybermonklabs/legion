import { describe, expect, test } from "bun:test";
import { NO_ROUTE_RETRY_DELAYS_MS } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { onFakeClock } from "../../../__tests__/fake-clock";
import {
  failTransport,
  received,
  serve,
  serveHeld,
  serveRouterRefusal,
} from "../../../__tests__/fake-server";
import type { AskThreadPage, CommentThreadPage, MessageThreadPage } from "../../../api/types";
import { dashboardRepliesQuery } from "../../dashboard/useWaitingItems";
import { ANSWER_LINES, CONTROL_LABELS, EMPTY_STATE_LINES, THREADS_WORDS } from "../page-words";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import messagesInBody from "./fixtures/messages-in.json";
import { KEY } from "./thread-fixtures";
import { commentThreadsQuery, messageThreadsQuery, threadEventsQuery } from "./thread-reads";
import {
  agentsRead,
  answerThreads,
  drawThreads,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

/**
 * The Threads view over the server's answers captured (`fixtures/README.md`), with a query
 * client: the widths (R2) and load, failure, an older build and empty.
 */

/** The newest thread of All's first pages, the reader's comment: a record a page holds. */
const FIRST = (commentsInBody as unknown as CommentThreadPage).items?.[0]?.id ?? "";

/** The widths the cases read: a desktop's, past R2's 1024 px, and a phone's, below it. */
const DESKTOP_WIDTH = 1440;
const PHONE_WIDTH = 390;

const listPath = threadsAt();
const recordPath = threadsAt(FIRST);

const list = () => document.querySelector("[data-thread-list]");
const record = () => document.querySelector("[data-thread-record]");
const rows = () => document.querySelectorAll("[data-thread-row]");
const backToList = () => screen.queryByRole("button", { name: THREADS_WORDS.back_to_list });

/** The reads of the message-threads route the fake server received: All's, or Agents' where
 *  `agents` holds. */
const messageReads = (agents: boolean) =>
  received({ method: "get", route: "/api/v2/issues/{key}/message-threads" }).filter(
    (request) => agentsRead(request) === agents
  );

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

describe("load, failure, an older build and empty", () => {
  test("while one of All's three first pages is out All draws no row, and its 20 rows once it answers", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const asks = serveHeld("get", "/api/v2/issues/{key}/ask-threads");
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
      await act(async () => asks.release(asksThreadBody as AskThreadPage));
      await waitFor(() => expect(rows().length, "All drew no row once the asks answered").toBe(20));
    } finally {
      asks.release(asksThreadBody as AskThreadPage);
      drawn.done();
      window.restore();
    }
  });

  test("a route that fails draws the page's failed-read line with Retry, which reads that route again", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    // All's messages' page meets a lost connection until the case brings the server back.
    failTransport("get", "/api/v2/issues/{key}/message-threads", "failed fetch", {
      when: (request) => !agentsRead(request),
    });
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
      const before = messageReads(false).length;
      serve("get", "/api/v2/issues/{key}/message-threads", messagesInBody as MessageThreadPage, {
        when: (request) => !agentsRead(request),
      });
      await userEvent.setup().click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(rows().length, "Retry drew no row").toBe(20));
      expect(messageReads(false), "Retry did not read the messages' page once more").toHaveLength(
        before + 1
      );
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a build that answers a thread route no route draws the older-build sentence, and that route is read once", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    // A build older than the page serves no route for the comments' pages: its router answers
    // each attempt `404 NO_ROUTE`, which the client sends again after each of its waits before it
    // rejects with the rolling-release refusal (`isNoRoute`, `api/client.ts`). The waits run on
    // the fake clock, which the case's waits move.
    serveRouterRefusal("get", `/api/v2/issues/${KEY}/comment-threads`, "NO_ROUTE");
    await onFakeClock(async () => {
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
        expect(
          received({ method: "get", route: "/api/v2/issues/{key}/comment-threads" }),
          "the older build's route was read again: more than the attempts of one read"
        ).toHaveLength(NO_ROUTE_RETRY_DELAYS_MS.length + 1);
      } finally {
        drawn.done();
        window.restore();
      }
    });
  });

  test("a choice with no row draws its empty line, and reads its route only once the reader turns it on", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      expect(messageReads(true), "Agents read its route before the reader turned it on").toEqual(
        []
      );
      const agents = screen.getByRole("button", { name: THREADS_WORDS.choices.agents });
      await userEvent.setup().click(agents);
      expect(agents).toHaveAttribute("aria-pressed", "true");
      await screen.findByText(EMPTY_STATE_LINES.threads_agents);
      expect(rows().length, "Agents drew a row of an empty page").toBe(0);
      expect(messageReads(true)).toHaveLength(1);
    } finally {
      drawn.done();
      window.restore();
    }
  });
});
