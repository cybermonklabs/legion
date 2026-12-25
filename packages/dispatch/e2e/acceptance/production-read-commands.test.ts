import { expect, test } from "bun:test";
import { match } from "node:assert/strict";
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { exportPsqlArgs } from "./production-read-fence";
import {
  digest,
  type Env,
  fixture,
  runId,
  scenario,
  sentSessions,
  slug,
} from "./production-read-shell.fixture";
import { fixtureRoute, fixtureRouteBytes } from "./production-route.fixture";

const { origin: production, controller, database } = fixtureRoute;

const protocol: [name: string, drive: () => Promise<void>][] = [];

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

protocol.push([
  "poll an unconfirmed send and collect its reply",
  async () => {
    const f = fixture();
    try {
      const request = await f.run("request", [], { FIXTURE_UNCONFIRMED_SEND: "1" });
      expect(request.status, request.stderr).toBe(3);
      expect(f.file("delivered")).toBe("yes");
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      const waited = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}',
      });
      expect(waited.status, waited.stderr).toBe(0);
      expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
      expect(f.calls().map(({ command }) => command)).toEqual([
        "artifact",
        "send-to-agent",
        "doc-read",
      ]);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "grant one resend after a full empty wait, but not a transport failure",
  async () => {
    const f = fixture();
    try {
      expect((await f.run("request", [], { FIXTURE_DROP_SEND: "1" })).status).toBe(3);
      expect(existsSync(join(f.directory, "delivered"))).toBe(false);
      const resend = ["--resend", join(f.directory, "scenario.json")];
      expect((await f.run("request", resend)).status).toBe(3);
      const transportError = await f.run("wait", [slug], { FIXTURE_ERROR_AT: "0" });
      expect(transportError.status, transportError.stderr).toBe(3);
      expect((await f.run("request", resend)).status).toBe(3);
      expect(sentSessions(f.calls())).toHaveLength(1);

      const unanswered = await f.run("wait", [slug], { FIXTURE_POLL_COST: "20000" });
      expect(unanswered).toMatchObject({
        status: 3,
        elapsed: 900_000,
        stderr: "UNKNOWN: the controller did not answer",
      });
      expect(sentSessions(f.calls())).toHaveLength(1);
      expect(await f.run("request", resend)).toMatchObject({ status: 0, stdout: slug });
      expect((await f.run("request", resend)).status).toBe(3);
      expect(sentSessions(f.calls())).toHaveLength(2);
      expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(1);
      expect(
        await f.run("wait", [slug], {
          FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}',
        })
      ).toMatchObject({ status: 0 });
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "refuse to poll or send after unconfirmed SQL publication",
  async () => {
    const f = fixture();
    try {
      const request = await f.run("request", [], { FIXTURE_UNCONFIRMED_UPLOAD: "1" });
      expect(request).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("did not confirm version 1"),
      });
      expect(await f.run("wait", [slug])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("publication was not confirmed"),
      });
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(f.calls().map(({ command }) => command)).toEqual(["artifact"]);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "consume a retryable receipt and collect the next attempt even after a lost send acknowledgement",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const ambiguous = await f.run("wait", [slug], {
        FIXTURE_UNCONFIRMED_SEND: "1",
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":"statement_timeout"}}',
      });
      expect(ambiguous.status, ambiguous.stderr).toBe(3);
      expect(f.file("delivered")).toBe("yes");
      const resumed = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS: '{"2":{"psqlStatus":0,"retry":null}}',
      });
      expect(resumed.status, resumed.stderr).toBe(0);
      expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
      expect(f.calls().map(({ command }) => command)).toEqual([
        "artifact",
        "send-to-agent",
        "doc-read",
        "artifact",
        "send-to-agent",
        "doc-read",
      ]);
    } finally {
      f.close();
    }
  },
]);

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
    f.put("scenario.json", JSON.stringify({ ...JSON.parse(scenario), origin }));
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
    f.put("scenario.json", JSON.stringify({ ...JSON.parse(scenario), mode: "test", origin }));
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
    f.put("scenario.json", JSON.stringify({ ...JSON.parse(scenario), mode: "test", origin }));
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
    if (!upload) throw new Error("the controller had no published SQL to read");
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

