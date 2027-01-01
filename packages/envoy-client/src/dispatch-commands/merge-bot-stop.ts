import type { WithWriteRecipients } from "@legion/contracts";
import { canonicalRepo } from "@legion/contracts/repo";
import type { DispatchClient, MergeBotSettings, MergeBotState } from "../dispatch-http";
import { printable } from "../runner-log";
import { printsJson } from "./as-of";
import type { DispatchToolResult, SessionContext } from "./context";
import { stringArg } from "./context";
import { refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";

type StateWrite = (
  client: DispatchClient,
  repo: string,
  reason: string
) => Promise<WithWriteRecipients<MergeBotSettings>>;

function stateText(repo: string, state: MergeBotState | undefined): string {
  if (state === undefined) {
    return `Dispatch's answer holds no merge bot state for ${printable(repo)}; dispatch api GET '/api/v2/settings?include=merge_bot' reads each repository's state.`;
  }
  const set = [
    state.updated_by === null ? undefined : `by ${printable(state.updated_by.id)}`,
    state.updated_at === null ? undefined : `at ${printable(state.updated_at)}`,
  ].filter((part) => part !== undefined);
  return [
    `Merge bot landings in ${printable(repo)} are ${state.stopped ? "stopped" : "running"}`,
    set.length === 0 ? "" : `, set ${set.join(" ")}`,
    state.reason === null ? "" : `: ${printable(state.reason)}`,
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
    throw refusalWithCode(error);
  }
  const json = printsJson(args);
  const [owner = "", name = ""] = sent.split("/");
  const repo = canonicalRepo(owner, name);
  const states = answer.merge_bot ?? {};
  const state = Object.hasOwn(states, repo) ? states[repo] : undefined;
  return withWriteRecipients(
    {
      text: json ? JSON.stringify(answer, null, 2) : stateText(repo, state),
      details: { repo, state: state ?? null },
    },
    answer,
    { json }
  );
}

export function mergeBotStopCommand(context: SessionContext): Promise<DispatchToolResult> {
  return mergeBotStateCommand(context, (client, repo, reason) => client.mergeBotStop(repo, reason));
}
