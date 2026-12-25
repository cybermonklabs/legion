import { expect, test } from "bun:test";
import { issueTimeSchema } from "../../../shared/issue-time";
import { workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { createReader } from "../../sources/store";
import type { Evidence, Sources } from "../../sources/types";
import { loadSurfaceModules } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";
import { routes as timelineRoutes } from "../timeline";
import { routes as issueTimeRoutes } from "./index";

const day = 86_400_000;
const to = Date.parse("2026-12-23T04:25:01.125Z");
const from = Date.parse("2026-12-14T00:00:00Z");
const start = to - 3_600_000;
const sourceDay = "2026-12-23";
const revision = "revision-1";
const issueTime = "/api/timeline/issue-time";

const issues = [
  { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] },
  { key: "DEMO-2", project: "DEMO", title: null, status: null, ancestors: ["DEMO-1"] },
  { key: "DEMO-3", project: "DEMO", title: null, status: null, ancestors: [] },
  { key: "OTHER-1", project: "OTHER", title: null, status: null, ancestors: [] },
];

type Session = {
  host: string;
  sessionId: string;
  ties: [string, Evidence][];
  start: number;
  end: number;
  clock: [string, number][];
};

const sessions: Session[] = [
  {
    host: "host-a",
    sessionId: "same",
    ties: [
      ["DEMO-1", "title"],
      ["DEMO-2", "parent"],
      ["OTHER-1", "title"],
    ],
    start,
    end: start + 28_800,
    clock: [
      ["model", 2_000],
      ["tool_work", 2_900],
      ["stalled", 4_000],
      ["interrupted", 5_000],
      ["message_wait", 1_000],
      ["poll_loop", 1_900],
      ["parked", 1_000],
    ],
  },
  {
    host: "host-b",
    sessionId: "same",
    ties: [["DEMO-1", "title"]],
    start,
    end: start + 5_000,
    clock: [
      ["tool_work", 4_600],
      ["parked", 400],
    ],
  },
  {
    host: "host-a",
    sessionId: "child",
    ties: [["DEMO-2", "title"]],
    start,
    end: start + 6_000,
    clock: [["model", 6_000]],
  },
  {
    host: "host-a",
    sessionId: "other",
    ties: [["OTHER-1", "title"]],
    start,
    end: start + 15_000,
    clock: [["model", 15_000]],
  },
  {
    host: "host-a",
    sessionId: "zero",
    ties: [["DEMO-3", "title"]],
    start: to - day - 2_000,
    end: to - day + 3_000,
    clock: [["model", 1_000]],
  },
];

const edgeSessions: Session[] = [
  {
    host: "host-a",
    sessionId: "ends-at-start",
    ties: [["DEMO-1", "title"]],
    start: to - day - 2_000,
    end: to - day,
    clock: [["model", 2_000]],
  },
  {
    host: "host-a",
    sessionId: "crosses-start",
    ties: [["DEMO-1", "title"]],
    start: to - day - 2_000,
    end: to - day + 4_000,
    clock: [["model", 6_000]],
  },
  {
    host: "host-a",
    sessionId: "crosses-end",
    ties: [["DEMO-1", "title"]],
    start: to - 2_000,
    end: to + 3_000,
    clock: [["model", 5_000]],
  },
  {
    host: "host-a",
    sessionId: "claim-at-end",
    ties: [["DEMO-1", "claim"]],
    start: to - 2_000,
    end: to,
    clock: [["model", 2_000]],
  },
];

const splitRows = [
  ["host-a", "same", "visit", "DEMO-1", ["DEMO-1"], 1.2, 0.3, 0],
  ["host-a", "same", "inherited", "DEMO-1", ["DEMO-1"], 2.3, 0.2, 0],
  ["host-a", "same", "shared", "", ["DEMO-1", "DEMO-2"], 3.1, 0.9, 0],
  ["host-a", "same", "inherited", "", ["DEMO-1"], 4, 1.8, 0],
  ["host-a", "same", "unattributed", "", [], 2.6, 0.6, 11],
  ["host-a", "same", "claim", "OTHER-1", ["OTHER-1"], 0.7, 0.1, 0],
  ["host-b", "same", "claim", "DEMO-1", ["DEMO-1"], 4.6, 0.4, 0],
  ["host-a", "child", "visit", "DEMO-2", ["DEMO-2"], 6, 0, 0],
  ["host-a", "other", "visit", "OTHER-1", ["OTHER-1"], 15, 0, 0],
  ["host-a", "zero", "unattributed", "", [], 0, 0, 3],
].map(([host, session_id, attribution, issue_key, issues, working_s, waiting_s, missing_s]) => ({
  host,
  session_id,
  attribution,
  issue_key,
  issues,
  working_s,
  waiting_s,
  missing_s,
  day: session_id === "zero" ? "2026-12-22" : sourceDay,
}));

