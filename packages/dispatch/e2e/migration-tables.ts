import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const migrationsDirectory = fileURLToPath(
  new URL("../../envoy/internal/dispatch/store/migrations", import.meta.url)
);
const identifierStartChars = "A-Za-z_\\u0080-\\uFFFF";
const identifierPartChars = `${identifierStartChars}0-9`;
const identifierPart = new RegExp(`[${identifierPartChars}$]`);
const unquotedIdentifier = new RegExp(`^[${identifierStartChars}][${identifierPartChars}$]*$`);
const dollarTag = new RegExp(`^\\$(?:[${identifierStartChars}][${identifierPartChars}]*)?\\$`);
const sqlTokens = new RegExp(`"(?:[^"]|"")*"|[${identifierPartChars}$]+|[^\\s]`, "g");
const baselineMarker = "-- pgmigrate:baseline";
const coversLine = /^-- pgmigrate:covers (\d+)_/gm;

function isBaseline(sql: string): boolean {
  const newline = sql.indexOf("\n");
  const firstLine = newline === -1 ? sql : sql.slice(0, newline);
  return firstLine.replace(/\r$/, "") === baselineMarker;
}

function quotedEnd(sql: string, start: number, quote: string, escapes: boolean): number {
  let position = start + 1;
  while (position < sql.length) {
    if (escapes && sql[position] === "\\") {
      position += 2;
    } else if (sql[position] === quote) {
      if (sql[position + 1] !== quote) return position + 1;
      position += 2;
    } else {
      position += 1;
    }
  }
  return sql.length;
}

function stripSqlCommentsAndLiterals(sql: string): string {
  const parts: string[] = [];
  let keptFrom = 0;
  let position = 0;
  while (position < sql.length) {
    const start = position;
    const character = sql[position];
    const next = sql[position + 1];
    if (character === '"') {
      position = quotedEnd(sql, position, '"', false);
      continue;
    }
    if (character === "-" && next === "-") {
      position += 2;
      while (position < sql.length && sql[position] !== "\n" && sql[position] !== "\r") {
        position += 1;
      }
    } else if (character === "/" && next === "*") {
      position += 2;
      let depth = 1;
      while (position < sql.length && depth > 0) {
        if (sql[position] === "/" && sql[position + 1] === "*") {
          depth += 1;
          position += 2;
        } else if (sql[position] === "*" && sql[position + 1] === "/") {
          depth -= 1;
          position += 2;
        } else {
          position += 1;
        }
      }
    } else if (character === "'") {
      position = quotedEnd(sql, position, "'", false);
    } else if (
      (character === "E" || character === "e") &&
      next === "'" &&
      !identifierPart.test(sql[position - 1] ?? "")
    ) {
      position = quotedEnd(sql, position + 1, "'", true);
    } else if (character === "$" && !identifierPart.test(sql[position - 1] ?? "")) {
      const delimiter = dollarTag.exec(sql.slice(position))?.[0];
      if (delimiter === undefined) {
        position += 1;
        continue;
      }
      const end = sql.indexOf(delimiter, position + delimiter.length);
      position = end === -1 ? sql.length : end + delimiter.length;
    } else {
      position += 1;
      continue;
    }
    parts.push(sql.slice(keptFrom, start), " ");
    keptFrom = position;
  }
  parts.push(sql.slice(keptFrom));
  return parts.join("");
}

function identifier(token: string | undefined): string | undefined {
  if (token?.startsWith('"')) return token.slice(1, -1).replaceAll('""', '"');
  return token !== undefined && unquotedIdentifier.test(token) ? token.toLowerCase() : undefined;
}

function createdTablesInSql(sql: string): Set<string> {
  const source = stripSqlCommentsAndLiterals(sql);
  const tokens = source.match(sqlTokens) ?? [];
  const tables = new Set<string>();
  for (let index = 0; index < tokens.length; index += 1) {
    if (tokens[index].toLowerCase() !== "create") continue;
    let nameAt = index + 1;
    if (tokens[nameAt]?.toLowerCase() === "unlogged") nameAt += 1;
    if (tokens[nameAt]?.toLowerCase() !== "table") continue;
    nameAt += 1;
    if (
      tokens[nameAt]?.toLowerCase() === "if" &&
      tokens[nameAt + 1]?.toLowerCase() === "not" &&
      tokens[nameAt + 2]?.toLowerCase() === "exists"
    ) {
      nameAt += 3;
    }
    const first = identifier(tokens[nameAt]);
    if (first === undefined) continue;
    if (tokens[nameAt + 1] === ".") {
      const table = identifier(tokens[nameAt + 2]);
      if (first === "public" && table !== undefined && tokens[nameAt + 3] !== ".") {
        tables.add(table);
      }
    } else {
      tables.add(first);
    }
  }
  return tables;
}

// A table that the newest baseline creates, and none of the covered files that the set still
// holds, gets the highest version that the baseline covers: each database that holds the table
// records that version, whether the baseline or the covered files made it.
export function scanMigrationTableCreators(
  directory: string = migrationsDirectory
): Map<string, bigint> {
  const versionsByTable = new Map<string, Set<bigint>>();
  const addCreator = (table: string, version: bigint): void => {
    const versions = versionsByTable.get(table);
    if (versions === undefined) versionsByTable.set(table, new Set([version]));
    else versions.add(version);
  };
  let newest: { readonly version: bigint; readonly sql: string } | undefined;
  for (const entry of readdirSync(directory, { withFileTypes: true })) {
    const match = /^(\d+)_.*\.up\.sql$/.exec(entry.name);
    if (!entry.isFile() || match === null) continue;
    const version = BigInt(match[1]);
    const sql = readFileSync(join(directory, entry.name), "utf8");
    if (isBaseline(sql)) {
      if (newest === undefined || version > newest.version) newest = { version, sql };
      continue;
    }
    for (const table of createdTablesInSql(sql)) addCreator(table, version);
  }
  if (newest !== undefined) {
    const covered = new Set(Array.from(newest.sql.matchAll(coversLine), ([, v]) => BigInt(v)));
    const highest = [...covered].reduce((a, b) => (a > b ? a : b));
    for (const table of createdTablesInSql(newest.sql)) {
      const held = [...(versionsByTable.get(table) ?? [])];
      if (!held.some((version) => covered.has(version))) addCreator(table, highest);
    }
  }
  const creators = new Map<string, bigint>();
  for (const [table, versions] of versionsByTable) {
    const [version] = versions;
    if (versions.size === 1 && version !== undefined) creators.set(table, version);
  }
  return creators;
}

export function recordedMigrationRegclassSql(
  tables: readonly string[],
  migrationCreators: ReadonlyMap<string, bigint>
): string {
  const alwaysRequired: string[] = [];
  const byMigration: string[] = [];
  for (const table of tables) {
    const literal = `'${table.replaceAll("'", "''")}'`;
    const version = migrationCreators.get(table);
    if (version === undefined) {
      alwaysRequired.push(literal);
    } else {
      byMigration.push(`(${literal}, ${version}::bigint)`);
    }
  }
  const required = `ARRAY[${alwaysRequired.join(", ")}]::regclass[]`;
  if (byMigration.length === 0) return required;
  return `(${required} || array_remove(ARRAY(
    SELECT CASE
      WHEN to_regclass(entry.table_name) IS NOT NULL
        OR EXISTS (SELECT 1 FROM public.schema_migrations WHERE version = entry.migration_version)
      THEN entry.table_name::regclass
    END
    FROM (VALUES ${byMigration.join(", ")}) AS entry(table_name, migration_version)
  ), NULL))`;
}
