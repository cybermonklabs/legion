import { Database } from "bun:sqlite"
import { describe, expect, test } from "bun:test"
import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  boundedRecords,
  dumpedDaemonLines,
  LOGS_ROW_LIMIT,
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
const UNLOAD_ROW = `INFO codex_app_server::request_processors::thread_lifecycle "thread ${A} has no subscribers and is idle; shutting down"`
const UNLOADED = unloaded(170)
const UNLOADS_READ = `the first ${LOGS_ROW_LIMIT} rows matching that target and message by id in the window's whole seconds`
const THREAD_ROWS_READ = `the first ${LOGS_ROW_LIMIT} rows of this thread by id in the window's whole seconds`
const RUN = "  run_session_end_hooks: trace:3 new at 2026-12-20T04:38:41.941188Z"
const HOOK = "  SessionEnd hook: trace:8 new at 2026-12-20T04:38:41.944258Z"
const ROW_174 = "logs row 174 at 2026-12-20T04:38:41.941587635Z"
const INSIDE = "  rows inside run_session_end_hooks:"
const ATTRIBUTION = "  this close's hook run:"
const UNREADABLE = "is not a readable trace event, and it carries a SessionEnd indicator"
const NO_TARGET_LINE =
  "the trace has no line that names codex_core::hook_runtime or codex_hooks::engine::command_runner"
// The version whose source the records' span and event catalogue is cut from.
const CATALOGUED = "codex-cli 0.172.0"
const NOT_CATALOGUED = "which the catalogue of codex-cli 0.172.0 does not hold"
const NEWER = "codex-cli 0.174.0"
const RENAMED = `  trace line not in the catalogue: trace:15: new line of span "run_session_end_hooks_v2" at level TRACE of target codex_core::hook_runtime, ${NOT_CATALOGUED}; the app server runs ${NEWER}`

function unloaded(id: number): string {
  return `  unloaded: logs row ${id} at 2026-12-20T04:38:41.940763024Z: ${UNLOAD_ROW}`
}

function renamed(time?: string): string {
  return JSON.stringify({
    ...(time === undefined ? {} : { timestamp: `2026-12-20T04:38:${time}Z` }),
    level: "TRACE",
    fields: { message: "new" },
    target: "codex_core::hook_runtime",
    span: { name: "run_session_end_hooks_v2" },
    spans: [],
  })
}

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

