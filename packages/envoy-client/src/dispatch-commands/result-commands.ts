// packages/envoy-client/src/dispatch-commands/result-commands.ts
//
// `dispatch result` and `dispatch results`: an issue's record of a result of one check of its
// Verification document, its retraction and the read of every result recorded against its checks
// (`resultCommand`, `resultsCommand`), and whether the CLI's dry run of a call asks Dispatch
// (`dryRunAsksDispatch`). The project form of both (`--project`) is spec-check-results.ts's.

import type { CheckResultRecorded } from "@legion/contracts";
import { actorText } from "../actor-text";
import { printableJson, printableLine, printableStrings } from "../runner-log";
import { readSecretFile } from "../secret-file";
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

/** The form of a request id Dispatch takes as a result's `request_id`: `step/<id>` or
 *  `delivery/<id>`, the id 1 to 128 characters of `A-Z a-z 0-9 . _ : -`. */
const requestIdForm = /^(step|delivery)\/[A-Za-z0-9._:-]{1,128}$/;

/** How long `dispatch result` waits for the Legion daemon's answer before it names no request. */
const legionRequestWait = 3_000;

/**
 * The request a `dispatch result` names (`request_id`): its `--request-id` where it gives one,
 * which always wins, and otherwise the request of the work this pane's Legion claim does now,
 * which the Legion daemon at `LEGION_DAEMON_URL` answers at `GET /legion/v1/claims/request` for
 * the claim whose launch minted the pane's boot token (`LEGION_BOOT_TOKEN_FILE`, else
 * `LEGION_BOOT_TOKEN`), so a worker passes no flag. Outside a Legion pane, on any failure, on an
 * answer that names none and on one that is not a request id, it is undefined, and the result
 * names no request, as a result recorded before the daemon answered did.
 */
export async function resultRequest(
  args: CommandContext["args"],
  env: Readonly<Record<string, string | undefined>>,
  fetchImpl: typeof fetch
): Promise<string | undefined> {
  const given = optionalString(args, "request_id");
  if (given !== undefined) return given;
  const daemon = env.LEGION_DAEMON_URL;
  if (daemon === undefined || daemon === "") return undefined;
  try {
    const boot =
      env.LEGION_BOOT_TOKEN_FILE !== undefined
        ? await readSecretFile("LEGION_BOOT_TOKEN_FILE", env.LEGION_BOOT_TOKEN_FILE)
        : env.LEGION_BOOT_TOKEN;
    if (boot === undefined || boot === "") return undefined;
    const answer = await fetchImpl(new URL("/legion/v1/claims/request", daemon), {
      headers: { authorization: `Bearer ${boot}` },
      signal: AbortSignal.timeout(legionRequestWait),
    });
    if (!answer.ok) return undefined;
    const { requestId } = (await answer.json()) as { requestId?: unknown };
    return typeof requestId === "string" && requestIdForm.test(requestId) ? requestId : undefined;
  } catch {
    return undefined;
  }
}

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
  // Each optional field is omitted rather than passed as `undefined`: the input's optional
  // properties are exact (`exactOptionalPropertyTypes`, which claude-envoy compiles this
  // file under), so `{ surface: undefined }` is not the same shape as `{}`.
  const optional = {
    ...defined("surface", optionalString(args, "surface")),
    ...defined("run", optionalString(args, "run")),
    ...defined("observed", optionalString(args, "observed")),
    ...defined("negative_control", optionalString(args, "negative_control")),
    ...defined("failed", optionalNumber(args, "failed")),
    ...defined("skipped", optionalNumber(args, "skipped")),
    ...defined("excluded", optionalNumber(args, "excluded")),
    ...defined("screenshots", optionalStringArray(args, "screenshots")),
    ...defined(
      "request_id",
      await resultRequest(args, context.input.env ?? process.env, context.input.fetchImpl ?? fetch)
    ),
  };
  const input = {
    actor,
    check: stringArg(args, "check"),
    verdict: stringArg(args, "verdict") as "pass" | "fail" | "could_not_run",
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
    // CHECK_CONTENDED is the one refusal of this route that asks for nothing but the same
    // call again: a document version reworded the check at both of the write's attempts, so
    // nothing was recorded and the next call resolves the check afresh. Every other refusal
    // it can give asks the caller to change something first, and reaches them as Dispatch
    // wrote it. Untouched, this one reaches them as prose with its code hidden, which reads
    // as a failure to work out rather than a write to repeat.
    if (dispatchAnswered(error, 409) && error.code === "CHECK_CONTENDED") {
      throw refusalWithCode(
        error,
        "the check moved twice while this result was being written, and nothing was recorded: run the same dispatch result command again"
      );
    }
    throw error;
  }
  // Dispatch records the role the session holds on the issue, never one the call names. The
  // recorder is named as `dispatch results` names it (recorderPhrase). `role_notice` stands as its
  // own paragraph: it says what became of a role the call named, and why a session's result was
  // stored with no role and what to do about it. Every string the server sent is printed as
  // printable text (printableStrings, printableLine).
  const stored = recorded.result;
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
