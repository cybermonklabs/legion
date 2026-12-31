import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import type { AskThreadPage, CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import type { InfiniteData } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event has no form for a key pressed during an IME composition or, as Safari sends it, just after one.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";

import { appQueryClient } from "../../../__tests__/app-query-client";
import { COMPOSITION_MARKS } from "../../../__tests__/composition-marks";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { answerRequests } from "../../../__tests__/network";
import { ApiError, api } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ANSWER_LINES, DASHBOARD_WORDS, THREADS_WORDS } from "../page-words";
import ask404Body from "./fixtures/ask-404.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import comment404Body from "./fixtures/comment-404.json";
import commentsInBody from "./fixtures/comments-in.json";
import message404Body from "./fixtures/message-404.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import repliesLimitBody from "./fixtures/replies-limit-200.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { messageThreadQuery, messageThreadsQuery } from "./thread-reads";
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
  messages: number;
}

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

test("Threads masks a separately refused approval document in the list and open record", async () => {
  const root = (asksThreadBody as unknown as AskThreadPage).threads?.[0];
  if (root === undefined) throw new Error("The Threads fixture has no ask.");
  const question = "Approve Runbook (version 4) and Harbor Notes (version 7)? Check the rollback.";
  const lead = { artifact_id: "runbook", name: "Runbook", requested_version: 4, version: 4 };
  const secondary = {
    artifact_id: "harbor-notes",
    name: "Harbor Notes",
    requested_version: 7,
    version: 7,
  };
  const ask = {
    ...root,
    approval: { ...lead, documents: [lead, secondary] },
    kind: "approval",
    question,
    question_tree: {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: question }] }],
    },
  };
  const viewport = stubWindow(1440);
  const repliesReads: Partial<Record<"dashboard" | "owner", string | null>> = {};
  answerThreads({ asks: () => ({ ...asksThreadBody, threads: [ask], before: null }) });
  answerRequests(
    http.get("/api/v1/me/replies", ({ request }) => {
      const params = new URL(request.url).searchParams;
      const limited = params.has("limit");
      const includesDocuments = params.get("approval_documents");
      repliesReads[limited ? "owner" : "dashboard"] = includesDocuments;
      if (limited) return Response.json(repliesLimitBody);
      const row = {
        ...repliesUnreadBody.rows[0],
        ask_type: "approval",
        kind: "ask",
        ref: `/issues/${KEY}/asks/${root.id}`,
        subject: question,
        thread_id: root.id,
        ...(includesDocuments !== "true"
          ? {}
          : {
              approval_documents: [
                lead,
                { ...secondary, address: { issue_key: KEY, slug: "harbor-notes" } },
              ],
            }),
      };
      return Response.json({ ...repliesUnreadBody, rows: [row], total: 1 });
    })
  );
  const drawn = drawThreads(threadsAt(), { client: appQueryClient() });
  try {
    const user = userEvent.setup();
    await waitFor(() => expect(rowIds()).toContain(root.id));
    const firstLine = () =>
      rows()
        .find((row) => row.getAttribute("data-thread-row") === root.id)
        ?.querySelector("[data-thread-first-line]");
    expect(firstLine()).toHaveTextContent(`${question.split("?")[0]}?`);
    await pressRow(user, root.id);
    await waitFor(() => expect(record()).toHaveTextContent(question));

    const refusal = new ApiError(403, { code: "FORBIDDEN" });
    await act(async () => {
      await expect(
        drawn.client.fetchQuery({
          queryKey: ["artifacts", KEY, "harbor-notes"],
          queryFn: () => Promise.reject(refusal),
          retry: false,
        })
      ).rejects.toBe(refusal);
    });
    const redacted = "Approve Runbook (version 4) and a document? Check the rollback.";
    await waitFor(() => {
      expect(firstLine()).toHaveTextContent(`${redacted.split("?")[0]}?`);
      expect(record()).toHaveTextContent(redacted);
    });
    expect(firstLine()).not.toHaveTextContent(/Harbor Notes|version 7/);
    expect(record()).not.toHaveTextContent(/Harbor Notes|version 7/);
    await waitFor(() => expect(repliesReads).toEqual({ dashboard: "true", owner: "true" }));
  } finally {
    drawn.done();
    drawn.client.clear();
    viewport.restore();
  }
});

