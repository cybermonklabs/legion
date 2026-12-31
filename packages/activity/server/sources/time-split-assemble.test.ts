import { expect, test } from "bun:test";
import { type ExactWindow, nsOfMs } from "../model/time-ns";
import { type Source, splitSession } from "../model/time-split";
import { inline, quote, runOn, storeTest } from "./store-fixture.test-helper";
import {
  type Answer,
  assembleSessions,
  type CallClassRow,
  type KeyedCallRow,
  type KeyedJobRow,
  type TimeSplitAnswers,
} from "./time-split-assemble";
import {
  type AdmissionRow,
  admissionRow,
  admissionWaiting,
  type CiRunRow,
  type IntervalRow,
  issuedAdmission,
  type PullRequestSpanRow,
  type ToolCallRow,
  timeSplitSql,
} from "./time-split-reads";

const repo = "acme/experiment";
const host = "h";
const sessionId = "s";
const key = '["h","s"]';
const keys = [{ host, sessionId }];
const hours = 3_600_000;
const ts = (ms: number) => `fromUnixTimestamp64Milli(toInt64(${ms}), 'UTC')`;
const window = (from: number, to: number) => ({ fromNs: nsOfMs(from), toNs: nsOfMs(to) });
const snapshotColumns =
  "project String, issue_key String, deployment String, state_id String, run String, kind String, " +
  "at DateTime64(3, 'UTC'), seq UInt64, event String";
/** Runs admission statements on stand-in snapshots and decodes each row as the refresh does. */
const readSnapshots = async (sql: string, snapshots: string): Promise<AdmissionRow[]> =>
  (await runOn(sql, { "events.legion_state_events_public": snapshots })).map(admissionRow);
const term = { from: 0, to: 2000 };
const answer = <T>(
  rows: readonly T[],
  asked: readonly string[] = [key],
  covered = term
): Answer<T> => ({ asked, rows, covered });
const hostRow = { host, session_id: sessionId };

function base(bounds: ExactWindow = window(0, 2000)): TimeSplitAnswers {
  return {
    window: bounds,
    repository: repo,
    sessions: [{ host, sessionId, issue: "EXA-1", role: "tester", kind: "worker" }],
    spans: answer([{ ...hostRow, span_from: 0, span_to: 2000, parent_session: null, title: null }]),
    intervals: answer([
      {
        ...hostRow,
        set_version: 1,
        classifier_version: "r6-2026-12-22.2",
        classified_from: 0,
        classified_to: 2000,
        in_window: [["message_wait", 0, 2000, "", []]],
      },
    ]),
    marks: answer([]),
    edges: answer([]),
    last: answer([]),
    calls: answer([]),
    callClasses: answer([]),
    jobs: answer([]),
    toolCalls: answer([]),
    workerEvents: answer([
      { session: "s", event_kind: "launch", at_ms: 0, issue_key: "EXA-1", worker_role: "tester" },
    ]),
    stateChanges: answer(
      [
        {
          issue_key: "EXA-1",
          at_ms: 0,
          seq: 1,
          event:
            '{"changes":[{"field":"claim","role":"tester","new":"idle"},{"field":"phase","new":"planning"}]}',
        },
      ],
      ["EXA-1"]
    ),
    admission: answer([{ at_ms: 0, seq: 1, waiting: [] }], ["EXA-1"]),
    pullRequestSpans: answer([], ["7"]),
    ciRuns: answer([], ["7"]),
    lostIntervals: answer([], ["EXA-1"]),
    askOpenings: answer([]),
    askCloses: answer([], []),
  };
}

function input(answers: TimeSplitAnswers) {
  const session = assembleSessions(answers).get(key);
  if (session === undefined) throw new Error("the requested session was not assembled");
  return session;
}

function decisionAt(answers: TimeSplitAnswers, at: number) {
  const point = nsOfMs(at);
  return splitSession(input(answers), answers.window).slices.find(
    (slice) => slice.startNs <= point && point < slice.endNs
  );
}