async function fixture(
  options: {
    drop?: boolean;
    swap?: boolean;
    pending?: boolean;
    sourceError?: boolean;
    daySource?: "missing" | "empty";
    firstObservedDay?: string;
    sharedElsewhere?: "DEMO-2" | "OTHER-1";
    missingOutside?: number;
    unsupported?: boolean;
    ghost?: boolean;
    edges?: boolean;
    omitZero?: boolean;
  } = {}
) {
  const enrolled = options.edges ? [...sessions, ...edgeSessions] : sessions;
  const sources: Sources = {
    async *issues() {
      yield* issues;
    },
    async *memberships() {
      for (const { host, sessionId, ties, start, end } of enrolled)
        for (const [issueKey, evidence] of ties)
          yield {
            issueKey,
            host,
            sessionId,
            evidence: [evidence],
            role: "worker",
            title: null,
            startedAt: start,
            endedAt: end,
            ...(sessionId === "claim-at-end" && { claimPeriods: [{ from: to, to: null }] }),
          };
      if (options.ghost)
        yield {
          issueKey: "DEMO-1",
          host: "host-a",
          sessionId: "ghost",
          evidence: ["claim"],
          role: "worker",
          title: null,
          startedAt: to - 3 * day,
          endedAt: null,
        };
    },
    async *transcriptSpans() {
      for (const { host, sessionId, start, end } of enrolled) {
        const last = options.omitZero && sessionId === "zero" ? to - day - 1 : end - 1;
        yield { host, sessionId, from: start, to: last };
      }
    },
    async *intervalRevisions() {
      for (const { host, sessionId } of enrolled)
        yield { host, sessionId, revision, certified: !(options.pending && host === "host-b") };
    },
    async *intervals(cut) {
      for (const { host, sessionId, start, clock } of enrolled) {
        let at = start;
        const classifier =
          options.unsupported && host === "host-b"
            ? "unsupported-version"
            : workTimeClassification.classifierVersion;
        const intervals = clock.map(([state, duration], index) => {
          if (
            options.missingOutside !== undefined &&
            host === "host-a" &&
            sessionId === "same" &&
            index === 1
          )
            at += 1_000;
          const row = { from: at, to: at + duration, state, classifier, revision };
          at += duration;
          return row;
        });
        if (start < cut.to && at > cut.from)
          yield { host, sessionId, classified: { from: start, to: at }, intervals };
      }
    },
    async coverage() {
      return ["host-a", "host-b"].flatMap((host) =>
        ["transcripts", "intervals"].map((source) => ({
          host,
          source,
          through: to,
          state: "complete" as const,
          detail: null,
        }))
      );
    },
    async *activity() {
      if (options.omitZero)
        yield { host: "host-a", sessionId: "zero", at: to - day + 1_000, count: 1 };
    },
    async *markers() {},
    async transcript() {
      return [];
    },
  };
  const surfaces = (await loadSurfaceModules()).filter(
    ({ routes }) => routes === timelineRoutes || routes === issueTimeRoutes
  );
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const query = String(form.get("query"));
      if (query.includes("events.session_issue_time_by_day(")) {
        if (form.get("param_from") !== String(from) || form.get("param_to") !== String(to))
          return new Response(null, { status: 400 });
        if (options.daySource === "missing") return new Response(null, { status: 404 });
        return Response.json(
          options.daySource === "empty"
            ? { first_day: null, last_day: null }
            : { first_day: options.firstObservedDay ?? "2026-12-16", last_day: "2026-12-23" }
        );
      }
      const lower = Number(form.get("param_from"));
      if (
        !query.includes("events.session_issue_time(") ||
        form.get("param_to") !== String(to) ||
        (form.get("param_issues") !== "%" && !query.includes("issues = '%'")) ||
        (lower !== to - day && lower !== to - 7 * day)
      )
        return new Response(null, { status: 400 });
      if (options.sourceError) return new Response(null, { status: 500 });
      const rows = splitRows
        .filter(
          ({ host, session_id }) =>
            (!options.drop || host !== "host-b") && (!options.omitZero || session_id !== "zero")
        )
        .flatMap((row) => {
          if (row.session_id === "zero" && lower === to - 7 * day)
            return [{ ...row, day: "2026-12-22", working_s: 1, missing_s: 4 }];
          if (options.swap && row.session_id === "same" && row.attribution === "claim")
            return [{ ...row, working_s: row.host === "host-a" ? 1.7 : 3.6 }];
          if (
            options.missingOutside !== undefined &&
            row.session_id === "same" &&
            row.attribution === "unattributed"
          )
            return [{ ...row, missing_s: options.missingOutside }];
          if (options.sharedElsewhere && row.session_id === "same" && row.issue_key === "OTHER-1")
            return [
              {
                ...row,
                attribution: "shared",
                issue_key: "",
                issues: [...new Set([options.sharedElsewhere, "OTHER-1"])],
                working_s: 0.5,
              },
              {
                ...row,
                attribution: "inherited",
                issue_key: "",
                issues: [options.sharedElsewhere],
                working_s: 0.2,
                waiting_s: 0,
              },
            ];
          return [row];
        });
      if (options.edges) {
        const attribution = {
          host: "host-a",
          attribution: "visit",
          issue_key: "DEMO-1",
          issues: ["DEMO-1"],
          waiting_s: 0,
          missing_s: 0,
        };
        rows.push(
          {
            ...attribution,
            session_id: "crosses-start",
            day: "2026-12-22",
            working_s: lower === to - day ? 4 : 6,
          },
          { ...attribution, session_id: "crosses-end", day: sourceDay, working_s: 2 }
        );
        if (lower === to - 7 * day)
          rows.push({
            ...attribution,
            session_id: "ends-at-start",
            day: "2026-12-22",
            working_s: 2,
          });
      }
      return new Response(rows.map((row) => JSON.stringify(row)).join("\n"));
    },
  });
  const registry = registerSurfaces(
    surfaces,
    createReader({
      ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
    })
  );
  const model = registry.openWriter(":memory:");
  try {
    const generation = await model.refresh(
      sources,
      { from, to, observedAt: to },
      new AbortController().signal
    );
    const handle = createHandler(registry.routes({ model, sources }));
    return {
      generation,
      model,
      get(path: string, query: Record<string, string> = {}) {
        const url = new URL(path, "http://localhost");
        url.search = new URLSearchParams({ generation: generation.id, ...query }).toString();
        return handle(new Request(url, { headers: { "Tailscale-User-Login": "tester" } }));
      },
      async [Symbol.asyncDispose]() {
        model.close();
        await store.stop(true);
      },
    };
  } catch (error) {
    model.close();
    await store.stop(true);
    throw error;
  }
}