test("a refused Agents list leaves All's message rows and their open record visible", async () => {
  const window = stubWindow(1440);
  const user = userEvent.setup();
  const sent = answerThreads();
  answerRequests(
    http.get("/api/v1/issues/:key/messages", ({ request }) =>
      new URL(request.url).searchParams.get("person") === "none"
        ? Response.json(message404Body, { status: 403 })
        : undefined
    )
  );
  const drawn = drawThreads(threadsAt(), { client: appQueryClient() });
  try {
    await waitFor(() => expect(rowIds()).toContain(FIRST));
    const message = rowIds().find((id) => id !== null && MESSAGE_ROOTS.has(id)) ?? "";
    expect(message).not.toBe("");
    await pressRow(user, message);
    await user.click(choice(THREADS_WORDS.choices.agents));
    await screen.findByText(ANSWER_LINES.threads_unreadable);
    expect(record()).toHaveAttribute("data-thread-record", message);
    await user.click(choice(THREADS_WORDS.choices.all));
    const before = sent.messages;
    await act(async () => {
      await drawn.client.refetchQueries({
        exact: true,
        queryKey: messageThreadsQuery(KEY, "in").queryKey,
      });
    });
    expect(sent.messages).toBe(before + 1);
    expect(rowIds()).toContain(message);
    expect(rowIds()).toContain(FIRST);
    expect(record()).toHaveAttribute("data-thread-record", message);
  } finally {
    drawn.done();
    window.restore();
  }
});

test("a direct message answer remains visible when the Agents list refuses its own read", async () => {
  const window = stubWindow(1440);
  answerThreads();
  const sent = answerLookups();
  answerRequests(
    http.get("/api/v1/issues/:key/messages", ({ request }) =>
      new URL(request.url).searchParams.get("person") === "none"
        ? Response.json(message404Body, { status: 403 })
        : undefined
    )
  );
  const drawn = drawThreads(threadsAt(AGENTS), { client: appQueryClient() });
  try {
    await screen.findByText(ANSWER_LINES.threads_unreadable);
    expect(sent.messages).toBe(1);
    expect(rowIds()).not.toContain(AGENTS);
    expect(record()).toHaveAttribute("data-thread-record", AGENTS);
  } finally {
    drawn.done();
    window.restore();
  }
});

test("a refused source and a refused item keep a previously visible Agents record out of the pane", async () => {
  if (AGENTS_ROW === undefined) throw new Error("the recorded page holds no agent thread");
  const stale = { message: AGENTS_ROW.message, replies: AGENTS_ROW.replies };
  const window = stubWindow(1440);
  const user = userEvent.setup();
  const item = Promise.withResolvers<Response>();
  answerThreads();
  answerLookups();
  answerRequests(http.get("/api/v1/messages/:id", () => item.promise));
  const drawn = drawThreads(threadsAt(), { client: appQueryClient() });
  try {
    await waitFor(() => expect(rowIds()).toContain(FIRST));
    await user.click(choice(THREADS_WORDS.choices.agents));
    await waitFor(() => expect(rowIds()).toContain(AGENTS));
    await pressRow(user, AGENTS);

    const source = messageThreadsQuery(KEY, "none");
    let status = 429;
    answerRequests(
      http.get("/api/v1/issues/:key/messages", ({ request }) =>
        new URL(request.url).searchParams.get("person") === "none"
          ? Response.json(message404Body, { headers: { "Retry-After": "0" }, status })
          : undefined
      )
    );
    await act(async () => {
      await drawn.client.refetchQueries({ exact: true, queryKey: source.queryKey });
    });
    await screen.findByText(ANSWER_LINES.threads_unreadable);
    expect(rowIds()).toContain(AGENTS);
    expect(record()).toHaveAttribute("data-thread-record", AGENTS);

    status = 403;
    await act(async () => {
      await drawn.client.refetchQueries({ exact: true, queryKey: source.queryKey });
    });
    await waitFor(() => expect(record()).toBeNull());
    expect(rowIds()).not.toContain(AGENTS);
    await user.click(choice(THREADS_WORDS.choices.all));
    expect(rowIds()).toContain(FIRST);
    expect(record()).toBeNull();

    item.resolve(Response.json(message404Body, { status: 403 }));
    await screen.findByText(ANSWER_LINES.threads_not_found);
    drawn.go(threadsAt());
    act(() => {
      drawn.client.setQueryData(source.queryKey, {
        pageParams: [null],
        pages: [messagesNoneBody as unknown as MessageThreadPage],
      });
      drawn.client.setQueryData(messageThreadQuery(KEY, AGENTS).queryKey, stale);
    });
    drawn.go(threadsAt(AGENTS));
    expect(record()).toBeNull();
    await afterFrameAndTasks();
    expect(screen.getByText(ANSWER_LINES.threads_not_found)).toBeInTheDocument();
    expect(record()).toBeNull();
    expect(rowIds()).toContain(FIRST);

    const fresh = {
      ...stale,
      message: { ...stale.message, body: "The freshly authorized message" },
    };
    answerRequests(http.get("/api/v1/messages/:id", () => Response.json(fresh)));
    await act(async () => {
      await drawn.client.fetchQuery({ ...messageThreadQuery(KEY, AGENTS), staleTime: 0 });
    });
    expect(await screen.findByText("The freshly authorized message")).toBeInTheDocument();
    expect(record()).toHaveAttribute("data-thread-record", AGENTS);
  } finally {
    item.resolve(Response.json(message404Body, { status: 403 }));
    drawn.done();
    window.restore();
  }
});