storeTest.each([
  ["mcp:envoy.envoy_subscribe", -1, "14"],
  ["mcp:envoy.envoy_subscribe", 0, "6"],
  ["mcp__plugin_claude-envoy_envoy__envoy_subscribe", 0, "6"],
  ["mcp:envoy.envoy_subscribe", null, "14"],
  ["envoy_subscribe", -1, "14"],
  ["envoy_subscribe", 0, "7"],
] as const)("a dated %s topic uses the scoped raw call start %s", async (tool, offset, ruleId) => {
  const release = Date.parse("2026-12-27T09:16:18Z");
  const start = release + 100;
  const end = start + 2000;
  const raw = "notifications.dispatch.issue.EXAMPLE-1.workflow.report.accepted";
  const direct = tool !== "envoy_subscribe";
  const id = direct ? "example-direct" : "example-subscribe";
  const answers = base(window(start, end));
  answers.sessions = [{ host, sessionId, issue: "EXA-1", kind: "other", role: null }];
  answers.spans = answer([
    { ...hostRow, span_from: start, span_to: end, title: null, parent_session: null },
  ]);
  answers.intervals = answer([
    {
      ...hostRow,
      set_version: 1,
      classifier_version: "r6-2026-12-22.2",
      classified_from: start,
      classified_to: end,
      in_window: [
        [
          "message_wait",
          start,
          end,
          direct ? "envoy" : "unknown",
          direct ? [["envoy", raw, id]] : [],
        ],
      ],
    },
  ]);
  const call = (
    session: string,
    callId: string,
    tool: string,
    at: number | null,
    command = JSON.stringify({ topics: [raw] })
  ) =>
    `(${quote(host)}, ${quote(session)}, ${quote(callId)}, ${quote(tool)}, ${
      at === null ? "NULL" : ts(at)
    }, false, ${quote(command)}, 1, 1)`;
  const mcp = "mcp:envoy.envoy_subscribe";
  const cutCommand = JSON.stringify({ topics: [`team.${"x".repeat(4013)}`] }).slice(0, 4000);
  const rows = inline(
    "host String, session_id String, call_id String, tool Nullable(String), " +
      "started_at Nullable(DateTime64(3, 'UTC')), is_error Nullable(Bool), command Nullable(String), rev Int64, batch Int32",
    [
      call(sessionId, id, tool, offset === null ? null : release + offset),
      call(sessionId, "example-unrelated", mcp, release + (offset === 0 ? -1 : 1)),
      call(sessionId, "cut-mcp", mcp, release - 10, cutCommand),
      call(
        sessionId,
        "cut-legacy-mcp",
        "mcp__plugin_claude-envoy_envoy__envoy_subscribe",
        release - 9,
        cutCommand
      ),
      call("outside-scope", id, mcp, release + 1),
    ]
  );
  const calls = (await runOn(timeSplitSql.calls(keys), {
    "transcripts.tool_calls": rows,
  })) as KeyedCallRow[];
  answers.calls = answer(calls);
  expect(input(answers).callStarts?.get(id)).toBe(offset === null ? undefined : release + offset);
  expect(input(answers).callStarts?.get("cut-mcp")).toBe(release - 10);
  expect(input(answers).callStarts?.get("cut-legacy-mcp")).toBe(release - 9);
  const split = splitSession(input(answers), answers.window);
  const selector = { input: direct ? "intervals" : "envoyCalls", key: JSON.stringify([id, raw]) };
  const sources =
    ruleId === "14"
      ? [
          { ...selector, defect: "unrecognized" },
          { input: "intervals", key: `message_wait [${start},${end})`, defect: "absent" },
        ]
      : [{ ...selector, defect: null }];
  expect(split.slices).toHaveLength(1);
  expect(split.slices[0]).toMatchObject({
    startNs: nsOfMs(start),
    endNs: nsOfMs(end),
    ruleId,
    member: ruleId === "14" ? "cause_unknown" : "agent_wait",
    sources,
  });
});

test.each([
  [{}, { input: "span", key: "[0,2000)", defect: "absent" }],
  [
    { classified_from: null, classified_to: null },
    { input: "set", key: "r6-2026-12-22.2 coverage bounds absent", defect: "absent" },
  ],
] as const)(
  "rule 14 cites the original extent when clipped with coverage %j",
  (coverage, source) => {
    const answers = base();
    answers.sessions = [{ host, sessionId, issue: null, kind: "other", role: null }];
    answers.intervals = answer([
      {
        ...hostRow,
        ...coverage,
        set_version: 1,
        classifier_version: "r6-2026-12-22.2",
        in_window: [],
      },
    ]);
    for (const bounds of [window(0, 2000), window(100, 400)]) {
      const split = splitSession(input(answers), bounds);
      expect(split.slices).toHaveLength(1);
      expect(split.slices[0]).toMatchObject({
        startNs: bounds.fromNs,
        endNs: bounds.toNs,
        member: "cause_unknown",
        ruleId: "14",
        sources: [source],
      });
    }
  }
);

test("assembly preserves unrequested, refused, answered-empty and host-qualified evidence", () => {
  const answers = base();
  answers.marks = answer([
    { ...hostRow, host: "lookalike", at_ms: 300, row_role: "assistant", row_kind: "error" },
  ]);
  answers.jobs = answer([], [key], { from: -12, to: 100 });
  answers.toolCalls = { asked: [key], refused: "fixture refused the tool rows" };
  const found = input(answers);
  expect(found.messages).toEqual([]);
  expect(found.jobs).toEqual([]);
  expect(found.covered.jobs).toEqual({ from: -12, to: 100 });
  expect(found.toolCalls).toEqual({ missing: "fixture refused the tool rows" });
  answers.marks = answer([], ['["lookalike","s"]']);
  expect(input(answers).messages).toEqual({ missing: "not read for this session" });
});

test("a class read distinguishes an unrequested launch from a requested class with no row", () => {
  const answers = base();
  answers.intervals = answer([
    {
      ...hostRow,
      set_version: 1,
      classifier_version: "r6-2026-12-22.2",
      classified_from: 0,
      classified_to: 2000,
      in_window: [
        ["message_wait", 0, 100, "command", [["command", "foreground", "known"]]],
        ["message_wait", 100, 2000, "command", [["command", "bg_3", "wait"]]],
      ],
    },
  ]);
  answers.jobs = answer([{ ...hostRow, at_ms: 50, job: "bg_3", launch_call: "launch" }]);
  const known = { ...hostRow, call_id: "known", call_class: "lean build" };
  answers.callClasses = answer([known], ["known"]);
  expect(decisionAt(answers, 25)).toMatchObject({ member: "build_wait", sources: [] });
  expect(decisionAt(answers, 125)).toMatchObject({
    member: "cause_unknown",
    sources: [{ input: "callClasses", key: "launch", defect: "unread" }],
  });
  answers.callClasses = {
    ...answer([known], [key, '["other-host","s"]']),
    callIdsBySession: new Map([
      [key, new Set(["known"])],
      ['["other-host","s"]', new Set(["launch"])],
    ]),
  };
  expect(decisionAt(answers, 25)).toMatchObject({ member: "build_wait", sources: [] });
  expect(decisionAt(answers, 125)).toMatchObject({
    member: "cause_unknown",
    sources: [{ input: "callClasses", key: "launch", defect: "unread" }],
  });
  answers.callClasses = {
    ...answer([known]),
    callIdsBySession: new Map([[key, new Set(["known", "launch"])]]),
  };
  expect(decisionAt(answers, 125)).toMatchObject({
    member: "cause_unknown",
    sources: [{ input: "callClasses", key: "launch", defect: "absent" }],
  });
});

