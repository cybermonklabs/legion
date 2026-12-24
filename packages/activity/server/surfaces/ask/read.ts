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

function bounded(rows: Iterable<Record<string, unknown>>, limit: number): Rows {
  const kept: Record<string, unknown>[] = [];
  for (const row of rows) {
    if (kept.length === limit) return { rows: kept, truncated: true };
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

/** Runs every statement, and copies every exploration table, inside one read of one generation. */
export function readModel(model: ReadModel, request: ReadRequest): ReadResult {
  // Model SQL runs only on this separate in-memory database, which never attaches the read model.
  using memory = new Database(":memory:", { strict: true });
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
        ...bounded(query.iterate(), explore.limit),
        counts: read.counts,
      },
    };
  } catch (cause) {
    if (cause instanceof SQLiteError) throw new ReaderError("invalid_sql", cause.message);
    throw cause;
  }
}
