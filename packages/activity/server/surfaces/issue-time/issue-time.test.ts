import { expect, test } from "bun:test";
import { issueTimeSchema, scopeTimeSchema } from "../../../shared/issue-time";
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

const countedAt = Date.now();
const coverageRow = {
  horizon: String(Date.parse("2026-12-15T00:00:00Z")),
  marker_through: String(to),
  refreshed_at: String(countedAt - 50),
  first_complete_from: String(to - 7 * day),
  initial_fill_pending: "0",
  pending_sessions: "0",
  counted_at: String(countedAt),
};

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
    pending?: "host-b" | "all";
    sourceError?: boolean;
    daySource?: "missing" | "empty";
    coverageReply?: number | readonly object[];
    firstObservedDay?: string;
    sharedElsewhere?: "DEMO-2" | "OTHER-1";
    missingOutside?: number;
    unsupported?: "host-a" | "host-b";
    frontier?: "at-margin" | "inside-margin" | "no-transcript-coverage";
    splitDifference?: number;
    channelOffset?: number;
    mixed?: "one-bucket" | "ambiguous" | "zero-active";
    driftInMixedWork?: boolean;
    membership?: "active" | "waiting" | "overlap" | 1 | 2;
    unexpectedSplitField?: boolean;
    ghost?: boolean;
    edges?: boolean;
    omitZero?: boolean;
  } = {}
) {
  const enrolled = (options.edges ? [...sessions, ...edgeSessions] : sessions).map((session) =>
    options.frontier && session.host === "host-b"
      ? { ...session, start: session.start - 120_000, end: session.end - 120_000 }
      : session
  );
  const sources: Sources = {
    async *issues() {
      yield* issues;
    },
    async *memberships() {
      for (const { host, sessionId, ties, start, end } of enrolled) {
        for (const [issueKey, evidence] of ties) {
          const membership = host === "host-b" ? options.membership : undefined;
          const clippedStart = typeof membership === "number" ? membership : 600;
          const period =
            sessionId === "claim-at-end"
              ? { from: to, to: null }
              : membership === "active" || typeof membership === "number"
                ? { from: start + clippedStart, to: end }
                : membership === "waiting"
                  ? { from: start, to: start + 4_800 }
                  : membership === "overlap"
                    ? { from: start, to: start + 3_000 }
                    : undefined;
          yield {
            issueKey,
            host,
            sessionId,
            evidence: [period ? "claim" : evidence],
            role: "worker",
            title: null,
            startedAt: start,
            endedAt: end,
            ...(period && { claimPeriods: [period] }),
          };
        }
        if (host === "host-b" && options.membership === "overlap") {
          yield {
            issueKey: "DEMO-2",
            host,
            sessionId,
            evidence: ["claim"],
            role: "worker",
            title: null,
            startedAt: start,
            endedAt: end,
            claimPeriods: [{ from: start + 1_500, to: end }],
          };
        }
      }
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
        yield {
          host,
          sessionId,
          revision,
          certified: options.pending !== "all" && options.pending !== host,
        };
    },
    async *intervals(cut) {
      for (const { host, sessionId, start, clock } of enrolled) {
        let at = start;
        const classifier =
          options.unsupported === host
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
          let label = state;
          if (host === "host-a" && sessionId === "same") {
            if (options.mixed === undefined && (state === "stalled" || state === "interrupted"))
              label = "model";
            else if (
              options.mixed === "zero-active" &&
              (state === "model" || state === "tool_work")
            )
              label = "stalled";
          }
          const row = { from: at, to: at + duration, state: label, classifier, revision };
          at += duration;
          return row;
        });
        if (start < cut.to && at > cut.from)
          yield { host, sessionId, classified: { from: start, to: at }, intervals };
      }
    },
    async coverage() {
      return ["host-a", "host-b"].flatMap((host) =>
        ["transcripts", "intervals"].map((source) => {
          const missing =
            host === "host-b" &&
            source === "transcripts" &&
            options.frontier === "no-transcript-coverage";
          let through = to;
          if (host === "host-b" && options.frontier === "at-margin") through = to - 115_000;
          if (host === "host-b" && options.frontier === "inside-margin") through = to - 115_001;
          return {
            host,
            source,
            through,
            state: missing ? ("partial" as const) : ("complete" as const),
            detail: null,
          };
        })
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
  const reads = { coverage: 0, dayStarts: [] as number[], splitStarts: [] as number[] };
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const query = String(form.get("query"));
      if (query.includes("events.session_issue_time_coverage")) {
        reads.coverage++;
        const reply = options.coverageReply ?? 404;
        if (typeof reply === "number") return new Response(null, { status: reply });
        return new Response(reply.map((row) => JSON.stringify(row)).join("\n"));
      }
      if (query.includes("events.session_issue_time_by_day(")) {
        const lower = Number(form.get("param_from"));
        reads.dayStarts.push(lower);
        if (
          !Number.isSafeInteger(lower) ||
          lower < from ||
          lower >= to ||
          form.get("param_to") !== String(to)
        )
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
      reads.splitStarts.push(lower);
      if (options.sourceError) return new Response(null, { status: 500 });
      const rows = splitRows
        .filter(
          ({ host, session_id }) =>
            (!options.drop || host !== "host-b") && (!options.omitZero || session_id !== "zero")
        )
        .flatMap((row) => {
          if (row.host === "host-b" && options.splitDifference !== undefined)
            return [{ ...row, working_s: (4_600 + options.splitDifference) / 1_000 }];
          if (row.host === "host-b" && options.channelOffset !== undefined)
            return [
              {
                ...row,
                working_s: (4_600 - options.channelOffset) / 1_000,
                waiting_s: (400 + options.channelOffset) / 1_000,
              },
            ];
          if (options.mixed === "one-bucket" && row.host === "host-a" && row.session_id === "same")
            return [
              {
                ...row,
                attribution: row.attribution === "visit" ? "visit" : "claim",
                issue_key: "DEMO-1",
                issues: ["DEMO-1"],
                working_s:
                  options.driftInMixedWork && row.attribution === "visit" ? 1.203 : row.working_s,
              },
            ];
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
      return new Response(
        rows
          .map(({ missing_s, ...row }, index) =>
            JSON.stringify(
              query.includes("missing_s") || (options.unexpectedSplitField && index === 1)
                ? { ...row, missing_s }
                : row
            )
          )
          .join("\n")
      );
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
      reads,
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
      totalActiveMs: 18_500,
      splitActiveMs: 18_500,
      omittedActiveMs: 0,
      waitingMs: 4_300,
      breakdown: {
        directUniqueMs: 5_800,
        inheritedUniqueMs: 2_300,
        directSharedMs: 3_100,
        inheritedSharedMs: 4_000,
        unassignedMs: 2_600,
        otherIssuesMs: 700,
        outsideClassifierMs: 10_999,
      },
      shared: [
        { attribution: "direct", issues: ["DEMO-1", "DEMO-2"], activeMs: 3_100 },
        { attribution: "inherited", issues: ["DEMO-1"], activeMs: 4_000 },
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
      totalActiveMs: 24_500,
      splitActiveMs: 24_500,
      omittedActiveMs: 0,
      waitingMs: 4_300,
      breakdown: {
        directUniqueMs: 11_800,
        inheritedUniqueMs: 2_300,
        directSharedMs: 3_100,
        inheritedSharedMs: 4_000,
        unassignedMs: 2_600,
        otherIssuesMs: 700,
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
      splitActiveMs: 18_500,
      breakdown: {
        directSharedMs: 3_100,
        inheritedSharedMs: 4_000,
        otherIssuesMs: 700,
      },
      shared: [
        { attribution: "direct", issues: ["DEMO-1", "DEMO-2"], activeMs: 3_100 },
        { attribution: "inherited", issues: ["DEMO-1"], activeMs: 4_000 },
      ],
    },
  });
  const scope = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(scope.status).toBe(200);
  expect(await scope.json()).toMatchObject({
    time: {
      splitActiveMs: 24_500,
      breakdown: {
        directSharedMs: 3_600,
        inheritedSharedMs: 4_200,
        otherIssuesMs: 0,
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
      splitActiveMs: 24_500,
      breakdown: {
        directSharedMs: 3_100,
        inheritedSharedMs: 4_000,
        otherIssuesMs: 700,
      },
      shared: [
        { attribution: "direct", issues: ["DEMO-1", "DEMO-2"], activeMs: 3_100 },
        { attribution: "inherited", issues: ["DEMO-1"], activeMs: 4_000 },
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
        splitActiveMs: 24_500,
        breakdown: { outsideClassifierMs: 10_999 },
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
      totalActiveMs: 24_500,
      splitActiveMs: 24_500,
      breakdown: { directUniqueMs: 11_800 },
    },
  });
});

test("an unsupported classifier excludes that session from the subtotal", async () => {
  await using app = await fixture({ unsupported: "host-b" });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = await response.json();
  expect(result.time).toMatchObject({
    state: "available",
    sessions: 2,
    reconciledSessions: 1,
    omissions: [{ reason: "unsupported_classifier", count: 1 }],
    splitActiveMs: 13_900,
  });
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "issue time", host: "host-b", state: "partial" })
  );
});

test("a lost host session split leaves only the other host's time with the same ID", async () => {
  await using app = await fixture({ drop: true });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = await response.json();
  expect(result.time).toMatchObject({
    state: "available",
    sessions: 2,
    reconciledSessions: 1,
    omissions: [{ reason: "incomplete_split", count: 1 }],
    totalActiveMs: 18_500,
    splitActiveMs: 13_900,
    omittedActiveMs: 4_600,
  });
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({
      source: "issue time",
      host: "host-b",
      state: "partial",
    })
  );
});

