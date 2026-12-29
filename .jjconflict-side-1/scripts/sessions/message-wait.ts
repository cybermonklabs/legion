import { readFile } from "node:fs/promises";
import { parseArgs } from "node:util";
import { SQL, type TransactionSQL } from "bun";
import {
  ARCHIVE_ENV,
  ARCHIVE_TIMEOUT_ENV,
  type Archive,
  ArchiveError,
  archiveTimeoutMs,
  openArchive,
  reaches,
} from "./archive";

const ARRIVAL_TYPE = "custom_message";
const ARRIVAL_CUSTOM_TYPE = "envoy-message";
const ASSISTANT_ROLE = "assistant";
const TOOL_START_CUSTOM_TYPE = "tool_execution_start";
const TOOL_RESULT_ROLE = "toolResult";
const ROLE_CLAIM_CUSTOM_TYPE = "envoy-role-claim";
const HOLDING_TOOLS: Readonly<Record<string, true>> = { bash: true, task: true };

const DEFAULT_THRESHOLD_MS = 10 * 60_000;
const LAUNCHED_AT = /(\d{4}-\d{2}-\d{2})T(\d{2})-(\d{2})-(\d{2})-(\d{3})Z/;
const ROOT_SESSION = /\/\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z_[^/]+\.jsonl$/;
const SESSION_ID = /_([0-9a-f]{8}-[0-9a-f-]{23,27})(?:\.jsonl$|\/)/;
const DURATION = /^(\d+)(s|m|h|d)$/;
const DURATION_MS: Readonly<Record<string, number>> = {
  s: 1_000,
  m: 60_000,
  h: 3_600_000,
  d: 86_400_000,
};
const SAFE_CODE = /^[A-Z][A-Z0-9_]*$/;
const SAFE_STATE = /^[a-z][a-z-]{0,19}$/;
const UNSTAMPED = "unstamped";
const SUFFIX = ".jsonl";

const USAGE = `usage: bun scripts/sessions/message-wait.ts --since <duration> --dsn-file <path> [options]

Measures, over the project's Oh My Pi session store, how long each Envoy message waited in the
role session it reached for that session's next assistant message, and which tool call was open
when it arrived.

Options:
  --since <duration>      Required. Measure the sessions launched within this much of now, read
                          from the launch instant in each session's path: 24h, 90m, 2d, 1s.
  --threshold <duration>  Print and count a wait of at least this long. Default 10m.
  --include-subagents     Measure the sessions a role's own task subagents keep as well. By
                          default only the role sessions themselves are measured: the session
                          file the daemon launches, named for its launch.
  --path-contains <text>  Measure only the sessions whose path holds this text, e.g. acme-338.
  --dsn-file <path>       Required. The file that holds the session store's connection URL.
  --help                  Print this.

Prints one line per wait of at least the threshold, longest first, in two groups: the waits a
bash or task call was open for, which the verdict fails on, and every other wait. Each line carries the
wait, the message's arrival, the calls open at the arrival, the call that took the longest part
of the wait, the host state when the plugin handed the card over, and the session. Then the
arrivals no assistant message ever answered, which are no measured wait, and a verdict line.

The plugin's own notices, and the wake it sends itself, are no Envoy message from another
session: they are in no count and on no line, and no wait is measured for them. A card the
plugin wrote before it stamped the host state prints that state as unstamped.

A wait runs from the message's own arrival, which its record's timestamp gives, to the first
assistant message written after that record. Oh My Pi writes the record when the session folds
the message in, which is after the call that held the turn returned, so the calls open at the
arrival are the ones whose own span holds that instant, not the ones open where the record sits.

Environment:
  SESSION_ARCHIVE         Where the session archive is: gs://BUCKET or dir:PATH. The store keeps
                          14 days of sessions, and an older session group is copied there and
                          then deleted from the store. A window that reaches further back than
                          that reads the archive as well and merges what it holds with the
                          store's rows, by path: a path the store holds is the store's. Unset,
                          every read is of the store alone.
  SESSION_ARCHIVE_TIMEOUT_MS
                          The most one request to the archive may take, whole, in milliseconds.
                          Default 120000.

Exit status: 0 when the measurement ran, whatever it found; 2 when it could not run.`;

