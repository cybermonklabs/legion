/**
 * Codex's own records of a thread's close, read from the Codex home of the app server that ran it:
 * the logs database (`logs_<n>.sqlite`) and the app server's trace (`daemon.stderr.log`, JSON lines
 * of the hook runtime and command runner, which daemon() in codex-shared-real.test.ts turns on).
 * A record is taken only where its own fields identify it (a span by its name and target, an event
 * by its target, level and message): a line that carries a SessionEnd mark and reads as no such
 * record is listed, as not in the catalogue where its target is one the catalogue holds and as
 * unreadable otherwise, never matched loosely and never passed over.
 */
import { Database } from "bun:sqlite"
import { closeSync, openSync, readdirSync, readSync } from "node:fs"
import { join } from "node:path"

// Codex prunes daemon.stderr.log once it passes 1 MiB, so this reads every live trace whole.
export const TRACE_READ_LIMIT = 2 * 1024 * 1024
export const RECORDS_LIMIT = 4096
const LINE_LIMIT = 600
const QUOTE_LIMIT = 200
const LIST_LIMIT = 6
const LOGS_ROW_LIMIT = 1000
// The app server writes the logs database while the records read it.
const LOGS_BUSY_MS = 2000

const RUN_TARGET = "codex_core::hook_runtime"
const COMMAND_TARGET = "codex_hooks::engine::command_runner"
const CONTEXT_TARGET = "codex_core::session::turn_context"
const RUN_SPAN = "run_session_end_hooks"
const COMMAND_SPAN = "codex.hooks.command"
const UNLOAD_TARGET = "codex_app_server::request_processors::thread_lifecycle"
const LOGS_DATABASE = /^logs_[0-9]+\.sqlite$/
// A logs row written inside a run_session_end_hooks span carries the span in its path.
const RUN_SPAN_PATH = /(?:^|:)run_session_end_hooks(?:\{[^}]*\})?:/
// Every span these targets declare in Codex 0.172.0's source (rust-v0.172.0, 3d86e43b:
// core/src/hook_runtime.rs, hooks/src/engine/command_runner.rs, core/src/session/turn_context.rs),
// each at level trace, so each new and close line of one is TRACE.
// check-codex-shared.sh runs other versions, which can log a line of these targets that this
// catalogue does not hold, so such a line is named with both versions.
const CATALOGUE_VERSION = "codex-cli 0.172.0"
const DECLARED_SPANS = new Map<string, readonly string[]>([
  [
    RUN_TARGET,
    [
      "run_pending_session_start_hooks",
      "run_turn_stop_hooks",
      RUN_SPAN,
      "run_legacy_after_agent_hook",
    ],
  ],
  [COMMAND_TARGET, [COMMAND_SPAN]],
  [CONTEXT_TARGET, ["turn_context.make", "turn_context.build"]],
])
// Every event those targets log, by target and level, with its message as the source writes it:
// an argument matches any text. command_runner.rs logs none.
const DECLARED_EVENTS = new Map<string, readonly RegExp[]>([
  [
    `${RUN_TARGET} WARN`,
    [
      /^failed to resolve parent transcript path for subagent hook$/,
      /^failed to flush transcript before SessionEnd hook: .*$/s,
      /^failed to flush transcript before Interrupt hook: .*$/s,
      /^after_agent hook failed; (?:aborting operation|continuing)$/,
    ],
  ],
  [
    `${CONTEXT_TARGET} WARN`,
    [
      /^Failed to identify shell snapshot sandbox: .*$/s,
      /^resolved web_search_mode is disallowed by requirements; keeping constrained value$/,
    ],
  ],
])
// A SessionEnd span's line carries its span name or event, or the target that writes it, so a line
// that lost or changed any one field still carries one of these, and is read, never passed over.
const INDICATORS = ["run_session_end_hooks", "SessionEnd", RUN_TARGET, COMMAND_TARGET]
const TRACE_OFF = `the trace has no line of ${RUN_TARGET} or ${COMMAND_TARGET}: that trace is off`
const COLUMNS = "id, ts, ts_nanos, level, target, feedback_log_body"
const UNLOADS_SQL = `SELECT ${COLUMNS} FROM logs WHERE target = ? AND feedback_log_body = ? AND ts BETWEEN ? AND ? ORDER BY id LIMIT ${LOGS_ROW_LIMIT}`
const THREAD_ROWS_SQL = `SELECT ${COLUMNS} FROM logs WHERE thread_id = ? AND ts BETWEEN ? AND ? ORDER BY id LIMIT ${LOGS_ROW_LIMIT}`
const TIMESTAMP = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?Z$/
const utf8 = new TextDecoder("utf-8", { fatal: true })

