/**
 * Codex's own records of a thread's close, read from the Codex home of the app server that ran it:
 * the logs database (`logs_<n>.sqlite`) and the app server's trace (`daemon.stderr.log`, JSON lines
 * of the hook runtime and command runner, which daemon() in codex-shared-real.test.ts turns on).
 * A record is taken only where its own fields identify it (a span by its name and target, an event
 * by its target, level and message): a line that carries a SessionEnd mark and reads as no such
 * record is listed, as not in the catalogue where its target is one the catalogue holds and as
 * unreadable otherwise, never matched loosely and never passed over.
 * It also picks which daemon.stderr.log lines the failure dump in codex-shared-real.test.ts
 * prints: the last 12 (DUMP_LINES) of those it would print with no RUST_LOG.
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
export const LOGS_ROW_LIMIT = 1000
// The app server writes the logs database while the records read it.
const LOGS_BUSY_MS = 2000
const DUMP_LINES = 12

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
const NO_TARGET_LINE = `the trace has no line that names ${RUN_TARGET} or ${COMMAND_TARGET}`
const COLUMNS = "id, ts, ts_nanos, level, target, feedback_log_body"
const UNLOADS_SQL = `SELECT ${COLUMNS} FROM logs WHERE target = ? AND feedback_log_body = ? AND ts BETWEEN ? AND ? ORDER BY id LIMIT ${LOGS_ROW_LIMIT}`
const UNLOADS_READ = `the first ${LOGS_ROW_LIMIT} rows matching that target and message by id in the window's whole seconds`
const THREAD_ROWS_SQL = `SELECT ${COLUMNS} FROM logs WHERE thread_id = ? AND ts BETWEEN ? AND ? ORDER BY id LIMIT ${LOGS_ROW_LIMIT}`
const THREAD_ROWS_READ = `the first ${LOGS_ROW_LIMIT} rows of this thread by id in the window's whole seconds`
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
  /** Nanoseconds since the epoch, from the line's own timestamp. */
  readonly at: bigint
  readonly timestamp: string
  readonly message: "new" | "close"
  readonly span: Json
  readonly number: number
}

interface SpanGroup {
  readonly news: readonly SpanLine[]
  readonly closes: readonly SpanLine[]
  readonly single: boolean
  /** The first new line's time, undefined for a group with no read new line. */
  readonly first: bigint | undefined
  /** The last close line's time, undefined for a group whose new lines outnumber its close lines. */
  readonly last: bigint | undefined
}

type TraceLine =
  | { readonly kind: "run" | "command"; readonly line: SpanLine }
  | { readonly kind: "unreadable"; readonly why: string; readonly at: bigint | undefined }
  | { readonly kind: "uncatalogued"; readonly what: string; readonly at: bigint | undefined }
  | undefined

/** A trace line that may be a run_session_end_hooks or SessionEnd hook line that no rule reads. */
interface Unplaced {
  readonly number: number
  /** Nanoseconds since the epoch, from the line's own timestamp, where it has a readable one. */
  readonly at: bigint | undefined
}

