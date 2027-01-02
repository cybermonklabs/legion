import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { Actor, ApprovalGateLine } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { cleanup, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { statesOf } from "../../../../__tests__/registry-states";
import { api, type IssueCheckIn } from "../../../../api/client";
import { inboxQuery } from "../../../../api/queries";
import { pageFailedText } from "../../../../theme/classes";
import { answeredAsk, thread } from "../../../inbox/ask-card-fixture";
import { CHECK_IN_STANDING_WORDS } from "../../../inbox/check-ins/CheckInStandingChips";
import type { CheckInReport, CheckInReportFields } from "../../../inbox/check-ins/check-in-report";
import { agentNode, LISTED_ID, listed } from "../../../refs/agent-name-fixture";
import { AgentRegistryPoller } from "../../../refs/agent-registry";
import { warmMarkdownRenderer } from "../../../refs/markdown-engine";
import { AppProviders } from "../../slots/stage-fixtures";
import type { IssueStanding } from "../issue-standing";
import {
  CHECK_IN_HEAD_WORDS,
  CheckInHead,
  type CheckInHeadFacts,
  leadSentence,
} from "./CheckInHead";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const spies: { mockRestore: () => void }[] = [];

beforeEach(() => {
  spies.push(
    spyOn(api, "listAgentStates").mockImplementation(statesOf([listed(LISTED_ID, "Planner")]))
  );
});

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

const AGENT: Actor = { id: LISTED_ID, kind: "session" };

const FIELDS: CheckInReportFields = {
  blocked: [],
  doing: [],
  finished: [],
  from_you: [],
  overall: "On track: one of two statements is proved.",
  tasks: [],
};

const STANDING: IssueStanding = {
  blocked: false,
  done: { done: 1, of: 2 },
  due: undefined,
  dueLate: false,
  finish: undefined,
  lateness: undefined,
  waitingOnYou: undefined,
  next: { at: undefined, name: "The second statement is proved" },
};

const FACTS: CheckInHeadFacts = {
  blocked: false,
  since: undefined,
  standing: STANDING,
  waitingOnYou: undefined,
};

const APPROVED: readonly ApprovalGateLine[] = [
  {
    approval: { carries_version: 9, latest_version: 9, state: "approved", version: 9 },
    artifact_id: "artifact-1",
  },
];

function report(fields: CheckInReportFields | undefined): CheckInReport {
  return {
    at: "2027-01-01T04:00:00Z",
    author: AGENT,
    commentId: "report-1",
    fields,
    headline: fields?.overall ?? "The first sentence of a free answer.",
    report:
      fields === undefined ? undefined : { at: "2027-01-01T04:00:00Z", commentId: "report-1" },
  };
}

async function drawn(
  head: CheckInReport | undefined,
  facts: CheckInHeadFacts = FACTS,
  gate?: readonly ApprovalGateLine[],
  taskNames?: ReadonlyMap<string, string>
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <AgentRegistryPoller />
        <CheckInHead facts={facts} gate={gate} report={head} taskNames={taskNames} />
      </AppProviders>
    </MemoryRouter>
  );
  const root = view.container.querySelector<HTMLElement>("[data-check-in-head]");
  if (root === null) throw new Error("no check-in head is drawn");
  if (head !== undefined) {
    await waitFor(() =>
      expect(agentNode(root, LISTED_ID).getAttribute("data-agent-state")).toBe("running")
    );
  }
  const row = (name: string) =>
    root.querySelector<HTMLElement>(`[data-check-in-head-row="${name}"]`);
  const items = (name: string) => [...(row(name)?.querySelectorAll("li") ?? [])];
  const texts = (name: string) => items(name).map((item) => item.textContent);
  return {
    items,
    root,
    texts,
    row,
    rows: () =>
      [...root.querySelectorAll<HTMLElement>("[data-check-in-head-row]")].map(
        (each) => each.dataset.checkInHeadRow
      ),
  };
}

