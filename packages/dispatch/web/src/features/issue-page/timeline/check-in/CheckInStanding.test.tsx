import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { ChipText } from "@legion/design/ui";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { installIntersectionObserver } from "../../../../__tests__/intersection-observer";
import { api } from "../../../../api/client";
import { inboxQuery, issueMilestonesQuery, whoAmIQuery } from "../../../../api/queries";
import { CHECK_IN_STANDING_WORDS } from "../../../inbox/check-ins/CheckInStandingChips";
import { warmMarkdownRenderer } from "../../../refs/markdown-engine";
import { askReferenceQuery, commentQuery } from "../../../refs/reference-target";
import { hoursFromNow, TIMELINE_NOW } from "../timeline-fixture";
import { CheckInStanding } from "./CheckInStanding";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "CORE-1";
const READER = "lead@example.test";
const THREAD = "check-in-root";

const spies: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  setSystemTime();
});

function milestone(extra: Partial<MilestoneRead>): MilestoneRead {
  return {
    ask_details: [],
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    expected_at: null,
    expected_first_at: null,
    expected_set_at: null,
    expected_set_by: null,
    id: "m1",
    issue_details: [],
    issues: [],
    missing_tasks: [],
    name: "First part",
    omitted_issues: 0,
    order: 0,
    status: null,
    status_note: null,
    status_set_at: null,
    status_set_by: null,
    tasks: ["a"],
    updated_at: hoursFromNow(-48),
    updated_by: { id: "architect", kind: "session" },
    waits_for: {
      asks: [],
      issues: [],
      milestone_details: [],
      milestones: [],
      omitted_asks: 0,
      omitted_issues: 0,
      omitted_milestones: 0,
    },
    waits_until: null,
    ...extra,
  };
}

function client(seed: (client: QueryClient) => void = () => {}) {
  const queries = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queries.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: READER });
  seed(queries);
  return queries;
}

/** Puts every chip room the view draws on the screen. */
function onScreen(root: HTMLElement) {
  const screen = installIntersectionObserver();
  spies.push({ mockRestore: screen.restore });
  return () =>
    act(() => {
      for (const room of root.querySelectorAll("[data-check-in-standing-room]")) screen.show(room);
    });
}

/** Counts the reads a list of check-in rows makes, by the api call. */
function countedReads(milestones: () => Promise<MilestoneRead[]>) {
  const reads = {
    issue: spyOn(api, "getIssue"),
    milestones: spyOn(api, "getIssueMilestones").mockImplementation(milestones as never),
    thread: spyOn(api, "getComment"),
    timeline: spyOn(api, "getIssueTimeline"),
  };
  spies.push(reads.issue, reads.milestones, reads.thread, reads.timeline);
  return reads;
}

test("a check-in row's standing keeps a chip's room on its line before its reads come and after, so the row does not move when the chips come, and the room is neither seen nor read", async () => {
  setSystemTime(TIMELINE_NOW);
  const never = new Promise<never>(() => {});
  countedReads(() => never);
  const waiting = render(
    <QueryClientProvider client={client()}>
      <div data-testid="line">
        <CheckInStanding issueKey={KEY} threadId={THREAD} />
      </div>
    </QueryClientProvider>
  );
  const room = () => waiting.getByTestId("line").querySelectorAll("[data-check-in-standing-room]");
  expect(waiting.getByTestId("line").querySelectorAll("[data-check-in-standing]")).toHaveLength(0);
  expect(room()).toHaveLength(1);
  expect(room()[0]?.getAttribute("aria-hidden")).toBe("true");
  expect(room()[0]?.classList.contains("invisible")).toBe(true);
  expect(room()[0]?.classList.contains("w-0")).toBe(true);
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();

  countedReads(() =>
    Promise.resolve([
      milestone({
        ask_details: [
          { id: "q1", issue_key: KEY, recipient: READER, state: "open", title: "Which tool?" },
        ],
        due_date: "2026-11-23",
        waits_for: {
          asks: ["q1"],
          issues: [],
          milestone_details: [],
          milestones: [],
          omitted_asks: 0,
          omitted_issues: 0,
          omitted_milestones: 0,
        },
      }),
    ])
  );
  const shown = onScreen(document.body);
  const drawn = render(
    <QueryClientProvider client={client()}>
      <div data-testid="line">
        <CheckInStanding issueKey={KEY} threadId={THREAD} />
      </div>
    </QueryClientProvider>
  );
  shown();
  const line = drawn.getByTestId("line");
  await waitFor(() =>
    expect(
      [...line.querySelectorAll("[data-check-in-standing]")].map((chip) => chip.textContent)
    ).toEqual([CHECK_IN_STANDING_WORDS.waiting_on_you, CHECK_IN_STANDING_WORDS.late])
  );
  expect(line.querySelectorAll("[data-check-in-standing-room]")).toHaveLength(1);
});