test("equal scope totals cannot conceal active time moved between host sessions", async () => {
  await using app = await fixture({ swap: true });
  const response = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      state: "available",
      sessions: 3,
      reconciledSessions: 1,
      omissions: [{ reason: "unreconciled_split", count: 2 }],
      totalActiveMs: 24_500,
      splitActiveMs: 6_000,
      omittedActiveMs: 18_500,
      breakdown: { outsideClassifierMs: 0 },
    },
  });
});

test.each([
  [1, 2, 18_500, 5_801, []],
  [2, 1, 13_900, 1_200, [{ reason: "unreconciled_split", count: 1 }]],
] as const)(
  "checks a store difference of %s ms before including the session",
  async (splitDifference, reconciledSessions, splitActiveMs, directUniqueMs, omissions) => {
    await using app = await fixture({ splitDifference });
    const response = await app.get(issueTime, detail);
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      time: {
        state: "available",
        sessions: 2,
        reconciledSessions,
        omissions,
        splitActiveMs,
        breakdown: { directUniqueMs },
      },
    });
  }
);

test("a nonempty certified population can have zero active effort", async () => {
  await using app = await fixture();
  const response = await app.get(issueTime, { issue: "DEMO-3", root: "DEMO-3" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      state: "available",
      sessions: 1,
      totalActiveMs: 0,
      splitActiveMs: 0,
      waitingMs: 0,
      breakdown: { outsideClassifierMs: 2_999 },
    },
  });
});

