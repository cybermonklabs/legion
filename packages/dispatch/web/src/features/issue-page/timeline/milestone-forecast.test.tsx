import { expect, spyOn, test } from "bun:test";
import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { api } from "../../../api/client";
import { issueTimelineQuery } from "../../../api/queries";
import { refreshQueries } from "../../../api/query-refresh";
import { HOUR, wallClock } from "../plan-filter/gantt-time";
import {
  milestoneForecasts,
  milestoneForecastWords,
  useMilestoneForecasts,
} from "./milestone-forecast";
import { hoursFromNow, TIMELINE_NOW, timelineRead, timelineTask } from "./timeline-fixture";

const CORE = "CORE-1";
const UTC = wallClock("UTC");

function forecastMilestone(extra: Partial<MilestoneRead> = {}): MilestoneRead {
  return {
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    expected_at: null,
    expected_first_at: null,
    expected_set_at: null,
    expected_set_by: null,
    id: "deliver",
    issues: [],
    issue_details: [],
    missing_tasks: [],
    name: "Deliver",
    omitted_issues: 0,
    order: 0,
    status: null,
    status_note: null,
    status_set_at: null,
    status_set_by: null,
    tasks: [],
    waits_for: { asks: [], issues: [], milestones: [], omitted_asks: 0, omitted_issues: 0 },
    ask_details: [],
    updated_at: hoursFromNow(-1),
    updated_by: { id: "architect", kind: "session" },
    ...extra,
  };
}

const forecastMember = (key: string): MilestoneRead["issue_details"][number] => ({
  closed_at: null,
  due_date: null,
  key,
  status: "in_progress",
  title: key,
});

function askForecast(
  milestones: readonly MilestoneRead[],
  timelines: Record<string, IssueTimeline> = {},
  other: Record<string, readonly MilestoneRead[]> = {}
) {
  return milestoneForecasts(
    CORE,
    milestones,
    TIMELINE_NOW,
    {
      timeline: (key) => timelines[key] ?? null,
      milestones: (key) => other[key] ?? null,
    },
    UTC
  );
}

function work(key: string, hours: number) {
  return timelineRead([timelineTask("finish", { estimate_minutes: hours * 60 })], {
    issue_key: key,
  });
}

function claimRead(measured: readonly number[]) {
  const done = measured.map((hours, index) => ({
    ended_at: hoursFromNow(-1),
    started_at: hoursFromNow(-1 - hours),
    state: "done" as const,
    step: index + 1,
  }));
  const claim = {
    state: "under_way" as const,
    steps: [
      ...done,
      { ended_at: hoursFromNow(-1), started_at: null, state: "done" as const, step: 6 },
      { ended_at: null, started_at: hoursFromNow(-1), state: "running" as const, step: 7 },
      { ended_at: null, started_at: null, state: "not started" as const, step: 8 },
    ],
  };
  const reading = { ...timelineTask("claim/build", { estimate_minutes: null }), claim };
  return timelineRead([reading], {
    issue_key: "OPS-7",
    estimate_ratio: { median: 9, project: "OPS", q25: 9, q75: 9, tasks: 5 },
  });
}

const withClaimMember = forecastMilestone({
  issues: ["OPS-7"],
  issue_details: [forecastMember("OPS-7")],
});

test("a claim forecast waits for three measured finishes and excludes a direct done", () => {
  for (const [hours, samples] of [
    [[2], 1],
    [[2, 3], 2],
  ] as const) {
    const forecast = askForecast([withClaimMember], { "OPS-7": claimRead(hours) }).get("deliver");
    expect(milestoneForecastWords(forecast)).toBe(
      `No forecast: ${samples} of 3 steps finished so far`
    );
  }
  expect(askForecast([withClaimMember], { "OPS-7": claimRead([2, 5, 10]) }).get("deliver")).toEqual(
    { at: TIMELINE_NOW + 9 * HOUR, late: false }
  );
});

test("ordinary claim steps use the median, less time already spent, without Legion’s ratio", () => {
  expect(
    askForecast([withClaimMember], { "OPS-7": claimRead([1, 3, 5, 10]) }).get("deliver")
  ).toEqual({ at: TIMELINE_NOW + 7 * HOUR, late: false });
});

