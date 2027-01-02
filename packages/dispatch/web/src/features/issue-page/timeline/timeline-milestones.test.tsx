import { afterEach, beforeAll, beforeEach, expect, setSystemTime, spyOn, test } from "bun:test";
import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { api, type WriteRequest } from "../../../api/client";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { statusText } from "../../project/board-model";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { useKeymapScope } from "../../shell/keymap";
import { writesOf } from "../../writes/useWrites";
import { Timeline } from "./Timeline";
import {
  TIMELINE_KEY,
  TIMELINE_NOW,
  timelineRead,
  timelineRun,
  timelineTask,
} from "./timeline-fixture";

const HOUR = 3_600_000;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  setSystemTime(TIMELINE_NOW);
});

afterEach(() => {
  setSystemTime();
});

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

function milestone(extra: Partial<MilestoneRead> = {}): MilestoneRead {
  return {
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    id: "m1",
    missing_tasks: [],
    name: "First part",
    order: 0,
    tasks: [],
    updated_at: new Date(TIMELINE_NOW - 48 * HOUR).toISOString(),
    updated_by: { id: "architect", kind: "session" },
    ...extra,
  } as MilestoneRead;
}

function renderWith(
  read: IssueTimeline,
  milestones: readonly MilestoneRead[] | undefined,
  seed?: (client: QueryClient) => void
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  seed?.(client);
  client.setQueryData(issueTimelineQuery(TIMELINE_KEY).queryKey, read);
  if (milestones !== undefined) {
    client.setQueryData(issueMilestonesQuery(TIMELINE_KEY).queryKey, [...milestones]);
  }
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssueScope />
          <Timeline issueKey={TIMELINE_KEY} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function rowKeys(view: RenderResult): readonly string[] {
  return [...view.container.querySelectorAll("[data-timeline-task]")].map(
    (row) => row.getAttribute("data-timeline-task") ?? ""
  );
}

function day(at: number): string {
  return new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" }).format(at);
}

const TASKS = [
  timelineTask("a", { estimate_minutes: 10 * 60 }),
  timelineTask("b", { estimate_minutes: 10 * 60, needs: ["a"] }),
  timelineTask("c", { estimate_minutes: 60 }),
];

test("a milestone is a group row at the top that holds its tasks, says first that it is late once its due day has passed, and opens to its tasks, hours, where its tasks point and who set its due day", async () => {
  const user = userEvent.setup();
  const view = renderWith(timelineRead(TASKS), [
    milestone({
      due_date: "2026-11-23",
      due_date_by: { id: "lead@example.test", kind: "user" },
      due_date_set_at: new Date(TIMELINE_NOW - 24 * HOUR).toISOString(),
      tasks: ["b"],
    }),
  ]);
  try {
    expect(rowKeys(view).slice(0, 1)).toEqual(["milestone:m1"]);
    expect(rowKeys(view)).not.toContain("b");
    expect(rowKeys(view)).toEqual(expect.arrayContaining(["a", "c"]));
    const group = view.container.querySelector<HTMLElement>('[data-timeline-task="milestone:m1"]');
    expect(group?.getAttribute("aria-expanded")).toBe("false");
    const facts = view.container.querySelector("[data-timeline-milestone-facts]");
    const due = day(Date.parse("2026-11-23T12:00:00"));
    expect(facts?.textContent).toBe(`Late: due ${due}. No estimate.`);
    expect(facts?.querySelector(".text-page-failed")?.textContent).toBe(`Late: due ${due}.`);
    expect(view.container.querySelector("[data-timeline-milestone-details]")).toBeNull();
    const button = group?.querySelector<HTMLElement>("[data-timeline-milestone-name] button");
    if (button === null || button === undefined) throw new Error("no disclosure button");
    await user.click(button);
    await waitFor(() => expect(group?.getAttribute("aria-expanded")).toBe("true"));
    expect(rowKeys(view).slice(0, 2)).toEqual(["milestone:m1", "b"]);
    const details = view.container.querySelector("[data-timeline-milestone-details]")?.textContent;
    expect(details).toContain("0 of 1 tasks finished.");
    expect(details).toContain("0m used of 10h expected.");
    expect(details).toContain("Due day set by ");
    expect(details).toContain(`Its tasks point to ${day(TIMELINE_NOW + 20 * HOUR)}.`);
  } finally {
    view.unmount();
  }
});

test("a milestone with no due day draws no diamond and says so first, and a page without milestones draws its tasks as before", () => {
  const view = renderWith(timelineRead(TASKS), [milestone({ tasks: ["c"] })]);
  try {
    expect(view.container.querySelector("[data-timeline-milestone-due]")).toBeNull();
    expect(view.container.querySelector("[data-timeline-milestone-facts]")?.textContent).toBe(
      "No due day. No estimate."
    );
  } finally {
    view.unmount();
  }
  const read = spyOn(api, "getIssueMilestones").mockRejectedValue(new Error("no read"));
  const plain = renderWith(timelineRead(TASKS), undefined);
  try {
    expect(rowKeys(plain).some((key) => key.startsWith("milestone:"))).toBe(false);
    expect(rowKeys(plain)).toEqual(expect.arrayContaining(["a", "b", "c"]));
  } finally {
    plain.unmount();
    read.mockRestore();
  }
});

function parts(view: RenderResult, id: string): Record<string, [string | null, string | null]> {
  const row = view.container.querySelector(`[data-timeline-task="milestone:${id}"]`);
  return Object.fromEntries(
    [...(row?.querySelectorAll("[data-timeline-milestone-part]") ?? [])].map((part) => [
      part.getAttribute("data-timeline-milestone-part") ?? "",
      [part.getAttribute("data-from"), part.getAttribute("data-to")],
    ])
  );
}

const iso = (hours: number) => new Date(TIMELINE_NOW + hours * HOUR).toISOString();

test("a milestone past its due day is red after it, solid up to now and outlined up to its end; one marked done ends on its done day and is not red; tasks in no milestone follow under a heading", () => {
  const due = new Date(TIMELINE_NOW - 36 * HOUR);
  const dueDate = `${due.getFullYear()}-${String(due.getMonth() + 1).padStart(2, "0")}-${String(due.getDate()).padStart(2, "0")}`;
  const dueAt = new Date(due.getFullYear(), due.getMonth(), due.getDate() + 1).toISOString();
  const tasks = [
    timelineTask("a", { estimate_minutes: 60 * 60, runs: [timelineRun("implement", -40, null)] }),
    timelineTask("d", {
      done_at: new Date(TIMELINE_NOW - 30 * HOUR).toISOString(),
      runs: [timelineRun("implement", -50, -30)],
    }),
    timelineTask("x", { estimate_minutes: 60 }),
  ];
  const view = renderWith(timelineRead(tasks), [
    milestone({
      due_date: dueDate,
      expected_at: iso(20),
      id: "late",
      order: 1,
      tasks: ["a"],
    } as Partial<MilestoneRead>),
    milestone({
      done_at: new Date(TIMELINE_NOW - 20 * HOUR).toISOString(),
      due_date: "2026-11-01",
      id: "done",
      order: 0,
      tasks: ["d"],
    }),
  ]);
  try {
    expect(parts(view, "late")).toEqual({
      "expected-late": [iso(0), iso(20)],
      worked: [iso(-40), dueAt],
      "worked-late": [dueAt, iso(0)],
    });
    expect(parts(view, "done")).toEqual({ worked: [iso(-50), iso(-20)] });
    expect(
      view.container
        .querySelector('[data-timeline-task="milestone:done"] [data-timeline-milestone-state]')
        ?.getAttribute("data-timeline-milestone-state")
    ).toBe("done");
    expect(rowKeys(view).slice(0, 2)).toEqual(["milestone:done", "milestone:late"]);
    expect(rowKeys(view)).toContain("milestone-none");
    expect(rowKeys(view).indexOf("x")).toBeGreaterThan(rowKeys(view).indexOf("milestone-none"));
  } finally {
    view.unmount();
  }
});

test("a milestone heads its tasks: a band whose day lines and edge stay seen, the sign a task has as close to its title, a muted bar with no range line under it, and its tasks a step in under it that a phone draws in one card with it", async () => {
  const user = userEvent.setup();
  const tasks = [
    timelineTask("a", { estimate_minutes: 10 * 60, runs: [timelineRun("implement", -2, null)] }),
    timelineTask("b", { estimate_minutes: 10 * 60, needs: ["a"] }),
    timelineTask("x", { estimate_minutes: 60 }),
  ];
  const view = renderWith(
    timelineRead(tasks, {
      estimate_ratio: { median: 1, project: "CORE", q25: 0.5, q75: 2, tasks: 18 },
    }),
    [milestone({ tasks: ["a", "b"] })]
  );
  try {
    const row = view.container.querySelector<HTMLElement>('[data-timeline-task="milestone:m1"]');
    expect(view.container.querySelector("[data-timeline-milestone-range]")).toBeNull();
    expect(row?.getAttribute("data-plan-summary")).toBe("open");
    expect(row?.className).toContain("bg-page-mark");
    expect(
      row
        ?.querySelector("[data-timeline-milestone-state]")
        ?.getAttribute("data-timeline-milestone-state")
    ).toBe("under_way");
    expect(row?.querySelector(".sr-only")?.textContent).toBe("Under way: ");
    expect(row?.querySelector('[data-timeline-milestone-part="worked"]')?.className).toContain(
      "bg-page-muted"
    );
    const lines = (key: string) =>
      [
        ...(view.container
          .querySelector(`[data-timeline-task="${key}"] [data-plan-track]`)
          ?.querySelectorAll(":scope > span > i") ?? []),
      ].map((line) => line.className.includes("bg-page-hair"));
    expect(lines("milestone:m1").length).toBeGreaterThan(0);
    expect(lines("milestone:m1").every(Boolean)).toBe(true);
    expect(lines("x").some(Boolean)).toBe(false);
    expect(row?.className).toContain("border-page-hair");
    const ring = row?.querySelector("[data-timeline-milestone-state]");
    expect(ring?.parentElement?.tagName).toBe("SPAN");
    expect(ring?.parentElement?.textContent).toBe("Under way: First part");
    const member = (key: string) => view.container.querySelector(`[data-timeline-task="${key}"]`);
    expect(
      ["a", "b", "x"].map((key) => member(key)?.getAttribute("data-plan-member") ?? null)
    ).toEqual(["inside", "last", null]);
    expect(["a", "x"].map((key) => member(key)?.getAttribute("aria-level"))).toEqual(["2", "1"]);
    const button = row?.querySelector<HTMLElement>("[data-timeline-milestone-name] button");
    if (button === null || button === undefined) throw new Error("no disclosure button");
    await user.click(button);
    await waitFor(() => expect(row?.getAttribute("data-plan-summary")).toBe("closed"));
  } finally {
    view.unmount();
  }
});

test("a milestone's opened details name the milestones and issues it waits for, and its issues with their state", async () => {
  const user = userEvent.setup();
  const tasks = [
    timelineTask("a", { estimate_minutes: 60 }),
    timelineTask("b", { estimate_minutes: 60, needs: ["a"] }),
  ];
  const view = renderWith(timelineRead(tasks), [
    milestone({ id: "m1", name: "First part", order: 0, tasks: ["a"] }),
    milestone({
      id: "m2",
      issue_details: [
        {
          closed_at: null,
          due_date: null,
          key: "OTHER-2",
          status: "in_progress",
          title: "Sign the build",
        },
        {
          closed_at: new Date(TIMELINE_NOW - 24 * HOUR).toISOString(),
          due_date: null,
          key: "OTHER-3",
          status: "done",
          title: "Ship the image",
        },
      ],
      issues: ["OTHER-2", "OTHER-3"],
      name: "Second part",
      omitted_issues: 1,
      order: 1,
      tasks: ["b"],
      waits_for: {
        asks: [],
        issues: ["OTHER-9"],
        milestones: [],
        omitted_asks: 0,
        omitted_issues: 2,
      },
    }),
  ]);
  try {
    const row = view.container.querySelector<HTMLElement>('[data-timeline-task="milestone:m2"]');
    const button = row?.querySelector<HTMLElement>("[data-timeline-milestone-name] button");
    if (button === null || button === undefined) throw new Error("no disclosure button");
    await user.click(button);
    await waitFor(() =>
      expect(row?.querySelector("[data-timeline-milestone-details]")?.textContent).toContain(
        "Waits for First part, OTHER-9 and 2 more."
      )
    );
    const members = [...(row?.querySelectorAll("[data-timeline-milestone-member]") ?? [])];
    expect(members.map((member) => member.textContent)).toEqual([
      `OTHER-2 Sign the build · ${statusText("in_progress")}`,
      `OTHER-3 Ship the image · closed ${day(TIMELINE_NOW - 24 * HOUR)}`,
    ]);
    expect(members[0]?.querySelector("a")?.getAttribute("href")).toContain("OTHER-2");
    expect(row?.querySelector("[data-timeline-milestone-members]")?.textContent).toContain(
      "and 1 more"
    );
  } finally {
    view.unmount();
  }
});

test("a milestone says the owner's expected day: late in red after its due day, the first day in quiet words when it moved, and red when the day has passed and it is not done; its details name who set it", async () => {
  const user = userEvent.setup();
  const today = new Date(TIMELINE_NOW);
  const dueDate = `${today.getFullYear()}-${String(today.getMonth() + 1).padStart(2, "0")}-${String(today.getDate()).padStart(2, "0")}`;
  const tasks = [
    timelineTask("a", { estimate_minutes: 10 * 60 }),
    timelineTask("b", { estimate_minutes: 10 * 60 }),
    timelineTask("c", { estimate_minutes: 10 * 60 }),
  ];
  const at = (hours: number) => new Date(TIMELINE_NOW + hours * HOUR).toISOString();
  const view = renderWith(timelineRead(tasks), [
    milestone({
      due_date: dueDate,
      expected_at: at(48),
      expected_first_at: at(48),
      expected_set_at: at(-24),
      expected_set_by: { id: "lead@example.test", kind: "user" },
      id: "late",
      name: "Late part",
      order: 0,
      tasks: ["a"],
    } as Partial<MilestoneRead>),
    milestone({
      expected_at: at(72),
      expected_first_at: at(24),
      id: "moved",
      name: "Moved part",
      order: 1,
      tasks: ["b"],
    } as Partial<MilestoneRead>),
    milestone({
      expected_at: at(-24),
      id: "passed",
      name: "Passed part",
      order: 2,
      tasks: ["c"],
    } as Partial<MilestoneRead>),
  ]);
  try {
    const facts = (id: string) =>
      view.container.querySelector(
        `[data-timeline-task="milestone:${id}"] [data-timeline-milestone-facts]`
      );
    const tone = (id: string, look: string) =>
      [...(facts(id)?.querySelectorAll(`.${look}`) ?? [])].map((part) => part.textContent);
    const todayWords = day(Date.parse(`${dueDate}T12:00:00`));
    expect(facts("late")?.textContent).toBe(
      `Late: due ${todayWords}. Expected ${day(TIMELINE_NOW + 48 * HOUR)}.`
    );
    expect(tone("late", "text-page-failed")).toEqual([`Late: due ${todayWords}.`]);
    expect(
      view.container.querySelector(
        '[data-timeline-task="milestone:late"] [data-timeline-milestone-due]'
      )
    ).not.toBeNull();
    expect(facts("moved")?.textContent).toBe(
      `No due day. Expected ${day(TIMELINE_NOW + 72 * HOUR)}, first said ${day(TIMELINE_NOW + 24 * HOUR)}.`
    );
    expect(tone("moved", "text-page-failed")).toEqual([]);
    expect(tone("moved", "text-page-quiet")).toEqual([
      ` first said ${day(TIMELINE_NOW + 24 * HOUR)}.`,
    ]);
    expect(facts("passed")?.textContent).toBe(
      `No due day. Expected ${day(TIMELINE_NOW - 24 * HOUR)}, not done.`
    );
    expect(tone("passed", "text-page-failed")).toEqual([
      ` Expected ${day(TIMELINE_NOW - 24 * HOUR)}, not done.`,
    ]);
    const row = view.container.querySelector<HTMLElement>('[data-timeline-task="milestone:late"]');
    const button = row?.querySelector<HTMLElement>("[data-timeline-milestone-name] button");
    if (button === null || button === undefined) throw new Error("no disclosure button");
    if (row?.getAttribute("aria-expanded") !== "true") await user.click(button);
    await waitFor(() =>
      expect(row?.querySelector("[data-timeline-milestone-details]")?.textContent).toContain(
        `Estimate set by lead@example.test on ${day(TIMELINE_NOW - 24 * HOUR)}.`
      )
    );
  } finally {
    view.unmount();
  }
});

test("the issue's finish is the latest expected day of its milestones that are not done, or says how many have no estimate", () => {
  const tasks = [
    timelineTask("a", { estimate_minutes: 10 * 60 }),
    timelineTask("b", { estimate_minutes: 10 * 60 }),
  ];
  const at = (hours: number) => new Date(TIMELINE_NOW + hours * HOUR).toISOString();
  const finishOf = (milestones: readonly MilestoneRead[]) => {
    const view = renderWith(timelineRead(tasks), milestones);
    try {
      return view.container.querySelector("[data-timeline-finish]")?.textContent ?? null;
    } finally {
      view.unmount();
    }
  };
  expect(
    finishOf([
      milestone({ expected_at: at(30), id: "m1", tasks: ["a"] }),
      milestone({ id: "m2", order: 1, tasks: ["b"] }),
    ])
  ).toBe("No finish date: 1 milestone has no estimate.");
  expect(
    finishOf([
      milestone({ expected_at: at(30), id: "m1", tasks: ["a"] }),
      milestone({ expected_at: at(72), id: "m2", order: 1, tasks: ["b"] }),
    ])
  ).toBe(`Expected to finish about ${day(TIMELINE_NOW + 72 * HOUR)}.`);
});

const LEAD = { id: "lead@example.test", kind: "user" } as const;

async function openMilestone(view: RenderResult, user: ReturnType<typeof userEvent.setup>) {
  const group = view.container.querySelector<HTMLElement>('[data-timeline-task="milestone:m1"]');
  const button = group?.querySelector<HTMLElement>("[data-timeline-milestone-name] button");
  if (group === null || group === undefined || button === null || button === undefined) {
    throw new Error("no milestone row");
  }
  await user.click(button);
  await waitFor(() => expect(group.getAttribute("aria-expanded")).toBe("true"));
  return group;
}

test("on an open issue, an opened milestone offers a due-day box named for it: Enter sends the new day as its due_date, the clear sends null, the row shows each at once, and a press in the box keeps the row open", async () => {
  const user = userEvent.setup();
  let client: QueryClient | undefined;
  const sent: { body: unknown; method: string; path: string }[] = [];
  const answers: ReturnType<typeof Promise.withResolvers<unknown>>[] = [];
  const send = spyOn(api, "send").mockImplementation(((request: WriteRequest) => {
    sent.push({ body: request.body, method: request.method, path: request.path });
    const answer = Promise.withResolvers<unknown>();
    answers.push(answer);
    return answer.promise;
  }) as typeof api.send);
  const view = renderWith(
    timelineRead(TASKS),
    [
      milestone({
        due_date: "2026-11-23",
        due_date_by: LEAD,
        due_date_set_at: iso(-24),
        tasks: ["b"],
      }),
    ],
    (made) => {
      client = made;
      made.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "lead@example.test" });
    }
  );
  const facts = () => view.container.querySelector("[data-timeline-milestone-facts]")?.textContent;
  try {
    const group = await openMilestone(view, user);
    const box = view.getByLabelText("Due day of First part") as HTMLInputElement;
    expect(box.value).toBe("2026-11-23");
    expect(
      view.container.querySelector("[data-timeline-milestone-details]")?.textContent
    ).toContain("Due day set by ");
    await user.click(box);
    expect(group.getAttribute("aria-expanded")).toBe("true");
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("2026-12-10");
    expect(sent).toEqual([]);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({
      body: { milestones: { m1: { due_date: "2026-12-10" } } },
      method: "PATCH",
      path: `/api/v2/issues/${TIMELINE_KEY}`,
    });
    await waitFor(() =>
      expect(facts()).toBe(`Due ${day(Date.parse("2026-12-10T12:00:00"))}. No estimate.`)
    );
    answers[0]?.resolve({
      milestones: [
        milestone({
          due_date: "2026-12-10",
          due_date_by: LEAD,
          due_date_set_at: iso(0),
          tasks: ["b"],
        }),
      ],
      milestones_change: {},
    });
    await waitFor(() => expect(writesOf(client as QueryClient).rows()).toEqual([]));
    await user.click(view.getByRole("button", { name: "Clear the due day of First part" }));
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]?.body).toEqual({ milestones: { m1: { due_date: null } } });
    await waitFor(() => expect(facts()).toBe("No due day. No estimate."));
    expect(group.getAttribute("aria-expanded")).toBe("true");
  } finally {
    view.unmount();
    if (client !== undefined) writesOf(client).clear();
    send.mockRestore();
  }
});

