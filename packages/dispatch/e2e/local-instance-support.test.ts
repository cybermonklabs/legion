import { afterEach, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { databaseUrlRefusal, otherRunRefusal } from "./local-instance-support";
import { sqlAt } from "./psql";

test.each([
  "postgres://postgres:secret@127.0.0.1:5432/dispatch?sslmode=disable",
  "postgresql://LOCALHOST/dispatch",
  "postgres://[::1]:5432/dispatch",
  "postgres://%2Fvar%2Frun%2Fpostgresql/dispatch",
  "postgres://127.0.0.1:15432/dispatch",
  "postgres://user@/dispatch?host=%2Ftmp%2Fstack&port=5433&sslmode=disable",
  "postgres://db.example.com/dispatch?host=localhost",
  "postgres://127.0.0.1:55432/dispatch?user=postgres&password=dispatch&connect_timeout=5",
])("a command that truncates its database takes %s", (url) => {
  expect(databaseUrlRefusal(url)).toBeUndefined();
});

test.each([
  ["", "not a postgres:// or postgresql:// URL"],
  ["postgres://db.example.com/dispatch", "it names db.example.com"],
  ["postgres://localhost/dispatch?host=localhost&host=db.example.com", "it names db.example.com"],
  ["postgres://localhost/dispatch?host =db.example.com", "a key other than host, port"],
  ["postgres://localhost/dispatch?hostaddr=203.0.113.5", "a key other than host, port"],
  ["postgres://localhost,db.example.com/dispatch", "more than one host"],
  ["postgres://localhost/dispatch?service=production", "a key other than host, port"],
  ["postgres:///dispatch?%73ervice=production", "a key other than host, port"],
  ["postgres:///dispatch", "no host"],
])("it refuses %s", (url, reason) => {
  expect(databaseUrlRefusal(url)).toContain(reason);
});

test.each([
  ["DISPATCH_E2E_STACKS", '[{"DATABASE_URL":"postgres://db.example.com/dispatch"}]'],
  ["PLAYWRIGHT_BASE_URL", "https://dispatch.example.com"],
])("it refuses to start while %s names another run's database", (variable, value) => {
  expect(otherRunRefusal({ [variable]: value })).toContain(`unset ${variable}`);
  expect(
    otherRunRefusal({ [variable]: "", DATABASE_URL: "postgres://localhost/x" })
  ).toBeUndefined();
});

const before = { ...process.env };
let directory: string | undefined;
afterEach(() => {
  process.env = { ...before };
  if (directory !== undefined) rmSync(directory, { force: true, recursive: true });
});

test("psql gets no variable that sends a URL's connection to another server", async () => {
  directory = mkdtempSync(join(tmpdir(), "psql-environment-"));
  const psql = join(directory, "psql");
  writeFileSync(psql, "#!/bin/sh\nenv\n");
  chmodSync(psql, 0o755);
  Object.assign(process.env, {
    PATH: `${directory}:${process.env.PATH}`,
    PGHOSTADDR: "203.0.113.5",
    PGSERVICE: "production",
    PGSERVICEFILE: "/services.conf",
    PGSSLMODE: "disable",
  });
  const seen = (await sqlAt("postgres://localhost/dispatch", ["select 1"])).split("\n");
  expect(seen.filter((line) => /^PG(HOSTADDR|SERVICE|SERVICEFILE)=/.test(line))).toEqual([]);
  expect(seen).toContain("PGSSLMODE=disable");
});
