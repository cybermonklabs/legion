/** Whether a run starts the real secrets broker and its dev OIDC issuer, read as
 *  `e2e/harness-real-broker.ts` reads it: in the runner, from the files and projects its
 *  `playwright test` command line selects, and in every other process from the answer the runner
 *  left in the environment.
 *
 *  The pair costs a build of cipherd and a database of its own, and only
 *  `e2e/broker-approval.e2e.ts` reaches it. A reading that starts it for a run of an unrelated
 *  spec builds cipherd for nothing, and one that leaves it out of a run of that spec fails each of
 *  its rows. The rows below hold both directions: the files a command line keeps
 *  (`filesOnCommandLine`, `e2e/configurations.ts`), and the listener table a process builds
 *  (`e2e/harness-listeners.ts`), which is what `e2e/harness-start.ts` starts.
 *
 *  Every command line is written as the whole `process.argv` its process reads, through
 *  `playwrightArgv` (`playwright-listing.ts`) for a runner's, as in `clock-selection.test.ts`. The
 *  table is built as its module evaluates, so each reading of it is a process of its own, which
 *  sets its own `process.argv` before it imports the table. A row starts its readings at once,
 *  and the row of a worker and a listener starts theirs once the runners whose answers they read
 *  have ended.
 */
import { describe, expect, test } from "bun:test";
import { tmpdir } from "node:os";
import { fileURLToPath } from "node:url";

import { filesOnCommandLine } from "../configurations";
import { realBrokerVariable } from "../harness-real-broker";
import { optionValueClasses } from "../playwright-argv";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { playwrightArgv } from "./playwright-listing";

const module = (name: string) => fileURLToPath(new URL(`../${name}`, import.meta.url));
const brokerSpec = module("broker-approval.e2e.ts");
const listenersModule = module("harness-listeners.ts");

/** A Playwright worker, which the runner forks from its entry with no argument of its own
 *  (playwright/lib/runner/index.js:1918 and :5677 at playwright 1.64.1). */
const workerArgv = [
  "/usr/local/bin/node",
  "node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/worker/workerProcessEntry.js",
];
/** A listener the harness starts (`e2e/harness-listeners.ts`). */
const listenerArgv = ["bun", module("fake-envoy.ts")];
/** A harness a person starts outside Playwright. */
const harnessUpArgv = ["bun", module("harness-up.ts")];

const unrelatedSpec = "e2e/rich-list-tab.e2e.ts";
const thePair = ["dev-oidc-issuer", "real-broker"];

/** Whether the line `argv` keeps the broker spec, or undefined for an argv that is no
 *  `playwright test` command line. */
const keepsTheSpec = (argv: readonly string[]) => filesOnCommandLine(argv)?.keeps(brokerSpec);