/** One thread's close: the Codex home of the app server that ran the thread, what `codex --version`
 *  prints for that app server's binary, and the test's clock in ms from just before the close to
 *  the end of the wait. */
export interface ThreadClose {
  readonly codexHome: string
  readonly codexVersion: string
  readonly thread: string
  readonly from: number
  readonly to: number
}

type Json = Readonly<Record<string, unknown>>
type Read<T> = { readonly value: T } | { readonly why: string }

interface SpanLine {
  /** Microseconds since the epoch, from the line's own timestamp. */
  readonly at: number
  readonly timestamp: string
  readonly message: "new" | "close"
  readonly span: Json
  readonly number: number
}

interface SpanGroup {
  readonly news: readonly SpanLine[]
  readonly closes: readonly SpanLine[]
  readonly single: boolean
  readonly first: number
  readonly last: number
}

type TraceLine =
  | { readonly kind: "run" | "command"; readonly line: SpanLine }
  | { readonly kind: "unreadable"; readonly why: string; readonly at: number | undefined }
  | { readonly kind: "uncatalogued"; readonly what: string; readonly at: number | undefined }
  | undefined

/** A trace line that may be a run_session_end_hooks or SessionEnd hook line that no rule reads. */
interface Unplaced {
  readonly number: number
  /** Microseconds since the epoch, from the line's own timestamp, where it has a readable one. */
  readonly at: number | undefined
}

/** A line of a target the catalogue holds, which the catalogue does not hold. */
interface Uncatalogued extends Unplaced {
  readonly what: string
}

interface Trace {
  readonly bytes: number
  readonly traced: boolean
  readonly runs: readonly SpanGroup[]
  readonly commands: readonly SpanGroup[]
  readonly unplaced: readonly Unplaced[]
  readonly unread: readonly string[]
  readonly uncatalogued: readonly Uncatalogued[]
}

interface LogRow {
  readonly id: number
  readonly ts: number
  readonly ts_nanos: number
  readonly level: string
  readonly target: string
  readonly feedback_log_body: string | null
}

interface Logs {
  readonly path: string
  readonly unloads: readonly LogRow[]
  readonly inside: readonly LogRow[]
  readonly limited: boolean
}

function isObject(value: unknown): value is Json {
  return typeof value === "object" && value !== null && !Array.isArray(value)
}

function reason(error: unknown): string {
  if (!(error instanceof Error)) return String(error)
  const code = "code" in error && typeof error.code === "string" ? error.code : undefined
  if (code === undefined || error.message.includes(code)) return error.message
  return `${code}: ${error.message}`
}

function micros(timestamp: string): number | undefined {
  const match = TIMESTAMP.exec(timestamp)
  const seconds = match === null ? Number.NaN : Date.parse(`${match[1]}Z`)
  if (match === null || Number.isNaN(seconds)) return undefined
  return seconds * 1000 + Number((match[2] ?? "").padEnd(6, "0").slice(0, 6))
}

/** A run_session_end_hooks or SessionEnd command span's new or close line, undefined for a line
 *  read as neither, or why the line cannot be read. A line with no indicator is neither; one with
 *  an indicator is neither only when it is exactly what its target writes for another declared
 *  span, or an event its target logs, by target, level and message. A span or event of a target
 *  the catalogue holds that the catalogue does not hold is uncatalogued. An unreadable or
 *  uncatalogued line carries its time where it has a readable one. */
