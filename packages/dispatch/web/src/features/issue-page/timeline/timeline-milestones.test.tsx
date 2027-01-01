import { afterEach, beforeAll, beforeEach, expect, setSystemTime, spyOn, test } from "bun:test";
import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { api } from "../../../api/client";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { useKeymapScope } from "../../shell/keymap";
import { Timeline } from "./Timeline";
import { TIMELINE_KEY, TIMELINE_NOW, timelineRead, timelineTask } from "./timeline-fixture";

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

function renderWith(read: IssueTimeline, milestones: readonly MilestoneRead[] | undefined) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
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

test("a milestone is a group row at the top that holds its tasks, says first that it is late, and opens to its tasks, hours and who set its due day", async () => {
  const user = userEvent.setup();
  const view = renderWith(timelineRead(TASKS), [
    milestone({
      due_date: "2026-11-24",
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
    const due = day(Date.parse("2026-11-24T12:00:00"));
    expect(facts?.textContent).toBe(`Late: due ${due}. Expected ${day(TIMELINE_NOW + 20 * HOUR)}.`);
    expect(facts?.querySelector(".text-page-failed")?.textContent).toBe(`Late: due ${due}.`);
    expect(view.container.querySelector("[data-timeline-milestone-due]")).not.toBeNull();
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
  } finally {
    view.unmount();
  }
});

test("a milestone with no due day draws no diamond and says so first, and a page without milestones draws its tasks as before", () => {
  const view = renderWith(timelineRead(TASKS), [milestone({ tasks: ["c"] })]);
  try {
    expect(view.container.querySelector("[data-timeline-milestone-due]")).toBeNull();
    expect(view.container.querySelector("[data-timeline-milestone-facts]")?.textContent).toBe(
      `No due day. Expected ${day(TIMELINE_NOW + 11 * HOUR)}.`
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