describe("the files a `playwright test` command line keeps", () => {
  test("an argv whose word after the script is not `test` is no such command line", () => {
    expect(filesOnCommandLine(workerArgv)).toBeUndefined();
    expect(filesOnCommandLine(listenerArgv)).toBeUndefined();
    expect(filesOnCommandLine(harnessUpArgv)).toBeUndefined();
    // A `test` word at any other place is another program's own, and selects no run's files.
    const otherTestWord = ["bun", "test", "e2e/__tests__/real-broker-selection.test.ts"];
    expect(filesOnCommandLine(otherTestWord)).toBeUndefined();
  });

  const kept: readonly { title: string; argv: readonly string[] }[] = [
    { title: "a line that names no file, which runs every file", argv: playwrightArgv() },
    {
      title: "a line that names projects and no file, as the shard lanes do",
      argv: playwrightArgv("--project=chromium", "--project=iphone"),
    },
    { title: "the spec's path", argv: playwrightArgv("e2e/broker-approval.e2e.ts") },
    {
      title: "the spec's path beside an unrelated spec's",
      argv: playwrightArgv(unrelatedSpec, "e2e/broker-approval.e2e.ts"),
    },
    {
      title: "part of the spec's name, which Playwright matches against the whole path",
      argv: playwrightArgv("approval"),
    },
    { title: "a directory that holds the spec", argv: playwrightArgv("e2e/") },
    {
      title: "one row of the spec, named by its file and line",
      argv: playwrightArgv("e2e/broker-approval.e2e.ts:118"),
    },
    {
      title: "one row of the spec, named by its file, line and column",
      argv: playwrightArgv("e2e/broker-approval.e2e.ts:118:5"),
    },
    {
      title: "a `/source/flags` filter whose `i` flag matches the path in another case",
      argv: playwrightArgv("/BROKER-APPROVAL/i"),
    },
    {
      title: "a plain filter in another case, which Playwright reads under `gi`",
      argv: playwrightArgv("BROKER-APPROVAL"),
    },
    {
      title: "an unrelated spec behind the `--` separator, which drops it, so every file runs",
      argv: playwrightArgv("--", unrelatedSpec),
    },
    {
      title: "an unrelated spec after a `--` that `--grep` took, which drops it all the same",
      argv: playwrightArgv("--grep", "--", unrelatedSpec),
    },
    {
      title: "an unrelated path behind `--shuffle`, which takes it as its seed",
      argv: playwrightArgv("--shuffle", unrelatedSpec),
    },
    {
      title: "a row's title as the value of a `-g` that ends a cluster of short options",
      argv: playwrightArgv("-xg", "a live broker session"),
    },
    {
      title: "the same title with `-x` and `-g` written apart",
      argv: playwrightArgv("-x", "-g", "a live broker session"),
    },
    {
      title: "an unrelated spec as the directory of the `--output` that `-x-output` ends in",
      argv: playwrightArgv("-x-output", unrelatedSpec),
    },
    {
      // After the `--` that `-x-` ends in every token is a filter, and the line holds no `--`
      // token for Playwright's drop to count from.
      title: "the spec's name after the `--` that `-x-` ends in, where `--grep` is a filter too",
      argv: playwrightArgv("-x-", "--grep", "broker-approval", unrelatedSpec),
    },
    {
      // Playwright's own `new RegExp` throws on `[` when it reads the files, and that run ends.
      title: "a filter that is no regular expression, beside an unrelated spec",
      argv: playwrightArgv(unrelatedSpec, "["),
    },
    {
      // The three tokens after the `--` that `--grep` took drop three filters from the end of
      // two: `args.slice(0, 2 - 3)`, which keeps the first.
      title: "the spec first of two filters that a drop with a negative end cuts to one",
      argv: playwrightArgv(
        "e2e/broker-approval.e2e.ts",
        unrelatedSpec,
        "--grep",
        "--",
        "--headed",
        "--workers",
        "1"
      ),
    },
  ];

  const dropped: readonly { title: string; argv: readonly string[] }[] = [
    { title: "one unrelated spec", argv: playwrightArgv(unrelatedSpec) },
    { title: "that spec's bare name", argv: playwrightArgv("rich-list-tab") },
    { title: "one row of that spec", argv: playwrightArgv(`${unrelatedSpec}:12`) },
    {
      title: "a `/source/` filter with no `i` flag, which matches in its own case alone",
      argv: playwrightArgv("/BROKER-APPROVAL/"),
    },
    {
      title: "the spec's name as `--grep`'s value, a title pattern and no filter",
      argv: playwrightArgv("--grep", "broker-approval", unrelatedSpec),
    },
    {
      title: "the spec's name as the value of a `-g` that ends a cluster of short options",
      argv: playwrightArgv("-xg", "broker-approval", unrelatedSpec),
    },
    {
      title: "the spec's name as `-g`'s value with `-x` and `-g` written apart",
      argv: playwrightArgv("-x", "-g", "broker-approval", unrelatedSpec),
    },
    {
      title: "the spec's name as `-g`'s value inside its own token",
      argv: playwrightArgv("-gbroker-approval", unrelatedSpec),
    },
    {
      title: "the spec's path as the directory of the `--output` that `-x-output` ends in",
      argv: playwrightArgv("-x-output", "e2e/broker-approval.e2e.ts", unrelatedSpec),
    },
    {
      title: "an unrelated spec after the `--` that `-x-` ends in, which drops no filter",
      argv: playwrightArgv("-x-", unrelatedSpec),
    },
    {
      // `-3` is a filter, so the one token after the `--` that `--grep` took drops it alone:
      // `args.slice(0, 2 - 1)` keeps the unrelated spec. A reader that skipped it as a flag would
      // leave one filter for the drop to cut, and keep every file.
      title: "an unrelated spec beside a negative number that the drop after a taken `--` cuts",
      argv: playwrightArgv(unrelatedSpec, "--grep", "--", "-3"),
    },
    {
      title: "the spec's path as `--output`'s value",
      argv: playwrightArgv("--output", "e2e/broker-approval.e2e.ts", unrelatedSpec),
    },
    {
      title: "the spec's path behind `--shuffle`, which takes it as its seed",
      argv: playwrightArgv("--shuffle", "e2e/broker-approval.e2e.ts", unrelatedSpec),
    },
    {
      title: "the spec's path behind the `--` separator, which drops it",
      argv: playwrightArgv(unrelatedSpec, "--", "e2e/broker-approval.e2e.ts"),
    },
    {
      title: "the spec second of two filters that a drop with a negative end cuts to one",
      argv: playwrightArgv(
        unrelatedSpec,
        "e2e/broker-approval.e2e.ts",
        "--grep",
        "--",
        "--headed",
        "--workers",
        "1"
      ),
    },
  ];

  for (const row of kept) {
    test(`keeps the spec: ${row.title}`, () => {
      expect(keepsTheSpec(row.argv)).toBe(true);
    });
  }

  for (const row of dropped) {
    test(`drops the spec: ${row.title}`, () => {
      expect(keepsTheSpec(row.argv)).toBe(false);
    });
  }

  test("a user-interface session in each spelling, and a `--ui` that is none", () => {
    const userInterface = (argv: readonly string[]) => filesOnCommandLine(argv)?.userInterface;
    expect(userInterface(playwrightArgv("--ui", unrelatedSpec))).toBe(true);
    expect(userInterface(playwrightArgv("--ui-port", "0", unrelatedSpec))).toBe(true);
    expect(userInterface(playwrightArgv("--ui-host=127.0.0.1", unrelatedSpec))).toBe(true);
    // `--grep` takes the `--ui` as its value, and the `--ui` behind the `--` is a dropped filter.
    expect(userInterface(playwrightArgv("--grep", "--ui", unrelatedSpec))).toBe(false);
    expect(userInterface(playwrightArgv(unrelatedSpec, "--", "--ui"))).toBe(false);
    // `-x-ui` is `-x --ui`, and a `--ui` after the `--` that `-x-` ends in is a filter.
    expect(userInterface(playwrightArgv("-x-ui", unrelatedSpec))).toBe(true);
    expect(userInterface(playwrightArgv("-x-", "--ui", unrelatedSpec))).toBe(false);
  });

  test("a negative number is a filter that Playwright tests against each file's path", () => {
    // No short option of Playwright's is a digit, so commander reads `-3` as a positional
    // (playwright-core/lib/utilsBundle.js:55139 at playwright 1.64.1). The paths are fixed here,
    // since the checkout's own path may hold a `-3`.
    const files = filesOnCommandLine(playwrightArgv("-3"));
    expect(files?.keeps("/checkout/e2e/broker-approval.e2e.ts")).toBe(false);
    expect(files?.keeps("/checkout/e2e/row-3.e2e.ts")).toBe(true);
  });

  // The option table is the one `e2e/playwright-argv.ts` holds, whose own test re-reads it from
  // `bunx playwright test --help`, so the rows here follow it when Playwright changes.
  test("an option's value of every class is no filter, and the token after a flag is one", () => {
    const rows = [
      ...Object.values(optionValueClasses).flatMap((spellings) =>
        [...spellings].map((spelling) => ({ spelling, takes: true }))
      ),
      { spelling: "--headed", takes: false },
    ];
    // A table that read as empty would assert nothing below.
    expect(rows.length).toBeGreaterThan(30);
    const answers = rows.map(({ spelling }) => {
      const every = keepsTheSpec(playwrightArgv(spelling, unrelatedSpec));
      return `${spelling} <unrelated spec> keeps every file: ${every}`;
    });
    expect(answers).toEqual(
      rows.map(({ spelling, takes }) => `${spelling} <unrelated spec> keeps every file: ${takes}`)
    );
  });
});

