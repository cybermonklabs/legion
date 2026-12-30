import { usesFakeDecisions } from "./harness-decisions";
import { usesFakeEmbedder } from "./harness-embedder";
import { githubEventsRun } from "./harness-github-events";
import { harnessProcessCount } from "./harness-processes";
import { usesRealBroker } from "./harness-real-broker";
import { harnessSignIn } from "./harness-signin";

export const stacksVariable = "DISPATCH_E2E_STACKS";

let parsedText: string | undefined;
let parsedStacks: readonly Record<string, string>[] | undefined;

function refuseStacks(): never {
  throw new Error(
    `${stacksVariable} must hold this run's stacks as JSON: an array with one object per stack, ` +
      "each mapping a variable name to its value. `globalSetup` writes it when it starts the " +
      "pool (e2e/global-setup.ts); leave it unset to read the plain variable names."
  );
}

function isStackRecord(value: unknown): value is Record<string, string> {
  return (
    typeof value === "object" &&
    value !== null &&
    !Array.isArray(value) &&
    Object.values(value).every((entry) => typeof entry === "string")
  );
}

function stacks(env: NodeJS.ProcessEnv): readonly Record<string, string>[] | undefined {
  const given = env[stacksVariable] ?? "";
  if (given === "") return undefined;
  if (given === parsedText) return parsedStacks;
  let parsed: unknown;
  try {
    parsed = JSON.parse(given);
  } catch {
    refuseStacks();
  }
  if (!Array.isArray(parsed) || !parsed.every(isStackRecord)) refuseStacks();
  parsedText = given;
  parsedStacks = parsed;
  return parsedStacks;
}

function stackIndex(env: NodeJS.ProcessEnv = process.env): number {
  const given = env.TEST_PARALLEL_INDEX ?? "";
  if (given === "") return 0;
  if (!/^(0|[1-9][0-9]*)$/.test(given)) {
    throw new Error(
      `TEST_PARALLEL_INDEX must be the stack's index, a number from 0 up, not ` +
        `${JSON.stringify(given)}. Playwright sets it in each worker process; leave it unset.`
    );
  }
  return Number(given);
}

export function stackValue(env: NodeJS.ProcessEnv, variable: string): string | undefined {
  return stacks(env)?.[stackIndex(env)]?.[variable] ?? env[variable];
}

export const harnessVariables = {
  devIssuer: "DEV_OIDC_ISSUER_PORT",
  dispatch: "DISPATCH_E2E_PORT",
  dispatchA: "DISPATCH_E2E_PORT_A",
  dispatchB: "DISPATCH_E2E_PORT_B",
  fakeBroker: "FAKE_BROKER_PORT",
  fakeDecider: "FAKE_DECIDER_PORT",
  fakeEmbedder: "FAKE_EMBEDDER_PORT",
  fakeEnvoy: "FAKE_ENVOY_PORT",
  fakeGithub: "FAKE_GITHUB_PORT",
  githubListener: "DISPATCH_E2E_GITHUB_LISTENER_PORT",
  pgRelay: "DISPATCH_E2E_PG_RELAY_PORT",
  fakeModel: "FAKE_MODEL_PORT",
  plainHttp: "PLAIN_HTTP_PORT",
  realBroker: "REAL_BROKER_PORT",
  signinIssuer: "DISPATCH_E2E_SIGNIN_ISSUER_PORT",
} as const;

/**
 * A rig that runs no fake GitHub sets FAKE_GITHUB_PORT to this. run-server.sh needs a value for
 * DISPATCH_GITHUB_API_BASE, and nothing listens here. The skill-scenario rig
 * (packages/pi-legion/scripts/skill-scenarios/rig.sh) and scripts/e2e/plan-pointer-drive.sh do so.
 */
export const noFakeGithubPort = 1;

export type HarnessListenerKey = keyof typeof harnessVariables;

export interface HarnessPort {
  readonly port: number;
  readonly variable: string;
}

export function withoutHarnessPort(
  listener: HarnessListenerKey,
  env: NodeJS.ProcessEnv = process.env
): NodeJS.ProcessEnv {
  const variable = harnessVariables[listener];
  const rest = { ...env };
  delete rest[variable];
  const pool = stacks(env);
  const index = stackIndex(env);
  const own = pool?.[index];
  if (pool !== undefined && own !== undefined) {
    const cleared = { ...own };
    delete cleared[variable];
    rest[stacksVariable] = JSON.stringify(
      pool.map((record, at) => (at === index ? cleared : record))
    );
  }
  return rest;
}

export function harnessPort(
  env: NodeJS.ProcessEnv,
  variable: string,
  whenUnset = "Leave it unset to have the OS choose one."
): HarnessPort {
  const given = stackValue(env, variable) ?? "";
  if (given === "") return { port: 0, variable };
  const port = Number(given);
  if (!/^[1-9][0-9]{0,4}$/.test(given) || port > 65535) {
    throw new Error(
      `${variable} must be a port number, not ${JSON.stringify(given)}. ${whenUnset}`
    );
  }
  return { port, variable };
}

