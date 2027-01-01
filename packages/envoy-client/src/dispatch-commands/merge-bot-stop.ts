import type { WithWriteRecipients } from "@legion/contracts";
import type { MergeBotStop, MergeBotStopSet } from "../dispatch-http";
import { printable } from "../runner-log";
import { printsJson } from "./as-of";
import type { DispatchToolResult, SessionContext } from "./context";
import { stringArg } from "./context";
import { refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";

export function stoppedBy(stop: MergeBotStop): string {
  return `by ${printable(stop.stopped_by)} at ${stop.stopped_at}: ${printable(stop.reason)}`;
}

export async function mergeBotStopCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args, newClient } = context;
  let answer: WithWriteRecipients<MergeBotStopSet>;
  try {
    answer = await newClient().mergeBotStop(stringArg(args, "repo"), stringArg(args, "reason"));
  } catch (error) {
    throw refusalWithCode(error);
  }
  const json = printsJson(args);
  const { repo, stopped_by, reason, stopped_at, set } = answer;
  const stopped = `Merge bot landings stopped in ${repo} ${stoppedBy(answer)}`;
  return withWriteRecipients(
    {
      text: json
        ? JSON.stringify(answer, null, 2)
        : set
          ? stopped
          : `A stop already stood, so nothing changed. ${stopped}`,
      details: { repo, set, stop: { repo, stopped_by, reason, stopped_at } },
    },
    answer,
    { json }
  );
}
