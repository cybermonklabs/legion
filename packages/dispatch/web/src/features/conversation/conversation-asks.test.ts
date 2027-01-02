import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { IssueAskThreadRow } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { askThreadPage } from "../../__tests__/ask-answers";
import { newQueryClient, stubLists, tab } from "../../__tests__/draft-matrix-fixture";
import { ApiError, api } from "../../api/client";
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

let questions: readonly IssueAskThreadRow[];
let answering: (before: string | undefined) => Promise<void>;
let client: QueryClient;
let stub: ReturnType<typeof stubLists>;

beforeEach(() => {
  client = newQueryClient();
  stub = stubLists();
  answering = () => Promise.resolve();
  (api.listAskThreads as Mock<typeof api.listAskThreads>).mockImplementation(
    async (_key, { before } = {}) => {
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
    }
  );
});

afterEach(async () => {
  await act(async () => {
    cleanup();
    client.clear();
  });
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

/** Holds the read of the page before `cursor` until the returned call. */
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
  expect(drawn().toSorted()).toEqual(everyAsk);

  const releaseAgain = holdPage("q5");
  act(() => void client.invalidateQueries({ queryKey: ["asks", "CORE-1"] }));
  await waitFor(() =>
    expect((api.listAskThreads as Mock<typeof api.listAskThreads>).mock.lastCall?.[1]?.before).toBe(
      `${at(5)},q5`
    )
  );
  expect(drawn().toSorted()).toEqual(everyAsk);
  questions = [replied(asked(4), 9), asked(7), asked(5), asked(2), asked(1)];
  await act(async () => releaseAgain());
  await waitFor(() => expect(client.isFetching({ queryKey: ["asks", "CORE-1"] })).toBe(0));
  expect(drawn().toSorted()).toEqual(everyAsk);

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
