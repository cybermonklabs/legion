import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { type ExperimentMembership, labelMembershipQuery } from "./experiments";
import { createSources } from "./index";
import {
  defaultSpanView,
  missingSpanView,
  noCompletenessSource,
  parseSpanView,
  readSpanExperimentMembers,
  type SpanCoverage,
  spanExperimentQuery,
  spanLateMs,
  spanPartMs,
  spanSweepRanges,
  spanViewSetting,
} from "./spans";
import { type Params, type StoreReader, StoreResponseError } from "./store";
import { storeAnswer } from "./store.fixture";
import { runOn, storeTest } from "./store-fixture.test-helper";

const hour = 3_600_000;
const cut = {
  from: 1_900_000_000_000,
  to: 1_900_000_000_000 + 2 * hour,
  previous: null,
  observedAt: 1_900_000_000_000 + 2 * hour + 60_000,
};
const views: string[] = [defaultSpanView, "events.langfuse_spans"];
const host = "linux-experiments";
const signal = () => new AbortController().signal;
/** A span read's answer row, with its times as the store sends 64-bit integers. */
type SpanRow = { sessionId: string; experimentId: string; startedAt: string; endedAt: string };
const spanRow = (
  sessionId: string,
  experimentId: string,
  startedAt: number,
  endedAt: number
): SpanRow => ({
  sessionId,
  experimentId,
  startedAt: String(startedAt),
  endedAt: String(endedAt),
});

test("the span view setting defaults to the new view name and takes either name", () => {
  expect(parseSpanView({})).toBe("langfuse_views.langfuse_spans");
  for (const view of views) expect(parseSpanView({ [spanViewSetting]: view })).toBe(view);
  for (const bad of ["", "langfuse_spans", "Events.langfuse_spans", "a.b.c", "a.b;x", " a.b"])
    expect(() => parseSpanView({ [spanViewSetting]: bad })).toThrow(spanViewSetting);
});

test.each(views)(
  "the span read of %s selects four columns, bounded by start time and arrival",
  (view) => {
    const { sql, params } = spanExperimentQuery(view, cut);
    const lines = sql.split("\n").map((line) => line.trim());
    expect(lines).toContain(`FROM ${view}`);
    // Whole lines, so a bound that gains a term is caught as well as a dropped one.
    expect(lines).toContain("WHERE start_time >= fromUnixTimestamp64Milli({from:Int64}, 'UTC')");
    expect(lines).toContain("AND start_time < fromUnixTimestamp64Milli({to:Int64}, 'UTC')");
    expect(lines).toContain("AND created_at < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')");
    expect(lines).toContain("AND match(experiment, '^[a-z][a-z0-9-]{0,28}[a-z0-9]$')");
    expect(sql).not.toContain("createdFrom");
    expect(sql).not.toContain("*");
    expect(sql.match(/\bAS \w+/g)).toEqual([
      "AS sessionId",
      "AS experimentId",
      "AS startedAt",
      "AS endedAt",
    ]);
    expect(params).toEqual({ from: cut.from, to: cut.to, observedAt: cut.observedAt });
    expect(spanExperimentQuery(view, { ...cut, observedAt: undefined }).params.observedAt).toBe(
      cut.to
    );
    expect(() => spanExperimentQuery(view, { ...cut, to: cut.from })).toThrow(RangeError);
    expect(() => spanExperimentQuery(`${view} x`, cut)).toThrow("database.view");
  }
);

test("a sweep's read also bounds the arrival from below", () => {
  const { sql, params } = spanExperimentQuery(defaultSpanView, cut, cut.observedAt - hour);
  const lines = sql.split("\n").map((line) => line.trim());
  expect(lines).toContain("AND created_at >= fromUnixTimestamp64Milli({createdFrom:Int64}, 'UTC')");
  expect(lines).toContain("AND created_at < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')");
  expect(params).toEqual({
    from: cut.from,
    to: cut.to,
    createdFrom: cut.observedAt - hour,
    observedAt: cut.observedAt,
  });
  expect(() => spanExperimentQuery(defaultSpanView, cut, cut.observedAt)).toThrow(RangeError);
  expect(() => spanExperimentQuery(defaultSpanView, cut, 0.5)).toThrow(RangeError);
});

