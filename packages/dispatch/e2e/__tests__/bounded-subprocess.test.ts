// Job: Check bounded-subprocess.ts's timeout diagnostics and cleanup against real subprocesses.
import { expect, test } from "bun:test";
import { randomInt, randomUUID } from "node:crypto";
import { readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Subprocess } from "bun";
import { beforeDeadline, bounds, masked, named, runBounded, whether } from "./bounded-subprocess";

const boundedModule = fileURLToPath(new URL("./bounded-subprocess.ts", import.meta.url));
const exitDirectory = temporaryDirectories("bounded-exit");

/** Whether `path` exists: false only where it is missing (ENOENT), as `/proc` is on a machine that
 *  lists its processes with `ps`. Any other failure of the check, EACCES among them, throws, so a
 *  file whose rows need the path fails where it cannot read it, rather than skipping those rows
 *  as a machine without it would. */
function present(path: string): boolean {
  try {
    statSync(path);
    return true;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return false;
    throw error;
  }
}

/** The command line of every process on the machine, by pid, with its words joined by spaces; or
 *  undefined where neither `/proc` nor `ps` lists processes. Without `/proc`, one `ps` lists them,
 *  run by `Bun.spawnSync` with no bound, so a `ps` that never ends is never stopped. That is a
 *  stated edge: Linux lists its processes under `/proc` and never runs it. */
function commandLines(): Map<number, string> | undefined {
  const lines = new Map<number, string>();
  if (present("/proc/self/cmdline")) {
    for (const entry of readdirSync("/proc")) {
      if (!/^\d+$/.test(entry)) continue;
      try {
        const words = readFileSync(`/proc/${entry}/cmdline`, "utf8").split("\0");
        lines.set(Number(entry), words.join(" ").trim());
      } catch {
        // The process ended between the directory read and the read of its command line.
      }
    }
    return lines;
  }
  const ps = Bun.spawnSync(["ps", "-A", "-o", "pid=,args="], { stderr: "ignore" });
  if (!ps.success) return undefined;
  for (const line of ps.stdout.toString().split("\n")) {
    const [, pid, args] = /^\s*(\d+)\s+(.*)$/.exec(line) ?? [];
    if (pid !== undefined && args !== undefined) lines.set(Number(pid), args);
  }
  return lines;
}

/** The pid and command line of every process whose command line holds `word`. */
function holding(word: string): [number, string][] {
  return [...(commandLines() ?? new Map<number, string>())].filter(([, line]) =>
    line.includes(word)
  );
}

/** Sends `signal` to `pid`, a process or, when negative, a process group. A process that ended
 *  between the read of the table and this kill answers ESRCH, which is no failure of the row, so
 *  it does not replace the assertion the row is making. */
function kill(pid: number, signal: NodeJS.Signals): void {
  try {
    process.kill(pid, signal);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
  }
}

test.skipIf(!present("/proc/self/stat"))(
  "a process that exits while its bounded child runs kills what that child started before it ends",
  async () => {
    const seconds = `120.${randomInt(10_000_000, 100_000_000)}`;
    const dir = exitDirectory();
    let child: Subprocess | undefined;
    try {
      const script = join(dir, "exits.ts");
      writeFileSync(
        script,
        `import { existsSync, readFileSync, watch } from "node:fs";
import { runBounded } from ${JSON.stringify(boundedModule)};
const started = Promise.withResolvers<void>();
const watcher = watch(".", () => {
  if (existsSync("started") && readFileSync("started", "utf8") === "started\\n") started.resolve();
});
void runBounded({
  argv: ["bash", "-c", "setsid sleep ${seconds} >/dev/null 2>&1 & echo started > started; exec sleep ${seconds}"],
  bound: "harnessChild",
  from: import.meta.url,
});
await started.promise;
watcher.close();
process.exit(0);
`
      );
      const env = { ...process.env };
      delete env.DISPATCH_E2E_BOUNDED_TOKENS;
      // The test runner must not own a bounded child that could clean up for the exit listener.
      child = Bun.spawn([process.execPath, script], { cwd: dir, env, stderr: "inherit" });
      expect(await beforeDeadline(child.exited, performance.now() + bounds.harnessChild)).toBe(0);
      const cleared = await whether(() => holding(seconds).length === 0, "harnessChild");
      expect(
        cleared,
        `processes still listed after the bounded child's parent exited:\n${holding(seconds)
          .map(([pid, line]) => `${pid} ${line}`)
          .join("\n")}`
      ).toBe(true);
    } finally {
      if (child?.exitCode === null) {
        child.kill("SIGKILL");
        await child.exited;
      }
      for (const [pid] of holding(seconds)) kill(pid, "SIGKILL");
    }
  }
);