function traceLine(bytes: Buffer, whole: boolean, number: number): TraceLine {
  if (!INDICATORS.some((mark) => bytes.includes(mark))) return undefined
  let at: number | undefined
  const unreadable = (why: string) => ({ kind: "unreadable", why, at }) as const
  let event: unknown
  try {
    event = JSON.parse(utf8.decode(bytes))
  } catch {
    event = undefined
  }
  if (!isObject(event)) {
    return unreadable("is not a readable trace event, and it carries a SessionEnd indicator")
  }
  const timestamp = event["timestamp"]
  at = typeof timestamp === "string" ? micros(timestamp) : undefined
  const target = event["target"]
  const level = event["level"]
  const fields = event["fields"]
  const message = isObject(fields) ? fields["message"] : undefined
  if (typeof target !== "string") {
    return unreadable("has no readable target, and it carries a SessionEnd indicator")
  }
  if (typeof level !== "string") {
    return unreadable("has no readable level, and it carries a SessionEnd indicator")
  }
  if (typeof message !== "string") {
    return unreadable("has no readable message, and it carries a SessionEnd indicator")
  }
  const uncatalogued = (what: string) => ({ kind: "uncatalogued", what, at }) as const
  const declared = DECLARED_SPANS.get(target)
  if (message !== "new" && message !== "close") {
    if (DECLARED_EVENTS.get(`${target} ${level}`)?.some((pattern) => pattern.test(message))) {
      return undefined
    }
    if (declared !== undefined) {
      return uncatalogued(`event ${JSON.stringify(message)} at level ${level} of target ${target}`)
    }
    return unreadable(
      `message ${JSON.stringify(message)} at level ${level} from target ${target} is neither a new or close line nor an event that target logs`,
    )
  }
  const span = event["span"]
  const spans = event["spans"]
  const name = isObject(span) ? span["name"] : undefined
  if (!isObject(span) || typeof name !== "string") {
    return unreadable("has no span with a readable name, and it carries a SessionEnd indicator")
  }
  if (
    !Array.isArray(spans) ||
    !spans.every((part) => isObject(part) && typeof part["name"] === "string")
  ) {
    return unreadable("has no readable span list, and it carries a SessionEnd indicator")
  }
  const hookEvent = span["hook.event_name"]
  if (declared !== undefined && !declared.includes(name)) {
    return uncatalogued(
      `${message} line of span ${JSON.stringify(name)} at level ${level} of target ${target}`,
    )
  }
  // A span's own new or close line is TRACE and comes from the target that declares the span, and
  // a command span sits in its event's run span: a SessionEnd command in run_session_end_hooks, no
  // other command there.
  if (level !== "TRACE") {
    return unreadable(
      `${message} line of span ${JSON.stringify(name)} at level ${level}, not TRACE`,
    )
  }
  if (declared === undefined) {
    return unreadable(
      `${message} line of span ${JSON.stringify(name)} from target ${target}, which does not declare it`,
    )
  }
  const run = name === RUN_SPAN
  const command = name === COMMAND_SPAN && hookEvent === "SessionEnd"
  const inRun = spans.some((part) => isObject(part) && part["name"] === RUN_SPAN)
  if (name === COMMAND_SPAN && (typeof hookEvent !== "string" || command !== inRun)) {
    return unreadable(
      `${message} line of a ${COMMAND_SPAN} span with hook.event_name ${JSON.stringify(hookEvent)} ${inRun ? "inside" : "outside"} ${RUN_SPAN}`,
    )
  }
  if (hookEvent === "SessionEnd" && !command) {
    return unreadable(
      `${message} line of span ${JSON.stringify(name)} with hook.event_name SessionEnd`,
    )
  }
  if (!run && !command) return undefined
  const kind = run ? RUN_SPAN : "SessionEnd hook"
  if (!whole) return unreadable(`${kind} line ends with no newline`)
  if (typeof timestamp !== "string" || at === undefined) {
    return unreadable(`${kind} line has no readable timestamp`)
  }
  return { kind: run ? "run" : "command", line: { at, timestamp, message, span, number } }
}

/** Spans from their new and close lines, in file order. The lines name no span instance, so a
 *  group runs from a new line with no such span open until none is open again, and only a group
 *  of one new and one close line pairs them. */
function spanGroups(lines: readonly SpanLine[]): SpanGroup[] {
  const groups: { news: SpanLine[]; closes: SpanLine[] }[] = []
  let current: { news: SpanLine[]; closes: SpanLine[] } | undefined
  let open = 0
  for (const line of lines) {
    if (current === undefined || open === 0) {
      current = { news: [], closes: [] }
      groups.push(current)
    }
    if (line.message === "new") {
      current.news.push(line)
      open += 1
    } else {
      current.closes.push(line)
      if (open > 0) open -= 1
    }
  }
  return groups.map(({ news, closes }) => {
    const lastClose = closes.at(-1)
    const ended = lastClose !== undefined && closes.length >= news.length
    return {
      news,
      closes,
      single: news.length === 1 && closes.length === 1,
      first: news[0]?.at ?? Number.NEGATIVE_INFINITY,
      last: ended ? lastClose.at : Number.POSITIVE_INFINITY,
    }
  })
}

