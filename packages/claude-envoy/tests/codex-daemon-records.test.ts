import { Database } from "bun:sqlite"
import { describe, expect, test } from "bun:test"
import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  dumpedDaemonLine,
  RECORDS_LIMIT,
  sessionEndRecords,
  TRACE_READ_LIMIT,
} from "./codex-daemon-records"

interface LogRow {
  readonly id: number
  readonly ts: number
  readonly ts_nanos: number
  readonly level: string
  readonly target: string
  readonly feedback_log_body: string | null
  readonly module_path: string | null
  readonly file: string | null
  readonly line: number | null
  readonly thread_id: string | null
  readonly process_uuid: string | null
  readonly estimated_bytes: number
}

// The logs table as Codex 0.172.0 makes it in logs_2.sqlite.
const LOGS_TABLE = `CREATE TABLE logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ts INTEGER NOT NULL,
    ts_nanos INTEGER NOT NULL,
    level TEXT NOT NULL,
    target TEXT NOT NULL,
    feedback_log_body TEXT,
    module_path TEXT,
    file TEXT,
    line INTEGER,
    thread_id TEXT,
    process_uuid TEXT,
    estimated_bytes INTEGER NOT NULL DEFAULT 0
)`
const COLUMNS = [
  "id",
  "ts",
  "ts_nanos",
  "level",
  "target",
  "feedback_log_body",
  "module_path",
  "file",
  "line",
  "thread_id",
  "process_uuid",
  "estimated_bytes",
] as const
const PLACES = COLUMNS.map(() => "?").join(", ")
const INSERT = `INSERT INTO logs (${COLUMNS.join(", ")}) VALUES (${PLACES})`

function fixtureLines(name: string): string[] {
  const text = readFileSync(join(import.meta.dir, "fixtures", "codex", name), "utf8")
  return text.trimEnd().split("\n")
}

// Lines of the daemon.stderr.log of a real `resumed` run with the hook trace on: a thread start's
// SessionStart lines (1 and 2), thread A's first close (3 to 10) and its second close (11 to 14).
const trace = fixtureLines("session-end-trace.jsonl")
// Rows of that run's logs_2.sqlite around those two closes.
const rows = fixtureLines("session-end-logs.jsonl").map((line) => JSON.parse(line) as LogRow)
const A = "01a291be-90f7-7350-992a-ef3243ea2dfb"
const B = "01a291be-913a-7aa3-b635-ff4f0156f530"
// When that run closed A's first client, and the end of a 15 s wait for its SessionEnd hook.
const from = 1_797_741_516_937
const to = from + 15_100
const WINDOW = "2026-12-20T04:38:36.937Z to 2026-12-20T04:38:52.037Z"
const UNLOADED = `  unloaded: logs row 170 at 2026-12-20T04:38:41.940763024Z: INFO codex_app_server::request_processors::thread_lifecycle "thread ${A} has no subscribers and is idle; shutting down"`
const RUN = "  run_session_end_hooks: trace:3 new at 2026-12-20T04:38:41.941188Z"
const HOOK = "  SessionEnd hook: trace:8 new at 2026-12-20T04:38:41.944258Z"
const ROW_174 = "logs row 174 at 2026-12-20T04:38:41.941587635Z"
const INSIDE = "  rows inside run_session_end_hooks:"
const ATTRIBUTION = "  this close's hook run:"
const UNREADABLE = "is not a readable trace event, and it carries a SessionEnd indicator"
const TRACE_OFF =
  "the trace has no line of codex_core::hook_runtime or codex_hooks::engine::command_runner: that trace is off"
// The version whose source the records' span and event catalogue is cut from.
const CATALOGUED = "codex-cli 0.172.0"
const NOT_CATALOGUED = "which the catalogue of codex-cli 0.172.0 does not hold"

const makeDirectory = temporaryDirectories("codex-daemon-records")

function fixtureLine(number: number): string {
  const line = trace[number - 1]
  if (line === undefined) throw new Error(`the trace fixture has no line ${number}`)
  return line
}