test("a row says Likely late in red before a milestone's due day is over while its date is after that day, and Late only once the day is over", async () => {
  setSystemTime(TIMELINE_NOW);
  const milestones = [milestone({ due_date: "2026-11-25", expected_at: hoursFromNow(30) })];
  countedReads(() => Promise.resolve([...milestones]));
  const shown = onScreen(document.body);
  const before = render(
    <QueryClientProvider client={client()}>
      <div data-testid="line">
        <CheckInStanding issueKey={KEY} threadId={THREAD} />
      </div>
    </QueryClientProvider>
  );
  shown();
  const chip = () => before.getByTestId("line").querySelector("[data-check-in-standing]");
  await waitFor(() => expect(chip()?.textContent).toBe(CHECK_IN_STANDING_WORDS.likely_late));
  expect(chip()?.getAttribute("data-check-in-standing")).toBe("likely-late");
  const red = render(<ChipText label={CHECK_IN_STANDING_WORDS.likely_late} tone="refused" />);
  expect(chip()?.innerHTML, "the red tone of Late").toBe(red.container.innerHTML);
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();

  setSystemTime(Date.parse("2026-11-26T01:00:00Z"));
  countedReads(() => Promise.resolve([...milestones]));
  const shownAfter = onScreen(document.body);
  const after = render(
    <QueryClientProvider client={client()}>
      <div data-testid="line">
        <CheckInStanding issueKey={KEY} threadId={THREAD} />
      </div>
    </QueryClientProvider>
  );
  shownAfter();
  await waitFor(() =>
    expect(
      [...after.getByTestId("line").querySelectorAll("[data-check-in-standing]")].map(
        (one) => one.textContent
      )
    ).toEqual([CHECK_IN_STANDING_WORDS.late])
  );
});

test("a row says Blocked, after the other chips, while a milestone not done is marked blocked by its owner, from its milestone list alone", async () => {
  setSystemTime(TIMELINE_NOW);
  const reads = countedReads(() =>
    Promise.resolve([
      milestone({ due_date: "2026-11-23", status: "blocked", status_note: "waits for the key" }),
      milestone({ done_at: hoursFromNow(-2), id: "m2", order: 1, status: "blocked" }),
    ])
  );
  const shown = onScreen(document.body);
  const drawn = render(
    <QueryClientProvider client={client()}>
      <div data-testid="line">
        <CheckInStanding issueKey={KEY} threadId={THREAD} />
      </div>
    </QueryClientProvider>
  );
  shown();
  const line = drawn.getByTestId("line");
  await waitFor(() =>
    expect(
      [...line.querySelectorAll("[data-check-in-standing]")].map((chip) => chip.textContent)
    ).toEqual([CHECK_IN_STANDING_WORDS.late, CHECK_IN_STANDING_WORDS.blocked])
  );
  expect(reads.issue).not.toHaveBeenCalled();
  expect(reads.timeline).not.toHaveBeenCalled();
});

test("Waiting on you in the list follows the Inbox's own data where it holds the ask", async () => {
  setSystemTime(TIMELINE_NOW);
  countedReads(() =>
    Promise.resolve([
      milestone({
        ask_details: [
          { id: "q1", issue_key: KEY, recipient: READER, state: "open", title: "Which tool?" },
        ],
        waits_for: {
          asks: ["q1"],
          issues: [],
          milestone_details: [],
          milestones: [],
          omitted_asks: 0,
          omitted_issues: 0,
          omitted_milestones: 0,
        },
      }),
    ])
  );
  const shown = onScreen(document.body);
  const drawn = render(
    <QueryClientProvider
      client={client((queries) =>
        queries.setQueryData(inboxQuery().queryKey, [{ id: "q1", state: "answered" }] as never)
      )}
    >
      <div data-testid="line">
        <CheckInStanding issueKey={KEY} threadId={THREAD} />
      </div>
    </QueryClientProvider>
  );
  shown();
  await waitFor(() => expect(api.getIssueMilestones).toHaveBeenCalled());
  await act(async () => {});
  expect(drawn.getByTestId("line").querySelectorAll("[data-check-in-standing]")).toHaveLength(0);
});

