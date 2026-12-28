import { expect, test } from "bun:test";
import { errorKind, type Span, splitSession } from "../model/time-split";
import { createReader } from "./store";
import {
  admissionWaiting,
  askSpans,
  callFromRow,
  type IntervalRow,
  intervalsFromRow,
  issueStates,
  literal,
  type MessageRow,
  messageFromRow,
  newestSets,
  type PullRequestSpanRow,
  pullRequestFacts,
  sessionCalls,
  type ToolCallRow,
  timeSplitSql,
  toolCallFromRow,
  workerLifecycle,
} from "./time-split-reads";

const prior = "r6-2026-12-22.2";
const next = "r6-2026-12-28.1";
const sessionA = "01900000-0000-7000-8000-00000000000a";
const sessionQ = "it's";
const keys = [
  { host: "legion-exa", sessionId: sessionA },
  { host: "legion-exa", sessionId: sessionQ },
];
const T = Date.UTC(2026, 11, 26, 19);
const window = { from: T, to: Date.UTC(2026, 11, 27, 1) };
const sec = (s: number) => T + s * 1000;
const H = 3_600_000;
const D = 24 * H;
const MAX = Number.MAX_SAFE_INTEGER;

const store =
  process.env.TRANSCRIPT_STORE_URL && process.env.TRANSCRIPT_STORE_TOKEN_FILE
    ? createReader(process.env)
    : undefined;
const storeTest = test.skipIf(store === undefined);

const quote = (v: string) =>
  `'${v
    .replaceAll("\\", "\\\\")
    .replaceAll("'", "\\'")
    .replaceAll("\n", "\\n")
    .replaceAll("\r", "\\r")
    .replaceAll("\t", "\\t")}'`;
const ts = (ms: number) => `fromUnixTimestamp64Milli(toInt64(${ms}), 'UTC')`;
const inline = (type: string, rows: readonly string[]) =>
  `values(${quote(type)}, ${rows.join(", ")})`;

type Relation = string | ((args: Readonly<Record<string, string>>) => string);

function namedArguments(text: string) {
  const args: Record<string, string> = {};
  let depth = 0;
  let start = 0;
  for (let i = 0; i <= text.length; i++) {
    const c = text.charAt(i);
    if (c === "(" || c === "[") depth++;
    if (c === ")" || c === "]") depth--;
    if ((c === "," && depth === 0) || i === text.length) {
      const [name = "", ...value] = text.slice(start, i).split("=");
      args[name.trim()] = value.join("=").trim();
      start = i + 1;
    }
  }
  return args;
}

async function runOn(sql: string, relations: Readonly<Record<string, Relation>>) {
  if (store === undefined) throw new Error("the stand-in runs need the store");
  let local = sql;
  for (const [name, rows] of Object.entries(relations)) {
    const from = `FROM ${name}`;
    let start = local.indexOf(from);
    if (start < 0) throw new Error(`the statement reads no ${name}`);
    while (start >= 0) {
      let end = start + from.length;
      let args: Record<string, string> = {};
      if (local.startsWith(" FINAL", end)) end += " FINAL".length;
      else if (local[end] === "(") {
        const open = end;
        let depth = 0;
        do {
          if (local[end] === "(") depth++;
          if (local[end] === ")") depth--;
          end++;
        } while (depth > 0 && end < local.length);
        args = namedArguments(local.slice(open + 1, end - 1));
      }
      const stand = `FROM ${typeof rows === "string" ? rows : rows(args)}`;
      local = `${local.slice(0, start)}${stand}${local.slice(end)}`;
      start = local.indexOf(from, start + stand.length);
    }
  }
  local = local
    .replace(/(\s)PREWHERE (.*(?:\n\s*AND .*)*)\n(\s*)WHERE /g, "$1WHERE ($2)\n$3AND ")
    .replace(/(\s)PREWHERE /g, "$1WHERE ");
  const out: Record<string, unknown>[] = [];
  const decode = (raw: unknown) => raw as Record<string, unknown>;
  for await (const row of store(local, {}, decode, AbortSignal.timeout(25_000))) out.push(row);
  return out;
}

const by =
  (...fields: string[]) =>
  (a: Record<string, unknown>, b: Record<string, unknown>) => {
    for (const f of fields) {
      const [x, y] = [String(a[f]), String(b[f])];
      if (x !== y) return x < y ? -1 : 1;
    }
    return 0;
  };

test("a literal escapes quotes, backslashes, and newline, return and tab", () => {
  expect(literal("it's \\ fine")).toBe("'it\\'s \\\\ fine'");
  expect(literal("a\nb\r\tc")).toBe("'a\\nb\\r\\tc'");
});

test("no statement renames a column to its own name through toString", () => {
  const statements = [
    timeSplitSql.intervals(keys, window, true),
    timeSplitSql.spans(keys),
    timeSplitSql.marks(keys),
    timeSplitSql.edges(keys),
    timeSplitSql.lastMessages(keys),
    timeSplitSql.calls(keys),
    timeSplitSql.jobs(keys, window),
    timeSplitSql.callClasses(keys, ["call-1"], window),
    timeSplitSql.toolCalls(keys, window),
    timeSplitSql.workerEvents(keys, window),
    timeSplitSql.stateChanges(["EXA-1002"], window),
    timeSplitSql.admission("EXA", window),
    timeSplitSql.pullRequestSpans("acme/exp-a", [62], window),
    timeSplitSql.ciRuns("acme/exp-a", [62], window),
    timeSplitSql.lostIntervals(["EXA-1002", "EXA-1004"]),
    timeSplitSql.askOpenings(keys, window),
    timeSplitSql.askCloses(["EXA-1001"]),
  ];
  for (const sql of statements)
    for (const match of sql.matchAll(/toString\((\w+)\) AS (\w+)/g))
      expect(match[2]).not.toBe(match[1]);
});

const setColumns =
  "host LowCardinality(String), session_id String, classifier LowCardinality(String), " +
  "outcome LowCardinality(String), version UInt64, intervals Array(Tuple(state LowCardinality(String), " +
  "started_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC'), clock LowCardinality(String), counted UInt8, " +
  "wait_kind LowCardinality(String), wait_targets Array(Tuple(kind LowCardinality(String), target String, call_id String))))";
const factColumn =
  ", facts Array(Tuple(kind LowCardinality(String), class LowCardinality(String), " +
  "started_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC')))";
const iv = (
  state: string,
  a: number,
  b: number,
  clock: string,
  counted: number,
  kind = "",
  targets = "[]"
) =>
  `(${quote(state)}, ${ts(sec(a))}, ${ts(sec(b))}, ${quote(clock)}, ${counted}, ${quote(kind)}, ${targets})`;
const fact = (kind: string, cls: string, a: number, b: number) =>
  `(${quote(kind)}, ${quote(cls)}, ${ts(sec(a))}, ${ts(sec(b))})`;
const setRowSql = (
  host: string,
  session: string,
  classifier: string,
  outcome: string,
  version: number,
  intervals: string[],
  facts?: string[]
) =>
  `(${quote(host)}, ${quote(session)}, ${quote(classifier)}, ${quote(outcome)}, ${version}, [${intervals.join(", ")}]${
    facts === undefined ? "" : `, [${facts.join(", ")}]`
  })`;

storeTest(
  "the interval read: each session's newest ok set, its counted whole intervals in the window, and the facts of those intervals or of no whole interval",
  async () => {
    const sets = inline(`${setColumns}${factColumn}`, [
      setRowSql(
        "legion-exa",
        sessionA,
        prior,
        "ok",
        1,
        [iv("message_wait", 0, 10, "whole", 1)],
        []
      ),
      setRowSql(
        "legion-exa",
        sessionA,
        next,
        "ok",
        2,
        [
          iv("model", 0, 10, "whole", 1),
          iv("message_wait", 10, 20, "whole", 1, "command", "[('command', 'bg_1', 'c1')]"),
          iv("model", 20, 30, "whole", 0),
          iv("model", 30, 40, "capped", 1),
          iv("model", 40, 50, "whole", 1),
          iv("model", 50, 50, "whole", 1),
          iv("model", 25_000, 25_010, "whole", 1),
        ],
        [
          fact("model_request_failed", "rate_limit", 0, 10),
          fact("model_request_failed", "quota", 20, 30),
          fact("model_request_failed", "connection", 30, 40),
          fact("after_failed_request", "rate_limit", 41, 49),
          fact("model_request_failed", "other", -100, -90),
        ]
      ),
      setRowSql("legion-exa", sessionA, next, "error", 3, [], []),
      setRowSql("legion-exa", sessionQ, prior, "ok", 1, [iv("stalled", 100, 160, "whole", 1)], []),
      setRowSql("legion-exa", sessionQ, next, "error", 2, [iv("model", 100, 160, "whole", 1)], []),
      setRowSql("other-host", sessionA, prior, "ok", 9, [iv("model", 0, 10, "whole", 1)], []),
    ]);
    const rows = await runOn(timeSplitSql.intervals(keys, window, true), {
      "events.session_state_sets": sets,
    });
    expect(rows.sort(by("session_id"))).toEqual([
      {
        host: "legion-exa",
        session_id: sessionA,
        set_version: 2,
        classifier_version: next,
        classified_from: sec(0),
        classified_to: sec(25_010),
        in_window: [
          ["model", sec(0), sec(10), "", []],
          ["message_wait", sec(10), sec(20), "command", [["command", "bg_1", "c1"]]],
          ["model", sec(40), sec(50), "", []],
        ],
        set_facts: [
          ["model_request_failed", "rate_limit", sec(0), sec(10), 1],
          ["model_request_failed", "connection", sec(30), sec(40), 0],
          ["after_failed_request", "rate_limit", sec(41), sec(49), 0],
        ],
      },
      {
        host: "legion-exa",
        session_id: sessionQ,
        set_version: 1,
        classifier_version: prior,
        classified_from: sec(100),
        classified_to: sec(160),
        in_window: [["stalled", sec(100), sec(160), "", []]],
        set_facts: [],
      },
    ]);
    expect(intervalsFromRow(rows[0] as IntervalRow).facts).toEqual([
      {
        kind: "model_request_failed",
        class: "rate_limit",
        from: sec(0),
        to: sec(10),
        matched: true,
      },
      {
        kind: "model_request_failed",
        class: "connection",
        from: sec(30),
        to: sec(40),
        matched: false,
      },
      {
        kind: "after_failed_request",
        class: "rate_limit",
        from: sec(41),
        to: sec(49),
        matched: false,
      },
    ]);
  },
  30_000
);

