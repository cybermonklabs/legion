import { expect, test } from "bun:test";
import { execFileSync, type SpawnSyncReturns, spawnSync } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { readScenario } from "./production-read-evidence";
import { withoutReadCredentials } from "./production-read-receipt";
import { runId, scenario } from "./production-read-shell.fixture";
import type { RegistryEvidence, RegistryPhase } from "./production-registry-evidence";

const reader = fileURLToPath(new URL("./production-read.ts", import.meta.url));
const instance = "caa00000-0000-4000-8000-000000000001";
const second = "caa00000-0000-4000-8000-000000000002";

function runFixture(
  exercise: (fixture: {
    setRows: (sql: string) => void;
    queryAsReader: (sql: string) => SpawnSyncReturns<string>;
    read: (
      phase: RegistryPhase,
      version?: number,
      creatable?: number,
      role?: string
    ) => SpawnSyncReturns<string>;
    origin: string;
  }) => void
) {
  const toolEnv = withoutReadCredentials(process.env);
  const pgbin =
    process.env.PGBIN ??
    execFileSync("pg_config", ["--bindir"], { encoding: "utf8", env: toolEnv }).trim();
  const directory = mkdtempSync(join(tmpdir(), "safe-delete-registry-"));
  const data = join(directory, "postgres");
  const server = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  const port = server.port;
  server.stop();
  const origin = `http://127.0.0.1:${port}`;
  const command = (tool: string, args: string[]) =>
    execFileSync(join(pgbin, tool), args, { encoding: "utf8", timeout: 10_000, env: toolEnv });
  const sql = (role: string, statement: string) =>
    spawnSync(join(pgbin, "psql"), ["-X", "-v", "ON_ERROR_STOP=1", "-q", "-c", statement], {
      encoding: "utf8",
      timeout: 5_000,
      env: {
        PATH: pgbin,
        PGHOST: "127.0.0.1",
        PGPORT: String(port),
        PGUSER: role,
        PGDATABASE: "postgres",
      },
    });
  const admin = (statement: string) => {
    const result = sql("postgres", statement);
    expect(result.status, result.stderr).toBe(0);
  };
  let running = false;
  try {
    command("initdb", ["-D", data, "-U", "postgres", "--auth=trust", "--no-locale"]);
    command("pg_ctl", [
      "start",
      "-D",
      data,
      "-l",
      join(directory, "postgres.log"),
      "-w",
      "-o",
      `-h 127.0.0.1 -p ${port} -c unix_socket_directories=`,
    ]);
    running = true;
    admin(`
      CREATE ROLE registry_reader LOGIN;
      CREATE ROLE denied_reader LOGIN;
      CREATE TABLE public.server_processes (
        instance uuid PRIMARY KEY, heartbeat_at timestamptz NOT NULL,
        schema_version integer NOT NULL, schema_creatable integer NOT NULL,
        private_note text NOT NULL DEFAULT 'outside the grant'
      );
      GRANT SELECT (instance, heartbeat_at, schema_version, schema_creatable)
        ON public.server_processes TO registry_reader;
    `);
    exercise({
      origin,
      setRows: (statement) => admin(`TRUNCATE public.server_processes; ${statement}`),
      queryAsReader: (statement) => sql("registry_reader", statement),
      read: (phase, version = 23, creatable = 18, role = "registry_reader") => {
        const resultDirectory = mkdtempSync(join(directory, "read-"));
        return spawnSync(
          process.execPath,
          ["--no-env-file", reader, "registry", runId, phase, String(version), String(creatable)],
          {
            encoding: "utf8",
            timeout: 5_000,
            env: {
              PATH: `${pgbin}:${process.env.PATH ?? ""}`,
              DISPATCH_URL: origin,
              DISPATCH_CHECK_MODE: "test",
              DISPATCH_CHECK_DIR: resultDirectory,
              DISPATCH_CHECK_DATABASE_URL: `postgresql://${role}@127.0.0.1:${port}/postgres`,
              DISPATCH_CHECK_REGISTRY_DATABASE_URL: `postgresql://registry_reader@127.0.0.1:${port}/wrong_database`,
            },
          }
        );
      },
    });
  } finally {
    if (running) command("pg_ctl", ["stop", "-D", data, "-w", "-m", "fast"]);
    rmSync(directory, { recursive: true, force: true });
  }
}

