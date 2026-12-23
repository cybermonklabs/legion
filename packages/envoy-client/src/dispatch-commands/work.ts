import { resolve } from "node:path";
import { readFileText } from "../dispatch-file-text";
import type { RouteAnswer } from "../dispatch-http";
import { type CommandContext, type DispatchToolResult, optionalString, stringArg } from "./context";
import { refusalWithCode } from "./failures";

function workPath(context: CommandContext): string {
  return `/api/v2/issues/${encodeURIComponent(stringArg(context.args, "issue"))}/work-record`;
}

function jsonAnswer(answer: RouteAnswer): DispatchToolResult {
  if (!("payload" in answer)) throw new Error("Dispatch did not return a JSON work record answer.");
  const refused =
    typeof answer.payload === "object" &&
    answer.payload !== null &&
    "answer" in answer.payload &&
    answer.payload.answer === "refused";
  return { text: JSON.stringify(answer.payload, null, 2), details: {}, refused };
}

export async function workReadCommand(context: CommandContext): Promise<DispatchToolResult> {
  return jsonAnswer(await context.client.readRoute(workPath(context)));
}

async function sendWorkFile(
  context: CommandContext,
  method: "POST" | "PUT",
  endpoint: string
): Promise<DispatchToolResult> {
  const named = stringArg(context.args, "file");
  const file = named === "-" ? named : resolve(context.input.cwd, named);
  const body = readFileText(file);
  try {
    return jsonAnswer(
      await context.client.sendRoute(method, `${workPath(context)}/${endpoint}`, body, {
        engineAnswer: true,
      })
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}

export function workDecideCommand(context: CommandContext): Promise<DispatchToolResult> {
  return sendWorkFile(context, "POST", "decisions");
}

export function workDeliverySetCommand(context: CommandContext): Promise<DispatchToolResult> {
  return sendWorkFile(context, "PUT", "delivery-set");
}

export function workReportCommand(context: CommandContext): Promise<DispatchToolResult> {
  return sendWorkFile(context, "POST", "reports");
}

export async function workCloseCommand(context: CommandContext): Promise<DispatchToolResult> {
  const path = workPath(context);
  const issue = stringArg(context.args, "issue");
  const answer = await context.client.readRoute(path);
  if (!("payload" in answer) || typeof answer.payload !== "object" || answer.payload === null) {
    throw new Error("Dispatch did not return the current work record.");
  }
  const { run_epoch, mode_epoch, authority_epoch, record_revision } = answer.payload as Record<
    string,
    unknown
  >;
  const issueRow = await context.client.getIssue(issue);
  const reason = optionalString(context.args, "reason");
  const body = {
    request_id: crypto.randomUUID(),
    run_epoch,
    mode_epoch,
    authority_epoch,
    expected_revision: issueRow.last_seq,
    expected_record_revision: record_revision,
    obligation_ids: [],
    defer: [],
    actions: [
      {
        action_id: crypto.randomUUID(),
        kind: "close",
        result: stringArg(context.args, "result"),
        target_issue: optionalString(context.args, "child") ?? issue,
        ...(reason === undefined ? {} : { reason }),
      },
    ],
  };
  try {
    return jsonAnswer(
      await context.client.sendRoute("POST", `${path}/decisions`, JSON.stringify(body), {
        engineAnswer: true,
      })
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}
