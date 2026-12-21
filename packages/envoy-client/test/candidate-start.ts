import { notReadyWords, PartNotReady, type PortChosen } from "./envoy-stack";

/** The candidate's start's bound, from its server's spawn, when the step names no deadline. */
export const CANDIDATE_START_BOUND_MS = 120_000;

/**
 * What actions-result-proof's candidate start needs so that its wait for the server ends at the
 * step's deadline, LEGION_PROOF_DEADLINE_MS in `env`: nothing when it is set. A sandbox workflow
 * that sets none still runs: the start keeps CANDIDATE_START_BOUND_MS from the server's spawn. The
 * stack reads a deadline before it builds the candidate, so this names one in `env` at once, and
 * its `portChosen`, which the stack calls just before the spawn, moves it there and writes one
 * line to `report` that names the bound and the variable.
 */
export function candidateDeadline(
  env: Record<string, string | undefined> = process.env,
  report: (line: string) => void = (line) => process.stderr.write(`${line}\n`)
): { readonly portChosen?: PortChosen } {
  if (env.LEGION_PROOF_DEADLINE_MS) return {};
  const fromNow = (): number => {
    const deadline = Date.now() + CANDIDATE_START_BOUND_MS;
    env.LEGION_PROOF_DEADLINE_MS = String(deadline);
    return deadline;
  };
  fromNow();
  return {
    portChosen: async () => {
      const deadline = fromNow();
      report(
        `actions-result-proof: LEGION_PROOF_DEADLINE_MS is not set, so the candidate's start waits ${CANDIDATE_START_BOUND_MS} ms from its spawn, until ${new Date(deadline).toISOString()}; set it to the step's start plus its timeout-minutes, less 30 s, in epoch milliseconds`
      );
    },
  };
}

/**
 * Writes the candidate's start failure, before the stack's teardown, as the driver prints it: with
 * no child text, since the driver prints no child logs or unfiltered exceptions. A part that did
 * not come up is named with its reason, from PartNotReady's fields alone; any other failure, such
 * as the candidate's `go build` or its database, names only the stage.
 */
export function reportCandidateStartFailure(
  stack: string,
  failure: unknown,
  write: (line: string) => void = (line) => process.stderr.write(`${line}\n`)
): void {
  write(
    failure instanceof PartNotReady
      ? `actions-result-proof: candidate startup: ${failure.part} ${notReadyWords(failure.reason)}`
      : `actions-result-proof: candidate startup: the ${stack} did not start`
  );
}