test("assembly passes the source of an unread, absent or corrupt span into the split", () => {
  const answers = base();
  const split = () => splitSession(input(answers), answers.window);
  expect(split().openNs).toBe(2_000_000_000n);
  expect(split().openUnknown).toBeNull();
  answers.spans = { asked: [key], refused: "fixture refused the span" };
  expect(split().openNs).toBeNull();
  expect(split().openUnknown).toMatchObject({
    reason: "fixture refused the span",
    source: { input: "span", key: "read", defect: "unread" },
  });
  answers.spans = answer([]);
  expect(split().openUnknown).toMatchObject({
    source: { input: "span", key: "s", defect: "absent" },
  });
  answers.spans = answer([
    { ...hostRow, span_from: 400, span_to: 300, parent_session: null, title: null },
  ]);
  expect(split().openUnknown).toMatchObject({
    source: { input: "span", key: "s", defect: "corrupt" },
  });
});

const columns =
  "host String, session_id String, classifier String, outcome String, version UInt64, intervals Array(Tuple(state String, started_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC'), clock String, counted UInt8, wait_kind String, wait_targets Array(Tuple(kind String, target String, call_id String))))";

storeTest(
  "independent narrow interval reads preserve residual classification from whole-set bounds",
  async () => {
    const rows = inline(columns, [
      `('h','s','r6-2026-12-22.2','ok',1,[('model',${ts(100)},${ts(300)},'whole',1,'',[]),('model',${ts(700)},${ts(900)},'whole',1,'',[])])`,
    ]);
    const split = async (bounds: ExactWindow) => {
      const answers = base(bounds);
      answers.spans = answer([
        { ...hostRow, span_from: 0, span_to: 1000, parent_session: null, title: null },
      ]);
      answers.intervals = answer(
        (await runOn(timeSplitSql.intervals(keys, bounds), {
          "events.session_state_sets": rows,
        })) as IntervalRow[]
      );
      return splitSession(input(answers), bounds);
    };
    const wide = await split(window(0, 1000));
    const narrow = await split(window(400, 500));
    expect(wide.slices.find(({ startNs }) => startNs === 300_000_000n)).toMatchObject({
      endNs: 700_000_000n,
      member: "residual_gap",
      ruleId: "residual",
      sources: [],
    });
    expect(narrow.slices).toMatchObject([
      {
        startNs: 400_000_000n,
        endNs: 500_000_000n,
        member: "residual_gap",
        ruleId: "residual",
        sources: [],
      },
    ]);
  },
  30_000
);

storeTest(
  "narrow tool-day queries can drop a prior class without moving the shared epoch position",
  async () => {
    const original = inline(
      "host String, session_id String, call_id String, class String, day Date, started_at DateTime64(3, 'UTC'), seconds Float64",
      [
        `('h','s','X','x','1970-01-01',${ts(0)},0.100)`,
        ...["a", "b", "c"].map(
          (kind) =>
            `('h','s',${quote(kind.toUpperCase())},${quote(kind)},'1970-01-01',${ts(50)},0.250)`
        ),
      ]
    );
    const split = async (bounds: ExactWindow, callIds: string[]) => {
      const answers = base(bounds);
      answers.spans = answer([
        { ...hostRow, span_from: 0, span_to: 300, parent_session: null, title: null },
      ]);
      answers.intervals = answer([
        {
          ...hostRow,
          set_version: 1,
          classifier_version: "r6-2026-12-22.2",
          classified_from: 0,
          classified_to: 300,
          in_window: [["tool_work", 0, 300, "", []]],
        },
      ]);
      const rows = (await runOn(timeSplitSql.toolCalls(keys, bounds), {
        "events.tool_call_days_scoped": original,
      })) as ToolCallRow[];
      expect(rows.map((row) => row.call_id).sort()).toEqual(callIds);
      answers.toolCalls = answer(rows);
      return splitSession(input(answers), bounds);
    };
    const wide = await split(window(0, 300), ["A", "B", "C", "X"]);
    const narrow = await split({ fromNs: 150_000_000n, toNs: 150_000_001n }, ["A", "B", "C"]);
    expect(wide.tools.map((tool) => [tool.class, tool.workNs])).toEqual([
      ["a", 79_166_666n],
      ["b", 79_166_667n],
      ["c", 79_166_667n],
      ["x", 62_500_000n],
    ]);
    expect(narrow.tools.map((tool) => [tool.class, tool.workNs])).toEqual([
      ["a", 1n],
      ["b", 0n],
      ["c", 0n],
    ]);
    expect(
      wide.slices.find((slice) => slice.startNs <= 150_000_000n && slice.endNs > 150_000_000n)
        ?.openClasses
    ).toEqual(["a", "b", "c"]);
  },
  30_000
);