storeTest(
  "a fact has one interval on each clock (whole, 600s, 120s): it reads once, matched by its whole copy, and goes with an uncounted whole copy",
  async () => {
    const sets = inline(`${setColumns}${factColumn}`, [
      setRowSql(
        "legion-exa",
        sessionA,
        next,
        "ok",
        1,
        [
          iv("model", 0, 10, "whole", 1),
          iv("model", 0, 10, "600s", 1),
          iv("model", 0, 10, "120s", 1),
          iv("model", 10, 20, "whole", 0),
          iv("model", 10, 20, "600s", 1),
          iv("model", 10, 20, "120s", 1),
        ],
        [
          fact("model_request_failed", "rate_limit", 0, 10),
          fact("after_failed_request", "quota", 0, 10),
          fact("model_request_failed", "quota", 10, 20),
        ]
      ),
    ]);
    const rows = await runOn(timeSplitSql.intervals(keys, window, true), {
      "events.session_state_sets": sets,
    });
    expect(rows.map((r) => [r.in_window, r.set_facts])).toEqual([
      [
        [["model", sec(0), sec(10), "", []]],
        [
          ["model_request_failed", "rate_limit", sec(0), sec(10), 1],
          ["after_failed_request", "quota", sec(0), sec(10), 1],
        ],
      ],
    ]);
  },
  30_000
);

function splitOf(row: IntervalRow, span: Span) {
  return splitSession(
    {
      kind: "other",
      repository: "acme/exp-a",
      span,
      set: intervalsFromRow(row),
      messages: [],
      lastMessage: null,
      callClasses: new Map(),
      jobs: [],
      envoyCalls: [],
      cutCalls: [],
      declaredWaits: [],
      pullRequests: new Map(),
      legion: null,
      lostIntervals: [],
      asks: [],
      toolCalls: [],
    },
    window
  );
}

storeTest(
  "a fact on an uncounted whole interval goes with it, neither unmatched nor unknown; a fact on no whole interval is unmatched and unknown",
  async () => {
    const sets = inline(`${setColumns}${factColumn}`, [
      setRowSql(
        "legion-exa",
        sessionA,
        next,
        "ok",
        1,
        [
          iv("model", 0, 10, "whole", 1),
          iv("model", 10, 20, "whole", 0),
          iv("message_wait", 20, 30, "whole", 1),
        ],
        [
          fact("model_request_failed", "rate_limit", 0, 10),
          fact("model_request_failed", "quota", 10, 20),
        ]
      ),
      setRowSql(
        "legion-exa",
        sessionQ,
        next,
        "ok",
        1,
        [
          iv("model", 100, 110, "whole", 1),
          iv("model", 110, 120, "600s", 1),
          iv("model", 120, 130, "whole", 1),
        ],
        [fact("model_request_failed", "connection", 110, 120)]
      ),
    ]);
    const rows = (
      await runOn(timeSplitSql.intervals(keys, window, true), {
        "events.session_state_sets": sets,
      })
    ).sort(by("session_id")) as IntervalRow[];
    expect(rows.map((r) => [r.session_id, r.set_facts])).toEqual([
      [sessionA, [["model_request_failed", "rate_limit", sec(0), sec(10), 1]]],
      [sessionQ, [["model_request_failed", "connection", sec(110), sec(120), 0]]],
    ]);
    const [rowA, rowQ] = rows;
    if (rowA === undefined || rowQ === undefined) throw new Error("the read gave no row");
    const dropped = splitOf(rowA, { from: sec(0), to: sec(30) });
    expect(dropped.slices.map((s) => [s.member, s.startMs, s.endMs])).toEqual([
      ["failed_model_request", sec(0), sec(10)],
      ["residual_gap", sec(10), sec(20)],
      ["cause_unknown", sec(20), sec(30)],
    ]);
    expect(dropped.values.failed_model_request).toBe(10_000);
    expect(dropped.values.unknown).toBe(0);
    expect(dropped.unknownMembers).toEqual([]);
    const unmatched = splitOf(rowQ, { from: sec(100), to: sec(130) });
    expect(unmatched.slices.map((s) => [s.member, s.startMs, s.endMs])).toEqual([
      ["model_work", sec(100), sec(110)],
      ["unknown", sec(110), sec(120)],
      ["model_work", sec(120), sec(130)],
    ]);
    expect(unmatched.values.failed_model_request).toBeNull();
    const reason = unmatched.unknownMembers.find((u) => u.member === "failed_model_request");
    expect(reason?.reason).toContain("model_request_failed");
    expect(reason?.reason).toContain("no whole interval");
  },
  30_000
);

storeTest(
  "the interval read without facts runs on a store that has no facts column",
  async () => {
    const sets = inline(setColumns, [
      setRowSql("legion-exa", sessionA, prior, "ok", 1, [iv("model", 0, 10, "whole", 1)]),
    ]);
    const rows = await runOn(timeSplitSql.intervals(keys, window), {
      "events.session_state_sets": sets,
    });
    expect(rows).toEqual([
      {
        host: "legion-exa",
        session_id: sessionA,
        set_version: 1,
        classifier_version: prior,
        classified_from: sec(0),
        classified_to: sec(10),
        in_window: [["model", sec(0), sec(10), "", []]],
      },
    ]);
  },
  30_000
);

storeTest(
  "the ask reads: the sessions' own ask.opened events in the span, and the named issues' person-wait spans",
  async () => {
    const opened = (
      type: string,
      kind: string,
      actor: string,
      id: string,
      issue: string,
      at: number
    ) =>
      `(${quote(type)}, ${quote(kind)}, ${quote(actor)}, ${quote(JSON.stringify({ id }))}, ${quote(issue)}, ${ts(at)})`;
    const events = inline(
      "type LowCardinality(String), actor_kind LowCardinality(String), actor_id String, payload String, " +
        "issue_key String, issued_at DateTime64(3, 'UTC')",
      [
        opened("ask.opened", "session", sessionA, "ask-1", "EXA-1001", sec(60)),
        opened("ask.opened", "session", sessionQ, "ask-2", "EXA-1", sec(120)),
        opened("ask.opened", "person", sessionA, "ask-3", "EXA-1001", sec(70)),
        opened("ask.answered", "session", sessionA, "ask-1", "EXA-1001", sec(80)),
        opened("ask.opened", "session", "another-session", "ask-4", "EXA-1001", sec(90)),
        opened("ask.opened", "session", sessionA, "ask-5", "EXA-1001", window.from - 1),
        opened("ask.opened", "session", sessionA, "ask-6", "EXA-1001", window.to),
      ]
    );
    const openings = await runOn(timeSplitSql.askOpenings(keys, window), {
      "events.dispatch_events_public": events,
    });
    expect(openings.sort(by("ask_id"))).toEqual([
      { session_id: sessionA, ask_id: "ask-1", issue_key: "EXA-1001", at_ms: sec(60) },
      { session_id: sessionQ, ask_id: "ask-2", issue_key: "EXA-1", at_ms: sec(120) },
    ]);
    const waits = inline(
      "ask_id String, issue_key String, from_at DateTime64(3, 'UTC'), to_at Nullable(DateTime64(3, 'UTC'))",
      [
        `('ask-1', 'EXA-1001', ${ts(sec(60))}, ${ts(sec(600))})`,
        `('ask-2', 'EXA-1', ${ts(sec(120))}, NULL)`,
        `('ask-9', 'EXA-9', ${ts(sec(1))}, ${ts(sec(2))})`,
      ]
    );
    const closes = await runOn(timeSplitSql.askCloses(["EXA-1001", "EXA-1"]), {
      "events.person_waits_public": waits,
    });
    expect(closes.sort(by("ask_id"))).toEqual([
      { ask_id: "ask-1", from_ms: sec(60), to_ms: sec(600) },
      { ask_id: "ask-2", from_ms: sec(120), to_ms: null },
    ]);
  },
  30_000
);

storeTest(
  "the tool-call read: one span per call per UTC day, from the later of its start and the day's start, unclipped, by session key, through the view's own days and hosts",
  async () => {
    const row = (
      host: string,
      day: string,
      session: string,
      call: string,
      seconds: number,
      start: number
    ) =>
      `(${quote(host)}, ${quote(day)}, ${quote(session)}, ${quote(call)}, 'bash', ${seconds}, ${ts(start)})`;
    const before = Date.UTC(2026, 11, 26, 23, 59, 30);
    const days = inline(
      "host LowCardinality(String), day Date, session_id String, call_id String, class LowCardinality(String), " +
        "seconds Float64, started_at DateTime64(3, 'UTC')",
      [
        row("legion-exa", "2026-12-26", sessionA, "c-midnight", 30, before),
        row("legion-exa", "2026-12-27", sessionA, "c-midnight", 45, before),
        row("legion-exa", "2026-12-26", sessionA, "c-early", 120, sec(-60)),
        row("legion-exa", "2026-12-26", sessionA, "c-round", 90.0006, Date.UTC(2026, 11, 26, 20)),
        row("other-host", "2026-12-26", sessionA, "c-host", 10, Date.UTC(2026, 11, 26, 20)),
        row(
          "legion-exa",
          "2026-12-26",
          "not-in-batch",
          "c-session",
          10,
          Date.UTC(2026, 11, 26, 20)
        ),
        row("legion-exa", "2026-12-26", sessionA, "c-before", 60, Date.UTC(2026, 11, 26, 18)),
        row("legion-exa", "2026-12-27", sessionA, "c-after", 60, window.to),
        row("legion-exa", "2026-12-26", sessionA, "c-empty", 0, Date.UTC(2026, 11, 26, 21)),
      ]
    );
    const view = (args: Readonly<Record<string, string>>) =>
      `(SELECT * FROM ${days} WHERE day >= toDate(parseDateTime64BestEffort(${args.since}, 3, 'UTC'))
    AND day <= toDate(parseDateTime64BestEffort(${args.until}, 3, 'UTC'))
    AND (empty(${args.hosts}) OR has(${args.hosts}, host)))`;
    const rows = await runOn(timeSplitSql.toolCalls(keys, window), {
      "events.tool_call_days_scoped": view,
    });
    const calls = rows
      .map((r) => ({ host: r.host, session: r.session_id, ...toolCallFromRow(r as ToolCallRow) }))
      .sort(by("callId", "from"));
    expect(calls).toEqual([
      {
        host: "legion-exa",
        session: sessionA,
        callId: "c-early",
        class: "bash",
        from: sec(-60),
        to: sec(60),
      },
      {
        host: "legion-exa",
        session: sessionA,
        callId: "c-midnight",
        class: "bash",
        from: Date.UTC(2026, 11, 26, 23, 59, 30),
        to: Date.UTC(2026, 11, 27),
      },
      {
        host: "legion-exa",
        session: sessionA,
        callId: "c-midnight",
        class: "bash",
        from: Date.UTC(2026, 11, 27),
        to: Date.UTC(2026, 11, 27, 0, 0, 45),
      },
      {
        host: "legion-exa",
        session: sessionA,
        callId: "c-round",
        class: "bash",
        from: Date.UTC(2026, 11, 26, 20),
        to: Date.UTC(2026, 11, 26, 20, 1, 30, 1),
      },
    ]);
  },
  30_000
);

