import { Database, SQLiteError } from "bun:sqlite";
import type { Coverage } from "../../../shared/contract";
import type { TimeParts } from "../../../shared/timeline";
import { accessDenied, accessUnavailable } from "../../access";
import type { ReadModel } from "../../model";
import {
  captureNamedIssueScope,
  captureWholeIssueScope,
  type IssueTimelineReplayProof,
  issueTimelineProjects,
  issueTimelineReplayVisibility,
  issueTimelineVisibility,
  sessionKey,
  type WholeIssueScope,
} from "../../model/issue-timeline";
import { captureIssueEvents, type IssueEvent } from "./replay";

export type Value = string | number | null;
export type IssueScope = {
  cte: string;
  namedIssueKeys: string[];
  whole: WholeIssueScope | null;
};
export type ReadStatement = {
  name: string;
  sql: string;
  params: Record<string, Value>;
  limit: number;
  issueEvents?: { scope: IssueScope; sql: string; markerIdPattern: string };
};
export type ExploreTable = {
  name: string;
  sql: string;
  params: Record<string, Value>;
  issueScope?: IssueScope;
};
export type IssueEventsProof = IssueTimelineReplayProof & {
  projects: string[];
  scopeOnly?: true;
};
export type ExploreRows = {
  name: string;
  columns: readonly string[];
  rows: readonly (readonly Value[])[];
};
export type ComputedRows = Pick<ExploreRows, "name" | "columns"> & {
  read: (db: Database) => ExploreRows["rows"];
  requiresSessionSpans?: true;
};
export type CoverageSession = {
  host: string;
  session_id: string;
  issue_key?: string;
  experiment_id?: string;
};
export type TimeCoverage = {
  rows: Coverage[];
  timeByPart: TimeParts | null;
  sessions: number;
  partialWorkSessions: number;
  uncountedWorkKnown: number;
};
type SessionCoverage = TimeCoverage & {
  selectionWide: boolean;
  listed?: Rows;
  fallbackReason?: string;
};
export type ReadRequest = {
  generation: string;
  issueScope?: IssueScope & { params: Record<string, Value> };
  statements: readonly ReadStatement[];
  explore?: {
    tables: readonly ExploreTable[];
    rows: readonly ExploreRows[];
    built?: readonly ComputedRows[];
    sql: string;
    limit: number;
    sessionCoverage?: {
      sql?: string;
      read: (db: Database, sessions?: readonly CoverageSession[]) => TimeCoverage;
    };
  };
};
type Rows = { rows: Record<string, unknown>[]; truncated: boolean };
export type ReadResult = {
  generation: string;
  results: Record<string, Rows>;
  /** The query scope, evidence identities and withdrawal metadata read in one snapshot. */
  issueEventsProof?: IssueEventsProof;
  /**
   * The sessions whose title the read returned, or copied for model SQL that reads a title, and
   * the withdrawal revision of all projects in the same snapshot.
   */
  shown?: { sessions: { host: string; sessionId: string }[]; revision: string };
  explore?: Rows & {
    columns: string[];
    counts: Record<string, number>;
    sessionCoverage?: SessionCoverage;
  };
};

export class ReaderError extends Error {
  constructor(
    readonly code: "stale_generation" | "invalid_sql" | "spans_unavailable" | "session_plan",
    message: string
  ) {
    super(message);
  }
}

/** About 1 MB of row data: enough for an answer and its receipt, and small enough for a browser. */
const resultBytes = 1_000_000;

function size(value: unknown): number {
  if (typeof value === "string") return Buffer.byteLength(value);
  if (value instanceof Uint8Array) return value.byteLength;
  return 8;
}

/** JSON turns a byte array into an object of numbers, so answers show a blob as SQLite writes it. */
function hexBlobs(row: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const [column, value] of Object.entries(row))
    out[column] = value instanceof Uint8Array ? `x'${Buffer.from(value).toString("hex")}'` : value;
  return out;
}

function bounded(
  rows: Iterable<Record<string, unknown>>,
  limit: number,
  bytes = Number.POSITIVE_INFINITY,
  map: (row: Record<string, unknown>) => Record<string, unknown> = (row) => row
): Rows {
  const kept: Record<string, unknown>[] = [];
  let used = 0;
  for (const row of rows) {
    if (kept.length === limit) return { rows: kept, truncated: true };
    for (const [column, value] of Object.entries(row)) used += column.length + size(value);
    if (used > bytes) return { rows: kept, truncated: true };
    kept.push(map(row));
  }
  return { rows: kept, truncated: false };
}

