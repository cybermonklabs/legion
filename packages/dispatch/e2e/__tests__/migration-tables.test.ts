import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { scanMigrationTableCreators } from "../migration-tables";

const directory = temporaryDirectories("dispatch-migration-tables");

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
