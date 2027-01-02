// Teardown that keeps every failure: each step runs also after the work it cleans up after, or an
// earlier step, failed, and the failures are thrown in order, the work's own first.

export type TeardownStep = readonly [what: string, step: () => unknown];

export function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

// `first` unchanged when no other error came after it, else an AggregateError that lists each.
export function joinErrors(first: unknown, rest: readonly unknown[], what: string): unknown {
  if (rest.length === 0) return first;
  const errors = [first, ...rest];
  return new AggregateError(
    errors,
    `${what}: ${errors.length} failures:\n${errors.map((error, at) => `${at + 1}. ${messageOf(error)}`).join("\n")}`
  );
}

// Runs each step, also after an earlier one failed, and returns each failure, named by its step.
export async function runSteps(steps: readonly TeardownStep[]): Promise<Error[]> {
  const failures: Error[] = [];
  for (const [what, step] of steps) {
    try {
      await step();
    } catch (error) {
      failures.push(new Error(`${what} failed: ${messageOf(error)}`, { cause: error }));
    }
  }
  return failures;
}

// Runs every step, then throws each failure: `failure`, the error of the work the steps clean up
// after, first, then each step's in order. Returns only when nothing failed.
export async function tearDown(
  failure: { readonly error: unknown },
  steps: readonly TeardownStep[],
  what?: string
): Promise<never>;
export async function tearDown(
  failure: { readonly error: unknown } | undefined,
  steps: readonly TeardownStep[],
  what?: string
): Promise<void>;
export async function tearDown(
  failure: { readonly error: unknown } | undefined,
  steps: readonly TeardownStep[],
  what = "the teardown"
): Promise<void> {
  const failures = [...(failure === undefined ? [] : [failure.error]), ...(await runSteps(steps))];
  const [first, ...rest] = failures;
  if (failures.length > 0) throw joinErrors(first, rest, what);
}

// Runs `work` and then every step, also when `work` or a step failed, and throws each failure,
// the work's own first. Returns what `work` returned when nothing failed.
export async function withTeardown<T>(
  what: string,
  work: () => Promise<T>,
  steps: readonly TeardownStep[]
): Promise<T> {
  let outcome: { readonly value: T } | { readonly error: unknown };
  try {
    outcome = { value: await work() };
  } catch (error) {
    outcome = { error };
  }
  if ("error" in outcome) return await tearDown({ error: outcome.error }, steps, what);
  await tearDown(undefined, steps, what);
  return outcome.value;
}
