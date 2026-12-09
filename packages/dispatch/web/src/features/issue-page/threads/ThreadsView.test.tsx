import { describe, expect, test } from "bun:test";
import type { CommentThreadPage } from "@legion/contracts";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { onFakeClock, onRealTurns, tick } from "../../../__tests__/fake-clock";
import { answerRequests } from "../../../__tests__/network";
import { userOnFakeClock } from "../../../__tests__/user";
import type { Admission } from "../../../api/background-admission";
import { createApiClient, type ReadAdmission } from "../../../api/client";
import { DispatchQueryClient } from "../../../api/query-client";
import {
  openPageLoadScope,
  READ_SCOPE_QUIET_MS,
  readInBackground,
  readerOf,
  watchReadGestures,
} from "../../../api/read-purpose";
import { threadQuery } from "../../dashboard/ThreadItem";
import { dashboardRepliesQuery } from "../../dashboard/useWaitingItems";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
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
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { commentThreadsQuery, messageThreadsQuery, threadEventsQuery } from "./thread-reads";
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
      new DispatchQueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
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

/** The thread the captured unread rows name that no first page of All holds: Waiting on me reads
 *  it through its own route. */
const UNHELD = commentReplyToBody.comment.id;

const SHOW_NEXT = new RegExp(`^${DASHBOARD_WORDS.next_twenty}`);

/** The id of each record the list draws now, in order. */
const drawnIds = () => Array.from(rows(), (row) => row.getAttribute("data-thread-row") ?? "");

interface HeldReadBudget {
  readonly client: DispatchQueryClient;
  readonly sent: readonly Promise<Response>[];
  grant(count: number): void;
  waiting(): number;
}

/** A page whose client sends each read through `fetch` and names it (`Dispatch-Web-Read`), and
 *  whose budget of background starts hands out one only when a row grants it: each background
 *  read waits in `waiting` until `grant` lets it go. */
function heldBudget() {
  const waiting: ((start: Admission) => void)[] = [];
  const sent: Promise<Response>[] = [];
  const admission: ReadAdmission = {
    admit: ({ signal }) => {
      if (signal?.aborted === true) return Promise.reject(signal.reason);
      const { promise, reject, resolve } = Promise.withResolvers<Admission>();
      waiting.push(resolve);
      signal?.addEventListener(
        "abort",
        () => {
          const at = waiting.indexOf(resolve);
          if (at !== -1) waiting.splice(at, 1);
          reject(signal.reason);
        },
        { once: true }
      );
      return promise;
    },
  };
  const client = signedInAsReader(
    new DispatchQueryClient({
      api: createApiClient(
        (input, init) => {
          const answer = fetch(input, init);
          sent.push(answer);
          return answer;
        },
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    })
  );
  return {
    client,
    grant: (count: number) => {
      for (let granted = 0; granted < count; granted += 1) {
        waiting.shift()?.({ started: () => undefined });
      }
    },
    waiting: () => waiting.length,
    sent,
  };
}

/** Once a requested boundary ends, a fresh mount on its client needs a background start. */
async function expectReleasedThreadScope(budget: HeldReadBudget, ending: string) {
  await tick(READ_SCOPE_QUIET_MS * 2 + 1);
  expect(budget.client.isFetching(), "another live fetch still owns the scope").toBe(0);
  expect(budget.waiting()).toBe(0);
  const sent = budget.sent.length;
  const queryKey = ["after-thread-request", ending];
  function Follower() {
    useQuery({ queryKey, queryFn: (context) => readerOf(context).listProjects() });
    return null;
  }
  const follower = render(
    <QueryClientProvider client={budget.client}>
      <Follower />
    </QueryClientProvider>
  );
  try {
    await tick(0);
    expect(budget.waiting(), `${ending} left the requested boundary open`).toBe(1);
    expect(budget.sent, `${ending} let the untagged follower send transport`).toHaveLength(sent);
  } finally {
    await act(async () => {
      follower.unmount();
      await budget.client.cancelQueries({ exact: true, queryKey });
    });
  }
}

// Waiting on me reads each thread no page of All holds through that thread's own route, once
// All's first pages have answered. One HTTP answer stays held long after the press, even if that
// press promotes its prerequisite. The dependent read must still go as the person's with
// background admission closed, and its row must be drawn.
test("read ownership: Waiting on me reads a thread no page holds as the person's when All answers long after the press, and draws it", async () => {
  await warmMarkdownRenderer();
  await onFakeClock(async () => {
    const stage = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const asks = Promise.withResolvers<void>();
    let asksStarted = false;
    const threadReads: { id: string; read: string | null }[] = [];
    answerRequests(
      http.get("/api/v1/issues/:key/asks", async () => {
        asksStarted = true;
        await asks.promise;
        return Response.json(asksThreadBody);
      }),
      http.get("/api/v1/comments/:id", ({ params, request }) => {
        const read = request.headers.get("Dispatch-Web-Read");
        threadReads.push({ id: String(params.id), read });
        return Response.json(commentReplyToBody);
      })
    );
    const budget = heldBudget();
    const drawn = drawThreads(listPath, { client: budget.client });
    const stopWatching = watchReadGestures(budget.client, window);
    const user = userOnFakeClock();
    try {
      // With no initial or interactive scope, grant setup starts until only the held asks
      // response is out. No further background start is granted after the choice press.
      await onRealTurns(
        () => asksStarted && budget.client.isFetching() === 1,
        "All's asks response held and the other first reads answered",
        {
          each: () => {
            act(() => budget.grant(budget.waiting()));
          },
        }
      );
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.choices.waiting }));
      await tick(READ_SCOPE_QUIET_MS * 2 + 1);
      expect(threadReads).toEqual([]);
      await act(async () => asks.resolve());

      let turns = 0;
      await onRealTurns(
        () => threadReads.length > 0 || (turns > 20 && budget.waiting() > 0),
        "the thread's own read sent, or left waiting for a start",
        {
          each: () => {
            turns += 1;
          },
        }
      );
      expect(
        threadReads,
        "the thread no page holds was not read as the person's, and waits for a start"
      ).toEqual([{ id: UNHELD, read: "interactive" }]);
      expect(budget.waiting()).toBe(0);
      await onRealTurns(
        () => drawnIds().includes(UNHELD) && budget.client.isFetching() === 0,
        "the thread's row drawn and its requested reads settled"
      );
      expect(threadReads).toHaveLength(1);
      await expectReleasedThreadScope(budget, "Waiting on me completion");
      expect(threadReads).toHaveLength(1);
    } finally {
      stopWatching();
      asks.resolve();
      drawn.done();
      budget.client.clear();
      stage.restore();
    }
  });
});

