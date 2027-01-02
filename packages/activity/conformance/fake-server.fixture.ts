/*
 * A stand-in server for the driver's tests: it answers the version 2 routes and the
 * `/api/v2/openapi` document from fixed values, with the refusals the API design lists, and gives
 * the page's numbers as an oracle. The tests drive the driver against this, never against the real
 * service, so they run in the suite.
 *
 * Every name here is made up: the project GROVE, the experiment grove-run, the repository grove/proofs.
 */

import type { Experiment } from "../server/surfaces/experiment/contract";
import type { Oracle } from "./experiment-api";
import type { Json } from "./pointer";

export const window = { from: "2026-12-26T00:00:00Z", to: "2026-12-27T00:00:00Z" };
export const project = "GROVE";
export const label = "experiment:grove-run";
export const experiment = "grove-run";
export const itemPath = `/api/v2/projects/${project}/activity/experiments/${label}`;
export const collectionPath = `/api/v2/projects/${project}/activity/experiments`;

/** The sources' own observation, and when the read model's generation was published. */
const observed = window.to;
const generationPublished = "2026-12-27T00:02:00Z";
/** The record's one reading in the window, and its last read, before the window's end. */
const recordAt = "2026-12-26T06:00:00Z";
const recordReadAt = "2026-12-26T20:00:00Z";
const recordPastRead = `its record was last read at ${recordReadAt}, so the window after that read is not read yet`;
/** The grader's counts over the window: one point reading is no change, and no reading judges functions. */
const onePointReading = `no reading of the record in the seven days before the window holds the grader's point theorems (checked.points), and the window holds only one, so the change over the window is not known`;
const noFunctionReading = `no reading of the record in the window holds the grader's function verdicts (functions.proved and functions.linked where functions.judged is 1); the record was last read at ${recordReadAt}`;
const published = "2026-12-26T23:00:00Z";
const shellMs = 600_000;
const workMs = 7_200_000;
const usd = 12.5;

const roleParts = {
  work: workMs,
  waiting: 1_800_000,
  stalled: 0,
  interrupted: 0,
  outsideClassifier: 0,
  residualGap: 600_000,
  unknown: 0,
};

const sessionParts = (work: number) => ({
  work,
  waiting: 900_000,
  stalled: 0,
  interrupted: 0,
  outsideClassifier: 0,
  residualGap: 300_000,
  unknown: 0,
});

const pageSession = (sessionId: string, work: number, cost: number) => ({
  host: "rig-a",
  sessionId,
  role: "builder",
  issueKey: "GROVE-1",
  title: null,
  workMs: work,
  workMsReason: null,
  parts: sessionParts(work),
  usd: cost,
  usdReason: null,
  tools: [{ class: "shell", ms: work === 4_200_000 ? 400_000 : 200_000 }],
});