/** A check-in thread's read as the pane holds it: the reader's question, then the agent's report
 *  whose From you is `fromYou`. */
function heldThread(fromYou: readonly string[]) {
  const comment = (id: string, body: string, at: string, author: object, extra: object = {}) => ({
    author,
    body,
    created_at: at,
    deleted_at: null,
    id,
    ...extra,
  });
  return {
    comment: comment(THREAD, "How does it stand?", hoursFromNow(-3), { id: READER, kind: "user" }),
    replies: [
      comment(
        "report-1",
        "**Overall:** on track.",
        hoursFromNow(-1),
        { id: "architect", kind: "session" },
        {
          check_in_report: {
            check_in_id: "check-in-1",
            due_at: hoursFromNow(-1),
            fields: {
              blocked: [],
              doing: [],
              finished: [],
              from_you: fromYou,
              overall: "On track.",
              tasks: [],
            },
          },
        }
      ),
    ],
  };
}

/** The standing chips a row draws, by their words, once its milestone list is read. */
async function rowChips(seed: (queries: QueryClient) => void) {
  countedReads(() => Promise.resolve([milestone({})]));
  const shown = onScreen(document.body);
  const drawn = render(
    <QueryClientProvider client={client(seed)}>
      <div data-testid="line">
        <CheckInStanding issueKey={KEY} threadId={THREAD} />
      </div>
    </QueryClientProvider>
  );
  shown();
  await waitFor(() => expect(api.getIssueMilestones).toHaveBeenCalled());
  await act(async () => {});
  const line = drawn.getByTestId("line");
  const chips = [...line.querySelectorAll<HTMLElement>("[data-check-in-standing]")];
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  return chips.map((chip) => chip.textContent);
}

test("a row says Waiting on you where the newest report lists something under From you, from the thread's read already held, though no milestone waits on an ask", async () => {
  setSystemTime(TIMELINE_NOW);
  expect(
    await rowChips((queries) =>
      queries.setQueryData(
        commentQuery(THREAD).queryKey,
        heldThread(["Approve the spec.", "Nothing."]) as never
      )
    )
  ).toEqual([CHECK_IN_STANDING_WORDS.waiting_on_you]);
  expect(
    await rowChips((queries) =>
      queries.setQueryData(commentQuery(THREAD).queryKey, heldThread(["Nothing."]) as never)
    ),
    "a From you that says nothing"
  ).toEqual([]);
});

test("a row says Waiting on you where the reader's Inbox holds an open ask of the issue for them, and not for an ask of another issue or of another person", async () => {
  setSystemTime(TIMELINE_NOW);
  const held = (extra: object) => ({
    id: "q9",
    issue_key: KEY,
    question: "Which tool?",
    snoozed_until: null,
    state: "open",
    waiting_on: "human",
    waiting_on_person: READER,
    ...extra,
  });
  expect(
    await rowChips((queries) => queries.setQueryData(inboxQuery().queryKey, [held({})] as never))
  ).toEqual([CHECK_IN_STANDING_WORDS.waiting_on_you]);
  expect(
    await rowChips((queries) =>
      queries.setQueryData(inboxQuery().queryKey, [
        held({ issue_key: "CORE-2" }),
        held({ id: "q8", waiting_on_person: "other@example.test" }),
      ] as never)
    )
  ).toEqual([]);
  expect(await rowChips(() => {}), "neither a report nor an ask").toEqual([]);
});

