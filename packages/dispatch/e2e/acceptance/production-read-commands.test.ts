import { expect, test } from "bun:test";
import { match } from "node:assert/strict";
import { existsSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { exportPsqlArgs } from "./production-read-fence";
import {
  digest,
  type Env,
  fixture,
  runId,
  scenario,
  scenarioAt,
  sentSessions,
  slug,
} from "./production-read-shell.fixture";
import { fixtureRoute, fixtureRouteBytes } from "./production-route.fixture";

const { origin: production, controller, database } = fixtureRoute;

test("a live wait excludes a second reader, but a wait killed during polling does not", async () => {
  const f = fixture();
  try {
    const requested = await f.run("request");
    expect(requested.status, requested.stderr).toBe(0);
    const receipt = { FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}' };
    const waiter = f.start("wait", [slug], { FIXTURE_PAUSE_WAIT: "1" });
    const stdout = waiter.stdout.getReader();
    try {
      const ready = await stdout.read();
      expect(new TextDecoder().decode(ready.value)).toBe("fixture wait paused\n");
      expect(await f.run("wait", [slug], receipt)).toMatchObject({
        status: 3,
        stderr: "UNKNOWN: another read command holds this request",
      });
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: "UNKNOWN: another read command holds this request",
      });
      expect(f.calls().map(({ command }) => command)).toEqual([
        "artifact",
        "send-to-agent",
        "doc-read",
      ]);
    } finally {
      stdout.releaseLock();
      waiter.kill("SIGKILL");
      await waiter.exited;
    }
    expect(waiter.signalCode).toBe("SIGKILL");
    const resumed = await f.run("wait", [slug], receipt);
    expect(resumed.status, resumed.stderr).toBe(0);
    expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
    expect(f.calls().map(({ command }) => command)).toEqual([
      "artifact",
      "send-to-agent",
      "doc-read",
      "doc-read",
    ]);
  } finally {
    f.close();
  }
}, 20_000);

test("command 3 distinguishes a failed flock command from a live reader", async () => {
  const f = fixture();
  try {
    const requested = await f.run("request");
    expect(requested.status, requested.stderr).toBe(0);
    writeFileSync(
      join(f.directory, "flock"),
      "#!/bin/sh\nprintf 'private-sentinel\\n' >&2\nexit 70\n",
      { mode: 0o700 }
    );
    const failed = await f.run("wait", [slug], {
      FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}',
    });
    expect(failed).toMatchObject({
      status: 3,
      stderr: "UNKNOWN: could not lock the read request",
    });
    expect(f.calls().map(({ command }) => command)).toEqual(["artifact", "send-to-agent"]);
  } finally {
    f.close();
  }
});

test("command 2 refuses a symlink in place of the private progress lock", async () => {
  const f = fixture();
  try {
    f.put("lock-target", "");
    symlinkSync("lock-target", join(f.directory, "read-progress.lock"));
    expect(await f.run("request")).toMatchObject({
      status: 3,
      stderr: "UNKNOWN: could not open the private read progress lock",
    });
    expect(f.calls()).toEqual([]);
  } finally {
    f.close();
  }
});

test("command 2 publishes to the pinned origin and sends to the authenticated profile role holder", async () => {
  const f = fixture();
  try {
    const answer = await f.run("request", [join(f.directory, "scenario.json")]);
    expect(answer.status, answer.stderr).toBe(0);
    expect(answer.stdout).toBe(slug);
    expect(f.roles).toEqual([`/v1/roles/${controller.role}`]);
    expect(f.calls().map(({ command }) => command)).toEqual(["artifact", "send-to-agent"]);
    expect(sentSessions(f.calls())).toEqual(["ses_fixture_current"]);
    expect(JSON.parse(f.file("read-request.json"))).toEqual({
      schema: 1,
      runId,
      scenarioSha256: digest(scenario),
      sqlSha256: digest(f.file("doc-updates-read.sql")),
      readOrigin: production,
      issue: "SDCHECK-3",
      coordinationOrigin: production,
    });
  } finally {
    f.close();
  }
});

test("production refuses the synthetic issue before loading the route or contacting Dispatch", async () => {
  const f = fixture();
  try {
    const rejected = await f.run("request", [], {
      FIXTURE_USE_PRODUCTION_ISSUE: "1",
      DISPATCH_CHECK_PRODUCTION_ROUTE_FILE: join(f.directory, "not-present.json"),
    });
    expect(rejected.status, rejected.stderr).toBe(3);
    expect(rejected.stderr).toContain("INFRA-9179");
    expect(f.roles).toEqual([]);
    expect(f.calls()).toEqual([]);
    expect(existsSync(join(f.directory, "doc-updates-read.sql"))).toBe(false);
  } finally {
    f.close();
  }
});