storeTest(
  "admission carries the last pre-session snapshot into a later read",
  async () => {
    const since = 10 * hours;
    const snapshots = inline(snapshotColumns, [
      `('EXA','','d','s','r','admission',${ts(7 * hours)},1,'{"admission":{"waiting":[]}}')`,
      `('EXA','','d','s','r','admission',${ts(8 * hours)},2,'{"admission":{"waiting":["EXA-1"]}}')`,
      `('EXA','','d','s','r','admission',${ts(13 * hours)},3,'{"admission":{"waiting":[]}}')`,
    ]);
    const bounds = window(since, 15 * hours);
    const rows = await readSnapshots(
      timeSplitSql.admission("EXA", since, bounds, ["EXA-1"]),
      snapshots
    );
    expect(rows.sort((a, b) => a.at_ms - b.at_ms)).toEqual([
      { at_ms: 28_800_000, seq: 2, prior: 1, waiting: ["EXA-1"] },
      { at_ms: 46_800_000, seq: 3, prior: 0, waiting: [] },
    ]);
    const answers = base(bounds);
    answers.spans = answer([
      { ...hostRow, span_from: since, span_to: 15 * hours, title: null, parent_session: null },
    ]);
    answers.intervals = answer([
      {
        ...hostRow,
        set_version: 1,
        classifier_version: "r6-2026-12-22.2",
        classified_from: since,
        classified_to: 15 * hours,
        in_window: [["message_wait", since, 15 * hours, "", []]],
      },
    ]);
    answers.stateChanges = answer(
      [
        {
          issue_key: "EXA-1",
          at_ms: 0,
          seq: 1,
          event:
            '{"changes":[{"field":"claim","role":"tester","new":"working"},{"field":"phase","new":"testing"}]}',
        },
      ],
      ["EXA-1"]
    );
    answers.admission = answer(rows, ["EXA-1"], { from: since, to: 15 * hours });
    expect(input(answers).legion).toMatchObject({
      admissionKnownFrom: 28_800_000,
      admissionWaiting: [{ from: 28_800_000, to: 46_800_000 }],
    });
    expect(decisionAt(answers, 12 * hours)).toMatchObject({ member: "agent_wait", sources: [] });
    const noCause = [
      { input: "intervals", key: "message_wait [36000000,54000000)", defect: "absent" },
    ];
    expect(decisionAt(answers, 14 * hours)).toMatchObject({
      member: "cause_unknown",
      ruleId: "14",
      sources: noCause,
    });
    const later = window(11 * hours, 15 * hours);
    const laterRows = await readSnapshots(
      timeSplitSql.admission("EXA", 11 * hours, later, ["EXA-1"]),
      snapshots
    );
    const laterAnswers = {
      ...answers,
      window: later,
      admission: answer(laterRows, ["EXA-1"], { from: 11 * hours, to: 15 * hours }),
    };
    expect(decisionAt(laterAnswers, 12 * hours)).toMatchObject({
      member: "agent_wait",
      sources: [],
    });
    expect(decisionAt(laterAnswers, 14 * hours)).toMatchObject({
      member: "cause_unknown",
      ruleId: "14",
      sources: noCause,
    });
    answers.admission = answer(
      rows.filter((row) => !row.prior),
      ["EXA-1"],
      { from: since, to: 15 * hours }
    );
    expect(input(answers).legion).toMatchObject({
      admissionKnownFrom: 46_800_000,
      admissionWaiting: [],
    });
    const missingAdmission = [{ input: "admission", key: "admission", defect: "absent" }];
    expect(decisionAt(answers, 12 * hours)).toMatchObject({
      member: "cause_unknown",
      sources: missingAdmission,
    });
    expect(decisionAt(answers, 14 * hours)).toMatchObject({
      member: "cause_unknown",
      ruleId: "14",
      sources: noCause,
    });
    answers.admission = answer([], ["EXA-1"], { from: since, to: 15 * hours });
    expect(decisionAt(answers, 14 * hours)).toMatchObject({
      member: "cause_unknown",
      sources: missingAdmission,
    });
  },
  30_000
);

storeTest(
  "an admission snapshot that names an issue in the read's scope refuses the answer, and none is dropped unseen",
  async () => {
    const since = 10 * hours;
    const bounds = window(since, 15 * hours);
    const snapshot = (issue: string, at: number, seq: number) =>
      `('EXA',${quote(issue)},'d','s','r','admission',${ts(at)},${seq},'{"admission":{"waiting":[]}}')`;
    const read = async (rows: string[]) => {
      const answer = await readSnapshots(
        timeSplitSql.admission("EXA", since, bounds, ["EXA-1"]),
        inline(snapshotColumns, rows)
      );
      return {
        issued: answer.filter(({ prior }) => prior === 2).map(({ seq }) => seq),
        refused: issuedAdmission("EXA", answer) !== null,
      };
    };
    const kept = [
      snapshot("", 7 * hours, 1),
      snapshot("", 8 * hours, 2),
      snapshot("", 13 * hours, 4),
    ];
    // In the window, and newer than the predecessor at 8 h: both are rows the answer would take.
    expect(await read([...kept, snapshot("EXA-1", 12 * hours, 3)])).toEqual({
      issued: [3],
      refused: true,
    });
    expect(await read([...kept, snapshot("EXA-1", 9 * hours, 3)])).toEqual({
      issued: [3],
      refused: true,
    });
    // At the predecessor's own time but after it in seq: still a row the answer would take.
    expect(await read([...kept, snapshot("EXA-1", 8 * hours, 3)])).toEqual({
      issued: [3],
      refused: true,
    });
    // With no older snapshot, one that names an issue is read however early it is dated: before
    // 1970, and before 1900, the earliest time ClickHouse documents but not the earliest it stores.
    expect(await read([snapshot("", 13 * hours, 4), snapshot("EXA-1", -1 * hours, 3)])).toEqual({
      issued: [3],
      refused: true,
    });
    const before1900 = Date.UTC(1850, 0, 1);
    expect(await read([snapshot("", 13 * hours, 4), snapshot("EXA-1", before1900, 3)])).toEqual({
      issued: [3],
      refused: true,
    });
    // Its control: one older than the predecessor, or after the window, is outside the answer.
    expect(await read([...kept, snapshot("EXA-1", 7.5 * hours, 3)])).toEqual({
      issued: [],
      refused: false,
    });
    expect(await read([...kept, snapshot("EXA-1", 15 * hours, 3)])).toEqual({
      issued: [],
      refused: false,
    });
  },
  30_000
);

