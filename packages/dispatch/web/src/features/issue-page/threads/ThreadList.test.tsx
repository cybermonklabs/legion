import { expect, spyOn, test } from "bun:test";
import type { CommentThreadRow } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import asksBody from "./fixtures/asks-thread.json";
import commentsBody from "./fixtures/comments-in.json";
import messagesBody from "./fixtures/messages-in.json";
import {
  answerThreads,
  drawThreads,
  stubColumn,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

/** The ids of the records the reader sees, rather than records merely held in the query cache. */
function rowIds(): string[] {
  return [...document.querySelectorAll("[data-thread-row]")].map(
    (row) => row.getAttribute("data-thread-row") ?? ""
  );
}

for (const q of ["", "ship"]) {
  test(`the ${q === "" ? "list" : "search"} page has one refusal and Retry when all three routes fail, and Retry reads all three`, async () => {
    const window = stubWindow(1440);
    answerThreads();
    let failed = true;
    const requests = new Map<string, number>();
    const bodies: Readonly<Record<string, unknown>> = {
      asks: asksBody,
      comments: commentsBody,
      messages: messagesBody,
    };
    answerRequests(
      http.get(/\/api\/v1\/issues\/[^/]+\/(comments|messages|asks)$/, ({ request }) => {
        const route = new URL(request.url).pathname.split("/").at(-1) ?? "";
        requests.set(route, (requests.get(route) ?? 0) + 1);
        return failed
          ? Response.json({ code: "INTERNAL", error: "The read failed." }, { status: 500 })
          : Response.json(bodies[route]);
      })
    );
    const client = signedInAsReader(
      new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    );
    const query = new URLSearchParams({ choice: "all", ...(q === "" ? {} : { q }) });
    const drawn = drawThreads(`${threadsAt()}?${query}`, { client });
    const message =
      q === "" ? ANSWER_LINES.threads_unreadable : ANSWER_LINES.threads_search_unreadable;
    try {
      await screen.findByText(message);
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(screen.getAllByText(message)).toHaveLength(1);
      expect(screen.getAllByRole("button", { name: CONTROL_LABELS.retry })).toHaveLength(1);
      expect(screen.getByRole("button", { name: CONTROL_LABELS.retry })).toHaveClass(
        "ds-control",
        "h-7",
        "pointer-coarse:h-9",
        "text-sm"
      );
      const before = new Map(requests);
      failed = false;
      await userEvent.setup().click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(rowIds()).toHaveLength(20));
      expect(screen.queryByText(message)).toBeNull();
      for (const route of ["comments", "messages", "asks"]) {
        expect(requests.get(route), `${route} was not retried once`).toBe(
          (before.get(route) ?? 0) + 1
        );
      }
    } finally {
      drawn.done();
      window.restore();
    }
  });
}

// SF-7: the route can filter by one author only. Mine + With must read all Mine pages before
// counting their intersection; an unmatched first route page is not an empty filtered list.
test("Mine with With counts every match beyond the first route pages and pages only the exact intersection", async () => {
  const window = stubWindow(1440);
  answerThreads();
  const root = commentsBody.threads[0]?.comment;
  if (root === undefined) throw new Error("The comments fixture holds no root.");
  const threads = Array.from({ length: 65 }, (_, index): CommentThreadRow => {
    const comment: CommentThreadRow["comment"] = {
      ...root,
      author: { id: index >= 45 && index < 60 ? "carol" : "alice", kind: "user" },
      body: `Thread ${index + 1}.`,
      created_at: new Date(Date.UTC(2026, 0, 1, 0, 65 - index)).toISOString(),
      id: `10000000-0000-4000-8000-${String(index + 1).padStart(12, "0")}`,
    };
    const withBob = index >= 20 && (index < 40 || index >= 45);
    return {
      comment,
      last_activity_at: comment.created_at,
      replies: withBob
        ? [
            {
              ...comment,
              author: { id: "bob", kind: "user" },
              body: "A reply from Bob.",
              id: `20000000-0000-4000-8000-${String(index + 1).padStart(12, "0")}`,
              reply_to: comment.id,
            },
          ]
        : [],
    };
  });
  const mineReads: string[] = [];
  const lastPage = Promise.withResolvers<void>();
  answerRequests(
    http.get("/api/v1/issues/:key/comments", async ({ request }) => {
      const query = new URL(request.url).searchParams;
      const author = query.get("author");
      const matching = threads.filter(
        (thread) =>
          thread.comment.author.id === author ||
          (thread.replies ?? []).some((reply) => reply.author.id === author)
      );
      const before = query.get("before") ?? "0";
      const start = Number(before);
      if (author === "alice") {
        mineReads.push(before);
        if (start === 40) await lastPage.promise;
      }
      return Response.json({
        before: start + 20 < matching.length ? String(start + 20) : null,
        remaining: Math.max(0, matching.length - start - 20),
        threads: matching.slice(start, start + 20),
      });
    })
  );
  const client = signedInAsReader(
    new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
  );
  const drawn = drawThreads(`${threadsAt()}?choice=mine&kind=comment&with=bob`, { client });
  const user = userEvent.setup();
  const expected = [...threads.slice(20, 40), ...threads.slice(60)].map(
    (thread) => thread.comment.id
  );
  try {
    await waitFor(() => expect(mineReads).toEqual(["0", "20", "40"]));
    expect(screen.getByText(THREADS_WORDS.loading_list)).toBeTruthy();
    expect(screen.queryByText(/^Threads \d+–\d+ of \d+$/)).toBeNull();
    expect(rowIds()).toEqual([]);
    await act(async () => lastPage.resolve());
    await screen.findByText("Threads 1–20 of 25");
    expect(rowIds()).toEqual(expected.slice(0, 20));
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.pager.next }));
    await screen.findByText("Threads 21–25 of 25");
    expect(rowIds()).toEqual(expected.slice(20));
    expect(screen.getByRole("button", { name: THREADS_WORDS.pager.next })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.pager.previous }));
    await screen.findByText("Threads 1–20 of 25");
    expect(rowIds()).toEqual(expected.slice(0, 20));
    expect(mineReads).toEqual(["0", "20", "40"]);
  } finally {
    lastPage.resolve();
    drawn.done();
    window.restore();
  }
});

