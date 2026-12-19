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
import { mkdirSync, rmSync } from "node:fs";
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

/** The run's library as `DISPATCH_E2E_CHROMIUM_NETLINK` names it, where a process of the run named
 *  it already, else a new name: a directory of a name no other run takes, under the machine's
 *  temporary directory. */
function runLibrary(): string {
  const named = process.env[LIBRARY_VARIABLE];
  if (named !== undefined && named !== "") return named;
  const path = join(
    tmpdir(),
    `dispatch-e2e-chromium-netlink-${randomUUID()}`,
    "chromium-netlink.so"
  );
  process.env[LIBRARY_VARIABLE] = path;
  return path;
}

/** Where this run's library is built, made by the global setup alone. The first process of the run
 *  to read this module names it (`runLibrary`); Playwright starts each worker with the runner's
 *  environment, so each process of the run names the one library the global setup builds, which
 *  no other run reads or writes. */
export const chromiumNetlinkLibrary = runLibrary();

/** Builds `chromiumNetlinkLibrary` in a directory it makes for this run, readable by this user
 *  alone; a directory already there is refused, never written into. Throws, naming `cc`, where
 *  the machine has no C compiler: a run whose Chromium meets every change of the host's network
 *  fails rows at random, which is worse than not starting. */
export function buildChromiumNetlinkLibrary(): void {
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

/** Removes the run's directory and the library in it. */
export function removeChromiumNetlinkLibrary(): void {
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
