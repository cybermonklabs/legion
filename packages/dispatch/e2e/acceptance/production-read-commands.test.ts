import { expect, test } from "bun:test";
import { match } from "node:assert/strict";
import { createHash } from "node:crypto";
import { existsSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { exportPsqlArgs } from "./production-read-fence";
import { fixtureRoute, fixtureRouteBytes } from "./production-route.fixture";

const { origin: production, controller, database } = fixtureRoute;
const runId = "2ec1e6fd-e4e7-49cf-acbd-46a33fcd3c2d";
const digest = (bytes: string | Buffer) => createHash("sha256").update(bytes).digest("hex");
const doc = (path: "page" | "cli", artifactId: string, issueKey: string) => ({
  path,
  artifactId,
  issueKey,
  storage: "PENDING",
  texts: {
    A: `${path}-original`,
    B: `${path}-offline`,
    C: `${path}-restored`,
    D: `${path}-socket`,
    E: `${path}-stale-cli`,
  },
  checks: [
    "A stored before delete",
    "B saved offline at count 0",
    "CLI read at count 0",
    "delete surface accepted",
    "deleted text read is 410",
    "restore surface accepted",
    "restored count is 1",
    "second page socket closes with 4410",
    "B is kept",
    "raw socket gets 409 EARLIER_PAGE_REFUSED",
    "CLI edit gets 409 DOCUMENT_DELETED_SINCE_READ",
    "settled text has A and C only",
    "newest version has A and C only",
  ].map((name) => ({ name, passed: true, observed: "fixture" })),
  rawSocket: { status: 409, sent: false, code: "EARLIER_PAGE_REFUSED" },
  writeReceipts: ["1", "2"],
});
const commit = "2".repeat(40);
const image = `sha256:${"2".repeat(64)}`;
const scenario = JSON.stringify({
  runId,
  startedAt: "2000-01-01T00:00:00.000Z",
  endedAt: "2000-01-01T00:00:01.000Z",
  origin: production,
  mode: "deployment",
  control: "none",
  project: "SDCHECK",
  deployment: {
    health: {
      commit,
      fleet_commit: commit,
      document_delete: "project:SDCHECK",
      fleet_pods: [{ pod: "dispatch-fixture", commit, document_delete: "project:SDCHECK" }],
    },
    releases: {
      s1: { tag: "s1", digest: `sha256:${"1".repeat(64)}` },
      s2: { tag: "s2", digest: image, commit },
    },
    kubernetes: {
      context: "fixture",
      replicas: 1,
      pods: [{ name: "dispatch-fixture", phase: "Running", ready: true, digest: image }],
    },
  },
  documents: [
    doc("page", "a0000000-0000-4000-8000-000000000001", "SDCHECK-1"),
    doc("cli", "b0000000-0000-4000-8000-000000000002", "SDCHECK-2"),
  ],
});
const src = (name: string) => fileURLToPath(new URL(name, import.meta.url));

type Env = Record<string, string | undefined>;
type ChildCall = { command: string; args: string[]; at: number; publishedRef?: string };
function fixture() {
  const directory = mkdtempSync(join(tmpdir(), "production-read-commands-"));
  const roles: string[] = [];
  let holder = "ses_fixture_current";
  const envoy = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      roles.push(url.pathname);
      if (
        request.method !== "GET" ||
        url.pathname !== `/v1/roles/${controller.role}` ||
        request.headers.get("authorization") !== "Bearer envoy-fixture-token"
      ) {
        return Response.json({ error: "wrong fixture role request" }, { status: 403 });
      }
      return Response.json({
        role: controller.role,
        holder,
        host: "fixture",
        last_seen: 100,
        state: "live",
        holder_state: "live",
      });
    },
  });
  const put = (name: string, contents: string) =>
    writeFileSync(join(directory, name), contents, { mode: 0o600 });
  const file = (name: string) => readFileSync(join(directory, name), "utf8");
  const clock = join(directory, "clock");
  put("scenario.json", scenario);
  put("route.json", fixtureRouteBytes);
  put("clock", "0");
  put(
    "envoy.json",
    JSON.stringify({ envoy: { url: envoy.url.origin, token: "envoy-fixture-token" } })
  );
  for (const [name, cmd] of [
    ["bun", 'exec "$FIXTURE_BUN" --no-env-file --preload "$FIXTURE_CLOCK" "$@"'],
    ["dispatch", 'exec "$FIXTURE_BUN" --no-env-file "$FIXTURE_DISPATCH" "$@"'],
  ]) {
    writeFileSync(join(directory, name), `#!/bin/sh\n${cmd}\n`, { mode: 0o700 });
  }
  const env: Env = {
    PATH: `${directory}:/usr/bin:/bin`,
    HOME: directory,
    FIXTURE_BUN: process.execPath,
    FIXTURE_CLOCK: src("production-read-clock.fixture.ts"),
    FIXTURE_DISPATCH: src("production-read-dispatch.fixture.ts"),
    FIXTURE_CLOCK_FILE: clock,
    DISPATCH_URL: production,
    DISPATCH_CHECK_DIR: directory,
    DISPATCH_CHECK_PRODUCTION_ROUTE_FILE: join(directory, "route.json"),
    DISPATCH_CHECK_READ_ISSUE: "SDCHECK-3",
    DISPATCH_PUBLIC_URL: "https://unrelated.example",
    DISPATCH_CHECK_BEARER: "scenario-fixture-bearer",
    DISPATCH_TOKEN: "unrelated-dispatch-token",
    DISPATCH_TOKEN_FILE: join(directory, "unrelated-dispatch-token"),
    DATABASE_URL: "postgres://other-db.example/other",
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: "ses_operator",
    ENVOY_CONFIG_FILE: join(directory, "envoy.json"),
  };
  const start = (command: "request" | "wait", args: string[] = [], override: Env = {}) => {
    put("clock", "0");
    return Bun.spawn(["bash", src(`production-read-${command}.sh`), ...args], {
      env: { ...env, ...override },
      stdin: override.FIXTURE_PAUSE_WAIT === "1" ? "pipe" : "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
  };
  return {
    directory,
    file,
    put,
    roles,
    env,
    start,
    setHolder(id: string) {
      holder = id;
    },
    calls(): ChildCall[] {
      return existsSync(join(directory, "calls.jsonl"))
        ? file("calls.jsonl")
            .trim()
            .split("\n")
            .map((line) => JSON.parse(line))
        : [];
    },
    async run(command: "request" | "wait", args: string[] = [], override: Env = {}) {
      const child = start(command, args, override);
      const [stdout, stderr, status] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ]);
      return {
        status,
        stdout: stdout.trim(),
        stderr: stderr.trim(),
        elapsed: Number(file("clock")),
      };
    },
    close() {
      envoy.stop(true);
      rmSync(directory, { recursive: true });
    },
  };
}

const slug = `safe-delete-${runId}-1-doc-updates-output-json`;
const sentSessions = (calls: ChildCall[]) =>
  calls
    .filter(({ command }) => command === "send-to-agent")
    .map(({ args }) => args[args.indexOf("--session") + 1]);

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

test("wait can collect an answer from an initial send that was not confirmed", async () => {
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
});

test("an unconfirmed send permits one resend only after a full wait without a reply", async () => {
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
}, 30_000);

test("an unconfirmed SQL upload never sends or polls for a read", async () => {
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
});

test("wait resumes the same retry attempt after its send was not confirmed", async () => {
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

test("one unanswered wait permits one explicit command 2 resend of the same request", async () => {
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
}, 30_000);

test("wait retries the two named nonzero PostgreSQL results, at most three times for unchanged SQL", async () => {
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
});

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
  test(`${name} does not permit resend or a new SQL attempt`, async () => {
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
  });
}

test("a late retryable receipt ends the wait without resending and a fresh wait can retry it", async () => {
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
}, 30_000);

test("a fresh retry must receive a full wait before it can be resent", async () => {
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
}, 45_000);

test("a slow last Dispatch call is killed at the remaining wait budget and grants no resend", async () => {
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
}, 20_000);
