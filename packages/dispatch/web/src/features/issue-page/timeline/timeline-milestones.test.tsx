import { afterEach, beforeAll, beforeEach, expect, setSystemTime, spyOn, test } from "bun:test";
import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, tick } from "../../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { refusal } from "../../../__tests__/kept-page";
import { ApiError, api, type WriteRequest } from "../../../api/client";
import { lostConnectionReads } from "../../../api/event-refresh";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import { refreshQueries } from "../../../api/query-refresh";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { useFocusAfterPress } from "../../../components/press-focus";
import { useKeymapScope } from "../../../hooks/keymap";
import { statusText } from "../../../lib/issue-status";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { discardWrite } from "../../writes/discard-write";
import { writesOf } from "../../writes/useWrites";
import { laidOver, writeMilestoneDue } from "./milestone-due-write";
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

function Page({ children }: { children: ReactNode }): ReactNode {
  const main = useRef<HTMLElement>(null);
  useFocusAfterPress(main);
  return (
    <main ref={main} tabIndex={-1}>
      {children}
    </main>
  );
}

function renderWith(
  read: IssueTimeline,
  milestones: readonly MilestoneRead[] | undefined,
  seed?: (client: QueryClient) => void
) {
  const client = new DispatchQueryClient({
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
          <Page>
            <Timeline issueKey={TIMELINE_KEY} />
          </Page>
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
    expect(facts?.textContent).toMatch(
      new RegExp(`^Late: due ${due}\\. No estimate\\. Its tasks point to [^.]+\\.$`, "u")
    );
    expect(facts?.querySelector(".text-page-failed")?.textContent).toBe(`Late: due ${due}.`);
    expect(view.container.querySelector("[data-timeline-milestone-details]")).toBeNull();
    const button = group?.querySelector<HTMLElement>("[data-timeline-milestone-name] button");
    if (button === null || button === undefined) throw new Error("no disclosure button");
    await user.click(button);
    await waitFor(() => expect(group?.getAttribute("aria-expanded")).toBe("true"));
    expect(rowKeys(view).slice(0, 2)).toEqual(["milestone:m1", "milestone:m1/b"]);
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
      ["milestone:m1/a", "milestone:m1/b", "x"].map(
        (key) => member(key)?.getAttribute("data-plan-member") ?? null
      )
    ).toEqual(["inside", "last", null]);
    expect(["milestone:m1/a", "x"].map((key) => member(key)?.getAttribute("aria-level"))).toEqual([
      "2",
      "1",
    ]);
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
    timelineTask("a", { estimate_minutes: 24 * 60 }),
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
    expect(facts("late")?.textContent).toMatch(
      new RegExp(
        `^Late: due ${todayWords}\\. Expected ${day(TIMELINE_NOW + 48 * HOUR)}\\. Its tasks point to [^.]+\\.$`,
        "u"
      )
    );
    expect(tone("late", "text-page-failed")).toEqual([
      `Late: due ${todayWords}.`,
      expect.stringMatching(/^Its tasks point to [^.]+\.$/u),
    ]);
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
      `first said ${day(TIMELINE_NOW + 24 * HOUR)}.`,
    ]);
    expect(facts("passed")?.textContent).toBe(
      `No due day. Expected ${day(TIMELINE_NOW - 24 * HOUR)}, not done.`
    );
    expect(tone("passed", "text-page-failed")).toEqual([
      `Expected ${day(TIMELINE_NOW - 24 * HOUR)}, not done.`,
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

const DUE_MILESTONE = milestone({
  due_date: "2026-11-23",
  due_date_by: LEAD,
  due_date_set_at: iso(-24),
  tasks: ["b"],
});

test("Clear of a milestone's due day, pressed with a key, gives the focus to the milestone's row", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockReturnValue(new Promise<never>(() => {}));
  let client: QueryClient | undefined;
  const view = renderWith(timelineRead(TASKS), [DUE_MILESTONE], (made) => {
    client = made;
  });
  try {
    const group = await openMilestone(view, user);
    const clear = view.getByRole("button", { name: "Clear the due day of First part" });
    act(() => clear.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(clear).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(group).toHaveFocus();
  } finally {
    view.unmount();
    if (client !== undefined) writesOf(client).clear();
    send.mockRestore();
  }
});

test.each([
  ["an ordinary read", "nowhere", [{ queryKey: issueMilestonesQuery(TIMELINE_KEY).queryKey }]],
  ["the read after a lost connection", "on the milestone's row", lostConnectionReads],
] as const)(
  "Clear of a due day that another person removed, gone at %s, leaves the focus %s",
  async (_read, where, reads) => {
    const user = userEvent.setup();
    const milestones = spyOn(api, "getIssueMilestones").mockResolvedValue([
      { ...DUE_MILESTONE, due_date: null },
    ]);
    const timeline = spyOn(api, "getIssueTimeline").mockResolvedValue(timelineRead(TASKS));
    let client: QueryClient | undefined;
    const view = renderWith(timelineRead(TASKS), [DUE_MILESTONE], (made) => {
      client = made;
    });
    try {
      const group = await openMilestone(view, user);
      await user.click(document.body);
      const clear = view.getByRole("button", { name: "Clear the due day of First part" });
      act(() => clear.focus());
      await afterFrameAndTasks();
      act(() => refreshQueries(client as QueryClient, reads));
      await waitFor(() => expect(clear).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expect(group).toBeInTheDocument();
      expect(document.activeElement).toBe(where === "nowhere" ? document.body : group);
    } finally {
      view.unmount();
      milestones.mockRestore();
      timeline.mockRestore();
    }
  }
);

test.each([
  ["milestones", "getIssueMilestones", issueMilestonesQuery(TIMELINE_KEY).queryKey],
  ["timeline", "getIssueTimeline", issueTimelineQuery(TIMELINE_KEY).queryKey],
] as const)(
  "a due day that the reader saves gives the focus to the failed line once the read of the %s after it is refused",
  async (_what, method, queryKey) => {
    const user = userEvent.setup();
    const send = spyOn(api, "send").mockResolvedValue({
      milestones: [{ ...DUE_MILESTONE, due_date: "2026-12-10" }],
      milestones_change: {},
    } as never);
    const milestones = spyOn(api, "getIssueMilestones").mockResolvedValue([DUE_MILESTONE]);
    const timeline = spyOn(api, "getIssueTimeline").mockResolvedValue(timelineRead(TASKS));
    spyOn(api, method).mockRejectedValue(refusal());
    let client: QueryClient | undefined;
    const view = renderWith(timelineRead(TASKS), [DUE_MILESTONE], (made) => {
      client = made;
    });
    try {
      await openMilestone(view, user);
      const box = view.getByLabelText("Due day of First part");
      await user.click(box);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste("2026-12-10");
      await user.keyboard("{Enter}");
      await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
      await act(async () => void client?.refetchQueries({ exact: true, queryKey }));
      await waitFor(() => expect(box).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expect(document.activeElement).toHaveAccessibleName("Retry");
    } finally {
      view.unmount();
      if (client !== undefined) writesOf(client).clear();
      send.mockRestore();
      milestones.mockRestore();
      timeline.mockRestore();
    }
  }
);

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

function localDate(at: number): string {
  const date = new Date(at);
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
}

function endOfLocalDay(at: number): number {
  const end = new Date(at);
  end.setHours(24, 0, 0, 0);
  return end.getTime();
}

function dayWithYear(at: number): string {
  return new Intl.DateTimeFormat(undefined, {
    day: "numeric",
    month: "short",
    year: "numeric",
  }).format(at);
}

test("the owner's expected day past the issue's due day never turns a task chain red whose forecast may come sooner", () => {
  const dueEnd = endOfLocalDay(TIMELINE_NOW);
  const view = renderWith(
    timelineRead(
      [
        timelineTask("a", {
          estimate_minutes: 18 * 60,
          runs: [timelineRun("implement", -2, null, { result: "passed" })],
        }),
      ],
      { due_date: localDate(TIMELINE_NOW) }
    ),
    [milestone({ expected_at: new Date(dueEnd + 15 * HOUR).toISOString(), tasks: ["a"] })]
  );
  try {
    expect(view.container.querySelector('[data-plan-bar="milestone:m1/a"]')).not.toBeNull();
    expect(
      view.container.querySelector('[data-plan-bar="milestone:m1/a"][data-plan-late]')
    ).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a milestone whose tasks point past its due day for certain is late, and its row says the day they point to in red beside the owner's expected day", () => {
  const dueEnd = endOfLocalDay(TIMELINE_NOW);
  const expected = Math.round((TIMELINE_NOW + dueEnd) / 2);
  const minutes = Math.ceil((dueEnd - TIMELINE_NOW) / 60_000) + 10 * 60;
  const view = renderWith(timelineRead([timelineTask("a", { estimate_minutes: minutes })]), [
    milestone({
      due_date: localDate(TIMELINE_NOW),
      expected_at: new Date(expected).toISOString(),
      tasks: ["a"],
    }),
  ]);
  try {
    const facts = view.container.querySelector("[data-timeline-milestone-facts]");
    const due = day(TIMELINE_NOW);
    expect(facts?.textContent).toMatch(
      new RegExp(
        `^Late: due ${due}\\. Expected ${day(expected)}\\. Its tasks point to [^.]+\\.$`,
        "u"
      )
    );
    const red = [...(facts?.querySelectorAll(".text-page-failed") ?? [])].map(
      (part) => part.textContent
    );
    expect(red[0]).toBe(`Late: due ${due}.`);
    expect(red[1]).toMatch(/^Its tasks point to /u);
  } finally {
    view.unmount();
  }
});

test("a milestone is late from the first moment after its due day", () => {
  const dueEnd = endOfLocalDay(TIMELINE_NOW);
  setSystemTime(dueEnd);
  const view = renderWith(timelineRead(), [milestone({ due_date: localDate(TIMELINE_NOW) })]);
  try {
    expect(view.container.querySelector("[data-timeline-milestone-facts]")?.textContent).toBe(
      `Late: due ${day(TIMELINE_NOW)}. No estimate.`
    );
  } finally {
    view.unmount();
  }
});

test("a day outside the current year carries its year, and a first expected day on another date shows even when the two read alike", () => {
  const at = Date.parse("2027-01-03T12:00:00Z");
  const first = Date.parse("2026-01-03T12:00:00Z");
  const view = renderWith(timelineRead(), [
    milestone({
      expected_at: new Date(at).toISOString(),
      expected_first_at: new Date(first).toISOString(),
    } as Partial<MilestoneRead>),
  ]);
  try {
    expect(view.container.querySelector("[data-timeline-milestone-facts]")?.textContent).toBe(
      `No due day. Expected ${dayWithYear(at)}, first said ${day(first)}.`
    );
  } finally {
    view.unmount();
  }
});

test("in All time the chart's range holds a milestone's due, expected and first expected days", () => {
  const view = renderWith(timelineRead(), [
    milestone({
      due_date: "2026-12-03",
      expected_at: "2026-12-04T12:00:00Z",
    } as Partial<MilestoneRead>),
  ]);
  try {
    expect(view.container.querySelector("[data-timeline-milestone-due]")).not.toBeNull();
    expect(
      view.container.querySelector('[data-timeline-milestone-part="expected-late"]')
    ).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("an opened milestone counts the issues and questions it waits for and its member issues that are not shown, also when no name stands beside them", async () => {
  const user = userEvent.setup();
  const view = renderWith(timelineRead(), [
    milestone({
      omitted_issues: 3,
      waits_for: { asks: [], issues: [], milestones: [], omitted_asks: 2, omitted_issues: 2 },
    } as Partial<MilestoneRead>),
  ]);
  try {
    await openMilestone(view, user);
    const details = view.container.querySelector("[data-timeline-milestone-details]");
    expect(details?.textContent).toContain("Waits for 2 issues not shown.");
    expect(details?.querySelector("[data-timeline-milestone-asks]")?.textContent).toBe(
      "Questions:2 questions not shown"
    );
    expect(details?.querySelector("[data-timeline-milestone-members]")?.textContent).toBe(
      "Issues:3 issues not shown"
    );
  } finally {
    view.unmount();
  }
});

test("a task in two opened milestones has a row of its own in each, with its own key and name", async () => {
  const user = userEvent.setup();
  const view = renderWith(timelineRead([timelineTask("a")]), [
    milestone({ id: "one", tasks: ["a"] }),
    milestone({ id: "two", name: "Second part", order: 1, tasks: ["a"] }),
  ]);
  try {
    await user.click(view.getByRole("button", { name: /First part/u }));
    await user.click(view.getByRole("button", { name: /Second part/u }));
    expect(rowKeys(view)).toEqual([
      "milestone:one",
      "milestone:one/a",
      "milestone:two",
      "milestone:two/a",
    ]);
    const rows = view.getAllByRole("treeitem", { name: /Task a/u });
    expect(rows).toHaveLength(2);
    expect(new Set(rows.map((row) => row.getAttribute("aria-labelledby"))).size).toBe(2);
  } finally {
    view.unmount();
  }
});

test("a milestone's forecast from part of its tasks says how many of them have no date, also one with an estimate that waits on one without", async () => {
  const user = userEvent.setup();
  const tasks = [
    timelineTask("a"),
    timelineTask("b", { needs: ["blocker"] }),
    timelineTask("blocker", { estimate_minutes: null }),
  ];
  const view = renderWith(timelineRead(tasks), [milestone({ tasks: ["a", "b"] })]);
  try {
    await openMilestone(view, user);
    expect(view.container.querySelector("[data-timeline-milestone-details]")?.textContent).toMatch(
      /Its tasks point to [^;.]+; 1 task has no date\./u
    );
  } finally {
    view.unmount();
  }
});

test("when the milestones cannot be read the timeline says so with Retry and names no finish from the tasks alone", async () => {
  const unavailable = spyOn(api, "getIssueMilestones").mockRejectedValue(
    new Error("Read unavailable")
  );
  let client: QueryClient | undefined;
  const view = renderWith(timelineRead([timelineTask("a")]), undefined, (made) => {
    client = made;
  });
  try {
    await waitFor(() =>
      expect(client?.getQueryState(issueMilestonesQuery(TIMELINE_KEY).queryKey)?.status).toBe(
        "error"
      )
    );
    await waitFor(() =>
      expect(view.container.textContent).toContain("The milestones could not be read.")
    );
    expect(view.getByRole("button", { name: "Retry" })).not.toBeNull();
    expect(view.container.querySelector("[data-timeline-finish]")?.textContent ?? "").not.toContain(
      "Expected to finish"
    );
  } finally {
    view.unmount();
    unavailable.mockRestore();
  }
});

test("a due-day reply that comes back after a later one does not take back the later milestone's day", async () => {
  const client = new QueryClient();
  const key = issueMilestonesQuery(TIMELINE_KEY).queryKey;
  const a = milestone({ id: "a" });
  const b = milestone({ id: "b" });
  client.setQueryData(key, [a, b]);
  const first = Promise.withResolvers<{ milestones: MilestoneRead[] }>();
  const second = Promise.withResolvers<{ milestones: MilestoneRead[] }>();
  const send = spyOn(api, "send")
    .mockImplementationOnce((() => first.promise) as typeof api.send)
    .mockImplementationOnce((() => second.promise) as typeof api.send);
  try {
    writeMilestoneDue(
      client,
      { issueKey: TIMELINE_KEY, milestoneId: "a", value: "2026-11-26" },
      "A"
    );
    writeMilestoneDue(
      client,
      { issueKey: TIMELINE_KEY, milestoneId: "b", value: "2026-11-27" },
      "B"
    );
    await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
    second.resolve({
      milestones: [
        { ...a, due_date: "2026-11-26" },
        { ...b, due_date: "2026-11-27" },
      ],
    });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(1));
    first.resolve({ milestones: [{ ...a, due_date: "2026-11-26" }, b] });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(0));
    expect(
      laidOver(client, TIMELINE_KEY, client.getQueryData<MilestoneRead[]>(key))?.map(
        (one) => one.due_date
      )
    ).toEqual(["2026-11-26", "2026-11-27"]);
  } finally {
    writesOf(client).clear();
    client.clear();
    send.mockRestore();
  }
});

test("a due-day reply from before the milestones were dropped does not fill the dropped list again", async () => {
  const client = new QueryClient();
  const key = issueMilestonesQuery(TIMELINE_KEY).queryKey;
  const a = milestone({
    issue_details: [
      {
        closed_at: null,
        due_date: null,
        key: "PROJ-1",
        status: "in_progress",
        title: "Example title",
      },
    ],
  } as Partial<MilestoneRead>);
  client.setQueryData(key, [a]);
  const answer = Promise.withResolvers<{ milestones: MilestoneRead[] }>();
  const send = spyOn(api, "send").mockImplementation((() => answer.promise) as typeof api.send);
  try {
    writeMilestoneDue(
      client,
      { issueKey: TIMELINE_KEY, milestoneId: a.id, value: "2026-11-26" },
      "A"
    );
    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    refreshQueries(client, [{ discardData: true, exact: true, queryKey: key }]);
    expect(client.getQueryData(key)).toBeUndefined();
    answer.resolve({ milestones: [{ ...a, due_date: "2026-11-26" }] });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(0));
    expect(client.getQueryData(key)).toBeUndefined();
  } finally {
    writesOf(client).clear();
    client.clear();
    send.mockRestore();
  }
});

test("a refused due-day write puts back its milestone's own day and stays as a refused write", async () => {
  const client = new QueryClient();
  const key = issueMilestonesQuery(TIMELINE_KEY).queryKey;
  client.setQueryData(key, [
    milestone({ due_date: "2026-11-23" }),
    milestone({ id: "m2", order: 1 }),
  ]);
  const send = spyOn(api, "send").mockRejectedValue(
    new ApiError(409, { code: "MILESTONE_INPUT", error: "refused" })
  );
  try {
    writeMilestoneDue(
      client,
      { issueKey: TIMELINE_KEY, milestoneId: "m1", value: "2026-11-26" },
      "A"
    );
    expect(
      laidOver(client, TIMELINE_KEY, client.getQueryData<MilestoneRead[]>(key))?.[0]?.due_date
    ).toBe("2026-11-26");
    expect(client.getQueryData<MilestoneRead[]>(key)?.[0]?.due_date).toBe("2026-11-23");
    await waitFor(() =>
      expect(
        writesOf(client)
          .rows()
          .map((row) => row.status)
      ).toEqual(["refused"])
    );
    expect(
      laidOver(client, TIMELINE_KEY, client.getQueryData<MilestoneRead[]>(key))?.map(
        (one) => one.due_date
      )
    ).toEqual(["2026-11-23", null]);
  } finally {
    writesOf(client).clear();
    client.clear();
    send.mockRestore();
  }
});

test("in the focused milestone row the due-day box, Clear and the links of its details are Tab stops in page order, forward and back, and Escape gives the row back", async () => {
  const user = userEvent.setup();
  const view = renderWith(
    timelineRead(TASKS),
    [
      milestone({
        ask_details: [askOf("q1", "open", "other@example.test")],
        due_date: "2026-11-30",
        issue_details: [
          {
            closed_at: null,
            due_date: null,
            key: "OTHER-2",
            status: "in_progress",
            title: "Sign the build",
          },
        ],
        issues: ["OTHER-2"],
        tasks: ["b"],
        waits_for: askWaits(["q1"]),
      } as Partial<MilestoneRead>),
    ],
    asReader
  );
  try {
    const group = await openMilestone(view, user);
    const box = view.getByLabelText("Due day of First part");
    const clear = view.getByRole("button", { name: "Clear the due day of First part" });
    const question = view.getByRole("link", { name: "Question q1" });
    const member = view.getByRole("link", { name: "OTHER-2" });
    const stops = [box, clear, question, member];
    act(() => group.focus());
    await waitFor(() => expect(stops.map((stop) => stop.tabIndex)).toEqual([0, 0, 0, 0]));
    for (const stop of stops) {
      await user.tab();
      expect(document.activeElement).toBe(stop);
    }
    for (const stop of [...stops].reverse().slice(1)) {
      await user.tab({ shift: true });
      expect(document.activeElement).toBe(stop);
    }
    await user.keyboard("{Escape}");
    await waitFor(() => expect(document.activeElement).toBe(group));
    const other = view.container.querySelector<HTMLElement>('[data-timeline-task="a"]');
    act(() => other?.focus());
    await waitFor(() => expect(stops.map((stop) => stop.tabIndex)).toEqual([-1, -1, -1, -1]));
  } finally {
    view.unmount();
  }
});

function dueWrites(first: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = issueMilestonesQuery(TIMELINE_KEY).queryKey;
  client.setQueryData(key, [milestone({ due_date: first })]);
  const answers: ReturnType<typeof Promise.withResolvers<unknown>>[] = [];
  const send = spyOn(api, "send").mockImplementation((() => {
    const answer = Promise.withResolvers<unknown>();
    answers.push(answer);
    return answer.promise;
  }) as typeof api.send);
  const read = spyOn(api, "getIssueMilestones").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "down" })
  );
  const write = (value: string) =>
    writeMilestoneDue(client, { issueKey: TIMELINE_KEY, milestoneId: "m1", value }, "A");
  const answer = async (index: number) => {
    await waitFor(() => expect(answers.length).toBeGreaterThan(index));
    const held = answers[index];
    if (held === undefined) throw new Error(`no write ${index}`);
    return held;
  };
  const refuse = async (index: number) =>
    (await answer(index)).reject(new ApiError(409, { code: "MILESTONE_INPUT", error: "refused" }));
  const accept = async (index: number, value: string) =>
    (await answer(index)).resolve({ milestones: [milestone({ due_date: value })] });
  const shown = () =>
    laidOver(client, TIMELINE_KEY, client.getQueryData<MilestoneRead[]>(key))?.[0]?.due_date;
  const statuses = () =>
    writesOf(client)
      .rows()
      .map((row) => row.status);
  const stop = () => {
    writesOf(client).clear();
    client.clear();
    send.mockRestore();
    read.mockRestore();
  };
  return { accept, answer, client, refuse, shown, statuses, stop, write };
}

test("two due-day writes on one milestone, both refused, with the read after them failed, show the day the server last confirmed, and the newer day stays while it is out", async () => {
  const writes = dueWrites("2026-11-23");
  try {
    writes.write("2026-11-26");
    writes.write("2026-11-27");
    expect(writes.shown()).toBe("2026-11-27");
    await writes.refuse(0);
    await waitFor(() => expect(writes.statuses()).toContain("refused"));
    expect(writes.shown()).toBe("2026-11-27");
    await writes.refuse(1);
    await waitFor(() => expect(writes.statuses()).toEqual(["refused", "refused"]));
    expect(writes.shown()).toBe("2026-11-23");
  } finally {
    writes.stop();
  }
});

test("of two due-day writes on one milestone, a refused first and an accepted second show the second day", async () => {
  const writes = dueWrites("2026-11-23");
  try {
    writes.write("2026-11-26");
    writes.write("2026-11-27");
    await writes.refuse(0);
    await waitFor(() => expect(writes.statuses()).toContain("refused"));
    expect(writes.shown()).toBe("2026-11-27");
    await writes.accept(1, "2026-11-27");
    await waitFor(() => expect(writes.statuses()).toEqual(["refused"]));
    expect(writes.shown()).toBe("2026-11-27");
  } finally {
    writes.stop();
  }
});

test("of two due-day writes on one milestone, an accepted first and a refused second show the first day, which the server confirmed", async () => {
  const writes = dueWrites("2026-11-23");
  try {
    writes.write("2026-11-26");
    writes.write("2026-11-27");
    await writes.accept(0, "2026-11-26");
    await writes.refuse(1);
    await waitFor(() => expect(writes.statuses()).toContain("refused"));
    expect(writes.shown()).toBe("2026-11-26");
  } finally {
    writes.stop();
  }
});

test("a milestone whose forecast may come sooner says so in its details with the words of the issue's finish, and its row never names that forecast as a certain day", async () => {
  const user = userEvent.setup();
  const view = renderWith(
    timelineRead([
      timelineTask("a", {
        estimate_minutes: 4 * 60,
        runs: [timelineRun("implement", -6, null, { result: "passed" })],
      }),
      timelineTask("b", { estimate_minutes: 4 * 60, needs: ["a"] }),
    ]),
    [milestone({ due_date: "2026-11-23", tasks: ["a", "b"] })]
  );
  try {
    const group = view.container.querySelector('[data-timeline-task="milestone:m1"]');
    if (group?.getAttribute("aria-expanded") !== "true") await openMilestone(view, user);
    const details =
      view.container.querySelector("[data-timeline-milestone-details]")?.textContent ?? "";
    expect(details).toMatch(/Its tasks point to [^.;]+ or sooner\./u);
    const facts =
      view.container.querySelector(
        '[data-timeline-task="milestone:m1"] [data-timeline-milestone-facts]'
      )?.textContent ?? "";
    expect(facts).toStartWith("Late: due ");
    expect(facts).not.toContain("Its tasks point to");
  } finally {
    view.unmount();
  }
});

test("the issue's finish waits for the first milestone list: while it is out the page names no finish and still draws the task rows", async () => {
  const out = Promise.withResolvers<MilestoneRead[]>();
  const read = spyOn(api, "getIssueMilestones").mockReturnValue(out.promise);
  const view = renderWith(timelineRead([timelineTask("a", { estimate_minutes: 60 })]), undefined);
  const later = TIMELINE_NOW + 5 * 24 * HOUR;
  try {
    await waitFor(() => expect(read).toHaveBeenCalled());
    expect(rowKeys(view)).toContain("a");
    expect(view.container.textContent).not.toContain("Expected to finish about");
    await act(async () =>
      out.resolve([
        milestone({
          expected_at: new Date(later).toISOString(),
          tasks: ["a"],
        } as Partial<MilestoneRead>),
      ])
    );
    await waitFor(() =>
      expect(view.container.textContent).toContain(`Expected to finish about ${day(later)}`)
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a refused due-day write over a read that landed while it was out leaves the day that read brought, also when the read after the refusal fails", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = issueMilestonesQuery(TIMELINE_KEY).queryKey;
  client.setQueryData(key, [milestone({ due_date: "2026-11-23" })]);
  const observer = new QueryObserver(client, {
    ...issueMilestonesQuery(TIMELINE_KEY),
    staleTime: 0,
  });
  const stopObserving = observer.subscribe(() => {});
  const answer = Promise.withResolvers<unknown>();
  const send = spyOn(api, "send").mockImplementation((() => answer.promise) as typeof api.send);
  const read = spyOn(api, "getIssueMilestones").mockResolvedValue([
    milestone({ due_date: "2026-11-28" }),
  ]);
  const shown = () =>
    laidOver(client, TIMELINE_KEY, client.getQueryData<MilestoneRead[]>(key))?.[0]?.due_date;
  try {
    await onFakeClock(async () => {
      writeMilestoneDue(
        client,
        { issueKey: TIMELINE_KEY, milestoneId: "m1", value: "2026-11-26" },
        "A"
      );
      expect(shown()).toBe("2026-11-26");
      refreshQueries(client, [{ discardData: true, exact: true, queryKey: key }]);
      await tick(31_000);
      expect(client.getQueryData<MilestoneRead[]>(key)?.[0]?.due_date).toBe("2026-11-28");
      expect(shown()).toBe("2026-11-26");
      read.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
      answer.reject(new ApiError(409, { code: "MILESTONE_INPUT", error: "refused" }));
      await tick(2_000);
      expect(
        writesOf(client)
          .rows()
          .map((row) => row.status)
      ).toEqual(["refused"]);
      expect(shown()).toBe("2026-11-28");
    });
  } finally {
    stopObserving();
    writesOf(client).clear();
    client.clear();
    send.mockRestore();
    read.mockRestore();
  }
});

async function discardedClear(outcome: "accepted" | "refused") {
  const writes = dueWrites("2026-11-23");
  try {
    writes.write("2026-11-26");
    await waitFor(() => expect(writes.statuses()).toEqual(["sending"]));
    writeMilestoneDue(
      writes.client,
      { issueKey: TIMELINE_KEY, milestoneId: "m1", value: null },
      "A"
    );
    const queued = writesOf(writes.client)
      .rows()
      .find((row) => row.status === "queued");
    if (queued === undefined) throw new Error("the clear is not waiting to send");
    expect(writes.shown()).toBeNull();
    expect(discardWrite(writesOf(writes.client), queued)).toBe(true);
    expect(writes.shown()).toBe("2026-11-26");
    if (outcome === "accepted") await writes.accept(0, "2026-11-26");
    else await writes.refuse(0);
    await waitFor(() =>
      expect(writes.statuses()).toEqual(outcome === "accepted" ? [] : ["refused"])
    );
    return writes.shown();
  } finally {
    writes.stop();
  }
}

test("a discarded clear behind a due-day write that is still sending shows that write's day, and keeps it once the write is accepted though the read after it fails", async () => {
  expect(await discardedClear("accepted")).toBe("2026-11-26");
});

test("a discarded clear behind a due-day write that is then refused shows the list's own day", async () => {
  expect(await discardedClear("refused")).toBe("2026-11-23");
});

test("a refused due-day write that is sent again by Retry shows its day while it is sent, and keeps it once it is accepted though the read after it fails", async () => {
  const writes = dueWrites("2026-11-23");
  try {
    writes.write("2026-11-26");
    await writes
      .answer(0)
      .then((held) => held.reject(new ApiError(403, { code: "FORBIDDEN", error: "refused" })));
    await waitFor(() => expect(writes.statuses()).toEqual(["refused"]));
    expect(writes.shown()).toBe("2026-11-23");
    const refused = writesOf(writes.client).rows()[0];
    if (refused === undefined) throw new Error("no refused write");
    writesOf(writes.client).retry(refused.id);
    await waitFor(() => expect(writes.statuses()).toEqual(["sending"]));
    expect(writes.shown()).toBe("2026-11-26");
    await writes.accept(1, "2026-11-26");
    await waitFor(() => expect(writes.statuses()).toEqual([]));
    expect(writes.shown()).toBe("2026-11-26");
  } finally {
    writes.stop();
  }
});