/**
 * A store that answers each span read from `rows`, filtered by the read's bounds: the start time
 * in the window, and the arrival (`arrivedAt`, at the start when unset) in the read's range.
 */
function spanStore(rows: (SpanRow & { arrivedAt?: number })[], reads: Params[] = []): StoreReader {
  return async function* <T>(_sql: string, params: Params, decode: (raw: unknown) => T) {
    reads.push(params);
    for (const { arrivedAt, ...row } of rows) {
      const arrived = arrivedAt ?? Number(row.startedAt);
      if (
        Number(row.startedAt) >= Number(params.from) &&
        Number(row.startedAt) < Number(params.to) &&
        arrived < Number(params.observedAt) &&
        (params.createdFrom === undefined || arrived >= Number(params.createdFrom))
      )
        yield decode(row);
    }
  };
}

test("a long window is read in parts of six hours, and a member of several parts keeps its first start and its last end", async () => {
  const from = cut.from;
  const window = { ...cut, to: from + 13 * hour, observedAt: from + 14 * hour };
  const reads: Params[] = [];
  const store = spanStore(
    [
      spanRow("run-a", "exp-a", from + hour, from + hour + 10),
      spanRow("run-a", "exp-a", from + 7 * hour, from + 7 * hour + 10),
      spanRow("run-a", "exp-a", from + 12 * hour, from + 12 * hour + 10),
      spanRow("run-b", "exp-b", from + 6 * hour, from + 6 * hour + 5),
      // A long call of the first part ends after the later part's short call.
      spanRow("run-c", "exp-c", from + 2 * hour, from + 12 * hour + 500),
      spanRow("run-c", "exp-c", from + 8 * hour, from + 8 * hour + 5),
    ],
    reads
  );
  const coverage: SpanCoverage[] = [];
  const members = await Array.fromAsync(
    readSpanExperimentMembers(store, defaultSpanView, host, window, new Set(), signal(), (c) =>
      coverage.push(c)
    )
  );
  expect(spanPartMs).toBe(6 * hour);
  expect(reads.map(({ from: a, to: b }) => [Number(a) - from, Number(b) - from])).toEqual([
    [0, 6 * hour],
    [6 * hour, 12 * hour],
    [12 * hour, 13 * hour],
  ]);
  // In the order the reads first name them.
  expect(members).toEqual([
    {
      sessionId: "run-a",
      experimentId: "exp-a",
      startedAt: from + hour,
      endedAt: from + 12 * hour + 10,
      host,
      title: null,
      role: null,
      evidence: "experiment_tag",
    },
    {
      sessionId: "run-c",
      experimentId: "exp-c",
      startedAt: from + 2 * hour,
      endedAt: from + 12 * hour + 500,
      host,
      title: null,
      role: null,
      evidence: "experiment_tag",
    },
    {
      sessionId: "run-b",
      experimentId: "exp-b",
      startedAt: from + 6 * hour,
      endedAt: from + 6 * hour + 5,
      host,
      title: null,
      role: null,
      evidence: "experiment_tag",
    },
  ]);
  expect(coverage).toEqual([
    { state: "partial", detail: `Span membership has ${noCompletenessSource}.` },
  ]);
});

test("a read of what changed starts half an hour before the previous observation; a whole read takes the window", async () => {
  const previous = cut.from + 90 * 60_000;
  const starts: number[] = [];
  for (const read of [
    { ...cut, previous, sessions: [] },
    { ...cut, previous },
    { ...cut, previous: null, sessions: [] },
    { ...cut, previous: cut.from + 10_000, sessions: [] },
  ]) {
    const reads: Params[] = [];
    await Array.fromAsync(
      readSpanExperimentMembers(
        spanStore([], reads),
        defaultSpanView,
        host,
        read,
        new Set(),
        signal()
      )
    );
    starts.push(Number(reads[0]?.from));
  }
  expect(spanLateMs).toBe(30 * 60_000);
  expect(starts).toEqual([previous - 30 * 60_000, cut.from, cut.from, cut.from]);
});

// A whole hour, so the sweep's ranges are plain to read.
const h0 = 527_778 * hour;
const minute = 60_000;
const sweepWindow = { from: h0 - 10 * hour, to: h0 + 6 * hour };

