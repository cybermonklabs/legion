import type { CheckResultRecorded } from "@legion/contracts";
import { actorText } from "../actor-text";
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

export function dryRunAsksDispatch(tool: string, args: Readonly<Record<string, unknown>>): boolean {
  const { retract, project } = args;
  return tool === "dispatch_result" && retract === undefined && project === undefined;
}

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
  const unsent =
    optionalString(args, "role") === undefined
      ? {}
      : {
          warnings: [
            `dispatch: warning: the command did not send --role. Dispatch records the role that this session holds on ${issue}. Record results without --role: a later release refuses it.`,
          ],
        };
  const optional = {
    ...defined("surface", optionalString(args, "surface")),
    ...defined("run", optionalString(args, "run")),
    ...defined("observed", optionalString(args, "observed")),
    ...defined("negative_control", optionalString(args, "negative_control")),
    ...defined("failed", optionalNumber(args, "failed")),
    ...defined("skipped", optionalNumber(args, "skipped")),
    ...defined("excluded", optionalNumber(args, "excluded")),
    ...defined("screenshots", optionalStringArray(args, "screenshots")),
    ...defined("request_id", optionalString(args, "request_id")),
    ...defined("ran", optionalBoolean(args, "ran")),
  };
  const input = {
    actor,
    check: stringArg(args, "check"),
    verdict: stringArg(args, "verdict") as "pass" | "fail",
    commit: stringArg(args, "commit"),
    ...optional,
  };
  if (context.input.dryRun === true) {
    const dry = await client.dryRunResult(issue, input);
    return {
      text: `Nothing was recorded: this is a dry run.\n\nResult line:\n${dry.line}\n\n${bodyNote(issue)}`,
      details: { issue, check: input.check, verdict: input.verdict, line: dry.line },
      ...unsent,
    };
  }
  let recorded: CheckResultRecorded;
  try {
    recorded = await client.recordResult(issue, input);
  } catch (error) {
    if (dispatchAnswered(error, 409) && error.code === "CHECK_CONTENDED") {
      throw refusalWithCode(
        error,
        "the check moved twice while this result was being written, and nothing was recorded: run the same dispatch result command again"
      );
    }
    throw error;
  }
  const stored = recorded.result;
  const shown = printableStrings(stored);
  const recorder = `as ${recorderPhrase(shown)}.`;
  const notice =
    recorded.role_notice === undefined || recorded.role_notice === ""
      ? ""
      : `\n\n${printableLine(recorded.role_notice)}`;
  const notCounted = shown.not_counted ? `\n\nIt counts for nothing: ${shown.not_counted}` : "";
  const result: DispatchToolResult = {
    text: `Recorded ${shown.verdict} for check ${shown.check_block_id} of ${shown.check_issue_key} at ${shown.commit_sha}, ${recorder} Result ${shown.id}.${notice}${notCounted}\n\nResult line:\n${printableLine(recorded.line)}\n\n${bodyNote(issue)}`,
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
  if (printsJson(args)) {
    return { text: printableJson(JSON.stringify(results, null, 2)), details };
  }
  const brief = optionalBoolean(args, "brief") === true;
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