/** The page's own reading of the experiment, as the reader gives it. */
export function pageAnswer(): Experiment {
  return {
    receipt: {
      scope: { kind: "label", project, label },
      window,
      label: `${project}/${label}`,
      generation: "g1",
      publishedAt: generationPublished,
      coverage: [
        { source: "read model", host: null, through: window.to, state: "complete", detail: null },
      ],
      refreshError: null,
      dataThrough: window.to,
    },
    graded: {
      reason: "no grade run of the experiment is registered",
      measures: [
        {
          measure: "proofs",
          coverage: [
            {
              coveredFrom: window.from,
              coveredUntil: window.to,
              listedAt: "2026-12-26T23:30:00Z",
              state: "complete",
              reason: null,
            },
          ],
          before: null,
          runs: [],
          added: null,
          reason: "no graded run in the window",
        },
      ],
    },
    proofs: {
      points: {
        start: null,
        end: 7,
        added: null,
        from: null,
        through: recordAt,
        coversWindow: null,
        total: 12,
        reason: onePointReading,
      },
      functions: {
        start: null,
        end: null,
        added: null,
        from: null,
        through: null,
        coversWindow: null,
        total: null,
        reason: noFunctionReading,
        linked: null,
        unmeasured: null,
      },
    },
    mergedPulls: {
      repositories: [{ repo: "grove/proofs", repositoryId: 7, runKey: "run-a" }],
      merges: 2,
      reason: null,
      days: [{ day: "2026-12-26T00:00:00Z", merges: 2 }],
      pulls: [
        {
          repo: "grove/proofs",
          repositoryId: 7,
          runKey: "run-a",
          number: 11,
          sha: "a1a1a1",
          mergedAt: "2026-12-26T09:00:00Z",
        },
        {
          repo: "grove/proofs",
          repositoryId: 7,
          runKey: "run-a",
          number: 12,
          sha: "b2b2b2",
          mergedAt: "2026-12-26T12:00:00Z",
        },
      ],
    },
    roles: [
      {
        role: "builder",
        sessions: 2,
        parts: roleParts,
        workMsReason: null,
        states: { model: 5_400_000, tool: 1_800_000 },
        top: [pageSession("s-1", 4_200_000, 7.5), pageSession("s-2", 3_000_000, 5)],
        usd,
        usdReason: null,
        unmeasured: 0,
      },
    ],
    total: { sessions: 2, parts: roleParts, workMsReason: null, unmeasured: 0 },
    tools: {
      state: "costed",
      from: window.from,
      through: window.to,
      classes: [{ class: "shell", ms: shellMs, calls: 12, byRole: { builder: shellMs } }],
    },
    cost: { usd, usdReason: null, unpriced: 0, uncosted: 0 },
    others: {
      hosts: ["rig-a"],
      sessions: 1,
      sessionsReason: null,
      usd: 0.75,
      usdReason: null,
      tools: [{ class: "shell", ms: 1_000, calls: 2 }],
      toolsReason: null,
    },
    record: {
      metrics: ["checked.points", "total.points"],
      runs: [
        {
          experiment: "grove-run",
          runId: "grove-run-1",
          runName: "",
          repository: "fixture-grove/oak-lab",
          readings: [
            { at: recordAt, step: 3, values: { "checked.points": 7, "total.points": 12 } },
          ],
          reason: recordPastRead,
          version: recordAt,
        },
      ],
      reason: null,
    },
    sources: {
      sessions: { observedAt: observed, reason: null },
      calls: { observedAt: observed, reason: null },
      merges: { observedAt: observed, reason: null, version: "p-1", publishedAt: published },
      grades: {
        observedAt: observed,
        reason: "no grade run of the experiment is registered",
        version: null,
        publishedAt: null,
      },
      record: {
        observedAt: recordReadAt,
        version: recordAt,
        reason: `grove-run's record was last read at ${recordReadAt}`,
      },
    },
    notes: ["the window's edges are read from timed rows"],
  };
}

const noToolWork = "session hours give no tool work by class";

const apiSession = (sessionId: string, work: number, cost: number): Json => ({
  host: "rig-a",
  session_id: sessionId,
  role: "builder",
  issue_key: "GROVE-1",
  started_at: "2026-12-26T01:00:00Z",
  ended_at: "2026-12-26T06:00:00Z",
  hours: 5,
  hours_unknown: null,
  open_ms: work + 900_000,
  open_ms_unknown: null,
  parts: {
    work,
    waiting: 900_000,
    stalled: 0,
    interrupted: 0,
    outside_classifier: 0,
    residual_gap: 300_000,
    unknown: 0,
    model_work: null,
  },
  parts_unknown: [
    { part: "model_work", reason: "session hours give no model time net of failed requests" },
  ],
  parts_may_include: [],
  states: { model: 2_700_000, tool: 900_000 },
  tools: [
    {
      class: "shell",
      ms: work === 4_200_000 ? 400_000 : 200_000,
      work_ms: null,
      starts: work === 4_200_000 ? 8 : 4,
    },
  ],
  tools_unknown: null,
  tools_work_unknown: noToolWork,
  model_calls: 40,
  calls_unknown: null,
  usd: cost,
  usd_unknown: null,
  unpriced: 0,
});