test("an omitted split for a certified zero clock does not prove zero issue time", async () => {
  await using app = await fixture({ omitZero: true });
  const response = await app.get(issueTime, { issue: "DEMO-3", root: "DEMO-3" });
  expect(response.status).toBe(200);
  const result = await response.json();
  expect(result.time).toMatchObject({
    state: "unavailable",
    reason: "no_reconciled_sessions",
    sessions: 1,
    reconciledSessions: 0,
    omissions: [{ reason: "incomplete_split", count: 1 }],
  });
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

test("uncertified work reports the exact denominator and keeps the verified subtotal", async () => {
  await using app = await fixture({ pending: "host-b" });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = await response.json();
  expect(result.time).toMatchObject({
    state: "available",
    sessions: 2,
    reconciledSessions: 1,
    omissions: [{ reason: "pending_certification", count: 1 }],
    totalActiveMs: 13_900,
    splitActiveMs: 13_900,
    omittedActiveMs: 0,
    waitingMs: 3_900,
    breakdown: { outsideClassifierMs: 10_999 },
  });
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({
      source: "intervals",
      host: "host-b",
      state: "partial",
      detail: expect.stringContaining("1 session"),
    })
  );
});

test("both routes expose exact omissions and withhold amounts when no session is certified", async () => {
  await using app = await fixture({ pending: "all" });
  for (const [path, params, count] of [
    [issueTime, detail, 2],
    [`${issueTime}/scope`, { root: "DEMO-1" }, 3],
  ] as const) {
    const response = await app.get(path, params);
    expect(response.status).toBe(200);
    const { time } = await response.json();
    expect(time).toMatchObject({
      state: "unavailable",
      reason: "no_reconciled_sessions",
      sessions: count,
      reconciledSessions: 0,
      omissions: [{ reason: "pending_certification", count }],
    });
    expect(time).not.toHaveProperty("breakdown");
  }
});

test("a fully excluded scope reports each distinct omission reason", async () => {
  await using app = await fixture({ unsupported: "host-a", drop: true });
  const response = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(response.status).toBe(200);
  const { time } = await response.json();
  expect(time).toMatchObject({
    state: "unavailable",
    reason: "no_reconciled_sessions",
    sessions: 3,
    reconciledSessions: 0,
    omissions: [
      { reason: "unsupported_classifier", count: 2 },
      { reason: "incomplete_split", count: 1 },
    ],
  });
  expect(time).not.toHaveProperty("breakdown");
});

test("both routes exclude persisted time belonging to an uncertified session", async () => {
  await using app = await fixture({ pending: "host-b" });
  const activeParts = app.model.db
    .query("SELECT 1 FROM sqlite_schema WHERE name = 'issue_time_active_parts'")
    .get();
  app.model.db.run(
    activeParts
      ? `INSERT INTO issue_time_active_parts VALUES (?, 'host-b', 'same', 'direct', 'DEMO-1', '["DEMO-1"]', 42000)`
      : `INSERT INTO issue_time_parts VALUES (?, 'host-b', 'same', 'claim', 'DEMO-1', '["DEMO-1"]', 42000, 0)`,
    [to - day]
  );
  for (const [path, params, sessions, splitActiveMs] of [
    [issueTime, detail, 2, 13_900],
    [`${issueTime}/scope`, { root: "DEMO-1" }, 3, 19_900],
  ] as const) {
    const response = await app.get(path, params);
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      time: {
        state: "available",
        sessions,
        reconciledSessions: sessions - 1,
        omissions: [{ reason: "pending_certification", count: 1 }],
        splitActiveMs,
        waitingMs: 3_900,
        breakdown: { outsideClassifierMs: 10_999 },
      },
    });
  }
});

