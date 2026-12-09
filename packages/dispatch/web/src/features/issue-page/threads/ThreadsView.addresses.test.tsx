import { beforeAll, describe, expect, type Mock, spyOn, test } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";

import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import { issueMessagesQuery } from "../../../api/queries";
import type { MessageRead } from "../../../api/types";
import * as readersPlace from "../../doc/readers-place";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ANSWER_LINES, THREADS_WORDS } from "../page-words";
import { stubReads } from "../slots/stage-fixtures";
import ask404Body from "./fixtures/ask-404.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import comment404Body from "./fixtures/comment-404.json";
import commentsInBody from "./fixtures/comments-in.json";
import message404Body from "./fixtures/message-404.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import {
  answerThreads,
  drawThreads,
  KEY,
  stubColumn,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

/**
 * The addresses of Threads (dispatch://INFRA-5704/spec#b-r-addresses, R12, R15) over the server's
 * answers captured at the stack base (`fixtures/README.md`): a row pressed, Back, Escape with no
 * caret and with one, a cold load of `/threads/<id>`, and how lookups draw in the view (the
 * record a lookup gives under its own choice, and the line for an address that names no record).
 */

/** The newest thread of All's first pages, the reader's comment: a record a page holds. */
const FIRST = (commentsInBody as unknown as CommentThreadPage).threads?.[0]?.comment.id ?? "";
/** The roots of All's message threads. */
const MESSAGE_ROOTS = new Set(
  ((messagesInBody as unknown as MessageThreadPage).threads ?? []).map((row) => row.message.id)
);
/** The thread between agents, Agents' one row, which no page of All holds. */
const AGENTS_ROW = (messagesNoneBody as unknown as MessageThreadPage).threads?.[0];
const AGENTS = AGENTS_ROW?.message.id ?? "";
/** An id that names nothing on the server. */
const NOBODY = "00000000-0000-4000-8000-000000000000";

const rows = () => [...document.querySelectorAll<HTMLElement>("[data-thread-row]")];
const rowIds = () => rows().map((row) => row.getAttribute("data-thread-row"));
const record = () => document.querySelector("[data-thread-record]");
const main = () => document.querySelector<HTMLElement>("[data-thread-main]");
const choice = (name: string) =>
  screen.getByRole("button", { name: new RegExp(`^${name}( \\d+)?$`) });
const footField = () =>
  within(
    document.querySelector<HTMLElement>('[data-thread-box="foot"]') ?? document.body
  ).getByRole("textbox");

/** How many times each lookup was read, by the route. */
interface Lookups {
  asks: number;
  comments: number;
  messages: number;
}

/**
 * Answers R12's three lookups: the ask and the comment route each with its `404`, and the message
 * route with the thread between agents read by its root, as `GET /api/v1/messages/{id}` answers
 * a thread (its root and its replies), and its `404` for every other id. Agents' page is the
 * server's own, the thread between agents. Every other read is Threads' own (`answerThreads`).
 */
function answerLookups(): Lookups {
  const sent: Lookups = { asks: 0, comments: 0, messages: 0 };
  answerRequests(
    http.get("/api/v1/asks/:id", () => {
      sent.asks += 1;
      return Response.json(ask404Body, { status: 404 });
    }),
    http.get("/api/v1/comments/:id", () => {
      sent.comments += 1;
      return Response.json(comment404Body, { status: 404 });
    }),
    http.get("/api/v1/messages/:id", ({ params }) => {
      sent.messages += 1;
      return params.id === AGENTS && AGENTS_ROW !== undefined
        ? Response.json({ message: AGENTS_ROW.message, replies: AGENTS_ROW.replies })
        : Response.json(message404Body, { status: 404 });
    }),
    http.get("/api/v1/issues/:key/messages", ({ request }) =>
      new URL(request.url).searchParams.get("person") === "none"
        ? Response.json(messagesNoneBody)
        : undefined
    )
  );
  return sent;
}

