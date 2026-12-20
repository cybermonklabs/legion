/** e2e/preview/postgres.sh's preview_postgres, started for real: a port-forward to the serving
 *  pod reaches its loopback ports, and Postgres's superuser can run a command and read a file, so
 *  a TCP connection without the pod's own password is refused, and the exported DATABASE_URL
 *  connects. It needs a Postgres server: PREVIEW_PG_BIN, else the newest version under
 *  /usr/lib/postgresql that holds initdb (the serving image's is 18). It skips where there is none,
 *  as in the remote test image. */
import { afterEach, beforeEach, expect, test } from "bun:test";
import { existsSync, readdirSync } from "node:fs";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const installed = existsSync("/usr/lib/postgresql")
  ? readdirSync("/usr/lib/postgresql")
      .map((version) => `/usr/lib/postgresql/${version}/bin`)
      .filter((dir) => existsSync(`${dir}/initdb`))
      .sort((a, b) => a.localeCompare(b, undefined, { numeric: true }))
  : [];
const bin = process.env.PREVIEW_PG_BIN ?? installed.at(-1) ?? "/usr/lib/postgresql/18/bin";
const preview = `${import.meta.dir}/../preview`;
let dir: string;

beforeEach(async () => {
  dir = await mkdtemp(join(tmpdir(), "preview-postgres-"));
  await mkdir(join(dir, "pg"));
  await mkdir(join(dir, "logs"));
});

afterEach(async () => {
  Bun.spawnSync([`${bin}/pg_ctl`, "-D", join(dir, "pg", "data"), "--mode", "immediate", "stop"], {
    stderr: "ignore",
    stdout: "ignore",
  });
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

test.skipIf(!existsSync(`${bin}/initdb`))(
  "TCP to the pod's Postgres needs the password that only DATABASE_URL holds",
  () => {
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
