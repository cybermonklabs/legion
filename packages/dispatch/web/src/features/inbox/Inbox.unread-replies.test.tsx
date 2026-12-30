import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { realClock } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { answerRequests } from "../../__tests__/network";
import { answerThreadReads } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type { Comment, InboxRow, IssueDetails } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installInboxApiMocks } from "./inbox-fixture";
import { inboxIssue, mockIssueReads, renderInbox, setInboxViewport } from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const ALICE = { id: "alice", kind: "user" } as const;
const PLANNER = { id: "session-1", kind: "session" } as const;

function reply(place: number, author: Comment["author"]): Comment {
  return {
    anchor: null,
    ask_id: "ask-a",
    author,
    body: `Reply number ${place}.`,
    created_at: `2026-10-12T00:0${place}:00Z`,
    edited_at: null,
    id: `comment-${place}`,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...commentDeliveryFields(),
  };
}

let restores: (() => void)[] = [];
let looking: ReturnType<typeof installIntersectionObserver>;
let marked: ReturnType<typeof answerThreadReads>;
let marksAsked: string[] = [];

beforeEach(() => {
  looking = installIntersectionObserver();
  marked = answerThreadReads();
  marksAsked = [];
  const issue = spyOn(api, "getIssue").mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
  const reads = [
    issue,
    marked,
    mockIssueReads(),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows: [],
      total: 0,
    }),
  ];
  restores = [
    ...reads.map((read) => () => read.mockRestore()),
    looking.restore,
    setInboxViewport({ width: 1280 }),
  ];
});

afterEach(() => {
  for (const restore of restores) restore();
  jest.useRealTimers();
});

async function openQuestion(
  replies: readonly Comment[],
  mark: { read_through?: string } = {},
  state: InboxRow["state"] = "open"
): Promise<void> {
  answerRequests(
    http.get("/api/v2/me/marks/thread/:id", ({ params }) => {
      marksAsked.push(String(params.id));
      return HttpResponse.json({ id: params.id, kind: "thread", ...mark });
    })
  );
  const bare = inboxIssue("ask-a", "CORE-1", "Which approach?", { state });
  const ask = { ...bare, thread: { ...bare.thread, replies: [...replies] } };
  const inbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const read = spyOn(api, "getAsk").mockResolvedValue({ ...ask.thread, ask });
  const { unmount } = renderInbox("/?group=none&item=ask-a");
  restores.unshift(
    unmount,
    () => inbox.mockRestore(),
    () => read.mockRestore()
  );
  await userEvent.click(
    await screen.findByRole("button", { expanded: false, name: /, \d+ replies$/ })
  );
  expect(repliesShown().length).toBeGreaterThan(0);
}

function repliesShown(): HTMLElement[] {
  return [...document.querySelectorAll<HTMLElement>("[data-reply]")];
}

function unreadShown(): (string | undefined)[] {
  return [...document.querySelectorAll("[data-reply-unread]")].map(
    (row) => row.textContent?.match(/Reply number \d/)?.[0]
  );
}

const THREAD = [reply(1, ALICE), ...[2, 3, 4, 5, 6].map((place) => reply(place, PLANNER))];

test("an open question marks each reply that came after the reader's read mark, down to the first one, and says so to nobody", async () => {
  await openQuestion(THREAD, { read_through: "2026-10-12T00:02:00Z" });
  await waitFor(() =>
    expect(unreadShown()).toEqual([3, 4, 5, 6].map((place) => `Reply number ${place}`))
  );
  expect(screen.getByRole("button", { name: "Show 2 earlier replies" })).toBeDefined();

  const newest = repliesShown().at(-1);
  if (newest === undefined) throw new Error("the question drew no reply");
  jest.useFakeTimers();
  await dwellOn(looking, newest);
  expect(unreadShown()).toEqual([]);
  expect(marked).not.toHaveBeenCalled();
  realClock();
});

test("an answered question that is still in the pane asks for no mark", async () => {
  await openQuestion(THREAD, { read_through: "2026-10-12T00:02:00Z" }, "answered");
  expect(unreadShown()).toEqual([]);
  expect(marksAsked).toEqual([]);
});

test("a reader the server holds no mark for has no unread reply in an open question", async () => {
  await openQuestion([reply(1, PLANNER), reply(2, PLANNER)]);
  await waitFor(() => expect(marksAsked).toEqual(["ask-a"]));
  expect(unreadShown()).toEqual([]);
});

test("an open question whose newest reply is the reader's asks for no mark", async () => {
  await openQuestion([reply(1, PLANNER), reply(2, ALICE)], {
    read_through: "2026-10-12T00:00:00Z",
  });
  expect(unreadShown()).toEqual([]);
  expect(marksAsked).toEqual([]);
});
