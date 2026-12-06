/**
 * Threads over the real server's answers under the first-load options (dispatch://INFRA-6679 K7a
 * and K7b), read from `packages/envoy/internal/dispatch/api/testdata/first_load/` where they are
 * recorded (`first-load-fixtures.ts`): the thread pages with each reply that joins its parent's
 * record as its head, its words left out, and the events with their marks alone. The rows, their
 * order, what is left, the marks and the words an opened record draws come from those answers
 * and no others.
 *
 * Each case answers one route of All with its page and the other two empty: the seed numbers the
 * comments, the messages and the asks of the issue from one each, so a comment, a message and an
 * ask of it carry the same id, which the merge draws once (`mergeThreads`). Real ids are each
 * their own.
 */
import { expect, test } from "bun:test";
import type {
  AskThreadHeadsPage,
  CommentThreadHeadsPage,
  EventFeedMark,
  MessageThreadHeadsPage,
  MessageThreadPage,
} from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { FIRST_LOAD_ISSUE, firstLoadRecord } from "../../../__tests__/first-load-fixtures";
import { answerRequests } from "../../../__tests__/network";
import { buildIssuePath } from "../../refs/page-routes";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { DASHBOARD_WORDS } from "../page-words";
import { drawThreads, stubWindow } from "./threads-view-fixture";

/** The issue the recorded answers are of. */
const ISSUE = { ...issueDetails(), closed_at: null, key: FIRST_LOAD_ISSUE, project: "FLD" };

/** The address of Threads, and of the record `id`. */
function at(id?: string): string {
  return buildIssuePath({
    key: ISSUE.key,
    kind: "threads",
    ...(id === undefined ? {} : { record: id }),
  });
}

const COMMENT_HEADS = firstLoadRecord<CommentThreadHeadsPage>("comments-threads.replies-heads");
const MESSAGE_HEADS = firstLoadRecord<MessageThreadHeadsPage>("messages-threads.replies-heads");
const ASK_HEADS = firstLoadRecord<AskThreadHeadsPage>("asks-threads.replies-heads");
const MESSAGES = firstLoadRecord<MessageThreadPage>("messages-threads");
const MARKS = firstLoadRecord<EventFeedMark[]>("events.fields-marks");

/** A page of a route that holds no thread. */
const NO_THREADS = { before: null, remaining: 0, threads: [] };

/** What each route of All was asked for, and how often: the query of each request, so a case
 *  reads the options the page sent. */
interface Asked {
  readonly asks: string[];
  readonly comments: string[];
  readonly events: string[];
  readonly messages: string[];
  /** The whole reads of one thread, by the path each was sent to. */
  readonly threads: string[];
}

/** Answers every read Threads sends on the recorded issue: `pages` names the route whose page
 *  this case draws, the other two answer no thread, and the events answer their recorded marks.
 *  The whole read of a thread, which a record held in part sends as it opens, answers from the
 *  recorded page of whole threads, and waits on `held` where a case holds it out. */
function answerFirstLoad(pages: {
  readonly asks?: unknown;
  readonly comments?: unknown;
  readonly held?: Promise<void>;
  readonly messages?: unknown;
}): Asked {
  const asked: Asked = { asks: [], comments: [], events: [], messages: [], threads: [] };
  const query = (request: Request) => new URL(request.url).search;
  answerRequests(
    http.get("/api/v1/issues/:key/comments", ({ request }) => {
      asked.comments.push(query(request));
      return Response.json(pages.comments ?? NO_THREADS);
    }),
    http.get("/api/v1/issues/:key/messages", ({ request }) => {
      asked.messages.push(query(request));
      return Response.json(
        new URL(request.url).searchParams.get("person") === "none"
          ? NO_THREADS
          : (pages.messages ?? NO_THREADS)
      );
    }),
    http.get("/api/v1/issues/:key/asks", ({ request }) => {
      asked.asks.push(query(request));
      return Response.json(pages.asks ?? NO_THREADS);
    }),
    http.get("/api/v1/issues/:key/events", ({ request }) => {
      asked.events.push(query(request));
      return Response.json(MARKS.body);
    }),
    http.get("/api/v1/me/state", () =>
      Response.json({ [ISSUE.key]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 } })
    ),
    http.get("/api/v1/messages/:id", async ({ params }) => {
      asked.threads.push(`messages/${String(params.id)}`);
      await pages.held;
      const thread = (MESSAGES.body.threads ?? []).find((row) => row.message.id === params.id);
      if (thread === undefined) return new Response(null, { status: 404 });
      return Response.json({ message: thread.message, replies: thread.replies ?? [] });
    }),
    http.get("/api/v1/asks/:id", ({ params }) => {
      asked.threads.push(`asks/${String(params.id)}`);
      const row = (ASK_HEADS.body.threads ?? []).find((one) => one.id === params.id);
      if (row === undefined) return new Response(null, { status: 404 });
      return Response.json({ ask: row, replies: row.thread?.replies ?? [] });
    })
  );
  return asked;
}

const rows = () => [...document.querySelectorAll<HTMLElement>("[data-thread-row]")];
const rowIds = () => rows().map((row) => row.getAttribute("data-thread-row"));
const firstLine = (row: Element) =>
  row.querySelector("[data-thread-first-line]")?.textContent ?? "";
const record = () => document.querySelector("[data-thread-record]");
const entry = (id: string) =>
  document.querySelector<HTMLElement>(`[data-thread-entry="${id}"]`) ?? undefined;