function quote(name: string): string {
  return `"${name.replaceAll('"', '""')}"`;
}

function build(
  memory: Database,
  name: string,
  columns: readonly string[],
  rows: Iterable<readonly Value[]>
) {
  memory.run(`CREATE TABLE ${quote(name)} (${columns.map(quote).join(", ")})`);
  const insert = memory.query<unknown, Value[]>(
    `INSERT INTO ${quote(name)} VALUES (${columns.map(() => "?").join(", ")})`
  );
  let count = 0;
  for (const row of rows) {
    insert.run(...row);
    count++;
  }
  return count;
}

function* values(rows: Iterable<Record<string, Value>>, columns: readonly string[]) {
  for (const row of rows) yield columns.map((column) => row[column] ?? null);
}

function columnsOf(model: ReadModel, sql: string): string[] {
  const statement = model.db.prepare(sql);
  try {
    return statement.columnNames;
  } finally {
    statement.finalize();
  }
}

// The opcodes a read-only SELECT, VALUES or WITH statement compiles to. Insert, Delete and the
// index writes appear only on ephemeral cursors here, because OpenWrite is not in the list.
const readOpcodes = new Set(
  `Abortable Add AddImm Affinity AggFinal AggInverse AggStep AggStep1 AggValue And BeginSubrtn
  BitAnd BitNot BitOr Blob Cast Close ClrSubtype CollSeq Column ColumnsUsed Compare Concat Copy
  Count CursorHint DecrJumpZero Delete Divide ElseEq EndCoroutine Eq Explain Filter FilterAdd
  FinishSeek Found Function Ge Gosub Goto Gt Halt HaltIfNull IdxDelete IdxGE IdxGT IdxInsert IdxLE
  IdxLT IdxRowid If IfEmpty IfNoHope IfNot IfNotZero IfNullRow IfPos Init InitCoroutine Insert
  Int64 IntCopy Integer IsNull IsTrue IsType Jump Last Le Lt MakeRecord MemMax Move Multiply
  MustBeInt Ne NewRowid Next NoConflict Noop Not NotExists NotFound NotNull Null NullRow Offset
  OffsetLimit Once OpenAutoindex OpenDup OpenEphemeral OpenPseudo OpenRead Or Permutation Prev
  PureFunc Real RealAffinity ReleaseReg Remainder ResetSorter ResultRow Return Rewind RowData
  Rowid SCopy SeekEnd SeekGE SeekGT SeekHit SeekLE SeekLT SeekRowid SeekScan Sequence
  SequenceTest ShiftLeft ShiftRight SoftNull Sort SorterCompare SorterData SorterInsert SorterNext
  SorterOpen SorterSort String String8 Subtract Trace Transaction TypeCheck VCheck VColumn VFilter
  VInitIn VNext VOpen Variable Yield ZeroOrNull`.split(/\s+/)
);
const deniedFunctions =
  /^(?:load_extension|readfile|writefile|edit|fts3_tokenizer|sqlite_attach|sqlite_detach)\(/;

/** Admits model SQL only when SQLite itself shows it is one statement that only reads: it must
 * compile as a subquery, and its plan, compiled on an empty copy of the candidate tables, may use
 * only read opcodes. Returns the statement to run, its opened tables, the columns it reads from
 * each, and every candidate table's declared columns, so a table name or a span endpoint in a
 * string literal cannot be mistaken for a read. */
export function admit(
  model: ReadModel,
  tables: readonly ExploreTable[],
  given: readonly Pick<ExploreRows, "name" | "columns">[],
  text: string
): {
  sql: string;
  tables: string[];
  columns: ReadonlyMap<string, ReadonlySet<string>>;
  declared: ReadonlyMap<string, readonly string[]>;
  aggregates: boolean;
} {
  const sql = text.trim().replace(/;\s*(?:--[^\n]*)?$/, "");
  using schema = new Database(":memory:");
  const tableColumns = new Map<string, readonly string[]>();
  const create = (name: string, columns: readonly string[]) => {
    tableColumns.set(name, columns);
    schema.run(`CREATE TABLE ${quote(name)} (${columns.map(quote).join(", ")})`);
  };
  for (const table of tables) create(table.name, columnsOf(model, table.sql));
  for (const table of given) create(table.name, table.columns);
  const roots = new Map(
    schema
      .query<{ rootpage: number; tbl_name: string }, []>(
        "SELECT rootpage, tbl_name FROM sqlite_schema WHERE rootpage > 0"
      )
      .all()
      .map(({ rootpage, tbl_name }) => [rootpage, tbl_name])
  );
  type Step = { opcode: string; p1: number; p2: number; p3: number; p4: unknown };
  let program: Step[];
  try {
    // A subquery admits only one SELECT, VALUES or WITH statement; the newline ends a -- comment.
    schema.prepare(`SELECT * FROM (\n${sql}\n)`).finalize();
    program = schema.query<Step, []>(`EXPLAIN ${sql}`).all();
  } catch (cause) {
    if (cause instanceof SQLiteError) throw new ReaderError("invalid_sql", cause.message);
    throw cause;
  }
  const opened = new Map<string, Set<string>>();
  const cursors = new Map<number, string>();
  for (const { opcode, p1, p2, p3, p4 } of program) {
    const refused =
      !readOpcodes.has(opcode) ||
      (opcode === "Transaction" && p2 !== 0) ||
      (/Func/.test(opcode) && deniedFunctions.test(String(p4)));
    if (refused)
      throw new ReaderError(
        "invalid_sql",
        `Use one SELECT statement that only reads the tables (SQLite step ${opcode} is not allowed).`
      );
    if (opcode.startsWith("Open")) {
      const table = opcode === "OpenRead" && p3 === 0 ? roots.get(p2) : undefined;
      if (table === undefined) cursors.delete(p1);
      else {
        cursors.set(p1, table);
        if (!opened.has(table)) opened.set(table, new Set());
      }
    } else if (opcode === "Column") {
      const table = cursors.get(p1);
      if (table === undefined) continue;
      const column = tableColumns.get(table)?.[p2];
      if (column !== undefined) opened.get(table)?.add(column);
    }
  }
  return {
    sql,
    tables: [...opened.keys()],
    columns: opened,
    declared: tableColumns,
    aggregates: program.some(({ opcode }) => opcode.startsWith("Agg") || opcode === "Count"),
  };
}

export function admitSessions(
  model: ReadModel,
  tables: readonly ExploreTable[],
  given: readonly Pick<ExploreRows, "name" | "columns">[],
  sql: string
) {
  const plan = admit(model, tables, given, sql);
  if (plan.tables.includes("session_time") || plan.tables.includes("issue_session_time"))
    throw new ReaderError(
      "session_plan",
      "sessions_sql must list sessions from a membership table without reading time tables or time columns."
    );
  if (!plan.tables.includes("session_links") && !plan.tables.includes("experiment_sessions"))
    throw new ReaderError(
      "session_plan",
      "sessions_sql must read session_links or experiment_sessions."
    );
  if (plan.aggregates)
    throw new ReaderError("session_plan", "sessions_sql must list sessions without aggregation.");
  return plan;
}

const sessionColumns = { host: true, session_id: true, issue_key: true, experiment_id: true };

function coverageSessions(memory: Database, sql: string, needsIssue: boolean): CoverageSession[] {
  const query = memory.query<Record<string, unknown>, []>(sql);
  const columns = query.columnNames;
  const hasIssue = columns.includes("issue_key");
  const hasExperiment = columns.includes("experiment_id");
  if (needsIssue && !hasIssue)
    throw new ReaderError("session_plan", "sessions_sql must return issue_key for time per issue.");
  if (
    !columns.includes("host") ||
    !columns.includes("session_id") ||
    new Set(columns).size !== columns.length ||
    !columns.every((name) => Object.hasOwn(sessionColumns, name))
  )
    throw new ReaderError("session_plan", "sessions_sql must return session identities.");
  const { rows, truncated } = bounded(query.iterate(), Number.POSITIVE_INFINITY, resultBytes);
  if (truncated)
    throw new ReaderError("session_plan", "sessions_sql exceeded the session list size limit.");
  const sessions: CoverageSession[] = [];
  for (const { host, session_id, issue_key, experiment_id } of rows) {
    if (
      typeof host !== "string" ||
      host.length === 0 ||
      typeof session_id !== "string" ||
      session_id.length === 0 ||
      (hasIssue && (typeof issue_key !== "string" || issue_key.length === 0)) ||
      (hasExperiment && (typeof experiment_id !== "string" || experiment_id.length === 0))
    )
      throw new ReaderError("session_plan", "sessions_sql returned an invalid session identity.");
    sessions.push({
      host,
      session_id,
      ...(typeof issue_key === "string" && { issue_key }),
      ...(typeof experiment_id === "string" && { experiment_id }),
    });
  }
  return sessions;
}

function readSessionCoverage(
  model: ReadModel,
  memory: Database,
  explore: NonNullable<ReadRequest["explore"]>,
  tables: readonly Pick<ExploreRows, "name" | "columns">[],
  needsIssue: boolean
): SessionCoverage | undefined {
  const coverage = explore.sessionCoverage;
  if (!coverage) return;
  const fallback = (reason?: string): SessionCoverage => ({
    ...coverage.read(model.db),
    selectionWide: true,
    fallbackReason: reason,
  });
  if (!coverage.sql) return fallback();
  let sessions: CoverageSession[];
  try {
    const plan = admitSessions(model, explore.tables, tables, coverage.sql);
    sessions = coverageSessions(memory, plan.sql, needsIssue);
  } catch (cause) {
    if (cause instanceof ReaderError || cause instanceof SQLiteError)
      return fallback(cause.message);
    throw cause;
  }
  if (sessions.length === 0) return fallback("sessions_sql returned no sessions.");
  const scoped = coverage.read(model.db, sessions);
  if (scoped.sessions === 0) return fallback("sessions_sql matched no selected sessions.");
  return {
    ...scoped,
    selectionWide: false,
    listed: { rows: sessions.slice(0, explore.limit), truncated: sessions.length > explore.limit },
  };
}

/** Runs every statement, and copies every exploration table, inside one read of one generation. */
export function readModel(model: ReadModel, request: ReadRequest): ReadResult {
  // Model SQL runs only on this separate in-memory database, which never attaches the read model.
  using memory = new Database(":memory:", { strict: true });
  // This SQLite build writes temporary data to files unless told otherwise (TEMP_STORE=1); in
  // memory it counts toward the process's memory limit instead.
  memory.run("PRAGMA temp_store = MEMORY");
  const { explore } = request;
  const built = explore?.built ?? [];
  return model.db.transaction((): ReadResult => {
    const current = model.db
      .query<{ id: string | null; spans: string | null }, []>(
        "SELECT id, session_spans_generation_id AS spans FROM generation"
      )
      .get();
    if (current?.id !== request.generation)
      throw new ReaderError("stale_generation", "A newer snapshot replaced the one being read.");
    let visibilityProof: IssueEventsProof | undefined;
    const copiedEvents = explore?.tables.find(({ name }) => name === "issue_events");
    const directEvents = request.statements.find(({ issueEvents }) => issueEvents);
    const eventSource = copiedEvents ?? directEvents;
    const scope =
      copiedEvents?.issueScope ?? directEvents?.issueEvents?.scope ?? request.issueScope;
    if (eventSource || scope) {
      const wholeScope = captureWholeIssueScope(model.db, scope?.whole);
      const namedScope = captureNamedIssueScope(model.db, scope?.namedIssueKeys ?? []);
      const cte = scope?.cte ?? "WITH selected AS (SELECT issue_key FROM issues)";
      const params = scope ? (eventSource?.params ?? request.issueScope?.params ?? {}) : {};
      const project = scope?.whole?.kind === "project" ? scope.whole.project : undefined;
      const issueKeys = scope
        ? model.db
            .query<{ issue_key: string }, [Record<string, Value>]>(
              `${cte} SELECT DISTINCT issue_key FROM selected`
            )
            .all(params)
            .map(({ issue_key }) => issue_key)
        : [];
      // A hold recorded after the question started refuses it as a saved answer is refused.
      const readHolds = <T>(read: () => T): T => {
        try {
          return read();
        } catch {
          throw accessUnavailable();
        }
      };
      const authorize = (projects: string[]) => {
        const result = readHolds(() =>
          issueTimelineReplayVisibility(model.db, projects, undefined, {
            wholeScope,
            namedScope,
            issueKeys,
          })
        );
        if (result.held) throw accessDenied();
        return result;
      };
      if (eventSource && readHolds(() => issueTimelineVisibility(model.db)).held)
        authorize(issueTimelineProjects(model.db, cte, params, project, false));
      const projects = issueTimelineProjects(
        model.db,
        cte,
        params,
        project,
        eventSource ? { idPattern: directEvents?.issueEvents?.markerIdPattern } : false
      );
      const { revision, witnesses, withdrawalSequence } = authorize(projects);
      visibilityProof = {
        projects,
        wholeScope,
        namedScope,
        issueKeys: eventSource ? issueKeys : [...new Set([...issueKeys, ...namedScope.issueKeys])],
        revision,
        witnesses,
        withdrawalSequence,
        events: null,
        ...(!eventSource && { scopeOnly: true }),
      };
    }
    // A rolled-back writer leaves session spans from an older generation; a session read over
    // them would silently miss or add sessions.
    const sql = [...request.statements, ...(request.explore?.tables ?? [])].map(
      ({ sql: text }) => text
    );
    if (
      current.spans !== request.generation &&
      (built.some(({ requiresSessionSpans }) => requiresSessionSpans) ||
        sql.some((text) => text.includes("session_spans")))
    )
      throw new ReaderError("spans_unavailable", "Session spans are not ready for this snapshot.");
    const results: Record<string, Rows> = {};
    for (const statement of request.statements) {
      const query = model.db.query<Record<string, unknown>, [Record<string, Value>]>(statement.sql);
      results[statement.name] = bounded(query.iterate(statement.params), statement.limit);
    }
    // A session whose title an answer shows has it withheld once a hold covers one of its issues;
    // the main process then refuses the answer, so the read names each one it shows.
    const revision = issueTimelineVisibility(model.db).revision;
    const shown = new Map<string, { host: string; sessionId: string }>();
    const show = (host: unknown, sessionId: unknown) => {
      if (typeof host === "string" && typeof sessionId === "string")
        shown.set(sessionKey(host, sessionId), { host, sessionId });
    };
    for (const { rows } of Object.values(results))
      for (const row of rows)
        if (row.title !== null && row.title !== undefined)
          show(row.host, row.sessionId ?? row.session_id);
    const shownSessions = () => ({ sessions: [...shown.values()], revision });
    const counts: Record<string, number> = {};
    memory.run("BEGIN");
    for (const table of request.explore?.tables ?? []) {
      const query = model.db.query<Record<string, Value>, [Record<string, Value>]>(table.sql);
      counts[table.name] = build(
        memory,
        table.name,
        query.columnNames,
        values(query.iterate(table.params), query.columnNames)
      );
    }
    for (const table of request.explore?.rows ?? [])
      counts[table.name] = build(memory, table.name, table.columns, table.rows);
    for (const table of built)
      counts[table.name] = build(memory, table.name, table.columns, table.read(model.db));
    memory.run("COMMIT");
    if (directEvents?.issueEvents && visibilityProof)
      visibilityProof.events = captureIssueEvents(
        model.db
          .query<IssueEvent, [Record<string, Value>]>(directEvents.issueEvents.sql)
          .iterate(directEvents.params)
      );
    else if (copiedEvents?.issueScope && visibilityProof)
      visibilityProof.events = captureIssueEvents(
        memory.query<IssueEvent, []>("SELECT * FROM issue_events").iterate()
      );
    const base = {
      generation: request.generation,
      results,
      ...(visibilityProof && { issueEventsProof: visibilityProof }),
    };
    if (!explore) return { ...base, shown: shownSessions() };
    memory.run("PRAGMA query_only = ON");
    const tables = [...explore.rows, ...built];
    let answer: Rows & { columns: string[] };
    let needsIssue: boolean;
    try {
      const admitted = admit(model, explore.tables, tables, explore.sql);
      needsIssue = admitted.tables.includes("issue_session_time");
      // Model SQL that reads a copied session title may show any of them.
      for (const [name, columns] of admitted.columns) {
        const declared = admitted.declared.get(name) ?? [];
        if (!columns.has("title") || !declared.includes("host") || !declared.includes("session_id"))
          continue;
        for (const row of memory
          .query<{ host: unknown; session_id: unknown }, []>(
            `SELECT DISTINCT host, session_id FROM ${quote(name)} WHERE title IS NOT NULL`
          )
          .iterate())
          show(row.host, row.session_id);
      }
      const query = memory.query<Record<string, unknown>, []>(admitted.sql);
      answer = {
        columns: query.columnNames,
        ...bounded(query.iterate(), explore.limit, resultBytes, hexBlobs),
      };
    } catch (cause) {
      if (cause instanceof SQLiteError) throw new ReaderError("invalid_sql", cause.message);
      throw cause;
    }
    const sessionCoverage = readSessionCoverage(model, memory, explore, tables, needsIssue);
    return {
      ...base,
      shown: shownSessions(),
      explore: {
        ...answer,
        counts,
        ...(sessionCoverage && { sessionCoverage }),
      },
    };
  })();
}
