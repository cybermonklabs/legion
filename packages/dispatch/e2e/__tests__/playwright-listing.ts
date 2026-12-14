/** Job: The one `playwright test --list` subprocess the bun tests of this directory read a listing
 *  from, the one runner argv the tests of a command-line reader write their rows as, and the
 *  helper that keeps a listing started ahead of its test from being reported as an unhandled
 *  rejection.
 *
 * It lives here rather than in `e2e/configurations.ts` because that module's header promises it
 * imports no Playwright and spawns nothing, and the contract this file holds is one subprocess's
 * own: the argv, the working directory, the environment floor and what a non-zero exit says. How
 * the pipes are read, the bound and the cost line are `runBounded`'s, in
 * `e2e/__tests__/bounded-subprocess.ts`. Two copies of the argv drift apart the next time the
 * config refuses a run.
 *
 * `bun test` collects only `*.test.ts` and its kin, so a plain `.ts` module under `__tests__/`
 * runs nowhere — the same thing `e2e/__tests__/fixtures/` relies on for the configs and specs it
 * holds.
 */

import { fileURLToPath } from "node:url";

import type { Listing } from "../configurations";
import { type BoundName, runBounded } from "./bounded-subprocess";
import { type CacheLog, cachedListing } from "./listing-cache";

/** The default working directory, which relative config paths are read against. */
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** `cwd` lists a config of another tree; the cache digests this tree's inputs, so such a caller
 *  also passes `cache: false`. */
export type ListingOptions = { name?: string; log?: CacheLog; cache?: false; cwd?: string };

/** What `playwright test --list` reports for the config at `configPath`, relative to `cwd`
 *  (packages/dispatch by default), run under `environment` and nothing else of the shell's,
 *  with `extra` before the `--list`. The run starts no server and no browser. What one listing
 *  cost is in the line this run prints on its own stderr.
 *
 *  `from` is the caller's `import.meta.url`, which is the file that cost line names. It is
 *  needed because four callers start the same default listing with the same config path and the
 *  same empty environment, and nothing else in the command tells those four apart.
 *
 *  `extra` is where a caller names the projects or the grep whose selection it is reading -
 *  `e2e/__tests__/pull-request-lane.test.ts` lists the lane the shard job runs. It goes before
 *  `--list` because Playwright reads the `--list` of `--grep --list` as that option's value.
 *
 *  `reporters` are loaded beside the JSON one, which stays first so stdout is still the listing:
 *  `e2e/__tests__/shard-split.test.ts` names `./e2e/shard-reporter.ts`, which decides what a
 *  `--shard` listing holds and is in the config's own list only, which a `--reporter` replaces. */
export async function listing(
  from: string,
  configPath: string,
  environment: Record<string, string | undefined>,
  extra: readonly string[] = [],
  reporters: readonly string[] = [],
  bound: BoundName = "listing",
  options: ListingOptions = {}
): Promise<Listing> {
  const cwd = options.cwd ?? dispatchPackage;
  // The cache keys the same environment the child receives. A listing runs no globalSetup,
  // so it starts no stack and reads no port.
  const env = { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "", ...environment };
  const argv = [
    "bunx",
    "playwright",
    "test",
    "--config",
    configPath,
    ...extra,
    "--list",
    `--reporter=${["json", ...reporters].join(",")}`,
  ];
  const run = async () => {
    const { code, named, stderr, stdout } = await runBounded({
      argv,
      bound,
      cwd,
      env,
      from,
    });
    if (code !== 0) {
      throw new Error(`listing ${named} exited ${code}:\n${stderr}\n${stdout}`);
    }
    return JSON.parse(stdout) as Listing;
  };
  // A reporter with an output path created by the caller must run even on a cache hit.
  if (options.cache === false) return run();
  return cachedListing({
    from,
    configPath,
    cwd,
    env,
    extra,
    reporters,
    bound,
    run,
    name: options.name,
    log: options.log,
  });
}

/** `bunx playwright test --config e2e/playwright.config.ts <rest>` as the runner, the process
 *  that evaluates the configuration, reads it: the whole `process.argv`, with the executable, the
 *  script, the `test` command word and the rest. */
export function playwrightArgv(...rest: readonly string[]): readonly string[] {
  return [
    "/usr/local/bin/bun",
    "node_modules/.bun/playwright@1.64.1/node_modules/playwright/cli.js",
    "test",
    "--config",
    "e2e/playwright.config.ts",
    ...rest,
  ];
}

/** Keeps a rejection of `promise` from being reported as unhandled before the test that awaits
 *  it runs: the handler is attached the moment the promise is made, and the promise itself, which
 *  still rejects for whoever awaits it, is what this answers. */
export function retained<T>(promise: Promise<T>): Promise<T> {
  promise.catch(() => {});
  return promise;
}