// A refresh nobody asked for can add a thread no page holds to the rows Waiting on me draws. The
// rows already drawn stay, and Show the next 20 reads busy while that thread's read waits for a
// start. A press then promotes that read and joins the page it asks for: the page draws the new
// row, and no second page of 20 rows is added.
test("read ownership: Show the next 20 promotes the thread read an idle refresh added to Waiting on me and draws that page, not a second one", async () => {
  await warmMarkdownRenderer();
  await onFakeClock(async () => {
    const stage = stubWindow(DESKTOP_WIDTH);
    answerThreads();
    const unheldRow = repliesUnreadBody.rows.find((row) => row.thread_id === UNHELD);
    const captured = repliesUnreadBody.rows.filter(
      (row) => row.thread_id !== UNHELD && !row.root_author.id.startsWith("legion-daemon:")
    );
    const shape = captured[0];
    if (unheldRow === undefined || shape === undefined) {
      throw new Error("the captured unread rows hold no thread to draw");
    }
    // 22 unread rows whose threads are all on All's first pages: a first page of 20 and 2 left.
    const used = new Set(captured.map((row) => row.thread_id));
    const added = ((commentsInBody as unknown as CommentThreadPage).threads ?? [])
      .map((row) => row.comment.id)
      .filter((id) => !used.has(id))
      .slice(0, 18)
      .map((id) => ({ ...shape, kind: "comment", thread_id: id }));
    const held = [...captured, ...added];
    let replies = { ...repliesUnreadBody, rows: held, total: held.length };
    const threadReads: { id: string; read: string | null }[] = [];
    answerRequests(
      http.get("/api/v1/me/replies", ({ request }) =>
        new URL(request.url).searchParams.has("limit") ? undefined : Response.json(replies)
      ),
      http.get("/api/v1/comments/:id", ({ params, request }) => {
        const read = request.headers.get("Dispatch-Web-Read");
        threadReads.push({ id: String(params.id), read });
        return Response.json(commentReplyToBody);
      })
    );
    const budget = heldBudget();
    openPageLoadScope(budget.client);
    const drawn = drawThreads(listPath, { client: budget.client });
    const user = userOnFakeClock();
    const waitingChip = () => screen.getByRole("button", { name: THREADS_WORDS.choices.waiting });
    const left = () => {
      const next = screen.queryByRole("button", { name: SHOW_NEXT });
      return Number(/· (\d+) /.exec(next?.textContent ?? "")?.[1]);
    };
    try {
      await onRealTurns(
        () => rows().length === 20 && budget.client.isFetching() === 0,
        "All's first 20 rows drawn"
      );
      // The page-load scope closes once every read it took has answered and its quiet wait passed.
      await tick(READ_SCOPE_QUIET_MS * 2);
      await user.click(waitingChip());
      await onRealTurns(
        () =>
          waitingChip().getAttribute("aria-pressed") === "true" &&
          left() === 2 &&
          budget.client.isFetching() === 0,
        "Waiting on me's first page drawn"
      );
      const first = drawnIds();
      // Its requested reads have settled; let their scope close before the idle refresh.
      await tick(READ_SCOPE_QUIET_MS * 2 + 1);

      // The refresh is a background read, which gets the one start the row grants it. The new
      // row's thread is read once it answers, and its read waits for a start of its own.
      replies = { ...repliesUnreadBody, rows: [unheldRow, ...held], total: held.length + 1 };
      act(() => {
        readInBackground(budget.client, () => {
          void budget.client.invalidateQueries({
            exact: true,
            queryKey: dashboardRepliesQuery(KEY).queryKey,
          });
        });
      });
      await onRealTurns(() => budget.waiting() === 1, "the refresh waiting for a start");
      act(() => budget.grant(1));
      const unheldKey = threadQuery(KEY, { kind: "comment", thread_id: UNHELD }).queryKey;
      await onRealTurns(
        () =>
          budget.waiting() === 1 &&
          budget.client.getQueryState(unheldKey)?.fetchStatus === "fetching",
        "the new thread's read waiting for a start"
      );
      expect(screen.getByRole("button", { name: SHOW_NEXT })).toHaveAttribute("aria-busy", "true");
      expect(left(), "the busy page changed the number of rows left").toBe(2);
      expect(drawnIds(), "the busy page took the rows it drew away").toEqual(first);
      expect(threadReads).toEqual([]);

      await user.click(screen.getByRole("button", { name: SHOW_NEXT }));
      let turns = 0;
      await onRealTurns(
        () => threadReads.length > 0 || (turns > 20 && budget.waiting() > 0),
        "the thread's own read sent, or left waiting for a start",
        {
          each: () => {
            turns += 1;
          },
        }
      );
      expect(
        threadReads,
        "a press of Show the next 20 did not promote the thread read it waits on"
      ).toEqual([{ id: UNHELD, read: "interactive" }]);
      expect(budget.waiting()).toBe(0);
      await onRealTurns(
        () => drawnIds().includes(UNHELD) && budget.client.isFetching() === 0,
        "the new thread's row drawn and its requested reads settled"
      );
      expect(left(), "the press asked for a second page of 20 rows").toBe(3);
      expect(drawnIds()).not.toContain(held.at(-1)?.thread_id ?? "");
      expect(threadReads).toHaveLength(1);
      await expectReleasedThreadScope(budget, "Show the next 20 completion");
      expect(left(), "the retired request added another page").toBe(3);
      expect(drawnIds()).not.toContain(held.at(-1)?.thread_id ?? "");
      expect(threadReads).toHaveLength(1);
    } finally {
      drawn.done();
      budget.client.clear();
      stage.restore();
    }
  });
});

