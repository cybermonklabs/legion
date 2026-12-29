import type { SpecCheckResult, SpecCheckRunRead } from "@legion/contracts";
import type { DispatchClient, DispatchWriteOperation } from "../dispatch-http";
import { printable, printableJson } from "../runner-log";
import { printsJson } from "./as-of";
import { type DispatchToolResult, optionalBoolean, optionalString, stringArg } from "./context";
import { observedAsKept } from "./observed-text";
import { withWriteRecipients } from "./results";

export async function specCheckResultCommand(
  client: DispatchClient,
  args: Record<string, unknown>,
  requestKey?: string | DispatchWriteOperation
): Promise<DispatchToolResult> {
  const project = stringArg(args, "project");
  const observed = optionalString(args, "observed");
  const stored = await client.recordSpecCheckResult(
    project,
    {
      commit: stringArg(args, "commit"),
      check: stringArg(args, "check"),
      verdict: stringArg(args, "verdict"),
      ...(observed === undefined ? {} : { observed: observedAsKept(observed) }),
    },
    requestKey
  );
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

function specCheckRunReadLine(read: SpecCheckRunRead): string {
  const run = `run ${printable(read.run_id)} attempt ${printable(String(read.attempt))}, ${printable(read.workflow_path)} on ${printable(read.event)}`;
  const outcome =
    read.outcome === "refused"
      ? `refused, ${printable(read.reason_code)}: ${printable(read.reason)}`
      : `${printable(read.outcome)}, ${printable(String(read.results))} result${read.results === 1 ? "" : "s"}`;
  return `- ${run}: ${outcome}. Read at ${printable(read.read_at)}.`;
}

function specCheckRunReadsOutput(
  project: string,
  commit: string,
  reads: SpecCheckRunRead[] | undefined,
  json: boolean
): string {
  const at = `of ${printable(project)} at ${printable(commit)}`;
  if (reads === undefined) {
    return `Dispatch answered no record of its reads of CI-results runs ${at}.`;
  }
  if (json) return printableJson(JSON.stringify(reads, null, 2));
  if (reads.length === 0) return `Dispatch shows you no read of a CI-results run ${at}.`;
  return [`Reads of CI-results runs ${at}, newest first:`, ...reads.map(specCheckRunReadLine)].join(
    "\n"
  );
}

export async function specCheckResultsCommand(
  client: DispatchClient,
  args: Record<string, unknown>
): Promise<DispatchToolResult> {
  const project = stringArg(args, "project");
  const commit = stringArg(args, "commit");
  const check = optionalString(args, "check");
  const json = printsJson(args);
  const answer = await client.specCheckResults(project, commit, check);
  if (optionalBoolean(args, "reads") === true) {
    const reads: SpecCheckRunRead[] | undefined = answer.run_reads;
    return {
      text: specCheckRunReadsOutput(project, commit, reads, json),
      details: { project, commit, reads: reads?.length ?? 0 },
    };
  }
  const results = answer.results ?? [];
  return {
    text: specCheckResultsOutput(project, commit, check, results, json),
    details: { project, commit, results: results.length },
  };
}