// A child that is still sleeping when its own bound passes must say what it had written and which
// processes were live, rather than leave a later reader with only its command and elapsed time.
// The markers are passed through the environment so a failure that prints them proves it read the
// child's pipes; the password proves each reported line was masked before it reached the public log.
test("a bounded child at its bound reports its last output and the processes it still runs", async () => {
  const marks = { stderr: `stderr-${randomUUID()}`, stdout: `stdout-${randomUUID()}` };
  const password = `made-up-${randomUUID()}`;
  const child = {
    argv: [
      "bash",
      "-c",
      `printf 'line %s\\n' {1..250}; printf '%s\\npassword=%s\\n' "$STDOUT_MARK" "$PASSWORD"; ` +
        `printf '%s\\n' "$STDERR_MARK" >&2; exec sleep 120`,
    ],
    env: {
      PASSWORD: password,
      PATH: process.env.PATH ?? "",
      STDERR_MARK: marks.stderr,
      STDOUT_MARK: marks.stdout,
    },
    from: import.meta.url,
  };
  const failure = await runBounded({ ...child, bound: "stuckOnPurpose" }).then(
    ({ code }) => `the child ended by itself, with exit ${code}`,
    (error: unknown) => (error instanceof Error ? error.message : String(error))
  );

  expect(failure, "the timeout did not name the child").toStartWith(
    `the bounded child ${named(child)} did not end inside the stuckOnPurpose bound of `
  );
  expect(failure, "the timeout lacks the stdout marker").toContain(marks.stdout);
  expect(failure, "the timeout lacks the stderr marker").toContain(marks.stderr);
  expect(failure, "the timeout printed the child's password").not.toContain(password);
  expect(failure, "the timeout printed output older than its last lines").not.toContain("line 1\n");
  expect(failure, "the timeout names no process still running").toMatch(
    /still running when its bound passed:\n {2}pid=\d+ ppid=\d+ name=/
  );
});

test("every bound a STAYS row may name is below 55 s", () => {
  // Acceptance and repeat drivers have their own guards; their bounds are listed in the header.
  const driverBounds = ["short", "edgeRun"];
  for (const [name, ms] of Object.entries(bounds)) {
    if (!driverBounds.includes(name)) expect(ms, name).toBeLessThan(55_000);
  }
});

test("a stalled harnessChild child fails at its own bound, naming the child, before the command's guard", async () => {
  const child = { argv: ["sleep", "120"], from: import.meta.url };
  const started = performance.now();
  await expect(runBounded({ ...child, bound: "harnessChild" })).rejects.toThrow(
    `the bounded child ${named(child)} did not end inside the harnessChild bound of ${bounds.harnessChild} ms`
  );
  expect(performance.now() - started).toBeWithin(bounds.harnessChild - 100, 60_000);
});