storeTest(
  "the call read: each call's newest (batch, rev) row, chosen before the tool, command and start filters, so an older matching revision never comes back",
  async () => {
    const call = (
      session: string,
      id: string,
      batch: number,
      rev: number,
      tool: string,
      start: number | null,
      command: string,
      isError = "false"
    ) =>
      `('legion-exa', ${quote(session)}, ${quote(id)}, ${quote(tool)}, ${start === null ? "NULL" : ts(start)}, ${isError}, ${quote(command)}, ${rev}, ${batch})`;
    const subscribe = (topic: string) => JSON.stringify({ topics: [topic] });
    const declare = JSON.stringify({ action: "declare_wait", reason: "ci" });
    const stored = (text: string) => text.slice(0, 4000);
    const pad = "x".repeat(4000);
    const exact = `envoy_subscribe({topics: ['e']})${"é".repeat(4000 - 32)}`;
    const wide = `${"é".repeat(3999 - 32)}envoy_subscribe({topics: ['w']})`;
    const cutCell = stored(JSON.stringify({ language: "py", code: `x = 1\n# ${pad}` }));
    const shortCell = cutCell.slice(0, 3999);
    const cutWrite = stored(JSON.stringify({ content: pad, path: "xd://envoy_subscribe" }));
    const pathWrite = stored(JSON.stringify({ path: "notes.md", content: pad }));
    const publish = stored(JSON.stringify({ path: "xd://envoy_publish", content: pad }));
    const rows = inline(
      "host LowCardinality(String), session_id String, call_id String, tool LowCardinality(Nullable(String)), " +
        "started_at Nullable(DateTime64(3, 'UTC')), is_error Nullable(Bool), command Nullable(String), rev Int64, batch Int32",
      [
        call(sessionA, "c-revived", 1, 5, "envoy_subscribe", sec(10), subscribe("old")),
        call(sessionA, "c-revived", 2, 1, "write", sec(10), JSON.stringify({ path: "notes.md" })),
        call(sessionA, "c-batch", 1, 7, "envoy_subscribe", sec(20), subscribe("old")),
        call(sessionA, "c-batch", 2, 2, "envoy_subscribe", sec(21), subscribe("new")),
        call(sessionA, "c-batch", 2, 2, "envoy_subscribe", sec(21), subscribe("new")),
        call(sessionA, "c-unstarted", 3, 1, "eval", sec(30), "envoy_subscribe({topics: ['a']})"),
        call(sessionA, "c-unstarted", 3, 2, "eval", null, "envoy_subscribe({topics: ['a']})"),
        call(sessionA, "c-kept", 3, 1, "write", sec(40), JSON.stringify({ path: "a.md" })),
        call(sessionA, "c-kept", 3, 2, "legion", sec(41), declare, "NULL"),
        call(sessionQ, "c-wide", 1, 1, "eval", sec(55), wide),
        call(sessionQ, "c-exact", 1, 1, "eval", sec(56), exact),
        call(sessionQ, "c-cutcell", 1, 1, "eval", sec(57), cutCell),
        call(sessionQ, "c-shortcell", 1, 1, "eval", sec(58), shortCell),
        call(sessionQ, "c-cutwrite", 1, 1, "write", sec(59), cutWrite),
        call(sessionQ, "c-pathwrite", 1, 1, "write", sec(59), pathWrite),
        call(sessionQ, "c-publish", 1, 1, "write", sec(59), publish),
        call("not-in-batch", "c-session", 1, 1, "envoy_subscribe", sec(60), subscribe("x")),
        call("not-in-batch", "c-kept", 9, 9, "write", sec(42), JSON.stringify({ path: "b.md" })),
      ]
    );
    const got = await runOn(timeSplitSql.calls(keys), { "transcripts.tool_calls": rows });
    expect(got.sort(by("call_id"))).toEqual([
      {
        host: "legion-exa",
        session_id: sessionA,
        call_id: "c-batch",
        newest: ["envoy_subscribe", sec(21), false, subscribe("new"), false],
      },
      {
        host: "legion-exa",
        session_id: sessionQ,
        call_id: "c-cutcell",
        newest: ["eval", sec(57), false, cutCell, true],
      },
      {
        host: "legion-exa",
        session_id: sessionQ,
        call_id: "c-cutwrite",
        newest: ["write", sec(59), false, cutWrite, true],
      },
      {
        host: "legion-exa",
        session_id: sessionQ,
        call_id: "c-exact",
        newest: ["eval", sec(56), false, exact, true],
      },
      {
        host: "legion-exa",
        session_id: sessionA,
        call_id: "c-kept",
        newest: ["legion", sec(41), false, declare, false],
      },
      {
        host: "legion-exa",
        session_id: sessionQ,
        call_id: "c-publish",
        newest: ["write", sec(59), false, publish, true],
      },
      {
        host: "legion-exa",
        session_id: sessionQ,
        call_id: "c-wide",
        newest: ["eval", sec(55), false, wide, false],
      },
    ]);
  },
  30_000
);

storeTest(
  "the error-row read: an assistant error row's whole text, a relaunch turn's first 300 characters, by session key",
  async () => {
    const row = (session: string, s: number, role: string, kind: string, text: string) =>
      `('legion-exa', ${quote(session)}, ${ts(sec(s))}, ${quote(role)}, ${quote(kind)}, ${quote(text)})`;
    const late = `stopReason: error\n${"é".repeat(400)} refusal`;
    const relaunchTurn = `Your previous process ended because ${"é".repeat(400)}`;
    const messages = inline(
      "host String, session_id String, ts Nullable(DateTime64(3, 'UTC')), role String, kind String, text String",
      [
        row(sessionA, 1, "assistant", "error", late),
        row(sessionA, 2, "user", "user", relaunchTurn),
        row(sessionA, 3, "user", "user", "hello"),
        row(sessionA, 4, "toolResult", "error", "stopReason: error\n429"),
        row("not-in-batch", 5, "assistant", "error", "stopReason: error\n429"),
      ]
    );
    const rows = await runOn(timeSplitSql.marks(keys), { "transcripts.messages": messages });
    const got = rows.sort(by("at_ms")).map((r) => messageFromRow(r as MessageRow));
    expect(got).toEqual([
      { at: sec(1), role: "assistant", kind: "error", text: late },
      { at: sec(2), role: "user", kind: "user", text: relaunchTurn.slice(0, 300) },
    ]);
    expect(errorKind(got[0]?.text ?? "")).toBe("refusal");
  },
  30_000
);

const capturePatterns = {
  retryPrefix: "^Retry budget exhausted after [0-9]+ retries: ",
  notFailed:
    "(?i)refusal|cyber_policy|invalid_prompt|content was flagged|flagged as potentially violating" +
    "|no request goes to|^The apiKey command .* produced no key",
  safetyBlock: String.raw`^(?:misalignment_policy_violation:|Provider finish_reason: content_filter$|invalid_request_error: Request blocked\.$)`,
  stopNotice: "^Claude stopped here because .* now requires usage credits",
  classes: [
    ["loop_detected", "^Thinking loop detected"],
    [
      "quota",
      "(?i)insufficient_quota|quota exceeded|requires usage credits|your credit balance is too low to access the Anthropic API",
    ],
    ["rate_limit", String.raw`(?i)rate.?limit|too many requests|\b429\b|\bTPM\b`],
    [
      "overloaded",
      String.raw`(?i)overloaded|at capacity|flex processing is temporarily unavailable|\b503\b`,
    ],
    ["stalled_stream", "(?i)stream (?:stalled|timed out)"],
    [
      "connection",
      "(?i)ECONN(?:RESET|REFUSED|ABORTED)|APIConnectionError|socket (?:connection )?(?:was |is )?closed|socket hang up" +
        "|connection (?:error|closed|reset|refused)|closed the connection|stream disconnected" +
        "|TLS certificate verification failed",
    ],
    ["bad_request", String.raw`^400\b|BadRequestError|invalid_request_error`],
  ],
} as const;

function failureNoteSql(text: string) {
  const p = capturePatterns;
  const stop = `extract(${text}, '^stopReason: ([^\\n]*)')`;
  const detail = `replaceRegexpOne(trimBoth(replaceRegexpOne(${text}, '^[^\\n]*\\n?', '')), ${quote(p.retryPrefix)}, '')`;
  const classes = p.classes
    .map(([name, rule]) => `match(${detail}, ${quote(rule)}), 'failed ${name}', `)
    .join("");
  const noFailure = [
    `${stop} IN ('', 'aborted')`,
    `startsWith(${stop}, 'refusal')`,
    `match(${detail}, ${quote(p.notFailed)})`,
    `match(${detail}, ${quote(p.safetyBlock)})`,
    `(${stop} = 'stop_sequence' AND match(${detail}, ${quote(p.stopNotice)}))`,
  ].join(" OR ");
  return `multiIf(${noFailure}, '', ${detail} = '', 'failed unknown', ${classes}'failed other')`;
}

storeTest(
  "the port of failure_note_sql gives the capture's own answer on the same texts",
  async () => {
    const exit = "Previous OMP process exited before completing the turn.";
    const texts = [
      "",
      "stopReason: ",
      "stopReason: error",
      "stopReason: aborted\nRequest was aborted",
      `stopReason: aborted\n${exit}`,
      `stopReason: refusal\n${exit}`,
      exit,
      `stopReason: error\n${exit}`,
      "stopReason: error\n429 Rate limit reached for gpt-6.2-sol in organization org-x",
      "stopReason: error\ninsufficient_quota: You have no credits remaining.",
      "stopReason: error\nRetry budget exhausted after 3 retries: 503 Service Unavailable",
      "stopReason: error\nlitellm.APIConnectionError: Connection error.",
      "stopReason: refusal\nThe model refused",
      "stopReason: error\nThe route is cooling; no request goes to x",
      "stopReason: error\n\nThe apiKey command `pass x` produced no key",
      "stopReason: error\nProvider finish_reason: content_filter\n",
      "stopReason: error\nProvider finish_reason: content_filter",
      "stopReason: error\n Provider finish_reason: content_filter ",
      "stopReason: error\n\t400 Bad Request",
      "stopReason: error\n400 Bad Request",
      "stopReason: error\n\nThinking loop detected",
      "stopReason: error\n  Thinking loop detected  ",
      "stopReason: error\nrate\nlimit reached",
      "stopReason: error\nThe apiKey command op\nread produced no key",
      "stopReason: stop_sequence\nClaude stopped here because the\nmodel now requires usage credits",
      `stopReason: error\n${"x".repeat(400)} refusal`,
      "stopReason: refusal_policy\nThe model declined to answer",
      `stopReason: refusal_policy\n${exit}`,
      "stopReason: error\nClaude stopped here because claude-opus-4-5 now requires usage credits.",
    ];
    const rows = await runOn(
      `SELECT t, ${failureNoteSql("t")} AS note FROM (SELECT arrayJoin([${texts.map(quote).join(", ")}]) AS t)`,
      {}
    );
    expect(rows.length).toBe(texts.length);
    const excepted = ["process_exit", "abort", "no_stop_reason", "refusal", "no_request"];
    const differ = rows.flatMap(({ t, note }) => {
      const kind = errorKind(String(t));
      const port = excepted.includes(kind) ? "" : `failed ${kind}`;
      return port === note ? [] : [{ text: t, capture: note, port }];
    });
    expect(differ).toEqual([]);
  },
  30_000
);

