import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { DatabaseUrlRefused, splitDatabaseUrl } from "./pg-url";
import { createServerDatabase, sqlAt } from "./psql";

const corpus: {
  accepted: { url: string; bare: string; password: string | null }[];
  refused: { url: string }[];
} = JSON.parse(
  readFileSync(new URL("../../envoy/scripts/fixtures/pg-url.json", import.meta.url), "utf8")
);

test.each(corpus.accepted)("splits $url", ({ url, bare, password }) => {
  expect(splitDatabaseUrl(url)).toEqual({ url: bare, password: password ?? undefined });
});

test.each(corpus.refused)("refuses $url without printing it", ({ url }) => {
  let refusal: unknown;
  try {
    splitDatabaseUrl(url);
  } catch (error) {
    refusal = error;
  }
  expect(refusal).toBeInstanceOf(DatabaseUrlRefused);
  for (const hidden of [url, "not-a-secret", "127.0.0.1"]) {
    expect(String(refusal)).not.toContain(hidden);
  }
});

async function sqlAtWith(env: Record<string, string>, url: string): Promise<unknown> {
  const names = ["PATH", "PGSERVICE", "PGSERVICEFILE"];
  const saved = names.map((name) => [name, process.env[name]] as const);
  for (const name of names) delete process.env[name];
  Object.assign(process.env, { PATH: "/nonexistent-pg-url-test" }, env);
  try {
    return await sqlAt(url, ["select 1"]).then(
      () => undefined,
      (error: unknown) => error
    );
  } finally {
    for (const [name, value] of saved) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
  }
}

test.each([
  "postgres://tester:not-a-secret@127.0.0.1/postgres",
  "postgres://tester@127.0.0.1/postgres?password=",
])("psql is not started for %s where PGSERVICE selects a service", async (url) => {
  for (const service of ["fixture", ""]) {
    expect(await sqlAtWith({ PGSERVICE: service }, url)).toBeInstanceOf(DatabaseUrlRefused);
  }
});

test.each([
  ["a URL with no password", "postgres://tester:@127.0.0.1/postgres", { PGSERVICE: "fixture" }],
  [
    "a service file alone",
    "postgres://tester:not-a-secret@127.0.0.1/postgres",
    { PGSERVICEFILE: "/fixture-services" },
  ],
] as const)("psql is looked up for %s", async (_name, url, env) => {
  expect(await sqlAtWith(env, url)).toMatchObject({ code: "ENOENT" });
});

const makeDirectory = temporaryDirectories("dispatch-psql-discovery");

test.if(process.platform === "linux").each([0, 36])(
  "database creation only proceeds after a successful catalog query (signal %d)",
  async (signal) => {
    const directory = makeDirectory();
    const calls = join(directory, "queries");
    writeFileSync(calls, "");
    writeFileSync(
      join(directory, "psql"),
      `#!/bin/sh
case "$*" in
  *'select datname from pg_database'*)
    printf 'catalog\\n' >> "$PSQL_TEST_CALLS"
    ${signal === 0 ? "exit 0" : `kill -${signal} "$$"`}
    ;;
  *'create database scratch_database'*)
    printf 'create\\n' >> "$PSQL_TEST_CALLS"
    ;;
  *) exit 91 ;;
esac
`,
      { mode: 0o700 }
    );
    const restore = captureEnvironment(["PATH", "PSQL_TEST_CALLS"]);
    let refusal: unknown;
    try {
      process.env.PATH = directory;
      process.env.PSQL_TEST_CALLS = calls;
      await createServerDatabase("postgres://fixture@127.0.0.1/postgres", "scratch_database");
    } catch (error) {
      refusal = error;
    } finally {
      restore();
    }

    const commands = readFileSync(calls, "utf8").trim().split("\n");
    if (signal === 0) {
      expect(commands).toEqual(["catalog", "create"]);
      expect(refusal).toBeUndefined();
    } else {
      expect(commands).toEqual(["catalog"]);
      expect(refusal).toMatchObject({ signal });
    }
  }
);
