import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { chmod, mkdir, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import type { StackDatabase } from "../harness-postgres";

const root = resolve(import.meta.dir, "../../../..");
const probe = join(root, "scripts/dispatch/production-probe.sh");
const issue = "INFRA-8072";
const repository = "example/fixture";
const reader = "production_probe_reader";
const relations = [
  "graph_tuples",
  "graph_tuple_transactions",
  "graph_transactions",
  "server_processes",
  "graph_legacy_arrivals",
  "graph_head_state",
  "graph_horizon",
  "schema_migrations",
  "graph_edges",
];
const storeColumns: Record<string, string> = {
  from_kind: "t.from_kind",
  from_id: "t.from_id",
  kind: "t.kind",
  to_kind: "t.to_kind",
  to_id: "t.to_id",
  created_at: "t.at",
  source_seq: "t.legacy_source_seq",
};

type Json = Record<string, unknown>;

interface Boundary {
  readonly S0: string;
  readonly observed_at: string;
}

let directory = "";
let restoreEnvironment: EnvironmentRestore | undefined;
let database: StackDatabase | undefined;
let sqlAt: (url: string, statements: readonly string[]) => Promise<string>;
let migratedView = "";
let storeView = "";
let home = "";
let path = "";
let remote = "";
let base = "";
let merge = "";
let fleet = "";
let readerScript = "";
let reads = "";
let pulls = "";
let instance = "";
let boundary: Boundary;
let nextXid = 1000;

const sql = (...statements: string[]) => sqlAt((database as StackDatabase).url, statements);

async function executable(file: string, text: string): Promise<void> {
  await writeFile(file, text);
  await chmod(file, 0o755);
}

async function spawn(command: string[], cwd: string, env: Record<string, string>) {
  const child = Bun.spawn(command, { cwd, env, stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout, stderr };
}

// A missing build or Postgres fails every row here, not a skip that hides the database rows.
beforeAll(async () => {
  const headBuild = process.env.PRODUCTION_PROBE_HEAD_BUILD;
  const provider = process.env.DISPATCH_E2E_PG_BIN;
  if (!headBuild || !provider) {
    throw new Error(
      "Set PRODUCTION_PROBE_HEAD_BUILD (a packages/envoy/scripts/build-dispatch-build.sh output) and DISPATCH_E2E_PG_BIN"
    );
  }
  directory = await mkdtemp(join(tmpdir(), "production-probe-db-"));
  const cleared = Object.keys(process.env).filter((key) =>
    /^(DISPATCH_|E2E_|FAKE_|PLAYWRIGHT_|DATABASE_URL$|PGHOSTADDR$)/.test(key)
  );
  restoreEnvironment = captureEnvironment([
    ...cleared,
    "TMPDIR",
    "DISPATCH_E2E_PG_BIN",
    "DISPATCH_E2E_REAL_BROKER",
    "DISPATCH_E2E_SERVER_BIN",
    "DISPATCH_E2E_SERVER_WEB_DIST",
  ]);
  for (const key of cleared) delete process.env[key];
  process.env.TMPDIR = directory;
  process.env.DISPATCH_E2E_PG_BIN = provider;
  process.env.DISPATCH_E2E_REAL_BROKER = "0";
  process.env.DISPATCH_E2E_SERVER_BIN = join(headBuild, "envoy-dispatch");
  process.env.DISPATCH_E2E_SERVER_WEB_DIST = join(headBuild, "web");
  // Harness modules capture their mode and ports at import, after this file owns them.
  const { stackPostgres } = await import("../harness-postgres");
  const postgres = stackPostgres({ dir: directory, run: String(process.pid) });
  if (postgres === undefined) throw new Error("DISPATCH_E2E_PG_BIN names no Postgres provider");
  database = await postgres.start(0);
  ({ sqlAt } = await import("../psql"));
  const { startHarness } = await import("../harness-start");
  // The head build's boot applies every migration of its commit, so each row reads the schema the
  // real migrations made. Its processes stop before any row starts.
  const harness = await startHarness({ env: { DATABASE_URL: database.url } });
  await harness.stop();

  await sql(
    `create role ${reader} nologin`,
    `grant usage on schema public to ${reader}`,
    `grant select on ${relations.map((name) => `public.${name}`).join(", ")} to ${reader}`,
    // No build of this source seals with an active close, so the rows below state the metadata an
    // active writer would leave, which the installed inert close would refuse at commit.
    "alter table public.graph_transactions disable trigger graph_transactions_close"
  );
  migratedView = await sql("select pg_catalog.pg_get_viewdef('public.graph_edges'::regclass)");
  const columns = (
    await sql(
      "select a.attname || '|' || pg_catalog.format_type(a.atttypid, a.atttypmod) " +
        "from pg_catalog.pg_attribute a where a.attrelid = 'public.graph_edges'::regclass " +
        "and a.attnum > 0 and not a.attisdropped order by a.attnum"
    )
  )
    .split("\n")
    .map((line) => line.split("|"));
  storeView = `select ${columns
    .map(([name, type]) => `${storeColumns[name]}::${type} as ${name}`)
    .join(", ")} from public.graph_tuples as t`;

  home = join(directory, "home");
  const vcs = versionControlEnvironment(home);
  const bin = join(directory, "bin");
  await mkdir(bin);
  const git = await gitBinary(directory);
  await symlink(git, join(bin, "git"));
  path = `${bin}:${process.env.PATH ?? ""}`;
  pulls = join(directory, "pulls");
  await mkdir(pulls);
  await executable(
    join(bin, "gh"),
    `#!/bin/sh
case "$1 $2" in
  "api repos/${repository}/pulls/"*)
    file="$GH_STUB_PULLS/\${2##*/}.json"
    if [ -f "$file" ]; then exec cat "$file"; fi
    ;;
esac
exit 1
`
  );
  reads = join(directory, "reads");
  readerScript = join(directory, "reader");
  await executable(
    readerScript,
    `#!/bin/sh
printf 'read\\n' >> "$PROBE_TEST_READS"
exec psql -X -q -w -v ON_ERROR_STOP=1 -A -t --single-transaction -c 'SET TRANSACTION READ ONLY' -f - "$PROBE_TEST_DATABASE_URL"
`
  );
  remote = join(directory, "remote");
  await mkdir(remote);
  const gitEnv = { ...vcs, PATH: process.env.PATH ?? "" };
  const run = async (...args: string[]) => {
    const result = await spawn(
      [git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", ...args],
      remote,
      gitEnv
    );
    if (result.code !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  const commit = async (message: string) => {
    await run("-c", "commit.gpgsign=false", "commit", "--quiet", "--allow-empty", "-m", message);
    return await run("rev-parse", "HEAD");
  };
  await run("init", "--quiet", "--initial-branch=main");
  base = await commit("earlier build");
  merge = await commit("required merge");
  fleet = await commit("serving build");
  await writeFile(
    join(pulls, "1.json"),
    JSON.stringify({
      number: 1,
      state: "closed",
      merged: true,
      merge_commit_sha: merge,
      base: { repo: { full_name: repository } },
    })
  );
});

afterAll(async () => {
  try {
    await database?.stop(false);
  } finally {
    restoreEnvironment?.();
    if (directory !== "") await rm(directory, { recursive: true, force: true });
  }
});

// The boundary is a minute old, so a heartbeat that lapsed a few seconds ago is inside its window
// however quickly a row reaches the probe.
beforeEach(async () => {
  instance = randomUUID();
  await writeFile(reads, "");
  await sql(
    "truncate public.graph_tuple_transactions, public.graph_transactions, public.graph_legacy_arrivals, public.graph_horizon",
    "delete from public.server_processes",
    "update public.graph_head_state set phase = 'complete', coverage_complete = true",
    "insert into public.graph_horizon (id, safe, safe_at) values (1, 0, now())",
    `create or replace view public.graph_edges as ${storeView}`,
    liveProcess(instance)
  );
  const [s0, observedAt] = (
    await sql(
      "select coalesce(max(seq), 0)::text || '|' || " +
        `to_char((clock_timestamp() - interval '1 minute') at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') ` +
        "from public.graph_tuples"
    )
  ).split("|");
  boundary = { S0: s0, observed_at: observedAt };
});

function liveProcess(id: string): string {
  return (
    "insert into public.server_processes (instance, commit, started_at, heartbeat_at, " +
    "graph_transaction_protocol, owner_lock_protocol, schema_version, schema_creatable) values " +
    `('${id}', '${fleet}', now() - interval '1 hour', now() + interval '1 minute', 1, 1, 1, 1)`
  );
}

async function tuple(): Promise<string> {
  return await sql(
    "with stated as (insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) " +
      "values ('issue', 'PROBE-1', 'probe_fixture', 'issue', 'PROBE-2', clock_timestamp(), " +
      `'{"kind":"service","id":"production-probe-fixture"}', 0) returning seq) select seq from stated`
  );
}

async function transaction(protocol: number): Promise<string> {
  const id = randomUUID();
  nextXid += 1;
  await sql(
    "insert into public.graph_transactions (id, xid, writer_kind, service, seq_floor, event_floor, protocol, discovery) " +
      `values ('${id}', '${nextXid}', 'service', 'production-probe-fixture', 0, 0, ${protocol}, 'scan')`
  );
  return id;
}

async function link(seq: string, transactionId: string): Promise<void> {
  await sql(`insert into public.graph_tuple_transactions values (${seq}, '${transactionId}', 1)`);
}

async function linkedTuple(protocol = 1): Promise<string> {
  const seq = await tuple();
  await link(seq, await transaction(protocol));
  return seq;
}

function history(records: Json[] = []): Json {
  return {
    issue,
    source: "fixture://owned-history",
    from: boundary.observed_at,
    through: new Date(Date.now() + 10 * 60_000).toISOString(),
    complete: true,
    pods_complete: true,
    command_jobs_complete: true,
    processes_complete: true,
    records: [
      {
        kind: "pod",
        commit: fleet,
        protocol: 1,
        generation: "1",
        from: boundary.observed_at,
        through: null,
        instances: [instance],
      },
      ...records,
    ],
  };
}

async function runProbe(options: { boundary?: boolean; history?: Json; user?: string } = {}) {
  const schemaVersion = Number(await sql("select max(version) from public.schema_migrations"));
  const answers: Record<string, Json> = {
    "/healthz": { ok: true, commit: fleet, fleet_commit: fleet, schema_version: schemaVersion },
    [`/api/v1/issues/${issue}`]: {
      key: issue,
      resolved_repo: repository,
      external_links: [{ kind: "pull_request", url: `https://github.com/${repository}/pull/1` }],
    },
    [`/api/v1/issues/${issue}/results`]: {
      issue,
      checks: [{ block_id: "c-production", compared_with: [] }],
    },
  };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const answer = answers[new URL(request.url).pathname];
      return answer === undefined
        ? Response.json({ error: "not found" }, { status: 404 })
        : Response.json(answer);
    },
  });
  try {
    const env: Record<string, string> = {
      ...versionControlEnvironment(home),
      PATH: path,
      TMPDIR: directory,
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      DISPATCH_TOKEN: "fixture-token",
      GH_STUB_PULLS: pulls,
      PROBE_TEST_READS: reads,
      PROBE_TEST_DATABASE_URL: `${(database as StackDatabase).url}&options=${encodeURIComponent(`-c role=${reader}`)}`,
      PRODUCTION_PROBE_REMOTE: remote,
      PRODUCTION_PROBE_DB_READER: readerScript,
      PRODUCTION_PROBE_DB_USER: options.user ?? reader,
    };
    if (options.boundary !== false) {
      const file = join(directory, "boundary.json");
      await writeFile(
        file,
        JSON.stringify({
          issue,
          database: "dispatch_e2e",
          ...boundary,
          recorded_in: `dispatch://${issue}/fixture-boundary`,
          initial_old_processes: [],
          initial_process_census_complete: true,
        })
      );
      env.PRODUCTION_PROBE_BOUNDARY = file;
    }
    if (options.history !== undefined) {
      const file = join(directory, "history.json");
      await writeFile(file, JSON.stringify(options.history));
      env.PRODUCTION_PROBE_HISTORY = file;
    }
    const result = await spawn(["bash", probe, "--issue", issue], root, env);
    let report: Json;
    try {
      report = JSON.parse(result.stdout);
    } catch {
      throw new Error(`the probe printed no JSON report:\n${result.stdout}\n${result.stderr}`);
    }
    expect(result.stdout).not.toContain(reader);
    return { code: result.code, report };
  } finally {
    server.stop(true);
  }
}

function codes(report: Json): string[] {
  return (report.reasons as { code: string }[]).map((item) => item.code);
}

async function rows(): Promise<string> {
  return await sql(
    "select pg_catalog.md5(pg_catalog.concat_ws('|', " +
      "(select pg_catalog.json_agg(t order by t.seq)::text from public.graph_tuples t where t.seq > " +
      `${boundary.S0}), ` +
      "(select pg_catalog.json_agg(l order by l.seq)::text from public.graph_tuple_transactions l), " +
      "(select pg_catalog.json_agg(m order by m.id)::text from public.graph_transactions m), " +
      "(select pg_catalog.json_agg(p order by p.instance)::text from public.server_processes p), " +
      "(select pg_catalog.json_agg(a order by a.kind, a.id)::text from public.graph_legacy_arrivals a), " +
      "(select pg_catalog.json_agg(h)::text from public.graph_head_state h), " +
      "(select pg_catalog.json_agg(h)::text from public.graph_horizon h)))"
  );
}

describe("the probe on a database the real migrations made", () => {
  test("a linked newer tuple passes in one read-only read, with no cluster history", async () => {
    const seq = await linkedTuple();
    const before = await rows();
    const { code, report } = await runProbe();
    expect(code).toBe(0);
    expect(report.reasons).toEqual([]);
    expect(await readFile(reads, "utf8")).toBe("read\n");
    expect(await rows()).toBe(before);
    const read = report.database as Json;
    expect(read.transaction_read_only).toBe("on");
    expect(read.newer).toBe(1);
    expect(read.S0).toBe(seq);
    expect(report.completed_newer_tuple_look).toBe(true);
    expect(report.cluster_history).toEqual({ provided: false });
    expect(report.view_arms).toEqual([
      expect.objectContaining({ number: 1, relation: "graph_tuples", moved: false }),
    ]);
    expect(report.process_counts).toEqual({ observed: 1, live: 1 });
  });

  test("a first look prints its boundary and completes no look", async () => {
    await linkedTuple();
    const s0 = await sql("select max(seq)::text from public.graph_tuples");
    const { code, report } = await runProbe({ boundary: false });
    expect(code).toBe(3);
    expect(codes(report)).toEqual(["first-observation"]);
    expect(report.completed_newer_tuple_look).toBe(false);
    expect(report.boundary).toEqual(
      expect.objectContaining({
        issue,
        database: "dispatch_e2e",
        S0: s0,
        initial_old_processes: [],
        initial_process_census_complete: true,
      })
    );
  });

  test("a look with no newer tuple is pending", async () => {
    const { code, report } = await runProbe();
    expect(code).toBe(3);
    expect(codes(report)).toEqual(["no-newer-tuples"]);
  });

  test("an unlinked tuple is pending without a history, and fails with a complete one", async () => {
    await tuple();
    const unproven = await runProbe();
    expect(unproven.code).toBe(3);
    expect(codes(unproven.report)).toEqual(["association-unproven"]);
    const proven = await runProbe({ history: history() });
    expect(proven.code).toBe(1);
    expect(codes(proven.report)).toEqual(["missing-association"]);
    expect(proven.report.no_old_writer_proven).toBe(true);
  });

  for (const row of [
    {
      name: "a command Job of an earlier build",
      history: () =>
        history([
          {
            kind: "command-job",
            commit: base,
            protocol: 0,
            generation: "0",
            from: boundary.observed_at,
            through: new Date().toISOString(),
            instances: [],
          },
        ]),
    },
    {
      name: "a history whose command Jobs are incomplete",
      history: () => ({ ...history(), command_jobs_complete: false }),
    },
  ]) {
    test(`an unlinked tuple stays pending beside ${row.name}`, async () => {
      await tuple();
      const { code, report } = await runProbe({ history: row.history() });
      expect(code).toBe(3);
      expect(codes(report)).toEqual(["association-unproven"]);
      expect(report.no_old_writer_proven).toBe(false);
    });
  }

  test("a link with no transaction row fails", async () => {
    await link(await tuple(), randomUUID());
    const { code, report } = await runProbe();
    expect(code).toBe(1);
    expect(codes(report)).toEqual(["missing-metadata"]);
  });

  test("a transaction row of protocol 0 is pending", async () => {
    await linkedTuple(0);
    const { code, report } = await runProbe();
    expect(code).toBe(3);
    expect(codes(report)).toEqual(["inactive-protocol"]);
  });

  test("a live protocol 0 process beside the new build keeps the look pending", async () => {
    await linkedTuple();
    await sql(
      "insert into public.server_processes (instance, commit, heartbeat_at, owner_lock_protocol) " +
        `values ('${randomUUID()}', '${fleet}', now() + interval '1 minute', 1)`
    );
    expect(await sql("select count(*) from public.graph_legacy_arrivals where kind = 'process'")).toBe(
      "1"
    );
    const { code, report } = await runProbe();
    expect(code).toBe(3);
    expect(codes(report)).toEqual([
      "old-live-writer",
      "bootstrap-unproven",
      "old-window-writer",
      "legacy-arrival",
    ]);
  });

  test("a protocol 0 process that lapsed inside the window keeps an unlinked tuple from failing", async () => {
    await tuple();
    const lapsed = randomUUID();
    // Registered at protocol 1 and then lowered, so no arrival stands in the window: this old
    // process arrived before the boundary and stopped beating inside it.
    await sql(
      liveProcess(lapsed),
      "update public.server_processes set graph_transaction_protocol = 0, " +
        `heartbeat_at = now() - interval '20 seconds' where instance = '${lapsed}'`
    );
    const { code, report } = await runProbe({ history: history() });
    expect(code).toBe(3);
    expect(codes(report)).toEqual(["old-window-writer", "association-unproven"]);
  });

  test("an arrival of protocol 0 since the boundary keeps an unlinked tuple from failing", async () => {
    await tuple();
    const gone = randomUUID();
    await sql(
      `insert into public.server_processes (instance, commit, owner_lock_protocol) values ('${gone}', '${fleet}', 1)`,
      `delete from public.server_processes where instance = '${gone}'`,
      // The arrival put the head back to reconciling; this row isolates the arrival itself.
      "update public.graph_head_state set phase = 'complete'"
    );
    const { code, report } = await runProbe({ history: history() });
    expect(code).toBe(3);
    expect(codes(report)).toEqual(["legacy-arrival", "association-unproven"]);
  });

  test("an unfinished bootstrap is pending", async () => {
    await linkedTuple();
    await sql("update public.graph_head_state set phase = 'bootstrapping', coverage_complete = false");
    const { code, report } = await runProbe();
    expect(code).toBe(3);
    expect(codes(report)).toEqual(["bootstrap-unproven"]);
  });

  test("a protocol migration missing from schema_migrations is pending", async () => {
    await linkedTuple();
    const saved = await sql(
      "select row_to_json(m)::text from public.schema_migrations m where m.version = 20261210183000"
    );
    await sql("delete from public.schema_migrations where version = 20261210183000");
    try {
      const { code, report } = await runProbe();
      expect(code).toBe(3);
      expect(codes(report)).toEqual(["schema-incomplete"]);
    } finally {
      await sql(
        "insert into public.schema_migrations select * from " +
          `pg_catalog.json_populate_record(null::public.schema_migrations, '${saved.replaceAll("'", "''")}')`
      );
    }
  });

  test("the migrated view's four moved arms keep the look pending", async () => {
    await linkedTuple();
    await sql(`create or replace view public.graph_edges as ${migratedView}`);
    const { code, report } = await runProbe();
    expect(code).toBe(3);
    expect(codes(report)).toEqual(["retained-moved-arm"]);
    const arms = report.view_arms as { relation: string; moved: boolean }[];
    expect(arms.filter((arm) => arm.moved).map((arm) => arm.relation)).toEqual([
      "comments",
      "comments",
      "block_refs",
      "document_blocks",
    ]);
    expect(arms.some((arm) => arm.relation === "asks" && !arm.moved)).toBe(true);
    expect(arms.some((arm) => arm.relation === "graph_tuples" && !arm.moved)).toBe(true);
  });

  test("another identity could not run", async () => {
    await linkedTuple();
    const { code, report } = await runProbe({ user: "another_identity" });
    expect(code).toBe(2);
    expect(codes(report)).toEqual(["read-identity"]);
  });

  test("a reader that may write a table it reads could not run", async () => {
    await linkedTuple();
    await sql(`grant insert on public.graph_tuples to ${reader}`);
    try {
      const { code, report } = await runProbe();
      expect(code).toBe(2);
      expect(codes(report)).toEqual(["read-grants"]);
    } finally {
      await sql(`revoke insert on public.graph_tuples from ${reader}`);
    }
  });

  test("a reader that cannot read a table could not run", async () => {
    await linkedTuple();
    await sql(`revoke select on public.graph_transactions from ${reader}`);
    try {
      const { code, report } = await runProbe();
      expect(code).toBe(2);
      expect(codes(report)).toEqual(["database-read"]);
    } finally {
      await sql(`grant select on public.graph_transactions to ${reader}`);
    }
  });
});
