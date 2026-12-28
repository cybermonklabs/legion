import { existsSync } from "node:fs";
import { chromium, type FullConfig, type FullProject, firefox, webkit } from "@playwright/test";

import { resetFakeEnvoy, setLiveSessions } from "./agents";
import { devSignInPath, listAgents, sessionCookieFrom } from "./api";
import { buildChromiumNetlinkLibrary } from "./chromium-network";
import { openCliTranspilerCache } from "./cli-transpiler-cache";
import { busRunOf, stubProjectNames } from "./configurations";
import {
  previousPgDigestVariable,
  previousPgKeyVariable,
  previousPgTemplateVariable,
  receivePrivateStack,
  supervisedStackVariable,
} from "./cross-build-channel";
import { githubEventsRun } from "./harness-github-events";
import type { Stack } from "./harness-pool";
import {
  baseUrlOf,
  harnessPorts,
  harnessVariables,
  refuseStackConflicts,
  stacksVariable,
} from "./harness-ports";
import {
  type DispatchProcess,
  dispatchProcesses,
  harnessProcessCount,
  pinnedTo,
} from "./harness-processes";
import { harnessSignIn } from "./harness-signin";
import { runsSetupApart } from "./playwright-argv";
import { controlPortVariable } from "./process-control";
import { stubSelection } from "./stub/selection";

const named = "e2e/global-setup.ts";

const playwrightEngines = ["chromium", "firefox", "webkit"] as const;
type PlaywrightEngine = (typeof playwrightEngines)[number];

const namedProjectEngines: Readonly<Record<string, PlaywrightEngine>> = {
  iphone: "chromium",
  stub: "chromium",
  "stub-phone": "chromium",
};

function neededEngines(projects: readonly FullProject[]): readonly PlaywrightEngine[] {
  const mode: readonly PlaywrightEngine[] =
    harnessProcessCount === 2 ? ["chromium"] : playwrightEngines;
  const engines = new Set<PlaywrightEngine>();
  for (const project of projects) {
    const name = project.name.toLowerCase();
    const engine = namedProjectEngines[name] ?? mode.find((candidate) => name.includes(candidate));
    if (engine === undefined) return mode;
    engines.add(engine);
  }
  return engines.size === 0 ? mode : [...engines];
}

async function refuseMissingBrowsers(
  projects: readonly FullProject[],
  startingPrivateStack: boolean
): Promise<void> {
  const launchers: Readonly<Record<PlaywrightEngine, { executablePath(): string }>> = {
    chromium,
    firefox,
    webkit,
  };
  const missing = neededEngines(projects)
    .map((engine) => ({ engine, path: launchers[engine].executablePath() }))
    .filter((browser) => !existsSync(browser.path));
  if (missing.length === 0) return;
  const listed = missing.map(({ engine, path }) => `${engine} (no ${path})`).join(", ");
  throw new Error(
    `Playwright has not downloaded ${listed}. Run \`bun run e2e:install\` in packages/dispatch, ` +
      "a download of about 550 MB, then run this again." +
      (startingPrivateStack ? "" : " No harness and no Postgres were started.")
  );
}

function environmentOf(stack: Stack): NodeJS.ProcessEnv {
  return { ...process.env, TEST_PARALLEL_INDEX: String(stack.index) };
}

async function checkStack(stack: Stack, count: number): Promise<void> {
  const env = environmentOf(stack);
  const ports = harnessPorts(env);
  const url = baseUrlOf(env);
  const which = count === 1 ? "" : ` (stack ${stack.index})`;
  const sentinel = {
    session_id: `e2e-preflight-${process.pid}-${stack.index}`,
    title: "e2e preflight",
  };
  const fake = `the fake Envoy this run started on 127.0.0.1:${ports.fakeEnvoy.port} (${ports.fakeEnvoy.variable}${which})`;
  const targets: readonly (DispatchProcess | undefined)[] =
    harnessProcessCount === 2 ? dispatchProcesses : [undefined];
  await setLiveSessions([sentinel], ports.fakeEnvoy.port);
  try {
    for (const target of targets) {
      const pinned = target === undefined ? "" : ` pinned to Dispatch ${target.toUpperCase()}`;
      const refusal = `The Dispatch e2e harness cannot start: ${url}${which}${pinned}`;
      const agents = await listAgents({ as: "agent", baseUrl: url, process: target }).catch(
        (error: unknown) => {
          throw new Error(
            `${refusal} did not list its agents, so this run cannot tell whether it reads ${fake}: ` +
              (error instanceof Error ? error.message : String(error))
          );
        }
      );
      if (!agents.some((agent) => agent.session_id === sentinel.session_id)) {
        throw new Error(
          `${refusal} does not list the session this run put in ${fake}, so it reads another ` +
            "Envoy listener. Give the server and this run one FAKE_ENVOY_PORT; the acceptance " +
            "Compose file derives the server's ENVOY_URL from the one its `up` is given " +
            "(packages/dispatch/README.md)."
        );
      }
    }
  } finally {
    await resetFakeEnvoy(ports.fakeEnvoy.port);
  }
}