test("command 2 refuses even the current holder as an override before opening the route file", async () => {
  const f = fixture();
  try {
    const refused = await f.run("request", [], {
      DISPATCH_CHECK_READ_CONTROLLER: "ses_fixture_current",
      DISPATCH_CHECK_PRODUCTION_ROUTE_FILE: join(f.directory, "not-present.json"),
    });
    expect(refused.status, refused.stderr).toBe(3);
    expect(refused.stderr).toContain("DISPATCH_CHECK_READ_CONTROLLER cannot override");
    expect(refused.stderr).not.toContain("ses_fixture_current");
    expect(f.roles).toEqual([]);
    expect(f.calls()).toEqual([]);
    expect(existsSync(join(f.directory, "doc-updates-read.sql"))).toBe(false);
  } finally {
    f.close();
  }
});

test("command 2 rejects a real but wrong scenario path before network or publication", async () => {
  const f = fixture();
  try {
    f.put("wrong-scenario.json", scenario);
    const refused = await f.run("request", [join(f.directory, "wrong-scenario.json")]);
    expect(refused.status, refused.stderr).toBe(3);
    expect(refused.stderr).toContain(
      "the scenario record must be DISPATCH_CHECK_DIR/scenario.json"
    );
    expect(f.roles).toEqual([]);
    expect(f.calls()).toEqual([]);
    expect(existsSync(join(f.directory, "doc-updates-read.sql"))).toBe(false);
    expect(existsSync(join(f.directory, "read-request.json"))).toBe(false);
  } finally {
    f.close();
  }
});

for (const [name, value] of [
  ["DISPATCH_CHECK_DATABASE_URL", "postgres://fixture-login@db.example/dispatch"],
  ["DISPATCH_CHECK_READ_ORIGIN", production],
  ["DISPATCH_CHECK_COORDINATION_URL", ""],
] as const) {
  test(`command 2 refuses the ${name} override before coordination`, async () => {
    const f = fixture();
    try {
      const refused = await f.run("request", [], { [name]: value });
      expect(refused.status, refused.stderr).toBe(3);
      expect(refused.stderr).toContain(`${name} cannot override`);
      expect(f.roles).toEqual([]);
      expect(f.calls()).toEqual([]);
    } finally {
      f.close();
    }
  });
}

test("command 2 refuses a recorded origin that matches the operator URL but not the profile", async () => {
  const f = fixture();
  try {
    const origin = "https://different.example";
    f.put("scenario.json", scenarioAt(origin, "deployment"));
    const refused = await f.run("request", [], { DISPATCH_URL: origin });
    expect(refused.status, refused.stderr).toBe(3);
    expect(refused.stderr).toContain("origin does not match the approved production route");
    expect(refused.stderr).not.toContain(origin);
    expect(refused.stderr).not.toContain(production);
    expect(f.roles).toEqual([]);
    expect(f.calls()).toEqual([]);
  } finally {
    f.close();
  }
});

for (const [name, bytes, override] of [
  ["the real production pin", fixtureRouteBytes, { FIXTURE_USE_PRODUCTION_PIN: "1" }],
  ["the fixture pin", `${fixtureRouteBytes}\n`, {}],
] as const) {
  test(`command 2 rejects profile bytes that differ from ${name} before publishing`, async () => {
    const f = fixture();
    try {
      f.put("route.json", bytes);
      const refused = await f.run("request", [], override);
      expect(refused.status, refused.stderr).toBe(3);
      expect(refused.stderr).toContain("does not match the approved profile");
      expect(refused.stderr).not.toContain(database.host);
      expect(refused.stderr).not.toContain(database.login);
      expect(f.roles).toEqual([]);
      expect(f.calls()).toEqual([]);
      expect(existsSync(join(f.directory, "doc-updates-read.sql"))).toBe(false);
      expect(existsSync(join(f.directory, "read-request.json"))).toBe(false);
    } finally {
      f.close();
    }
  });
}

test("command 3 checks the profile again before polling a published request", async () => {
  const f = fixture();
  try {
    const requested = await f.run("request");
    expect(requested.status, requested.stderr).toBe(0);
    f.put("route.json", `${fixtureRouteBytes}\n`);
    const refused = await f.run("wait", [slug]);
    expect(refused.status, refused.stderr).toBe(3);
    expect(refused.stderr).toContain("does not match the approved profile");
    expect(f.calls().map(({ command }) => command)).toEqual(["artifact", "send-to-agent"]);
  } finally {
    f.close();
  }
});

