import { resolve } from "node:path";
import { readFileText } from "../dispatch-file-text";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";
import { refusalWithCode } from "./failures";

function issuePath(issue: string): string {
  return `/api/v2/issues/${encodeURIComponent(issue)}`;
}

async function sendDefect(
  context: CommandContext,
  path: string,
  body: string
): Promise<DispatchToolResult> {
  try {
    const answer = await context.client.sendRoute("POST", path, body, { engineAnswer: true });
    if (!("payload" in answer) || typeof answer.payload !== "object" || answer.payload === null) {
      throw new Error("Dispatch did not return a defect answer.");
    }
    return {
      text: JSON.stringify(answer.payload, null, 2),
      details: {},
      refused: "answer" in answer.payload && answer.payload.answer === "refused",
    };
  } catch (error) {
    throw refusalWithCode(error);
  }
}

export function defectReportCommand(context: CommandContext): Promise<DispatchToolResult> {
  const issue = stringArg(context.args, "issue");
  const named = stringArg(context.args, "file");
  const file = named === "-" ? named : resolve(context.input.cwd, named);
  return sendDefect(context, `${issuePath(issue)}/defects`, readFileText(file));
}

export async function defectWithdrawCommand(context: CommandContext): Promise<DispatchToolResult> {
  const issue = stringArg(context.args, "issue");
  const path = issuePath(issue);
  const defect = encodeURIComponent(stringArg(context.args, "defect"));
  const answer = await context.client.readRoute(path);
  const issueRow = "payload" in answer && answer.payload;
  if (
    !issueRow ||
    typeof issueRow !== "object" ||
    !("run_epoch" in issueRow) ||
    !("mode_epoch" in issueRow) ||
    !("last_seq" in issueRow)
  ) {
    throw new Error("Dispatch did not return the issue's run epoch, mode epoch and revision.");
  }
  const body = JSON.stringify({
    request_id: crypto.randomUUID(),
    run_epoch: issueRow.run_epoch,
    mode_epoch: issueRow.mode_epoch,
    expected_revision: issueRow.last_seq,
    authority_epoch: null,
    reason: stringArg(context.args, "reason"),
  });
  return sendDefect(context, `${path}/defects/${defect}/withdraw`, body);
}