storeTest(
  "the pull-request read: the view's queue stays and close of each named pull request, with no lower time bound",
  async () => {
    const repo = "acme/exp_a";
    const span = (r: string, pr: number, state: string, from: number, to: number) =>
      `(${quote(r)}, ${pr}, ${quote(state)}, ${ts(from)}, ${ts(to)})`;
    const w = window.from;
    const never = Date.UTC(2200, 0, 1);
    const stored = inline(
      "repo String, pr UInt64, state String, stored_from DateTime64(3, 'UTC'), stored_to DateTime64(3, 'UTC')",
      [
        span(repo, 62, "approved", w - 3 * D, w - 2 * D),
        span(repo, 62, "queue", w - 2 * D, w + H / 2),
        span(repo, 62, "queue", w + H / 2, w + H),
        span(repo, 62, "approved", w + H, w + 2 * H),
        span(repo, 63, "queue", w - 3 * D, w - 2 * D),
        span(repo, 63, "idle", w - 2 * D, never),
        span(repo, 64, "approved", w - 6 * D, w - 5 * D),
        span(repo, 68, "approved", w - D, w + 4 * H),
        span(repo, 68, "queue", w + 4 * H, never),
        span(repo, 65, "queue", w, never),
        span("acme/expAa", 62, "queue", w + 3 * H, w + 4 * H),
      ]
    );
    const view = (skew: number) => (args: Readonly<Record<string, string>>) => {
      const hi = `least(${args.until}, now64(3, 'UTC') + toIntervalMillisecond(${skew}))`;
      return `(SELECT repo, pr, state, greatest(stored_from, ${args.since}) AS started_at,
    least(stored_to, ${hi}) AS ended_at
  FROM ${stored}
  WHERE repo LIKE ${args.repos} AND greatest(stored_from, ${args.since}) < least(stored_to, ${hi}))`;
    };
    const named = [62, 63, 64, 66, 68];
    const rows = await runOn(timeSplitSql.pullRequestSpans(repo, named, window), {
      "events.pull_request_state_spans": view(0),
    });
    expect(rows.sort((a, b) => Number(a.pr) - Number(b.pr))).toEqual([
      {
        pr: 62,
        queue: [
          [w - 2 * D, w + H / 2],
          [w + H / 2, w + H],
        ],
        last_end: w + 2 * H,
        open: 0,
      },
      { pr: 63, queue: [], last_end: window.to, open: 1 },
      { pr: 64, queue: [], last_end: w - 5 * D, open: 0 },
      { pr: 68, queue: [[w + 4 * H, window.to]], last_end: window.to, open: 1 },
    ]);
    const expected = new Map([
      [62, { queue: [{ from: w - 2 * D, to: w + H }], ci: [], closed: [w + 2 * H] }],
      [63, { queue: [], ci: [], closed: [] }],
      [64, { queue: [], ci: [], closed: [w - 5 * D] }],
      [68, { queue: [{ from: w + 4 * H, to: MAX }], ci: [], closed: [] }],
    ]);
    expect(pullRequestFacts(rows as PullRequestSpanRow[], [])).toEqual(expected);
    const live = { from: window.from, to: Date.now() + D };
    for (const skew of [-500, 500]) {
      const liveRows = await runOn(timeSplitSql.pullRequestSpans(repo, named, live), {
        "events.pull_request_state_spans": view(skew),
      });
      expect(pullRequestFacts(liveRows as PullRequestSpanRow[], [])).toEqual(expected);
    }
  },
  30_000
);

storeTest(
  "the CI read: the pipeline view's attempts of the named pull requests and their bounds, from 35 days before the window to its end",
  async () => {
    const repo = "acme/exp-a";
    const run = (
      r: string,
      id: number,
      attempt: number,
      kind: string,
      pr: number,
      from: number,
      to: number | null
    ) =>
      `(${quote(r)}, ${id}, ${attempt}, ${quote(kind)}, ${pr}, ${ts(from)}, ${to === null ? "NULL" : ts(to)})`;
    const w = window.from;
    const stored = inline(
      "repository String, run_id UInt64, run_attempt UInt32, kind String, pull_request UInt64, " +
        "attempt_at DateTime64(3, 'UTC'), completed_at Nullable(DateTime64(3, 'UTC'))",
      [
        run(repo, 1, 1, "pull_request", 62, w - 25 * H, w - 24 * H),
        run(repo, 1, 2, "pull_request", 62, w - 23 * H, w + H),
        run(repo, 8, 1, "pull_request", 62, w - 25 * H, w + H),
        run(repo, 9, 1, "pull_request", 63, w - 2 * D, null),
        run(repo, 10, 1, "pull_request", 63, w - 36 * D, null),
        run(repo, 12, 1, "pull_request", 63, w - 34 * D - 12 * H, null),
        run(repo, 11, 1, "pull_request", 64, w + H, null),
        run(repo, 2, 1, "pull_request", 63, w + 2 * H, null),
        run(repo, 3, 1, "push", 0, w + H, w + 2 * H),
        run(repo, 4, 1, "merge_group", 62, w + H, w + 2 * H),
        run(repo, 5, 1, "pull_request", 0, w + H, w + 2 * H),
        run("acme/other", 6, 1, "pull_request", 62, w + H, w + 2 * H),
        run(repo, 7, 1, "pull_request", 62, window.to, null),
      ]
    );
    const view = (args: Readonly<Record<string, string>>) =>
      `(SELECT * FROM ${stored} WHERE repository = lower(${args.repository})
    AND attempt_at >= ${args.since} AND attempt_at < ${args.until})`;
    const rows = await runOn(timeSplitSql.ciRuns(repo, [62, 63], window), {
      "events.repository_ci_runs_public": view,
    });
    expect(rows.sort(by("run_id", "run_attempt"))).toEqual([
      { run_id: 1, run_attempt: 1, pull_request: 62, from_ms: w - 25 * H, to_ms: w - 24 * H },
      { run_id: 1, run_attempt: 2, pull_request: 62, from_ms: w - 23 * H, to_ms: w + H },
      { run_id: 12, run_attempt: 1, pull_request: 63, from_ms: w - 34 * D - 12 * H, to_ms: null },
      { run_id: 2, run_attempt: 1, pull_request: 63, from_ms: w + 2 * H, to_ms: null },
      { run_id: 8, run_attempt: 1, pull_request: 62, from_ms: w - 25 * H, to_ms: w + H },
      { run_id: 9, run_attempt: 1, pull_request: 63, from_ms: w - 2 * D, to_ms: null },
    ]);
  },
  30_000
);

test("pull-request facts: queue stays in order, a close for one that is not open, CI attempts; none for a pull request the span view does not hold", () => {
  const facts = pullRequestFacts(
    [
      {
        pr: 62,
        queue: [
          [300, 450],
          [100, 200],
        ],
        last_end: 450,
        open: 0,
      },
      { pr: 63, queue: [[500, 1000]], last_end: 1000, open: 1 },
    ],
    [
      { run_id: 1, run_attempt: 1, pull_request: 62, from_ms: 50, to_ms: 90 },
      { run_id: 1, run_attempt: 2, pull_request: 62, from_ms: 120, to_ms: 180 },
      { run_id: 2, run_attempt: 1, pull_request: 63, from_ms: 400, to_ms: null },
      { run_id: 3, run_attempt: 1, pull_request: 70, from_ms: 10, to_ms: 30 },
    ]
  );
  expect(facts.get(62)).toEqual({
    queue: [
      { from: 100, to: 200 },
      { from: 300, to: 450 },
    ],
    ci: [
      { from: 50, to: 90 },
      { from: 120, to: 180 },
    ],
    closed: [450],
  });
  expect(facts.get(63)).toEqual({
    queue: [{ from: 500, to: MAX }],
    ci: [{ from: 400, to: MAX }],
    closed: [],
  });
  expect([...facts.keys()].sort()).toEqual([62, 63]);
  const w = window.from;
  const split = splitSession(
    {
      kind: "other",
      repository: "acme/exp-a",
      span: { from: w, to: w + 100_000 },
      set: {
        classifier: prior,
        classified: { from: w, to: w + 100_000 },
        intervals: [
          {
            state: "message_wait",
            from: w,
            to: w + 100_000,
            waitKind: "envoy",
            targets: [
              {
                kind: "envoy",
                target: "github.acme.exp-a.pr.70.>",
                callId: "",
              },
            ],
          },
        ],
        facts: null,
      },
      messages: [],
      lastMessage: null,
      callClasses: new Map(),
      jobs: [],
      envoyCalls: [],
      cutCalls: [],
      declaredWaits: [],
      pullRequests: pullRequestFacts(
        [],
        [{ run_id: 3, run_attempt: 1, pull_request: 70, from_ms: w - 50_000, to_ms: w + 30_000 }]
      ),
      legion: null,
      lostIntervals: [],
      asks: [],
      toolCalls: [],
    },
    window
  );
  for (const m of ["ci_wait", "merge_queue_wait", "agent_wait"] as const) {
    expect([m, split.values[m]]).toEqual([m, null]);
    expect(split.unknownMembers.find((u) => u.member === m)?.reason).toContain("pull request 70");
  }
});

test("a session's asks run from opening to close; an open ask has no end; an ask with no close row is unread", () => {
  const opened = Date.UTC(2026, 11, 24, 0, 52, 21, 852);
  const resolved = Date.UTC(2026, 11, 24, 3, 45, 10, 131);
  const asks = askSpans(
    [
      { session_id: "a", ask_id: "a1b2c3d4", issue_key: "EXA-1001", at_ms: opened },
      { session_id: "b", ask_id: "open-1", issue_key: "EXA-1", at_ms: 5 },
      { session_id: "c", ask_id: "lost-1", issue_key: "EXA-2", at_ms: 7 },
    ],
    [
      { ask_id: "a1b2c3d4", from_ms: opened, to_ms: resolved },
      { ask_id: "open-1", from_ms: 5, to_ms: null },
    ]
  );
  expect(asks.get("a")).toEqual([{ from: opened, to: resolved }]);
  expect(asks.get("b")).toEqual([{ from: 5, to: MAX }]);
  expect(asks.get("c")).toEqual({ missing: expect.stringContaining("lost-1") });
  expect(asks.get("d")).toBeUndefined();
});