function readBounded(path: string): Read<Buffer> {
  let descriptor: number | undefined
  try {
    descriptor = openSync(path, "r")
    const buffer = Buffer.alloc(TRACE_READ_LIMIT + 1)
    let length = 0
    let read = -1
    while (read !== 0 && length < buffer.length) {
      read = readSync(descriptor, buffer, length, buffer.length - length, length)
      length += read
    }
    if (length > TRACE_READ_LIMIT) {
      return { why: `it holds more than the ${TRACE_READ_LIMIT} bytes this reads` }
    }
    return { value: buffer.subarray(0, length) }
  } catch (error) {
    return { why: reason(error) }
  } finally {
    if (descriptor !== undefined) closeSync(descriptor)
  }
}

function readTrace(path: string): Read<Trace> {
  const read = readBounded(path)
  if ("why" in read) return read
  const bytes = read.value
  const lines: Buffer[] = []
  let start = 0
  let end = bytes.indexOf(10, start)
  while (end !== -1) {
    lines.push(bytes.subarray(start, end))
    start = end + 1
    end = bytes.indexOf(10, start)
  }
  lines.push(bytes.subarray(start))
  const found: { run: SpanLine[]; command: SpanLine[] } = { run: [], command: [] }
  const unplaced: Unplaced[] = []
  const unread: string[] = []
  const uncatalogued: Uncatalogued[] = []
  for (const [index, line] of lines.entries()) {
    const number = index + 1
    const event = line.length === 0 ? undefined : traceLine(line, number < lines.length, number)
    if (event === undefined) continue
    if (event.kind === "unreadable") {
      unplaced.push({ number, at: event.at })
      unread.push(`trace:${number}: ${event.why}`)
      continue
    }
    if (event.kind === "uncatalogued") {
      uncatalogued.push({ number, at: event.at, what: event.what })
      continue
    }
    found[event.kind].push(event.line)
    const { message, span } = event.line
    if (
      event.kind === "command" &&
      message === "close" &&
      typeof span["hook.command_outcome"] !== "string"
    ) {
      unread.push(
        `trace:${number}: SessionEnd hook close line has no readable hook.command_outcome`,
      )
    }
  }
  return {
    value: {
      bytes: bytes.length,
      traced: lines.some((line) => line.includes(RUN_TARGET) || line.includes(COMMAND_TARGET)),
      runs: spanGroups(found.run),
      commands: spanGroups(found.command),
      unplaced,
      unread,
      uncatalogued,
    },
  }
}

function unloadMessage(thread: string): string {
  return `thread ${thread} has no subscribers and is idle; shutting down`
}

function rowMicros(row: LogRow): number {
  return row.ts * 1_000_000 + Math.floor(row.ts_nanos / 1000)
}

function readLogs(close: ThreadClose): Read<Logs> {
  let path: string | undefined
  let database: Database | undefined
  try {
    const names = readdirSync(close.codexHome).filter((name) => LOGS_DATABASE.test(name))
    const [name] = names
    if (name === undefined || names.length > 1) {
      const found = names.length > 0 ? `: ${names.join(", ")}` : ""
      return { why: `${names.length} logs_<n>.sqlite files in ${close.codexHome}, not 1${found}` }
    }
    path = join(close.codexHome, name)
    database = new Database(path, { readonly: true })
    database.run(`PRAGMA busy_timeout = ${LOGS_BUSY_MS}`)
    const low = Math.floor(close.from / 1000)
    const high = Math.floor(close.to / 1000)
    const unloadQuery = database.query<LogRow, [string, string, number, number]>(UNLOADS_SQL)
    const unloads = unloadQuery.all(UNLOAD_TARGET, unloadMessage(close.thread), low, high)
    const rowQuery = database.query<LogRow, [string, number, number]>(THREAD_ROWS_SQL)
    const rows = rowQuery.all(close.thread, low, high)
    const within = (row: LogRow) => {
      const at = rowMicros(row)
      return close.from * 1000 <= at && at <= close.to * 1000
    }
    const inside = rows.filter((row) => RUN_SPAN_PATH.test(row.feedback_log_body ?? ""))
    return {
      value: {
        path,
        unloads: unloads.filter(within),
        inside: inside.filter(within),
        limited: rows.length === LOGS_ROW_LIMIT,
      },
    }
  } catch (error) {
    return { why: path === undefined ? reason(error) : `${path}: ${reason(error)}` }
  } finally {
    database?.close()
  }
}