test.each([
  ["at-margin", 0, 18_500],
  ["inside-margin", 1, 13_900],
  ["no-transcript-coverage", 1, 13_900],
] as const)(
  "matches Timeline's incomplete population at %s",
  async (frontier, incomplete, splitActiveMs) => {
    await using app = await fixture({ frontier });
    const roles = await app.get("/api/timeline/roles", detail);
    expect(roles.status).toBe(200);
    expect(await roles.json()).toMatchObject({
      roles: [{ role: "worker", sessions: 2, partialWorkSessions: incomplete }],
    });
    const response = await app.get(issueTime, detail);
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      time: {
        state: "available",
        sessions: 2,
        reconciledSessions: 2 - incomplete,
        omissions: incomplete === 0 ? [] : [{ reason: "pending_certification", count: 1 }],
        totalActiveMs: 18_500,
        splitActiveMs,
      },
    });
  }
);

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

test("an unexpected field in a split row withholds the whole source read", async () => {
  await using app = await fixture({ unexpectedSplitField: true });
  const response = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(response.status).toBe(200);
  const { time } = await response.json();
  expect(time).toMatchObject({ state: "unavailable", reason: "source_error" });
  expect(time).not.toHaveProperty("breakdown");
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

test("an unrecognized stored check excludes that session's previously verified time", async () => {
  await using app = await fixture();
  const activeChecks = app.model.db
    .query("SELECT 1 FROM sqlite_schema WHERE name = 'issue_time_active_session_checks'")
    .get();
  app.model.db.run(
    activeChecks
      ? "UPDATE issue_time_active_session_checks SET state = 'unrecognized' WHERE host = 'host-a' AND state = 'verified'"
      : "UPDATE issue_time_session_checks SET state = 'unrecognized' WHERE host = 'host-a' AND state = 'verified'"
  );
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = issueTimeSchema.parse(await response.json());
  expect(result.time).toMatchObject({
    state: "available",
    sessions: 2,
    reconciledSessions: 1,
    omissions: [{ reason: "unreconciled_split", count: 1 }],
    splitActiveMs: 4_600,
    waitingMs: 400,
    breakdown: { outsideClassifierMs: 0 },
  });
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

test("certified store coverage is read once and stamps both issue and scope responses", async () => {
  await using app = await fixture({ coverageReply: [coverageRow] });
  for (const [path, params] of [
    [issueTime, detail],
    [`${issueTime}/scope`, { root: "DEMO-1" }],
  ] as const) {
    const response = await app.get(path, params);
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      receipt: {
        generation: app.generation.id,
        coverage: expect.arrayContaining([
          expect.objectContaining({
            source: "issue time",
            host: null,
            state: "complete",
            through: "2026-12-23T04:25:01.125Z",
            detail: expect.stringMatching(
              /2026-12-16 04:25:01\.125 UTC.*0 pending sessions.*across all projects/i
            ),
          }),
        ]),
      },
      time: { state: "available" },
    });
  }
  expect(app.reads.coverage).toBe(1);
});

test.each([
  { pending_sessions: "123456" },
  { initial_fill_pending: "4" },
  { initial_fill_pending: null },
  { first_complete_from: null, initial_fill_pending: null },
  { refreshed_at: null },
  { refreshed_at: String(to - 1) },
])(
  "uncertified store coverage reports progress without withholding verified hours (%j)",
  async (change) => {
    await using app = await fixture({ coverageReply: [{ ...coverageRow, ...change }] });
    const response = await app.get(issueTime, detail);
    expect(response.status).toBe(200);
    const result = issueTimeSchema.parse(await response.json());
    const coverage = result.receipt.coverage.find(
      ({ source, host }) => source === "issue time" && host === null
    );
    const detailText = coverage?.detail;
    expect(coverage).toMatchObject({ state: "partial", through: null });
    expect(detailText).toMatch(/completeness.*unconfirmed/i);
    expect(detailText).toContain("2026-12-23 04:25:01.125 UTC");
    const [countedDay, countedClock] = new Date(countedAt).toISOString().slice(0, -1).split("T");
    expect(detailText).toContain(`${countedDay} ${countedClock} UTC`);
    expect(detailText).toMatch(/\b0 selected\b/);
    expect(result.time).toMatchObject({ state: "available", reconciledSessions: 2 });
  }
);

test.each([
  ["denied", 403],
  ["absent", 404],
  ["empty", []],
  ["duplicate", [coverageRow, coverageRow]],
  ["invalid unsigned count", [{ ...coverageRow, pending_sessions: "-1" }]],
  ["incoherent certified interval", [{ ...coverageRow, first_complete_from: String(to + 1) }]],
  [
    "old queue snapshot",
    [
      {
        ...coverageRow,
        marker_through: String(to - 3 * day),
        refreshed_at: String(countedAt - 2 * day - 1),
        counted_at: String(countedAt - 2 * day),
      },
    ],
  ],
] as const)("a %s coverage receipt preserves the daily fallback", async (_, coverageReply) => {
  await using app = await fixture({ coverageReply });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = issueTimeSchema.parse(await response.json());
  expect(result.receipt.coverage).toContainEqual({
    source: "issue time",
    host: null,
    state: "unknown",
    through: null,
    detail: expect.stringMatching(/2026-12-16.*2026-12-23/),
  });
  expect(result.time).toMatchObject({ state: "available", reconciledSessions: 2 });
  expect(app.reads.coverage).toBe(1);
  expect(app.reads.dayStarts).toEqual([from]);
});

test.each([0, 1])(
  "the exact store horizon admits a split only at or after its millisecond (%s)",
  async (offset) => {
    const horizon = to - day + offset;
    await using app = await fixture({
      firstObservedDay: "2026-12-23",
      coverageReply: [
        {
          ...coverageRow,
          horizon: String(horizon),
          first_complete_from: null,
          initial_fill_pending: null,
        },
      ],
    });
    const daily = await app.get(issueTime, detail);
    const weekly = await app.get(issueTime, { ...detail, hours: "168" });
    expect(daily.status).toBe(200);
    expect(weekly.status).toBe(200);
    expect(await daily.json()).toMatchObject({
      time:
        offset === 0
          ? { state: "available" }
          : {
              state: "unavailable",
              reason: "before_observed_days",
              detail: expect.stringContaining("2026-12-22 04:25:01.126 UTC"),
            },
    });
    expect(await weekly.json()).toMatchObject({
      time: {
        state: "unavailable",
        reason: "before_observed_days",
        detail: expect.stringContaining(`2026-12-22 04:25:01.12${5 + offset} UTC`),
      },
    });
    expect(app.reads.splitStarts).toEqual(offset === 0 ? [to - day] : []);
    expect(app.reads.dayStarts).toEqual([horizon]);
  }
);

test("the global queue and the selected sessions without a store split are separate counts", async () => {
  await using app = await fixture({
    coverageReply: [{ ...coverageRow, pending_sessions: "123456" }],
    drop: true,
    mixed: "ambiguous",
  });
  const response = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(response.status).toBe(200);
  const result = scopeTimeSchema.parse(await response.json());
  expect(result.time).toMatchObject({
    state: "available",
    sessions: 3,
    reconciledSessions: 1,
    omissions: [
      { reason: "incomplete_split", count: 1 },
      { reason: "ambiguous_split", count: 1 },
    ],
  });
  const coverage = result.receipt.coverage.find(
    ({ source, host }) => source === "issue time" && host === null
  );
  expect(coverage?.detail).toMatch(/123,?456.*across all projects/i);
  expect(coverage?.detail).toMatch(/\b1 selected\b/);
});

test("a failed split read reports global progress without claiming a selected zero", async () => {
  await using app = await fixture({
    coverageReply: [{ ...coverageRow, pending_sessions: "123456" }],
    sourceError: true,
  });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = issueTimeSchema.parse(await response.json());
  const coverage = result.receipt.coverage.find(
    ({ source, host }) => source === "issue time" && host === null
  );
  expect(coverage?.detail).toMatch(/123,?456.*across all projects/i);
  expect(coverage?.detail).not.toMatch(/\bselected sessions?\b/);
  expect(result.time).toMatchObject({ state: "unavailable", reason: "source_error" });
});

test("an older writer keeps the daily fallback and cannot inherit another generation's receipt", async () => {
  await using app = await fixture({ coverageReply: [coverageRow] });
  // Every writer with issue time also stamps the session spans of the generation it publishes.
  app.model.db.run(
    "UPDATE generation SET id = 'older', work_sums_generation_id = 'older', session_spans_generation_id = 'older'"
  );
  app.model.db.run("UPDATE issue_time_observed_days SET generation_id = 'older'");
  app.model.db.run("UPDATE issue_time_active_generation SET generation_id = 'older'");
  const response = await app.get(issueTime, { ...detail, generation: "older" });
  expect(response.status).toBe(200);
  const result = issueTimeSchema.parse(await response.json());
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "issue time", host: null, through: null, state: "unknown" })
  );
  expect(result.time).toMatchObject({ state: "available", reconciledSessions: 2 });
});