test("on a closed issue, an opened milestone offers no due-day box and still says who set its due day", async () => {
  const user = userEvent.setup();
  const view = renderWith(timelineRead(TASKS, { closed_at: iso(-2) }), [
    milestone({
      due_date: "2026-11-23",
      due_date_by: LEAD,
      due_date_set_at: iso(-24),
      tasks: ["b"],
    }),
  ]);
  try {
    await openMilestone(view, user);
    expect(view.queryByLabelText("Due day of First part")).toBeNull();
    expect(view.queryByRole("button", { name: "Clear the due day of First part" })).toBeNull();
    expect(
      view.container.querySelector("[data-timeline-milestone-details]")?.textContent
    ).toContain("Due day set by ");
  } finally {
    view.unmount();
  }
});

const READER = "lead@example.test";

function askOf(id: string, state: "answered" | "open" | "resolved", recipient: string | null) {
  return { id, issue_key: "CORE-9", recipient, state, title: `Question ${id}` };
}

function askWaits(asks: readonly string[], omitted = 0) {
  return { asks: [...asks], issues: [], milestones: [], omitted_asks: omitted, omitted_issues: 0 };
}

function asReader(client: QueryClient): void {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: READER });
}

test("an open question a milestone waits for, asked of the reader, puts needs you before its date words, and a press opens the question and leaves the row as it was; an answered one, one asked of another person, a closed one, or a done milestone shows none", async () => {
  const user = userEvent.setup();
  const view = renderWith(
    timelineRead(TASKS),
    [
      milestone({
        ask_details: [askOf("q1", "open", READER), askOf("q2", "open", READER)],
        id: "m1",
        tasks: ["b"],
        waits_for: askWaits(["q1", "q2"]),
      }),
      milestone({
        ask_details: [
          askOf("q3", "answered", READER),
          askOf("q4", "open", "other@example.test"),
          askOf("q5", "resolved", READER),
        ],
        id: "m2",
        order: 1,
        tasks: ["c"],
        waits_for: askWaits(["q3", "q4", "q5"]),
      }),
      milestone({
        ask_details: [askOf("q6", "open", READER)],
        done_at: iso(-1),
        id: "m3",
        order: 2,
        waits_for: askWaits(["q6"]),
      }),
    ],
    asReader
  );
  const row = (id: string) =>
    view.container.querySelector<HTMLElement>(`[data-timeline-task="milestone:${id}"]`);
  try {
    const facts = row("m1")?.querySelector("[data-timeline-milestone-facts]");
    expect(facts?.textContent).toBe("needs you and 1 more · No due day. No estimate.");
    const link = view.getByRole("link", { name: "Open the question: Question q1" });
    expect(link.getAttribute("href")).toBe("/issues/CORE-9/asks/q1");
    expect(link.textContent).toBe("needs you");
    expect(link.getAttribute("data-timeline-milestone-needs-you")).toBe("q1");
    expect(row("m2")?.querySelector("[data-timeline-milestone-needs-you]")).toBeNull();
    expect(row("m3")?.querySelector("[data-timeline-milestone-needs-you]")).toBeNull();
    const expanded = row("m1")?.getAttribute("aria-expanded");
    await user.click(link);
    expect(row("m1")?.getAttribute("aria-expanded")).toBe(expanded);
  } finally {
    view.unmount();
  }
});

