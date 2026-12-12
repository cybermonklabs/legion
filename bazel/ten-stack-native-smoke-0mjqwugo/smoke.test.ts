import { expect, test } from "bun:test";
import { SQL } from "bun";
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { tmpdir } from "node:os";

test("owned PostgreSQL alias and declared compiler work without job URLs", async () => {
  expect(process.env.LEGION_TEST_PG_DSN).toBe("");
  expect(process.env.BROKER_TEST_DATABASE_URL).toBe("");
  const endpoint = new URL(process.env.DISPATCH_TEST_DATABASE_URL!);
  expect(endpoint.hostname).toBe("127.0.0.1");
  expect(Number(endpoint.port)).toBeGreaterThan(0);
  const sql = new SQL(endpoint.toString());
  const database = "owned_probe_" + crypto.randomUUID().replaceAll("-", "");
  const work = mkdtempSync(join(tmpdir(), "declared-go-smoke-"));
  let created = false;
  try {
    const [settings] = await sql`select current_setting('max_connections') as connections,
      current_setting('pg_textsearch.compress_segments') as compression,
      current_setting('server_encoding') as encoding`;
    expect(settings).toEqual({connections: "1030", compression: "off", encoding: "UTF8"});
    await sql.unsafe(`create database ${database}`);
    created = true;
    const target = new URL(endpoint);
    target.pathname = "/" + database;
    const owned = new SQL(target.toString());
    try {
      await owned`create table actual_values(value integer not null)`;
      await owned`insert into actual_values values (42)`;
      expect(await owned.unsafe<{ value: number }[]>("select value from actual_values")).toEqual([{value: 42}]);
    } finally { await owned.close(); }
    const go = Bun.which("go")!;
    const runfiles = process.env.RUNFILES_DIR!;
    const declared = realpathSync(join(runfiles, process.env.PROBE_DECLARED_GO!));
    expect(realpathSync(go)).toBe(declared);
    expect(realpathSync(process.env.GOROOT!)).toBe(dirname(dirname(declared)));
    expect(process.env.GOPROXY).toStartWith("file://");
    expect(process.env.GOSUMDB).toBe("off");
    writeFileSync(join(work, "main.go"), 'package main\nimport "fmt"\nfunc main() { fmt.Print("compiler-and-owned-database") }\n');
    const compile = Bun.spawn([go, "build", "-p=1", "-o", join(work, "hello"), join(work, "main.go")], {
      env: {...process.env, GOMAXPROCS: "2", GOMEMLIMIT: "1536MiB"},
      stdout: "pipe", stderr: "pipe", signal: AbortSignal.timeout(60_000), killSignal: "SIGINT"
    });
    const stderr = await new Response(compile.stderr).text();
    expect(await compile.exited, stderr).toBe(0);
    const ran = Bun.spawnSync([join(work, "hello")]);
    expect(ran.exitCode).toBe(0);
    expect(ran.stdout.toString()).toBe("compiler-and-owned-database");
    mkdirSync("artifacts", {recursive: true});
    writeFileSync("artifacts/ten-stack-smoke.json", JSON.stringify({
      settings, database_roundtrip: 42, go_executable: declared, go_proxy: process.env.GOPROXY,
      compiler_output: ran.stdout.toString(), owner: process.env.TEST_TARGET,
      legacy_service_urls_absent: true
    }) + "\n");
  } finally {
    if (created) await sql.unsafe(`drop database ${database} with (force)`);
    await sql.close();
    rmSync(work, {recursive: true});
  }
}, 90_000);