test("an interval row maps to the module's intervals, with no classified span when nothing counted", () => {
  const row = {
    host: "legion-exa",
    session_id: "s",
    set_version: 3,
    classifier_version: prior,
    classified_from: null,
    classified_to: null,
    in_window: [
      [
        "message_wait",
        10,
        20,
        "multiple",
        [
          ["build", "bg_1", "c1"],
          ["subagent", "Arch", "c2"],
        ],
      ],
    ] as [string, number, number, string, [string, string, string][]][],
  };
  expect(intervalsFromRow(row)).toEqual({
    classifier: "r6-2026-12-22.2",
    classified: undefined,
    facts: null,
    intervals: [
      {
        state: "message_wait",
        from: 10,
        to: 20,
        waitKind: "multiple",
        targets: [
          { kind: "build", target: "bg_1", callId: "c1" },
          { kind: "subagent", target: "Arch", callId: "c2" },
        ],
      },
    ],
  });
});

const call = (tool: string, command: string, isError = false, at = 1000, cut = false) => ({
  call_id: "c",
  newest: [tool, at, isError, command, cut] as [string, number, boolean, string, boolean],
});
const cell = (code: string) => JSON.stringify({ language: "py", code });
const jsCell = (code: string) => JSON.stringify({ language: "js", code });

