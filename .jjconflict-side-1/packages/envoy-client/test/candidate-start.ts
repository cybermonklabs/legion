import { notReadyWords, PartNotReady, type PortChosen } from "./envoy-stack";

export const CANDIDATE_START_BOUND_MS = 120_000;

export function candidateDeadline(
  env: Record<string, string | undefined> = process.env,
  report: (line: string) => void = (line) => process.stderr.write(`${line}\n`)
): { readonly portChosen?: PortChosen } {
  if (env["LEGION_PROOF_DEADLINE_MS"]) return {};
  const fromNow = (): number => {
    const deadline = Date.now() + CANDIDATE_START_BOUND_MS;
    env["LEGION_PROOF_DEADLINE_MS"] = String(deadline);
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