/** The listener table a process builds whose argv is `argv` and whose environment is `env`, read
 *  in a process of its own, with the answer it leaves in its environment for what it starts. */
function tableIn(argv: readonly string[], env: Record<string, string>) {
  // The module is imported after the line that sets `process.argv`, since it reads the command
  // line as it evaluates; a static import would evaluate it first.
  const script =
    `process.argv = ${JSON.stringify(argv)};` +
    `const { harnessListeners } = await import(${JSON.stringify(listenersModule)});` +
    "const ids = harnessListeners.map((listener) => listener.id);" +
    `const handed = process.env[${JSON.stringify(realBrokerVariable)}] ?? null;` +
    "console.log(JSON.stringify({ ids, handed }));";
  return runBounded({
    argv: [process.execPath, "-e", script],
    bound: "short",
    // TMPDIR: the child writes under its temporary directory, which on a machine whose TMPDIR
    // names the only writable volume is not /tmp.
    env: { PATH: process.env.PATH ?? "", TMPDIR: tmpdir(), ...env },
    from: import.meta.url,
  });
}

/** Which halves of the pair that table starts, and the answer the process leaves behind. */
async function pairIn(argv: readonly string[], env: Record<string, string> = {}) {
  const { code, named, stderr, stdout } = await tableIn(argv, env);
  expect(code, `${named} exited ${code}:\n${stderr}`).toBe(0);
  const { handed, ids } = JSON.parse(stdout) as { handed: string | null; ids: string[] };
  return { handed, started: thePair.filter((id) => ids.includes(id)) };
}