/** Threads at 1440 px at `path`, every read answered. */
function drawAt(path: string, { lookups = false } = {}) {
  const window = stubWindow(1440);
  answerThreads();
  // Answered last, so each runs before Threads' own.
  const sent = lookups ? answerLookups() : undefined;
  const drawn = drawThreads(path);
  return {
    ...drawn,
    sent,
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
  // Content PG-2 and PG-5: the list shows one page at a time, and its next page replaces it.
  test("a row pressed pushes its address, and Back returns to the list with the same choice and the page it had shown", async () => {
    const drawn = drawAt(`${threadsAt()}?choice=all`);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rows().length, "All drew no row").toBe(20));
      const first = rowIds();
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.pager.next }));
      await waitFor(() => expect(rowIds()[0], "the Pager showed no next page").not.toBe(first[0]));
      const shown = rowIds();
      expect(shown.length, "the next page holds more than 20 rows").toBeLessThanOrEqual(20);
      expect(
        shown.filter((id) => first.includes(id)),
        "a row stands on two pages"
      ).toEqual([]);
      const pressed = shown[10] ?? "";
      await pressRow(user, pressed);
      expect(drawn.address(), "the row did not open its record's address").toBe(threadsAt(pressed));
      drawn.back();
      await waitFor(() => expect(record(), "Back left the record open").toBeNull());
      expect(drawn.address()).toBe(threadsAt());
      expect(choice(THREADS_WORDS.choices.all)).toHaveAttribute("aria-pressed", "true");
      expect(rowIds(), "Back drew another page than the list had shown").toEqual(shown);
    } finally {
      drawn.done();
    }
  });

  // CH-2 and CH-5: a nonempty unread answer chooses Waiting, and pressing that chosen part
  // names it in the address without changing the list.
  test("a press of the choice that is on names it in an address that named none", async () => {
    const drawn = drawAt(threadsAt());
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      expect(rows().length, "Waiting drew no row").toBeGreaterThan(0);
      const before = rowIds();
      expect(drawn.query(), "the address names a choice before any press").toBe("");
      expect(choice(THREADS_WORDS.choices.waiting)).toHaveAttribute("aria-pressed", "true");
      await user.click(choice(THREADS_WORDS.choices.waiting));
      await waitFor(() =>
        expect(drawn.query(), "a press of Waiting named no choice").toBe("?choice=waiting")
      );
      expect(drawn.address()).toBe(threadsAt());
      expect(rowIds(), "pressing Waiting changed its list").toEqual(before);
      await user.click(choice(THREADS_WORDS.choices.mine));
      await waitFor(() => expect(drawn.query()).toBe("?choice=mine"));
      await user.click(choice(THREADS_WORDS.choices.mine));
      expect(drawn.query(), "a press of the choice named moved the address").toBe("?choice=mine");
    } finally {
      drawn.done();
    }
  });

  test("Escape with no caret in a box closes the record and returns to the list", async () => {
    const drawn = drawAt(`${threadsAt()}?choice=all`);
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
    const drawn = drawAt(`${threadsAt()}?choice=all`);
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
    const lookups = [
      spyOn(api, "getAsk"),
      spyOn(api, "getComment"),
      spyOn(api, "getMessageThread"),
    ];
    const drawn = drawAt(threadsAt(FIRST));
    try {
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", FIRST));
      await waitFor(() => expect(rowIds(), "the list draws no row of the record").toContain(FIRST));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(choice(THREADS_WORDS.choices.all)).toHaveAttribute("aria-pressed", "true");
      for (const lookup of lookups) {
        expect(lookup, "a record a page holds was looked up").not.toHaveBeenCalled();
      }
    } finally {
      for (const lookup of lookups) lookup.mockRestore();
      drawn.done();
    }
  });
});

