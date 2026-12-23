// packages/envoy-client/src/dispatch-commands/result-commands.ts
//
// `dispatch result` and `dispatch results`: an issue's record of a result of one check of its
// Verification document, its retraction and the read of every result recorded against its checks
// (`resultCommand`, `resultsCommand`), and whether the CLI's dry run of a call asks Dispatch
// (`dryRunAsksDispatch`). The project form of both (`--project`) is spec-check-results.ts's.

import type { CheckResultRecorded } from "@legion/contracts";
import { actorText } from "../actor-text";
import { DispatchWriteLandedError } from "../dispatch-http";
import { printableJson, printableLine, printableStrings } from "../runner-log";
import { printsJson } from "./as-of";
import { formatCheckResults, recorderPhrase } from "./check-results";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalBoolean,
  optionalNumber,
  optionalString,
  optionalStringArray,
  type ReadingContext,
  stringArg,
} from "./context";
import { dispatchAnswered, refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";
import { specCheckResultCommand, specCheckResultsCommand } from "./spec-check-results";

/** Whether the CLI's `--dry-run` of a call asks Dispatch what the call's write would answer: a
 *  `dispatch result` record of an issue's check, whose dry run prints the result line the record
 *  would print, since that line is Dispatch's to write and a copy written here would
 *  be a second grammar. Every other dry run, a retraction's and a CI job's record of a check of
 *  the spec files (`project`) included, prints the arguments and writes nothing. A command whose
 *  call asks Dispatch something before it writes asks that too, through its step in the command
 *  table (`DispatchCommand.dryRun`): `dispatch artifact` asks how Dispatch would store its text.
 *  A dry run with no such question sends nothing.
 */
export function dryRunAsksDispatch(tool: string, args: Readonly<Record<string, unknown>>): boolean {
  const { retract, project } = args;
  return tool === "dispatch_result" && retract === undefined && project === undefined;
}

/** `dispatch result`: record one result of one check of an issue's Verification document, or,
 *  with `project`, a CI job's result of a check of the spec files; or, as the CLI's dry run of
 *  an issue's record, ask Dispatch for the result line the record would print. It prints the
 *  recorded result's id as `dispatch results` prints it, `Result <id>`, which `--retract` takes,
 *  and then where the pull request body names the results (`bodyNote`), so that no role copies a
 *  line into the body after each result. What it prints back of the answer is text a session
 *  wrote (a retraction's reason, a check's words in the result line), so it prints by the runner
 *  log's one-line rule (runner-log.ts): no line break of it starts a line. */
export async function resultCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor } = context;
  if (optionalString(args, "project") !== undefined) {
    return await specCheckResultCommand(client, args);
  }
  const retract = optionalString(args, "retract");
  if (retract !== undefined) {
    const retraction = await client.retractResult(retract, {
      actor,
      reason: stringArg(args, "reason"),
    });
    const shown = printableStrings(retraction);
    const result: DispatchToolResult = {
      text: `Retracted result ${shown.result_id}. ${actorText(shown.actor)} retracted it at ${shown.created_at}. The reason: ${shown.reason}\n\nThe result stays readable, and it proves nothing from now on. Record a new result where the check still needs one.`,
      details: {
        result: retraction.result_id,
        reason: retraction.reason,
        created_at: retraction.created_at,
      },
    };
    return withWriteRecipients(result, retraction);
  }
  const issue = stringArg(args, "issue");
  // The command sends no role: Dispatch records the role that the session holds on the issue.
  // It still takes `--role` for one release, because the role prompts and skills that sessions
  // already run tell them to pass it, and it warns that it did not send it. The warning names no
  // value, so whatever the flag held stays one line.
  const unsent =
    optionalString(args, "role") === undefined
      ? {}
      : {
          warnings: [
            `dispatch: warning: the command did not send --role. Dispatch records the role that this session holds on ${issue}. Record results without --role: a later release refuses it.`,
          ],
        };
  const carriedFrom = optionalString(args, "carried_from");
  // exactOptionalPropertyTypes distinguishes an omitted field from one set to undefined.
  const target = {
    actor,
    check: stringArg(args, "check"),
    commit: stringArg(args, "commit"),
    ...defined("screenshots", optionalStringArray(args, "screenshots")),
  };
  const request =
    carriedFrom === undefined
      ? {
          kind: "fresh" as const,
          input: {
            ...target,
            verdict: stringArg(args, "verdict") as "pass" | "fail",
            ...defined("surface", optionalString(args, "surface")),
            ...defined("run", optionalString(args, "run")),
            ...defined("observed", optionalString(args, "observed")),
            ...defined("negative_control", optionalString(args, "negative_control")),
            ...defined("failed", optionalNumber(args, "failed")),
            ...defined("skipped", optionalNumber(args, "skipped")),
            ...defined("excluded", optionalNumber(args, "excluded")),
          },
        }
      : {
          kind: "carry" as const,
          input: { ...target, carried_from: carriedFrom, reason: stringArg(args, "reason") },
        };
  const unconfirmed = `Dispatch did not confirm the requested carry. Read the results with \`dispatch results --issue ${issue}\` before retrying.`;
  let recorded: CheckResultRecorded;
  try {
    if (context.input.dryRun === true) {
      const dry =
        request.kind === "carry"
          ? await client.dryRunCarryResult(issue, request.input)
          : await client.dryRunResult(issue, request.input);
      return {
        text: `Nothing was recorded: this is a dry run.\n\nResult line:\n${dry.line}\n\n${bodyNote(issue)}`,
        details: {
          issue,
          check: target.check,
          verdict: request.kind === "carry" ? "pass" : request.input.verdict,
          line: dry.line,
        },
        ...unsent,
      };
    }
    recorded =
      request.kind === "carry"
        ? await client.carryResult(issue, request.input)
        : await client.recordResult(issue, request.input);
  } catch (error) {
    if (request.kind === "carry" && error instanceof DispatchWriteLandedError) {
      throw new Error(unconfirmed, { cause: error });
    }
    if (dispatchAnswered(error, 409)) {
      // Both write attempts saw the check reworded; a new call resolves the check afresh.
      if (error.code === "CHECK_CONTENDED" && context.input.dryRun !== true) {
        throw refusalWithCode(
          error,
          "the check moved twice while this result was being written, and nothing was recorded: run the same dispatch result command again"
        );
      }
      if (carriedFrom !== undefined) throw refusalWithCode(error);
    }
    throw error;
  }
  // Dispatch records the role the session holds on the issue, never one the call names. The
  // recorder is named as `dispatch results` names it (recorderPhrase). `role_notice` stands as its
  // own paragraph: it says what became of a role the call named, and why a session's result was
  // stored with no role and what to do about it. Every string the server sent is printed as
  // printable text (printableStrings, printableLine).
  const stored = recorded.result;
  if (request.kind === "carry" && stored.carried_from !== request.input.carried_from) {
    throw new Error(unconfirmed);
  }
  const shown = printableStrings(stored);
  const recorder = `as ${recorderPhrase(shown)}.`;
  const notice =
    recorded.role_notice === undefined || recorded.role_notice === ""
      ? ""
      : `\n\n${printableLine(recorded.role_notice)}`;
  const result: DispatchToolResult = {
    text: `Recorded ${shown.verdict} for check ${shown.check_block_id} of ${shown.check_issue_key} at ${shown.commit_sha}, ${recorder} Result ${shown.id}.${notice}\n\nResult line:\n${printableLine(recorded.line)}\n\n${bodyNote(issue)}`,
    details: {
      issue,
      result: stored.id,
      check: stored.check_block_id,
      verdict: stored.verdict,
      line: recorded.line,
    },
    ...unsent,
  };
  return withWriteRecipients(result, recorded);
}