test("reader bypasses the production profile in test and staging modes", async () => {
  const f = fixture();
  try {
    const overrides = {
      DISPATCH_CHECK_PRODUCTION_ROUTE_FILE: join(f.directory, "not-present.json"),
    };
    const staged = await f.run("request", [], {
      ...overrides,
      DISPATCH_CHECK_KUBE_CONTEXT: "none",
    });
    expect(staged.status, staged.stderr).toBe(3);
    expect(staged.stderr).toContain("selects staging; no database read is allowed");
    const origin = "http://127.0.0.1:12345";
    f.put("scenario.json", scenarioAt(origin, "test"));
    const local = await f.run("request", [], {
      ...overrides,
      DISPATCH_CHECK_MODE: "test",
      DISPATCH_URL: origin,
    });
    expect(local.status, local.stderr).toBe(0);
    expect(local.stdout).toBe(slug);
    expect(JSON.parse(f.file("read-request.json"))).toMatchObject({
      issue: null,
      coordinationOrigin: null,
      readOrigin: origin,
    });
    expect(f.roles).toEqual([]);
    expect(f.calls()).toEqual([]);
  } finally {
    f.close();
  }
});

test("a fresh test-stack read cannot replace a saved result", async () => {
  const f = fixture();
  try {
    const origin = "http://127.0.0.1:12345";
    const local = {
      DISPATCH_CHECK_MODE: "test",
      DISPATCH_URL: origin,
      DISPATCH_CHECK_DATABASE_URL: "postgres://127.0.0.1:5432/fixture",
    };
    f.put("scenario.json", scenarioAt(origin, "test"));
    const output = "original test-stack stdout\n";
    writeFileSync(
      join(f.directory, "psql"),
      `#!/bin/sh\n[ "\${FIXTURE_PSQL_FAIL:-}" != 1 ] || exit 2\nprintf "%s" "$FIXTURE_PSQL_OUTPUT"\n`,
      { mode: 0o700 }
    );
    const requested = await f.run("request", [], local);
    expect(requested.status, requested.stderr).toBe(0);
    const stdout = `${requested.stdout}.stdout`;
    const receipt = `${requested.stdout}.receipt.json`;
    const captured = await f.run("wait", [requested.stdout], {
      ...local,
      FIXTURE_PSQL_OUTPUT: output,
    });
    expect(captured.status, captured.stderr).toBe(0);
    expect(f.file(stdout)).toBe(output);
    const saved = f.file(receipt);
    expect(JSON.parse(saved).receipt.psqlStatus).toBe(0);
    const failed = await f.run("wait", [requested.stdout], {
      ...local,
      FIXTURE_PSQL_FAIL: "1",
    });
    expect(failed.status, failed.stderr).toBe(3);
    expect(f.file(stdout)).toBe(output);
    expect(f.file(receipt)).toBe(saved);
  } finally {
    f.close();
  }
});

test("a role lookup refusal does not print the private role or publish the request", async () => {
  const f = fixture();
  try {
    f.setHolder("not a session");
    const refused = await f.run("request");
    expect(refused.status, refused.stderr).toBe(3);
    expect(refused.stderr).toContain("controller role");
    expect(refused.stderr).not.toContain(controller.role);
    expect(f.roles).toEqual([`/v1/roles/${controller.role}`]);
    expect(f.calls()).toEqual([]);
  } finally {
    f.close();
  }
});

