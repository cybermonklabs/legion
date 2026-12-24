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

type SuiteProject = Project<PlaywrightTestOptions, PlaywrightWorkerOptions>;

const LIBRARY_VARIABLE = "DISPATCH_E2E_CHROMIUM_NETLINK";

const OWNED_VARIABLE = "DISPATCH_E2E_CHROMIUM_NETLINK_OWNED";

function runLibrary(): string {
  const named = process.env[LIBRARY_VARIABLE];
  if (named !== undefined && named !== "") return named;
  const { TEST_SRCDIR, TEST_WORKSPACE } = process.env;
  if (TEST_SRCDIR && TEST_WORKSPACE) {
    return join(TEST_SRCDIR, TEST_WORKSPACE, "packages/dispatch/e2e/chromium-netlink.so");
  }
  const path = join(
    tmpdir(),
    `dispatch-e2e-chromium-netlink-${randomUUID()}`,
    "chromium-netlink.so"
  );
  process.env[LIBRARY_VARIABLE] = path;
  process.env[OWNED_VARIABLE] = "1";
  return path;
}

const chromiumNetlinkLibrary = runLibrary();

function libraryOwned(): boolean {
  return process.env[OWNED_VARIABLE] === "1";
}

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
  const source = join(dirname(fileURLToPath(import.meta.url)), "chromium-netlink.c");
  try {
    mkdirSync(dirname(chromiumNetlinkLibrary), { mode: 0o700 });
    execFileSync(
      process.env.CC || "cc",
      ["-shared", "-fPIC", "-O2", "-o", chromiumNetlinkLibrary, source],
      { stdio: "pipe" }
    );
  } catch (error) {
    throw new Error(
      `The browser suite cannot build ${source} with cc into ${chromiumNetlinkLibrary}, the ` +
        "library that keeps the host's network changes out of Chromium (e2e/chromium-network.ts): " +
        (error instanceof Error ? error.message : String(error))
    );
  }
}

export function removeChromiumNetlinkLibrary(): void {
  if (!libraryOwned()) return;
  rmSync(dirname(chromiumNetlinkLibrary), { force: true, recursive: true });
}

export function chromiumLaunch(options: LaunchOptions = {}): LaunchOptions {
  const env = options.env ?? process.env;
  const preloads = [chromiumNetlinkLibrary, env.LD_PRELOAD].filter(
    (library): library is string => library !== undefined && library !== ""
  );
  return { ...options, env: { ...env, LD_PRELOAD: preloads.join(":") } };
}

export function heldFromHostNetwork(projects: readonly SuiteProject[]): SuiteProject[] {
  return projects.map((project) => {
    const use = project.use ?? {};
    const browser = use.browserName ?? use.defaultBrowserType ?? "chromium";
    if (browser !== "chromium") return project;
    return { ...project, use: { ...use, launchOptions: chromiumLaunch(use.launchOptions) } };
  });
}
