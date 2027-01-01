import type { WithWriteRecipients } from "@legion/contracts";
import type { MergeBotStopCleared } from "../dispatch-http";
import { printsJson } from "./as-of";
import type { DispatchToolResult, SessionContext } from "./context";
import { stringArg } from "./context";
import { refusalWithCode } from "./failures";
import { stoppedBy } from "./merge-bot-stop";
import { withWriteRecipients } from "./results";

function resumeText({ repo, cleared, stop }: MergeBotStopCleared): string {
  if (!cleared) return `No stop of the merge bot's landings stood in ${repo}, so nothing changed.`;
  const was = stop === null ? "" : ` It cleared the stop set ${stoppedBy(stop)}`;
  return `Merge bot landings resume in ${repo}.${was}`;
}

export async function mergeBotResumeCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args, newClient } = context;
  let answer: WithWriteRecipients<MergeBotStopCleared>;
  try {
    answer = await newClient().mergeBotResume(stringArg(args, "repo"));
  } catch (error) {
    throw refusalWithCode(error);
  }
  const json = printsJson(args);
  return withWriteRecipients(
    {
      text: json ? JSON.stringify(answer, null, 2) : resumeText(answer),
      details: { repo: answer.repo, cleared: answer.cleared, stop: answer.stop },
    },
    answer,
    { json }
  );
}
