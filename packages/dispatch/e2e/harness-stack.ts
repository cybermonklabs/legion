/** Stack-manifest selection shared by the harness ports and named data shapes.
 *  Loading this module reads neither files nor environment variables. */

/** This run's stacks, as JSON: an array with one record per stack, each record that stack's own
 *  variables by name — its ports, its `DATABASE_URL`, its `DISPATCH_E2E_FILE_STORE_BUCKET`.
 *  `e2e/global-setup.ts` writes it into `process.env` once the pool is up, and Playwright hands
 *  every worker process that environment. */
export const stacksVariable = "DISPATCH_E2E_STACKS";

/** The last manifest parsed, and the text it was parsed from. `harnessPorts()` resolves twelve
 *  variables through the manifest and a row calls it whenever it addresses a listener, so a run
 *  would otherwise parse the same JSON tens of thousands of times. The text is the key, so an
 *  environment that changes - a test that hands in another manifest, a process that clears a
 *  port (`withoutHarnessPort`) - is parsed again. */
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

/** The pool as `env` carries it, or undefined where it carries none, which is every run that
 *  reads the plain names alone: a harness a person started, a deployed run, and each listener
 *  the pool starts. */
export function stacks(env: NodeJS.ProcessEnv): readonly Record<string, string>[] | undefined {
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

/** The stack the process `env` belongs to. */
export function stackIndex(env: NodeJS.ProcessEnv = process.env): number {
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

/** `variable` as this process's stack carries it: the manifest's record for `stackIndex(env)`,
 *  then the plain name, which a run of one stack, every process the pool starts itself and every
 *  run against servers a person started read. An index the manifest holds no record for falls
 *  through to the plain name rather than refusing, since a process outside the pool has nothing
 *  but those names to read. */
export function stackValue(env: NodeJS.ProcessEnv, variable: string): string | undefined {
  return stacks(env)?.[stackIndex(env)]?.[variable] ?? env[variable];
}