test("a read-only saved model with no receipt serves its observed-day fallback", async () => {
  await using app = await fixture();
  app.model.db.run("PRAGMA query_only = ON");
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = issueTimeSchema.parse(await response.json());
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "issue time", host: null, through: null, state: "unknown" })
  );
  expect(result.time).toMatchObject({ state: "available", reconciledSessions: 2 });
});

test("malformed saved receipt text preserves the observed-day fallback", async () => {
  await using app = await fixture({ coverageReply: [coverageRow] });
  app.model.db.run("INSERT OR REPLACE INTO issue_time_generation VALUES (?, ?)", [
    app.generation.id,
    "{ invalid",
  ]);
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  const result = issueTimeSchema.parse(await response.json());
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "issue time", host: null, through: null, state: "unknown" })
  );
  expect(result.time).toMatchObject({ state: "available", reconciledSessions: 2 });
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

test("a previous issue-time writer cannot publish checks under the new recipe", async () => {
  await using app = await fixture();
  app.model.db.run("UPDATE generation SET id = 'earlier-writer'");
  app.model.db.run("UPDATE issue_time_observed_days SET generation_id = 'earlier-writer'");
  app.model.db.run("UPDATE issue_time_reconciled_generation SET generation_id = 'earlier-writer'");
  const response = await app.get(issueTime, { ...detail, generation: "earlier-writer" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    receipt: { generation: "earlier-writer" },
    time: { state: "unavailable", reason: "generation_not_prepared" },
  });
});

