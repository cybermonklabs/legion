// Project form of `dispatch result` and `dispatch results`; issue results use a separate route.

import type { SpecCheckResult } from "@legion/contracts";
import type { DispatchClient } from "../dispatch-http";
import { printable, printableJson } from "../runner-log";
import { printsJson } from "./as-of";
import { type DispatchToolResult, optionalString, stringArg } from "./context";
import { observedAsKept } from "./observed-text";
import { withWriteRecipients } from "./results";

/**
 * `dispatch result --project`: a CI job's record of its result of one check of the spec files,
 * printed back as the stored result whole, as JSON: the in-toto statement of the run, which a
 * reader keeps, whose recorder is the run and no person. It cuts observed text to the result's
 * bounds (`observedAsKept`); Dispatch then writes its line endings as line feeds. The job runs it
 * with its own identity and no session (`runDispatchCli`), and a session's call reaches it through
 * `resultCommand`.
 */
export async function specCheckResultCommand(
  client: DispatchClient,
  args: Record<string, unknown>
): Promise<DispatchToolResult> {
  const project = stringArg(args, "project");
  const observed = optionalString(args, "observed");
  const stored = await client.recordSpecCheckResult(project, {
    commit: stringArg(args, "commit"),
    check: stringArg(args, "check"),
    verdict: stringArg(args, "verdict"),
    ...(observed === undefined ? {} : { observed: observedAsKept(observed) }),
  });
  const { predicate } = stored.attestation;
  return withWriteRecipients(
    {
      text: JSON.stringify(stored, null, 2),
      details: {
        project,
        result: stored.id,
        seq: stored.seq,
        check: predicate.check,
        verdict: predicate.verdict,
      },
    },
    stored,
    { json: true }
  );
}

/** One stored result of a check of the spec files, as `dispatch results --project` lists it:
 *  Dispatch's record number, the check, the verdict, the job, the leg, the run, its attempt and
 *  the commit. Each of them is a CI job's or the stored statement's text, so it prints by the rule
 *  of a runner's log (`printable`, runner-log.ts): a listing read in a job's log starts no line of
 *  its own and names no workflow command. */
function specCheckResultLine(result: SpecCheckResult): string {
  const { predicate, subject } = result.attestation;
  const leg = predicate.leg === "" ? "no leg" : `leg ${printable(predicate.leg)}`;
  // biome-ignore lint/complexity/useLiteralKeys: digest is an index signature, and claude-envoy's tsconfig refuses dot access on one.
  const commit = subject?.[0]?.digest?.["gitCommit"] ?? "an unnamed commit";
  return `- #${result.seq} ${printable(predicate.check)}: ${printable(predicate.verdict)}. Job ${printable(predicate.job)}, ${leg}, run ${printable(predicate.run.run_id)} attempt ${predicate.run.attempt}, commit ${printable(commit)}.`;
}

function specCheckResultsOutput(
  project: string,
  commit: string,
  check: string | undefined,
  results: SpecCheckResult[],
  json: boolean
): string {
  if (json) return printableJson(JSON.stringify(results, null, 2));
  const what = check === undefined ? project : `check ${printable(check)} of ${project}`;
  if (results.length === 0) return `No result of ${what} is stored at ${printable(commit)}.`;
  return [
    `Results of ${what} at ${printable(commit)}, newest first:`,
    ...results.map(specCheckResultLine),
  ].join("\n");
}

/** Lists stored spec check results at one commit, without letting their content write runner commands. */
export async function specCheckResultsCommand(
  client: DispatchClient,
  args: Record<string, unknown>
): Promise<DispatchToolResult> {
  const project = stringArg(args, "project");
  const commit = stringArg(args, "commit");
  const check = optionalString(args, "check");
  const json = printsJson(args);
  const answer = await client.specCheckResults(project, commit, check);
  const results = answer.results ?? [];
  return {
    text: specCheckResultsOutput(project, commit, check, results, json),
    details: { project, commit, results: results.length },
  };
}