test("the controller uses only the pinned connection and the unchanged SQL file", async () => {
  const f = fixture();
  try {
    const requested = await f.run("request");
    expect(requested.status, requested.stderr).toBe(0);
    const message = f.file("controller-request-1.txt");
    expect(message).toContain(controller.podAccount);
    expect(message).toContain("legion/references/reads.md");
    const blocks = [...message.matchAll(/```bash\n([\s\S]*?)\n```/gu)].map((match) => match[1]);
    expect(blocks).toHaveLength(2);
    const [guard, read] = blocks;
    const upload = f.calls().find(({ command }) => command === "artifact");
    if (!upload) throw new Error("NORESULT: the controller had no published SQL to read");
    const sqlPath = upload.args[upload.args.indexOf("--path") + 1];
    const sql = readFileSync(sqlPath, "utf8");
    expect(sql).toBe(f.file("doc-updates-read.sql"));
    const fakePsql = `#!/bin/sh
test -z "\${PGPASSWORD+set}\${PGHOST+set}\${PGHOSTADDR+set}\${PGPORT+set}\${PGUSER+set}\${PGDATABASE+set}\${PGSSLMODE+set}\${PGSERVICE+set}\${PGSERVICEFILE+set}" || exit 96
test "$PGPASSFILE" = "${f.directory}/pgpass" || exit 97
printf '%s\\n' "$@" > "${f.directory}/psql-args"
printf '%s' "$PGOPTIONS" > "${f.directory}/psql-options"
cat > "${f.directory}/psql-input"
printf 'psql fixture output\\n'
`;
    writeFileSync(join(f.directory, "psql"), fakePsql, { mode: 0o700 });
    const connection = `host=${database.host} port=${database.port} dbname=${database.name} user=${database.login} sslmode=require`;
    const unusedPassword = crypto.randomUUID();
    const run = (override: Env, recipe = read) => {
      const script = `${guard}\n: > "$d/credentials-used"\n${recipe}\nexit "$psql_status"\n`;
      const child = Bun.spawn(["bash", "-xc", script], {
        env: {
          PATH: f.env.PATH,
          d: f.directory,
          read_sql: sqlPath,
          dispatch_db_host: "ambient-host.example",
          PGPASSWORD: unusedPassword,
          PGPASSFILE: "wrong-passfile",
          PGOPTIONS: "-c default_transaction_read_only=off",
          PGHOST: "ambient-host.example",
          PGHOSTADDR: "192.0.2.1",
          PGPORT: "5433",
          PGUSER: "wrong-user",
          PGDATABASE: "wrong-database",
          PGSSLMODE: "disable",
          PGSERVICE: "wrong-service",
          PGSERVICEFILE: "wrong-service-file",
          ...override,
        },
        stdout: "pipe",
        stderr: "pipe",
      });
      return Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
    };
    for (const wrong of [
      connection.replace(database.login, "other-db-login@example.invalid"),
      connection.replace(database.host, "other-db.example"),
      connection.replace(`port=${database.port}`, `port=${database.port + 1}`),
      connection.replace(`dbname=${database.name}`, "dbname=postgres"),
      connection.replace("sslmode=require", "sslmode=disable"),
      `${connection} password=${unusedPassword}`,
    ]) {
      const [status, stdout, stderr] = await run({ connection: wrong });
      expect(status).toBe(1);
      expect(`${stdout}${stderr}`).not.toContain(unusedPassword);
      expect(`${stdout}${stderr}`).not.toContain(database.host);
      expect(`${stdout}${stderr}`).not.toContain(database.login);
      expect(existsSync(join(f.directory, "credentials-used"))).toBe(false);
      expect(existsSync(join(f.directory, "psql-input"))).toBe(false);
    }
    const [status, stdout, stderr] = await run({});
    expect(status, stderr).toBe(0);
    expect(stdout).toBe("");
    const args = f.file("psql-args").trimEnd().split("\n");
    expect(args).toEqual([...exportPsqlArgs, "-d", connection]);
    expect(args).toEqual(
      expect.arrayContaining(["--single-transaction", "-X", "-w", "ON_ERROR_STOP=1"])
    );
    expect(args).not.toContain("-c");
    expect(args).toContain("-f");
    expect(args[args.indexOf("-f") + 1]).toBe("-");
    const assertReadOnly = (options: string) =>
      match(
        options,
        /(?:^|\s)default_transaction_read_only=on(?:\s|$)/u,
        "psql must start read-only"
      );
    const options = f.file("psql-options");
    assertReadOnly(options);
    expect(options).toMatch(/(?:^|\s)default_transaction_isolation=read\\ committed(?:\s|$)/u);
    expect(f.file("psql-input")).toBe(sql);
    expect(f.file("stdout")).toBe("psql fixture output\n");

    const writable = read.replace(
      "default_transaction_read_only=on",
      "default_transaction_read_only=off"
    );
    expect(writable).not.toBe(read);
    const [controlStatus] = await run({}, writable);
    expect(controlStatus).toBe(0);
    expect(() => assertReadOnly(f.file("psql-options"))).toThrow("psql must start read-only");

    rmSync(join(f.directory, "psql-input"));
    writeFileSync(sqlPath, `${sql}select 42;\n`, { mode: 0o600 });
    const [changed] = await run({});
    expect(changed).toBe(1);
    expect(existsSync(join(f.directory, "psql-input"))).toBe(false);
  } finally {
    f.close();
  }
});