protocol.push([
  "spend the one manual resend on the same attempt and current controller",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const resendArgs = ["--resend", join(f.directory, "scenario.json")];
      const premature = await f.run("request", resendArgs);
      expect(premature.status, premature.stderr).toBe(3);
      expect(premature.stderr).toContain("no unanswered wait");
      const waited = await f.run("wait", [slug], { FIXTURE_POLL_COST: "15000" });
      expect(waited).toEqual({
        status: 3,
        stdout: "",
        stderr: "UNKNOWN: the controller did not answer",
        elapsed: 900_000,
      });
      const polls = f.calls().filter(({ command }) => command === "doc-read");
      expect(polls.length).toBeGreaterThan(1);
      expect(polls.at(0)?.at).toBe(0);
      expect(polls.at(-1)?.at).toBe(880_000);
      expect(sentSessions(f.calls())).toEqual(["ses_fixture_current"]);
      f.setHolder("ses_fixture_replacement");
      const resent = await f.run("request", resendArgs);
      expect(resent.status, resent.stderr).toBe(0);
      expect(resent.stdout).toBe(slug);
      expect(sentSessions(f.calls())).toEqual(["ses_fixture_current", "ses_fixture_replacement"]);
      expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(1);
      expect(await f.run("request", resendArgs)).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("resend has already been used"),
      });
      const finished = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}',
      });
      expect(finished.status, finished.stderr).toBe(0);
      expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
      expect(sentSessions(f.calls())).toHaveLength(2);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "consume only the two retryable errors and cap fresh reads at three",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const failed = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS: JSON.stringify({
          1: { psqlStatus: 2, retry: "connection_limit" },
          2: { psqlStatus: 3, retry: "statement_timeout" },
          3: { psqlStatus: 2, retry: "connection_limit" },
          4: { psqlStatus: 3, retry: "statement_timeout" },
        }),
      });
      expect(failed.status, failed.stderr).toBe(3);
      expect(failed.stderr).toContain("psql did not succeed (exit 3)");
      const uploads = f.calls().filter(({ command }) => command === "artifact");
      expect(uploads).toHaveLength(4);
      expect(sentSessions(f.calls())).toEqual(Array(4).fill("ses_fixture_current"));
      expect(uploads[1].at).toBeGreaterThanOrEqual(30_000);
      const polls = f.calls().filter(({ command }) => command === "doc-read");
      expect(uploads[3].at - polls[2].at).toBeGreaterThanOrEqual(30_000);
      const sql = f.file("doc-updates-read.sql");
      expect(new Set(uploads.map(({ publishedRef }) => publishedRef)).size).toBe(uploads.length);
      for (const { args, publishedRef } of uploads) {
        expect(publishedRef).toBeDefined();
        const summary = args[args.indexOf("--summary") + 1];
        expect(summary).toContain(digest(sql));
        expect(summary).toContain(production);
        expect(readFileSync(args[args.indexOf("--path") + 1], "utf8")).toBe(sql);
      }
      const saved = JSON.parse(f.file(`${slug}.receipt.json`));
      expect(saved).toMatchObject({
        attempt: 4,
        receipt: {
          requestRef: uploads.at(-1)?.publishedRef,
          sqlSha256: digest(sql),
          psqlStatus: 3,
          retry: "statement_timeout",
        },
      });
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(sentSessions(f.calls())).toHaveLength(4);
    } finally {
      f.close();
    }
  },
]);

