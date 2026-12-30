import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("hookless-reset");
const pgScratch = temporaryDirectories("hr", {
  root: socketRoot("hookless-reset.test.ts's Postgres socket", (candidate) =>
    socketPathRefusal(
      join(candidate, "hr-XXXXXX", "dispatch-e2e-run-XXXXXX", "worker-0", ".s.PGSQL.5432")
    )
  ),
});
const directory = join(import.meta.dir, "..");

function input(variable: string, runfileVariable: string): string {
  const supplied = process.env[variable];
  if (supplied) return supplied;
  const runfile = process.env[runfileVariable];
  const runfiles = process.env.TEST_SRCDIR;
  if (runfile && runfiles) return join(runfiles, runfile);
  throw new Error(`${variable} must name this hookless reset test's input`);
}

test("a hookless reset stops before SQL and restarts on the same port with the saved cookie", async () => {
  const root = scratch();
  const tmp = pgScratch();
  const server = input(
    "DISPATCH_E2E_HOOKLESS_SERVER_BIN",
    "BUN_RUNNER_RUNFILE_ONLY_HOOKLESS_SERVER"
  );
  const template = input("DISPATCH_E2E_PG_TEMPLATE", "BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE");
  const web = input("DISPATCH_E2E_WEB_DIST", "BUN_RUNNER_RUNFILE_ONLY_WEB_DIST");
  const pgBin = process.env.DISPATCH_E2E_PG_BIN || process.env.PGBIN;
  if (!pgBin)
    throw new Error("DISPATCH_E2E_PG_BIN or PGBIN must name the isolated Postgres binaries");
  const connections = process.env.DISPATCH_E2E_PG_CONNECTIONS;
  const binaries = connections
    ? undefined
    : input("DISPATCH_E2E_BINARIES", "BUN_RUNNER_RUNFILE_ONLY_BINARIES");
  writeFileSync(join(root, "settings.json"), JSON.stringify({ settings: [] }));
  const wrapper = join(root, "dispatch");
  writeFileSync(
    wrapper,
    `#!/bin/bash
set -eu
root=\${0%/*}
if [ "\${1:-}" = settings ]; then exec cat "$root/settings.json"; fi
printf '%s\\n' "$$" >> "$root/pids"
exec ${JSON.stringify(server)} "$@"
`,
    { mode: 0o755 }
  );
  const driver = `
import assert from "node:assert/strict";
import { readFileSync, statSync } from "node:fs";
import { startStacks, stopStacks } from ${JSON.stringify(join(import.meta.dir, "harness-pool.ts"))};
import { harnessListeners } from ${JSON.stringify(join(import.meta.dir, "harness-listeners.ts"))};
if (process.env.DISPATCH_E2E_PG_CONNECTIONS === undefined) {
  const child = Bun.spawn([${JSON.stringify(join(binaries ?? "", "connections"))}], {
    stdout: "pipe", stderr: "pipe",
  });
  const [status, stdout, stderr] = await Promise.all([
    child.exited, new Response(child.stdout).text(), new Response(child.stderr).text(),
  ]);
  assert.equal(status, 0, stderr);
  assert.match(stdout.trim(), /^[1-9][0-9]*$/);
  process.env.DISPATCH_E2E_PG_CONNECTIONS = stdout.trim();
}
try {
  const [stack] = await startStacks(1, {
    databaseTemplate: ${JSON.stringify(template)},
    listeners: harnessListeners.filter(({ key }) => key !== "plainHttp"),
  });
  assert.notEqual(stack.env.DISPATCH_E2E_CONTROL_PORT, undefined);
  Object.assign(process.env, stack.env);
  const { ApiError, baseUrl, quiesceDocuments, userHeaders } = await import(${JSON.stringify(join(import.meta.dir, "api.ts"))});
  const { resetDatabase } = await import(${JSON.stringify(join(import.meta.dir, "reset.ts"))});
  const { setDocumentDeleteFlag } = await import(${JSON.stringify(join(import.meta.dir, "safe-delete.ts"))});
  const { sql } = await import(${JSON.stringify(join(import.meta.dir, "psql.ts"))});
  await assert.rejects(quiesceDocuments(), (error) => error instanceof ApiError && error.status === 404);
  const flag = stack.env.DISPATCH_E2E_DOCUMENT_DELETE_FILE;
  const originalFlag = statSync(flag);
  assert.equal(readFileSync(flag, "utf8").trim(), "off");
  await setDocumentDeleteFlag("a", "project:CORE");
  assert.equal(readFileSync(flag, "utf8").trim(), "project:CORE");
  assert.notEqual(statSync(flag).ino, originalFlag.ino);
  for (const value of ["project:", "project:lower", "invalid"]) {
    await assert.rejects(setDocumentDeleteFlag("a", value), /off, on, or project:<KEY>/);
    assert.equal(readFileSync(flag, "utf8").trim(), "project:CORE");
  }
  const headers = await userHeaders("alice");
  const signedIn = await fetch(baseUrl + "/auth/whoami", { headers, redirect: "manual" });
  assert.equal(signedIn.status, 200, await signedIn.clone().text());
  assert.equal((await signedIn.json()).login, "alice");
  const before = await sql("select instance::text from server_processes");
  assert.match(before, /^[0-9a-f-]{36}$/);
  const pids = () => readFileSync(${JSON.stringify(join(root, "pids"))}, "utf8").trim().split("\\n").map(Number);
  assert.equal(pids().length, 1);
  const oldPid = pids()[0];
  await sql(
    "insert into people (email) values ('carol')",
    "create table reset_order_witness (live bigint not null)",
    "create function reset_order_note() returns trigger language plpgsql as $$ begin insert into reset_order_witness select count(*) from server_processes; return null; end $$",
    "create trigger reset_order_note after delete on people for each statement execute function reset_order_note()"
  );
  assert.equal(await sql("select count(*) from people where email = 'carol'"), "1");
  const requests = [];
  const request = globalThis.fetch;
  globalThis.fetch = (...args) => {
    const target = args[0];
    requests.push(new URL(target instanceof Request ? target.url : String(target)).pathname);
    return request(...args);
  };
  try {
    await resetDatabase();
  } finally {
    globalThis.fetch = request;
  }
  assert.equal(requests.includes("/api/v1/artifacts/_test/quiesce"), false);
  assert.equal(readFileSync(flag, "utf8").trim(), "off");
  assert.equal(await sql("select string_agg(email, ',' order by email) from people"), "alice,bob");
  const duringReset = await sql("select count(*)::text || ':' || min(live)::text || ':' || max(live)::text from reset_order_witness");
  assert.match(duringReset, /^[1-9][0-9]*:0:0$/);
  const after = await sql("select instance::text from server_processes");
  assert.match(after, /^[0-9a-f-]{36}$/);
  assert.notEqual(after, before);
  assert.equal(pids().length, 2);
  assert.notEqual(pids()[1], oldPid);
  assert.throws(() => process.kill(oldPid, 0), { code: "ESRCH" });
  const anonymous = await fetch(baseUrl + "/auth/whoami", { redirect: "manual" });
  assert.equal(anonymous.status, 401, await anonymous.text());
  const who = await fetch(baseUrl + "/auth/whoami", { headers, redirect: "manual" });
  assert.equal(who.status, 200, await who.clone().text());
  assert.equal((await who.json()).login, "alice");
  console.log(JSON.stringify({
    before, after, duringReset, pids: pids(), baseUrl,
    people: await sql("select string_agg(email, ',' order by email) from people"),
    savedCookieStatus: who.status,
  }));
} catch (error) {
  console.error(error);
  process.exitCode = 1;
} finally {
  await stopStacks(false);
}
`;
  const child = Bun.spawn(["timeout", "--kill-after=5s", "50s", process.execPath, "-e", driver], {
    cwd: directory,
    env: {
      HOME: process.env.HOME,
      LANG: "C.UTF-8",
      LC_ALL: "C.UTF-8",
      PATH: `${pgBin}:${dirname(process.execPath)}:${process.env.PATH ?? "/usr/bin:/bin"}`,
      TMPDIR: tmp,
      DISPATCH_E2E_AGENT_SECRETS_URL: "",
      DISPATCH_E2E_CPU_BUDGET: "2",
      DISPATCH_E2E_EMBEDDER: "1",
      DISPATCH_E2E_NO_TEST_HOOKS: "1",
      DISPATCH_E2E_PG_BIN: pgBin,
      ...(connections ? { DISPATCH_E2E_PG_CONNECTIONS: connections } : {}),
      DISPATCH_E2E_PROCESSES: "1",
      DISPATCH_E2E_REAL_BROKER: "0",
      DISPATCH_E2E_RELEASE_LOG_DIR: root,
      DISPATCH_E2E_SERVER_BIN: wrapper,
      DISPATCH_E2E_WEB_DIST: web,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code === 124 || code === 137) throw new Error(`hookless reset child did not end: ${stderr}`);
  expect(code, stderr).toBe(0);
  const result = JSON.parse(stdout) as {
    before: string;
    after: string;
    duringReset: string;
    pids: number[];
    people: string;
    savedCookieStatus: number;
  };
  expect(result.after).not.toBe(result.before);
  expect(result.duringReset).toMatch(/^[1-9][0-9]*:0:0$/);
  expect(result.pids).toHaveLength(2);
  expect(result.pids[0]).not.toBe(result.pids[1]);
  expect(result.people).toBe("alice,bob");
  expect(result.savedCookieStatus).toBe(200);
});
