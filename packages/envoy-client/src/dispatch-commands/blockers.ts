import type { UpdateIssueInput } from "@legion/contracts";
import { commandLine, commandName } from "../dispatch-command";
import { DispatchWriteLandedError, type IssueNeedsMember } from "../dispatch-http";
import { issueTopic } from "../dispatch-owner";
import { renderAdvice } from "./advice";
import { type CommandContext, type DispatchToolResult, optionalStringArray } from "./context";
import { refusalWithCode } from "./failures";
import { needsChangeFrom } from "./older-server";
import { notSubscribed, withWriteRecipients } from "./results";

/** One blocker command: the member of `PATCH /api/v1/issues/{key}` that carries its keys, the list
 *  of the answer's `needs_change` that names the keys it changed, and the words and the details
 *  key for the keys it named and did not change. */
interface BlockerChange {
  readonly member: IssueNeedsMember;
  readonly changed: "added" | "removed";
  readonly unchanged: string;
  readonly unchangedDetail: string;
}

const ADD: BlockerChange = {
  member: "needs_add",
  changed: "added",
  unchanged: "already blocked by",
  unchangedDetail: "already_blocked_by",
};

const REMOVE: BlockerChange = {
  member: "needs_remove",
  changed: "removed",
  unchanged: "not blocked by",
  unchangedDetail: "not_blocked_by",
};

/**
 * `dispatch issue blocker add` and `dispatch issue blocker remove`: one PATCH whose body holds the
 * named keys in `change.member` and the actor, and no other member of the issue, which Dispatch
 * merges into the issue's links inside its own write. The answer's `needs_change` names the keys
 * the write changed; an answer without it comes from a Dispatch older than the member, which
 * changed nothing (`needsChangeFrom`). A PATCH that landed without its answer
 * (`DispatchWriteLandedError`) has no `needs_change` either, so the command fails and says that
 * whether the links changed is unknown. The command prints the issue's whole list after the write:
 * `needs`, which a Dispatch that renamed `blocked_by` answers, else `blocked_by`, and then who the
 * write reaches (`withWriteRecipients`).
 */
function blockerCommand(change: BlockerChange) {
  return async (context: CommandContext): Promise<DispatchToolResult> => {
    const { args, client, actor, input, issue } = context;
    const issueKey = issue();
    const command = commandName(input.tool);
    const named = [...new Set(optionalStringArray(args, "blocked_by") ?? [])];
    const keys: Pick<UpdateIssueInput, IssueNeedsMember> = { [change.member]: named };
    const after = await client.updateIssue(issueKey, { ...keys, actor }).catch((error: unknown) => {
      // Most writes whose answer was lost read as done, but not this PATCH: a Dispatch older than
      // the member takes the PATCH and ignores the member, and only the answer's `needs_change`
      // tells the two apart. So the call fails (exit 1), claiming neither a change nor none, and
      // says to read the issue. Every other failure is thrown as it was, a refusal with its code
      // (`refusalWithCode`).
      if (error instanceof DispatchWriteLandedError) {
        throw new Error(
          `${error.message} Without the answer's needs_change, this command cannot tell whether the links of ${issueKey} changed: a Dispatch older than dispatch ${command} ignores ${change.member} and changes no link. Read the issue's blocked-by links with ${commandLine("dispatch_read", { issue: issueKey })}.`,
          { cause: error }
        );
      }
      throw refusalWithCode(error);
    });
    const moved = needsChangeFrom(command, after, change.member);
    const links = (after.needs === undefined ? after.blocked_by : after.needs) ?? [];
    const changed = moved[change.changed] ?? [];
    const unchanged = named.filter((key) => !changed.includes(key)).sort();
    const parts = [
      `blocked by ${links.length === 0 ? "none" : links.join(", ")}`,
      `${change.changed} ${changed.length === 0 ? "none" : changed.join(", ")}`,
      ...(unchanged.length === 0 ? [] : [`${change.unchanged} ${unchanged.join(", ")}`]),
    ];
    const result = {
      text: [
        `${after.key}: ${parts.join("; ")}${await notSubscribed(issueTopic(after.key), input.subscriptions)}`,
        ...renderAdvice(input.tool, after.key, after.advice, {}),
      ].join("\n"),
      details: {
        issue: after.key,
        blocked_by: links,
        [change.changed]: changed,
        [change.unchangedDetail]: unchanged,
        ...(after.advice === undefined ? {} : { advice: after.advice }),
      },
    };
    return withWriteRecipients(result, after);
  };
}

/** `dispatch issue blocker add`: add the named blocked-by links, keeping every other link. */
export const issueBlockerAddCommand = blockerCommand(ADD);

/** `dispatch issue blocker remove`: remove the named blocked-by links, keeping every other link. */
export const issueBlockerRemoveCommand = blockerCommand(REMOVE);