/** `count` copies of `row`, with ids 1 to `count` and `change` applied to each. */
function copies(row: LogRow, count: number, change: Partial<LogRow> = {}): LogRow[] {
  return Array.from({ length: count }, (_, index) => ({ ...row, ...change, id: index + 1 }))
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
    // One transaction: a commit for each row makes a fixture of LOGS_ROW_LIMIT rows take seconds.
    database.transaction(() => {
      for (const row of logRows) insert.run(...COLUMNS.map((column) => row[column]))
    })()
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

function timed(number: number, time: string, level = "TRACE"): string {
  const line = JSON.parse(fixtureLine(number))
  return JSON.stringify({ ...line, timestamp: `2026-12-20T04:38:${time}Z`, level })
}

/** A run_session_end_hooks new line at level DEBUG, which no rule reads, at `time`. */
function debug(time: string): string {
  return timed(3, time, "DEBUG")
}

describe("Codex's records of a thread's close", () => {
  test("give the unload, the span, the hook with its outcome, and which are the close's, each with its source", () => {
    const home = codexHome(rows, trace)
    const lines = records(home)
    expect(lines[0]).toBe(`Codex's records of thread ${A}'s close window, ${WINDOW}:`)
    expect(lines).toContain(`  logs: ${join(home, "logs_2.sqlite")}`)
    expect(lines).toContain(UNLOADED)
    expect(lines).toContain(
      `${RUN}, trace:10 close at 2026-12-20T04:38:42.315833Z, paired by the read lines, 374.645 ms`,
    )
    expect(lines).toContain(
      `${HOOK}, trace:9 close at 2026-12-20T04:38:42.315648Z, paired by the read lines, 371.390 ms, outcome "completed", timeout 3 s`,
    )
    expect(lines).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:3-10 by the read lines, whose one read SessionEnd hook is trace:8-9: 371.390 ms, outcome "completed", timeout 3 s`,
    )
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
      `${RUN}, no read close line in its group by 2026-12-20T04:38:52.037Z, 10095.812 ms after it`,
    )
    expect(lines).toContain(
      `${HOOK}, no read close line in its group by 2026-12-20T04:38:52.037Z, 10092.742 ms after it, outcome not read from a new line, timeout 3 s`,
    )
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: ${ROW_174} is at or after run_session_end_hooks new line trace:3, whose group has no read close line by 2026-12-20T04:38:52.037Z`,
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
    expect(lines).toContain(
      `${RUN}, trace:10 close at 2026-12-20T04:38:44.946290Z, paired by the read lines, 3005.102 ms`,
    )
    expect(lines).toContain(
      `${HOOK}, trace:9 close at 2026-12-20T04:38:44.946102Z, paired by the read lines, 3001.844 ms, outcome "timeout", timeout 3 s`,
    )
    expect(lines).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:3-10 by the read lines, whose one read SessionEnd hook is trace:8-9: 3001.844 ms, outcome "timeout", timeout 3 s`,
    )
  })

  test("say of each record that neither source holds it", () => {
    const home = codexHome([], [])
    expect(records(home).slice(1)).toEqual([
      `  logs: ${join(home, "logs_2.sqlite")}`,
      `  trace: ${tracePath(home)}, 0 bytes`,
      `  unloaded: not found: the logs have no row of codex_app_server::request_processors::thread_lifecycle "thread ${A} has no subscribers and is idle; shutting down" in this window`,
      `  run_session_end_hooks: not recorded: ${NO_TARGET_LINE}`,
      `  SessionEnd hook: not recorded: ${NO_TARGET_LINE}`,
      `${ATTRIBUTION} not attributed: the logs have no row of thread ${A} written inside run_session_end_hooks in this window`,
      `${INSIDE} not found: the logs have no row of thread ${A} written inside run_session_end_hooks in this window`,
    ])
  })

  test("read no record of another moment or another thread", () => {
    const later = rows.filter((row) => row.id >= 353)
    const lines = records(codexHome(later, [...trace.slice(0, 2), ...trace.slice(10)]))
    expect(lines).toContain(
      "  run_session_end_hooks: not found: no group of the trace's read run_session_end_hooks lines meets this window",
    )
    expect(lines).toContain(
      "  SessionEnd hook: not found: no group of the trace's read SessionEnd hook lines meets this window",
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
    expect(absent[1]).toBe(
      `  logs: not read: 0 directory entries named logs_<n>.sqlite in ${empty}, not 1`,
    )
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

    const six = codexHome(rows, trace)
    for (const n of [3, 1, 5, 6, 4]) writeLogs(join(six, `logs_${n}.sqlite`), [])
    const many = records(six)
    expect(many[1]).toBe(
      `  logs: not read: 6 directory entries named logs_<n>.sqlite in ${six}, not 1: logs_1.sqlite, logs_2.sqlite, logs_3.sqlite, logs_4.sqlite, logs_5.sqlite, logs_6.sqlite`,
    )
    expect(many).toContain("  unloaded: not known: the logs database was not read")
  })

  test("list a trace line the rules cannot read, and join no span across it", () => {
    const cut = [...trace.slice(0, 2), fixtureLine(3).slice(0, -2), ...trace.slice(3, 10)]
    const lines = records(codexHome(rows, cut))
    expect(lines).toContain(`  unreadable trace line: trace:3: ${UNREADABLE}`)
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: trace line 3 carries a SessionEnd indicator but no readable time, so it may be a run_session_end_hooks or SessionEnd hook line that cannot be placed in time, and no time join is unique`,
    )
    expect(lines).toContain(
      "  run_session_end_hooks: trace:10 close at 2026-12-20T04:38:42.315833Z, its group has no read new line",
    )

    const home = codexHome(rows)
    writeTrace(home, trace.slice(0, 10).join("\n"))
    const unended = records(home)
    expect(unended).toContain(
      "  unreadable trace line: trace:10: run_session_end_hooks line ends with no newline",
    )
    expect(unended).toContain(
      `${ATTRIBUTION} not attributed: trace line 10 carries a SessionEnd indicator and its own time lies in this window, but it is unreadable or not in the catalogue, so it may be a run_session_end_hooks or SessionEnd hook line`,
    )
  })

  test("place a timed line the rules cannot read by its time, refusing only an attribution whose window holds it", () => {
    const listed =
      '  unreadable trace line: trace:15: new line of span "run_session_end_hooks" at level DEBUG, not TRACE'

    const inside = records(codexHome(rows, [...trace, debug("42.000000")]))
    expect(inside).toContain(listed)
    expect(inside).toContain(
      `${ATTRIBUTION} not attributed: trace line 15 carries a SessionEnd indicator and its own time lies in this window, but it is unreadable or not in the catalogue, so it may be a run_session_end_hooks or SessionEnd hook line`,
    )

    // Before the close's window: it cannot be this close's, so the attribution stands.
    const before = records(codexHome(rows, [...trace, debug("30.000000")]))
    expect(before).toContain(listed)
    expect(before).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:3-10 by the read lines, whose one read SessionEnd hook is trace:8-9: 371.390 ms, outcome "completed", timeout 3 s`,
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
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: trace lines 15, 16, 18 carry a SessionEnd indicator and their own times lie in this window, but each is unreadable or not in the catalogue, so each may be a run_session_end_hooks or SessionEnd hook line`,
    )
  })

  test("name a line of a catalogued target that the catalogue lacks, with both versions, and refuse only an attribution whose window holds it", () => {
    const inside = records(codexHome(rows, [...trace, renamed("42.000000")]), A, NEWER)
    expect(inside).toContain(RENAMED)
    expect(inside).toContain(
      `${RUN}, trace:10 close at 2026-12-20T04:38:42.315833Z, paired by the read lines, 374.645 ms`,
    )
    expect(inside).toContain(
      `${ATTRIBUTION} not attributed: trace line 15 carries a SessionEnd indicator and its own time lies in this window, but it is unreadable or not in the catalogue, so it may be a run_session_end_hooks or SessionEnd hook line`,
    )
    expect(inside.join("\n")).not.toContain("unreadable trace line")

    // Before the close's window: it cannot be this close's, so the attribution stands.
    const before = records(codexHome(rows, [...trace, renamed("30.000000")]), A, NEWER)
    expect(before).toContain(RENAMED)
    expect(before).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:3-10 by the read lines, whose one read SessionEnd hook is trace:8-9: 371.390 ms, outcome "completed", timeout 3 s`,
    )
  })

  test("refuse an attribution when a line not in the catalogue cannot be placed in time, keeping its versions and the readable records", () => {
    const lines = records(codexHome(rows, [...trace, renamed()]), A, NEWER)
    expect(lines).toContain(RENAMED)
    expect(lines).toContain(
      `${RUN}, trace:10 close at 2026-12-20T04:38:42.315833Z, paired by the read lines, 374.645 ms`,
    )
    expect(lines).toContain(
      `${HOOK}, trace:9 close at 2026-12-20T04:38:42.315648Z, paired by the read lines, 371.390 ms, outcome "completed", timeout 3 s`,
    )
    expect(lines.find((line) => line.startsWith(INSIDE))).toStartWith(`${INSIDE} ${ROW_174}:`)
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: trace line 15 carries a SessionEnd indicator but no readable time, so it may be a run_session_end_hooks or SessionEnd hook line that cannot be placed in time, and no time join is unique`,
    )
    expect(lines.join("\n")).not.toContain("unreadable trace line")
  })

  test("refuse an attribution when the trace was not read, keeping the thread's logs evidence", () => {
    const home = codexHome(rows)
    const lines = records(home)
    expect(lines).toContain(`  logs: ${join(home, "logs_2.sqlite")}`)
    const missing = lines.find((line) => line.startsWith("  trace:"))
    expect(missing).toContain(`not read: ${tracePath(home)}:`)
    expect(missing).toContain("ENOENT")
    expect(lines.find((line) => line.startsWith(INSIDE))).toStartWith(`${INSIDE} ${ROW_174}:`)
    expect(lines).toContain(`${ATTRIBUTION} not attributed: the trace was not read`)
  })

  test("refuse an attribution when a readable trace has no hook-runtime or command-runner line, keeping the thread's logs evidence", () => {
    const home = codexHome(rows, [jsonLine("INFO", "codex_core::session", "idle")])
    const lines = records(home)
    expect(lines.find((line) => line.startsWith("  trace:"))).toStartWith(
      `  trace: ${tracePath(home)},`,
    )
    expect(lines.find((line) => line.startsWith(INSIDE))).toStartWith(`${INSIDE} ${ROW_174}:`)
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: ${NO_TARGET_LINE}, though ${ROW_174} was written inside run_session_end_hooks`,
    )
  })

  test("refuse to pair overlapping run spans for the thread's row, keeping the run and hook records", () => {
    const overlap = [...trace.slice(0, 3), fixtureLine(3), ...trace.slice(3, 10)]
    const lines = records(codexHome(rows, overlap))
    expect(lines).toContain(
      "  run_session_end_hooks: trace:3 new at 2026-12-20T04:38:41.941188Z; 2 spans in this file-order read-line group: which new and close lines pair is not known",
    )
    expect(lines).toContain(
      '  SessionEnd hook: trace:9 new at 2026-12-20T04:38:41.944258Z, trace:10 close at 2026-12-20T04:38:42.315648Z, paired by the read lines, 371.390 ms, outcome "completed", timeout 3 s',
    )
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: ${ROW_174} lies in the time range of 1 read-line group of 2 run_session_end_hooks spans at trace:3-11, unbounded at its end; their read lines do not say which new and close lines pair`,
    )
  })

  test("refuse an attribution when the run has no SessionEnd hook, keeping the run and thread row", () => {
    const lines = records(codexHome(rows, [...trace.slice(0, 7), fixtureLine(10)]))
    expect(lines).toContain(
      `${RUN}, trace:8 close at 2026-12-20T04:38:42.315833Z, paired by the read lines, 374.645 ms`,
    )
    expect(lines.find((line) => line.startsWith(INSIDE))).toStartWith(`${INSIDE} ${ROW_174}:`)
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: run_session_end_hooks trace:3-8: no group of the trace's read SessionEnd hook lines meets its time range`,
    )
  })

  test("refuse an attribution when the hook's close line has no outcome, keeping the run, hook and missing-field evidence", () => {
    const noOutcome = edited(fixtureLine(9), '"hook.command_outcome":"completed",', "")
    const lines = records(codexHome(rows, [...trace.slice(0, 8), noOutcome, fixtureLine(10)]))
    expect(lines).toContain(
      `${RUN}, trace:10 close at 2026-12-20T04:38:42.315833Z, paired by the read lines, 374.645 ms`,
    )
    expect(lines).toContain(
      `${HOOK}, trace:9 close at 2026-12-20T04:38:42.315648Z, paired by the read lines, 371.390 ms, outcome not readable on this close line, timeout 3 s`,
    )
    expect(lines).toContain(
      "  unreadable hook outcome: trace:9: SessionEnd hook close line has no readable hook.command_outcome",
    )
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: the SessionEnd hook's close line trace:9 has no readable hook.command_outcome`,
    )
  })

  test("count a staggered run group without claiming every span contains the row", () => {
    const row = { ...fixtureRow(174), ts: 1_797_741_523, ts_nanos: 0 }
    const staggered = [
      timed(3, "40.000000"),
      timed(3, "41.000000"),
      timed(10, "42.000000"),
      timed(10, "44.000000"),
    ]
    const lines = records(codexHome([row], staggered))
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: logs row 174 at 2026-12-20T04:38:43.000000000Z lies in the time range of 1 read-line group of 2 run_session_end_hooks spans at trace:1-4; their read lines do not say which new and close lines pair`,
    )
  })

  test("say a hook crossing the run start meets its time range", () => {
    const crossing = [
      timed(8, "40.000000"),
      timed(3, "41.000000"),
      timed(9, "42.000000"),
      timed(10, "43.000000"),
    ]
    const lines = records(codexHome([fixtureRow(174)], crossing))
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: run_session_end_hooks trace:2-4: its time range meets the time range of 1 read-line group of 1 SessionEnd hook span at trace:1-3; the read lines give no SessionEnd hook span that alone meets it with its new and close lines inside it`,
    )
  })

  test("say a hook crossing the run end meets its time range", () => {
    const crossing = [
      timed(3, "40.000000"),
      timed(8, "41.000000"),
      timed(10, "42.000000"),
      timed(9, "43.000000"),
    ]
    const lines = records(codexHome([fixtureRow(174)], crossing))
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: run_session_end_hooks trace:1-3: its time range meets the time range of 1 read-line group of 1 SessionEnd hook span at trace:2-4; the read lines give no SessionEnd hook span that alone meets it with its new and close lines inside it`,
    )
  })

  test("say a hook group that touches the run's time range at one end meets it", () => {
    const atClose = [
      timed(3, "40.000000"),
      timed(10, "42.000000"),
      timed(8, "42.000000"),
      timed(9, "43.000000"),
    ]
    expect(records(codexHome([fixtureRow(174)], atClose))).toContain(
      `${ATTRIBUTION} not attributed: run_session_end_hooks trace:1-2: its time range meets the time range of 1 read-line group of 1 SessionEnd hook span at trace:3-4; the read lines give no SessionEnd hook span that alone meets it with its new and close lines inside it`,
    )
    const atNew = [
      timed(8, "39.000000"),
      timed(9, "40.000000"),
      timed(3, "40.000000"),
      timed(10, "42.000000"),
    ]
    expect(records(codexHome([fixtureRow(174)], atNew))).toContain(
      `${ATTRIBUTION} not attributed: run_session_end_hooks trace:3-4: its time range meets the time range of 1 read-line group of 1 SessionEnd hook span at trace:1-2; the read lines give no SessionEnd hook span that alone meets it with its new and close lines inside it`,
    )
  })

  test("attribute a hook whose new and close lines fall on the run's own new and close times", () => {
    const shared = [
      timed(3, "40.000000"),
      timed(8, "40.000000"),
      timed(9, "42.000000"),
      timed(10, "42.000000"),
    ]
    expect(records(codexHome([fixtureRow(174)], shared))).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:1-4 by the read lines, whose one read SessionEnd hook is trace:2-3: 2000.000 ms, outcome "completed", timeout 3 s`,
    )
  })

  test("say two hook groups inside the run meet its time range and neither alone is its hook", () => {
    const two = [
      timed(3, "40.000000"),
      timed(8, "41.000000"),
      timed(9, "41.500000"),
      timed(8, "42.000000"),
      timed(9, "42.500000"),
      timed(10, "43.000000"),
    ]
    expect(records(codexHome([fixtureRow(174)], two))).toContain(
      `${ATTRIBUTION} not attributed: run_session_end_hooks trace:1-6: its time range meets the time range of 2 read-line groups of 2 SessionEnd hook spans at trace:2-5; the read lines give no SessionEnd hook span that alone meets it with its new and close lines inside it`,
    )
  })

  test("describe a close-only hook after the run with an unbounded read-group start", () => {
    const unopened = [timed(3, "40.000000"), timed(10, "42.000000"), timed(9, "43.000000")]
    const lines = records(codexHome([fixtureRow(174)], unopened))
    expect(lines).toContain(
      '  SessionEnd hook: trace:3 close at 2026-12-20T04:38:43.000000Z, its group has no read new line, outcome "completed", timeout 3 s',
    )
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: run_session_end_hooks trace:1-2: its time range meets the time range, unbounded at its start, of the read-line group of SessionEnd hook close line trace:3, which has no read new line`,
    )
  })

  test("claim no covering read run group rather than no actual run span", () => {
    const unread = [debug("30.000000"), timed(10, "55.000000", "DEBUG")]
    const lines = records(codexHome([fixtureRow(174)], unread))
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: ${ROW_174}: no group of the trace's read run_session_end_hooks lines covers its time`,
    )
    expect(lines).toContain(
      "  run_session_end_hooks: not found: no group of the trace's read run_session_end_hooks lines meets this window",
    )
  })

  test("claim no read new line only of a close-only group", () => {
    const unopened = [debug("30.000000"), timed(10, "42.000000")]
    const lines = records(codexHome([fixtureRow(174)], unopened))
    expect(lines).toContain(
      "  run_session_end_hooks: trace:2 close at 2026-12-20T04:38:42.000000Z, its group has no read new line",
    )
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: ${ROW_174} is at or before run_session_end_hooks close line trace:2, whose group has no read new line`,
    )
  })

  test("scope a close-only diagnostic to its group after an already closed span", () => {
    const extra = [timed(3, "39.000000"), timed(10, "40.000000"), timed(10, "42.000000")]
    const lines = records(codexHome([fixtureRow(174)], extra))
    expect(lines).toContain(
      "  run_session_end_hooks: trace:3 close at 2026-12-20T04:38:42.000000Z, its group has no read new line",
    )
  })

  test("describe a chained overlap as a file-order group rather than simultaneous spans", () => {
    const chain = [
      timed(3, "38.000000"),
      timed(3, "39.000000"),
      timed(10, "40.000000"),
      timed(3, "41.000000"),
      timed(10, "42.000000"),
      timed(10, "43.000000"),
    ]
    const lines = records(codexHome([fixtureRow(174)], chain))
    expect(lines).toContain(
      "  run_session_end_hooks: trace:1 new at 2026-12-20T04:38:38.000000Z; 3 spans in this file-order read-line group: which new and close lines pair is not known",
    )
  })

  test("keep known pairings when two read groups share the row time", () => {
    const row = { ...fixtureRow(174), ts_nanos: 941_587_000 }
    const shared = [
      timed(3, "41.000000"),
      timed(10, "41.941587"),
      timed(3, "41.941587"),
      timed(10, "42.500000"),
    ]
    const lines = records(codexHome([row], shared))
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: logs row 174 at 2026-12-20T04:38:41.941587000Z lies in the time range of 2 read-line groups of 2 run_session_end_hooks spans at trace:1-4; more than one read-line group covers its time`,
    )
  })

  test("scope an open group's missing close to read lines", () => {
    const unclosed = [timed(3, "30.000000"), timed(10, "31.000000", "DEBUG")]
    const lines = records(codexHome([fixtureRow(174)], unclosed))
    expect(lines).toContain(
      "  run_session_end_hooks: trace:1 new at 2026-12-20T04:38:30.000000Z, no read close line in its group by 2026-12-20T04:38:52.037Z, 22037.000 ms after it",
    )
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: ${ROW_174} is at or after run_session_end_hooks new line trace:1, whose group has no read close line by 2026-12-20T04:38:52.037Z`,
    )
  })

  test("leave timed candidates out of an untimed refusal and retain both kinds in their diagnostic lists", () => {
    const both = [...trace, renamed(), debug("42.000000")]
    const lines = records(codexHome(rows, both), A, NEWER)
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: trace line 15 carries a SessionEnd indicator but no readable time, so it may be a run_session_end_hooks or SessionEnd hook line that cannot be placed in time, and no time join is unique`,
    )
    expect(lines).toContain(RENAMED)
    expect(lines).toContain(
      '  unreadable trace line: trace:16: new line of span "run_session_end_hooks" at level DEBUG, not TRACE',
    )
  })

  test("list every untimed candidate of both kinds in one plural refusal", () => {
    const both = [...trace, renamed(), fixtureLine(3).slice(0, -2)]
    const lines = records(codexHome(rows, both), A, NEWER)
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: trace lines 15, 16 carry a SessionEnd indicator but no readable time, so each may be a run_session_end_hooks or SessionEnd hook line that cannot be placed in time, and no time join is unique`,
    )
  })

  test("include only in-window candidates of both kinds at the exact time boundaries", () => {
    const edges = [
      ...trace,
      debug("36.936999"),
      renamed("52.037001"),
      debug("36.937000"),
      renamed("52.037000"),
    ]
    const lines = records(codexHome(rows, edges), A, NEWER)
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: trace lines 17, 18 carry a SessionEnd indicator and their own times lie in this window, but each is unreadable or not in the catalogue, so each may be a run_session_end_hooks or SessionEnd hook line`,
    )
  })

  test("list a group that ends at the window's start or starts at its end, and no group a microsecond outside it", () => {
    const edges = [
      timed(3, "34.000000"),
      timed(10, "36.936999"),
      timed(3, "35.000000"),
      timed(10, "36.937000"),
      timed(3, "52.037000"),
      timed(10, "53.000000"),
      timed(3, "52.037001"),
      timed(10, "54.000000"),
    ]
    const lines = records(codexHome([fixtureRow(174)], edges))
    expect(lines.filter((line) => line.startsWith("  run_session_end_hooks:"))).toEqual([
      "  run_session_end_hooks: trace:3 new at 2026-12-20T04:38:35.000000Z, trace:4 close at 2026-12-20T04:38:36.937000Z, paired by the read lines, 1937.000 ms",
      "  run_session_end_hooks: trace:5 new at 2026-12-20T04:38:52.037000Z, trace:6 close at 2026-12-20T04:38:53.000000Z, paired by the read lines, 963.000 ms",
    ])
  })

  test("state the thread-row bound in both absence sentences", () => {
    const filler = copies(fixtureRow(171), LOGS_ROW_LIMIT)
    const lines = records(
      codexHome([...filler, { ...fixtureRow(174), id: LOGS_ROW_LIMIT + 1 }], trace),
    )
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: the read logs have no row of thread ${A} written inside run_session_end_hooks in this window among ${THREAD_ROWS_READ}`,
    )
    expect(lines).toContain(
      `${INSIDE} not found: the read logs have no row of thread ${A} written inside run_session_end_hooks in this window among ${THREAD_ROWS_READ}`,
    )
    expect(lines).toContain(`${INSIDE} read from ${THREAD_ROWS_READ}`)
  })

  test("state the unload-row bound when a fractional-window match was not read", () => {
    const filler = copies(fixtureRow(170), LOGS_ROW_LIMIT, { ts: 1_797_741_516, ts_nanos: 1 })
    const logRows = [
      ...filler,
      { ...fixtureRow(170), id: LOGS_ROW_LIMIT + 1 },
      { ...fixtureRow(174), id: LOGS_ROW_LIMIT + 2 },
    ]
    const lines = records(codexHome(logRows, trace))
    expect(lines).toContain(
      `  unloaded: not found: the read logs have no row of codex_app_server::request_processors::thread_lifecycle "thread ${A} has no subscribers and is idle; shutting down" in this window among ${UNLOADS_READ}`,
    )
  })

  test("count further unloaded rows only in the bounded read", () => {
    const lines = records(codexHome(copies(fixtureRow(170), LOGS_ROW_LIMIT + 1), trace))
    expect(lines).toContain(
      `${unloaded(1)} (and ${LOGS_ROW_LIMIT - 1} more such read rows; read from ${UNLOADS_READ})`,
    )
  })

  test("count one further unloaded row, or two, when every such row was read", () => {
    const unload = (count: number) =>
      records(codexHome(copies(fixtureRow(170), count), trace)).find((line) =>
        line.startsWith("  unloaded:"),
      )
    expect(unload(2)).toBe(`${unloaded(1)} (and 1 more such row)`)
    expect(unload(3)).toBe(`${unloaded(1)} (and 2 more such rows)`)
  })

  test("count no further unloaded row, or one, of a bounded read", () => {
    const outside = { ts: 1_797_741_516, ts_nanos: 1 }
    const unload = (count: number) => {
      const logRows = [
        ...copies(fixtureRow(170), LOGS_ROW_LIMIT - count, outside),
        ...copies(fixtureRow(170), LOGS_ROW_LIMIT).slice(LOGS_ROW_LIMIT - count),
      ]
      return records(codexHome(logRows, trace)).find((line) => line.startsWith("  unloaded:"))
    }
    expect(unload(1)).toBe(
      `${unloaded(LOGS_ROW_LIMIT)} (no more such read rows; read from ${UNLOADS_READ})`,
    )
    expect(unload(2)).toBe(
      `${unloaded(LOGS_ROW_LIMIT - 1)} (and 1 more such read row; read from ${UNLOADS_READ})`,
    )
  })

  test("exclude a logs row nine hundred ninety-nine nanoseconds after the window", () => {
    const late = { ...fixtureRow(174), ts: 1_797_741_532, ts_nanos: 37_000_999 }
    const lines = records(codexHome([late], trace))
    expect(lines).toContain(
      `${ATTRIBUTION} not attributed: the logs have no row of thread ${A} written inside run_session_end_hooks in this window`,
    )
    expect(lines).toContain(
      `${INSIDE} not found: the logs have no row of thread ${A} written inside run_session_end_hooks in this window`,
    )
  })

  test("place a logs row against a run's close to the nanosecond", () => {
    const atClose = { ...fixtureRow(174), ts: 1_797_741_522, ts_nanos: 315_833_000 }
    expect(records(codexHome([atClose], trace))).toContain(
      `${ATTRIBUTION} logs row 174 at 2026-12-20T04:38:42.315833000Z lies in run_session_end_hooks trace:3-10 by the read lines, whose one read SessionEnd hook is trace:8-9: 371.390 ms, outcome "completed", timeout 3 s`,
    )
    const afterClose = { ...atClose, ts_nanos: 315_833_999 }
    expect(records(codexHome([afterClose], trace))).toContain(
      `${ATTRIBUTION} not attributed: logs row 174 at 2026-12-20T04:38:42.315833999Z: no group of the trace's read run_session_end_hooks lines covers its time`,
    )
  })

  test("place a trace line by its own time to the nanosecond", () => {
    const attributed = `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:3-10 by the read lines, whose one read SessionEnd hook is trace:8-9: 371.390 ms, outcome "completed", timeout 3 s`
    expect(records(codexHome(rows, [...trace, debug("52.037000001")]))).toContain(attributed)
    expect(records(codexHome(rows, [...trace, debug("52.037000000")]))).toContain(
      `${ATTRIBUTION} not attributed: trace line 15 carries a SessionEnd indicator and its own time lies in this window, but it is unreadable or not in the catalogue, so it may be a run_session_end_hooks or SessionEnd hook line`,
    )

    // Row 174 is at 41.941587635.
    const afterRow = [timed(3, "41.941587636"), timed(10, "42.000000")]
    expect(records(codexHome([fixtureRow(174)], afterRow))).toContain(
      `${ATTRIBUTION} not attributed: ${ROW_174}: no group of the trace's read run_session_end_hooks lines covers its time`,
    )
    const beforeRun = [
      timed(3, "40.000000001"),
      timed(8, "40.000000000"),
      timed(9, "41.000000"),
      timed(10, "42.000000"),
    ]
    expect(records(codexHome([fixtureRow(174)], beforeRun))).toContain(
      `${ATTRIBUTION} not attributed: run_session_end_hooks trace:1-4: its time range meets the time range of 1 read-line group of 1 SessionEnd hook span at trace:2-3; the read lines give no SessionEnd hook span that alone meets it with its new and close lines inside it`,
    )
  })

  test("describe unreadable hook fields without claiming they were not recorded", () => {
    const close = JSON.parse(fixtureLine(9))
    close.span["hook.command_outcome"] = 7
    close.span["hook.timeout_sec"] = "3"
    const hook = [fixtureLine(3), fixtureLine(8), JSON.stringify(close), fixtureLine(10)]
    const lines = records(codexHome([fixtureRow(174)], hook))
    expect(lines).toContain(
      "  SessionEnd hook: trace:2 new at 2026-12-20T04:38:41.944258Z, trace:3 close at 2026-12-20T04:38:42.315648Z, paired by the read lines, 371.390 ms, outcome not readable on this close line, timeout not readable on this line",
    )
  })

  test("limit the successful hook count to the read lines", () => {
    const unread = [
      timed(3, "30.000000"),
      timed(8, "31.000000", "DEBUG"),
      timed(9, "32.000000", "DEBUG"),
      fixtureLine(8),
      fixtureLine(9),
      timed(10, "43.000000"),
    ]
    const lines = records(codexHome([fixtureRow(174)], unread))
    expect(lines).toContain(
      `${ATTRIBUTION} ${ROW_174} lies in run_session_end_hooks trace:1-6 by the read lines, whose one read SessionEnd hook is trace:4-5: 371.390 ms, outcome "completed", timeout 3 s`,
    )
  })

  test("report no outcome read from a new line even when the group has outcome-bearing closes", () => {
    const hooks = [
      timed(3, "40.000000"),
      timed(8, "41.000000"),
      timed(8, "41.500000"),
      timed(9, "42.000000"),
      timed(9, "42.500000"),
      timed(10, "43.000000"),
    ]
    const lines = records(codexHome([fixtureRow(174)], hooks))
    expect(lines).toContain(
      "  SessionEnd hook: trace:2 new at 2026-12-20T04:38:41.000000Z; 2 spans in this file-order read-line group: which new and close lines pair is not known, outcome not read from a new line, timeout 3 s",
    )
  })

  test("state catalogue knowledge rather than claiming what an unknown target logs or declares", () => {
    const event = jsonLine("WARN", "some::target", "SessionEnd complete")
    const span = JSON.parse(timed(3, "41.000000"))
    span.target = "some::target"
    const unknown = [event, JSON.stringify(span), fixtureLine(3)]
    const lines = records(codexHome([fixtureRow(174)], unknown))
    expect(lines).toContain(
      '  unreadable trace line: trace:1: message "SessionEnd complete" at level WARN from target some::target is neither a new or close line nor an event in the catalogue',
    )
    expect(lines).toContain(
      '  unreadable trace line: trace:2: new line of span "run_session_end_hooks" from target some::target, whose target is not in the catalogue',
    )
  })

  test("count matching database directory entries without calling directories files", () => {
    const home = codexHome()
    for (const n of [3, 1, 5, 2, 6, 4]) mkdirSync(join(home, `logs_${n}.sqlite`))
    expect(records(home)[1]).toBe(
      `  logs: not read: 6 directory entries named logs_<n>.sqlite in ${home}, not 1: logs_1.sqlite, logs_2.sqlite, logs_3.sqlite, logs_4.sqlite, logs_5.sqlite, logs_6.sqlite`,
    )
  })

  test("name the field a line with a SessionEnd indicator lacks", () => {
    const base = JSON.parse(timed(3, "30.000000"))
    const start = JSON.parse(fixtureLine(2))
    const fields = [
      JSON.stringify({ ...base, target: undefined }),
      JSON.stringify({ ...base, level: 7 }),
      JSON.stringify({ ...base, fields: {} }),
      JSON.stringify({ ...base, span: {} }),
      JSON.stringify({ ...base, spans: "x" }),
      JSON.stringify({ ...start, spans: [{ name: "run_session_end_hooks" }] }),
    ]
    const lines = records(codexHome([fixtureRow(174)], fields))
    expect(lines.filter((line) => line.startsWith("  unreadable trace line:"))).toEqual([
      "  unreadable trace line: trace:1: has no readable target, and it carries a SessionEnd indicator",
      "  unreadable trace line: trace:2: has no readable level, and it carries a SessionEnd indicator",
      "  unreadable trace line: trace:3: has no readable message, and it carries a SessionEnd indicator",
      "  unreadable trace line: trace:4: has no span with a readable name, and it carries a SessionEnd indicator",
      "  unreadable trace line: trace:5: has no readable span list, and it carries a SessionEnd indicator",
      '  unreadable trace line: trace:6: new line of a codex.hooks.command span with hook.event_name "SessionStart" inside run_session_end_hooks',
    ])
    const run = {
      ...base,
      span: { name: "run_session_end_hooks", "hook.event_name": "SessionEnd" },
    }
    const late = JSON.stringify({ ...base, timestamp: "late" })
    const more = records(codexHome([fixtureRow(174)], [JSON.stringify(run), late]))
    expect(more.filter((line) => line.startsWith("  unreadable trace line:"))).toEqual([
      '  unreadable trace line: trace:1: new line of span "run_session_end_hooks" with hook.event_name SessionEnd',
      "  unreadable trace line: trace:2: run_session_end_hooks line has no readable timestamp",
    ])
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

  test("list six of seven of a kind and say that one more is not shown", () => {
    const marks = Array.from({ length: 7 }, (_, index) => `run_session_end_hooks cut ${index}`)
    const lines = records(codexHome(rows, [...trace, ...marks]))
    expect(lines.filter((line) => line.startsWith("  unreadable trace line:"))).toEqual([
      ...[15, 16, 17, 18, 19, 20].map((n) => `  unreadable trace line: trace:${n}: ${UNREADABLE}`),
      "  unreadable trace line: 1 more not shown",
    ])
  })

  test("say that a quote left out one character", () => {
    const row = {
      ...fixtureRow(174),
      feedback_log_body: `run_session_end_hooks: ${"x".repeat(178)}`,
    }
    const inside = records(codexHome([row], trace)).find((line) => line.startsWith(INSIDE))
    expect(inside).toBe(
      `${INSIDE} ${ROW_174}: WARN codex_models_manager::model_info "run_session_end_hooks: ${"x".repeat(177)}" (and 1 more character)`,
    )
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

  test("say that their bound left out one line", () => {
    const lines = Array.from({ length: 8 }, (_, index) => `${index}`.repeat(500))
    expect(boundedRecords(lines).split("\n")).toEqual([
      ...lines.slice(0, 7),
      "  cut: 1 more line of records not shown",
    ])
  })
})

describe("the failure dump of daemon.stderr.log", () => {
  // With no RUST_LOG Codex writes only ERROR events to daemon.stderr.log, in its plain form; the
  // hook trace's settings write them as JSON and add the two traced targets' events at every level.
  const flush = jsonLine(
    "WARN",
    "codex_core::hook_runtime",
    "failed to flush transcript before SessionEnd hook: x",
  )
  const error = (index: number) =>
    jsonLine(
      "ERROR",
      "codex_core::mcp_connection_manager",
      `MCP client for \`envoy\` failed ${index}`,
    )

  test("prints each line it printed with no RUST_LOG and no line the hook trace adds", () => {
    const plain = "2026-12-20T04:38:41.941188Z ERROR codex_core::session: a hook failed"
    const server = "envoy-channel: session deregistration failed — x"
    const hookError = jsonLine("ERROR", "codex_core::hook_runtime", "a SessionEnd hook failed")
    const lines = [
      fixtureLine(3),
      error(1),
      flush,
      plain,
      hookError,
      jsonLine("INFO", "codex_core::session", "ready"),
      "2026-12-20T04:38:41.941188Z WARN codex_rmcp_client: server exited",
      server,
      fixtureLine(9),
    ]
    expect(dumpedDaemonLines(lines)).toEqual([error(1), plain, hookError, server])
  })

  test("counts in its last twelve lines only lines it printed with no RUST_LOG", () => {
    const twelve = Array.from({ length: 12 }, (_, index) => error(index + 1))
    expect(dumpedDaemonLines([...twelve, fixtureLine(3), flush])).toEqual(twelve)
    const thirteen = [error(0), ...twelve]
    expect(dumpedDaemonLines([...thirteen, flush, fixtureLine(10)])).toEqual(twelve)
  })
})
