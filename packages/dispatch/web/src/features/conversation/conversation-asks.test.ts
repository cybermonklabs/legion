import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { DispatchEvent, IssueAskThreadRow } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { askThreadPage } from "../../__tests__/ask-answers";
import { newQueryClient, stubLists, tab } from "../../__tests__/draft-matrix-fixture";
import { jump, onFakeClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import { invalidateOwnerReads } from "../inbox/owner-reads";
import { comment } from "../margin/margin-fixture";

const at = (minute: number) => `2026-09-20T00:0${minute}:00Z`;

function asked(minute: number, thread: Partial<IssueAskThreadRow["thread"]> = {}) {
  const row: IssueAskThreadRow = {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "s1", kind: "session" },
    block_id: null,
    created_at: at(minute),
    edited_at: null,
    id: `q${minute}`,
    issue_key: "CORE-1",
    kind: "question",
    last_reply: null,
    multiple: false,
    options: [],
    question: `Question ${minute}?`,
    state: "open",
    thread: {
      answers: [],
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
      ...thread,
    },
    urgency: "med",
  };
  return row;
}

const replied = (row: IssueAskThreadRow, minute: number): IssueAskThreadRow => ({
  ...row,
  thread: {
    ...row.thread,
    replies: [
      {
        ...comment,
        anchor: null,
        ask_id: row.id,
        body: `Reply to ${row.id}`,
        created_at: at(minute),
        id: `${row.id}-reply`,
      },
    ],
  },
});

const PAGE = 2;
const PAGE_RETRIES_MS = 10_000;

let questions: readonly IssueAskThreadRow[];
let answering: (before: string | undefined) => Promise<void>;
let client: QueryClient;
let stub: ReturnType<typeof stubLists>;
let readAlone: Mock<typeof api.getIssueAsk>;
let otherReads: readonly { mockRestore: () => void }[];

const listed = () => api.listAskThreads as Mock<typeof api.listAskThreads>;

beforeEach(() => {
  client = newQueryClient();
  trackQueryFetches(client);
  stub = stubLists();
  readAlone = spyOn(api, "getIssueAsk").mockImplementation(async (id) => {
    const row = questions.find((question) => question.id === id);
    if (row === undefined) throw new ApiError(404, { code: "ASK_NOT_FOUND", error: "No such ask" });
    return row;
  });
  otherReads = [
    spyOn(api, "getAsk").mockImplementation(() => new Promise(() => {})),
    spyOn(api, "getMyState").mockResolvedValue({}),
  ];
  answering = () => Promise.resolve();
  listed().mockImplementation(async (_key, { before } = {}) => {
    await answering(before);
    const { threads } = askThreadPage(questions);
    const position = (row: (typeof threads)[number]) => `${row.last_activity_at},${row.id}`;
    const left = threads.filter((row) => before === undefined || position(row) < before);
    const page = left.slice(0, PAGE);
    const last = page.at(-1);
    return {
      before: last !== undefined && left.length > PAGE ? position(last) : null,
      remaining: left.length - page.length,
      threads: page,
    };
  });
});

afterEach(async () => {
  await act(async () => {
    cleanup();
    client.clear();
  });
  readAlone.mockRestore();
  for (const read of otherReads) read.mockRestore();
  stub.restore();
});