storeTest(
  "the admission read's pieces return together exactly the rows of the whole read",
  async () => {
    const days = 24 * hours;
    const since = 10 * hours;
    const bounds = window(since, since + 16 * days);
    const snapshot = (at: number, seq: number) =>
      `('EXA','','d','s','r','admission',${ts(at)},${seq},${quote(JSON.stringify({ admission: { waiting: [`EXA-${seq}`] } }))})`;
    const rows = inline(snapshotColumns, [
      snapshot(since - hours, 1),
      snapshot(since, 2),
      snapshot(since + 7 * days - 1, 3),
      snapshot(since + 7 * days, 4),
      snapshot(since + 14 * days, 5),
      snapshot(since + 16 * days - 1, 6),
      snapshot(since + 16 * days, 7),
    ]);
    const issues = [1, 2, 3, 4, 5, 6, 7].map((seq) => `EXA-${seq}`);
    const run = async (sql: string) =>
      (await readSnapshots(sql, rows)).map(
        ({ at_ms, seq, prior, waiting }) => [at_ms, seq, Number(prior), waiting] as const
      );
    const reads = timeSplitSql.admissionReads("EXA", since, bounds, issues);
    expect(reads).toHaveLength(3);
    const pieces = (await Promise.all(reads.map(run))).flat().sort((a, b) => a[1] - b[1]);
    const whole = (await run(timeSplitSql.admission("EXA", since, bounds, issues))).sort(
      (a, b) => a[1] - b[1]
    );
    expect(pieces).toEqual(whole);
    // The predecessor and every window row, each once; the row at the window's end is outside.
    expect(whole.map(([, seq]) => seq)).toEqual([1, 2, 3, 4, 5, 6]);
  },
  30_000
);

// Fails if the read sends whole waiting lists (the decode cost the cut removes), drops an issue
// of the batch, or changes a list's order or repeats, from which the split's waiting spans come.
storeTest(
  "the admission read keeps of each waiting list only the batch's issues, in order and with repeats",
  async () => {
    const since = 10 * hours;
    const snapshot = (at: number, seq: number, waiting: string[]) =>
      `('EXA','','d','s','r','admission',${ts(at)},${seq},${quote(JSON.stringify({ admission: { waiting } }))})`;
    const rows = inline(snapshotColumns, [
      snapshot(8 * hours, 1, ["EXA-3", "EXA-1", "it's-9"]),
      snapshot(11 * hours, 2, ["EXA-2", "EXA-1", "EXA-3", "EXA-1"]),
      snapshot(12 * hours, 3, ["EXA-2"]),
      snapshot(13 * hours, 4, ["EXA-1", "EXA-3"]),
    ]);
    const read = async (issues: string[]) =>
      (
        await readSnapshots(
          timeSplitSql.admission("EXA", since, window(since, 15 * hours), issues),
          rows
        )
      ).sort((a, b) => a.seq - b.seq);
    const lists = (answer: AdmissionRow[]) => answer.map(({ seq, waiting }) => [seq, waiting]);
    const cut = await read(["EXA-1", "EXA-3"]);
    expect(lists(cut)).toEqual([
      [1, ["EXA-3", "EXA-1"]],
      [2, ["EXA-1", "EXA-3", "EXA-1"]],
      [3, []],
      [4, ["EXA-1", "EXA-3"]],
    ]);
    expect(lists(await read(["it's-9"]))).toEqual([
      [1, ["it's-9"]],
      [2, []],
      [3, []],
      [4, []],
    ]);
    // Its control: with every issue named, each list is whole. The batch's issues then wait in
    // the same spans as with the whole lists.
    const whole = await read(["EXA-1", "EXA-2", "EXA-3", "it's-9"]);
    expect(lists(whole)).toEqual([
      [1, ["EXA-3", "EXA-1", "it's-9"]],
      [2, ["EXA-2", "EXA-1", "EXA-3", "EXA-1"]],
      [3, ["EXA-2"]],
      [4, ["EXA-1", "EXA-3"]],
    ]);
    for (const issue of ["EXA-1", "EXA-3"])
      expect(admissionWaiting(cut).get(issue)).toEqual(admissionWaiting(whole).get(issue));
    expect(admissionWaiting(cut).get("EXA-2")).toBeUndefined();
  },
  30_000
);