test("each sweep reads one hour of arrivals that ends ten minutes before a whole hour, and the ranges of successive sweeps meet", () => {
  expect(h0 % hour).toBe(0);
  // The one-hour arrival range that ends ten minutes before the whole hour h0 + (n + 1) hours.
  const range = (n: number): [number, number] => [
    h0 + n * hour - 10 * minute,
    h0 + (n + 1) * hour - 10 * minute,
  ];
  expect(spanSweepRanges(h0 + 25 * minute, h0 + 59 * minute)).toEqual([]);
  expect(spanSweepRanges(h0 + 25 * minute, h0 + 60 * minute)).toEqual([range(0)]);
  expect(range(0)).toEqual([h0 - 10 * minute, h0 + 50 * minute]);
  expect(spanSweepRanges(h0 + 60 * minute, h0 + 125 * minute)).toEqual([range(1)]);
  // After an outage, one range for each hour the sweep missed: none is longer than an hour.
  expect(spanSweepRanges(h0 + 25 * minute, h0 + 4 * hour + 5 * minute)).toEqual([
    range(0),
    range(1),
    range(2),
    range(3),
  ]);
});

/** The members a read of what changed finds, and its reads, for `previous` and `observedAt`. */
async function changedRead(
  rows: (SpanRow & { arrivedAt?: number })[],
  previous: number,
  observedAt: number
) {
  const reads: Params[] = [];
  const members = await Array.fromAsync(
    readSpanExperimentMembers(
      spanStore(rows, reads),
      defaultSpanView,
      host,
      { ...sweepWindow, previous, observedAt, sessions: [] },
      new Set(),
      signal()
    )
  );
  return { members: members.map(({ sessionId }) => sessionId), reads };
}

test("a span that arrives after the half-hour margin is found by the sweep after the next whole hour", async () => {
  // Both calls started three hours before the reads; one arrived 20 minutes after the hour, the
  // other 55 minutes after it, after the first sweep's range ends.
  const late = [
    {
      ...spanRow("late-a", "exp-a", h0 - 3 * hour, h0 - 3 * hour + 5),
      arrivedAt: h0 + 20 * minute,
    },
    {
      ...spanRow("late-b", "exp-a", h0 - 3 * hour, h0 - 3 * hour + 5),
      arrivedAt: h0 + 55 * minute,
    },
  ];
  // Control: a read inside the hour has no sweep, and its margin read alone loses both.
  const inside = await changedRead(late, h0 + 10 * minute, h0 + 58 * minute);
  expect(inside.members).toEqual([]);
  expect(inside.reads.every(({ createdFrom }) => createdFrom === undefined)).toBe(true);
  // The read that crosses the hour sweeps the arrivals of [h0 - 10 min, h0 + 50 min).
  const first = await changedRead(late, h0 + 58 * minute, h0 + 63 * minute);
  expect(first.members).toEqual(["late-a"]);
  const sweep = first.reads.filter(({ createdFrom }) => createdFrom !== undefined);
  expect(sweep).toEqual([
    {
      from: sweepWindow.from,
      to: h0 + 28 * minute,
      createdFrom: h0 - 10 * minute,
      observedAt: h0 + 50 * minute,
    },
  ]);
  // The next hour's sweep finds the later arrival.
  const second = await changedRead(late, h0 + 118 * minute, h0 + 121 * minute);
  expect(second.members).toEqual(["late-b"]);
});

test("a sweep after an outage reads one hour of arrivals per query, and a whole read or a margin at the window start sweeps nothing", async () => {
  const outage = await changedRead([], h0 + 25 * minute, h0 + 4 * hour + 5 * minute);
  const sweep = outage.reads.filter(({ createdFrom }) => createdFrom !== undefined);
  expect(sweep.map(({ createdFrom, observedAt }) => [createdFrom, observedAt])).toEqual(
    spanSweepRanges(h0 + 25 * minute, h0 + 4 * hour + 5 * minute)
  );
  expect(sweep).toHaveLength(4);
  expect(
    sweep.every(({ createdFrom, observedAt }) => Number(observedAt) - Number(createdFrom) === hour)
  ).toBe(true);
  const reads: Params[] = [];
  for (const read of [
    { ...sweepWindow, previous: h0 + 25 * minute, observedAt: h0 + 65 * minute },
    {
      ...sweepWindow,
      previous: sweepWindow.from + 10 * minute,
      observedAt: h0 + 65 * minute,
      sessions: [],
    },
  ])
    await Array.fromAsync(
      readSpanExperimentMembers(
        spanStore([], reads),
        defaultSpanView,
        host,
        read,
        new Set(),
        signal()
      )
    );
  expect(reads.filter(({ createdFrom }) => createdFrom !== undefined)).toEqual([]);
});

