import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { createReader } from "../../sources/store";
import type { Evidence, Sources } from "../../sources/types";
import { loadSurfaceModules } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";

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

const sessions = [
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
] satisfies Array<{
  host: string;
  sessionId: string;
  ties: [string, Evidence][];
  start: number;
  end: number;
  clock: [string, number][];
}>;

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
  day: sourceDay,
}));

async function fixture(
  options: {
    drop?: boolean;
    swap?: boolean;
    pending?: boolean;
    sourceError?: boolean;
    coverageError?: boolean;
    sharedElsewhere?: boolean;
  } = {}
) {
  const sources: Sources = {
    async *issues() {
      yield* issues;
    },
    async *memberships() {
      for (const { host, sessionId, ties, start, end } of sessions)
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
          };
    },
    async *transcriptSpans() {
      for (const { host, sessionId, start, end } of sessions)
        yield { host, sessionId, from: start, to: end - 1 };
    },
    async *intervalRevisions() {
      for (const { host, sessionId } of sessions)
        yield { host, sessionId, revision, certified: !(options.pending && host === "host-b") };
    },
    async *intervals(cut) {
      for (const { host, sessionId, start, clock } of sessions) {
        let at = start;
        const intervals = clock.map(([state, duration]) => {
          const row = { from: at, to: at + duration, state, classifier: "classifier-1", revision };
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
    async *activity() {},
    async *markers() {},
    async transcript() {
      return [];
    },
  };
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const query = String(form.get("query"));
      if (query.includes("events.session_issue_time_coverage")) {
        if (options.coverageError) return new Response(null, { status: 404 });
        return Response.json({
          horizon: String(Date.parse("2026-12-15T00:00:00Z")),
          marker_through: String(to),
          refreshed_at: String(to),
          first_complete_from: String(to - 7 * day),
          initial_fill_pending: "0",
          pending_sessions: "0",
        });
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
        .filter(({ host }) => !options.drop || host !== "host-b")
        .flatMap((row) => {
          if (row.session_id === "zero" && lower === to - 7 * day)
            return [{ ...row, day: "2026-12-22", working_s: 1, missing_s: 4 }];
          if (options.swap && row.session_id === "same" && row.attribution === "claim")
            return [{ ...row, working_s: row.host === "host-a" ? 1.7 : 3.6 }];
          if (options.sharedElsewhere && row.session_id === "same" && row.issue_key === "OTHER-1")
            return [
              {
                ...row,
                attribution: "shared",
                issue_key: "",
                issues: ["DEMO-2", "OTHER-1"],
                working_s: 0.5,
              },
              {
                ...row,
                attribution: "inherited",
                issue_key: "",
                issues: ["DEMO-2"],
                working_s: 0.2,
                waiting_s: 0,
              },
            ];
          return [row];
        });
      return new Response(rows.map((row) => JSON.stringify(row)).join("\n"));
    },
  });
  const registry = registerSurfaces(
    await loadSurfaceModules(),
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
        outsideClassifierMs: 11_000,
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
  const response = await app.get(`${issueTime}/scope`, { root: "DEMO-1" });
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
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
        outsideClassifierMs: 11_000,
      },
    },
  });
});

test("issue detail separates shared time involving other issues from its own candidates", async () => {
  await using app = await fixture({ sharedElsewhere: true });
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
      breakdown: { classifiedMs: 0, outsideClassifierMs: 3_000 },
    },
  });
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

test("an absent store coverage view leaves the publication readable with unknown coverage", async () => {
  await using app = await fixture({ coverageError: true });
  const response = await app.get(issueTime, detail);
  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    receipt: {
      generation: app.generation.id,
      coverage: expect.arrayContaining([
        expect.objectContaining({ source: "issue time", host: null, state: "unknown" }),
      ]),
    },
  });
});

test("the horizon and an unprepared custom window have separate explanations", async () => {
  await using app = await fixture();
  const historical = await app.get(issueTime, {
    ...detail,
    from: "2026-12-14T00:00:00Z",
    to: "2026-12-15T00:00:00Z",
  });
  expect(historical.status).toBe(200);
  expect(await historical.json()).toMatchObject({
    time: { state: "unavailable", reason: "before_horizon" },
  });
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
