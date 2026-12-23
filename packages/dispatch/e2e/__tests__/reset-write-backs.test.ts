import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { hostTool } from "@legion/test-fixtures/host-tools";

import { recordedMigrationRegclassSql, scanMigrationTableCreators } from "../migration-tables";
import { dropDatabase, sqlAt } from "../psql";
import { scopedTablesSql, writeBacksSql } from "../reset-write-backs";

const server = process.env.LEGION_TEST_PG_DSN ?? "";
const missing = [
  ...(hostTool("psql") === null ? ["psql on this host's PATH"] : []),
  ...(server === ""
    ? ["LEGION_TEST_PG_DSN, naming a server this run may create a database on"]
    : []),
];
const live = missing.length === 0;
if (!live) {
  console.warn(
    `Skipped the tests in ${import.meta.path} that need a database. This run does not have: ` +
      `${missing.join("; ")}. Supply what is missing and run the tests again.`
  );
}

const storeTables = ["graph_nodes", "graph_tuples"];
const upkeepState = "search_upkeep_state";

// The reset's own lock list and write-backs (e2e/reset.ts), run in a block as the reset runs them,
// against the checked-out migrations' creators.
function resetWriteBacks(): string {
  const creators = scanMigrationTableCreators();
  const locked = scopedTablesSql(storeTables, (names) =>
    recordedMigrationRegclassSql(names, creators)
  );
  return `DO $reset$
    DECLARE
      locked regclass[];
    BEGIN
      locked := ${locked};
${writeBacksSql(() => "")}
    END
  $reset$`;
}

describe.skipIf(!live)("the reset's write-backs on an older server's schema", () => {
  const database = `dispatch_reset_write_backs_${randomUUID().replaceAll("-", "_")}`;
  const databaseUrl = (): string => {
    const url = new URL(server);
    url.pathname = `/${database}`;
    return url.href;
  };
  const upkeepMigration = scanMigrationTableCreators().get(upkeepState);

  beforeAll(async () => {
    await sqlAt(server, [`CREATE DATABASE ${database}`]);
    // A schema from before the search upkeep tables: the store's tables and the outcome cursor.
    // Each case below sets search_upkeep_state, its migration's version and the cursor itself.
    await sqlAt(databaseUrl(), [
      "CREATE TABLE public.schema_migrations (version bigint PRIMARY KEY)",
      "CREATE TABLE graph_nodes (id int)",
      "CREATE TABLE graph_tuples (id int)",
      "CREATE TABLE suggestion_outcome_cursor (event_id bigint)",
      "INSERT INTO suggestion_outcome_cursor VALUES (42)",
    ]);
  });

  // The older schema: no search_upkeep_state, no version of its migration, and a moved cursor.
  const olderSchema = (): string[] => [
    `DROP TABLE IF EXISTS ${upkeepState}`,
    `DELETE FROM public.schema_migrations WHERE version = ${upkeepMigration}`,
    "UPDATE suggestion_outcome_cursor SET event_id = 42",
  ];

  afterAll(async () => {
    await dropDatabase(server, database);
  });

  test("pass where search_upkeep_state is absent and its migration unrecorded", async () => {
    await sqlAt(databaseUrl(), olderSchema());
    await sqlAt(databaseUrl(), [resetWriteBacks()]);
    expect(
      await sqlAt(databaseUrl(), [
        "SELECT coalesce(event_id::text, 'null') FROM suggestion_outcome_cursor",
      ])
    ).toBe("null");
  });

  test("fail naming search_upkeep_state where its migration is recorded and the table absent", async () => {
    await sqlAt(databaseUrl(), [
      ...olderSchema(),
      `INSERT INTO public.schema_migrations VALUES (${upkeepMigration})`,
    ]);
    await expect(sqlAt(databaseUrl(), [resetWriteBacks()])).rejects.toThrow(
      /42P01: relation "search_upkeep_state" does not exist/
    );
  });

  test("write search_upkeep_state back where the table exists", async () => {
    await sqlAt(databaseUrl(), [
      ...olderSchema(),
      `CREATE TABLE ${upkeepState} (marking boolean NOT NULL, activated_at timestamptz)`,
      `INSERT INTO ${upkeepState} VALUES (false, now())`,
    ]);
    await sqlAt(databaseUrl(), [resetWriteBacks()]);
    expect(
      await sqlAt(databaseUrl(), [
        `SELECT marking::text || ' ' || coalesce(activated_at::text, 'null') FROM ${upkeepState}`,
      ])
    ).toBe("true null");
  });
});