function iso(ms: number): string {
  return new Date(ms).toISOString()
}

function rowTime(row: LogRow): string {
  const second = new Date(row.ts * 1000).toISOString().slice(0, 19)
  return `${second}.${String(row.ts_nanos).padStart(9, "0")}Z`
}

function quote(text: string): string {
  const quoted = JSON.stringify(text.slice(0, QUOTE_LIMIT))
  if (text.length <= QUOTE_LIMIT) return quoted
  return `${quoted} (and ${text.length - QUOTE_LIMIT} more characters)`
}

function rowText(row: LogRow): string {
  return `logs row ${row.id} at ${rowTime(row)}: ${row.level} ${row.target} ${quote(row.feedback_log_body ?? "")}`
}

function milliseconds(micro: number): string {
  return (micro / 1000).toFixed(3)
}

function spanCount(groups: readonly SpanGroup[]): number {
  return groups.reduce((sum, group) => sum + Math.max(group.news.length, group.closes.length), 0)
}

/** A SessionEnd hook's own fields: the outcome Codex records on its close line, and its timeout. */
function hookFields(line: SpanLine): string {
  const outcome = line.span["hook.command_outcome"]
  const timeout = line.span["hook.timeout_sec"]
  const recorded = line.message === "close" && typeof outcome === "string"
  const said = recorded ? `outcome ${JSON.stringify(outcome)}` : "outcome not recorded"
  const limit = typeof timeout === "number" ? `timeout ${timeout} s` : "timeout not recorded"
  return `${said}, ${limit}`
}

function spanText(group: SpanGroup, to: number, hook: boolean): string[] {
  const fields = (line: SpanLine) => (hook ? `, ${hookFields(line)}` : "")
  const [opened] = group.news
  const [closed] = group.closes
  if (group.single && opened !== undefined && closed !== undefined) {
    return [
      `trace:${opened.number} new at ${opened.timestamp}, trace:${closed.number} close at ${closed.timestamp}, ${milliseconds(closed.at - opened.at)} ms${fields(closed)}`,
    ]
  }
  if (opened !== undefined && group.news.length === 1 && closed === undefined) {
    return [
      `trace:${opened.number} new at ${opened.timestamp}, no close line by ${iso(to)}, ${milliseconds(to * 1000 - opened.at)} ms after it${fields(opened)}`,
    ]
  }
  if (closed !== undefined && group.closes.length === 1 && opened === undefined) {
    return [
      `trace:${closed.number} close at ${closed.timestamp}, no new line before it in the trace${fields(closed)}`,
    ]
  }
  const overlap = `${spanCount([group])} spans overlap: which lines pair is not known`
  const rest = (line: SpanLine) => `${line.timestamp}; ${overlap}${fields(line)}`
  return [
    ...group.news.map((line) => `trace:${line.number} new at ${rest(line)}`),
    ...group.closes.map((line) => `trace:${line.number} close at ${rest(line)}`),
  ]
}

function listed(label: string, entries: readonly string[], none: string): string[] {
  if (entries.length === 0) return [`  ${label}: ${none}`]
  const shown = entries.slice(0, LIST_LIMIT).map((entry) => `  ${label}: ${entry}`)
  if (entries.length > LIST_LIMIT) {
    shown.push(`  ${label}: ${entries.length - LIST_LIMIT} more not shown`)
  }
  return shown
}

function spanItems(trace: Read<Trace>, close: ThreadClose, hook: boolean): string[] {
  const label = hook ? "SessionEnd hook" : RUN_SPAN
  if ("why" in trace) return [`  ${label}: not known: the trace was not read`]
  if (!trace.value.traced) return [`  ${label}: not recorded: ${TRACE_OFF}`]
  const from = close.from * 1000
  const to = close.to * 1000
  const groups = hook ? trace.value.commands : trace.value.runs
  const shown = groups.filter((group) => group.first <= to && group.last >= from)
  return listed(
    label,
    shown.flatMap((group) => spanText(group, close.to, hook)),
    `not found: the trace has no ${label} line in this window`,
  )
}

