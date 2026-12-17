import { afterAll, beforeAll, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";

import { dropDatabase, resetSession, sql, sqlAt } from "../psql";
import { ageConfirmation } from "../refused-sign-in";

/** The PostgreSQL server this run may make a database on, as e2e/__tests__/psql-session.test.ts
 *  takes it: an issue pod or a developer names it, and a run with none skips the rows below rather
 *  than fake psql's answers. */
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

/** This file's own database, holding a `people` table with the two columns `ageConfirmation`
 *  reads and writes. The sign-in row of e2e/signin.multiprocess.e2e.ts runs the helper on the
 *  server's real table. */
const database = `dispatch_refused_sign_in_${randomUUID().replaceAll("-", "_")}`;
let restoreNames: (() => void) | undefined;

beforeAll(async () => {
  if (!live) return;
  await sqlAt(server, [`create database ${database}`]);
  restoreNames = captureEnvironment([
    "DATABASE_URL",
    "PLAYWRIGHT_BASE_URL",
    "PLAYWRIGHT_DATABASE_URL",
  ]);
  const url = new URL(server);
  url.pathname = `/${database}`;
  process.env.DATABASE_URL = url.href;
  delete process.env.PLAYWRIGHT_BASE_URL;
  delete process.env.PLAYWRIGHT_DATABASE_URL;
  await sql("CREATE TABLE people (email text PRIMARY KEY, confirmed_at timestamptz)");
}, 60_000);

afterAll(async () => {
  restoreNames?.();
  resetSession();
  if (!live) return;
  await dropDatabase(server, database);
}, 60_000);

/** The seconds since `email`'s confirmation; 0 for none, since psql prints a null as nothing. */
const ageSeconds = async (email: string) =>
  Number(
    await sql(
      `SELECT extract(epoch FROM now() - confirmed_at) FROM people WHERE email = '${email}'`
    )
  );

// The sign-out on main forgets the confirmation (People.End sets confirmed_at to null), and a
// browser check ages it after that sign-out: the helper dates it back all the same.
test.skipIf(!live)("dates back a confirmation a sign-out forgot, and one that is set", async () => {
  await sql(
    "INSERT INTO people VALUES ('forgotten@example.com', NULL), ('confirmed@example.com', now())"
  );

  await ageConfirmation(" Forgotten@Example.com ", 7_200_000);
  await ageConfirmation("confirmed@example.com", 7_200_000);

  for (const email of ["forgotten@example.com", "confirmed@example.com"]) {
    const age = await ageSeconds(email);
    expect(
      age >= 7200 && age <= 7202,
      `${email}'s confirmation is ${age} s old, want 7200 to 7202: the helper writes now() less ` +
        "two hours, and this read takes its own now() a moment later, which a busy machine can " +
        "stretch to a second or two"
    ).toBe(true);
  }
});

test.skipIf(!live)(
  "refuses an address with no people row, naming it, and writes nothing",
  async () => {
    await expect(ageConfirmation("nobody@example.com", 7_200_000)).rejects.toThrow(
      "nobody@example.com has no people row to date back: they never signed in"
    );
    expect(await sql("SELECT count(*) FROM people WHERE email = 'nobody@example.com'")).toBe("0");
  }
);
