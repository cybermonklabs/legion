/** e2e/preview/postgres.sh's preview_postgres, started for real: a port-forward to the serving
 *  pod reaches its loopback ports, and Postgres's superuser can run a command and read a file, so
 *  a TCP connection without the pod's own password is refused, and the exported DATABASE_URL
 *  connects.
 *
 *  It needs a PostgreSQL server's binaries: DISPATCH_E2E_PG_BIN, the directory of initdb and pg_ctl
 *  that the browser suite's harness takes (e2e/harness-postgres.ts), else PGBIN, which Bazel's
 *  postgresql_server tool sets for //packages/dispatch:bun_test_preview_postgres (the pinned
 *  PostgreSQL 18 of //bazel/postgres). Where neither names a directory holding initdb it skips and
 *  says why, unless DISPATCH_REQUIRE_PREVIEW_POSTGRES is 1, as that target sets it: then it fails,
 *  so the target cannot pass without starting a server. */
import { afterEach, beforeEach, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";

const named = [process.env.DISPATCH_E2E_PG_BIN, process.env.PGBIN].filter(
  (dir) => dir !== undefined && dir !== ""
);
const bin = named.find((dir) => existsSync(`${dir}/initdb`));
const required = process.env.DISPATCH_REQUIRE_PREVIEW_POSTGRES === "1";
const missing = `no PostgreSQL server: neither DISPATCH_E2E_PG_BIN nor PGBIN names a directory holding initdb (they name ${
  named.length === 0 ? "nothing" : named.join(", ")
})`;
if (bin === undefined && !required) console.warn(`preview-postgres.test.ts: skipped: ${missing}`);
const preview = `${import.meta.dir}/../preview`;
let dir: string;

beforeEach(async () => {
  // Under /tmp, not TMPDIR: the server's socket lives in the work directory, and a socket path
  // holds at most 107 bytes, which a test's TMPDIR under Bazel's output base can pass.
  dir = await mkdtemp("/tmp/preview-pg-");
  await mkdir(join(dir, "pg"));
  await mkdir(join(dir, "logs"));
});

afterEach(async () => {
  if (bin !== undefined) {
    Bun.spawnSync([`${bin}/pg_ctl`, "-D", join(dir, "pg", "data"), "--mode", "immediate", "stop"], {
      stderr: "ignore",
      stdout: "ignore",
    });
  }
  await rm(dir, { force: true, recursive: true });
});

function psql(url: string) {
  const env: Record<string, string | undefined> = { ...process.env };
  delete env.PGPASSWORD;
  delete env.PGPASSFILE;
  const run = Bun.spawnSync(["psql", "-X", "-w", "-At", url, "-c", "select 1"], {
    env,
    stderr: "pipe",
    stdout: "pipe",
  });
  return { code: run.exitCode, stderr: run.stderr.toString(), stdout: run.stdout.toString() };
}

test.skipIf(bin === undefined && !required)(
  "TCP to the pod's Postgres needs the password that only DATABASE_URL holds",
  () => {
    if (bin === undefined)
      throw new Error(`DISPATCH_REQUIRE_PREVIEW_POSTGRES is 1 and there is ${missing}`);

    // A free loopback port, which the OS gives and the listener gives back.
    const probe = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
    const port = probe.port;
    probe.stop(true);

    const started = Bun.spawnSync(
      [
        "bash",
        "-c",
        'source "$1" && preview_postgres "$2" "$3" "$4" "$5" && printf %s "$DATABASE_URL"',
        "start",
        `${preview}/postgres.sh`,
        bin,
        join(dir, "pg"),
        String(port),
        join(dir, "logs"),
      ],
      { stderr: "pipe", stdout: "pipe" }
    );
    expect(started.stderr.toString()).toBe("");
    expect(started.exitCode).toBe(0);
    const url = started.stdout.toString();
    expect(url).toMatch(
      new RegExp(
        `^postgres://postgres:[A-Za-z0-9]{20,}@127\\.0\\.0\\.1:${port}/dispatch_preview\\?sslmode=disable$`
      )
    );
    expect(existsSync(join(dir, "pg", "password"))).toBe(false);

    const bare = psql(`postgres://postgres@127.0.0.1:${port}/postgres?sslmode=disable`);
    expect(bare.code).not.toBe(0);
    expect(bare.stdout).toBe("");
    expect(bare.stderr).toMatch(/password/);

    const wrong = psql(`postgres://postgres:wrong@127.0.0.1:${port}/postgres?sslmode=disable`);
    expect(wrong.code).not.toBe(0);
    expect(wrong.stderr).toContain("password authentication failed");

    expect(psql(url)).toMatchObject({ code: 0, stdout: "1\n" });
  },
  // initdb and the first start take seconds on a busy machine.
  60_000
);
