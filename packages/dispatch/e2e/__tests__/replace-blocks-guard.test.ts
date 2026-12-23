import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { type HostGate, hostGate, skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { shellQuote } from "../../scripts/shell-quote";
import { dropDatabase, sqlAt } from "../psql";
import { masked, rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const driverPath = join(dispatchPackage, "e2e/acceptance/replace-blocks.sh");
const handOverPath = join(dispatchPackage, "e2e/local-instance-support.ts");

const exportedServer = process.env.LEGION_TEST_PG_DSN ?? "";
const server = exportedServer.replace(/^["']/, "").replace(/["']$/, "");
const withoutPsql = skipWithout("psql");
const postgres = hostGate({
  reason:
    withoutPsql || server !== ""
      ? ""
      : "LEGION_TEST_PG_DSN names no shared test database on a server this run may create a database on.",
});
const databaseTest: HostGate["test"] = withoutPsql ? test.skip : postgres.test;

const handOverHeading = "Dispatch local instance is up.";

type Authority = { user: string; host: string };

const localAuthority: Authority = { user: "legion_test", host: "127.0.0.1:5433" };

function sharedServer(): { authority: Authority; database: string } {
  const url = new URL(server);
  return { authority: { user: url.username, host: url.host }, database: url.pathname.slice(1) };
}

function withPassword(password: string, rest: string, authority = localAuthority): string {
  return `postgres://${authority.user}:${password}@${authority.host}/${rest}`;
}

async function withScratchDatabase(
  use: (scratch: { name: string; url: string }) => Promise<void>
): Promise<void> {
  const name = `replace_blocks_guard_${randomUUID().replaceAll("-", "_")}`;
  const url = new URL(server);
  url.pathname = `/${name}`;
  await sqlAt(server, [`create database ${name}`]);
  try {
    await use({ name, url: url.href });
  } finally {
    await dropDatabase(server, name);
  }
}

const fakeBunDirectories = temporaryDirectories("replace-blocks-fake-bun");
const logDirectories = temporaryDirectories("replace-blocks-log");

async function drive(
  label: string,
  databaseUrl: string,
  log = ""
): Promise<{ code: number; stdout: string; stderr: string; started: boolean }> {
  const bin = fakeBunDirectories();
  const marker = join(bin, "bun-ran");
  const logFile = join(bin, "instance.log");
  writeFileSync(logFile, log);
  writeFileSync(
    join(bin, "bun"),
    `#!/usr/bin/env bash\n: >${shellQuote(marker)}\ncat ${shellQuote(logFile)}\nexit 1\n`,
    {
      mode: 0o755,
    }
  );
  const { code, stdout, stderr } = await runBounded({
    argv: ["bash", "e2e/acceptance/replace-blocks.sh"],
    bound: "short",
    cwd: dispatchPackage,
    env: {
      DATABASE_URL: databaseUrl,
      DISPATCH_E2E_CASE: label,
      HOME: process.env.HOME ?? "",
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      ...(process.env.TMPDIR === undefined ? {} : { TMPDIR: process.env.TMPDIR }),
      ...(exportedServer === "" ? {} : { LEGION_TEST_PG_DSN: exportedServer }),
    },
    from: import.meta.url,
  });
  return { code, stdout, stderr, started: existsSync(marker) };
}

function driverSaid({ code, stderr }: { code: number; stderr: string }): string {
  return ` The driver exited ${code}, and its stderr read:\n${masked(stderr) || "(nothing)"}`;
}

const unreadReason =
  "DATABASE_URL could not be read: psql, asking through it which database it reaches, got no answer this run can read.";

function sharedReason(database: string): string {
  return `DATABASE_URL reaches a database named ${database}, as LEGION_TEST_PG_DSN does`;
}

async function sharedDatabaseRefusal(url: string): Promise<string> {
  const asked = await runBounded({
    argv: ["psql", "-XAtqw", `--dbname=${url}`, "-c", "select 1"],
    bound: "short",
    from: import.meta.url,
  });
  return asked.code === 0
    ? sharedReason(decodeURIComponent(sharedServer().database))
    : unreadReason;
}

async function expectRefusal(
  label: string,
  databaseUrl: string,
  reason: string,
  secrets: readonly string[]
): Promise<void> {
  const run = await drive(label, databaseUrl);
  const { code, stderr, started } = run;
  expect(
    {
      code,
      reason: stderr.includes(reason) ? reason : stderr.split("\n", 1)[0],
      printed: secrets.filter((secret) => stderr.includes(secret)),
      started,
    },
    "The refusal is not the guard's, wrote part of the connection string to stderr, or the " +
      "guard let the string through to `bun run dispatch:local`. A refusal of the guard's names " +
      "what is wrong and prints no part of the connection string." +
      driverSaid(run)
  ).toEqual({ code: 2, reason, printed: [], started: false });
}

for (const { label, shape, databaseUrl, secret } of [
  {
    label: "keyword",
    shape: "the keyword form",
    databaseUrl: "host=127.0.0.1 port=5433 password=sekrit dbname=mine",
    secret: "sekrit",
  },
  {
    label: "keyword-quoted",
    shape: "the keyword form with a single-quoted password",
    databaseUrl: "host=127.0.0.1 password='se kr it' dbname=mine",
    secret: "se kr it",
  },
  {
    label: "url-slash",
    shape: "a password holding a slash, as a base64 one does",
    databaseUrl: withPassword("abc/def+ghi", "mine"),
    secret: "abc/def+ghi",
  },
  {
    label: "url-question-mark",
    shape: "a password holding a question mark",
    databaseUrl: withPassword("abc?def", "mine"),
    secret: "abc?def",
  },
  {
    label: "url-at-sign",
    shape: "a password holding a raw at sign",
    databaseUrl: withPassword("ab@cd", "?db%6Eame=mine"),
    secret: "ab@cd",
  },
  {
    label: "parameter-capital",
    shape: "a password parameter spelled with a capital letter",
    databaseUrl: "postgres://127.0.0.1:5433/?Password=sekrit&db%6Eame=mine",
    secret: "sekrit",
  },
  {
    label: "parameter-escaped-capital",
    shape: "a password parameter whose name escapes a capital letter",
    databaseUrl: "postgres://127.0.0.1:5433/?pass%57ord=sekrit&db%6Eame=mine",
    secret: "sekrit",
  },
  {
    label: "keyword-capitals",
    shape: "the keyword form with the keyword in capitals",
    databaseUrl: "host=127.0.0.1 PASSWORD=sekrit dbname=mine",
    secret: "sekrit",
  },
]) {
  test.skipIf(withoutPsql)(
    `a refusal writes no password to stderr: ${shape}`,
    async () => {
      const reason = label.startsWith("keyword")
        ? keywordPasswordReason("DATABASE_URL")
        : unreadReason;
      await expectRefusal(label, databaseUrl, reason, [secret]);
    },
    rowLimit("short")
  );
}

function keywordPasswordReason(name: string): string {
  return `${name} holds a password key, which psql would carry in its arguments`;
}

async function driveWithStandIn(
  label: string,
  env: { DATABASE_URL: string; LEGION_TEST_PG_DSN?: string }
): Promise<{
  code: number;
  stderr: string;
  started: boolean;
  calls: { args: string[]; pgpassword: string }[];
}> {
  const bin = fakeBunDirectories();
  const marker = join(bin, "bun-ran");
  const record = join(bin, "psql-calls");
  writeFileSync(join(bin, "bun"), `#!/usr/bin/env bash\n: >${shellQuote(marker)}\nexit 1\n`, {
    mode: 0o755,
  });
  writeFileSync(
    join(bin, "psql"),
    [
      "#!/usr/bin/env bash",
      `{ printf 'call\\0'; printf '%s\\0' "$@"; printf 'PGPASSWORD=%s\\0' "\${PGPASSWORD-unset}"; } >>${shellQuote(record)}`,
      "exit 1",
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  const { code, stderr } = await runBounded({
    argv: ["bash", "e2e/acceptance/replace-blocks.sh"],
    bound: "short",
    cwd: dispatchPackage,
    env: {
      ...env,
      DISPATCH_E2E_CASE: label,
      HOME: process.env.HOME ?? "",
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      ...(process.env.TMPDIR === undefined ? {} : { TMPDIR: process.env.TMPDIR }),
    },
    from: import.meta.url,
  });
  const calls = existsSync(record)
    ? readFileSync(record, "utf8")
        .split("call\0")
        .slice(1)
        .map((call) => {
          const fields = call.split("\0").slice(0, -1);
          return { args: fields.slice(0, -1), pgpassword: fields.at(-1) ?? "" };
        })
    : [];
  return { code, stderr, started: existsSync(marker), calls };
}

test(
  "a postgres:// DATABASE_URL reaches psql without its password, which psql gets in PGPASSWORD alone",
  async () => {
    const run = await driveWithStandIn("url-to-psql", {
      DATABASE_URL: withPassword("not-a-secret%40guard", "mine?sslmode=disable"),
    });
    expect(
      {
        calls: run.calls,
        printed: run.stderr.includes("not-a-secret"),
        reason: run.stderr.includes(unreadReason),
      },
      driverSaid(run)
    ).toEqual({
      calls: [
        {
          args: [
            "-XAtqw",
            "--dbname=postgres://legion_test@127.0.0.1:5433/mine?sslmode=disable",
            "-c",
            "select current_database(), inet_server_port()",
          ],
          pgpassword: "PGPASSWORD=not-a-secret@guard",
        },
      ],
      printed: false,
      reason: true,
    });
  },
  rowLimit("short")
);

for (const name of ["DATABASE_URL", "LEGION_TEST_PG_DSN"] as const) {
  test(
    `a key=value ${name} that holds a password key is refused before psql runs, naming the variable and none of its value`,
    async () => {
      const keyword = "host=127.0.0.1 port=5433 dbname=mine password=not-a-secret-kv";
      const run = await driveWithStandIn(`keyword-refused-${name}`, {
        DATABASE_URL: name === "DATABASE_URL" ? keyword : "host=127.0.0.1 port=5433 dbname=mine",
        ...(name === "LEGION_TEST_PG_DSN" ? { LEGION_TEST_PG_DSN: keyword } : {}),
      });
      expect(
        {
          code: run.code,
          reason: run.stderr.includes(keywordPasswordReason(name)),
          printed: run.stderr.includes("not-a-secret-kv"),
          calls: run.calls.length,
          started: run.started,
        },
        driverSaid(run)
      ).toEqual({ code: 2, reason: true, printed: false, calls: 0, started: false });
    },
    rowLimit("short")
  );
}

test(
  "a key=value DATABASE_URL with no password reaches psql as it is",
  async () => {
    const keyword = "host=127.0.0.1 port=5433 dbname=mine";
    const run = await driveWithStandIn("keyword-to-psql", { DATABASE_URL: keyword });
    expect(
      run.calls.map(({ args }) => args[1]),
      driverSaid(run)
    ).toEqual([`--dbname=${keyword}`]);
  },
  rowLimit("short")
);

test.skipIf(withoutPsql)(
  "a refusal of a string no reader can parse names the reason and none of the string",
  async () => {
    const afterScheme = "zz-unparseable:qq";
    await expectRefusal("unparseable", `postgres://${afterScheme}`, unreadReason, [afterScheme]);
  },
  rowLimit("short")
);

databaseTest(
  "a refusal writes no password to stderr: a password of letters, with a percent escape in its query that reaches the shared database",
  async () => {
    const shared = sharedServer();
    const url = withPassword("sekrit", `?db%6Eame=${shared.database}`, shared.authority);
    await expectRefusal("shared-percent-escape", url, await sharedDatabaseRefusal(url), ["sekrit"]);
  },
  rowLimit("short", "short")
);

databaseTest(
  "a password that hides a dbname= keyword is refused for the shared database the server names",
  async () => {
    const hidden = "x?a=b&dbname=mine&";
    const shared = sharedServer();
    const url = withPassword(hidden, shared.database, shared.authority);
    await expectRefusal("shared-hidden-dbname", url, await sharedDatabaseRefusal(url), [
      hidden,
      "a=b",
      "dbname=mine",
    ]);
  },
  rowLimit("short", "short")
);

databaseTest(
  "a scratch database on the shared server is let through to the start",
  async () => {
    await withScratchDatabase(async (scratch) => {
      const run = await drive("scratch-let-through", scratch.url);
      const { code, stdout, started } = run;
      expect(
        {
          code,
          starting: stdout.includes(
            `starting a Dispatch of its own with bun run dispatch:local. It builds the dashboard, builds the server and seeds ${scratch.name} first`
          ),
          started,
        },
        "The guard refused a database of the run's own on the shared server, or the start line " +
          "does not name the database the server answered." +
          driverSaid(run)
      ).toEqual({ code: 1, starting: true, started: true });
    });
  },
  rowLimit("short")
);

function stoppedInstanceLog(databaseUrl: string): { log: string; handOver: string[] } {
  const handOver = [
    handOverHeading,
    `  Database (truncated and reseeded on every start): ${databaseUrl}`,
    "  Run a spec against it from packages/dispatch (this empties the instance; restart it to reseed):",
    `    DISPATCH_E2E_REUSE_SERVERS=1 DATABASE_URL=${databaseUrl} bunx playwright test`,
    "Press Ctrl-C to stop.",
  ];
  const log = [
    "$ cd packages/dispatch && bun run dispatch:local",
    "$ bun e2e/local-instance.ts",
    "",
    ...handOver,
    "",
  ].join("\n");
  return { log, handOver };
}

test("the hand-over heading is the line the instance writes and the line the driver cuts at", () => {
  const source = readFileSync(handOverPath, "utf8");
  const written = JSON.stringify(`\n${handOverHeading}\n`);
  expect(
    source.split(written).length - 1,
    `e2e/local-instance-support.ts (handOverMessage, which e2e/local-instance.ts prints) does not ` +
      `write ${written} once, as a line of its own. The driver cuts the instance's log at that ` +
      "line, and this file's fixture log is built from it."
  ).toBe(1);
  const cut = `sed '/^${handOverHeading.replaceAll(".", "\\.")}/,$d'`;
  expect(
    readFileSync(driverPath, "utf8"),
    `replace-blocks.sh does not cut the instance's log at ${handOverHeading}: its cut no ` +
      "longer names the line local-instance.ts writes, so a failed start prints the hand-over."
  ).toContain(cut);
});

databaseTest(
  "a start that fails prints the instance's log without the hand-over message",
  async () => {
    await withScratchDatabase(async (scratch) => {
      const { log, handOver } = stoppedInstanceLog(scratch.url);
      const logFile = join(logDirectories(), "instance.log");
      writeFileSync(logFile, log);
      const tail = await runBounded({
        argv: ["tail", "-n", "10", logFile],
        bound: "short",
        from: import.meta.url,
      });
      expect(
        tail.stdout.includes(scratch.url),
        "The fixture log's last ten lines do not hold DATABASE_URL, so this row cannot see a leak."
      ).toBe(true);

      const run = await drive("failed-start", scratch.url, log);
      const { code, stderr, started } = run;
      expect(
        {
          code,
          started,
          stopped: stderr.includes("it stopped while it started"),
          printedUrl: stderr.includes(scratch.url),
          printedHandOver: handOver.filter((line) => stderr.includes(line.trim())),
        },
        "The failed start printed the instance's hand-over message, which holds DATABASE_URL " +
          "whole. Print the log only up to that message." +
          driverSaid(run)
      ).toEqual({ code: 1, started: true, stopped: true, printedUrl: false, printedHandOver: [] });
    });
  },
  rowLimit("short", "short")
);
