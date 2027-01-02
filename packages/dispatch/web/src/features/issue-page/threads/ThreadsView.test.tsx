import { describe, expect, spyOn, test } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { movedThreadPage } from "../../../__tests__/comment-fixture";
import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { noAnswer, refusal } from "../../../__tests__/kept-page";
import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import { DispatchQueryClient } from "../../../api/query-client";
import { trackQueryFetches } from "../../../api/query-refresh";
import { pressOfSave, pressSaveStarts } from "../../../components/focus-place";
import { dashboardRepliesQuery } from "../../dashboard/unread-replies";
import { threadEventsQuery } from "../../issue-threads/thread-events";
import { emulateChromiumFocusFixup } from "../chromium-focus-fixup";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DASHBOARD_WORDS,
  EMPTY_STATE_LINES,
  THREADS_WORDS,
} from "../page-words";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentReplyToBody from "./fixtures/comment-reply-to.json";
import commentsBareBody from "./fixtures/comments-bare.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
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
      http.get("/api/v1/issues/:key/comments", ({ request }) => {
        if (new URL(request.url).searchParams.get("person") === "none") {
          return Response.json(
            movedThreadPage(messagesNoneAuthorBody as unknown as MessageThreadPage)
          );
        }
        commentReads += 1;
        return lost ? Response.error() : Response.json(releaseOneFirstPage());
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

  test.each(["all", "mine"] as const)(
    "a refused refresh of the comments in %s takes their rows, says so, and leaves the questions",
    async (chosen) => {
      const window = stubWindow(DESKTOP_WIDTH);
      let refused = false;
      answerThreads();
      answerRequests(
        http.get("/api/v1/issues/:key/comments", ({ request }) => {
          if (new URL(request.url).searchParams.get("person") === "none") {
            return Response.json(
              movedThreadPage(messagesNoneAuthorBody as unknown as MessageThreadPage)
            );
          }
          return refused
            ? Response.json({ error: "no" }, { status: 403 })
            : Response.json(releaseOneFirstPage());
        })
      );
      const client = signedInAsReader(
        new DispatchQueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
      );
      const drawn = drawThreads(listPath, { client });
      const asked = new Set(asksThreadBody.threads.map(({ id }) => id));
      const ids = () => [...rows()].map((row) => row.getAttribute("data-thread-row") ?? "");
      try {
        await waitFor(() => expect(rows().length).toBe(20));
        const name = THREADS_WORDS.choices[chosen];
        await userEvent.setup().click(screen.getByRole("button", { name }));
        await waitFor(() => expect(client.isFetching()).toBe(0));
        const before = ids();
        const questions = before.filter((id) => asked.has(id));
        expect(questions.length).toBeGreaterThan(0);
        expect(questions.length).toBeLessThan(before.length);

        refused = true;
        const { queryKey } = commentThreadsQuery(
          KEY,
          "in",
          chosen === "mine" ? "alice" : undefined
        );
        await act(() => client.refetchQueries({ exact: true, queryKey }));
        await screen.findByText(ANSWER_LINES.threads_unreadable);
        expect(ids().filter((id) => before.includes(id))).toEqual(questions);
        expect(ids().filter((id) => !asked.has(id))).toEqual([]);
      } finally {
        drawn.done();
        window.restore();
      }
    }
  );

  test("a failed refresh of the thread list stays visible after Show the next 20 loads, and Retry reads its first page", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const user = userEvent.setup();
    const asked: (string | undefined)[] = [];
    let lost = false;
    const first = commentsInBody as unknown as CommentThreadPage;
    const next = commentsInBeforeBody as unknown as CommentThreadPage;
    const read = spyOn(api, "listCommentThreads").mockImplementation(async (_key, page) => {
      asked.push(page?.before);
      if (page?.before !== undefined) return next;
      if (lost) throw noAnswer();
      return first;
    });
    answerThreads({
      asks: () => ({ ...asksThreadBody, before: null, remaining: 0, threads: [] }),
    });
    const client = signedInAsReader(
      new DispatchQueryClient({ defaultOptions: { queries: { retryDelay: 0 } } })
    );
    const drawn = drawThreads(listPath, { client });
    const line = () =>
      screen.queryByText("Could not refresh this issue. Showing what was last loaded.");
    try {
      await waitFor(() => expect(rows().length).toBe(20));
      lost = true;
      await act(() => client.refetchQueries({ queryKey: commentThreadsQuery(KEY, "in").queryKey }));
      await waitFor(() => expect(line()).not.toBeNull());
      expect(rows().length).toBe(20);
      expect(screen.queryByText(ANSWER_LINES.threads_unreadable)).toBeNull();
      lost = false;
      await user.click(
        screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_twenty}`) })
      );
      await waitFor(() => expect(rows().length).toBeGreaterThan(20));
      expect(line()).not.toBeNull();
      const before = asked.length;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(line()).toBeNull());
      expect(asked.slice(before)).toEqual([undefined, first.before ?? undefined]);
      expect(rows().length).toBeGreaterThan(20);
    } finally {
      drawn.done();
      client.clear();
      read.mockRestore();
      window.restore();
    }
  });

  test("a refused Show the next 20 keeps the threads on screen, and its Retry reads only the next page", async () => {
    const window = stubWindow(DESKTOP_WIDTH);
    const user = userEvent.setup();
    const asked: (string | undefined)[] = [];
    let refused = true;
    const first = commentsInBody as unknown as CommentThreadPage;
    const next = commentsInBeforeBody as unknown as CommentThreadPage;
    const read = spyOn(api, "listCommentThreads").mockImplementation(async (_key, page) => {
      asked.push(page?.before);
      if (page?.before === undefined) return first;
      if (refused) throw refusal();
      return next;
    });
    answerThreads({
      asks: () => ({ ...asksThreadBody, before: null, remaining: 0, threads: [] }),
    });
    const client = signedInAsReader(
      new DispatchQueryClient({ defaultOptions: { queries: { retryDelay: 0 } } })
    );
    const drawn = drawThreads(listPath, { client });
    try {
      await waitFor(() => expect(rows().length).toBe(20));
      const before = rows();
      await user.click(
        screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_twenty}`) })
      );
      const retry = await screen.findByRole("button", { name: CONTROL_LABELS.retry });
      expect(rows()).toEqual(before);
      await act(() => client.refetchQueries({ queryKey: commentThreadsQuery(KEY, "in").queryKey }));
      expect(rows()).toEqual(before);
      refused = false;
      const reads = asked.length;
      if (retry.isConnected) await user.click(retry);
      await waitFor(() => expect(rows().length).toBeGreaterThan(20));
      expect(asked.slice(reads)).toEqual([first.before ?? undefined]);
    } finally {
      drawn.done();
      client.clear();
      read.mockRestore();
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

const REFUSED_LANDINGS = [
  { lands: THREADS_WORDS.new_thread, reads: 403, width: DESKTOP_WIDTH },
  { lands: THREADS_WORDS.back_to_list, reads: 403, width: PHONE_WIDTH },
  { lands: CONTROL_LABELS.retry, reads: 503, width: DESKTOP_WIDTH },
  { lands: CONTROL_LABELS.retry, reads: 503, width: PHONE_WIDTH },
];

describe("an open thread whose list Dispatch answers no more", () => {
  const editControl = () => screen.findByRole("button", { name: CONTROL_LABELS.edit });
  const open = async (width: number, saves: boolean, path = recordPath, find = editControl) => {
    const window = stubWindow(width);
    const stopFocusFixup = emulateChromiumFocusFixup();
    answerThreads();
    const client = signedInAsReader(
      new DispatchQueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    );
    trackQueryFetches(client);
    const drawn = drawThreads(path, { client });
    const restore = () => {
      drawn.done();
      client.clear();
      stopFocusFixup();
      window.restore();
    };
    const control = await find();
    await act(afterFrameAndTasks);
    if (saves) {
      const lands = pressSaveStarts(pressOfSave());
      act(() => lands(true));
    }
    act(() => control.focus());
    const readAgain = async (list: number, reads: number) => {
      const answers = (status: number) => () => Response.json({ error: "no" }, { status });
      answerRequests(
        http.get("/api/v1/issues/:key/comments", answers(list)),
        ...["asks/:id", "comments/:id", "messages/:id", "messages/:id/thread"].map((read) =>
          http.get(`/api/v1/${read}`, answers(reads))
        )
      );
      await act(async () => {
        await client.refetchQueries({ queryKey: commentThreadsQuery(KEY, "in").queryKey });
      });
    };
    return { control, readAgain, restore };
  };
  const focused = () =>
    document.activeElement === document.body
      ? "the page body"
      : document.activeElement?.textContent;

  test.each(REFUSED_LANDINGS)(
    "hands the focus on to $lands at $width px where its own reads get $reads after a save, and moves no focus with none",
    async ({ lands, reads, width }) => {
      for (const saves of [false, true]) {
        const page = await open(width, saves);
        try {
          await page.readAgain(403, reads);
          await waitFor(() => expect(record()).toBeNull());
          await act(afterFrameAndTasks);
          expect(
            screen.getByText(
              reads === 403 ? ANSWER_LINES.threads_not_found : ANSWER_LINES.threads_unreadable,
              { selector: "[data-thread-main] *" }
            )
          ).toBeVisible();
          expect(focused()).toBe(saves ? lands : "the page body");
        } finally {
          page.restore();
        }
      }
    }
  );

  test("hands the focus of its row in Waiting on me to the line of its own refused read after a save, and moves no focus with none", async () => {
    const waiting = repliesUnreadBody.rows.find(({ kind }) => kind === "comment")?.thread_id;
    const rowLink = async () => {
      answerRequests(
        http.get(`/api/v1/comments/${commentReplyToBody.comment.id}`, () =>
          Response.json(commentReplyToBody)
        )
      );
      await waitFor(() => expect(rows().length).toBe(20));
      const choice = screen.getByRole("button", { name: THREADS_WORDS.choices.waiting });
      await userEvent.setup().click(choice);
      return waitFor(() => {
        const link = document.querySelector<HTMLElement>(
          `[data-thread-list] a[href="${threadsAt(waiting)}"]`
        );
        if (link === null) throw new Error("Waiting on me drew no row of the comment");
        return link;
      });
    };
    for (const saves of [false, true]) {
      const page = await open(DESKTOP_WIDTH, saves, listPath, rowLink);
      try {
        await page.readAgain(403, 403);
        await waitFor(() => expect(page.control.isConnected).toBe(false));
        await act(afterFrameAndTasks);
        expect(focused()).toBe(saves ? CONTROL_LABELS.retry : "the page body");
      } finally {
        page.restore();
      }
    }
  });

  test.each([DESKTOP_WIDTH, PHONE_WIDTH])(
    "keeps the thread and its focus at %i px where the list gets no answer after a save",
    async (width) => {
      const page = await open(width, true);
      try {
        await page.readAgain(503, 503);
        await act(afterFrameAndTasks);
        expect(record()).not.toBeNull();
        expect(document.activeElement).toBe(page.control);
      } finally {
        page.restore();
      }
    }
  );
});