test("a generation whose issue-time step failed says the page is behind, and why", async () => {
  await using app = await fixture();
  app.model.db.run("UPDATE generation SET id = 'after-failure'");
  // The fixture's refresh kept the step's write under its surface name; a later one failed.
  const failed = app.model.db.run(
    "UPDATE surface_preparations SET failed_at = 2, reason = 'its refresh took longer than 60 s' WHERE surface = 'issue-time'"
  );
  expect(failed.changes).toBe(1);
  const response = await app.get(issueTime, { ...detail, generation: "after-failure" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      state: "unavailable",
      reason: "generation_not_prepared",
      detail:
        "Issue time is behind this generation: its refresh took longer than 60 s. The next refresh tries again.",
    },
  });
});

test("a generation with no issue-time publication has no amounts", async () => {
  await using app = await fixture();
  app.model.db.run("UPDATE generation SET id = 'no-issue-time'");
  const response = await app.get(issueTime, { ...detail, generation: "no-issue-time" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: { state: "unavailable", reason: "generation_not_prepared" },
  });
});

// Fails if issue time counts from session spans that a rolled-back writer left from another
// generation. Issue time never checked the spans itself: it answered from them until the read of
// session periods refused them.
test("issue time over stale session spans answers 503 as the Timeline does", async () => {
  await using app = await fixture();
  const reads: [string, Record<string, string>][] = [
    [issueTime, detail],
    [`${issueTime}/scope`, { root: "DEMO-1" }],
  ];
  for (const [path, query] of reads) expect((await app.get(path, query)).status).toBe(200);
  app.model.db.run("UPDATE generation SET session_spans_generation_id = 'older-generation'");
  for (const [path, query] of reads) {
    const response = await app.get(path, query);
    expect(response.status).toBe(503);
    expect(await response.json()).toEqual({
      error: {
        code: "model_unavailable",
        message: "The Timeline needs the next refresh before it can count sessions.",
      },
    });
  }
});

