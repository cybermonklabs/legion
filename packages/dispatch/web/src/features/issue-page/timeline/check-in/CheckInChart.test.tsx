import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import type { Comment, DispatchEvent, IssueDetails } from "@legion/contracts";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { CORE } from "../../../../__tests__/done-reads";
import { ApiError, api } from "../../../../api/client";
import { eventRefreshTargets } from "../../../../api/event-refresh";
import { inboxQuery, whoAmIQuery } from "../../../../api/queries";
import { refreshQueries } from "../../../../api/query-refresh";
import { CheckInReportPreview } from "../../../inbox/ThreadTitle";
import { warmMarkdownRenderer } from "../../../refs/markdown-engine";
import { askReferenceQuery, commentQuery } from "../../../refs/reference-target";
import { AppProviders } from "../../slots/stage-fixtures";
import { hoursFromNow, TIMELINE_NOW, timelineRead, timelineTask } from "../timeline-fixture";
import { TIMELINE_WORDS } from "../timeline-words";
import { CheckInChart } from "./CheckInChart";

const KEY = "CORE-1";
const READER = "lead@example.test";
const THREAD = "check-in-root";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const spies: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  setSystemTime();
  sessionStorage.clear();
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

function comment(id: string, body: string, at: string, author: Comment["author"]): Comment {
  return {
    author,
    body,
    created_at: at,
    deleted_at: null,
    id,
  } as Comment;
}

/** Serves the issue, its timeline, its thread and the milestones that `milestones` gives; the
 *  agent's reply is a report whose From you is `fromYou`, where it is given. */
function serve(milestones: () => Promise<MilestoneRead[]>, fromYou?: readonly string[]) {
  spies.push(
    spyOn(api, "getIssueTimeline").mockResolvedValue(
      timelineRead([timelineTask("a", { estimate_minutes: 120 })]) as never
    ),
    spyOn(api, "getIssue").mockResolvedValue({
      closed_at: null,
      unmet_blockers: [],
    } as unknown as IssueDetails as never),
    spyOn(api, "getComment").mockResolvedValue({
      comment: comment(THREAD, "How does it stand?", hoursFromNow(-3), {
        id: READER,
        kind: "user",
      }),
      replies: [
        {
          ...comment("reply-1", "We are on track.", hoursFromNow(-1), {
            id: "architect",
            kind: "session",
          }),
          ...(fromYou === undefined
            ? {}
            : {
                check_in_report: {
                  check_in_id: "check-in-1",
                  due_at: hoursFromNow(-1),
                  fields: {
                    blocked: [],
                    doing: [],
                    finished: [],
                    from_you: fromYou,
                    overall: "We are on track.",
                    tasks: [],
                  },
                },
              }),
        },
      ],
    } as never)
  );
  const read = spyOn(api, "getIssueMilestones").mockImplementation(milestones as never);
  spies.push(read);
  return read;
}

/** The chart's finish words: its finish line and the finish mark on its time axis. */
function finishMarks(root: HTMLElement): readonly (string | null)[] {
  return [...root.querySelectorAll("[data-timeline-finish], [data-plan-finish]")].map(
    (mark) => mark.textContent
  );
}

function drawn(seed: (client: QueryClient) => void = () => {}, row?: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: READER });
  seed(client);
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        {row}
        <CheckInChart issueKey={KEY} readThrough={undefined} threadId={THREAD} />
      </AppProviders>
    </MemoryRouter>
  );
  return { client, view };
}

