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
import { jointPass } from "./joint-result";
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
            `dispatch: warning: the command did not send --role. Dispatch records the role that this session holds on ${issue}. Record results without --role.`,
          ],
        };
  const carriedFrom = optionalString(args, "carried_from");
  const target = {
    actor,
    check: stringArg(args, "check"),
    commit: stringArg(args, "commit"),
    ...defined("screenshots", optionalStringArray(args, "screenshots")),
  };
  const joint =
    carriedFrom === undefined &&
    context.input.dryRun !== true &&
    stringArg(args, "verdict") === "pass"
      ? await jointPass(context, issue, target.check, target.commit)
      : undefined;
  const observed = [optionalString(args, "observed"), joint?.observed].filter(
    (part) => part !== undefined
  );
  const request =
    carriedFrom === undefined
      ? {
          kind: "fresh" as const,
          input: {
            ...target,
            ...defined("check", joint?.check),
            verdict: stringArg(args, "verdict") as "pass" | "fail",
            ...defined("surface", optionalString(args, "surface")),
            ...defined("run", optionalString(args, "run")),
            ...defined("observed", observed.length === 0 ? undefined : observed.join("\n\n")),
            ...defined("negative_control", optionalString(args, "negative_control")),
            ...defined("failed", optionalNumber(args, "failed")),
            ...defined("skipped", optionalNumber(args, "skipped")),
            ...defined("excluded", optionalNumber(args, "excluded")),
            ...defined("request_id", optionalString(args, "request_id")),
            ...defined("ran", optionalBoolean(args, "ran")),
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
      const issue = await client.getIssue(owner, []);
      if (issue.resolved_repo != null) repositories[owner] = issue.resolved_repo;
    })
  );
  return {
    text: formatCheckResults(results, { brief, repositories, asOf: reading.cut?.asOf, at }),
    details,
  };
}