const NO_DSN_FILE =
  "unavailable: no --dsn-file: give --dsn-file a file that holds the session store's " +
  "connection URL";

interface Options {
  readonly sinceMs: number;
  readonly thresholdMs: number;
  readonly includeSubagents: boolean;
  readonly pathContains?: string;
  readonly dsnFile: string;
}

class UsageError extends Error {}

interface Arrival {
  readonly session: string;
  readonly at: number;
  readonly waitMs: number | null;
  readonly openMs: number;
  readonly open: readonly string[];
  readonly longest?: { readonly toolName: string; readonly ms: number };
  readonly handOver: string;
}

interface Measurement {
  readonly sessions: number;
  readonly sessionsWithArrivals: number;
  readonly arrivals: readonly Arrival[];
  readonly unparsedLines: number;
}

interface SessionRecord {
  readonly type?: unknown;
  readonly customType?: unknown;
  readonly timestamp?: unknown;
  readonly details?: { readonly localNotice?: unknown; readonly handOver?: unknown };
  readonly message?: { readonly role?: unknown; readonly toolCallId?: unknown };
  readonly data?: {
    readonly toolName?: unknown;
    readonly toolCallId?: unknown;
    readonly role?: unknown;
  };
}

interface Flags {
  readonly since?: string;
  readonly threshold?: string;
  readonly "include-subagents"?: boolean;
  readonly "path-contains"?: string;
  readonly "dsn-file"?: string;
  readonly help?: boolean;
}

function readFlags(argv: readonly string[]): Flags {
  try {
    return parseArgs({
      args: [...argv],
      options: {
        since: { type: "string" },
        threshold: { type: "string" },
        "include-subagents": { type: "boolean" },
        "path-contains": { type: "string" },
        "dsn-file": { type: "string" },
        help: { type: "boolean" },
      },
      strict: true,
    }).values;
  } catch {
    throw new UsageError(USAGE);
  }
}

function parseDuration(value: string): number {
  const match = DURATION.exec(value);
  const unit = match === null ? undefined : DURATION_MS[match[2] as string];
  if (match === null || unit === undefined) throw new UsageError(USAGE);
  return Number(match[1]) * unit;
}

function parseArguments(argv: readonly string[]): Options | "help" {
  const flags = readFlags(argv);
  if (flags.help === true) return "help";
  const since = flags.since;
  if (since === undefined) throw new UsageError(USAGE);
  const pathContains = flags["path-contains"];
  const dsnFile = flags["dsn-file"];
  if (pathContains === "" || dsnFile === "") throw new UsageError(USAGE);
  if (dsnFile === undefined) throw new UsageError(NO_DSN_FILE);
  const threshold = flags.threshold;
  return {
    sinceMs: parseDuration(since),
    thresholdMs: threshold === undefined ? DEFAULT_THRESHOLD_MS : parseDuration(threshold),
    includeSubagents: flags["include-subagents"] === true,
    ...(pathContains === undefined ? {} : { pathContains }),
    dsnFile,
  };
}

function launchedAt(path: string): number | null {
  const match = LAUNCHED_AT.exec(path);
  if (match === null) return null;
  const at = Date.parse(`${match[1]}T${match[2]}:${match[3]}:${match[4]}.${match[5]}Z`);
  return Number.isNaN(at) ? null : at;
}

function sessionsInScope(
  paths: readonly string[],
  options: Options,
  now: number
): readonly string[] {
  const floor = now - options.sinceMs;
  return paths.filter((path) => {
    if (options.pathContains !== undefined && !path.includes(options.pathContains)) return false;
    if (!options.includeSubagents && !ROOT_SESSION.test(path)) return false;
    const at = launchedAt(path);
    return at !== null && at >= floor;
  });
}

function sessionLabel(path: string, role: string | undefined): string {
  const id = SESSION_ID.exec(path)?.[1] ?? "unknown-session";
  const name = path.slice(path.lastIndexOf("/") + 1, -SUFFIX.length);
  const subagent = ROOT_SESSION.test(path) ? "" : `/${name}`;
  return `${role ?? "no role claimed"} ${id}${subagent}`;
}

interface SessionMeasurement {
  readonly arrivals: readonly Arrival[];
  readonly unparsed: number;
}