// The answer sends the exact decimal of its nanoseconds; the page's read rounds to whole
// milliseconds, so the two sides hold the same duration written to different precisions.
const apiParts = (parts: typeof roleParts): Json => ({
  work: parts.work + 0.000123,
  waiting: parts.waiting,
  stalled: parts.stalled,
  interrupted: parts.interrupted,
  outside_classifier: parts.outsideClassifier,
  residual_gap: parts.residualGap,
  unknown: parts.unknown,
  model_work: null,
});

/** The same experiment as the version 2 item route answers it. */
export function itemAnswer(): Json {
  const sessions = [apiSession("s-1", 4_200_000, 7.5), apiSession("s-2", 3_000_000, 5)];
  return {
    experiment,
    label,
    window,
    total: {
      sessions: 2,
      sessions_unknown: null,
      hours: 10,
      hours_unknown: null,
      open_ms: 10_000_000,
      open_ms_unknown: null,
      parts: apiParts(roleParts),
      parts_unknown: [
        { part: "model_work", reason: "session hours give no model time net of failed requests" },
      ],
      parts_may_include: [],
      unmeasured: 0,
      tools: [{ class: "shell", ms: shellMs, work_ms: null, starts: 12 }],
      tools_unknown: null,
      tools_work_unknown: noToolWork,
    },
    roles: [
      {
        role: "builder",
        sessions: 2,
        sessions_unknown: null,
        hours: 10,
        hours_unknown: null,
        parts: apiParts(roleParts),
        parts_unknown: [
          { part: "model_work", reason: "session hours give no model time net of failed requests" },
        ],
        parts_may_include: [],
        states: { model: 5_400_000, tool: 1_800_000 },
        tools: [{ class: "shell", ms: shellMs, work_ms: null, starts: 12 }],
        tools_unknown: null,
        tools_work_unknown: noToolWork,
        model_calls: 80,
        calls_unknown: null,
        usd,
        usd_unknown: null,
        unpriced: 0,
        unmeasured: 0,
        top: sessions,
        top_unknown: null,
      },
    ],
    sessions,
    cost: {
      usd,
      usd_unknown: null,
      model_calls: 80,
      unpriced: 0,
      uncosted: 0,
      calls_unknown: null,
    },
    others: {
      hosts: ["rig-a"],
      sessions: 1,
      sessions_unknown: null,
      usd: 0.75,
      usd_unknown: null,
      tools: [{ class: "shell", ms: 1_000, work_ms: null, starts: 2 }],
      tools_unknown: null,
      tools_work_unknown: noToolWork,
    },
    merged_pulls: {
      repositories: ["grove/proofs"],
      merges: 2,
      reason: null,
      days: [{ day: "2026-12-26T00:00:00Z", merges: 2 }],
      pulls: [
        { repo: "grove/proofs", number: 11, sha: "a1a1a1", merged_at: "2026-12-26T09:00:00Z" },
        { repo: "grove/proofs", number: 12, sha: "b2b2b2", merged_at: "2026-12-26T12:00:00Z" },
      ],
    },
    proofs: {
      points: {
        start: null,
        end: 7,
        added: null,
        from: null,
        through: recordAt,
        covers_window: null,
        total: 12,
        reason: onePointReading,
      },
      functions: {
        start: null,
        end: null,
        added: null,
        from: null,
        through: null,
        covers_window: null,
        total: null,
        linked: null,
        unmeasured: null,
        reason: noFunctionReading,
      },
    },
    per_proof: {
      points: {
        work_ms: null,
        work_ms_reason: onePointReading,
        usd: null,
        usd_reason: onePointReading,
        added: null,
      },
      functions: {
        work_ms: null,
        work_ms_reason: noFunctionReading,
        usd: null,
        usd_reason: noFunctionReading,
        added: null,
      },
    },
    grades: {
      measures: [
        {
          measure: "proofs",
          coverage: [
            {
              covered_from: window.from,
              covered_until: window.to,
              listed_at: "2026-12-26T23:30:00Z",
              state: "complete",
              reason: null,
            },
          ],
          before: null,
          runs: [],
          added: null,
          reason: "no graded run in the window",
        },
      ],
      reason: "no grade run of the experiment is registered",
    },
    // The page's one record run, as the design maps it: its empty name is null, and the reason
    // beside its readings says what they may miss.
    record: {
      metrics: ["checked.points", "total.points"],
      run_id: "grove-run-1",
      run_name: null,
      repository: "fixture-grove/oak-lab",
      readings: [{ at: recordAt, step: 3, values: { "checked.points": 7, "total.points": 12 } }],
      reason: null,
      readings_unknown: recordPastRead,
    },
    sources: {
      sessions: {
        observed_at: observed,
        version: generationPublished,
        published_at: generationPublished,
        reason: null,
      },
      calls: {
        observed_at: observed,
        version: generationPublished,
        published_at: generationPublished,
        reason: null,
      },
      merges: {
        observed_at: observed,
        version: "p-1",
        published_at: published,
        reason: null,
      },
      grades: {
        observed_at: observed,
        version: null,
        published_at: null,
        reason: "no grade run of the experiment is registered",
      },
      record: {
        observed_at: recordReadAt,
        version: recordAt,
        published_at: recordAt,
        reason: `grove-run's record was last read at ${recordReadAt}`,
      },
    },
    notes: ["the window's edges are read from timed rows"],
  };
}