/** Which run_session_end_hooks span and SessionEnd hook are this close's: the span that contains
 *  the thread's logs row written inside one, when it is one span with a new and a close line and
 *  holds one such hook. The trace and the logs are stamped by one clock, the app server's. */
function attribution(logs: Read<Logs>, trace: Read<Trace>, close: ThreadClose): string {
  if ("why" in logs) return "not attributed: the logs database was not read"
  const row = logs.value.inside[0]
  if (row === undefined) {
    return `not attributed: the logs have no row of thread ${close.thread} written inside ${RUN_SPAN} in this window`
  }
  if ("why" in trace) return "not attributed: the trace was not read"
  const { traced, runs, commands, unplaced, uncatalogued } = trace.value
  if (!traced) return `not attributed: ${TRACE_OFF}`
  // A line with no readable time may be a span that contains the row or the hook.
  const untimed = unplaced.filter((line) => line.at === undefined)
  if (untimed.length > 0) {
    return `not attributed: trace lines ${untimed.map(({ number }) => number).join(", ")} may be ${RUN_SPAN} or SessionEnd hook lines but cannot be placed in time, so no time join is unique`
  }
  // A timed line that no rule reads, or that the catalogue does not hold, may be this close's
  // span or hook, but only where it lies in this close's window.
  const start = close.from * 1000
  const end = close.to * 1000
  const inWindow = (line: Unplaced) => line.at !== undefined && start <= line.at && line.at <= end
  const unreadableHere = unplaced.filter(inWindow)
  if (unreadableHere.length > 0) {
    return `not attributed: trace lines ${unreadableHere.map(({ number }) => number).join(", ")} in this window are unreadable (see the unreadable trace lines), and each may be a ${RUN_SPAN} or SessionEnd hook line`
  }
  const touching = uncatalogued.filter((line) => line.at === undefined || inWindow(line))
  if (touching.length > 0) {
    const numbers = touching.map((line) =>
      line.at === undefined ? `${line.number} (which has no readable timestamp)` : `${line.number}`,
    )
    return `not attributed: trace lines ${numbers.join(", ")} in this window are of a target the catalogue of ${CATALOGUE_VERSION} holds but not in that catalogue, and the app server runs ${close.codexVersion}: each may be a ${RUN_SPAN} or SessionEnd hook line the catalogue does not name`
  }
  const at = rowMicros(row)
  const where = `logs row ${row.id} at ${rowTime(row)}`
  const containing = runs.filter((group) => group.first <= at && at <= group.last)
  const [run] = containing
  const [runNew] = run?.news ?? []
  const [runClose] = run?.closes ?? []
  if (containing.length === 1 && run?.news.length === 1 && runNew !== undefined && !runClose) {
    return `not attributed: ${where} lies in ${RUN_SPAN} trace:${runNew.number}, which has no close line by ${iso(close.to)}`
  }
  if (containing.length !== 1 || !run?.single || runNew === undefined || runClose === undefined) {
    return `not attributed: ${where} lies in ${spanCount(containing)} ${RUN_SPAN} spans, not in one span with a new and a close line`
  }
  const span = `${RUN_SPAN} trace:${runNew.number}-${runClose.number}`
  const inside = commands.filter((group) => group.first <= run.last && group.last >= run.first)
  const [command] = inside
  const [opened] = command?.news ?? []
  const [closed] = command?.closes ?? []
  if (
    inside.length !== 1 ||
    !command?.single ||
    opened === undefined ||
    closed === undefined ||
    opened.at < runNew.at ||
    closed.at > runClose.at
  ) {
    return `not attributed: ${span} holds ${spanCount(inside)} SessionEnd hook spans, not one with a new and a close line inside it`
  }
  if (typeof closed.span["hook.command_outcome"] !== "string") {
    return `not attributed: the SessionEnd hook's close line trace:${closed.number} has no readable hook.command_outcome`
  }
  const duration = milliseconds(closed.at - opened.at)
  return `${where} lies in ${span}, whose one SessionEnd hook is trace:${opened.number}-${closed.number}: ${duration} ms, ${hookFields(closed)}`
}

