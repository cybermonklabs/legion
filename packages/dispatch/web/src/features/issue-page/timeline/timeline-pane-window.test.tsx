import { afterEach, beforeAll, beforeEach, expect, setSystemTime, test } from "bun:test";
import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { Timeline } from "./Timeline";
import { DAY } from "./timeline-arithmetic";
import {
  hoursFromNow,
  TIMELINE_KEY,
  TIMELINE_NOW,
  timelineRead,
  timelineRun,
  timelineTask,
} from "./timeline-fixture";

const CHECKED = TIMELINE_NOW - 5 * DAY;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  setSystemTime(TIMELINE_NOW);
});

afterEach(() => {
  setSystemTime();
});

function milestone(extra: Partial<MilestoneRead> = {}): MilestoneRead {
  return {
    ask_details: [],
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    expected_at: hoursFromNow(47),
    expected_first_at: hoursFromNow(47),
    expected_set_at: hoursFromNow(-24),
    expected_set_by: { id: "architect", kind: "session" },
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
    updated_at: hoursFromNow(-24),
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

/** An issue due six days ago whose one task first ran ten days ago. */
const READ: IssueTimeline = timelineRead(
  [timelineTask("a", { runs: [timelineRun("implement", -240, -230)] })],
  { due_date: "2026-11-18" }
);

function pane(milestones: readonly MilestoneRead[], read: IssueTimeline = READ): RenderResult {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(issueTimelineQuery(TIMELINE_KEY).queryKey, read);
  client.setQueryData(issueMilestonesQuery(TIMELINE_KEY).queryKey, [...milestones]);
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Timeline checkedAt={CHECKED} compact issueKey={TIMELINE_KEY} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** The time of the axis's first tick. */
function firstTick(view: RenderResult): number {
  const ticks = [...view.container.querySelectorAll("[data-plan-tick]")].map((tick) =>
    Date.parse(tick.getAttribute("data-at") ?? "")
  );
  if (ticks.length === 0) throw new Error("the chart draws no axis");
  return Math.min(...ticks);
}

test("a pane's chart reaches from the first run, draws the last look and the due day without words of their own or a Show all button, scrolls its time sideways, and names the due day in red once the issue is late", () => {
  const view = pane([milestone()]);

  expect(firstTick(view)).toBeLessThan(TIMELINE_NOW - 9 * DAY);
  expect(view.container.querySelector("[data-plan-scroll]")).not.toBeNull();
  const head = view.container.querySelector("[data-plan-head]");
  expect(head?.querySelector("button, [data-plan-edge]")).toBeNull();
  expect(view.container.querySelector("[data-plan-checked]")?.getAttribute("data-at")).toBe(
    new Date(CHECKED).toISOString()
  );
  expect(view.container.querySelector("[data-plan-checked-words]")).toBeNull();
  expect(view.container.querySelector("[data-timeline-whole]")).toBeNull();
  const due = head?.querySelector("[data-plan-due]");
  expect(due?.textContent).toStartWith("Due ");
  expect(due?.classList.contains("text-page-failed")).toBe(true);
  expect(head?.querySelector("[data-plan-now]")?.textContent).toBe("Now");
  view.unmount();

  const early = pane(
    [milestone()],
    timelineRead([timelineTask("a", { runs: [timelineRun("implement", -240, -230)] })], {
      due_date: "2026-12-20",
    })
  );
  expect(early.container.querySelector("[data-plan-head] [data-plan-due]")).toBeNull();
  expect(early.container.querySelector("[data-plan-track] [data-plan-due]")).not.toBeNull();
});

test("a pane's chart of an issue without milestones keeps the last look on its time and draws its line", () => {
  const view = pane([]);

  expect(firstTick(view)).toBeLessThan(CHECKED);
  expect(view.container.querySelector("[data-plan-checked]")?.getAttribute("data-at")).toBe(
    new Date(CHECKED).toISOString()
  );
});

test("a pane's chart starts no reads of the issues its milestones wait on, which the issue page reads for their forecast", () => {
  const waiting = milestone({
    waits_for: { ...milestone().waits_for, issues: ["CORE-9"] },
  });
  const linkedReads = (compact: boolean) => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    client.setQueryData(issueTimelineQuery(TIMELINE_KEY).queryKey, READ);
    client.setQueryData(issueMilestonesQuery(TIMELINE_KEY).queryKey, [waiting]);
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <Timeline checkedAt={CHECKED} compact={compact} issueKey={TIMELINE_KEY} />
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const reads = client
      .getQueryCache()
      .findAll({ queryKey: issueTimelineQuery("CORE-9").queryKey }).length;
    view.unmount();
    client.clear();
    return reads;
  };
  expect(linkedReads(true)).toBe(0);
  expect(linkedReads(false)).toBe(1);
});
