/** Whether a run starts the real secrets broker and its dev OIDC issuer, read as
 *  `e2e/harness-real-broker.ts` reads it: in the runner, from the files and projects its
 *  `playwright test` command line selects, and in every other process from the answer the runner
 *  left in the environment.
 *
 *  The pair costs a build of cipherd and a database of its own, and only
 *  `e2e/broker-approval.e2e.ts` reaches it. A reading that starts it for a run of an unrelated
 *  spec builds cipherd for nothing, and one that leaves it out of a run of that spec fails each of
 *  its rows. The rows below hold both directions in the listener table a process builds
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

import { realBrokerVariable } from "../harness-real-broker";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { playwrightArgv } from "./playwright-listing";

const module = (name: string) => fileURLToPath(new URL(`../${name}`, import.meta.url));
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
  // one layout shard.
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
      playwrightArgv("--project=chromium-layout", "--workers=4", "--shard=1/2"),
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
