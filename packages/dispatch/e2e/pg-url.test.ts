import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { DatabaseUrlRefused, splitDatabaseUrl } from "./pg-url";
import { sqlAt } from "./psql";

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
  expect(await sqlAtWith({ PGSERVICE: "fixture" }, url)).toBeInstanceOf(DatabaseUrlRefused);
});

test.each([
  ["a URL with no password", "postgres://tester:@127.0.0.1/postgres", { PGSERVICE: "fixture" }],
  ["an empty PGSERVICE", "postgres://tester:not-a-secret@127.0.0.1/postgres", { PGSERVICE: "" }],
  [
    "a service file alone",
    "postgres://tester:not-a-secret@127.0.0.1/postgres",
    { PGSERVICEFILE: "/fixture-services" },
  ],
] as const)("psql is looked up for %s", async (_name, url, env) => {
  expect(await sqlAtWith(env, url)).toMatchObject({ code: "ENOENT" });
});
