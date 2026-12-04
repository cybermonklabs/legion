import { beforeAll, describe, expect, test } from "bun:test";
import { NO_ROUTE_RETRY_DELAYS_MS } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { onFakeClock } from "../../../__tests__/fake-clock";
import {
  received,
  serve,
  serveError,
  serveHeld,
  serveRouterRefusal,
} from "../../../__tests__/fake-server";
import type {
  AskThreadPage,
  CommentThreadPage,
  MessageReadV2,
  MessageThreadItemV2,
  MessageThreadPage,
} from "../../../api/types";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ANSWER_LINES, CONTROL_LABELS, DASHBOARD_WORDS, THREADS_WORDS } from "../page-words";
import ask404Body from "./fixtures/ask-404.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import comment404Body from "./fixtures/comment-404.json";
import commentsInBody from "./fixtures/comments-in.json";
import message404Body from "./fixtures/message-404.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { KEY } from "./thread-fixtures";
import {
  agentsRead,
  answerThreads,
  drawThreads,
  lookupsSent,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

/**
 * The addresses of Threads (dispatch://INFRA-5704/spec#b-r-addresses, R12, R15) over the server's
 * answers captured (`fixtures/README.md`): a row pressed, Back, Escape with no caret and with one,
 * a cold load of `/threads/<id>`, and how lookups draw in the view (the record a lookup gives
 * under its own choice, and the line for an address that names no record).
 */

/** The newest thread of All's first pages, the reader's comment: a record a page holds. */
const FIRST = (commentsInBody as unknown as CommentThreadPage).items?.[0]?.id ?? "";
/** The roots of All's message threads. */
const MESSAGE_ROOTS = new Set(
  ((messagesInBody as unknown as MessageThreadPage).items ?? []).map((row) => row.id)
);
/** The thread between agents, Agents' one row, which no page of All holds. */
const AGENTS_ROW = (messagesNoneBody as unknown as MessageThreadPage).items?.[0];
const AGENTS = AGENTS_ROW?.id ?? "";
/** An id that names nothing on the server. */
const NOBODY = "00000000-0000-4000-8000-000000000000";

/** A thread of a page as `GET /api/v2/messages/{id}` reads it (`MessageReadV2`): the page's row
 *  without the two members only a page's row carries, as `thread-records.test.ts` strips them. */
function messageRead(row: MessageThreadItemV2): MessageReadV2 {
  const { last_activity_at: _activity, with_person: _person, ...read } = row;
  return read;
}

const rows = () => [...document.querySelectorAll<HTMLElement>("[data-thread-row]")];
const rowIds = () => rows().map((row) => row.getAttribute("data-thread-row"));
const record = () => document.querySelector("[data-thread-record]");
const main = () => document.querySelector<HTMLElement>("[data-thread-main]");
const choice = (name: string) => screen.getByRole("button", { name });
const footField = () =>
  within(
    document.querySelector<HTMLElement>('[data-thread-box="foot"]') ?? document.body
  ).getByRole("textbox");

/** How many times the fake server received each of R12's three lookups, by the route. */
function lookupsRead(): { asks: number; comments: number; messages: number } {
  const count = (route: string) => received({ method: "get", route }).length;
  return {
    asks: count("/api/v2/asks/{id}"),
    comments: count("/api/v2/comments/{id}"),
    messages: count("/api/v2/messages/{id}"),
  };
}

/**
 * Answers R12's three lookups: the ask and the comment route each with its `404`, and the message
 * route with the thread between agents read by its root, as `GET /api/v2/messages/{id}` answers
 * a thread (its root and its replies), and its `404` for every other id. Agents' page is the
 * server's own, the thread between agents. Every other read is Threads' own (`answerThreads`).
 */
function answerLookups(): void {
  serveError("get", "/api/v2/asks/{id}", 404, ask404Body);
  serveError("get", "/api/v2/comments/{id}", 404, comment404Body);
  serveError("get", "/api/v2/messages/{id}", 404, message404Body);
  if (AGENTS_ROW !== undefined) {
    serve("get", "/api/v2/messages/{id}", messageRead(AGENTS_ROW), {
      when: ({ params }) => params.id === AGENTS,
    });
  }
  serve("get", "/api/v2/issues/{key}/message-threads", messagesNoneBody as MessageThreadPage, {
    when: agentsRead,
  });
}

/** Threads at 1440 px at `path`, every read answered. */
function drawAt(path: string, { lookups = false } = {}) {
  const window = stubWindow(1440);
  answerThreads();
  // Served last, so each answers the requests it takes in place of Threads' own.
  if (lookups) answerLookups();
  const drawn = drawThreads(path);
  return {
    ...drawn,
    done(): void {
      drawn.done();
      window.restore();
    },
  };
}

/** Presses the link of the row of `id`. */
async function pressRow(user: UserEvent, id: string): Promise<void> {
  const row = rows().find((one) => one.getAttribute("data-thread-row") === id);
  if (row === undefined) throw new Error(`The list draws no row of ${id}.`);
  await user.click(within(row).getByRole("link"));
  await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", id));
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

describe("open, Back and Escape (R12)", () => {
  test("a row pressed pushes its address, and Back returns to the list with the same choice and the rows it had shown", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      await user.click(
        screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_twenty}`) })
      );
      await waitFor(() => expect(rows().length, "the control drew no next rows").toBe(40));
      const shown = rowIds();
      const pressed = shown[30] ?? "";
      await pressRow(user, pressed);
      expect(drawn.address(), "the row did not open its record's address").toBe(threadsAt(pressed));
      drawn.back();
      await waitFor(() => expect(record(), "Back left the record open").toBeNull());
      expect(drawn.address()).toBe(threadsAt());
      expect(choice(THREADS_WORDS.choices.all)).toHaveAttribute("aria-pressed", "true");
      expect(rowIds(), "Back drew other rows than the list had shown").toEqual(shown);
    } finally {
      drawn.done();
    }
  });

  test("Escape with no caret in a box closes the record and returns to the list", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length).toBe(20));
      await pressRow(user, FIRST);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(record(), "Escape left the record open").toBeNull());
      expect(drawn.address()).toBe(threadsAt());
      expect(rows().length, "the list left with the record").toBe(20);
    } finally {
      drawn.done();
    }
  });

  test("Escape with the caret in a comment's box or a message's box takes the caret out, and the record and the words stay", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length).toBe(20));
      const message = rowIds().find((id) => id !== null && MESSAGE_ROOTS.has(id));
      expect(message, "All's first rows hold no message thread").toBeDefined();
      for (const id of [FIRST, message ?? ""]) {
        await pressRow(user, id);
        await user.click(footField());
        await user.type(footField(), "Words kept.");
        expect(footField()).toHaveFocus();
        await user.keyboard("{Escape}");
        expect(footField(), `Escape in ${id}'s box kept the caret there`).not.toHaveFocus();
        expect(record(), `Escape in ${id}'s box closed the record`).toHaveAttribute(
          "data-thread-record",
          id
        );
        expect(footField(), `Escape in ${id}'s box took its words`).toHaveValue("Words kept.");
        expect(drawn.address()).toBe(threadsAt(id));
      }
    } finally {
      drawn.done();
    }
  });

  test("a cold load of /threads/<id> that All's first pages hold opens the record with its row drawn, and sends no lookup", async () => {
    const drawn = drawAt(threadsAt(FIRST));
    try {
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", FIRST));
      await waitFor(() => expect(rowIds(), "the list draws no row of the record").toContain(FIRST));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(choice(THREADS_WORDS.choices.all)).toHaveAttribute("aria-pressed", "true");
      expect(lookupsSent(), "a record a page holds was looked up").toEqual([]);
    } finally {
      drawn.done();
    }
  });
});