const anyText = { type: "string" };
const anyNumber = { type: ["integer", "number", "null"] };
const anything = {};

/**
 * The document the fake publishes. It is the fixture's own, not the server's: these tests drive
 * the driver, and the real routes' schemas are checked where the driver runs against them.
 */
export function openApiDocument(
  itemRequired: readonly string[],
  itemKeys: readonly string[] = ["from", "to", "include"]
): Json {
  const item = {
    type: "object",
    properties: {
      experiment: { type: "string", pattern: "^[a-z][a-z0-9-]{1,29}$" },
      label: { type: ["string", "null"] },
      window: {
        type: "object",
        properties: { from: anyText, to: anyText },
        required: ["from", "to"],
      },
      total: anything,
      roles: { type: "array", items: anything },
      sessions: { type: "array", items: anything },
      cost: anything,
      others: anything,
      merged_pulls: anything,
      proofs: anything,
      per_proof: anything,
      grades: anything,
      record: anything,
      sources: anything,
      notes: { type: "array", items: anyText },
    },
    required: [...itemRequired],
  };
  const list = {
    type: "object",
    properties: {
      items: { type: "array", items: anything },
      total: anyNumber,
      total_unknown: anything,
      limit: anyNumber,
      offset: anyNumber,
      window: anything,
    },
    required: ["items", "total", "limit", "offset", "window"],
    additionalProperties: false,
  };
  const answer = (schema: unknown, keys: readonly string[]) => ({
    get: {
      parameters: keys.map((name) => ({ name, in: "query", required: name !== "include" })),
      responses: {
        200: { description: "Success", content: { "application/json": { schema } } },
        400: {
          description: "Bad Request",
          content: {
            "application/problem+json": { schema: { $ref: "#/components/schemas/Problem" } },
          },
        },
      },
    },
  });
  return {
    openapi: "3.1.0",
    info: { title: "Fake Activity API v2", version: "2" },
    // The real document names a route by its template, never by one experiment's path.
    paths: {
      "/api/v2/projects/{key}/activity/experiments/{label}": answer(item, itemKeys),
      "/api/v2/projects/{key}/activity/experiments": answer(list, [
        "from",
        "to",
        "limit",
        "offset",
      ]),
    },
    components: { schemas: { Problem: { type: "object", required: ["code", "error"] } } },
  } as Json;
}

export interface FakeOptions {
  /** Members the published document requires of the item answer. */
  itemRequired?: readonly string[];
  /** Change the item answer the route sends. */
  item?: (answer: Json) => Json;
  /** Change the collection answer the route sends. */
  list?: (answer: Json) => Json;
  /** The query keys the item route declares and reads; `include` is one of them by default. */
  itemKeys?: readonly string[];
  /** Change the page's answer; the second read is the one after the API read. */
  page?: (answer: Experiment, read: number) => Experiment;
  /** Answer a query key the route does not read with 200 instead of a refusal. */
  acceptUnknownKey?: true;
}