test("a child's name hides each password libpq reads and keeps the rest", () => {
  // Each URL that carries a password is built from its parts, as replace-blocks-guard.test.ts
  // builds its own, so this source holds no `user:password@host` literal for a credential scanner
  // to stop on. Every password here is made up, and the forms include each one that file gives
  // its driver.
  const withPassword = (password: string) =>
    `postgres://legion_test:${password}@127.0.0.1:5433/mine`;
  const hiddenUrl = withPassword("***");
  const forms: Record<string, readonly [text: string, shown: string]> = {
    "a URL password holding a slash": [withPassword("abc/def+ghi"), hiddenUrl],
    "a URL password holding a question mark": [withPassword("abc?def"), hiddenUrl],
    "a URL password holding a hash": [withPassword("abc#def"), hiddenUrl],
    "a URL password holding an at sign": [withPassword("ab@cd"), hiddenUrl],
    "a URL password holding a query": [withPassword("x?a=b&dbname=mine&"), hiddenUrl],
    "the keyword form": [
      "host=127.0.0.1 port=5433 password=sekrit dbname=mine",
      "host=127.0.0.1 port=5433 password=*** dbname=mine",
    ],
    "the keyword form with a single-quoted password": [
      "host=127.0.0.1 password='se kr it' dbname=mine",
      "host=127.0.0.1 password=*** dbname=mine",
    ],
    "the keyword form with the keyword in capitals": [
      "host=127.0.0.1 PASSWORD=sekrit dbname=mine",
      "host=127.0.0.1 PASSWORD=*** dbname=mine",
    ],
    "the keyword form with whitespace on both sides of its =": [
      "host=127.0.0.1 password = sekrit dbname=mine",
      "host=127.0.0.1 password = *** dbname=mine",
    ],
    "the keyword form with whitespace after its =": [
      "host=127.0.0.1 password= sekrit dbname=mine",
      "host=127.0.0.1 password= *** dbname=mine",
    ],
    "the keyword form across lines": [
      "host=127.0.0.1\npassword=sekrit\ndbname=mine",
      "host=127.0.0.1\npassword=***\ndbname=mine",
    ],
    "the keyword form as a variable's value": [
      "DATABASE_URL=password=sekrit host=127.0.0.1",
      "DATABASE_URL=password=*** host=127.0.0.1",
    ],
    "the keyword form inside JSON": [
      '{"dsn":"password=sekrit","other":"dbname=mine"}',
      '{"dsn":"password=***","other":"dbname=mine"}',
    ],
    "a password parameter spelled with a capital letter": [
      "postgres://127.0.0.1:5433/?Password=sekrit&db%6Eame=mine",
      "postgres://127.0.0.1:5433/?Password=***&db%6Eame=mine",
    ],
    "a password parameter whose name escapes a capital letter": [
      "postgres://127.0.0.1:5433/?pass%57ord=sekrit&db%6Eame=mine",
      "postgres://127.0.0.1:5433/?pass%57ord=***&db%6Eame=mine",
    ],
    "the oauth_client_secret keyword": [
      "host=127.0.0.1 oauth_client_secret=sekrit dbname=mine",
      "host=127.0.0.1 oauth_client_secret=*** dbname=mine",
    ],
    "an oauth_client_secret parameter whose name escapes an underscore": [
      "postgres://127.0.0.1:5433/?oauth%5Fclient_secret=sekrit&dbname=mine",
      "postgres://127.0.0.1:5433/?oauth%5Fclient_secret=***&dbname=mine",
    ],
    "a scram_client_key query parameter": [
      "postgres://127.0.0.1:5433/?scram_client_key=sekrit&dbname=mine",
      "postgres://127.0.0.1:5433/?scram_client_key=***&dbname=mine",
    ],
    "the scram_server_key keyword in capitals": [
      "host=127.0.0.1 SCRAM_SERVER_KEY=sekrit dbname=mine",
      "host=127.0.0.1 SCRAM_SERVER_KEY=*** dbname=mine",
    ],
    "a URL with no password": [
      "postgres://127.0.0.1:5433/mine?sslmode=disable",
      "postgres://127.0.0.1:5433/mine?sslmode=disable",
    ],
    "a URL with a user and no password": [
      "postgres://legion_test@127.0.0.1:5433/mine",
      "postgres://legion_test@127.0.0.1:5433/mine",
    ],
    // Over-masked on purpose: a password may hold `/` or `?`, so an `@` later in the word reads
    // as the end of one, and the port and the path go with it.
    "a URL with no password and an at sign in its query": [
      "postgres://127.0.0.1:5433/mine?application_name=a@b",
      "postgres://127.0.0.1:***@b",
    ],
    "keys that are not password": [
      "host=127.0.0.1 passwords=x mypassword=x dbname=mine",
      "host=127.0.0.1 passwords=x mypassword=x dbname=mine",
    ],
    "keys that are not oauth_client_secret or scram_client_key": [
      "host=127.0.0.1 my_oauth_client_secret=x scram_client_keys=x dbname=mine",
      "host=127.0.0.1 my_oauth_client_secret=x scram_client_keys=x dbname=mine",
    ],
    "an empty keyword value, which holds no password": [
      "host=127.0.0.1 password=",
      "host=127.0.0.1 password=",
    ],
    "an empty password parameter, which holds no password": [
      "postgres://127.0.0.1:5433/?password=&dbname=mine",
      "postgres://127.0.0.1:5433/?password=&dbname=mine",
    ],
    "a PGPASSWORD assignment in lower case": [
      "pgpassword=sekrit psql -c 'select 1'",
      "pgpassword=*** psql -c 'select 1'",
    ],
    "a PGPASSWORD assignment with a single-quoted value": [
      "PGPASSWORD='se kr it' psql",
      "PGPASSWORD=*** psql",
    ],
    "an empty PGPASSWORD assignment, which holds no password": [
      "PGPASSWORD= psql",
      "PGPASSWORD= psql",
    ],
    "variables libpq does not read": [
      "DB_PASSWORD=x MY_PGPASSWORD=x psql",
      "DB_PASSWORD=x MY_PGPASSWORD=x psql",
    ],
    "the keyword form glued to psql's -d": ["-dpassword=sekrit", "-dpassword=***"],
    "the sslpassword keyword glued to psql's -d": [
      "-dsslpassword=sekrit host=127.0.0.1",
      "-dsslpassword=*** host=127.0.0.1",
    ],
    "a PGPASSWORD assignment glued to a short option": ["-ePGPASSWORD=sekrit", "-ePGPASSWORD=***"],
    "the keyword form after two grouped short options": ["-Xdpassword=sekrit", "-Xdpassword=***"],
    "the keyword form after the short options psql groups": [
      "-XAtqwdpassword=sekrit",
      "-XAtqwdpassword=***",
    ],
    "a PGPASSWORD assignment after grouped short options": [
      "-XdPGPASSWORD=sekrit",
      "-XdPGPASSWORD=***",
    ],
    // psql's `-1` is an option too, and groups with `-d` as a letter does.
    "the keyword form after psql's -1 grouped with -d": ["-1dpassword=sekrit", "-1dpassword=***"],
    // Over-masked on purpose: after `-`, any run of letters reads as options, so a longer key that
    // ends in a secret key is hidden too.
    "a longer key that ends in a secret key, after a short option": [
      "-dmypassword=x",
      "-dmypassword=***",
    ],
    // A key after `-` stands after a character no key holds, so a long option hides as the
    // keyword form does.
    "the keyword form as a long option": ["--password=sekrit", "--password=***"],
    "short options that hold no secret key": [
      "-dbname=x -dmydb -dpasswords=x -Xdbname=x",
      "-dbname=x -dmydb -dpasswords=x -Xdbname=x",
    ],
  };
  expect(
    Object.fromEntries(Object.entries(forms).map(([form, [text]]) => [form, masked(text)])),
    "A child's name, which the cost line and a failure print on the run's stderr, still holds a " +
      "password of the form named, or hides other than what this row expects of that form."
  ).toEqual(Object.fromEntries(Object.entries(forms).map(([form, [, shown]]) => [form, shown])));
  // `named` itself, for what it does beyond `masked` with an argument: each argument is masked on
  // its own, so an empty `password=` at the end of one leaves the next whole; an argument that
  // assigns PGPASSWORD, as `env` or a shell's `-c` takes it, hides its value; and a line break in
  // an argument is escaped only after `masked` has read it. What `named` prints of the
  // environment is the last row of this file.
  expect(
    {
      emptyInAnArgument: named({
        argv: ["psql", "host=127.0.0.1 password=", "-c", "select 1"],
        from: import.meta.url,
      }),
      assignedByEnv: named({
        argv: ["env", "PGPASSWORD=sekrit", "psql", "-c", "select 1"],
        from: import.meta.url,
      }),
      assignedInAShell: named({
        argv: ["bash", "-c", "PGPASSWORD=sekrit psql -c 'select 1'"],
        from: import.meta.url,
      }),
      brokenInAnArgument: named({
        argv: ["psql", "host=127.0.0.1\npassword=sekrit", "-c", "select 1"],
        from: import.meta.url,
      }),
    },
    "A child's name printed part of a password, or a mask reached past its own argument and hid " +
      "a part of the command that is no password."
  ).toEqual({
    emptyInAnArgument:
      "e2e/__tests__/bounded-subprocess.test.ts | psql host=127.0.0.1 password= -c select 1 | " +
      "this process's environment",
    assignedByEnv:
      "e2e/__tests__/bounded-subprocess.test.ts | env PGPASSWORD=*** psql -c select 1 | " +
      "this process's environment",
    assignedInAShell:
      "e2e/__tests__/bounded-subprocess.test.ts | bash -c PGPASSWORD=*** psql -c 'select 1' | " +
      "this process's environment",
    brokenInAnArgument:
      "e2e/__tests__/bounded-subprocess.test.ts | psql host=127.0.0.1\\npassword=*** -c select 1 | " +
      "this process's environment",
  });
});