test("a warm detail stays hidden after its Agents list refuses until a fresh detail answer", async () => {
  const agentRow = AGENTS_ROW;
  if (agentRow === undefined) throw new Error("the recorded page holds no agent thread");
  const detail = (body: string) => ({
    message: { ...agentRow.message, body },
    replies: null,
  });
  const warm = detail("The earlier direct answer");
  const listed = detail("The answer from the Agents list");
  const fresh = detail("The freshly authorized detail");
  const window = stubWindow(1440);
  const user = userEvent.setup();
  const pending = Promise.withResolvers<void>();
  const source = messageThreadsQuery(KEY, "none").queryKey;
  const item = messageThreadQuery(KEY, AGENTS).queryKey;
  let list = () => Response.json({ before: null, remaining: 0, threads: [] });
  let open: () => Response | Promise<Response> = () => Response.json(warm);
  answerThreads();
  answerLookups();
  answerRequests(
    http.get("/api/v1/messages/:id", () => open()),
    http.get("/api/v1/issues/:key/messages", ({ request }) =>
      new URL(request.url).searchParams.get("person") === "none" ? list() : undefined
    )
  );
  const drawn = drawThreads(threadsAt(AGENTS), { client: appQueryClient() });
  try {
    await waitFor(() => expect(record()).toHaveTextContent("The earlier direct answer"));
    drawn.go(threadsAt());
    await user.click(choice(THREADS_WORDS.choices.agents));
    list = () =>
      Response.json({
        before: null,
        remaining: 0,
        threads: [{ ...agentRow, ...listed }],
      });
    await act(async () => {
      await drawn.client.refetchQueries({ exact: true, queryKey: source });
    });
    await waitFor(() => expect(rowIds()).toContain(AGENTS));
    await pressRow(user, AGENTS);
    expect(record()).toHaveTextContent("The answer from the Agents list");

    open = async () => {
      await pending.promise;
      return Response.json(
        { error: "unavailable" },
        { headers: { "Retry-After": "0" }, status: 503 }
      );
    };
    list = () => Response.json(message404Body, { status: 403 });
    await act(async () => {
      await drawn.client.refetchQueries({ exact: true, queryKey: source });
    });
    await waitFor(() => expect(record()).toBeNull());
    expect(rowIds()).not.toContain(AGENTS);
    await waitFor(() => expect(drawn.client.getQueryState(item)?.fetchStatus).toBe("fetching"));

    pending.resolve();
    const pane = within(main() ?? document.body);
    await pane.findByText(ANSWER_LINES.threads_unreadable);
    expect(record()).toBeNull();
    expect(drawn.client.getQueryData<typeof warm>(item)).toEqual(warm);
    open = () => Response.json(fresh);
    await user.click(pane.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(record()).toHaveTextContent("The freshly authorized detail"));
    expect(rowIds()).not.toContain(AGENTS);
  } finally {
    pending.resolve();
    drawn.done();
    window.restore();
  }
});

