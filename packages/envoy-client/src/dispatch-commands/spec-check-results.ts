// packages/envoy-client/src/dispatch-commands/spec-check-results.ts
//
// The project form of `dispatch result` and `dispatch results` (`--project`): a CI job's record of
// its result of a check of the project's spec files (`specCheckResultCommand`), and the read of
// the results CI jobs stored for those checks (`specCheckResultsCommand`). issues.ts runs both
// (`resultCommand`, `resultsCommand`), and job-result.ts runs a job's record.

import type { SpecCheckResult, SpecCheckRunRead } from "@legion/contracts";
import type { DispatchClient } from "../dispatch-http";
import { printable, printableJson } from "../runner-log";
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

/** One read Dispatch recorded of an attempt of a CI-results run at the commit, as `dispatch
 *  results --project` lists it: the run and its attempt, the run's workflow file and event, the
 *  outcome, with a refusal's code and words or a recorded read's count of the results it wrote,
 *  and when Dispatch recorded the read. Each field is Dispatch's or GitHub's text, so each prints
 *  by the rule of a runner's log (`printable`), as a result line does. */
function specCheckRunReadLine(read: SpecCheckRunRead): string {
  const run = `run ${printable(read.run_id)} attempt ${printable(String(read.attempt))}, ${printable(read.workflow_path)} on ${printable(read.event)}`;
  const outcome =
    read.outcome === "refused"
      ? `refused, ${printable(read.reason_code)}: ${printable(read.reason)}`
      : `${printable(read.outcome)}, ${printable(String(read.results))} result${read.results === 1 ? "" : "s"}`;
  return `- ${run}: ${outcome}. Read at ${printable(read.read_at)}.`;
}

/** The section of `dispatch results --project` that lists the reads Dispatch recorded of the
 *  project's CI-results runs at the commit, whatever check the results are narrowed to, newest
 *  first as Dispatch serves them: one line when it recorded none, and another when the answer
 *  holds no `run_reads`, which a Dispatch build before them does not answer. */
function specCheckRunReadsText(
  project: string,
  commit: string,
  reads: SpecCheckRunRead[] | undefined
): string[] {
  const at = `of ${printable(project)} at ${printable(commit)}`;
  if (reads === undefined)
    return [`Dispatch answered no record of its reads of CI-results runs ${at}.`];
  if (reads.length === 0) return [`No read of a CI-results run ${at} is recorded.`];
  return [`Reads of CI-results runs ${at}, newest first:`, ...reads.map(specCheckRunReadLine)];
}

/** `dispatch results --project`: every result CI jobs stored for checks of the project's spec
 *  files at one commit, one line each, newest first as Dispatch serves them, then every read
 *  Dispatch recorded of the project's CI-results runs at that commit, a refusal with its code and
 *  words; or the whole answer, `{results, run_reads}`, as JSON with `json`. Each prints by the
 *  rule of a runner's log (runner-log.ts). */
export async function specCheckResultsCommand(
  client: DispatchClient,
  args: Record<string, unknown>
): Promise<DispatchToolResult> {
  const project = stringArg(args, "project");
  const commit = stringArg(args, "commit");
  const check = optionalString(args, "check");
  const answer = await client.specCheckResults(project, commit, check);
  const results = answer.results ?? [];
  const what = check === undefined ? project : `check ${printable(check)} of ${project}`;
  const text =
    optionalBoolean(args, "json") === true
      ? printableJson(JSON.stringify(answer, null, 2))
      : [
          ...(results.length === 0
            ? [`No result of ${what} is stored at ${printable(commit)}.`]
            : [
                `Results of ${what} at ${printable(commit)}, newest first:`,
                ...results.map(specCheckResultLine),
              ]),
          ...specCheckRunReadsText(project, commit, answer.run_reads ?? undefined),
        ].join("\n");
  return { text, details: { project, commit, results: results.length } };
}