test("a child's name hides the sslpassword libpq reads, as it hides password", () => {
  // `sslpassword` is the libpq connection parameter that holds the password of the client's SSL
  // key, in the keyword form and as a URL query parameter alike, and libpq reads it beside
  // `password`. `packages/envoy/loadtest/guard.go` counts it as a secret beside `password` too.
  // Every password here is made up.
  const forms: Record<string, readonly [text: string, shown: string]> = {
    "the sslpassword keyword": [
      "host=127.0.0.1 sslpassword=sekrit dbname=mine",
      "host=127.0.0.1 sslpassword=*** dbname=mine",
    ],
    "an sslpassword query parameter": [
      "postgres://127.0.0.1:5433/?sslpassword=sekrit&dbname=mine",
      "postgres://127.0.0.1:5433/?sslpassword=***&dbname=mine",
    ],
    "keys that are not sslpassword": [
      "host=127.0.0.1 sslmode=require sslpasswords=x mysslpassword=x dbname=mine",
      "host=127.0.0.1 sslmode=require sslpasswords=x mysslpassword=x dbname=mine",
    ],
  };
  expect(
    Object.fromEntries(Object.entries(forms).map(([form, [text]]) => [form, masked(text)])),
    "A child's name, which the cost line and a failure print on the run's stderr, still holds " +
      "the sslpassword of the form named, or hides a key that is no password."
  ).toEqual(Object.fromEntries(Object.entries(forms).map(([form, [, shown]]) => [form, shown])));
});