function bodyNote(issue: string): string {
  return `The pull request body holds no result line: its one \`Checks:\` line names \`dispatch results --issue ${issue}\` and the head, and the role that owns the body writes it at its handoff.`;
}

/** `dispatch results`: each check of an issue's Verification document with every result recorded
 *  against it, and at a cut the checks and results recorded by then, or the route's answer whole
 *  as JSON with `json`, which at a cut is still the JSON alone, the cut's `Left out at` line going
 *  to stderr (`withLeftOut`); or, with `project`, the results CI jobs and Dispatch's own reads of
 *  CI-results runs stored for checks of the spec files, of which Dispatch keeps no history, so
 *  `--as-of` with `project` is refused before any request (`resultsProblem`). `--at` is refused
 *  with a cut before this runs: beside `--as-of` before any request (`check.ts`), and under a
 *  token's cut right after whoami (`readAtCut`). */
export async function resultsCommand(
  context: ReadingContext<CommandContext>
): Promise<DispatchToolResult> {
  const { args, client, reading } = context;
  if (optionalString(args, "project") !== undefined) {
    return await specCheckResultsCommand(client, args);
  }
  const issue = stringArg(args, "issue");
  const at = optionalString(args, "at");
  const results = await client.issueResults(issue, at, reading.cut);
  const checks = results.checks ?? [];
  const details = {
    issue,
    checks: checks.length,
    results: checks.reduce((total, check) => total + (check.results ?? []).length, 0),
  };
  // `--json` prints the route's answer whole, which names no repository it does not hold.
  if (printsJson(args)) {
    return { text: printableJson(JSON.stringify(results, null, 2)), details };
  }
  const brief = optionalBoolean(args, "brief") === true;
  // A basis omits the issue's own repository. Resolve it only for the two answers that name
  // that repository, once per check owner, including a check inherited from an ancestor.
  const repositories: Record<string, string> = {};
  const owners = new Set(
    checks
      .filter(
        (check) =>
          check.pass_stands?.reason === "program_not_named" ||
          check.pass_stands?.reason === "no_deploy"
      )
      .map((check) => check.issue_key)
  );
  await Promise.all(
    [...owners].map(async (owner) => {
      const issue = await client.getIssue(owner);
      if (issue.resolved_repo != null) repositories[owner] = issue.resolved_repo;
    })
  );
  return {
    text: formatCheckResults(results, { brief, repositories, asOf: reading.cut?.asOf, at }),
    details,
  };
}