storeTest(
  "the admission read keeps one predecessor on a tie and every window row of an unmerged key",
  async () => {
    const since = 10 * hours;
    const row = (
      issue: string,
      deployment: string,
      run: string,
      kind: string,
      at: number,
      seq: number,
      waiting: string[],
      project = "EXA"
    ) =>
      `(${quote(project)},${quote(issue)},${quote(deployment)},${quote(`${deployment}-state`)},${quote(run)},${quote(kind)},${ts(at)},${seq},${quote(JSON.stringify({ admission: { waiting } }))})`;
    const rows = [
      row("", "d1", "r1", "admission", 7 * hours, 1, []),
      // Four candidates for the predecessor at one (at, seq): an unmerged duplicate pair in each of
      // two deployments. The larger key wins every time, and its two copies give one row.
      row("", "d1", "r1", "admission", 8 * hours, 2, ["EXA-1"]),
      row("", "d1", "r1", "admission", 8 * hours, 2, ["EXA-1"]),
      row("", "d2", "r9", "admission", 8 * hours, 2, ["EXA-2"]),
      row("", "d2", "r9", "admission", 8 * hours, 2, ["EXA-2"]),
      row("", "d1", "r1", "admission", since, 3, ["EXA-3"]),
      // A new run starts its seq again; its key is not merged yet, so both copies are window rows.
      row("", "d1", "r2", "admission", 12 * hours, 1, ["EXA-4"]),
      row("", "d1", "r2", "admission", 12 * hours, 1, ["EXA-4"]),
      row("", "d1", "r1", "admission", 15 * hours, 4, ["EXA-5"]),
      row("", "d1", "r1", "lane", 11 * hours, 5, ["EXA-6"]),
      row("", "d1", "r1", "admission", 11 * hours, 6, ["EXA-7"], "OTHER"),
      row("EXA-1", "d1", "r1", "admission", 9 * hours, 7, ["EXA-1"]),
      row("EXA-1", "d1", "r1", "admission", 7.5 * hours, 8, ["EXA-1"]),
      row("EXA-1", "d1", "r1", "change", 11 * hours, 9, []),
    ];
    const issues = [1, 2, 3, 4, 5, 6, 7].map((n) => `EXA-${n}`);
    const read = async (from: number, values: string[]) =>
      (
        await readSnapshots(
          timeSplitSql.admission("EXA", from, window(from, 15 * hours), issues),
          inline(snapshotColumns, values)
        )
      ).sort(
        (a, b) =>
          Number(a.prior ?? 0) - Number(b.prior ?? 0) ||
          a.at_ms - b.at_ms ||
          a.seq - b.seq ||
          JSON.stringify(a.waiting).localeCompare(JSON.stringify(b.waiting))
      );
    for (let attempt = 0; attempt < 3; attempt++)
      expect(await read(since, attempt === 1 ? [...rows].reverse() : rows)).toEqual([
        { at_ms: 10 * hours, seq: 3, prior: 0, waiting: ["EXA-3"] },
        { at_ms: 12 * hours, seq: 1, prior: 0, waiting: ["EXA-4"] },
        { at_ms: 12 * hours, seq: 1, prior: 0, waiting: ["EXA-4"] },
        { at_ms: 8 * hours, seq: 2, prior: 1, waiting: ["EXA-2"] },
        { at_ms: 9 * hours, seq: 7, prior: 2, waiting: [] },
      ]);
    // No predecessor: the check then reads every snapshot that names an issue before the end. A
    // check row says only that such a snapshot exists; the answer that holds it is refused.
    expect(await read(6 * hours, rows)).toEqual([
      { at_ms: 7 * hours, seq: 1, prior: 0, waiting: [] },
      { at_ms: 8 * hours, seq: 2, prior: 0, waiting: ["EXA-1"] },
      { at_ms: 8 * hours, seq: 2, prior: 0, waiting: ["EXA-1"] },
      { at_ms: 8 * hours, seq: 2, prior: 0, waiting: ["EXA-2"] },
      { at_ms: 8 * hours, seq: 2, prior: 0, waiting: ["EXA-2"] },
      { at_ms: 10 * hours, seq: 3, prior: 0, waiting: ["EXA-3"] },
      { at_ms: 12 * hours, seq: 1, prior: 0, waiting: ["EXA-4"] },
      { at_ms: 12 * hours, seq: 1, prior: 0, waiting: ["EXA-4"] },
      { at_ms: 7.5 * hours, seq: 8, prior: 2, waiting: [] },
      { at_ms: 9 * hours, seq: 7, prior: 2, waiting: [] },
    ]);
    // An empty window keeps its predecessor alone.
    expect(await read(14 * hours, rows.slice(0, 5))).toEqual([
      { at_ms: 8 * hours, seq: 2, prior: 1, waiting: ["EXA-2"] },
    ]);
  },
  30_000
);

function states(ranges: readonly [string, number, number][]) {
  const rows = ranges.map(
    ([state, a, b]) => `(${quote(repo)},7,${quote(state)},${ts(a)},${ts(b)})`
  );
  const columns =
    "repo String, pr UInt64, state String, started_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC')";
  if (rows.length > 0) return inline(columns, rows);
  return `(SELECT * FROM ${inline(columns, [`(${quote(repo)},7,'queue',${ts(0)},${ts(1)})`])} WHERE 0)`;
}

function deliveries(
  rows: readonly [string, number, string, string, number, string][],
  cutoff = 2000
) {
  return inline(
    "repository String, number UInt64, kind String, action String, received_at DateTime64(3, 'UTC'), payload String",
    [
      ...rows.map(
        ([repository, number, kind, action, at, payload]) =>
          `(${quote(repository)},${number},${quote(kind)},${quote(action)},${ts(at)},${quote(payload)})`
      ),
      `('elsewhere/experiment',7,'pr','closed',${ts(1550)},'{"merged":"true","merged_at":"1970-01-01T00:00:01.100Z"}')`,
      `(${quote(repo)},8,'pr','closed',${ts(1550)},'{"merged":"true","merged_at":"1970-01-01T00:00:01.100Z"}')`,
      `(${quote(repo)},7,'pr','opened',${ts(1550)},'{"merged":"true","merged_at":"1970-01-01T00:00:01.100Z"}')`,
      `(${quote(repo)},7,'pr','closed',${ts(cutoff)},'{"merged":"true","merged_at":"1970-01-01T00:00:01.100Z"}')`,
    ]
  );
}