function fixtureRow(id: number): LogRow {
  const row = rows.find((candidate) => candidate.id === id)
  if (row === undefined) throw new Error(`the logs fixture has no row ${id}`)
  return row
}

function tracePath(home: string): string {
  return join(home, "app-server-daemon", "daemon.stderr.log")
}

function writeTrace(home: string, text: string) {
  mkdirSync(join(home, "app-server-daemon"), { recursive: true })
  writeFileSync(tracePath(home), text)
}

function writeLogs(path: string, logRows: readonly LogRow[]) {
  const database = new Database(path)
  try {
    database.run(LOGS_TABLE)
    const insert = database.query<unknown, (string | number | null)[]>(INSERT)
    for (const row of logRows) insert.run(...COLUMNS.map((column) => row[column]))
  } finally {
    database.close()
  }
}

/** A Codex home with a logs database of `logRows` and a trace of `lines`, where given. */
function codexHome(logRows?: readonly LogRow[], lines?: readonly string[]): string {
  const home = makeDirectory()
  if (logRows !== undefined) writeLogs(join(home, "logs_2.sqlite"), logRows)
  if (lines !== undefined) writeTrace(home, lines.map((line) => `${line}\n`).join(""))
  return home
}

function records(home: string, thread = A, codexVersion = CATALOGUED): string[] {
  return sessionEndRecords({ codexHome: home, codexVersion, thread, from, to }).split("\n")
}

/** `line` with `before` replaced by `after`, which the line must hold. */
function edited(line: string, before: string, after: string): string {
  expect(line).toContain(before)
  return line.replace(before, after)
}

function jsonLine(level: string, target: string, message: string): string {
  const timestamp = "2026-12-20T04:38:41.941188Z"
  return JSON.stringify({ timestamp, level, fields: { message }, target })
}

