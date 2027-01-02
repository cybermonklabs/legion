import { describe, expect, test } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { commentThreadsAnswer, movedThreadPage } from "../../../__tests__/comment-fixture";
import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { dashboardRepliesQuery } from "../../dashboard/unread-replies";
import { threadEventsQuery } from "../../issue-threads/thread-events";
import { ANSWER_LINES, CONTROL_LABELS, EMPTY_STATE_LINES, THREADS_WORDS } from "../page-words";
import asksBareBody from "./fixtures/asks-bare.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import { commentThreadsQuery } from "./thread-reads";
import {
  answerThreads,
  drawThreads,
  KEY,
  releaseOneFirstPage,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

const FIRST = (commentsInBody as unknown as CommentThreadPage).threads?.[0]?.comment.id ?? "";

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

  test("at 390 px the control back to the list gives the focus to the entry of the thread it leaves", async () => {
    const window = stubWindow(PHONE_WIDTH);
    answerThreads();
    const drawn = drawThreads(recordPath);
    try {
      await waitFor(() => expect(record(), "no record opened at 390 px").not.toBeNull());
      const back = backToList();
      if (back !== null) await userEvent.setup().click(back);
      await waitFor(() => expect(rows().length, "the list did not return").toBe(20));
      expect(
        document.activeElement?.closest("[data-thread-row]")?.getAttribute("data-thread-row")
      ).toBe(FIRST);
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("at 390 px the control back to the list gives the focus to the entry that was pressed in the list", async () => {
    const user = userEvent.setup();
    const window = stubWindow(PHONE_WIDTH);
    answerThreads();
    const drawn = drawThreads(listPath);
    try {
      await waitFor(() => expect(rows().length, "the list draws no row at 390 px").toBe(20));
      const pressed = rows()[2];
      const link = pressed?.querySelector("a");
      if (link == null) throw new Error("the third row has no link");
      await user.click(link);
      await waitFor(() => expect(record(), "the pressed row opens no record").not.toBeNull());
      const back = backToList();
      if (back !== null) await user.click(back);
      await waitFor(() => expect(rows().length, "the list did not return").toBe(20));
      expect(
        document.activeElement?.closest("[data-thread-row]")?.getAttribute("data-thread-row")
      ).toBe(pressed?.getAttribute("data-thread-row") ?? "");
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("at 390 px the control back to the list gives the focus to New thread after a new thread left unsent", async () => {
    const user = userEvent.setup();
    const window = stubWindow(PHONE_WIDTH);
    answerThreads();
    const drawn = drawThreads(listPath);
    const newThread = () => screen.getByRole("button", { name: THREADS_WORDS.new_thread });
    try {
      await waitFor(() => expect(rows().length, "the list draws no row at 390 px").toBe(20));
      await user.click(newThread());
      const back = backToList();
      expect(back, "a new thread draws no control back to the list").not.toBeNull();
      if (back !== null) await user.click(back);
      expect(newThread()).toHaveFocus();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("Escape on an opened record gives the focus to its entry in the list", async () => {
    const user = userEvent.setup();
    const window = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const drawn = drawThreads(recordPath);
    try {
      await waitFor(() => expect(record(), "no record opened at 1440 px").not.toBeNull());
      const reply = document.querySelector<HTMLElement>("[data-thread-record] [data-entry-reply]");
      await act(async () => reply?.focus());
      expect(reply).toHaveFocus();
      await user.keyboard("{Escape}");
      await waitFor(() => expect(record(), "Escape does not close the record").toBeNull());
      expect(
        document.activeElement?.closest("[data-thread-row]")?.getAttribute("data-thread-row")
      ).toBe(FIRST);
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
          commentThreadsQuery(KEY, "in").queryKey,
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
    let commentReads = 0;
    answerThreads();
    answerRequests(
      http.get("/api/v2/issues/:key/comment-threads", ({ request }) => {
        if (new URL(request.url).searchParams.get("person") === "none") {
          return Response.json(
            commentThreadsAnswer(
              movedThreadPage(messagesNoneAuthorBody as unknown as MessageThreadPage)
            )
          );
        }
        commentReads += 1;
        return lost ? Response.error() : Response.json(commentThreadsAnswer(releaseOneFirstPage()));
      })
    );
    const client = signedInAsReader(
      new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    );
    const drawn = drawThreads(listPath, { client });
    try {
      await screen.findByText(ANSWER_LINES.threads_unreadable);
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(rows().length, "All drew rows with the comments' page failed").toBe(0);
      expect(
        screen.queryByText(EMPTY_STATE_LINES.threads),
        "All drew its empty line with a read failed"
      ).toBeNull();
      const before = commentReads;
      lost = false;
      await userEvent.setup().click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(rows().length, "Retry drew no row").toBe(20));
      expect(commentReads, "Retry did not read the comments' page once more").toBe(before + 1);
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a build that answers a route's bare list draws the older-build sentence, and that route is read once", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const sent = answerThreads({ asks: () => asksBareBody });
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
      expect(sent.asks, "the older build's route was read again").toBe(1);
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
