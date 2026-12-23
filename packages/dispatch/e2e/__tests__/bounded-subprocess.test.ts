import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { masked, named, rowLimit, runBounded } from "./bounded-subprocess";

test(
  "a bounded child at its bound reports its last output and the processes it still runs",
  async () => {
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
    expect(failure, "the timeout printed output older than its last lines").not.toContain(
      "line 1\n"
    );
    expect(failure, "the timeout names no process still running").toMatch(
      /still running when its bound passed:\n {2}pid=\d+ ppid=\d+ name=/
    );
  },
  rowLimit("stuckOnPurpose")
);

test("a child's name hides each password libpq reads and keeps the rest", () => {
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
    "the keyword form after psql's -1 grouped with -d": ["-1dpassword=sekrit", "-1dpassword=***"],
    "a longer key that ends in a secret key, after a short option": [
      "-dmypassword=x",
      "-dmypassword=***",
    ],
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
