import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { connect } from "node:net";
import path from "node:path";
import { SQL } from "bun";

// The rows of //bazel/bun:service_test, a bun_test with services and tools (bazel/bun/defs.bzl):
// each reads what the macro gives the run, so a macro that drops a service's URL, leaves the
// role's verifier below Bun's floor, runs no declared tool, mangles the `before` script or builds
// the copy's git index from anything but the target's declared source files fails its row here.

/** A variable the target must be given, or the row's failure naming it. */
function given(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === "")
    throw new Error(`${name} is unset: the macro gave the run no ${name}`);
  return value;
}

// Bun 1.4.4's SQL client refuses a SCRAM verifier of fewer than 4,096 iterations, and the postgres
// service's server stores one: a Bun target's Postgres is postgres_bun, whose server stores
// postgres's verifier at 4,096 (//bazel/postgres:server_bun), so Bun's own client connects.
test("Bun's SQL client connects to the postgres_bun service as the role its URL names, stored at 4,096 iterations", async () => {
  const sql = new SQL(given("LEGION_TEST_PG_DSN"));
  try {
    const [row] = await sql`select rolpassword from pg_authid where rolname = current_user`;
    expect(String(row.rolpassword)).toStartWith("SCRAM-SHA-256$4096:");
  } finally {
    await sql.close();
  }
});

test("the three Postgres variables name the same server", () => {
  const server = given("LEGION_TEST_PG_DSN");
  expect(given("DISPATCH_TEST_DATABASE_URL")).toBe(server);
  expect(given("BROKER_TEST_DATABASE_URL")).toBe(server);
});

test("the nats service's client URL answers with a nats-server's INFO line", async () => {
  const url = new URL(given("LEGION_TEST_NATS_URL"));
  const { promise, resolve, reject } = Promise.withResolvers<string>();
  const socket = connect(Number(url.port), url.hostname);
  let read = "";
  socket.setEncoding("utf8");
  socket.on("data", (chunk: string) => {
    read += chunk;
    const end = read.indexOf("\r\n");
    if (end >= 0) {
      socket.destroy();
      resolve(read.slice(0, end));
    }
  });
  socket.on("error", reject);
  // A bound on a real server's silence, not a wait: the row ends at the INFO line.
  socket.setTimeout(10_000, () => {
    socket.destroy();
    reject(new Error(`no INFO line from ${url.host} within 10 s`));
  });
  expect(await promise).toStartWith("INFO {");
  expect(given("LEGION_TEST_NATS_MONITOR_URL")).toStartWith("http://127.0.0.1:");
});

test("jj on PATH is the declared tool in the run's runfiles, and it runs", () => {
  const jj = Bun.which("jj");
  if (jj === null) throw new Error("no jj on PATH: the macro put no declared tool first on it");
  expect(jj).toStartWith(`${given("TEST_SRCDIR")}/`);
  const version = Bun.spawnSync([jj, "--version"]);
  expect(version.exitCode).toBe(0);
  expect(version.stdout.toString()).toStartWith("jj ");
});

// The macro hands a service_test's env to the runner as written and a native test's with each $
// doubled for Make expansion: a `before` whose $ reached bash doubled runs `$$(printf ran)`, which
// bash refuses, or prints the shell's pid for `$$LEGION_TEST_NATS_URL`.
test("the target's before ran as written, its command substitution and its variable expanded by bash", () => {
  expect(readFileSync(path.join(import.meta.dir, "before.out"), "utf8")).toBe(
    `ran ${given("LEGION_TEST_NATS_URL")}\n`
  );
});

// git_index: the copy's index holds the declared source files the copy holds, read from the
// target's own list (bazel/bun/defs.bzl's <name>_tracked), never from the checkout's index. A
// checkout whose index has dropped this file still runs this row green; a generated file (the list
// itself) is never tracked.
test("the copy's git index holds the target's declared source files and nothing an action wrote", () => {
  const root = path.resolve(import.meta.dir, "../..");
  const listed = Bun.spawnSync(["git", "ls-files", "-z"], { cwd: root });
  expect(listed.exitCode).toBe(0);
  const tracked = listed.stdout.toString().split("\0").filter(Boolean);
  expect(tracked).toContain("bazel/bun/service.test.ts");
  expect(tracked).toContain("bazel/bun/runner.sh");
  expect(tracked).toContain("bazel/tools/with-tools.sh");
  const untracked = Bun.spawnSync(["git", "ls-files", "--others", "-z"], { cwd: root });
  expect(untracked.exitCode).toBe(0);
  const runners = ["bazel/bun/runner.sh", "bazel/tools/with-tools.sh"];
  expect(
    untracked.stdout
      .toString()
      .split("\0")
      .filter((file) => runners.includes(file))
  ).toEqual([]);
  expect(tracked.filter((file) => file.endsWith("_tracked.txt"))).toEqual([]);
  expect(tracked.filter((file) => !existsSync(path.join(root, file)))).toEqual([]);
});
