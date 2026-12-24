import { afterAll, beforeAll, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";

import { dropDatabase, resetSession, sql, sqlAt } from "./psql";
import { ageConfirmation } from "./refused-sign-in";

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
  await sql(
    "CREATE TABLE people (email text PRIMARY KEY, refresh_token text, confirmed_at timestamptz, " +
      "CHECK ((refresh_token IS NULL) = (confirmed_at IS NULL)))"
  );
}, 60_000);

afterAll(async () => {
  restoreNames?.();
  resetSession();
  if (!live) return;
  await dropDatabase(server, database);
}, 60_000);

test.skipIf(!live)(
  "dates back a confirmation, and leaves a forgotten sign-in as it is",
  async () => {
    await sql(
      "INSERT INTO people VALUES ('forgotten@example.com', NULL, NULL), " +
        "('confirmed@example.com', 'sealed', now())"
    );

    await ageConfirmation(" Forgotten@Example.com ", 7_200_000);
    await ageConfirmation("confirmed@example.com", 7_200_000);

    const age = Number(
      await sql(
        "SELECT extract(epoch FROM now() - confirmed_at) FROM people " +
          "WHERE email = 'confirmed@example.com'"
      )
    );
    expect(
      age >= 7200 && age <= 7202,
      `confirmed@example.com's confirmation is ${age} s old, want 7200 to 7202: the helper ` +
        "writes now() less two hours, and this read takes its own now() a moment later, which a " +
        "busy machine can stretch to a second or two"
    ).toBe(true);
    expect(
      await sql(
        "SELECT refresh_token IS NULL AND confirmed_at IS NULL FROM people " +
          "WHERE email = 'forgotten@example.com'"
      ),
      "the forgotten sign-in's row holds no refresh token and no confirmation"
    ).toBe("t");
  }
);

test.skipIf(!live)(
  "refuses an address with no people row, naming it, and writes nothing",
  async () => {
    await expect(ageConfirmation("nobody@example.com", 7_200_000)).rejects.toThrow(
      "nobody@example.com has no people row to date back: they never signed in"
    );
    expect(await sql("SELECT count(*) FROM people WHERE email = 'nobody@example.com'")).toBe("0");
  }
);