test("an unselected Agents message stays hidden after its list refuses", async () => {
  const fixture = AGENTS_ROW;
  if (fixture === undefined) throw new Error("the recorded page holds no agent thread");
  const detail = (id: string, body: string) => ({
    message: { ...fixture.message, body, id, in_reply_to: null, issue_key: KEY },
    replies: null,
  });
  const warm = detail("00000000-0000-4000-8000-00000000000b", "The earlier answer for B");
  const allowed = detail("00000000-0000-4000-8000-00000000000c", "The readable answer for C");
  const fresh = detail(warm.message.id, "The freshly authorized answer for B");
  const empty = { before: null, remaining: 0, threads: [] };
  const listed = { ...empty, threads: [fixture, { ...fixture, ...warm }] };
  const window = stubWindow(1440);
  const user = userEvent.setup();
  const pending = Promise.withResolvers<void>();
  const source = messageThreadsQuery(KEY, "none").queryKey;
  const target = messageThreadQuery(KEY, warm.message.id);
  let denied = false;
  let recovered = false;
  const unavailable = () =>
    Response.json({ error: "unavailable" }, { headers: { "Retry-After": "0" }, status: 503 });
  answerThreads({ messages: () => empty });
  answerLookups();
  answerRequests(
    http.get("/api/v1/issues/:key/messages", ({ request }) =>
      new URL(request.url).searchParams.get("person") === "none"
        ? denied
          ? Response.json(message404Body, { status: 403 })
          : Response.json(listed)
        : undefined
    ),
    http.get("/api/v1/messages/:id", async ({ params }) => {
      if (params.id === allowed.message.id) return denied ? unavailable() : Response.json(allowed);
      if (params.id !== warm.message.id) return Response.json(message404Body, { status: 404 });
      if (recovered) return Response.json(fresh);
      if (!denied) return Response.json(warm);
      await pending.promise;
      return unavailable();
    })
  );
  const drawn = drawThreads(threadsAt(), { client: appQueryClient() });
  try {
    await act(async () => {
      await drawn.client.fetchQuery(target);
      await drawn.client.fetchQuery(messageThreadQuery(KEY, allowed.message.id));
    });
    await user.click(choice(THREADS_WORDS.choices.agents));
    await waitFor(() =>
      expect(rowIds()).toEqual(expect.arrayContaining([AGENTS, warm.message.id]))
    );
    await pressRow(user, AGENTS);
    denied = true;
    await act(async () => {
      await drawn.client.refetchQueries({ exact: true, queryKey: source });
    });
    await waitFor(() => expect(record()).toBeNull());
    expect(rowIds()).not.toContain(warm.message.id);

    const reread = drawn.client
      .fetchQuery({ ...target, retry: false, staleTime: 0 })
      .catch((error: unknown) => error);
    drawn.go(threadsAt(warm.message.id));
    await afterFrameAndTasks();
    expect(record()).toBeNull();

    await act(async () => {
      pending.resolve();
      expect(await reread).toMatchObject({ status: 503 });
    });
    expect(record()).toBeNull();
    drawn.go(threadsAt(allowed.message.id));
    await waitFor(() => expect(record()).toHaveTextContent("The readable answer for C"));

    act(() => {
      drawn.client.removeQueries({ exact: true, queryKey: source });
      drawn.client.setQueryData(source, { pageParams: [null], pages: [empty] });
    });
    expect(
      drawn.client.getQueryData<InfiniteData<MessageThreadPage, string | null>>(source)
    ).toEqual({ pageParams: [null], pages: [empty] });
    expect(drawn.client.getQueryData(target.queryKey)).toMatchObject(warm);
    drawn.go(threadsAt(warm.message.id));
    await afterFrameAndTasks();
    expect(record()).toBeNull();
    recovered = true;
    await act(async () => {
      await drawn.client.cancelQueries({ exact: true, queryKey: target.queryKey });
      await drawn.client.fetchQuery({ ...target, staleTime: 0 });
    });
    await waitFor(() => expect(record()).toHaveTextContent("The freshly authorized answer for B"));
  } finally {
    pending.resolve();
    drawn.done();
    window.restore();
  }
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