const detail = { issue: "DEMO-1", root: "DEMO-1" };

test.each(["24", "168"])("issue detail conserves both axes for %s hours", async (hours) => {
  await using app = await fixture();
  const response = await app.get(issueTime, { ...detail, hours });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    issue: "DEMO-1",
    receipt: {
      generation: app.generation.id,
      window: {
        from: hours === "24" ? "2026-12-22T04:25:01.125Z" : "2026-12-16T04:25:01.125Z",
        to: "2026-12-23T04:25:01.125Z",
      },
    },
    time: {
      state: "available",
      sessions: 2,
      breakdown: {
        directUniqueMs: 6_500,
        inheritedUniqueMs: 2_500,
        directSharedMs: 4_000,
        inheritedSharedMs: 5_800,
        unassignedMs: 3_200,
        otherIssuesMs: 800,
        classifiedMs: 22_800,
        outsideClassifierMs: 10_999,
      },
      shared: [
        { attribution: "direct", issues: ["DEMO-1", "DEMO-2"], classifiedMs: 4_000 },
        { attribution: "inherited", issues: ["DEMO-1"], classifiedMs: 5_800 },
      ],
    },
  });
});

test("scope totals count a session in two issues once", async () => {
  await using app = await fixture();
  const selection = { root: "DEMO-1" };
  const response = await app.get(`${issueTime}/scope`, selection);
  const timeline = await app.get("/api/timeline", selection);
  expect(response.status).toBe(200);
  expect(timeline.status).toBe(200);
  const result = await response.json();
  const timelineRule = (await timeline.json()).receipt.workRule;
  expect(timelineRule).toBeTruthy();
  expect(result.receipt.workRule.startsWith(timelineRule)).toBe(true);
  expect(result).toMatchObject({
    time: {
      state: "available",
      sessions: 3,
      breakdown: {
        directUniqueMs: 12_500,
        inheritedUniqueMs: 2_500,
        directSharedMs: 4_000,
        inheritedSharedMs: 5_800,
        unassignedMs: 3_200,
        otherIssuesMs: 800,
        classifiedMs: 28_800,
        outsideClassifierMs: 10_999,
      },
    },
  });
});

