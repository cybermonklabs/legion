import { Database, SQLiteError } from "bun:sqlite";
import type { ReadModel } from "../../model";

export type Value = string | number | null;
export type ReadStatement = {
  name: string;
  sql: string;
  params: Record<string, Value>;
  limit: number;
};
export type ExploreTable = { name: string; sql: string; params: Record<string, Value> };
export type ExploreRows = {
  name: string;
  columns: readonly string[];
  rows: readonly (readonly Value[])[];
};
export type ReadRequest = {
  generation: string;
  statements: readonly ReadStatement[];
  explore?: {
    tables: readonly ExploreTable[];
    rows: readonly ExploreRows[];
    sql: string;
    limit: number;
  };
};
type Rows = { rows: Record<string, unknown>[]; truncated: boolean };
export type ReadResult = {
  generation: string;
  results: Record<string, Rows>;
  explore?: Rows & { columns: string[]; counts: Record<string, number> };
};

export class ReaderError extends Error {
  constructor(
    readonly code: "stale_generation" | "invalid_sql",
    message: string
  ) {
    super(message);
  }
}

/** About 1 MB of row data: enough for an answer and its receipt, and small enough for a browser. */
const resultBytes = 1_000_000;

function size(value: unknown): number {
  if (typeof value === "string") return value.length;
  if (value instanceof Uint8Array) return value.byteLength;
  return 8;
}

function bounded(
  rows: Iterable<Record<string, unknown>>,
  limit: number,
  bytes = Number.POSITIVE_INFINITY
): Rows {
  const kept: Record<string, unknown>[] = [];
  let used = 0;
  for (const row of rows) {
    if (kept.length === limit) return { rows: kept, truncated: true };
    for (const [column, value] of Object.entries(row)) used += column.length + size(value);
    if (used > bytes) return { rows: kept, truncated: true };
    kept.push(row);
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

/** Names the tables that the statement opens, from SQLite's own plan for it on an empty copy of
 * the candidate tables, so a string literal or a CTE with a table's name is not a read. */
export function tablesRead(
  model: ReadModel,
  tables: readonly ExploreTable[],
  given: readonly Pick<ExploreRows, "name" | "columns">[],
  sql: string
): string[] {
  using schema = new Database(":memory:");
  const create = (name: string, columns: readonly string[]) =>
    schema.run(`CREATE TABLE ${quote(name)} (${columns.map(quote).join(", ")})`);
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
  let program: { opcode: string; p2: number; p3: number }[];
  try {
    program = schema.query<{ opcode: string; p2: number; p3: number }, []>(`EXPLAIN ${sql}`).all();
  } catch (cause) {
    if (cause instanceof SQLiteError) throw new ReaderError("invalid_sql", cause.message);
    throw cause;
  }
  const opened = new Set<string>();
  for (const { opcode, p2, p3 } of program) {
    if (opcode === "OpenWrite")
      throw new ReaderError("invalid_sql", "The SQL must only read the tables.");
    const table = opcode === "OpenRead" && p3 === 0 ? roots.get(p2) : undefined;
    if (table) opened.add(table);
  }
  return [...opened];
}

/** Runs every statement, and copies every exploration table, inside one read of one generation. */
export function readModel(model: ReadModel, request: ReadRequest): ReadResult {
  // Model SQL runs only on this separate in-memory database, which never attaches the read model.
  using memory = new Database(":memory:", { strict: true });
  // This SQLite build writes temporary data to files unless told otherwise (TEMP_STORE=1); in
  // memory it counts toward the process's memory limit instead.
  memory.run("PRAGMA temp_store = MEMORY");
  const read = model.db.transaction(() => {
    const current = model.db.query<{ id: string | null }, []>("SELECT id FROM generation").get();
    if (current?.id !== request.generation)
      throw new ReaderError("stale_generation", "A newer snapshot replaced the one being read.");
    const results: Record<string, Rows> = {};
    for (const statement of request.statements) {
      const query = model.db.query<Record<string, unknown>, [Record<string, Value>]>(statement.sql);
      results[statement.name] = bounded(query.iterate(statement.params), statement.limit);
    }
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
    memory.run("COMMIT");
    return { results, counts };
  })();
  const { explore } = request;
  if (!explore) return { generation: request.generation, results: read.results };
  memory.run("PRAGMA query_only = ON");
  try {
    const query = memory.query<Record<string, unknown>, []>(explore.sql);
    return {
      generation: request.generation,
      results: read.results,
      explore: {
        columns: query.columnNames,
        ...bounded(query.iterate(), explore.limit, resultBytes),
        counts: read.counts,
      },
    };
  } catch (cause) {
    if (cause instanceof SQLiteError) throw new ReaderError("invalid_sql", cause.message);
    throw cause;
  }
}