test("after a span read that did not succeed, a read of what changed reads the spans of the whole window in six-hour parts, with no sweep", async () => {
  // The call arrived before the range of the sweep that the read crosses, and started before its
  // margin: only a read of the whole window finds it.
  const late = [
    {
      ...spanRow("late-a", "exp-a", h0 - 3 * hour, h0 - 3 * hour + 5),
      arrivedAt: h0 - 30 * minute,
    },
  ];
  const frontier = await changedRead(late, h0 + 58 * minute, h0 + 63 * minute);
  expect(frontier.members).toEqual([]);
  const reads: Params[] = [];
  const members = await Array.fromAsync(
    readSpanExperimentMembers(
      spanStore(late, reads),
      defaultSpanView,
      host,
      {
        ...sweepWindow,
        previous: h0 + 58 * minute,
        observedAt: h0 + 63 * minute,
        sessions: [],
        wholeSpanRead: true,
      },
      new Set(),
      signal()
    )
  );
  expect(members.map(({ sessionId }) => sessionId)).toEqual(["late-a"]);
  expect(reads.map(({ from, to, createdFrom }) => [Number(from), Number(to), createdFrom])).toEqual(
    [
      [sweepWindow.from, sweepWindow.from + 6 * hour, undefined],
      [sweepWindow.from + 6 * hour, sweepWindow.from + 12 * hour, undefined],
      [sweepWindow.from + 12 * hour, sweepWindow.to, undefined],
    ]
  );
});

/** A store whose every read fails with `error` before its first row. */
function failingStore(error: Error): StoreReader {
  return async function* () {
    yield* [];
    throw error;
  };
}

test("a session the transcript read names keeps the transcript's answer", async () => {
  const store = spanStore([
    spanRow("held", "exp-a", cut.from + 1, cut.from + 2),
    spanRow("span-only", "exp-a", cut.from + 3, cut.from + 4),
  ]);
  const members = await Array.fromAsync(
    readSpanExperimentMembers(store, defaultSpanView, host, cut, new Set(["held"]), signal())
  );
  expect(members.map(({ sessionId }) => sessionId)).toEqual(["span-only"]);
});

test.each([60, 81])(
  "a missing span view (ClickHouse %i) ends the span read with a partial count and says what the refresh kept",
  async (code) => {
    const details: string[] = [];
    const store = failingStore(new StoreResponseError(404, code));
    for (const read of [
      cut,
      { ...cut, previous: cut.from + hour, sessions: [] },
      // A whole span read in a read of what changed: the caller still keeps the earlier members.
      { ...cut, previous: cut.from + hour, sessions: [], wholeSpanRead: true as const },
    ]) {
      const coverage: SpanCoverage[] = [];
      const members = await Array.fromAsync(
        readSpanExperimentMembers(store, defaultSpanView, host, read, new Set(), signal(), (c) =>
          coverage.push(c)
        )
      );
      expect(members).toEqual([]);
      expect(coverage).toHaveLength(1);
      expect(coverage[0]?.state).toBe("partial");
      details.push(coverage[0]?.detail ?? "");
    }
    expect(details).toEqual([
      missingSpanView(defaultSpanView, false).detail,
      missingSpanView(defaultSpanView, true).detail,
      missingSpanView(defaultSpanView, true).detail,
    ]);
    expect(details[0]).toContain("left out every experiment member that only spans name");
    expect(details[1]).toContain("kept the experiment members that only spans name");
    expect(details[1]).toContain("left out the new ones");
    for (const detail of details) expect(detail).toContain("outside the store's backups");
  }
);

test("any other span read failure fails the read", async () => {
  const store = failingStore(new StoreResponseError(500, 241));
  await expect(
    Array.fromAsync(
      readSpanExperimentMembers(store, defaultSpanView, host, cut, new Set(), signal())
    )
  ).rejects.toThrow("ClickHouse 241");
});