test("an eval cell's call written inside a string literal or a comment is no call", () => {
  const topic = "dispatch.issue.EXA.EXA-1.>";
  for (const text of [
    cell(`print("await tool.envoy_subscribe({'topics': ['${topic}']})")`),
    cell(`# await tool.envoy_subscribe({'topics': ['${topic}']})\nprint(1)`),
    cell(`"""\nawait tool.envoy_subscribe({'topics': ['${topic}']})\n"""\nprint(1)`),
    cell(`x = '''envoy_unsubscribe()'''`),
    cell(`s = """\\""" envoy_unsubscribe()"""`),
    cell(`s = '''\\''' envoy_unsubscribe()'''`),
    cell(`s = '''a \\''' await tool.envoy_subscribe({'topics': ['${topic}']}) '''\nprint(s)`),
    cell(`""" envoy_unsubscribe() """`),
    jsCell(`// await tool.envoy_subscribe({ topics: ['${topic}'] })\nconsole.log(1);`),
    jsCell(`/* await tool.envoy_unsubscribe({}) */ console.log(1);`),
    jsCell(`console.log(\`envoy_subscribe({ topics: ['${topic}'] })\`);`),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([text, null]);
  expect(
    callFromRow(
      call("eval", cell(`# envoy_unsubscribe({})\nawait tool.envoy_subscribe({'topics': ['a.#']})`))
    )
  ).toEqual({ envoy: { at: 1000, op: "subscribe", topics: ["a.#"] } });
  expect(
    callFromRow(
      call(
        "eval",
        jsCell(`await tool.envoy_subscribe({ topics: ["a.b"] }); // envoy_unsubscribe()`)
      )
    )
  ).toEqual({ envoy: { at: 1000, op: "subscribe", topics: ["a.b"] } });
  expect(callFromRow(call("eval", cell("envoy_unsubscribe({})")))).toEqual({
    envoy: { at: 1000, op: "unsubscribe", topics: null },
  });
});

test("an eval comment ends at LF, a cell that holds CR, U+2028 or U+2029 is unparsed, and a line end between an Envoy call name and its parenthesis is unparsed", () => {
  const subscribe = { envoy: { at: 1000, op: "subscribe" as const, topics: ["a.b"] } };
  const js = "await tool.envoy_subscribe({ topics: ['a.b'] });";
  const py = "await tool.envoy_subscribe({'topics': ['a.b']})";
  expect(callFromRow(call("eval", jsCell(`const a = 1; // note\n${js}`)))).toEqual(subscribe);
  expect(callFromRow(call("eval", jsCell(`const a = 1; // ${js}\nconsole.log(a);`)))).toBeNull();
  expect(callFromRow(call("eval", cell(`a = 1  # note\n${py}`)))).toEqual(subscribe);
  expect(callFromRow(call("eval", cell(`a = 1  # ${py}\nprint(a)`)))).toBeNull();
  const ends = { CRLF: "\r\n", CR: "\r", LS: "\u2028", PS: "\u2029" };
  for (const [name, end] of Object.entries(ends))
    for (const text of [
      jsCell(`const a = 1; // note${end}${js}`),
      jsCell(`const a = 1; // ${js}${end}console.log(a);`),
      cell(`a = 1  # note${end}${py}`),
      cell(`a = 1  # ${py}${end}print(a)`),
    ])
      expect([name, text, callFromRow(call("eval", text))]).toEqual([
        name,
        text,
        { unparsed: expect.any(String) },
      ]);
  for (const text of [
    cell("await tool.envoy_subscribe\n({'topics': ['a.b']})"),
    cell("await tool.envoy_subscribe\r({'topics': ['a.b']})"),
    jsCell("await tool.envoy_subscribe\n({ topics: ['a.b'] });"),
    jsCell("await tool.envoy_unsubscribe\u2028({});"),
    jsCell("await tool.write\n({ path: 'xd://envoy_subscribe', content: { topics: ['a.b'] } });"),
    cell("await tool.write\r({'path': 'xd://envoy_unsubscribe', 'content': {}})"),
    jsCell("const s = 'a\rb'; await tool.envoy_subscribe({ topics: ['a.b'] });"),
    cell("s = 'a\rb'; await tool.envoy_subscribe({'topics': ['a.b']})"),
    jsCell("const r = (0, /a\u2029b/); await tool.envoy_subscribe({ topics: ['a.b'] });"),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([
      text,
      { unparsed: expect.any(String) },
    ]);
  for (const text of [
    cell("await tool.envoy_subscribe \t({'topics': ['a.b']})"),
    jsCell("await tool.envoy_subscribe\t ({ topics: ['a.b'] });"),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([text, subscribe]);
});

test("a write with a line end before its ( in an eval cell that names a subscription address is unparsed, also where its path is not literal; a write with a line end before its ( in a cell that names none is no call", () => {
  for (const text of [
    jsCell(
      "const to = 'xd://envoy_subscribe';\nawait tool.write\n({ path: to, content: { topics: ['a.b'] } });"
    ),
    cell("to = 'xd://envoy_unsubscribe'\nawait tool.write\n({'path': to, 'content': {}})"),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([
      text,
      { unparsed: expect.any(String) },
    ]);
  for (const text of [
    jsCell("await tool.write\n({ path: 'notes.md', content: 'x' });"),
    cell("await tool.write\n({'path': 'notes.md', 'content': 'x'})"),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([text, null]);
});

test("an eval cell that names an Envoy call is read only when it holds printable ASCII, LF and tab alone, no JavaScript <!--, --> or leading #!, no Python line that starts with % or !, and no JavaScript backslash in code; any other such cell is unparsed", () => {
  const subscribe = { envoy: { at: 1000, op: "subscribe" as const, topics: ["a.b"] } };
  const js = "await tool.envoy_subscribe({ topics: ['a.b'] });";
  const py = "await tool.envoy_subscribe({'topics': ['a.b']})";
  const refused = {
    htmlOpen: [jsCell(`const a = 1; <!-- ${js}`), jsCell("<!-- await tool.envoy_unsubscribe({});")],
    htmlClose: [
      jsCell(`const a = 1;\n--> ${js}`),
      jsCell(`const a = 1;\n  --> ${js}`),
      jsCell(`const a = 1;\n/* c */ --> ${js}`),
    ],
    hashbang: [jsCell(`#! ${js}\nconsole.log(1);`)],
    nonAscii: [
      cell("await éenvoy_subscribe({'topics': ['a.b']})"),
      jsCell("await éenvoy_subscribe({ topics: ['a.b'] });"),
      jsCell("await x\u200cenvoy_unsubscribe({});"),
      jsCell("await x\u200denvoy_subscribe({ topics: ['a.b'] });"),
      jsCell(`const s = 'a\u2028b'; ${js}`),
      jsCell(`const s = 'a\\\u2028b'; ${js}`),
      cell(`s = 'a\u2028b'\n${py}`),
      cell(`a = 1  # done!\u2028${py}`),
      cell(`x = 1 != 2\n# c\f${py}`),
      cell(`a = 1  # 5%\v${py}`),
    ],
    carriageReturn: [
      cell(`s = 'abc\\\r\ndef'\n${py}`),
      jsCell(`const s = 'abc\\\r\ndef'; ${js}`),
      cell(`s = 'a\\\rb'\n${py}`),
      jsCell(`const s = 'a\\\rb'; ${js}`),
    ],
    magicLine: [cell(`!echo ${py}`), cell(`%%bash\necho ${py}`), cell(`x = 1\n  %time ${py}`)],
    backslashInCode: [
      jsCell("await x\\u{62}envoy_subscribe({ topics: ['a.b'] });"),
      jsCell("await x\\u0062envoy_subscribe({ topics: ['a.b'] });"),
      jsCell(`await tool.\\u0065nvoy_unsubscribe({}); ${js}`),
    ],
  };
  for (const [gate, texts] of Object.entries(refused))
    for (const text of texts)
      expect([gate, text, callFromRow(call("eval", text))]).toEqual([
        gate,
        text,
        { unparsed: expect.any(String) },
      ]);
  for (const text of [
    jsCell(js),
    cell(py),
    jsCell(`const s = 'a\\nb\\u00e9'; const r = /a\\.b/; // a\\b\n\t${js}`),
    cell(`s = 'a\\nb'\nx = 1 != 2 and 5 % 2\nif x:\n\t${py}`),
    jsCell(`let x = 2, y = 0; x-- > y; ${js}`),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([text, subscribe]);
  for (const text of [jsCell(`// ${js}`), cell(`# ${py}`), cell(`x = 1 != 2  # ${py}`)])
    expect([text, callFromRow(call("eval", text))]).toEqual([text, null]);
  expect(callFromRow(call("eval", jsCell("const s = 'é'; console.log(s);")))).toBeNull();
});

test("the eval scanner's edges: a longer name, a string or comment that does not close, a brace after a backslash, text after an interpolation, a postfix slash are unparsed; a closed comment, a regex class or escape, a parenthesis in a topic keep the call", () => {
  const subscribe = { envoy: { at: 1000, op: "subscribe" as const, topics: ["a.b"] } };
  const js = "await tool.envoy_subscribe({ topics: ['a.b'] });";
  const py = "await tool.envoy_subscribe({'topics': ['a.b']})";
  for (const text of [
    cell(`await my_envoy_subscribe({'topics': ['a.b']})`),
    cell("do_envoy_subscribe(5)"),
    cell(`s = """abc\n${py}`),
    jsCell(`const s = \`abc\n${js}`),
    jsCell(`/* abc\n${js}`),
    cell(`print(f"\\{${py}}")`),
    cell(`print(f"{v} envoy_unsubscribe()")`),
    jsCell(`let n = 1; n++ / 2; const p = "/"; ${js} const q = "x";`),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([
      text,
      { unparsed: expect.any(String) },
    ]);
  for (const text of [
    jsCell(`/* abc */\n${js}`),
    jsCell(`const r = /[/]/; ${js}`),
    jsCell(`const r = /\\//; ${js}`),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([text, subscribe]);
  expect(
    callFromRow(call("eval", cell("await tool.envoy_subscribe({'topics': ['a.)b']})")))
  ).toEqual({
    envoy: { at: 1000, op: "subscribe", topics: ["a.)b"] },
  });
});

test("a backslash before LF does not carry a JavaScript regex to the next line, so a call after it is unparsed; an escaped slash keeps the call", () => {
  const js = "await tool.envoy_subscribe({ topics: ['a.b'] });";
  for (const text of [jsCell(`const r = /a\\\nb/; ${js}`), jsCell(`const r = /[a\\\n]b/; ${js}`)])
    expect([text, callFromRow(call("eval", text))]).toEqual([
      text,
      { unparsed: expect.any(String) },
    ]);
  expect(callFromRow(call("eval", jsCell(`const r = /a\\/b/; ${js}`)))).toEqual({
    envoy: { at: 1000, op: "subscribe", topics: ["a.b"] },
  });
});

test("a cut write whose path is not a string keeps the cut, or is unparsed where its kept text names a subscription address; an escaped quote in its content does not end the content", () => {
  const lastBraceCut = (content: string, path: unknown) => {
    const fill = 4001 - JSON.stringify({ content, path }).length;
    const whole = JSON.stringify({ content: content + "x".repeat(fill), path });
    return call("write", whole.slice(0, 4000), false, 1000, true);
  };
  expect(callFromRow(lastBraceCut("", 5))).toEqual({ cut: { at: 1000, tool: "write" } });
  expect(callFromRow(lastBraceCut("xd://envoy_subscribe ", 5))).toEqual({
    unparsed: expect.any(String),
  });
  expect(callFromRow(lastBraceCut('a"[', "notes.md"))).toBeNull();
  const noCodeKey = JSON.stringify({ language: "py", note: `envoy_subscribe ${"x".repeat(4000)}` });
  expect(callFromRow(call("eval", noCodeKey.slice(0, 4000), false, 1000, true))).toEqual({
    cut: { at: 1000, tool: "eval" },
  });
});

test("a cut write whose whole path comes first or in the middle is read by that path; a failed JavaScript cell is read as a failed Python cell", () => {
  const cutWrite = (args: Record<string, unknown>) =>
    call(
      "write",
      JSON.stringify({ ...args, content: "x".repeat(4000) }).slice(0, 4000),
      false,
      1000,
      true
    );
  for (const path of ["xd://envoy_subscribe", "xd://envoy_unsubscribe"]) {
    expect([path, callFromRow(cutWrite({ path }))]).toEqual([
      path,
      { unparsed: expect.any(String) },
    ]);
    expect([path, callFromRow(cutWrite({ mode: 1, path }))]).toEqual([
      path,
      { unparsed: expect.any(String) },
    ]);
  }
  for (const path of ["xd://envoy_publish", "notes.md"]) {
    expect([path, callFromRow(cutWrite({ path }))]).toEqual([path, null]);
    expect([path, callFromRow(cutWrite({ mode: 1, path }))]).toEqual([path, null]);
  }
  const js = jsCell("await tool.envoy_subscribe({ topics: ['a.b'] }); throw new Error('x');");
  expect(callFromRow(call("eval", js, true))).toEqual({ unparsed: expect.any(String) });
  expect(callFromRow(call("eval", jsCell("throw new Error('x');"), true))).toBeNull();
  const cutJs = jsCell(`const a = 1;\n// ${"x".repeat(4000)}`).slice(0, 4000);
  expect(callFromRow(call("eval", cutJs, true, 1000, true))).toEqual({
    cut: { at: 1000, tool: "eval" },
  });
});

test("an eval call name in an f-string's braces, a template's code, or a regex is unparsed", () => {
  const topic = "dispatch.issue.EXA.EXA-1.>";
  for (const text of [
    cell(`print(f"{await tool.envoy_subscribe({'topics': ['${topic}']})}")`),
    cell(`print(rf'''x {await tool.envoy_unsubscribe({})}''')`),
    cell(`print(t"{await tool.envoy_subscribe({'topics': ['${topic}']})}")`),
    jsCell(`console.log(\`\${(await tool.envoy_subscribe({ topics: ['${topic}'] })).text}\`);`),
    jsCell(`const r = /envoy_subscribe({topics: ['${topic}']})/; console.log(r);`),
    jsCell(`if (ok) /envoy_unsubscribe()/.test(s);`),
    cell(`await tool.write({'path': 'xd://envoy_subscribe', 'content': {'topics': ['${topic}']}})`),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([
      text,
      { unparsed: expect.any(String) },
    ]);
  for (const text of [
    cell(`print(f"envoy_subscribe {x}")`),
    cell(`print(f"{{envoy_subscribe({x})}}")`),
    jsCell(`console.log(\`envoy_unsubscribe() \${x}\`);`),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([text, null]);
  for (const text of [
    jsCell(`const re = /'/g; await tool.envoy_subscribe({ topics: ["a.b"] });`),
    cell(`print(f"{n}"); await tool.envoy_subscribe({'topics': ['a.b']})`),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([
      text,
      { envoy: { at: 1000, op: "subscribe", topics: ["a.b"] } },
    ]);
});

test("an eval call name after a slash that may divide, in a string's interpolation to its end, or taken by no name( call is unparsed, never no call or a false call", () => {
  const sub = 'await tool.envoy_subscribe({topics: ["github.o.r.pr.1"]})';
  const cases = {
    slash: [
      jsCell(`const ratio = (a) / 2; const p = \`/tmp/x\`;\n${sub};`),
      jsCell(
        `const secs = (Date.now() - t0) / 1000; console.log(\`took \${secs}s in /work\`);\n${sub};`
      ),
      jsCell(`const pct = (n) / 2; const sep = "/"; ${sub};`),
      jsCell(`const half = (n) / 2; // later: ${sub}`),
      jsCell(`const v = Math.round(x * 100) / 100 + \`ms /api\`;\n${sub};`),
      jsCell(`const x = a / b; ${sub};`),
      jsCell(`debugger\n/'/g; ${sub};`),
    ],
    interpolation: [
      jsCell(`const value = \`\${"\\"}" + ${sub}}\`;`),
      cell(`print(f"{'\\'}' + str(await tool.envoy_subscribe({'topics':['x.>']}))}")`),
      jsCell(`\`\${ /* } */ ${sub} }\`;`),
    ],
    notCalled: [
      jsCell("const s = tool.envoy_subscribe;\nawait s({topics: ['x.>']});"),
      cell("s = tool.envoy_subscribe\nawait s({'topics': ['x.>']})"),
      jsCell("await Promise.all([{topics: ['x.>']}].map(tool.envoy_subscribe));"),
      jsCell("await tool.envoy_subscribe?.({topics: ['x.>']});"),
      jsCell("await tool.envoy_subscribe.call(tool, {topics: ['x.>']});"),
      cell("fns = {'u': tool.envoy_unsubscribe}\nawait fns['u']({})"),
    ],
  };
  for (const [kind, texts] of Object.entries(cases))
    for (const text of texts)
      expect([kind, text, callFromRow(call("eval", text))]).toEqual([
        kind,
        text,
        { unparsed: expect.any(String) },
      ]);
  for (const text of [
    cell(`print(f"{name:'>10}")\nawait tool.envoy_subscribe({'topics': ['a.b']})`),
    cell(`x = f"{"a" + "b"}"\nawait tool.envoy_subscribe({'topics': ['a.b']})`),
    cell(`x = f"""{\n  1 # } "\n}"""\nawait tool.envoy_subscribe({'topics': ['a.b']})`),
    cell(`print(f"{f'{1}'}" + str(await tool.envoy_subscribe({'topics': ['a.b']})))`),
    cell(`print(f"{x:{w}}"); await tool.envoy_subscribe({'topics': ['a.b']})`),
    jsCell(`const t = \`a \${b} c\`; await tool.envoy_subscribe({topics: ['a.b']});`),
    jsCell(`const r = /'/g; await tool.envoy_subscribe({topics: ['a.b']});`),
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([
      text,
      { envoy: { at: 1000, op: "subscribe", topics: ["a.b"] } },
    ]);
  expect(callFromRow(call("eval", jsCell(`const half = n * 2; // later: ${sub}`)))).toBeNull();
  expect(
    callFromRow(call("eval", cell("print(await tool.read({'path': 'xd://envoy_subscribe'}))")))
  ).toBeNull();
});

test("a call cut at 4,000 characters: unparsed where its kept text names the call, read with the cut where it may hold one, no call for an envoy_publish write", () => {
  const stored = (text: string) => text.slice(0, 4000);
  const pad = "x".repeat(4000);
  const cutRow = (tool: string, whole: string) => call(tool, stored(whole), false, 1000, true);
  for (const [tool, whole] of [
    ["envoy_subscribe", JSON.stringify({ topics: [pad] })],
    [
      "legion",
      JSON.stringify({ op: "declare_wait", waiting_on: pad, wake_at: "2026-12-26T22:15Z" }),
    ],
    ["write", JSON.stringify({ path: "xd://envoy_subscribe", content: { topics: [pad] } })],
    ["eval", cell(`await tool.envoy_subscribe({'topics': ['a.b']})\n# ${pad}`)],
  ] as const) {
    expect(stored(whole)).toHaveLength(4000);
    const cut = callFromRow(cutRow(tool, whole));
    expect([tool, cut]).toEqual([tool, { unparsed: expect.any(String) }]);
    expect([tool, cut]).not.toEqual([tool, callFromRow(call(tool, stored(whole)))]);
  }
  for (const path of ["xd://envoy_publish", "notes.md"])
    expect(
      callFromRow(cutRow("write", JSON.stringify({ path, content: `xd://envoy_subscribe ${pad}` })))
    ).toBeNull();
  expect(callFromRow(cutRow("eval", cell(`x = 1\n# ${pad}`)))).toEqual({
    cut: { at: 1000, tool: "eval" },
  });
  expect(
    callFromRow(cutRow("write", JSON.stringify({ content: pad, path: "xd://envoy_subscribe" })))
  ).toEqual({ cut: { at: 1000, tool: "write" } });
  const head = cell("await tool.envoy_subscribe({'topics': ['a.b']})\n# ");
  const whole = cell(
    `await tool.envoy_subscribe({'topics': ['a.b']})\n# ${"y".repeat(4000 - head.length)}`
  );
  expect(whole).toHaveLength(4000);
  expect(callFromRow(call("eval", whole, false, 1000, true))).toEqual({
    envoy: { at: 1000, op: "subscribe", topics: ["a.b"] },
  });
  expect(
    callFromRow(call("write", '{"path": "xd://envoy_subscribe", "content": {"topics": ['))
  ).toEqual({ unparsed: expect.any(String) });
  expect(callFromRow(call("write", '{"path": "xd://envoy_publish", "content": {'))).toBeNull();
});

test("a cut write whose partial JSON gives its whole path, after its content, is read by that path: a subscription address is unparsed, another path is no call; a path the cut takes leaves the cut", () => {
  const lastBraceCut = (args: Record<string, unknown>, path: string) => {
    const fill = 4001 - JSON.stringify({ ...args, path }).length;
    const whole = JSON.stringify({ ...args, content: "x".repeat(fill), path });
    expect([path, whole.length]).toEqual([path, 4001]);
    return call("write", whole.slice(0, 4000), false, 1000, true);
  };
  expect(callFromRow(lastBraceCut({ content: "" }, "notes.md"))).toBeNull();
  expect(callFromRow(lastBraceCut({ content: "" }, "xd://envoy_publish"))).toBeNull();
  expect(callFromRow(lastBraceCut({ content: "" }, "xd://envoy_subscribe"))).toEqual({
    unparsed: expect.any(String),
  });
  const quoted = { note: '{"path":"notes.md"}', meta: { path: "notes.md" }, content: "" };
  expect(callFromRow(lastBraceCut(quoted, "xd://envoy_unsubscribe"))).toEqual({
    unparsed: expect.any(String),
  });
  const pathCut = JSON.stringify({ ...quoted, content: "x".repeat(4000), path: "notes.md" });
  expect(callFromRow(call("write", pathCut.slice(0, 4000), false, 1000, true))).toEqual({
    cut: { at: 1000, tool: "write" },
  });
});

test("a cut write whose kept text names a subscription address but gives no whole path is unparsed; one that names none keeps the cut", () => {
  const cutWrite = (content: string) =>
    call("write", JSON.stringify({ content, path: "notes.md" }).slice(0, 4000), false, 1000, true);
  for (const address of ["xd://envoy_subscribe", "xd://envoy_unsubscribe"])
    expect([address, callFromRow(cutWrite(`${address} ${"x".repeat(4000)}`))]).toEqual([
      address,
      { unparsed: expect.any(String) },
    ]);
  expect(callFromRow(cutWrite(`xd://envoy_publish ${"x".repeat(4000)}`))).toEqual({
    cut: { at: 1000, tool: "write" },
  });
});

test("a real cut eval cell: its code comes from the partial JSON; a call name in it is unparsed, none is read with the cut; a row under the cut whose JSON does not parse is unparsed", () => {
  const pad = "x = 1\n".repeat(800);
  const stored = (text: string, cut = true) => call("eval", text.slice(0, 4000), false, 1000, cut);
  for (const whole of [
    cell(`await tool.envoy_subscribe({"topics": ["dispatch.issue.EXA.EXA-1.>"]})\n${pad}`),
    jsCell(`await tool.envoy_subscribe({topics: ["dispatch.issue.EXA.EXA-1.>"]});\n${pad}`),
    cell(`await tool.envoy_unsubscribe({"topics": ["github.o.r.pr.7.>"]})\n${pad}`),
  ]) {
    expect(whole.length).toBeGreaterThan(4000);
    expect([whole.slice(0, 60), callFromRow(stored(whole))]).toEqual([
      whole.slice(0, 60),
      { unparsed: expect.any(String) },
    ]);
    expect(callFromRow(stored(whole))).not.toEqual(callFromRow(stored(whole, false)));
  }
  const noted = { cut: { at: 1000, tool: "eval" as const } };
  expect(callFromRow(stored(cell(`print("start")\n${pad}`)))).toEqual(noted);
  const titled = JSON.stringify({ title: "envoy_subscribe check", language: "py", code: pad });
  expect(callFromRow(stored(titled))).toEqual(noted);
  const after = JSON.stringify({ language: "py", code: "x = 1", title: `envoy_subscribe ${pad}` });
  expect(callFromRow(stored(after))).toEqual(noted);
  const escaped = cell(`s = "a\\tb"\nawait tool.envoy_subscribe({'topics': ['a.b']})\n`);
  const split = `${escaped.slice(0, escaped.length - 2)}${"\\n".repeat(2000)}`;
  expect(split.slice(0, 4000).endsWith("\\")).toBe(true);
  expect(callFromRow(stored(split))).toEqual({ unparsed: expect.any(String) });
  expect(callFromRow(stored(split))).not.toEqual(callFromRow(stored(split, false)));
  for (const text of [
    "await tool.envoy_subscribe({'topics': ['a.b']})",
    '{"language": "py", "code": "await tool.envoy_subscribe({\'topics\': [\'a.b\']})"',
  ])
    expect([text, callFromRow(call("eval", text))]).toEqual([
      text,
      { unparsed: expect.any(String) },
    ]);
});

test("a session's calls: an unparsed call makes its input unread for the session, naming the call", () => {
  const row = (id: string, tool: string, command: string, at: number, isError = false) => ({
    call_id: id,
    newest: [tool, at, isError, command, false] as [string, number, boolean, string, boolean],
  });
  const subscribe = row("c1", "envoy_subscribe", JSON.stringify({ topics: ["a.b"] }), 10);
  const dynamic = row("c2", "eval", cell("await tool.envoy_subscribe({'topics': mine})"), 20);
  const wait = JSON.stringify({
    op: "declare_wait",
    waiting_on: "CI",
    wake_at: "2026-12-26T22:15:24Z",
  });
  const declared = row("c3", "legion", wait, 30);
  const badWake = row("c4", "legion", JSON.stringify({ op: "declare_wait", wake_at: "soon" }), 40);
  const failed = row("c5", "envoy_unsubscribe", "{}", 50, true);
  const blindEnvoy = sessionCalls([declared, dynamic, subscribe, failed]);
  expect(blindEnvoy.envoyCalls).toEqual({ missing: expect.stringContaining("c2") });
  expect(blindEnvoy.declaredWaits).toEqual([
    { at: 30, wakeAt: Date.UTC(2026, 11, 26, 22, 15, 24), text: "CI" },
  ]);
  const blindWaits = sessionCalls([subscribe, declared, badWake]);
  expect(blindWaits.envoyCalls).toEqual([{ at: 10, op: "subscribe", topics: ["a.b"] }]);
  expect(blindWaits.declaredWaits).toEqual({ missing: expect.stringContaining("c4") });
  expect(sessionCalls([subscribe, failed])).toEqual({
    envoyCalls: [{ at: 10, op: "subscribe", topics: ["a.b"] }],
    declaredWaits: [],
    cutCalls: [],
  });
  const cutCell = (id: string, at: number) => ({
    call_id: id,
    newest: ["eval", at, false, cell(`x = 1\n# ${"x".repeat(4000)}`).slice(0, 4000), true] as [
      string,
      number,
      boolean,
      string,
      boolean,
    ],
  });
  expect(sessionCalls([cutCell("c7", 15), subscribe, cutCell("c6", 5)])).toEqual({
    envoyCalls: [{ at: 10, op: "subscribe", topics: ["a.b"] }],
    declaredWaits: [],
    cutCalls: [
      { at: 5, tool: "eval" },
      { at: 15, tool: "eval" },
    ],
  });
});

test("a failed eval cell may have run its Envoy call: a failed cut cell reads as any cut cell, a failed whole cell that gives a call is unparsed; a failed direct call or write is no call", () => {
  const pad = "x = 1\n".repeat(800);
  const failedCut = (code: string) => call("eval", cell(code).slice(0, 4000), true, 1000, true);
  expect(callFromRow(failedCut(`print("start")\n${pad}`))).toEqual({
    cut: { at: 1000, tool: "eval" },
  });
  expect(callFromRow(failedCut(`await tool.envoy_subscribe({'topics': ['a.b']})\n${pad}`))).toEqual(
    { unparsed: expect.any(String) }
  );
  const subscribes = cell("await tool.envoy_subscribe({'topics': ['a.b']})\nraise ValueError()");
  expect(callFromRow(call("eval", subscribes))).toEqual({
    envoy: { at: 1000, op: "subscribe", topics: ["a.b"] },
  });
  expect(callFromRow(call("eval", subscribes, true))).toEqual({ unparsed: expect.any(String) });
  const dynamic = cell("await tool.envoy_subscribe({'topics': mine})");
  const passed = callFromRow(call("eval", dynamic));
  const raised = callFromRow(call("eval", dynamic, true));
  expect([passed, raised]).toEqual([
    { unparsed: expect.any(String) },
    { unparsed: expect.any(String) },
  ]);
  expect(raised).not.toEqual(passed);
  expect(callFromRow(call("eval", cell("print('envoy_subscribe')"), true))).toBeNull();
  for (const [tool, command] of [
    ["envoy_subscribe", JSON.stringify({ topics: ["a.b"] })],
    ["envoy_unsubscribe", "{}"],
    ["write", JSON.stringify({ path: "xd://envoy_unsubscribe", content: "{}" })],
    [
      "legion",
      JSON.stringify({ op: "declare_wait", waiting_on: "CI", wake_at: "2026-12-26T22:15:24Z" }),
    ],
  ] as const) {
    expect([tool, callFromRow(call(tool, command))]).not.toEqual([tool, null]);
    expect([tool, callFromRow(call(tool, command, true))]).toEqual([tool, null]);
  }
  const session = sessionCalls([
    { call_id: "c9", newest: ["eval", 5, true, cell(`x = 1\n${pad}`).slice(0, 4000), true] },
    { call_id: "c8", newest: ["eval", 7, true, subscribes, false] },
  ]);
  expect(session.cutCalls).toEqual([{ at: 5, tool: "eval" }]);
  expect(session.envoyCalls).toEqual({ missing: expect.stringContaining("c8") });
});

test("subscription calls: a write to xd://envoy_subscribe, a native call, an unsubscribe and a failed call", () => {
  const topic = "github.acme.exp-a.pr.62.>";
  const write = JSON.stringify({
    path: "xd://envoy_subscribe",
    content: JSON.stringify({ topics: [topic] }),
  });
  expect(callFromRow(call("write", write))).toEqual({
    envoy: { at: 1000, op: "subscribe", topics: [topic] },
  });
  expect(callFromRow(call("envoy_unsubscribe", JSON.stringify({ topics: [topic] })))).toEqual({
    envoy: { at: 1000, op: "unsubscribe", topics: [topic] },
  });
  expect(callFromRow(call("envoy_unsubscribe", "{}"))).toEqual({
    envoy: { at: 1000, op: "unsubscribe", topics: null },
  });
  expect(callFromRow(call("write", write, true))).toBeNull();
  expect(
    callFromRow(call("write", JSON.stringify({ path: "notes.md", content: "envoy_subscribe" })))
  ).toBeNull();
});

test("an omp eval cell subscribes only through literal topics", () => {
  const literalCell = cell(
    "print((await tool.envoy_subscribe({'topics':['dispatch.issue.EXA.EXA-1008.>']}))['text'])"
  );
  expect(callFromRow(call("eval", literalCell))).toEqual({
    envoy: { at: 1000, op: "subscribe", topics: ["dispatch.issue.EXA.EXA-1008.>"] },
  });
  const dynamicCell = cell("print((await tool.envoy_subscribe(dict(topics=coordTopics)))['text'])");
  expect(callFromRow(call("eval", dynamicCell))).toEqual({
    unparsed: expect.any(String),
  });
  const reading = cell("print(await tool.read({'path':'xd://envoy_subscribe'}))");
  expect(callFromRow(call("eval", reading))).toBeNull();
});

test("an eval cell's topics come only from the topics argument of its envoy_subscribe call", () => {
  const printedTopic = JSON.stringify({
    code: "print('github.acme.exp-a.pr.62.>')\nawait tool.envoy_subscribe({'topics': mine})",
  });
  expect(callFromRow(call("eval", printedTopic))).toEqual({
    unparsed: expect.any(String),
  });
  const assigned = cell(
    "t = 'github.acme.exp-a.pr.62.>'\nawait tool.envoy_subscribe({'topics': [t]})"
  );
  expect(callFromRow(call("eval", assigned))).toEqual({
    unparsed: expect.any(String),
  });
  const built = cell("await tool.envoy_subscribe({'topics': ['github.o.r.pr.' + str(n) + '.>']})");
  expect(callFromRow(call("eval", built))).toEqual({ unparsed: expect.any(String) });
  const printedBeside = cell(
    "print('github.acme.exp-a.pr.62.>')\n" +
      'await tool.envoy_subscribe({"topics": ["dispatch.issue.EXA.EXA-1008.>"]})'
  );
  expect(callFromRow(call("eval", printedBeside))).toEqual({
    envoy: { at: 1000, op: "subscribe", topics: ["dispatch.issue.EXA.EXA-1008.>"] },
  });
  const js = JSON.stringify({
    language: "js",
    code: "await tool.envoy_subscribe({ topics: ['github.o.r.pr.7.>', \"dispatch.issue.EXA.EXA-1.>\"] });",
  });
  expect(callFromRow(call("eval", js))).toEqual({
    envoy: {
      at: 1000,
      op: "subscribe",
      topics: ["github.o.r.pr.7.>", "dispatch.issue.EXA.EXA-1.>"],
    },
  });
});

test("every call kind drops the notifications. prefix; an unsubscribe whose arguments do not parse is unparsed", () => {
  const short = "github.acme.exp-a.pr.62.>";
  const long = `notifications.${short}`;
  const written = (path: string, content: unknown) => JSON.stringify({ path, content });
  const shortened = (op: "subscribe" | "unsubscribe") => ({
    envoy: { at: 1000, op, topics: [short] },
  });
  expect(callFromRow(call("envoy_subscribe", JSON.stringify({ topics: [long] })))).toEqual(
    shortened("subscribe")
  );
  expect(callFromRow(call("envoy_unsubscribe", JSON.stringify({ topics: [long] })))).toEqual(
    shortened("unsubscribe")
  );
  expect(
    callFromRow(
      call("write", written("xd://envoy_unsubscribe", JSON.stringify({ topics: [long] })))
    )
  ).toEqual(shortened("unsubscribe"));
  expect(
    callFromRow(call("eval", cell(`await tool.envoy_subscribe({'topics': ['${long}']})`)))
  ).toEqual(shortened("subscribe"));
  expect(
    callFromRow(call("eval", cell(`await tool.envoy_unsubscribe({'topics': ['${long}']})`)))
  ).toEqual(shortened("unsubscribe"));

  expect(callFromRow(call("envoy_unsubscribe", '{"topics": '))).toEqual({
    unparsed: expect.any(String),
  });
  expect(callFromRow(call("envoy_unsubscribe", JSON.stringify({ topics: short })))).toEqual({
    unparsed: expect.any(String),
  });
  expect(callFromRow(call("write", written("xd://envoy_unsubscribe", "topics: all")))).toEqual({
    unparsed: expect.any(String),
  });
  expect(
    callFromRow(call("eval", cell("await tool.envoy_unsubscribe({'topics': coordTopics})")))
  ).toEqual({ unparsed: expect.any(String) });
});

test("a declared wait is the accepted declare_wait call with its wake_at; a refused one gives nothing", () => {
  const command = JSON.stringify({
    op: "declare_wait",
    waiting_on: "Formatter PR #115 is enqueued, not merged.",
    wake_at: "2026-12-26T22:15:24Z",
  });
  expect(callFromRow(call("legion", command))).toEqual({
    declared: {
      at: 1000,
      wakeAt: Date.UTC(2026, 11, 26, 22, 15, 24),
      text: "Formatter PR #115 is enqueued, not merged.",
    },
  });
  expect(callFromRow(call("legion", command, true))).toBeNull();
  expect(
    callFromRow(call("legion", JSON.stringify({ op: "read_record", issue: "EXA-1" })))
  ).toBeNull();
});

test("a wake_at needs an RFC 3339 offset, as Legion's parse does; one without is unparsed, not local time", () => {
  const wait = (wakeAt: string) =>
    call("legion", JSON.stringify({ op: "declare_wait", waiting_on: "x", wake_at: wakeAt }));
  expect(callFromRow(wait("2026-12-26T22:15:24"))).toEqual({
    unparsed: expect.stringContaining("wake_at"),
  });
  expect(callFromRow(wait("December 26, 2026 22:15:24"))).toEqual({
    unparsed: expect.stringContaining("wake_at"),
  });
  expect(callFromRow(wait("2026-12-26T23:15:24+01:00"))).toEqual({
    declared: { at: 1000, wakeAt: Date.UTC(2026, 11, 26, 22, 15, 24), text: "x" },
  });
  expect(callFromRow(wait("2026-12-26T22:15:24.5Z"))).toEqual({
    declared: { at: 1000, wakeAt: Date.UTC(2026, 11, 26, 22, 15, 24, 500), text: "x" },
  });
});

test("admission snapshots give each waiting issue its spans", () => {
  const spans = admissionWaiting([
    { at_ms: 10, seq: 1, waiting: ["EXA-1"] },
    { at_ms: 20, seq: 2, waiting: ["EXA-1", "EXA-2"] },
    { at_ms: 30, seq: 3, waiting: [] },
    { at_ms: 40, seq: 4, waiting: ["EXA-2"] },
  ]);
  expect(spans.get("EXA-1")).toEqual([{ from: 10, to: 30 }]);
  expect(spans.get("EXA-2")).toEqual([
    { from: 20, to: 30 },
    { from: 40, to: MAX },
  ]);
});

test("state changes give every role's claims and the phases of each issue, in order", () => {
  const event = (changes: unknown[]) => JSON.stringify({ kind: "change", changes });
  const states = issueStates([
    {
      issue_key: "EXA-1005",
      at_ms: 20,
      seq: 2,
      event: event([{ field: "claim", role: "planner", old: "working", new: "idle" }]),
    },
    {
      issue_key: "EXA-1005",
      at_ms: 10,
      seq: 1,
      event: event([
        { field: "phase", old: "planning", new: "implementing" },
        { field: "slot", old: 1, new: null },
      ]),
    },
  ]);
  expect(states.get("EXA-1005")).toEqual({
    claims: [{ at: 20, role: "planner", claim: "idle" }],
    phases: [{ at: 10, phase: "implementing" }],
  });
});

test("a worker's issue and role come from its newest launch", () => {
  const lifecycle = workerLifecycle([
    { session: "s", event_kind: "end", at_ms: 30, issue_key: "EXA-1002", worker_role: "architect" },
    {
      session: "s",
      event_kind: "launch",
      at_ms: 10,
      issue_key: "EXA-1002",
      worker_role: "architect",
    },
    {
      session: "s",
      event_kind: "launch",
      at_ms: 40,
      issue_key: "EXA-1002",
      worker_role: "architect",
    },
  ]);
  expect(lifecycle).toEqual({
    issue: "EXA-1002",
    role: "architect",
    lifecycle: [
      { at: 10, kind: "launch" },
      { at: 30, kind: "end" },
      { at: 40, kind: "launch" },
    ],
  });
  expect(workerLifecycle([])).toBeUndefined();
});

const setRow = (
  session: string,
  version: number,
  classifier: string,
  state: string,
  facts?: [string, string, number, number, number][]
): IntervalRow => ({
  host: "legion-exa",
  session_id: session,
  set_version: version,
  classifier_version: classifier,
  classified_from: 0,
  classified_to: 10,
  in_window: [[state, 0, 10, "", []]],
  ...(facts === undefined ? {} : { set_facts: facts }),
});

test("a newer set replaces the older one whole, whatever the rows' order", () => {
  const older = setRow("s", 3, prior, "interrupted");
  const newer = setRow("s", 5, next, "model", [["model_across_inbound", "user", 0, 10, 1]]);
  const other = setRow("t", 1, prior, "model");
  for (const rows of [
    [older, newer, other],
    [newer, other, older],
  ]) {
    const sets = newestSets(rows);
    expect(sets.map((r) => [r.session_id, r.set_version]).sort()).toEqual([
      ["s", 5],
      ["t", 1],
    ]);
    const s = intervalsFromRow(sets.find((r) => r.session_id === "s") as IntervalRow);
    expect(s.classifier).toBe("r6-2026-12-28.1");
    expect(s.intervals.map((i) => i.state)).toEqual(["model"]);
    expect(s.facts).toEqual([
      { kind: "model_across_inbound", class: "user", from: 0, to: 10, matched: true },
    ]);
  }
});

test("facts go by the classifier: a prior set's default [] means nothing; a next set's [] means none", () => {
  expect(intervalsFromRow(setRow("s", 1, prior, "model", [])).facts).toBeNull();
  expect(intervalsFromRow(setRow("s", 1, next, "model", [])).facts).toEqual([]);
  const unread = intervalsFromRow(setRow("s", 1, next, "model")).facts;
  expect(unread).toEqual({ missing: expect.stringContaining("facts column") });
  expect(
    intervalsFromRow(setRow("s", 1, next, "model", [["model_request_failed", "quota", 2, 3, 0]]))
      .facts
  ).toEqual([{ kind: "model_request_failed", class: "quota", from: 2, to: 3, matched: false }]);
});