test("an opened milestone lists the questions it waits for, each opening the question, with whether it is answered, and how many are left out", async () => {
  const user = userEvent.setup();
  const view = renderWith(
    timelineRead(TASKS),
    [
      milestone({
        ask_details: [
          askOf("q3", "answered", READER),
          askOf("q4", "open", "other@example.test"),
          askOf("q5", "resolved", null),
        ],
        tasks: ["b"],
        waits_for: askWaits(["q4", "q3", "q5"], 2),
      }),
    ],
    asReader
  );
  try {
    await openMilestone(view, user);
    const list = view.container.querySelector("[data-timeline-milestone-asks]");
    expect(
      [...(list?.querySelectorAll("[data-timeline-milestone-ask]") ?? [])].map(
        (one) => one.textContent
      )
    ).toEqual(["Question q4 · not answered", "Question q3 · answered", "Question q5 · closed"]);
    expect(list?.textContent).toStartWith("Questions:");
    expect(list?.textContent).toEndWith("and 2 more");
    expect(view.getByRole("link", { name: "Question q4" }).getAttribute("href")).toBe(
      "/issues/CORE-9/asks/q4"
    );
  } finally {
    view.unmount();
  }
});

test("an issue whose only work is its milestones, with member issues and no tasks, still draws the timeline with the milestone row", () => {
  const view = renderWith(timelineRead([]), [
    milestone({
      issue_details: [
        {
          closed_at: null,
          due_date: null,
          key: "OTHER-2",
          status: "in_progress",
          title: "Build the image",
        },
      ],
      issues: ["OTHER-2"],
    }),
  ]);
  try {
    expect(rowKeys(view)).toEqual(["milestone:m1"]);
  } finally {
    view.unmount();
  }
});