describe("lookups in the view: record and line (R12, R15)", () => {
  test("a thread between agents that no page of All holds is looked up once All's first pages answered, once on each route, and opens under Agents with its row", async () => {
    const window = stubWindow(1440);
    const asks = Promise.withResolvers<void>();
    answerThreads();
    const sent = answerLookups();
    answerRequests(
      http.get("/api/v1/issues/:key/asks", async () => {
        await asks.promise;
        return Response.json(asksThreadBody);
      })
    );
    const drawn = drawThreads(threadsAt(AGENTS));
    try {
      await waitFor(() => expect(document.querySelector("[data-thread-list]")).not.toBeNull());
      await waitFor(() => expect(drawn.client.isFetching(), "a read but the asks' is out").toBe(1));
      expect(sent, "a lookup went before All's first pages answered").toEqual({
        asks: 0,
        comments: 0,
        messages: 0,
      });
      asks.resolve();
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", AGENTS));
      expect(choice(THREADS_WORDS.choices.agents)).toHaveAttribute("aria-pressed", "true");
      await waitFor(() => expect(rowIds(), "Agents draws no row of the record").toEqual([AGENTS]));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(sent, "a lookup was sent other than once").toEqual({
        asks: 1,
        comments: 1,
        messages: 1,
      });
    } finally {
      asks.resolve();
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
      expect(drawn.sent).toEqual({ asks: 1, comments: 1, messages: 1 });
    } finally {
      drawn.done();
    }
  });

  test("the line for an address that names no record stays drawn while an event reads the list's pages again, and no lookup is sent again", async () => {
    const drawn = drawAt(threadsAt(NOBODY), { lookups: true });
    const asks = Promise.withResolvers<void>();
    // The text of the main column at each moment it drew something other than the line.
    const gone: string[] = [];
    const watch = new MutationObserver(() => {
      const text = main()?.textContent ?? "";
      if (!text.includes(ANSWER_LINES.threads_not_found)) gone.push(text);
    });
    try {
      await waitFor(() => expect(main()).toHaveTextContent(ANSWER_LINES.threads_not_found));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      // The asks' pages read again are held until the case answers them.
      let asksRead = 0;
      answerRequests(
        http.get("/api/v1/issues/:key/asks", async () => {
          asksRead += 1;
          await asks.promise;
          return Response.json(asksThreadBody);
        })
      );
      watch.observe(document.body, { characterData: true, childList: true, subtree: true });
      // An ask event of the issue reads the asks' pages again (`api/event-refresh.ts`).
      await act(async () => {
        void drawn.client.invalidateQueries({ queryKey: ["asks", KEY] });
      });
      await waitFor(() =>
        expect(asksRead, "the asks' pages were not read again").toBeGreaterThan(0)
      );
      expect(main(), "the line went while the asks' pages were read again").toHaveTextContent(
        ANSWER_LINES.threads_not_found
      );
      await act(async () => asks.resolve());
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(gone, "the main column drew no line for a moment").toEqual([]);
      expect(main()).toHaveTextContent(ANSWER_LINES.threads_not_found);
      expect(drawn.sent).toEqual({ asks: 1, comments: 1, messages: 1 });
    } finally {
      watch.disconnect();
      asks.resolve();
      drawn.done();
    }
  });

  test("an id that is no uuid draws the line at once and sends no lookup", async () => {
    const drawn = drawAt(threadsAt("not-a-thread"), { lookups: true });
    try {
      await waitFor(() => expect(main()).toHaveTextContent(ANSWER_LINES.threads_not_found));
      await waitFor(() => expect(rows().length).toBe(20));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(drawn.sent).toEqual({ asks: 0, comments: 0, messages: 0 });
    } finally {
      drawn.done();
    }
  });
});

/** An old addressed entry outside the newest 200. The quoted case also keeps a foreign sibling
 * and an omitted parent, so grouping the newest page alone cannot reconstruct its record. */