test("a milestone takes the latest finish of its tasks, member issues, issue waits, and milestone waits", () => {
  const member = forecastMilestone({
    issues: ["OPS-2", "OPS-8"],
    issue_details: [
      forecastMember("OPS-2"),
      { ...forecastMember("OPS-8"), closed_at: hoursFromNow(-24), status: "done" },
    ],
    tasks: ["finish"],
    waits_for: {
      asks: [],
      issues: ["OPS-3"],
      milestones: ["prepare", "OPS-4/rollout"],
      omitted_asks: 0,
      omitted_issues: 0,
    },
    expected_at: hoursFromNow(100),
  });
  const prepare = forecastMilestone({
    id: "prepare",
    issues: ["OPS-5"],
    issue_details: [forecastMember("OPS-5")],
  });
  const rollout = forecastMilestone({
    id: "rollout",
    waits_for: { asks: [], issues: ["OPS-6"], milestones: [], omitted_asks: 0, omitted_issues: 0 },
  });
  for (const latest of [CORE, "OPS-2", "OPS-3", "OPS-5", "OPS-6"]) {
    const keys = [CORE, "OPS-2", "OPS-3", "OPS-5", "OPS-6"];
    const timelines = Object.fromEntries(
      keys.map((key) => [key, work(key, key === latest ? 5 : 2)])
    );
    expect(
      askForecast([member, prepare], timelines, { "OPS-4": [rollout] }).get("deliver")
    ).toEqual({ at: TIMELINE_NOW + 5 * HOUR, late: false });
  }
});

test("the first linked issue without a finish supplies the reason", () => {
  const milestone = forecastMilestone({
    issues: ["OPS-1", "OPS-2"],
    issue_details: [forecastMember("OPS-1"), forecastMember("OPS-2")],
    waits_for: { asks: [], issues: ["OPS-3"], milestones: [], omitted_asks: 0, omitted_issues: 0 },
  });
  const forecast = askForecast([milestone], {
    "OPS-1": timelineRead([], { issue_key: "OPS-1" }),
    "OPS-2": work("OPS-2", 4),
    "OPS-3": timelineRead([], { issue_key: "OPS-3" }),
  }).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe("No forecast: OPS-1 has no steps yet");
});

test("a hidden link only contributes a count and never produces a read", () => {
  const attempted: string[] = [];
  const forecast = milestoneForecasts(
    CORE,
    [forecastMilestone({ omitted_issues: 2 })],
    TIMELINE_NOW,
    {
      timeline: (key) => {
        attempted.push(key);
        return null;
      },
      milestones: (key) => {
        attempted.push(key);
        return null;
      },
    },
    UTC
  ).get("deliver");
  expect(attempted).toEqual([]);
  expect(milestoneForecastWords(forecast)).toBe(
    "No forecast: 2 linked issues or milestones hidden"
  );
});

test("a cycle of milestone waits has no forecast", () => {
  const waits = (id: string): MilestoneRead["waits_for"] => ({
    asks: [],
    issues: [],
    milestones: [id],
    omitted_asks: 0,
    omitted_issues: 0,
  });
  const forecast = askForecast(
    [forecastMilestone({ waits_for: waits("OPS-4/rollout") })],
    {},
    { "OPS-4": [forecastMilestone({ id: "rollout", waits_for: waits(`${CORE}/deliver`) })] }
  ).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe("No forecast: milestones wait for each other");
});

test("a measured Legion estimate keeps its ratio and only a finish after the due day is late", () => {
  const deadline = forecastMilestone({ tasks: ["finish"], due_date: "2026-11-24" });
  function forRatio(ratio: number) {
    return timelineRead([timelineTask("finish", { estimate_minutes: 120 })], {
      estimate_ratio: { median: ratio, project: "CORE", q25: ratio, q75: ratio, tasks: 5 },
    });
  }
  for (const [ratio, hours, late] of [
    [2, 4, false],
    [3, 6, true],
  ] as const) {
    expect(askForecast([deadline], { [CORE]: forRatio(ratio) }).get("deliver")).toEqual({
      at: TIMELINE_NOW + hours * HOUR,
      late,
    });
  }
  expect(
    milestoneForecastWords({ at: Date.parse("2026-01-05T12:00:00Z"), late: false }, "UTC")
  ).toBe("At the speed so far: Mon 5 Jan");
});