async function prAnswers(
  bounds: ExactWindow,
  stateRows: string,
  lifecycle: string,
  sourceUntilMs = 2000
) {
  const answers = base(bounds);
  const rows = (await runOn(timeSplitSql.pullRequestSpans(repo, [7], bounds, sourceUntilMs), {
    "events.pull_request_state_spans": stateRows,
    "events.github_deliveries_public": lifecycle,
  })) as PullRequestSpanRow[];
  answers.pullRequestSpans = answer(rows, ["7"]);
  return answers;
}

const gap: readonly Source[] = [{ input: "pullRequests", key: "pull request 7", defect: "absent" }];
const subscriptionWitness: readonly Source[] = [
  { input: "envoyCalls", key: '["subscribe","github.acme.experiment.pr.7.>"]', defect: null },
];

function subscribe(answers: TimeSplitAnswers, at: number) {
  answers.calls = answer([
    {
      ...hostRow,
      call_id: "subscribe",
      newest: [
        "envoy_subscribe",
        at,
        false,
        JSON.stringify({ topics: ["github.acme.experiment.pr.7.>"] }),
        false,
      ],
    },
  ]);
}

storeTest(
  "PR lifecycle witnesses are scoped to one capture and survive narrow replay",
  async () => {
    const queue = states([["queue", 0, 1500]]);
    const missing = deliveries([]);
    const merged = deliveries([
      [repo, 7, "pr", "closed", 1501, '{"merged":"true","merged_at":"1970-01-01T00:00:01.500Z"}'],
    ]);
    for (const [lifecycle, expected] of [
      [missing, "cause_unknown"],
      [merged, "idle"],
    ] as const) {
      for (const bounds of [window(0, 2000), window(1700, 1900)]) {
        const answers = await prAnswers(bounds, queue, lifecycle);
        subscribe(answers, 0);
        const decision = decisionAt(answers, 1750);
        expect(decision?.member).toBe(expected);
        expect(decision?.sources).toEqual(expected === "idle" ? [] : gap);
        if (bounds.fromNs === 0n)
          expect(splitSession(input(answers), bounds).sumsNs.merge_queue_wait).toBe(1_500_000_000n);
      }
    }
  },
  45_000
);

storeTest(
  "an unmerged close receipt cannot establish occurrence or replace covering reopened state",
  async () => {
    const reopened = states([
      ["queue", 0, 1500],
      ["queue", 1600, 1900],
    ]);
    const lateSpan = states([
      ["queue", 0, 1500],
      ["queue", 1800, 1900],
    ]);
    for (const [stateRows, received, expected] of [
      [reopened, 1500, "merge_queue_wait"],
      [lateSpan, 1500, "cause_unknown"],
      [reopened, 1800, "cause_unknown"],
    ] as const) {
      const bounds = window(1700, 1900);
      const rows = deliveries([[repo, 7, "pr", "closed", received, '{"merged":"false"}']]);
      const answers = await prAnswers(bounds, stateRows, rows);
      subscribe(answers, 1700);
      expect(decisionAt(answers, 1750)?.member).toBe(expected);
      expect(decisionAt(answers, 1850)?.member).toBe(
        received === 1800 ? "cause_unknown" : "merge_queue_wait"
      );
      if (received === 1800) {
        expect(decisionAt(answers, 1750)?.sources).toEqual(gap);
        const direct = {
          ...answers,
          calls: answer([]),
          intervals: answer([
            {
              ...hostRow,
              set_version: 1,
              classifier_version: "r6-2026-12-22.2",
              classified_from: 0,
              classified_to: 2000,
              in_window: [
                [
                  "message_wait",
                  0,
                  2000,
                  "envoy",
                  [["envoy", "github.acme.experiment.pr.7.>", "target"]],
                ],
              ],
            },
          ]) as Answer<IntervalRow>,
        };
        expect(decisionAt(direct, 1850)).toMatchObject({
          member: "merge_queue_wait",
          sources: [
            { input: "intervals", key: '["target","github.acme.experiment.pr.7.>"]', defect: null },
          ],
        });
        subscribe(answers, 1825);
        expect(decisionAt(answers, 1850)).toMatchObject({
          member: "merge_queue_wait",
          sources: subscriptionWitness,
        });
        if ("rows" in answers.pullRequestSpans) {
          answers.pullRequestSpans = answer(
            answers.pullRequestSpans.rows.map((row) => ({ ...row, close_ats: [1500] })),
            ["7"]
          );
        } else throw new Error("fixture did not read the PR projection");
        subscribe(answers, 1700);
        expect(decisionAt(answers, 1850)).toMatchObject({
          member: "merge_queue_wait",
          sources: subscriptionWitness,
        });
        subscribe(answers, 1400);
        expect(decisionAt(answers, 1850)).toMatchObject({ member: "idle", sources: [] });
      }
    }
  },
  45_000
);