test("of 200 check-in rows with about 15 on the screen, only the rows near the screen read, and each reads only its milestone list: no timeline and no issue", async () => {
  setSystemTime(TIMELINE_NOW);
  const screen = installIntersectionObserver();
  try {
    const reads = countedReads(() => Promise.resolve([milestone({})]));
    const view = render(
      <QueryClientProvider client={client()}>
        <ul>
          {Array.from({ length: 200 }, (_, index) => `CORE-${index + 1}`).map((key) => (
            <li data-row={key} key={key}>
              <CheckInStanding issueKey={key} threadId={`${key}-thread`} />
            </li>
          ))}
        </ul>
      </QueryClientProvider>
    );
    await act(async () => {});
    expect(reads.milestones, "a row off the screen reads nothing").not.toHaveBeenCalled();
    const rooms = [...view.container.querySelectorAll("[data-check-in-standing-room]")];
    expect(rooms).toHaveLength(200);
    act(() => {
      for (const room of rooms.slice(0, 15)) screen.show(room);
    });
    await waitFor(() => expect(reads.milestones).toHaveBeenCalledTimes(15));
    expect(reads.milestones.mock.calls.map(([key]) => key)).toEqual(
      Array.from({ length: 15 }, (_, index) => `CORE-${index + 1}`)
    );
    expect(reads.timeline).not.toHaveBeenCalled();
    expect(reads.issue).not.toHaveBeenCalled();
    expect(
      reads.thread,
      "a row reads no thread: its report comes from a read already held"
    ).not.toHaveBeenCalled();
  } finally {
    screen.restore();
  }
});

test("a row reads its milestone list again on a live event only while it is near the screen", async () => {
  setSystemTime(TIMELINE_NOW);
  const screen = installIntersectionObserver();
  try {
    const reads = countedReads(() => Promise.resolve([milestone({})]));
    const queries = client();
    const view = render(
      <QueryClientProvider client={queries}>
        <CheckInStanding issueKey="CORE-1" threadId="CORE-1-thread" />
        <CheckInStanding issueKey="CORE-2" threadId="CORE-2-thread" />
      </QueryClientProvider>
    );
    const [near, far] = [...view.container.querySelectorAll("[data-check-in-standing-room]")];
    if (near === undefined || far === undefined) throw new Error("no chip room");
    act(() => screen.show(near));
    await waitFor(() => expect(reads.milestones).toHaveBeenCalledTimes(1));
    await act(() =>
      queries.invalidateQueries({ queryKey: issueMilestonesQuery("CORE-1").queryKey })
    );
    await act(() =>
      queries.invalidateQueries({ queryKey: issueMilestonesQuery("CORE-2").queryKey })
    );
    await waitFor(() => expect(reads.milestones).toHaveBeenCalledTimes(2));
    expect(reads.milestones.mock.calls.map(([key]) => key)).toEqual(["CORE-1", "CORE-1"]);
  } finally {
    screen.restore();
  }
});

test("a row holds no Waiting on you for a From you that the server reads as needing nothing, nor for an item whose every linked question has ended; an item with no link, or a question not read, still holds it", async () => {
  setSystemTime(TIMELINE_NOW);
  const report = (fromYou: readonly string[]) => (queries: QueryClient) =>
    queries.setQueryData(commentQuery(THREAD).queryKey, heldThread(fromYou) as never);
  expect(
    await rowChips(report(["Nothing now. I will ask for approval after the trial."])),
    "words after Nothing now"
  ).toEqual([]);
  const linked = "Approve [the plan](dispatch://CORE-1/ask/ask-1).";
  expect(
    await rowChips((queries) => {
      report([linked])(queries);
      queries.setQueryData(askReferenceQuery("ask-1").queryKey, {
        ask: { id: "ask-1", state: "answered" },
      } as never);
    }),
    "every linked question answered"
  ).toEqual([]);
  expect(await rowChips(report([linked])), "a linked question not read").toEqual([
    CHECK_IN_STANDING_WORDS.waiting_on_you,
  ]);
  expect(await rowChips(report(["Approve the plan."])), "no link").toEqual([
    CHECK_IN_STANDING_WORDS.waiting_on_you,
  ]);
  expect(
    await rowChips((queries) => {
      report([linked])(queries);
      queries.setQueryData(inboxQuery().queryKey, [
        {
          id: "ask-1",
          issue_key: KEY,
          question: "Is the plan right?",
          snoozed_until: null,
          state: "answered",
          waiting_on: "agent",
          waiting_on_person: null,
        },
      ] as never);
    }),
    "a linked question the reader's own Inbox holds as answered, with no read of it"
  ).toEqual([]);
});