test("a check-in's head draws no row that says nothing, From you included, and keeps the rows that say something in their order", async () => {
  const head = await drawn(
    report({
      ...FIELDS,
      blocked: [{ cause: "", what: "none" }],
      doing: ["Prove the second statement."],
      finished: ["Nothing."],
      from_you: ["Nothing", " "],
    })
  );
  await waitFor(() => expect(head.texts("doing")).toEqual(["Prove the second statement."]));
  expect(head.rows()).toEqual(["doing"]);
  expect(head.root.textContent).not.toContain(CHECK_IN_HEAD_WORDS.from_you);

  const all = await drawn(
    report({
      ...FIELDS,
      blocked: [{ cause: "a limit", what: "The test install" }],
      doing: ["Prove it."],
      finished: ["The first."],
      from_you: ["Approve it."],
    })
  );
  expect(all.rows()).toEqual(["from-you", "blocked", "doing", "finished"]);
});

test("a free answer after the report leads with its own time, and the report's rows stay under it with the report's time; a report that leads has no second time", async () => {
  const lead = await drawn({
    ...report({ ...FIELDS, doing: ["Prove it."] }),
    at: "2027-01-01T05:00:00Z",
    commentId: "free-1",
    headline: "The rollout is stopped.",
  });
  await waitFor(() => expect(lead.texts("doing")).toEqual(["Prove it."]));
  const reportAt = lead.root.querySelector("[data-check-in-head-report-at]");
  expect(reportAt?.textContent).toStartWith(CHECK_IN_HEAD_WORDS.report_from);
  expect(reportAt?.querySelector("time")?.getAttribute("datetime")).toBe("2027-01-01T04:00:00Z");
  cleanup();
  const reported = await drawn(report({ ...FIELDS, doing: ["Prove it."] }));
  await waitFor(() => expect(reported.texts("doing")).toEqual(["Prove it."]));
  expect(reported.root.querySelector("[data-check-in-head-report-at]")).toBeNull();
});

test("what finished since the thread's read mark before this visit stands under the report as Since you last read this, with that mark's time", async () => {
  const head = await drawn(report(FIELDS), {
    ...FACTS,
    since: {
      at: "2027-01-01T01:00:00Z",
      finished: { children: [], milestones: [], pulls: [], tasks: ["Write the proxy"] },
    },
  });
  const since = head.root.querySelector("[data-check-in-head-since]");
  expect(since?.textContent).toStartWith(CHECK_IN_HEAD_WORDS.since);
  expect(since?.querySelector("time")?.getAttribute("datetime")).toBe("2027-01-01T01:00:00Z");
});

test("From you stands whole, every item with no button, because each one is a thing the reader must do", async () => {
  const asks = [
    "Approve the five statements.",
    "Set the price.",
    "Send the mail.",
    "Fix one line.",
  ];
  const head = await drawn(report({ ...FIELDS, from_you: asks }));
  await waitFor(() => expect(head.texts("from-you")).toEqual(asks));
  const row = head.row("from-you");
  if (row === null) throw new Error("no From you row");
  expect(within(row).queryByRole("button")).toBeNull();
});

test("a From you item whose linked asks Dispatch reads as answered stands quiet, after the open ones, with Answered after it; an item with no linked ask, or an open one, stays as it is", async () => {
  const states = new Map([
    ["11111111-1111-4111-8111-111111111111", "answered"],
    ["22222222-2222-4222-8222-222222222222", "open"],
    ["33333333-3333-4333-8333-333333333333", "resolved"],
  ]);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) =>
    thread(answeredAsk({ id, state: states.get(id) ?? "open" }))
  );
  spies.push(getAsk);
  const head = await drawn(
    report({
      ...FIELDS,
      from_you: [
        "Set [the price](dispatch://CORE-1/ask/11111111-1111-4111-8111-111111111111) this week.",
        "Send the mail.",
        "Approve [the statements](dispatch://CORE-1/ask/22222222-2222-4222-8222-222222222222).",
        "Read [the draft](dispatch://CORE-1/ask/33333333-3333-4333-8333-333333333333).",
      ],
    })
  );
  await waitFor(() =>
    expect(head.texts("from-you")).toEqual([
      "Send the mail.",
      "Approve the statements.",
      "Set the price this week. Answered",
      "Read the draft. Resolved",
    ])
  );
  const items = head.items("from-you");
  expect(items.map((item) => item.hasAttribute("data-check-in-head-done"))).toEqual([
    false,
    false,
    true,
    true,
  ]);
  expect(items[2]?.className).toContain("text-page-quiet");
});