interface ToolCall {
  readonly toolName: string;
  readonly from: number;
  to: number;
}

interface PendingArrival {
  readonly at: number;
  readonly handOver: string;
  waitMs: number | null;
}

function handOverState(details: SessionRecord["details"]): string {
  const state = details?.handOver;
  return typeof state === "string" && SAFE_STATE.test(state) ? state : UNSTAMPED;
}

function measureSession(path: string, text: string): SessionMeasurement {
  const calls: ToolCall[] = [];
  const running = new Map<string, ToolCall>();
  const measured: PendingArrival[] = [];
  const waiting: PendingArrival[] = [];
  let role: string | undefined;
  let last = 0;
  let unparsed = 0;
  for (const line of text.split("\n")) {
    if (line === "") continue;
    let record: SessionRecord;
    try {
      record = JSON.parse(line) as SessionRecord;
    } catch {
      unparsed += 1;
      continue;
    }
    const at = typeof record.timestamp === "string" ? Date.parse(record.timestamp) : Number.NaN;
    if (!Number.isNaN(at)) last = at;
    if (record.type === "custom") {
      if (record.customType === TOOL_START_CUSTOM_TYPE) {
        const { toolCallId, toolName } = record.data ?? {};
        if (typeof toolCallId === "string" && typeof toolName === "string" && !Number.isNaN(at)) {
          const call: ToolCall = { toolName, from: at, to: Number.POSITIVE_INFINITY };
          calls.push(call);
          running.set(toolCallId, call);
        }
      } else if (record.customType === ROLE_CLAIM_CUSTOM_TYPE) {
        const claimed = record.data?.role;
        if (typeof claimed === "string") role = claimed;
      }
      continue;
    }
    if (record.type === ARRIVAL_TYPE) {
      if (
        record.customType === ARRIVAL_CUSTOM_TYPE &&
        !Number.isNaN(at) &&
        record.details?.localNotice !== true
      ) {
        const arrival: PendingArrival = {
          at,
          handOver: handOverState(record.details),
          waitMs: null,
        };
        measured.push(arrival);
        waiting.push(arrival);
      }
      continue;
    }
    if (record.type !== "message") continue;
    const messageRole = record.message?.role;
    const toolCallId = record.message?.toolCallId;
    if (messageRole === TOOL_RESULT_ROLE && typeof toolCallId === "string") {
      const call = running.get(toolCallId);
      if (call !== undefined) {
        call.to = Number.isNaN(at) ? last : at;
        running.delete(toolCallId);
      }
      continue;
    }
    if (messageRole !== ASSISTANT_ROLE || Number.isNaN(at)) continue;
    for (const arrival of waiting) arrival.waitMs = Math.max(0, at - arrival.at);
    waiting.length = 0;
  }
  const session = sessionLabel(path, role);
  const arrivals = measured.map(({ at, handOver, waitMs }) => {
    const openMs = waitMs ?? Math.max(0, last - at);
    const open: string[] = [];
    let longest: { toolName: string; ms: number } | undefined;
    for (const call of calls) {
      if (call.from <= at && call.to > at) open.push(call.toolName);
      const ms = Math.min(call.to, at + openMs) - Math.max(call.from, at);
      if (ms > 0 && (longest === undefined || ms > longest.ms)) {
        longest = { toolName: call.toolName, ms };
      }
    }
    return {
      session,
      at,
      waitMs,
      openMs,
      open,
      handOver,
      ...(longest === undefined ? {} : { longest }),
    };
  });
  return { arrivals, unparsed };
}

interface SessionStore {
  paths(): Promise<readonly string[]>;
  text(path: string): Promise<string>;
}

async function measure(store: SessionStore, options: Options, now: number): Promise<Measurement> {
  const paths = sessionsInScope(await store.paths(), options, now);
  const arrivals: Arrival[] = [];
  let sessionsWithArrivals = 0;
  let unparsedLines = 0;
  for (const path of paths) {
    const measured = measureSession(path, await store.text(path));
    unparsedLines += measured.unparsed;
    if (measured.arrivals.length > 0) sessionsWithArrivals += 1;
    arrivals.push(...measured.arrivals);
  }
  return { sessions: paths.length, sessionsWithArrivals, arrivals, unparsedLines };
}