/** The record of `page`'s thread `at`, by the id of the post that begins it. */
const id = (n: number) => `00000000-0000-4000-8000-00000000000${n}`;

test("a reply that quotes a parent on no text begins a record the list draws by its own words", async () => {
  const window = stubWindow(1440);
  const asked = answerFirstLoad({ comments: COMMENT_HEADS.body });
  const drawn = drawThreads(at(), { issue: ISSUE });
  try {
    await waitFor(() => expect(rows().length, "the comment pages drew no row").toBe(3));
    // The page is read with the replies' words left out (K7b) and the events with their marks
    // alone (K7a).
    expect(asked.comments.every((search) => search.includes("replies=heads"))).toBe(true);
    expect(asked.events.every((search) => search.includes("fields=marks"))).toBe(true);
    // The quoted reply begins a record of its own, above the thread's own record, and the list
    // draws its own sentence as that record's first line.
    expect(rowIds()).toEqual([id(8), id(6), id(1)]);
    await waitFor(() =>
      expect(firstLine(rows()[0] as Element)).toBe("Quoting beta, and saying more.")
    );
    expect(firstLine(rows()[1] as Element)).toBe("Alpha.");
    expect(firstLine(rows()[2] as Element)).toBe("Gamma.");
    // No row draws the words of a reply the page left out: the page holds none of them.
    expect(screen.queryByText("A plain reply to alpha.")).toBeNull();
    expect(screen.queryByText("Quoting gamma on the anchored thread.")).toBeNull();
  } finally {
    drawn.done();
    window.restore();
  }
});

test("the rows' order, what is left and the unread mark come from the narrowed answers, and an opened record reads its thread whole", async () => {
  const window = stubWindow(1440);
  const held = Promise.withResolvers<void>();
  // The page as the server answers it where seven threads stand below it (`remaining`).
  const asked = answerFirstLoad({
    held: held.promise,
    messages: { ...MESSAGE_HEADS.body, remaining: 7 },
  });
  const user = userEvent.setup();
  const drawn = drawThreads(at(), { issue: ISSUE });
  try {
    await waitFor(() => expect(rows().length, "the message pages drew no row").toBe(4));
    // The thread with the newest activity first, its records newest first: the record the
    // quoted reply begins, then the thread's own.
    expect(rowIds()).toEqual([id(7), id(5), id(3), id(1)]);
    await waitFor(() =>
      expect(firstLine(rows()[0] as Element)).toBe("Quoting two, and adding three.")
    );
    // The reply that quotes a parent already on text joins that parent's record, and the list
    // draws none of its words.
    expect(screen.queryByText("Quoting the quote, which is on text already.")).toBeNull();
    // What is left is the `remaining` of the page the route answered.
    const next = screen.getByRole("button", { name: /^Show the next 20/ });
    expect(next.textContent).toBe(`${DASHBOARD_WORDS.next_twenty} · 7 ${DASHBOARD_WORDS.left}`);
    // The mark of the agents' note, whose thread no person wrote in, is counted from the events
    // read with their marks alone, and carries `+`: that page of 200 marks does not reach the
    // issue's first event.
    const note = rows()[3] as HTMLElement;
    expect(within(note).getByText(/^\d+\+$/).textContent).toBe("1+");

    // The record the quoted reply begins is held in part: opening it draws its root at once,
    // busy, and reads its thread whole through that thread's root.
    await user.click(within(rows()[0] as HTMLElement).getByRole("link"));
    await waitFor(() => expect(record()).not.toBeNull());
    expect(record()).toHaveAttribute("aria-busy", "true");
    expect(entry(id(7)), "the record held in part drew none of its root").toBeDefined();
    expect(entry(id(8)), "a reply whose words the page left out was drawn").toBeUndefined();
    await waitFor(() => expect(asked.threads).toEqual([`messages/${id(5)}`]));
    // The words of the reply that joined the record arrive with that answer.
    await act(async () => held.resolve());
    await waitFor(() => expect(entry(id(8))).toBeDefined());
    expect(entry(id(7))?.textContent).toContain("Quoting two, and adding three.");
    expect(entry(id(8))?.textContent).toContain("Quoting the quote, which is on text already.");
    expect(record()).not.toHaveAttribute("aria-busy");
    await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
    expect(asked.threads, "the record read its thread more than once").toEqual([
      `messages/${id(5)}`,
    ]);
  } finally {
    held.resolve();
    drawn.done();
    window.restore();
  }
});

test("a record the page holds whole opens with no read of its thread", async () => {
  const window = stubWindow(1440);
  const asked = answerFirstLoad({ asks: ASK_HEADS.body });
  const drawn = drawThreads(at(), { issue: ISSUE });
  try {
    await waitFor(() => expect(rows().length, "the ask pages drew no row").toBe(4));
    // The question with no reply at all: the page holds it whole.
    const whole = rows().find((row) => row.getAttribute("data-thread-row") === id(1));
    expect(whole, "the ask pages hold no record of the first question").toBeDefined();
    await act(async () => {
      drawn.go(at(id(1)));
    });
    await waitFor(() => expect(record()).not.toBeNull());
    expect(record()).toHaveAttribute("data-thread-record", id(1));
    expect(record(), "a record held whole opened busy").not.toHaveAttribute("aria-busy");
    await act(async () => Bun.sleep(20));
    expect(asked.threads, "a record held whole read its thread").toEqual([]);
  } finally {
    drawn.done();
    window.restore();
  }
});
