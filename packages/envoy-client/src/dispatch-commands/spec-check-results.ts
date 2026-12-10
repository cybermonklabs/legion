// packages/envoy-client/src/dispatch-commands/spec-check-results.ts
//
// The project form of `dispatch result` and `dispatch results` (`--project`): a CI job's record of
// its result of a check of the project's spec files (`specCheckResultCommand`), and the read of
// the results CI jobs and Dispatch's own reads of CI-results runs stored for those checks
// (`specCheckResultsCommand`). issues.ts runs both (`resultCommand`, `resultsCommand`), and
// job-result.ts runs a job's record.

import type { SpecCheckResult, SpecCheckRunRead } from "@legion/contracts";
import { DispatchCIReportNoRouteError, type DispatchClient } from "../dispatch-http";
import { printable, printableJson } from "../runner-log";
import { printsJson } from "./as-of";
import { type DispatchToolResult, optionalBoolean, optionalString, stringArg } from "./context";
import { observedAsKept } from "./observed-text";

/**
 * `dispatch result --project`: a CI job's record of its result of one check of the spec files,
 * printed back as the stored result whole, as JSON: the in-toto statement of the run, which a
 * reader keeps, whose recorder is the run and no person. It sends what a result keeps of observed
 * (`observedAsKept`). The job runs it with its own identity and no session (`runDispatchCli`), and
 * a session's call reaches it through `resultCommand`.
 */
export async function specCheckResultCommand(
  client: DispatchClient,
  args: Record<string, unknown>
): Promise<DispatchToolResult> {
  const project = stringArg(args, "project");
  const targets = optionalString(args, "bazel_targets");
  const selection = optionalString(args, "bazel_selection");
  if (targets !== undefined || selection !== undefined) {
    const kind = targets === undefined ? "ci-selections" : "ci-targets";
    try {
      const stored = await client.recordCIReport(
        project,
        kind,
        JSON.parse(targets ?? selection ?? "")
      );
      return { text: JSON.stringify(stored), details: { project, result: stored.id } };
    } catch (error) {
      // Release 1 only: this is the router's refusal, never a resource 404,
      // authentication refusal, proxy failure or a write whose answer was lost.
      if (!(error instanceof DispatchCIReportNoRouteError)) throw error;
      const skipped = {
        skipped_missing_route: error.route,
        status: error.status,
        code: error.code,
      };
      return {
        text: JSON.stringify(skipped),
        details: { project, ...skipped },
      };
    }
  }
  const observed = optionalString(args, "observed");
  const stored = await client.recordSpecCheckResult(project, {
    commit: stringArg(args, "commit"),
    check: stringArg(args, "check"),
    verdict: stringArg(args, "verdict"),
    ...(observed === undefined ? {} : { observed: observedAsKept(observed) }),
  });
  const { predicate } = stored.attestation;
  return {
    text: JSON.stringify(stored, null, 2),
    details: {
      project,
      result: stored.id,
      seq: stored.seq,
      check: predicate.check,
      verdict: predicate.verdict,
    },
  };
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

/** One read Dispatch recorded of an attempt of a CI-results run at the commit, as `dispatch
 *  results --project --reads` lists it. Each field is Dispatch's or GitHub's text, so each
 *  prints by the rule of a runner's log (`printable`), as a result line does. */
function specCheckRunReadLine(read: SpecCheckRunRead): string {
  const run = `run ${printable(read.run_id)} attempt ${printable(String(read.attempt))}, ${printable(read.workflow_path)} on ${printable(read.event)}`;
  const outcome =
    read.outcome === "refused"
      ? `refused, ${printable(read.reason_code)}: ${printable(read.reason)}`
      : `${printable(read.outcome)}, ${printable(String(read.results))} result${read.results === 1 ? "" : "s"}`;
  return `- ${run}: ${outcome}. Read at ${printable(read.read_at)}.`;
}

/** `reads` is undefined when talking to a Dispatch server that does not answer `run_reads`; both
 *  text and `json` print the one-line notice for that case rather than an empty list. */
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
  if (reads.length === 0) return `No read of a CI-results run ${at} is recorded.`;
  return [`Reads of CI-results runs ${at}, newest first:`, ...reads.map(specCheckRunReadLine)].join(
    "\n"
  );
}

/** `dispatch results --project`: every result CI jobs and Dispatch's own reads of CI-results runs
 *  stored for checks of the project's spec files at one commit, one line each, newest first as
 *  Dispatch serves them, or the stored results array as JSON with `json`; with `reads`, each read
 *  Dispatch recorded of the project's CI-results runs at that commit instead, or their `run_reads`
 *  array as JSON with `json`. Each prints by the rule of a runner's log (runner-log.ts). */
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