test("twelve linked timelines use at most four requests at a time and reuse the cache until a timeline refresh", async () => {
  const members = Array.from({ length: 12 }, (_, i) => forecastMember(`OPS-${i + 1}`));
  const active = forecastMilestone({
    issues: members.map(({ key }) => key),
    issue_details: members,
  });
  const closed = forecastMilestone({
    done_at: hoursFromNow(-1),
    id: "closed",
    issues: ["OPS-99"],
    issue_details: [forecastMember("OPS-99")],
  });
  const offScreen = forecastMilestone({
    id: "off",
    issues: ["OPS-98"],
    issue_details: [forecastMember("OPS-98")],
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const inflight = new Map<string, { readonly resolve: (value: IssueTimeline) => void }>();
  let peak = 0;
  const read = spyOn(api, "getIssueTimeline").mockImplementation((key) => {
    const held = Promise.withResolvers<IssueTimeline>();
    inflight.set(key, held);
    peak = Math.max(peak, inflight.size);
    return held.promise.finally(() => inflight.delete(key));
  });
  function Row({ now }: { readonly now: number }) {
    const result = useMilestoneForecasts(
      CORE,
      [active, closed, offScreen],
      now,
      new Set(["deliver", "closed"])
    );
    return <output>{milestoneForecastWords(result.get("deliver"), "UTC")}</output>;
  }
  const page = (now: number) => (
    <QueryClientProvider client={client}>
      <Row now={now} />
      <Row now={now} />
    </QueryClientProvider>
  );
  async function settleWave(count: number) {
    await waitFor(() => expect(read).toHaveBeenCalledTimes(count));
    const wave = [...inflight];
    expect(wave).toHaveLength(4);
    await act(async () => {
      for (const [key, held] of wave) held.resolve(work(key, 2));
    });
  }
  const view = render(page(TIMELINE_NOW));
  try {
    for (const count of [4, 8, 12]) await settleWave(count);
    await waitFor(() =>
      expect(view.getAllByText("At the speed so far: Tue 24 Nov")).toHaveLength(2)
    );
    expect(peak).toBe(4);
    expect(read.mock.calls.map(([key]) => key).sort()).toEqual(
      members.map(({ key }) => key).sort()
    );

    view.rerender(page(TIMELINE_NOW + HOUR));
    expect(read).toHaveBeenCalledTimes(12);
    const eventTarget = { exact: true, queryKey: issueTimelineQuery("OPS-5").queryKey };
    act(() => refreshQueries(client, [eventTarget]));
    await waitFor(() => expect(read).toHaveBeenCalledTimes(13), { timeout: 2000 });
    expect([...inflight.keys()]).toEqual(["OPS-5"]);
    await act(async () => inflight.get("OPS-5")?.resolve(work("OPS-5", 7)));
    await waitFor(() =>
      expect(view.getAllByText("At the speed so far: Wed 25 Nov")).toHaveLength(2)
    );
    expect(read).toHaveBeenCalledTimes(13);
  } finally {
    view.unmount();
    client.clear();
    read.mockRestore();
  }
});

test("a queued timeline stops being requested when its only milestone disappears", async () => {
  const members = Array.from({ length: 7 }, (_, i) => forecastMember(`OPS-${i + 1}`));
  const active = forecastMilestone({
    issues: members.map(({ key }) => key),
    issue_details: members,
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const pending = Promise.withResolvers<IssueTimeline>();
  const read = spyOn(api, "getIssueTimeline").mockReturnValue(pending.promise);
  function Row({ visible }: { readonly visible: boolean }) {
    useMilestoneForecasts(CORE, [active], TIMELINE_NOW, new Set(visible ? ["deliver"] : []));
    return null;
  }
  const page = (visible: boolean) => (
    <QueryClientProvider client={client}>
      <Row visible={visible} />
    </QueryClientProvider>
  );
  const view = render(page(true));
  try {
    await waitFor(() => expect(read).toHaveBeenCalledTimes(4));
    view.rerender(page(false));
    await act(async () => pending.resolve(work("OPS-1", 2)));
    expect(read).toHaveBeenCalledTimes(4);
  } finally {
    view.unmount();
    client.clear();
    read.mockRestore();
  }
});