test("issue detail separates shared time involving other issues from its own candidates", async () => {
  await using app = await fixture({ sharedElsewhere: "DEMO-2" });
  const issue = await app.get(issueTime, detail);
  expect(issue.status).toBe(200);
  expect(await issue.json()).toMatchObject({
    time: {
      breakdown: {
        directSharedMs: 4_000,
        inheritedSharedMs: 5_800,
        otherIssuesMs: 800,
        classifiedMs: 22_800,
      },
      shared: [
        { attribution: "direct", issues: ["DEMO-1", "DEMO-2"], classifiedMs: 4_000 },
        { attribution: "inherited", issues: ["DEMO-1"], classifiedMs: 5_800 },
      ],
    },
  });
  const scope = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(scope.status).toBe(200);
  expect(await scope.json()).toMatchObject({
    time: {
      breakdown: {
        directSharedMs: 4_600,
        inheritedSharedMs: 6_000,
        otherIssuesMs: 0,
        classifiedMs: 28_800,
      },
    },
  });
});

test("scope keeps shared time with no candidate in scope in the other-issues total", async () => {
  await using app = await fixture({ sharedElsewhere: "OTHER-1" });
  const response = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      breakdown: {
        directSharedMs: 4_000,
        inheritedSharedMs: 5_800,
        otherIssuesMs: 800,
        classifiedMs: 28_800,
      },
      shared: [
        { attribution: "direct", issues: ["DEMO-1", "DEMO-2"], classifiedMs: 4_000 },
        { attribution: "inherited", issues: ["DEMO-1"], classifiedMs: 5_800 },
      ],
    },
  });
});

test.each([0, 500])(
  "uses core outside intervals and residual gaps when the store reports %s seconds",
  async (missingOutside) => {
    await using app = await fixture({ missingOutside });
    const response = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      time: {
        state: "available",
        breakdown: { classifiedMs: 28_800, outsideClassifierMs: 10_999 },
      },
    });
  }
);

test("a claim without an observed span does not enroll its session", async () => {
  await using app = await fixture({ ghost: true });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = await response.json();
  expect(result.time).toMatchObject({ state: "available", sessions: 2 });
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "intervals", host: "host-a", state: "complete" })
  );
});

test("enrolls overlap at both window edges and excludes periods that only touch them", async () => {
  await using app = await fixture({ edges: true });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      state: "available",
      sessions: 4,
      breakdown: { directUniqueMs: 12_500, classifiedMs: 28_800 },
    },
  });
});

test("an unsupported classifier version keeps positive time unavailable", async () => {
  await using app = await fixture({ unsupported: true });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = await response.json();
  expect(result.time).toMatchObject({ state: "unavailable", reason: "unsupported_classifier" });
  expect(result.time).not.toHaveProperty("breakdown");
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "issue time", host: "host-b", state: "partial" })
  );
});

test("a lost host session split hides hours even when another host has the same ID", async () => {
  await using app = await fixture({ drop: true });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = await response.json();
  expect(result.time).toMatchObject({ state: "unavailable", reason: "incomplete_split" });
  expect(result.time).not.toHaveProperty("breakdown");
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({
      source: "issue time",
      host: "host-b",
      state: "partial",
    })
  );
});

test("equal scope totals cannot conceal classified time moved between host sessions", async () => {
  await using app = await fixture({ swap: true });
  const response = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: { state: "unavailable", reason: "unreconciled_split" },
  });
});

test("a nonempty certified population can have zero classified time", async () => {
  await using app = await fixture();
  const response = await app.get(issueTime, { issue: "DEMO-3", root: "DEMO-3" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      state: "available",
      sessions: 1,
      breakdown: { classifiedMs: 0, outsideClassifierMs: 2_999 },
    },
  });
});

test("an omitted split for a certified zero clock does not prove zero issue time", async () => {
  await using app = await fixture({ omitZero: true });
  const response = await app.get(issueTime, { issue: "DEMO-3", root: "DEMO-3" });
  expect(response.status).toBe(200);
  const result = await response.json();
  expect(result.time).toMatchObject({ state: "unavailable", reason: "incomplete_split" });
  expect(result.time).not.toHaveProperty("breakdown");
});

test("an empty issue population reports unknown", async () => {
  await using app = await fixture();
  const response = await app.get(`${issueTime}/scope`, { project: "EMPTY" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: { state: "unavailable", reason: "population_unknown" },
  });
});

test("uncertified work keeps hours unavailable and names the pending host", async () => {
  await using app = await fixture({ pending: true });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = await response.json();
  expect(result.time).toMatchObject({ state: "unavailable", reason: "pending_certification" });
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({
      source: "intervals",
      host: "host-b",
      state: "partial",
      detail: expect.stringContaining("1 session"),
    })
  );
});

