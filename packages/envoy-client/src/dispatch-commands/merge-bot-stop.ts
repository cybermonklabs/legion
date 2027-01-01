import { MERGE_BOT_STOP_UNCONFIRMED, type WithWriteRecipients } from "@legion/contracts";
import { canonicalRepo } from "@legion/contracts/repo";
import {
  type DispatchClient,
  DispatchServiceError,
  type MergeBotSettings,
  type MergeBotState,
} from "../dispatch-http";
import { printable } from "../runner-log";
import { printsJson } from "./as-of";
import type { DispatchToolResult, SessionContext } from "./context";
import { stringArg } from "./context";
import { refusalWithCode } from "./failures";
import { removedSendsText } from "./merge-bot-stops";
import { withWriteRecipients } from "./results";

type StateWrite = (
  client: DispatchClient,
  repo: string,
  reason: string
) => Promise<WithWriteRecipients<MergeBotSettings>>;

const SETTINGS_READ = "dispatch api --path '/api/v2/settings?include=merge_bot'";

function stateText(repo: string, state: MergeBotState): string {
  const set = [
    state.updated_by === null ? undefined : `by ${printable(state.updated_by.id)}`,
    state.updated_at === null ? undefined : `at ${printable(state.updated_at)}`,
  ].filter((part) => part !== undefined);
  return [
    `Merge bot landings in ${printable(repo)} are ${state.stopped ? "stopped" : "running"}`,
    set.length === 0 ? "" : `, set ${set.join(" ")}`,
    state.reason === null ? "" : `: ${printable(state.reason)}`,
    state.removed_sends === null
      ? ""
      : `\nA stop removed send records before the sends settled (${removedSendsText(state.removed_sends)}), so GitHub may have taken them: check the repository's pull requests on GitHub.`,
  ].join("");
}

export async function mergeBotStateCommand(
  context: SessionContext,
  write: StateWrite
): Promise<DispatchToolResult> {
  const { args, newClient } = context;
  const sent = stringArg(args, "repo");
  let answer: WithWriteRecipients<MergeBotSettings>;
  try {
    answer = await write(newClient(), sent, stringArg(args, "reason"));
  } catch (error) {
    throw error instanceof DispatchServiceError && error.code === MERGE_BOT_STOP_UNCONFIRMED
      ? refusalWithCode(error, `read the state that stands with ${SETTINGS_READ}.`)
      : refusalWithCode(error);
  }
  const json = printsJson(args);
  const [owner = "", name = ""] = sent.split("/");
  const repo = canonicalRepo(owner, name);
  const states = answer.merge_bot ?? {};
  const state = Object.hasOwn(states, repo) ? states[repo] : undefined;
  if (state === undefined) {
    throw new Error(
      `Dispatch answered 200, but its answer holds no merge bot state for ${printable(repo)}, so this command cannot show the state that the change made. ${SETTINGS_READ} reads each repository's state.`
    );
  }
  return withWriteRecipients(
    {
      text: json ? JSON.stringify(answer, null, 2) : stateText(repo, state),
      details: { repo, state },
    },
    answer,
    { json }
  );
}

export function mergeBotStopCommand(context: SessionContext): Promise<DispatchToolResult> {
  return mergeBotStateCommand(context, (client, repo, reason) => client.mergeBotStop(repo, reason));
}
