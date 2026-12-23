import { afterAll, beforeAll, expect, test } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { delimiter, join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { shellQuote } from "../../scripts/shell-quote";
import { handOverMessage } from "../local-instance-support";
import { DatabaseUrlRefused, splitDatabaseUrl } from "../pg-url";
import { resetSession, sql, sqlAt } from "../psql";

const standIn = temporaryDirectory("psql-password");
const record = join(standIn, "record");

const realTools = { env: hostTool("env", standIn), python3: hostTool("python3", standIn) };

function handed(): { args: string[]; pgpassword: string } {
  return {
    args: readFileSync(record, "utf8").split("\n").slice(0, -1),
    pgpassword: readFileSync(`${record}.pgpassword`, "utf8").trimEnd(),
  };
}

let restore: (() => void) | undefined;
beforeAll(() => {
  writeFileSync(
    join(standIn, "psql"),
    [
      "#!/bin/sh",
      `printf '%s\\n' "$@" >"$PSQL_PASSWORD_TEST_RECORD"`,
      `printf '%s\\n' "\${PGPASSWORD-unset}" >"$PSQL_PASSWORD_TEST_RECORD.pgpassword"`,
      "",
    ].join("\n")
  );
  chmodSync(join(standIn, "psql"), 0o755);
  restore = captureEnvironment([
    "PATH",
    "PGPASSWORD",
    "PSQL_PASSWORD_TEST_RECORD",
    "DATABASE_URL",
    "PLAYWRIGHT_BASE_URL",
    "PLAYWRIGHT_DATABASE_URL",
  ]);
  process.env.PATH = `${standIn}${delimiter}${process.env.PATH ?? ""}`;
  process.env.PGPASSWORD = "the-callers-own-not-a-secret";
  process.env.PSQL_PASSWORD_TEST_RECORD = record;
  delete process.env.PLAYWRIGHT_BASE_URL;
  delete process.env.PLAYWRIGHT_DATABASE_URL;
});

afterAll(() => {
  resetSession();
  restore?.();
});

test("sqlAt hands psql the URL without its password, and the password in PGPASSWORD alone", async () => {
  await sqlAt(
    "postgres://tester:not-a-secret%40can%2Fary@127.0.0.1:5999/postgres?sslmode=disable",
    ["select 1"]
  );
  const { args, pgpassword } = handed();
  expect(args[0]).toBe("postgres://tester@127.0.0.1:5999/postgres?sslmode=disable");
  expect(args.filter((argument) => argument.includes("not-a-secret"))).toEqual([]);
  expect(pgpassword).toBe("not-a-secret@can/ary");
});

test("the session psql of sql gets the URL without its password, and the password in PGPASSWORD alone", async () => {
  resetSession();
  process.env.DATABASE_URL =
    "postgres://tester@127.0.0.1:5999/session?sslmode=disable&password=not-a-secret%26x";
  await expect(sql("select 1")).rejects.toThrow();
  const { args, pgpassword } = handed();
  expect(args[0]).toBe("postgres://tester@127.0.0.1:5999/session?sslmode=disable");
  expect(args.filter((argument) => argument.includes("not-a-secret"))).toEqual([]);
  expect(pgpassword).toBe("not-a-secret&x");
});

test("a URL with no password reaches psql whole, and psql keeps the caller's own PGPASSWORD", async () => {
  for (const url of [
    "postgres://tester@127.0.0.1:5999/postgres?sslmode=disable",
    "postgres://127.0.0.1:5999/postgres",
  ]) {
    await sqlAt(url, ["select 1"]);
    expect(handed()).toEqual({
      args: [
        url,
        "-X",
        "-v",
        "ON_ERROR_STOP=1",
        "-v",
        "VERBOSITY=verbose",
        "-tA",
        "-c",
        "select 1",
      ],
      pgpassword: "the-callers-own-not-a-secret",
    });
  }
});

test("splitDatabaseUrl takes out every password= of the query string, the last one winning, and keeps every other parameter", () => {
  expect(
    splitDatabaseUrl(
      "postgresql://tester:not-a-secret-userinfo@[::1]:5432,db.test/dispatch?pass%77ord=not-a-secret-first&sslmode=disable&password=not-a-secret-q%26uery&application_name=a%3Db"
    )
  ).toEqual({
    url: "postgresql://tester@[::1]:5432,db.test/dispatch?sslmode=disable&application_name=a%3Db",
    password: "not-a-secret-q&uery",
  });
  expect(splitDatabaseUrl("postgres://tester:@127.0.0.1/postgres")).toEqual({
    url: "postgres://tester:@127.0.0.1/postgres",
    password: undefined,
  });
});

test("a password libpq cannot decode is refused before psql runs, naming the fault and not the URL", async () => {
  rmSync(record, { force: true });
  const call = sqlAt("postgres://tester:not-a-secret%zz@127.0.0.1:5999/postgres", ["select 1"]);
  await expect(call).rejects.toThrow(DatabaseUrlRefused);
  await expect(call).rejects.toThrow(
    "refused a Postgres URL: its password holds a % that starts no %XX escape, or %00 (the URL is not printed)"
  );
  expect(() => readFileSync(record)).toThrow();
});

test("a password whose bytes start with a byte-order mark keeps it, as libpq does", () => {
  expect(splitDatabaseUrl("postgres://tester:%EF%BB%BFnot-a-secret@127.0.0.1/postgres")).toEqual({
    url: "postgres://tester@127.0.0.1/postgres",
    password: "\uFEFFnot-a-secret",
  });
});

test("a query key %EF%BB%BFpassword is not the password, and stays in the URL", () => {
  const url = "postgres://tester@127.0.0.1/postgres?%EF%BB%BFpassword=not-a-secret&sslmode=disable";
  expect(splitDatabaseUrl(url)).toEqual({ url, password: undefined });
});

function runScriptPsql(script: string, names: readonly string[], url: string, call: string): void {
  const e2e = join(import.meta.dir, "..");
  const definitions = names
    .map(
      (name) =>
        `eval "$(sed -n '/^${name}() {.*}$/p;/^${name}() {$/,/^}$/p' ${shellQuote(join(e2e, script))})"`
    )
    .join("\n");
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `. ${shellQuote(join(e2e, "../../envoy/scripts/lib/pg-url.sh"))}\n${definitions}\n${call}`,
    ],
    { env: { ...process.env, DATABASE_URL: url, database_url: url } }
  );
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(0);
}

