import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { type HostGate, hostGate, skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import {
  createdTablesInSql,
  recordedMigrationRegclassSql,
  scanMigrationTableCreators,
} from "../migration-tables";
import { dropDatabase, sqlAt } from "../psql";

const directory = temporaryDirectories("dispatch-migration-tables");

const hiddenCreates = [
  ["line comment", "-- CREATE TABLE fake (id int);\n"],
  ["line comment at EOF", "-- CREATE TABLE fake (id int);"],
  ["block comment", "/* CREATE TABLE fake (id int); */"],
  ["nested block comment", "/* outer /* inner */ CREATE TABLE fake (id int); */"],
  ["string literal", "SELECT 'CREATE TABLE fake (id int);';"],
  ["doubled single quote", "SELECT 'don''t CREATE TABLE fake (id int);';"],
  ["escape string", String.raw`SELECT E'it\'s CREATE TABLE fake (id int);';`],
  ["lowercase escape string", String.raw`SELECT e'it\'s CREATE TABLE fake (id int);';`],
  ["doubled quote in escape string", "SELECT E'don''t CREATE TABLE fake (id int);';"],
  ["dollar quote", "SELECT $$CREATE TABLE fake (id int);$$;"],
  ["tagged dollar quote", "DO $fn$ BEGIN CREATE TABLE fake (id int); END $fn$;"],
  ["non-ASCII dollar-quote tag", "SELECT $é$\nCREATE TABLE fake (id int);\n$é$;"],
  ["dollar quote with identifier tag", "SELECT $_fn2$' /* -- CREATE TABLE fake (id int); $_fn2$;"],
  ["quoted identifier", 'SELECT "CREATE TABLE fake (id int);";'],
  ["quoted identifier containing apostrophe", 'SELECT "it\'s";'],
  ["escaped quoted identifier", 'SELECT "a"" CREATE TABLE fake (id int);";'],
] as const;

test.each(hiddenCreates)("ignores a CREATE TABLE inside a %s", (_name, hidden) => {
  expect([...createdTablesInSql(`${hidden}\nCREATE TABLE real (id int);`)]).toEqual(["real"]);
  expect([...createdTablesInSql(hidden)]).toEqual([]);
});

test("reads permanent public tables with SQL identifier folding", () => {
  const sql = `
    CREATE TABLE IF NOT EXISTS Foo (id int);
    CREATE UNLOGGED TABLE public.Bar (id int);
    CREATE UNLOGGED TABLE IF NOT EXISTS public.if_missing (id int);
    CREATE TABLE "public"."baz" (id int);
    CREATE TABLE "kept_delivery_expiries" (id int);
    CREATE TABLE "MiXeD" (id int);
    CREATE TABLE "a""b" (id int);
    CREATE TABLE dollar$fn$name (id int);
    CREATE/* words stay separate */TABLE split_name (id int);
    CREATE TABLE foo (id int);
  `;
  expect([...createdTablesInSql(sql)]).toEqual([
    "foo",
    "bar",
    "if_missing",
    "baz",
    "kept_delivery_expiries",
    "MiXeD",
    'a"b',
    "dollar$fn$name",
    "split_name",
  ]);
});

test("ignores temporary tables, other schemas and keyword text inside identifiers", () => {
  const sql = `
    CREATE TEMP TABLE tmp (id int);
    CREATE TEMPORARY TABLE tmp2 (id int);
    CREATE LOCAL TEMP TABLE tmp3 (id int);
    CREATE GLOBAL TEMPORARY TABLE tmp4 (id int);
    CREATE TABLE other_schema.ext (id int);
    CREATE TABLE "PUBLIC".not_public (id int);
    CREATE TABLE "other_schema"."ext2" (id int);
    SELECT notcreate table fake (id int);
    SELECT "create" table fake2 (id int);
    SELECT create "table" fake3 (id int);
  `;
  expect([...createdTablesInSql(sql)]).toEqual([]);
});

test("tracks distinct creating versions, normalizes leading zeros and reads only up migrations", () => {
  const path = directory();
  for (const [name, text] of [
    ["0001_init.up.sql", "CREATE TABLE first (id int); CREATE TABLE first (id int);"],
    ["1_same_version.up.sql", "CREATE TABLE first (id int);"],
    ["0002_second.up.sql", "CREATE TABLE ambiguous (id int);"],
    ["0003_third.up.sql", "CREATE TABLE IF NOT EXISTS ambiguous (id int);"],
    ["9007199254740993_large.up.sql", "CREATE TABLE beyond_number_precision (id int);"],
    ["0004_rollback.down.sql", "CREATE TABLE rollback_only (id int);"],
    ["not_a_version.up.sql", "CREATE TABLE invalid_name (id int);"],
    ["notes.sql", "CREATE TABLE notes_only (id int);"],
  ]) {
    writeFileSync(join(path, name), text);
  }
  mkdirSync(join(path, "0005_directory.up.sql"));
  const creators = scanMigrationTableCreators(path);
  expect(creators).toEqual(
    new Map([
      ["first", 1n],
      ["beyond_number_precision", 9007199254740993n],
    ])
  );
  expect(creators.has("ambiguous")).toBe(false);
  expect(creators.has("never_created")).toBe(false);
});

test("reads no baseline, whose first line marks it, as the creator of the tables it builds again", () => {
  const path = directory();
  for (const [name, text] of [
    ["0001_first.up.sql", "CREATE TABLE first (id int);"],
    ["0002_second.up.sql", "CREATE TABLE second (id int);"],
    [
      "0003_baseline.up.sql",
      "-- pgmigrate:baseline\nCREATE TABLE public.first (id int);\nCREATE TABLE public.second (id int);",
    ],
    ["0004_crlf_baseline.up.sql", "-- pgmigrate:baseline\r\nCREATE TABLE public.first (id int);"],
    ["0005_marker_later.up.sql", "SELECT 1;\n-- pgmigrate:baseline\nCREATE TABLE later (id int);"],
  ]) {
    writeFileSync(join(path, name), text);
  }
  expect(scanMigrationTableCreators(path)).toEqual(
    new Map([
      ["first", 1n],
      ["second", 2n],
      ["later", 5n],
    ])
  );
});

test("finds the lasting tables in the checked-out Dispatch migrations", () => {
  const creators = scanMigrationTableCreators();
  expect(creators.get("kept_delivery_expiries")).toBe(20261127073000n);
  expect(creators.get("server_process_mergeable_barriers")).toBe(20261210080924n);
  expect(creators.get("owner_lock_legacy_mark")).toBe(20261115200014n);
  expect(creators.has("message_send_request_keys")).toBe(false);
  expect(creators.has("migrated_ask_replies")).toBe(false);
  expect(creators.has("schema_migrations")).toBe(false);
  for (const version of creators.values()) {
    expect(typeof version).toBe("bigint");
    expect(version > 0n && version <= 9223372036854775807n).toBe(true);
  }
});

/** The server this run may make a database on: an issue pod names it, a developer names it, and
 *  the CI target that runs this file starts one (//packages/dispatch:bun_test_harness_cached's
 *  postgres_bun service). */
const server = process.env.LEGION_TEST_PG_DSN ?? "";
/** Whether psql, a program, is missing from this host's PATH: the block then skips on any host. */
const withoutPsql = skipWithout("psql");
/** With psql there and no server named, the block skips outside CI and fails under GITHUB_ACTIONS,
 *  naming the variable (hostGate): the CI target starts the server, so a skip there would be a
 *  pass that tested nothing, and the remote cache would keep it. */
const postgres = hostGate({
  reason:
    withoutPsql || server !== ""
      ? ""
      : "LEGION_TEST_PG_DSN names no Postgres server this run may create a database on.",
});
const postgresDescribe: HostGate["describe"] = withoutPsql ? describe.skip : postgres.describe;

postgresDescribe("recorded migration table selection on PostgreSQL", () => {
  const database = `dispatch_migration_tables_${randomUUID().replaceAll("-", "_")}`;
  const databaseUrl = (): string => {
    const url = new URL(server);
    url.pathname = `/${database}`;
    return url.href;
  };

  beforeAll(async () => {
    // Under GITHUB_ACTIONS with no server, each case fails naming LEGION_TEST_PG_DSN (hostGate),
    // and there is no server to make a database on.
    if (postgres.missing) return;
    await sqlAt(server, [`CREATE DATABASE ${database}`]);
    await sqlAt(databaseUrl(), [
      "CREATE TABLE public.schema_migrations (version bigint PRIMARY KEY)",
      "INSERT INTO public.schema_migrations VALUES (11), (20261209083726), (9007199254740993)",
    ]);
  });

  afterAll(async () => {
    if (postgres.missing) return;
    await dropDatabase(server, database);
  });

  test("skips an absent unrecorded table even when a later migration is recorded", async () => {
    const selected = recordedMigrationRegclassSql(
      ["unrecorded_absent"],
      new Map([["unrecorded_absent", 20261127073000n]])
    );
    expect(await sqlAt(databaseUrl(), [`SELECT cardinality(${selected})`])).toBe("0");
  });

  test("fails with 42P01 naming an absent table whose migration is recorded", async () => {
    const selected = recordedMigrationRegclassSql(
      ["recorded_absent"],
      new Map([["recorded_absent", 11n]])
    );
    await expect(sqlAt(databaseUrl(), [`SELECT unnest(${selected})`])).rejects.toThrow(
      /42P01: relation "recorded_absent" does not exist/
    );
  });

  test("includes an existing table whose migration is not recorded", async () => {
    await sqlAt(databaseUrl(), ["CREATE TABLE unrecorded_existing (id int)"]);
    const selected = recordedMigrationRegclassSql(
      ["unrecorded_existing"],
      new Map([["unrecorded_existing", 10n]])
    );
    expect(await sqlAt(databaseUrl(), [`SELECT unnest(${selected})`])).toBe("unrecorded_existing");
  });

  test("includes an existing table whose migration is recorded", async () => {
    await sqlAt(databaseUrl(), ["CREATE TABLE recorded_existing (id int)"]);
    const selected = recordedMigrationRegclassSql(
      ["recorded_existing"],
      new Map([["recorded_existing", 9007199254740993n]])
    );
    expect(await sqlAt(databaseUrl(), [`SELECT unnest(${selected})`])).toBe("recorded_existing");
  });

  test.each(["no", "multiple"])(
    "fails with 42P01 naming an absent table with %s creating migrations",
    async (count) => {
      const path = directory();
      if (count === "multiple") {
        writeFileSync(join(path, "0010_first.up.sql"), "CREATE TABLE unmapped_absent (id int)");
        writeFileSync(join(path, "0011_second.up.sql"), "CREATE TABLE unmapped_absent (id int)");
      }
      const selected = recordedMigrationRegclassSql(
        ["unmapped_absent"],
        scanMigrationTableCreators(path)
      );
      await expect(sqlAt(databaseUrl(), [`SELECT unnest(${selected})`])).rejects.toThrow(
        /42P01: relation "unmapped_absent" does not exist/
      );
    }
  );

  test("removes nulls from mixed selections and accepts an empty selection", async () => {
    const selected = recordedMigrationRegclassSql(
      ["schema_migrations", "mixed_absent_a", "mixed_absent_b"],
      new Map([
        ["mixed_absent_a", 10n],
        ["mixed_absent_b", 12n],
      ])
    );
    expect(await sqlAt(databaseUrl(), [`SELECT unnest(${selected})`])).toBe("schema_migrations");
    expect(
      await sqlAt(databaseUrl(), [
        `SELECT cardinality(${recordedMigrationRegclassSql([], new Map())})`,
      ])
    ).toBe("0");
  });
});