function oldMessageThread(quoted: boolean): MessageRead {
  if (AGENTS_ROW === undefined) throw new Error("The fixtures hold no thread between agents.");
  const template = AGENTS_ROW.replies?.[0];
  if (template === undefined) throw new Error("The thread between agents holds no reply.");
  const block = (messagesInBody as unknown as MessageThreadPage).threads
    ?.flatMap((row) => row.replies ?? [])
    .find((reply) => reply.reply_block !== null)?.reply_block;
  if (block === undefined || block === null) throw new Error("The fixtures hold no message quote.");
  const id = (n: number) => `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;
  const replies = Array.from({ length: quoted ? 206 : 202 }, (_, index) => {
    const n = index + 1;
    return {
      ...template,
      body: `Old-address reply ${n}.`,
      created_at: new Date(Date.UTC(2026, 10, 27, 0, 0, n)).toISOString(),
      id: id(n),
      in_reply_to: quoted && n > 1 && n !== 4 ? id(n === 5 ? 3 : 1) : AGENTS,
      reply_block: quoted && n === 1 ? block : null,
    };
  });
  return { message: AGENTS_ROW.message, replies };
}

/** The row's compact answer, not a second full conversation. */
function oldMessageRow(thread: MessageRead) {
  return {
    authors: [thread.message.author, ...(thread.replies ?? []).map((reply) => reply.author)],
    last_activity_at: thread.replies?.at(-1)?.created_at ?? thread.message.created_at,
    message: thread.message,
    replies: thread.replies?.slice(-5),
    reply_count: thread.replies?.length ?? 0,
  };
}

/** Answers the existing bounded cursor read and records every requested page. */
function answerOldMessagePages(thread: MessageRead, gate: Promise<void> = Promise.resolve()) {
  const reads: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v1/asks/:id", () => Response.json(ask404Body, { status: 404 })),
    http.get("/api/v1/comments/:id", () => Response.json(comment404Body, { status: 404 })),
    http.get("/api/v1/messages/:id", async ({ request }) => {
      const query = new URL(request.url).searchParams;
      reads.push(query);
      await gate;
      const replies = thread.replies ?? [];
      const before = query.get("replies_before");
      const end =
        before === null ? replies.length : replies.findIndex((reply) => reply.id === before);
      const start = Math.max(0, end - Number(query.get("replies_limit") ?? replies.length));
      return Response.json({
        message: thread.message,
        replies: replies.slice(start, end),
        replies_before: start > 0 ? replies[start]?.id : undefined,
        replies_remaining: start,
      });
    })
  );
  return reads;
}

describe("old message addresses keep their bounded R8 record", () => {
  for (const { quoted, agents } of [
    { agents: true, quoted: false },
    { agents: true, quoted: true },
    { agents: false, quoted: false },
  ]) {
    test(`/messages/<old-reply> opens ${quoted ? "its old quote-root" : "its 202-reply thread"} under ${agents ? "Agents" : "All"} without walking pages`, async () => {
      const original = oldMessageThread(quoted);
      const conversation = agents
        ? original
        : { ...original, message: { ...original.message, deliveries: [], target: null } };
      const replies = conversation.replies ?? [];
      const target = replies[quoted ? 1 : 0]?.id ?? "";
      const root = quoted ? (replies[0]?.id ?? "") : AGENTS;
      const window = stubWindow(2560);
      const column = stubColumn(2088);
      const stubs = stubReads();
      (api.listIssueMessages as Mock<typeof api.listIssueMessages>).mockResolvedValue([
        conversation,
      ]);
      answerThreads({
        messages: () => ({
          remaining: 0,
          threads: agents ? [] : [oldMessageRow(conversation)],
        }),
      });
      answerRequests(
        http.get("/api/v1/issues/:key/messages", ({ request }) =>
          new URL(request.url).searchParams.get("person") === "none"
            ? Response.json({ remaining: 0, threads: [oldMessageRow(conversation)] })
            : undefined
        )
      );
      const first = Promise.withResolvers<void>();
      const reads = answerOldMessagePages(conversation, first.promise);
      const drawn = drawThreads(`/issues/${KEY}/messages/${target}`, { stage: true });
      const user = userEvent.setup();
      try {
        await waitFor(() => expect(drawn.address()).toBe(threadsAt(root)));
        await waitFor(() => expect(reads).toHaveLength(1));
        expect(document.querySelector(`[data-thread-entry="${target}"]`)).toBeNull();
        await act(async () => first.resolve());
        await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", root));
        const entry = document.querySelector(`[data-thread-entry="${target}"]`);
        expect(entry, "the address lost its old reply").not.toBeNull();
        await waitFor(() => expect(entry).toHaveFocus());
        expect(choice(THREADS_WORDS.choices[agents ? "agents" : "all"])).toHaveAttribute(
          "aria-pressed",
          "true"
        );
        expect(document.querySelectorAll(`[data-thread-entry="${target}"]`)).toHaveLength(1);
        expect(record()?.querySelectorAll("[data-thread-entry]")).toHaveLength(202);
        expect(record()).toHaveTextContent(quoted ? "204 replies" : "202 replies");
        if (quoted) {
          expect(record()?.querySelector("[data-thread-quote]")).not.toBeNull();
          expect(record()?.querySelector(`[data-thread-entry="${AGENTS}"]`)).toBeNull();
          expect(record()?.querySelector(`[data-thread-entry="${replies[3]?.id}"]`)).toBeNull();
        }
        await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
        expect(reads.map((query) => [...query])).toEqual([[["replies_limit", "200"]]]);
        expect(api.listIssueMessages).toHaveBeenCalledTimes(1);
        await user.click(
          within(record() as HTMLElement).getByRole("button", {
            name: `Show ${quoted ? 3 : 1} earlier ${quoted ? "replies" : "reply"}`,
          })
        );
        await waitFor(() =>
          expect(record()?.querySelectorAll("[data-thread-entry]")).toHaveLength(quoted ? 205 : 203)
        );
        expect(document.querySelectorAll(`[data-thread-entry="${target}"]`)).toHaveLength(1);
        expect(record()).toHaveTextContent(quoted ? "204 replies" : "202 replies");
        expect(reads).toHaveLength(2);
        expect(reads[1]?.get("replies_limit")).toBe("200");
        expect(reads[1]?.get("replies_before")).toBe(replies.at(-200)?.id ?? "");
        expect(api.listIssueMessages).toHaveBeenCalledTimes(1);
        await user.click(
          within(record() as HTMLElement).getByRole("button", { name: "Show fewer replies" })
        );
        const field = footField();
        await user.type(field, "The old address keeps this draft.");
        await act(async () => {
          drawn.client.setQueryData(issueMessagesQuery(KEY).queryKey, [{ ...conversation }]);
        });
        column.resize(2100);
        expect(field).toHaveFocus();
        expect(field).toHaveValue("The old address keeps this draft.");
        expect(document.querySelector(`[data-thread-entry="${target}"]`)).toBeNull();
        expect(reads).toHaveLength(2);
      } finally {
        first.resolve();
        drawn.done();
        for (const stub of stubs) stub.mockRestore();
        column.restore();
        window.restore();
      }
    });
  }

  for (const cacheFirst of [false, true]) {
    test(`a pending old entry focuses when ${cacheFirst ? "its bounded page follows the cache" : "the cache follows its bounded page"}`, async () => {
      const conversation = oldMessageThread(false);
      const target = conversation.replies?.[0]?.id ?? "";
      const window = stubWindow(2560);
      const column = stubColumn(2088);
      const unpaged = spyOn(api, "listIssueMessages");
      const sheet = document.createElement("style");
      sheet.textContent = "[data-thread-main] { overflow-y: auto; }";
      document.head.append(sheet);
      const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
        this: Element
      ) {
        if (this.matches(`[data-thread-entry="${target}"]`)) return new DOMRect(0, 2600, 1166, 100);
        if (this.matches("[data-thread-main]")) return new DOMRect(0, 100, 1166, 1340);
        return new DOMRect();
      });
      const moves = spyOn(readersPlace, "moveTheBox");
      answerThreads({ messages: () => ({ remaining: 0, threads: [oldMessageRow(conversation)] }) });
      const first = Promise.withResolvers<void>();
      const reads = answerOldMessagePages(conversation, first.promise);
      const drawn = drawThreads(`${threadsAt()}?choice=all`);
      try {
        await waitFor(() => expect(rowIds()).toContain(AGENTS));
        drawn.go(threadsAt(AGENTS), { state: { threadEntry: target } });
        await waitFor(() => expect(reads).toHaveLength(1));
        expect(document.querySelector(`[data-thread-entry="${target}"]`)).toBeNull();
        moves.mockClear();
        if (cacheFirst) {
          await act(async () => {
            drawn.client.setQueryData(issueMessagesQuery(KEY).queryKey, [conversation]);
          });
        }
        await act(async () => first.resolve());
        if (!cacheFirst) {
          await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
          expect(document.querySelector(`[data-thread-entry="${target}"]`)).toBeNull();
          await act(async () => {
            drawn.client.setQueryData(issueMessagesQuery(KEY).queryKey, [conversation]);
          });
        }
        await waitFor(() =>
          expect(document.querySelector(`[data-thread-entry="${target}"]`)).toHaveFocus()
        );
        expect(document.querySelectorAll(`[data-thread-entry="${target}"]`)).toHaveLength(1);
        expect(record()?.querySelectorAll("[data-thread-entry]")).toHaveLength(202);
        expect(
          moves.mock.calls.some(([box, distance]) => box === main() && distance > 0),
          "the pending target mounted without placement in the record column"
        ).toBe(true);
        expect(
          moves.mock.calls.some(([box]) => box === null),
          "revealing the late target moved the surrounding page"
        ).toBe(false);
        expect(reads).toHaveLength(1);
        expect(unpaged).not.toHaveBeenCalled();
        await userEvent
          .setup()
          .click(
            within(record() as HTMLElement).getByRole("button", { name: "Show fewer replies" })
          );
        expect(document.querySelector(`[data-thread-entry="${target}"]`)).toBeNull();
        drawn.go(threadsAt(AGENTS), { state: { threadEntry: NOBODY } });
        drawn.back();
        await waitFor(() =>
          expect(document.querySelector(`[data-thread-entry="${target}"]`)).toHaveFocus()
        );
        expect(reads).toHaveLength(1);
      } finally {
        first.resolve();
        drawn.done();
        moves.mockRestore();
        rect.mockRestore();
        sheet.remove();
        unpaged.mockRestore();
        column.restore();
        window.restore();
      }
    });
  }
});