const open = (focusItemId?: string) =>
  render(
    tab(
      { "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 } },
      true,
      client,
      false,
      new Map(),
      focusItemId
    )
  );

const drawn = () =>
  [...document.querySelectorAll<HTMLElement>("[data-turn]")].map(({ dataset }) => dataset.turn);

const turn = (id: string) => document.querySelector<HTMLElement>(`[data-turn="ask:${id}"]`);

function holdPage(cursor: string): () => void {
  const held = Promise.withResolvers<void>();
  const others = answering;
  answering = (before) => (before?.endsWith(`,${cursor}`) ? held.promise : others(before));
  return held.resolve;
}

test("the newest questions are drawn at once, and nothing older than a page still to come", async () => {
  questions = [8, 7, 4, 3].map((minute) => asked(minute));
  stub.lists.comments = [{ ...comment, anchor: null, created_at: at(5), id: "c5" }];
  const release = holdPage("q7");
  open();

  await screen.findByText("Loading older questions…");
  expect(drawn()).toEqual(["ask:q8", "ask:q7"]);

  await act(async () => release());
  await waitFor(() => expect(screen.queryByText("Loading older questions…")).toBeNull());
  expect(drawn()).toEqual(["ask:q8", "ask:q7", "comment:c5", "ask:q4", "ask:q3"]);
});

test.each(["q3", "q3-reply"])(
  "a link to %s on a later page of questions opens it",
  async (linked) => {
    questions = [asked(8), asked(7), replied(asked(3), 4), asked(2)];
    const scrolled = spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
    const release = holdPage("q7");
    try {
      open(linked);
      await screen.findByText("Question 7?");
      expect(turn("q3")).toBeNull();

      await act(async () => release());
      await waitFor(() => expect(turn("q3")).toHaveAttribute("aria-current", "true"));
      if (linked === "q3-reply") {
        const reply = await screen.findByText("Reply to q3");
        expect(reply.closest("[data-reply]")).toHaveAttribute("aria-current", "true");
      }
    } finally {
      scrolled.mockRestore();
    }
  }
);

test("a question that moves while its pages are read stays on the page, once", async () => {
  questions = [replied(asked(1), 8), asked(7), asked(5), asked(4), asked(2)];
  const everyAsk = ["ask:q1", "ask:q2", "ask:q4", "ask:q5", "ask:q7"];
  const release = holdPage("q4");
  open();
  await screen.findByText("Question 4?");

  questions = [asked(7), asked(5), asked(4), asked(2), asked(1)];
  await act(async () => release());
  await screen.findByText("Question 2?");
  expect([...drawn()].sort()).toEqual(everyAsk);

  const releaseAgain = holdPage("q5");
  act(() => void client.invalidateQueries({ queryKey: ["asks", "CORE-1"] }));
  await waitFor(() => expect(listed().mock.lastCall?.[1]?.before).toBe(`${at(5)},q5`));
  expect([...drawn()].sort()).toEqual(everyAsk);
  questions = [replied(asked(4), 9), asked(7), asked(5), asked(2), asked(1)];
  await act(async () => releaseAgain());
  await waitFor(() => expect(client.isFetching({ queryKey: ["asks", "CORE-1"] })).toBe(0));
  expect([...drawn()].sort()).toEqual(everyAsk);

  await act(async () => client.invalidateQueries({ queryKey: ["asks", "CORE-1"] }));
  await waitFor(() => expect(drawn()).toEqual(["ask:q4", "ask:q7", "ask:q5", "ask:q2", "ask:q1"]));
});

test("a page of questions that fails is told, and the tab keeps what it has without calling it all", async () => {
  questions = [8, 7, 4, 3, 2].map((minute) => asked(minute));
  stub.lists.comments = [{ ...comment, anchor: null, created_at: at(5), id: "c5" }];
  answering = async (before) => {
    if (before !== undefined) throw new ApiError(400, { error: "The page was refused" });
  };
  const user = userEvent.setup();
  open();

  expect(await screen.findByText("Could not load 3 older questions.")).toHaveAttribute(
    "role",
    "alert"
  );
  expect(drawn()).toEqual(["ask:q8", "ask:q7", "comment:c5"]);

  const filters = screen.getByRole("group", { name: "Conversations" });
  await user.click(within(filters).getByRole("button", { name: "Closed" }));
  await waitFor(() => expect(drawn()).toEqual([]));
  expect(screen.queryByText("No conversations yet.")).toBeNull();
});

function named(type: string, id: string): DispatchEvent {
  return {
    actor: { id: "s1", kind: "session" },
    artifact_id: null,
    created_at: at(9),
    id: 1,
    issue_key: "CORE-1",
    notify: true,
    payload: type.startsWith("ask.") ? { id } : { ask_id: id, id: `${id}-reply` },
    project: "CORE",
    seq: 1,
    type,
  } as unknown as DispatchEvent;
}

const hear = (...events: readonly DispatchEvent[]) =>
  act(async () =>
    refreshQueries(
      client,
      [],
      events.flatMap((event) => eventRefreshTargets(event, "alice"))
    )
  );

async function everyPageRead(): Promise<void> {
  open();
  await tick(MIN_REFETCH_INTERVAL_MS, MIN_REFETCH_INTERVAL_MS / 10);
}

const order = () => askThreadPage(questions).threads.map(({ id }) => `ask:${id}`);

const answered = (row: IssueAskThreadRow, minute: number): IssueAskThreadRow => ({
  ...row,
  answer: { at: at(minute), selected: [], text: "Yes", user: "alice" },
  state: "answered",
});

const changed = (id: string, change: (row: IssueAskThreadRow) => IssueAskThreadRow) =>
  questions.map((row) => (row.id === id ? change(row) : row));

test.each([
  ["a reply", "comment.created", () => changed("q3", (row) => replied(row, 9))],
  ["an answer", "ask.answered", () => changed("q3", (row) => answered(row, 6))],
  [
    "new words",
    "ask.edited",
    () => changed("q3", (row) => ({ ...row, question: "Question 3, in new words?" })),
  ],
  ["a new question", "ask.opened", () => [...questions, { ...asked(6), id: "q3b" }]],
])(
  "%s is read as one question, and stands where Dispatch lists it",
  async (_change, type, next) => {
    await onFakeClock(async () => {
      questions = [8, 7, 4, 3, 2].map((minute) => asked(minute));
      await everyPageRead();
      expect(drawn()).toEqual(order());
      const pages = listed().mock.calls.length;
      const id = type === "ask.opened" ? "q3b" : "q3";

      questions = next();
      await hear(named(type, id), named("comment.edited", id), named("comment.created", id));
      await jump(MIN_REFETCH_INTERVAL_MS);

      expect(drawn()).toEqual(order());
      if (type === "ask.edited") expect(turn("q3")).toHaveTextContent("in new words");
      expect(readAlone.mock.calls).toEqual([[id]]);
      expect(listed()).toHaveBeenCalledTimes(pages);
    });
  }
);

test("a question that the reader may no longer see leaves the page", async () => {
  await onFakeClock(async () => {
    questions = [8, 7, 4].map((minute) => asked(minute));
    await everyPageRead();
    questions = questions.filter(({ id }) => id !== "q7");
    await hear(named("ask.edited", "q7"));
    expect(drawn()).toEqual(["ask:q8", "ask:q4"]);
  });
});

test("a question from a page still to come is drawn once when it moves up, and is no longer counted there", async () => {
  await onFakeClock(async () => {
    questions = [8, 7, 4, 3].map((minute) => asked(minute));
    answering = async (before) => {
      if (before !== undefined) throw new ApiError(400, { error: "The page was refused" });
    };
    await everyPageRead();
    await tick(PAGE_RETRIES_MS);
    expect(screen.getByText("Could not load 2 older questions.")).toBeVisible();

    questions = changed("q3", (row) => replied(row, 9));
    await hear(named("comment.created", "q3"));
    await tick(PAGE_RETRIES_MS);
    expect(screen.getByText("Could not load 1 older question.")).toBeVisible();
    expect(drawn()).toEqual(["ask:q3", "ask:q8", "ask:q7"]);

    answering = () => Promise.resolve();
    await hear(named("ask.edited", "q8"));
    await jump(MIN_REFETCH_INTERVAL_MS);
    expect(drawn()).toEqual(order());
  });
});

test("a gap in the events has every page read again, whatever questions were named", async () => {
  await onFakeClock(async () => {
    questions = [8, 7, 4].map((minute) => asked(minute));
    await everyPageRead();
    const pages = listed().mock.calls.length;

    questions = changed("q4", (row) => answered(row, 9));
    await hear(named("ask.edited", "q8"));
    await act(async () => refreshQueries(client));
    await jump(MIN_REFETCH_INTERVAL_MS);

    expect(drawn()).toEqual(order());
    expect(listed()).toHaveBeenCalledTimes(pages + 2);
  });
});

test("a question that could not be read has every page read by the next refresh", async () => {
  await onFakeClock(async () => {
    questions = [8, 7, 4].map((minute) => asked(minute));
    await everyPageRead();
    questions = changed("q4", (row) => replied(row, 9));
    readAlone.mockRejectedValueOnce(new ApiError(500, { error: "down" }));
    await hear(named("comment.created", "q4"));
    expect(drawn()).toEqual(["ask:q8", "ask:q7", "ask:q4"]);

    await hear(named("ask.edited", "q8"));
    await jump(MIN_REFETCH_INTERVAL_MS);
    expect(drawn()).toEqual(order());
  });
});

test("a person's own answer reads the question that it answers, and no page", async () => {
  await onFakeClock(async () => {
    questions = [8, 7, 4].map((minute) => asked(minute));
    await everyPageRead();
    const pages = listed().mock.calls.length;
    questions = changed("q4", (row) => answered(row, 9));
    const [, , pressed = asked(4)] = questions;
    await act(async () => void invalidateOwnerReads(client, { ...pressed, opened_event_id: 1 }));
    expect(drawn()).toEqual(order());
    expect(readAlone.mock.calls).toEqual([["q4"]]);
    expect(listed()).toHaveBeenCalledTimes(pages);
  });
});

test.each([
  ["reads the questions that events named meanwhile", false],
  ["reads every page where something else made its list stale", true],
])("the tab opened again %s", async (_what, staleWithoutAName) => {
  await onFakeClock(async () => {
    questions = [8, 7, 4].map((minute) => asked(minute));
    await everyPageRead();
    const pages = listed().mock.calls.length;
    await act(async () => cleanup());

    questions = changed("q4", (row) => replied(row, 9));
    if (staleWithoutAName) await client.invalidateQueries({ queryKey: ["asks", "CORE-1"] });
    await hear(named("comment.created", "q4"));
    expect(listed()).toHaveBeenCalledTimes(pages);
    await everyPageRead();

    expect(drawn()).toEqual(order());
    expect(readAlone.mock.calls).toEqual(staleWithoutAName ? [] : [["q4"]]);
    expect(listed()).toHaveBeenCalledTimes(pages + (staleWithoutAName ? 2 : 0));
  });
});