// A requested choice owns the boundary through the delayed child it mounts. Once that child
// fails, the choice changes or the view unmounts, only a live joined fetch may keep it open.
for (const ending of ["failure", "choice change", "unmount"] as const) {
  test(`read ownership: Waiting on me releases its requested boundary after ${ending}`, async () => {
    await warmMarkdownRenderer();
    await onFakeClock(async () => {
      const stage = stubWindow(DESKTOP_WIDTH);
      answerThreads();
      const asks = Promise.withResolvers<void>();
      const thread = Promise.withResolvers<Response>();
      const agents = Promise.withResolvers<void>();
      let asksStarted = false;
      const threadReads: { id: string; read: string | null }[] = [];
      answerRequests(
        http.get("/api/v1/issues/:key/asks", async () => {
          asksStarted = true;
          await asks.promise;
          return Response.json(asksThreadBody);
        }),
        http.get("/api/v1/issues/:key/messages", async ({ request }) => {
          if (new URL(request.url).searchParams.get("person") !== "none") return undefined;
          await agents.promise;
          return Response.json(messagesNoneAuthorBody);
        }),
        http.get("/api/v1/comments/:id", ({ params, request }) => {
          threadReads.push({
            id: String(params.id),
            read: request.headers.get("Dispatch-Web-Read"),
          });
          return thread.promise;
        })
      );
      const budget = heldBudget();
      const drawn = drawThreads(listPath, { client: budget.client });
      const stopWatching = watchReadGestures(budget.client, window);
      const user = userOnFakeClock();
      const queryKey = threadQuery(KEY, { kind: "comment", thread_id: UNHELD }).queryKey;
      try {
        await onRealTurns(
          () => asksStarted && budget.client.isFetching() === 1,
          "All's asks response held and the other first reads answered",
          {
            each: () => {
              act(() => budget.grant(budget.waiting()));
            },
          }
        );
        await user.click(screen.getByRole("button", { name: THREADS_WORDS.choices.waiting }));
        await tick(READ_SCOPE_QUIET_MS * 2 + 1);
        expect(threadReads).toEqual([]);
        await act(async () => asks.resolve());

        let turns = 0;
        await onRealTurns(
          () => threadReads.length > 0 || (turns > 20 && budget.waiting() > 0),
          "the requested thread sent, or left waiting for a start",
          {
            each: () => {
              turns += 1;
            },
          }
        );
        expect(
          threadReads,
          "the requested boundary did not keep the delayed thread interactive"
        ).toEqual([{ id: UNHELD, read: "interactive" }]);
        expect(budget.waiting()).toBe(0);
        const query = budget.client.getQueryCache().find({ exact: true, queryKey });
        if (query?.promise === undefined) throw new Error("the requested thread has no live fetch");
        const joined = query.promise;
        expect(query.state.fetchStatus).toBe("fetching");

        if (ending === "failure") {
          await act(async () => {
            thread.resolve(
              Response.json({ code: "DATABASE_BUSY", error: "busy" }, { status: 503 })
            );
            await joined.catch(() => undefined);
          });
          await onRealTurns(
            () =>
              query.state.status === "error" &&
              budget.client.isFetching() === 0 &&
              screen.queryByText(ANSWER_LINES.threads_unreadable) !== null,
            "the requested thread failed and its failure line drawn"
          );
          expect(screen.getByRole("button", { name: CONTROL_LABELS.retry })).toBeInTheDocument();
          expect(drawnIds()).not.toContain(UNHELD);
          await expectReleasedThreadScope(budget, "Waiting on me failure");
        } else {
          if (ending === "choice change") {
            await user.click(screen.getByRole("button", { name: THREADS_WORDS.choices.agents }));
            await act(async () => agents.resolve());
            const agentsKey = messageThreadsQuery(KEY, "none").queryKey;
            await onRealTurns(
              () =>
                budget.client.getQueryState(agentsKey)?.status === "success" &&
                budget.client.getQueryState(agentsKey)?.fetchStatus === "idle" &&
                screen.queryByText(EMPTY_STATE_LINES.threads_agents) !== null,
              "the new choice's requested reads settled and its empty line drawn"
            );
            expect(
              screen.getByRole("button", { name: THREADS_WORDS.choices.agents })
            ).toHaveAttribute("aria-pressed", "true");
          } else {
            // Use the raw render seam: the same client and its cached queries survive unmount.
            act(() => drawn.view.unmount());
          }

          // The HTTP answer stays held, but this joined TanStack promise must settle before
          // the follower can distinguish a leaked component hold from a legitimate live fetch.
          await act(async () => {
            await budget.client.cancelQueries({ exact: true, queryKey });
            await joined.catch(() => undefined);
          });
          expect(query.state.fetchStatus).toBe("idle");
          expect(budget.client.getQueryCache().find({ exact: true, queryKey })).toBe(query);
          await expectReleasedThreadScope(budget, `${ending} before the late answer`);

          await act(async () => {
            thread.resolve(Response.json(commentReplyToBody));
            await Promise.all(budget.sent);
          });
          await expectReleasedThreadScope(budget, `${ending} after the late answer`);
          expect(budget.client.getQueryCache().find({ exact: true, queryKey })).toBe(query);
          expect(drawnIds()).not.toContain(UNHELD);
          if (ending === "choice change") {
            expect(
              screen.getByRole("button", { name: THREADS_WORDS.choices.agents })
            ).toHaveAttribute("aria-pressed", "true");
            expect(screen.getByText(EMPTY_STATE_LINES.threads_agents)).toBeInTheDocument();
          }
        }
        expect(threadReads).toHaveLength(1);
      } finally {
        stopWatching();
        await act(async () => {
          asks.resolve();
          agents.resolve();
          thread.resolve(Response.json(commentReplyToBody));
          drawn.done();
          budget.client.clear();
          await Promise.allSettled(budget.sent);
        });
        stage.restore();
      }
    });
  });
}
