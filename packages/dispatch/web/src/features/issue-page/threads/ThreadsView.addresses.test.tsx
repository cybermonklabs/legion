import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
// biome-ignore lint/style/noRestrictedImports: user-event has no form for a key pressed during an IME composition or, as Safari sends it, just after one.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";

import {
  commentAnswer,
  commentThreadsAnswer,
  movedThreadPage,
} from "../../../__tests__/comment-fixture";
import { COMPOSITION_MARKS } from "../../../__tests__/composition-marks";
import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import type { CommentWithTrees } from "../../../api/types";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ANSWER_LINES, DASHBOARD_WORDS, THREADS_WORDS } from "../page-words";
import ask404Body from "./fixtures/ask-404.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import comment404Body from "./fixtures/comment-404.json";
import commentsInBody from "./fixtures/comments-in.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { answerThreads, drawThreads, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

const FIRST = (commentsInBody as unknown as CommentThreadPage).threads?.[0]?.comment.id ?? "";
const MESSAGE_ROOTS = new Set(
  ((messagesInBody as unknown as MessageThreadPage).threads ?? []).map((row) => row.message.id)
);
const AGENTS_ROW = (messagesNoneBody as unknown as MessageThreadPage).threads?.[0];
const AGENTS = AGENTS_ROW?.message.id ?? "";
const NOBODY = "00000000-0000-4000-8000-000000000000";

const rows = () => [...document.querySelectorAll<HTMLElement>("[data-thread-row]")];
const rowIds = () => rows().map((row) => row.getAttribute("data-thread-row"));
const record = () => document.querySelector("[data-thread-record]");
const main = () => document.querySelector<HTMLElement>("[data-thread-main]");
const choice = (name: string) => screen.getByRole("button", { name });
const footField = () =>
  within(
    document.querySelector<HTMLElement>('[data-thread-box="foot"]') ?? document.body
  ).getByRole("textbox");

interface Lookups {
  asks: number;
  comments: number;
}

function answerLookups(): Lookups {
  const sent: Lookups = { asks: 0, comments: 0 };
  const agents = movedThreadPage(messagesNoneBody as unknown as MessageThreadPage);
  const agentsThread = agents.threads?.[0];
  answerRequests(
    http.get("/api/v1/asks/:id", () => {
      sent.asks += 1;
      return Response.json(ask404Body, { status: 404 });
    }),
    http.get("/api/v2/comments/:id", ({ params }) => {
      sent.comments += 1;
      return params.id === AGENTS && agentsThread !== undefined
        ? Response.json(commentAnswer(agentsThread))
        : Response.json(comment404Body, { status: 404 });
    }),
    http.get("/api/v2/issues/:key/comment-threads", ({ request }) =>
      new URL(request.url).searchParams.get("person") === "none"
        ? Response.json(commentThreadsAnswer(agents))
        : undefined
    )
  );
  return sent;
}

function drawAt(path: string, { lookups = false } = {}) {
  const window = stubWindow(1440);
  answerThreads();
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

  test.each(COMPOSITION_MARKS)(
    "an Escape that ends an IME composition in a message's box, marked by %s, leaves the caret and the words there and the record open",
    async (_mark, composing) => {
      const drawn = drawAt(threadsAt());
      const user = userEvent.setup();
      try {
        await waitFor(() => expect(rows().length).toBe(20));
        const message = rowIds().find((id) => id !== null && MESSAGE_ROOTS.has(id)) ?? "";
        expect(message, "All's first rows hold no message thread").not.toBe("");
        await pressRow(user, message);
        await user.click(footField());
        await user.type(footField(), "Words kept.");
        // user-event has no form for this: it cannot mark a key as an IME composition.
        fireEvent.keyDown(footField(), { ...composing, key: "Escape" });
        expect(footField(), "the composition's Escape took the caret out of the box").toHaveFocus();
        expect(footField(), "the composition's Escape took the box's words").toHaveValue(
          "Words kept."
        );
        expect(record(), "the composition's Escape closed the record").toHaveAttribute(
          "data-thread-record",
          message
        );
        expect(drawn.address()).toBe(threadsAt(message));
      } finally {
        drawn.done();
      }
    }
  );

  test("a cold load of /threads/<id> that All's first pages hold opens the record with its row drawn, and sends no lookup", async () => {
    const lookups = [spyOn(api, "getAsk"), spyOn(api, "getComment")];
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
      });
      asks.resolve();
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", AGENTS));
      expect(choice(THREADS_WORDS.choices.agents)).toHaveAttribute("aria-pressed", "true");
      await waitFor(() => expect(rowIds(), "Agents draws no row of the record").toEqual([AGENTS]));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(sent, "a lookup was sent other than once").toEqual({ asks: 1, comments: 1 });
    } finally {
      asks.resolve();
      drawn.done();
      window.restore();
    }
  });

  test("a thread between agents that no page of All holds and whose quoted post was deleted opens under All", async () => {
    const window = stubWindow(1440);
    answerThreads();
    answerLookups();
    const thread = movedThreadPage(messagesNoneBody as unknown as MessageThreadPage).threads?.[0];
    const [answer, ...later] = thread?.replies ?? [];
    if (thread === undefined || answer === undefined) throw new Error("The page holds no answer.");
    const quoting: CommentWithTrees = {
      ...answer,
      reply_block: {
        block_id: "b1",
        deleted_at: answer.created_at,
        node: `comment/${AGENTS}#b1`,
        quote_withheld: true,
        removed: true,
        text: "",
      },
    };
    answerRequests(
      http.get("/api/v2/comments/:id", () =>
        Response.json({ ...thread.comment, replies: [quoting, ...later] })
      )
    );
    const drawn = drawThreads(threadsAt(AGENTS));
    try {
      await waitFor(() => expect(record()).toHaveAttribute("data-thread-record", AGENTS));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      expect(choice(THREADS_WORDS.choices.all)).toHaveAttribute("aria-pressed", "true");
    } finally {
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
      expect(drawn.sent).toEqual({ asks: 1, comments: 1 });
    } finally {
      drawn.done();
    }
  });

  test("the line for an address that names no record stays drawn while an event reads the list's pages again, and no lookup is sent again", async () => {
    const drawn = drawAt(threadsAt(NOBODY), { lookups: true });
    const asks = Promise.withResolvers<void>();
    const gone: string[] = [];
    const watch = new MutationObserver(() => {
      const text = main()?.textContent ?? "";
      if (!text.includes(ANSWER_LINES.threads_not_found)) gone.push(text);
    });
    try {
      await waitFor(() => expect(main()).toHaveTextContent(ANSWER_LINES.threads_not_found));
      await waitFor(() => expect(drawn.client.isFetching(), "a read is still out").toBe(0));
      let asksRead = 0;
      answerRequests(
        http.get("/api/v1/issues/:key/asks", async () => {
          asksRead += 1;
          await asks.promise;
          return Response.json(asksThreadBody);
        })
      );
      watch.observe(document.body, { characterData: true, childList: true, subtree: true });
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
      expect(drawn.sent).toEqual({ asks: 1, comments: 1 });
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
      expect(drawn.sent).toEqual({ asks: 0, comments: 0 });
    } finally {
      drawn.done();
    }
  });
});