test("the whole report stands at once: the headline whole, every Blocked item with its cause after its name and every Doing item, with no cut and no button to open or close them", async () => {
  const headline = `${"The proxy runs on staging and answers every call it gets, ".repeat(6)}done.`;
  const head = await drawn({
    ...report({
      ...FIELDS,
      blocked: [
        { cause: "waits for a limit", what: "The test install" },
        { cause: "", what: "The second proof" },
        { cause: "waits for a review", what: "The merge" },
      ],
      doing: ["One.", "Two.", "Three.", "Four.", "Five."],
      finished: ["Only one."],
    }),
    headline,
  });
  await waitFor(() =>
    expect(head.texts("blocked")).toEqual([
      "The test install — waits for a limit",
      "The second proof",
      "The merge — waits for a review",
    ])
  );
  expect(head.texts("doing")).toEqual(["One.", "Two.", "Three.", "Four.", "Five."]);
  expect(head.root.querySelector("[data-check-in-head-headline]")?.textContent).toBe(headline);
  expect(head.root.querySelector("[data-markdown-preview]"), "no text is cut").toBeNull();
  expect(head.root.querySelector("button"), "nothing opens or closes the report").toBeNull();
});

test("Tasks stands after Doing and before Finished: a row for each entry, all of them, the task's title from the plan in bold and then its line; an id the plan does not name shows its line alone, never the id", async () => {
  const head = await drawn(
    report({
      ...FIELDS,
      doing: ["Prove it."],
      finished: ["The first."],
      tasks: [
        { line: "Two to five hours left.", task: "task-1" },
        { line: "Waits for the review.", task: "task-2" },
        { line: "Half done.", task: "task-unknown" },
        { line: "Starts tomorrow.", task: "task-3" },
      ],
    }),
    FACTS,
    undefined,
    new Map([
      ["task-1", "Write the proxy"],
      ["task-2", "Review the `rules` *now*"],
      ["task-3", "Install the guide"],
    ])
  );
  await waitFor(() =>
    expect(head.texts("tasks")).toEqual([
      "Write the proxy — Two to five hours left.",
      "Review the `rules` *now* — Waits for the review.",
      "Half done.",
      "Install the guide — Starts tomorrow.",
    ])
  );
  expect(head.rows()).toEqual(["doing", "tasks", "finished"]);
  expect(head.row("tasks")?.querySelector("dt")?.textContent).toBe(CHECK_IN_HEAD_WORDS.tasks);
  expect(head.row("tasks")?.querySelector("li strong")?.textContent).toBe("Write the proxy");
  expect(head.root.textContent).not.toContain("task-unknown");
});

test("a single item has no list mark", async () => {
  const head = await drawn(report({ ...FIELDS, doing: ["One.", "Two."], finished: ["Only one."] }));
  await waitFor(() => expect(head.texts("finished")).toEqual(["Only one."]));
  expect(head.row("doing")?.querySelector("ul")?.className).toContain("list-disc");
  expect(head.row("finished")?.querySelector("ul")?.className).toContain("list-none");
});

test("Next shows its title on one line on a desktop and two on a phone, with the whole title on it", async () => {
  const name = "One hour at the peak load without a lost call, on the account the customer runs";
  const head = await drawn(report(FIELDS), {
    ...FACTS,
    standing: { ...STANDING, next: { at: undefined, name } },
  });
  const title = head.root.querySelector<HTMLElement>(`[data-check-in-head-fact="next"] [title]`);
  expect(title?.getAttribute("title")).toBe(name);
  expect(title?.className.split(" ")).toEqual(
    expect.arrayContaining(["truncate", "max-md:line-clamp-2", "max-md:whitespace-normal"])
  );
});

