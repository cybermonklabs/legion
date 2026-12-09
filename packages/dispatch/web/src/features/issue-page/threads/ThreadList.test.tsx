import { expect, spyOn, test } from "bun:test";
import type { CommentThreadPage, CommentThreadRow } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { newQueryClient, signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { userStateQuery } from "../../../api/queries";
import { NoTooltips } from "../NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { AppProviders } from "../slots/stage-fixtures";
import asksBody from "./fixtures/asks-thread.json";
import commentsBareBody from "./fixtures/comments-bare.json";
import commentsBody from "./fixtures/comments-in.json";
import meStateBody from "./fixtures/me-state.json";
import messagesBody from "./fixtures/messages-in.json";
import { ThreadList, type ThreadLists } from "./ThreadList";
import { listViewOf } from "./thread-address";
import { capturedRecord } from "./thread-fixtures";
import {
  answerThreads,
  drawThreads,
  ISSUE,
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
    // Visible but farther down the window: a new page still starts at the head.
    firstTop = 300;
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.pager.previous }));
    await screen.findByText("Threads 1–20 of 45");
    expect(scroll.mock.calls.at(-1)).toEqual([0, 200]);
    expect(scroll).toHaveBeenCalledTimes(3);
  } finally {
    drawn.done();
    scroll.mockRestore();
    rect.mockRestore();
    column.restore();
    widths.restore();
  }
});

// PG-6 at 2560 px: a Pager step owns the page's scroll from its press, and a step whose wait
// stopped owns it again from its Retry's press. The browser's own anchoring is modelled holding a
// node of its own across the commit that replaces the rows and putting the page back after the
// list's move; a probe found the new first row out of view with that anchoring on, and in view
// with it off.
for (const [how, refusal, stopped] of [
  ["answers", undefined, undefined],
  [
    "fails, and its Retry answers",
    () => Response.json({ code: "INTERNAL", error: "The read failed." }, { status: 500 }),
    ANSWER_LINES.threads_unreadable,
  ],
  [
    "is answered by an older build, and its Retry answers",
    () => Response.json(commentsBareBody),
    ANSWER_LINES.threads_older_build,
  ],
] as const) {
  test(`a Pager step whose page ${how} owns the page's scroll until its first row is placed, so the browser's anchoring cannot put the page back over the new rows`, async () => {
    const widths = stubWindow(2560);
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
          id: `40000000-0000-4000-8000-${String(index + 1).padStart(12, "0")}`,
        },
        last_activity_at: at,
        replies: [],
      };
    });
    const pageTwo = Promise.withResolvers<void>();
    // The next page is refused, and each retry the page makes of it by itself, until the reader
    // presses Retry.
    let refusing = refusal !== undefined;
    answerRequests(
      http.get("/api/v1/issues/:key/comments", async ({ request }) => {
        const start = Number(new URL(request.url).searchParams.get("before") ?? "0");
        if (start > 0) await pageTwo.promise;
        if (start > 0 && refusing && refusal !== undefined) return refusal();
        return Response.json({
          before: start + 20 < threads.length ? String(start + 20) : null,
          remaining: Math.max(0, threads.length - start - 20),
          threads: threads.slice(start, start + 20),
        });
      })
    );
    const client = signedInAsReader(
      new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    );
    // The window stands at the list's foot, 516 px down the page; the head stays 40 px down the
    // window, so it ends 84 px down it; the first row stands 171 px down the page.
    let scrolled = 516;
    const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
    Object.defineProperty(window, "scrollY", { configurable: true, get: () => scrolled });
    const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this.matches("[data-thread-choices]")) return new DOMRect(0, 40, 2088, 44);
      if (this === document.querySelector("[data-thread-row]")) {
        return new DOMRect(0, 171 - scrolled, 2088, 85);
      }
      return new DOMRect();
    });
    const scroll = spyOn(window, "scrollBy").mockImplementation(
      (optionsOrX?: ScrollToOptions | number, y?: number) => {
        scrolled += (typeof optionsOrX === "number" ? y : optionsOrX?.top) ?? 0;
      }
    );
    const anchor = new MutationObserver((records) => {
      const rowsCame = records.some((record) =>
        [...record.addedNodes].some(
          (node) => node instanceof HTMLElement && node.hasAttribute("data-thread-row")
        )
      );
      if (rowsCame && document.documentElement.style.overflowAnchor !== "none") scrolled = 516;
    });
    const drawn = drawThreads(`${threadsAt()}?choice=all`, { client });
    const user = userEvent.setup();
    try {
      await screen.findByText("Threads 1–20 of 45");
      anchor.observe(document.body, { childList: true, subtree: true });
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.pager.next }));
      await act(async () => pageTwo.resolve());
      if (stopped !== undefined) {
        // The step's wait stops under the read's line; the reader takes it up again by Retry.
        await screen.findByText(stopped);
        refusing = false;
        await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      }
      await screen.findByText("Threads 21–40 of 45");
      // The hold ends once the move has rendered: no header is drawn here to wait for.
      await waitFor(() => expect(document.documentElement.style.overflowAnchor).toBe(""));
      expect(171 - scrolled, "the new page's first row stands away from the list's head").toBe(84);
    } finally {
      anchor.disconnect();
      pageTwo.resolve();
      drawn.done();
      scroll.mockRestore();
      rect.mockRestore();
      if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", scrollY);
      widths.restore();
    }
  });
}