describe("lookups in the view: record and line (R12, R15)", () => {
  test("a thread between agents that no page of All holds is looked up once All's first pages answered, once on each route, and opens under Agents with its row", async () => {
    const window = stubWindow(1440);
    answerThreads();
    answerLookups();
    const asks = serveHeld("get", "/api/v2/issues/{key}/ask-threads");
    const drawn = drawThreads(threadsAt(AGENTS));
    try {
      await waitFor(() => expect(document.querySelector("[data-thread-list]")).not.toBeNull());
      await waitFor(() => expect(drawn.client.isFetching(), "a read but the asks' is out").toBe(1));
      expect(lookupsRead(), "a lookup went before All's first pages answered").toEqual({
        asks: 0,
        comments: 0,
        messages: 0,
      });
      asks.release(asksThreadBody as AskThreadPage);
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", AGENTS));
      expect(choice(THREADS_WORDS.choices.agents)).toHaveAttribute("aria-pressed", "true");
      await waitFor(() => expect(rowIds(), "Agents draws no row of the record").toEqual([AGENTS]));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(lookupsRead(), "a lookup was sent other than once").toEqual({
        asks: 1,
        comments: 1,
        messages: 1,
      });
    } finally {
      asks.release(asksThreadBody as AskThreadPage);
      drawn.done();
      window.restore();
    }
  });

  test("an id that names no record of the issue draws the line for an address it cannot find", async () => {
    const drawn = drawAt(threadsAt(NOBODY), { lookups: true });
    try {
      await waitFor(() =>
        expect(main(), "the main column draws no line for the address").toHaveTextContent(
          ANSWER_LINES.threads_not_found
        )
      );
      expect(record()).toBeNull();
      expect(lookupsRead()).toEqual({ asks: 1, comments: 1, messages: 1 });
    } finally {
      drawn.done();
    }
  });

  test("an id that a build older than the page cannot read draws the older-build sentence, not the line for an address that names no record, and no lookup is sent again", async () => {
    // A build older than the page serves none of the three lookups' routes: its router answers
    // each attempt `404 NO_ROUTE`, which the client sends again after each of its waits before it
    // rejects with the rolling-release refusal (`isNoRoute`, `api/client.ts`). The waits run on
    // the fake clock, which the case's waits move.
    for (const route of ["asks", "comments", "messages"]) {
      serveRouterRefusal("get", `/api/v2/${route}/${NOBODY}`, "NO_ROUTE");
    }
    await onFakeClock(async () => {
      const drawn = drawAt(threadsAt(NOBODY));
      try {
        await waitFor(() =>
          expect(main(), "the main column draws no older-build sentence").toHaveTextContent(
            ANSWER_LINES.threads_older_build
          )
        );
        await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
        expect(
          main(),
          "the older build's answer drew the line for an address"
        ).not.toHaveTextContent(ANSWER_LINES.threads_not_found);
        expect(record()).toBeNull();
        expect(
          screen.queryByRole("button", { name: CONTROL_LABELS.retry }),
          "the older build's answer draws a Retry"
        ).toBeNull();
        // Each lookup is one read, made of the client's attempts of it.
        const attempts = NO_ROUTE_RETRY_DELAYS_MS.length + 1;
        expect(lookupsRead(), "a lookup the older build answered was read again").toEqual({
          asks: attempts,
          comments: attempts,
          messages: attempts,
        });
      } finally {
        drawn.done();
      }
    });
  });

  test("the line for an address that names no record stays drawn while an event reads the list's pages again, and no lookup is sent again", async () => {
    const drawn = drawAt(threadsAt(NOBODY), { lookups: true });
    // Answers the asks' pages read again, once the case holds them; nothing before.
    let releaseAsks = () => {};
    // The text of the main column at each moment it drew something other than the line.
    const gone: string[] = [];
    const watch = new MutationObserver(() => {
      const text = main()?.textContent ?? "";
      if (!text.includes(ANSWER_LINES.threads_not_found)) gone.push(text);
    });
    const asksRead = () => received({ method: "get", route: "/api/v2/issues/{key}/ask-threads" });
    try {
      await waitFor(() => expect(main()).toHaveTextContent(ANSWER_LINES.threads_not_found));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      // The asks' pages read again are held until the case answers them.
      const before = asksRead().length;
      const asks = serveHeld("get", "/api/v2/issues/{key}/ask-threads");
      releaseAsks = () => asks.release(asksThreadBody as AskThreadPage);
      watch.observe(document.body, { characterData: true, childList: true, subtree: true });
      // An ask event of the issue reads the asks' pages again (`api/event-refresh.ts`).
      await act(async () => {
        void drawn.client.invalidateQueries({ queryKey: ["asks", KEY] });
      });
      await waitFor(() =>
        expect(asksRead().length, "the asks' pages were not read again").toBeGreaterThan(before)
      );
      expect(main(), "the line went while the asks' pages were read again").toHaveTextContent(
        ANSWER_LINES.threads_not_found
      );
      await act(async () => releaseAsks());
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(gone, "the main column drew no line for a moment").toEqual([]);
      expect(main()).toHaveTextContent(ANSWER_LINES.threads_not_found);
      expect(lookupsRead()).toEqual({ asks: 1, comments: 1, messages: 1 });
    } finally {
      watch.disconnect();
      releaseAsks();
      drawn.done();
    }
  });

  test("an id that is no uuid draws the line at once and sends no lookup", async () => {
    const drawn = drawAt(threadsAt("not-a-thread"), { lookups: true });
    try {
      await waitFor(() => expect(main()).toHaveTextContent(ANSWER_LINES.threads_not_found));
      await waitFor(() => expect(rows().length).toBe(20));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(lookupsRead()).toEqual({ asks: 0, comments: 0, messages: 0 });
    } finally {
      drawn.done();
    }
  });
});