test.each([
  ["one-bucket", 2, 9_500, 0, 4_300],
  ["ambiguous", 1, 4_600, 4_900, 400],
] as const)(
  "stalled and interrupted time can contribute no active effort with %s",
  async (mixed, reconciledSessions, splitActiveMs, omittedActiveMs, waitingMs) => {
    await using app = await fixture({ mixed });
    const response = await app.get(issueTime, detail);
    expect(response.status).toBe(200);
    const result = await response.json();
    expect(result).toMatchObject({
      time: {
        state: "available",
        sessions: 2,
        reconciledSessions,
        totalActiveMs: 9_500,
        splitActiveMs,
        omittedActiveMs,
        waitingMs,
        omissions: mixed === "one-bucket" ? [] : [{ reason: "ambiguous_split", count: 1 }],
        breakdown: { directUniqueMs: splitActiveMs },
      },
    });
    if (mixed === "ambiguous") {
      expect(result.receipt.coverage).toContainEqual(
        expect.objectContaining({
          source: "issue time",
          host: "host-a",
          state: "partial",
        })
      );
    }
  }
);

test("checks store working before deriving active effort in a single mixed bucket", async () => {
  await using app = await fixture({ mixed: "one-bucket", driftInMixedWork: true });
  const response = await app.get(issueTime, detail);
  const timeline = await app.get("/api/timeline/roles", detail);
  expect(response.status).toBe(200);
  expect(timeline.status).toBe(200);
  const { time } = await response.json();
  const native = (await timeline.json()).roles[0].timeByPart.work;
  expect(native).toBe(9_500);
  expect(time).toMatchObject({
    state: "available",
    sessions: 2,
    reconciledSessions: 1,
    totalActiveMs: native,
    splitActiveMs: 4_600,
    omittedActiveMs: 4_900,
    waitingMs: 400,
    omissions: [{ reason: "unreconciled_split", count: 1 }],
  });
});

test("waiting can be verified while the row's zero known active effort is unknown", async () => {
  await using app = await fixture({ mixed: "zero-active", pending: "host-b" });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      state: "available",
      sessions: 2,
      reconciledSessions: 1,
      omissions: [{ reason: "pending_certification", count: 1 }],
      totalActiveMs: null,
      splitActiveMs: 0,
      omittedActiveMs: null,
      waitingMs: 3_900,
    },
  });
});