// PG-6: a new page starts at the list's top, whatever the page's scroll was as it came.
test("alone in the column, a new page brings its first row to the line under the list's head, from above it or from below the window, by the page's own move", async () => {
  const widths = stubWindow(1440);
  const column = stubColumn(968);
  const none = { before: null, remaining: 0, threads: [] };
  answerThreads({ asks: () => none, messages: () => none });
  const root = commentsBody.threads[0];
  if (root === undefined) throw new Error("The comments fixture holds no thread.");
  const threads = Array.from({ length: 45 }, (_, index): CommentThreadRow => {
    const at = new Date(Date.UTC(2026, 0, 1, 0, 45 - index)).toISOString();
    return {
      comment: {
        ...root.comment,
        body: `Thread ${index + 1}.`,
        created_at: at,
        id: `30000000-0000-4000-8000-${String(index + 1).padStart(12, "0")}`,
      },
      last_activity_at: at,
      replies: [],
    };
  });
  answerRequests(
    http.get("/api/v1/issues/:key/comments", ({ request }) => {
      const start = Number(new URL(request.url).searchParams.get("before") ?? "0");
      return Response.json({
        before: start + 20 < threads.length ? String(start + 20) : null,
        remaining: Math.max(0, threads.length - start - 20),
        threads: threads.slice(start, start + 20),
      });
    })
  );
  // The list's head ends 100 px down the window, the Pager's band starts at 800 px, and the first
  // row stands where each case puts it.
  let firstTop = 0;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.matches("[data-thread-choices]")) return new DOMRect(0, 60, 900, 40);
    if (this.firstElementChild?.getAttribute("data-testid") === "threads-pager") {
      return new DOMRect(0, 800, 900, 50);
    }
    if (this === document.querySelector("[data-thread-row]"))
      return new DOMRect(0, firstTop, 900, 72);
    return new DOMRect(0, 0, 0, 0);
  });
  const scroll = spyOn(window, "scrollBy").mockImplementation(() => {});
  const drawn = drawThreads(`${threadsAt()}?choice=all`);
  const user = userEvent.setup();
  try {
    await screen.findByText("Threads 1–20 of 45");
    // Above the head: the page moves up until the row stands under it.
    firstTop = -300;
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.pager.next }));
    await screen.findByText("Threads 21–40 of 45");
    expect(scroll.mock.calls).toEqual([[0, -400]]);
    // Below the window: the page moves down until the row stands under the head.
    firstTop = 2000;
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.pager.next }));
    await screen.findByText("Threads 41–45 of 45");
    expect(scroll.mock.calls.at(-1)).toEqual([0, 1900]);
    // Already whole under the head and over the Pager: the page stays where it is.
    firstTop = 100;
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.pager.previous }));
    await screen.findByText("Threads 21–40 of 45");
    expect(scroll).toHaveBeenCalledTimes(2);
  } finally {
    drawn.done();
    scroll.mockRestore();
    rect.mockRestore();
    column.restore();
    widths.restore();
  }
});