test("with an answer in free text, the head is its first sentence and Dispatch's facts, and draws no report row", async () => {
  const head = await drawn(report(undefined));
  await waitFor(() =>
    expect(head.root.querySelector("[data-check-in-head-headline]")?.textContent).toContain(
      "The first sentence of a free answer."
    )
  );
  expect(head.rows()).toEqual([]);
  expect(head.root.textContent).toContain(CHECK_IN_HEAD_WORDS.finish);
  expect(head.root.textContent).toContain(CHECK_IN_HEAD_WORDS.of(1, 2));
  expect(head.root.textContent).toContain("The second statement is proved");
});

test("the Finish line names the issue's due day and says Late only when the issue's own finish or its passed day says so, while a milestone's Late chip can stand beside it", async () => {
  const due = Date.parse("2027-01-10T00:00:00Z");
  const day = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" }).format(
    due - 1
  );
  const chipOnly = await drawn(report(FIELDS), {
    ...FACTS,
    standing: { ...STANDING, due, dueLate: false, lateness: "late" },
  });
  const finish = () => chipOnly.root.querySelector('[data-check-in-head-fact="finish"]');
  expect(finish()?.textContent).toContain(CHECK_IN_HEAD_WORDS.due(day));
  expect(finish()?.textContent).not.toContain(CHECK_IN_HEAD_WORDS.late_due(day));
  expect(chipOnly.root.querySelector('[data-check-in-standing="late"]')).not.toBeNull();
  cleanup();
  const issueLate = await drawn(report(FIELDS), {
    ...FACTS,
    standing: { ...STANDING, due, dueLate: true, lateness: undefined },
  });
  expect(issueLate.root.querySelector('[data-check-in-head-fact="finish"]')?.textContent).toContain(
    CHECK_IN_HEAD_WORDS.late_due(day)
  );
  expect(issueLate.root.querySelector('[data-check-in-standing="late"]')).toBeNull();
});

test("before the issue's due day is over, the Finish line shows both days, the due day quiet and a finish after it in red, with no Late, and the head says Likely late; after the day it says Late", async () => {
  const due = Date.parse("2027-01-10T00:00:00Z");
  const at = due + 24 * 3_600_000;
  const format = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" });
  const dueDay = format.format(due - 1);
  const before = await drawn(report(FIELDS), {
    ...FACTS,
    standing: {
      ...STANDING,
      due,
      dueLate: false,
      finish: { at, kind: "at", late: true },
      lateness: "likely_late",
    },
  });
  const finish = before.root.querySelector<HTMLElement>('[data-check-in-head-fact="finish"]');
  expect(finish?.textContent).toContain(format.format(at));
  expect(finish?.textContent).toContain(CHECK_IN_HEAD_WORDS.due(dueDay));
  expect(finish?.textContent).not.toContain(CHECK_IN_HEAD_WORDS.late_due(dueDay));
  const red = [...(finish?.querySelectorAll<HTMLElement>(`.${pageFailedText}`) ?? [])];
  expect(red.map((one) => one.textContent)).toEqual([format.format(at)]);
  expect(before.root.querySelector('[data-check-in-standing="likely-late"]')?.textContent).toBe(
    CHECK_IN_STANDING_WORDS.likely_late
  );
  expect(before.root.querySelector('[data-check-in-standing="late"]')).toBeNull();
  cleanup();

  const after = await drawn(report(FIELDS), {
    ...FACTS,
    standing: {
      ...STANDING,
      due,
      dueLate: true,
      finish: { at, kind: "at", late: true },
      lateness: "late",
    },
  });
  const late = after.root.querySelector<HTMLElement>('[data-check-in-head-fact="finish"]');
  expect(late?.textContent).toContain(format.format(at));
  expect(late?.textContent).toContain(CHECK_IN_HEAD_WORDS.late_due(dueDay));
  expect(after.root.querySelector('[data-check-in-standing="late"]')?.textContent).toBe(
    CHECK_IN_STANDING_WORDS.late
  );
  expect(after.root.querySelector('[data-check-in-standing="likely-late"]')).toBeNull();
});

