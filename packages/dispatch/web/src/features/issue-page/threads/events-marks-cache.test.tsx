/**
 * The new issue page's two narrowed events reads on one cache:
 * Conversation's read of the issue's head with its marks alone (`issueHeadMarkQuery`,
 * `["events", key, "head", { fields: "marks" }]`, which `IssueReadMark` reads the `seq` of) and
 * Threads' page of the newest 200 marks (`threadEventMarksQuery`, `["events", key,
 * { fields: "marks" }]`, which every row's unread count is read from). Each read stands under a
 * key of its own, so neither answer is taken for the other: a reader who goes from one view to
 * the other on one cache sees the mark's `seq` and Threads' counts that a cold load of each
 * gives, and each view still sends its own read.
 *
 * The answers are the recorded ones of `testdata/first_load/events.fields-marks.json`, cut to
 * the `limit` each read asks for, as the route answers them.
 */
import { afterEach, expect, jest, test } from "bun:test";
import type { EventFeedMark, MessageThreadHeadsPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { realClock } from "../../../__tests__/fake-clock";
import { FIRST_LOAD_ISSUE, firstLoadRecord } from "../../../__tests__/first-load-fixtures";
import { dwellOn, installIntersectionObserver } from "../../../__tests__/intersection-observer";
import { answerRequests } from "../../../__tests__/network";
import { answerIssueStates } from "../../../__tests__/send-answers";
import { issueHeadMarkQuery } from "../../../api/queries";
import type { UserIssueState } from "../../../api/types";
import { buildIssuePath } from "../../refs/page-routes";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { IssueReadMark } from "../IssueReadMark";
import { AppProviders } from "../slots/stage-fixtures";
import { VIEW_READS } from "../view-reads";
import { drawThreads } from "./threads-view-fixture";

/** The issue the recorded answers are of. */
const ISSUE = { ...issueDetails(), closed_at: null, key: FIRST_LOAD_ISSUE, project: "FLD" };

const MARKS = firstLoadRecord<EventFeedMark[]>("events.fields-marks");
const MESSAGE_HEADS = firstLoadRecord<MessageThreadHeadsPage>("messages-threads.replies-heads");

/** A page of a route that holds no thread. */
const NO_THREADS = { before: null, remaining: 0, threads: [] };

/** The `seq` of the issue's head, which the mark reads the issue through. */
const HEAD_SEQ = MARKS.body[0]?.seq ?? 0;

/** What each events read was asked for, by its `limit`: Conversation's head read asks for one
 *  event, Threads' page for the newest 200. */
const asked: number[] = [];

/** Answers every read the two views send on the recorded issue, the events route cut to the
 *  `limit` it is asked for, and counts the events reads by that limit. */
function answerReads(): void {
  answerRequests(
    http.get("/api/v1/issues/:key/events", ({ request }) => {
      const limit = Number(new URL(request.url).searchParams.get("limit") ?? "0");
      asked.push(limit);
      return Response.json(MARKS.body.slice(0, limit === 0 ? MARKS.body.length : limit));
    }),
    http.get("/api/v1/issues/:key/messages", ({ request }) =>
      Response.json(
        new URL(request.url).searchParams.get("person") === "none" ? NO_THREADS : MESSAGE_HEADS.body
      )
    ),
    http.get("/api/v1/issues/:key/comments", () => Response.json(NO_THREADS)),
    http.get("/api/v1/issues/:key/asks", () => Response.json(NO_THREADS)),
    http.get("/api/v1/me/state", () =>
      Response.json({ [ISSUE.key]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 } })
    )
  );
}

function newCache(): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // The mark goes as the person reading, whom the shell's read names.
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  // The reads Conversation's outline draws the conversation from, which the end of the outline
  // waits on (`IssueReadMark`): held, as the outline above it holds them.
  const conversation = VIEW_READS.conversation({ changeDocuments: [], key: ISSUE.key });
  for (const read of [conversation.asks, conversation.comments, conversation.messages]) {
    client.setQueryData(read.queryKey, []);
  }
  return client;
}

/** The `seq` the read mark writes for the issue on `client`: Conversation drawn with the end of
 *  its outline on screen for a second. */