function recordLines(close: ThreadClose): string[] {
  const { codexHome, thread } = close
  const logs = readLogs(close)
  const tracePath = join(codexHome, "app-server-daemon", "daemon.stderr.log")
  const trace = readTrace(tracePath)
  const lines = [
    `Codex's records of thread ${thread}'s close, ${iso(close.from)} to ${iso(close.to)}:`,
    "why" in logs ? `  logs: not read: ${logs.why}` : `  logs: ${logs.value.path}`,
    "why" in trace
      ? `  trace: not read: ${tracePath}: ${trace.why}`
      : `  trace: ${tracePath}, ${trace.value.bytes} bytes`,
  ]
  if ("why" in logs) {
    lines.push("  unloaded: not known: the logs database was not read")
  } else {
    const [unload, ...more] = logs.value.unloads
    const others = more.length > 0 ? ` (and ${more.length} more such rows)` : ""
    lines.push(
      unload === undefined
        ? `  unloaded: not found: the logs have no row of ${UNLOAD_TARGET} ${quote(unloadMessage(thread))} in this window`
        : `  unloaded: ${rowText(unload)}${others}`,
    )
  }
  lines.push(...spanItems(trace, close, false))
  lines.push(...spanItems(trace, close, true))
  lines.push(`  this close's hook run: ${attribution(logs, trace, close)}`)
  const inside = `rows inside ${RUN_SPAN}`
  if ("why" in logs) {
    lines.push(`  ${inside}: not known: the logs database was not read`)
  } else {
    lines.push(
      ...listed(
        inside,
        logs.value.inside.map(rowText),
        `not found: the logs have no row of thread ${thread} written inside ${RUN_SPAN} in this window`,
      ),
    )
    if (logs.value.limited) {
      lines.push(`  ${inside}: read from the first ${LOGS_ROW_LIMIT} rows of the thread alone`)
    }
  }
  if (!("why" in trace) && trace.value.unread.length > 0) {
    lines.push(...listed("unreadable trace line", trace.value.unread, ""))
  }
  if (!("why" in trace) && trace.value.uncatalogued.length > 0) {
    const versions = `which the catalogue of ${CATALOGUE_VERSION} does not hold; the app server runs ${close.codexVersion}`
    const entries = trace.value.uncatalogued.map(
      ({ number, what }) => `trace:${number}: ${what}, ${versions}`,
    )
    lines.push(...listed("trace line not in the catalogue", entries, ""))
  }
  return lines
}

/** At most RECORDS_LIMIT characters: whole lines, each cut at LINE_LIMIT, then one line that says
 *  how many lines were left out. */
function bounded(lines: readonly string[]): string {
  const kept: string[] = []
  let size = 0
  for (const [index, whole] of lines.entries()) {
    const line = whole.length > LINE_LIMIT ? `${whole.slice(0, LINE_LIMIT)} (cut)` : whole
    if (size + line.length + 1 > RECORDS_LIMIT - 100) {
      kept.push(`  cut: ${lines.length - index} more lines of records not shown`)
      break
    }
    kept.push(line)
    size += line.length + 1
  }
  return kept.join("\n")
}

/**
 * Codex's own records of one thread's close, for the message of a SessionEnd wait that timed out:
 * whether the app server unloaded the thread, its run_session_end_hooks span and SessionEnd hook
 * (start, end, outcome, duration and timeout), which of those are this close's, and the thread's
 * logs rows inside that span. Each record names its source, a logs row id or a trace line; a record
 * neither source holds says so, and a source it cannot read says why. Never throws.
 */
export function sessionEndRecords(close: ThreadClose): string {
  try {
    return bounded(recordLines(close))
  } catch (error) {
    const why = reason(error)
    return bounded([`Codex's records of thread ${close.thread}'s close: not read: ${why}`])
  }
}

/** Whether the failure dump prints a daemon.stderr.log line: one that names the plugin's server, a
 *  hook or an error, as without the hook trace, less that trace's TRACE lines, whose SessionEnd
 *  records the wait's own message gives. */
export function dumpedDaemonLine(line: string): boolean {
  if (!/envoy-channel|hook|ERROR/.test(line)) return false
  try {
    const event: unknown = JSON.parse(line)
    return !(isObject(event) && event["level"] === "TRACE")
  } catch {
    return true
  }
}