test("a cached check-in pane and its Inbox row share the project read before linking report issue keys", async () => {
  serve(async () => []);
  const projects = Promise.withResolvers<(typeof CORE)[]>();
  const list = spyOn(api, "listProjects").mockReturnValue(projects.promise);
  const summaries = spyOn(api, "getIssueSummary").mockImplementation(async (key) => {
    if (key !== "CORE-2") throw new ApiError(404, { code: "NOT_FOUND" });
    return { key, title: "The reported issue", project: "CORE", status: "todo", documents: [] };
  });
  spies.push(list, summaries);
  const headline = "Verified SHA-256 and tracked in CORE-2.";
  const item = "Checked UTF-8 for CORE-2.";
  const { view } = drawn(
    (client) => {
      const key = commentQuery(THREAD).queryKey;
      client.setQueryDefaults(key, { staleTime: Infinity });
      client.setQueryData(key, {
        comment: comment(THREAD, "How does it stand?", hoursFromNow(-3), {
          id: READER,
          kind: "user",
        }),
        replies: [
          {
            ...comment("reply-1", headline, hoursFromNow(-1), { id: "architect", kind: "session" }),
            check_in_report: {
              check_in_id: "check-in-1",
              due_at: hoursFromNow(-1),
              fields: {
                blocked: [],
                doing: [item],
                finished: [],
                from_you: [],
                overall: headline,
                tasks: [],
              },
            },
          },
        ],
      });
    },
    <CheckInReportPreview lines={2} markdown={headline} />
  );

  await waitFor(() => expect(view.container).toHaveTextContent(item));
  expect(list).toHaveBeenCalledTimes(1);
  projects.resolve([CORE]);
  await waitFor(() =>
    expect(view.container.querySelectorAll('[data-dispatch-ref="dispatch://CORE-2"]')).toHaveLength(
      3
    )
  );
  expect(list).toHaveBeenCalledTimes(1);
  expect(summaries).not.toHaveBeenCalledWith("SHA-256");
  expect(summaries).not.toHaveBeenCalledWith("UTF-8");
});

test("a pane whose milestones cannot be read says so with Retry, as the issue page does, and shows no finish, Done or Next from the tasks alone; while they are read it shows none either", async () => {
  setSystemTime(TIMELINE_NOW);
  const never = new Promise<never>(() => {});
  serve(() => never);
  const waiting = drawn();
  await waitFor(() =>
    expect(waiting.view.container.querySelector("[data-timeline]")).not.toBeNull()
  );
  expect(waiting.view.container.querySelector("[data-check-in-head-facts]")).toBeNull();
  expect(finishMarks(waiting.view.container)).toEqual([]);
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();

  const read = serve(() => Promise.reject(new Error("500")));
  const failed = drawn();
  await waitFor(() =>
    expect(failed.view.container.textContent).toContain(TIMELINE_WORDS.milestones_unreadable)
  );
  const retry = [...failed.view.container.querySelectorAll("button")].find((button) =>
    /retry/iu.test(button.textContent ?? "")
  );
  expect(retry, "the failed read offers Retry").toBeDefined();
  expect(failed.view.container.querySelector("[data-check-in-head-facts]")).toBeNull();
  expect(finishMarks(failed.view.container)).toEqual([]);
  const reads = read.mock.calls.length;
  act(() => retry?.click());
  await waitFor(() => expect(read.mock.calls.length).toBeGreaterThan(reads));
});