async function requireOneCookieKey(url: string): Promise<void> {
  const refusal = "The Dispatch e2e harness cannot start: Dispatch B";
  const signIn = await fetch(new URL(devSignInPath("alice"), url), {
    headers: pinnedTo("a"),
    redirect: "manual",
  });
  const cookie = sessionCookieFrom(signIn);
  if (signIn.status !== 302 || cookie === undefined) {
    throw new Error(
      `The Dispatch e2e harness cannot start: dev sign-in on Dispatch A answered ` +
        `${signIn.status} ${await signIn.text()}`
    );
  }
  const whoami = await fetch(new URL("/auth/whoami", url), {
    headers: { ...pinnedTo("b"), Cookie: cookie },
  });
  if (whoami.status !== 200) {
    throw new Error(
      `${refusal} answered ${whoami.status} ${await whoami.text()} to a session Dispatch A ` +
        "minted, so a person signed in on one process is signed out on the other. Both must sign " +
        "cookies with the key derived from the one DISPATCH_DEV_SIGNIN_SHARED_KEY run-server.sh " +
        "hands them from the harness's DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY (e2e/harness-listeners.ts)."
    );
  }
}

export const prepareLayoutAfterSharding =
  process.env.DISPATCH_E2E_LAYOUT_SHARD === "1" && !process.argv.includes("--list");

async function startBrowserStacks(config: FullConfig) {
  const count = config.workers;
  const bus = busRunOf(config.filteredProjects.map((project) => project.name));
  if (count > 1) refuseStackConflicts(count);
  const supervised = Boolean(process.env[supervisedStackVariable]);
  const previousDatabase = process.env[previousPgTemplateVariable];
  const previousKey = process.env[previousPgKeyVariable];
  const previousDigest = process.env[previousPgDigestVariable];
  const hasPreviousFixture = previousDatabase || previousKey || previousDigest;
  if (process.env.DISPATCH_E2E_REUSE_SERVERS === "1") {
    if (supervised || hasPreviousFixture) {
      throw new Error("A cross-build browser run cannot reuse another stack");
    }
    return undefined;
  }
  await refuseMissingBrowsers(config.filteredProjects, supervised);
  const databaseTemplate = process.env.DISPATCH_E2E_PG_TEMPLATE;
  if (prepareLayoutAfterSharding && !databaseTemplate) {
    throw new Error("the layout shard needs the prebuilt PostgreSQL template");
  }
  if (
    hasPreviousFixture &&
    (!supervised || !previousDatabase || !previousKey || !previousDigest || databaseTemplate)
  ) {
    throw new Error(
      "the previous Dispatch PostgreSQL archive needs its own template, key and digest"
    );
  }
  console.error(`startup phase ${Date.now() / 1000} browser stacks begin`);
  if (
    supervised &&
    (prepareLayoutAfterSharding ||
      count !== 1 ||
      bus ||
      githubEventsRun ||
      harnessProcessCount !== 2)
  ) {
    throw new Error("The cross-build private stack requires one worker and two Dispatch servers");
  }
  const stacks = supervised
    ? [
        await receivePrivateStack([
          harnessVariables.dispatch,
          harnessVariables.dispatchA,
          harnessVariables.dispatchB,
          harnessVariables.fakeEnvoy,
          controlPortVariable,
        ]),
      ]
    : await (await import("./harness-pool")).startStacks(count, {
        bus: bus || githubEventsRun,
        databaseTemplate,
      });
  process.env[stacksVariable] = JSON.stringify(stacks.map((stack) => stack.env));
  return stacks;
}

let stacksStarted: Promise<void> | undefined;

let teardownBegan = false;

export async function prepareBrowserStacks(config: FullConfig): Promise<void> {
  if (teardownBegan) {
    throw new Error(`${named}: the run's teardown has begun, so it starts no stack`);
  }
  const starting = startBrowserStacks(config);
  stacksStarted = starting.then(
    () => {},
    () => {}
  );
  const stacks = await starting;
  if (stacks === undefined) return;
  const count = config.workers;
  for (const stack of stacks) await checkStack(stack, count);
  if (harnessProcessCount === 2 && harnessSignIn === "dev") {
    await requireOneCookieKey(baseUrlOf(environmentOf(stacks[0])));
  }
  const which = count === 1 ? "the stack" : `each of the ${count} stacks`;
  console.error(`${named}: the preflight passed: ${which} answers from this run's fake Envoy`);
  console.error(`startup phase ${Date.now() / 1000} browser stacks ready`);
}

let stacksStarting: Promise<void> | undefined;

let reporterAwaitsStacks = false;

export function markReporterWillAwaitStacks(): void {
  reporterAwaitsStacks = true;
}

export async function browserStacksReady(): Promise<void> {
  await stacksStarting;
}

export async function closeBrowserStackStarts(): Promise<void> {
  teardownBegan = true;
  await stacksStarted;
}

export default async function globalSetup(config: FullConfig): Promise<(() => void) | undefined> {
  console.error(`startup phase ${Date.now() / 1000} Playwright loaded its config`);
  teardownBegan = false;
  buildChromiumNetlinkLibrary();
  console.error(`startup phase ${Date.now() / 1000} Chromium network shim ready`);
  const stub = stubSelection({
    argv: process.argv,
    env: process.env,
    processes: harnessProcessCount,
    projects: stubProjectNames,
  });
  if (stub.onlyStub) return;
  if (!prepareLayoutAfterSharding) {
    if (reporterAwaitsStacks && !runsSetupApart(process.argv)) {
      stacksStarting = prepareBrowserStacks(config);
      stacksStarting.catch(() => {});
    } else {
      await prepareBrowserStacks(config);
    }
  }
  return openCliTranspilerCache();
}
