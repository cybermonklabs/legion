import { afterAll, beforeAll, expect, test } from "bun:test";
import {
  chmodSync,
  cpSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { delimiter, join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { shellQuote } from "../../scripts/shell-quote";
import { handOverMessage } from "../local-instance-support";
import { DatabaseUrlRefused, splitDatabaseUrl } from "../pg-url";
import { resetSession, sql, sqlAt } from "../psql";

/** A stand-in psql first on PATH, which writes each argument it was given on a line of its own
 *  and the PGPASSWORD it was given (`unset` for none), and exits. The rows read what psql was
 *  handed rather than what a server answered, so they need no Postgres. The `beforeAll` below,
 *  registered after the helper's own, writes it into the directory. */
const standIn = temporaryDirectory("psql-password");
const record = join(standIn, "record");

/** The real `name` a stand-in hands its call on to, resolved once at test start, before any
 *  stand-in directory goes first on PATH: never a mise shim, and never a directory at or below
 *  `standIn`. A mise shim with no version of the tool active falls back to the next `name` on
 *  PATH, which, once the row's stand-in directory is first, is the stand-in itself, and mise stops
 *  with "shim fallback recursion detected" (`hostTool`). */
const realTools = { env: hostTool("env", standIn), python3: hostTool("python3", standIn) };

/** What the stand-in psql was last handed. */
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
  // The session psql of the session row is gone already; this lets the next `sql` of the process
  // start its own.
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

// The stand-in exits at once, so the session is lost and the call rejects; what it was started
// with is still on record.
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

// libpq decodes a password to its bytes and keeps them all, so one whose bytes start with a
// byte-order mark (EF BB BF) keeps it, and a query key that starts with one names no `password`.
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

/** Runs `call` in bash with packages/envoy's shell split sourced and the functions `names` read out
 *  of `script` (this directory's run-broker.sh or acceptance/ci-check.sh), as the script defines
 *  them, with `url` in DATABASE_URL and database_url, so its psql is the stand-in's. */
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

/** The corpus the three splits share, packages/envoy/scripts/fixtures/pg-url.json, which
 *  scripts/search-measure/pg_test.py and packages/envoy/scripts/dev-broker.test.sh read too, so the
 *  three are held to one table; each case was checked against libpq's own PQconninfoParse. */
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

for (const migration of [
  {
    name: "successful migrate and serving",
    migrateExit: 0,
    serveExit: 0,
    signal: "",
    exit: 0,
    calls: ["migrate", "serve"],
  },
  {
    name: "failed migration",
    migrateExit: 19,
    serveExit: 0,
    signal: "",
    exit: 19,
    calls: ["migrate"],
  },
  {
    name: "serving child failure",
    migrateExit: 0,
    serveExit: 27,
    signal: "",
    exit: 27,
    calls: ["migrate", "serve"],
  },
  {
    name: "SIGTERM forwarded to the serving child",
    migrateExit: 0,
    serveExit: 42,
    signal: "TERM",
    exit: 42,
    calls: ["migrate", "serve"],
  },
  {
    name: "SIGHUP forwarded to the serving child",
    migrateExit: 0,
    serveExit: 43,
    signal: "HUP",
    exit: 43,
    calls: ["migrate", "serve"],
  },
]) {
  test.skipIf(process.platform !== "linux")(
    `run-broker.sh separates M and S and cleans private LOGIN capabilities after ${migration.name}`,
    () => {
      const e2e = join(import.meta.dir, "..");
      const envoy = join(e2e, "../../envoy");
      const work = join(standIn, `broker-work-${migration.exit}`);
      const tree = join(work, "tree");
      const launcher = join(tree, "packages/dispatch/e2e/run-broker.sh");
      const module = join(tree, "packages/envoy");
      const binaries = join(module, "out/dispatch-e2e-broker");
      const privateTmp = join(work, "private");
      mkdirSync(join(work, "bin"), { recursive: true });
      mkdirSync(join(tree, "packages/dispatch/e2e"), { recursive: true });
      mkdirSync(join(module, "scripts/lib"), { recursive: true });
      mkdirSync(join(module, "internal/cipher/store"), { recursive: true });
      mkdirSync(binaries, { recursive: true });
      mkdirSync(privateTmp);
      cpSync(join(e2e, "run-broker.sh"), launcher);
      cpSync(join(envoy, "scripts/lib/pg-url.sh"), join(module, "scripts/lib/pg-url.sh"));
      cpSync(
        join(envoy, "scripts/bootstrap-cipher-roles-fixture.sh"),
        join(module, "scripts/bootstrap-cipher-roles-fixture.sh")
      );
      for (const file of [
        "roles_generate.py",
        "roles_policy.json",
        "roles_objects.sql",
        "roles_catalog.sql",
        "roles_migration.sql",
        "migrations",
      ]) {
        cpSync(
          join(envoy, "internal/cipher/store", file),
          join(module, "internal/cipher/store", file),
          { recursive: true }
        );
      }
      const recordPath = (name: string): string => shellQuote(join(work, name));
      writeFileSync(
        join(binaries, "broker"),
        [
          "#!/usr/bin/env bash",
          `tr '\\0' ' ' </proc/$$/cmdline >>${recordPath("cmdline")}`,
          `if [[ "\${1:-}" == database-rights ]]; then`,
          `  exec python3 -B -c 'import runpy,sys; r=runpy.run_path(sys.argv[1]); sys.stdout.write(r["canonical"](r["inventory"]()))' ${shellQuote(join(module, "internal/cipher/store/roles_generate.py"))}`,
          "fi",
          `for capabilities in "$TMPDIR"/dispatch-e2e-cipher-roles.*/capabilities; do`,
          `  [[ "$(stat -c %a "\${capabilities%/*}")" == 700 && "$(stat -c %a "$capabilities")" == 700 ]] || exit 31`,
          "  for file in migration-url serving-url cleanup.sql; do",
          `    [[ "$(stat -c %a "$capabilities/$file")" == 600 ]] || exit 32`,
          "  done",
          "done",
          `printf '%s\\n' "\${1:-serve}" >>${recordPath("calls")}`,
          `printf '%s\\n' "\${1:-serve}" >>${recordPath("lifecycle")}`,
          `if [[ "\${1:-}" == migrate ]]; then`,
          `  [[ "$BROKER_DATABASE_URL" == *://cipher_fixture_migrate_* && -z "\${BROKER_DATABASE_SERVING_ROLE:-}" ]] || exit 33`,
          `  [[ "$BROKER_DATABASE_URL" == "$(cat "$capabilities/migration-url")" ]] || exit 34`,
          `  printf '%s\\n' "\${BROKER_DATABASE_URL#*@}" >${recordPath("migration-location")}`,
          `  cp "$capabilities/cleanup.sql" ${recordPath("expected-cleanup")}`,
          `  exit ${migration.migrateExit}`,
          "fi",
          `[[ "$#" == 0 && "$BROKER_DATABASE_URL" == *://cipher_fixture_serving_* && "$BROKER_DATABASE_SERVING_ROLE" == cipher_serving ]] || exit 35`,
          `[[ "$BROKER_DATABASE_URL" == "$(cat "$capabilities/serving-url")" && "\${BROKER_DATABASE_URL#*@}" == "$(cat ${recordPath("migration-location")})" ]] || exit 36`,
          ...(migration.signal === ""
            ? []
            : [
                `trap ${shellQuote(`printf stopped >${recordPath("child-stopped")}; exit ${migration.serveExit}`)} ${migration.signal}`,
                `kill -s ${migration.signal} "$PPID"`,
                "while :; do sleep 0.1; done",
              ]),
          `exit ${migration.serveExit}`,
          "",
        ].join("\n"),
        { mode: 0o755 }
      );
      for (const name of ["dev-oidc-issuer", "requestseed"]) {
        writeFileSync(join(binaries, name), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
      }
      writeFileSync(join(work, "bin/curl"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
      // Use the real bootstrap helper against a psql protocol stand-in. No SQL
      // executes, but the helper still generates the distinct LOGINs and files.
      writeFileSync(
        join(work, "bin/psql"),
        [
          "#!/usr/bin/env bash",
          `printf '%s\\n' "$*" >>${recordPath("psql-args")}`,
          `printf '%s\\n' "\${PGPASSWORD-unset}" >>${recordPath("psql-passwords")}`,
          `[[ -z "\${PGHOSTADDR:-}" ]] || exit 37`,
          `if [[ "$*" == *ECHO=none* ]]; then`,
          `  database="\${1%%\\?*}"; database="\${database##*/}"`,
          "  while IFS= read -r line; do",
          `    case "$line" in '\\echo '*) printf '{"database":"%s"}\\n%s\\n' "$database" "\${line#* }" ;; esac`,
          "  done",
          `elif [[ "\${*: -2:1}" == -f ]]; then`,
          `  cat "\${@: -1}" >${recordPath("cleanup")}`,
          `  printf 'cleanup\\n' >>${recordPath("lifecycle")}`,
          "fi",
          "",
        ].join("\n"),
        { mode: 0o755 }
      );
      for (const tool of ["env", "python3"] as const) {
        const real = realTools[tool];
        if (real === null) throw new Error(`this host has no real ${tool}`);
        writeFileSync(
          join(work, "bin", tool),
          `#!/bin/sh\nprintf '%s\\n' "${tool} $*" >>${recordPath("argv")}\nexec ${shellQuote(real)} "$@"\n`,
          { mode: 0o755 }
        );
      }
      const run = Bun.spawnSync(["bash", launcher, "broker"], {
        env: {
          PATH: `${join(work, "bin")}${delimiter}${process.env.PATH ?? ""}`,
          DATABASE_URL:
            "postgres://tester:not-a-secret%40broker@127.0.0.1:5999/dispatch?sslmode=disable",
          DISPATCH_E2E_BROKER_BIN_DIR: binaries,
          DEV_OIDC_ISSUER_PORT: "9025",
          PGHOSTADDR: "192.0.2.1",
          TMPDIR: privateTmp,
        },
      });
      expect(run.exitCode, run.stderr.toString()).toBe(migration.exit);
      expect(readFileSync(join(work, "calls"), "utf8").trimEnd().split("\n")).toEqual(
        migration.calls
      );
      expect(readFileSync(join(work, "lifecycle"), "utf8").trimEnd().split("\n")).toEqual([
        ...migration.calls,
        "cleanup",
      ]);
      expect(readFileSync(join(work, "cleanup"), "utf8")).toBe(
        readFileSync(join(work, "expected-cleanup"), "utf8")
      );
      expect(readdirSync(privateTmp)).toEqual([]);
      if (migration.signal !== "") {
        expect(readFileSync(join(work, "child-stopped"), "utf8")).toBe("stopped");
      }
      expect(
        readFileSync(join(work, "psql-passwords"), "utf8")
          .trimEnd()
          .split("\n")
          .every((password) => password === "not-a-secret@broker")
      ).toBe(true);
      expect(run.stdout.toString() + run.stderr.toString()).not.toMatch(
        /cipher_fixture_(?:migrate|serving)_[a-f0-9]+:[^@]+@/
      );
      for (const file of ["argv", "cmdline", "psql-args"]) {
        const text = readFileSync(join(work, file), "utf8");
        expect(text.includes("not-a-secret")).toBe(false);
        expect(text).not.toMatch(/cipher_fixture_(?:migrate|serving)_[a-f0-9]+:[^@]+@/);
      }
      expect(run.stdout.toString() + run.stderr.toString()).not.toContain("not-a-secret");
    }
  );
}

/** Each sign-in run-server.sh starts its server for: the settings a run gives it, and the sign-in
 *  secrets the server gets from them, each a canary of its own (e2e/run-server.sh's
 *  `signin_secret_env`). */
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
      // A python3 and an env first on PATH that record their arguments before they run, as
      // held-port.py and env would carry a setting named to them, and a stand-in server that
      // writes its own arguments and the settings it was given.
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

/** What `dispatch:local` prints once its instance is up, for the database `databaseUrl`. */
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

/** The DATABASE_URL the hand-over's command gives its run, as bash reads that command's words. */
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

// The command's run reuses the instance's servers (DISPATCH_E2E_REUSE_SERVERS=1), so its one
// reader of DATABASE_URL is e2e/psql.ts; the session psql of `sql` stands in for it here.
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
  // The dev container's URL is one the command makes itself (`supplied` false), so it prints whole
  // whatever its password: the stand-in here takes the place of the dev container's literal.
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