function formatDuration(ms: number): string {
  const whole = Math.round(ms / 1000);
  const hours = Math.floor(whole / 3600);
  const minutes = Math.floor((whole % 3600) / 60);
  const rest = `${String(minutes).padStart(2, "0")}m${String(whole % 60).padStart(2, "0")}s`;
  return hours > 0 ? `${hours}h${rest}` : rest;
}

function describe(arrival: Arrival): string {
  const open = arrival.open.length === 0 ? "none" : arrival.open.join(" + ");
  const longest =
    arrival.longest === undefined
      ? "no call ran during the wait"
      : `longest call in the wait ${arrival.longest.toolName} ${formatDuration(arrival.longest.ms)}`;
  return `open: ${open}  ${longest}  hand-over: ${arrival.handOver}`;
}

function report(measurement: Measurement, options: Options): string[] {
  const { arrivals } = measurement;
  const answered = arrivals.filter((arrival) => arrival.waitMs !== null);
  const over = answered
    .filter((arrival) => (arrival.waitMs ?? 0) >= options.thresholdMs)
    .sort((a, b) => (b.waitMs ?? 0) - (a.waitMs ?? 0));
  const byHold = (holding: boolean) =>
    over.filter((arrival) => arrival.open.some((tool) => HOLDING_TOOLS[tool] === true) === holding);
  const threshold = formatDuration(options.thresholdMs);
  const scope = [
    `${measurement.sessions} sessions launched within ${formatDuration(options.sinceMs)} of now`,
    options.includeSubagents ? ", subagents included" : "",
    options.pathContains === undefined ? "" : `, path holding ${options.pathContains}`,
    `; ${measurement.sessionsWithArrivals} of them took an Envoy message`,
  ].join("");
  const lines = [
    scope,
    "each line below: the wait, the arrival, the calls open at the arrival (the calls the " +
      "verdict turns on), the call that took the longest part of the wait, the host state when " +
      "the plugin handed the card over, and the session; the plugin's own notices and its own " +
      "wake are in no count and on no line, and a card written before the plugin stamped the " +
      "state prints unstamped",
  ];
  const groups = [
    [
      `waits of ${threshold} or more with a bash or task call open (the verdict fails on these)`,
      true,
    ],
    [`waits of ${threshold} or more with no bash or task call open`, false],
  ] as const;
  for (const [title, holding] of groups) {
    const group = byHold(holding);
    lines.push("", `${title}: ${group.length}`);
    for (const arrival of group) {
      lines.push(
        `  ${formatDuration(arrival.waitMs ?? 0)}  ${new Date(arrival.at).toISOString()}  ` +
          `${describe(arrival)}  ${arrival.session}`
      );
    }
  }
  const unanswered = arrivals
    .filter((arrival) => arrival.waitMs === null)
    .sort((a, b) => b.openMs - a.openMs);
  lines.push("", `arrivals no assistant message answered (no measured wait): ${unanswered.length}`);
  for (const arrival of unanswered) {
    lines.push(
      `  ${formatDuration(arrival.openMs)} to the session's last record  ` +
        `${new Date(arrival.at).toISOString()}  ${describe(arrival)}  ${arrival.session}`
    );
  }
  if (measurement.unparsedLines > 0) {
    lines.push("", `${measurement.unparsedLines} lines of the store were no JSON record`);
  }
  lines.push(
    "",
    `verdict: ${answered.length} arrivals measured, ${over.length} waited ${threshold} or more, ` +
      `${byHold(true).length} of those with a bash or task call open. ` +
      "The measurement passes only while that last count is 0."
  );
  return lines;
}

interface LiveStore extends SessionStore {
  close(): Promise<void>;
}

class NotReadOnlyError extends Error {}

const READ_ONLY = "read only";

async function readOnly<T>(sql: SQL, read: (tx: TransactionSQL) => Promise<T>): Promise<T> {
  return await sql.begin(READ_ONLY, async (tx) => {
    await tx`set local search_path = pg_catalog, pg_temp`;
    await tx`set local row_security = off`;
    await tx`set local restrict_nonsystem_relation_kind = 'view, foreign-table'`;
    const rows: { transaction_read_only: string }[] = await tx`show transaction_read_only`;
    if (rows[0]?.transaction_read_only !== "on") throw new NotReadOnlyError();
    return await read(tx);
  });
}

