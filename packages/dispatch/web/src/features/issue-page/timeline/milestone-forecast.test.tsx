import { expect, spyOn, test } from "bun:test";
import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { ApiError, api } from "../../../api/client";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { refreshQueries } from "../../../api/query-refresh";
import { HOUR, wallClock } from "../plan-filter/gantt-time";
import {
  milestoneForecasts,
  milestoneForecastWords,
  useMilestoneForecasts,
} from "./milestone-forecast";
import {
  childIssue,
  childTask,
  hoursFromNow,
  measuredTimelineTasks,
  TIMELINE_NOW,
  timelineRead,
  timelineTask,
} from "./timeline-fixture";

const CORE = "CORE-1";
const UTC = wallClock("UTC");

function forecastWaits(
  extra: Partial<MilestoneRead["waits_for"]> = {}
): MilestoneRead["waits_for"] {
  return {
    asks: [],
    issues: [],
    milestone_details: [],
    milestones: [],
    omitted_asks: 0,
    omitted_issues: 0,
    omitted_milestones: 0,
    ...extra,
  };
}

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
    waits_for: forecastWaits(),
    waits_until: null,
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
  started_at: null,
  status: "in_progress",
  title: key,
});

function askForecast(
  milestones: readonly MilestoneRead[],
  timelines: Record<string, IssueTimeline | null> = {},
  other: Record<string, readonly MilestoneRead[] | null> = {}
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

function work(key: string, hours: number, measured = [hours, hours, hours]) {
  return timelineRead([timelineTask("finish"), ...measuredTimelineTasks(measured)], {
    issue_key: key,
  });
}

function claimRead(measured: readonly number[]) {
  const done = measured.map((hours, index) => ({
    ended_at: hoursFromNow(-1),
    name: `Measured step ${index + 1}`,
    started_at: hoursFromNow(-1 - hours),
    state: "done" as const,
    step: index + 1,
  }));
  const claim = {
    started_at: hoursFromNow(-30),
    state: "under_way" as const,
    steps: [
      ...done,
      {
        ended_at: hoursFromNow(-1),
        name: "Done directly",
        started_at: null,
        state: "done" as const,
        step: 6,
      },
      {
        ended_at: null,
        name: "Started",
        started_at: hoursFromNow(-1),
        state: "running" as const,
        step: 7,
      },
      {
        ended_at: null,
        name: "Not started",
        started_at: null,
        state: "not started" as const,
        step: 8,
      },
    ],
    task_id: "build",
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

test("Legion estimates do not supply a speed when no finished tasks were measured", () => {
  const own = forecastMilestone({ tasks: ["finish"] });
  const timeline = {
    ...timelineRead([timelineTask("finish", { estimate_minutes: 120 })]),
    estimate_ratio: { median: 3, project: "CORE", q25: 2, q75: 4, tasks: 10 },
  };
  expect(milestoneForecastWords(askForecast([own], { [CORE]: timeline }).get("deliver"))).toBe(
    "No forecast: 0 of 3 steps finished so far"
  );
});

test.each(["timeline", "milestones"] as const)(
  "a linked %s read retries a transient failure and shows the forecast",
  async (kind) => {
    const client = new QueryClient();
    const key = "OPS-1";
    const active =
      kind === "timeline"
        ? forecastMilestone({ issues: [key], issue_details: [forecastMember(key)] })
        : forecastMilestone({ waits_for: forecastWaits({ milestones: [`${key}/deliver`] }) });
    const busy = new ApiError(503, { code: "DATABASE_BUSY", error: "Try again" });
    if (kind === "milestones") client.setQueryData(issueTimelineQuery(key).queryKey, work(key, 2));
    const read =
      kind === "timeline"
        ? spyOn(api, "getIssueTimeline").mockRejectedValueOnce(busy).mockResolvedValue(work(key, 2))
        : spyOn(api, "getIssueMilestones")
            .mockRejectedValueOnce(busy)
            .mockResolvedValue([forecastMilestone({ tasks: ["finish"] })]);
    function Row() {
      const forecast = useMilestoneForecasts(CORE, [active], TIMELINE_NOW).get("deliver");
      return <output>{milestoneForecastWords(forecast, "UTC")}</output>;
    }
    const view = render(
      <QueryClientProvider client={client}>
        <Row />
      </QueryClientProvider>
    );
    try {
      expect(
        await view.findByText("At the speed so far: Tue 24 Nov", {}, { timeout: 2500 })
      ).toBeDefined();
      expect(read).toHaveBeenCalledTimes(2);
    } finally {
      view.unmount();
      client.clear();
      read.mockRestore();
    }
  }
);

test("a milestone takes the latest finish of its tasks, member issues, issue waits, and milestone waits", () => {
  const member = forecastMilestone({
    issues: ["OPS-2", "OPS-8"],
    issue_details: [
      forecastMember("OPS-2"),
      { ...forecastMember("OPS-8"), closed_at: hoursFromNow(-24), status: "done" },
    ],
    tasks: ["finish"],
    waits_for: forecastWaits({ issues: ["OPS-3"], milestones: ["prepare", "OPS-4/rollout"] }),
    expected_at: hoursFromNow(100),
  });
  const prepare = forecastMilestone({
    id: "prepare",
    issues: ["OPS-5"],
    issue_details: [forecastMember("OPS-5")],
  });
  const rollout = forecastMilestone({
    id: "rollout",
    waits_for: forecastWaits({ issues: ["OPS-6"] }),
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

test("linked issues without steps contribute a count alongside a dated member", () => {
  const milestone = forecastMilestone({
    issues: ["OPS-1", "OPS-2"],
    issue_details: [forecastMember("OPS-1"), forecastMember("OPS-2")],
    waits_for: forecastWaits({ issues: ["OPS-3"] }),
  });
  const forecast = askForecast([milestone], {
    "OPS-1": timelineRead([], { issue_key: "OPS-1" }),
    "OPS-2": work("OPS-2", 4),
    "OPS-3": timelineRead([], { issue_key: "OPS-3" }),
  }).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe(
    "Not before Tue 24 Nov. 2 linked issues have no forecast"
  );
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

test("hidden links count alongside visible dated work without producing any reads of their own", () => {
  const attempted: string[] = [];
  const active = forecastMilestone({ tasks: ["finish"], omitted_issues: 2 });
  const forecast = milestoneForecasts(
    CORE,
    [active],
    TIMELINE_NOW,
    {
      timeline: (key) => {
        attempted.push(key);
        return work(key, 2);
      },
      milestones: (key) => {
        attempted.push(key);
        return null;
      },
    },
    UTC
  ).get("deliver");
  expect(attempted).toEqual([CORE]);
  expect(milestoneForecastWords(forecast)).toBe(
    "Not before Tue 24 Nov. 2 linked issues or milestones hidden"
  );
});

test.each([
  [
    forecastMilestone({ tasks: ["finish"], issues: ["OPS-1"] }),
    { "OPS-1": null },
    {},
    "1 linked issue unavailable",
  ],
  [
    forecastMilestone({
      tasks: ["finish"],
      waits_for: forecastWaits({ milestones: ["OPS-1/prepare"] }),
    }),
    {},
    { "OPS-1": null },
    "1 linked milestone unavailable",
  ],
  [
    forecastMilestone({
      tasks: ["finish"],
      waits_for: forecastWaits({ milestones: ["OPS-1/prepare"] }),
    }),
    {},
    { "OPS-1": [] },
    "1 required milestone missing",
  ],
  [
    forecastMilestone({
      tasks: ["finish"],
      waits_for: forecastWaits({
        milestones: ["OPS-1/prepare"],
        milestone_details: [
          {
            ref: "OPS-1/prepare",
            id: "prepare",
            name: null,
            issue_key: "OPS-1",
            issue_title: "Preparation",
            issue_status: "in_progress",
            issue_closed_at: null,
            missing: true,
            done_at: null,
            status: null,
            expected_at: null,
            due_date: null,
          },
        ],
      }),
    }),
    {},
    {},
    "1 required milestone missing",
  ],
] as const)(
  "an unavailable or missing dependency keeps the known date %#",
  (active, timelines, roster, words) => {
    const forecast = askForecast([active], { ...timelines, [CORE]: work(CORE, 2) }, roster).get(
      "deliver"
    );
    expect(milestoneForecastWords(forecast)).toBe(`Not before Tue 24 Nov. ${words}`);
  }
);

test("a cycle of milestone waits has no forecast", () => {
  const waits = (id: string) => forecastWaits({ milestones: [id] });
  const forecast = askForecast(
    [forecastMilestone({ tasks: ["finish"], waits_for: waits("OPS-4/rollout") })],
    { [CORE]: work(CORE, 2) },
    { "OPS-4": [forecastMilestone({ id: "rollout", waits_for: waits(`${CORE}/deliver`) })] }
  ).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe("No forecast: milestones need each other");
});

test("an empty prerequisite contributes a count while a completed one contributes no delay", () => {
  const milestone = forecastMilestone({
    tasks: ["finish"],
    waits_for: forecastWaits({ milestones: ["OPS-4/rollout"] }),
  });
  const target = forecastMilestone({ id: "rollout", name: "Rollout" });
  function forecast(rollout: MilestoneRead) {
    return askForecast([milestone], { [CORE]: work(CORE, 2) }, { "OPS-4": [rollout] }).get(
      "deliver"
    );
  }
  expect(milestoneForecastWords(forecast(target))).toBe(
    "Not before Tue 24 Nov. 1 linked milestone has no forecast"
  );
  expect(forecast({ ...target, done_at: hoursFromNow(-1) })).toEqual({
    at: TIMELINE_NOW + 2 * HOUR,
    late: false,
  });
});

test("a removed wait in an issue that has since closed does not hold the forecast", () => {
  const waits = forecastWaits({
    milestones: ["OPS-4/rollout"],
    milestone_details: [
      {
        due_date: null,
        expected_at: null,
        id: "rollout",
        issue_key: "OPS-4",
        issue_title: "Rollout issue",
        name: null,
        ref: "OPS-4/rollout",
        status: null,
        missing: true,
        done_at: null,
        issue_closed_at: hoursFromNow(-1),
        issue_status: "done",
      },
    ],
  });
  const milestone = forecastMilestone({ tasks: ["finish"], waits_for: waits });
  expect(askForecast([milestone], { [CORE]: work(CORE, 2) }).get("deliver")).toEqual({
    at: TIMELINE_NOW + 2 * HOUR,
    late: false,
  });
});

test("an uncertain finish for one part does not hide a different part that will finish late", () => {
  const milestone = forecastMilestone({
    due_date: "2026-11-24",
    issues: ["OPS-1"],
    issue_details: [forecastMember("OPS-1")],
    tasks: ["finish"],
  });
  const uncertain = { ...work(CORE, 2), omitted_folded_agent_spans: 1 };
  expect(
    askForecast([milestone], { [CORE]: uncertain, "OPS-1": work("OPS-1", 6) }).get("deliver")
  ).toEqual({
    at: TIMELINE_NOW + 6 * HOUR,
    late: true,
  });
});

test("a Legion forecast uses measured task durations to compare its finish with the due day", () => {
  const deadline = forecastMilestone({ tasks: ["finish"], due_date: "2026-11-24" });
  for (const [hours, late] of [
    [4, false],
    [6, true],
  ] as const) {
    const timeline = {
      ...work(CORE, hours, [hours + 3, hours - 1, hours]),
      estimate_ratio: { median: 9, project: "CORE", q25: 8, q75: 10, tasks: 5 },
    };
    expect(askForecast([deadline], { [CORE]: timeline }).get("deliver")).toEqual({
      at: TIMELINE_NOW + hours * HOUR,
      late,
    });
  }
  const measured = work(CORE, 2, [2, 5]);
  const timeline = {
    ...measured,
    tasks: [...measured.tasks, timelineTask("done-directly", { done_at: hoursFromNow(-1) })],
  };
  expect(milestoneForecastWords(askForecast([deadline], { [CORE]: timeline }).get("deliver"))).toBe(
    "No forecast: 2 of 3 steps finished so far"
  );
  expect(
    milestoneForecastWords({ at: Date.parse("2026-01-05T12:00:00Z"), late: false }, "UTC")
  ).toBe("At the speed so far: Mon 5 Jan");
});

test("a finish shown as or sooner is uncolored after the due day", () => {
  const deadline = forecastMilestone({ tasks: ["finish"], due_date: "2026-11-24" });
  const uncertain = { ...work(CORE, 6), omitted_folded_agent_spans: 1 };
  const forecast = askForecast([deadline], { [CORE]: uncertain }).get("deliver");
  expect(forecast).toEqual({ at: TIMELINE_NOW + 6 * HOUR, late: false, sooner: true });
  expect(milestoneForecastWords(forecast, "UTC")).toBe("At the speed so far: Wed 25 Nov or sooner");
});

test("an or-sooner estimate is late when other dated work already passes the due day", () => {
  const active = forecastMilestone({
    tasks: ["finish"],
    issues: ["OPS-1"],
    due_date: "2026-11-24",
  });
  const forecast = askForecast([active], {
    [CORE]: work(CORE, 6),
    "OPS-1": { ...work("OPS-1", 8), omitted_folded_agent_spans: 1 },
  }).get("deliver");
  expect(forecast).toEqual({ at: TIMELINE_NOW + 8 * HOUR, late: true, sooner: true });
  expect(milestoneForecastWords(forecast, "UTC")).toBe("At the speed so far: Wed 25 Nov or sooner");
});

test("an or-sooner estimate cannot become a late earliest day because a task was omitted", () => {
  const deadline = forecastMilestone({ tasks: ["finish", "outside"], due_date: "2026-11-24" });
  const uncertain = { ...work(CORE, 6), omitted_folded_agent_spans: 1, omitted_tasks: 1 };
  const forecast = askForecast([deadline], { [CORE]: uncertain }).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe("No forecast: some work times are unknown");
});

test("a later or-sooner estimate cannot displace the known earliest day of other work", () => {
  const active = forecastMilestone({
    tasks: ["finish"],
    issues: ["OPS-1"],
    issue_details: [forecastMember("OPS-1")],
    due_date: "2026-11-24",
  });
  const forecast = askForecast([active], {
    [CORE]: { ...work(CORE, 6), omitted_folded_agent_spans: 1 },
    "OPS-1": { ...work("OPS-1", 2), omitted_tasks: 1 },
  }).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe("Not before Tue 24 Nov. 1 task left out");
  expect(forecast).toMatchObject({ at: TIMELINE_NOW + 2 * HOUR, late: false });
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

test("a forecast refresh keeps Dispatch’s background read purpose through the limiter", async () => {
  const client = new QueryClient();
  const active = forecastMilestone({ issues: ["OPS-1"], issue_details: [forecastMember("OPS-1")] });
  const purposes: (string | null)[] = [];
  const fetch = spyOn(globalThis, "fetch").mockImplementation((async (_path, init) => {
    purposes.push(new Headers(init?.headers).get("Dispatch-Web-Read"));
    return Response.json({ timeline: work("OPS-1", 1) });
  }) as typeof globalThis.fetch);
  function Row() {
    const forecast = useMilestoneForecasts(CORE, [active], TIMELINE_NOW).get("deliver");
    return <output>{milestoneForecastWords(forecast, "UTC")}</output>;
  }
  const view = render(
    <QueryClientProvider client={client}>
      <Row />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(view.getByText("At the speed so far: Tue 24 Nov")).toBeDefined());
    expect(purposes).toHaveLength(1);
    act(() =>
      refreshQueries(client, [{ exact: true, queryKey: issueTimelineQuery("OPS-1").queryKey }])
    );
    await waitFor(() => expect(purposes).toHaveLength(2), { timeout: 2000 });
    expect(purposes[1]).toBe("background");
  } finally {
    view.unmount();
    client.clear();
    fetch.mockRestore();
  }
});

test("hiding a forecast aborts the actual HTTP reads so another forecast starts immediately", async () => {
  const client = new QueryClient();
  const members = Array.from({ length: 7 }, (_, i) => forecastMember(`OPS-${i + 1}`));
  const active = forecastMilestone({
    issues: members.map(({ key }) => key),
    issue_details: members,
  });
  const next = forecastMilestone({
    id: "next",
    issues: ["OPS-8"],
    issue_details: [forecastMember("OPS-8")],
  });
  const seen: { pathname: string; signal: AbortSignal | null | undefined }[] = [];
  const held = Promise.withResolvers<void>();
  const fetch = spyOn(globalThis, "fetch").mockImplementation((async (path, init) => {
    const { pathname } = new URL(String(path), "https://dispatch.example.test");
    const signal = init?.signal;
    seen.push({ pathname, signal });
    const aborted = Promise.withResolvers<void>();
    const abort = () => aborted.reject(signal?.reason);
    signal?.addEventListener("abort", abort, { once: true });
    try {
      await Promise.race([held.promise, aborted.promise]);
      return Response.json({ timeline: work("OPS-8", 1) });
    } finally {
      signal?.removeEventListener("abort", abort);
    }
  }) as typeof globalThis.fetch);
  function Row({ visible }: { readonly visible: string }) {
    useMilestoneForecasts(CORE, [active, next], TIMELINE_NOW, new Set([visible]));
    return null;
  }
  const page = (visible: string) => (
    <QueryClientProvider client={client}>
      <Row visible={visible} />
    </QueryClientProvider>
  );
  const view = render(page("deliver"));
  try {
    await waitFor(() => expect(seen).toHaveLength(4));
    view.rerender(page("next"));
    await waitFor(
      () =>
        expect(seen.slice(0, 4).map(({ signal }) => signal?.aborted)).toEqual([
          true,
          true,
          true,
          true,
        ]),
      { timeout: 1000 }
    );
    await waitFor(
      () => expect(seen.slice(4).map(({ pathname }) => pathname)).toEqual(["/api/v2/issues/OPS-8"]),
      { timeout: 1000 }
    );
  } finally {
    view.unmount();
    await act(async () => held.resolve());
    client.clear();
    fetch.mockRestore();
  }
});

test.each([403, 404, 503])(
  "showing a forecast again uses the retry policy for status %i",
  async (status) => {
    const client = new QueryClient();
    const key = "OPS-1";
    const active = forecastMilestone({ issues: [key], issue_details: [forecastMember(key)] });
    const failure = new ApiError(status, { code: "READ_FAILED", error: "Unavailable" });
    const read = spyOn(api, "getIssueTimeline").mockRejectedValueOnce(failure);
    if (status === 503) read.mockRejectedValueOnce(failure).mockRejectedValueOnce(failure);
    read.mockResolvedValue(work(key, 2));
    function Row({ show }: { readonly show: boolean }) {
      const forecast = useMilestoneForecasts(CORE, show ? [active] : [], TIMELINE_NOW).get(
        "deliver"
      );
      return <output>{milestoneForecastWords(forecast, "UTC")}</output>;
    }
    const page = (show: boolean) => (
      <QueryClientProvider client={client}>
        <Row show={show} />
      </QueryClientProvider>
    );
    const view = render(page(true));
    try {
      await view.findByText("No forecast: 1 linked issue unavailable", {}, { timeout: 2500 });
      view.rerender(page(false));
      view.rerender(page(true));
      if (status === 503) {
        expect(await view.findByText("At the speed so far: Tue 24 Nov")).toBeDefined();
        expect(read).toHaveBeenCalledTimes(4);
        return;
      }
      await act(async () => {});
      expect(read).toHaveBeenCalledTimes(1);
      view.rerender(page(false));
      const queryKey = issueTimelineQuery(key).queryKey;
      act(() => refreshQueries(client, [{ exact: true, queryKey }]));
      expect(client.getQueryState(queryKey)?.isInvalidated).toBe(true);
      view.rerender(page(true));
      await waitFor(() => expect(read).toHaveBeenCalledTimes(2), { timeout: 1000 });
      await waitFor(() => expect(view.getByText("At the speed so far: Tue 24 Nov")).toBeDefined());
    } finally {
      view.unmount();
      client.clear();
      read.mockRestore();
    }
  }
);

test("another timeline observer cannot bypass the shared four-read limit", async () => {
  const members = Array.from({ length: 5 }, (_, i) => forecastMember(`OPS-${i + 1}`));
  const active = forecastMilestone({
    issues: members.map(({ key }) => key),
    issue_details: members,
  });
  const client = new QueryClient();
  const fifth = issueTimelineQuery("OPS-5");
  client.setQueryData(fifth.queryKey, work("OPS-5", 2));
  const held = Promise.withResolvers<IssueTimeline>();
  const read = spyOn(api, "getIssueTimeline").mockReturnValue(held.promise);
  function Forecast() {
    useMilestoneForecasts(CORE, [active], TIMELINE_NOW);
    return null;
  }
  function Timeline() {
    useQuery({ ...fifth, enabled: false });
    return null;
  }
  const page = (normal: boolean) => (
    <QueryClientProvider client={client}>
      <Forecast />
      {normal && <Timeline />}
    </QueryClientProvider>
  );
  const view = render(page(false));
  try {
    await waitFor(() => expect(read).toHaveBeenCalledTimes(4));
    view.rerender(page(true));
    await act(async () => refreshQueries(client, [{ exact: true, queryKey: fifth.queryKey }]));
    await waitFor(() => expect(client.getQueryState(fifth.queryKey)?.fetchStatus).toBe("fetching"));
    expect(read).toHaveBeenCalledTimes(4);
    await act(async () => held.resolve(work("OPS-5", 2)));
    await waitFor(() =>
      expect(read.mock.calls.map(([key]) => key)).toEqual([
        "OPS-1",
        "OPS-2",
        "OPS-3",
        "OPS-4",
        "OPS-5",
      ])
    );
  } finally {
    view.unmount();
    await act(async () => held.resolve(work("OPS-5", 2)));
    client.clear();
    read.mockRestore();
  }
});

test("forecasts observe a timeline the priority table reads and preserve its retries", async () => {
  const client = new QueryClient();
  const own = forecastMilestone({ tasks: ["finish"] });
  const linked = forecastMilestone({ issues: [CORE], issue_details: [forecastMember(CORE)] });
  const read = spyOn(api, "getIssueTimeline")
    .mockRejectedValueOnce(new Error("temporarily unavailable"))
    .mockResolvedValue(work(CORE, 2));

  function Page({ tableReady }: { readonly tableReady: boolean }) {
    const timeline = useQuery({
      ...issueTimelineQuery(CORE),
      enabled: tableReady,
      retry: 1,
      retryDelay: 0,
    });
    const reads = { timelines: new Map([[CORE, timeline]]), milestones: new Map() };
    const ownForecast = useMilestoneForecasts(CORE, [own], TIMELINE_NOW, undefined, reads);
    const linkedForecast = useMilestoneForecasts("OPS-1", [linked], TIMELINE_NOW, undefined, reads);
    return (
      <>
        <output>{milestoneForecastWords(ownForecast.get("deliver"), "UTC")}</output>
        <output>{milestoneForecastWords(linkedForecast.get("deliver"), "UTC")}</output>
      </>
    );
  }

  const page = (tableReady: boolean) => (
    <QueryClientProvider client={client}>
      <Page tableReady={tableReady} />
    </QueryClientProvider>
  );
  const view = render(page(false));
  try {
    await act(async () => {});
    expect(read).not.toHaveBeenCalled();
    view.rerender(page(true));
    await waitFor(() =>
      expect(view.getAllByText("At the speed so far: Tue 24 Nov")).toHaveLength(2)
    );
    expect(read).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    client.clear();
    read.mockRestore();
  }
});

test("a linked forecast preserves the priority table's milestone read retry on mount", async () => {
  const client = new QueryClient();
  const key = "OPS-1";
  const linked = forecastMilestone({
    waits_for: forecastWaits({ milestones: [`${key}/deliver`] }),
  });
  const read = spyOn(api, "getIssueMilestones")
    .mockRejectedValueOnce(new Error("temporarily unavailable"))
    .mockResolvedValue([forecastMilestone({ tasks: ["finish"] })]);
  client.setQueryData(issueTimelineQuery(key).queryKey, work(key, 2));

  function Forecast({ roster }: { roster: ReturnType<typeof useRoster> }) {
    const reads = { timelines: new Map(), milestones: new Map([[key, roster]]) };
    const forecast = useMilestoneForecasts(CORE, [linked], TIMELINE_NOW, undefined, reads).get(
      "deliver"
    );
    return <output>{milestoneForecastWords(forecast, "UTC")}</output>;
  }
  function useRoster() {
    return useQuery({ ...issueMilestonesQuery(key), retry: 1, retryDelay: 0 });
  }
  function Page() {
    const roster = useRoster();
    return (
      <>
        <Forecast roster={roster} />
        <output>
          {roster.isError ? "Could not read milestones" : roster.data && "Milestones read"}
        </output>
      </>
    );
  }
  const view = render(
    <QueryClientProvider client={client}>
      <Page />
    </QueryClientProvider>
  );
  try {
    expect(await view.findByText("Milestones read")).toBeDefined();
    expect(await view.findByText("At the speed so far: Tue 24 Nov")).toBeDefined();
    expect(read.mock.calls.map(([issue]) => issue)).toEqual([key, key]);
  } finally {
    view.unmount();
    client.clear();
    read.mockRestore();
  }
});

test("a whole member issue gives a bound on its dated work and counts its open child", () => {
  const active = forecastMilestone({ issues: ["OPS-1"], issue_details: [forecastMember("OPS-1")] });
  const timeline = {
    ...work("OPS-1", 2),
    child_issues: [childIssue("OPS-2", "todo", { parent: "OPS-1" })],
  };
  const forecast = askForecast([active], { "OPS-1": timeline }).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe(
    "Not before Tue 24 Nov. 1 open child issue has no forecast"
  );
});

test.each([
  [2, 4],
  [4, 2],
] as const)(
  "a child with a whole-issue forecast through a prerequisite is not counted as undated (%i, %i)",
  (parentHours, childHours) => {
    const active = forecastMilestone({
      issues: ["OPS-1"],
      waits_for: forecastWaits({ milestones: ["before"] }),
    });
    const before = forecastMilestone({ id: "before", issues: ["OPS-2"] });
    const parent = {
      ...work("OPS-1", parentHours),
      child_issues: [childIssue("OPS-2", "in_progress", { parent: "OPS-1" })],
    };
    const forecasts = askForecast([active, before], {
      "OPS-1": parent,
      "OPS-2": work("OPS-2", childHours),
    });
    expect(forecasts.get("deliver")).toEqual({ at: TIMELINE_NOW + 4 * HOUR, late: false });
  }
);

test.each([
  ["it has no steps", timelineRead([], { issue_key: "OPS-2" }), "1 linked issue has no forecast"],
  ["its timeline read fails", null, "1 linked issue unavailable"],
  [
    "it has one measured finish and two open tasks",
    timelineRead([timelineTask("build"), timelineTask("check"), ...measuredTimelineTasks([2])], {
      issue_key: "OPS-2",
    }),
    "2 tasks have no forecast",
  ],
] as const)(
  "a whole child member uses only its own forecast count when %s",
  (_name, child, count) => {
    const issues = ["OPS-1", "OPS-2"];
    const active = forecastMilestone({ issues, issue_details: issues.map(forecastMember) });
    const parent = {
      ...work("OPS-1", 2),
      child_issues: [childIssue("OPS-2", "in_progress", { parent: "OPS-1" })],
    };
    const forecast = askForecast([active], { "OPS-1": parent, "OPS-2": child }).get("deliver");
    expect(milestoneForecastWords(forecast)).toBe(`Not before Tue 24 Nov. ${count}`);
  }
);

test("a named milestone gives its earliest day and counts work without a schedule", () => {
  const active = forecastMilestone({ tasks: ["prepare", "review", "deliver"] });
  const timeline = timelineRead(
    [
      ...measuredTimelineTasks([1, 2, 3]),
      timelineTask("prepare", { needs: ["OPS-1/review"] }),
      timelineTask("review", { needs: ["prepare"] }),
      timelineTask("deliver"),
      childTask("OPS-1", "review", { estimate_minutes: 120 }),
    ],
    { issue_key: CORE, child_issues: [childIssue("OPS-1", "in_progress", { parent: CORE })] }
  );
  const forecast = askForecast([active], { [CORE]: timeline }).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe("Not before Tue 24 Nov. 2 tasks have no forecast");
  expect(forecast).toMatchObject({ at: TIMELINE_NOW + 2 * HOUR, late: false });
});

test("a named milestone does not count unrelated timeline omissions", () => {
  const active = forecastMilestone({ tasks: ["prepare", "deliver"] });
  const timeline = timelineRead(
    [
      ...measuredTimelineTasks([1, 2, 3]),
      timelineTask("prepare"),
      timelineTask("deliver", { needs: ["prepare"] }),
    ],
    { issue_key: CORE, omitted_tasks: 5 }
  );
  const forecast = askForecast([active], { [CORE]: timeline }).get("deliver");
  expect(forecast).toEqual({ at: TIMELINE_NOW + 4 * HOUR, late: false });
});

test("a named milestone counts only omitted tasks it names", () => {
  const active = forecastMilestone({ tasks: ["prepare", "deliver"] });
  const timeline = timelineRead([...measuredTimelineTasks([1, 2, 3]), timelineTask("prepare")], {
    issue_key: CORE,
    omitted_tasks: 5,
  });
  const forecast = askForecast([active], { [CORE]: timeline }).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe("Not before Tue 24 Nov. 1 task left out");
  expect(forecast).toMatchObject({ at: TIMELINE_NOW + 2 * HOUR, late: false });
});

test("a shared timeline omission can account for only one absent task across prerequisites", () => {
  const active = forecastMilestone({
    waits_for: forecastWaits({ milestones: ["first", "second"] }),
  });
  const first = forecastMilestone({ id: "first", tasks: ["prepare", "proof"] });
  const second = forecastMilestone({ id: "second", tasks: ["deliver", "notes"] });
  const timeline = timelineRead(
    [...measuredTimelineTasks([1, 2, 3]), timelineTask("prepare"), timelineTask("deliver")],
    { issue_key: CORE, omitted_tasks: 1 }
  );
  const forecast = askForecast([active, first, second], { [CORE]: timeline }).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe(
    "Not before Tue 24 Nov. 1 task has no forecast. 1 task left out"
  );
});

test("the forecast counts a known removed task and ignores unrelated omissions", () => {
  const active = forecastMilestone({ tasks: ["finish", "removed"], missing_tasks: ["removed"] });
  const timeline = { ...work(CORE, 2), omitted_tasks: 1 };
  const forecast = askForecast([active], { [CORE]: timeline }).get("deliver");
  expect(milestoneForecastWords(forecast)).toBe("Not before Tue 24 Nov. 1 task has no forecast");
});

test("an absent-only prerequisite counts against the known date of its sibling work", () => {
  const active = forecastMilestone({
    tasks: ["finish"],
    waits_for: forecastWaits({ milestones: ["first"] }),
  });
  const absent = forecastMilestone({ id: "first", tasks: ["removed"], missing_tasks: ["removed"] });
  const forecasts = askForecast([active, absent], { [CORE]: work(CORE, 2) });
  expect(milestoneForecastWords(forecasts.get("deliver"))).toBe(
    "Not before Tue 24 Nov. 1 task has no forecast"
  );
  expect(milestoneForecastWords(forecasts.get("first"))).toBe(
    "No forecast: CORE-1 does not show every task on the milestone"
  );
});

test("completed named tasks do not suppress a linked forecast when other tasks are left out", () => {
  const active = forecastMilestone({
    issues: ["OPS-1"],
    issue_details: [forecastMember("OPS-1")],
    tasks: ["prepare", "deliver"],
  });
  const timeline = timelineRead(
    [
      timelineTask("prepare", { done_at: hoursFromNow(-2) }),
      timelineTask("deliver", { done_at: hoursFromNow(-1), needs: ["prepare"] }),
    ],
    { issue_key: CORE, omitted_tasks: 1 }
  );
  expect(
    askForecast([active], { [CORE]: timeline, "OPS-1": work("OPS-1", 2) }).get("deliver")
  ).toEqual({ at: TIMELINE_NOW + 2 * HOUR, late: false });
});

test("a whole member issue gives its earliest day and counts tasks and child issues left out", () => {
  const active = forecastMilestone({ issues: ["OPS-1"], issue_details: [forecastMember("OPS-1")] });
  const timeline = { ...work("OPS-1", 2), omitted_tasks: 1, omitted_child_issues: 2 };
  expect(milestoneForecastWords(askForecast([active], { "OPS-1": timeline }).get("deliver"))).toBe(
    "Not before Tue 24 Nov. 1 task left out. 2 child issues left out"
  );
});

test.each([[[1, 2, 3]], [[1, 2]]] as const)(
  "a member with only clipped open work keeps a sibling date with measured finishes %j",
  (measured) => {
    const active = forecastMilestone({
      tasks: ["finish"],
      issues: ["OPS-1"],
      issue_details: [forecastMember("OPS-1")],
    });
    const timeline = timelineRead(measuredTimelineTasks(measured), {
      issue_key: "OPS-1",
      omitted_tasks: 1,
      omitted_child_issues: 2,
    });
    const forecast = askForecast([active], { [CORE]: work(CORE, 2), "OPS-1": timeline }).get(
      "deliver"
    );
    expect(milestoneForecastWords(forecast)).toBe(
      "Not before Tue 24 Nov. 1 task left out. 2 child issues left out"
    );
  }
);

test("a named milestone has no day when every open task lacks a schedule", () => {
  const active = forecastMilestone({ tasks: ["prepare", "deliver"] });
  const timeline = timelineRead(
    [
      ...measuredTimelineTasks([1, 2, 3]),
      timelineTask("prepare", { needs: ["OPS-1/review"] }),
      timelineTask("deliver", { needs: ["prepare"] }),
      childTask("OPS-1", "review", { estimate_minutes: 120 }),
    ],
    { issue_key: CORE, child_issues: [childIssue("OPS-1", "in_progress", { parent: CORE })] }
  );
  expect(milestoneForecastWords(askForecast([active], { [CORE]: timeline }).get("deliver"))).toBe(
    "No forecast: CORE-1 has unfinished tasks without a forecast"
  );
});

test("a clipped forecast is late only when its earliest day is after the due day", () => {
  const timeline = { ...work(CORE, 72), omitted_tasks: 1 };
  for (const [due_date, late] of [
    ["2026-11-26", true],
    ["2026-11-27", false],
    ["2026-11-28", false],
  ] as const) {
    const active = forecastMilestone({ due_date, tasks: ["finish", "outside"] });
    const forecast = askForecast([active], { [CORE]: timeline }).get("deliver");
    expect(milestoneForecastWords(forecast)).toBe("Not before Fri 27 Nov. 1 task left out");
    expect(forecast).toMatchObject({ at: TIMELINE_NOW + 72 * HOUR, late });
  }
});

test("an event that adds a new linked issue gives the discovered read a background budget", async () => {
  const client = new QueryClient();
  const added = forecastMilestone({ issues: ["OPS-1"], issue_details: [forecastMember("OPS-1")] });
  let milestones = [forecastMilestone()];
  const sent: { include: string | null; purpose: string | null }[] = [];
  const fetch = spyOn(globalThis, "fetch").mockImplementation((async (path, init) => {
    const url = new URL(String(path), "https://dispatch.example.test");
    const include = url.searchParams.get("include");
    sent.push({ include, purpose: new Headers(init?.headers).get("Dispatch-Web-Read") });
    return include === "milestones"
      ? Response.json({ milestones })
      : Response.json({ timeline: work("OPS-1", 1) });
  }) as typeof globalThis.fetch);
  function Row() {
    const { data } = useQuery(issueMilestonesQuery(CORE));
    const forecast = useMilestoneForecasts(CORE, data ?? [], TIMELINE_NOW).get("deliver");
    return <output>{milestoneForecastWords(forecast, "UTC")}</output>;
  }
  const view = render(
    <QueryClientProvider client={client}>
      <Row />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(view.getByText(/no work listed/u)).toBeDefined());
    milestones = [added];
    const target = { exact: true, queryKey: issueMilestonesQuery(CORE).queryKey };
    act(() => refreshQueries(client, [target]));
    await waitFor(() => expect(view.getByText("At the speed so far: Tue 24 Nov")).toBeDefined());
    expect(sent.slice(1)).toEqual([
      { include: "milestones", purpose: "background" },
      { include: "timeline", purpose: "background" },
    ]);
  } finally {
    view.unmount();
    client.clear();
    fetch.mockRestore();
  }
});
