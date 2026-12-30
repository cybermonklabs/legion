import { expect, test } from "bun:test";
import { workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import type { Model } from "../../model";
import {
  partsUnknownOf,
  type SessionInput,
  type StateInterval,
  splitSession,
} from "../../model/time-split";
import { workHours } from "../../model/work-sums";
import type { SurfaceDependencies } from "../../surface-modules";
import { routes } from "./index";
import { mergeFactsSurface } from "./merges";
import {
  costHour,
  day,
  experimentModel,
  hour,
  measured,
  mergesRead,
  prepared,
  proofMerged,
} from "./read.fixture";
import { experimentSurface } from "./storage";
import { experimentTimeSplitSurface, storedSession, writeStoredSession } from "./time-split-store";
import { comparisonReader } from "./v2";

const caller = { "Tailscale-User-Login": "operator@example.com" };
const item = "/api/v2/activity/experiments/forest-exp-a";
const comparisonPath = "/api/v2/activity/experiment-comparison";
const second = ["box-1", "no-coverage"] as const;
const minute = 60_000;
const at = (minutes: number, start = day.from) => start + minutes * minute;
const nsPerMs = 1_000_000n;
const rateLimit = "stopReason: error\n429 Rate limit reached for requests";
const netModel = "session hours give no model time net of failed requests";
const noToolWork = "session hours give no tool work by class";

type Key = readonly [string, string];
type Call = { class: string; from: number; to: number };
/** A session's records: its R6 intervals, its calls, and the ends of its failed model requests. */
type Records = { intervals: StateInterval[]; calls: Call[]; failures: number[] };

const interval = (state: string, from: number, to: number): StateInterval => ({
  state,
  from,
  to,
  waitKind: "",
  targets: [],
});

async function get(model: Model, path: string, query: Record<string, string>) {
  const url = new URL(path, "http://activity.test");
  for (const [key, value] of Object.entries(query)) url.searchParams.append(key, value);
  const response = await createHandler(routes({ model } as unknown as SurfaceDependencies))(
    new Request(url, { headers: caller })
  );
  return { status: response.status, body: await response.json() };
}

/** `forest-exp-a` with only `measured`, its work, tool time and cost read through the day. */
function splitModel() {
  const model = experimentModel();
  model.db.run(
    "DELETE FROM experiment_memberships WHERE session_id NOT IN ('measured', 'no-coverage')"
  );
  model.db.run("INSERT INTO session_work_coverage VALUES ('box-1', 'no-coverage', ?)", [day.to]);
  prepared(model, experimentSurface, "g", day.to);
  model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  model.db.run("INSERT INTO experiment_time_split_read VALUES (1, 'g', ?)", [day.to]);
  prepared(model, experimentTimeSplitSurface, "g", day.to);
  return model;
}

/** The session hours of `records`, as the work sums and the call hours keep them. */
function hoursOf(model: Model, [host, session]: Key, { intervals, calls }: Records) {
  for (const state of new Set(intervals.map(({ state }) => state))) {
    const own = intervals.filter((row) => row.state === state);
    for (const row of workHours(
      own.map(({ from }) => from),
      own.map(({ to }) => to),
      day.from
    ))
      model.db.run("INSERT INTO work_hours VALUES (?, ?, ?, ?, ?, ?, ?, ?)", [
        host,
        session,
        row.hour,
        state,
        workTimeClassification.classifierVersion,
        row.ms,
        row.slope,
        row.edges,
      ]);
  }
  const rows = new Map<string, { ms: number; starts: number; slices: number[][] }>();
  for (const call of calls)
    for (let start = Math.floor(call.from / hour) * hour; start < call.to; start += hour) {
      const lo = Math.max(call.from, start);
      const hi = Math.min(call.to, start + hour);
      const starts = call.from === lo ? 1 : 0;
      const key = JSON.stringify([start, call.class]);
      const row = rows.get(key) ?? { ms: 0, starts: 0, slices: [] };
      row.ms += hi - lo;
      row.starts += starts;
      row.slices.push([lo - start, hi - start, starts]);
      rows.set(key, row);
    }
  for (const [key, { ms, starts, slices }] of rows) {
    const [start, name] = JSON.parse(key) as [number, string];
    model.db.run("INSERT INTO experiment_tool_hours VALUES (?, ?, ?, ?, ?, ?)", [
      host,
      session,
      start,
      name,
      ms,
      starts,
    ]);
    model.db.run("INSERT INTO experiment_tool_slices VALUES (?, ?, ?, ?, ?)", [
      host,
      session,
      start,
      name,
      JSON.stringify(slices),
    ]);
  }
}

/** T1's input for `records` over the day. */
function inputOf(
  { intervals, calls, failures }: Records,
  over: Partial<SessionInput> = {}
): SessionInput {
  return {
    kind: "other",
    repository: "acme/exp-a",
    span: { from: day.from, to: day.to },
    set: {
      classifier: workTimeClassification.classifierVersion,
      classified: { from: day.from, to: day.to },
      intervals,
      facts: null,
    },
    messages: failures.map((end) => ({
      at: end,
      role: "assistant",
      kind: "error",
      text: rateLimit,
    })),
    edges: [],
    lastMessage: null,
    callClasses: new Map(),
    jobs: [],
    envoyCalls: [],
    cutCalls: [],
    unparsed: [],
    declaredWaits: [],
    pullRequests: new Map(),
    legion: null,
    lostIntervals: [],
    asks: [],
    toolCalls: calls.map((call, index) => ({ callId: `c${index}`, ...call })),
    covered: {
      jobs: { from: -Infinity, to: Infinity },
      admission: { from: -Infinity, to: Infinity },
    },
    ...over,
  };
}

const dayNs = { fromNs: BigInt(day.from) * nsPerMs, toNs: BigInt(day.to) * nsPerMs };

/** T1's split of `input` over the day, kept as the refresh keeps it. */
function keepSplit(model: Model, [host, session]: Key, input: SessionInput) {
  const read = { from: day.from, to: day.to, spanTo: day.to, retry: false };
  writeStoredSession(model.db, host, session, storedSession(read, splitSession(input, dayNs)));
}

/**
 * In the day's first two hours: a failed request of 10 minutes, 40 minutes of model work, and 40
 * minutes of tool work with `bash` open throughout and `edit` open for 10 of them.
 */
const firstHours: Records = {
  intervals: [
    interval("model", at(5), at(15)),
    interval("model", at(20), at(50)),
    interval("tool_work", at(50), at(90)),
    interval("model", at(90), at(100)),
  ],
  calls: [
    { class: "bash", from: at(50), to: at(90) },
    { class: "edit", from: at(60), to: at(70) },
  ],
  failures: [at(15)],
};

/** The members of an answer row that T1's split fills. */
type Row = {
  session_id?: string;
  parts: { work: number | null; model_work: number | null; failed_request_in_model: number | null };
  parts_unknown: { part: string; reason: string }[];
  states: { model?: number };
  tools: { class: string; work_ms: number | null }[];
  tools_work_unknown: string | null;
};

type Members = {
  model_work: number | null;
  failed_request_in_model: number | null;
  unknown: { part: string; reason: string }[];
  tools: [string, number | null][];
  tools_work_unknown: string | null;
};

const sessionRow = (body: { sessions: Row[] }, id: string) =>
  body.sessions.find(({ session_id }) => session_id === id) as Row;

const members = (row: Row): Members => ({
  model_work: row.parts.model_work,
  failed_request_in_model: row.parts.failed_request_in_model,
  unknown: row.parts_unknown.filter(({ part }) =>
    ["model_work", "failed_request_in_model"].includes(part)
  ),
  tools: row.tools.map(({ class: name, work_ms }) => [name, work_ms]),
  tools_work_unknown: row.tools_work_unknown,
});

test("T1's model work, failed requests in model and tool work by class reach the session, its role, its top row and the total", async () => {
  using model = splitModel();
  hoursOf(model, measured, firstHours);
  keepSplit(model, measured, inputOf(firstHours));
  const served = await get(model, item, {
    from: "2026-12-26T00:00:00Z",
    to: "2026-12-26T02:00:00Z",
    include: "sessions",
  });
  expect(served.status).toBe(200);
  // 30 + 10 minutes of model work, the 10-minute failed request, and the tool work: `bash` alone
  // for 30 minutes and with `edit` for 10, which the two share at 5 minutes each.
  const known: Members = {
    model_work: 40 * minute,
    failed_request_in_model: 10 * minute,
    unknown: [],
    tools: [
      ["bash", 35 * minute],
      ["edit", 5 * minute],
    ],
    tools_work_unknown: null,
  };
  const row = sessionRow(served.body, "measured");
  const [role] = served.body.roles;
  const top = role.top.find(({ session_id }: { session_id: string }) => session_id === "measured");
  for (const [level, value] of [
    ["session", row],
    ["top", top],
  ] as const)
    expect([level, members(value)]).toEqual([level, known]);
  // The design's sums hold: model work and failed time make R6 `model` (40 + 10 = 50 minutes),
  // and the tools' work makes the rest of the work (35 + 5 = 90 - 40 - 10 minutes).
  expect([row.parts.work, row.states.model]).toEqual([90 * minute, 50 * minute]);
  // The role and the total hold `no-coverage` too, whose work is known and which has no kept
  // split: it keeps the design's reasons, and so do their sums.
  for (const [level, value] of [
    ["role", role],
    ["total", served.body.total],
  ] as const)
    expect([level, members(value)]).toEqual([
      level,
      {
        model_work: null,
        failed_request_in_model: null,
        unknown: [
          { part: "model_work", reason: netModel },
          { part: "failed_request_in_model", reason: netModel },
        ],
        tools: known.tools.map(([name]) => [name, null]),
        tools_work_unknown: noToolWork,
      },
    ]);
  keepSplit(model, second, inputOf({ intervals: [], calls: [], failures: [] }));
  const both = await get(model, item, {
    from: "2026-12-26T00:00:00Z",
    to: "2026-12-26T02:00:00Z",
    include: "sessions",
  });
  for (const [level, value] of [
    ["role", both.body.roles[0]],
    ["total", both.body.total],
  ] as const)
    expect([level, members(value)]).toEqual([level, known]);
});

test("where T1's module cannot split a member, the member is null with the module's own reason", async () => {
  using model = splitModel();
  hoursOf(model, measured, firstHours);
  const input = inputOf(firstHours, {
    messages: { missing: "the transcript rows were not read" },
    toolCalls: { missing: "the pipeline's call rows were not read" },
  });
  keepSplit(model, measured, input);
  const window = {
    fromNs: dayNs.fromNs,
    toNs: dayNs.fromNs + 2n * BigInt(hour) * nsPerMs,
  };
  const module = splitSession(input, window);
  const reasons = new Map(partsUnknownOf(module).map(({ part, reason }) => [part, reason]));
  const tools = module.toolsWorkUnknown?.reason;
  expect([reasons.get("model_work"), reasons.get("failed_request_in_model"), tools]).toEqual([
    expect.any(String),
    expect.any(String),
    expect.any(String),
  ]);
  const served = await get(model, item, {
    from: "2026-12-26T00:00:00Z",
    to: "2026-12-26T02:00:00Z",
    include: "sessions",
  });
  expect(members(sessionRow(served.body, "measured"))).toEqual({
    model_work: null,
    failed_request_in_model: null,
    unknown: [
      { part: "model_work", reason: reasons.get("model_work") ?? "" },
      { part: "failed_request_in_model", reason: reasons.get("failed_request_in_model") ?? "" },
    ],
    tools: [
      ["bash", null],
      ["edit", null],
    ],
    tools_work_unknown: tools ?? null,
  });
});

test("each nanosecond of tool work goes to the class at its epoch position, by name", async () => {
  using model = splitModel();
  // A millisecond of tool work with three classes open: its 1,000,000 nanoseconds give each class
  // 333,333, and the one left over is at the interval's first nanosecond. That start is t ms, and
  // 10^6 is 1 modulo 3, so its epoch position is t modulo 3: 1, the rank of `edit` by name.
  const start = at(3 * 60 + 1) + 1;
  expect(start % 3).toBe(1);
  const records: Records = {
    intervals: [interval("tool_work", start, start + 1)],
    calls: ["python", "bash", "edit"].map((name) => ({ class: name, from: start, to: start + 1 })),
    failures: [],
  };
  hoursOf(model, measured, records);
  keepSplit(model, measured, inputOf(records));
  const served = await get(model, item, {
    from: "2026-12-26T03:00:00Z",
    to: "2026-12-26T04:00:00Z",
    include: "sessions",
  });
  expect(
    Object.fromEntries(members(sessionRow(served.body, "measured")).tools as [string, number][])
  ).toEqual({ bash: 0.333333, edit: 0.333334, python: 0.333333 });
});

test("a window bound inside a session hour cuts T1's split at the bound's nanosecond", async () => {
  using model = splitModel();
  hoursOf(model, measured, firstHours);
  keepSplit(model, measured, inputOf(firstHours));
  const served = await get(model, item, {
    from: "2026-12-26T00:30:00.000000001Z",
    to: "2026-12-26T01:05:00Z",
    include: "sessions",
  });
  expect(served.status).toBe(200);
  // From 00:30 and 1 ns: the model interval's 20 minutes less 1 ns, no failed request, and 15
  // minutes of tool work, 5 of them with `edit` open, shared at 2.5 minutes each.
  const row = sessionRow(served.body, "measured");
  expect(members(row)).toEqual({
    model_work: 1_199_999.999999,
    failed_request_in_model: 0,
    unknown: [],
    tools: [
      ["bash", 12.5 * minute],
      ["edit", 2.5 * minute],
    ],
    tools_work_unknown: null,
  });
  expect(row.parts.work).toBe(2_099_999.999999);
  expect(row.states.model).toBe(1_199_999.999999);
});

test("where T1's split and the session hours disagree, each known member is null with both numbers", async () => {
  const window = { from: "2026-12-26T00:00:00Z", to: "2026-12-26T02:00:00Z", include: "sessions" };
  const cases: [string, Records, string | null, string | null][] = [
    [
      "the work",
      {
        ...firstHours,
        intervals: [...firstHours.intervals.slice(0, -1), interval("model", at(90), at(101))],
      },
      "the time split gives 5400000 ms of work where the session hours give 5460000 ms",
      null,
    ],
    [
      "R6 model time",
      {
        ...firstHours,
        intervals: [
          ...firstHours.intervals.filter(({ from }) => from !== at(20) && from !== at(50)),
          interval("model", at(20), at(55)),
          interval("tool_work", at(55), at(90)),
        ],
      },
      "the time split gives 3000000 ms of model work and failed requests in model where the session hours give 3300000 ms of R6 model time",
      null,
    ],
    [
      "a class the tool list lacks",
      { ...firstHours, calls: firstHours.calls.filter((call) => call.class !== "edit") },
      null,
      "the time split gives tool work to the class edit, which the session's tool list does not hold",
    ],
  ];
  for (const [name, hours, reason, tools] of cases) {
    using model = splitModel();
    hoursOf(model, measured, hours);
    keepSplit(model, measured, inputOf(firstHours));
    const served = await get(model, item, window);
    const row = members(sessionRow(served.body, "measured"));
    const model_work = reason === null ? 40 * minute : null;
    const failed = reason === null ? 10 * minute : null;
    expect([name, row]).toEqual([
      name,
      {
        model_work,
        failed_request_in_model: failed,
        unknown:
          reason === null
            ? []
            : [
                { part: "model_work", reason },
                { part: "failed_request_in_model", reason },
              ],
        tools: row.tools.map(([cls]): [string, null] => [cls, null]),
        tools_work_unknown: reason ?? tools,
      },
    ]);
  }
});

/**
 * Two adjacent four-hour selections of `forest-exp-a`, 20 proofs in each, with each hour's 10
 * minutes of failed request, 10 of model work and 20 of tool work, `edit` open for the last 10.
 */
function comparisonModel(lastHour: Partial<Records> = {}, callsThrough = day.to) {
  const model = splitModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  model.db.run("UPDATE experiment_call_snapshot SET through = ?", [callsThrough]);
  const records: Records = { intervals: [], calls: [], failures: [] };
  for (let index = 0; index < 8; index += 1) {
    const start = day.from + index * hour;
    records.intervals.push(
      interval("model", at(0, start), at(10, start)),
      interval("model", at(10, start), at(20, start)),
      interval("tool_work", at(20, start), at(40, start))
    );
    records.calls.push(
      { class: "bash", from: at(20, start), to: at(40, start) },
      { class: "edit", from: at(30, start), to: at(40, start) }
    );
    records.failures.push(at(10, start));
    costHour(model, measured, start, 0.5);
  }
  records.intervals.push(...(lastHour.intervals ?? []));
  records.calls.push(...(lastHour.calls ?? []));
  hoursOf(model, measured, records);
  keepSplit(model, measured, inputOf(records));
  mergesRead(model);
  prepared(model, mergeFactsSurface("FIXTURE"), "g", day.to + hour);
  let number = 1;
  for (const offset of [0, 4])
    for (let merged = 1; merged <= 20; merged += 1)
      proofMerged(model, number++, day.from + offset * hour + merged * minute);
  return model;
}

const comparison = {
  experiment: "forest-exp-a",
  from: "2026-12-26T00:00:00Z",
  to: "2026-12-26T04:00:00Z",
  compare_from: "2026-12-26T04:00:00Z",
  compare_to: "2026-12-26T08:00:00Z",
  change_at: "2026-12-26T04:00:00Z",
};

type Measure = {
  measure: string;
  baseline: number | null;
  compared: number | null;
  baseline_reason: string | null;
  compared_reason: string | null;
};

const shares = (body: { measures: Measure[] }) =>
  Object.fromEntries(
    body.measures
      .filter(({ measure }) =>
        /^(part_share:(model_work|failed_request_in_model)|tool_share:)/.test(measure)
      )
      .map(({ measure, baseline, compared, baseline_reason, compared_reason }) => [
        measure,
        [baseline, compared, baseline_reason, compared_reason],
      ])
  );

test("the comparison's model work, failed time and tool shares are known from T1's split, each over the open time", async () => {
  using model = comparisonModel();
  const served = await get(model, comparisonPath, comparison);
  expect(served.status).toBe(200);
  // Each hour is open for the whole hour: 10 of its 60 minutes are model work, 10 failed time, 15
  // `bash` (alone for 10 minutes and half of the 10 it shares) and 5 `edit`.
  expect(shares(served.body)).toEqual({
    "part_share:model_work": [1 / 6, 1 / 6, null, null],
    "part_share:failed_request_in_model": [1 / 6, 1 / 6, null, null],
    "tool_share:bash": [1 / 4, 1 / 4, null, null],
    "tool_share:edit": [1 / 12, 1 / 12, null, null],
  });
});

test("a tool share turns unknown, with the reason, when the compared selection's allocation or tool list goes missing", async () => {
  const noCall = "tool work with no call open in the pipeline's records";
  // A second of tool work in the last hour with no call open.
  const last = day.from + 7 * hour;
  using unallocated = comparisonModel({
    intervals: [interval("tool_work", at(50, last), at(50, last) + 1_000)],
  });
  const allocated = shares((await get(unallocated, comparisonPath, comparison)).body);
  for (const tool of ["bash", "edit"]) {
    const [baseline, compared, baselineReason, comparedReason] =
      allocated[`tool_share:${tool}`] ?? [];
    expect([tool, baseline, compared, baselineReason]).toEqual([
      tool,
      expect.any(Number),
      null,
      null,
    ]);
    expect(comparedReason).toContain(noCall);
  }
  expect(allocated["part_share:model_work"]).toEqual([1 / 6, 1 / 6, null, null]);
  // The calls read through the seventh hour only: the compared selection has no tool list.
  using unlisted = comparisonModel({}, last);
  const listed = await get(unlisted, comparisonPath, comparison);
  const [, compared] = listed.body.selections;
  expect(compared.tools_unknown).toEqual(expect.any(String));
  const byList = shares(listed.body);
  for (const tool of ["bash", "edit"]) {
    const [baseline, value, baselineReason, comparedReason] = byList[`tool_share:${tool}`] ?? [];
    expect([tool, baseline, value, baselineReason]).toEqual([tool, expect.any(Number), null, null]);
    expect(comparedReason).toContain(compared.tools_unknown);
  }
});

test("the native comparison reader carries T1's model parts and tool work in nanoseconds", async () => {
  using model = comparisonModel();
  const read = comparisonReader(model as unknown as Parameters<typeof comparisonReader>[0]);
  const window = await read("forest-exp-a", day.from, day.from + 4 * hour);
  const ns = (minutes: number) => BigInt(minutes * minute) * nsPerMs;
  expect([
    window.durationsNs?.parts?.get("model_work"),
    window.durationsNs?.parts?.get("failed_request_in_model"),
    window.durationsNs?.toolWork?.get("bash"),
    window.durationsNs?.toolWork?.get("edit"),
  ]).toEqual([ns(40), ns(40), ns(60), ns(20)]);
});