export function baseUrlOf(env: NodeJS.ProcessEnv = process.env): string {
  return env.PLAYWRIGHT_BASE_URL || `http://127.0.0.1:${harnessPorts(env).dispatch.port}`;
}

export function harnessPorts(
  env: NodeJS.ProcessEnv = process.env
): Record<HarnessListenerKey, HarnessPort> {
  const ports = {
    devIssuer: harnessPort(env, harnessVariables.devIssuer),
    dispatch: harnessPort(env, harnessVariables.dispatch),
    dispatchA: harnessPort(env, harnessVariables.dispatchA),
    dispatchB: harnessPort(env, harnessVariables.dispatchB),
    fakeBroker: harnessPort(env, harnessVariables.fakeBroker),
    fakeDecider: harnessPort(env, harnessVariables.fakeDecider),
    fakeEmbedder: harnessPort(env, harnessVariables.fakeEmbedder),
    fakeEnvoy: harnessPort(env, harnessVariables.fakeEnvoy),
    fakeGithub: harnessPort(env, harnessVariables.fakeGithub),
    fakeModel: harnessPort(env, harnessVariables.fakeModel),
    githubListener: harnessPort(env, harnessVariables.githubListener),
    pgRelay: harnessPort(env, harnessVariables.pgRelay),
    plainHttp: harnessPort(env, harnessVariables.plainHttp),
    realBroker: harnessPort(env, harnessVariables.realBroker),
    signinIssuer: harnessPort(env, harnessVariables.signinIssuer),
  };
  const given = Object.values(ports).filter(
    (entry) =>
      entry.port !== 0 &&
      (harnessProcessCount === 2 || (entry !== ports.dispatchA && entry !== ports.dispatchB)) &&
      (harnessSignIn === "oidc" || entry !== ports.signinIssuer) &&
      (usesRealBroker || (entry !== ports.devIssuer && entry !== ports.realBroker)) &&
      (usesFakeEmbedder || entry !== ports.fakeEmbedder) &&
      (usesFakeDecisions || entry !== ports.fakeDecider) &&
      (githubEventsRun || (entry !== ports.githubListener && entry !== ports.pgRelay))
  );
  const collisions = [...new Set(given.map((entry) => entry.port))]
    .map((port) => ({
      port,
      variables: given.filter((entry) => entry.port === port).map((entry) => entry.variable),
    }))
    .filter((collision) => collision.variables.length > 1);
  if (collisions.length > 0) {
    const named = collisions
      .map(({ port, variables }) => {
        const names =
          variables.length > 2
            ? `${variables.slice(0, -1).join(", ")} and ${variables[variables.length - 1]}`
            : variables.join(" and ");
        return `${names} name port ${port}`;
      })
      .join("; ");
    throw new Error(
      `The Dispatch e2e harness cannot start: ${named}. Give each harness server its own port, ` +
        "or leave the variables unset to have the OS choose."
    );
  }
  return ports;
}

const stackConflictReasons: Record<string, string> = {
  DATABASE_URL:
    "each stack runs its own Postgres, whose URL the harness hands its servers and its psql",
  DISPATCH_E2E_NATS_URLS:
    "each stack of a bus run runs its own JetStream server (e2e/harness-bus.ts), whose stream " +
    "and buckets that stack's Dispatch server and fake listener read, so one bus would hand " +
    "every stack's listener the other stacks' frames",
  DISPATCH_E2E_PROCESSES:
    "two-process mode is two servers on one stack's database, which one stack runs",
  DISPATCH_E2E_REUSE_SERVERS:
    "the servers a person started are one set of servers, which every stack would share",
  PLAYWRIGHT_BASE_URL: "a deployed run has one server, which every stack would share",
};

function stackConflicts(env: NodeJS.ProcessEnv): readonly string[] {
  const named = Object.keys(stackConflictReasons).filter((variable) =>
    variable === "DISPATCH_E2E_PROCESSES"
      ? env[variable] === "2"
      : (env[variable] ?? "").trim() !== ""
  );
  const ports = Object.values(harnessVariables).filter(
    (variable) => (env[variable] ?? "").trim() !== ""
  );
  return [...named, ...ports].sort();
}

export function refuseStackConflicts(stacks: number, env: NodeJS.ProcessEnv = process.env): void {
  if (stacks < 2) return;
  const [variable] = stackConflicts(env);
  if (variable === undefined) return;
  const reason =
    stackConflictReasons[variable] ??
    "a port is one listener's, and each stack needs listeners of its own";
  throw new Error(
    `${stacks} Playwright workers run ${stacks} stacks, each a harness of its own, so ` +
      `${variable} must not be set: ${reason}. Unset ${variable}, or run one worker, which is ` +
      "one stack: `--workers` is how a run asks for more, and this config's own default is 1."
  );
}