const startsNeither = { handed: "0", started: [] };
const startsBoth = { handed: "1", started: thePair };

describe("which processes start the pair", () => {
  test(
    "a run of one unrelated spec starts neither half, and hands its workers 0",
    async () => {
      expect(await pairIn(playwrightArgv(unrelatedSpec))).toEqual(startsNeither);
    },
    rowLimit("short")
  );

  test(
    "a declared spec group selects the broker from its own file list",
    async () => {
      expect(
        await pairIn(playwrightArgv(unrelatedSpec), { DISPATCH_E2E_GROUP_BROKER: "0" })
      ).toEqual(startsNeither);
      expect(
        await pairIn(playwrightArgv("e2e/broker-approval.e2e.ts"), {
          DISPATCH_E2E_GROUP_BROKER: "1",
        })
      ).toEqual(startsBoth);
      // These controls prove the declared group result, not a reread of a spec file, is used.
      expect(
        await pairIn(playwrightArgv(unrelatedSpec), { DISPATCH_E2E_GROUP_BROKER: "1" })
      ).toEqual(startsBoth);
      expect(
        await pairIn(playwrightArgv("e2e/broker-approval.e2e.ts"), {
          DISPATCH_E2E_GROUP_BROKER: "0",
        })
      ).toEqual(startsNeither);
      const invalid = await tableIn(playwrightArgv(unrelatedSpec), {
        DISPATCH_E2E_GROUP_BROKER: "invalid",
      });
      expect(invalid.code).not.toBe(0);
      expect(invalid.stderr).toContain("DISPATCH_E2E_GROUP_BROKER must be");
    },
    rowLimit("short")
  );

  test(
    "a negative-number filter leaves only the unrelated spec after the post-dash drop",
    async () => {
      expect(await pairIn(playwrightArgv(unrelatedSpec, "--grep", "--", "-3"))).toEqual(
        startsNeither
      );
    },
    rowLimit("short")
  );

  /** A row that reads each of `lines` as a reading of its own, all at once, and expects
   *  `expected` of every one, so the row's limit is read from the list. */
  function rowOverLines(
    title: string,
    lines: readonly (readonly string[])[],
    expected: typeof startsNeither | typeof startsBoth
  ) {
    test(
      title,
      async () => {
        const pairs = await Promise.all(lines.map((argv) => pairIn(argv)));
        for (const pair of pairs) expect(pair).toEqual(expected);
      },
      rowLimit({ atOnce: lines.map(() => "short" as const) })
    );
  }

  rowOverLines(
    "a run that names the broker spec, alone or beside another, starts both and hands 1",
    [
      playwrightArgv("e2e/broker-approval.e2e.ts"),
      playwrightArgv(unrelatedSpec, "broker-approval"),
    ],
    startsBoth
  );

  rowOverLines(
    "a run that names no file starts both: the default selection, and a lane of `chromium`",
    [playwrightArgv(), playwrightArgv("--project=chromium")],
    startsBoth
  );

  // `bun run e2e:clock`, the view-switch timing project, `bun run e2e:bus`, `bun run e2e:stub` and
  // the layout target's run.
  rowOverLines(
    "a run of the wall-clock, view-switch timing, bus, stub or layout projects alone starts neither",
    [
      playwrightArgv(
        "--project=chromium-alone",
        "--project=firefox-alone",
        "--project=webkit-alone",
        "--workers=1"
      ),
      playwrightArgv("--project=chromium-view-ack-timing"),
      playwrightArgv("--project=chromium-bus"),
      playwrightArgv("--project=stub", "--project=stub-phone", "--project=stub-layout"),
      playwrightArgv("--project=chromium-layout", "--workers=4"),
    ],
    startsNeither
  );

  rowOverLines(
    "another project beside them, a `*` project and a user-interface session each start both",
    [
      playwrightArgv("--project=chromium-alone", "--project=chromium"),
      playwrightArgv("--project=*"),
      playwrightArgv("--project=chromium-alone", "--ui"),
    ],
    startsBoth
  );

  // Each cluster ends in a token of its own (`optionThatEnds`, `e2e/playwright-argv.ts`):
  // `--output` takes the unrelated spec as its directory, `--ui` is a user-interface session, and
  // after the `--` of `-x-` every token is a filter, the `--grep` and the `--project=stub` too.
  rowOverLines(
    "lines whose cluster ends in `--output`, `--ui` or `--` start both where they reach the spec",
    [
      playwrightArgv("-x-output", unrelatedSpec),
      playwrightArgv("-x-ui", unrelatedSpec),
      playwrightArgv("-x-", "--grep", "broker-approval", unrelatedSpec),
      playwrightArgv("-x-", "e2e/broker-approval.e2e.ts", "--project=stub"),
    ],
    startsBoth
  );

  // Each environment is one reading of its own, all at once, so the row's limit is read from the
  // list.
  const environmentsWithoutThePair: Record<string, string>[] = [
    { DISPATCH_E2E_AGENT_SECRETS_URL: "" },
    { DISPATCH_E2E_AGENT_SECRETS_URL: "http://127.0.0.1:9/" },
    { PLAYWRIGHT_BASE_URL: "https://dispatch.example" },
    { DISPATCH_E2E_PROCESSES: "2" },
  ];
  test(
    "the broker switch, a deployed run and two-process mode start neither, whatever is named",
    async () => {
      const pairs = await Promise.all(
        environmentsWithoutThePair.map((env) =>
          pairIn(playwrightArgv("e2e/broker-approval.e2e.ts"), env)
        )
      );
      for (const pair of pairs) expect(pair).toEqual(startsNeither);
    },
    rowLimit({ atOnce: environmentsWithoutThePair.map(() => "short" as const) })
  );

  // The two runners at once, and then each follower under each runner's answer, all at once: the
  // followers read what the runners handed, so the row waits for two groups, and its limit is
  // read from the two lists.
  const runners = [playwrightArgv(unrelatedSpec), playwrightArgv("e2e/broker-approval.e2e.ts")];
  const followers = [workerArgv, listenerArgv];
  test(
    "a worker and a listener follow the runner's answer, having no command line of their own",
    async () => {
      const [narrow, wide] = await Promise.all(runners.map((argv) => pairIn(argv)));
      expect([narrow.handed, wide.handed]).toEqual(["0", "1"]);
      const [underNarrow, underWide] = await Promise.all([
        Promise.all(
          followers.map((argv) => pairIn(argv, { [realBrokerVariable]: narrow.handed ?? "" }))
        ),
        Promise.all(
          followers.map((argv) => pairIn(argv, { [realBrokerVariable]: wide.handed ?? "" }))
        ),
      ]);
      for (const pair of underNarrow) expect(pair).toEqual(startsNeither);
      for (const pair of underWide) expect(pair).toEqual(startsBoth);
    },
    rowLimit(
      { atOnce: runners.map(() => "short" as const) },
      { atOnce: followers.flatMap(() => runners.map(() => "short" as const)) }
    )
  );

  test(
    "a harness started outside Playwright, with no answer handed to it, starts both",
    async () => {
      // `e2e/harness-up.ts` and `bun run dispatch:local` start every row the table offers.
      expect(await pairIn(harnessUpArgv)).toEqual({ handed: null, started: thePair });
    },
    rowLimit("short")
  );

  // A runner over each inherited answer, both at once, so the row's limit is read from the list.
  const overInherited = [
    { argv: playwrightArgv("e2e/broker-approval.e2e.ts"), inherited: "0" },
    { argv: playwrightArgv(unrelatedSpec), inherited: "1" },
  ];
  test(
    "a runner decides again over an answer it inherited from another run",
    async () => {
      const [overZero, overOne] = await Promise.all(
        overInherited.map(({ argv, inherited }) =>
          pairIn(argv, { [realBrokerVariable]: inherited })
        )
      );
      expect(overZero).toEqual(startsBoth);
      expect(overOne).toEqual(startsNeither);
    },
    rowLimit({ atOnce: overInherited.map(() => "short" as const) })
  );

  test(
    "a process handed any other answer refuses it, naming the values it takes",
    async () => {
      const { code, stderr } = await tableIn(workerArgv, { [realBrokerVariable]: "yes" });
      expect(code).not.toBe(0);
      expect(stderr).toContain(`${realBrokerVariable} must be "1", "0" or unset, not "yes"`);
    },
    rowLimit("short")
  );
});