async function markSeq(client: QueryClient): Promise<number> {
  const viewport = installIntersectionObserver();
  const putIssueState = answerIssueStates().mockImplementation(
    async (_key, input): Promise<UserIssueState> => ({
      dismissed: [],
      last_read_seq: input.last_read_seq ?? 0,
      pinned: false,
      seq: 0,
    })
  );
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: ISSUE.key, kind: "conversation" })]}>
      <AppProviders client={client}>
        <IssueReadMark issueKey={ISSUE.key} />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const end = view.container.querySelector("[data-outline-end]");
    if (end === null) throw new Error("the page draws no end of the outline");
    await waitFor(() => expect(viewport.observed()).toContain(end));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, end, { height: 1 });
    } finally {
      realClock();
    }
    await waitFor(() => expect(putIssueState).toHaveBeenCalledTimes(1));
    return putIssueState.mock.calls[0]?.[1].last_read_seq ?? 0;
  } finally {
    view.unmount();
    putIssueState.mockRestore();
    viewport.restore();
  }
}

/** The `seq` of the issue's head as Conversation reads it on `client`, with no dwell, so the
 *  reader's state stays as it was and Threads counts what it counted before: the mark is drawn,
 *  its head read answers, and the answer the cache holds under that read's key is the one the
 *  mark would write. */
async function headSeq(client: QueryClient): Promise<number> {
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: ISSUE.key, kind: "conversation" })]}>
      <AppProviders client={client}>
        <IssueReadMark issueKey={ISSUE.key} />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const head = issueHeadMarkQuery(ISSUE.key).queryKey;
    await waitFor(() => expect(client.getQueryData(head)).toBeDefined());
    return client.getQueryData<readonly EventFeedMark[]>(head)?.[0]?.seq ?? 0;
  } finally {
    view.unmount();
  }
}

/** The unread count of each row Threads draws on `client`, by the row's record, in the order
 *  the rows stand. */
async function threadCounts(client: QueryClient): Promise<readonly (readonly string[])[]> {
  const drawn = drawThreads(buildIssuePath({ key: ISSUE.key, kind: "threads" }), {
    client,
    issue: ISSUE,
  });
  try {
    await waitFor(() =>
      expect([...document.querySelectorAll("[data-thread-row]")].length).toBe(
        (MESSAGE_HEADS.body.threads ?? []).length + 1
      )
    );
    return [...document.querySelectorAll("[data-thread-row]")].map((row) => [
      row.getAttribute("data-thread-row") ?? "",
      row.querySelector("[data-thread-mark]")?.textContent ?? "",
    ]);
  } finally {
    drawn.done();
  }
}

afterEach(() => {
  asked.length = 0;
  cleanup();
});

test("Conversation then Threads on one cache draws the unread counts of a cold Threads load", async () => {
  answerReads();
  const cold = await threadCounts(newCache());
  expect(
    cold.some(([, mark]) => mark !== ""),
    "no row of a cold load drew a count"
  ).toBe(true);
  asked.length = 0;

  // One cache: Conversation's head read first, then Threads. The end of the outline is never
  // dwelt on here, so the reader's state stands and the counts are the cold load's own.
  const client = newCache();
  expect(await headSeq(client), "Conversation read another head").toBe(HEAD_SEQ);
  expect(asked, "Conversation read more than the issue's head").toEqual([1]);
  const after = await threadCounts(client);
  expect(after, "Threads drew other counts after Conversation").toEqual(cold);
  expect(asked, "Threads did not read its own page of marks").toEqual([1, 200]);
});

test("Threads then Conversation on one cache writes the read mark's seq of a cold load", async () => {
  answerReads();
  const coldSeq = await markSeq(newCache());
  expect(coldSeq).toBe(HEAD_SEQ);
  asked.length = 0;

  // One cache: Threads' page of marks first, then Conversation's head read.
  const client = newCache();
  await threadCounts(client);
  expect(asked, "Threads read other than its page of marks").toEqual([200]);
  await act(async () => Bun.sleep(0));
  expect(await markSeq(client), "the mark wrote another seq after Threads").toBe(coldSeq);
  expect(asked, "Conversation did not read the issue's head").toEqual([200, 1]);
});