describe("Codex's records of a thread's close", () => {
  test("give the unload, the span, the hook with its outcome, and which are the close's, each with its source", () => {
    const home = codexHome(rows, trace)
    const lines = records(home)
    expect(lines[0]).toBe(`Codex's records of thread ${A}'s close, ${WINDOW}:`)
    expect(lines).toContain(`  logs: ${join(home, "logs_2.sqlite")}`)
    expect(lines).toContain(UNLOADED)
    expect(lines).toContain(`${RUN}, trace:10 close at 2026-12-20T04:38:42.315833Z, 374.645 ms`)
    expect(lines).toContain(
      `${HOOK}, trace:9 close at 2026-12-20T04:38:42.315648Z, 371.390 ms, outcome "completed", timeout 3 s`,
    )
    expect(lines).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:3-10, whose one SessionEnd hook is trace:8-9: 371.390 ms, outcome "completed", timeout 3 s`,
    )
    // Rows 171, 172 and 176 are A's but outside the span; 353 and 356 are of its second close.
    const inside = lines.filter((line) => line.startsWith(INSIDE))
    expect(inside).toHaveLength(1)
    expect(inside[0]).toStartWith(
      `${INSIDE} ${ROW_174}: WARN codex_models_manager::model_info "session_loop{thread_id=${A}}`,
    )
    expect(inside[0]).toEndWith("(and 160 more characters)")
    expect(lines.join("\n")).not.toContain("trace:11")
    expect(lines).toHaveLength(8)
  })

  test("give a span and a hook that started but never ended as such", () => {
    const lines = records(codexHome(rows, trace.slice(0, 8)))
    expect(lines).toContain(UNLOADED)
    expect(lines).toContain(
      `${RUN}, no close line by 2026-12-20T04:38:52.037Z, 10095.812 ms after it`,
    )
    expect(lines).toContain(
      `${HOOK}, no close line by 2026-12-20T04:38:52.037Z, 10092.742 ms after it, outcome not recorded, timeout 3 s`,
    )
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: ${ROW_174} lies in run_session_end_hooks trace:3, which has no close line by 2026-12-20T04:38:52.037Z`,
    )
  })

  test("give a hook that timed out, with the outcome and duration Codex records", () => {
    // The real close lines, as Codex writes them when it stops the hook at its 3 s timeout
    // (command_runner.rs records the outcome "timeout"): no run of this row's records holds one.
    const at = (time: string) => `"timestamp":"2026-12-20T04:38:${time}Z"`
    const hookClose = edited(
      edited(fixtureLine(9), at("42.315648"), at("44.946102")),
      '"hook.command_outcome":"completed"',
      '"hook.command_outcome":"timeout"',
    )
    const runClose = edited(fixtureLine(10), at("42.315833"), at("44.946290"))
    const lines = records(codexHome(rows, [...trace.slice(0, 8), hookClose, runClose]))
    expect(lines).toContain(`${RUN}, trace:10 close at 2026-12-20T04:38:44.946290Z, 3005.102 ms`)
    expect(lines).toContain(
      `${HOOK}, trace:9 close at 2026-12-20T04:38:44.946102Z, 3001.844 ms, outcome "timeout", timeout 3 s`,
    )
    expect(lines).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:3-10, whose one SessionEnd hook is trace:8-9: 3001.844 ms, outcome "timeout", timeout 3 s`,
    )
  })

  test("say of each record that neither source holds it", () => {
    const home = codexHome([], [])
    expect(records(home).slice(1)).toEqual([
      `  logs: ${join(home, "logs_2.sqlite")}`,
      `  trace: ${tracePath(home)}, 0 bytes`,
      `  unloaded: not found: the logs have no row of codex_app_server::request_processors::thread_lifecycle "thread ${A} has no subscribers and is idle; shutting down" in this window`,
      `  run_session_end_hooks: not recorded: ${TRACE_OFF}`,
      `  SessionEnd hook: not recorded: ${TRACE_OFF}`,
      `${ATTRIBUTION} not attributed: the logs have no row of thread ${A} written inside run_session_end_hooks in this window`,
      `${INSIDE} not found: the logs have no row of thread ${A} written inside run_session_end_hooks in this window`,
    ])
  })

  test("read no record of another moment or another thread", () => {
    const later = rows.filter((row) => row.id >= 353)
    const lines = records(codexHome(later, [...trace.slice(0, 2), ...trace.slice(10)]))
    expect(lines).toContain(
      "  run_session_end_hooks: not found: the trace has no run_session_end_hooks line in this window",
    )
    expect(lines).toContain(
      "  SessionEnd hook: not found: the trace has no SessionEnd hook line in this window",
    )
    expect(lines).toContain(
      `${INSIDE} not found: the logs have no row of thread ${A} written inside run_session_end_hooks in this window`,
    )
    expect(lines.join("\n")).not.toContain("logs row 353")
    const other = records(codexHome(rows, trace), B)
    expect(other).toContain(
      `  unloaded: not found: the logs have no row of codex_app_server::request_processors::thread_lifecycle "thread ${B} has no subscribers and is idle; shutting down" in this window`,
    )
    expect(other).toContain(
      `${INSIDE} not found: the logs have no row of thread ${B} written inside run_session_end_hooks in this window`,
    )
  })

  test("say why a source that is absent or unreadable was not read", () => {
    const empty = codexHome()
    const absent = records(empty)
    expect(absent[1]).toBe(`  logs: not read: 0 logs_<n>.sqlite files in ${empty}, not 1`)
    expect(absent[2]).toStartWith(`  trace: not read: ${tracePath(empty)}: `)
    expect(absent[2]).toContain("ENOENT")
    expect(absent.slice(3)).toEqual([
      "  unloaded: not known: the logs database was not read",
      "  run_session_end_hooks: not known: the trace was not read",
      "  SessionEnd hook: not known: the trace was not read",
      `${ATTRIBUTION} not attributed: the logs database was not read`,
      `${INSIDE} not known: the logs database was not read`,
    ])

    const broken = codexHome()
    writeFileSync(join(broken, "logs_2.sqlite"), "this is no database\n".repeat(256))
    mkdirSync(tracePath(broken), { recursive: true })
    const unreadable = records(broken)
    expect(unreadable[1]).toStartWith(`  logs: not read: ${join(broken, "logs_2.sqlite")}: `)
    expect(unreadable[1]).toContain("not a database")
    expect(unreadable[2]).toStartWith(`  trace: not read: ${tracePath(broken)}: `)
    expect(unreadable[2]).toContain("EISDIR")

    const two = codexHome(rows, trace)
    writeLogs(join(two, "logs_1.sqlite"), [])
    const both = records(two)
    expect(both[1]).toStartWith(`  logs: not read: 2 logs_<n>.sqlite files in ${two}, not 1: `)
    expect(both[1]).toContain("logs_1.sqlite")
    expect(both[1]).toContain("logs_2.sqlite")
    expect(both).toContain("  unloaded: not known: the logs database was not read")
  })

  test("list a trace line the rules cannot read, and join no span across it", () => {
    const cut = [...trace.slice(0, 2), fixtureLine(3).slice(0, -2), ...trace.slice(3, 10)]
    const lines = records(codexHome(rows, cut))
    expect(lines).toContain(`  unreadable trace line: trace:3: ${UNREADABLE}`)
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: trace lines 3 may be run_session_end_hooks or SessionEnd hook lines but cannot be placed in time, so no time join is unique`,
    )
    expect(lines).toContain(
      "  run_session_end_hooks: trace:10 close at 2026-12-20T04:38:42.315833Z, no new line before it in the trace",
    )

    const home = codexHome(rows)
    writeTrace(home, trace.slice(0, 10).join("\n"))
    const unended = records(home)
    expect(unended).toContain(
      "  unreadable trace line: trace:10: run_session_end_hooks line ends with no newline",
    )
    expect(unended.find((line) => line.startsWith(ATTRIBUTION))).toContain("not attributed")
  })

  test("place a timed line the rules cannot read by its time, refusing only an attribution whose window holds it", () => {
    const debug = (time: string) =>
      edited(
        edited(fixtureLine(3), '"level":"TRACE"', '"level":"DEBUG"'),
        '"timestamp":"2026-12-20T04:38:41.941188Z"',
        `"timestamp":"2026-12-20T04:38:${time}Z"`,
      )
    const listed =
      '  unreadable trace line: trace:15: new line of span "run_session_end_hooks" at level DEBUG, not TRACE'

    const inside = records(codexHome(rows, [...trace, debug("42.000000")]))
    expect(inside).toContain(listed)
    const attribution = inside.find((line) => line.startsWith(ATTRIBUTION))
    expect(attribution).toStartWith(`${ATTRIBUTION} not attributed:`)
    expect(attribution).toContain("trace lines 15 in this window")
    expect(attribution).toContain("unreadable or not in the catalogue")
    expect(attribution).not.toContain("cannot be placed in time")

    // Before the close's window: it cannot be this close's, so the attribution stands.
    const before = records(codexHome(rows, [...trace, debug("30.000000")]))
    expect(before).toContain(listed)
    expect(before).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:3-10, whose one SessionEnd hook is trace:8-9: 371.390 ms, outcome "completed", timeout 3 s`,
    )
  })

  test("read a line as a span's or an event's only where its own fields say so", () => {
    const level = edited(fixtureLine(3), '"level":"TRACE"', '"level":"DEBUG"')
    const target = edited(
      fixtureLine(8),
      '"target":"codex_hooks::engine::command_runner"',
      '"target":"codex_core::hook_runtime"',
    )
    const flush = "failed to flush transcript before SessionEnd hook: x"
    const declared = jsonLine("WARN", "codex_core::hook_runtime", flush)
    const other = jsonLine("WARN", "codex_core::hook_runtime", "SessionEnd hook took long")
    const lines = records(codexHome(rows, [...trace, level, target, declared, other]))
    expect(lines.filter((line) => line.startsWith("  unreadable trace line:"))).toEqual([
      '  unreadable trace line: trace:15: new line of span "run_session_end_hooks" at level DEBUG, not TRACE',
    ])
    expect(lines.filter((line) => line.startsWith("  trace line not in the catalogue:"))).toEqual([
      `  trace line not in the catalogue: trace:16: new line of span "codex.hooks.command" at level TRACE of target codex_core::hook_runtime, ${NOT_CATALOGUED}; the app server runs ${CATALOGUED}`,
      `  trace line not in the catalogue: trace:18: event "SessionEnd hook took long" at level WARN of target codex_core::hook_runtime, ${NOT_CATALOGUED}; the app server runs ${CATALOGUED}`,
    ])
    const attribution = lines.find((line) => line.startsWith(ATTRIBUTION))
    expect(attribution).toStartWith(`${ATTRIBUTION} not attributed:`)
    expect(attribution).toContain("trace lines 15, 16, 18 in this window")
    expect(attribution).toContain("unreadable or not in the catalogue")
  })

  test("name a line of a catalogued target that the catalogue lacks, with both versions, and refuse only an attribution whose window holds it", () => {
    const newer = "codex-cli 0.174.0"
    const renamed = (time: string) =>
      JSON.stringify({
        timestamp: `2026-12-20T04:38:${time}Z`,
        level: "TRACE",
        fields: { message: "new" },
        target: "codex_core::hook_runtime",
        span: { name: "run_session_end_hooks_v2" },
        spans: [],
      })
    const named = `  trace line not in the catalogue: trace:15: new line of span "run_session_end_hooks_v2" at level TRACE of target codex_core::hook_runtime, ${NOT_CATALOGUED}; the app server runs ${newer}`

    const inside = records(codexHome(rows, [...trace, renamed("42.000000")]), A, newer)
    expect(inside).toContain(named)
    expect(inside).toContain(`${RUN}, trace:10 close at 2026-12-20T04:38:42.315833Z, 374.645 ms`)
    const attribution = inside.find((line) => line.startsWith(ATTRIBUTION))
    expect(attribution).toStartWith(`${ATTRIBUTION} not attributed:`)
    expect(attribution).toContain("trace lines 15 in this window")
    expect(attribution).toContain("unreadable or not in the catalogue")
    expect(attribution).not.toContain("cannot be placed in time")
    expect(inside.join("\n")).not.toContain("unreadable trace line")

    // Before the close's window: it cannot be this close's, so the attribution stands.
    const before = records(codexHome(rows, [...trace, renamed("30.000000")]), A, newer)
    expect(before).toContain(named)
    expect(before).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:3-10, whose one SessionEnd hook is trace:8-9: 371.390 ms, outcome "completed", timeout 3 s`,
    )
  })

  test("refuse an attribution when a line not in the catalogue cannot be placed in time, keeping its versions and the readable records", () => {
    const newer = "codex-cli 0.174.0"
    const untimed = JSON.stringify({
      level: "TRACE",
      fields: { message: "new" },
      target: "codex_core::hook_runtime",
      span: { name: "run_session_end_hooks_v2" },
      spans: [],
    })
    const lines = records(codexHome(rows, [...trace, untimed]), A, newer)
    const catalogue = lines.find((line) => line.startsWith("  trace line not in the catalogue:"))
    expect(catalogue).toContain("trace:15:")
    expect(catalogue).toContain('span "run_session_end_hooks_v2"')
    expect(catalogue).toContain(NOT_CATALOGUED)
    expect(catalogue).toContain(`the app server runs ${newer}`)
    expect(lines).toContain(UNLOADED)
    expect(lines).toContain(`${RUN}, trace:10 close at 2026-12-20T04:38:42.315833Z, 374.645 ms`)
    expect(lines).toContain(
      `${HOOK}, trace:9 close at 2026-12-20T04:38:42.315648Z, 371.390 ms, outcome "completed", timeout 3 s`,
    )
    expect(lines.find((line) => line.startsWith(INSIDE))).toStartWith(`${INSIDE} ${ROW_174}:`)
    const attribution = lines.find((line) => line.startsWith(ATTRIBUTION))
    expect(attribution).toStartWith(`${ATTRIBUTION} not attributed:`)
    expect(attribution).toContain("trace lines 15")
    expect(attribution).toContain("cannot be placed in time")
    expect(attribution).not.toContain("in this window")
    expect(lines.join("\n")).not.toContain("unreadable trace line")
  })

  test("refuse an attribution when the trace was not read, keeping the thread's logs evidence", () => {
    const home = codexHome(rows)
    const lines = records(home)
    expect(lines).toContain(`  logs: ${join(home, "logs_2.sqlite")}`)
    const missing = lines.find((line) => line.startsWith("  trace:"))
    expect(missing).toContain(`not read: ${tracePath(home)}:`)
    expect(missing).toContain("ENOENT")
    expect(lines).toContain(UNLOADED)
    expect(lines.find((line) => line.startsWith(INSIDE))).toStartWith(`${INSIDE} ${ROW_174}:`)
    const attribution = lines.find((line) => line.startsWith(ATTRIBUTION))
    expect(attribution).toStartWith(`${ATTRIBUTION} not attributed:`)
    expect(attribution).toContain("the trace was not read")
  })

  test("refuse an attribution when a readable trace has no hook-runtime or command-runner line, keeping the thread's logs evidence", () => {
    const home = codexHome(rows, [jsonLine("INFO", "codex_core::session", "idle")])
    const lines = records(home)
    expect(lines.find((line) => line.startsWith("  trace:"))).toStartWith(
      `  trace: ${tracePath(home)},`,
    )
    expect(lines).toContain(UNLOADED)
    expect(lines.find((line) => line.startsWith(INSIDE))).toStartWith(`${INSIDE} ${ROW_174}:`)
    const attribution = lines.find((line) => line.startsWith(ATTRIBUTION))
    expect(attribution).toStartWith(`${ATTRIBUTION} not attributed:`)
    expect(attribution).toContain("no line of codex_core::hook_runtime")
    expect(attribution).toContain("codex_hooks::engine::command_runner")
    expect(attribution).toContain("that trace is off")
  })

  test("refuse to pair overlapping run spans for the thread's row, keeping the run and hook records", () => {
    const overlap = [...trace.slice(0, 3), fixtureLine(3), ...trace.slice(3, 10)]
    const lines = records(codexHome(rows, overlap))
    expect(lines).toContain(UNLOADED)
    expect(
      lines.find((line) => line.startsWith("  run_session_end_hooks: trace:3 new at")),
    ).toContain("2 spans overlap")
    expect(lines.find((line) => line.startsWith("  SessionEnd hook: trace:9 new at"))).toContain(
      'trace:10 close at 2026-12-20T04:38:42.315648Z, 371.390 ms, outcome "completed"',
    )
    const attribution = lines.find((line) => line.startsWith(ATTRIBUTION))
    expect(attribution).toStartWith(`${ATTRIBUTION} not attributed:`)
    expect(attribution).toContain(ROW_174)
    expect(attribution).toContain("2 run_session_end_hooks spans")
    expect(attribution).toContain("not in one span with a new and a close line")
  })

  test("refuse an attribution when the run has no SessionEnd hook, keeping the run and thread row", () => {
    const lines = records(codexHome(rows, [...trace.slice(0, 7), fixtureLine(10)]))
    expect(lines).toContain(UNLOADED)
    expect(lines.find((line) => line.startsWith(RUN))).toContain(
      "trace:8 close at 2026-12-20T04:38:42.315833Z, 374.645 ms",
    )
    expect(lines.find((line) => line.startsWith(INSIDE))).toStartWith(`${INSIDE} ${ROW_174}:`)
    const attribution = lines.find((line) => line.startsWith(ATTRIBUTION))
    expect(attribution).toStartWith(`${ATTRIBUTION} not attributed:`)
    expect(attribution).toContain("run_session_end_hooks trace:3-8")
    expect(attribution).toContain("holds 0 SessionEnd hook spans")
    expect(attribution).toContain("not one with a new and a close line inside it")
  })

  test("refuse an attribution when the hook's close line has no outcome, keeping the run, hook and missing-field evidence", () => {
    const noOutcome = edited(fixtureLine(9), '"hook.command_outcome":"completed",', "")
    const lines = records(codexHome(rows, [...trace.slice(0, 8), noOutcome, fixtureLine(10)]))
    expect(lines).toContain(UNLOADED)
    expect(lines.find((line) => line.startsWith(RUN))).toContain("trace:10 close at")
    const hook = lines.find((line) => line.startsWith(HOOK))
    expect(hook).toContain("trace:9 close at")
    expect(hook).toContain("371.390 ms, outcome not recorded, timeout 3 s")
    expect(lines.find((line) => line.startsWith("  unreadable trace line:"))).toContain(
      "trace:9: SessionEnd hook close line has no readable hook.command_outcome",
    )
    const attribution = lines.find((line) => line.startsWith(ATTRIBUTION))
    expect(attribution).toStartWith(`${ATTRIBUTION} not attributed:`)
    expect(attribution).toContain("close line trace:9")
    expect(attribution).toContain("no readable hook.command_outcome")
    expect(attribution).not.toContain("cannot be placed in time")
  })

  test("list at most six of a kind and say how many more there are", () => {
    const marks = Array.from({ length: 20 }, (_, index) => `run_session_end_hooks cut ${index}`)
    const lines = records(codexHome(rows, [...trace, ...marks]))
    const listed = lines.filter((line) => line.startsWith("  unreadable trace line:"))
    expect(listed).toHaveLength(7)
    expect(listed[0]).toBe(`  unreadable trace line: trace:15: ${UNREADABLE}`)
    expect(listed[5]).toBe(`  unreadable trace line: trace:20: ${UNREADABLE}`)
    expect(listed[6]).toBe("  unreadable trace line: 14 more not shown")
  })

  test("stay within their bound, whole lines first, and say what they left out", () => {
    const row = fixtureRow(174)
    const long = Array.from({ length: 300 }, (_, index) => ({
      ...row,
      id: 1000 + index,
      feedback_log_body: `${row.feedback_log_body} ${"x".repeat(2000)}`,
    }))
    const marks = Array.from({ length: 300 }, (_, index) => `run_session_end_hooks cut ${index}`)
    const text = sessionEndRecords({
      codexHome: codexHome([...rows, ...long], [...trace, ...marks]),
      codexVersion: CATALOGUED,
      thread: A,
      from,
      to,
    })
    expect(text.length).toBeLessThanOrEqual(RECORDS_LIMIT)
    const lines = text.split("\n")
    expect(lines).toContain(UNLOADED)
    expect(lines.at(-1)).toMatch(/^ {2}cut: \d+ more lines of records not shown$/)
    expect(lines.find((line) => line.startsWith(INSIDE))).toMatch(/ \(and \d+ more characters\)$/)

    const home = codexHome(rows)
    writeTrace(home, "x".repeat(TRACE_READ_LIMIT + 1))
    expect(records(home)[2]).toBe(
      `  trace: not read: ${tracePath(home)}: it holds more than the ${TRACE_READ_LIMIT} bytes this reads`,
    )
  })
})

test("the failure dump leaves out the hook trace's TRACE lines and keeps every line it showed before", () => {
  // Lines in Codex's JSON form, the form of its trace lines, and one in its plain form.
  const flush = "failed to flush transcript before SessionEnd hook: x"
  const kept = [
    jsonLine("ERROR", "codex_core::mcp_connection_manager", "MCP client for `envoy` failed"),
    jsonLine("WARN", "codex_rmcp_client", "server bun /plugin/dist/envoy-channel.js exited"),
    jsonLine("WARN", "codex_core::hook_runtime", flush),
    "2026-12-20T04:38:41.941188Z ERROR codex_core::session: a hook failed",
  ]
  expect(kept.map((line) => dumpedDaemonLine(line))).toEqual([true, true, true, true])
  const left = [fixtureLine(3), fixtureLine(9), jsonLine("INFO", "codex_core::session", "ready")]
  expect(left.map((line) => dumpedDaemonLine(line))).toEqual([false, false, false])
})