storeTest(
  "wide and narrow CI reads agree on the finite covering extent of an attempt",
  async () => {
    const start = 40 * 24 * hours;
    const until = start + 6 * hours;
    const stateRows = states([["approved", start, until]]);
    const columns =
      "repository String, run_id UInt64, run_attempt UInt32, kind String, pull_request UInt64, attempt_at DateTime64(3, 'UTC'), completed_at Nullable(DateTime64(3, 'UTC'))";
    const old = `(${quote(repo)},1,1,'pull_request',7,${ts(start - 35 * 24 * hours + 4 * hours)},NULL)`;
    const covering = `(${quote(repo)},2,1,'pull_request',7,${ts(start + 5 * hours - 24 * hours)},${ts(until + hours)})`;
    for (const [attempts, expected] of [
      [[old, covering], "ci_wait"],
      [[old], "cause_unknown"],
    ] as const) {
      const original = inline(columns, attempts);
      for (const from of [start, start + 5 * hours]) {
        const bounds = window(from, until);
        const answers = await prAnswers(bounds, stateRows, deliveries([], until), until);
        answers.spans = answer([
          { ...hostRow, span_from: start, span_to: until, parent_session: null, title: null },
        ]);
        answers.intervals = answer([
          {
            ...hostRow,
            set_version: 1,
            classifier_version: "r6-2026-12-22.2",
            classified_from: start,
            classified_to: until,
            in_window: [["message_wait", start, until, "", []]],
          },
        ]);
        const rows = (await runOn(timeSplitSql.ciRuns(repo, [7], bounds), {
          "events.repository_ci_runs_public": (args) =>
            `(SELECT * FROM ${original} WHERE attempt_at >= ${args.since} AND attempt_at < ${args.until})`,
        })) as CiRunRow[];
        expect(rows.some((row) => row.run_id === 1)).toBe(from === start);
        answers.ciRuns = answer(rows, ["7"]);
        subscribe(answers, start);
        const actual = decisionAt(answers, start + 5 * hours);
        expect(actual).toMatchObject({
          endNs: nsOfMs(until),
          member: expected,
          group: "waiting",
          sources:
            expected === "ci_wait"
              ? subscriptionWitness
              : [{ input: "ciRuns", key: "pull request 7", defect: "absent" }],
        });
      }
    }
  },
  55_000
);

storeTest(
  "a merge-only row ends a PR wait and later active bounds dispute an incompatible merge",
  async () => {
    const occurrence = deliveries([
      [repo, 7, "pr", "closed", 1500, '{"merged":"true","merged_at":"1970-01-01T00:00:01.400Z"}'],
    ]);
    const missingOccurrence = deliveries([[repo, 7, "pr", "closed", 1500, '{"merged":"true"}']]);
    const noState = states([]);
    const laterActive = states([
      ["queue", 0, 1400],
      ["approved", 1800, 1900],
    ]);
    for (const bounds of [window(0, 2000), window(1350, 1700)]) {
      const terminal = await prAnswers(bounds, noState, occurrence);
      subscribe(terminal, 0);
      expect(decisionAt(terminal, 1375)).toMatchObject({ member: "cause_unknown", sources: gap });
      expect(decisionAt(terminal, 1600)).toMatchObject({ member: "idle", sources: [] });
      const conflict = await prAnswers(bounds, laterActive, occurrence);
      subscribe(conflict, 0);
      expect(decisionAt(conflict, 1375)).toMatchObject({
        member: "merge_queue_wait",
        sources: subscriptionWitness,
      });
      expect(decisionAt(conflict, 1600)).toMatchObject({
        member: "cause_unknown",
        sources: [{ input: "pullRequests", key: "pull request 7", defect: "conflict" }],
      });
    }
    const corrupt = await prAnswers(window(0, 2000), noState, missingOccurrence);
    subscribe(corrupt, 0);
    expect(decisionAt(corrupt, 1600)).toMatchObject({
      member: "cause_unknown",
      sources: [{ input: "pullRequests", key: "pull request 7", defect: "corrupt" }],
    });
  },
  45_000
);

storeTest(
  "a job launched 13 hours before a narrow read retains its build class",
  async () => {
    const waitFrom = 15 * hours;
    const launch = 2 * hours;
    const waitTo = waitFrom + 1000;
    const jobs = inline(
      "host String, session_id String, kind String, ts Nullable(DateTime64(3, 'UTC')), tool_call_id Nullable(String), text String",
      [
        `('h','s','tool_result',${ts(launch)},'launch','Backgrounded as job bg_3')`,
        `('h','s','tool_result',${ts(waitFrom + 500)},'later','Backgrounded as job bg_3')`,
        `('other-host','s','tool_result',${ts(launch)},'foreign','Backgrounded as job bg_3')`,
      ]
    );
    const classes = inline("host String, session_id String, call_id String, class String", [
      "('h','s','launch','lean build')",
      "('h','s','later','other shell')",
    ]);
    for (const bounds of [window(0, waitTo), window(waitFrom + 300, waitTo)]) {
      const answers = base(bounds);
      const jobsRows = await runOn(timeSplitSql.jobs(keys, 0, bounds), {
        "transcripts.messages": jobs,
      });
      const classesRows = await runOn(
        timeSplitSql.callClasses(keys, ["launch", "later"], 0, bounds),
        { "events.tool_call_days_scoped": classes }
      );
      const covered = { from: 0, to: waitTo };
      answers.spans = answer([
        { ...hostRow, span_from: 0, span_to: waitTo, parent_session: null, title: null },
      ]);
      answers.intervals = answer([
        {
          ...hostRow,
          set_version: 1,
          classifier_version: "r6-2026-12-22.2",
          classified_from: waitFrom,
          classified_to: waitTo,
          in_window: [["message_wait", waitFrom, waitTo, "command", [["command", "bg_3", "wait"]]]],
        },
      ]);
      answers.jobs = answer(jobsRows as KeyedJobRow[], [key], covered);
      answers.callClasses = answer(classesRows as CallClassRow[], [key], covered);
      expect(decisionAt(answers, waitFrom + 350)).toMatchObject({
        member: "build_wait",
        sources: [],
      });
      if ("rows" in answers.jobs)
        answers.jobs = answer(
          answers.jobs.rows.filter((row) => row.launch_call !== "launch"),
          [key],
          covered
        );
      expect(decisionAt(answers, waitFrom + 350)).toMatchObject({
        member: "cause_unknown",
        sources: [{ input: "jobs", key: "bg_3", defect: "absent" }],
      });
    }
  },
  45_000
);