test("run-broker.sh hands psql DATABASE_URL without its password, and the password in PGPASSWORD alone", () => {
  runScriptPsql(
    "run-broker.sh",
    ["psql_without_hostaddr", "broker_psql"],
    "postgres://tester:not-a-secret%21@127.0.0.1:5999/dispatch?sslmode=disable",
    "broker_psql -c 'select 1'"
  );
  const { args, pgpassword } = handed();
  expect(args[0]).toBe("postgres://tester@127.0.0.1:5999/dispatch?sslmode=disable");
  expect(args.filter((argument) => argument.includes("not-a-secret"))).toEqual([]);
  expect(pgpassword).toBe("not-a-secret!");
});

test("acceptance/ci-check.sh hands psql DATABASE_URL without its password, and the password in PGPASSWORD alone", () => {
  runScriptPsql(
    "acceptance/ci-check.sh",
    ["psql_without_hostaddr", "psql_quiet"],
    "postgres://tester@127.0.0.1:5999/dispatch?password=not-a-secret%21&sslmode=disable",
    "psql_quiet -c 'select 1'"
  );
  const { args, pgpassword } = handed();
  expect(args[0]).toBe("postgres://tester@127.0.0.1:5999/dispatch?sslmode=disable");
  expect(args.filter((argument) => argument.includes("not-a-secret"))).toEqual([]);
  expect(pgpassword).toBe("not-a-secret!");
});

const corpus = (await Bun.file(
  new URL("../../../envoy/scripts/fixtures/pg-url.json", import.meta.url)
).json()) as {
  accepted: { url: string; password: string | null; bare: string }[];
  refused: { url: string; fault: string }[];
};

test("the shared corpus has accepted and refused cases", () => {
  expect([corpus.accepted.length > 0, corpus.refused.length > 0]).toEqual([true, true]);
});

test.each(corpus.accepted)(
  "the shared corpus: splits $url as libpq does",
  ({ url, password, bare }) => {
    expect(splitDatabaseUrl(url)).toEqual({ url: bare, password: password ?? undefined });
  }
);

test.each(corpus.refused)("the shared corpus: refuses $url, naming $fault", ({ url, fault }) => {
  expect(() => splitDatabaseUrl(url)).toThrow(
    `refused a Postgres URL: ${fault} (the URL is not printed)`
  );
});