const problem = (status: number, code: string, members: Record<string, unknown> = {}) =>
  new Response(
    JSON.stringify({
      type: "about:blank",
      title: status === 400 ? "Bad Request" : "Error",
      status,
      detail: `${code} on this request`,
      code,
      error: `${code} on this request`,
      ...members,
    }),
    { status, headers: { "Content-Type": "application/problem+json" } }
  );

const sevenDays = 7 * 24 * 3_600_000;

function refusal(url: URL, declared: readonly string[], accept: boolean): Response | null {
  for (const key of url.searchParams.keys())
    if (!declared.includes(key) && !accept)
      return problem(400, "QUERY_KEY_UNKNOWN", { key, declared: [...declared].toSorted() });
  const from = url.searchParams.get("from");
  const to = url.searchParams.get("to");
  if (from === null || to === null) return problem(400, "INVALID_QUERY", {});
  const [start, end] = [Date.parse(from), Date.parse(to)];
  if (!Number.isFinite(start) || !Number.isFinite(end) || start >= end)
    return problem(400, "INVALID_QUERY", {});
  if (end - start > sevenDays) return problem(400, "INVALID_QUERY", {});
  const limit = url.searchParams.get("limit");
  if (limit !== null && !/^(?:[1-9]|[1-9]\d|1\d\d|200)$/.test(limit))
    return problem(400, "INVALID_LIMIT", {});
  const offset = url.searchParams.get("offset");
  if (offset !== null && !/^\d+$/.test(offset)) return problem(400, "INVALID_OFFSET", {});
  return null;
}

export interface Fake {
  base: URL;
  stop(): void;
  /** The page's numbers, with the change `page` asks for. */
  oracle: Oracle;
  pageReads: number;
  /** The query string of each read of the item route, in order. */
  itemQueries: readonly string[];
}

/** A server that answers like the prototype, with the changes `options` asks for. */
export function startFake(options: FakeOptions = {}): Fake {
  const state = { pageReads: 0, itemQueries: [] as string[] };
  const itemKeys = options.itemKeys ?? ["from", "to", "include"];
  const document = openApiDocument(options.itemRequired ?? ["experiment", "window"], itemKeys);
  const served = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request) {
      const url = new URL(request.url);
      // A router gives a path parameter decoded, so `experiment%3Agrove-run` reaches the item route.
      const path = decodeURIComponent(url.pathname);
      if (path === "/api/v2/openapi") return Response.json(document);
      if (path === itemPath) {
        state.itemQueries.push(url.search);
        const refused = refusal(url, itemKeys, options.acceptUnknownKey === true);
        if (refused !== null) return refused;
        const answer = itemAnswer();
        return Response.json(options.item?.(answer) ?? answer);
      }
      if (path === collectionPath) {
        const refused = refusal(
          url,
          ["from", "to", "limit", "offset"],
          options.acceptUnknownKey === true
        );
        if (refused !== null) return refused;
        const limit = Number(url.searchParams.get("limit") ?? "50");
        const list = {
          items: [{ label, experiment, sessions: 2, sessions_unknown: null }].slice(0, limit),
          total: 1,
          total_unknown: null,
          limit,
          offset: Number(url.searchParams.get("offset") ?? "0"),
          window,
        };
        return Response.json(options.list?.(list) ?? list);
      }
      return problem(404, "NO_ROUTE");
    },
  });
  return {
    base: new URL(served.url.href),
    stop: () => served.stop(true),
    oracle: {
      name: "the fake's page",
      read: async () => {
        state.pageReads += 1;
        const answer = pageAnswer();
        return { experiment: options.page?.(answer, state.pageReads) ?? answer };
      },
    },
    get pageReads() {
      return state.pageReads;
    },
    get itemQueries() {
      return state.itemQueries;
    },
  };
}