for (const [name, override, reason] of [
  [
    "a non-retryable receipt",
    { FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":null}}' },
    "psql did not succeed (exit 2)",
  ],
  [
    "a transport refusal",
    { FIXTURE_ERROR_AT: "0" },
    "could not read the specified output artifact",
  ],
  [
    "a receipt for the wrong SQL",
    { FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":"connection_limit","sqlSha256":"wrong"}}' },
    "does not refer to the requested query",
  ],
] as const) {
  protocol.push([
    `${name} does not permit resend or a new SQL attempt`,
    async () => {
      const f = fixture();
      try {
        const requested = await f.run("request");
        expect(requested.status, requested.stderr).toBe(0);
        const failed = await f.run("wait", [slug], override);
        expect(failed.status, failed.stderr).toBe(3);
        expect(failed.stderr).toContain(reason);
        expect(failed.stderr).not.toContain("private-sentinel");
        expect(await f.run("request", ["--resend"])).toMatchObject({
          status: 3,
          stderr: expect.stringContaining("no unanswered wait"),
        });
        expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(1);
        expect(sentSessions(f.calls())).toHaveLength(1);
      } finally {
        f.close();
      }
    },
  ]);
}

protocol.push([
  "defer a retry when the invocation cannot fit it",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const late = await f.run("wait", [slug], {
        FIXTURE_POLL_COST: "22000",
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":"connection_limit","availableAt":864000}}',
      });
      expect(late.status, late.stderr).toBe(3);
      expect(late.stderr).toContain("not enough time to retry connection_limit");
      expect(late.elapsed).toBeLessThanOrEqual(900_000);
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(sentSessions(f.calls())).toHaveLength(1);
      const second = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS:
          '{"1":{"psqlStatus":2,"retry":"connection_limit"},"2":{"psqlStatus":0,"retry":null}}',
      });
      expect(second.status, second.stderr).toBe(0);
      expect(sentSessions(f.calls())).toHaveLength(2);
      expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "require a full wait on the current attempt; ignore a consumed receipt",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const first = await f.run("wait", [slug], {
        FIXTURE_POLL_COST: "21000",
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":"statement_timeout","availableAt":780000}}',
      });
      const calls = f.calls();
      const uploads = calls.filter(({ command }) => command === "artifact");
      expect(uploads.map(({ at }) => at)).toEqual([0, 801_000]);
      expect(calls.some(({ command, at }) => command === "doc-read" && at === 801_000)).toBe(true);
      const premature = await f.run("request", ["--resend"]);
      expect(premature).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(first).toMatchObject({
        status: 3,
        elapsed: 900_000,
        stderr: expect.stringContaining("run production-read-wait.sh again"),
      });
      expect(sentSessions(f.calls())).toHaveLength(2);

      const renewed = await f.run("wait", [slug], { FIXTURE_POLL_COST: "20000" });
      expect(renewed).toMatchObject({
        status: 3,
        elapsed: 900_000,
        stderr: "UNKNOWN: the controller did not answer",
      });
      expect(await f.run("request", ["--resend"])).toMatchObject({ status: 0, stdout: slug });
      const after = f.calls();
      expect(after.filter(({ command }) => command === "artifact")).toHaveLength(2);
      const sends = after.filter(({ command }) => command === "send-to-agent");
      expect(sends).toHaveLength(3);
      expect(sends[2].args).toEqual(sends[1].args);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "respect the deadline even in a slow transport call without granting resend",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const start = performance.now();
      const result = await f.run("wait", [slug], {
        FIXTURE_POLL_COST: "894000",
        FIXTURE_STALL_AT: "899000",
      });
      expect(performance.now() - start).toBeLessThan(6_000);
      expect(result).toEqual({
        status: 3,
        stdout: "",
        stderr: "UNKNOWN: could not complete the coordination Dispatch command",
        elapsed: 899_000,
      });
      expect(
        f
          .calls()
          .filter(({ command }) => command === "doc-read")
          .map(({ at }) => at)
      ).toEqual([0, 899_000]);
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(sentSessions(f.calls())).toHaveLength(1);
    } finally {
      f.close();
    }
  },
]);

const lateReply = '{"1":{"psqlStatus":0,"retry":null,"availableAt":895000}}';
const receipts = { FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}' };
const emptyPolls = { FIXTURE_POLL_COST: "20000" };