test("a pane drops an ask of a project the reader can no longer see when its access changes: no Waiting on you and no title of it stay", async () => {
  setSystemTime(TIMELINE_NOW);
  const waiting = milestone({
    ask_details: [
      { id: "q1", issue_key: "HIDDEN-1", recipient: READER, state: "open", title: "Private" },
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
  });
  const visible = [waiting];
  serve(() => Promise.resolve([...visible]));
  const { client, view } = drawn();
  await waitFor(() =>
    expect(view.container.querySelector('[data-check-in-standing="waiting-on-you"]')).not.toBeNull()
  );
  expect(view.container.innerHTML).toContain("Private");

  visible.splice(0, 1, milestone({}));
  const changed = {
    actor: { id: "planner", kind: "session" },
    created_at: new Date(TIMELINE_NOW).toISOString(),
    id: 12,
    issue_key: null,
    notify: true,
    payload: { change: "visibility", project: "HIDDEN" },
    project: "HIDDEN",
    seq: 4,
    type: "project.access_changed",
  } as unknown as DispatchEvent;
  act(() => refreshQueries(client, eventRefreshTargets(changed, READER)));
  await waitFor(() =>
    expect(view.container.querySelector('[data-check-in-standing="waiting-on-you"]')).toBeNull()
  );
  expect(view.container.innerHTML).not.toContain("Private");
});

test("a pane's head says Blocked while a milestone not done is marked blocked by its owner, as the issue's row does, though the issue waits for no other issue", async () => {
  setSystemTime(TIMELINE_NOW);
  serve(() =>
    Promise.resolve([milestone({ status: "blocked", status_note: "waits for the key" })])
  );
  const marked = drawn();
  await waitFor(() =>
    expect(
      marked.view.container.querySelector(
        '[data-check-in-head-chips] [data-check-in-standing="blocked"]'
      )
    ).not.toBeNull()
  );
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();

  serve(() => Promise.resolve([milestone({ status: "under_way" })]));
  const going = drawn();
  await waitFor(() =>
    expect(going.view.container.querySelector("[data-check-in-head-facts]")).not.toBeNull()
  );
  expect(going.view.container.querySelector('[data-check-in-standing="blocked"]')).toBeNull();
});

/** The pane head's Waiting on you chip, once the head's facts are drawn. */
async function headWaiting(root: HTMLElement) {
  await waitFor(() => expect(root.querySelector("[data-check-in-head-facts]")).not.toBeNull());
  return root.querySelector<HTMLElement>(
    '[data-check-in-head-chips] [data-check-in-standing="waiting-on-you"]'
  );
}

test("a pane's head says Waiting on you where the newest report lists something under From you, though no milestone waits on an ask, and opens no ask", async () => {
  setSystemTime(TIMELINE_NOW);
  serve(() => Promise.resolve([milestone({})]), ["Approve the spec."]);
  const listed = await headWaiting(drawn().view.container);
  expect(listed?.textContent).toBe("Waiting on you");
  expect(listed?.hasAttribute("href")).toBe(false);
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();

  serve(() => Promise.resolve([milestone({})]), ["Nothing."]);
  expect(await headWaiting(drawn().view.container), "a From you that says nothing").toBeNull();
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();

  serve(() => Promise.resolve([milestone({})]));
  expect(await headWaiting(drawn().view.container), "a free answer with no report").toBeNull();
});

test("a pane's head says Waiting on you, and opens the ask, where the reader's Inbox holds an open ask of the issue for them", async () => {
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
  serve(() => Promise.resolve([milestone({})]));
  const asked = await headWaiting(
    drawn((client) => client.setQueryData(inboxQuery().queryKey, [held({})] as never)).view
      .container
  );
  expect(asked?.getAttribute("href")).toContain("item=q9");
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();

  serve(() => Promise.resolve([milestone({})]));
  expect(
    await headWaiting(
      drawn((client) =>
        client.setQueryData(inboxQuery().queryKey, [held({ issue_key: "CORE-2" })] as never)
      ).view.container
    ),
    "an ask of another issue"
  ).toBeNull();
});

test("a check-in with no report form and no milestones names only the next check-in in its head, with no headline and no chart; with a form it keeps the report and draws no chart", async () => {
  setSystemTime(TIMELINE_NOW);
  serve(() => Promise.resolve([]));
  const free = drawn();
  await waitFor(() =>
    expect(free.view.container.querySelector("[data-inbox-check-in-plain]")).not.toBeNull()
  );
  expect(free.view.container.querySelector("[data-check-in-head-headline]")).toBeNull();
  expect(free.view.container.querySelector("[data-check-in-head-facts]")).toBeNull();
  expect(free.view.container.querySelector("[data-timeline]")).toBeNull();
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();

  serve(() => Promise.resolve([]), ["Approve it."]);
  const formed = drawn();
  await waitFor(() =>
    expect(formed.view.container.querySelector("[data-check-in-head-headline]")?.textContent).toBe(
      "We are on track."
    )
  );
  expect(formed.view.container.querySelector("[data-inbox-check-in-plain]")).toBeNull();
  expect(formed.view.container.querySelector("[data-timeline]")).toBeNull();
});

test("a pane's head holds no Waiting on you for a From you that needs nothing by the server's rule, nor for an item whose every linked question has ended, as the issue's row does", async () => {
  setSystemTime(TIMELINE_NOW);
  serve(
    () => Promise.resolve([milestone({})]),
    ["Nothing now. I will ask for approval after the trial."]
  );
  expect(await headWaiting(drawn().view.container), "words after Nothing now").toBeNull();
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();

  serve(
    () => Promise.resolve([milestone({})]),
    [`Approve [the plan](dispatch://${KEY}/ask/ask-1).`]
  );
  const { view } = drawn((client) =>
    client.setQueryData(askReferenceQuery("ask-1").queryKey, {
      ask: { id: "ask-1", state: "answered" },
    } as never)
  );
  expect(await headWaiting(view.container), "every linked question answered").toBeNull();
  expect(view.container.querySelector("[data-check-in-head-report]")?.textContent).toContain(
    "Answered"
  );
});