test("opposite working and waiting errors cannot cancel for one session", async () => {
  await using app = await fixture({ channelOffset: 2 });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      state: "available",
      totalActiveMs: 18_500,
      splitActiveMs: 13_900,
      omittedActiveMs: 4_600,
      waitingMs: 3_900,
      omissions: [{ reason: "unreconciled_split", count: 1 }],
    },
  });
});

test.each([
  ["active", 17_900, 4_000],
  ["waiting", 18_500, 4_600],
] as const)(
  "compares both clocks inside a claim that clips %s",
  async (membership, totalActiveMs, omittedActiveMs) => {
    await using app = await fixture({ membership });
    for (const [path, params, additional] of [
      [issueTime, detail, 0],
      [`${issueTime}/scope`, { root: "DEMO-1" }, 6_000],
    ] as const) {
      const response = await app.get(path, params);
      expect(response.status).toBe(200);
      const result = await response.json();
      expect(result).toMatchObject({
        time: {
          state: "available",
          totalActiveMs: totalActiveMs + additional,
          splitActiveMs: 13_900 + additional,
          omittedActiveMs,
          waitingMs: 3_900,
          omissions: [{ reason: "outside_measured_period", count: 1 }],
        },
      });
      expect(result.receipt.coverage).toContainEqual(
        expect.objectContaining({
          source: "issue time",
          host: "host-b",
          state: "partial",
        })
      );
    }
  }
);

test.each([
  [2, -1],
  [1, 1],
] as const)(
  "does not compound 1 ms tolerances when the bounded clock clips %s ms and the store differs by %s ms",
  async (membership, splitDifference) => {
    await using app = await fixture({ membership, splitDifference });
    const response = await app.get(issueTime, detail);
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      time: {
        state: "available",
        totalActiveMs: 18_500 - membership,
        splitActiveMs: 13_900,
        omittedActiveMs: 4_600 - membership,
        omissions: [{ reason: "outside_measured_period", count: 1 }],
      },
    });
  }
);

test("a corrupted bucket cannot reconcile merely because a claim clips the same amount", async () => {
  await using app = await fixture({ membership: "active" });
  const updated = app.model.db.run(
    "UPDATE issue_time_active_parts SET active_ms = active_ms - 600 WHERE from_at = ? AND host = 'host-b'",
    [to - day]
  );
  expect(updated.changes).toBe(1);
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      state: "available",
      totalActiveMs: 17_900,
      splitActiveMs: 13_900,
      omittedActiveMs: 4_000,
      omissions: [{ reason: "unreconciled_split", count: 1 }],
    },
  });
});

test("scope clocks merge overlapping claims before checking the full-session split", async () => {
  await using app = await fixture({ membership: "overlap" });
  const issue = await app.get(issueTime, detail);
  expect(issue.status).toBe(200);
  expect(await issue.json()).toMatchObject({
    time: {
      totalActiveMs: 16_900,
      splitActiveMs: 13_900,
      omittedActiveMs: 3_000,
      waitingMs: 3_900,
    },
  });
  const scope = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(scope.status).toBe(200);
  expect(await scope.json()).toMatchObject({
    time: {
      totalActiveMs: 24_500,
      splitActiveMs: 24_500,
      omittedActiveMs: 0,
      waitingMs: 4_300,
      omissions: [],
    },
  });
});

test("a changed stored active bucket cannot verify against its own sum", async () => {
  await using app = await fixture();
  const activeParts = app.model.db
    .query("SELECT 1 FROM sqlite_schema WHERE name = 'issue_time_active_parts'")
    .get();
  const updated = app.model.db.run(
    activeParts
      ? "UPDATE issue_time_active_parts SET active_ms = active_ms + 2 WHERE from_at = ? AND host = 'host-b'"
      : "UPDATE issue_time_parts SET classified_ms = classified_ms + 2 WHERE from_at = ? AND host = 'host-b'",
    [to - day]
  );
  expect(updated.changes).toBe(1);
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    time: {
      totalActiveMs: 18_500,
      splitActiveMs: 13_900,
      omittedActiveMs: 4_600,
      omissions: [{ reason: "unreconciled_split", count: 1 }],
    },
  });
});