const transcriptMember = {
  experimentId: "exp-a",
  host,
  sessionId: "transcript-run",
  title: "Run",
  role: "worker",
  startedAt: cut.from + 10,
  endedAt: cut.from + 20,
  evidence: "experiment_path",
  state: "exact",
};

/**
 * The experiment source over HTTP: the transcript read answers one member and one note; the span
 * read answers `spans`, or the error `code` when one is given.
 */
async function experimentsOverHttp(env: Record<string, string>, spans: SpanRow[], code?: number) {
  const sqls: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      // The multipart transport sends the SQL's newlines as CRLF.
      const sql = String((await request.formData()).get("query")).replaceAll("\r\n", "\n");
      sqls.push(sql);
      // The label read answers no row: a project's label ties are read on their own, and the
      // transcript rows here would not pass as membership rows.
      if (sql === labelMembershipQuery(cut).sql) return storeAnswer("");
      if (!sql.includes("langfuse_spans"))
        return storeAnswer(
          [transcriptMember, { experimentId: "", host, sessionId: "noted-run", state: "replaced" }]
            .map((row) => JSON.stringify(row))
            .join("\n")
        );
      if (code !== undefined)
        return new Response("Unknown table", {
          status: 404,
          headers: { "X-ClickHouse-Exception-Code": String(code) },
        });
      return storeAnswer(spans.map((row) => JSON.stringify(row)).join("\n"));
    },
  });
  try {
    const sources = createSources({ ...env, ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
    const experiments = sources.experiments;
    if (!experiments) throw new Error("The sources read no experiments.");
    const coverage: SpanCoverage[] = [];
    const notes: string[] = [];
    const members: ExperimentMembership[] = await Array.fromAsync(
      experiments(
        cut,
        signal(),
        (note) => notes.push(note.sessionId),
        (c) => coverage.push(c)
      )
    );
    return { members, coverage, notes, sqls, definition: sources.experimentDefinition };
  } finally {
    await server.stop(true);
  }
}

test("the experiment source adds the pod members only the span view names, after the transcript members", async () => {
  const { members, coverage, notes, sqls } = await experimentsOverHttp({}, [
    spanRow("transcript-run", "exp-b", cut.from + 11, cut.from + 12),
    spanRow("noted-run", "exp-a", cut.from + 13, cut.from + 14),
    spanRow("one-call-run", "exp-a", cut.from + 15, cut.from + 16),
  ]);
  const { state: _state, ...member } = transcriptMember;
  expect(members).toEqual([
    member as ExperimentMembership,
    {
      experimentId: "exp-a",
      host,
      sessionId: "one-call-run",
      title: null,
      role: null,
      startedAt: cut.from + 15,
      endedAt: cut.from + 16,
      evidence: "experiment_tag",
    },
  ]);
  expect(notes).toEqual(["noted-run"]);
  expect(coverage).toEqual([
    { state: "partial", detail: `Span membership has ${noCompletenessSource}.` },
  ]);
  expect(sqls.filter((sql) => sql.includes(`FROM ${defaultSpanView}\n`))).toHaveLength(1);
});

test.each(views)("the experiment source reads the span view that %s names", async (view) => {
  const { sqls, definition } = await experimentsOverHttp({ [spanViewSetting]: view }, []);
  expect(sqls.filter((sql) => sql.includes(`FROM ${view}\n`))).toHaveLength(1);
  const other = views.find((name) => name !== view);
  expect(sqls.some((sql) => sql.includes(`FROM ${other}\n`))).toBe(false);
  const otherDefinition = (await experimentsOverHttp({ [spanViewSetting]: other ?? "" }, []))
    .definition;
  expect(definition).not.toBe(otherDefinition);
  // The definition holds the window read's SQL and the sweep's, so a change of either reads every
  // member again.
  const sha = (text: string) => createHash("sha256").update(text).digest("hex");
  const shape = { from: 0, to: 1, previous: null };
  expect(JSON.parse(definition ?? "{}")).toMatchObject({
    spans: sha(spanExperimentQuery(view, shape).sql),
    sweep: sha(spanExperimentQuery(view, shape, 0).sql),
  });
});

test.each([60, 81])(
  "with the span view missing (ClickHouse %i), the experiment source keeps the transcript members and says why the count is partial",
  async (code) => {
    const { members, coverage } = await experimentsOverHttp({}, [], code);
    expect(members.map(({ sessionId }) => sessionId)).toEqual(["transcript-run"]);
    expect(coverage).toEqual([missingSpanView(defaultSpanView, false)]);
  }
);

// The rows of the store's own view test: `experiment` is the value of a span's first
// `experiment:` tag, as the view computes it, and the harness spans carry no tag.
const standIn = (start: number) => {
  const t = (offset: number) => `fromUnixTimestamp64Milli(${start + offset}, 'UTC')`;
  const row = (id: string, tags: string[], begin: number, end: string, arrived: number) =>
    `('s-${id}', [${tags.map((tag) => `'${tag}'`).join(", ")}], ${t(begin)}, ${end}, ${t(arrived)})`;
  const rows = [
    row(
      "g-experiment",
      [
        "project:demo",
        "lane:demo-lane",
        "project:second",
        "experiment:t-abc",
        "arm:e1-worker:model-a",
        "User-Agent: client/1.0",
      ],
      0,
      t(1000),
      3000
    ),
    row("g-two", ["experiment:t-abc", "experiment:t-other"], 0, t(1000), 3000),
    row("g-empty", ["experiment:", "experiment:t-abc"], 0, t(1000), 3000),
    row("g-arm", ["arm:experiment:t-abc", "experiments:t-abc"], 0, t(1000), 3000),
    row("g-none", [], 0, t(1000), 3000),
    row("h-task", [], 0, t(1000), 3000),
    row("g-open", ["experiment:t-abc"], 5000, "NULL", 6000),
    row("g-before", ["experiment:t-abc"], -1, t(1000), 3000),
    row("g-at-end", ["experiment:t-abc"], hour, t(hour + 1), hour + 2),
    row("g-arrives-late", ["experiment:t-abc"], 0, t(1000), hour + 60_000),
  ];
  return `(SELECT session_id, substring(arrayFirst(tag -> startsWith(tag, 'experiment:'), tags), 12) AS experiment,
      start_time, end_time, created_at
    FROM values('session_id String, tags Array(String), start_time DateTime64(6), end_time Nullable(DateTime64(6)), created_at DateTime64(6)',
      ${rows.join(",\n      ")}))`;
};

for (const view of views) {
  storeTest(
    `on ClickHouse, the span read of ${view} names the tagged sessions of the window`,
    async () => {
      const window = {
        from: cut.from,
        to: cut.from + hour,
        previous: null,
        observedAt: cut.from + hour + 60_000,
      };
      const { sql, params } = spanExperimentQuery(view, window);
      const rows = await runOn(sql, { [view]: standIn(cut.from) }, params);
      expect(
        rows.map(({ sessionId, experimentId, startedAt, endedAt }) => [
          sessionId,
          experimentId,
          Number(startedAt) - cut.from,
          Number(endedAt) - cut.from,
        ])
      ).toEqual([
        ["s-g-experiment", "t-abc", 0, 1000],
        ["s-g-open", "t-abc", 5000, 5000],
        ["s-g-two", "t-abc", 0, 1000],
      ]);
    }
  );
}

storeTest(
  "on ClickHouse, a sweep's span read names only the sessions whose spans arrived in its range",
  async () => {
    const window = { from: cut.from, to: cut.from + hour, previous: null };
    const sweep = async (createdFrom: number, observedAt: number) => {
      const { sql, params } = spanExperimentQuery(
        defaultSpanView,
        { ...window, observedAt: cut.from + observedAt },
        cut.from + createdFrom
      );
      const rows = await runOn(sql, { [defaultSpanView]: standIn(cut.from) }, params);
      return rows.map(({ sessionId }) => sessionId);
    };
    // The range's start is in it: g-open arrived at 6000, the tagged calls before it at 3000.
    expect(await sweep(6000, hour + 60_001)).toEqual(["s-g-arrives-late", "s-g-open"]);
    // The range's end is not: g-arrives-late arrived at the end of this range.
    expect(await sweep(6001, hour + 60_000)).toEqual([]);
    // A range that holds every arrival names every tagged session of the window.
    expect(await sweep(0, hour + 60_001)).toEqual([
      "s-g-arrives-late",
      "s-g-experiment",
      "s-g-open",
      "s-g-two",
    ]);
  }
);