test("the chips stand on the who-and-when line in the row's order, and Waiting on you opens the first ask", async () => {
  const head = await drawn(report(FIELDS), {
    ...FACTS,
    blocked: true,
    standing: { ...STANDING, lateness: "late" },
    waitingOnYou: { ask: { id: "ask-1", title: "Set the price?" } },
  });
  const byline = head.root.querySelector<HTMLElement>("[data-check-in-head-byline]");
  if (byline === null) throw new Error("no byline");
  const chips = [...byline.querySelectorAll<HTMLElement>("[data-check-in-standing]")];
  expect(chips.map((chip) => chip.textContent)).toEqual([
    CHECK_IN_STANDING_WORDS.waiting_on_you,
    CHECK_IN_STANDING_WORDS.late,
    CHECK_IN_STANDING_WORDS.blocked,
  ]);
  expect(chips[0]?.getAttribute("href")).toContain("item=ask-1");
  expect(chips[0]?.hasAttribute("data-design-dense"), "no touch room under the headline").toBe(
    true
  );
  const held = byline.querySelector<HTMLElement>("[data-check-in-head-chips]");
  expect(held?.className.split(" "), "on a phone, a line of their own at the left").toEqual(
    expect.arrayContaining(["max-md:ml-0", "max-md:basis-full"])
  );

  const approved = await drawn(report(FIELDS), { ...FACTS, blocked: true }, APPROVED);
  const order = [
    ...(approved.root
      .querySelector("[data-check-in-head-byline]")
      ?.querySelectorAll<HTMLElement>("[data-check-in-standing], [data-inbox-approval]") ?? []),
  ].map((chip) => chip.dataset.checkInStanding ?? "approval");
  expect(order, "the approval stands after the other chips, as in the row").toEqual([
    "blocked",
    "approval",
  ]);

  const calm = await drawn(report(FIELDS));
  expect(calm.root.querySelectorAll("[data-check-in-standing]")).toHaveLength(0);
});

test("where only the report's From you says the issue waits on the reader, the head says Waiting on you as a plain chip, first, and the From you row lists the items; where nothing does, no chip", async () => {
  const head = await drawn(report({ ...FIELDS, from_you: ["Approve the spec."] }), {
    ...FACTS,
    standing: { ...STANDING, lateness: "late" },
    waitingOnYou: { ask: undefined },
  });
  const byline = head.root.querySelector<HTMLElement>("[data-check-in-head-byline]");
  const chips = [...(byline?.querySelectorAll<HTMLElement>("[data-check-in-standing]") ?? [])];
  expect(chips.map((chip) => chip.textContent)).toEqual([
    CHECK_IN_STANDING_WORDS.waiting_on_you,
    CHECK_IN_STANDING_WORDS.late,
  ]);
  expect(chips[0]?.tagName, "no ask to open").toBe("SPAN");
  expect(chips[0]?.hasAttribute("href")).toBe(false);
  expect(head.texts("from-you")).toEqual(["Approve the spec."]);

  const alone = await drawn(report(FIELDS), { ...FACTS, waitingOnYou: { ask: undefined } });
  expect(
    alone.root.querySelector('[data-check-in-standing="waiting-on-you"]')?.textContent,
    "the chip stands alone, with no other chip"
  ).toBe(CHECK_IN_STANDING_WORDS.waiting_on_you);

  const calm = await drawn(report({ ...FIELDS, from_you: ["Approve the spec."] }));
  expect(
    calm.root.querySelector('[data-check-in-standing="waiting-on-you"]'),
    "the head draws the chip its facts give, and nothing from the report itself"
  ).toBeNull();
});