// A Pager step ends where the page it asked for ends: drawn with no row, and the list goes back to
// the page it had; or stopped under the line of a read the page waits on, one that failed or that
// an older build answered. The page's own hold of its scroll ends there, and not on a read the
// page does not wait on, the reader's state here, which fails and answers again meanwhile. The
// browser's own anchoring is modelled: content that grows above the view moves the page with it,
// unless the page's anchoring is off.
const EMPTY_PAGE = { before: null, remaining: 0, threads: [] };
for (const [end, answer, ended] of [
  [
    "fails",
    () => Response.json({ code: "INTERNAL", error: "The read failed." }, { status: 500 }),
    ANSWER_LINES.threads_unreadable,
  ],
  [
    "is answered by an older build",
    () => Response.json(commentsBareBody),
    ANSWER_LINES.threads_older_build,
  ],
  ["comes back empty", () => Response.json(EMPTY_PAGE), "Threads 1–20 of 20"],
] as const) {
  test(`a Pager step whose page ${end} owns the page's scroll until then, whatever another read does meanwhile`, async () => {
    const widths = stubWindow(1440);
    answerThreads({ asks: () => EMPTY_PAGE, messages: () => EMPTY_PAGE });
    const root = commentsBody.threads[0];
    if (root === undefined) throw new Error("The comments fixture holds no thread.");
    const threads = Array.from({ length: 20 }, (_, index): CommentThreadRow => {
      const at = new Date(Date.UTC(2026, 0, 1, 0, 20 - index)).toISOString();
      return {
        comment: {
          ...root.comment,
          body: `Thread ${index + 1}.`,
          created_at: at,
          id: `50000000-0000-4000-8000-${String(index + 1).padStart(12, "0")}`,
        },
        last_activity_at: at,
        replies: [],
      };
    });
    const pageTwo = Promise.withResolvers<void>();
    let stateFails = false;
    answerRequests(
      http.get("/api/v1/issues/:key/comments", async ({ request }) => {
        if (new URL(request.url).searchParams.get("before") === null) {
          return Response.json({ before: "20", remaining: 1, threads });
        }
        await pageTwo.promise;
        return answer();
      }),
      http.get("/api/v1/me/state", () =>
        stateFails
          ? Response.json({ code: "INTERNAL", error: "The read failed." }, { status: 500 })
          : Response.json(meStateBody)
      )
    );
    const client = signedInAsReader(
      new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    );
    let moved = 0;
    const grow = () => {
      if (document.documentElement.style.overflowAnchor !== "none") moved += 26;
    };
    const drawn = drawThreads(`${threadsAt()}?choice=all`, { client });
    const user = userEvent.setup();
    try {
      await screen.findByText("Threads 1–20 of 21");
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.pager.next }));
      await waitFor(() =>
        expect(screen.getByRole("button", { name: THREADS_WORDS.pager.next })).toHaveAttribute(
          "aria-busy",
          "true"
        )
      );
      // A read the page does not wait on fails while the page reads.
      stateFails = true;
      await act(async () => {
        await client.refetchQueries({ queryKey: userStateQuery().queryKey });
      });
      await screen.findByText(ANSWER_LINES.threads_marks_unreadable);
      grow();
      expect(moved, "the page's scroll was given up while its page still read").toBe(0);
      // That read answers again, and the page's own read ends.
      stateFails = false;
      await act(async () => {
        await client.refetchQueries({ queryKey: userStateQuery().queryKey });
      });
      await act(async () => pageTwo.resolve());
      await screen.findByText(ended);
      grow();
      expect(moved, "the page's scroll was still held after the step ended").toBe(26);
    } finally {
      pageTwo.resolve();
      drawn.done();
      widths.restore();
    }
  });
}