interface ArchiveRead {
  readonly spec: string;
  readonly sinceMs: number;
  readonly timeoutMs: number;
}

function liveStore(dsn: string, archived: ArchiveRead | null): LiveStore {
  const sql = new SQL(dsn);
  let archive: Archive | null = null;
  const opened = async (read: ArchiveRead): Promise<Archive> => {
    if (archive === null) {
      const database = await readOnly(sql, async (tx) => {
        const rows: { name: string }[] = await tx`select current_database() as name`;
        return rows[0]?.name ?? "";
      });
      if (database === "") {
        throw new ArchiveError("the session store named no database, so its archive is unknown");
      }
      archive = openArchive(read.spec, database, read.timeoutMs);
    }
    return archive;
  };
  return {
    async paths() {
      const held = await readOnly(sql, async (tx) => {
        const rows: { path: string }[] =
          await tx`select path from public.omp_session_files order by path`;
        return rows.map((row) => row.path).sort();
      });
      if (archived === null) return held;
      const there = new Set(held);
      const rows = await (await opened(archived)).rows(archived.sinceMs);
      const added = rows.map((row) => row.key).filter((key) => !there.has(key));
      return [...held, ...added].sort();
    },
    async text(path) {
      const rows = await readOnly(sql, async (tx) => {
        const found: { text: string | null }[] = await tx`
          select f.content || coalesce(
            (select string_agg(p.content, '' order by p.start_offset)
               from public.omp_session_files_parts p where p.path = f.path), '') as text
          from public.omp_session_files f where f.path = ${path}
        `;
        return found;
      });
      const held = rows[0]?.text;
      if (held !== undefined || archived === null) return held ?? "";
      const copies = await opened(archived);
      const row = await copies.row(path);
      return row === null ? "" : await copies.text(row);
    },
    async close() {
      await sql.close().catch(() => undefined);
    },
  };
}

const SQLSTATE = /^[0-9A-Z]{5}$/;

function errorCode(error: unknown): string {
  if (typeof error !== "object" || error === null || !("code" in error)) return "";
  const code = error.code;
  if (typeof code !== "string" || !SAFE_CODE.test(code)) return "";
  const state = "errno" in error ? error.errno : undefined;
  return typeof state === "string" && SQLSTATE.test(state)
    ? ` (${code}, SQLSTATE ${state})`
    : ` (${code})`;
}

async function main(argv: readonly string[]): Promise<number> {
  let options: Options | "help";
  try {
    options = parseArguments(argv);
  } catch (error) {
    if (!(error instanceof UsageError)) throw error;
    console.error(error.message);
    return 2;
  }
  if (options === "help") {
    console.log(USAGE);
    return 0;
  }
  let dsn: string;
  try {
    dsn = (await readFile(options.dsnFile, "utf8")).trim();
  } catch (error) {
    console.error(`unavailable: that file could not be read${errorCode(error)}`);
    return 2;
  }
  if (dsn === "") {
    console.error("unavailable: that file is empty");
    return 2;
  }
  const timeoutMs = archiveTimeoutMs((process.env[ARCHIVE_TIMEOUT_ENV] ?? "").trim());
  if (timeoutMs === null) {
    console.error(`unavailable: ${ARCHIVE_TIMEOUT_ENV} is no whole number of milliseconds`);
    return 2;
  }
  const now = Date.now();
  const spec = (process.env[ARCHIVE_ENV] ?? "").trim();
  const sinceMs = now - options.sinceMs;
  const reads = spec !== "" && reaches(sinceMs, now);
  const store = liveStore(dsn, reads ? { spec, sinceMs, timeoutMs } : null);
  try {
    for (const line of report(await measure(store, options, now), options)) {
      console.log(line);
    }
    return 0;
  } catch (error) {
    if (error instanceof NotReadOnlyError) {
      console.error(
        "unavailable: that transaction is not read-only, so the run stopped and reported nothing"
      );
      return 2;
    }
    if (error instanceof ArchiveError) {
      console.error(`unavailable: ${error.message}`);
      return 2;
    }
    console.error(`unavailable: the session store could not be read${errorCode(error)}`);
    return 2;
  } finally {
    await store.close();
  }
}

if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
