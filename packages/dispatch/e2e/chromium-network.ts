/** The host's network changes, kept out of every Chromium the browser suite launches.
 *
 *  Chromium reads the host's addresses and links from a NETLINK_ROUTE socket and, at each change it
 *  reads, fails every request that waits for a connection with `net::ERR_NETWORK_CHANGED`. A
 *  machine that runs containers changes its network all the time: on an agent's box, a page that
 *  kept ten requests queued on one origin met that error 34 to 64 times in 8 s, with no change of
 *  its own (INFRA-9311). A row's page then fails for a reason that is not the row's: a navigation
 *  fails (`page.goto`), or a chunk does and the page reloads itself (web/index.html) in the middle
 *  of a read of the row's. The suite talks to 127.0.0.1 alone, so no change of the host's network
 *  is anything to it.
 *
 *  e2e/chromium-netlink.c, preloaded into Chromium (`LD_PRELOAD`), refuses Chromium that one
 *  socket, so Chromium reads no change and fails no request for one. `buildChromiumNetlinkLibrary`
 *  builds it with the machine's C compiler into a directory of the run's own, as the run's global
 *  setup starts (e2e/global-setup.ts), and `removeChromiumNetlinkLibrary` removes that directory
 *  as the run ends (e2e/global-teardown.ts). `chromiumLaunch` is the launch options every Chromium
 *  of the suite takes: each Chromium project's (`heldFromHostNetwork`, e2e/playwright.config.ts)
 *  and a spec's own `launchOptions`, which replace the project's. Firefox and WebKit take nothing
 *  of it. */

import { execFileSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { accessSync, constants, mkdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import type {
  LaunchOptions,
  PlaywrightTestOptions,
  PlaywrightWorkerOptions,
  Project,
} from "@playwright/test";

/** A project of e2e/playwright.config.ts, with the options Playwright's own `use` takes. */
type SuiteProject = Project<PlaywrightTestOptions, PlaywrightWorkerOptions>;

const source = fileURLToPath(new URL("./chromium-netlink.c", import.meta.url));

/** The variable that names the run's library to each process of the run. */
const LIBRARY_VARIABLE = "DISPATCH_E2E_CHROMIUM_NETLINK";

/** Set to "1" beside `DISPATCH_E2E_CHROMIUM_NETLINK` where this run made the name, so its build
 *  and removal are this run's; where the caller named a library (e2e/visual-run.sh builds one on
 *  the host for the container it runs Playwright in), it is used as given. */
const OWNED_VARIABLE = "DISPATCH_E2E_CHROMIUM_NETLINK_OWNED";

/** The run's library as `DISPATCH_E2E_CHROMIUM_NETLINK` names it, where a caller or a process of
 *  the run named it already, else a new name, which this run then owns: a directory of a name no
 *  other run takes, under the machine's temporary directory. Playwright starts each worker with
 *  the runner's environment, so every process of the run names the one library. */
function runLibrary(): string {
  const named = process.env[LIBRARY_VARIABLE];
  if (named !== undefined && named !== "") return named;
  const path = join(
    tmpdir(),
    `dispatch-e2e-chromium-netlink-${randomUUID()}`,
    "chromium-netlink.so"
  );
  process.env[LIBRARY_VARIABLE] = path;
  process.env[OWNED_VARIABLE] = "1";
  return path;
}

/** Where this run's library is, built by the global setup alone where this run made the name. */
export const chromiumNetlinkLibrary = runLibrary();

/** Whether this run made the library's name, and so builds and removes it. */
function libraryOwned(): boolean {
  return process.env[OWNED_VARIABLE] === "1";
}

/** Builds `chromiumNetlinkLibrary` where this run made its name, in a directory it makes for the
 *  run, readable by this user alone; a directory already there is refused, never written into.
 *  A library the caller named is not built: it must be a file this process can read. Throws by
 *  name where neither holds - no `cc`, or a named library that is missing or unreadable - since a
 *  loader skips a preload it cannot open with no sound, and a run whose Chromium meets every
 *  change of the host's network fails rows at random, which is worse than not starting. */
export function buildChromiumNetlinkLibrary(): void {
  if (!libraryOwned()) {
    try {
      accessSync(chromiumNetlinkLibrary, constants.R_OK);
    } catch (error) {
      throw new Error(
        `${LIBRARY_VARIABLE} names ${chromiumNetlinkLibrary}, which this process cannot read: the ` +
          "library that keeps the host's network changes out of Chromium (e2e/chromium-network.ts): " +
          (error instanceof Error ? error.message : String(error))
      );
    }
    return;
  }
  try {
    mkdirSync(dirname(chromiumNetlinkLibrary), { mode: 0o700 });
    execFileSync("cc", ["-shared", "-fPIC", "-O2", "-o", chromiumNetlinkLibrary, source], {
      stdio: "pipe",
    });
  } catch (error) {
    throw new Error(
      `The browser suite cannot build ${source} with cc into ${chromiumNetlinkLibrary}, the ` +
        "library that keeps the host's network changes out of Chromium (e2e/chromium-network.ts): " +
        (error instanceof Error ? error.message : String(error))
    );
  }
}

/** Removes the run's directory and the library in it, where this run made them; a library the
 *  caller named is the caller's to remove. */
export function removeChromiumNetlinkLibrary(): void {
  if (!libraryOwned()) return;
  rmSync(dirname(chromiumNetlinkLibrary), { force: true, recursive: true });
}

/** `options` with the library preloaded into the browser, beside any library the environment
 *  preloads already. A spec's own `launchOptions` replace its project's whole, so a spec that sets
 *  them for Chromium sets them through this. */
export function chromiumLaunch(options: LaunchOptions = {}): LaunchOptions {
  const env = options.env ?? process.env;
  const preloads = [chromiumNetlinkLibrary, env.LD_PRELOAD].filter(
    (library): library is string => library !== undefined && library !== ""
  );
  return { ...options, env: { ...env, LD_PRELOAD: preloads.join(":") } };
}

/** `projects`, each that runs Chromium with its launch options through `chromiumLaunch`. A
 *  project's browser is its `browserName`, else its device's `defaultBrowserType`, else Chromium,
 *  as Playwright reads it. */
export function heldFromHostNetwork(projects: readonly SuiteProject[]): SuiteProject[] {
  return projects.map((project) => {
    const use = project.use ?? {};
    const browser = use.browserName ?? use.defaultBrowserType ?? "chromium";
    if (browser !== "chromium") return project;
    return { ...project, use: { ...use, launchOptions: chromiumLaunch(use.launchOptions) } };
  });
}