function row(id: string, version: number, creatable: number, expired = false) {
  const heartbeat = expired ? "now() - interval '16 seconds'" : "now()";
  return `INSERT INTO public.server_processes (instance, heartbeat_at, schema_version, schema_creatable)
    VALUES ('${id}', ${heartbeat}, ${version}, ${creatable});`;
}

test("registry mode uses the restricted login and binds each usable reading to its socket phase", () => {
  runFixture(({ setRows, queryAsReader, read, origin }) => {
    for (const columns of ["*", "private_note"]) {
      const denied = queryAsReader(`SELECT ${columns} FROM public.server_processes`);
      expect(denied.status).toBe(1);
      expect(denied.stderr).toContain("permission denied");
    }
    const held = (phase: RegistryPhase, version: number, creatable: number): RegistryEvidence => {
      const result = read(phase, version, creatable);
      expect(result.status, result.stderr).toBe(0);
      return JSON.parse(result.stdout);
    };
    setRows(row(instance, 23, 18) + row(second, 25, 25, true));
    const page1 = held("page-step-1", 23, 18);
    expect(page1.snapshot.live.map(({ instance }) => instance)).toEqual([instance]);
    expect(page1.snapshot.served).toEqual({ version: 23, creatable: 18 });
    const page1After = held("page-step-1-after-auth", 23, 18);
    expect(page1After.snapshot.live.map(({ instance }) => instance)).toEqual([instance]);
    expect(page1After.receipt.requestRef).not.toBe(page1.receipt.requestRef);
    expect(page1After.receipt.outputRef).not.toBe(page1.receipt.outputRef);
    expect(page1After.receipt.sqlSha256).toBe(page1.receipt.sqlSha256);
    const cli1 = held("cli-step-1", 23, 18);
    const page1Second = held("page-step-1-second", 23, 18);
    const cli1Second = held("cli-step-1-second", 23, 18);
    setRows(row(instance, 25, 25));
    const page3 = held("page-step-3", 25, 25);
    const cli3 = held("cli-step-3", 25, 25);
    expect(page3.snapshot.live).toMatchObject([{ schema_version: 25, schema_creatable: 25 }]);

    const saved = JSON.parse(scenario);
    saved.mode = "test";
    saved.origin = origin;
    saved.documents[0].registry = [page1, page1Second, page3];
    saved.documents[1].registry = [cli1, cli1Second, cli3];
    expect(
      readScenario(saved).documents[0].registry?.map(({ snapshot }) => snapshot.phase)
    ).toEqual(["page-step-1", "page-step-1-second", "page-step-3"]);
    saved.documents[0].registry[0] = { ...page1, requestedAt: page1.capturedAt - 15_000 };
    expect(() => readScenario(saved)).toThrow("the page-step-1 registry evidence is too old");
    saved.documents[0].registry[0] = page1;
    saved.documents[0].registry[1] = { ...page1Second, receipt: page1.receipt };
    expect(() => readScenario(saved)).toThrow(
      "the output does not refer to the requested query, run and database origin"
    );

    const refuses = (result: SpawnSyncReturns<string>, reason: string) => {
      expect(result.status, result.stderr).toBe(3);
      expect(result.stdout).toBe("");
      expect(result.stderr).toContain(reason);
    };
    refuses(read("page-step-1", 25, 25, "denied_reader"), "registry read failed");
    refuses(read("page-step-1", 23, 18), "live registry pair differs");
    refuses(read("page-step-1-after-auth", 23, 18), "live registry pair differs");
    refuses(read("page-step-1", 0, 0), "served manifest pair is invalid");
    setRows(row(instance, 23, 18) + row(second, 25, 25));
    refuses(read("page-step-1"), "live registry pair differs");
    setRows(row(instance, 23, 18, true));
    refuses(read("page-step-1"), "returned no live row");
    refuses(read("page-step-1-after-auth"), "returned no live row");
  });
}, 30_000);
