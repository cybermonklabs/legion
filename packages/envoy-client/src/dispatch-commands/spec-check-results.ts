import type { SpecCheckResult } from "@legion/contracts";
import type { DispatchClient } from "../dispatch-http";
import { printable, printableJson } from "../runner-log";
import { printsJson } from "./as-of";
import { type DispatchToolResult, optionalString, stringArg } from "./context";
import { observedAsKept } from "./observed-text";
import { withWriteRecipients } from "./results";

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

function specCheckResultLine(result: SpecCheckResult): string {
  const { predicate, subject } = result.attestation;
  const leg = predicate.leg === "" ? "no leg" : `leg ${printable(predicate.leg)}`;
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

export async function specCheckResultsCommand(
  client: DispatchClient,
  args: Record<string, unknown>
): Promise<DispatchToolResult> {
  const project = stringArg(args, "project");
  const commit = stringArg(args, "commit");
  const check = optionalString(args, "check");
  const json = printsJson(args);
  const results = (await client.specCheckResults(project, commit, check)).results ?? [];
  return {
    text: specCheckResultsOutput(project, commit, check, results, json),
    details: { project, commit, results: results.length },
  };
}