test("the byline names the next check-in by how soon it comes, and the owner's menu gives its clock time with the zone and the schedule", async () => {
  const checkIn = {
    interval_hours: 4,
    next_due_at: new Date(Date.now() + 3 * 60 * 60 * 1000 + 60_000).toISOString(),
    owner: "alice",
    session_id: LISTED_ID,
    session_title: "Planner",
    state: "active",
    thread_id: "thread-1",
  } as unknown as IssueCheckIn;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <AgentRegistryPoller />
        <CheckInHead
          facts={FACTS}
          report={report(FIELDS)}
          schedule={{ checkIn, issueKey: "CORE-1" }}
        />
      </AppProviders>
    </MemoryRouter>
  );
  const schedule = await waitFor(() => {
    const found = view.container.querySelector<HTMLElement>(
      "[data-check-in-head-byline] [data-check-in-schedule]"
    );
    if (found === null) throw new Error("the byline names no next check-in");
    return found;
  });
  expect(schedule.textContent).toBe("Next check-in in 3 h");
  await userEvent.setup().click(within(schedule).getByRole("button"));
  const full = await waitFor(() => {
    const item = document.querySelector<HTMLElement>("[data-check-in-foot-full]");
    if (item === null) throw new Error("the menu gives no clock time");
    return item;
  });
  expect(full.textContent).toMatch(
    /^Next check-in (tomorrow )?at \d\d:\d\d \S+, then every 4 hours$/
  );
});

function Address(): null {
  const { pathname, search } = useLocation();
  document.body.dataset.testAddress = `${pathname}${search}`;
  return null;
}

test("a From you link to an ask the reader's Inbox holds opens that ask in the Inbox's pane as a new entry of the history; a link to another ask goes where it goes", async () => {
  const inInbox = "11111111-1111-4111-8111-111111111111";
  const elsewhere = "22222222-2222-4222-8222-222222222222";
  spies.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      thread(answeredAsk({ id, state: "open" }))
    )
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(inboxQuery().queryKey, [{ id: inInbox, state: "open" }] as never);
  const view = render(
    <MemoryRouter initialEntries={["/?item=reply%3Athread-1"]}>
      <AppProviders client={client}>
        <Address />
        <CheckInHead
          facts={FACTS}
          report={report({
            ...FIELDS,
            from_you: [
              `Approve [the statements](dispatch://CORE-1/ask/${inInbox}).`,
              `Read [the draft](dispatch://CORE-1/ask/${elsewhere}).`,
            ],
          })}
        />
      </AppProviders>
    </MemoryRouter>
  );
  const row = await waitFor(() => {
    const found = view.container.querySelector<HTMLElement>('[data-check-in-head-row="from-you"]');
    if (found?.querySelectorAll("a[href]").length !== 2) throw new Error("the links are not drawn");
    return found;
  });
  const [held, other] = [...row.querySelectorAll<HTMLAnchorElement>("a[href]")];
  const user = userEvent.setup();
  if (other === undefined || held === undefined) throw new Error("no links");
  other.addEventListener("click", (event) => event.preventDefault());
  await user.click(other);
  expect(document.body.dataset.testAddress).toBe("/?item=reply%3Athread-1");
  await user.click(held);
  await waitFor(() => expect(document.body.dataset.testAddress).toBe(`/?item=${inInbox}`));
});

test("the overall line is bold in its first sentence alone, the rest in the text's weight; a cut inside a link keeps the line whole", async () => {
  const head = await drawn(
    report({
      ...FIELDS,
      overall: "On time for 2 January. The guide is written. It waits for its tests.",
    })
  );
  const headline = head.root.querySelector("[data-check-in-head-headline]");
  expect(headline?.querySelector("[data-check-in-head-lead]")?.textContent).toBe(
    "On time for 2 January."
  );
  expect(headline?.textContent).toBe(
    "On time for 2 January. The guide is written. It waits for its tests."
  );
  expect(headline?.className).not.toContain("font-semibold");

  expect(leadSentence("See [the plan. It is long](https://example.test/plan) now. More.")).toBe(
    undefined
  );
  expect(leadSentence("One sentence only.")).toBe(undefined);
});