test("issue detail rejects wrong scope, an invalid key, and the wrong generation", async () => {
  await using app = await fixture();
  const wrongScope = await app.get(issueTime, { issue: "OTHER-1", root: "DEMO-1" });
  expect(wrongScope.status).toBe(404);
  expect(await wrongScope.json()).toMatchObject({ error: { code: "issue_not_in_scope" } });
  const invalid = await app.get(issueTime, { ...detail, issue: "%" });
  expect(invalid.status).toBe(400);
  const stale = await app.get(issueTime, { ...detail, generation: "earlier" });
  expect(stale.status).toBe(409);
  expect(await stale.json()).toMatchObject({ error: { code: "stale_generation" } });
});

test("a failed split read leaves the generation readable with unavailable hours", async () => {
  await using app = await fixture({ sourceError: true });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    receipt: { generation: app.generation.id },
    time: { state: "unavailable", reason: "source_error" },
  });
});

test("missing and empty daily reads explain unknown coverage separately", async () => {
  const reasons: string[] = [];
  for (const daySource of ["missing", "empty"] as const) {
    await using app = await fixture({ daySource });
    const response = await app.get(issueTime, detail);
    expect(response.status).toBe(200);
    const result = issueTimeSchema.parse(await response.json());
    expect(result.receipt.generation).toBe(app.generation.id);
    expect(result.time).toMatchObject({ state: "available", sessions: 2 });
    const coverage = result.receipt.coverage.find(
      (entry) => entry.source === "issue time" && entry.host === null
    );
    expect(coverage).toMatchObject({ state: "unknown", through: null });
    expect(coverage?.detail).toBeTruthy();
    if (coverage?.detail) reasons.push(coverage.detail);
  }
  expect(new Set(reasons).size).toBe(2);
});

test("an unrecognized stored check cannot publish issue hours", async () => {
  await using app = await fixture();
  app.model.db.run(
    "UPDATE issue_time_session_checks SET state = 'unrecognized' WHERE host = 'host-a' AND state = 'verified'"
  );
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = issueTimeSchema.parse(await response.json());
  expect(result.time).toMatchObject({ state: "unavailable", reason: "unreconciled_split" });
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "issue time", host: "host-a", state: "partial" })
  );
});

test("observed UTC days leave overall completeness and freshness unknown", async () => {
  await using app = await fixture();
  const response = await app.get(issueTime, { ...detail, hours: "168" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    receipt: {
      coverage: expect.arrayContaining([
        expect.objectContaining({
          source: "issue time",
          host: null,
          state: "unknown",
          through: null,
          detail: expect.stringMatching(/2026-12-16.*2026-12-23/),
        }),
      ]),
    },
    time: { state: "available", sessions: 2 },
  });
});

test("a window before the first observed UTC day and an unprepared custom window have separate explanations", async () => {
  await using app = await fixture({ firstObservedDay: "2026-12-22" });
  const historical = await app.get(issueTime, {
    ...detail,
    from: "2026-12-21T00:00:00Z",
    to: "2026-12-22T00:00:00Z",
  });
  expect(historical.status).toBe(200);
  expect(await historical.json()).toMatchObject({
    time: {
      state: "unavailable",
      reason: "before_observed_days",
      detail: expect.stringContaining("2026-12-22"),
    },
  });
  const overlappingWeek = await app.get(issueTime, { ...detail, hours: "168" });
  expect(overlappingWeek.status).toBe(200);
  expect(await overlappingWeek.json()).toMatchObject({
    time: {
      state: "unavailable",
      reason: "before_observed_days",
      detail: expect.stringContaining("2026-12-22"),
    },
  });
  const day = await app.get(issueTime, { ...detail, hours: "24" });
  expect(day.status).toBe(200);
  expect(await day.json()).toMatchObject({ time: { state: "available" } });
  const custom = await app.get(issueTime, {
    ...detail,
    from: "2026-12-22T04:25:01.126Z",
    to: "2026-12-23T04:25:01.125Z",
  });
  expect(custom.status).toBe(200);
  expect(await custom.json()).toMatchObject({
    time: { state: "unavailable", reason: "window_not_prepared" },
  });
});

test("a writer without issue time cannot reuse a previous generation's rows", async () => {
  await using app = await fixture();
  app.model.db.run("UPDATE generation SET id = 'earlier-writer'");
  const response = await app.get(issueTime, { ...detail, generation: "earlier-writer" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    receipt: { generation: "earlier-writer" },
    time: { state: "unavailable", reason: "generation_not_prepared" },
  });
});