test("a child's name prints an environment value only for a variable that tells runs apart", () => {
  // The cost line and a failure print on the run's stderr, which CI keeps in a public log, so
  // `named` prints an environment entry's value only where its variable tells one run of a command
  // from another (`runTellingVariables`), and every other entry by its name alone: a token no mask
  // knows, a connection string that holds a password, and PGPASSWORD alike. A caller whose runs
  // differ only in such a name tells them apart by DISPATCH_E2E_CASE, whose value prints. A name
  // the caller takes away prints as `NAME=`. `named` prints every name the caller gave but HOME,
  // PATH and TMPDIR, which it leaves out because a caller writes them only to give a child a home,
  // a path or a temporary directory, never to tell two runs apart. A value that prints is masked
  // as an argument is, and is quoted as JSON writes it where it is empty or holds whitespace or a
  // `"`, so `NAME=""` is an empty value and never a name taken away. Every value here is made up.
  const from = import.meta.url;
  expect(
    {
      token: named({ argv: ["psql"], env: { SOME_TOKEN: "secret" }, from }),
      runTelling: named({
        argv: ["psql"],
        env: {
          DISPATCH_E2E_PROCESSES: "2",
          DISPATCH_E2E_SERVER_BIN: "/given/envoy-dispatch",
          DISPATCH_E2E_SIGNIN: "oidc",
          TEST_PARALLEL_INDEX: "1",
        },
        from,
      }),
      labelled: named({
        argv: ["psql"],
        env: { DATABASE_URL: "host=127.0.0.1 password=sekrit", DISPATCH_E2E_CASE: "x" },
        from,
      }),
      maskedValue: named({
        argv: ["psql"],
        env: { DISPATCH_E2E_CASE: "password=sekrit" },
        from,
      }),
      spacedAndEmpty: named({
        argv: ["psql"],
        env: { DISPATCH_E2E_PROCESSES: "", DISPATCH_E2E_SIGNIN: " oidc" },
        from,
      }),
      brokenAndQuoted: named({
        argv: ["psql"],
        env: { DISPATCH_E2E_CASE: '"a"\nb' },
        from,
      }),
      libpq: named({
        argv: ["psql"],
        env: {
          DATABASE_URL: "host=127.0.0.1\npassword=sekrit",
          HOME: "/home/given",
          PASSWORD: "sekrit",
          PGHOST: "127.0.0.1",
          PGPASSWORD: "se kr it",
        },
        from,
      }),
      takenAway: named({
        argv: ["psql"],
        env: { DISPATCH_E2E_SIGNIN: undefined, PGPASSWORD: undefined },
        from,
      }),
    },
    "A child's name printed the value of a variable that does not tell runs apart, which may be " +
      "a secret, or hid the value of one that does, or lost a name the caller took away, or " +
      "printed a password in a value it prints, or wrote a value it prints in a way the legend " +
      "of `named` does not read back."
  ).toEqual({
    token: "e2e/__tests__/bounded-subprocess.test.ts | psql | SOME_TOKEN",
    runTelling:
      "e2e/__tests__/bounded-subprocess.test.ts | psql | DISPATCH_E2E_PROCESSES=2 " +
      "DISPATCH_E2E_SERVER_BIN=/given/envoy-dispatch DISPATCH_E2E_SIGNIN=oidc TEST_PARALLEL_INDEX=1",
    labelled: "e2e/__tests__/bounded-subprocess.test.ts | psql | DATABASE_URL DISPATCH_E2E_CASE=x",
    maskedValue: "e2e/__tests__/bounded-subprocess.test.ts | psql | DISPATCH_E2E_CASE=password=***",
    spacedAndEmpty:
      "e2e/__tests__/bounded-subprocess.test.ts | psql | " +
      'DISPATCH_E2E_PROCESSES="" DISPATCH_E2E_SIGNIN=" oidc"',
    brokenAndQuoted:
      'e2e/__tests__/bounded-subprocess.test.ts | psql | DISPATCH_E2E_CASE="\\"a\\"\\nb"',
    libpq:
      "e2e/__tests__/bounded-subprocess.test.ts | psql | DATABASE_URL PASSWORD PGHOST PGPASSWORD",
    takenAway: "e2e/__tests__/bounded-subprocess.test.ts | psql | DISPATCH_E2E_SIGNIN= PGPASSWORD=",
  });
});