for (const arrival of [
  "receipt between last poll and cap",
  "retryable receipt between last poll and cap",
  "receipt after the one resend",
] as const) {
  protocol.push([
    `collect a ${arrival}`,
    async () => {
      const f = fixture();
      try {
        const lostAck = { FIXTURE_UNCONFIRMED_SEND: "1" };
        const offeredBeforeCap = arrival !== "receipt after the one resend";
        const retryable = arrival === "retryable receipt between last poll and cap";
        const offered = retryable
          ? '{"1":{"psqlStatus":3,"retry":"statement_timeout","availableAt":895000}}'
          : lateReply;
        const started = await f.run("request", [], offeredBeforeCap ? {} : lostAck);
        expect(started.status).toBe(offeredBeforeCap ? 0 : 3);
        const timedOut = await f.run("wait", [slug], {
          ...emptyPolls,
          ...(offeredBeforeCap ? { FIXTURE_RECEIPTS: offered } : {}),
        });
        expect(timedOut).toMatchObject({ elapsed: 900_000, status: 3 });
        const polls = f.calls().filter(({ command }) => command === "doc-read");
        expect(polls.at(-1)?.at).toBe(875_000);
        if (offeredBeforeCap) {
          const gathered = await f.run("request", ["--resend"], {
            FIXTURE_CLOCK_START_AT: "900000",
            FIXTURE_RECEIPTS: offered,
          });
          if (retryable) {
            expect(gathered).toMatchObject({
              status: 3,
              stderr: expect.stringContaining("answered with a retryable error"),
            });
          } else {
            expect(gathered).toMatchObject({ status: 0, stdout: slug });
          }
          expect(sentSessions(f.calls())).toHaveLength(1);
          const after = await f.run("wait", [slug], {
            FIXTURE_CLOCK_START_AT: "900000",
            FIXTURE_RECEIPTS: retryable
              ? '{"1":{"psqlStatus":3,"retry":"statement_timeout","availableAt":895000},"2":{"psqlStatus":0,"retry":null}}'
              : offered,
          });
          expect(after.status, after.stderr).toBe(0);
        } else {
          const resend = await f.run("request", ["--resend"], lostAck);
          expect(resend.status).toBe(3);
          const missingAfterResend = await f.run("wait", [slug], emptyPolls);
          expect(missingAfterResend).toMatchObject({ elapsed: 900_000, status: 3 });
          const gathered = await f.run("wait", [slug], receipts);
          expect(gathered.status, gathered.stderr).toBe(0);
          expect(sentSessions(f.calls())).toHaveLength(2);
          expect((await f.run("request", ["--resend"], receipts)).status).toBe(3);
        }
        const saved = JSON.parse(f.file(`${slug}.receipt.json`));
        expect(saved.attempt).toBe(retryable ? 2 : 1);
        expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
        expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(
          retryable ? 2 : 1
        );
      } finally {
        f.close();
      }
    },
  ]);
}