interface Trace {
  readonly bytes: number
  readonly traced: boolean
  readonly runs: readonly SpanGroup[]
  readonly commands: readonly SpanGroup[]
  readonly unplaced: readonly Unplaced[]
  readonly unread: readonly string[]
  readonly uncatalogued: readonly string[]
  readonly missingOutcomes: readonly string[]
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
  readonly unloadsLimited: boolean
  readonly rowsLimited: boolean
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

/** A timestamp's time to the nanosecond, as precise as its own fraction gives it. */
function timestampNanos(timestamp: string): bigint | undefined {
  const match = TIMESTAMP.exec(timestamp)
  const ms = match === null ? Number.NaN : Date.parse(`${match[1]}Z`)
  if (match === null || Number.isNaN(ms)) return undefined
  return BigInt(ms) * 1_000_000n + BigInt((match[2] ?? "").padEnd(9, "0"))
}

function msNanos(ms: number): bigint {
  return BigInt(ms) * 1_000_000n
}

/** Whether `at` lies in the close's window, both ends included. */
function inWindow(close: ThreadClose, at: bigint): boolean {
  return msNanos(close.from) <= at && at <= msNanos(close.to)
}

/** A run_session_end_hooks or SessionEnd command span's new or close line, undefined for a line
 *  read as neither, or why the line cannot be read. A line with no indicator is neither; one with
 *  an indicator is neither only when it is exactly what its target writes for another declared
 *  span, or an event its target logs, by target, level and message. A span or event of a target
 *  the catalogue holds that the catalogue does not hold is uncatalogued. An unreadable or
 *  uncatalogued line carries its time where it has a readable one. */
function traceLine(bytes: Buffer, whole: boolean, number: number): TraceLine {
  if (!INDICATORS.some((mark) => bytes.includes(mark))) return undefined
  let at: bigint | undefined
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
  at = typeof timestamp === "string" ? timestampNanos(timestamp) : undefined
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
      `message ${JSON.stringify(message)} at level ${level} from target ${target} is neither a new or close line nor an event in the catalogue`,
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
      `${message} line of span ${JSON.stringify(name)} from target ${target}, whose target is not in the catalogue`,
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
      first: news[0]?.at,
      last: ended ? lastClose.at : undefined,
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
  const uncatalogued: string[] = []
  const missingOutcomes: string[] = []
  for (const [index, line] of lines.entries()) {
    const number = index + 1
    const event = line.length === 0 ? undefined : traceLine(line, number < lines.length, number)
    if (event === undefined) continue
    if (event.kind === "unreadable" || event.kind === "uncatalogued") {
      unplaced.push({ number, at: event.at })
      if (event.kind === "unreadable") {
        unread.push(`trace:${number}: ${event.why}`)
      } else {
        uncatalogued.push(`trace:${number}: ${event.what}`)
      }
      continue
    }
    found[event.kind].push(event.line)
    const { message, span } = event.line
    if (
      event.kind === "command" &&
      message === "close" &&
      typeof span["hook.command_outcome"] !== "string"
    ) {
      missingOutcomes.push(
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
      missingOutcomes,
    },
  }
}

function unloadMessage(thread: string): string {
  return `thread ${thread} has no subscribers and is idle; shutting down`
}

function rowNanos(row: LogRow): bigint {
  return BigInt(row.ts) * 1_000_000_000n + BigInt(row.ts_nanos)
}

/** Whether the group's time range meets `[low, high]`, both ends included: a group with no read
 *  new line meets every time before its close line, and one with no read end every time after
 *  its first new line. A group covers a time it meets as `[time, time]`. */
function meets(group: SpanGroup, low: bigint, high: bigint): boolean {
  return (
    (group.first === undefined || group.first <= high) &&
    (group.last === undefined || group.last >= low)
  )
}

function readLogs(close: ThreadClose): Read<Logs> {
  let path: string | undefined
  let database: Database | undefined
  try {
    const names = readdirSync(close.codexHome)
      .filter((name) => LOGS_DATABASE.test(name))
      .sort()
    const [name] = names
    if (name === undefined || names.length > 1) {
      const found = names.length > 0 ? `: ${names.join(", ")}` : ""
      return {
        why: `${names.length} directory entries named logs_<n>.sqlite in ${close.codexHome}, not 1${found}`,
      }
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
    const within = (row: LogRow) => inWindow(close, rowNanos(row))
    const inside = rows.filter((row) => RUN_SPAN_PATH.test(row.feedback_log_body ?? ""))
    return {
      value: {
        path,
        unloads: unloads.filter(within),
        inside: inside.filter(within),
        unloadsLimited: unloads.length === LOGS_ROW_LIMIT,
        rowsLimited: rows.length === LOGS_ROW_LIMIT,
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
  const more = text.length - QUOTE_LIMIT
  if (more <= 0) return quoted
  return `${quoted} (and ${more} more character${more === 1 ? "" : "s"})`
}

function rowText(row: LogRow): string {
  return `logs row ${row.id} at ${rowTime(row)}: ${row.level} ${row.target} ${quote(row.feedback_log_body ?? "")}`
}

function milliseconds(nanos: bigint): string {
  return (Number(nanos) / 1e6).toFixed(3)
}

function spanCount(groups: readonly SpanGroup[]): number {
  return groups.reduce((sum, group) => sum + Math.max(group.news.length, group.closes.length), 0)
}

/** The first and last trace line numbers of `groups`' read lines. */
function lineRange(groups: readonly SpanGroup[]): string {
  const lines = groups.flatMap((group) => [...group.news, ...group.closes])
  const numbers = lines.map(({ number }) => number)
  const low = Math.min(...numbers)
  const high = Math.max(...numbers)
  return low === high ? `trace:${low}` : `trace:${low}-${high}`
}

/** `groups`' time range as their read lines give it. A group whose new lines outnumber its close
 *  lines has no read end, and the lines name no span instance, so the range is the groups', not
 *  any one span's. No caller passes a group with no read new line: runRefusal and hookRefusal
 *  name such a group by its close line first. */
function groupRange(groups: readonly SpanGroup[], name: string): string {
  const count = spanCount(groups)
  const read = `${groups.length} read-line group${groups.length === 1 ? "" : "s"}`
  const spans = `${count} ${name} span${count === 1 ? "" : "s"}`
  const open = groups.some((group) => group.last === undefined)
  return `the time range of ${read} of ${spans} at ${lineRange(groups)}${open ? ", unbounded at its end" : ""}`
}

/** A SessionEnd hook's outcome as one of its lines gives it: Codex records it on the close line. */
function outcomeText(line: SpanLine): string {
  const outcome = line.span["hook.command_outcome"]
  if (line.message === "new") return "outcome not read from a new line"
  if (typeof outcome !== "string") return "outcome not readable on this close line"
  return `outcome ${JSON.stringify(outcome)}`
}

/** A SessionEnd hook's own fields: the outcome Codex records on its close line, and its timeout. */
function hookFields(line: SpanLine): string {
  const timeout = line.span["hook.timeout_sec"]
  const limit =
    typeof timeout === "number" ? `timeout ${timeout} s` : "timeout not readable on this line"
  return `${outcomeText(line)}, ${limit}`
}

function spanText(group: SpanGroup, to: number, hook: boolean): string[] {
  const fields = (line: SpanLine) => (hook ? `, ${hookFields(line)}` : "")
  const [opened] = group.news
  const [closed] = group.closes
  if (group.single && opened !== undefined && closed !== undefined) {
    return [
      `trace:${opened.number} new at ${opened.timestamp}, trace:${closed.number} close at ${closed.timestamp}, paired by the read lines, ${milliseconds(closed.at - opened.at)} ms${fields(closed)}`,
    ]
  }
  if (opened !== undefined && group.news.length === 1 && closed === undefined) {
    return [
      `trace:${opened.number} new at ${opened.timestamp}, no read close line in its group by ${iso(to)}, ${milliseconds(msNanos(to) - opened.at)} ms after it${fields(opened)}`,
    ]
  }
  if (closed !== undefined && group.closes.length === 1 && opened === undefined) {
    return [
      `trace:${closed.number} close at ${closed.timestamp}, its group has no read new line${fields(closed)}`,
    ]
  }
  const members = `${spanCount([group])} spans in this file-order read-line group: which new and close lines pair is not known`
  const rest = (line: SpanLine) => `${line.timestamp}; ${members}${fields(line)}`
  return [
    ...group.news.map((line) => `trace:${line.number} new at ${rest(line)}`),
    ...group.closes.map((line) => `trace:${line.number} close at ${rest(line)}`),
  ]
}

function listed(label: string, entries: readonly string[], none?: string): string[] {
  if (entries.length === 0) return none === undefined ? [] : [`  ${label}: ${none}`]
  const shown = entries.slice(0, LIST_LIMIT).map((entry) => `  ${label}: ${entry}`)
  if (entries.length > LIST_LIMIT) {
    shown.push(`  ${label}: ${entries.length - LIST_LIMIT} more not shown`)
  }
  return shown
}

function spanItems(trace: Read<Trace>, close: ThreadClose, hook: boolean): string[] {
  const label = hook ? "SessionEnd hook" : RUN_SPAN
  if ("why" in trace) return [`  ${label}: not known: the trace was not read`]
  if (!trace.value.traced) return [`  ${label}: not recorded: ${NO_TARGET_LINE}`]
  const groups = hook ? trace.value.commands : trace.value.runs
  const shown = groups.filter((group) => meets(group, msNanos(close.from), msNanos(close.to)))
  return listed(
    label,
    shown.flatMap((group) => spanText(group, close.to, hook)),
    `not found: no group of the trace's read ${label} lines meets this window`,
  )
}

/** That the logs read hold no row of `what` in the window, with the bound of the read where its
 *  query stopped at it. */
function absent(what: string, limited: boolean, read: string): string {
  const none = `no row of ${what} in this window`
  return limited ? `the read logs have ${none} among ${read}` : `the logs have ${none}`
}

function noInsideRow(logs: Logs, thread: string): string {
  return absent(`thread ${thread} written inside ${RUN_SPAN}`, logs.rowsLimited, THREAD_ROWS_READ)
}

/** `trace line <n> carries a SessionEnd indicator`, or `trace lines <a>, <b> carry` it, with the
 *  pronoun that names one of them. */
function candidates(lines: readonly Unplaced[]): {
  readonly subject: string
  readonly each: string
} {
  const numbers = lines.map(({ number }) => number).join(", ")
  const one = lines.length === 1
  return {
    subject: `trace line${one ? "" : "s"} ${numbers} ${one ? "carries" : "carry"} a SessionEnd indicator`,
    each: one ? "it" : "each",
  }
}

/** Why the read run groups that cover a row's time give it no one span with a new and a close
 *  line. */
function runRefusal(containing: readonly SpanGroup[], where: string, to: number): string {
  const [group] = containing
  if (group === undefined) {
    return `${where}: no group of the trace's read ${RUN_SPAN} lines covers its time`
  }
  const [opened] = group.news
  const [closed] = group.closes
  if (containing.length === 1 && group.news.length === 1 && opened && !closed) {
    return `${where} is at or after ${RUN_SPAN} new line trace:${opened.number}, whose group has no read close line by ${iso(to)}`
  }
  const [orphan] = containing.find((candidate) => candidate.news.length === 0)?.closes ?? []
  if (orphan !== undefined) {
    return `${where} is at or before ${RUN_SPAN} close line trace:${orphan.number}, whose group has no read new line`
  }
  const tail =
    containing.length === 1
      ? "their read lines do not say which new and close lines pair"
      : "more than one read-line group covers its time"
  return `${where} lies in ${groupRange(containing, RUN_SPAN)}; ${tail}`
}

/** Why the read hook groups that meet a run's time range give it no one hook with a new and a
 *  close line inside that range. */
function hookRefusal(meeting: readonly SpanGroup[], span: string): string {
  if (meeting.length === 0) {
    return `${span}: no group of the trace's read SessionEnd hook lines meets its time range`
  }
  const [unopened] = meeting.find((group) => group.news.length === 0)?.closes ?? []
  if (unopened !== undefined) {
    return `${span}: its time range meets the time range, unbounded at its start, of the read-line group of SessionEnd hook close line trace:${unopened.number}, which has no read new line`
  }
  const tail =
    meeting.length === 1
      ? "the read lines give no SessionEnd hook span that alone meets it with its new and close lines inside it"
      : "more than one read-line group meets it"
  return `${span}: its time range meets ${groupRange(meeting, "SessionEnd hook")}; ${tail}`
}

/** Which run_session_end_hooks span and SessionEnd hook are this close's, by the read lines: the
 *  span of the one read-line group that covers the thread's logs row written inside one, when that
 *  group is one new and one close line, and the one hook group that meets that span's time range,
 *  when it is one new and one close line inside it. The trace and the logs are stamped by one
 *  clock, the app server's. */
function attribution(logs: Read<Logs>, trace: Read<Trace>, close: ThreadClose): string {
  if ("why" in logs) return "not attributed: the logs database was not read"
  const row = logs.value.inside[0]
  if (row === undefined) return `not attributed: ${noInsideRow(logs.value, close.thread)}`
  if ("why" in trace) return "not attributed: the trace was not read"
  const { traced, runs, commands, unplaced } = trace.value
  const where = `logs row ${row.id} at ${rowTime(row)}`
  if (!traced) {
    return `not attributed: ${NO_TARGET_LINE}, though ${where} was written inside ${RUN_SPAN}`
  }
  // A line with no readable time may be a span that contains the row or the hook.
  const untimed = unplaced.filter((line) => line.at === undefined)
  if (untimed.length > 0) {
    const { subject, each } = candidates(untimed)
    return `not attributed: ${subject} but no readable time, so ${each} may be a ${RUN_SPAN} or SessionEnd hook line that cannot be placed in time, and no time join is unique`
  }
  // Only a timed line inside the window may be this close's own span or hook line. One outside it
  // can still be a span line that would change how the read lines group, so every sentence below
  // claims only what the read lines give.
  const here = unplaced.filter((line) => line.at !== undefined && inWindow(close, line.at))
  if (here.length > 0) {
    const { subject, each } = candidates(here)
    const times = here.length === 1 ? "its own time lies" : "their own times lie"
    return `not attributed: ${subject} and ${times} in this window, but ${each} is unreadable or not in the catalogue, so ${each} may be a ${RUN_SPAN} or SessionEnd hook line`
  }
  const at = rowNanos(row)
  const containing = runs.filter((group) => meets(group, at, at))
  const [run] = containing
  const [runNew] = run?.news ?? []
  const [runClose] = run?.closes ?? []
  if (containing.length !== 1 || !run?.single || runNew === undefined || runClose === undefined) {
    return `not attributed: ${runRefusal(containing, where, close.to)}`
  }
  const span = `${RUN_SPAN} trace:${runNew.number}-${runClose.number}`
  const meeting = commands.filter((group) => meets(group, runNew.at, runClose.at))
  const [command] = meeting
  const [opened] = command?.news ?? []
  const [closed] = command?.closes ?? []
  if (
    meeting.length !== 1 ||
    !command?.single ||
    opened === undefined ||
    closed === undefined ||
    opened.at < runNew.at ||
    closed.at > runClose.at
  ) {
    return `not attributed: ${hookRefusal(meeting, span)}`
  }
  if (typeof closed.span["hook.command_outcome"] !== "string") {
    return `not attributed: the SessionEnd hook's close line trace:${closed.number} has no readable hook.command_outcome`
  }
  const duration = milliseconds(closed.at - opened.at)
  return `${where} lies in ${span} by the read lines, whose one read SessionEnd hook is trace:${opened.number}-${closed.number}: ${duration} ms, ${hookFields(closed)}`
}

function recordLines(close: ThreadClose): string[] {
  const { codexHome, thread } = close
  const logs = readLogs(close)
  const tracePath = join(codexHome, "app-server-daemon", "daemon.stderr.log")
  const trace = readTrace(tracePath)
  const lines = [
    `Codex's records of thread ${thread}'s close window, ${iso(close.from)} to ${iso(close.to)}:`,
    "why" in logs ? `  logs: not read: ${logs.why}` : `  logs: ${logs.value.path}`,
    "why" in trace
      ? `  trace: not read: ${tracePath}: ${trace.why}`
      : `  trace: ${tracePath}, ${trace.value.bytes} bytes`,
  ]
  if ("why" in logs) {
    lines.push("  unloaded: not known: the logs database was not read")
  } else {
    const [unload, ...more] = logs.value.unloads
    const limited = logs.value.unloadsLimited
    const among = limited ? " in this window among those read" : ""
    const such = `more such row${more.length === 1 ? "" : "s"}${among}`
    const count = more.length === 0 ? `no ${such}` : `and ${more.length} ${such}`
    const others = limited
      ? ` (${count}; read from ${UNLOADS_READ})`
      : more.length > 0
        ? ` (${count})`
        : ""
    lines.push(
      unload === undefined
        ? `  unloaded: not found: ${absent(`${UNLOAD_TARGET} ${quote(unloadMessage(thread))}`, limited, UNLOADS_READ)}`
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
        `not found: ${noInsideRow(logs.value, thread)}`,
      ),
    )
    if (logs.value.rowsLimited) lines.push(`  ${inside}: read from ${THREAD_ROWS_READ}`)
  }
  if (!("why" in trace)) {
    const { unread, missingOutcomes, uncatalogued } = trace.value
    const versions = `which the catalogue of ${CATALOGUE_VERSION} does not hold; the app server runs ${close.codexVersion}`
    lines.push(
      ...listed("unreadable trace line", unread),
      ...listed("unreadable hook outcome", missingOutcomes),
      ...listed(
        "trace line not in the catalogue",
        uncatalogued.map((entry) => `${entry}, ${versions}`),
      ),
    )
  }
  return lines
}

/** At most RECORDS_LIMIT characters: whole lines, each cut at LINE_LIMIT, then one line that says
 *  how many lines were left out. */
export function boundedRecords(lines: readonly string[]): string {
  const kept: string[] = []
  let size = 0
  for (const [index, whole] of lines.entries()) {
    const line = whole.length > LINE_LIMIT ? `${whole.slice(0, LINE_LIMIT)} (cut)` : whole
    if (size + line.length + 1 > RECORDS_LIMIT - 100) {
      const left = lines.length - index
      kept.push(`  cut: ${left} more line${left === 1 ? "" : "s"} of records not shown`)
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
    return boundedRecords(recordLines(close))
  } catch (error) {
    const why = reason(error)
    return boundedRecords([
      `Codex's records of thread ${close.thread}'s close window: not read: ${why}`,
    ])
  }
}

/** Whether the failure dump prints a daemon.stderr.log line as it did with no RUST_LOG: one that
 *  names the plugin's server, a hook or an error. With no RUST_LOG Codex 0.172.0 writes only its
 *  ERROR events there, so a trace event at any other level is one the hook trace's RUST_LOG adds;
 *  the wait's own message gives that trace's SessionEnd records. */
function dumpedDaemonLine(line: string): boolean {
  if (!/envoy-channel|hook|ERROR/.test(line)) return false
  try {
    const event: unknown = JSON.parse(line)
    return !(isObject(event) && typeof event["level"] === "string" && event["level"] !== "ERROR")
  } catch {
    return true
  }
}

/** The daemon.stderr.log lines the failure dump prints: the last DUMP_LINES of those it printed
 *  with no RUST_LOG, so no line the hook trace adds takes the place of one of them. */
export function dumpedDaemonLines(lines: readonly string[]): string[] {
  return lines.filter(dumpedDaemonLine).slice(-DUMP_LINES)
}