test("at 2560 px a busy page cannot consume placement against held rows before its new first row draws", () => {
  const widths = stubWindow(2560);
  answerThreads();
  const [held, next] =
    (commentsBody as unknown as CommentThreadPage).threads?.slice(0, 2).map(capturedRecord) ?? [];
  if (held === undefined || next === undefined) {
    throw new Error("The fixture holds fewer than two threads.");
  }
  const route = { key: ISSUE.key, kind: "threads" } as const;
  const client = signedInAsReader(newQueryClient());
  const lists: ThreadLists = {
    choice: "all",
    marks: undefined,
    next: () => {},
    people: [],
    previous: () => {},
    reader: "alice",
    reading: false,
    records: new Map([
      [held.id, held],
      [next.id, next],
    ]),
    settled: true,
    view: {
      busy: false,
      count: 40,
      failed: [],
      olderBuild: undefined,
      page: 1,
      pages: 2,
      rows: [held],
      stopped: false,
    },
    waitingCount: 0,
  };
  const draw = (shown: ThreadLists["view"]) => (
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <ThreadList
            current={undefined}
            issue={ISSUE}
            lists={{ ...lists, view: shown }}
            onChange={() => {}}
            onNewThread={() => {}}
            route={route}
            split={false}
            view={listViewOf(route)}
          />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  let firstTop = 100;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.hasAttribute("data-thread-choices")) return new DOMRect(0, 60, 2088, 40);
    if (this.hasAttribute("data-thread-row")) return new DOMRect(0, firstTop, 2088, 85);
    if (this.firstElementChild?.getAttribute("data-testid") === "threads-pager") {
      return new DOMRect(0, 1300, 2088, 50);
    }
    return new DOMRect();
  });
  const scrolls: { readonly by: number; readonly first: string | null }[] = [];
  const scroll = spyOn(window, "scrollBy").mockImplementation(
    (optionsOrX?: ScrollToOptions | number, y?: number) => {
      scrolls.push({
        by: (typeof optionsOrX === "number" ? y : optionsOrX?.top) ?? 0,
        first: document.querySelector("[data-thread-row]")?.getAttribute("data-thread-row") ?? null,
      });
    }
  );
  const drawn = render(draw(lists.view));
  try {
    drawn.rerender(draw({ ...lists.view, busy: true, page: 2 }));
    expect(rowIds()).toEqual([held.id]);
    expect(scrolls, "the held page was placed before the requested rows drew").toEqual([]);
    // The requested first row replaces the held row only when the busy page is complete.
    firstTop = -300;
    const complete = { ...lists.view, page: 2, rows: [next] };
    drawn.rerender(draw(complete));
    expect(rowIds()).toEqual([next.id]);
    expect(scrolls).toEqual([{ by: -400, first: next.id }]);
    drawn.rerender(draw({ ...complete, rows: [next] }));
    expect(scrolls, "a refresh placed the same page a second time").toHaveLength(1);
  } finally {
    drawn.unmount();
    scroll.mockRestore();
    rect.mockRestore();
    widths.restore();
  }
});