protocol.push([
  "collect a receipt that arrives during controller resolution",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const unanswered = await f.run("wait", [requested.stdout], emptyPolls);
      expect(unanswered).toMatchObject({
        status: 3,
        elapsed: 900_000,
        stderr: "UNKNOWN: the controller did not answer",
      });
      const callsBefore = f.calls().length;
      const rolesBefore = f.roles.length;
      f.setRoleLookupCost(5_000);
      const collected = await f.run("request", ["--resend"], {
        FIXTURE_CLOCK_START_AT: "900000",
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null,"availableAt":903000}}',
      });
      expect(collected).toMatchObject({ status: 0, stdout: requested.stdout });
      expect(f.roles).toHaveLength(rolesBefore + 1);
      expect(
        f
          .calls()
          .slice(callsBefore)
          .map(({ command, at }) => ({ command, at }))
      ).toEqual([
        { command: "doc-read", at: 900_000 },
        { command: "doc-read", at: 905_000 },
      ]);
      expect(sentSessions(f.calls())).toHaveLength(1);
      expect(f.file(`${requested.stdout}.stdout`)).toBe("fixture stdout bytes\n");
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "recover the verified result after a 4096-byte file size limit",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const name = requested.stdout;
      const output = "0123456789".repeat(3_600);
      const reply = {
        FIXTURE_RECEIPTS: JSON.stringify({ 1: { psqlStatus: 0, retry: null, stdout: output } }),
      };
      const limited = await f.run("wait", [name], { ...reply, FIXTURE_LIMIT_FILE_SIZE: "1" });
      expect(limited.status, limited.stderr).toBe(3);
      const outputPath = join(f.directory, `${name}.stdout`);
      const exposedPartial = existsSync(outputPath);
      expect(existsSync(join(f.directory, `${name}.receipt.json`))).toBe(false);
      if (!exposedPartial) f.put(`${name}.stdout`, output.slice(0, 4_096));
      expect(f.file(`${name}.stdout`)).toBe(output.slice(0, 4_096));
      const recovered = await f.run("wait", [name], reply);
      expect(recovered.status, recovered.stderr).toBe(0);
      expect(exposedPartial).toBe(false);
      const full = readFileSync(outputPath);
      expect(full.equals(Buffer.from(output))).toBe(true);
      expect(JSON.parse(f.file(`${name}.receipt.json`)).receipt).toMatchObject({
        stdoutBytes: full.length,
        stdoutSha256: digest(full),
      });
      expect(sentSessions(f.calls())).toHaveLength(1);
      expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(1);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "remove only this run's stale capture files after a kill before rename",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const name = requested.stdout;
      const output = "fixture verified stdout\n".repeat(1_500);
      const reply = {
        FIXTURE_RECEIPTS: JSON.stringify({ 1: { psqlStatus: 0, retry: null, stdout: output } }),
      };
      const child = f.start("wait", [name], { ...reply, FIXTURE_PAUSE_CAPTURE_RENAME: "1" });
      const pipe = child.stdout.getReader();
      try {
        const ready = await pipe.read();
        expect(new TextDecoder().decode(ready.value)).toBe("fixture capture synced\n");
      } finally {
        pipe.releaseLock();
        child.kill("SIGKILL");
        await child.exited;
      }
      expect(child.signalCode).toBe("SIGKILL");
      const orphans = readdirSync(f.directory).filter((entry) => entry.endsWith(".tmp"));
      expect(orphans).toHaveLength(1);
      const [orphan] = orphans;
      expect(orphan).toStartWith(`${name}.stdout.`);
      expect(lstatSync(join(f.directory, orphan)).mode & 0o777).toBe(0o600);
      expect(f.file(orphan)).toBe(output);
      expect(existsSync(join(f.directory, `${name}.stdout`))).toBe(false);

      const late = `${name}.receipt.json.${crypto.randomUUID()}.tmp`;
      const otherRun = `another-output.stdout.${crypto.randomUUID()}.tmp`;
      const similar = `${name}.stdout.not-a-uuid.tmp`;
      const directory = `${name}.stdout.${crypto.randomUUID()}.tmp`;
      const symlink = `${name}.receipt.json.${crypto.randomUUID()}.tmp`;
      f.put("symlink-target", "keep target");
      symlinkSync("symlink-target", join(f.directory, symlink));
      mkdirSync(join(f.directory, directory), { mode: 0o700 });
      f.put(otherRun, "keep another run");
      f.put(similar, "keep similar name");

      const recovered = await f.run("wait", [name], {
        ...reply,
        FIXTURE_ORPHAN_AT_LOOKUP: orphan,
        FIXTURE_ADD_CAPTURE_AT_LOOKUP: late,
      });
      expect(recovered.status, recovered.stderr).toBe(0);
      expect(f.file(`${name}.stdout`)).toBe(output);
      expect(JSON.parse(f.file(`${name}.receipt.json`)).receipt).toMatchObject({
        stdoutBytes: Buffer.byteLength(output),
        stdoutSha256: digest(output),
      });
      expect(f.file("orphan-at-lookup")).toBe("false");
      expect(existsSync(join(f.directory, late))).toBe(false);
      expect(
        readdirSync(f.directory)
          .filter((entry) => entry.endsWith(".tmp"))
          .sort()
      ).toEqual([otherRun, similar, directory, symlink].sort());
      expect(lstatSync(join(f.directory, symlink)).isSymbolicLink()).toBe(true);
      expect(f.file("symlink-target")).toBe("keep target");
      expect(f.file(otherRun)).toBe("keep another run");
      expect(f.file(similar)).toBe("keep similar name");
      expect(sentSessions(f.calls())).toHaveLength(1);
    } finally {
      f.close();
    }
  },
]);

test.each(protocol)("reader protocol: %s", async (_name, drive) => drive(), 45_000);