test.skipIf(process.platform !== "linux")(
  "run-broker.sh execs its broker with the database URL in its environment and in no process's arguments",
  () => {
    const e2e = join(import.meta.dir, "..");
    const work = join(standIn, "broker-work");
    mkdirSync(join(work, "bin"), { recursive: true });
    writeFileSync(
      join(work, "broker"),
      [
        "#!/bin/sh",
        `tr '\\0' ' ' </proc/$$/cmdline >${shellQuote(join(work, "cmdline"))}`,
        `printf '%s' "$BROKER_DATABASE_URL" >${shellQuote(join(work, "database-url"))}`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const real = realTools.env;
    if (real === null) throw new Error("this host has no env on PATH that is no mise shim");
    writeFileSync(
      join(work, "bin", "env"),
      `#!/bin/sh\nprintf '%s\\n' "$*" >>${shellQuote(join(work, "env-args"))}\nexec ${shellQuote(real)} "$@"\n`,
      { mode: 0o755 }
    );
    const url = "postgres://tester:not-a-secret%40broker@127.0.0.1:5999/dispatch_broker";
    const run = Bun.spawnSync(
      [
        "bash",
        "-c",
        `eval "$(sed -n '/^exec_broker() {$/,/^}$/p' ${shellQuote(join(e2e, "run-broker.sh"))})"\nexec_broker`,
      ],
      {
        env: {
          PATH: `${join(work, "bin")}${delimiter}${process.env.PATH ?? ""}`,
          broker_database_url: url,
          bin_dir: work,
        },
      }
    );
    expect(run.stderr.toString()).toBe("");
    const envArgs = existsSync(join(work, "env-args"))
      ? readFileSync(join(work, "env-args"), "utf8")
      : "";
    expect({
      envArgs: envArgs.includes("not-a-secret"),
      cmdline: readFileSync(join(work, "cmdline"), "utf8").includes("not-a-secret"),
      databaseUrl: readFileSync(join(work, "database-url"), "utf8"),
    }).toEqual({ envArgs: false, cmdline: false, databaseUrl: url });
  }
);

const serverSignIns = [
  {
    name: "dev",
    given: { DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: "not-a-secret-shared-key" },
    secrets: { DISPATCH_DEV_SIGNIN_SHARED_KEY: "not-a-secret-shared-key" },
  },
  {
    name: "oidc",
    given: {
      DISPATCH_E2E_SIGNIN: "oidc",
      DISPATCH_E2E_SIGNIN_ISSUER_PORT: "9025",
      DISPATCH_E2E_SIGNIN_CLIENT_ID: "dispatch-e2e",
      DISPATCH_E2E_SIGNIN_CLIENT_SECRET: "not-a-secret-client-secret",
      DISPATCH_E2E_SIGNIN_GROUP: "dispatch-e2e-group",
      DISPATCH_E2E_SIGNING_KEY: "not-a-secret-signing-key",
    },
    secrets: {
      DISPATCH_SIGNIN_CLIENT_SECRET: "not-a-secret-client-secret",
      DISPATCH_SIGNING_KEY: "not-a-secret-signing-key",
    },
  },
] as const;

for (const signIn of serverSignIns) {
  test.skipIf(process.platform !== "linux" || Bun.which("openssl") === null)(
    `run-server.sh hands its server DATABASE_URL, the App key and the ${signIn.name} sign-in's secrets in its environment and in no process's arguments`,
    () => {
      const e2e = join(import.meta.dir, "..");
      const work = join(standIn, `server-work-${signIn.name}`);
      mkdirSync(join(work, "bin"), { recursive: true });
      const secretNames = Object.keys(signIn.secrets);
      for (const tool of ["python3", "env"] as const) {
        const real = realTools[tool];
        if (real === null) throw new Error(`this host has no ${tool} on PATH that is no mise shim`);
        writeFileSync(
          join(work, "bin", tool),
          `#!/bin/sh\nprintf '%s\\n' "${tool} $*" >>${shellQuote(join(work, "argv"))}\nexec ${shellQuote(real)} "$@"\n`,
          { mode: 0o755 }
        );
      }
      writeFileSync(
        join(work, "server"),
        [
          "#!/bin/sh",
          `tr '\\0' ' ' </proc/$$/cmdline >${shellQuote(join(work, "server-cmdline"))}`,
          `printf '%s\\n' "$DATABASE_URL" "\${#DISPATCH_APP_PEM_B64}" ${secretNames
            .map((name) => `"$${name}"`)
            .join(" ")} >${shellQuote(join(work, "server-env"))}`,
          "",
        ].join("\n"),
        { mode: 0o755 }
      );
      const url = "postgres://tester:not-a-secret%40server@127.0.0.1:5999/dispatch_e2e";
      const run = Bun.spawnSync(["bash", join(e2e, "run-server.sh")], {
        env: {
          PATH: `${join(work, "bin")}${delimiter}${process.env.PATH ?? ""}`,
          DATABASE_URL: url,
          ...signIn.given,
          DISPATCH_E2E_SERVER_BIN: join(work, "server"),
          FAKE_BROKER_PORT: "9024",
          FAKE_ENVOY_PORT: "9021",
          FAKE_GITHUB_PORT: "9022",
        },
      });
      expect(run.exitCode, run.stderr.toString()).toBe(0);
      const argv = readFileSync(join(work, "argv"), "utf8");
      const [databaseUrl, pemLength, ...secretValues] = readFileSync(
        join(work, "server-env"),
        "utf8"
      ).split("\n");
      expect({
        recorded: argv.includes("python3 ") && argv.includes("env "),
        argvPassword: argv.includes("not-a-secret%40server"),
        argvKey: argv.includes("PRIVATE KEY"),
        argvSecrets: Object.entries(signIn.secrets)
          .filter(([, value]) => argv.includes(value))
          .map(([name]) => name),
        cmdline: readFileSync(join(work, "server-cmdline"), "utf8").includes("not-a-secret"),
        databaseUrl,
        secrets: Object.fromEntries(secretNames.map((name, index) => [name, secretValues[index]])),
        pemGiven: Number(pemLength) > 0,
      }).toEqual({
        recorded: true,
        argvPassword: false,
        argvKey: false,
        argvSecrets: [],
        cmdline: false,
        databaseUrl: url,
        secrets: signIn.secrets,
        pemGiven: true,
      });
    }
  );
}

function handOver(databaseUrl: string, supplied: boolean): string {
  return handOverMessage({
    baseUrl: "http://127.0.0.1:9030",
    broadcastId: "broadcast-1",
    plannerSessionId: "planner-1",
    fakeEnvoy: "http://127.0.0.1:9031",
    databaseUrl,
    supplied,
    ports: { DISPATCH_E2E_PORT: "9030", FAKE_ENVOY_PORT: "9031" },
    env: {},
  });
}

function pastedDatabaseUrl(message: string): string {
  const command = message
    .split("\n")
    .find((line) => line.startsWith("    DISPATCH_E2E_REUSE_SERVERS=1 "));
  if (command === undefined) throw new Error(`the hand-over holds no command:\n${message}`);
  const prefix = command.trim().replace(/ bunx playwright test .*$/, "");
  const read = Bun.spawnSync(["bash", "-c", `${prefix} printenv DATABASE_URL`]);
  if (read.exitCode !== 0) throw new Error(`bash read no DATABASE_URL: ${read.stderr.toString()}`);
  return read.stdout.toString().trimEnd();
}

test("dispatch:local's hand-over prints no password a person gave in DATABASE_URL, and its command still reaches psql with that password in PGPASSWORD", async () => {
  for (const [given, bare, password] of [
    [
      "postgres://tester:not-a-secret%40hand@127.0.0.1:5999/dispatch_local?sslmode=disable",
      "postgres://tester@127.0.0.1:5999/dispatch_local?sslmode=disable",
      "not-a-secret@hand",
    ],
    [
      "postgres://tester@127.0.0.1:5999/dispatch_local?password=not-a-secret-query&sslmode=disable",
      "postgres://tester@127.0.0.1:5999/dispatch_local?sslmode=disable",
      "not-a-secret-query",
    ],
  ] as const) {
    const message = handOver(given, true);
    const pasted = pastedDatabaseUrl(message);
    resetSession();
    process.env.DATABASE_URL = pasted;
    process.env.PGPASSWORD = password;
    try {
      await expect(sql("select 1")).rejects.toThrow();
    } finally {
      process.env.PGPASSWORD = "the-callers-own-not-a-secret";
    }
    const { args, pgpassword } = handed();
    expect({
      printed: message.split("\n").filter((line) => line.includes("not-a-secret")),
      pasted,
      saysPgpassword: message.includes("exported as PGPASSWORD"),
      psqlUrl: args[0],
      pgpassword,
    }).toEqual({
      printed: [],
      pasted: bare,
      saysPgpassword: true,
      psqlUrl: bare,
      pgpassword: password,
    });
  }
});

test("dispatch:local's hand-over prints the dev container's URL and a URL with no password whole, and asks for no PGPASSWORD", () => {
  for (const [url, supplied] of [
    ["postgres://postgres:not-a-secret-dev@127.0.0.1:55432/dispatch_local?sslmode=disable", false],
    ["postgres://tester@127.0.0.1:5999/dispatch_local?sslmode=disable", true],
  ] as const) {
    const message = handOver(url, supplied);
    expect({
      database: message.includes(`  Database (truncated and reseeded on every start): ${url}\n`),
      pasted: pastedDatabaseUrl(message),
      saysPgpassword: message.includes("PGPASSWORD"),
    }).toEqual({ database: true, pasted: url, saysPgpassword: false });
  }
});
