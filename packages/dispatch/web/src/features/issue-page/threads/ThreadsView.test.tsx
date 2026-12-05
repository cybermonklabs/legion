import { describe, expect, spyOn, test } from "bun:test";
import type { CommentThreadPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { newQueryClient, signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import type { MyRepliesResponse } from "../../../api/types";
import { dashboardRepliesQuery, isDaemon } from "../../dashboard/useWaitingItems";
import { parseIssuePath } from "../../refs/page-routes";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  FILTER_SIGNAL_WORDS,
  THREADS_WORDS,
} from "../page-words";
import { ProvidersSlot } from "../slots/providers";
import { StageSlot } from "../slots/stage";
import { AppProviders, stubReads } from "../slots/stage-fixtures";
import { ViewRowSlot } from "../slots/view-row";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsBareBody from "./fixtures/comments-bare.json";
import commentsInBody from "./fixtures/comments-in.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { commentThreadsQuery, messageThreadsQuery, threadEventsQuery } from "./thread-reads";
import {
  answerThreads,
  drawThreads,
  ISSUE,
  KEY,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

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
});

/** The page's view row over its stage at the address the router holds, under the page's own
 *  providers, as the page's root draws them (`IssueOutlinePage.tsx`). */
function Page(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <ViewRowSlot issue={ISSUE} route={route} />
      <StageSlot issue={ISSUE} route={route} />
    </ProvidersSlot>
  );
}

// Root R37, version 194: Threads' view draws one header line at its top, "N with new replies to
// you", from the number of the rows of Waiting on me that the Threads control of the view row
// draws (`useWaitingRead`, one read for both). The words left the control, which draws its name
// and its count alone. Like the control, the header draws no count at 0.
describe("the header line (root R37, version 194)", () => {
  const header = () => document.querySelector("[data-view-header]");

  test("Threads draws one line of the number of the reader's unread threads that wait on them, in words with their unit, over the two columns", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const drawn = drawThreads(listPath);
    try {
      // The captured read holds six unread threads, one of them the Legion daemon's, which
      // Waiting on me leaves out.
      expect(repliesUnreadBody.rows).toHaveLength(6);
      await waitFor(() =>
        expect(header()?.textContent, "Threads drew no header line").toBe(
          `5 ${FILTER_SIGNAL_WORDS.new_replies}`
        )
      );
      expect(document.querySelectorAll("[data-view-header]")).toHaveLength(1);
      await waitFor(() => expect(rows().length, "the list draws no row").toBeGreaterThan(0));
      expect(
        (header()?.compareDocumentPosition(list() ?? document.body) ?? 0) &
          Node.DOCUMENT_POSITION_FOLLOWING,
        "the header is not above the list"
      ).not.toBe(0);
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("Threads draws no header line where no thread waits on the reader", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    answerRequests(
      http.get("/api/v1/me/replies", () =>
        Response.json({ ...repliesUnreadBody, rows: [], total: 0 })
      )
    );
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows().length, "the list draws no row").toBeGreaterThan(0));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(header(), "Threads drew a header line at 0").toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  // The page's one watcher of the waiting read (`WaitingReadProvider`), which the page's providers
  // draw over the view row and the stage, answers both the Threads control and the header line:
  // the two draw one number, and still do as the read answers another, and the header line opens
  // no watcher of its own, whose options, setup and first result a press of Threads paid for.
  // Threads' list keeps its own, which reads Waiting on me's rows and not their number alone
  // (`useThreadLists`).
  test("the header line and the view row's Threads control draw one count, from the page's one watcher of the read", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const stubs = [...stubReads(), spyOn(api, "listAgents").mockResolvedValue([])];
    answerThreads();
    const client = signedInAsReader(newQueryClient());
    const view = render(
      <MemoryRouter initialEntries={[listPath]}>
        <AppProviders client={client}>
          <Page />
        </AppProviders>
      </MemoryRouter>
    );
    // The header line's words and the Threads control's count, as the page draws them now.
    const counts = () => [
      header()?.textContent,
      view.container.querySelector('[data-preset-count="threads"]')?.textContent,
    ];
    try {
      await waitFor(() =>
        expect(counts(), "the header line and the Threads control drew no count").toEqual([
          `5 ${FILTER_SIGNAL_WORDS.new_replies}`,
          "5",
        ])
      );
      expect(
        client
          .getQueryCache()
          .find({ exact: true, queryKey: dashboardRepliesQuery(KEY).queryKey })
          ?.getObserversCount(),
        "the waiting read has a watcher beside the page's one and the list's own"
      ).toBe(2);
      // The read answers again with two of the threads that wait on the reader.
      const unread = repliesUnreadBody as unknown as MyRepliesResponse;
      const waiting = (unread.rows ?? []).filter(
        (row) => !isDaemon(row.root_author, ISSUE.project)
      );
      act(() => {
        client.setQueryData(dashboardRepliesQuery(KEY).queryKey, {
          ...unread,
          rows: waiting.slice(0, 2),
          total: 2,
        });
      });
      expect(counts(), "the header line and the Threads control drew two numbers").toEqual([
        `2 ${FILTER_SIGNAL_WORDS.new_replies}`,
        "2",
      ]);
    } finally {
      view.unmount();
      for (const stub of stubs) stub.mockRestore();
      window.restore();
    }
  });
});
